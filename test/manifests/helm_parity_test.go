package manifests

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// The Helm parity tests render charts/kworkerd with a real Helm and assert
// structural parity with config/. They look up HELM_CMD (default "helm",
// split on whitespace so a wrapper such as "wsl -d <distro> -- helm" works;
// a wsl wrapper also translates the Windows chart path to /mnt/<drive>).
// When the found Helm is missing or not v3.x the tests skip cleanly and log
// the exact version, unless HELM_PARITY_REQUIRED=1, which runs them strictly
// (CI pins a SHA-256-verified Helm v3 for exactly this reason).

// helmVersionPattern extracts the major version from `helm version` output.
var helmVersionPattern = regexp.MustCompile(`v([0-9]+)\.[0-9]+\.[0-9]+`)

// helmCmd returns the command prefix that runs Helm, or skips the test when
// no usable Helm is found.
func helmCmd(t *testing.T) []string {
	t.Helper()
	raw := os.Getenv("HELM_CMD")
	if raw == "" {
		raw = "helm"
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		t.Fatalf("HELM_CMD %q holds no command", raw)
	}
	required := os.Getenv("HELM_PARITY_REQUIRED") == "1"
	bin := fields[0]
	if !strings.ContainsAny(bin, `/\`) {
		path, err := exec.LookPath(bin)
		if err != nil {
			if required {
				t.Fatalf("HELM_PARITY_REQUIRED=1 but %q is not on PATH: %v", bin, err)
			}
			t.Skipf("helm %q not found (%v); set HELM_CMD or HELM_PARITY_REQUIRED=1 to require it", bin, err)
		}
		fields[0] = path
	}
	// #nosec G204,G702 -- test invokes the Helm named by HELM_CMD (default helm).
	cmd := exec.Command(fields[0], append(fields[1:], "version", "--short")...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Older or newer Helm without --short: fall back to the full output.
		// #nosec G204,G702 -- test invokes the Helm named by HELM_CMD (default helm).
		cmd = exec.Command(fields[0], append(fields[1:], "version")...)
		out, err = cmd.CombinedOutput()
	}
	version := strings.TrimSpace(string(out))
	m := helmVersionPattern.FindStringSubmatch(version)
	if err != nil || m == nil {
		if required {
			t.Fatalf("HELM_PARITY_REQUIRED=1 but cannot read the Helm version: %v\n%s", err, version)
		}
		t.Skipf("cannot read the Helm version (%v, output %q); skipping (set HELM_PARITY_REQUIRED=1 to run strictly)", err, version)
	}
	if m[1] != "3" && !required {
		t.Skipf("Helm version %q is not v3.x; skipping the parity tests (set HELM_PARITY_REQUIRED=1 to run strictly)", version)
	}
	t.Logf("running the Helm parity tests with %q (HELM_CMD=%q)", version, raw)
	return fields
}

// helmChartDir returns the chart directory, translated to /mnt/<drive> when
// HELM_CMD wraps Helm in wsl (the Go test runs on Windows, Helm inside WSL).
func helmChartDir(t *testing.T, prefix []string) string {
	t.Helper()
	dir := filepath.Join(repoRoot(), "charts", "kworkerd")
	base := strings.ToLower(filepath.Base(prefix[0]))
	if base != "wsl" && base != "wsl.exe" {
		return dir
	}
	vol := filepath.VolumeName(dir)
	if vol == "" {
		return dir
	}
	rest := strings.ReplaceAll(strings.TrimPrefix(dir, vol), `\`, "/")
	return "/mnt/" + strings.ToLower(strings.TrimSuffix(vol, ":")) + rest
}

// helmRun runs Helm with the given arguments and returns the combined output.
func helmRun(t *testing.T, prefix []string, args ...string) ([]byte, error) {
	t.Helper()
	all := append(append([]string{}, prefix[1:]...), args...)
	// #nosec G204,G702 -- test invokes the Helm named by HELM_CMD (default helm).
	cmd := exec.Command(prefix[0], all...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

// helmTemplate renders the chart and fails the test on error.
func helmTemplate(t *testing.T, prefix []string, chartDir string, args ...string) []*unstructured.Unstructured {
	t.Helper()
	all := append([]string{"template", "kw", chartDir}, args...)
	out, err := helmRun(t, prefix, all...)
	if err != nil {
		t.Fatalf("helm template %v: %v\n%s", args, err, out)
	}
	docs, err := envtest.Documents(out)
	if err != nil {
		t.Fatalf("parsing the rendered manifests: %v\n%s", err, out)
	}
	return docs
}

// helmTemplateRaw renders the chart and returns the raw output.
func helmTemplateRaw(t *testing.T, prefix []string, chartDir string, args ...string) []byte {
	t.Helper()
	all := append([]string{"template", "kw", chartDir}, args...)
	out, err := helmRun(t, prefix, all...)
	if err != nil {
		t.Fatalf("helm template %v: %v\n%s", args, err, out)
	}
	return out
}

// helmTemplateFails renders the chart and requires it to fail, returning the
// output that carries the reason.
func helmTemplateFails(t *testing.T, prefix []string, chartDir string, args ...string) []byte {
	t.Helper()
	all := append([]string{"template", "kw", chartDir}, args...)
	out, err := helmRun(t, prefix, all...)
	if err == nil {
		t.Fatalf("helm template %v succeeded, want a failure", args)
	}
	return out
}

// byKind returns the rendered documents of one kind.
func byKind(docs []*unstructured.Unstructured, kind string) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for _, doc := range docs {
		if doc.GetKind() == kind {
			out = append(out, doc)
		}
	}
	return out
}

// oneOfKind returns the single rendered document of a kind.
func oneOfKind(t *testing.T, docs []*unstructured.Unstructured, kind string) *unstructured.Unstructured {
	t.Helper()
	matches := byKind(docs, kind)
	if len(matches) != 1 {
		t.Fatalf("rendered %d %s documents, want exactly 1", len(matches), kind)
	}
	return matches[0]
}

// nestedMap returns a nested map field, failing the test when absent.
func nestedMap(t *testing.T, doc *unstructured.Unstructured, fields ...string) map[string]any {
	t.Helper()
	m, found, err := unstructured.NestedMap(doc.Object, fields...)
	if err != nil || !found {
		t.Fatalf("%s %s: field %v absent or invalid (found=%v, err=%v)", doc.GetKind(), doc.GetName(), fields, found, err)
	}
	return m
}

// nestedSlice returns a nested slice field, failing the test when absent.
func nestedSlice(t *testing.T, doc *unstructured.Unstructured, fields ...string) []any {
	t.Helper()
	s, found, err := unstructured.NestedSlice(doc.Object, fields...)
	if err != nil || !found {
		t.Fatalf("%s %s: field %v absent or invalid (found=%v, err=%v)", doc.GetKind(), doc.GetName(), fields, found, err)
	}
	return s
}

// TestHelmParityDefaultRender asserts that the default render matches config/
// structurally: the ClusterRole, Role, ClusterRoleBinding, RoleBinding,
// ServiceAccount, Deployment (probes, ports, securityContext, resources, env,
// args, topologySpreadConstraints), and PodDisruptionBudget.
func TestHelmParityDefaultRender(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)
	// Render into the controller namespace of config/ so the namespaced
	// objects compare directly.
	docs := helmTemplate(t, prefix, chartDir, "-n", controllerNamespace)

	// ClusterRole and Role: the rules of config/rbac/role.yaml verbatim.
	roleDocs := readRBAC(t, "role.yaml")
	var wantClusterRole, wantRole *unstructured.Unstructured
	for _, doc := range roleDocs {
		switch doc.GetKind() {
		case "ClusterRole":
			wantClusterRole = doc
		case "Role":
			wantRole = doc
		}
	}
	gotClusterRole := oneOfKind(t, docs, "ClusterRole")
	if gotClusterRole.GetName() != wantClusterRole.GetName() {
		t.Errorf("ClusterRole name = %q, want %q", gotClusterRole.GetName(), wantClusterRole.GetName())
	}
	if !reflect.DeepEqual(gotClusterRole.Object["rules"], wantClusterRole.Object["rules"]) {
		t.Errorf("ClusterRole rules drifted from config/rbac/role.yaml")
	}
	gotRole := oneOfKind(t, docs, "Role")
	if gotRole.GetNamespace() != controllerNamespace {
		t.Errorf("Role namespace = %q, want %q", gotRole.GetNamespace(), controllerNamespace)
	}
	if !reflect.DeepEqual(gotRole.Object["rules"], wantRole.Object["rules"]) {
		t.Errorf("Role rules drifted from config/rbac/role.yaml")
	}

	// The bindings: roleRef and subjects of config/rbac/role_bindings.yaml.
	bindingDocs := readRBAC(t, "role_bindings.yaml")
	for _, want := range bindingDocs {
		got := oneOfKind(t, docs, want.GetKind())
		if !reflect.DeepEqual(got.Object["roleRef"], want.Object["roleRef"]) {
			t.Errorf("%s roleRef drifted from config/rbac/role_bindings.yaml", want.GetKind())
		}
		if !reflect.DeepEqual(got.Object["subjects"], want.Object["subjects"]) {
			t.Errorf("%s subjects drifted from config/rbac/role_bindings.yaml", want.GetKind())
		}
		if want.GetKind() == "RoleBinding" && got.GetNamespace() != controllerNamespace {
			t.Errorf("RoleBinding namespace = %q, want %q", got.GetNamespace(), controllerNamespace)
		}
	}

	// ServiceAccount.
	wantSA := readFrom(t, managerDir(), "serviceaccount.yaml")[0]
	gotSA := oneOfKind(t, docs, "ServiceAccount")
	if gotSA.GetName() != wantSA.GetName() || gotSA.GetNamespace() != controllerNamespace {
		t.Errorf("ServiceAccount = %s/%s, want %s/%s", gotSA.GetNamespace(), gotSA.GetName(), controllerNamespace, wantSA.GetName())
	}

	// PodDisruptionBudget.
	wantPDB := readFrom(t, managerDir(), "pdb.yaml")[0]
	gotPDB := oneOfKind(t, docs, "PodDisruptionBudget")
	if !reflect.DeepEqual(gotPDB.Object["spec"], wantPDB.Object["spec"]) {
		t.Errorf("PodDisruptionBudget spec drifted from config/manager/pdb.yaml")
	}

	// Deployment: everything but the image references (config/ carries the
	// :dev placeholders that a release overlay pins; the chart pins by
	// digest from values.yaml) and the quoted scalars (same parsed values).
	want := deploymentOf(t)
	got := oneOfKind(t, docs, "Deployment")
	if got.GetNamespace() != controllerNamespace {
		t.Errorf("Deployment namespace = %q, want %q", got.GetNamespace(), controllerNamespace)
	}
	for _, field := range []string{"replicas", "strategy", "selector"} {
		if !reflect.DeepEqual(nestedMapOrValue(t, got, field), nestedMapOrValue(t, want, field)) {
			t.Errorf("Deployment spec.%s drifted from config/manager/deployment.yaml", field)
		}
	}
	wantTemplate := nestedMap(t, want, "spec", "template")
	gotTemplate := nestedMap(t, got, "spec", "template")
	if !reflect.DeepEqual(gotTemplate["metadata"], wantTemplate["metadata"]) {
		t.Errorf("Deployment pod template metadata drifted from config/manager/deployment.yaml")
	}
	wantSpec := nestedMap(t, want, "spec", "template", "spec")
	gotSpec := nestedMap(t, got, "spec", "template", "spec")
	for _, field := range []string{
		"serviceAccountName", "automountServiceAccountToken", "terminationGracePeriodSeconds",
		"topologySpreadConstraints", "securityContext",
	} {
		if !reflect.DeepEqual(gotSpec[field], wantSpec[field]) {
			t.Errorf("Deployment pod spec.%s drifted from config/manager/deployment.yaml", field)
		}
	}
	wantContainer, _ := container(t, want)
	gotContainer, gotEnv := container(t, got)
	for _, field := range []string{
		"name", "imagePullPolicy", "args", "ports", "readinessProbe", "livenessProbe",
		"resources", "securityContext",
	} {
		if !reflect.DeepEqual(gotContainer[field], wantContainer[field]) {
			t.Errorf("Deployment container.%s drifted from config/manager/deployment.yaml:\n got: %v\nwant: %v", field, gotContainer[field], wantContainer[field])
		}
	}
	// The image and the image env vars are digest-pinned from values.yaml.
	image, _ := gotContainer["image"].(string)
	if !regexp.MustCompile(`^ghcr\.io/av-elier/kworkerd-manager@sha256:[0-9a-f]{64}$`).MatchString(image) {
		t.Errorf("Deployment image = %q, want a digest-pinned kworkerd-manager", image)
	}
	if got := gotEnv["WORKERD_IMAGE"]; !regexp.MustCompile(`^docker\.io/cloudflare/workerd@sha256:[0-9a-f]{64}$`).MatchString(got) {
		t.Errorf("WORKERD_IMAGE = %q, want a digest-pinned workerd", got)
	}
	if got := gotEnv["STAGER_IMAGE"]; !regexp.MustCompile(`^ghcr\.io/av-elier/kworkerd-stager@sha256:[0-9a-f]{64}$`).MatchString(got) {
		t.Errorf("STAGER_IMAGE = %q, want a digest-pinned kworkerd-stager", got)
	}
	if _, ok := gotEnv["SYSTEM_NAMESPACE"]; ok {
		t.Errorf("SYSTEM_NAMESPACE must come from the downward API, not a literal value")
	}
	// The default render carries no NetworkPolicy, no monitoring objects, no
	// security policies, and no Namespace (namespace.create is false).
	for _, kind := range []string{"NetworkPolicy", "Service", "ServiceMonitor", "PrometheusRule", "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding", "Namespace"} {
		if n := len(byKind(docs, kind)); n != 0 {
			t.Errorf("default render holds %d %s documents, want 0 (opt-in)", n, kind)
		}
	}
}

// nestedMapOrValue returns a top-level spec field of a document as-is.
func nestedMapOrValue(t *testing.T, doc *unstructured.Unstructured, field string) any {
	t.Helper()
	spec := nestedMap(t, doc, "spec")
	v, ok := spec[field]
	if !ok {
		t.Fatalf("%s %s: spec.%s absent", doc.GetKind(), doc.GetName(), field)
	}
	return v
}

// TestHelmParitySmallCluster asserts the small-cluster profile: one replica,
// no PodDisruptionBudget, and unbounded non-halting fleet rollouts.
func TestHelmParitySmallCluster(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)
	docs := helmTemplate(t, prefix, chartDir, "-n", "kw-small", "-f", chartDir+"/values-small-cluster.yaml")
	if n := len(byKind(docs, "PodDisruptionBudget")); n != 0 {
		t.Errorf("small-cluster render holds %d PodDisruptionBudget documents, want 0", n)
	}
	dep := oneOfKind(t, docs, "Deployment")
	// A rendered document holds float64 numbers: compare the printed form.
	if replicas := nestedMapOrValue(t, dep, "replicas"); fmt.Sprint(replicas) != "1" {
		t.Errorf("small-cluster replicas = %v, want 1", replicas)
	}
	c, _ := container(t, dep)
	args, _ := c["args"].([]any)
	for _, a := range args {
		s := fmt.Sprintf("%v", a)
		if strings.HasPrefix(s, "--max-concurrent-fleet-rollouts=") && s != "--max-concurrent-fleet-rollouts=0" {
			t.Errorf("small-cluster args hold %q, want the flag absent or 0", s)
		}
		if strings.HasPrefix(s, "--halt-rollout-on-degraded") {
			t.Errorf("small-cluster args hold %q, want the flag absent (false)", s)
		}
	}
}

// TestHelmParityHA asserts the HA profile with a custom release namespace and
// ServiceAccount: two replicas, the PodDisruptionBudget, bounded halting fleet
// rollouts, and the v1 ValidatingAdmissionPolicy + Binding with the templated
// controller identity.
func TestHelmParityHA(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)
	docs := helmTemplate(t, prefix, chartDir,
		"-n", "custom-ns",
		"-f", chartDir+"/values-ha.yaml",
		"--set", "serviceAccount.name=custom-sa",
	)
	dep := oneOfKind(t, docs, "Deployment")
	if replicas := nestedMapOrValue(t, dep, "replicas"); fmt.Sprint(replicas) != "2" {
		t.Errorf("HA replicas = %v, want 2", replicas)
	}
	if got := nestedMap(t, dep, "spec", "template", "spec")["serviceAccountName"]; got != "custom-sa" {
		t.Errorf("HA serviceAccountName = %v, want custom-sa", got)
	}
	if n := len(byKind(docs, "PodDisruptionBudget")); n != 1 {
		t.Errorf("HA render holds %d PodDisruptionBudget documents, want 1", n)
	}
	c, _ := container(t, dep)
	args, _ := c["args"].([]any)
	var joined string
	for _, a := range args {
		joined += fmt.Sprintf("%v", a) + "\n"
	}
	for _, want := range []string{"--max-concurrent-fleet-rollouts=5", "--halt-rollout-on-degraded=true"} {
		if !strings.Contains(joined, want) {
			t.Errorf("HA args miss %q:\n%s", want, joined)
		}
	}
	// The bindings and the ServiceAccount carry the custom identity.
	sa := oneOfKind(t, docs, "ServiceAccount")
	if sa.GetName() != "custom-sa" || sa.GetNamespace() != "custom-ns" {
		t.Errorf("HA ServiceAccount = %s/%s, want custom-ns/custom-sa", sa.GetNamespace(), sa.GetName())
	}
	for _, kind := range []string{"ClusterRoleBinding", "RoleBinding"} {
		binding := oneOfKind(t, docs, kind)
		subjects := nestedSlice(t, binding, "subjects")
		subject := subjects[0].(map[string]any)
		if subject["name"] != "custom-sa" || subject["namespace"] != "custom-ns" {
			t.Errorf("HA %s subject = %v/%v, want custom-ns/custom-sa", kind, subject["namespace"], subject["name"])
		}
	}
	// The ValidatingAdmissionPolicy and its Binding, with the templated
	// controller identity in matchConditions.
	vap := oneOfKind(t, docs, "ValidatingAdmissionPolicy")
	if vap.GetAPIVersion() != "admissionregistration.k8s.io/v1" {
		t.Errorf("HA ValidatingAdmissionPolicy apiVersion = %q, want admissionregistration.k8s.io/v1", vap.GetAPIVersion())
	}
	if vap.GetName() != "kworkerd-controller-immutable-spec" {
		t.Errorf("HA ValidatingAdmissionPolicy name = %q", vap.GetName())
	}
	conditions := nestedSlice(t, vap, "spec", "matchConditions")
	found := false
	for _, cond := range conditions {
		expression, _ := cond.(map[string]any)["expression"].(string)
		if strings.Contains(expression, "system:serviceaccount:custom-ns:custom-sa") {
			found = true
		}
	}
	if !found {
		t.Errorf("HA ValidatingAdmissionPolicy matchConditions miss the templated identity system:serviceaccount:custom-ns:custom-sa: %v", conditions)
	}
	binding := oneOfKind(t, docs, "ValidatingAdmissionPolicyBinding")
	if got := nestedMap(t, binding, "spec")["policyName"]; got != "kworkerd-controller-immutable-spec" {
		t.Errorf("HA ValidatingAdmissionPolicyBinding policyName = %v", got)
	}
	if !reflect.DeepEqual(nestedMap(t, binding, "spec")["validationActions"], []any{"Deny"}) {
		t.Errorf("HA ValidatingAdmissionPolicyBinding validationActions = %v, want [Deny]",
			nestedMap(t, binding, "spec")["validationActions"])
	}
}

// TestHelmParityMonitoringGate asserts the fail-closed metrics gate: enabling
// the metrics Service requires the NetworkPolicy + Prometheus namespace or the
// explicit unrestricted opt-in, and the gated render admits TCP 8080 strictly
// from the Prometheus namespace.
func TestHelmParityMonitoringGate(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)

	// Without the gate the render must fail and name the reason.
	out := helmTemplateFails(t, prefix, chartDir, "-n", "ns", "--set", "monitoring.service.enabled=true")
	if !strings.Contains(string(out), "monitoring.service.enabled") {
		t.Errorf("the monitoring gate failure does not name the flag:\n%s", out)
	}

	// The explicit unrestricted opt-in renders.
	docs := helmTemplate(t, prefix, chartDir, "-n", "ns",
		"--set", "monitoring.service.enabled=true",
		"--set", "monitoring.allowUnrestrictedPlaintextMetrics=true",
	)
	oneOfKind(t, docs, "Service")
	dep := oneOfKind(t, docs, "Deployment")
	c, _ := container(t, dep)
	args, _ := c["args"].([]any)
	if !argsContain(args, "--metrics-bind-address=:8080") {
		t.Errorf("unrestricted monitoring args miss --metrics-bind-address=:8080: %v", args)
	}

	// The NetworkPolicy gate renders the metrics Service and admits TCP 8080
	// strictly from the Prometheus namespace.
	docs = helmTemplate(t, prefix, chartDir, "-n", "ns",
		"--set", "monitoring.service.enabled=true",
		"--set", "networkPolicy.enabled=true",
		"--set", "networkPolicy.apiCidrs[0]=10.96.0.1/32",
		"--set", "monitoring.networkPolicy.prometheusNamespace=monitoring",
	)
	oneOfKind(t, docs, "Service")
	np := oneOfKind(t, docs, "NetworkPolicy")
	ingress := nestedSlice(t, np, "spec", "ingress")
	if len(ingress) != 1 {
		t.Fatalf("gated NetworkPolicy holds %d ingress rules, want 1", len(ingress))
	}
	rule := ingress[0].(map[string]any)
	from := rule["from"].([]any)
	if len(from) != 1 {
		t.Fatalf("gated ingress rule holds %d from entries, want 1", len(from))
	}
	peer := from[0].(map[string]any)
	nsSel := nestedMap(t, &unstructured.Unstructured{Object: peer}, "namespaceSelector", "matchLabels")
	if nsSel["kubernetes.io/metadata.name"] != "monitoring" {
		t.Errorf("gated ingress namespaceSelector = %v, want monitoring", nsSel)
	}
	if _, ok := peer["podSelector"]; ok {
		t.Errorf("gated ingress holds a podSelector without prometheusPodSelector: %v", peer)
	}
	ports := rule["ports"].([]any)
	if len(ports) != 1 {
		t.Fatalf("gated ingress rule holds %d ports, want 1", len(ports))
	}
	port := ports[0].(map[string]any)
	if port["protocol"] != "TCP" || fmt.Sprint(port["port"]) != "8080" {
		t.Errorf("gated ingress port = %v, want TCP 8080", port)
	}
	// The egress lockdown of the base stays untouched.
	egress := nestedSlice(t, np, "spec", "egress")
	if len(egress) != 3 {
		t.Errorf("gated NetworkPolicy holds %d egress rules, want 3 (API, DNS, IPv4 public)", len(egress))
	}
}

// argsContain reports whether the args list holds the exact entry.
func argsContain(args []any, want string) bool {
	for _, a := range args {
		if fmt.Sprintf("%v", a) == want {
			return true
		}
	}
	return false
}

// TestHelmParityNetworkPolicyDualStack asserts the dual-stack render: the API
// rule names every apiCidrs entry, and any IPv6 CIDR appends the IPv6 public
// egress rule of hack/render-install.sh. It also asserts the template refuses
// the CIDRs render-install.sh refuses.
func TestHelmParityNetworkPolicyDualStack(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)
	docs := helmTemplate(t, prefix, chartDir, "-n", "ns",
		"--set", "networkPolicy.enabled=true",
		"--set", "networkPolicy.apiCidrs[0]=10.96.0.1/32",
		"--set", "networkPolicy.apiCidrs[1]=fd00:10:96::1/128",
	)
	np := oneOfKind(t, docs, "NetworkPolicy")
	egress := nestedSlice(t, np, "spec", "egress")
	if len(egress) != 4 {
		t.Fatalf("dual-stack NetworkPolicy holds %d egress rules, want 4 (API, DNS, IPv4 public, IPv6 public)", len(egress))
	}
	// The API rule: one ipBlock per CIDR, TCP 443 and 6443.
	apiRule := egress[0].(map[string]any)
	to := apiRule["to"].([]any)
	if len(to) != 2 {
		t.Fatalf("API rule holds %d to entries, want 2", len(to))
	}
	for i, want := range []string{"10.96.0.1/32", "fd00:10:96::1/128"} {
		ipBlock := nestedMap(t, &unstructured.Unstructured{Object: to[i].(map[string]any)}, "ipBlock")
		if ipBlock["cidr"] != want {
			t.Errorf("API rule to[%d] cidr = %v, want %q", i, ipBlock["cidr"], want)
		}
	}
	ports := apiRule["ports"].([]any)
	if len(ports) != 2 {
		t.Fatalf("API rule holds %d ports, want 2 (443, 6443)", len(ports))
	}
	// The IPv6 public rule: ::/0 with the except blocks of render-install.sh.
	v6Rule := egress[3].(map[string]any)
	v6To := v6Rule["to"].([]any)
	ipBlock := nestedMap(t, &unstructured.Unstructured{Object: v6To[0].(map[string]any)}, "ipBlock")
	if ipBlock["cidr"] != "::/0" {
		t.Errorf("IPv6 public rule cidr = %v, want ::/0", ipBlock["cidr"])
	}
	wantExcept := []any{"::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48"}
	if !reflect.DeepEqual(ipBlock["except"], wantExcept) {
		t.Errorf("IPv6 public rule except = %v, want %v", ipBlock["except"], wantExcept)
	}
	v6Ports := v6Rule["ports"].([]any)
	if len(v6Ports) != 1 || fmt.Sprint(v6Ports[0].(map[string]any)["port"]) != "443" {
		t.Errorf("IPv6 public rule ports = %v, want TCP 443", v6Ports)
	}
	// An IPv4-only render carries no IPv6 public rule.
	docs = helmTemplate(t, prefix, chartDir, "-n", "ns",
		"--set", "networkPolicy.enabled=true",
		"--set", "networkPolicy.apiCidrs[0]=10.96.0.1/32",
	)
	np = oneOfKind(t, docs, "NetworkPolicy")
	if n := len(nestedSlice(t, np, "spec", "egress")); n != 3 {
		t.Errorf("IPv4-only NetworkPolicy holds %d egress rules, want 3", n)
	}

	// The CIDRs render-install.sh refuses must fail the render.
	for _, cidr := range []string{"0.0.0.0/0", "::/0", "192.0.2.0/24", "::/128", "10.96.0.1/24", "fd00::1/32"} {
		out := helmTemplateFails(t, prefix, chartDir, "-n", "ns",
			"--set", "networkPolicy.enabled=true",
			"--set", "networkPolicy.apiCidrs[0]="+cidr,
		)
		if !strings.Contains(string(out), "apiCidrs") {
			t.Errorf("CIDR %q failure does not name apiCidrs:\n%s", cidr, out)
		}
	}
	// Enabling the policy without CIDRs, and CIDRs without the policy, fail.
	helmTemplateFails(t, prefix, chartDir, "-n", "ns", "--set", "networkPolicy.enabled=true")
	helmTemplateFails(t, prefix, chartDir, "-n", "ns", "--set", "networkPolicy.apiCidrs[0]=10.96.0.1/32")
}

// TestHelmParityWorkerdImageChannels asserts the deterministic sorted render
// of --workerd-image-channels regardless of the input key order, and the
// refusal of a stable entry that conflicts with image.workerd.
func TestHelmParityWorkerdImageChannels(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)
	refA := "docker.io/cloudflare/workerd@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	refB := "docker.io/cloudflare/workerd@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	render := func(pairs ...string) string {
		args := []string{"-n", "ns"}
		for _, p := range pairs {
			args = append(args, "--set-string", p)
		}
		docs := helmTemplate(t, prefix, chartDir, args...)
		dep := oneOfKind(t, docs, "Deployment")
		c, _ := container(t, dep)
		list, _ := c["args"].([]any)
		for _, a := range list {
			s := fmt.Sprintf("%v", a)
			if strings.HasPrefix(s, "--workerd-image-channels=") {
				return s
			}
		}
		t.Fatalf("args hold no --workerd-image-channels flag: %v", list)
		return ""
	}
	first := render("workerdImageChannels.zeta="+refA, "workerdImageChannels.alpha="+refB)
	second := render("workerdImageChannels.alpha="+refB, "workerdImageChannels.zeta="+refA)
	if first != second {
		t.Errorf("the channels flag depends on the input key order:\n%q\n%q", first, second)
	}
	want := "--workerd-image-channels=alpha=" + refB + ",zeta=" + refA
	if first != want {
		t.Errorf("channels flag = %q, want %q (keys sorted)", first, want)
	}
	// A stable entry that conflicts with image.workerd is refused.
	out := helmTemplateFails(t, prefix, chartDir, "-n", "ns",
		"--set-string", "workerdImageChannels.stable="+refA,
	)
	if !strings.Contains(string(out), "stable") {
		t.Errorf("the stable conflict failure does not name the channel:\n%s", out)
	}
}

// TestHelmParityCRDs asserts the CRD toggles and the byte parity of the
// rendered CRDs with api/kworkerd.io/v1alpha1/ after stripping the keep
// annotation and the Helm document separators.
func TestHelmParityCRDs(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)

	// Default: both CRDs render with the keep annotation.
	docs := helmTemplate(t, prefix, chartDir, "-n", "ns")
	crds := byKind(docs, "CustomResourceDefinition")
	if len(crds) != 2 {
		t.Fatalf("default render holds %d CRDs, want 2", len(crds))
	}
	for _, crd := range crds {
		annotations := nestedMap(t, crd, "metadata", "annotations")
		if annotations["helm.sh/resource-policy"] != "keep" {
			t.Errorf("CRD %s misses the keep annotation: %v", crd.GetName(), annotations)
		}
	}

	// crds.keep=false drops the annotation; crds.install=false drops the CRDs.
	docs = helmTemplate(t, prefix, chartDir, "-n", "ns", "--set", "crds.keep=false")
	for _, crd := range byKind(docs, "CustomResourceDefinition") {
		annotations := nestedMap(t, crd, "metadata", "annotations")
		if _, ok := annotations["helm.sh/resource-policy"]; ok {
			t.Errorf("CRD %s keeps the keep annotation with crds.keep=false", crd.GetName())
		}
	}
	docs = helmTemplate(t, prefix, chartDir, "-n", "ns", "--set", "crds.install=false")
	if n := len(byKind(docs, "CustomResourceDefinition")); n != 0 {
		t.Errorf("crds.install=false renders %d CRDs, want 0", n)
	}

	// Byte parity: the rendered CRD, minus the keep annotation line, the
	// Helm source comments, and the document separators, equals the generated
	// file of api/kworkerd.io/v1alpha1/.
	for _, name := range []string{"kworkerd.io_clusterstores.yaml", "kworkerd.io_workers.yaml"} {
		out := helmTemplateRaw(t, prefix, chartDir, "-n", "ns",
			"--show-only", "templates/crds/"+name,
		)
		got := normalizeCRD(string(out))
		// #nosec G304 -- test reads the generated CRD from the repository.
		raw, err := os.ReadFile(filepath.Join(repoRoot(), "api", "kworkerd.io", "v1alpha1", name))
		if err != nil {
			t.Fatal(err)
		}
		want := normalizeCRD(string(raw))
		if got != want {
			t.Errorf("rendered %s drifts from api/kworkerd.io/v1alpha1/%s", name, name)
		}
	}
}

// normalizeCRD strips the lines a Helm render adds around a synced CRD (the
// source comments, the document separators, the keep annotation, and blank
// lines) so the remainder compares byte-for-byte with the generated file.
func normalizeCRD(s string) string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "---" || strings.HasPrefix(trimmed, "# Source:") {
			continue
		}
		if strings.Contains(line, "helm.sh/resource-policy") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// TestHelmParitySchemaRejection asserts the closed values.schema.json rejects
// the escape hatches and the out-of-range or mutable values.
func TestHelmParitySchemaRejection(t *testing.T) {
	prefix := helmCmd(t)
	chartDir := helmChartDir(t, prefix)
	cases := []struct {
		name string
		set  string
	}{
		{"extraArgs", "extraArgs.foo=bar"},
		{"mutable image tag in repository", "image.manager.repository=ghcr.io/av-elier/kworkerd-manager:latest"},
		{"mutable image tag as digest", "image.manager.digest=latest"},
		{"invalid CIDR shape", "networkPolicy.apiCidrs[0]=999.1.1.1/24"},
		{"workerConcurrency above 64", "workerConcurrency=65"},
		{"maxConcurrentFleetRollouts above 1000", "maxConcurrentFleetRollouts=1001"},
		{"disabling runAsNonRoot", "podSecurityContext.runAsNonRoot=false"},
		{"disabling allowPrivilegeEscalation", "securityContext.allowPrivilegeEscalation=true"},
		{"unknown log level", "logLevel=verbose"},
		{"auto VAP apiVersion", "security.validatingAdmissionPolicy.apiVersion=auto"},
		{"unknown top-level key", "terraform=true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := helmTemplateFails(t, prefix, chartDir, "-n", "ns", "--set", tc.set)
			if !strings.Contains(string(out), "schema") {
				t.Errorf("rejection of %q is not a schema violation:\n%s", tc.set, out)
			}
		})
	}
}
