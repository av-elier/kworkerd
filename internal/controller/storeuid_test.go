package controller_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// recordedEvent is one Event a fakeRecorder captured.
type recordedEvent struct {
	eventtype string
	reason    string
	note      string
}

// fakeRecorder implements the events.EventRecorder of the controller and
// captures every Event instead of sending it.
type fakeRecorder struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (f *fakeRecorder) Eventf(regarding runtime.Object, related runtime.Object, eventtype, reason, action, note string, args ...interface{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, recordedEvent{eventtype: eventtype, reason: reason, note: fmt.Sprintf(note, args...)})
}

func (f *fakeRecorder) count(reason string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.events {
		if e.reason == reason {
			n++
		}
	}
	return n
}

// TestStoreUIDFirstBindPersistsAtomically pins that the first bind writes
// status.storeName, status.storeUID, and status.bucketPrefix in one status
// write (#15): the UID of the store that was claimed is pinned with the name
// and the prefix, never after them.
func TestStoreUIDFirstBindPersistsAtomically(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	b.newWorker("atomic", &store.Name)

	b.reconcileWorker("atomic")
	worker := b.expectWorker("atomic", controller.PhasePending, true, controller.Unknown, controller.ReasonReconciling,
		"ClusterStore "+store.Name+" is not evaluated yet")
	if worker.Status.StoreUID == nil || *worker.Status.StoreUID != string(b.readStore(store.Name).GetUID()) {
		t.Fatalf("status.storeUID is %v, want the UID of ClusterStore %s", worker.Status.StoreUID, store.Name)
	}
	if prefix := worker.Status.BucketPrefix; prefix == nil || *prefix != controller.BucketPrefix(store.Spec.Bucket, b.ns, "atomic") {
		t.Fatalf("status.bucketPrefix is %v", prefix)
	}
	if got := b.client.writes(b.workerKey("atomic")); got != 1 {
		t.Fatalf("the first bind wrote the status %d times, want 1 atomic write", got)
	}
	// A repeated reconcile writes nothing and moves no pin.
	b.reconcileWorker("atomic")
	if got := b.client.writes(b.workerKey("atomic")); got != 1 {
		t.Fatalf("a repeated reconcile wrote the status %d times, want 1", got)
	}
}

// storeSwapClient re-creates a ClusterStore under the same name (same
// bucket, new UID) at a chosen moment: armed by the first status write that
// pins a Worker to the store, it swaps the store on the next read of it.
// It models the race of #15: the store is deleted and created again between
// the claim and the pin.
type storeSwapClient struct {
	ctrlclient.Client
	t         *testing.T
	storeName string
	bucket    string
	mu        sync.Mutex
	armed     bool
	swapped   bool
}

func (c *storeSwapClient) Status() ctrlclient.SubResourceWriter {
	return &swapStatusWriter{SubResourceWriter: c.Client.Status(), parent: c}
}

type swapStatusWriter struct {
	ctrlclient.SubResourceWriter
	parent *storeSwapClient
}

func (s *swapStatusWriter) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
	err := s.SubResourceWriter.Patch(ctx, obj, patch, opts...)
	if err == nil {
		if w, ok := obj.(*v1alpha1.Worker); ok && w.Status.StoreName != nil && *w.Status.StoreName == s.parent.storeName {
			s.parent.mu.Lock()
			s.parent.armed = true
			s.parent.mu.Unlock()
		}
	}
	return err
}

func (c *storeSwapClient) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	c.mu.Lock()
	armed := c.armed && !c.swapped
	c.mu.Unlock()
	if armed && key.Name == c.storeName {
		if _, ok := obj.(*v1alpha1.ClusterStore); ok {
			c.mu.Lock()
			c.swapped = true
			c.mu.Unlock()
			c.recreate(ctx)
		}
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// recreate deletes the store and creates it again under the same name with
// the same bucket: a different store with a new UID.
func (c *storeSwapClient) recreate(ctx context.Context) {
	current := &v1alpha1.ClusterStore{}
	if err := c.Client.Get(ctx, apitypes.NamespacedName{Name: c.storeName}, current); err != nil {
		c.t.Errorf("reading the store to recreate it: %v", err)
		return
	}
	current.Finalizers = nil
	if err := c.Update(ctx, current); err != nil {
		c.t.Errorf("stripping the finalizers of the store: %v", err)
		return
	}
	if err := c.Delete(ctx, current); err != nil {
		c.t.Errorf("deleting the store: %v", err)
		return
	}
	for i := 0; i < 50; i++ {
		next := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: c.storeName},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: c.bucket},
		}
		err := c.Create(ctx, next)
		if err == nil {
			return
		}
		if !apierrors.IsAlreadyExists(err) {
			c.t.Errorf("creating the store again: %v", err)
			return
		}
	}
	c.t.Errorf("the store %s did not disappear for its re-creation", c.storeName)
}

// TestStoreUIDPostPinRaceFailsClosed pins the race of #15: the store is
// deleted and created again under the same name between the claim and the
// post-pin re-read. The Worker fails closed with StoreMismatch on the
// recreated store instead of pinning the UID of a store that no longer
// exists, and the recreated store is never claimed.
func TestStoreUIDPostPinRaceFailsClosed(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("uid-race-s"), "s3://uid-race-b", nil, nil)
	w := createTestWorker(t, direct, ns, "uid-race-w", store.Name, nil)
	swap := &storeSwapClient{Client: direct, t: t, storeName: store.Name, bucket: store.Spec.Bucket}
	r := controller.NewWorkerReconciler(swap, swap, nil, controller.ProjectionOptions{}, testRuntimeOptions)

	claimed := &v1alpha1.ClusterStore{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: store.Name}, claimed); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
		t.Fatalf("the reconcile returned %v", err)
	}
	if !swap.swapped {
		t.Fatal("the store was never recreated: the race did not run")
	}
	out := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), out); err != nil {
		t.Fatal(err)
	}
	recreated := &v1alpha1.ClusterStore{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: store.Name}, recreated); err != nil {
		t.Fatal(err)
	}
	if string(recreated.GetUID()) == string(claimed.GetUID()) {
		t.Fatal("the recreated store holds the same UID: the race did not run")
	}
	want := "ClusterStore " + store.Name + " has the UID " + string(recreated.GetUID()) +
		", which does not match the pinned status.storeUID " + string(claimed.GetUID()) + "; restore the original store"
	for _, conditionType := range []string{controller.CondStoreReady, controller.CondReady} {
		condition := controller.FindCondition(out.Status.Conditions, conditionType)
		if condition == nil || condition.Status != controller.False || condition.Reason != controller.ReasonStoreMismatch || condition.Message != want {
			t.Errorf("%s is %+v, want False/%s %q", conditionType, condition, controller.ReasonStoreMismatch, want)
		}
	}
	if out.Status.StoreName == nil || *out.Status.StoreName != store.Name {
		t.Errorf("status.storeName is %v, want the pin to stay", out.Status.StoreName)
	}
	if out.Status.StoreUID == nil || *out.Status.StoreUID != string(claimed.GetUID()) {
		t.Errorf("status.storeUID is %v, want the UID of the claimed store", out.Status.StoreUID)
	}
	if controller.HasFinalizer(recreated, controller.InUseFinalizer) {
		t.Errorf("the recreated store was claimed: %v", recreated.Finalizers)
	}
}

// TestClaimInUseUIDPreconditionFailsOnRecreatedStore pins the UID
// precondition of the claim against a real API server (#15): a store read,
// then deleted and created again under the same name, is refused by the
// /metadata/uid test of the claim patch, and ClaimInUse maps the refusal to
// a wait that names the UID change.
func TestClaimInUseUIDPreconditionFailsOnRecreatedStore(t *testing.T) {
	name := envtest.UniqueName("uid-claim-s")
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + name},
	}
	if err := direct.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := direct.Get(context.Background(), apitypes.NamespacedName{Name: name}, current); err != nil {
			return
		}
		current.Finalizers = nil
		_ = direct.Update(context.Background(), current)
		_ = direct.Delete(context.Background(), current)
	})
	read := &v1alpha1.ClusterStore{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: name}, read); err != nil {
		t.Fatal(err)
	}
	// The store is deleted and created again under the same name.
	if err := direct.Delete(t.Context(), read); err != nil {
		t.Fatal(err)
	}
	recreated := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + name},
	}
	if err := direct.Create(t.Context(), recreated); err != nil {
		t.Fatal(err)
	}
	if string(recreated.GetUID()) == string(read.GetUID()) {
		t.Fatal("the recreated store holds the same UID: the race did not run")
	}
	claimed, reason, err := controller.ClaimInUse(t.Context(), direct, read)
	if claimed != nil || reason != "" {
		t.Fatalf("the claim of a recreated store returned %+v, %q, want nil, \"\"", claimed, reason)
	}
	if !errors.Is(err, controller.ErrConflict) {
		t.Fatalf("the claim of a recreated store returned %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "UID changed") {
		t.Errorf("the error %q does not name the UID change", err.Error())
	}
	if controller.HasFinalizer(recreated, controller.InUseFinalizer) {
		t.Errorf("the recreated store was claimed: %v", recreated.Finalizers)
	}
}

// removeStore deletes a store whatever finalizers it holds, leaving the
// Workers that reference it behind: the escape hatch of an operator.
func removeStore(t *testing.T, name string) {
	t.Helper()
	current := &v1alpha1.ClusterStore{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: name}, current); err != nil {
		t.Fatal(err)
	}
	current.Finalizers = nil
	if err := direct.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	if err := direct.Delete(t.Context(), current); err != nil {
		t.Fatal(err)
	}
}

// TestStoreUIDBindMismatchFailsClosed pins case A of #15: a Worker whose
// status.storeUID no longer matches the live UID of its pinned store fails
// closed with StoreMismatch, is never re-pinned, and never claims the
// recreated store.
func TestStoreUIDBindMismatchFailsClosed(t *testing.T) {
	b := newBinding(t)
	name := envtest.UniqueName("uid-mis-s")
	t.Cleanup(func() { b.discardStore(name) })
	create := func() {
		t.Helper()
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://uid-mis-b"},
		}
		if err := direct.Create(t.Context(), store); err != nil {
			t.Fatal(err)
		}
	}
	create()
	b.newWorker("uid-mis", &name)
	b.reconcileWorker("uid-mis")
	bound := b.readWorker("uid-mis")
	if bound.Status.StoreUID == nil || *bound.Status.StoreUID == "" {
		t.Fatalf("the bind pinned no status.storeUID: %+v", bound.Status)
	}
	pinnedUID := *bound.Status.StoreUID

	// The store is deleted and created again with the same bucket: a new
	// UID, the same prefix.
	removeStore(t, name)
	create()
	b.reconcileWorker("uid-mis")
	recreated := b.readStore(name)
	want := "ClusterStore " + name + " has the UID " + string(recreated.GetUID()) +
		", which does not match the pinned status.storeUID " + pinnedUID + "; restore the original store"
	worker := b.expectWorker("uid-mis", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreMismatch, want)
	if *worker.Status.StoreUID != pinnedUID {
		t.Errorf("the mismatch moved status.storeUID from %s to %s", pinnedUID, *worker.Status.StoreUID)
	}
	if controller.HasFinalizer(recreated, controller.InUseFinalizer) {
		t.Errorf("the recreated store was claimed: %v", recreated.Finalizers)
	}
}

// legacyWorker creates a Worker that looks like one bound by v0.3.0: pinned
// by name and prefix in its status, but holding no status.storeUID.
func legacyWorker(t *testing.T, b *binding, name string, store *v1alpha1.ClusterStore, mutate func(*v1alpha1.Worker)) *v1alpha1.Worker {
	t.Helper()
	worker := b.newWorker(name, &store.Name)
	if mutate != nil {
		mutate(worker)
		if err := direct.Update(t.Context(), worker); err != nil {
			t.Fatal(err)
		}
	}
	fresh := b.readWorker(name)
	fresh.Status.StoreName = ptr.To(store.Name)
	fresh.Status.BucketPrefix = ptr.To(controller.BucketPrefix(store.Spec.Bucket, b.ns, name))
	if err := direct.Status().Update(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	return fresh
}

// TestStoreUIDLegacyBindUnpinned pins case B of #15 without the annotation:
// a legacy Worker is never backfilled, never claims its store, keeps serving
// on the pin it holds, and emits Warning/StoreUIDUnpinned once per
// generation.
func TestStoreUIDLegacyBindUnpinned(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	recorder := &fakeRecorder{}
	b.workers.SetRecorder(recorder)
	legacyWorker(t, b, "legacy", store, nil)

	b.reconcileWorker("legacy")
	worker := b.readWorker("legacy")
	if worker.Status.StoreUID != nil && *worker.Status.StoreUID != "" {
		t.Fatalf("a legacy Worker was backfilled with status.storeUID %q", *worker.Status.StoreUID)
	}
	if controller.HasFinalizer(b.readStore(store.Name), controller.InUseFinalizer) {
		t.Fatalf("a legacy Worker without a verified UID claimed its store: %v", b.readStore(store.Name).Finalizers)
	}
	if got := recorder.count(controller.EventReasonStoreUIDUnpinned); got != 1 {
		t.Fatalf("StoreUIDUnpinned was emitted %d times, want 1", got)
	}
	// The Worker keeps serving on its pin: the conditions of the store are
	// projected as usual.
	pending := "ClusterStore " + store.Name + " is not evaluated yet"
	b.expectWorker("legacy", controller.PhasePending, true, controller.Unknown, controller.ReasonReconciling, pending)

	// A repeated reconcile of the same generation emits nothing.
	b.reconcileWorker("legacy")
	if got := recorder.count(controller.EventReasonStoreUIDUnpinned); got != 1 {
		t.Fatalf("StoreUIDUnpinned was emitted %d times after a repeated reconcile, want 1", got)
	}
	// A new generation emits once more.
	changed := b.readWorker("legacy")
	changed.Spec.Source.Inline.Code = "export default { fetch() { return new Response('changed') } }"
	if err := direct.Update(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	b.reconcileWorker("legacy")
	if got := recorder.count(controller.EventReasonStoreUIDUnpinned); got != 2 {
		t.Fatalf("StoreUIDUnpinned was emitted %d times after a new generation, want 2", got)
	}
	if worker := b.readWorker("legacy"); worker.Status.StoreUID != nil && *worker.Status.StoreUID != "" {
		t.Fatalf("a legacy Worker was backfilled with status.storeUID %q", *worker.Status.StoreUID)
	}
}

// TestStoreUIDLegacyPinAnnotationMatch pins case B of #15 with the
// verified annotation: a legacy Worker whose kworkerd.io/pin-store-uid names
// the live UID exactly is pinned to it and proceeds normally, the claim
// included.
func TestStoreUIDLegacyPinAnnotationMatch(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	recorder := &fakeRecorder{}
	b.workers.SetRecorder(recorder)
	legacyWorker(t, b, "legacy-pin", store, func(w *v1alpha1.Worker) {
		w.Annotations = map[string]string{controller.PinStoreUIDAnnotation: string(store.GetUID())}
	})

	b.reconcileWorker("legacy-pin")
	worker := b.readWorker("legacy-pin")
	if worker.Status.StoreUID == nil || *worker.Status.StoreUID != string(store.GetUID()) {
		t.Fatalf("status.storeUID is %v, want the verified annotation %s", worker.Status.StoreUID, store.GetUID())
	}
	if !controller.HasFinalizer(b.readStore(store.Name), controller.InUseFinalizer) {
		t.Fatalf("a legacy Worker with a verified pin did not claim its store: %v", b.readStore(store.Name).Finalizers)
	}
	if got := recorder.count(controller.EventReasonStoreUIDUnpinned); got != 0 {
		t.Fatalf("StoreUIDUnpinned was emitted %d times for a verified pin, want 0", got)
	}
}

// TestStoreUIDLegacyPinAnnotationMismatch pins case B of #15 with a wrong
// annotation: the Worker fails closed with StoreMismatch naming the
// annotation and the live UID, and never claims the store.
func TestStoreUIDLegacyPinAnnotationMismatch(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	legacyWorker(t, b, "legacy-bad", store, func(w *v1alpha1.Worker) {
		w.Annotations = map[string]string{controller.PinStoreUIDAnnotation: "uid-not-the-store"}
	})

	b.reconcileWorker("legacy-bad")
	want := "ClusterStore " + store.Name + " has the UID " + string(store.GetUID()) +
		", which does not match the " + controller.PinStoreUIDAnnotation + " annotation uid-not-the-store; verify the UID or remove the annotation"
	worker := b.expectWorker("legacy-bad", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreMismatch, want)
	if worker.Status.StoreUID != nil && *worker.Status.StoreUID != "" {
		t.Errorf("a mismatched annotation was persisted as status.storeUID %q", *worker.Status.StoreUID)
	}
	if controller.HasFinalizer(b.readStore(store.Name), controller.InUseFinalizer) {
		t.Errorf("a legacy Worker with a mismatched annotation claimed its store: %v", b.readStore(store.Name).Finalizers)
	}
}

// purgingLegacyWorker creates a deleting Worker that looks like one bound
// by v0.3.0 with deletionPolicy Purge: pinned by name and prefix, holding
// the purge finalizer, and no status.storeUID.
func purgingLegacyWorker(t *testing.T, ns, name string, store *v1alpha1.ClusterStore, annotations map[string]string) *v1alpha1.Worker {
	t.Helper()
	w := createTestWorker(t, direct, ns, name, store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
		w.Finalizers = []string{controller.PurgeFinalizer}
		w.Annotations = annotations
	})
	fresh := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), fresh); err != nil {
		t.Fatal(err)
	}
	base := fresh.DeepCopy()
	fresh.Status.StoreName = ptr.To(store.Name)
	fresh.Status.BucketPrefix = ptr.To(controller.BucketPrefix(store.Spec.Bucket, ns, name))
	if err := direct.Status().Patch(t.Context(), fresh, ctrlclient.MergeFrom(base)); err != nil {
		t.Fatal(err)
	}
	if err := direct.Delete(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	return fresh
}

// TestStoreUIDPurgeMismatchFailsClosed pins #15 on the purge path: a Worker
// whose pinned status.storeUID no longer matches the live UID of its store
// is never purged; the purge fails closed with PurgeFailed.
func TestStoreUIDPurgeMismatchFailsClosed(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	w := b.newWorker("uid-purge", &store.Name)
	w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	if err := direct.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	b.reconcileWorker("uid-purge")
	bound := b.readWorker("uid-purge")
	if bound.Status.StoreUID == nil || *bound.Status.StoreUID != string(b.readStore(store.Name).GetUID()) {
		t.Fatalf("the bind pinned status.storeUID %v, want the store UID", bound.Status.StoreUID)
	}
	pinnedUID := *bound.Status.StoreUID

	// The store is deleted and created again with the same bucket.
	removeStore(t, store.Name)
	recreated := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: store.Name},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: store.Spec.Bucket},
	}
	if err := direct.Create(t.Context(), recreated); err != nil {
		t.Fatal(err)
	}

	if err := direct.Delete(t.Context(), b.readWorker("uid-purge")); err != nil {
		t.Fatal(err)
	}
	b.reconcileWorker("uid-purge")
	worker := b.readWorker("uid-purge")
	condition := controller.FindCondition(worker.Status.Conditions, controller.CondReady)
	if condition == nil || condition.Status != controller.False || condition.Reason != controller.ReasonPurgeFailed {
		t.Fatalf("Ready is %+v, want False/%s", condition, controller.ReasonPurgeFailed)
	}
	want := "ClusterStore " + store.Name + " UID " + string(recreated.GetUID()) +
		" does not match pinned status.storeUID " + pinnedUID + "; restore original store or set kworkerd.io/skip-purge-on-delete=true"
	if condition.Message != want {
		t.Errorf("the purge failed with %q, want %q", condition.Message, want)
	}
	job := &batchv1.Job{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: b.ns, Name: controller.PurgeJobName(worker)}, job); !apierrors.IsNotFound(err) {
		t.Errorf("a purge Job was created for a store with another UID: %v", err)
	}
}

// TestStoreUIDPurgeLegacyFailClosed pins #15 on the purge path for a legacy
// Worker: with no status.storeUID and no annotation, the purge fails closed
// until the operator verifies the UID.
func TestStoreUIDPurgeLegacyFailClosed(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("uid-legacy-s"), "s3://uid-legacy-b", nil, nil)
	r := newPurgeReconciler(newPurgeCredsNS(t), false)
	w := purgingLegacyWorker(t, ns, "uid-legacy-w", store, nil)

	_, w = reconcileDepWorker(t, r, w)
	condition := expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
	want := "Worker status.storeUID is unset (legacy pre-v0.4.0 bind); verify ClusterStore " + store.Name +
		" UID and set " + controller.PinStoreUIDAnnotation + "=<uid> or set kworkerd.io/skip-purge-on-delete=true"
	if condition.Message != want {
		t.Errorf("the purge failed with %q, want %q", condition.Message, want)
	}
}

// TestStoreUIDPurgeLegacyPinAnnotationAllowed pins #15 on the purge path
// for a legacy Worker with the verified annotation: the purge proceeds.
func TestStoreUIDPurgeLegacyPinAnnotationAllowed(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("uid-allow-s"), "s3://uid-allow-b", nil, nil)
	r := newPurgeReconciler(newPurgeCredsNS(t), false)
	w := purgingLegacyWorker(t, ns, "uid-allow-w", store, map[string]string{
		controller.PinStoreUIDAnnotation: string(store.GetUID()),
	})

	_, w = reconcileDepWorker(t, r, w)
	condition := expectPurgeCond(t, w, controller.Unknown, controller.ReasonReconciling)
	if condition.Message != "purge Job is running" {
		t.Errorf("the purge waits with %q, want the purge Job", condition.Message)
	}
	job := &batchv1.Job{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}, job); err != nil {
		t.Errorf("no purge Job was created for a verified legacy pin: %v", err)
	}
}

// TestStoreUIDPurgeLegacyPinAnnotationMismatch pins #15 on the purge path
// for a legacy Worker with a wrong annotation: the purge fails closed naming
// the annotation and the live UID.
func TestStoreUIDPurgeLegacyPinAnnotationMismatch(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("uid-badpurge-s"), "s3://uid-badpurge-b", nil, nil)
	r := newPurgeReconciler(newPurgeCredsNS(t), false)
	w := purgingLegacyWorker(t, ns, "uid-badpurge-w", store, map[string]string{
		controller.PinStoreUIDAnnotation: "uid-not-the-store",
	})

	_, w = reconcileDepWorker(t, r, w)
	condition := expectPurgeCond(t, w, controller.False, controller.ReasonPurgeFailed)
	want := "ClusterStore " + store.Name + " UID " + string(store.GetUID()) + " does not match the " +
		controller.PinStoreUIDAnnotation + " annotation uid-not-the-store; verify the UID or set kworkerd.io/skip-purge-on-delete=true"
	if condition.Message != want {
		t.Errorf("the purge failed with %q, want %q", condition.Message, want)
	}
}

// TestStoreUIDPurgeLegacySkipEscapeHatch pins that the skip-purge-on-delete
// escape hatch releases a legacy Worker without any UID verification.
func TestStoreUIDPurgeLegacySkipEscapeHatch(t *testing.T) {
	ns := newPurgeWorkerNS(t)
	store := newStaticStoreForDeployment(t, direct, envtest.UniqueName("uid-skip-s"), "s3://uid-skip-b", nil, nil)
	r := newPurgeReconciler(newPurgeCredsNS(t), false)
	w := purgingLegacyWorker(t, ns, "uid-skip-w", store, map[string]string{
		controller.SkipPurgeAnnotation: "true",
	})

	// The skip annotation releases the purge finalizer without a purge, so
	// the Worker is gone after the reconcile: no status read follows.
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
		t.Fatalf("the reconcile returned %v", err)
	}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), &v1alpha1.Worker{}); !apierrors.IsNotFound(err) {
		t.Errorf("the legacy Worker was not released by the skip annotation: %v", err)
	}
}

// TestStoreUIDWriteStatusWriteBack pins that WriteStatus writes a stored
// status.storeUID back into the object it was called with, so the reconciler
// stays aligned with what it wrote (#15).
func TestStoreUIDWriteStatusWriteBack(t *testing.T) {
	scheme := schemeOf(t)
	stored := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "wb"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Worker{}).WithObjects(stored).Build()
	worker := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(stored), worker); err != nil {
		t.Fatal(err)
	}
	written, err := controller.WriteStatus(t.Context(), c, worker, true, func(status controller.StatusNext) {
		bound := status.Object.(*v1alpha1.Worker)
		bound.Status.StoreName = ptr.To("prod")
		bound.Status.StoreUID = ptr.To("uid-prod")
		bound.Status.BucketPrefix = ptr.To("s3://prod/tenants/wb/")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Fatal("the status write was skipped, want a write")
	}
	if worker.Status.StoreUID == nil || *worker.Status.StoreUID != "uid-prod" {
		t.Errorf("the object holds status.storeUID %v after the write, want the written UID", worker.Status.StoreUID)
	}
	after := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(stored), after); err != nil {
		t.Fatal(err)
	}
	if after.Status.StoreUID == nil || *after.Status.StoreUID != "uid-prod" {
		t.Errorf("the stored object holds status.storeUID %v, want uid-prod", after.Status.StoreUID)
	}
}
