//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// Usernames and policy vocabulary of the opt-in guardrails of
// config/security/ (roadmap 13.1), mirrored from the envtest suite
// internal/controller/vap_envtest_test.go.
const (
	controllerSAUsername       = "system:serviceaccount:kworkerd-controller:kworkerd-controller"
	vapImmutableSpecPolicy     = "kworkerd-controller-immutable-spec"
	vapLifecycleDeletePolicy   = "kworkerd-controller-lifecycle-delete"
	vapTenantAnnotationsPolicy = "kworkerd-tenant-annotations"

	vapMsgSpec            = "the kworkerd controller must not change the spec of a Worker or ClusterStore"
	vapMsgLabels          = "the kworkerd controller must not change the labels of a Worker or ClusterStore"
	vapMsgAnnotations     = "the kworkerd controller must not change the annotations of a Worker or ClusterStore"
	vapMsgOwners          = "the kworkerd controller must not change the ownerReferences of a Worker or ClusterStore"
	vapMsgLifecycleDelete = "the kworkerd controller may delete a Worker only when spec.lifecycle is set"
	vapMsgTenantSet       = "may be set only by cluster administrators"
	vapMsgTenantChange    = "may be changed or removed only by cluster administrators"

	annotationSkipPurge    = "kworkerd.io/skip-purge-on-delete"
	annotationRolloutPause = "kworkerd.io/rollout-paused"
	annotationPinStoreUID  = "kworkerd.io/pin-store-uid"
	finalizerPurgePrefix   = "kworkerd.io/purge-bucket-prefix"
	finalizerStoreInUse    = "kworkerd.io/in-use"
)

// repoRoot returns the kworkerd repository root by walking up from the
// working directory to the directory holding go.mod, so tests can reference
// config/ and charts/ no matter which directory go test runs the package in.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getting the working directory: %v", err)
	}
	for {
		if info, serr := os.Stat(filepath.Join(dir, "go.mod")); serr == nil && !info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("repository root (go.mod) not found walking up from the working directory")
		}
		dir = parent
	}
}

// impersonatingClient returns a controller-runtime client that impersonates
// username (with optional groups), the way the API server sees the caller.
func impersonatingClient(t *testing.T, e *testEnv, username string, groups ...string) ctrlclient.Client {
	t.Helper()
	cfg := rest.CopyConfig(e.restConfig)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: username, Groups: groups}
	c, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: e.scheme})
	if err != nil {
		t.Fatalf("creating an impersonating client for %q: %v", username, err)
	}
	return c
}

// applyManifest applies one YAML manifest with kubectl against the isolated
// e2e kubeconfig.
func applyManifest(t *testing.T, e *testEnv, path string) {
	t.Helper()
	// #nosec G204 -- e2e helper invokes kubectl with the validated isolated kubeconfig and a repo-relative manifest path.
	cmd := exec.CommandContext(t.Context(), "kubectl", "--kubeconfig", e.cfg.Kubeconfig, "apply", "-f", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl apply -f %s failed: %v\n%s", path, err, out)
	}
}

// dropSecurityPolicies deletes the ValidatingAdmissionPolicyBinding and
// ValidatingAdmissionPolicy objects of both config/security/ guardrails.
func dropSecurityPolicies(t *testing.T, e *testEnv) {
	t.Helper()
	bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, name := range []string{vapImmutableSpecPolicy, vapLifecycleDeletePolicy, vapTenantAnnotationsPolicy} {
		_ = e.kube.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Delete(bgCtx, name, metav1.DeleteOptions{})
		_ = e.kube.AdmissionregistrationV1().ValidatingAdmissionPolicies().Delete(bgCtx, name, metav1.DeleteOptions{})
	}
}

// grantVAPTestRBAC binds the RBAC the impersonated users need: admission runs
// after authorization, so a request the user may not make never reaches the
// policies. Mirrors grantVAPTestRoles of the envtest suite; the controller SA
// keeps its production permissions on top of this test-scoped grant.
func grantVAPTestRBAC(t *testing.T, e *testEnv, ns string) {
	t.Helper()
	ctx := t.Context()
	controllerRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-vap-controller-grant"},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"kworkerd.io"}, Resources: []string{"workers", "clusterstores"}, Verbs: []string{"get", "list", "create", "update", "patch", "delete"}},
			{APIGroups: []string{"kworkerd.io"}, Resources: []string{"workers/status", "clusterstores/status", "workers/scale", "workers/finalizers", "clusterstores/finalizers"}, Verbs: []string{"get", "update", "patch"}},
		},
	}
	controllerBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-vap-controller-grant"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: controllerRole.Name},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: controllerSAUsername}},
	}
	tenantRole := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "e2e-vap-tenant-grant"},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"kworkerd.io"}, Resources: []string{"workers"}, Verbs: []string{"get", "list", "create", "update", "patch", "delete"}},
		},
	}
	tenantBinding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "e2e-vap-tenant-grant"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: tenantRole.Name},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: "tenant-dev"}},
	}
	for _, obj := range []ctrlclient.Object{controllerRole, controllerBinding, tenantRole, tenantBinding} {
		if err := e.client.Create(ctx, obj); err != nil {
			t.Fatalf("creating VAP test RBAC %s: %v", obj.GetName(), err)
		}
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, obj := range []ctrlclient.Object{controllerBinding, controllerRole, tenantBinding, tenantRole} {
			_ = e.client.Delete(bgCtx, obj)
		}
	})
}

// expectVAPDenied requires the operation to be denied with the message the
// policy states, proving the policy (not RBAC) refused the request.
func expectVAPDenied(t *testing.T, what, message string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s was allowed, want a denial saying %q", what, message)
	}
	if !strings.Contains(err.Error(), message) {
		t.Fatalf("%s was denied with %q, want a denial saying %q", what, err.Error(), message)
	}
}

// waitForSAEnforcement polls a label update of the probe Worker as the
// controller SA until the immutable-spec policy denies it: the API server
// enforces the policies through informers, so enforcement can lag the apply.
// The label value alternates so every poll is a real change.
func waitForSAEnforcement(t *testing.T, sa ctrlclient.Client, ns, name string) {
	t.Helper()
	ctx := t.Context()
	key := types.NamespacedName{Namespace: ns, Name: name}
	i := 0
	err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		var w v1alpha1.Worker
		if err := sa.Get(ctx, key, &w); err != nil {
			return false, err
		}
		i++
		changed := w.DeepCopy()
		if changed.Labels == nil {
			changed.Labels = map[string]string{}
		}
		changed.Labels["e2e-vap.example.com/probe"] = strconv.Itoa(i % 2)
		err := sa.Update(ctx, changed)
		if err == nil {
			return false, nil
		}
		return strings.Contains(err.Error(), vapMsgLabels), nil
	})
	if err != nil {
		t.Fatalf("the immutable-spec policy was not enforced against the controller SA within 30s: %v", err)
	}
	// Independently poll the lifecycle-delete policy via DryRun: All DELETE
	// so the two VAP informers cannot race before testing sa.Delete.
	err = wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		var w v1alpha1.Worker
		if err := sa.Get(ctx, key, &w); err != nil {
			return false, err
		}
		err := sa.Delete(ctx, &w, ctrlclient.DryRunAll)
		if err == nil {
			return false, nil
		}
		return strings.Contains(err.Error(), vapMsgLifecycleDelete), nil
	})
	if err != nil {
		t.Fatalf("the lifecycle-delete policy was not enforced against the controller SA within 30s: %v", err)
	}
}

// waitForTenantEnforcement polls a protected-annotation update as the tenant
// until the tenant-annotations policy denies it, on a dedicated probe Worker
// that is deleted afterwards (DELETE is matched by neither policy). The
// annotation value alternates between inert values so every poll is a real
// change and a value that lands before enforcement stays harmless.
func waitForTenantEnforcement(t *testing.T, e *testEnv, tenant ctrlclient.Client, ns, storeName string) {
	t.Helper()
	ctx := t.Context()
	probe := inlineWorker(ns, "vap-tenant-probe", storeName, 1, helloInlineCode)
	createWorker(t, e, probe)
	key := types.NamespacedName{Namespace: ns, Name: probe.Name}
	i := 0
	err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		var w v1alpha1.Worker
		if err := tenant.Get(ctx, key, &w); err != nil {
			return false, err
		}
		i++
		changed := w.DeepCopy()
		if changed.Annotations == nil {
			changed.Annotations = map[string]string{}
		}
		changed.Annotations[annotationSkipPurge] = strconv.Itoa(i % 2)
		err := tenant.Update(ctx, changed)
		if err == nil {
			return false, nil
		}
		return strings.Contains(err.Error(), vapMsgTenantChange), nil
	})
	_ = e.client.Delete(ctx, &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: probe.Name}})
	if err != nil {
		t.Fatalf("the tenant-annotations policy was not enforced against tenant-dev within 30s: %v", err)
	}
}

// TestE2EValidatingAdmissionPolicy is a PASS1 test: it never mutates the
// manager Deployment. It applies the opt-in guardrails of config/security/
// and proves live that the immutable-spec policy denies the controller
// service account spec, label, annotation, and ownerReference updates on
// Workers and ClusterStores while finalizers, /status, and /scale stay
// writable, and that the tenant-annotation policy denies a non-admin tenant
// the operator annotations while normal annotations stay writable.
func TestE2EValidatingAdmissionPolicy(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-vap-store", false)
	ns := e.newNamespace(t, "e2e-vap", true)

	w := inlineWorker(ns, "vap-w", "e2e-vap-store", 1, helloInlineCode)
	createWorker(t, e, w)
	waitWorkerReady(t, e, ns, "vap-w", 3*time.Minute)

	grantVAPTestRBAC(t, e, ns)

	root := repoRoot(t)
	for _, rel := range []string{
		filepath.Join("config", "security", "validatingadmissionpolicy.yaml"),
		filepath.Join("config", "security", "tenant-annotations-policy.yaml"),
	} {
		applyManifest(t, e, filepath.Join(root, rel))
	}
	// Registered last so LIFO drops the policies before the RBAC grant, the
	// namespace, and the store are torn down.
	t.Cleanup(func() { dropSecurityPolicies(t, e) })

	sa := impersonatingClient(t, e, controllerSAUsername)
	tenant := impersonatingClient(t, e, "tenant-dev", "system:authenticated")

	waitForSAEnforcement(t, sa, ns, "vap-w")
	waitForTenantEnforcement(t, e, tenant, ns, "e2e-vap-store")

	workerKey := types.NamespacedName{Namespace: ns, Name: "vap-w"}
	storeKey := types.NamespacedName{Name: "e2e-vap-store"}

	// --- The controller SA cannot change spec, labels, annotations, or
	// ownerReferences of a Worker or a ClusterStore. ---
	var wCur v1alpha1.Worker
	if err := sa.Get(ctx, workerKey, &wCur); err != nil {
		t.Fatal(err)
	}
	changedW := wCur.DeepCopy()
	changedW.Spec.Source.Inline.Code = "export default { fetch() { return new Response('vap-denied') } };\n"
	expectVAPDenied(t, "the controller SA update of the Worker spec", vapMsgSpec, sa.Update(ctx, changedW))

	if err := sa.Get(ctx, workerKey, &wCur); err != nil {
		t.Fatal(err)
	}
	changedW = wCur.DeepCopy()
	if changedW.Labels == nil {
		changedW.Labels = map[string]string{}
	}
	changedW.Labels["e2e-vap.example.com/denied"] = "1"
	expectVAPDenied(t, "the controller SA update of the Worker labels", vapMsgLabels, sa.Update(ctx, changedW))

	if err := sa.Get(ctx, workerKey, &wCur); err != nil {
		t.Fatal(err)
	}
	changedW = wCur.DeepCopy()
	if changedW.Annotations == nil {
		changedW.Annotations = map[string]string{}
	}
	changedW.Annotations["e2e-vap.example.com/denied"] = "1"
	expectVAPDenied(t, "the controller SA update of the Worker annotations", vapMsgAnnotations, sa.Update(ctx, changedW))

	if err := sa.Get(ctx, workerKey, &wCur); err != nil {
		t.Fatal(err)
	}
	changedW = wCur.DeepCopy()
	changedW.OwnerReferences = append(changedW.OwnerReferences, metav1.OwnerReference{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Name:       "e2e-vap-dummy",
		UID:        types.UID("12345678-1234-1234-1234-123456789012"),
	})
	expectVAPDenied(t, "the controller SA update of the Worker ownerReferences", vapMsgOwners, sa.Update(ctx, changedW))

	var sCur v1alpha1.ClusterStore
	if err := sa.Get(ctx, storeKey, &sCur); err != nil {
		t.Fatal(err)
	}
	changedS := sCur.DeepCopy()
	changedS.Spec.IsDefault = ptr.To(true)
	expectVAPDenied(t, "the controller SA update of the ClusterStore spec", vapMsgSpec, sa.Update(ctx, changedS))

	if err := sa.Get(ctx, storeKey, &sCur); err != nil {
		t.Fatal(err)
	}
	changedS = sCur.DeepCopy()
	if changedS.Labels == nil {
		changedS.Labels = map[string]string{}
	}
	changedS.Labels["e2e-vap.example.com/denied"] = "1"
	expectVAPDenied(t, "the controller SA update of the ClusterStore labels", vapMsgLabels, sa.Update(ctx, changedS))

	if err := sa.Get(ctx, storeKey, &sCur); err != nil {
		t.Fatal(err)
	}
	changedS = sCur.DeepCopy()
	if changedS.Annotations == nil {
		changedS.Annotations = map[string]string{}
	}
	changedS.Annotations["e2e-vap.example.com/denied"] = "1"
	expectVAPDenied(t, "the controller SA update of the ClusterStore annotations", vapMsgAnnotations, sa.Update(ctx, changedS))

	if err := sa.Get(ctx, storeKey, &sCur); err != nil {
		t.Fatal(err)
	}
	changedS = sCur.DeepCopy()
	changedS.OwnerReferences = append(changedS.OwnerReferences, metav1.OwnerReference{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Name:       "e2e-vap-dummy",
		UID:        types.UID("12345678-1234-1234-1234-123456789012"),
	})
	expectVAPDenied(t, "the controller SA update of the ClusterStore ownerReferences", vapMsgOwners, sa.Update(ctx, changedS))
	t.Log("vap_controller_sa_denied_ok=yes")

	// --- The controller SA keeps finalizers, /status, and /scale writable
	// (the subresources and metadata.finalizers are intentionally not covered
	// by the policy). ---
	const dummyFinalizer = "example.com/e2e-vap-dummy"
	patchWorkerFinalizers := func(add, remove []string) error {
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var cur v1alpha1.Worker
			if err := sa.Get(ctx, workerKey, &cur); err != nil {
				return err
			}
			next := cur.DeepCopy()
			for _, f := range add {
				if !slices.Contains(next.Finalizers, f) {
					next.Finalizers = append(next.Finalizers, f)
				}
			}
			for _, f := range remove {
				next.Finalizers = slices.DeleteFunc(next.Finalizers, func(x string) bool { return x == f })
			}
			if slices.Equal(next.Finalizers, cur.Finalizers) {
				return nil
			}
			return sa.Patch(ctx, next, ctrlclient.MergeFrom(&cur))
		})
	}
	if err := patchWorkerFinalizers([]string{dummyFinalizer}, nil); err != nil {
		t.Fatalf("the controller SA adding a dummy finalizer was refused: %v", err)
	}
	if err := patchWorkerFinalizers(nil, []string{dummyFinalizer}); err != nil {
		t.Fatalf("the controller SA removing the dummy finalizer was refused: %v", err)
	}

	// /status: a no-op status write (the controller owns the content).
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := sa.Get(ctx, workerKey, &cur); err != nil {
			return err
		}
		return sa.Status().Update(ctx, &cur)
	}); err != nil {
		t.Fatalf("the controller SA update of the Worker /status was refused: %v", err)
	}

	// /scale: a no-op scale write at the current replica count.
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := sa.Get(ctx, workerKey, &cur); err != nil {
			return err
		}
		scale := &autoscalingv1.Scale{}
		if err := sa.SubResource("scale").Get(ctx, &cur, scale); err != nil {
			return err
		}
		return sa.SubResource("scale").Update(ctx, &cur, ctrlclient.WithSubResourceBody(scale))
	}); err != nil {
		t.Fatalf("the controller SA update of the Worker /scale was refused: %v", err)
	}
	t.Log("vap_controller_sa_finalizers_status_scale_ok=yes")

	// --- v0.5.0 lifecycle-delete guardrail: controller SA DELETE is denied
	// without spec.lifecycle and allowed when spec.lifecycle is set. ---
	var nonExpW v1alpha1.Worker
	if err := sa.Get(ctx, workerKey, &nonExpW); err != nil {
		t.Fatal(err)
	}
	expectVAPDenied(t, "the controller SA DELETE of a non-lifecycle Worker", vapMsgLifecycleDelete, sa.Delete(ctx, &nonExpW))

	expW := inlineWorker(ns, "vap-expiring-w", "e2e-vap-store", 1, helloInlineCode)
	expW.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{TTLAfterCreated: ptr.To("1h")}
	if err := e.client.Create(ctx, expW); err != nil {
		t.Fatalf("creating expiring VAP Worker: %v", err)
	}
	if err := sa.Delete(ctx, expW); err != nil {
		t.Fatalf("the controller SA DELETE of a lifecycle-bearing Worker was refused: %v", err)
	}
	t.Log("vap_lifecycle_delete_ok=yes")

	// --- The tenant policy: a non-admin tenant cannot set the operator
	// annotations on CREATE or UPDATE, but normal annotations stay writable. ---
	for _, ann := range []string{annotationSkipPurge, annotationRolloutPause, annotationPinStoreUID} {
		candidate := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   ns,
				Name:        "vap-tenant-" + strings.TrimPrefix(ann, "kworkerd.io/"),
				Annotations: map[string]string{ann: "true"},
			},
			Spec: v1alpha1.WorkerSpec{
				Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: helloInlineCode}},
			},
		}
		expectVAPDenied(t, "the tenant CREATE with "+ann, vapMsgTenantSet, tenant.Create(ctx, candidate))
	}
	for _, ann := range []string{annotationSkipPurge, annotationRolloutPause, annotationPinStoreUID} {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var cur v1alpha1.Worker
			if err := tenant.Get(ctx, workerKey, &cur); err != nil {
				return err
			}
			changed := cur.DeepCopy()
			if changed.Annotations == nil {
				changed.Annotations = map[string]string{}
			}
			changed.Annotations[ann] = "true"
			return tenant.Update(ctx, changed)
		})
		expectVAPDenied(t, "the tenant UPDATE adding "+ann, vapMsgTenantChange, err)
	}

	okWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        "vap-tenant-ok",
			Annotations: map[string]string{"app.example.com/team": "core"},
		},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: helloInlineCode}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To("e2e-vap-store"), DeletionPolicy: ptr.To("Retain")},
		},
	}
	if err := tenant.Create(ctx, okWorker); err != nil {
		t.Fatalf("the tenant CREATE with a normal annotation was refused: %v", err)
	}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := tenant.Get(ctx, workerKey, &cur); err != nil {
			return err
		}
		changed := cur.DeepCopy()
		if changed.Annotations == nil {
			changed.Annotations = map[string]string{}
		}
		changed.Annotations["app.example.com/team"] = "core"
		return tenant.Update(ctx, changed)
	}); err != nil {
		t.Fatalf("the tenant UPDATE with a normal annotation was refused: %v", err)
	}
	t.Log("vap_tenant_annotations_ok=yes")
	t.Log("validating_admission_policy_ok=yes")
}

// waitWorkerReadyOnImage polls until the Worker is Ready and its
// status.reconciledRevision.workerdImage equals wantImage.
func waitWorkerReadyOnImage(t *testing.T, e *testEnv, ns, name, wantImage string, timeout time.Duration) *v1alpha1.Worker {
	t.Helper()
	var w v1alpha1.Worker
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &w); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		st, _, _ := condStatus(w.Status.Conditions, "Ready")
		if w.Status.ObservedGeneration == nil || *w.Status.ObservedGeneration != w.Generation ||
			w.Status.Phase == nil || *w.Status.Phase != "Ready" || st != "True" {
			return false, nil
		}
		return w.Status.ReconciledRevision != nil && w.Status.ReconciledRevision.WorkerdImage != nil &&
			*w.Status.ReconciledRevision.WorkerdImage == wantImage, nil
	})
	if err != nil {
		t.Fatalf("Worker %s/%s did not become Ready on workerd image %s within %s: %v (phase=%v conds=%+v rev=%+v)",
			ns, name, wantImage, timeout, err, w.Status.Phase, w.Status.Conditions, w.Status.ReconciledRevision)
	}
	return &w
}

// setWorkerAnnotation sets one annotation on a Worker with optimistic locking.
func setWorkerAnnotation(t *testing.T, e *testEnv, ns, name, key, value string) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, &cur); err != nil {
			return err
		}
		if cur.Annotations == nil {
			cur.Annotations = map[string]string{}
		}
		cur.Annotations[key] = value
		return e.client.Update(t.Context(), &cur)
	})
	if err != nil {
		t.Fatalf("setting annotation %s=%q on Worker %s/%s: %v", key, value, ns, name, err)
	}
}

// removeWorkerAnnotation removes one annotation from a Worker.
func removeWorkerAnnotation(t *testing.T, e *testEnv, ns, name, key string) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, &cur); err != nil {
			return err
		}
		if cur.Annotations == nil {
			return nil
		}
		delete(cur.Annotations, key)
		return e.client.Update(t.Context(), &cur)
	})
	if err != nil {
		t.Fatalf("removing annotation %s from Worker %s/%s: %v", key, ns, name, err)
	}
}

// scaleWorker patches the Worker /scale subresource to the given replicas.
func scaleWorker(t *testing.T, e *testEnv, ns, name string, replicas int32) {
	t.Helper()
	payload := fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas)
	if err := e.client.SubResource("scale").Patch(t.Context(), &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
	}, ctrlclient.RawPatch(types.MergePatchType, []byte(payload)), ctrlclient.FieldOwner("e2e-scaler")); err != nil {
		t.Fatalf("patching Worker %s/%s /scale to %d: %v", ns, name, replicas, err)
	}
}

// fleetBlockedValue extracts the value of the kworkerd_fleet_rollout_blocked
// series carrying the given channel and reason labels from a /metrics body.
func fleetBlockedValue(body, channel, reason string) (float64, bool) {
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "kworkerd_fleet_rollout_blocked{") {
			continue
		}
		if !strings.Contains(line, `channel="`+channel+`"`) || !strings.Contains(line, `reason="`+reason+`"`) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		return v, true
	}
	return 0, false
}

// waitFleetBlockedMetric requires at least one manager pod's /metrics to
// expose kworkerd_fleet_rollout_blocked{channel=...,reason=...} >= 1. The
// gate state lives on the leader, so every manager pod is scraped through a
// loopback port-forward (the metrics endpoint binds 127.0.0.1:8080).
func waitFleetBlockedMetric(t *testing.T, e *testEnv, channel, reason string, timeout time.Duration) {
	t.Helper()
	ctx := t.Context()
	lastSeen := "no manager pods"
	err := wait.PollUntilContextTimeout(ctx, 3*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		pods, err := e.kube.CoreV1().Pods(managerNamespace).List(ctx, metav1.ListOptions{LabelSelector: managerSelector})
		if err != nil {
			return false, err
		}
		for i := range pods.Items {
			port, cleanup, perr := startKubectlPortForward(e.cfg.Kubeconfig, managerNamespace, pods.Items[i].Name, 8080)
			if perr != nil {
				lastSeen = perr.Error()
				continue
			}
			code, body, gerr := httpGetLocal(ctx, fmt.Sprintf("http://127.0.0.1:%d/metrics", port), 5*time.Second)
			cleanup()
			if gerr != nil || code != 200 {
				lastSeen = fmt.Sprintf("pod %s code=%d err=%v", pods.Items[i].Name, code, gerr)
				continue
			}
			v, ok := fleetBlockedValue(body, channel, reason)
			if ok && v >= 1 {
				return true, nil
			}
			if ok {
				lastSeen = fmt.Sprintf("pod %s value=%v", pods.Items[i].Name, v)
			} else {
				lastSeen = fmt.Sprintf("pod %s series absent", pods.Items[i].Name)
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("no manager pod exposed kworkerd_fleet_rollout_blocked{channel=%q,reason=%q} >= 1 within %s (last: %s): %v",
			channel, reason, timeout, lastSeen, err)
	}
}

// TestE2EStoreUIDPinningAndUpgrade is a PASS2 test: it swaps the manager and
// stager to the previous release (v0.3.0) and back (the Deployment is
// restored by snapshotAndRestoreManager in t.Cleanup) and proves the v0.4.0
// storeUID pinning live: a Worker bound under v0.3.0 holds no
// status.storeUID, is never auto-backfilled, keeps serving, and fails its
// Purge closed until the operator sets the verified kworkerd.io/pin-store-uid
// annotation; a Worker bound under HEAD fails closed with StoreMismatch when
// its store is recreated under the same name (new UID) instead of silently
// rebinding or re-claiming the store.
func TestE2EStoreUIDPinningAndUpgrade(t *testing.T) {
	e := loadMatrixEnv(t)
	if e.cfg.ManagerPrevImage == "" || e.cfg.StagerPrevImage == "" {
		t.Skip("E2E_MANAGER_PREV_IMAGE/E2E_STAGER_PREV_IMAGE unset (PREV_COMMIT absent in git history; ensure fetch-depth: 0 or set PREV_COMMIT)")
	}
	ctx := t.Context()

	store := createS3Store(t, e, "store-uid-legacy", false)
	ns := e.newNamespace(t, "e2e-storeuid", true)
	// Registered AFTER ClusterStore/newNamespace so LIFO restores the HEAD
	// manager before deleting Workers/namespaces.
	snapshotAndRestoreManager(t, e)

	// Swap manager + stager to the previous release (v0.3.0).
	dumpManagerLogs(t, e, "storeuid-before-prev-swap")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		c.Image = e.cfg.ManagerPrevImage
		setContainerEnv(c, "STAGER_IMAGE", e.cfg.StagerPrevImage)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	// A Worker bound under v0.3.0 holds no status.storeUID.
	legacyW := inlineWorker(ns, "legacy-w", "store-uid-legacy", 1, helloInlineCode)
	legacyW.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	createWorker(t, e, legacyW)
	readyLegacy := waitWorkerReady(t, e, ns, "legacy-w", 3*time.Minute)
	if readyLegacy.Status.StoreUID != nil && *readyLegacy.Status.StoreUID != "" {
		t.Fatalf("legacy-w bound under v0.3.0 holds status.storeUID %q, want unset", *readyLegacy.Status.StoreUID)
	}

	// Upgrade manager + stager back to HEAD.
	dumpManagerLogs(t, e, "storeuid-before-head-swap")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		c.Image = e.cfg.ManagerImage
		setContainerEnv(c, "STAGER_IMAGE", e.cfg.StagerImage)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	// legacy-w keeps serving: wait for its Deployment to roll to the HEAD
	// stager image, then probe HTTP through the Service.
	err := wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		dep, derr := e.kube.AppsV1().Deployments(ns).Get(ctx, "legacy-w", metav1.GetOptions{})
		if derr != nil {
			return false, nil
		}
		if dep.Status.ObservedGeneration < dep.Generation || dep.Status.UpdatedReplicas != 1 || dep.Status.ReadyReplicas != 1 {
			return false, nil
		}
		for _, ic := range dep.Spec.Template.Spec.InitContainers {
			if ic.Name == "stage" && ic.Image == e.cfg.StagerImage {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("Deployment legacy-w did not converge to the HEAD stager image %s: %v", e.cfg.StagerImage, err)
	}
	res := runProbeJob(t, e, ns, "probe-legacy-w", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "legacy-w", "/legacy")), probeOptions{})
	if !res.Succeeded || !strings.Contains(res.Logs, "hello from kworkerd: /legacy") {
		t.Fatalf("legacy-w stopped serving after the upgrade: ok=%v rc=%d logs=%q", res.Succeeded, res.ExitCode, res.Logs)
	}

	// No auto-backfill: status.storeUID stays unset and a Warning
	// StoreUIDUnpinned Event (events.k8s.io/v1) is emitted.
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		events, lerr := e.kube.EventsV1().Events(ns).List(ctx, metav1.ListOptions{})
		if lerr != nil {
			return false, lerr
		}
		for _, ev := range events.Items {
			if ev.Regarding.Kind == "Worker" && ev.Regarding.Name == "legacy-w" &&
				ev.Type == "Warning" && ev.Reason == "StoreUIDUnpinned" {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("legacy-w did not emit the Warning StoreUIDUnpinned Event: %v", err)
	}
	var legacyNow v1alpha1.Worker
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "legacy-w"}, &legacyNow); err != nil {
		t.Fatal(err)
	}
	if legacyNow.Status.StoreUID != nil && *legacyNow.Status.StoreUID != "" {
		t.Fatalf("legacy-w status.storeUID was auto-backfilled to %q, want unset", *legacyNow.Status.StoreUID)
	}
	t.Log("store_uid_no_autobackfill_ok=yes")

	// Deleting legacy-w holds the purge finalizer: PurgeFailed names
	// status.storeUID.
	delBG := metav1.DeletePropagationBackground
	if err := e.client.Delete(ctx, &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "legacy-w"}},
		&ctrlclient.DeleteOptions{PropagationPolicy: &delBG}); err != nil {
		t.Fatal(err)
	}
	waitWorkerCondition(t, e, ns, "legacy-w", "Ready", "False", "PurgeFailed", 3*time.Minute)
	var held v1alpha1.Worker
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "legacy-w"}, &held); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(held.Finalizers, finalizerPurgePrefix) {
		t.Fatalf("legacy-w lost the purge finalizer %v while PurgeFailed", held.Finalizers)
	}
	_, _, purgeMsg := condStatus(held.Status.Conditions, "Ready")
	if !strings.Contains(purgeMsg, "status.storeUID") {
		t.Fatalf("legacy-w PurgeFailed message %q does not name status.storeUID", purgeMsg)
	}

	// The verified pin-store-uid annotation unblocks the purge and legacy-w
	// is deleted cleanly.
	storeUID := string(store.UID)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "legacy-w"}, &cur); err != nil {
			return err
		}
		if cur.Annotations == nil {
			cur.Annotations = map[string]string{}
		}
		cur.Annotations[annotationPinStoreUID] = storeUID
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatalf("setting %s on legacy-w: %v", annotationPinStoreUID, err)
	}
	waitWorkerGone(t, e, ns, "legacy-w", 4*time.Minute)
	t.Log("store_uid_legacy_pin_ok=yes")

	// --- Second subtest (under the HEAD manager): a store recreated under
	// the same name holds a new UID and the bound Worker fails closed. ---
	store2 := createS3Store(t, e, "store-uid-recreate", false)
	recreateW := inlineWorker(ns, "recreate-w", "store-uid-recreate", 1, helloInlineCode)
	recreateW.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	createWorker(t, e, recreateW)
	readyRecreate := waitWorkerReady(t, e, ns, "recreate-w", 3*time.Minute)
	if readyRecreate.Status.StoreUID == nil || *readyRecreate.Status.StoreUID != string(store2.UID) {
		t.Fatalf("recreate-w status.storeUID = %v, want the store UID %s", readyRecreate.Status.StoreUID, string(store2.UID))
	}
	oldStoreUID := string(store2.UID)

	// Force-delete the store: delete first (a deleting object refuses new
	// finalizers, so the bound Worker cannot re-claim it in the window), then
	// strip the InUse finalizer manually.
	if err := e.client.Delete(ctx, &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: "store-uid-recreate"}}); err != nil {
		t.Fatal(err)
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.ClusterStore
		if err := e.client.Get(ctx, types.NamespacedName{Name: "store-uid-recreate"}, &cur); err != nil {
			return err
		}
		return e.client.Patch(ctx, &cur, ctrlclient.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`)))
	})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("stripping the finalizers of ClusterStore store-uid-recreate: %v", err)
	}
	waitObjectGone(t, func(ctx context.Context) error {
		var cs v1alpha1.ClusterStore
		return e.client.Get(ctx, types.NamespacedName{Name: "store-uid-recreate"}, &cs)
	}, "ClusterStore/store-uid-recreate", 90*time.Second)

	// Recreate the same name with the same bucket: a new UID.
	store2new := createS3Store(t, e, "store-uid-recreate", false)
	if string(store2new.UID) == oldStoreUID {
		t.Fatalf("recreated ClusterStore store-uid-recreate kept UID %s", oldStoreUID)
	}

	// recreate-w fails closed: StoreReady=False/StoreMismatch, never rebinds
	// (status.storeUID stays the original UID) and never re-claims the store.
	waitWorkerCondition(t, e, ns, "recreate-w", "StoreReady", "False", "StoreMismatch", 2*time.Minute)
	waitWorkerCondition(t, e, ns, "recreate-w", "Ready", "False", "StoreMismatch", 30*time.Second)
	var rw v1alpha1.Worker
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate-w"}, &rw); err != nil {
		t.Fatal(err)
	}
	if rw.Status.StoreUID == nil || *rw.Status.StoreUID != oldStoreUID {
		t.Fatalf("recreate-w status.storeUID = %v, want the original %s (no rebind)", rw.Status.StoreUID, oldStoreUID)
	}
	var newStore v1alpha1.ClusterStore
	if err := e.client.Get(ctx, types.NamespacedName{Name: "store-uid-recreate"}, &newStore); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(newStore.Finalizers, finalizerStoreInUse) {
		t.Fatalf("recreated ClusterStore store-uid-recreate was re-claimed with the InUse finalizer: %v", newStore.Finalizers)
	}

	// Clean up recreate-w through the skip-purge-on-delete escape hatch.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate-w"}, &cur); err != nil {
			return err
		}
		if cur.Annotations == nil {
			cur.Annotations = map[string]string{}
		}
		cur.Annotations[annotationSkipPurge] = "true"
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatalf("setting %s on recreate-w: %v", annotationSkipPurge, err)
	}
	if err := e.client.Delete(ctx, &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "recreate-w"}},
		&ctrlclient.DeleteOptions{PropagationPolicy: &delBG}); err != nil {
		t.Fatal(err)
	}
	waitWorkerGone(t, e, ns, "recreate-w", 2*time.Minute)
	t.Log("store_uid_recreate_mismatch_ok=yes")
	t.Log("store_uid_pinning_and_upgrade_ok=yes")
}

// TestE2EFleetRolloutGate is a PASS2 test: it mutates the manager Deployment
// (restored by snapshotAndRestoreManager in t.Cleanup) to enable the fleet
// rollout gate and proves live the pause annotation, the concurrency bound,
// and the (channel, image) circuit breaker, including the
// kworkerd_fleet_rollout_blocked metrics on the manager /metrics endpoint.
func TestE2EFleetRolloutGate(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-gate-store", false)
	ns := e.newNamespace(t, "e2e-gate", true)
	// Registered AFTER ClusterStore/newNamespace so LIFO restores the HEAD
	// manager before deleting Workers/namespaces.
	snapshotAndRestoreManager(t, e)

	// Enable the gate: one concurrent fleet rollout, the circuit breaker on,
	// and a canary channel pinned at the current workerd image.
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		c.Args = append(c.Args,
			"--max-concurrent-fleet-rollouts=1",
			"--halt-rollout-on-degraded=true",
			"--workerd-image-channels=canary="+e.cfg.WorkerdImage,
		)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	// Three 1-replica Workers on the default stable channel (WorkerdImage).
	for _, name := range []string{"g-1", "g-2", "g-3"} {
		createWorker(t, e, inlineWorker(ns, name, "e2e-gate-store", 1, helloInlineCode))
	}
	for _, name := range []string{"g-1", "g-2", "g-3"} {
		waitWorkerReady(t, e, ns, name, 3*time.Minute)
	}

	// Pause g-3, then promote stable to the v2 workerd image.
	setWorkerAnnotation(t, e, ns, "g-3", annotationRolloutPause, "true")
	dumpManagerLogs(t, e, "gate-before-stable-v2")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		setContainerEnv(&dep.Spec.Template.Spec.Containers[0], "WORKERD_IMAGE", e.cfg.WorkerdV2Image)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	// g-3 holds: FleetAvailable=Unknown/RolloutPaused, phase RollingOut, and
	// reconciledRevision still on the old image (the rollout never applied).
	waitWorkerCondition(t, e, ns, "g-3", "FleetAvailable", "Unknown", "RolloutPaused", 2*time.Minute)
	var g3 v1alpha1.Worker
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "g-3"}, &g3); err != nil {
		t.Fatal(err)
	}
	if g3.Status.Phase == nil || *g3.Status.Phase != "RollingOut" {
		t.Fatalf("g-3 status.phase = %v, want RollingOut", g3.Status.Phase)
	}
	if g3.Status.ReconciledRevision == nil || g3.Status.ReconciledRevision.WorkerdImage == nil ||
		*g3.Status.ReconciledRevision.WorkerdImage != e.cfg.WorkerdImage {
		t.Fatalf("g-3 reconciledRevision = %+v, want workerdImage %s", g3.Status.ReconciledRevision, e.cfg.WorkerdImage)
	}

	// g-1 and g-2 roll out cleanly to the v2 image, one at a time (the
	// concurrency bound of 1 queues the second).
	for _, name := range []string{"g-1", "g-2"} {
		waitWorkerReadyOnImage(t, e, ns, name, e.cfg.WorkerdV2Image, 5*time.Minute)
	}

	// The blocked-rollout metric is exposed while g-3 is paused.
	waitFleetBlockedMetric(t, e, "stable", "paused", 90*time.Second)

	// Unpause g-3: it rolls out to the v2 image and becomes Ready.
	removeWorkerAnnotation(t, e, ns, "g-3", annotationRolloutPause)
	waitWorkerReadyOnImage(t, e, ns, "g-3", e.cfg.WorkerdV2Image, 5*time.Minute)
	t.Log("fleet_rollout_gate_pause_ok=yes")

	// --- Circuit breaker ---
	// cb-wait is a healthy canary Worker on the old image, paused so its
	// rollout cannot win the race against cb-bad below.
	cbWait := inlineWorker(ns, "cb-wait", "e2e-gate-store", 1, helloInlineCode)
	cbWait.Spec.Runtime.Channel = ptr.To("canary")
	createWorker(t, e, cbWait)
	waitWorkerReadyOnImage(t, e, ns, "cb-wait", e.cfg.WorkerdImage, 3*time.Minute)
	setWorkerAnnotation(t, e, ns, "cb-wait", annotationRolloutPause, "true")

	// Promote canary to the v2 image, replacing the existing channel arg in
	// place so the Deployment never carries duplicate channel flags.
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		want := "--workerd-image-channels=canary=" + e.cfg.WorkerdV2Image
		replaced := false
		for i, a := range c.Args {
			if strings.HasPrefix(a, "--workerd-image-channels=") {
				c.Args[i] = want
				replaced = true
			}
		}
		if !replaced {
			c.Args = append(c.Args, want)
		}
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	// cb-bad is created after the promotion, so its initial creation starts
	// directly on the v2 image; its crashloop trips the circuit breaker for
	// (canary, v2) before cb-wait ever evaluates its rollout.
	cbBad := inlineWorker(ns, "cb-bad", "e2e-gate-store", 1, `import { missing } from "./does-not-exist.js";
export default { fetch() { return new Response(missing); } };
`)
	cbBad.Spec.Runtime.Channel = ptr.To("canary")
	createWorker(t, e, cbBad)
	waitWorkerCondition(t, e, ns, "cb-bad", "FleetAvailable", "False", "WorkerdCrashLoop", 3*time.Minute)
	// Confirm cb-bad actually runs the v2 image (the breaker key): the gate
	// records the breaker before the status write of the same reconcile.
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		dep, derr := e.kube.AppsV1().Deployments(ns).Get(ctx, "cb-bad", metav1.GetOptions{})
		if derr != nil {
			return false, nil
		}
		for _, c := range dep.Spec.Template.Spec.Containers {
			if c.Name == "workerd" && c.Image == e.cfg.WorkerdV2Image {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("cb-bad Deployment did not run the v2 workerd image %s: %v", e.cfg.WorkerdV2Image, err)
	}

	// Unpause cb-wait: the circuit breaker holds its rollout.
	removeWorkerAnnotation(t, e, ns, "cb-wait", annotationRolloutPause)
	waitWorkerCondition(t, e, ns, "cb-wait", "FleetAvailable", "Unknown", "RolloutHalted", 2*time.Minute)
	waitFleetBlockedMetric(t, e, "canary", "circuit_breaker", 90*time.Second)

	// Scale cb-bad to zero: the breaker clears, the halted waiter is woken,
	// and cb-wait rolls out cleanly to the v2 image.
	scaleWorker(t, e, ns, "cb-bad", 0)
	waitWorkerCondition(t, e, ns, "cb-bad", "Ready", "False", "ScaledToZero", 2*time.Minute)
	waitWorkerReadyOnImage(t, e, ns, "cb-wait", e.cfg.WorkerdV2Image, 5*time.Minute)
	t.Log("fleet_rollout_gate_circuit_breaker_ok=yes")
	t.Log("fleet_rollout_gate_ok=yes")
}
