package manifests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// In-repo allowlist of real emitted controller-runtime/client-go metrics
// (verified in Step 8.4 Run 4 metrics.txt) and documented kube-state-metrics
// metrics. Custom kworkerd_* metrics do not exist in v1alpha1.
var allowedAlertMetrics = map[string]bool{
	"controller_runtime_reconcile_errors_total": true,
	"controller_runtime_reconcile_panics_total": true,
	"leader_election_master_status":             true,
	"kube_deployment_status_replicas_available": true,
	"kube_job_status_failed":                    true,
	"kube_job_labels":                           true,
}

var wantRunbookAnchors = map[string]string{
	"KworkerdReconcileErrors": "#alert-reconcile-errors",
	"KworkerdReconcilePanics": "#alert-reconcile-panics",
	"KworkerdLeaderLost":      "#alert-leader-lost",
	"KworkerdManagerDown":     "#alert-manager-down",
	"KworkerdPurgeFailed":     "#alert-purge-failed",
}

var promMetricPattern = regexp.MustCompile(`\b(controller_runtime_[a-z0-9_]+|leader_election_[a-z0-9_]+|kube_[a-z0-9_]+|kworkerd_[a-z0-9_]+)\b`)
var directJobLabelPattern = regexp.MustCompile(`kube_job_status_failed\s*\{[^}]*label_`)

func TestPrometheusRuleUsesRealMetricsAndAnchors(t *testing.T) {
	path := filepath.Join(repoRoot(), "config", "monitoring", "prometheusrule.yaml")
	// #nosec G304 -- test reads repository monitoring manifest at fixed path.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	docs, err := envtest.Documents(raw)
	if err != nil {
		t.Fatalf("parsing prometheusrule.yaml: %v", err)
	}
	if len(docs) != 1 || docs[0].GetKind() != "PrometheusRule" {
		t.Fatalf("expected 1 PrometheusRule, got %d docs", len(docs))
	}
	groups, _, _ := unstructured.NestedSlice(docs[0].Object, "spec", "groups")
	if len(groups) == 0 {
		t.Fatal("prometheusrule.yaml has no groups")
	}
	seen := map[string]bool{}
	for _, gRaw := range groups {
		g, _ := gRaw.(map[string]any)
		rules, _, _ := unstructured.NestedSlice(g, "rules")
		for _, rRaw := range rules {
			r, _ := rRaw.(map[string]any)
			alert, _, _ := unstructured.NestedString(r, "alert")
			expr, _, _ := unstructured.NestedString(r, "expr")
			runbook, _, _ := unstructured.NestedString(r, "annotations", "runbook_url")
			seen[alert] = true
			if directJobLabelPattern.MatchString(expr) {
				t.Errorf("%s puts label_* directly on kube_job_status_failed; join kube_job_labels instead: %s", alert, expr)
			}
			if alert == "KworkerdLeaderLost" && !strings.Contains(expr, "max(") {
				t.Errorf("KworkerdLeaderLost must aggregate with max(...) to avoid standby false positives: %s", expr)
			}
			for _, m := range promMetricPattern.FindAllString(expr, -1) {
				if !allowedAlertMetrics[m] {
					t.Errorf("alert %s references unknown/unemitted metric %q", alert, m)
				}
			}
			wantAnchor, ok := wantRunbookAnchors[alert]
			if !ok {
				t.Errorf("unexpected alert %q without anchor contract", alert)
				continue
			}
			if !strings.HasSuffix(runbook, wantAnchor) {
				t.Errorf("alert %s runbook_url %q must end with %q", alert, runbook, wantAnchor)
			}
		}
	}
	for alert := range wantRunbookAnchors {
		if !seen[alert] {
			t.Errorf("missing expected alert %q", alert)
		}
	}
}
