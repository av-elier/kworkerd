// Package manifests checks the kustomize bases of the repository against a
// real API server: the objects are read as the files hold them, without
// kustomize, and the test substitutes what an overlay would set.
package manifests

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// managerDir is config/manager, found from this file's location.
func managerDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "config", "manager"))
}

// networkPolicyDir is config/networkpolicy, the sibling base that holds the
// manager NetworkPolicy OUTSIDE the default config/ composition: its
// API-server block is the RFC 5737 placeholder, so the default install
// omits the policy and an overlay that wants it names this directory.
func networkPolicyDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "config", "networkpolicy"))
}

func read(t *testing.T, name string) []*unstructured.Unstructured {
	return readFrom(t, managerDir(), name)
}

func readFrom(t *testing.T, dir, name string) []*unstructured.Unstructured {
	t.Helper()
	// #nosec G304 -- test reads repository manifest file from fixed config dirs.
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	docs, err := envtest.Documents(data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return docs
}

// deploymentOf returns the Deployment of the base.
func deploymentOf(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	for _, doc := range read(t, "deployment.yaml") {
		if doc.GetKind() == "Deployment" {
			return doc
		}
	}
	t.Fatal("the base holds no Deployment")
	return nil
}

// TestManagerBaseObjects checks that the base holds the five objects of the
// plan and that the Deployment has the posture the plan names.
func TestManagerBaseObjects(t *testing.T) {
	kinds := map[string]int{}
	deployment := deploymentOf(t)
	for _, file := range []string{"namespace.yaml", "serviceaccount.yaml", "deployment.yaml", "pdb.yaml"} {
		for _, doc := range read(t, file) {
			kinds[doc.GetKind()]++
			if !strings.HasPrefix(doc.GetName(), "kworkerd-") {
				t.Errorf("%s: %s %s is not named kworkerd-*", file, doc.GetKind(), doc.GetName())
			}
			if doc.GetKind() != "Namespace" && doc.GetNamespace() != "kworkerd-controller" {
				t.Errorf("%s: %s %s lives in %q, want kworkerd-controller", file, doc.GetKind(), doc.GetName(), doc.GetNamespace())
			}
		}
	}
	// The manager base deliberately holds NO NetworkPolicy: the policy
	// lives in the sibling config/networkpolicy base, so the default
	// config/ composition omits it and installs cleanly.
	managerFiles, err := filepath.Glob(filepath.Join(managerDir(), "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range managerFiles {
		if filepath.Base(path) == "kustomization.yaml" {
			continue
		}
		for _, doc := range readFrom(t, managerDir(), filepath.Base(path)) {
			if doc.GetKind() == "NetworkPolicy" {
				t.Errorf("config/manager holds NetworkPolicy %s; want it only in config/networkpolicy", doc.GetName())
			}
		}
	}
	for _, doc := range read(t, "namespace.yaml") {
		if doc.GetName() == "kworkerd-controller" {
			for _, mode := range []string{"enforce", "audit", "warn"} {
				if doc.GetLabels()["pod-security.kubernetes.io/"+mode] != "restricted" {
					t.Errorf("the namespace of the controller does not %s the restricted profile", mode)
				}
			}
		}
		if doc.GetName() != "kworkerd-system" && doc.GetName() != "kworkerd-controller" {
			t.Errorf("the base creates a namespace %q", doc.GetName())
		}
	}
	for kind, want := range map[string]int{"Namespace": 2, "ServiceAccount": 1, "Deployment": 1, "PodDisruptionBudget": 1, "NetworkPolicy": 0} {
		if kinds[kind] != want {
			t.Errorf("the base holds %d objects of kind %s, want %d", kinds[kind], kind, want)
		}
	}
	if got, _, _ := unstructured.NestedString(deployment.Object, "spec", "strategy", "type"); got != "RollingUpdate" {
		t.Errorf("spec.strategy.type is %q, want RollingUpdate", got)
	}
	// maxUnavailable: 0 with a leader-gated readiness would deadlock the
	// rollout; the probe is a plain ping, so the standby is Ready too.
	if got, _, _ := unstructured.NestedFieldNoCopy(deployment.Object, "spec", "strategy", "rollingUpdate", "maxSurge"); fmt.Sprint(got) != "1" {
		t.Errorf("spec.strategy.rollingUpdate.maxSurge is %v, want 1", got)
	}
	if got, _, _ := unstructured.NestedFieldNoCopy(deployment.Object, "spec", "strategy", "rollingUpdate", "maxUnavailable"); fmt.Sprint(got) != "0" {
		t.Errorf("spec.strategy.rollingUpdate.maxUnavailable is %v, want 0", got)
	}
	// A YAML document holds int values, not int64: compare the printed form.
	if replicas, _, _ := unstructured.NestedFieldNoCopy(deployment.Object, "spec", "replicas"); fmt.Sprint(replicas) != "2" {
		t.Errorf("spec.replicas is %v, want 2", replicas)
	}
	// The two replicas spread across hosts when the scheduler can.
	constraints, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "topologySpreadConstraints")
	if len(constraints) != 1 {
		t.Fatalf("topologySpreadConstraints has %d entries, want 1", len(constraints))
	}
	constraint, ok := constraints[0].(map[string]any)
	if !ok {
		t.Fatalf("topologySpreadConstraints[0] is %T, want a mapping", constraints[0])
	}
	if got, _, _ := unstructured.NestedFieldNoCopy(constraint, "maxSkew"); fmt.Sprint(got) != "1" {
		t.Errorf("topologySpreadConstraints maxSkew is %v, want 1", got)
	}
	if got, _, _ := unstructured.NestedString(constraint, "topologyKey"); got != "kubernetes.io/hostname" {
		t.Errorf("topologySpreadConstraints topologyKey is %q, want kubernetes.io/hostname", got)
	}
	if got, _, _ := unstructured.NestedString(constraint, "whenUnsatisfiable"); got != "ScheduleAnyway" {
		t.Errorf("topologySpreadConstraints whenUnsatisfiable is %q, want ScheduleAnyway", got)
	}
	selector, _, _ := unstructured.NestedStringMap(deployment.Object, "spec", "selector", "matchLabels")
	spreadSelector, _, _ := unstructured.NestedStringMap(constraint, "labelSelector", "matchLabels")
	if labels(spreadSelector) != labels(selector) {
		t.Errorf("topologySpreadConstraints selects %v, the Deployment selects %v", spreadSelector, selector)
	}
	if automount, _, _ := unstructured.NestedBool(deployment.Object, "spec", "template", "spec", "automountServiceAccountToken"); !automount {
		t.Error("the Deployment does not keep its service-account token")
	}
	container, _ := container(t, deployment)
	args, _, _ := unstructured.NestedStringSlice(container, "args")
	joined := strings.Join(args, "\n")
	if !strings.Contains(joined, "--system-namespace=$(SYSTEM_NAMESPACE)") {
		t.Errorf("the manager is not given its namespace from the environment: %q", args)
	}
	fieldPath := ""
	for _, item := range container["env"].([]any) {
		entry := item.(map[string]any)
		if entry["name"] == "SYSTEM_NAMESPACE" {
			fieldPath, _, _ = unstructured.NestedString(entry, "valueFrom", "fieldRef", "fieldPath")
		}
	}
	if fieldPath != "metadata.namespace" {
		t.Errorf("SYSTEM_NAMESPACE comes from %q, want metadata.namespace", fieldPath)
	}
	if !strings.Contains(joined, "--metrics-bind-address=127.0.0.1:8080") {
		t.Errorf("the metrics endpoint is not bound to the loopback interface: %q", args)
	}
	for _, probe := range []string{"readinessProbe", "livenessProbe"} {
		path, _, _ := unstructured.NestedString(container, probe, "httpGet", "path")
		port, _, _ := unstructured.NestedString(container, probe, "httpGet", "port")
		want := "/healthz"
		if probe == "readinessProbe" {
			want = "/readyz"
		}
		if path != want || port != "health" {
			t.Errorf("%s probes %s on port %q, want %s on port health", probe, path, port, want)
		}
	}
}

// images returns the container of the Deployment and the values of its
// environment, by name.
func container(t *testing.T, deployment *unstructured.Unstructured) (map[string]any, map[string]string) {
	t.Helper()
	containers, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "containers")
	if len(containers) != 1 {
		t.Fatalf("the Deployment holds %d containers, want 1", len(containers))
	}
	c := containers[0].(map[string]any)
	env := map[string]string{}
	for _, item := range c["env"].([]any) {
		entry := item.(map[string]any)
		if value, ok := entry["value"].(string); ok {
			env[entry["name"].(string)] = value
		}
	}
	return c, env
}

func environment(t *testing.T, c map[string]any, name string) string {
	t.Helper()
	for _, item := range c["env"].([]any) {
		entry := item.(map[string]any)
		if entry["name"] == name {
			value, _ := entry["value"].(string)
			return value
		}
	}
	t.Fatalf("the container has no environment variable %q", name)
	return ""
}

// TestManagerBaseImagesAreNotPinned checks that the base alone cannot
// start: the manager refuses both images of the base.
func TestManagerBaseImagesAreNotPinned(t *testing.T) {
	deployment := deploymentOf(t)
	c, _ := container(t, deployment)
	args, _, _ := unstructured.NestedStringSlice(c, "args")
	joined := strings.Join(args, "\n")
	if !strings.Contains(joined, "--workerd-image=$(WORKERD_IMAGE)") || !strings.Contains(joined, "--stager-image=$(STAGER_IMAGE)") {
		t.Errorf("the images are not read from the environment: %q", args)
	}
	for _, name := range []string{"WORKERD_IMAGE", "STAGER_IMAGE"} {
		if value := environment(t, c, name); manager.ValidateImageReference(value) == nil {
			t.Errorf("the base alone is accepted by the manager: %s=%q", name, value)
		}
	}
}

// TestManagerOverlayPinsTheImages renders a release overlay with kubectl
// kustomize and checks that the manager accepts every image it holds:
// the manager image through `images`, the other two through the
// environment patch that kustomization.yaml documents.
func TestManagerOverlayPinsTheImages(t *testing.T) {
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl is not installed; kustomize cannot render the overlay")
	}
	root := filepath.Clean(filepath.Join(managerDir(), "..", ".."))
	dir, err := os.MkdirTemp(root, ".kustomize-overlay-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	digest := strings.Repeat("a", 64)
	// The overlay sits on the root base, which composes the manager and
	// its RBAC.
	overlay := fmt.Sprintf(`resources:
  - ../config
images:
  - name: ghcr.io/av-elier/kworkerd-manager
    newTag: v0.1.0
    digest: sha256:%[1]s
patches:
  - patch: |-
      apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: kworkerd-controller
        namespace: kworkerd-controller
      spec:
        template:
          spec:
            containers:
              - name: manager
                env:
                  - name: WORKERD_IMAGE
                    value: ghcr.io/av-elier/workerd@sha256:%[1]s
                  - name: STAGER_IMAGE
                    value: ghcr.io/av-elier/kworkerd-stager@sha256:%[1]s
`, digest)
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(overlay), 0o600); err != nil {
		t.Fatal(err)
	}
	// #nosec G204 -- test invokes resolved kubectl binary against t.TempDir() overlay.
	rendered, err := exec.Command(kubectl, "kustomize", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl kustomize: %v\n%s", err, rendered)
	}
	docs, err := envtest.Documents(rendered)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	var deployment *unstructured.Unstructured
	for _, doc := range docs {
		kinds[doc.GetKind()]++
		if doc.GetKind() == "Deployment" {
			deployment = doc
		}
	}
	for kind, want := range map[string]int{
		"Namespace": 2, "ServiceAccount": 1, "Deployment": 1, "PodDisruptionBudget": 1, "NetworkPolicy": 0,
		"ClusterRole": 1, "Role": 1, "ClusterRoleBinding": 1, "RoleBinding": 1,
	} {
		if kinds[kind] != want {
			t.Errorf("the overlay renders %d objects of kind %s, want %d", kinds[kind], kind, want)
		}
	}
	if deployment == nil {
		t.Fatal("the overlay renders no Deployment")
	}
	c, _ := container(t, deployment)
	if err := manager.ValidateImageReference(c["image"].(string)); err != nil {
		t.Errorf("the manager image %q is not pinned: %v", c["image"], err)
	}
	for _, name := range []string{"WORKERD_IMAGE", "STAGER_IMAGE"} {
		value := environment(t, c, name)
		if err := manager.ValidateImageReference(value); err != nil {
			t.Errorf("%s=%q is not pinned: %v", name, value, err)
		}
		if !strings.Contains(value, "@sha256:"+digest) {
			t.Errorf("%s=%q does not hold the digest of the overlay", name, value)
		}
	}
}

// TestManagerPodIsAcceptedUnderRestricted checks that a namespace that
// enforces the restricted profile accepts a Pod built from the template of
// the Deployment, and refuses a Pod that violates the profile.
func TestManagerPodIsAcceptedUnderRestricted(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	namespaces := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"})
	namespace, err := namespaces.Get(t.Context(), ns, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	namespace.SetLabels(map[string]string{"pod-security.kubernetes.io/enforce": "restricted"})
	if _, err := namespaces.Update(t.Context(), namespace, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, doc := range read(t, "serviceaccount.yaml") {
		doc.SetNamespace(ns)
		resource, err := h.ResourceFor(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resource.Create(t.Context(), doc, metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating the ServiceAccount: %v", err)
		}
	}
	var template map[string]any
	for _, doc := range read(t, "deployment.yaml") {
		if doc.GetKind() == "Deployment" {
			template, _, _ = unstructured.NestedMap(doc.Object, "spec", "template")
		}
	}
	// pod returns a Pod from the template of the Deployment.
	pod := func(name string) *unstructured.Unstructured {
		spec, _, _ := unstructured.NestedMap(template, "spec")
		p := &unstructured.Unstructured{}
		p.SetAPIVersion("v1")
		p.SetKind("Pod")
		p.SetName(name)
		p.SetNamespace(ns)
		p.Object["spec"] = deepCopy(spec)
		return p
	}
	pods := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "pods"}).Namespace(ns)
	if _, err := pods.Create(t.Context(), pod("manager-7d9f"), metav1.CreateOptions{}); err != nil {
		t.Errorf("the namespace that enforces restricted refused the manager Pod: %v", err)
	}
	// The same Pod with a privileged container is refused: the label is
	// what admits the manager Pod, not a permissive API server.
	violating := pod("violating")
	containers, _, _ := unstructured.NestedSlice(violating.Object, "spec", "containers")
	containers[0].(map[string]any)["securityContext"] = map[string]any{"privileged": true}
	if err := unstructured.SetNestedField(violating.Object, containers, "spec", "containers"); err != nil {
		t.Fatal(err)
	}
	if _, err := pods.Create(t.Context(), violating, metav1.CreateOptions{}); err == nil || !strings.Contains(err.Error(), "restricted") {
		t.Errorf("the namespace that enforces restricted accepted a privileged Pod: %v", err)
	}
}

// TestManagerPodDisruptionBudget checks that the base holds a
// PodDisruptionBudget that keeps one manager pod up during voluntary
// disruptions and selects the pods of the Deployment, and that an API
// server accepts it.
func TestManagerPodDisruptionBudget(t *testing.T) {
	deployment := deploymentOf(t)
	selector, _, _ := unstructured.NestedStringMap(deployment.Object, "spec", "selector", "matchLabels")
	var pdb *unstructured.Unstructured
	for _, doc := range read(t, "pdb.yaml") {
		if doc.GetKind() == "PodDisruptionBudget" {
			pdb = doc
		}
	}
	if pdb == nil {
		t.Fatal("the base holds no PodDisruptionBudget")
	}
	if pdb.GetName() != "kworkerd-controller" || pdb.GetNamespace() != "kworkerd-controller" {
		t.Errorf("the budget is %s/%s, want kworkerd-controller/kworkerd-controller", pdb.GetNamespace(), pdb.GetName())
	}
	if got, _, _ := unstructured.NestedFieldNoCopy(pdb.Object, "spec", "minAvailable"); fmt.Sprint(got) != "1" {
		t.Errorf("spec.minAvailable is %v, want 1", got)
	}
	pdbSelector, _, _ := unstructured.NestedStringMap(pdb.Object, "spec", "selector", "matchLabels")
	if labels(pdbSelector) != labels(selector) {
		t.Errorf("the budget selects %v, the Deployment selects %v", pdbSelector, selector)
	}

	h := controlPlane(t)
	pdb.SetNamespace(h.NewNamespace(t))
	resource, err := h.ResourceFor(pdb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resource.Create(t.Context(), pdb, metav1.CreateOptions{}); err != nil {
		t.Errorf("the API server refused the PodDisruptionBudget: %v", err)
	}
}

// placeholderCIDR is the address block the base holds for the API server:
// the documentation range of RFC 5737, which routes nowhere, so that a
// release overlay has to replace it with the address of the cluster.
const placeholderCIDR = "192.0.2.0/24"

// labels renders a label selector as sorted key=value pairs.
func labels(selector map[string]string) string {
	pairs := make([]string, 0, len(selector))
	for key, value := range selector {
		pairs = append(pairs, key+"="+value)
	}
	slices.Sort(pairs)
	return strings.Join(pairs, ",")
}

// deepCopy copies a map decoded from YAML with int values converted, as the
// dynamic client requires.
func deepCopy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = convert(v)
	}
	return out
}

func convert(v any) any {
	switch value := v.(type) {
	case map[string]any:
		return deepCopy(value)
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = convert(item)
		}
		return out
	case int:
		return int64(value)
	default:
		return v
	}
}

// TestManagerNetworkPolicy checks that the NetworkPolicy of the
// config/networkpolicy base selects the pods of the Deployment, refuses
// every ingress, and leaves towards the API server on its two ports from
// an address block that a release overlay must replace, towards DNS on 53,
// and towards the buckets on 443 from every address outside the private,
// link-local, and shared blocks, and that an API server accepts it.
func TestManagerNetworkPolicy(t *testing.T) {
	deployment := deploymentOf(t)
	template, _, _ := unstructured.NestedMap(deployment.Object, "spec", "template", "metadata", "labels")
	// The sibling base composes the policy so an overlay can name the
	// directory (hack/render-install.sh --api-cidr does exactly that).
	kustomization, err := os.ReadFile(filepath.Join(networkPolicyDir(), "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kustomization), "networkpolicy.yaml") {
		t.Error("config/networkpolicy/kustomization.yaml does not list networkpolicy.yaml")
	}
	var policy *unstructured.Unstructured
	for _, doc := range readFrom(t, networkPolicyDir(), "networkpolicy.yaml") {
		if doc.GetKind() == "NetworkPolicy" {
			policy = doc
		}
	}
	if policy == nil {
		t.Fatal("config/networkpolicy holds no NetworkPolicy")
	}
	selector, _, _ := unstructured.NestedStringMap(policy.Object, "spec", "podSelector", "matchLabels")
	if len(selector) == 0 || len(selector) != len(template) {
		t.Fatalf("the policy selects %v, the pods are labelled %v", selector, template)
	}
	for key, value := range selector {
		if template[key] != value {
			t.Errorf("the policy selects %s=%s, the pods carry %v", key, value, template[key])
		}
	}
	if policy.GetNamespace() != "kworkerd-controller" {
		t.Errorf("the policy lives in %q", policy.GetNamespace())
	}
	types, _, _ := unstructured.NestedStringSlice(policy.Object, "spec", "policyTypes")
	if !slices.Contains(types, "Ingress") || !slices.Contains(types, "Egress") {
		t.Errorf("policyTypes is %v, want Ingress and Egress", types)
	}
	ingress, found, _ := unstructured.NestedFieldNoCopy(policy.Object, "spec", "ingress")
	if list, ok := ingress.([]any); !found || !ok || len(list) != 0 {
		t.Errorf("ingress is %v (found %v), want an empty list: a default deny needs the empty list", ingress, found)
	}
	egress, _, _ := unstructured.NestedSlice(policy.Object, "spec", "egress")
	if len(egress) != 3 {
		t.Fatalf("the policy has %d egress rules, want the API server, DNS, and the buckets", len(egress))
	}
	// Each rule is reduced to its destination and its ports, so that the
	// three rules are told apart by what they admit, whatever their order.
	type rule struct {
		destination string
		ports       string
	}
	seen := map[rule]bool{}
	for _, raw := range egress {
		rawRule, _ := raw.(map[string]any)
		to, _, _ := unstructured.NestedSlice(rawRule, "to")
		if len(to) != 1 {
			t.Errorf("an egress rule must name one destination: %v", rawRule)
			continue
		}
		block, _ := to[0].(map[string]any)
		destination := ""
		if cidr, _, _ := unstructured.NestedString(block, "ipBlock", "cidr"); cidr != "" {
			destination = cidr
			if except, _, _ := unstructured.NestedStringSlice(block, "ipBlock", "except"); len(except) > 0 {
				destination += " except " + strings.Join(except, ",")
			}
		} else if pod, _, _ := unstructured.NestedStringMap(block, "podSelector", "matchLabels"); len(pod) > 0 {
			namespace, _, _ := unstructured.NestedStringMap(block, "namespaceSelector", "matchLabels")
			destination = "pods " + labels(pod) + " in namespaces " + labels(namespace)
		}
		ports := []string{}
		rawPorts, _, _ := unstructured.NestedSlice(rawRule, "ports")
		for _, rawPort := range rawPorts {
			port, _ := rawPort.(map[string]any)
			rawNumber, _, _ := unstructured.NestedFieldNoCopy(port, "port")
			number, ok := rawNumber.(float64)
			protocol, _, _ := unstructured.NestedString(port, "protocol")
			if !ok || number != float64(int(number)) {
				t.Errorf("the rule for %s admits %v on %v", destination, rawNumber, protocol)
				continue
			}
			ports = append(ports, fmt.Sprintf("%s %d", protocol, int(number)))
		}
		slices.Sort(ports)
		seen[rule{destination: destination, ports: strings.Join(ports, " ")}] = true
	}
	// The base admits the API server from the documentation range alone,
	// DNS towards the pods of CoreDNS in kube-system, and the buckets on
	// 443 from every address outside the private, link-local, and shared
	// blocks. No IPv6 address and no other port is admitted.
	for _, want := range []rule{
		{destination: placeholderCIDR, ports: "TCP 443 TCP 6443"},
		{destination: "pods k8s-app=kube-dns in namespaces kubernetes.io/metadata.name=kube-system", ports: "TCP 53 UDP 53"},
		{destination: "0.0.0.0/0 except 10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,169.254.0.0/16,100.64.0.0/10", ports: "TCP 443"},
	} {
		if !seen[want] {
			t.Errorf("the policy has no rule %v", want)
		}
	}
	if len(seen) != 3 {
		t.Errorf("the policy holds %d distinct rules, want the three: %v", len(seen), seen)
	}

	h := controlPlane(t)
	policy.SetNamespace(h.NewNamespace(t))
	resource, err := h.ResourceFor(policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resource.Create(t.Context(), policy, metav1.CreateOptions{}); err != nil {
		t.Errorf("the API server refused the NetworkPolicy: %v", err)
	}
}
