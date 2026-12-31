package controller_test

import (
	"context"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// hookedClient is the uncached client of the binding tests, with two
// hooks that let a test run the store controller between the steps of
// a bind: one before a JSON patch of a ClusterStore (the claim), and
// one before a status patch (the pin). It counts the status patches
// that succeeded, by object.
type hookedClient struct {
	ctrlclient.Client
	mu               sync.Mutex
	beforeStorePatch func()
	beforeStatus     func(ctrlclient.Object)
	statusWrites     map[apitypes.NamespacedName]int
}

func (h *hookedClient) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
	if patch.Type() == apitypes.JSONPatchType {
		h.mu.Lock()
		hook := h.beforeStorePatch
		h.beforeStorePatch = nil
		h.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
	return h.Client.Patch(ctx, obj, patch, opts...)
}

func (h *hookedClient) Status() ctrlclient.SubResourceWriter {
	return &hookedStatus{SubResourceWriter: h.Client.Status(), parent: h}
}

type hookedStatus struct {
	ctrlclient.SubResourceWriter
	parent *hookedClient
}

func (s *hookedStatus) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
	s.parent.mu.Lock()
	hook := s.parent.beforeStatus
	s.parent.beforeStatus = nil
	s.parent.mu.Unlock()
	if hook != nil {
		hook(obj)
	}
	err := s.SubResourceWriter.Patch(ctx, obj, patch, opts...)
	if err == nil {
		s.parent.mu.Lock()
		if s.parent.statusWrites == nil {
			s.parent.statusWrites = map[apitypes.NamespacedName]int{}
		}
		s.parent.statusWrites[ctrlclient.ObjectKeyFromObject(obj)]++
		s.parent.mu.Unlock()
	}
	return err
}

func (h *hookedClient) writes(key apitypes.NamespacedName) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.statusWrites[key]
}

// binding drives the real reconcilers by hand on the Workers of one
// namespace, so that each step is observed before the next runs. The
// Worker reconciler reads and writes through the uncached client; the
// store reconciler counts through the cached client of the package's
// manager, because the indexes answer only through a cache, and
// decides through the uncached client. The test reconciler of the
// framework tests ignores these Workers: they carry no label of the
// framework.
type binding struct {
	t       *testing.T
	ns      string
	client  *hookedClient
	stores  *controller.ClusterStoreReconciler
	workers *controller.WorkerReconciler
}

var testRuntimeOptions = controller.RuntimeOptions{
	WorkerdImage: "docker.io/cloudflare/workerd@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	StagerImage:  "ghcr.io/av-elier/kworkerd-stager@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
}

func newBinding(t *testing.T) *binding {
	t.Helper()
	b := &binding{t: t, ns: harness.NewNamespace(t), client: &hookedClient{Client: direct}}
	b.workers = controller.NewWorkerReconciler(b.client, b.client, nil, controller.ProjectionOptions{}, testRuntimeOptions)
	b.stores = controller.NewClusterStoreReconciler(counted, direct, harness.Scheme, controller.StoreProbeOptions{})
	return b
}

func (b *binding) newWorker(name string, storeRef *string) *v1alpha1.Worker {
	b.t.Helper()
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: b.ns},
		Spec:       v1alpha1.WorkerSpec{Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}}},
	}
	if storeRef != nil {
		worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: storeRef}
	}
	if err := direct.Create(b.t.Context(), worker); err != nil {
		b.t.Fatal(err)
	}
	return worker
}

// newStore creates a ClusterStore with a unique name and removes it
// when the test ends: the Workers of the namespace go first, then the
// finalizers come off and the store is deleted, whatever the
// controllers did. A default store left behind would change every
// later case.
func (b *binding) newStore(mutate func(*v1alpha1.ClusterStore)) *v1alpha1.ClusterStore {
	b.t.Helper()
	name := envtest.UniqueName("store")
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + name + "/eu-1"},
	}
	if mutate != nil {
		mutate(store)
	}
	if err := direct.Create(b.t.Context(), store); err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { b.discardStore(name) })
	return store
}

// stripAndDeleteWorkers deletes all Workers in ns with Background propagation
// FIRST (stamping DeletionTimestamp so live controllers cannot re-add
// PurgeFinalizer), then strips finalizers from any remaining Terminating Workers.
func stripAndDeleteWorkers(c ctrlclient.Client, ns string) {
	ctx := context.Background()
	background := metav1.DeletePropagationBackground
	_ = c.DeleteAllOf(ctx, &v1alpha1.Worker{}, ctrlclient.InNamespace(ns), ctrlclient.PropagationPolicy(background))
	list := &v1alpha1.WorkerList{}
	if err := c.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return
	}
	for i := range list.Items {
		name := list.Items[i].Name
		_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cur := &v1alpha1.Worker{}
			if err := c.Get(ctx, apitypes.NamespacedName{Namespace: ns, Name: name}, cur); err != nil {
				return ctrlclient.IgnoreNotFound(err)
			}
			if len(cur.Finalizers) == 0 {
				return nil
			}
			cur.Finalizers = nil
			return ctrlclient.IgnoreNotFound(c.Update(ctx, cur))
		})
	}
}

// discardStore removes a store by force: its Workers, its finalizers,
// then the store.
func (b *binding) discardStore(name string) {
	stripAndDeleteWorkers(direct, b.ns)
	// The controller may write the store while the cleanup runs, so
	// the removal of the finalizers is retried on a conflict.
	_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &v1alpha1.ClusterStore{}
		if err := direct.Get(context.Background(), apitypes.NamespacedName{Name: name}, current); err != nil {
			return ctrlclient.IgnoreNotFound(err)
		}
		current.Finalizers = nil
		return ctrlclient.IgnoreNotFound(direct.Update(context.Background(), current))
	})
	_ = direct.Delete(context.Background(), &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: name}})
}

func (b *binding) workerKey(name string) apitypes.NamespacedName {
	return apitypes.NamespacedName{Namespace: b.ns, Name: name}
}

func (b *binding) reconcileWorker(name string) {
	b.t.Helper()
	if _, err := b.workers.Reconcile(b.t.Context(), reconcile.Request{NamespacedName: b.workerKey(name)}); err != nil {
		b.t.Fatalf("the reconcile of Worker %s returned %v", name, err)
	}
}

func (b *binding) reconcileStore(name string) error {
	_, err := b.stores.Reconcile(b.t.Context(), reconcile.Request{NamespacedName: apitypes.NamespacedName{Name: name}})
	return err
}

func (b *binding) readWorker(name string) *v1alpha1.Worker {
	b.t.Helper()
	worker := &v1alpha1.Worker{}
	if err := direct.Get(b.t.Context(), b.workerKey(name), worker); err != nil {
		b.t.Fatal(err)
	}
	return worker
}

func (b *binding) readStore(name string) *v1alpha1.ClusterStore {
	b.t.Helper()
	store := &v1alpha1.ClusterStore{}
	if err := direct.Get(b.t.Context(), apitypes.NamespacedName{Name: name}, store); err != nil {
		b.t.Fatal(err)
	}
	return store
}

func storeIsGone(name string) bool {
	return apierrors.IsNotFound(direct.Get(context.Background(), apitypes.NamespacedName{Name: name}, &v1alpha1.ClusterStore{}))
}

// expectWorker requires the phase, the pin, and StoreReady and Ready
// of a Worker: both conditions with the status, the reason, and the
// message, and the generation observed.
func (b *binding) expectWorker(name string, phase string, pinned bool, status, reason, message string) *v1alpha1.Worker {
	b.t.Helper()
	worker := b.readWorker(name)
	for _, conditionType := range []string{controller.CondStoreReady, controller.CondReady} {
		condition := conditionOf(worker.Status.Conditions, conditionType)
		if condition == nil || condition.Status != status || condition.Reason != reason || condition.Message != message {
			b.t.Fatalf("Worker %s: %s is %+v, want %s/%s %q", name, conditionType, condition, status, reason, message)
		}
	}
	if worker.Status.Phase == nil || *worker.Status.Phase != phase {
		b.t.Fatalf("Worker %s: phase %v, want %s", name, worker.Status.Phase, phase)
	}
	isPinned := worker.Status.StoreName != nil && *worker.Status.StoreName != ""
	if pinned != isPinned {
		b.t.Fatalf("Worker %s: status.storeName is %v, want pinned=%v", name, worker.Status.StoreName, pinned)
	}
	if worker.Status.ObservedGeneration == nil || *worker.Status.ObservedGeneration != worker.Generation {
		b.t.Fatalf("Worker %s: observedGeneration %v, want %d", name, worker.Status.ObservedGeneration, worker.Generation)
	}
	return worker
}

func conditionOf(conditions []v1alpha1.Condition, conditionType string) *v1alpha1.Condition {
	for i := range conditions {
		if conditions[i].Type == conditionType {
			return &conditions[i]
		}
	}
	return nil
}

func (b *binding) labelNamespace(labels map[string]string) {
	b.t.Helper()
	namespace := &corev1.Namespace{}
	if err := direct.Get(b.t.Context(), apitypes.NamespacedName{Name: b.ns}, namespace); err != nil {
		b.t.Fatal(err)
	}
	namespace.Labels = labels
	if err := direct.Update(b.t.Context(), namespace); err != nil {
		b.t.Fatal(err)
	}
}

// pollStore reconciles a store until want holds. The store controller
// reads through the cache, which may trail what the test wrote by the
// delay of a watch.
func (b *binding) pollStore(name string, want func(*v1alpha1.ClusterStore) bool) *v1alpha1.ClusterStore {
	b.t.Helper()
	for i := 0; i < 200; i++ {
		if err := b.reconcileStore(name); err != nil {
			b.t.Fatalf("the reconcile of ClusterStore %s returned %v", name, err)
		}
		store := b.readStore(name)
		if want(store) {
			return store
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.t.Fatalf("ClusterStore %s never reached the wanted state: %+v", name, b.readStore(name).Status)
	return nil
}

// awaitRelease reconciles a store under deletion until it is gone.
func (b *binding) awaitRelease(name string) {
	b.t.Helper()
	for i := 0; i < 200; i++ {
		if err := b.reconcileStore(name); err != nil {
			b.t.Fatalf("the reconcile of ClusterStore %s returned %v", name, err)
		}
		if storeIsGone(name) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	b.t.Fatalf("the store %s stayed after its last reference was deleted: %+v", name, b.readStore(name).Finalizers)
}

// countsWorkers wants a store that counts the given number of Workers.
func countsWorkers(count int32) func(*v1alpha1.ClusterStore) bool {
	return func(store *v1alpha1.ClusterStore) bool {
		return store.Status.WorkerCount != nil && *store.Status.WorkerCount == count
	}
}

func TestBindingBindsByStoreRef(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	b.newWorker("bound", &store.Name)

	b.reconcileWorker("bound")
	if claimed := b.readStore(store.Name); !controller.HasFinalizer(claimed, controller.InUseFinalizer) {
		t.Fatalf("the store holds %v after the bind, want %s", claimed.Finalizers, controller.InUseFinalizer)
	}
	pending := "ClusterStore " + store.Name + " is not evaluated yet"
	worker := b.expectWorker("bound", controller.PhasePending, true, controller.Unknown, controller.ReasonReconciling, pending)
	if prefix := worker.Status.BucketPrefix; prefix == nil || *prefix != "s3://"+store.Name+"/eu-1/"+b.ns+"/bound/" {
		t.Fatalf("status.bucketPrefix is %v", prefix)
	}
	if got := b.client.writes(b.workerKey("bound")); got != 1 {
		t.Fatalf("the bind wrote the status %d times, want 1", got)
	}

	// A repeated reconcile before the store is evaluated writes nothing.
	// After the store is evaluated the Worker is written once more, since
	// its store is ready now: two writes in total.
	b.reconcileWorker("bound")
	if got := b.client.writes(b.workerKey("bound")); got != 1 {
		b.t.Fatalf("a repeated reconcile wrote the status %d times, want 1", got)
	}
	b.pollStore(store.Name, countsWorkers(1))
	b.reconcileWorker("bound")
	evaluated := b.readWorker("bound")
	for conditionType, want := range map[string]v1alpha1.Condition{
		controller.CondStoreReady: {Status: controller.True, Reason: "", Message: "ClusterStore " + store.Name + " is ready"},
		controller.CondReady:      {Status: controller.Unknown, Reason: controller.ReasonReconciling, Message: "Deployment " + b.ns + "/bound rollout in progress (0/2 ready, 0/2 updated)"},
	} {
		if got := conditionOf(evaluated.Status.Conditions, conditionType); got == nil || got.Status != want.Status || got.Reason != want.Reason || got.Message != want.Message {
			b.t.Fatalf("Worker bound: %s is %+v, want %s/%s %q", conditionType, got, want.Status, want.Reason, want.Message)
		}
	}
	if got := b.client.writes(b.workerKey("bound")); got != 2 {
		b.t.Fatalf("the status was written %d times in total, want 2", got)
	}
	if got := conditionOf(b.readStore(store.Name).Status.Conditions, controller.CondBucketReachable); got == nil || got.Status != controller.Unknown || got.Reason != controller.ReasonProbedByWorkloadPods {
		b.t.Fatalf("the store reports BucketReachable %+v, want Unknown/ProbedByWorkloadPods", got)
	}
}

func TestBindingBindsByDefault(t *testing.T) {
	b := newBinding(t)
	b.newWorker("by-default", nil)

	b.reconcileWorker("by-default")
	b.expectWorker("by-default", controller.PhaseDegraded, false, controller.False, controller.ReasonNoDefaultStore,
		"no ClusterStore is the default and spec.storage.storeRef is not set")

	// A default appears: the next reconcile binds.
	first := b.newStore(func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) })
	b.reconcileWorker("by-default")
	worker := b.expectWorker("by-default", controller.PhasePending, true, controller.Unknown, controller.ReasonReconciling,
		"ClusterStore "+first.Name+" is not evaluated yet")
	if *worker.Status.StoreName != first.Name {
		t.Fatalf("the Worker is pinned to %s, want the default %s", *worker.Status.StoreName, first.Name)
	}

	// A second default: a Worker that is not pinned yet binds to neither.
	b.newStore(func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) })
	b.newWorker("ambiguous", nil)
	b.reconcileWorker("ambiguous")
	b.expectWorker("ambiguous", controller.PhaseDegraded, false, controller.False, controller.ReasonAmbiguousDefault,
		"more than one ClusterStore is the default and spec.storage.storeRef is not set")
	// A Worker that is pinned stays where it is.
	b.reconcileWorker("by-default")
	if got := *b.readWorker("by-default").Status.StoreName; got != first.Name {
		t.Fatalf("a pinned Worker moved to %s", got)
	}
}

func TestBindingMissingStore(t *testing.T) {
	b := newBinding(t)
	b.newWorker("waiting", ptr.To("no-such-store"))
	b.reconcileWorker("waiting")
	b.expectWorker("waiting", controller.PhaseDegraded, false, controller.False, controller.ReasonStoreNotFound,
		"ClusterStore no-such-store does not exist")
	// A storeRef that cannot be the name of a ClusterStore is not found
	// either.
	b.newWorker("dotted", ptr.To("prod.r2"))
	b.reconcileWorker("dotted")
	b.expectWorker("dotted", controller.PhaseDegraded, false, controller.False, controller.ReasonStoreNotFound,
		"ClusterStore prod.r2 does not exist")
}

func TestBindingMismatch(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	b.newWorker("mismatch", &store.Name)

	// A status written by hand that pins another store.
	worker := b.readWorker("mismatch")
	worker.Status.StoreName = ptr.To("other-store")
	if err := direct.Status().Update(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	b.reconcileWorker("mismatch")
	b.expectWorker("mismatch", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreMismatch,
		"spec.storage.storeRef names ClusterStore "+store.Name+", but the Worker is pinned to ClusterStore other-store")
	if controller.HasFinalizer(b.readStore(store.Name), controller.InUseFinalizer) {
		t.Fatalf("a store that the Worker is not pinned to was claimed")
	}
}

// TestBindingStoreCreatedAgain pins what happens to a Worker whose
// store went away and was created again: another bucket is a mismatch
// that is never re-pinned, and the same bucket under a new UID is a
// mismatch too: a recreated store is a different store, and the Worker
// fails closed instead of silently rebinding to its bucket (#15).
func TestBindingStoreCreatedAgain(t *testing.T) {
	b := newBinding(t)
	name := envtest.UniqueName("store")
	t.Cleanup(func() { b.discardStore(name) })
	create := func(bucket string) {
		t.Helper()
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: bucket},
		}
		if err := direct.Create(t.Context(), store); err != nil {
			t.Fatal(err)
		}
	}
	// remove takes the finalizer off and deletes the store: the escape
	// hatch of an operator, which leaves the pin without its store.
	remove := func() {
		t.Helper()
		current := b.readStore(name)
		current.Finalizers = nil
		if err := direct.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		if err := direct.Delete(t.Context(), current); err != nil {
			t.Fatal(err)
		}
	}
	pending := "ClusterStore " + name + " is not evaluated yet"

	create("s3://binding-again/eu-1")
	b.newWorker("again", &name)
	b.reconcileWorker("again")
	b.expectWorker("again", controller.PhasePending, true, controller.Unknown, controller.ReasonReconciling, pending)
	// The first bind pins the UID of the store it claimed (#15).
	pinnedWorker := b.readWorker("again")
	if pinnedWorker.Status.StoreUID == nil || *pinnedWorker.Status.StoreUID == "" {
		t.Fatalf("the first bind pinned no status.storeUID: %+v", pinnedWorker.Status)
	}
	pinnedUID := *pinnedWorker.Status.StoreUID
	remove()
	b.reconcileWorker("again")
	b.expectWorker("again", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreNotFound,
		"ClusterStore "+name+" does not exist")

	// Created again with another bucket: a mismatch, never a re-pin,
	// and no claim.
	create("s3://binding-again/us-1")
	b.reconcileWorker("again")
	b.expectWorker("again", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreMismatch,
		"ClusterStore "+name+" has the bucket s3://binding-again/us-1, which does not give the pinned prefix s3://binding-again/eu-1/"+b.ns+"/again/")
	if controller.HasFinalizer(b.readStore(name), controller.InUseFinalizer) {
		t.Fatalf("a store that gives another prefix was claimed")
	}
	remove()

	// Created again with the bucket that was pinned: the recreated store
	// holds a new UID, so the Worker fails closed with StoreMismatch
	// instead of silently rebinding, and the recreated store is never
	// claimed.
	create("s3://binding-again/eu-1")
	b.reconcileWorker("again")
	recreated := b.readStore(name)
	b.expectWorker("again", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreMismatch,
		"ClusterStore "+name+" has the UID "+string(recreated.GetUID())+", which does not match the pinned status.storeUID "+pinnedUID+"; restore the original store")
	if controller.HasFinalizer(recreated, controller.InUseFinalizer) {
		t.Fatalf("a store created again under the same name was claimed: %v", recreated.Finalizers)
	}
	if got := *b.readWorker("again").Status.StoreUID; got != pinnedUID {
		t.Fatalf("the failed rebind moved status.storeUID from %s to %s", pinnedUID, got)
	}
}

func TestBindingAdmission(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(func(store *v1alpha1.ClusterStore) {
		store.Spec.AllowedNamespaces = &v1alpha1.AllowedNamespaces{
			From:     ptr.To("Selector"),
			Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"kworkerd.io/enabled": "true"}},
		}
	})
	b.newWorker("tenant", &store.Name)
	refused := "the namespace " + b.ns + " is not admitted by ClusterStore " + store.Name

	b.reconcileWorker("tenant")
	b.expectWorker("tenant", controller.PhaseDegraded, false, controller.False, controller.ReasonNamespaceNotAllowed, refused)
	if controller.HasFinalizer(b.readStore(store.Name), controller.InUseFinalizer) {
		t.Fatalf("a store that refuses the namespace was claimed")
	}

	// The namespace is admitted: the Worker binds.
	b.labelNamespace(map[string]string{"kworkerd.io/enabled": "true"})
	b.reconcileWorker("tenant")
	b.expectWorker("tenant", controller.PhasePending, true, controller.Unknown, controller.ReasonReconciling,
		"ClusterStore "+store.Name+" is not evaluated yet")

	// The revocation: the label goes, the Worker degrades, and neither
	// its spec nor its pin changes.
	before := b.readWorker("tenant").Spec
	b.labelNamespace(map[string]string{})
	b.reconcileWorker("tenant")
	worker := b.expectWorker("tenant", controller.PhaseDegraded, true, controller.False, controller.ReasonNamespaceNotAllowed, refused)
	if !apiequality.Semantic.DeepEqual(before, worker.Spec) {
		t.Fatalf("the revocation changed the spec of the Worker")
	}
}

func TestBindingDeleteProtection(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(nil)
	b.newWorker("bound", &store.Name)
	b.reconcileWorker("bound")
	b.pollStore(store.Name, countsWorkers(1))

	if err := direct.Delete(t.Context(), b.readStore(store.Name)); err != nil {
		t.Fatal(err)
	}
	if held := b.readStore(store.Name); held.DeletionTimestamp == nil {
		t.Fatalf("the store went away although a Worker is pinned to it")
	}
	b.pollStore(store.Name, func(store *v1alpha1.ClusterStore) bool {
		ready := conditionOf(store.Status.Conditions, controller.CondReady)
		return ready != nil && ready.Status == controller.False && ready.Reason == controller.ReasonStoreTerminating &&
			store.Status.WorkerCount != nil && *store.Status.WorkerCount == 1
	})
	b.reconcileWorker("bound")
	b.expectWorker("bound", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreTerminating,
		"ClusterStore "+store.Name+" is being deleted")
	// The held store stays while the Worker exists.
	if err := b.reconcileStore(store.Name); err != nil {
		t.Fatal(err)
	}
	if storeIsGone(store.Name) {
		t.Fatalf("the store went away while its Worker exists")
	}

	// The last Worker goes: reconcile its deletion to drop PurgeFinalizer, then the store goes.
	if err := direct.Delete(t.Context(), b.readWorker("bound")); err != nil {
		t.Fatal(err)
	}
	b.reconcileWorker("bound")
	b.awaitRelease(store.Name)
}

// TestBindingStoreUnderDeletionIsNeverBound is the race of roadmap
// 3.4: a Worker created while its store is held by the finalizer is
// never bound, by storeRef or by default.
func TestBindingStoreUnderDeletionIsNeverBound(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) })
	b.newWorker("holder", &store.Name)
	b.reconcileWorker("holder")
	b.pollStore(store.Name, countsWorkers(1))
	if err := direct.Delete(t.Context(), b.readStore(store.Name)); err != nil {
		t.Fatal(err)
	}
	terminating := "ClusterStore " + store.Name + " is being deleted"

	b.newWorker("late-ref", &store.Name)
	b.reconcileWorker("late-ref")
	b.expectWorker("late-ref", controller.PhaseDegraded, false, controller.False, controller.ReasonStoreTerminating, terminating)
	b.newWorker("late-default", nil)
	b.reconcileWorker("late-default")
	b.expectWorker("late-default", controller.PhaseDegraded, false, controller.False, controller.ReasonStoreTerminating, terminating)

	// The holder is deleted: the store stays, because late-ref names it.
	if err := direct.Delete(t.Context(), b.readWorker("holder")); err != nil {
		t.Fatal(err)
	}
	b.reconcileWorker("holder")
	b.pollStore(store.Name, countsWorkers(1))
	// The last reference goes: the store goes, and the Worker that
	// resolved the default, never pinned, finds no default any more.
	if err := direct.Delete(t.Context(), b.readWorker("late-ref")); err != nil {
		t.Fatal(err)
	}
	b.reconcileWorker("late-ref")
	b.awaitRelease(store.Name)
	b.reconcileWorker("late-default")
	b.expectWorker("late-default", controller.PhaseDegraded, false, controller.False, controller.ReasonNoDefaultStore,
		"no ClusterStore is the default and spec.storage.storeRef is not set")
}

// TestBindingClaimInterleavings runs the store controller between the
// steps of a bind. When the deletion of the store begins between the
// read of the store and the claim, the Worker is left unbound. When
// the store goes between the claim and the pin, the Worker is pinned
// to a store that is gone: the interleaving the record states as open.
func TestBindingClaimInterleavings(t *testing.T) {
	t.Run("deletion begins before the claim", func(t *testing.T) {
		b := newBinding(t)
		store := b.newStore(nil)
		b.newWorker("holder", &store.Name)
		b.reconcileWorker("holder")
		b.newWorker("late", &store.Name)
		b.client.mu.Lock()
		b.client.beforeStorePatch = func() {
			// The store is held by the pin of the holder.
			if err := direct.Delete(t.Context(), b.readStore(store.Name)); err != nil {
				t.Error(err)
			}
		}
		b.client.mu.Unlock()
		b.reconcileWorker("late")
		b.expectWorker("late", controller.PhaseDegraded, false, controller.False, controller.ReasonStoreTerminating,
			"ClusterStore "+store.Name+" is being deleted")
	})

	t.Run("the store goes between the claim and the pin", func(t *testing.T) {
		b := newBinding(t)
		store := b.newStore(func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) })
		b.newWorker("racing", nil)
		b.client.mu.Lock()
		b.client.beforeStatus = func(ctrlclient.Object) {
			// The store is held by the finalizer the claim added. The
			// store controller lists the Workers: none is pinned yet,
			// and the Worker has no storeRef, so the store is released.
			if err := direct.Delete(t.Context(), b.readStore(store.Name)); err != nil {
				t.Error(err)
			}
			for i := 0; i < 200 && !storeIsGone(store.Name); i++ {
				if err := b.reconcileStore(store.Name); err != nil {
					t.Error(err)
				}
				time.Sleep(25 * time.Millisecond)
			}
			if !storeIsGone(store.Name) {
				t.Errorf("the store controller did not release the claimed store: %v", b.readStore(store.Name).Finalizers)
			}
		}
		b.client.mu.Unlock()
		b.reconcileWorker("racing")
		worker := b.expectWorker("racing", controller.PhasePending, true, controller.Unknown, controller.ReasonReconciling,
			"ClusterStore "+store.Name+" is not evaluated yet")
		if *worker.Status.StoreName != store.Name {
			t.Fatalf("the Worker is pinned to %s", *worker.Status.StoreName)
		}
		// The next reconcile reports what happened.
		b.reconcileWorker("racing")
		b.expectWorker("racing", controller.PhaseDegraded, true, controller.False, controller.ReasonStoreNotFound,
			"ClusterStore "+store.Name+" does not exist")
	})

	t.Run("the store changes between the read and the claim", func(t *testing.T) {
		b := newBinding(t)
		store := b.newStore(nil)
		b.newWorker("racing", &store.Name)
		b.client.mu.Lock()
		b.client.beforeStorePatch = func() {
			// The store stops admitting the namespace after the Worker
			// read it. The claim tests the version that was read.
			current := b.readStore(store.Name)
			current.Spec.AllowedNamespaces = &v1alpha1.AllowedNamespaces{
				From:     ptr.To("Selector"),
				Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"kworkerd.io/enabled": "true"}},
			}
			if err := direct.Update(t.Context(), current); err != nil {
				t.Error(err)
			}
		}
		b.client.mu.Unlock()
		b.reconcileWorker("racing")
		if controller.HasFinalizer(b.readStore(store.Name), controller.InUseFinalizer) {
			t.Fatalf("a store that changed since it was read was claimed")
		}
		if pinned := b.readWorker("racing").Status.StoreName; pinned != nil {
			t.Fatalf("the Worker was pinned to %s", *pinned)
		}
		// The next reconcile decides on the store as the API server
		// holds it now.
		b.reconcileWorker("racing")
		b.expectWorker("racing", controller.PhaseDegraded, false, controller.False, controller.ReasonNamespaceNotAllowed,
			"the namespace "+b.ns+" is not admitted by ClusterStore "+store.Name)
	})
}

// TestBindingStoreOfUnboundWorkersIsDeleted deletes a store that is
// named only by Workers that never bound to it: the namespace is not
// admitted, so the store was never claimed, and it carries no
// finalizer. The store goes, and the Workers then report it as gone.
func TestBindingStoreOfUnboundWorkersIsDeleted(t *testing.T) {
	b := newBinding(t)
	store := b.newStore(func(store *v1alpha1.ClusterStore) {
		store.Spec.AllowedNamespaces = &v1alpha1.AllowedNamespaces{
			From:     ptr.To("Selector"),
			Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"kworkerd.io/enabled": "true"}},
		}
	})
	refused := "the namespace " + b.ns + " is not admitted by ClusterStore " + store.Name
	b.newWorker("by-ref", &store.Name)
	b.newWorker("by-default", nil)
	asDefault := b.readStore(store.Name)
	asDefault.Spec.IsDefault = ptr.To(true)
	if err := direct.Update(t.Context(), asDefault); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"by-ref", "by-default"} {
		b.reconcileWorker(name)
		b.expectWorker(name, controller.PhaseDegraded, false, controller.False, controller.ReasonNamespaceNotAllowed, refused)
	}
	if controller.HasFinalizer(b.readStore(store.Name), controller.InUseFinalizer) {
		t.Fatalf("a store that no Worker bound was claimed")
	}

	// The store is deleted although two Workers resolve it.
	if err := direct.Delete(t.Context(), b.readStore(store.Name)); err != nil {
		t.Fatal(err)
	}
	b.awaitRelease(store.Name)
	b.reconcileWorker("by-ref")
	b.expectWorker("by-ref", controller.PhaseDegraded, false, controller.False, controller.ReasonStoreNotFound,
		"ClusterStore "+store.Name+" does not exist")
	b.reconcileWorker("by-default")
	b.expectWorker("by-default", controller.PhaseDegraded, false, controller.False, controller.ReasonNoDefaultStore,
		"no ClusterStore is the default and spec.storage.storeRef is not set")
}
