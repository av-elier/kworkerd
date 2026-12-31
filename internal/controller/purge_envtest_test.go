package controller_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/stagercontract"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

func newPurgeReconciler(credsNS string, allowHTTP bool) *controller.WorkerReconciler {
	opts := testRuntimeOptions
	opts.AllowHTTPBucketEndpoints = allowHTTP
	return controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: credsNS,
		Interval:             5 * time.Second,
	}, opts)
}

func newPurgeCredsNS(t *testing.T) string {
	t.Helper()
	ns := envtest.UniqueName("purge-creds")
	if err := direct.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = direct.DeleteAllOf(context.Background(), &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})
	return ns
}

func newPurgeWorkerNS(t *testing.T) string {
	t.Helper()
	ns := harness.NewNamespace(t)
	t.Cleanup(func() {
		ctx := context.Background()
		_ = direct.DeleteAllOf(ctx, &batchv1.Job{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Pod{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(ctx, &corev1.ServiceAccount{}, ctrlclient.InNamespace(ns))
	})
	return ns
}

func createS3CredsAndCA(t *testing.T, credsNS string) (*v1alpha1.CredentialsSecretRef, *v1alpha1.CABundleConfigMapRef) {
	t.Helper()
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: credsNS, Name: envtest.UniqueName("s3-creds")},
		Data: map[string][]byte{
			"AWS_ACCESS_KEY_ID":     []byte("test-ak"),
			"AWS_SECRET_ACCESS_KEY": []byte("test-sk-123456"),
		},
	}
	if err := direct.Create(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: credsNS, Name: envtest.UniqueName("s3-ca")},
		Data:       map[string]string{"ca.crt": string(projectionPEM(t))},
	}
	if err := direct.Create(t.Context(), cm); err != nil {
		t.Fatal(err)
	}
	return &v1alpha1.CredentialsSecretRef{Namespace: credsNS, Name: sec.Name},
		&v1alpha1.CABundleConfigMapRef{Namespace: credsNS, Name: cm.Name}
}

func markDepScaledToZero(t *testing.T, dep *appsv1.Deployment) {
	t.Helper()
	base := dep.DeepCopy()
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.Replicas = 0
	if err := direct.Status().Patch(t.Context(), dep, ctrlclient.MergeFrom(base)); err != nil {
		t.Fatal(err)
	}
}

func fullJobCompleteStatus() batchv1.JobStatus {
	now := metav1.Now()
	return batchv1.JobStatus{
		StartTime:      &now,
		CompletionTime: &now,
		Succeeded:      1,
		Conditions: []batchv1.JobCondition{
			{
				Type:               batchv1.JobSuccessCriteriaMet,
				Status:             corev1.ConditionTrue,
				LastProbeTime:      now,
				LastTransitionTime: now,
			},
			{
				Type:               batchv1.JobComplete,
				Status:             corev1.ConditionTrue,
				LastProbeTime:      now,
				LastTransitionTime: now,
			},
		},
	}
}

func fullJobFailedStatus() batchv1.JobStatus {
	now := metav1.Now()
	return batchv1.JobStatus{
		StartTime: &now,
		Failed:    3,
		Conditions: []batchv1.JobCondition{
			{
				Type:               batchv1.JobFailureTarget,
				Status:             corev1.ConditionTrue,
				LastProbeTime:      now,
				LastTransitionTime: now,
			},
			{
				Type:               batchv1.JobFailed,
				Status:             corev1.ConditionTrue,
				LastProbeTime:      now,
				LastTransitionTime: now,
			},
		},
	}
}

func expectPurgeCond(t *testing.T, w *v1alpha1.Worker, wantStatus, wantReason string) *v1alpha1.Condition {
	t.Helper()
	if w.Status.Phase == nil || *w.Status.Phase != controller.PhasePurging {
		t.Fatalf("Phase = %v, want %s", w.Status.Phase, controller.PhasePurging)
	}
	c := controller.FindCondition(w.Status.Conditions, controller.CondReady)
	if c == nil || c.Status != wantStatus || c.Reason != wantReason {
		t.Fatalf("Ready = %+v, want (%s, %s)", c, wantStatus, wantReason)
	}
	return c
}

func argPresent(args []string, prefix string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

func argEqual(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestPurgeFinalizerGuardsAndReread(t *testing.T) {
	scheme := direct.Scheme()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "prod", Generation: 1},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://prod"},
	}

	t.Run("FinalizerForbiddenStopsSilently", func(t *testing.T) {
		w := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "forbid", Generation: 1},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To("prod")},
			},
		}
		writes := 0
		fc := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(w, store.DeepCopy()).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
					writes++
					if _, ok := obj.(*v1alpha1.Worker); ok {
						return apierrors.NewInvalid(
							schema.GroupKind{Group: v1alpha1.GroupVersion.Group, Kind: "Worker"},
							obj.GetName(),
							field.ErrorList{field.Forbidden(field.NewPath("metadata", "finalizers"), "no new finalizers can be added if the object is being deleted")},
						)
					}
					return c.Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		r := controller.NewWorkerReconciler(fc, fc, nil, controller.ProjectionOptions{}, testRuntimeOptions)
		if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
			t.Fatalf("expected silent nil error on IsFinalizerForbidden, got %v", err)
		}
		if writes != 1 {
			t.Fatalf("writes = %d, want 1 (only the refused finalizer patch)", writes)
		}
		gotStore := &v1alpha1.ClusterStore{}
		if err := fc.Get(t.Context(), apitypes.NamespacedName{Name: "prod"}, gotStore); err != nil {
			t.Fatal(err)
		}
		if controller.HasFinalizer(gotStore, controller.InUseFinalizer) {
			t.Fatal("ClusterStore was claimed despite IsFinalizerForbidden")
		}
	})

	t.Run("LaggingCacheUsesDirectAndSkipsBind", func(t *testing.T) {
		now := metav1.Now()
		liveW := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:         "tenants",
				Name:              "lag",
				Generation:        1,
				Finalizers:        []string{controller.PurgeFinalizer},
				DeletionTimestamp: &now,
			},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To("prod")},
			},
		}
		staleW := liveW.DeepCopy()
		staleW.DeletionTimestamp = nil

		directC := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(liveW, store.DeepCopy()).Build()
		cachedC := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(staleW, store.DeepCopy()).Build()

		r := controller.NewWorkerReconciler(cachedC, directC, nil, controller.ProjectionOptions{}, testRuntimeOptions)
		if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(liveW)}); err != nil {
			t.Fatalf("Reconcile returned %v", err)
		}
		gotW := &v1alpha1.Worker{}
		err := directC.Get(t.Context(), ctrlclient.ObjectKeyFromObject(liveW), gotW)
		if !apierrors.IsNotFound(err) && controller.HasFinalizer(gotW, controller.PurgeFinalizer) {
			t.Fatalf("PurgeFinalizer still present after direct deletion check (err=%v)", err)
		}
		gotStore := &v1alpha1.ClusterStore{}
		if err := directC.Get(t.Context(), apitypes.NamespacedName{Name: "prod"}, gotStore); err != nil {
			t.Fatal(err)
		}
		if controller.HasFinalizer(gotStore, controller.InUseFinalizer) {
			t.Fatal("ClusterStore was claimed despite direct DeletionTimestamp")
		}
	})

	t.Run("PatchFinalizersConcurrentUpdateAndDeletionReread", func(t *testing.T) {
		staleW := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "reread", Generation: 1},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To("missing"), DeletionPolicy: ptr.To("Purge")},
			},
		}
		freshW := staleW.DeepCopy()
		freshW.Generation = 2
		freshW.Status.StoreName = ptr.To("missing")
		freshW.Status.BucketPrefix = ptr.To("s3://missing/tenants/reread/")
		stamped := false
		directC := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(freshW).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
					if err := c.Patch(ctx, obj, patch, opts...); err != nil {
						return err
					}
					if !stamped {
						stamped = true
						// Concurrent deletion arrives right after PurgeFinalizer is added.
						if err := c.Delete(ctx, obj); err != nil {
							return err
						}
					}
					return nil
				},
			}).Build()
		cachedC := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(staleW).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, _ ctrlclient.Client, sub string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
					return directC.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		r := controller.NewWorkerReconciler(cachedC, directC, nil, controller.ProjectionOptions{}, testRuntimeOptions)
		if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(freshW)}); err != nil {
			t.Fatalf("Reconcile returned %v", err)
		}
		got := &v1alpha1.Worker{}
		if err := directC.Get(t.Context(), ctrlclient.ObjectKeyFromObject(freshW), got); err != nil {
			t.Fatal(err)
		}
		cond := expectPurgeCond(t, got, controller.False, controller.ReasonPurgeFailed)
		if cond.ObservedGeneration == nil || *cond.ObservedGeneration != 2 {
			t.Fatalf("ObservedGeneration = %v, want 2 (fresh re-read after PatchFinalizers)", cond.ObservedGeneration)
		}
	})
}

func TestPurgeRetainAndSkipAnnotation(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	b := newBinding(t)
	r := newPurgeReconciler(newPurgeCredsNS(t), false)

	for _, tc := range []struct {
		name   string
		policy *string
	}{
		{name: "ret-default", policy: nil},
		{name: "ret-explicit", policy: ptr.To("Retain")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("ret-s"), "s3://ret-b", nil, nil)
			w := createTestWorker(t, direct, ns, tc.name, store.Name, func(w *v1alpha1.Worker) {
				w.Spec.Storage.DeletionPolicy = tc.policy
			})
			_, w = reconcileDepWorker(t, r, w)
			if !controller.HasFinalizer(w, controller.PurgeFinalizer) {
				t.Fatal("missing PurgeFinalizer after first bind")
			}
			if err := direct.Delete(t.Context(), w); err != nil {
				t.Fatal(err)
			}
			res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
			if err != nil || res.RequeueAfter != 0 {
				t.Fatalf("Retain deletion = (%+v, %v), want (0, nil)", res, err)
			}
			if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), &v1alpha1.Worker{}); !apierrors.IsNotFound(err) {
				t.Fatalf("Worker still exists after Retain deletion: %v", err)
			}
			jobs := &batchv1.JobList{}
			if err := direct.List(t.Context(), jobs, ctrlclient.InNamespace(ns)); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatalf("Retain created %d purge Jobs", len(jobs.Items))
			}
			if err := direct.Delete(t.Context(), b.readStore(store.Name)); err != nil {
				t.Fatal(err)
			}
			b.awaitRelease(store.Name)
		})
	}

	t.Run("SkipAnnotationReleasesFromPurgeFailed", func(t *testing.T) {
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("skip-s"), "s3://skip-b", nil, nil)
		w := createTestWorker(t, direct, ns, "skip-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
			w.Finalizers = []string{metav1.FinalizerDeleteDependents}
		})
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)

		base := w.DeepCopy()
		if w.Annotations == nil {
			w.Annotations = map[string]string{}
		}
		w.Annotations[controller.SkipPurgeAnnotation] = "true"
		if err := direct.Patch(t.Context(), w, ctrlclient.MergeFrom(base)); err != nil {
			t.Fatal(err)
		}
		res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err != nil || res.RequeueAfter != 0 {
			t.Fatalf("skip deletion = (%+v, %v), want (0, nil)", res, err)
		}
		// Foreground finalizer still holds deletion, but PurgeFinalizer is gone.
		got := &v1alpha1.Worker{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), got); err != nil {
			t.Fatal(err)
		}
		if controller.HasFinalizer(got, controller.PurgeFinalizer) {
			t.Fatal("PurgeFinalizer was not removed with skip-purge-on-delete=true")
		}
		base = got.DeepCopy()
		got.Finalizers = nil
		_ = direct.Patch(t.Context(), got, ctrlclient.MergeFrom(base))
	})
}

func TestPurgeHappyPathAndJobContract(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	credsNS := newPurgeCredsNS(t)
	credsRef, caRef := createS3CredsAndCA(t, credsNS)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("hp-s"), "s3://hp-bucket/base", credsRef, caRef)
	baseStore := store.DeepCopy()
	store.Spec.Endpoint = ptr.To("https://s3.example.test:9000")
	store.Spec.Region = ptr.To("eu-central-1")
	if err := direct.Patch(t.Context(), store, ctrlclient.MergeFrom(baseStore)); err != nil {
		t.Fatal(err)
	}
	r := newPurgeReconciler(credsNS, false)

	pullSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "reg-pull"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	if err := direct.Create(t.Context(), pullSecret); err != nil {
		t.Fatal(err)
	}

	w := createTestWorker(t, direct, ns, "hp-w", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Replicas:         ptr.To[int32](2),
			NodeSelector:     map[string]string{"disk": "nvme"},
			Tolerations:      []v1alpha1.Toleration{{Key: ptr.To("dedicated"), Operator: ptr.To("Equal"), Value: ptr.To("workers"), Effect: ptr.To("NoSchedule")}},
			ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: pullSecret.Name}},
		}
	})
	_, w = reconcileDepWorker(t, r, w)

	// Mark Deployment Paused=true to verify Step B clears Paused and scales to 0.
	depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), depKey, dep); err != nil {
		t.Fatal(err)
	}
	depBase := dep.DeepCopy()
	dep.Spec.Paused = true
	if err := direct.Patch(t.Context(), dep, ctrlclient.MergeFrom(depBase)); err != nil {
		t.Fatal(err)
	}

	if err := direct.Delete(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	// Step B1: scales Deployment to 0, clears Paused, leaves spec.runtime.replicas=2.
	res, w := reconcileDepWorker(t, r, w)
	expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
	if res.RequeueAfter != 2*time.Second {
		t.Fatalf("RequeueAfter = %v, want 2s", res.RequeueAfter)
	}
	if w.Spec.Runtime == nil || w.Spec.Runtime.Replicas == nil || *w.Spec.Runtime.Replicas != 2 {
		t.Fatalf("worker.spec.runtime.replicas mutated: %+v", w.Spec.Runtime)
	}
	if err := direct.Get(t.Context(), depKey, dep); err != nil {
		t.Fatal(err)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 || dep.Spec.Paused {
		t.Fatalf("Deployment not scaled/unpaused: replicas=%v paused=%v", dep.Spec.Replicas, dep.Spec.Paused)
	}

	// Step B2: wait while ObservedGeneration < Generation.
	_, w = reconcileDepWorker(t, r, w)
	expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Fatalf("purge Job created while ObservedGeneration stale: %v", err)
	}

	// Step B3: wait while Status.Replicas > 0.
	depBase = dep.DeepCopy()
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.Replicas = 1
	if err := direct.Status().Patch(t.Context(), dep, ctrlclient.MergeFrom(depBase)); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Fatalf("purge Job created while Status.Replicas > 0: %v", err)
	}
	markDepScaledToZero(t, dep)

	// Step C: Running, Pending, and "" workerd pods block; Succeeded/Failed and
	// component=purge pods do not block.
	mkPod := func(name, component string, phase corev1.PodPhase) *corev1.Pod {
		p := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      name,
				Labels: map[string]string{
					controller.ManagedByLabel: controller.ManagedByValue,
					controller.NameLabel:      w.Name,
					controller.ComponentLabel: component,
				},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "pause"}}},
		}
		if err := direct.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		if phase != "" {
			pb := p.DeepCopy()
			p.Status.Phase = phase
			if err := direct.Status().Patch(t.Context(), p, ctrlclient.MergeFrom(pb)); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	for _, phase := range []corev1.PodPhase{corev1.PodRunning, corev1.PodPending, ""} {
		pname := "blk-" + strings.ToLower(string(phase))
		if phase == "" {
			pname = "blk-empty"
		}
		p := mkPod(pname, controller.ComponentWorkerd, phase)
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
			t.Fatalf("purge Job created while workerd pod in phase %q", phase)
		}
		_ = direct.Delete(t.Context(), p)
	}
	mkPod("term-ok", controller.ComponentWorkerd, corev1.PodSucceeded)
	mkPod("term-fail", controller.ComponentWorkerd, corev1.PodFailed)
	mkPod("purge-run", controller.ComponentPurge, corev1.PodRunning)

	// Step F: creates deterministic <name>-purge Job.
	res, w = reconcileDepWorker(t, r, w)
	if res.RequeueAfter != 0 {
		t.Fatalf("Job creation RequeueAfter = %v, want 0", res.RequeueAfter)
	}
	c := expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
	if c.Message != "purge Job is running" {
		t.Fatalf("message = %q, want %q", c.Message, "purge Job is running")
	}

	jobKey := apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}
	job := &batchv1.Job{}
	if err := direct.Get(t.Context(), jobKey, job); err != nil {
		t.Fatal(err)
	}
	if job.Spec.TTLSecondsAfterFinished != nil {
		t.Fatalf("TTLSecondsAfterFinished = %v, want nil", *job.Spec.TTLSecondsAfterFinished)
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != controller.PurgeJobBackoffLimit {
		t.Fatalf("BackoffLimit = %v, want %d", job.Spec.BackoffLimit, controller.PurgeJobBackoffLimit)
	}
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != controller.PurgeJobActiveDeadlineSeconds {
		t.Fatalf("ActiveDeadlineSeconds = %v, want %d", job.Spec.ActiveDeadlineSeconds, controller.PurgeJobActiveDeadlineSeconds)
	}
	for _, lbls := range []map[string]string{job.Labels, job.Spec.Template.Labels} {
		if lbls[controller.ManagedByLabel] != controller.ManagedByValue ||
			lbls[controller.NameLabel] != w.Name ||
			lbls[controller.ComponentLabel] != controller.ComponentPurge {
			t.Fatalf("unexpected labels: %+v", lbls)
		}
	}
	if ref := metav1.GetControllerOf(job); ref == nil || ref.UID != w.UID || ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Fatalf("bad OwnerReference: %+v", ref)
	}
	ps := job.Spec.Template.Spec
	if ps.RestartPolicy != corev1.RestartPolicyNever ||
		ps.AutomountServiceAccountToken == nil || *ps.AutomountServiceAccountToken ||
		ps.EnableServiceLinks == nil || *ps.EnableServiceLinks ||
		ps.RuntimeClassName != nil ||
		ps.ServiceAccountName != "" {
		t.Fatalf("unexpected PodSpec flags: %+v", ps)
	}
	if ps.SecurityContext == nil || ps.SecurityContext.FSGroup == nil || *ps.SecurityContext.FSGroup != controller.RestrictedUID {
		t.Fatalf("unexpected PodSecurityContext: %+v", ps.SecurityContext)
	}
	if ps.NodeSelector["disk"] != "nvme" || len(ps.Tolerations) != 1 ||
		ps.Tolerations[0].Key != "dedicated" || ps.Tolerations[0].Operator != corev1.TolerationOpEqual ||
		ps.Tolerations[0].Value != "workers" || ps.Tolerations[0].Effect != corev1.TaintEffectNoSchedule ||
		len(ps.ImagePullSecrets) != 1 || ps.ImagePullSecrets[0].Name != pullSecret.Name {
		t.Fatalf("runtime propagation missing: nodeSelector=%v tolerations=%v pull=%v", ps.NodeSelector, ps.Tolerations, ps.ImagePullSecrets)
	}
	ctr := ps.Containers[0]
	if ctr.Resources.Requests[corev1.ResourceCPU] != resource.MustParse(controller.DefaultStageCPURequest) ||
		ctr.Resources.Limits[corev1.ResourceMemory] != resource.MustParse(controller.DefaultStageMemoryLimit) {
		t.Fatalf("unexpected Resources: %+v", ctr.Resources)
	}
	for _, want := range []string{
		stagercontract.PurgeSubcommand,
		"--" + stagercontract.FlagContract + "=" + strconv.Itoa(stagercontract.ContractVersion),
		"--" + stagercontract.FlagBucketPrefix + "=" + *w.Status.BucketPrefix,
		"--" + stagercontract.FlagWorkerNamespace + "=" + ns,
		"--" + stagercontract.FlagWorkerName + "=" + w.Name,
		"--" + stagercontract.FlagPurgeDeadline + "=" + stagercontract.DefaultPurgeDeadline.String(),
		"--" + stagercontract.FlagEndpoint + "=https://s3.example.test:9000",
		"--" + stagercontract.FlagRegion + "=eu-central-1",
		"--" + stagercontract.FlagCAFile + "=" + controller.CABundleMountPath + "/" + controller.CAKey,
		"--" + stagercontract.FlagCredsFile + "=" + controller.S3CredsMountPath + "/" + controller.ProjectionKey,
	} {
		if !argEqual(ctr.Args, want) {
			t.Fatalf("missing arg %q in %v", want, ctr.Args)
		}
	}
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != controller.PurgeJobActiveDeadlineSeconds {
		t.Fatalf("default ActiveDeadlineSeconds = %v, want %d", job.Spec.ActiveDeadlineSeconds, controller.PurgeJobActiveDeadlineSeconds)
	}
	customRT := testRuntimeOptions
	customRT.PurgeDeadline = 2 * time.Minute
	customJob, customErr := controller.BuildPurgeJob(w, store, *w.Status.BucketPrefix, customRT, direct.Scheme())
	if customErr != nil {
		t.Fatalf("BuildPurgeJob custom deadline: %v", customErr)
	}
	if customJob.Spec.ActiveDeadlineSeconds == nil || *customJob.Spec.ActiveDeadlineSeconds != 150 {
		t.Fatalf("custom ActiveDeadlineSeconds = %v, want 150", customJob.Spec.ActiveDeadlineSeconds)
	}
	if !argEqual(customJob.Spec.Template.Spec.Containers[0].Args, "--"+stagercontract.FlagPurgeDeadline+"=2m0s") {
		t.Fatalf("custom purge args missing --purge-deadline=2m0s: %v", customJob.Spec.Template.Spec.Containers[0].Args)
	}
	if argPresent(ctr.Args, "--"+stagercontract.FlagAllowHTTPBucket) {
		t.Fatalf("unexpected allow-http arg in %v", ctr.Args)
	}
	for _, v := range ps.Volumes {
		if v.Secret != nil {
			if v.Secret.DefaultMode == nil || *v.Secret.DefaultMode != controller.DefaultSecretMode {
				t.Fatalf("secret volume mode = %v, want %o", v.Secret.DefaultMode, controller.DefaultSecretMode)
			}
			if len(v.Secret.Items) != 1 || v.Secret.Items[0].Key != controller.ProjectionKey || v.Secret.Items[0].Path != controller.ProjectionKey {
				t.Fatalf("secret volume items = %+v", v.Secret.Items)
			}
		}
		if v.ConfigMap != nil {
			if len(v.ConfigMap.Items) != 1 || v.ConfigMap.Items[0].Key != controller.CAKey || v.ConfigMap.Items[0].Path != controller.CAKey {
				t.Fatalf("configMap volume items = %+v", v.ConfigMap.Items)
			}
		}
	}
	for _, m := range ctr.VolumeMounts {
		if !m.ReadOnly || m.SubPath != "" {
			t.Fatalf("volume mount must be readOnly without subPath: %+v", m)
		}
	}

	// Verify restricted PSS admits a real Pod from job.Spec.Template.Spec.
	pssNS := envtest.UniqueName("purge-pss")
	if err := direct.Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: pssNS,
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
		_ = direct.DeleteAllOf(context.Background(), &corev1.Pod{}, ctrlclient.InNamespace(pssNS))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: pssNS}})
	})
	if err := direct.Create(t.Context(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: pssNS, Name: "purge-pss-pod", Labels: job.Spec.Template.Labels},
		Spec:       ps,
	}); err != nil {
		t.Fatalf("restricted PSS rejected purge Job PodTemplate: %v", err)
	}

	// Steady message check: reconciling again while Job is active does not bump Worker RV.
	rvBefore := w.ResourceVersion
	_, w = reconcileDepWorker(t, r, w)
	if w.ResourceVersion != rvBefore {
		t.Fatalf("steady active Job bumped Worker RV %s -> %s", rvBefore, w.ResourceVersion)
	}

	// Multi-Job precedence: JobComplete=True + active Job => stays waiting.
	extraSpec := job.Spec.DeepCopy()
	extraSpec.Selector = nil
	delete(extraSpec.Template.Labels, "controller-uid")
	delete(extraSpec.Template.Labels, "batch.kubernetes.io/controller-uid")
	delete(extraSpec.Template.Labels, "job-name")
	delete(extraSpec.Template.Labels, "batch.kubernetes.io/job-name")
	extraJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            w.Name + "-purge-extra",
			Labels:          job.Labels,
			OwnerReferences: job.OwnerReferences,
		},
		Spec: *extraSpec,
	}
	if err := direct.Create(t.Context(), extraJob); err != nil {
		t.Fatal(err)
	}
	jobBase := job.DeepCopy()
	job.Status = fullJobCompleteStatus()
	if err := direct.Status().Patch(t.Context(), job, ctrlclient.MergeFrom(jobBase)); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)

	// Intermediate SuccessCriteriaMet and FailureTarget conditions each remain active
	// (Kubernetes 1.35 makes SuccessCriteriaMet=True sticky and mutually exclusive
	// with FailureTarget=True, so test SuccessCriteriaMet on its own Job).
	now := metav1.Now()
	scmJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            w.Name + "-purge-scm",
			Labels:          job.Labels,
			OwnerReferences: job.OwnerReferences,
		},
		Spec: *extraSpec.DeepCopy(),
	}
	if err := direct.Create(t.Context(), scmJob); err != nil {
		t.Fatal(err)
	}
	scmBase := scmJob.DeepCopy()
	scmJob.Status = batchv1.JobStatus{
		StartTime: &now,
		Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue, LastProbeTime: now, LastTransitionTime: now},
		},
	}
	if err := direct.Status().Patch(t.Context(), scmJob, ctrlclient.MergeFrom(scmBase)); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
	if err := direct.Delete(t.Context(), scmJob, ctrlclient.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil {
		t.Fatal(err)
	}

	ftBase := extraJob.DeepCopy()
	extraJob.Status = batchv1.JobStatus{
		StartTime: &now,
		Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, LastProbeTime: now, LastTransitionTime: now},
		},
	}
	if err := direct.Status().Patch(t.Context(), extraJob, ctrlclient.MergeFrom(ftBase)); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)

	// JobFailed=True beats JobComplete=True and holds with RequeueAfter=0 (no duplicate Job).
	extraBase := extraJob.DeepCopy()
	startTime := extraBase.Status.StartTime
	extraJob.Status = fullJobFailedStatus()
	if startTime != nil {
		// Preserve the existing StartTime so a clock-second tick between the
		// FailureTarget and Failed patches never rewrites status.startTime on 1.35.0.
		extraJob.Status.StartTime = startTime
	}
	if err := direct.Status().Patch(t.Context(), extraJob, ctrlclient.MergeFrom(extraBase)); err != nil {
		t.Fatal(err)
	}
	res, w = reconcileDepWorker(t, r, w)
	if res.RequeueAfter != 0 {
		t.Fatalf("JobFailed RequeueAfter = %v, want 0", res.RequeueAfter)
	}
	expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)

	// Manual delete of failed Job + deleting completed Job lets Step F create a fresh <name>-purge Job.
	if err := direct.Delete(t.Context(), extraJob, ctrlclient.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil {
		t.Fatal(err)
	}
	if err := direct.Delete(t.Context(), job, ctrlclient.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil {
		t.Fatal(err)
	}
	_, w = reconcileDepWorker(t, r, w)
	expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
	retried := &batchv1.Job{}
	if err := direct.Get(t.Context(), jobKey, retried); err != nil {
		t.Fatalf("expected retry purge Job after deleting failed Job: %v", err)
	}

	// Unowned labeled purge Job (even with JobFailed=True) must be ignored by IsControlledBy.
	unownedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      w.Name + "-purge-unowned",
			Labels:    job.Labels,
		},
		Spec: *extraSpec.DeepCopy(),
	}
	if err := direct.Create(t.Context(), unownedJob); err != nil {
		t.Fatal(err)
	}
	unownedBase := unownedJob.DeepCopy()
	unownedJob.Status = fullJobFailedStatus()
	if err := direct.Status().Patch(t.Context(), unownedJob, ctrlclient.MergeFrom(unownedBase)); err != nil {
		t.Fatal(err)
	}

	// Completing the Job removes PurgeFinalizer and deletes Worker.
	retriedBase := retried.DeepCopy()
	retried.Status = fullJobCompleteStatus()
	if err := direct.Status().Patch(t.Context(), retried, ctrlclient.MergeFrom(retriedBase)); err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("JobComplete reconcile = (%+v, %v), want (0, nil)", res, err)
	}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), &v1alpha1.Worker{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Worker still present after JobComplete: %v", err)
	}
}

func TestPurgeGCSAndWorkloadIdentityAndHTTPFlag(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	credsNS := newPurgeCredsNS(t)

	t.Run("GCSNoS3FlagsNoCA", func(t *testing.T) {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: credsNS, Name: envtest.UniqueName("gcs-creds")},
			Data:       map[string][]byte{"GOOGLE_APPLICATION_CREDENTIALS_JSON": []byte(projectionJSONKey(t))},
		}
		if err := direct.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("gcs-s"), "gs://gcs-bucket",
			&v1alpha1.CredentialsSecretRef{Namespace: credsNS, Name: sec.Name}, nil)
		r := newPurgeReconciler(credsNS, false)
		w := createTestWorker(t, direct, ns, "gcs-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		})
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
			t.Fatal(err)
		}
		markDepScaledToZero(t, dep)
		_, w = reconcileDepWorker(t, r, w)
		job := &batchv1.Job{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, job); err != nil {
			t.Fatal(err)
		}
		args := job.Spec.Template.Spec.Containers[0].Args
		for _, forbid := range []string{"--" + stagercontract.FlagEndpoint, "--" + stagercontract.FlagRegion, "--" + stagercontract.FlagCAFile, "--" + stagercontract.FlagAllowHTTPBucket} {
			if argPresent(args, forbid) {
				t.Fatalf("unexpected S3-only flag %s in GCS purge args %v", forbid, args)
			}
		}
		if !argEqual(args, "--"+stagercontract.FlagCredsFile+"="+controller.GCPCredsMountPath+"/"+controller.ProjectionKey) {
			t.Fatalf("missing GCS creds-file arg in %v", args)
		}
		// Defense-in-depth unit check bypassing CRD CEL: BuildPurgeJob ignores
		// S3-only endpoint/region/caBundleConfigMapRef fields on gs:// stores.
		dirtyGCS := store.DeepCopy()
		dirtyGCS.Spec.Endpoint = ptr.To("https://s3.example.test")
		dirtyGCS.Spec.Region = ptr.To("us-east-1")
		dirtyGCS.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Namespace: credsNS, Name: "ca"}
		built, err := controller.BuildPurgeJob(w, dirtyGCS, *w.Status.BucketPrefix, testRuntimeOptions, direct.Scheme())
		if err != nil {
			t.Fatal(err)
		}
		builtArgs := built.Spec.Template.Spec.Containers[0].Args
		for _, forbid := range []string{"--" + stagercontract.FlagEndpoint, "--" + stagercontract.FlagRegion, "--" + stagercontract.FlagCAFile, "--" + stagercontract.FlagAllowHTTPBucket} {
			if argPresent(builtArgs, forbid) {
				t.Fatalf("BuildPurgeJob emitted S3-only flag %s on gs:// store: %v", forbid, builtArgs)
			}
		}
	})

	t.Run("WorkloadIdentityMissingAndPresentSA", func(t *testing.T) {
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("wi-s"), "s3://wi-bucket", nil, nil)
		r := newPurgeReconciler(credsNS, false)
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wi-sa"}}
		if err := direct.Create(t.Context(), sa); err != nil {
			t.Fatal(err)
		}
		w := createTestWorker(t, direct, ns, "wi-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{ServiceAccountName: ptr.To(sa.Name)}
		})
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
			t.Fatal(err)
		}
		markDepScaledToZero(t, dep)
		if err := direct.Delete(t.Context(), sa); err != nil {
			t.Fatal(err)
		}
		res, w := reconcileDepWorker(t, r, w)
		if res.RequeueAfter <= 0 {
			t.Fatalf("missing WI SA should requeue, got %v", res.RequeueAfter)
		}
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		if err := direct.Create(t.Context(), &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: sa.Name}}); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		job := &batchv1.Job{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, job); err != nil {
			t.Fatal(err)
		}
		if job.Spec.Template.Spec.ServiceAccountName != sa.Name {
			t.Fatalf("ServiceAccountName = %q, want %q", job.Spec.Template.Spec.ServiceAccountName, sa.Name)
		}
		if argPresent(job.Spec.Template.Spec.Containers[0].Args, "--"+stagercontract.FlagCredsFile) {
			t.Fatalf("unexpected --creds-file in WI purge Job: %v", job.Spec.Template.Spec.Containers[0].Args)
		}
	})

	t.Run("HTTPBucketFlagOnAndOff", func(t *testing.T) {
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("http-s"), "s3://http-bucket", nil, nil)
		sb := store.DeepCopy()
		store.Spec.Endpoint = ptr.To("http://127.0.0.1:19000")
		if err := direct.Patch(t.Context(), store, ctrlclient.MergeFrom(sb)); err != nil {
			t.Fatal(err)
		}
		rAllow := newPurgeReconciler(credsNS, true)
		rDeny := newPurgeReconciler(credsNS, false)
		w := createTestWorker(t, direct, ns, "http-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		})
		_, w = reconcileDepWorker(t, rAllow, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, rAllow, w)
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
			t.Fatal(err)
		}
		markDepScaledToZero(t, dep)

		_, w = reconcileDepWorker(t, rDeny, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		_, w = reconcileDepWorker(t, rAllow, w)
		job := &batchv1.Job{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, job); err != nil {
			t.Fatal(err)
		}
		if !argEqual(job.Spec.Template.Spec.Containers[0].Args, "--"+stagercontract.FlagAllowHTTPBucket+"=true") {
			t.Fatalf("missing allow-http flag in %v", job.Spec.Template.Spec.Containers[0].Args)
		}
		// Uppercase HTTP:// scheme must also emit --allow-http-bucket-endpoints=true
		// (matching url.Parse lowercasing inside objstore.ParseEndpoint).
		upperStore := store.DeepCopy()
		upperStore.Spec.Endpoint = ptr.To("HTTP://127.0.0.1:19000")
		upperJob, err := controller.BuildPurgeJob(w, upperStore, *w.Status.BucketPrefix, controller.RuntimeOptions{
			StagerImage:              testRuntimeOptions.StagerImage,
			AllowHTTPBucketEndpoints: true,
		}, direct.Scheme())
		if err != nil {
			t.Fatal(err)
		}
		if !argEqual(upperJob.Spec.Template.Spec.Containers[0].Args, "--"+stagercontract.FlagAllowHTTPBucket+"=true") {
			t.Fatalf("missing allow-http flag for uppercase HTTP:// in %v", upperJob.Spec.Template.Spec.Containers[0].Args)
		}
	})
}

func TestPurgeFailedGuardsAndProjections(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	credsNS := newPurgeCredsNS(t)
	r := newPurgeReconciler(credsNS, false)

	t.Run("EmptyAndInvalidBucketPrefix", func(t *testing.T) {
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("pfx-s"), "s3://pfx-b", nil, nil)
		w := createTestWorker(t, direct, ns, "pfx-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		})
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		for _, pfx := range []string{"", "s3://pfx-b/other/pfx-w/"} {
			wb := w.DeepCopy()
			w.Status.BucketPrefix = ptr.To(pfx)
			if err := direct.Status().Patch(t.Context(), w, ctrlclient.MergeFrom(wb)); err != nil {
				t.Fatal(err)
			}
			_, w = reconcileDepWorker(t, r, w)
			expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		}
	})

	t.Run("EmptyStatusLingeringChildrenAndReleaseWhenClean", func(t *testing.T) {
		w := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "emp-w", Finalizers: []string{controller.PurgeFinalizer}},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Purge")},
			},
		}
		if err := direct.Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
			t.Fatal(err)
		}
		// Each lingering child kind (including stripped-label owned object and
		// store-creds Secret probed via PartialObjectMetadata) must hold PurgeFinalizer.
		children := []ctrlclient.Object{
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       ns,
					Name:            controller.SourceConfigMapName(w),
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
				},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       ns,
					Name:            controller.StoreCredsName(w),
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
				},
				Data: map[string][]byte{"credentials": []byte("DO_NOT_DECODE")},
			},
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       ns,
					Name:            controller.EnvOverlayConfigMapName(w),
					Labels:          map[string]string{controller.ManagedByLabel: controller.ManagedByValue, controller.NameLabel: w.Name, controller.ComponentLabel: controller.ComponentEnv},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
				},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       ns,
					Name:            controller.ClusterKeyName(w),
					Labels:          map[string]string{controller.ManagedByLabel: controller.ManagedByValue, controller.NameLabel: w.Name, controller.ComponentLabel: controller.ComponentClusterKey},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
				},
			},
			&batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       ns,
					Name:            controller.PurgeJobName(w),
					Labels:          map[string]string{controller.ManagedByLabel: controller.ManagedByValue, controller.NameLabel: w.Name, controller.ComponentLabel: controller.ComponentPurge},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
				},
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "p", Image: "pause"}}},
					},
				},
			},
		}
		for _, child := range children {
			if err := direct.Create(t.Context(), child); err != nil {
				t.Fatal(err)
			}
			_, w = reconcileDepWorker(t, r, w)
			expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
			if err := direct.Delete(t.Context(), child, ctrlclient.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
			t.Fatal(err)
		}
		got := &v1alpha1.Worker{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), got); !apierrors.IsNotFound(err) {
			t.Fatalf("clean empty-status Worker not released: err=%v finalizers=%v conds=%+v", err, got.Finalizers, got.Status.Conditions)
		}
	})

	t.Run("ForeignDeploymentAndForeignJobUntouched", func(t *testing.T) {
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("for-s"), "s3://for-b", nil, nil)
		w := createTestWorker(t, direct, ns, "for-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		})
		_, w = reconcileDepWorker(t, r, w)
		depKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}
		if err := direct.Delete(t.Context(), dep); err != nil {
			t.Fatal(err)
		}
		foreignDep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: w.Name},
			Spec: appsv1.DeploymentSpec{
				Replicas: ptr.To[int32](3),
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "foreign"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "foreign"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "a", Image: "pause"}}},
				},
			},
		}
		if err := direct.Create(t.Context(), foreignDep); err != nil {
			t.Fatal(err)
		}
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		if err := direct.Get(t.Context(), depKey, foreignDep); err != nil || *foreignDep.Spec.Replicas != 3 {
			t.Fatalf("foreign Deployment mutated: err=%v replicas=%v", err, foreignDep.Spec.Replicas)
		}
		_ = direct.Delete(t.Context(), foreignDep)

		foreignJob := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.PurgeJobName(w)},
			Spec: batchv1.JobSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "p", Image: "pause"}}},
				},
			},
		}
		if err := direct.Create(t.Context(), foreignJob); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
	})

	t.Run("MissingStoreBucketMismatchRefusedCredsForeignProjectionsAndBinaryDataHeal", func(t *testing.T) {
		credsRef, caRef := createS3CredsAndCA(t, credsNS)
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("st-s"), "s3://st-b", credsRef, caRef)
		w := createTestWorker(t, direct, ns, "st-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: "missing-pull"}}}
		})
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		// Ensure Deployment doesn't block Step E.
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err == nil {
			_ = direct.Delete(t.Context(), dep)
		}

		// 1. Missing imagePullSecrets Secret -> PurgeFailed (never leaks NotFound).
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)

		// Fix pull secret for remaining sub-checks.
		if err := direct.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "missing-pull"},
			Type:       corev1.SecretTypeDockerConfigJson,
			Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
		}); err != nil {
			t.Fatal(err)
		}

		// 2. storeRefusedCredentials -> PurgeFailed before any write.
		curStore := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: store.Name}, curStore); err != nil {
			t.Fatal(err)
		}
		if _, err := controller.WriteStatus(t.Context(), direct, curStore, true, func(s controller.StatusNext) {
			controller.SetCondition(s.Conditions, controller.NewCondition(controller.CondBucketReachable, controller.False, controller.ReasonCredentialsInvalid, "bad"), curStore.Generation, time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		setStoreReady(t, direct, curStore)

		// 3. Bucket mismatch on recreated ClusterStore (spec.bucket is immutable) -> PurgeFailed.
		replaceStoreBucket := func(bucket string) {
			s := &v1alpha1.ClusterStore{}
			if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: store.Name}, s); err != nil {
				t.Fatal(err)
			}
			sb := s.DeepCopy()
			s.Finalizers = nil
			if err := direct.Patch(t.Context(), s, ctrlclient.MergeFrom(sb)); err != nil {
				t.Fatal(err)
			}
			if err := direct.Delete(t.Context(), s); err != nil {
				t.Fatal(err)
			}
			next := &v1alpha1.ClusterStore{
				ObjectMeta: metav1.ObjectMeta{Name: store.Name},
				Spec: v1alpha1.ClusterStoreSpec{
					Bucket:               bucket,
					CredentialsSecretRef: credsRef,
					CABundleConfigMapRef: caRef,
				},
			}
			if err := direct.Create(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			setStoreReady(t, direct, next)
		}
		replaceStoreBucket("s3://other-b")
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		replaceStoreBucket("s3://st-b")
		// The store created again with the pinned bucket holds a new UID:
		// the purge fails closed on it (#15) until the operator re-pins
		// the verified UID.
		recreated := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: store.Name}, recreated); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		uidCond := expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		if !strings.Contains(uidCond.Message, "does not match pinned status.storeUID") {
			t.Fatalf("the purge of a recreated store failed with %q, want the UID mismatch", uidCond.Message)
		}
		wb := w.DeepCopy()
		w.Status.StoreUID = ptr.To(string(recreated.GetUID()))
		if err := direct.Status().Patch(t.Context(), w, ctrlclient.MergeFrom(wb)); err != nil {
			t.Fatal(err)
		}

		// 4. Foreign <name>-store-creds -> NOT force-taken.
		credsKey := apitypes.NamespacedName{Namespace: ns, Name: controller.StoreCredsName(w)}
		_ = direct.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: credsKey.Name}})
		foreignCreds := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: credsKey.Name},
			Data:       map[string][]byte{"keep": []byte("mine")},
		}
		if err := direct.Create(t.Context(), foreignCreds); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		if err := direct.Get(t.Context(), credsKey, foreignCreds); err != nil || string(foreignCreds.Data["keep"]) != "mine" {
			t.Fatalf("foreign store-creds overwritten: err=%v data=%v", err, foreignCreds.Data)
		}
		_ = direct.Delete(t.Context(), foreignCreds)

		// 5. Foreign <name>-store-ca -> NOT force-taken, AND <name>-store-creds is not
		// written prematurely while Step E validation fails.
		_ = direct.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: credsKey.Name}})
		caKey := apitypes.NamespacedName{Namespace: ns, Name: controller.StoreCAName(w)}
		_ = direct.Delete(t.Context(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: caKey.Name}})
		foreignCA := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: caKey.Name},
			Data:       map[string]string{"keep": "mine"},
		}
		if err := direct.Create(t.Context(), foreignCA); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
		if err := direct.Get(t.Context(), credsKey, &corev1.Secret{}); !apierrors.IsNotFound(err) {
			t.Fatalf("store-creds written prematurely while store-ca was foreign: %v", err)
		}
		if err := direct.Get(t.Context(), caKey, foreignCA); err != nil || foreignCA.Data["keep"] != "mine" {
			t.Fatalf("foreign store-ca overwritten: err=%v data=%v", err, foreignCA.Data)
		}
		_ = direct.Delete(t.Context(), foreignCA)

		// 6. Managed <name>-store-ca with colliding binaryData["ca.crt"] is healed on ErrConflict + next reconcile.
		if err := direct.Create(t.Context(), &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            caKey.Name,
				Labels:          map[string]string{controller.ManagedByLabel: controller.ManagedByValue, controller.NameLabel: w.Name, controller.ComponentLabel: controller.ComponentStoreCA},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
			},
			BinaryData: map[string][]byte{controller.CAKey: []byte("collide")},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
			t.Fatalf("expected nil (ErrConflict swallowed) when healing binaryData, got %v", err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
		healed := &corev1.ConfigMap{}
		if err := direct.Get(t.Context(), caKey, healed); err != nil || len(healed.BinaryData) != 0 || healed.Data[controller.CAKey] == "" {
			t.Fatalf("store-ca binaryData not healed: err=%v bin=%v data=%v", err, healed.BinaryData, healed.Data)
		}

		// 7. Missing ClusterStore -> PurgeFailed (tested on fresh Worker without Job).
		w2 := createTestWorker(t, direct, ns, "nostore-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		})
		_, w2 = reconcileDepWorker(t, r, w2)
		if err := direct.Delete(t.Context(), w2); err != nil {
			t.Fatal(err)
		}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w2), w2); err != nil {
			t.Fatal(err)
		}
		wb2 := w2.DeepCopy()
		w2.Status.StoreName = ptr.To("gone-store")
		if err := direct.Status().Patch(t.Context(), w2, ctrlclient.MergeFrom(wb2)); err != nil {
			t.Fatal(err)
		}
		_ = direct.Delete(t.Context(), &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: w2.Name}})
		_, w2 = reconcileDepWorker(t, r, w2)
		expectPurgeCond(t, w2, controller.False, controller.ReasonPurgeFailed)
	})

	t.Run("InvalidCredentialsSecretInStoreNS", func(t *testing.T) {
		store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("badc-s"), "s3://badc-b",
			&v1alpha1.CredentialsSecretRef{Namespace: credsNS, Name: "does-not-exist"}, nil)
		w := createTestWorker(t, direct, ns, "badc-w", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		})
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
	})
}

func TestPurgeAlreadyExistsAndTerminatingNSAndFail(t *testing.T) {
	scheme := direct.Scheme()
	now := metav1.Now()
	mkBase := func(name string) (*corev1.Namespace, *v1alpha1.ClusterStore, *v1alpha1.Worker) {
		nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tenants"}}
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: "prod", Generation: 1, UID: "uid-prod"},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://prod"},
		}
		w := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:         "tenants",
				Name:              name,
				UID:               apitypes.UID("uid-" + name),
				Generation:        1,
				Finalizers:        []string{controller.PurgeFinalizer},
				DeletionTimestamp: &now,
			},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To("prod"), DeletionPolicy: ptr.To("Purge")},
			},
			Status: v1alpha1.WorkerStatus{
				StoreName:    ptr.To("prod"),
				StoreUID:     ptr.To(string(store.GetUID())),
				BucketPrefix: ptr.To("s3://prod/tenants/" + name + "/"),
			},
		}
		return nsObj, store, w
	}

	t.Run("AlreadyExistsReevaluatesCompleteJob", func(t *testing.T) {
		nsObj, store, w := mkBase("ae-w")
		completedJob := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       "tenants",
				Name:            controller.PurgeJobName(w),
				UID:             "job-uid",
				Labels:          map[string]string{controller.ManagedByLabel: controller.ManagedByValue, controller.NameLabel: w.Name, controller.ComponentLabel: controller.ComponentPurge},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
			},
			Status: fullJobCompleteStatus(),
		}
		firstList := true
		fc := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(nsObj, store, w).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
					if _, ok := list.(*batchv1.JobList); ok && firstList {
						firstList = false
						return nil
					}
					return c.List(ctx, list, opts...)
				},
				Get: func(ctx context.Context, c ctrlclient.WithWatch, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
					if _, ok := obj.(*batchv1.Job); ok && firstList {
						return apierrors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, key.Name)
					}
					return c.Get(ctx, key, obj, opts...)
				},
				Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
					if _, ok := obj.(*batchv1.Job); ok {
						if err := c.Create(ctx, completedJob.DeepCopy()); err != nil {
							return err
						}
						return apierrors.NewAlreadyExists(schema.GroupResource{Group: "batch", Resource: "jobs"}, obj.GetName())
					}
					return c.Create(ctx, obj, opts...)
				},
			}).Build()
		r := controller.NewWorkerReconciler(fc, fc, nil, controller.ProjectionOptions{Interval: 5 * time.Second}, testRuntimeOptions)
		res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err != nil || res.RequeueAfter != 0 {
			t.Fatalf("AlreadyExists dedup = (%+v, %v), want (0, nil)", res, err)
		}
		if err := fc.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), &v1alpha1.Worker{}); !apierrors.IsNotFound(err) {
			t.Fatalf("Worker not released immediately on AlreadyExists complete Job: %v", err)
		}
	})

	t.Run("TerminatingNamespace403ReturnsPurgeFailed", func(t *testing.T) {
		nsObj, store, w := mkBase("term403-w")
		fc := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(nsObj, store, w).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
					if _, ok := obj.(*batchv1.Job); ok {
						return apierrors.NewForbidden(
							schema.GroupResource{Group: "batch", Resource: "jobs"},
							obj.GetName(),
							errors.New("unable to create new content in namespace tenants because it is being terminated"),
						)
					}
					return c.Create(ctx, obj, opts...)
				},
			}).Build()
		r := controller.NewWorkerReconciler(fc, fc, nil, controller.ProjectionOptions{Interval: 5 * time.Second}, testRuntimeOptions)
		res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err != nil || res.RequeueAfter <= 0 {
			t.Fatalf("terminating ns 403 = (%+v, %v), want (>0, nil)", res, err)
		}
		got := &v1alpha1.Worker{}
		if err := fc.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), got); err != nil {
			t.Fatal(err)
		}
		expectPurgeCond(t, got, controller.False, controller.ReasonPurgeFailed)
	})

	t.Run("TransientFailPreservesPhasePurging", func(t *testing.T) {
		nsObj, store, w := mkBase("fail-w")
		fc := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).
			WithObjects(nsObj, store, w).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
					if _, ok := list.(*corev1.PodList); ok {
						return errors.New("apiserver temporarily unavailable")
					}
					return c.List(ctx, list, opts...)
				},
			}).Build()
		r := controller.NewWorkerReconciler(fc, fc, nil, controller.ProjectionOptions{Interval: 5 * time.Second}, testRuntimeOptions)
		_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err == nil {
			t.Fatal("expected transient error")
		}
		got := &v1alpha1.Worker{}
		if err := fc.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Phase == nil || *got.Status.Phase != controller.PhasePurging {
			t.Fatalf("Phase = %v after r.fail(), want %s", got.Status.Phase, controller.PhasePurging)
		}
		ready := controller.FindCondition(got.Status.Conditions, controller.CondReady)
		if ready == nil || ready.Reason != controller.ReasonReconcileError {
			t.Fatalf("Ready = %+v, want ReconcileError", ready)
		}
	})
}

func TestPurgeS3AddressingStyleFlag(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	credsNS := newPurgeCredsNS(t)

	newStyleStore := func(t *testing.T, style *string) *v1alpha1.ClusterStore {
		t.Helper()
		name := envtest.UniqueName("purge-style-s")
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + name},
		}
		if style != nil {
			store.Spec.S3 = &v1alpha1.ClusterStoreS3Config{AddressingStyle: style}
		}
		if err := direct.Create(t.Context(), store); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			current := &v1alpha1.ClusterStore{}
			if err := direct.Get(context.Background(), apitypes.NamespacedName{Name: name}, current); err != nil {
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
		return store
	}

	runPurgeFlow := func(t *testing.T, store *v1alpha1.ClusterStore, workerName string) []string {
		t.Helper()
		r := newPurgeReconciler(credsNS, false)
		w := createTestWorker(t, direct, ns, workerName, store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		})
		_, w = reconcileDepWorker(t, r, w)
		if err := direct.Delete(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, w = reconcileDepWorker(t, r, w)
		dep := &appsv1.Deployment{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, dep); err != nil {
			t.Fatal(err)
		}
		markDepScaledToZero(t, dep)
		_, w = reconcileDepWorker(t, r, w)
		job := &batchv1.Job{}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, job); err != nil {
			t.Fatalf("purge Job not created: %v", err)
		}
		return job.Spec.Template.Spec.Containers[0].Args
	}

	t.Run("path store emits the flag end to end", func(t *testing.T) {
		args := runPurgeFlow(t, newStyleStore(t, ptr.To("Path")), "style-path-w")
		want := "--" + stagercontract.FlagS3AddressingStyle + "=" + stagercontract.S3AddressingPath
		if !argEqual(args, want) {
			t.Fatalf("missing %q in purge args %v", want, args)
		}
	})

	t.Run("virtual-hosted store emits the flag end to end", func(t *testing.T) {
		args := runPurgeFlow(t, newStyleStore(t, ptr.To("VirtualHosted")), "style-vh-w")
		want := "--" + stagercontract.FlagS3AddressingStyle + "=" + stagercontract.S3AddressingVirtualHosted
		if !argEqual(args, want) {
			t.Fatalf("missing %q in purge args %v", want, args)
		}
	})

	t.Run("auto store omits the flag for v0.2.0 parity", func(t *testing.T) {
		args := runPurgeFlow(t, newStyleStore(t, nil), "style-auto-w")
		prefix := "--" + stagercontract.FlagS3AddressingStyle
		if argPresent(args, prefix) {
			t.Fatalf("Auto store must omit --s3-addressing-style, got %v", args)
		}
	})
}
