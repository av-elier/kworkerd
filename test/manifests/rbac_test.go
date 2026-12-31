package manifests

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

const (
	// controllerNamespace holds the manager, its HMAC key, and its Lease.
	controllerNamespace = "kworkerd-controller"
	// credentialsNamespace is the default of --credentials-secret-namespace:
	// the one namespace where the Secret and the ConfigMap a ClusterStore
	// names may live.
	credentialsNamespace = "kworkerd-system"
	controllerAccount    = "system:serviceaccount:kworkerd-controller:kworkerd-controller"
)

// grant is a rule of the generated roles: its verbs, and the names it is
// restricted to (none for a rule of the ClusterRole).
type grant struct {
	verbs []string
	names []string
}

// clusterRules is every rule of the ClusterRole, as "group/resource":
// the read verbs of the kinds the roadmap names, granted ahead of the
// blocks that use them, the status of the two custom resources, which
// Block 2 writes, the finalizer of a ClusterStore, which Block 3
// claims and releases, the projections of the credentials, which
// Block 3.3 writes in the namespaces of Workers, cluster-wide get on
// Secrets (Step 6.2), and cluster-wide list/watch on Secrets plus get
// on ServiceAccounts (Step 6.3, completing Entry Decision #1 for the
// single value-stripping RefCache).
// The update of the finalizers of a Worker remains load-bearing for
// OwnerReferencesPermissionEnforcement (blockOwnerDeletion: true on
// Worker children and purge Jobs). Step 7.2 adds patch on workers for
// PurgeFinalizer (also authorizing spec patches because the CRD exposes
// only status and scale; accepted v1alpha1 risk) and create on batch/jobs.
var clusterRules = map[string]grant{
	"kworkerd.io/workers":                  {verbs: []string{"get", "list", "watch", "patch", "delete"}},
	"kworkerd.io/workers/finalizers":       {verbs: []string{"update"}},
	"kworkerd.io/clusterstores":            {verbs: []string{"get", "list", "watch", "patch"}},
	"kworkerd.io/workers/status":           {verbs: []string{"patch"}},
	"kworkerd.io/clusterstores/status":     {verbs: []string{"patch"}},
	"/namespaces":                          {verbs: []string{"get", "list", "watch"}},
	"/configmaps":                          {verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
	"/secrets":                             {verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
	"/serviceaccounts":                     {verbs: []string{"get"}},
	"apps/deployments":                     {verbs: []string{"get", "list", "watch", "create", "patch"}},
	"apps/replicasets":                     {verbs: []string{"get", "list", "watch"}},
	"/pods":                                {verbs: []string{"get", "list", "watch"}},
	"node.k8s.io/runtimeclasses":           {verbs: []string{"get"}},
	"/services":                            {verbs: []string{"get", "list", "watch", "create", "patch"}},
	"networking.k8s.io/networkpolicies":    {verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
	"policy/poddisruptionbudgets":          {verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
	"batch/jobs":                           {verbs: []string{"get", "list", "watch", "create"}},
	"gateway.networking.k8s.io/httproutes": {verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
	// Block 12.1: the recorder of the manager emits events.k8s.io/v1 Events
	// about Workers and ClusterStores in their own namespaces.
	"events.k8s.io/events": {verbs: []string{"create", "patch"}},
}

// roleRules is every rule of the controller Role (leader election and
// its events only). Step 9.1 (#13) removed the redundant kworkerd-system
// Role and the redundant kworkerd-controller Secret rules because the
// ClusterRole already grants Secret/ConfigMap access cluster-wide
// (manifest cleanup only, not a permission reduction).
var roleRules = map[string]map[string]grant{
	controllerNamespace: {
		"coordination.k8s.io/leases":                     {verbs: []string{"create"}},
		"coordination.k8s.io/leases/kworkerd-controller": {verbs: []string{"get", "update"}, names: []string{"kworkerd-controller"}},
		"/events": {verbs: []string{"create", "patch"}},
	},
}

// clusterScoped tells the resources that live outside a namespace.
var clusterScoped = map[string]bool{
	"namespaces": true, "clusterstores": true, "clusterstores/status": true, "runtimeclasses": true,
}

// refused is what the controller must never be able to do in v1alpha1,
// whatever the later blocks add: no wildcard, no RBAC object (a controller
// that can bind a role grants itself anything), no service-account token,
// no namespace written, no whole status written, no pod created, and no
// lease or core event outside its own namespace. Block 12.1 grants
// create and patch on events.k8s.io/events cluster-wide (the recorder
// emits Events in the namespaces of Workers and ClusterStores), so those
// two verbs are no longer refused there; update and delete stay refused. A verb in the default
// namespace is a verb on a namespaced resource outside the namespace of
// the controller. The refusals of Block 2 alone live in refusedInBlock2
// and move to the tables when a later block grants them. Block 3.3
// grants create, patch, and delete on Secrets and ConfigMaps cluster-
// wide, which a ClusterRole cannot confine to the namespaces of Workers:
// these verbs are no longer refused in the namespace of the controller
// or of the credentials, and the code of the manager never uses them
// there. Step 6.2 granted cluster-wide get on Secrets, and Step 6.3
// adds cluster-wide list/watch on Secrets plus get on ServiceAccounts
// for the single value-stripping RefCache (so get/list/watch on Secrets
// are no longer refused anywhere, while update on Secrets and
// list/watch/patch/delete on ServiceAccounts stay refused; Step 9.1
// (#13) removed the redundant kworkerd-system Role and the redundant
// kworkerd-controller Secret rules, relying on the ClusterRole).
var refused = []struct {
	group, resource, verb, namespace string
}{
	{"", "namespaces", "create", ""},
	{"", "namespaces", "patch", ""},
	{"", "namespaces", "delete", ""},
	{"", "pods", "create", "default"},
	{"", "pods", "update", "default"},
	{"", "pods", "patch", "default"},
	{"", "pods", "delete", "default"},
	{"apps", "replicasets", "create", "default"},
	{"apps", "replicasets", "patch", "default"},
	{"apps", "replicasets", "update", "default"},
	{"apps", "replicasets", "delete", "default"},
	{"", "serviceaccounts", "create", controllerNamespace},
	{"", "serviceaccounts", "create", "default"},
	{"", "serviceaccounts", "list", controllerNamespace},
	{"", "serviceaccounts", "watch", controllerNamespace},
	{"", "serviceaccounts", "patch", controllerNamespace},
	{"", "serviceaccounts", "delete", controllerNamespace},
	{"", "serviceaccounts", "list", "default"},
	{"", "serviceaccounts", "watch", "default"},
	{"", "serviceaccounts", "patch", "default"},
	{"", "serviceaccounts", "delete", "default"},
	{"rbac.authorization.k8s.io", "roles", "create", controllerNamespace},
	{"rbac.authorization.k8s.io", "rolebindings", "create", controllerNamespace},
	{"rbac.authorization.k8s.io", "clusterroles", "create", ""},
	{"rbac.authorization.k8s.io", "clusterrolebindings", "create", ""},
	{"kworkerd.io", "workers", "update", "default"},
	{"kworkerd.io", "workers/status", "update", "default"},
	{"kworkerd.io", "clusterstores", "update", ""},
	{"kworkerd.io", "clusterstores/status", "update", ""},
	{"coordination.k8s.io", "leases", "list", "default"},
	{"coordination.k8s.io", "leases", "delete", controllerNamespace},
	{"coordination.k8s.io", "leases", "get", "default"},
	{"coordination.k8s.io", "leases", "create", "default"},
	{"coordination.k8s.io", "leases", "update", "default"},
	{"", "events", "create", "default"},
	{"", "events", "patch", "default"},
	{"events.k8s.io", "events", "update", "default"},
	{"events.k8s.io", "events", "delete", "default"},
	{"events.k8s.io", "events", "update", controllerNamespace},
	{"events.k8s.io", "events", "delete", controllerNamespace},
	{"", "secrets", "update", "default"},
	{"", "configmaps", "update", "default"},
	{"", "secrets", "*", "default"},
	{"", "secrets", "update", credentialsNamespace},
	{"", "configmaps", "update", credentialsNamespace},
	{"apps", "deployments", "update", "default"},
	{"", "services", "update", "default"},
	{"", "services", "delete", "default"},
	{"networking.k8s.io", "networkpolicies", "update", "default"},
	{"policy", "poddisruptionbudgets", "update", "default"},
	{"node.k8s.io", "runtimeclasses", "create", ""},
	{"node.k8s.io", "runtimeclasses", "patch", ""},
	{"node.k8s.io", "runtimeclasses", "update", ""},
	{"node.k8s.io", "runtimeclasses", "delete", ""},
	{"batch", "jobs", "update", "default"},
	{"batch", "jobs", "patch", "default"},
	{"batch", "jobs", "delete", "default"},
	{"gateway.networking.k8s.io", "httproutes", "update", "default"},
	{"*", "*", "*", ""},
}

// refusedInBlock2 is refused while no block writes the children, the
// custom resources, or a Secret outside the role of the key.
var refusedInBlock2 = []struct {
	group, resource, verb, namespace string
}{
	{"", "secrets", "update", controllerNamespace},
	{"kworkerd.io", "workers", "create", "default"},
	{"kworkerd.io", "clusterstores", "create", ""},
	{"kworkerd.io", "clusterstores", "delete", ""},
	{"apps", "deployments", "delete", "default"},
}

func rbacDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "config", "rbac"))
}

func readRBAC(t *testing.T, name string) []*unstructured.Unstructured {
	t.Helper()
	// #nosec G304 -- test reads repository RBAC manifest file from fixed rbacDir().
	data, err := os.ReadFile(filepath.Join(rbacDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	docs, err := envtest.Documents(data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return docs
}

// key names a rule by its group, its resources, and its resource names,
// so that a rule restricted by name is told apart from one that is not.
func key(group string, resources, names []string) []string {
	var keys []string
	for _, r := range resources {
		k := group + "/" + r
		for _, n := range names {
			k += "/" + n
		}
		keys = append(keys, k)
	}
	return keys
}

// TestRBACRoleIsWhatTheMarkersGenerate checks the structure of the
// generated roles: one ClusterRole without a namespace and one Role in
// the namespace of the controller, no wildcard, no rule that reaches
// URLs, and exactly the rules of the tables, each in the role the table
// names.
func TestRBACRoleIsWhatTheMarkersGenerate(t *testing.T) {
	docs := readRBAC(t, "role.yaml")
	if len(docs) != 2 {
		t.Fatalf("role.yaml holds %d objects, want the ClusterRole and one Role", len(docs))
	}
	// seen is keyed by the kind of the role and the namespace it lives
	// in, which is empty for the ClusterRole.
	seen := map[string]map[string]grant{}
	for _, doc := range docs {
		if doc.GetName() != "kworkerd-controller" {
			t.Errorf("%s is named %q, want kworkerd-controller", doc.GetKind(), doc.GetName())
		}
		switch doc.GetKind() {
		case "ClusterRole":
			if doc.GetNamespace() != "" {
				t.Errorf("the ClusterRole carries the namespace %q", doc.GetNamespace())
			}
		case "Role":
			if doc.GetNamespace() != controllerNamespace {
				t.Errorf("the Role lives in %q, want %s", doc.GetNamespace(), controllerNamespace)
			}
		default:
			t.Errorf("%s is neither a ClusterRole nor a Role", doc.GetKind())
		}
		id := doc.GetKind() + " in " + doc.GetNamespace()
		if seen[id] == nil {
			seen[id] = map[string]grant{}
		}
		rules, _, _ := unstructured.NestedSlice(doc.Object, "rules")
		for i, raw := range rules {
			rule, _ := raw.(map[string]any)
			groups, _, _ := unstructured.NestedStringSlice(rule, "apiGroups")
			resources, _, _ := unstructured.NestedStringSlice(rule, "resources")
			verbs, _, _ := unstructured.NestedStringSlice(rule, "verbs")
			names, _, _ := unstructured.NestedStringSlice(rule, "resourceNames")
			if urls, _, _ := unstructured.NestedFieldNoCopy(rule, "nonResourceURLs"); urls != nil {
				t.Errorf("%s rule %d reaches URLs: %v", doc.GetKind(), i, rule)
			}
			for _, v := range slices.Concat(groups, resources, verbs) {
				if v == "*" {
					t.Errorf("%s rule %d has a wildcard: %v", doc.GetKind(), i, rule)
				}
			}
			for _, g := range groups {
				for _, k := range key(g, resources, names) {
					got, ok := seen[id][k]
					if !ok {
						got = grant{names: slices.Clone(names)}
					}
					got.verbs = append(got.verbs, verbs...)
					seen[id][k] = got
				}
			}
		}
	}
	want := map[string]map[string]grant{"ClusterRole in ": clusterRules}
	for namespace, rules := range roleRules {
		want["Role in "+namespace] = rules
	}
	for id, rules := range want {
		for k, g := range rules {
			got, ok := seen[id][k]
			if !ok {
				t.Errorf("the %s has no rule %s", id, k)
				continue
			}
			slices.Sort(got.verbs)
			sorted := slices.Clone(g.verbs)
			slices.Sort(sorted)
			if !slices.Equal(got.verbs, sorted) {
				t.Errorf("the %s grants %v on %s, want %v", id, got.verbs, k, g.verbs)
			}
		}
		for k := range seen[id] {
			if _, ok := rules[k]; !ok {
				t.Errorf("the %s grants %s, which the tables do not list", id, k)
			}
		}
	}
	for id := range seen {
		if _, ok := want[id]; !ok {
			t.Errorf("role.yaml holds a %s, which the tables do not list", id)
		}
	}
}

// TestRBACBindingsNameTheServiceAccount checks that the bindings bind
// the two roles to the service account of the manager: the
// ClusterRoleBinding the ClusterRole, and one RoleBinding in the
// namespace of the controller Role.
func TestRBACBindingsNameTheServiceAccount(t *testing.T) {
	docs := readRBAC(t, "role_bindings.yaml")
	kinds := map[string]int{}
	bound := map[string]bool{}
	for _, doc := range docs {
		kinds[doc.GetKind()]++
		bound[doc.GetKind()+" in "+doc.GetNamespace()] = true
		if doc.GetName() != "kworkerd-controller" {
			t.Errorf("%s is named %q", doc.GetKind(), doc.GetName())
		}
		role, _, _ := unstructured.NestedString(doc.Object, "roleRef", "name")
		roleKind, _, _ := unstructured.NestedString(doc.Object, "roleRef", "kind")
		roleGroup, _, _ := unstructured.NestedString(doc.Object, "roleRef", "apiGroup")
		if role != "kworkerd-controller" || roleGroup != "rbac.authorization.k8s.io" {
			t.Errorf("%s refers to %s %s in %s", doc.GetName(), roleKind, role, roleGroup)
		}
		switch doc.GetKind() {
		case "ClusterRoleBinding":
			if roleKind != "ClusterRole" {
				t.Errorf("the ClusterRoleBinding refers to a %s", roleKind)
			}
		case "RoleBinding":
			if roleKind != "Role" {
				t.Errorf("the RoleBinding refers to a %s", roleKind)
			}
			if doc.GetNamespace() != controllerNamespace {
				t.Errorf("the RoleBinding lives in %q, want %s", doc.GetNamespace(), controllerNamespace)
			}
		}
		subjects, _, _ := unstructured.NestedSlice(doc.Object, "subjects")
		if len(subjects) != 1 {
			t.Errorf("%s has %d subjects, want one", doc.GetName(), len(subjects))
			continue
		}
		subject, _ := subjects[0].(map[string]any)
		kind, _, _ := unstructured.NestedString(subject, "kind")
		name, _, _ := unstructured.NestedString(subject, "name")
		namespace, _, _ := unstructured.NestedString(subject, "namespace")
		if kind != "ServiceAccount" || name != "kworkerd-controller" || namespace != controllerNamespace {
			t.Errorf("the subject is %s %s/%s", kind, namespace, name)
		}
	}
	if kinds["ClusterRoleBinding"] != 1 || kinds["RoleBinding"] != 1 {
		t.Errorf("the file holds %v, want one ClusterRoleBinding and one RoleBinding", kinds)
	}
	// One binding per Role, in the namespace of that Role.
	for _, role := range readRBAC(t, "role.yaml") {
		if role.GetKind() == "Role" && !bound["RoleBinding in "+role.GetNamespace()] {
			t.Errorf("the Role in %s has no RoleBinding in that namespace", role.GetNamespace())
		}
	}
}

// TestRBACGrantsAndRefusals installs the roles, the bindings, and the
// service account as the files hold them, and asks the API server,
// through SubjectAccessReview, what the service account may do: every
// verb of the tables, with the name a rule restricts, and none of the
// refusals.
func TestRBACGrantsAndRefusals(t *testing.T) {
	h := controlPlane(t)
	installRBAC(t, h)

	reviews := h.Client.Resource(schema.GroupVersionResource{Group: "authorization.k8s.io", Version: "v1", Resource: "subjectaccessreviews"})
	// allowed asks for one verb. A rule restricted by name is asked with
	// the name it names; a get, an update, a patch, or a delete carries a
	// name; a create, a list, or a watch reaches the authorizer without
	// one, which is what makes a restriction by name refuse every create.
	allowed := func(group, resource, verb, namespace, name string) (bool, string) {
		attrs := map[string]any{"group": group, "verb": verb}
		res, sub, _ := strings.Cut(resource, "/")
		attrs["resource"] = res
		if sub != "" {
			attrs["subresource"] = sub
		}
		if namespace != "" {
			attrs["namespace"] = namespace
		}
		if name != "" {
			attrs["name"] = name
		} else if sub == "token" {
			attrs["name"] = controllerNamespace
		} else {
			switch verb {
			case "get", "update", "patch", "delete":
				attrs["name"] = "an-object"
			}
		}
		out, err := reviews.Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "authorization.k8s.io/v1", "kind": "SubjectAccessReview",
			"spec": map[string]any{"user": controllerAccount, "resourceAttributes": attrs},
		}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("SubjectAccessReview for %s %s %s %q in %q: %v", verb, resource, name, group, namespace, err)
		}
		ok, _, _ := unstructured.NestedBool(out.Object, "status", "allowed")
		reason, _, _ := unstructured.NestedString(out.Object, "status", "reason")
		return ok, reason
	}
	// namespaceOf returns the namespace in which a verb on the
	// ClusterRole is exercised: nowhere for a cluster-scoped resource,
	// and the default namespace otherwise.
	namespaceOf := func(resource, verb string) string {
		res, _, _ := strings.Cut(resource, "/")
		if clusterScoped[res] {
			return ""
		}
		return "default"
	}
	for pair, g := range clusterRules {
		group, resource, _ := strings.Cut(pair, "/")
		for _, verb := range g.verbs {
			namespace := namespaceOf(resource, verb)
			if ok, reason := allowed(group, resource, verb, namespace, firstName(g.names)); !ok {
				t.Errorf("%s %s %s in %q is refused: %s", verb, resource, group, namespace, reason)
			}
		}
	}
	for namespace, rules := range roleRules {
		for pair, g := range rules {
			group, rest, _ := strings.Cut(pair, "/")
			resource, _, _ := strings.Cut(rest, "/")
			for _, verb := range g.verbs {
				if ok, reason := allowed(group, resource, verb, namespace, firstName(g.names)); !ok {
					t.Errorf("%s %s %s in %q is refused: %s", verb, resource, group, namespace, reason)
				}
			}
		}
	}
	// Step 9.1 (#13): confirm the ClusterRole covers Secret/ConfigMap
	// access in kworkerd-system, kworkerd-controller, and a custom
	// credentials namespace after removing the redundant Roles.
	for _, ns := range []string{controllerNamespace, credentialsNamespace, "custom-creds"} {
		for _, res := range []string{"secrets", "configmaps"} {
			for _, verb := range []string{"get", "list", "watch"} {
				if ok, reason := allowed("", res, verb, ns, ""); !ok {
					t.Errorf("%s %s in %q is refused after Role cleanup: %s", verb, res, ns, reason)
				}
			}
		}
	}
	if ok, reason := allowed("", "secrets", "get", controllerNamespace, "kworkerd-hmac-key"); !ok {
		t.Errorf("get secrets kworkerd-hmac-key in %q is refused: %s", controllerNamespace, reason)
	}
	for _, ns := range []string{controllerNamespace, credentialsNamespace, "custom-creds", "default"} {
		if ok, reason := allowed("", "secrets", "create", ns, ""); !ok {
			t.Errorf("create secrets in %q is refused: %s", ns, reason)
		}
	}
	if ok, _ := allowed("", "secrets", "update", "custom-creds", "an-object"); ok {
		t.Errorf("update secrets in custom-creds is allowed")
	}
	for _, r := range slices.Concat(refused, refusedInBlock2) {
		if ok, _ := allowed(r.group, r.resource, r.verb, r.namespace, ""); ok {
			t.Errorf("%s %s %s in %q is allowed", r.verb, r.resource, r.group, r.namespace)
		}
	}
	// A wildcard on any pair of the tables is refused, which with the
	// structure test proves that no rule holds one.
	wildcards := []struct {
		namespace string
		table     map[string]grant
	}{{"", clusterRules}}
	for namespace, rules := range roleRules {
		wildcards = append(wildcards, struct {
			namespace string
			table     map[string]grant
		}{namespace, rules})
	}
	for _, w := range wildcards {
		for pair := range w.table {
			group, rest, _ := strings.Cut(pair, "/")
			resource, _, _ := strings.Cut(rest, "/")
			namespace := w.namespace
			if namespace == "" {
				namespace = namespaceOf(resource, "create")
			}
			if ok, _ := allowed(group, resource, "*", namespace, ""); ok {
				t.Errorf("* on %s in %q is allowed", pair, namespace)
			}
		}
	}
}

// firstName returns the first name of a rule restricted by name, or none.
func firstName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return names[0]
}
