package controller_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
)

// controllerSA is the username of the controller's service account, the one
// the opt-in guardrails of config/security match on.
const controllerSA = "system:serviceaccount:kworkerd-controller:kworkerd-controller"

// vapV1Available reports whether the control plane serves
// admissionregistration.k8s.io/v1 ValidatingAdmissionPolicy (Kubernetes
// 1.30+); on older servers the test skips cleanly.
func vapV1Available(t *testing.T) bool {
	t.Helper()
	dc, err := discovery.NewDiscoveryClientForConfig(harness.Config)
	if err != nil {
		t.Fatal(err)
	}
	version, err := dc.ServerVersion()
	if err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(version.Major, "%d", &major); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscanf(version.Minor, "%d", &minor); err != nil {
		t.Fatal(err)
	}
	if major != 1 || minor < 30 {
		return false
	}
	resources, err := dc.ServerResourcesForGroupVersion("admissionregistration.k8s.io/v1")
	if err != nil {
		return false
	}
	for _, resource := range resources.APIResources {
		if resource.Name == "validatingadmissionpolicies" {
			return true
		}
	}
	return false
}

// impersonatingClient returns a typed client that impersonates a user, the
// way the API server sees the controller's service account or a tenant.
func impersonatingClient(t *testing.T, username string, groups ...string) ctrlclient.Client {
	t.Helper()
	cfg := rest.CopyConfig(harness.Config)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: username, Groups: groups}
	client, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: schemeOf(t)})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// grantVAPTestRoles binds the RBAC the impersonated users need: envtest
// enforces RBAC, and admission runs after authorization, so a request the
// user may not make never reaches the policies.
func grantVAPTestRoles(t *testing.T) {
	t.Helper()
	controllerRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "vap-test-controller"},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"kworkerd.io"}, Resources: []string{"workers", "clusterstores"}, Verbs: []string{"get", "list", "create", "update", "patch", "delete"}},
			{APIGroups: []string{"kworkerd.io"}, Resources: []string{"workers/status", "clusterstores/status", "workers/scale", "workers/finalizers", "clusterstores/finalizers"}, Verbs: []string{"get", "update", "patch"}},
		},
	}
	controllerBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "vap-test-controller"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "vap-test-controller"},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: controllerSA}},
	}
	tenantRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "vap-test-tenant"},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"kworkerd.io"}, Resources: []string{"workers"}, Verbs: []string{"get", "list", "create", "update", "patch", "delete"}},
		},
	}
	tenantBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "vap-test-tenant"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "vap-test-tenant"},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: "vap-tenant-alice"}},
	}
	for _, obj := range []ctrlclient.Object{controllerRole, controllerBinding, tenantRole, tenantBinding} {
		if err := direct.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, obj := range []ctrlclient.Object{controllerBinding, controllerRole, tenantBinding, tenantRole} {
			_ = direct.Delete(ctx, obj)
		}
	})
}

// dropSecurityPolicies removes the guardrails applied from config/security.
func dropSecurityPolicies(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	bindings := harness.Client.Resource(schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingadmissionpolicybindings"})
	policies := harness.Client.Resource(schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingadmissionpolicies"})
	for _, name := range []string{"kworkerd-controller-immutable-spec", "kworkerd-controller-lifecycle-delete", "kworkerd-tenant-annotations"} {
		_ = bindings.Delete(ctx, name, metav1.DeleteOptions{})
		_ = policies.Delete(ctx, name, metav1.DeleteOptions{})
	}
}

// newVAPTestWorker creates a Worker without any protected annotation.
func newVAPTestWorker(t *testing.T, c ctrlclient.Client, ns, name string) *v1alpha1.Worker {
	t.Helper()
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
		},
	}
	if err := c.Create(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	return worker
}

// newVAPTestStore creates a ClusterStore.
func newVAPTestStore(t *testing.T, c ctrlclient.Client, name string) *v1alpha1.ClusterStore {
	t.Helper()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + name},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := direct.Get(context.Background(), ctrlclient.ObjectKeyFromObject(store), current); err != nil {
			return
		}
		current.Finalizers = nil
		_ = direct.Update(context.Background(), current)
		_ = direct.Delete(context.Background(), current)
	})
	return store
}

// expectDenied requires the operation to be denied by a validation whose
// message the policy states.
func expectDenied(t *testing.T, what, message string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s was allowed, want a denial saying %q", what, message)
	}
	if !strings.Contains(err.Error(), message) {
		t.Fatalf("%s was denied with %q, want a denial saying %q", what, err.Error(), message)
	}
}

// TestValidatingAdmissionPolicy runs the opt-in guardrails of
// config/security against a real API server: the immutable-spec policy
// denies the controller service account spec, label, annotation, and
// ownerReference updates on Workers and ClusterStores while finalizers,
// /status, /scale, CREATE, and DELETE pass, and the tenant policy denies
// non-admin writers the operator annotations. It skips cleanly on servers
// without admissionregistration.k8s.io/v1 (Kubernetes < 1.30).
func TestValidatingAdmissionPolicy(t *testing.T) {
	if !vapV1Available(t) {
		t.Skip("admissionregistration.k8s.io/v1 ValidatingAdmissionPolicy requires Kubernetes 1.30+")
	}
	grantVAPTestRoles(t)
	for _, file := range []string{"config/security/validatingadmissionpolicy.yaml", "config/security/tenant-annotations-policy.yaml"} {
		if _, err := harness.ApplyFile(t.Context(), file); err != nil {
			t.Fatalf("applying %s: %v", file, err)
		}
	}
	t.Cleanup(func() { dropSecurityPolicies(t) })

	ns := harness.NewNamespace(t)
	sa := impersonatingClient(t, controllerSA)
	tenant := impersonatingClient(t, "vap-tenant-alice", "tenant-dev")

	// waitForEnforcement polls a probe until the policies are enforced: the
	// API server watches them through informers, so enforcement can lag the
	// apply by a moment.
	probe := newVAPTestWorker(t, direct, ns, "vap-probe")
	waitForEnforcement(t, sa, probe)

	const (
		msgSpec        = "the kworkerd controller must not change the spec of a Worker or ClusterStore"
		msgLabels      = "the kworkerd controller must not change the labels of a Worker or ClusterStore"
		msgAnnotations = "the kworkerd controller must not change the annotations of a Worker or ClusterStore"
		msgOwners      = "the kworkerd controller must not change the ownerReferences of a Worker or ClusterStore"
	)

	t.Run("controller SA cannot update spec labels annotations ownerReferences", func(t *testing.T) {
		worker := newVAPTestWorker(t, direct, ns, "vap-w-deny")
		store := newVAPTestStore(t, direct, "vap-s-deny")

		// Worker: spec, labels, annotations, ownerReferences.
		w := &v1alpha1.Worker{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), w); err != nil {
			t.Fatal(err)
		}
		changed := w.DeepCopy()
		changed.Spec.Source.Inline.Code = "export default { fetch() { return new Response('changed') } }"
		expectDenied(t, "the SA update of the Worker spec", msgSpec, sa.Update(t.Context(), changed))

		w = &v1alpha1.Worker{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), w); err != nil {
			t.Fatal(err)
		}
		changed = w.DeepCopy()
		changed.Labels = map[string]string{"vap": "denied"}
		expectDenied(t, "the SA update of the Worker labels", msgLabels, sa.Update(t.Context(), changed))

		w = &v1alpha1.Worker{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), w); err != nil {
			t.Fatal(err)
		}
		changed = w.DeepCopy()
		changed.Annotations = map[string]string{"vap": "denied"}
		expectDenied(t, "the SA update of the Worker annotations", msgAnnotations, sa.Update(t.Context(), changed))

		w = &v1alpha1.Worker{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), w); err != nil {
			t.Fatal(err)
		}
		changed = w.DeepCopy()
		changed.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: "v1", Kind: "ConfigMap", Name: "someone", UID: "uid-someone",
		}}
		expectDenied(t, "the SA update of the Worker ownerReferences", msgOwners, sa.Update(t.Context(), changed))

		// ClusterStore: the same four fields.
		s := &v1alpha1.ClusterStore{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(store), s); err != nil {
			t.Fatal(err)
		}
		sChanged := s.DeepCopy()
		sChanged.Spec.IsDefault = ptr.To(true)
		expectDenied(t, "the SA update of the ClusterStore spec", msgSpec, sa.Update(t.Context(), sChanged))

		s = &v1alpha1.ClusterStore{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(store), s); err != nil {
			t.Fatal(err)
		}
		sChanged = s.DeepCopy()
		sChanged.Labels = map[string]string{"vap": "denied"}
		expectDenied(t, "the SA update of the ClusterStore labels", msgLabels, sa.Update(t.Context(), sChanged))

		s = &v1alpha1.ClusterStore{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(store), s); err != nil {
			t.Fatal(err)
		}
		sChanged = s.DeepCopy()
		sChanged.Annotations = map[string]string{"vap": "denied"}
		expectDenied(t, "the SA update of the ClusterStore annotations", msgAnnotations, sa.Update(t.Context(), sChanged))

		s = &v1alpha1.ClusterStore{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(store), s); err != nil {
			t.Fatal(err)
		}
		sChanged = s.DeepCopy()
		sChanged.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: "v1", Kind: "ConfigMap", Name: "someone", UID: "uid-someone",
		}}
		expectDenied(t, "the SA update of the ClusterStore ownerReferences", msgOwners, sa.Update(t.Context(), sChanged))
	})

	t.Run("controller SA finalizers status scale create delete pass", func(t *testing.T) {
		worker := newVAPTestWorker(t, direct, ns, "vap-w-allow")
		store := newVAPTestStore(t, direct, "vap-s-allow")

		// Finalizers on the main resource: the PatchFinalizers shape.
		w := &v1alpha1.Worker{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), w); err != nil {
			t.Fatal(err)
		}
		added, err := controller.PatchFinalizers(t.Context(), sa, schemeOf(t), w, []string{"example.com/vap-test"}, nil)
		if err != nil || !added {
			t.Fatalf("the SA update of the Worker finalizers was refused: added %v, err %v", added, err)
		}
		// Finalizers on the ClusterStore: the ClaimInUse shape, with its
		// /metadata/uid, /metadata/resourceVersion, and deletionTimestamp
		// test operations.
		s := &v1alpha1.ClusterStore{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(store), s); err != nil {
			t.Fatal(err)
		}
		claimed, reason, err := controller.ClaimInUse(t.Context(), sa, s)
		if err != nil || reason != "" {
			t.Fatalf("the SA claim of the ClusterStore was refused: %q, %v", reason, err)
		}
		if !controller.HasFinalizer(claimed, controller.InUseFinalizer) {
			t.Fatalf("the SA claim holds %v, want the finalizer", claimed.Finalizers)
		}
		// The /status subresource.
		w = &v1alpha1.Worker{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), w); err != nil {
			t.Fatal(err)
		}
		w.Status.Phase = ptr.To(controller.PhaseDegraded)
		if err := sa.Status().Update(t.Context(), w); err != nil {
			t.Fatalf("the SA update of the Worker /status was refused: %v", err)
		}
		// The /scale subresource.
		scale := &autoscalingv1.Scale{}
		if err := sa.SubResource("scale").Get(t.Context(), worker, scale); err != nil {
			t.Fatalf("the SA get of the Worker /scale was refused: %v", err)
		}
		scale.Spec.Replicas = 5
		if err := sa.SubResource("scale").Update(t.Context(), worker, ctrlclient.WithSubResourceBody(scale)); err != nil {
			t.Fatalf("the SA update of the Worker /scale was refused: %v", err)
		}
		// CREATE passes; DELETE requires spec.lifecycle (v0.5.0 guardrail).
		created := newVAPTestWorker(t, sa, ns, "vap-w-sa-create")
		expectDenied(t, "the SA delete of a Worker without spec.lifecycle",
			"the kworkerd controller may delete a Worker only when spec.lifecycle is set",
			sa.Delete(t.Context(), created))
		// DELETE succeeds when spec.lifecycle is set.
		expWorker := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "vap-w-sa-expiring"},
			Spec: v1alpha1.WorkerSpec{
				Source:    v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				Lifecycle: &v1alpha1.WorkerLifecycle{TTLAfterCreated: ptr.To("1h")},
			},
		}
		if err := direct.Create(t.Context(), expWorker); err != nil {
			t.Fatal(err)
		}
		if err := sa.Delete(t.Context(), expWorker); err != nil {
			t.Fatalf("the SA delete of a Worker with spec.lifecycle was refused: %v", err)
		}
	})

	t.Run("tenant annotations are restricted to admins", func(t *testing.T) {
		const (
			msgSet    = "may be set only by cluster administrators"
			msgChange = "may be changed or removed only by cluster administrators"
		)
		// CREATE with each protected annotation is denied.
		for _, annotation := range []string{
			controller.SkipPurgeAnnotation,
			"kworkerd.io/rollout-paused",
			controller.PinStoreUIDAnnotation,
		} {
			worker := &v1alpha1.Worker{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:   ns,
					Name:        "vap-tenant-" + strings.TrimPrefix(annotation, "kworkerd.io/"),
					Annotations: map[string]string{annotation: "true"},
				},
				Spec: v1alpha1.WorkerSpec{
					Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				},
			}
			err := tenant.Create(t.Context(), worker)
			expectDenied(t, "the tenant CREATE with "+annotation, msgSet, err)
		}
		// A worker that holds a protected annotation: the controller SA may
		// set it on CREATE (the tenant policy excludes the SA, and the
		// immutable-spec policy matches UPDATE only).
		held := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   ns,
				Name:        "vap-tenant-held",
				Annotations: map[string]string{controller.PinStoreUIDAnnotation: "uid-one"},
			},
			Spec: v1alpha1.WorkerSpec{
				Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			},
		}
		if err := sa.Create(t.Context(), held); err != nil {
			t.Fatalf("the SA CREATE with a protected annotation was refused: %v", err)
		}
		// UPDATE setting, changing, or removing a protected annotation is
		// denied for the tenant.
		w := &v1alpha1.Worker{}
		if err := tenant.Get(t.Context(), ctrlclient.ObjectKeyFromObject(held), w); err != nil {
			t.Fatal(err)
		}
		changed := w.DeepCopy()
		changed.Annotations[controller.SkipPurgeAnnotation] = "true"
		expectDenied(t, "the tenant UPDATE setting skip-purge-on-delete", msgChange, tenant.Update(t.Context(), changed))

		w = &v1alpha1.Worker{}
		if err := tenant.Get(t.Context(), ctrlclient.ObjectKeyFromObject(held), w); err != nil {
			t.Fatal(err)
		}
		changed = w.DeepCopy()
		changed.Annotations[controller.PinStoreUIDAnnotation] = "uid-two"
		expectDenied(t, "the tenant UPDATE changing pin-store-uid", msgChange, tenant.Update(t.Context(), changed))

		w = &v1alpha1.Worker{}
		if err := tenant.Get(t.Context(), ctrlclient.ObjectKeyFromObject(held), w); err != nil {
			t.Fatal(err)
		}
		changed = w.DeepCopy()
		delete(changed.Annotations, controller.PinStoreUIDAnnotation)
		expectDenied(t, "the tenant UPDATE removing pin-store-uid", msgChange, tenant.Update(t.Context(), changed))
	})

	t.Run("tenant normal annotations and updates pass", func(t *testing.T) {
		worker := newVAPTestWorker(t, tenant, ns, "vap-tenant-ok")
		w := &v1alpha1.Worker{}
		if err := tenant.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), w); err != nil {
			t.Fatal(err)
		}
		changed := w.DeepCopy()
		changed.Annotations = map[string]string{"example.com/team": "store"}
		changed.Labels = map[string]string{"example.com/team": "store"}
		if err := tenant.Update(t.Context(), changed); err != nil {
			t.Fatalf("the tenant update of normal annotations and labels was refused: %v", err)
		}
	})
}

// waitForEnforcement polls a probe update as the controller SA until the
// immutable-spec policy denies it: the API server enforces the policies
// through informers, so enforcement can lag the apply. The probe alternates
// the label value so every poll is a real change: a probe that repeats the
// stored value would be a no-op and prove nothing.
func waitForEnforcement(t *testing.T, sa ctrlclient.Client, probe *v1alpha1.Worker) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for i := 0; ; i++ {
		w := &v1alpha1.Worker{}
		if err := sa.Get(t.Context(), ctrlclient.ObjectKeyFromObject(probe), w); err != nil {
			t.Fatal(err)
		}
		changed := w.DeepCopy()
		changed.Labels = map[string]string{"vap": fmt.Sprintf("probe-%d", i%2)}
		err := sa.Update(t.Context(), changed)
		if err != nil && strings.Contains(err.Error(), "must not change the labels") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the immutable-spec policy was not enforced within 15s; the last probe returned %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Independently poll the lifecycle-delete VAP with a DryRun: All DELETE on
	// the non-lifecycle probe Worker so the two VAP informers cannot race.
	for {
		err := sa.Delete(t.Context(), probe, ctrlclient.DryRunAll)
		if err != nil && strings.Contains(err.Error(), "only when spec.lifecycle is set") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lifecycle-delete policy was not enforced within 15s; the last probe returned %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
