package controller_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/discovery"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

func setStoreReady(t *testing.T, c ctrlclient.Client, store *v1alpha1.ClusterStore) {
	t.Helper()
	current := &v1alpha1.ClusterStore{}
	if err := c.Get(t.Context(), apitypes.NamespacedName{Name: store.Name}, current); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.WriteStatus(t.Context(), c, current, true, func(status controller.StatusNext) {
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondBucketReachable, controller.True, "", "ok"), current.GetGeneration(), time.Now())
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.True, "", "store ready"), current.GetGeneration(), time.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

func newStaticStoreForDeployment(t *testing.T, c ctrlclient.Client, name, bucket string, creds *v1alpha1.CredentialsSecretRef, ca *v1alpha1.CABundleConfigMapRef) *v1alpha1.ClusterStore {
	t.Helper()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket:               bucket,
			CredentialsSecretRef: creds,
			CABundleConfigMapRef: ca,
		},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), apitypes.NamespacedName{Name: name}, current); err != nil {
			return
		}
		if len(current.Finalizers) > 0 {
			patch := ctrlclient.MergeFrom(current.DeepCopy())
			current.Finalizers = nil
			_ = c.Patch(context.Background(), current, patch)
		}
		_ = c.Delete(context.Background(), current)
	})
	setStoreReady(t, c, store)
	return store
}

func createTestWorker(t *testing.T, c ctrlclient.Client, ns, name, storeName string, mutate func(*v1alpha1.Worker)) *v1alpha1.Worker {
	t.Helper()
	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{
					Code: "export default { fetch() { return new Response('ok') } }",
				},
			},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(storeName)},
		},
	}
	if mutate != nil {
		mutate(w)
	}
	if err := c.Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	return w
}

func newDepReconciler(credsNS string) *controller.WorkerReconciler {
	return controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: credsNS,
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
}

func reconcileDepWorker(t *testing.T, r *controller.WorkerReconciler, w *v1alpha1.Worker) (reconcile.Result, *v1alpha1.Worker) {
	t.Helper()
	res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil {
		t.Fatalf("Reconcile returned unexpected error: %v", err)
	}
	out := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), out); err != nil {
		t.Fatal(err)
	}
	return res, out
}

func expectFleetCond(t *testing.T, w *v1alpha1.Worker, condType, wantStatus, wantReason string) {
	t.Helper()
	got := controller.FindCondition(w.Status.Conditions, condType)
	if got == nil || got.Status != wantStatus || got.Reason != wantReason {
		t.Fatalf("%s = %+v, want (%s, %s)", condType, got, wantStatus, wantReason)
	}
}

func TestDeploymentCreateIdempotentAndRestrictedPSS(t *testing.T) {
	ns := envtest.UniqueName("dep-pss")
	if err := direct.Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: ns,
			Labels: map[string]string{
				"pod-security.kubernetes.io/enforce": "restricted",
				"pod-security.kubernetes.io/audit":   "restricted",
				"pod-security.kubernetes.io/warn":    "restricted",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, ns)
		_ = direct.DeleteAllOf(context.Background(), &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Pod{}, ctrlclient.InNamespace(ns))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})

	store := readyStore(t, direct, envtest.UniqueName("dep-pss-store"))
	r := newDepReconciler(envtest.UniqueName("dep-creds"))
	w := createTestWorker(t, direct, ns, "wk", store.Name, nil)

	res, out := reconcileDepWorker(t, r, w)
	if res.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want 0", res.RequeueAfter)
	}
	expectFleetCond(t, out, controller.CondClusterKeyReady, controller.True, "")
	expectFleetCond(t, out, controller.CondFleetAvailable, controller.Unknown, controller.ReasonReconciling)
	expectFleetCond(t, out, controller.CondReady, controller.Unknown, controller.ReasonReconciling)

	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatalf("Deployment not created: %v", err)
	}
	cm := &corev1.ConfigMap{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.SourceConfigMapName(w)}, cm); err != nil {
		t.Fatalf("source ConfigMap not created: %v", err)
	}
	if cm.Data["index.js"] != w.Spec.Source.Inline.Code {
		t.Fatalf("source ConfigMap index.js mismatch: %v", cm.Data)
	}

	// Pod derived from template must pass restricted PSS enforcement.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pss-probe", Namespace: ns, Labels: dep.Spec.Template.Labels},
		Spec:       *dep.Spec.Template.Spec.DeepCopy(),
	}
	if err := direct.Create(t.Context(), pod); err != nil {
		t.Fatalf("Pod rejected under restricted PSS: %v", err)
	}

	// Repeated reconcile must leave Deployment, ConfigMap, and Worker RVs unchanged.
	depRV := dep.ResourceVersion
	cmRV := cm.ResourceVersion
	workerRV := out.ResourceVersion
	_, out2 := reconcileDepWorker(t, r, out)
	dep2 := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(dep), dep2); err != nil {
		t.Fatal(err)
	}
	cm2 := &corev1.ConfigMap{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(cm), cm2); err != nil {
		t.Fatal(err)
	}
	if dep2.ResourceVersion != depRV || cm2.ResourceVersion != cmRV || out2.ResourceVersion != workerRV {
		t.Fatalf("repeated reconcile wrote: dep %s->%s, cm %s->%s, worker %s->%s",
			depRV, dep2.ResourceVersion, cmRV, cm2.ResourceVersion, workerRV, out2.ResourceVersion)
	}
}

func TestDeploymentSourceConfigMapLifecycleAndForeignKeys(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("dep-src-store"))
	r := newDepReconciler(envtest.UniqueName("dep-creds"))
	w := createTestWorker(t, direct, ns, "wk", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Source.Inline.WranglerJSON = ptr.To(`{"name":"wk","no_bundle":true}`)
	})

	reconcileDepWorker(t, r, w)
	cm := &corev1.ConfigMap{}
	cmKey := apitypes.NamespacedName{Namespace: ns, Name: controller.SourceConfigMapName(w)}
	if err := direct.Get(t.Context(), cmKey, cm); err != nil {
		t.Fatal(err)
	}
	if _, ok := cm.Data["wrangler.json"]; !ok {
		t.Fatalf("expected wrangler.json in %v", cm.Data)
	}

	// Add foreign keys (data + binaryData) as another manager; reconcile removes them.
	patch := ctrlclient.MergeFrom(cm.DeepCopy())
	cm.Data["extra.txt"] = "stray"
	cm.BinaryData = map[string][]byte{"extra.bin": []byte("bin")}
	if err := direct.Patch(t.Context(), cm, patch, ctrlclient.FieldOwner("other-tool")); err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil {
		t.Fatalf("expected nil error on foreign source key removal (OutcomeOf converts ErrConflict), got %v", err)
	}
	if res.RequeueAfter != controller.ConflictWait {
		t.Fatalf("expected RequeueAfter=%v after removing foreign source keys, got %v", controller.ConflictWait, res.RequeueAfter)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), cmKey, cm); err != nil {
		t.Fatal(err)
	}
	if _, has := cm.Data["extra.txt"]; has || len(cm.BinaryData) != 0 {
		t.Fatalf("foreign keys not removed from source ConfigMap: data=%v binary=%v", cm.Data, cm.BinaryData)
	}

	// Removing wranglerJson removes wrangler.json key from ConfigMap.
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	wPatch := ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Source.Inline.WranglerJSON = nil
	if err := direct.Patch(t.Context(), w, wPatch); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), cmKey, cm); err != nil {
		t.Fatal(err)
	}
	if _, has := cm.Data["wrangler.json"]; has || cm.Data["index.js"] == "" {
		t.Fatalf("wrangler.json should be removed while index.js stays: %v", cm.Data)
	}

	// Colliding index.js in binaryData is cleared via /binaryData removal and retried.
	binPatch := ctrlclient.RawPatch(apitypes.MergePatchType, []byte(`{"data":{"index.js":null},"binaryData":{"index.js":"Zm9yZWlnbg=="}}`))
	if err := direct.Patch(t.Context(), cm, binPatch, ctrlclient.FieldOwner("other-tool")); err != nil {
		t.Fatal(err)
	}
	res, err = r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil {
		t.Fatalf("expected nil error on binaryData collision removal, got %v", err)
	}
	if res.RequeueAfter != controller.ConflictWait {
		t.Fatalf("expected RequeueAfter=%v on binaryData collision, got %v", controller.ConflictWait, res.RequeueAfter)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), cmKey, cm); err != nil {
		t.Fatal(err)
	}
	if len(cm.BinaryData) != 0 || cm.Data["index.js"] != w.Spec.Source.Inline.Code {
		t.Fatalf("source ConfigMap not healed after binaryData collision: data=%v binary=%v", cm.Data, cm.BinaryData)
	}

	// Switching inline -> oci deletes the Managed <name>-source ConfigMap.
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	wPatch = ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Source = v1alpha1.WorkerSource{
		OCI: &v1alpha1.WorkerSourceOCI{
			Reference: "ghcr.io/acme/my-worker@sha256:" + strings.Repeat("c", 64),
		},
	}
	if err := direct.Patch(t.Context(), w, wPatch); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), cmKey, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected Managed source ConfigMap deleted on inline->oci, got %v", err)
	}
}

func TestDeploymentClearsOptionalFields(t *testing.T) {
	ns := harness.NewNamespace(t)
	rcName := envtest.UniqueName("dep-rc")
	rc := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: rcName}, Handler: "runc"}
	if err := direct.Create(t.Context(), rc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = direct.Delete(context.Background(), rc) })

	store := readyStore(t, direct, envtest.UniqueName("dep-clear-store"))
	r := newDepReconciler(envtest.UniqueName("dep-creds"))
	if err := direct.Create(t.Context(), &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wk-sa"},
	}); err != nil {
		t.Fatal(err)
	}
	w := createTestWorker(t, direct, ns, "wk", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Replicas:           ptr.To[int32](2),
			ServiceAccountName: ptr.To("wk-sa"),
			RuntimeClassName:   ptr.To(rcName),
			Tolerations:        []v1alpha1.Toleration{{Key: ptr.To("k"), Operator: ptr.To("Exists")}},
		}
	})

	reconcileDepWorker(t, r, w)
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	ps := dep.Spec.Template.Spec
	if ps.ServiceAccountName != "wk-sa" || ps.RuntimeClassName == nil || *ps.RuntimeClassName != rcName ||
		len(ps.Tolerations) != 1 || len(ps.TopologySpreadConstraints) != 2 {
		t.Fatalf("initial optional fields not applied: sa=%q rc=%v tol=%v tsc=%d",
			ps.ServiceAccountName, ps.RuntimeClassName, ps.Tolerations, len(ps.TopologySpreadConstraints))
	}

	// Clear optional fields and drop replicas 2 -> 1.
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	patch := ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)}
	if err := direct.Patch(t.Context(), w, patch); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(dep), dep); err != nil {
		t.Fatal(err)
	}
	ps = dep.Spec.Template.Spec
	if ps.ServiceAccountName != "" || ps.DeprecatedServiceAccount != "" {
		t.Fatalf("serviceAccountName/serviceAccount not cleared: %q / %q", ps.ServiceAccountName, ps.DeprecatedServiceAccount)
	}
	if ps.RuntimeClassName != nil {
		t.Fatalf("runtimeClassName not cleared: %q", *ps.RuntimeClassName)
	}
	if len(ps.Tolerations) != 0 {
		t.Fatalf("tolerations not cleared: %+v", ps.Tolerations)
	}
	if len(ps.TopologySpreadConstraints) != 0 {
		t.Fatalf("topologySpreadConstraints not cleared on 2->1: %+v", ps.TopologySpreadConstraints)
	}
}

func TestDeploymentRuntimeClassAndInvalidResourcesRecovery(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("dep-gate-store"))
	r := newDepReconciler(envtest.UniqueName("dep-creds"))

	t.Run("missing RuntimeClass recovers on creation", func(t *testing.T) {
		rcName := envtest.UniqueName("dep-later-rc")
		w := createTestWorker(t, direct, ns, "wk-rc", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{RuntimeClassName: ptr.To(rcName)}
		})
		res, out := reconcileDepWorker(t, r, w)
		if res.RequeueAfter != 5*time.Second {
			t.Fatalf("RuntimeClassNotFound RequeueAfter = %v, want 5s", res.RequeueAfter)
		}
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonRuntimeClassNotFound)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonRuntimeClassNotFound)
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected no Deployment while RuntimeClass missing, got %v", err)
		}

		rc := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: rcName}, Handler: "runc"}
		if err := direct.Create(t.Context(), rc); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = direct.Delete(context.Background(), rc) })

		_, out = reconcileDepWorker(t, r, out)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.Unknown, controller.ReasonReconciling)
		expectFleetCond(t, out, controller.CondReady, controller.Unknown, controller.ReasonReconciling)
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, &appsv1.Deployment{}); err != nil {
			t.Fatalf("Deployment not created after RuntimeClass created: %v", err)
		}
	})

	t.Run("InvalidResources leaves existing Deployment untouched and recovers", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-res", store.Name, nil)
		reconcileDepWorker(t, r, w)
		dep := &appsv1.Deployment{}
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		rv := dep.ResourceVersion

		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
			t.Fatal(err)
		}
		patch := ctrlclient.MergeFrom(w.DeepCopy())
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Resources: &v1alpha1.ResourceRequirements{
				Limits: map[string]intstr.IntOrString{"memory": intstr.FromString("100Mi")},
			},
		}
		if err := direct.Patch(t.Context(), w, patch); err != nil {
			t.Fatal(err)
		}
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonInvalidResources)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonInvalidResources)
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if dep.ResourceVersion != rv {
			t.Fatalf("existing Deployment modified on InvalidResources: %s -> %s", rv, dep.ResourceVersion)
		}

		// Fix resource limit -> clears to Unknown/Reconciling.
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
			t.Fatal(err)
		}
		patch = ctrlclient.MergeFrom(w.DeepCopy())
		w.Spec.Runtime = nil
		if err := direct.Patch(t.Context(), w, patch); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.Unknown, controller.ReasonReconciling)
		expectFleetCond(t, out, controller.CondReady, controller.Unknown, controller.ReasonReconciling)
	})
}

func TestDeploymentForeignAndImmutableAndKeyWasCreated(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("dep-foreign-store"))
	r := newDepReconciler(envtest.UniqueName("dep-creds"))

	t.Run("foreign Deployment does not suppress initial key creation and stays untouched", func(t *testing.T) {
		foreignDep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wk-fdep"},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "foreign"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "foreign"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "pause"}}},
				},
			},
		}
		if err := direct.Create(t.Context(), foreignDep); err != nil {
			t.Fatal(err)
		}
		rv := foreignDep.ResourceVersion

		w := createTestWorker(t, direct, ns, "wk-fdep", store.Name, nil)
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondClusterKeyReady, controller.True, "")
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonForeignObject)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonForeignObject)

		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreignDep), foreignDep); err != nil {
			t.Fatal(err)
		}
		if foreignDep.ResourceVersion != rv {
			t.Fatalf("foreign Deployment modified: %s -> %s", rv, foreignDep.ResourceVersion)
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(w)}, &corev1.Secret{}); err != nil {
			t.Fatalf("initial cluster key must still be created when Deployment is Foreign: %v", err)
		}
	})

	t.Run("foreign source ConfigMap leaves Deployment untouched", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-fsrc", store.Name, nil)
		foreignCM := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.SourceConfigMapName(w)},
			Data:       map[string]string{"index.js": "foreign"},
		}
		if err := direct.Create(t.Context(), foreignCM); err != nil {
			t.Fatal(err)
		}
		rv := foreignCM.ResourceVersion
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonForeignObject)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonForeignObject)
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreignCM), foreignCM); err != nil {
			t.Fatal(err)
		}
		if foreignCM.ResourceVersion != rv {
			t.Fatalf("foreign source ConfigMap modified: %s -> %s", rv, foreignCM.ResourceVersion)
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("Deployment must not be created when source ConfigMap is Foreign, got %v", err)
		}
	})

	t.Run("immutable selector conflict reports ImmutableFieldMismatch", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-imm", store.Name, nil)
		// Pre-create a managed cluster key so ensureClusterKey succeeds and
		// reconcile reaches the Deployment apply (a Managed Deployment without
		// a key intentionally stops at ClusterKeyMissing).
		keySecret, err := controller.NewClusterKeySecret(w, strings.Repeat("a", controller.ClusterKeyBytes*2), harness.Scheme)
		if err != nil {
			t.Fatal(err)
		}
		if err := direct.Create(t.Context(), keySecret); err != nil {
			t.Fatal(err)
		}
		managedBad := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      w.Name,
				Labels: map[string]string{
					controller.ManagedByLabel: controller.ManagedByValue,
					controller.NameLabel:      w.Name,
					controller.ComponentLabel: controller.ComponentDeployment,
				},
			},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "wrong-selector"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "wrong-selector"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "pause"}}},
				},
			},
		}
		if err := direct.Create(t.Context(), managedBad); err != nil {
			t.Fatal(err)
		}
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonImmutableField)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonImmutableField)
	})

	t.Run("Managed Deployment suppresses key regeneration when ClusterKeyReady is absent", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-nokey", store.Name, nil)
		reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.ClusterKeyName(w)}}); err != nil {
			t.Fatal(err)
		}
		// Wipe ClusterKeyReady from Worker status to simulate lost condition while Deployment exists.
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
			t.Fatal(err)
		}
		var kept []v1alpha1.Condition
		for _, c := range w.Status.Conditions {
			if c.Type != controller.CondClusterKeyReady {
				kept = append(kept, c)
			}
		}
		if _, err := controller.WriteStatus(t.Context(), direct, w, true, func(status controller.StatusNext) {
			*status.Conditions = kept
		}); err != nil {
			t.Fatal(err)
		}
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondClusterKeyReady, controller.False, controller.ReasonClusterKeyMissing)
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(w)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
			t.Fatalf("cluster key was regenerated despite Managed Deployment: %v", err)
		}
	})
}

func TestDeploymentBlock3HandoffRevocationAndRotations(t *testing.T) {
	credsNS := envtest.UniqueName("dep-h-creds")
	ensureAPINamespace(t, credsNS)
	ns := envtest.UniqueName("dep-h-ns")
	if err := direct.Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{"allow": "yes"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, ns)
		_ = direct.DeleteAllOf(context.Background(), &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})
	r := newDepReconciler(credsNS)

	t.Run("revocation leaves Deployment spec.replicas unchanged", func(t *testing.T) {
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("dep-revoke")},
			Spec: v1alpha1.ClusterStoreSpec{
				Bucket: "s3://revoke",
				AllowedNamespaces: &v1alpha1.AllowedNamespaces{
					From:     ptr.To("Selector"),
					Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"allow": "yes"}},
				},
			},
		}
		if err := direct.Create(t.Context(), store); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			current := &v1alpha1.ClusterStore{}
			if err := direct.Get(context.Background(), ctrlclient.ObjectKeyFromObject(store), current); err == nil {
				patch := ctrlclient.MergeFrom(current.DeepCopy())
				current.Finalizers = nil
				_ = direct.Patch(context.Background(), current, patch)
				_ = direct.Delete(context.Background(), current)
			}
		})
		setStoreReady(t, direct, store)

		w := createTestWorker(t, direct, ns, "wk-revoke", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](3)}
		})
		reconcileDepWorker(t, r, w)
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
			t.Fatal(err)
		}
		if *dep.Spec.Replicas != 3 {
			t.Fatalf("replicas = %d, want 3", *dep.Spec.Replicas)
		}

		nsObj := &corev1.Namespace{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: ns}, nsObj); err != nil {
			t.Fatal(err)
		}
		nsPatch := ctrlclient.MergeFrom(nsObj.DeepCopy())
		nsObj.Labels["allow"] = "no"
		if err := direct.Patch(t.Context(), nsObj, nsPatch); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cur := &corev1.Namespace{}
			if err := direct.Get(context.Background(), apitypes.NamespacedName{Name: ns}, cur); err == nil {
				p := ctrlclient.MergeFrom(cur.DeepCopy())
				cur.Labels["allow"] = "yes"
				_ = direct.Patch(context.Background(), cur, p)
			}
		})

		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondStoreReady, controller.False, controller.ReasonNamespaceNotAllowed)
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(dep), dep); err != nil {
			t.Fatal(err)
		}
		if *dep.Spec.Replicas != 3 {
			t.Fatalf("revocation changed Deployment spec.replicas to %d, want 3", *dep.Spec.Replicas)
		}
		// Restore label for subsequent subtests.
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: ns}, nsObj); err != nil {
			t.Fatal(err)
		}
		nsPatch = ctrlclient.MergeFrom(nsObj.DeepCopy())
		nsObj.Labels["allow"] = "yes"
		if err := direct.Patch(t.Context(), nsObj, nsPatch); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("s3 credential rotation leaves Deployment unchanged while CA rotation updates annotation", func(t *testing.T) {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("dep-s3-sec"), Namespace: credsNS},
			Data: map[string][]byte{
				"AWS_ACCESS_KEY_ID":     []byte(apiAccessKey),
				"AWS_SECRET_ACCESS_KEY": []byte(apiSecretKey),
			},
		}
		if err := direct.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		ca := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("dep-s3-ca"), Namespace: credsNS},
			Data:       map[string]string{"ca.crt": string(projectionPEM(t))},
		}
		if err := direct.Create(t.Context(), ca); err != nil {
			t.Fatal(err)
		}
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("dep-s3-store"), "s3://rot-s3",
			&v1alpha1.CredentialsSecretRef{Name: sec.Name, Namespace: credsNS},
			&v1alpha1.CABundleConfigMapRef{Name: ca.Name, Namespace: credsNS})
		w := createTestWorker(t, direct, ns, "wk-s3", store.Name, nil)
		reconcileDepWorker(t, r, w)

		dep := &appsv1.Deployment{}
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		rv0, gen0, caAnn0 := dep.ResourceVersion, dep.Generation, dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation]
		if _, hasCreds := dep.Spec.Template.Annotations[controller.StoreCredsRevisionAnnotation]; hasCreds {
			t.Fatalf("s3:// Deployment must not carry %s", controller.StoreCredsRevisionAnnotation)
		}
		if caAnn0 == "" {
			t.Fatalf("expected %s to be set", controller.StoreCARevisionAnnotation)
		}

		// Rotate s3:// Secret -> projection updates, Deployment stays completely unchanged.
		secPatch := ctrlclient.MergeFrom(sec.DeepCopy())
		sec.Data["AWS_SECRET_ACCESS_KEY"] = []byte(apiSecretKey + "-rot")
		if err := direct.Patch(t.Context(), sec, secPatch); err != nil {
			t.Fatal(err)
		}
		reconcileDepWorker(t, r, w)
		proj := &corev1.Secret{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.StoreCredsName(w)}, proj); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(proj.Data[controller.ProjectionKey]), apiSecretKey+"-rot") {
			t.Fatalf("projected s3 creds did not rotate: %q", string(proj.Data[controller.ProjectionKey]))
		}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if dep.ResourceVersion != rv0 || dep.Generation != gen0 || *dep.Spec.Replicas != 2 ||
			dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation] != caAnn0 {
			t.Fatalf("s3 rotation changed Deployment: rv %s->%s gen %d->%d replicas=%d ca %s->%s",
				rv0, dep.ResourceVersion, gen0, dep.Generation, *dep.Spec.Replicas, caAnn0, dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation])
		}

		// Rotate CA bundle -> store-ca-revision updates, spec.replicas unchanged.
		caPatch := ctrlclient.MergeFrom(ca.DeepCopy())
		ca.Data["ca.crt"] = string(projectionPEM(t))
		if err := direct.Patch(t.Context(), ca, caPatch); err != nil {
			t.Fatal(err)
		}
		reconcileDepWorker(t, r, w)
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation] == caAnn0 || *dep.Spec.Replicas != 2 {
			t.Fatalf("CA rotation did not update annotation or altered replicas: ca=%q replicas=%d",
				dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation], *dep.Spec.Replicas)
		}
	})

	t.Run("gs credential rotation updates store-creds-revision while leaving spec.replicas unchanged", func(t *testing.T) {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("dep-gs-sec"), Namespace: credsNS},
			Data:       map[string][]byte{"GOOGLE_APPLICATION_CREDENTIALS_JSON": []byte(projectionJSONKey(t))},
		}
		if err := direct.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("dep-gs-store"), "gs://rot-gs",
			&v1alpha1.CredentialsSecretRef{Name: sec.Name, Namespace: credsNS}, nil)
		w := createTestWorker(t, direct, ns, "wk-gs", store.Name, nil)
		reconcileDepWorker(t, r, w)

		dep := &appsv1.Deployment{}
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		rev0 := dep.Spec.Template.Annotations[controller.StoreCredsRevisionAnnotation]
		if rev0 == "" {
			t.Fatalf("gs:// Deployment missing %s", controller.StoreCredsRevisionAnnotation)
		}

		secPatch := ctrlclient.MergeFrom(sec.DeepCopy())
		newGSKey := projectionJSONKey(t)
		sec.Data["GOOGLE_APPLICATION_CREDENTIALS_JSON"] = []byte(newGSKey)
		if err := direct.Patch(t.Context(), sec, secPatch); err != nil {
			t.Fatal(err)
		}
		reconcileDepWorker(t, r, w)
		proj := &corev1.Secret{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.StoreCredsName(w)}, proj); err != nil {
			t.Fatal(err)
		}
		if string(proj.Data[controller.ProjectionKey]) != newGSKey {
			t.Fatalf("projected gs creds did not rotate")
		}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		rev1 := dep.Spec.Template.Annotations[controller.StoreCredsRevisionAnnotation]
		if rev1 == "" || rev1 == rev0 || *dep.Spec.Replicas != 2 {
			t.Fatalf("gs rotation did not update annotation or altered replicas: rev0=%q rev1=%q replicas=%d", rev0, rev1, *dep.Spec.Replicas)
		}

		// Delete source Secret while ClusterStore still reports Ready=True ->
		// !sources.valid keeps existing Deployment RV and annotation untouched.
		depRVBefore := dep.ResourceVersion
		if err := direct.Delete(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		reconcileDepWorker(t, r, w)
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if dep.ResourceVersion != depRVBefore || dep.Spec.Template.Annotations[controller.StoreCredsRevisionAnnotation] != rev1 {
			t.Fatalf("missing source Secret altered Deployment: rv %s->%s rev %s->%s",
				depRVBefore, dep.ResourceVersion, rev1, dep.Spec.Template.Annotations[controller.StoreCredsRevisionAnnotation])
		}
	})
}

func TestDeploymentOwnerReferencesRaceReportsForeignObject(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("dep-race-store"))
	w := createTestWorker(t, direct, ns, "wk-race", store.Name, nil)
	// Return 422 Invalid referencing ownerReferences on Deployment apply to
	// simulate another controller claiming the name between Classify and Patch.
	raced := &deploymentPatchFailClient{
		Client: direct,
		err: apierrors.NewInvalid(
			appsv1.SchemeGroupVersion.WithKind("Deployment").GroupKind(),
			w.Name,
			fieldErrorList("metadata.ownerReferences", "conflict"),
		),
	}
	r := controller.NewWorkerReconciler(direct, raced, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("dep-race-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	_, out := reconcileDepWorker(t, r, w)
	expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonForeignObject)
	expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonForeignObject)
}

func TestDeploymentOCIRestrictedPSSAndSSAClearing(t *testing.T) {
	ns := harness.NewNamespace(t)
	// Enforce restricted PSS on the namespace to match production.
	nsObj := &corev1.Namespace{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: ns}, nsObj); err != nil {
		t.Fatal(err)
	}
	nsPatch := ctrlclient.MergeFrom(nsObj.DeepCopy())
	if nsObj.Labels == nil {
		nsObj.Labels = map[string]string{}
	}
	nsObj.Labels["pod-security.kubernetes.io/enforce"] = "restricted"
	if err := direct.Patch(t.Context(), nsObj, nsPatch); err != nil {
		t.Fatal(err)
	}
	store := readyStore(t, direct, envtest.UniqueName("dep-oci-store"))
	r := newDepReconciler(envtest.UniqueName("dep-oci-creds"))
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "regcred"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}); err != nil {
		t.Fatal(err)
	}
	ref := "ghcr.io/acme/my-worker@sha256:" + strings.Repeat("d", 64)
	w := createTestWorker(t, direct, ns, "wk-oci", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Source = v1alpha1.WorkerSource{
			OCI: &v1alpha1.WorkerSourceOCI{
				Reference:      ref,
				SubPath:        ptr.To("dist"),
				PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "regcred"}},
			},
		}
	})

	reconcileDepWorker(t, r, w)
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	// Pod template must pass restricted PSS admission.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "oci-pss-probe", Namespace: ns, Labels: dep.Spec.Template.Labels},
		Spec:       *dep.Spec.Template.Spec.DeepCopy(),
	}
	if err := direct.Create(t.Context(), pod); err != nil {
		t.Fatalf("OCI Pod rejected under restricted PSS: %v", err)
	}

	// Remove subPath and pullSecretRefs; fresh SSA must drop both from Deployment.
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	wp := ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Source.OCI.SubPath = nil
	w.Spec.Source.OCI.PullSecretRefs = nil
	if err := direct.Patch(t.Context(), w, wp); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	for _, v := range dep.Spec.Template.Spec.Volumes {
		if v.Name == "pull-secret-0" {
			t.Fatalf("pull-secret-0 was not cleared by fresh SSA: %+v", dep.Spec.Template.Spec.Volumes)
		}
	}
	args := strings.Join(dep.Spec.Template.Spec.InitContainers[0].Args, " ")
	if strings.Contains(args, "--sub-path") || strings.Contains(args, "--pull-secrets-dir") {
		t.Fatalf("OCI args did not clear --sub-path/--pull-secrets-dir: %q", args)
	}
}

func TestDeploymentEnvOverlayLifecycle(t *testing.T) {
	ns := envtest.UniqueName("dep-env")
	if err := direct.Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: ns,
			Labels: map[string]string{
				"pod-security.kubernetes.io/enforce": "restricted",
				"pod-security.kubernetes.io/audit":   "restricted",
				"pod-security.kubernetes.io/warn":    "restricted",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, ns)
		_ = direct.DeleteAllOf(context.Background(), &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("env-store"), "s3://bucket", nil, nil)

	key, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	holder := &hmackey.Holder{}
	holder.Set(key)
	r := controller.NewWorkerReconciler(direct, direct, holder, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("env-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)

	// Enable spec.env against a Foreign <name>-env ConfigMap -> spared, ForeignObject.
	wForeign := createTestWorker(t, direct, ns, "wk-foreign", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Env = &v1alpha1.WorkerEnv{Vars: map[string]string{"FOO": "bar"}}
	})
	foreignCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.EnvOverlayConfigMapName(wForeign)},
		Data:       map[string]string{"keep": "yes"},
	}
	if err := direct.Create(t.Context(), foreignCM); err != nil {
		t.Fatal(err)
	}
	_, wForeign = reconcileDepWorker(t, r, wForeign)
	expectFleetCond(t, wForeign, controller.CondFleetAvailable, controller.False, controller.ReasonForeignObject)
	gotForeign := &corev1.ConfigMap{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreignCM), gotForeign); err != nil || gotForeign.Data["keep"] != "yes" {
		t.Fatalf("foreign <name>-env modified or missing: %+v err=%v", gotForeign, err)
	}
	// Removing spec.env spares Foreign <name>-env with zero error and no ForeignObject.
	wp := ctrlclient.MergeFrom(wForeign.DeepCopy())
	wForeign.Spec.Env = nil
	if err := direct.Patch(t.Context(), wForeign, wp); err != nil {
		t.Fatal(err)
	}
	_, wForeign = reconcileDepWorker(t, r, wForeign)
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreignCM), gotForeign); err != nil || gotForeign.Data["keep"] != "yes" {
		t.Fatalf("foreign <name>-env deleted on env removal: %+v err=%v", gotForeign, err)
	}
	if fa := controller.FindCondition(wForeign.Status.Conditions, controller.CondFleetAvailable); fa != nil && fa.Reason == controller.ReasonForeignObject {
		t.Fatalf("unexpected ForeignObject after removing spec.env: %+v", fa)
	}

	// Managed <name>-env create, update (digest moves), binaryData cleanup, and deletion.
	const canary = "CANARY_ENV_SECRET_VALUE"
	if err := direct.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "app-cm"},
		Data:       map[string]string{"APP_KEY": "val"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "app-sec"},
		StringData: map[string]string{"API_KEY": canary},
	}); err != nil {
		t.Fatal(err)
	}
	w := createTestWorker(t, direct, ns, "wk-env", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Env = &v1alpha1.WorkerEnv{
			Vars:          map[string]string{"APP_ENV": "staging"},
			ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "app-cm"}},
			SecretRefs:    []v1alpha1.SecretKeyRef{{Name: "app-sec", Optional: ptr.To(true)}},
		}
	})
	_, w = reconcileDepWorker(t, r, w)
	envCM := &corev1.ConfigMap{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.EnvOverlayConfigMapName(w)}, envCM); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(envCM.Data[controller.EnvOverlayFileName], canary) {
		t.Fatalf("canary leaked into <name>-env ConfigMap: %q", envCM.Data[controller.EnvOverlayFileName])
	}
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	rev1 := dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
	if rev1 == "" {
		t.Fatal("expected reconciled-revision annotation with ready holder")
	}

	// Inject non-colliding binaryData key into <name>-env -> ConflictWait, then stripped.
	cmp := ctrlclient.MergeFrom(envCM.DeepCopy())
	envCM.BinaryData = map[string][]byte{"extra": {0x01, 0x02}}
	if err := direct.Patch(t.Context(), envCM, cmp); err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil || res.RequeueAfter != controller.ConflictWait {
		t.Fatalf("expected ConflictWait after binaryData patch, got res=%+v err=%v", res, err)
	}
	_, w = reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(envCM), envCM); err != nil {
		t.Fatal(err)
	}
	if len(envCM.BinaryData) != 0 {
		t.Fatalf("expected binaryData stripped from <name>-env, got %+v", envCM.BinaryData)
	}

	// Colliding binaryData["overlay.json"] with data.overlay.json removed -> ConflictWait, then restored.
	cmp = ctrlclient.MergeFrom(envCM.DeepCopy())
	delete(envCM.Data, controller.EnvOverlayFileName)
	envCM.BinaryData = map[string][]byte{controller.EnvOverlayFileName: {0x01}}
	if err := direct.Patch(t.Context(), envCM, cmp); err != nil {
		t.Fatal(err)
	}
	res, err = r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil || res.RequeueAfter != controller.ConflictWait {
		t.Fatalf("expected ConflictWait on colliding binaryData, got res=%+v err=%v", res, err)
	}
	_, w = reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(envCM), envCM); err != nil {
		t.Fatal(err)
	}
	if len(envCM.BinaryData) != 0 || envCM.Data[controller.EnvOverlayFileName] == "" {
		t.Fatalf("expected colliding binaryData cleared and data restored, got data=%v bin=%v", envCM.Data, envCM.BinaryData)
	}

	// Edit spec.env.vars -> <name>-env and reconciled-revision update.
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	wp = ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Env.Vars["APP_ENV"] = "prod"
	if err := direct.Patch(t.Context(), w, wp); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	rev2 := dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
	if rev2 == "" || rev2 == rev1 {
		t.Fatalf("expected reconciled-revision change after vars edit: rev1=%q rev2=%q", rev1, rev2)
	}

	// Failing Deployment patch while removing spec.env must NOT delete <name>-env prematurely.
	wp = ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Env = nil
	if err := direct.Patch(t.Context(), w, wp); err != nil {
		t.Fatal(err)
	}
	failR := controller.NewWorkerReconciler(direct, &deploymentPatchFailClient{Client: direct, err: context.DeadlineExceeded}, holder, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("env-creds-2"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	if _, ferr := failR.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); ferr == nil {
		t.Fatal("expected error from failing Deployment patch")
	}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(envCM), envCM); err != nil {
		t.Fatalf("<name>-env deleted prematurely before Deployment update: %v", err)
	}

	// Succeeding reconcile deletes Managed <name>-env after Deployment update.
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(envCM), envCM); !apierrors.IsNotFound(err) {
		t.Fatalf("expected managed <name>-env deleted, got err=%v", err)
	}
}

type deploymentPatchFailClient struct {
	ctrlclient.Client
	err error
}

func (c *deploymentPatchFailClient) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
	if _, ok := obj.(*appsv1.Deployment); ok {
		return c.err
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func fieldErrorList(fld, msg string) field.ErrorList {
	return field.ErrorList{field.Invalid(field.NewPath(fld), "other", msg)}
}

func TestSecretsStoreEnvLifecycle(t *testing.T) {
	ns := envtest.UniqueName("ss-ns")
	if err := direct.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, ns)
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("ss-store"), "s3://bucket", nil, nil)
	r := newDepReconciler(envtest.UniqueName("ss-creds"))

	const canary = "CANARY_SS_SECRET_VAL"
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "ss-keyless"},
		StringData: map[string]string{"api-token": canary},
	}); err != nil {
		t.Fatal(err)
	}
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "ss-keyed"},
		StringData: map[string]string{"db.pass": canary, "ignored": "x"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "ss-collide"},
		StringData: map[string]string{"api_token": canary},
	}); err != nil {
		t.Fatal(err)
	}

	// Valid keyed + keyless secretsStoreRefs inject bare <NAME> SecretKeyRefs on workerd only.
	w := createTestWorker(t, direct, ns, "wk-ss", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Env = &v1alpha1.WorkerEnv{
			SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{
				{Name: "ss-keyless"},
				{Name: "ss-keyed", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "db.pass"}}},
			},
		}
	})
	_, w = reconcileDepWorker(t, r, w)
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	gotEnv := map[string]corev1.EnvVar{}
	for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
		gotEnv[e.Name] = e
	}
	if gotEnv["API_TOKEN"].ValueFrom == nil || gotEnv["API_TOKEN"].ValueFrom.SecretKeyRef == nil || gotEnv["API_TOKEN"].ValueFrom.SecretKeyRef.Key != "api-token" {
		t.Fatalf("missing API_TOKEN SecretKeyRef: %+v", gotEnv["API_TOKEN"])
	}
	if gotEnv["DB_PASS"].ValueFrom == nil || gotEnv["DB_PASS"].ValueFrom.SecretKeyRef == nil || gotEnv["DB_PASS"].ValueFrom.SecretKeyRef.Key != "db.pass" {
		t.Fatalf("missing DB_PASS SecretKeyRef: %+v", gotEnv["DB_PASS"])
	}
	if _, leaked := gotEnv["IGNORED"]; leaked {
		t.Fatal("unselected key IGNORED leaked into workerd env")
	}
	if len(dep.Spec.Template.Spec.InitContainers[0].Env) != 0 {
		t.Fatal("stage container must not receive secretsStoreRefs env")
	}
	depRV := dep.ResourceVersion

	// Colliding ref sets InputsReady=False/BindingNameConflict and leaves Deployment untouched.
	wp := ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Env.SecretsStoreRefs = append(w.Spec.Env.SecretsStoreRefs, v1alpha1.SecretsStoreKeyRef{Name: "ss-collide"})
	if err := direct.Patch(t.Context(), w, wp); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	expectFleetCond(t, w, controller.CondInputsReady, controller.False, controller.ReasonBindingNameConflict)
	expectFleetCond(t, w, controller.CondReady, controller.False, controller.ReasonBindingNameConflict)
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil || dep.ResourceVersion != depRV {
		t.Fatalf("Deployment modified on BindingNameConflict: err=%v rv=%s->%s", err, depRV, dep.ResourceVersion)
	}

	// Colliding ref at replicas: 0 persists InputsReady=False and sets Phase=Degraded.
	wp = ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)}
	if err := direct.Patch(t.Context(), w, wp); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	expectFleetCond(t, w, controller.CondInputsReady, controller.False, controller.ReasonBindingNameConflict)
	if w.Status.Phase == nil || *w.Status.Phase != controller.PhaseDegraded {
		t.Fatalf("expected Phase=Degraded at replicas=0 with BindingNameConflict, got %v", w.Status.Phase)
	}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 {
		t.Fatalf("expected Deployment scaled to 0 on BindingNameConflict with replicas=0, got %v", dep.Spec.Replicas)
	}
	depRV = dep.ResourceVersion

	// Missing keyless optional: false Secret -> ReferenceNotFound; missing keyed Secret -> ReferenceNotFound.
	for _, ref := range []v1alpha1.SecretsStoreKeyRef{
		{Name: "ss-missing"},
		{Name: "ss-missing", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "k"}}},
	} {
		wp = ctrlclient.MergeFrom(w.DeepCopy())
		w.Spec.Env.SecretsStoreRefs = []v1alpha1.SecretsStoreKeyRef{ref}
		if err := direct.Patch(t.Context(), w, wp); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectFleetCond(t, w, controller.CondInputsReady, controller.False, controller.ReasonReferenceNotFound)
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil || dep.ResourceVersion != depRV || dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 {
			t.Fatalf("already-scaled Deployment modified on ReferenceNotFound: err=%v rv=%s->%s reps=%v", err, depRV, dep.ResourceVersion, dep.Spec.Replicas)
		}
	}

	// Verify canary never appears in Worker status or Deployment JSON.
	if statusJSON, err := json.Marshal(w.Status); err != nil || strings.Contains(string(statusJSON), canary) {
		t.Fatalf("canary leaked or marshal failed in status: err=%v", err)
	}
	if depJSON, err := json.Marshal(dep); err != nil || strings.Contains(string(depJSON), canary) {
		t.Fatalf("canary leaked or marshal failed in Deployment: err=%v", err)
	}

	// Fixing ref restores replicas=2; InputsReady stays persisted while ObservedGeneration < Generation.
	wp = ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Env.SecretsStoreRefs = []v1alpha1.SecretsStoreKeyRef{{Name: "ss-keyless"}}
	w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](2)}
	if err := direct.Patch(t.Context(), w, wp); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	if c := controller.FindCondition(w.Status.Conditions, controller.CondInputsReady); c == nil || c.Status != controller.False {
		t.Fatalf("expected InputsReady=False to persist while ObservedGeneration < Generation, got %+v", c)
	}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	sp := ctrlclient.MergeFrom(dep.DeepCopy())
	dep.Status.ObservedGeneration = dep.Generation
	if err := direct.Status().Patch(t.Context(), dep, sp); err != nil {
		t.Fatal(err)
	}
	// With no ReplicaSet/Pod inspected yet, InputsReady=False persists.
	_, w = reconcileDepWorker(t, r, w)
	if c := controller.FindCondition(w.Status.Conditions, controller.CondInputsReady); c == nil || c.Status != controller.False {
		t.Fatalf("expected InputsReady=False to persist before any pod is inspected, got %+v", c)
	}
	// Once a non-terminating pod on the current ReplicaSet is inspected with no
	// staging failure, InputsReady transitions to True.
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	depAnn := ctrlclient.MergeFrom(dep.DeepCopy())
	if dep.Annotations == nil {
		dep.Annotations = map[string]string{}
	}
	dep.Annotations["deployment.kubernetes.io/revision"] = "1"
	if err := direct.Patch(t.Context(), dep, depAnn); err != nil {
		t.Fatal(err)
	}
	depSt := ctrlclient.MergeFrom(dep.DeepCopy())
	dep.Status.ObservedGeneration = dep.Generation
	if err := direct.Status().Patch(t.Context(), dep, depSt); err != nil {
		t.Fatal(err)
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            w.Name + "-rs1",
			Labels:          dep.Spec.Template.Labels,
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
		},
		Spec: appsv1.ReplicaSetSpec{Selector: dep.Spec.Selector, Template: dep.Spec.Template},
	}
	if err := direct.Create(t.Context(), rs); err != nil {
		t.Fatal(err)
	}
	okPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            w.Name + "-pod1",
			Labels:          dep.Spec.Template.Labels,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: controller.StageContainerName, Image: "pause"}},
			Containers:     []corev1.Container{{Name: "workerd", Image: "pause"}},
		},
	}
	if err := direct.Create(t.Context(), okPod); err != nil {
		t.Fatal(err)
	}
	okPod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
		Name:  controller.StageContainerName,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
	}}
	if err := direct.Status().Update(t.Context(), okPod); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	if c := controller.FindCondition(w.Status.Conditions, controller.CondInputsReady); c == nil || c.Status != controller.True {
		t.Fatalf("expected InputsReady=True after fix and inspected healthy pod, got %+v", c)
	}

	// Verify r.runtime.SystemNamespace forwarding refuses kworkerd-hmac-key
	// in reconcileFleet (both resolveResources and resolveSecretsStoreEnv)
	// with zero Secret Get calls.
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: hmackey.SecretName},
		StringData: map[string]string{"key": "hmac-dummy"},
	}); err != nil {
		t.Fatal(err)
	}
	rtSys := testRuntimeOptions
	rtSys.SystemNamespace = ns
	counting := &secretGetCountingClient{Client: direct}
	rSys := controller.NewWorkerReconciler(direct, counting, nil, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("ss-sys-creds"),
		Interval:             5 * time.Second,
	}, rtSys)
	for _, tc := range []struct {
		name string
		env  *v1alpha1.WorkerEnv
	}{
		{"secretRefs", &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: hmackey.SecretName}}}},
		{"secretsStoreRefs", &v1alpha1.WorkerEnv{SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: hmackey.SecretName}}}},
	} {
		t.Run("systemNamespace_forwards_hmac_guard/"+tc.name, func(t *testing.T) {
			counting.secretGetNames = nil
			wSys := createTestWorker(t, direct, ns, "wk-hmac-"+strings.ToLower(tc.name), store.Name, func(w *v1alpha1.Worker) {
				w.Spec.Env = tc.env
			})
			_, wSys = reconcileDepWorker(t, rSys, wSys)
			expectFleetCond(t, wSys, controller.CondFleetAvailable, controller.False, controller.ReasonInvalidResources)
			for _, got := range counting.secretGetNames {
				if got == ns+"/"+hmackey.SecretName {
					t.Fatalf("expected 0 Secret Get calls for %s on %s, got %v", hmackey.SecretName, tc.name, counting.secretGetNames)
				}
			}
		})
	}
}

type secretGetCountingClient struct {
	ctrlclient.Client
	secretGetNames []string
}

func (c *secretGetCountingClient) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	if _, ok := obj.(*corev1.Secret); ok {
		c.secretGetNames = append(c.secretGetNames, key.Namespace+"/"+key.Name)
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestWorkerRefsEnvtest(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("refs-store"))
	r := newDepReconciler(envtest.UniqueName("refs-creds"))

	// Create an existing healthy Deployment via a valid inline Worker, then
	// verify every ReferenceNotFound and InvalidResources path leaves it untouched.
	base := createTestWorker(t, direct, ns, "wk-refs", store.Name, nil)
	_, base = reconcileDepWorker(t, r, base)
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: base.Name}, dep); err != nil {
		t.Fatal(err)
	}
	depRV := dep.ResourceVersion

	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "managed-sec", Labels: map[string]string{controller.ManagedByLabel: controller.ManagedByValue}},
		StringData: map[string]string{"k": "v"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := direct.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "managed-cm", Labels: map[string]string{controller.ManagedByLabel: controller.ManagedByValue}},
		Data:       map[string]string{"k": "v"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sa-tok", Annotations: map[string]string{corev1.ServiceAccountNameKey: "default"}},
		Type:       corev1.SecretTypeServiceAccountToken,
		StringData: map[string]string{"token": "dummy"},
	}); err != nil {
		t.Fatal(err)
	}

	missingCases := []struct {
		name string
		edit func(*v1alpha1.Worker)
	}{
		{"configMapRefs", func(w *v1alpha1.Worker) {
			w.Spec.Env = &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "missing-cm"}}}
		}},
		{"secretRefs", func(w *v1alpha1.Worker) {
			w.Spec.Env = &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: "missing-sec"}}}
		}},
		{"pullSecretRefs", func(w *v1alpha1.Worker) {
			w.Spec.Source = v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{
				Reference:      "ghcr.io/acme/w@sha256:" + strings.Repeat("a", 64),
				PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "missing-pull"}},
			}}
		}},
		{"imagePullSecrets", func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: "missing-img"}}}
		}},
		{"otlpHeadersSecretRef", func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{
				Mode: ptr.To("otlp"), OTLPEndpoint: ptr.To("https://otel.example.com"),
				OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "missing-otel"},
			}}
		}},
		{"serviceAccountName", func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{ServiceAccountName: ptr.To("missing-sa")}
		}},
	}
	for _, tc := range missingCases {
		t.Run("ReferenceNotFound/"+tc.name, func(t *testing.T) {
			cur := &v1alpha1.Worker{}
			if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(base), cur); err != nil {
				t.Fatal(err)
			}
			wp := ctrlclient.MergeFrom(cur.DeepCopy())
			cur.Spec.Source = v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}}
			cur.Spec.Env = nil
			cur.Spec.Runtime = nil
			tc.edit(cur)
			if err := direct.Patch(t.Context(), cur, wp); err != nil {
				t.Fatal(err)
			}
			_, out := reconcileDepWorker(t, r, cur)
			expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonReferenceNotFound)
			expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonReferenceNotFound)
			if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: base.Name}, dep); err != nil || dep.ResourceVersion != depRV {
				t.Fatalf("Deployment modified on ReferenceNotFound (%s): err=%v rv=%s->%s", tc.name, err, depRV, dep.ResourceVersion)
			}
		})
	}

	invalidCases := []struct {
		name string
		edit func(*v1alpha1.Worker)
	}{
		{"managedSecret", func(w *v1alpha1.Worker) {
			w.Spec.Env = &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: "managed-sec"}}}
		}},
		{"saTokenSecret", func(w *v1alpha1.Worker) {
			w.Spec.Env = &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: "sa-tok"}}}
		}},
		{"managedConfigMap", func(w *v1alpha1.Worker) {
			w.Spec.Env = &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "managed-cm"}}}
		}},
	}
	for _, tc := range invalidCases {
		t.Run("InvalidResources/"+tc.name, func(t *testing.T) {
			cur := &v1alpha1.Worker{}
			if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(base), cur); err != nil {
				t.Fatal(err)
			}
			wp := ctrlclient.MergeFrom(cur.DeepCopy())
			cur.Spec.Source = v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}}
			cur.Spec.Env = nil
			cur.Spec.Runtime = nil
			tc.edit(cur)
			if err := direct.Patch(t.Context(), cur, wp); err != nil {
				t.Fatal(err)
			}
			_, out := reconcileDepWorker(t, r, cur)
			expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonInvalidResources)
			if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: base.Name}, dep); err != nil || dep.ResourceVersion != depRV {
				t.Fatalf("Deployment modified on InvalidResources (%s): err=%v rv=%s->%s", tc.name, err, depRV, dep.ResourceVersion)
			}
		})
	}

	t.Run("optional absent secretRef is omitted from Deployment and overlay until created", func(t *testing.T) {
		attacker := createTestWorker(t, direct, ns, "wk-attacker", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Env = &v1alpha1.WorkerEnv{
				SecretRefs: []v1alpha1.SecretKeyRef{{Name: "victim-cluster-key", Optional: ptr.To(true)}},
			}
		})
		_, attacker = reconcileDepWorker(t, r, attacker)
		aDep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: attacker.Name}, aDep); err != nil {
			t.Fatal(err)
		}
		for _, v := range aDep.Spec.Template.Spec.Volumes {
			if strings.HasPrefix(v.Name, "env-sec-") || v.Name == "env-overlay" {
				t.Fatalf("absent optional secretRef must not be mounted in Deployment: %+v", v)
			}
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.EnvOverlayConfigMapName(attacker)}, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected no <name>-env ConfigMap when only absent optional ref exists, got err=%v", err)
		}
		// Now create victim-cluster-key as a managed Secret -> attacker reports InvalidResources.
		if err := direct.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "victim-cluster-key", Labels: map[string]string{controller.ManagedByLabel: controller.ManagedByValue}},
			StringData: map[string]string{"key": "secret"},
		}); err != nil {
			t.Fatal(err)
		}
		_, attacker = reconcileDepWorker(t, r, attacker)
		expectFleetCond(t, attacker, controller.CondFleetAvailable, controller.False, controller.ReasonInvalidResources)

		// Also verify that when envOverlayJSON is non-empty (because of inline vars),
		// BuildDeployment still skips mounting absent optional secretRefs and configMapRefs.
		attackerWithVars := createTestWorker(t, direct, ns, "wk-attacker-vars", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Env = &v1alpha1.WorkerEnv{
				Vars:          map[string]string{"FOO": "bar"},
				ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "absent-victim-cm", Optional: ptr.To(true)}},
				SecretRefs:    []v1alpha1.SecretKeyRef{{Name: "absent-victim-secret", Optional: ptr.To(true)}},
			}
		})
		_, attackerWithVars = reconcileDepWorker(t, r, attackerWithVars)
		avDep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: attackerWithVars.Name}, avDep); err != nil {
			t.Fatal(err)
		}
		sawOverlay := false
		for _, v := range avDep.Spec.Template.Spec.Volumes {
			if v.Name == "env-overlay" {
				sawOverlay = true
			}
			if strings.HasPrefix(v.Name, "env-sec-") || strings.HasPrefix(v.Name, "env-cm-") {
				t.Fatalf("absent optional ref must not be mounted when overlay is non-empty: %+v", v)
			}
		}
		if !sawOverlay {
			t.Fatal("expected env-overlay mounted when inline vars are present")
		}
	})

	t.Run("r.remove spares foreign store-creds and store-ca", func(t *testing.T) {
		wiWorker := createTestWorker(t, direct, ns, "wk-foreign-proj", store.Name, nil)
		foreignOwner := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "other-owner"}}
		if err := direct.Create(t.Context(), foreignOwner); err != nil {
			t.Fatal(err)
		}
		ownerRef := *metav1.NewControllerRef(foreignOwner, corev1.SchemeGroupVersion.WithKind("ConfigMap"))
		foreignCreds := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.StoreCredsName(wiWorker), OwnerReferences: []metav1.OwnerReference{ownerRef}},
			Type:       corev1.SecretTypeOpaque,
			Immutable:  ptr.To(true),
			StringData: map[string]string{"keep": "yes"},
		}
		foreignCA := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.StoreCAName(wiWorker), OwnerReferences: []metav1.OwnerReference{ownerRef}},
			BinaryData: map[string][]byte{"ca.crt": {0x01, 0x02}},
		}
		if err := direct.Create(t.Context(), foreignCreds); err != nil {
			t.Fatal(err)
		}
		if err := direct.Create(t.Context(), foreignCA); err != nil {
			t.Fatal(err)
		}
		// Reconcile against Workload Identity store (calls r.remove for both).
		reconcileDepWorker(t, r, wiWorker)
		gotS := &corev1.Secret{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreignCreds), gotS); err != nil || string(gotS.Data["keep"]) != "yes" {
			t.Fatalf("foreign <w>-store-creds deleted or modified: err=%v data=%v", err, gotS.Data)
		}
		gotC := &corev1.ConfigMap{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreignCA), gotC); err != nil || len(gotC.BinaryData["ca.crt"]) != 2 {
			t.Fatalf("foreign <w>-store-ca deleted or modified: err=%v bin=%v", err, gotC.BinaryData)
		}
	})

	t.Run("foreign store-ca binaryData is never wiped when SSA returns ownerReferences+binaryData Invalid", func(t *testing.T) {
		caNS := envtest.UniqueName("ca-bin-creds")
		if err := direct.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: caNS}}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: caNS}})
		})
		pemBytes := []byte(testCAForStoreProbe(t))
		if err := direct.Create(t.Context(), &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: caNS, Name: "ca-cm"},
			Data:       map[string]string{"ca.crt": string(pemBytes)},
		}); err != nil {
			t.Fatal(err)
		}
		caStore := newStaticStoreForDeployment(t, direct, envtest.UniqueName("ca-bin-store"), "s3://bucket", nil, &v1alpha1.CABundleConfigMapRef{Name: "ca-cm", Namespace: caNS})
		caR := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
			CredentialsNamespace: caNS,
			Interval:             5 * time.Second,
		}, testRuntimeOptions)
		w := createTestWorker(t, direct, ns, "wk-ca-foreign", caStore.Name, nil)
		foreignOwner := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "ca-other-owner"}}
		if err := direct.Create(t.Context(), foreignOwner); err != nil {
			t.Fatal(err)
		}
		ownerRef := *metav1.NewControllerRef(foreignOwner, corev1.SchemeGroupVersion.WithKind("ConfigMap"))
		fCA := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.StoreCAName(w), OwnerReferences: []metav1.OwnerReference{ownerRef}},
			BinaryData: map[string][]byte{"ca.crt": {0x01, 0x02}, "keep": {0x03}},
		}
		if err := direct.Create(t.Context(), fCA); err != nil {
			t.Fatal(err)
		}
		_, out := reconcileDepWorker(t, caR, w)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonForeignObject)
		got := &corev1.ConfigMap{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(fCA), got); err != nil || len(got.BinaryData) != 2 {
			t.Fatalf("foreign <w>-store-ca binaryData wiped: err=%v bin=%v", err, got.BinaryData)
		}
	})
}

func newInterceptedDirect(t *testing.T, funcs interceptor.Funcs) ctrlclient.Client {
	t.Helper()
	ww, err := ctrlclient.NewWithWatch(harness.Config, ctrlclient.Options{Scheme: direct.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	return interceptor.NewClient(ww, funcs)
}

func TestFirstBindPinPersistedBeforeChildren(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("fb-store"), "s3://fb-bucket", nil, nil)
	t.Cleanup(func() {
		ctx := context.Background()
		_ = direct.DeleteAllOf(ctx, &v1alpha1.Worker{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Service{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
	})

	t.Run("status patch failure creates zero children", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-fb-fail", store.Name, nil)
		failClient := newInterceptedDirect(t, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, client ctrlclient.Client, subResourceName string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
				if subResourceName == "status" {
					if _, isW := obj.(*v1alpha1.Worker); isW {
						return errors.New("injected status write failure")
					}
				}
				return client.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
			},
		})
		r := controller.NewWorkerReconciler(failClient, direct, nil, controller.ProjectionOptions{
			CredentialsNamespace: apiCredentialsNamespace,
			Interval:             60 * time.Second,
		}, testRuntimeOptions)
		if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err == nil {
			t.Fatal("expected Reconcile error on status write failure")
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(w)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected no cluster-key Secret after failed pin write, got err=%v", err)
		}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected no Deployment after failed pin write, got err=%v", err)
		}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), &corev1.Service{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected no Service after failed pin write, got err=%v", err)
		}
	})

	t.Run("happy first bind persists pin with nil observedGeneration before children", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-fb-ok", store.Name, nil)
		var mu sync.Mutex
		var events []string
		var firstPinObsGen *int64
		sawFirstPin := false
		track := newInterceptedDirect(t, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, client ctrlclient.Client, subResourceName string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
				if subResourceName == "status" {
					if wk, ok := obj.(*v1alpha1.Worker); ok {
						mu.Lock()
						if !sawFirstPin && wk.Status.StoreName != nil && *wk.Status.StoreName == store.Name && wk.Status.BucketPrefix != nil && *wk.Status.BucketPrefix != "" {
							sawFirstPin = true
							firstPinObsGen = wk.Status.ObservedGeneration
							events = append(events, "pin")
						}
						mu.Unlock()
					}
				}
				return client.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
			},
			Create: func(ctx context.Context, client ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
				if _, isDep := obj.(*appsv1.Deployment); isDep {
					mu.Lock()
					events = append(events, "create-dep")
					mu.Unlock()
				}
				if sec, isSec := obj.(*corev1.Secret); isSec && sec.Name == controller.ClusterKeyName(w) {
					mu.Lock()
					events = append(events, "create-key")
					mu.Unlock()
				}
				return client.Create(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, client ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
				if _, isDep := obj.(*appsv1.Deployment); isDep && patch.Type() == apitypes.ApplyPatchType {
					mu.Lock()
					events = append(events, "apply-dep")
					mu.Unlock()
				}
				return client.Patch(ctx, obj, patch, opts...)
			},
		})
		r := controller.NewWorkerReconciler(track, track, nil, controller.ProjectionOptions{
			CredentialsNamespace: apiCredentialsNamespace,
			Interval:             60 * time.Second,
		}, testRuntimeOptions)
		if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
			t.Fatalf("unexpected Reconcile error: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if !sawFirstPin || firstPinObsGen != nil {
			t.Fatalf("expected intermediate pin write with observedGeneration==nil, got saw=%v obsGen=%v", sawFirstPin, firstPinObsGen)
		}
		if len(events) < 3 || events[0] != "pin" {
			t.Fatalf("expected pin before create-key/apply-dep, got %v", events)
		}
	})

	t.Run("store deleted right after pin routes to unbound with zero children", func(t *testing.T) {
		ephem := newStaticStoreForDeployment(t, direct, envtest.UniqueName("fb-ephem"), "s3://fb-ephem", nil, nil)
		w := createTestWorker(t, direct, ns, "wk-fb-gone", ephem.Name, nil)
		deleted := false
		ic := newInterceptedDirect(t, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, client ctrlclient.Client, subResourceName string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
				err := client.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
				if err == nil && !deleted && subResourceName == "status" {
					if wk, ok := obj.(*v1alpha1.Worker); ok && wk.Status.StoreName != nil && *wk.Status.StoreName == ephem.Name {
						deleted = true
						st := &v1alpha1.ClusterStore{}
						if gerr := direct.Get(ctx, apitypes.NamespacedName{Name: ephem.Name}, st); gerr == nil {
							st.Finalizers = nil
							_ = direct.Update(ctx, st)
							_ = direct.Delete(ctx, st)
						}
					}
				}
				return err
			},
		})
		r := controller.NewWorkerReconciler(ic, direct, nil, controller.ProjectionOptions{
			CredentialsNamespace: apiCredentialsNamespace,
			Interval:             60 * time.Second,
		}, testRuntimeOptions)
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondStoreReady, controller.False, controller.ReasonStoreNotFound)
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected no Deployment when store deleted after pin, got err=%v", err)
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(w)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected no cluster-key Secret when store deleted after pin, got err=%v", err)
		}
	})
}

func TestScaleDownIfSuspended(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("sd-store"), "s3://sd-bucket", nil, nil)
	t.Cleanup(func() {
		ctx := context.Background()
		_ = direct.DeleteAllOf(ctx, &v1alpha1.Worker{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Service{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
	})
	r := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: apiCredentialsNamespace,
		Interval:             60 * time.Second,
	}, testRuntimeOptions)

	setReplicasZero := func(w *v1alpha1.Worker, mutate func(*v1alpha1.Worker)) *v1alpha1.Worker {
		t.Helper()
		fresh := &v1alpha1.Worker{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), fresh); err != nil {
			t.Fatal(err)
		}
		p := ctrlclient.MergeFrom(fresh.DeepCopy())
		if fresh.Spec.Runtime == nil {
			fresh.Spec.Runtime = &v1alpha1.WorkerRuntime{}
		}
		fresh.Spec.Runtime.Replicas = ptr.To[int32](0)
		if mutate != nil {
			mutate(fresh)
		}
		if err := direct.Patch(t.Context(), fresh, p); err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	depOf := func(w *v1alpha1.Worker) *appsv1.Deployment {
		t.Helper()
		d := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	pauseDep := func(w *v1alpha1.Worker) {
		t.Helper()
		d := depOf(w)
		p := ctrlclient.MergeFrom(d.DeepCopy())
		d.Spec.Replicas = ptr.To[int32](2)
		d.Spec.Paused = true
		if err := direct.Patch(t.Context(), d, p); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("ClusterKeyMissing scales paused Deployment to 0 and keeps Degraded", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-sd-key", store.Name, nil)
		_, w = reconcileDepWorker(t, r, w)
		pauseDep(w)
		if err := direct.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.ClusterKeyName(w)}}); err != nil {
			t.Fatal(err)
		}
		w = setReplicasZero(w, nil)
		_, w = reconcileDepWorker(t, r, w)
		expectFleetCond(t, w, controller.CondClusterKeyReady, controller.False, controller.ReasonClusterKeyMissing)
		d := depOf(w)
		if d.Spec.Replicas == nil || *d.Spec.Replicas != 0 || d.Spec.Paused {
			t.Fatalf("expected replicas=0 paused=false, got replicas=%v paused=%v", d.Spec.Replicas, d.Spec.Paused)
		}
	})

	t.Run("StoreReady=False scales Deployment to 0 and keeps StoreReady condition", func(t *testing.T) {
		badStore := newStaticStoreForDeployment(t, direct, envtest.UniqueName("sd-bad"), "s3://sd-bad", nil, nil)
		setStoreReady(t, direct, badStore)
		w := createTestWorker(t, direct, ns, "wk-sd-store", badStore.Name, nil)
		_, w = reconcileDepWorker(t, r, w)
		pauseDep(w)
		st := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: badStore.Name}, st); err != nil {
			t.Fatal(err)
		}
		if _, err := controller.WriteStatus(t.Context(), direct, st, true, func(status controller.StatusNext) {
			controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondBucketReachable, controller.False, controller.ReasonBucketUnreachable, "down"), st.GetGeneration(), time.Now())
			controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.False, controller.ReasonBucketUnreachable, "down"), st.GetGeneration(), time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		w = setReplicasZero(w, nil)
		_, w = reconcileDepWorker(t, r, w)
		expectFleetCond(t, w, controller.CondStoreReady, controller.False, controller.ReasonBucketUnreachable)
		d := depOf(w)
		if d.Spec.Replicas == nil || *d.Spec.Replicas != 0 || d.Spec.Paused {
			t.Fatalf("expected replicas=0 paused=false, got replicas=%v paused=%v", d.Spec.Replicas, d.Spec.Paused)
		}
	})

	t.Run("RuntimeClassNotFound and Deployment applyFresh refusal scale to 0", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-sd-rc", store.Name, nil)
		_, w = reconcileDepWorker(t, r, w)
		pauseDep(w)
		w = setReplicasZero(w, func(wk *v1alpha1.Worker) {
			wk.Spec.Runtime.RuntimeClassName = ptr.To("missing-rc")
		})
		_, w = reconcileDepWorker(t, r, w)
		expectFleetCond(t, w, controller.CondFleetAvailable, controller.False, controller.ReasonRuntimeClassNotFound)
		d := depOf(w)
		if d.Spec.Replicas == nil || *d.Spec.Replicas != 0 || d.Spec.Paused {
			t.Fatalf("expected replicas=0 paused=false, got replicas=%v paused=%v", d.Spec.Replicas, d.Spec.Paused)
		}

		// Force Deployment applyFresh failure via immutable field error interceptor.
		w2 := createTestWorker(t, direct, ns, "wk-sd-depfail", store.Name, nil)
		_, w2 = reconcileDepWorker(t, r, w2)
		pauseDep(w2)
		w2 = setReplicasZero(w2, nil)
		depPatchCalls := 0
		ic := newInterceptedDirect(t, interceptor.Funcs{
			Patch: func(ctx context.Context, client ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
				if _, isDep := obj.(*appsv1.Deployment); isDep && patch.Type() == apitypes.ApplyPatchType {
					depPatchCalls++
					return apierrors.NewInvalid(
						schema.GroupKind{Group: "apps", Kind: "Deployment"},
						obj.GetName(),
						field.ErrorList{field.Invalid(field.NewPath("spec", "selector"), "bad", "field is immutable")},
					)
				}
				return client.Patch(ctx, obj, patch, opts...)
			},
		})
		rFail := controller.NewWorkerReconciler(direct, ic, nil, controller.ProjectionOptions{
			CredentialsNamespace: apiCredentialsNamespace,
			Interval:             60 * time.Second,
		}, testRuntimeOptions)
		_, w2 = reconcileDepWorker(t, rFail, w2)
		if depPatchCalls == 0 {
			t.Fatal("expected applyFresh patch to be intercepted")
		}
		expectFleetCond(t, w2, controller.CondFleetAvailable, controller.False, controller.ReasonImmutableField)
		d2 := depOf(w2)
		if d2.Spec.Replicas == nil || *d2.Spec.Replicas != 0 || d2.Spec.Paused {
			t.Fatalf("expected replicas=0 paused=false on Deployment applyFresh failure, got replicas=%v paused=%v", d2.Spec.Replicas, d2.Spec.Paused)
		}
	})

	t.Run("labeled-unowned and foreign Deployments are untouched", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			labels map[string]string
		}{
			{"labeled-unowned", map[string]string{
				controller.ManagedByLabel: controller.ManagedByValue,
				controller.NameLabel:      "wk-sd-unowned",
				controller.ComponentLabel: controller.ComponentWorkerd,
			}},
			{"foreign", map[string]string{"app": "other"}},
		} {
			w := createTestWorker(t, direct, ns, map[string]string{"labeled-unowned": "wk-sd-unowned", "foreign": "wk-sd-foreign"}[tc.name], store.Name, func(wk *v1alpha1.Worker) {
				// Trigger an early non-apply exit (RuntimeClassNotFound) so
				// scaleDownIfSuspended itself is exercised without applyFresh.
				wk.Spec.Runtime = &v1alpha1.WorkerRuntime{
					Replicas:         ptr.To[int32](0),
					RuntimeClassName: ptr.To("missing-rc"),
				}
			})
			dep := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: w.Name, Labels: tc.labels},
				Spec: appsv1.DeploymentSpec{
					Replicas: ptr.To[int32](2),
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": w.Name}},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": w.Name}},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
					},
				},
			}
			if err := direct.Create(t.Context(), dep); err != nil {
				t.Fatal(err)
			}
			origRV := dep.ResourceVersion
			_, _ = reconcileDepWorker(t, r, w)
			got := depOf(w)
			if got.ResourceVersion != origRV || got.Spec.Replicas == nil || *got.Spec.Replicas != 2 {
				t.Fatalf("%s Deployment touched: rv=%s->%s replicas=%v", tc.name, origRV, got.ResourceVersion, got.Spec.Replicas)
			}
		}
	})

	t.Run("UID mismatch race aborts scale-to-zero patch without touching replacement", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-sd-uidrace", store.Name, nil)
		_, w = reconcileDepWorker(t, r, w)
		pauseDep(w)
		w = setReplicasZero(w, func(wk *v1alpha1.Worker) {
			wk.Spec.Runtime.RuntimeClassName = ptr.To("missing-rc")
		})
		swapped := false
		ic := newInterceptedDirect(t, interceptor.Funcs{
			Patch: func(ctx context.Context, client ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
				if _, isDep := obj.(*appsv1.Deployment); isDep && patch.Type() == apitypes.JSONPatchType && !swapped {
					swapped = true
					if err := direct.Delete(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: w.Name}}); err != nil {
						return err
					}
					repl := &appsv1.Deployment{
						ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: w.Name, Labels: map[string]string{"app": "replacement"}},
						Spec: appsv1.DeploymentSpec{
							Replicas: ptr.To[int32](3),
							Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "replacement"}},
							Template: corev1.PodTemplateSpec{
								ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "replacement"}},
								Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
							},
						},
					}
					if err := direct.Create(ctx, repl); err != nil {
						return err
					}
				}
				return client.Patch(ctx, obj, patch, opts...)
			},
		})
		rRace := controller.NewWorkerReconciler(direct, ic, nil, controller.ProjectionOptions{
			CredentialsNamespace: apiCredentialsNamespace,
			Interval:             60 * time.Second,
		}, testRuntimeOptions)
		res, err := rRace.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err != nil {
			t.Fatalf("expected ConflictWait retry without error, got %v", err)
		}
		if res.RequeueAfter != controller.ConflictWait {
			t.Fatalf("expected ConflictWait (%s), got %s", controller.ConflictWait, res.RequeueAfter)
		}
		got := depOf(w)
		if got.Labels["app"] != "replacement" || got.Spec.Replicas == nil || *got.Spec.Replicas != 3 {
			t.Fatalf("replacement Deployment was modified: labels=%v replicas=%v", got.Labels, got.Spec.Replicas)
		}
	})
}

func testCAForStoreProbe(t *testing.T) string {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kworkerd-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestRegistryCAProjectionLifecycle(t *testing.T) {
	ns := harness.NewNamespace(t)
	caNS := harness.NewNamespace(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("regca-store"), "s3://regca-bucket", nil, nil)
	t.Cleanup(func() {
		ctx := context.Background()
		_ = direct.DeleteAllOf(ctx, &v1alpha1.Worker{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Service{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Secret{}, ctrlclient.InNamespace(ns))
	})

	pemData := testCAForStoreProbe(t)
	caCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: caNS, Name: "reg-ca"},
		Data:       map[string]string{"ca.crt": pemData},
	}
	if err := direct.Create(t.Context(), caCM); err != nil {
		t.Fatal(err)
	}
	rt := testRuntimeOptions
	rt.RegistryCAConfigMap = caNS + "/reg-ca"
	rt.RegistryCAKey = "ca.crt"
	rt.AllowedBearerRealms = "https://auth.corp.example/jwt/auth"
	r := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: apiCredentialsNamespace,
		Interval:             60 * time.Second,
	}, rt)

	ociRef := "reg.corp.example/org/app@sha256:" + strings.Repeat("c", 64)
	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wk-regca"},
		Spec: v1alpha1.WorkerSpec{
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Source:  v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: ociRef}},
		},
	}
	if err := direct.Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}

	// (1) OCI Worker gets <w>-registry-ca mounted on stage ONLY (never workerd / SSL_CERT_FILE).
	_, w = reconcileDepWorker(t, r, w)
	projKey := apitypes.NamespacedName{Namespace: ns, Name: controller.RegistryCAName(w)}
	proj := &corev1.ConfigMap{}
	if err := direct.Get(t.Context(), projKey, proj); err != nil {
		t.Fatalf("expected <w>-registry-ca projected: %v", err)
	}
	if proj.Data[controller.CAKey] != pemData {
		t.Fatalf("projected CA mismatch")
	}
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatal(err)
	}
	stage := dep.Spec.Template.Spec.InitContainers[0]
	workerd := dep.Spec.Template.Spec.Containers[0]
	if !strings.Contains(strings.Join(stage.Args, " "), "--registry-ca-file="+controller.RegistryCAMountPath+"/"+controller.CAKey) ||
		!strings.Contains(strings.Join(stage.Args, " "), "--allowed-bearer-realms=https://auth.corp.example/jwt/auth") {
		t.Fatalf("stage args missing registry CA or realm flag: %v", stage.Args)
	}
	for _, m := range workerd.VolumeMounts {
		if m.Name == "registry-ca" {
			t.Fatal("workerd must NEVER mount registry-ca")
		}
	}
	for _, e := range append(stage.Env, workerd.Env...) {
		if e.Name == "SSL_CERT_FILE" {
			t.Fatal("SSL_CERT_FILE must NOT be set for --registry-ca-configmap")
		}
	}

	// (1b) Rotating the source ConfigMap updates projected <w>-registry-ca.
	pemData2 := testCAForStoreProbe(t)
	baseCM := caCM.DeepCopy()
	caCM.Data["ca.crt"] = pemData2
	if err := direct.Patch(t.Context(), caCM, ctrlclient.MergeFrom(baseCM)); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), projKey, proj); err != nil || proj.Data[controller.CAKey] != pemData2 {
		t.Fatalf("projected CA did not rotate: err=%v matched=%v", err, proj.Data[controller.CAKey] == pemData2)
	}

	// (2) Switching OCI -> inline cleans up managed <w>-registry-ca.
	baseW := w.DeepCopy()
	w.Spec.Source = v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {};"}}
	if err := direct.Patch(t.Context(), w, ctrlclient.MergeFrom(baseW)); err != nil {
		t.Fatal(err)
	}
	_, _ = reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), projKey, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected <w>-registry-ca cleaned up on inline switch: %v", err)
	}

	// (3) Foreign ConfigMap under <w>-registry-ca -> ForeignObject, untouched.
	wFor := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wk-regca-for"},
		Spec: v1alpha1.WorkerSpec{
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Source:  v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: ociRef}},
		},
	}
	if err := direct.Create(t.Context(), wFor); err != nil {
		t.Fatal(err)
	}
	fCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.RegistryCAName(wFor), Labels: map[string]string{"owner": "user"}},
		Data:       map[string]string{"keep": "yes"},
	}
	if err := direct.Create(t.Context(), fCM); err != nil {
		t.Fatal(err)
	}
	_, wFor = reconcileDepWorker(t, r, wFor)
	expectFleetCond(t, wFor, controller.CondReady, controller.False, controller.ReasonForeignObject)
	gotFCM := &corev1.ConfigMap{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(fCM), gotFCM); err != nil || gotFCM.Data["keep"] != "yes" {
		t.Fatalf("foreign <w>-registry-ca modified: err=%v data=%v", err, gotFCM.Data)
	}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: wFor.Name}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Deployment must NOT be created when <w>-registry-ca is foreign, got err=%v", err)
	}

	// (4) Missing or invalid PEM source ConfigMap -> FleetAvailable=False/InvalidResources.
	badRT := rt
	badRT.RegistryCAConfigMap = caNS + "/does-not-exist"
	badR := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: apiCredentialsNamespace,
		Interval:             60 * time.Second,
	}, badRT)
	wMiss := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wk-regca-miss"},
		Spec: v1alpha1.WorkerSpec{
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Source:  v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: ociRef}},
		},
	}
	if err := direct.Create(t.Context(), wMiss); err != nil {
		t.Fatal(err)
	}
	_, wMiss = reconcileDepWorker(t, badR, wMiss)
	expectFleetCond(t, wMiss, controller.CondFleetAvailable, controller.False, controller.ReasonInvalidResources)

	// (5) unbound() (pinned store deleted) cleans up managed <w>-registry-ca.
	ephemStore := newStaticStoreForDeployment(t, direct, envtest.UniqueName("regca-ephem"), "s3://regca-ephem", nil, nil)
	wUnb := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wk-regca-unb"},
		Spec: v1alpha1.WorkerSpec{
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(ephemStore.Name)},
			Source:  v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: ociRef}},
		},
	}
	if err := direct.Create(t.Context(), wUnb); err != nil {
		t.Fatal(err)
	}
	_, wUnb = reconcileDepWorker(t, r, wUnb)
	unbProjKey := apitypes.NamespacedName{Namespace: ns, Name: controller.RegistryCAName(wUnb)}
	if err := direct.Get(t.Context(), unbProjKey, &corev1.ConfigMap{}); err != nil {
		t.Fatalf("expected <w>-registry-ca created before unbound: %v", err)
	}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(ephemStore), ephemStore); err != nil {
		t.Fatal(err)
	}
	baseS := ephemStore.DeepCopy()
	ephemStore.Finalizers = nil
	if err := direct.Patch(t.Context(), ephemStore, ctrlclient.MergeFrom(baseS)); err != nil {
		t.Fatal(err)
	}
	if err := direct.Delete(t.Context(), ephemStore); err != nil {
		t.Fatal(err)
	}
	_, wUnb = reconcileDepWorker(t, r, wUnb)
	expectFleetCond(t, wUnb, controller.CondStoreReady, controller.False, controller.ReasonStoreNotFound)
	if err := direct.Get(t.Context(), unbProjKey, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected <w>-registry-ca cleaned up on unbound: %v", err)
	}
}

// serverVersionAtLeast reports whether the envtest API server is at least the
// given version (e.g. "1.33" for Service spec.trafficDistribution).
func serverVersionAtLeast(t *testing.T, min string) bool {
	t.Helper()
	disc, err := discovery.NewDiscoveryClientForConfig(harness.Config)
	if err != nil {
		t.Fatal(err)
	}
	info, err := disc.ServerVersion()
	if err != nil {
		t.Fatal(err)
	}
	have, err := version.ParseGeneric(info.GitVersion)
	if err != nil {
		t.Fatalf("parsing server version %q: %v", info.GitVersion, err)
	}
	want, err := version.ParseGeneric(min)
	if err != nil {
		t.Fatal(err)
	}
	return have.AtLeast(want)
}

func TestDeploymentSchedulingServicePDBAndAddressing(t *testing.T) {
	ns := envtest.UniqueName("dep-sched")
	if err := direct.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, ns)
		_ = direct.DeleteAllOf(context.Background(), &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Service{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &policyv1.PodDisruptionBudget{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})

	// Store with an explicit path-style addressing override.
	storeName := envtest.UniqueName("dep-sched-store")
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: storeName},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket: "s3://" + storeName,
			S3:     &v1alpha1.ClusterStoreS3Config{AddressingStyle: ptr.To("Path")},
		},
	}
	if err := direct.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := direct.Get(context.Background(), apitypes.NamespacedName{Name: storeName}, current); err != nil {
			return
		}
		if len(current.Finalizers) > 0 {
			patch := ctrlclient.MergeFrom(current.DeepCopy())
			current.Finalizers = nil
			_ = direct.Patch(context.Background(), current, patch)
		}
		_ = direct.Delete(context.Background(), current)
	})
	setStoreReady(t, direct, store)

	trafficDistributionSupported := serverVersionAtLeast(t, "1.33")
	t.Logf("trafficDistributionSupported=%v", trafficDistributionSupported)
	r := newDepReconciler(envtest.UniqueName("dep-sched-creds"))
	w := createTestWorker(t, direct, ns, "wk", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			AppDirSizeLimit:   ptr.To(intstr.FromString("256Mi")),
			PodLabels:         map[string]string{"example.com/team": "payments"},
			PriorityClassName: ptr.To("high-priority"),
			Affinity: &corev1.Affinity{
				NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{{
							MatchExpressions: []corev1.NodeSelectorRequirement{{
								Key: "kubernetes.io/os", Operator: corev1.NodeSelectorOpIn, Values: []string{"linux"},
							}},
						}},
					},
				},
			},
			TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{
				MaxSkew:           2,
				TopologyKey:       "topology.kubernetes.io/zone",
				WhenUnsatisfiable: corev1.ScheduleAnyway,
			}},
			Service: &v1alpha1.WorkerServiceConfig{
				Annotations:     map[string]string{"example.com/lb": "true"},
				SessionAffinity: ptr.To("ClientIP"),
			},
			PDB:     &v1alpha1.WorkerPDBConfig{MinAvailable: ptr.To(intstr.FromString("50%"))},
			Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: ptr.To(intstr.FromString("25%"))},
		}
		if trafficDistributionSupported {
			w.Spec.Runtime.Service.TrafficDistribution = ptr.To("PreferClose")
		}
	})

	_, out := reconcileDepWorker(t, r, w)
	expectFleetCond(t, out, controller.CondClusterKeyReady, controller.True, "")

	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
		t.Fatalf("Deployment not created: %v", err)
	}
	operator := map[string]string{
		controller.ManagedByLabel: controller.ManagedByValue,
		controller.NameLabel:      w.Name,
		controller.ComponentLabel: controller.ComponentWorkerd,
	}
	// Pod labels merge onto the template only; the selector stays operator-only.
	if dep.Spec.Template.Labels["example.com/team"] != "payments" {
		t.Fatalf("template labels = %v", dep.Spec.Template.Labels)
	}
	for k, v := range operator {
		if dep.Spec.Template.Labels[k] != v || dep.Spec.Selector.MatchLabels[k] != v {
			t.Fatalf("operator label %s=%s missing from template or selector: tpl=%v sel=%v", k, v, dep.Spec.Template.Labels, dep.Spec.Selector.MatchLabels)
		}
	}
	if len(dep.Spec.Selector.MatchLabels) != len(operator) {
		t.Fatalf("selector gained user labels: %v", dep.Spec.Selector.MatchLabels)
	}
	// StartupProbe ahead of the unchanged liveness/readiness probes.
	wc := dep.Spec.Template.Spec.Containers[0]
	if wc.StartupProbe == nil || wc.StartupProbe.TCPSocket == nil || wc.StartupProbe.TCPSocket.Port.String() != "http" ||
		wc.StartupProbe.PeriodSeconds != 2 || wc.StartupProbe.FailureThreshold != 30 {
		t.Fatalf("StartupProbe = %+v", wc.StartupProbe)
	}
	// Auto-sized stage memory: 256Mi appDir + 64Mi auto margin = 320Mi.
	stage := dep.Spec.Template.Spec.InitContainers[0]
	if got := stage.Resources.Limits[corev1.ResourceMemory]; got.String() != "320Mi" {
		t.Fatalf("stage memory limit = %q, want 320Mi", got.String())
	}
	// Scheduling fields on the Deployment PodSpec.
	ps := dep.Spec.Template.Spec
	if ps.PriorityClassName != "high-priority" {
		t.Fatalf("PriorityClassName = %q", ps.PriorityClassName)
	}
	if ps.Affinity == nil || ps.Affinity.NodeAffinity == nil {
		t.Fatalf("Affinity = %+v", ps.Affinity)
	}
	if len(ps.TopologySpreadConstraints) != 1 || ps.TopologySpreadConstraints[0].MaxSkew != 2 {
		t.Fatalf("TopologySpreadConstraints = %+v", ps.TopologySpreadConstraints)
	}
	tscSel := ps.TopologySpreadConstraints[0].LabelSelector
	if tscSel == nil || len(tscSel.MatchLabels) != len(operator) {
		t.Fatalf("nil user selector must default to operator labels, got %+v", tscSel)
	}
	for k, v := range operator {
		if tscSel.MatchLabels[k] != v {
			t.Fatalf("defaulted TSC selector = %v, want %v", tscSel.MatchLabels, operator)
		}
	}
	// Rollout override with maxUnavailable locked to 0.
	ru := dep.Spec.Strategy.RollingUpdate
	if ru == nil || ru.MaxSurge == nil || ru.MaxSurge.String() != "25%" || ru.MaxUnavailable == nil || ru.MaxUnavailable.IntVal != 0 {
		t.Fatalf("RollingUpdate = %+v", ru)
	}
	// S3 addressing override env var (Path -> false).
	foundEnv := false
	for _, e := range wc.Env {
		if e.Name == "AWS_VIRTUAL_HOSTED_STYLE_REQUEST" {
			foundEnv = true
			if e.Value != "false" {
				t.Fatalf("AWS_VIRTUAL_HOSTED_STYLE_REQUEST = %q, want false", e.Value)
			}
		}
	}
	if !foundEnv {
		t.Fatalf("AWS_VIRTUAL_HOSTED_STYLE_REQUEST missing from env: %+v", wc.Env)
	}

	// Service tuning.
	svc := &corev1.Service{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, svc); err != nil {
		t.Fatalf("Service not created: %v", err)
	}
	if svc.Annotations["example.com/lb"] != "true" {
		t.Fatalf("Service annotations = %v", svc.Annotations)
	}
	if svc.Spec.SessionAffinity != corev1.ServiceAffinityClientIP {
		t.Fatalf("SessionAffinity = %q", svc.Spec.SessionAffinity)
	}
	if trafficDistributionSupported {
		if svc.Spec.TrafficDistribution == nil || *svc.Spec.TrafficDistribution != "PreferClose" {
			t.Fatalf("TrafficDistribution = %v, want PreferClose", svc.Spec.TrafficDistribution)
		}
	} else if svc.Spec.TrafficDistribution != nil {
		t.Fatalf("TrafficDistribution must stay nil on servers without the field: %v", *svc.Spec.TrafficDistribution)
	}

	// PDB override.
	pdb := &policyv1.PodDisruptionBudget{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, pdb); err != nil {
		t.Fatalf("PDB not created: %v", err)
	}
	if pdb.Spec.MinAvailable == nil || pdb.Spec.MinAvailable.String() != "50%" || pdb.Spec.MaxUnavailable != nil {
		t.Fatalf("PDB spec = %+v, want minAvailable 50%% only", pdb.Spec)
	}

	// Scale to 1 replica: the PDB must be deleted.
	cur := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), cur); err != nil {
		t.Fatal(err)
	}
	cur.Spec.Runtime.Replicas = ptr.To(int32(1))
	if err := direct.Update(t.Context(), cur); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, cur)
	err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, &policyv1.PodDisruptionBudget{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("PDB must be deleted below 2 replicas, got err=%v", err)
	}

	// Back to 2 replicas with a maxUnavailable override: the PDB is recreated
	// with the new value (memo freshness on spec change).
	cur = &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), cur); err != nil {
		t.Fatal(err)
	}
	cur.Spec.Runtime.Replicas = ptr.To(int32(2))
	cur.Spec.Runtime.PDB = &v1alpha1.WorkerPDBConfig{MaxUnavailable: ptr.To(intstr.FromInt32(2))}
	if err := direct.Update(t.Context(), cur); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, cur)
	pdb = &policyv1.PodDisruptionBudget{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, pdb); err != nil {
		t.Fatalf("PDB not recreated: %v", err)
	}
	if pdb.Spec.MaxUnavailable == nil || pdb.Spec.MaxUnavailable.IntVal != 2 || pdb.Spec.MinAvailable != nil {
		t.Fatalf("PDB spec = %+v, want maxUnavailable 2 only", pdb.Spec)
	}
}
