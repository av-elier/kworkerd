package manifests

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// In-repo allowlist of real emitted controller-runtime/client-go metrics
// (verified in Step 8.4 Run 4 metrics.txt), documented kube-state-metrics
// metrics, and the custom kworkerd_* metrics the controllers emit since
// Block 12.1 (internal/controller/metrics.go).
var allowedAlertMetrics = map[string]bool{
	"controller_runtime_reconcile_errors_total": true,
	"controller_runtime_reconcile_panics_total": true,
	"leader_election_master_status":             true,
	"kube_deployment_status_replicas_available": true,
	"kworkerd_purge_total":                      true,
	"kworkerd_worker_phase":                     true,
	"kworkerd_clusterstore_bucket_reachable":    true,
	"kworkerd_fleet_rollout_blocked":            true,
}

var wantRunbookAnchors = map[string]string{
	"KworkerdReconcileErrors":    "#alert-reconcile-errors",
	"KworkerdReconcilePanics":    "#alert-reconcile-panics",
	"KworkerdLeaderLost":         "#alert-leader-lost",
	"KworkerdManagerDown":        "#alert-manager-down",
	"KworkerdPurgeFailed":        "#alert-purge-failed",
	"KworkerdWorkerDegraded":     "#alert-worker-degraded",
	"KworkerdStoreUnreachable":   "#alert-store-unreachable",
	"KworkerdFleetRolloutHalted": "#alert-fleet-rollout-halted",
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

// readConfigDocs reads one manifest file of the repository into its
// documents.
func readConfigDocs(t *testing.T, dir, name string) []*unstructured.Unstructured {
	t.Helper()
	path := filepath.Join(repoRoot(), "config", dir, name)
	// #nosec G304 -- test reads repository manifest at fixed path.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	docs, err := envtest.Documents(raw)
	if err != nil {
		t.Fatalf("parsing config/%s/%s: %v", dir, name, err)
	}
	return docs
}

// TestMonitoringServiceMatchesManagerDeployment checks config/monitoring/
// service.yaml: a ClusterIP Service in the namespace of the controller with
// one port named metrics on 8080, whose selector is exactly the selector of
// the manager Deployment of config/manager/deployment.yaml.
func TestMonitoringServiceMatchesManagerDeployment(t *testing.T) {
	docs := readConfigDocs(t, "monitoring", "service.yaml")
	if len(docs) != 1 || docs[0].GetKind() != "Service" {
		t.Fatalf("service.yaml must hold exactly one Service, got %d docs", len(docs))
	}
	service := docs[0]
	if service.GetNamespace() != controllerNamespace {
		t.Errorf("Service namespace = %q, want %q", service.GetNamespace(), controllerNamespace)
	}
	if typ, _, _ := unstructured.NestedString(service.Object, "spec", "type"); typ != "ClusterIP" {
		t.Errorf("Service type = %q, want ClusterIP", typ)
	}
	ports, _, _ := unstructured.NestedSlice(service.Object, "spec", "ports")
	if len(ports) != 1 {
		t.Fatalf("Service holds %d ports, want 1", len(ports))
	}
	port, _ := ports[0].(map[string]any)
	if name, _, _ := unstructured.NestedString(port, "name"); name != "metrics" {
		t.Errorf("Service port name = %q, want metrics", name)
	}
	if number, _, _ := unstructured.NestedFieldNoCopy(port, "port"); fmt.Sprint(number) != "8080" {
		t.Errorf("Service port = %v, want 8080", number)
	}
	selector, _, _ := unstructured.NestedStringMap(service.Object, "spec", "selector")

	depDocs := readConfigDocs(t, "manager", "deployment.yaml")
	if len(depDocs) != 1 || depDocs[0].GetKind() != "Deployment" {
		t.Fatalf("deployment.yaml must hold exactly one Deployment, got %d docs", len(depDocs))
	}
	deployment := depDocs[0]
	want, _, _ := unstructured.NestedStringMap(deployment.Object, "spec", "selector", "matchLabels")
	if !reflect.DeepEqual(selector, want) {
		t.Errorf("Service selector = %v, want the Deployment selector %v", selector, want)
	}
	templateLabels, _, _ := unstructured.NestedStringMap(deployment.Object, "spec", "template", "metadata", "labels")
	if !reflect.DeepEqual(selector, templateLabels) {
		t.Errorf("Service selector = %v, want the pod template labels %v", selector, templateLabels)
	}
}

// TestManagerDeploymentStaysFailClosed pins the default posture: the base
// manager Deployment keeps --metrics-bind-address=127.0.0.1:8080 and declares
// no metrics containerPort; only config/monitoring/metrics-overlay.yaml opens
// the endpoint.
func TestManagerDeploymentStaysFailClosed(t *testing.T) {
	docs := readConfigDocs(t, "manager", "deployment.yaml")
	deployment := docs[0]
	containers, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "containers")
	for _, raw := range containers {
		container, _ := raw.(map[string]any)
		args, _, _ := unstructured.NestedStringSlice(container, "args")
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "--metrics-bind-address=127.0.0.1:8080") {
			t.Errorf("manager args lost the loopback metrics bind address: %v", args)
		}
		if strings.Contains(joined, "--metrics-bind-address=:8080") {
			t.Errorf("manager args bind the metrics on all interfaces without the overlay: %v", args)
		}
		ports, _, _ := unstructured.NestedSlice(container, "ports")
		for _, rawPort := range ports {
			port, _ := rawPort.(map[string]any)
			if name, _, _ := unstructured.NestedString(port, "name"); name == "metrics" {
				t.Errorf("the base Deployment declares a metrics containerPort; only the overlay may")
			}
		}
	}
}

// TestServiceMonitorWiresTheMetricsService checks config/monitoring/
// servicemonitor.yaml: it parses, lives in the namespace of the controller,
// selects the metrics Service by its labels, and scrapes the port named
// metrics on /metrics every 30s.
func TestServiceMonitorWiresTheMetricsService(t *testing.T) {
	docs := readConfigDocs(t, "monitoring", "servicemonitor.yaml")
	if len(docs) != 1 || docs[0].GetKind() != "ServiceMonitor" {
		t.Fatalf("servicemonitor.yaml must hold exactly one ServiceMonitor, got %d docs", len(docs))
	}
	monitor := docs[0]
	if monitor.GetNamespace() != controllerNamespace {
		t.Errorf("ServiceMonitor namespace = %q, want %q", monitor.GetNamespace(), controllerNamespace)
	}
	selector, _, _ := unstructured.NestedStringMap(monitor.Object, "spec", "selector", "matchLabels")
	serviceDocs := readConfigDocs(t, "monitoring", "service.yaml")
	serviceLabels := serviceDocs[0].GetLabels()
	if !reflect.DeepEqual(selector, serviceLabels) {
		t.Errorf("ServiceMonitor selector = %v, want the Service labels %v", selector, serviceLabels)
	}
	endpoints, _, _ := unstructured.NestedSlice(monitor.Object, "spec", "endpoints")
	if len(endpoints) != 1 {
		t.Fatalf("ServiceMonitor holds %d endpoints, want 1", len(endpoints))
	}
	endpoint, _ := endpoints[0].(map[string]any)
	if port, _, _ := unstructured.NestedString(endpoint, "port"); port != "metrics" {
		t.Errorf("ServiceMonitor endpoint port = %q, want metrics", port)
	}
	if path, _, _ := unstructured.NestedString(endpoint, "path"); path != "/metrics" {
		t.Errorf("ServiceMonitor endpoint path = %q, want /metrics", path)
	}
	if interval, _, _ := unstructured.NestedString(endpoint, "interval"); interval != "30s" {
		t.Errorf("ServiceMonitor endpoint interval = %q, want 30s", interval)
	}
}

// TestMetricsOverlayParsesAndOpensOnlyMetrics checks config/monitoring/
// metrics-overlay.yaml: it parses cleanly as YAML into a Deployment patch
// that binds :8080 and exposes the metrics containerPort, and a
// NetworkPolicy patch that admits TCP 8080 from one namespace selector.
func TestMetricsOverlayParsesAndOpensOnlyMetrics(t *testing.T) {
	docs := readConfigDocs(t, "monitoring", "metrics-overlay.yaml")
	if len(docs) != 2 {
		t.Fatalf("metrics-overlay.yaml must hold 2 patch documents (Deployment, NetworkPolicy), got %d", len(docs))
	}
	var deployment, policy *unstructured.Unstructured
	for _, doc := range docs {
		switch doc.GetKind() {
		case "Deployment":
			deployment = doc
		case "NetworkPolicy":
			policy = doc
		default:
			t.Errorf("unexpected kind %q in metrics-overlay.yaml", doc.GetKind())
		}
	}
	if deployment == nil || policy == nil {
		t.Fatal("metrics-overlay.yaml must patch the Deployment and the NetworkPolicy")
	}
	containers, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "containers")
	var foundArgs, foundPort bool
	for _, raw := range containers {
		container, _ := raw.(map[string]any)
		args, _, _ := unstructured.NestedStringSlice(container, "args")
		for _, arg := range args {
			if arg == "--metrics-bind-address=:8080" {
				foundArgs = true
			}
		}
		ports, _, _ := unstructured.NestedSlice(container, "ports")
		for _, rawPort := range ports {
			port, _ := rawPort.(map[string]any)
			name, _, _ := unstructured.NestedString(port, "name")
			number, _, _ := unstructured.NestedFieldNoCopy(port, "containerPort")
			if name == "metrics" && fmt.Sprint(number) == "8080" {
				foundPort = true
			}
		}
	}
	if !foundArgs {
		t.Error("metrics-overlay.yaml does not switch --metrics-bind-address=:8080")
	}
	if !foundPort {
		t.Error("metrics-overlay.yaml does not expose containerPort 8080 named metrics")
	}
	ingress, _, _ := unstructured.NestedSlice(policy.Object, "spec", "ingress")
	if len(ingress) != 1 {
		t.Fatalf("metrics-overlay.yaml NetworkPolicy holds %d ingress rules, want 1", len(ingress))
	}
	rule, _ := ingress[0].(map[string]any)
	ports, _, _ := unstructured.NestedSlice(rule, "ports")
	if len(ports) != 1 {
		t.Fatalf("metrics ingress rule holds %d ports, want 1", len(ports))
	}
	port, _ := ports[0].(map[string]any)
	if number, _, _ := unstructured.NestedFieldNoCopy(port, "port"); fmt.Sprint(number) != "8080" {
		t.Errorf("metrics ingress port = %v, want 8080", number)
	}
	from, _, _ := unstructured.NestedSlice(rule, "from")
	if len(from) != 1 {
		t.Fatalf("metrics ingress rule holds %d peers, want 1 namespace selector", len(from))
	}
	if _, found, _ := unstructured.NestedMap(from[0].(map[string]any), "namespaceSelector"); !found {
		t.Error("metrics ingress peer is not a namespaceSelector")
	}
}
