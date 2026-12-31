package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
)

func expiredMetricValue(t *testing.T) float64 {
	t.Helper()
	mfs, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "kworkerd_worker_expired_total" && len(mf.GetMetric()) > 0 {
			return mf.GetMetric()[0].GetCounter().GetValue()
		}
	}
	return 0
}

func TestLifecycleExpiryAndUnsetParity(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "lc-store"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://lc-store"},
	}
	if err := direct.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s := &v1alpha1.ClusterStore{}
		if err := direct.Get(context.Background(), ctrlclient.ObjectKeyFromObject(store), s); err == nil {
			s.Finalizers = nil
			_ = direct.Update(context.Background(), s)
			_ = direct.Delete(context.Background(), s)
		}
	})

	rec := &fakeRecorder{}
	r := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: "kworkerd-system",
		Interval:             60 * time.Second,
	}, controller.RuntimeOptions{
		WorkerdImage:    "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("a", 64),
		StagerImage:     "ghcr.io/av-elier/kworkerd-stager@sha256:" + strings.Repeat("b", 64),
		SystemNamespace: "kworkerd-controller",
	})
	r.SetRecorder(rec)
	now := time.Now().UTC()
	r.SetClock(func() time.Time { return now })

	// 1. Unset spec.lifecycle preserves RequeueAfter == 0.
	plain := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "lc-plain"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
		},
	}
	if err := direct.Create(t.Context(), plain); err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(plain)})
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("unset lifecycle Reconcile = (%+v, %v), want RequeueAfter=0", res, err)
	}
	_ = direct.Delete(t.Context(), plain)

	// 2. Invalid ttlAfterCreated ("30s" < 1m) fails closed with InputsReady=False/InvalidResources
	// and clears any previous status.expiresAt without writing child objects.
	invalid := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "lc-invalid"},
		Spec: v1alpha1.WorkerSpec{
			Source:    v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage:   &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Lifecycle: &v1alpha1.WorkerLifecycle{TTLAfterCreated: ptr.To("30s")},
		},
	}
	if err := direct.Create(t.Context(), invalid); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(invalid)}); err != nil {
		t.Fatalf("invalid lifecycle err: %v", err)
	}
	gotInv := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(invalid), gotInv); err != nil {
		t.Fatal(err)
	}
	if ic := controller.FindCondition(gotInv.Status.Conditions, controller.CondInputsReady); ic == nil || ic.Status != controller.False || ic.Reason != controller.ReasonInvalidResources {
		t.Fatalf("invalid lifecycle InputsReady = %+v", ic)
	}
	if gotInv.Status.ExpiresAt != nil {
		t.Fatalf("invalid lifecycle left status.expiresAt = %v", *gotInv.Status.ExpiresAt)
	}
	_ = direct.Delete(t.Context(), invalid)

	// 3. Early exit (missing StoreRef -> unbound) still stamps status.expiresAt
	// and schedules lifecycleRequeue, and expires on clock advance.
	beforeExpired := expiredMetricValue(t)
	ephemeral := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "lc-unbound"},
		Spec: v1alpha1.WorkerSpec{
			Source:    v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage:   &v1alpha1.WorkerStorage{StoreRef: ptr.To("does-not-exist")},
			Lifecycle: &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To(now.Add(10 * time.Minute).Format(time.RFC3339))},
		},
	}
	if err := direct.Create(t.Context(), ephemeral); err != nil {
		t.Fatal(err)
	}
	res, err = r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(ephemeral)})
	if err != nil {
		t.Fatalf("unbound lifecycle err: %v", err)
	}
	if res.RequeueAfter <= 0 || res.RequeueAfter > 10*time.Minute {
		t.Fatalf("unbound lifecycle RequeueAfter = %s, want (0, 10m]", res.RequeueAfter)
	}
	gotEph := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(ephemeral), gotEph); err != nil {
		t.Fatal(err)
	}
	if gotEph.Status.ExpiresAt == nil {
		t.Fatal("unbound lifecycle did not stamp status.expiresAt")
	}
	// Removing spec.lifecycle clears status.expiresAt and returns RequeueAfter == 0.
	patch := ctrlclient.MergeFrom(gotEph.DeepCopy())
	gotEph.Spec.Lifecycle = nil
	if err := direct.Patch(t.Context(), gotEph, patch); err != nil {
		t.Fatal(err)
	}
	res, err = r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(ephemeral)})
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("removed lifecycle = (%+v, %v), want RequeueAfter=0", res, err)
	}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(ephemeral), gotEph); err != nil {
		t.Fatal(err)
	}
	if gotEph.Status.ExpiresAt != nil {
		t.Fatalf("removed lifecycle left status.expiresAt = %v", *gotEph.Status.ExpiresAt)
	}

	// Re-add expiresAt with offset (+05:00), verify UTC normalization, then expire.
	target := now.Add(2 * time.Minute).Truncate(time.Second)
	loc := time.FixedZone("UTC+5", 5*3600)
	patch = ctrlclient.MergeFrom(gotEph.DeepCopy())
	gotEph.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To(target.In(loc).Format(time.RFC3339))}
	if err := direct.Patch(t.Context(), gotEph, patch); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(ephemeral)}); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(ephemeral), gotEph); err != nil {
		t.Fatal(err)
	}
	if gotEph.Status.ExpiresAt == nil || *gotEph.Status.ExpiresAt != target.Format(time.RFC3339) {
		t.Fatalf("offset expiresAt not normalized to UTC: got %v, want %s", gotEph.Status.ExpiresAt, target.Format(time.RFC3339))
	}

	// Advance clock past expiry -> background delete removes Worker and increments counter.
	now = target.Add(time.Second)
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(ephemeral)}); err != nil {
		t.Fatal(err)
	}
	gotDel := &v1alpha1.Worker{}
	err = direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(ephemeral), gotDel)
	if err == nil && gotDel.GetDeletionTimestamp() == nil {
		t.Fatal("expired Worker was neither deleted nor marked terminating")
	}
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("reading expired Worker: %v", err)
	}
	if rec.count(controller.EventReasonWorkerExpired) == 0 {
		t.Fatal("expected WorkerExpired Event")
	}
	if got := expiredMetricValue(t); got <= beforeExpired {
		t.Fatalf("kworkerd_worker_expired_total did not increment (%v -> %v)", beforeExpired, got)
	}
	// Clean finalizer so envtest deletes it cleanly.
	if err == nil {
		gotDel.Finalizers = nil
		_ = direct.Update(t.Context(), gotDel)
	}
}

// rvBumpOnDeleteClient simulates a concurrent spec.lifecycle.expiresAt bump
// right before expireWorker executes Delete, proving UID/RV preconditions turn
// it into ErrConflict without deleting the extended Worker.
type rvBumpOnDeleteClient struct {
	ctrlclient.Client
	t       *testing.T
	bumped  bool
	newTime string
}

func (c *rvBumpOnDeleteClient) Delete(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.DeleteOption) error {
	if w, ok := obj.(*v1alpha1.Worker); ok && !c.bumped {
		c.bumped = true
		fresh := &v1alpha1.Worker{}
		if err := c.Client.Get(ctx, apitypes.NamespacedName{Namespace: w.Namespace, Name: w.Name}, fresh); err != nil {
			c.t.Fatal(err)
		}
		patch := ctrlclient.MergeFrom(fresh.DeepCopy())
		fresh.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To(c.newTime)}
		if err := c.Client.Patch(ctx, fresh, patch); err != nil {
			c.t.Fatal(err)
		}
	}
	return c.Client.Delete(ctx, obj, opts...)
}

func TestLifecycleDeletePreconditionRace(t *testing.T) {
	ns := harness.NewNamespace(t)
	now := time.Now().UTC().Truncate(time.Second)
	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "lc-race"},
		Spec: v1alpha1.WorkerSpec{
			Source:    v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Lifecycle: &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To(now.Add(-time.Minute).Format(time.RFC3339))},
		},
	}
	if err := direct.Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = direct.Delete(context.Background(), w) })

	extended := now.Add(time.Hour).Format(time.RFC3339)
	wrapped := &rvBumpOnDeleteClient{Client: direct, t: t, newTime: extended}
	r := controller.NewWorkerReconciler(direct, wrapped, nil, controller.ProjectionOptions{Interval: time.Minute}, controller.RuntimeOptions{})
	r.SetClock(func() time.Time { return now })

	res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil {
		t.Fatalf("unexpected error on precondition race: %v", err)
	}
	if res.RequeueAfter <= 0 {
		t.Fatalf("expected conflict requeue after RV bump, got %+v", res)
	}
	after := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), after); err != nil {
		t.Fatalf("extended Worker was deleted despite UID/RV precondition: %v", err)
	}
	if after.GetDeletionTimestamp() != nil {
		t.Fatal("extended Worker is terminating despite UID/RV precondition")
	}
}
