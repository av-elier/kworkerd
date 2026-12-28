package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	cacheddiscovery "k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/scale"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/stagercontract"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

func rolloutScaleClient(t *testing.T) scale.ScalesGetter {
	t.Helper()
	disc, err := discovery.NewDiscoveryClientForConfig(harness.Config)
	if err != nil {
		t.Fatal(err)
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(cacheddiscovery.NewMemCacheClient(disc))
	sg, err := scale.NewForConfig(harness.Config, mapper, dynamic.LegacyAPIPathResolverFunc, scale.NewDiscoveryScaleKindResolver(disc))
	if err != nil {
		t.Fatal(err)
	}
	return sg
}

func newHolderWithKey(t *testing.T) *hmackey.Holder {
	t.Helper()
	key, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	h := &hmackey.Holder{}
	h.Set(key)
	return h
}

func setDeploymentStatus(t *testing.T, key apitypes.NamespacedName, mutate func(*appsv1.Deployment)) *appsv1.Deployment {
	t.Helper()
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), key, dep); err != nil {
		t.Fatal(err)
	}
	base := dep.DeepCopy()
	mutate(dep)
	if err := direct.Status().Patch(t.Context(), dep, ctrlclient.MergeFrom(base)); err != nil {
		t.Fatal(err)
	}
	return dep
}

func TestRolloutStatusCountsScaleAndPhaseTransitions(t *testing.T) {
	ns := envtest.UniqueName("roll-scale-ns")
	if err := direct.Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{"allow": "yes"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, ns)
		_ = direct.DeleteAllOf(context.Background(), &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &policyv1.PodDisruptionBudget{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("roll-scale-store")},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket: "s3://roll-scale",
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
		cur := &v1alpha1.ClusterStore{}
		if err := direct.Get(context.Background(), ctrlclient.ObjectKeyFromObject(store), cur); err == nil {
			p := ctrlclient.MergeFrom(cur.DeepCopy())
			cur.Finalizers = nil
			_ = direct.Patch(context.Background(), cur, p)
			_ = direct.Delete(context.Background(), cur)
		}
	})
	setStoreReady(t, direct, store)

	holder := newHolderWithKey(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	r := controller.NewWorkerReconciler(direct, direct, holder, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("roll-scale-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	r.SetClock(func() time.Time { return now })

	w := createTestWorker(t, direct, ns, "wk-scale", store.Name, nil)
	depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}

	// 1. Initial apply -> Pending (ObservedGeneration < Generation).
	_, out := reconcileDepWorker(t, r, w)
	if out.Status.Phase == nil || *out.Status.Phase != controller.PhasePending {
		t.Fatalf("initial Phase = %v, want Pending", out.Status.Phase)
	}
	if out.Status.ServiceName == nil || *out.Status.ServiceName != w.Name {
		t.Fatalf("serviceName = %v, want %s", out.Status.ServiceName, w.Name)
	}
	if out.Status.Selector == nil || *out.Status.Selector == "" {
		t.Fatalf("selector missing: %v", out.Status.Selector)
	}
	if out.Status.ReconciledRevision == nil || out.Status.ReconciledRevision.SourceDigest == nil || out.Status.ReconciledRevision.UpdatedAt == nil {
		t.Fatalf("reconciledRevision missing: %+v", out.Status.ReconciledRevision)
	}
	rv0 := out.ResourceVersion
	updatedAt0 := *out.Status.ReconciledRevision.UpdatedAt
	gen0 := out.Generation

	// Advance clock by +10s: repeated reconcile writes NOTHING (RV and UpdatedAt unchanged).
	now = now.Add(10 * time.Second)
	_, out = reconcileDepWorker(t, r, out)
	if out.ResourceVersion != rv0 || *out.Status.ReconciledRevision.UpdatedAt != updatedAt0 {
		t.Fatalf("repeated reconcile wrote: rv %s->%s updatedAt %s->%s",
			rv0, out.ResourceVersion, updatedAt0, *out.Status.ReconciledRevision.UpdatedAt)
	}

	// 2. Partial rollout -> RollingOut.
	setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
		d.Status.ObservedGeneration = d.Generation
		d.Status.Replicas = 2
		d.Status.UpdatedReplicas = 1
		d.Status.ReadyReplicas = 1
		d.Status.AvailableReplicas = 1
		d.Status.UnavailableReplicas = 1
	})
	_, out = reconcileDepWorker(t, r, out)
	if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseRollingOut {
		t.Fatalf("partial rollout Phase = %v, want RollingOut", out.Status.Phase)
	}

	// 3. Fully ready -> Ready, counts and /scale GET match.
	setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
		d.Status.ObservedGeneration = d.Generation
		d.Status.Replicas = 2
		d.Status.UpdatedReplicas = 2
		d.Status.ReadyReplicas = 2
		d.Status.AvailableReplicas = 2
		d.Status.UnavailableReplicas = 0
	})
	_, out = reconcileDepWorker(t, r, out)
	expectFleetCond(t, out, controller.CondFleetAvailable, controller.True, "")
	expectFleetCond(t, out, controller.CondReady, controller.True, "")
	if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseReady {
		t.Fatalf("Phase = %v, want Ready", out.Status.Phase)
	}
	if out.Generation != gen0 {
		t.Fatalf("controller reconcile bumped Worker generation: %d -> %d", gen0, out.Generation)
	}

	// 4. /scale subresource flow: 2 -> 4 -> 0 -> 2.
	sg := rolloutScaleClient(t)
	gr := v1alpha1.GroupVersion.WithResource("workers").GroupResource()
	scaleTo := func(want int32) {
		t.Helper()
		sc, err := sg.Scales(ns).Get(t.Context(), gr, w.Name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sc.Spec.Replicas = want
		if _, err := sg.Scales(ns).Update(t.Context(), gr, sc, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
			t.Fatal(err)
		}
		genAfterScale := w.Generation
		_, out = reconcileDepWorker(t, r, w)
		if out.Generation != genAfterScale {
			t.Fatalf("reconcile modified Worker spec (generation %d -> %d)", genAfterScale, out.Generation)
		}
		if out.Spec.Runtime == nil || out.Spec.Runtime.Replicas == nil || *out.Spec.Runtime.Replicas != want {
			t.Fatalf("spec.runtime.replicas = %+v, want %d", out.Spec.Runtime, want)
		}
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if *dep.Spec.Replicas != want {
			t.Fatalf("Deployment spec.replicas = %d, want %d", *dep.Spec.Replicas, want)
		}
	}

	scaleTo(4)
	setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
		d.Status.ObservedGeneration = d.Generation
		d.Status.Replicas = 4
		d.Status.UpdatedReplicas = 4
		d.Status.ReadyReplicas = 4
		d.Status.AvailableReplicas = 4
		d.Status.UnavailableReplicas = 0
	})
	_, out = reconcileDepWorker(t, r, out)
	sc, err := sg.Scales(ns).Get(t.Context(), gr, w.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sc.Spec.Replicas != 4 || sc.Status.Replicas != 4 || sc.Status.Selector != *out.Status.Selector {
		t.Fatalf("GET /scale = spec:%d status:%d sel:%q, want 4/4/%q", sc.Spec.Replicas, sc.Status.Replicas, sc.Status.Selector, *out.Status.Selector)
	}

	// Scale to 0 -> ScaledToZero / Suspended + PDB deleted.
	scaleTo(0)
	expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonScaledToZero)
	expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonScaledToZero)
	if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseSuspended {
		t.Fatalf("replicas=0 Phase = %v, want Suspended", out.Status.Phase)
	}
	if err := direct.Get(t.Context(), depKey, &policyv1.PodDisruptionBudget{}); !apierrors.IsNotFound(err) {
		t.Fatalf("PDB must be deleted at replicas=0, got %v", err)
	}

	// Scale 0 -> 2 -> PDB restored, RollingOut then Ready.
	scaleTo(2)
	if err := direct.Get(t.Context(), depKey, &policyv1.PodDisruptionBudget{}); err != nil {
		t.Fatalf("PDB must be restored on 0->2: %v", err)
	}
	setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
		d.Status.ObservedGeneration = d.Generation
		d.Status.Replicas = 2
		d.Status.UpdatedReplicas = 1
		d.Status.ReadyReplicas = 1
		d.Status.AvailableReplicas = 1
		d.Status.UnavailableReplicas = 1
	})
	_, out = reconcileDepWorker(t, r, out)
	if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseRollingOut {
		t.Fatalf("0->2 Phase = %v, want RollingOut", out.Status.Phase)
	}
	setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
		d.Status.ObservedGeneration = d.Generation
		d.Status.Replicas = 2
		d.Status.UpdatedReplicas = 2
		d.Status.ReadyReplicas = 2
		d.Status.AvailableReplicas = 2
		d.Status.UnavailableReplicas = 0
	})
	_, out = reconcileDepWorker(t, r, out)
	expectFleetCond(t, out, controller.CondFleetAvailable, controller.True, "")
	expectFleetCond(t, out, controller.CondReady, controller.True, "")
	if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseReady {
		t.Fatalf("0->2 restored Phase = %v, want Ready", out.Status.Phase)
	}

	// Revocation -> Degraded (early nil-hook resets Phase via PhaseFromReady).
	nsObj := &corev1.Namespace{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: ns}, nsObj); err != nil {
		t.Fatal(err)
	}
	nsPatch := ctrlclient.MergeFrom(nsObj.DeepCopy())
	nsObj.Labels["allow"] = "no"
	if err := direct.Patch(t.Context(), nsObj, nsPatch); err != nil {
		t.Fatal(err)
	}
	_, out = reconcileDepWorker(t, r, out)
	if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseDegraded {
		t.Fatalf("revoked Phase = %v, want Degraded", out.Status.Phase)
	}
}

func TestRolloutStalledPodScopingAndHolderGuard(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("roll-pod-store"))
	holder := newHolderWithKey(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	r := controller.NewWorkerReconciler(direct, direct, holder, controller.ProjectionOptions{
		CredentialsNamespace: envtest.UniqueName("roll-pod-creds"),
		Interval:             5 * time.Second,
	}, testRuntimeOptions)
	r.SetClock(func() time.Time { return now })

	t.Run("holder non-nil and not ready returns ConflictWait without stripping annotation", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-hold", store.Name, nil)
		reconcileDepWorker(t, r, w)
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		ann0 := dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
		if ann0 == "" {
			t.Fatalf("expected %s annotation on Deployment", controller.ReconciledRevisionAnnotation)
		}
		rv0 := dep.ResourceVersion

		emptyHolder := &hmackey.Holder{}
		rWait := controller.NewWorkerReconciler(direct, direct, emptyHolder, controller.ProjectionOptions{
			CredentialsNamespace: envtest.UniqueName("roll-wait-creds"),
			Interval:             5 * time.Second,
		}, testRuntimeOptions)
		res, err := rWait.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err != nil || res.RequeueAfter != controller.ConflictWait {
			t.Fatalf("expected ConflictWait with nil err, got res=%+v err=%v", res, err)
		}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if dep.ResourceVersion != rv0 || dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation] != ann0 {
			t.Fatalf("holder not-ready altered Deployment or stripped annotation: rv %s->%s ann %q->%q",
				rv0, dep.ResourceVersion, ann0, dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation])
		}

		// Inline code change updates digest, annotation, and UpdatedAt.
		now = now.Add(10 * time.Second)
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
			t.Fatal(err)
		}
		p := ctrlclient.MergeFrom(w.DeepCopy())
		w.Spec.Source.Inline.Code = "export default { fetch() { return new Response('v2') } }"
		if err := direct.Patch(t.Context(), w, p); err != nil {
			t.Fatal(err)
		}
		_, out := reconcileDepWorker(t, r, w)
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if out.Status.ReconciledRevision == nil || out.Status.ReconciledRevision.SourceDigest == nil || out.Status.ReconciledRevision.UpdatedAt == nil {
			t.Fatalf("inline edit missing status.reconciledRevision: %+v", out.Status.ReconciledRevision)
		}
		gotAnn := dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
		if gotAnn == ann0 || gotAnn != *out.Status.ReconciledRevision.SourceDigest {
			t.Fatalf("inline edit annotation = %q (prev %q), want %q", gotAnn, ann0, *out.Status.ReconciledRevision.SourceDigest)
		}
		if *out.Status.ReconciledRevision.UpdatedAt == "2026-12-20T12:00:00Z" {
			t.Fatalf("inline edit did not advance UpdatedAt: %q", *out.Status.ReconciledRevision.UpdatedAt)
		}
	})

	t.Run("RolloutStalled on current generation", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-stall", store.Name, nil)
		reconcileDepWorker(t, r, w)
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Conditions = []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
			}}
		})
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonRolloutStalled)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonRolloutStalled)
		if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseDegraded {
			t.Fatalf("stalled Phase = %v, want Degraded", out.Status.Phase)
		}
	})

	t.Run("current ReplicaSet pod scoping ignores old RS and spoofed pods, StagingFailed beats ImagePullBackOff", func(t *testing.T) {
		if err := direct.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "otel-sec"},
			StringData: map[string]string{"headers": "authorization=Bearer%20tok"},
		}); err != nil {
			t.Fatal(err)
		}
		w := createTestWorker(t, direct, ns, "wk-pods", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{
				Telemetry: &v1alpha1.WorkerTelemetry{
					Mode:                 ptr.To("otlp"),
					OTLPEndpoint:         ptr.To("https://otel.example.com:4318"),
					OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "otel-sec"},
				},
			}
		})
		reconcileDepWorker(t, r, w)
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		depPatch := ctrlclient.MergeFrom(dep.DeepCopy())
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations["deployment.kubernetes.io/revision"] = "2"
		if err := direct.Patch(t.Context(), dep, depPatch); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Replicas = 2
			d.Status.UpdatedReplicas = 2
			d.Status.ReadyReplicas = 2
			d.Status.AvailableReplicas = 2
			d.Status.UnavailableReplicas = 0
		})
		lbls := dep.Spec.Template.Labels
		makeRS := func(name, rev string) *appsv1.ReplicaSet {
			rs := &appsv1.ReplicaSet{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       ns,
					Name:            name,
					Labels:          lbls,
					Annotations:     map[string]string{"deployment.kubernetes.io/revision": rev},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
				},
				Spec: appsv1.ReplicaSetSpec{
					Selector: dep.Spec.Selector,
					Template: dep.Spec.Template,
				},
			}
			if err := direct.Create(t.Context(), rs); err != nil {
				t.Fatal(err)
			}
			return rs
		}
		oldRS := makeRS("wk-pods-rs1", "1")
		curRS := makeRS("wk-pods-rs2", "2")
		// Foreign Deployment + ReplicaSet sharing matching labels & revision must be ignored.
		otherDep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "other-dep"},
			Spec: appsv1.DeploymentSpec{
				Selector: dep.Spec.Selector,
				Template: dep.Spec.Template,
			},
		}
		if err := direct.Create(t.Context(), otherDep); err != nil {
			t.Fatal(err)
		}
		otherRS := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            "aaa-other-rs2",
				Labels:          lbls,
				Annotations:     map[string]string{"deployment.kubernetes.io/revision": "2"},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(otherDep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
			},
			Spec: appsv1.ReplicaSetSpec{Selector: dep.Spec.Selector, Template: dep.Spec.Template},
		}
		if err := direct.Create(t.Context(), otherRS); err != nil {
			t.Fatal(err)
		}

		makePod := func(name string, owner *appsv1.ReplicaSet, initSt, appSt []corev1.ContainerStatus) *corev1.Pod {
			p := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: lbls},
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: "stage", Image: "pause"}},
					Containers:     []corev1.Container{{Name: "workerd", Image: "pause"}},
				},
			}
			if owner != nil {
				p.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(owner, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))}
			}
			if err := direct.Create(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			p.Status.InitContainerStatuses = initSt
			p.Status.ContainerStatuses = appSt
			if err := direct.Status().Update(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			return p
		}

		// Failing pod on old RS, foreign Deployment's RS, and unowned spoofed pod -> ignored, Worker stays Ready!
		makePod("old-fail", oldRS, []corev1.ContainerStatus{{Name: "stage", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}}}, nil)
		makePod("foreign-rs-fail", otherRS, []corev1.ContainerStatus{{Name: "stage", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}}}, nil)
		makePod("spoof-fail", nil, []corev1.ContainerStatus{{Name: "stage", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}}}, nil)
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.True, "")

		// Current RS pod in ImagePullBackOff -> ImagePullBackOff.
		makePod("a-pull", curRS, nil, []corev1.ContainerStatus{{Name: "workerd", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}})
		_, out = reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonImagePullBackOff)

		// Add higher-name current RS pod in StagingFailed -> StagingFailed beats ImagePullBackOff!
		makePod("z-stage", curRS, []corev1.ContainerStatus{{Name: "stage", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2}}}}, nil)
		_, out = reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonStagingFailed)
		if controller.FindCondition(out.Status.Conditions, controller.CondInputsReady) != nil {
			t.Fatalf("unmapped exit 2 must not set InputsReady: %+v", out.Status.Conditions)
		}
	})

	t.Run("workerd CrashLoopBackOff and OOMKilled set Degraded with InputsReady=True and recover when Ready", func(t *testing.T) {
		canary := "CANARY_CRASH_MSG"
		w := createTestWorker(t, direct, ns, "wk-crash", store.Name, nil)
		reconcileDepWorker(t, r, w)
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		depPatch := ctrlclient.MergeFrom(dep.DeepCopy())
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations["deployment.kubernetes.io/revision"] = "1"
		if err := direct.Patch(t.Context(), dep, depPatch); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Replicas = 2
			d.Status.UpdatedReplicas = 2
			d.Status.ReadyReplicas = 1
			d.Status.AvailableReplicas = 1
			d.Status.UnavailableReplicas = 1
			d.Status.Conditions = []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
			}}
		})
		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            "wk-crash-rs1",
				Labels:          dep.Spec.Template.Labels,
				Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
			},
			Spec: appsv1.ReplicaSetSpec{Selector: dep.Spec.Selector, Template: dep.Spec.Template},
		}
		if err := direct.Create(t.Context(), rs); err != nil {
			t.Fatal(err)
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            "wk-crash-pod1",
				Labels:          dep.Spec.Template.Labels,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
			Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{{Name: "stage", Image: "pause"}},
				Containers:     []corev1.Container{{Name: "workerd", Image: "pause"}},
			},
		}
		if err := direct.Create(t.Context(), pod); err != nil {
			t.Fatal(err)
		}
		setPodStatus := func(appCS corev1.ContainerStatus) {
			t.Helper()
			if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(pod), pod); err != nil {
				t.Fatal(err)
			}
			pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
				Name:  "stage",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
			}}
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{appCS}
			if err := direct.Status().Update(t.Context(), pod); err != nil {
				t.Fatal(err)
			}
		}

		// 1. CrashLoopBackOff beats RolloutStalled, sets InputsReady=True and Phase=Degraded, strips canary.
		setPodStatus(corev1.ContainerStatus{
			Name:                 "workerd",
			Ready:                false,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: canary}},
		})
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondInputsReady, controller.True, "")
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonWorkerdCrashLoop)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonWorkerdCrashLoop)
		if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseDegraded {
			t.Fatalf("phase = %v, want Degraded", out.Status.Phase)
		}
		if strings.Contains(controller.FindCondition(out.Status.Conditions, controller.CondFleetAvailable).Message, canary) {
			t.Fatal("canary leaked into WorkerdCrashLoop message")
		}

		// 2. Explicit OOMKilled transitions FleetAvailable and Ready to ContainerOOMKilled.
		setPodStatus(corev1.ContainerStatus{
			Name:                 "workerd",
			Ready:                false,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", Message: canary}},
		})
		_, out = reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondInputsReady, controller.True, "")
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonContainerOOMKilled)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonContainerOOMKilled)

		// 3. Recovery: Running && Ready: true with stale OOMKilled LastTerminationState clears Degraded -> Ready!
		setPodStatus(corev1.ContainerStatus{
			Name:                 "workerd",
			Ready:                true,
			State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", Message: canary}},
		})
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ReadyReplicas = 2
			d.Status.AvailableReplicas = 2
			d.Status.UnavailableReplicas = 0
			d.Status.Conditions = nil
		})
		_, out = reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.True, "")
		expectFleetCond(t, out, controller.CondReady, controller.True, "")
		if out.Status.Phase == nil || *out.Status.Phase != controller.PhaseReady {
			t.Fatalf("phase after recovery = %v, want Ready", out.Status.Phase)
		}
	})

	t.Run("stager exit codes 10 and 12 map to InputsReady, survive RolloutStalled, tie-break ahead of generic exit 1, preserve on early returns, and clear on recovery and scale 0", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-inputs", store.Name, nil)
		reconcileDepWorker(t, r, w)
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		depPatch := ctrlclient.MergeFrom(dep.DeepCopy())
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations["deployment.kubernetes.io/revision"] = "1"
		if err := direct.Patch(t.Context(), dep, depPatch); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Replicas = 2
			d.Status.UpdatedReplicas = 2
			d.Status.ReadyReplicas = 0
			d.Status.AvailableReplicas = 0
			d.Status.UnavailableReplicas = 2
		})
		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            "wk-inputs-rs1",
				Labels:          dep.Spec.Template.Labels,
				Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
			},
			Spec: appsv1.ReplicaSetSpec{Selector: dep.Spec.Selector, Template: dep.Spec.Template},
		}
		if err := direct.Create(t.Context(), rs); err != nil {
			t.Fatal(err)
		}
		createStagePod := func(name string, exitCode int32) *corev1.Pod {
			p := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       ns,
					Name:            name,
					Labels:          dep.Spec.Template.Labels,
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
				},
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: "stage", Image: "pause"}},
					Containers:     []corev1.Container{{Name: "workerd", Image: "pause"}},
				},
			}
			if err := direct.Create(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{{
				Name:  "stage",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exitCode}},
			}}
			if err := direct.Status().Update(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			return p
		}

		// Multi-pod tie-break: pod "a-generic" (exit 1) + pod "z-wrangler" (exit 10) -> WranglerJsonInvalid wins.
		pGen := createStagePod("a-generic", stagercontract.ExitFailed)
		p10 := createStagePod("z-wrangler", stagercontract.ExitWranglerJsonInvalid)
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonWranglerJsonInvalid)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonStagingFailed)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonWranglerJsonInvalid)

		// RolloutStalled + exit 10 -> FleetAvailable=RolloutStalled, InputsReady and Ready stay WranglerJsonInvalid.
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.Conditions = []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
			}}
		})
		_, out = reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonWranglerJsonInvalid)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonRolloutStalled)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonWranglerJsonInvalid)

		// Early return (RuntimeClassNotFound) preserves stale InputsReady=False, while Ready reports RuntimeClassNotFound.
		curW := &v1alpha1.Worker{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), curW); err != nil {
			t.Fatal(err)
		}
		wp := ctrlclient.MergeFrom(curW.DeepCopy())
		curW.Spec.Runtime = &v1alpha1.WorkerRuntime{RuntimeClassName: ptr.To("missing-rc")}
		if err := direct.Patch(t.Context(), curW, wp); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, curW)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonWranglerJsonInvalid)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonRuntimeClassNotFound)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonRuntimeClassNotFound)

		// Early return (ClusterKeyMissing) preserves stale InputsReady=False, while Ready reports ClusterKeyMissing.
		wp = ctrlclient.MergeFrom(curW.DeepCopy())
		curW.Spec.Runtime = nil
		if err := direct.Patch(t.Context(), curW, wp); err != nil {
			t.Fatal(err)
		}
		if err := direct.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.ClusterKeyName(curW)}}); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, curW)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonWranglerJsonInvalid)
		expectFleetCond(t, out, controller.CondClusterKeyReady, controller.False, controller.ReasonClusterKeyMissing)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonClusterKeyMissing)

		// Restore cluster key and swap to exit 12 -> BundleTooLarge.
		if err := direct.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      controller.ClusterKeyName(curW),
				Labels: map[string]string{
					controller.ManagedByLabel: controller.ManagedByValue,
					controller.NameLabel:      curW.Name,
					controller.ComponentLabel: controller.ComponentClusterKey,
				},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(curW, v1alpha1.GroupVersion.WithKind("Worker"))},
			},
			Immutable: ptr.To(true),
			Data:      map[string][]byte{controller.ClusterKeyEntry: []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")},
		}); err != nil {
			t.Fatal(err)
		}
		_ = direct.Delete(t.Context(), pGen)
		// Swap to exit 12 -> BundleTooLarge.
		p10.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "stage",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitBundleTooLarge}},
		}}
		if err := direct.Status().Update(t.Context(), p10); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.Conditions = nil
			d.Status.ObservedGeneration = d.Generation
		})
		_, out = reconcileDepWorker(t, r, curW)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonBundleTooLarge)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonStagingFailed)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonBundleTooLarge)

		// Swap to exit 11 -> BindingNameConflict.
		p10.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "stage",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitBindingNameConflict}},
		}}
		if err := direct.Status().Update(t.Context(), p10); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, curW)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonBindingNameConflict)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonStagingFailed)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonBindingNameConflict)

		// Swap back to exit 12 -> BundleTooLarge before ObservedGeneration window check.
		p10.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "stage",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitBundleTooLarge}},
		}}
		if err := direct.Status().Update(t.Context(), p10); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, curW)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonBundleTooLarge)

		// ObservedGeneration < Generation window does not flap InputsReady away,
		// while Ready reflects the unevaluated rollout (Unknown/Reconciling).
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation - 1
		})
		_, out = reconcileDepWorker(t, r, curW)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonBundleTooLarge)
		expectFleetCond(t, out, controller.CondReady, controller.Unknown, controller.ReasonReconciling)

		// Exit 20 (StagerContractMismatch) clears persisted InputsReady=False,
		// sets FleetAvailable and Ready to StagerContractMismatch, and stays
		// ahead of RolloutStalled past progressDeadlineSeconds.
		p10.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "stage",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitContractMismatch}},
		}}
		if err := direct.Status().Update(t.Context(), p10); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Conditions = []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
			}}
		})
		_, out = reconcileDepWorker(t, r, curW)
		if controller.FindCondition(out.Status.Conditions, controller.CondInputsReady) != nil {
			t.Fatalf("exit 20 must clear persisted InputsReady=False, got %+v", out.Status.Conditions)
		}
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonStagerContractMismatch)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonStagerContractMismatch)

		// Exit 21 (DigestMismatch) clears persisted InputsReady=False, sets
		// FleetAvailable and Ready to DigestMismatch, and beats RolloutStalled.
		p10.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "stage",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitDigestMismatch}},
		}}
		if err := direct.Status().Update(t.Context(), p10); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Conditions = []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
			}}
		})
		_, out = reconcileDepWorker(t, r, curW)
		if controller.FindCondition(out.Status.Conditions, controller.CondInputsReady) != nil {
			t.Fatalf("exit 21 must clear persisted InputsReady=False, got %+v", out.Status.Conditions)
		}
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonDigestMismatch)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonDigestMismatch)

		// Recovery clears StagerContractMismatch/DigestMismatch and yields Ready=True.
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.Conditions = nil
		})
		p10.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "stage",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
		}}
		if err := direct.Status().Update(t.Context(), p10); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Replicas = 2
			d.Status.UpdatedReplicas = 2
			d.Status.ReadyReplicas = 2
			d.Status.AvailableReplicas = 2
			d.Status.UnavailableReplicas = 0
		})
		_, out = reconcileDepWorker(t, r, curW)
		if c := controller.FindCondition(out.Status.Conditions, controller.CondInputsReady); c == nil || c.Status != controller.True {
			t.Fatalf("recovery with inspected healthy pod must set InputsReady=True, got %+v", out.Status.Conditions)
		}
		expectFleetCond(t, out, controller.CondReady, controller.True, "")

		// Set exit 10 again, then scale to 0 -> sets InputsReady=True.
		p10.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "stage",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitWranglerJsonInvalid}},
		}}
		if err := direct.Status().Update(t.Context(), p10); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, curW)
		expectFleetCond(t, out, controller.CondInputsReady, controller.False, controller.ReasonWranglerJsonInvalid)

		wp = ctrlclient.MergeFrom(curW.DeepCopy())
		curW.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)}
		if err := direct.Patch(t.Context(), curW, wp); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, curW)
		if c := controller.FindCondition(out.Status.Conditions, controller.CondInputsReady); c == nil || c.Status != controller.True {
			t.Fatalf("scale-to-zero must set InputsReady=True, got %+v", out.Status.Conditions)
		}
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonScaledToZero)
	})

	t.Run("no ReplicaSet, no non-terminating pod, or Pending pod leaves InputsReady unset", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-nopod", store.Name, nil)
		_, out := reconcileDepWorker(t, r, w)
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Replicas = 2
			d.Status.UpdatedReplicas = 2
		})
		_, out = reconcileDepWorker(t, r, out)
		if c := controller.FindCondition(out.Status.Conditions, controller.CondInputsReady); c != nil {
			t.Fatalf("expected InputsReady unset when no ReplicaSet/pod has been inspected, got %+v", c)
		}
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		depPatch := ctrlclient.MergeFrom(dep.DeepCopy())
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations["deployment.kubernetes.io/revision"] = "1"
		if err := direct.Patch(t.Context(), dep, depPatch); err != nil {
			t.Fatal(err)
		}
		setDeploymentStatus(t, depKey, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
		})
		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            "wk-nopod-rs1",
				Labels:          dep.Spec.Template.Labels,
				Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
			},
			Spec: appsv1.ReplicaSetSpec{Selector: dep.Spec.Selector, Template: dep.Spec.Template},
		}
		if err := direct.Create(t.Context(), rs); err != nil {
			t.Fatal(err)
		}
		pendingPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            "wk-nopod-pending",
				Labels:          dep.Spec.Template.Labels,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
			Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{{Name: controller.StageContainerName, Image: "pause"}},
				Containers:     []corev1.Container{{Name: "workerd", Image: "pause"}},
			},
		}
		if err := direct.Create(t.Context(), pendingPod); err != nil {
			t.Fatal(err)
		}
		_, out = reconcileDepWorker(t, r, out)
		if c := controller.FindCondition(out.Status.Conditions, controller.CondInputsReady); c != nil {
			t.Fatalf("expected InputsReady unset while pod stage has not exited 0, got %+v", c)
		}
	})
}

// TestWorkerdImageUpgrade verifies Block 7.3: changing --workerd-image updates
// the workerd container image (never stage), kworkerd.io/reconciled-revision,
// status.reconciledRevision.{sourceDigest,workerdImage,updatedAt} for both active
// and suspended Workers, leaves cluster-key and spec.runtime.replicas untouched,
// stays stable across no-op/converged reconciles, and reproduces the original
// digest on rollback with a fresh Holder holding the same HMAC key bytes.
func TestWorkerdImageUpgrade(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("wk-upg-store"))
	keyBytes, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	holder1 := &hmackey.Holder{}
	holder1.Set(keyBytes)

	imageV1 := "docker.io/cloudflare/workerd@sha256:" + strings.Repeat("a", 64)
	imageV2 := "docker.io/cloudflare/workerd@sha256:" + strings.Repeat("d", 64)
	stagerImg := testRuntimeOptions.StagerImage
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	now := t0

	makeRec := func(h *hmackey.Holder, img string) *controller.WorkerReconciler {
		opts := testRuntimeOptions
		opts.WorkerdImage = img
		r := controller.NewWorkerReconciler(direct, direct, h, controller.ProjectionOptions{Interval: 5 * time.Second}, opts)
		r.SetClock(func() time.Time { return now })
		return r
	}
	findImage := func(containers []corev1.Container, name string) string {
		for _, c := range containers {
			if c.Name == name {
				return c.Image
			}
		}
		return ""
	}
	convergeDep := func(key apitypes.NamespacedName, desired int32) {
		setDeploymentStatus(t, key, func(d *appsv1.Deployment) {
			d.Status.ObservedGeneration = d.Generation
			d.Status.Replicas = desired
			d.Status.UpdatedReplicas = desired
			d.Status.ReadyReplicas = desired
			d.Status.AvailableReplicas = desired
			d.Status.UnavailableReplicas = 0
		})
	}

	r1 := makeRec(holder1, imageV1)
	wa := createTestWorker(t, direct, ns, "wk-up-a", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](2)}
	})
	wb := createTestWorker(t, direct, ns, "wk-up-b", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)}
	})

	// Phase 1: baseline with imageV1 at t0.
	_, wa = reconcileDepWorker(t, r1, wa)
	_, wb = reconcileDepWorker(t, r1, wb)
	waKey := ctrlclient.ObjectKeyFromObject(wa)
	wbKey := ctrlclient.ObjectKeyFromObject(wb)
	convergeDep(waKey, 2)
	convergeDep(wbKey, 0)
	_, wa = reconcileDepWorker(t, r1, wa)
	_, wb = reconcileDepWorker(t, r1, wb)
	if wa.Status.Phase == nil || *wa.Status.Phase != controller.PhaseReady {
		t.Fatalf("wa phase = %v, want Ready", wa.Status.Phase)
	}
	if wb.Status.Phase == nil || *wb.Status.Phase != controller.PhaseSuspended {
		t.Fatalf("wb phase = %v, want Suspended", wb.Status.Phase)
	}
	waGen0, wbGen0 := wa.Generation, wb.Generation
	digestV1 := *wa.Status.ReconciledRevision.SourceDigest
	digestV1B := *wb.Status.ReconciledRevision.SourceDigest
	ckA0 := &corev1.Secret{}
	ckB0 := &corev1.Secret{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wa)}, ckA0); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(wb)}, ckB0); err != nil {
		t.Fatal(err)
	}
	depA0, depB0 := &appsv1.Deployment{}, &appsv1.Deployment{}
	if err := direct.Get(t.Context(), waKey, depA0); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), wbKey, depB0); err != nil {
		t.Fatal(err)
	}
	if !apierrors.IsNotFound(direct.Get(t.Context(), wbKey, &policyv1.PodDisruptionBudget{})) {
		t.Fatal("expected no PDB for suspended Worker wk-up-b")
	}

	// Phase 2: steady no-op at t0 + 1m writes nothing and preserves UpdatedAt.
	now = t0.Add(1 * time.Minute)
	waRV0, wbRV0 := wa.ResourceVersion, wb.ResourceVersion
	_, wa = reconcileDepWorker(t, r1, wa)
	_, wb = reconcileDepWorker(t, r1, wb)
	depACheck, depBCheck := &appsv1.Deployment{}, &appsv1.Deployment{}
	if err := direct.Get(t.Context(), waKey, depACheck); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), wbKey, depBCheck); err != nil {
		t.Fatal(err)
	}
	if wa.ResourceVersion != waRV0 || wb.ResourceVersion != wbRV0 ||
		depACheck.ResourceVersion != depA0.ResourceVersion || depBCheck.ResourceVersion != depB0.ResourceVersion ||
		*wa.Status.ReconciledRevision.UpdatedAt != controller.FormatTime(t0) ||
		*wb.Status.ReconciledRevision.UpdatedAt != controller.FormatTime(t0) {
		t.Fatalf("no-op reconcile mutated objects or UpdatedAt")
	}

	// Phase 3: upgrade to imageV2 at t0 + 2m with a fresh reconciler.
	now = t0.Add(2 * time.Minute)
	r2 := makeRec(holder1, imageV2)
	_, wa = reconcileDepWorker(t, r2, wa)
	_, wb = reconcileDepWorker(t, r2, wb)
	if wa.Generation != waGen0 || *wa.Spec.Runtime.Replicas != 2 || wb.Generation != wbGen0 || *wb.Spec.Runtime.Replicas != 0 {
		t.Fatalf("upgrade mutated Worker spec/generation (D7)")
	}
	expectFleetCond(t, wa, controller.CondFleetAvailable, controller.Unknown, controller.ReasonReconciling)
	if wa.Status.Phase == nil || *wa.Status.Phase != controller.PhasePending {
		t.Fatalf("wa phase before ObservedGeneration catch-up = %v, want Pending", wa.Status.Phase)
	}
	expectFleetCond(t, wb, controller.CondFleetAvailable, controller.False, controller.ReasonScaledToZero)
	if wb.Status.Phase == nil || *wb.Status.Phase != controller.PhaseSuspended {
		t.Fatalf("wb phase after upgrade = %v, want Suspended", wb.Status.Phase)
	}
	for _, tc := range []struct {
		key      apitypes.NamespacedName
		w        *v1alpha1.Worker
		oldDig   string
		oldCK    *corev1.Secret
		wantTime string
	}{
		{waKey, wa, digestV1, ckA0, controller.FormatTime(now)},
		{wbKey, wb, digestV1B, ckB0, controller.FormatTime(now)},
	} {
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), tc.key, dep); err != nil {
			t.Fatal(err)
		}
		if got := findImage(dep.Spec.Template.Spec.Containers, controller.WorkerdContainerName); got != imageV2 {
			t.Fatalf("%s workerd image = %q, want %q", tc.key, got, imageV2)
		}
		if got := findImage(dep.Spec.Template.Spec.InitContainers, controller.StageContainerName); got != stagerImg {
			t.Fatalf("%s stage image changed to %q, want %q", tc.key, got, stagerImg)
		}
		rev := tc.w.Status.ReconciledRevision
		ann := dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
		if rev == nil || rev.SourceDigest == nil || *rev.SourceDigest == tc.oldDig || *rev.SourceDigest != ann {
			t.Fatalf("%s digest did not update cleanly: rev=%+v ann=%q old=%q", tc.key, rev, ann, tc.oldDig)
		}
		if rev.WorkerdImage == nil || *rev.WorkerdImage != imageV2 {
			t.Fatalf("%s workerdImage = %v, want %q", tc.key, rev.WorkerdImage, imageV2)
		}
		if rev.UpdatedAt == nil || *rev.UpdatedAt != tc.wantTime {
			t.Fatalf("%s updatedAt = %v, want %q", tc.key, rev.UpdatedAt, tc.wantTime)
		}
		ck := &corev1.Secret{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: tc.oldCK.Name}, ck); err != nil {
			t.Fatal(err)
		}
		if ck.UID != tc.oldCK.UID || ck.ResourceVersion != tc.oldCK.ResourceVersion {
			t.Fatalf("%s cluster-key mutated during upgrade", tc.key)
		}
	}

	// Simulate ObservedGeneration catching up mid-rollout (UpdatedReplicas=1) -> RollingOut, UpdatedAt unchanged.
	setDeploymentStatus(t, waKey, func(d *appsv1.Deployment) {
		d.Status.ObservedGeneration = d.Generation
		d.Status.Replicas = 2
		d.Status.UpdatedReplicas = 1
		d.Status.ReadyReplicas = 1
		d.Status.AvailableReplicas = 1
		d.Status.UnavailableReplicas = 1
	})
	_, wa = reconcileDepWorker(t, r2, wa)
	if wa.Status.Phase == nil || *wa.Status.Phase != controller.PhaseRollingOut {
		t.Fatalf("wa phase mid-rollout = %v, want RollingOut", wa.Status.Phase)
	}
	if *wa.Status.ReconciledRevision.UpdatedAt != controller.FormatTime(t0.Add(2*time.Minute)) {
		t.Fatalf("wa updatedAt changed mid-rollout: %s", *wa.Status.ReconciledRevision.UpdatedAt)
	}

	// Phase 4: post-convergence stability at t0 + 3m.
	now = t0.Add(3 * time.Minute)
	convergeDep(waKey, 2)
	_, wa = reconcileDepWorker(t, r2, wa)
	expectFleetCond(t, wa, controller.CondFleetAvailable, controller.True, "")
	if wa.Status.Phase == nil || *wa.Status.Phase != controller.PhaseReady {
		t.Fatalf("wa phase after convergence = %v, want Ready", wa.Status.Phase)
	}
	if *wa.Status.ReconciledRevision.UpdatedAt != controller.FormatTime(t0.Add(2*time.Minute)) {
		t.Fatalf("wa updatedAt drifted after convergence: %s", *wa.Status.ReconciledRevision.UpdatedAt)
	}

	// Phase 5: rollback to imageV1 at t0 + 4m using a fresh Holder loaded with the same HMAC key bytes.
	now = t0.Add(4 * time.Minute)
	sameKeyHolder := &hmackey.Holder{}
	sameKeyHolder.Set(keyBytes)
	rRollback := makeRec(sameKeyHolder, imageV1)
	_, wa = reconcileDepWorker(t, rRollback, wa)
	_, wb = reconcileDepWorker(t, rRollback, wb)
	if *wa.Status.ReconciledRevision.SourceDigest != digestV1 || *wb.Status.ReconciledRevision.SourceDigest != digestV1B {
		t.Fatalf("rollback with same HMAC key did not reproduce Phase 1 sourceDigest")
	}
	for _, tc := range []struct {
		key   apitypes.NamespacedName
		w     *v1alpha1.Worker
		gen0  int64
		rep0  int32
		oldCK *corev1.Secret
	}{
		{waKey, wa, waGen0, 2, ckA0},
		{wbKey, wb, wbGen0, 0, ckB0},
	} {
		if tc.w.Generation != tc.gen0 || *tc.w.Spec.Runtime.Replicas != tc.rep0 {
			t.Fatalf("%s rollback mutated Worker spec/generation (D7)", tc.key)
		}
		if *tc.w.Status.ReconciledRevision.WorkerdImage != imageV1 || *tc.w.Status.ReconciledRevision.UpdatedAt != controller.FormatTime(now) {
			t.Fatalf("%s rollback status unexpected: %+v", tc.key, tc.w.Status.ReconciledRevision)
		}
		depRoll := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), tc.key, depRoll); err != nil {
			t.Fatal(err)
		}
		if got := findImage(depRoll.Spec.Template.Spec.Containers, controller.WorkerdContainerName); got != imageV1 {
			t.Fatalf("%s rollback image = %q, want %q", tc.key, got, imageV1)
		}
		ck := &corev1.Secret{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: tc.oldCK.Name}, ck); err != nil {
			t.Fatal(err)
		}
		if ck.UID != tc.oldCK.UID || ck.ResourceVersion != tc.oldCK.ResourceVersion {
			t.Fatalf("%s cluster-key mutated during rollback", tc.key)
		}
	}

	// A different HMAC key yields a different digest even with imageV1 restored.
	otherKey, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	otherHolder := &hmackey.Holder{}
	otherHolder.Set(otherKey)
	rOther := makeRec(otherHolder, imageV1)
	_, wa = reconcileDepWorker(t, rOther, wa)
	if *wa.Status.ReconciledRevision.SourceDigest == digestV1 {
		t.Fatal("different HMAC key unexpectedly reproduced Phase 1 sourceDigest")
	}
}
