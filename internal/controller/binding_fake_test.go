package controller

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// indexedBuilder returns a builder of a fake client that answers the
// field selectors of the controllers and keeps the status apart.
func indexedBuilder(t *testing.T, objects ...ctrlclient.Object) *fake.ClientBuilder {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects...).
		WithStatusSubresource(&v1alpha1.Worker{}, &v1alpha1.ClusterStore{}).
		WithIndex(&v1alpha1.Worker{}, StoreIndex, func(obj ctrlclient.Object) []string {
			if name := pinned(obj.(*v1alpha1.Worker)); name != "" {
				return []string{name}
			}
			return nil
		}).
		WithIndex(&v1alpha1.Worker{}, StoreRefIndex, func(obj ctrlclient.Object) []string {
			if name := storeRef(obj.(*v1alpha1.Worker)); name != "" {
				return []string{name}
			}
			return nil
		}).
		WithIndex(&v1alpha1.Worker{}, SecretRefIndex, SecretRefIndexKeys).
		WithIndex(&v1alpha1.Worker{}, ConfigMapRefIndex, ConfigMapRefIndexKeys)
}

func namedStore(name string, mutate func(*v1alpha1.ClusterStore)) *v1alpha1.ClusterStore {
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + name + "/eu-1"},
	}
	if mutate != nil {
		mutate(store)
	}
	return store
}

func unboundWorker(namespace, name string) *v1alpha1.Worker {
	return &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID("uid-" + name)},
	}
}

func namespaceWithLabels(name string, labels map[string]string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

// TestWorkerDeletedMidReconcileIsDone pins that a Worker deleted while
// it was reconciled ends the reconcile without an error: there is
// nothing left to report to.
func TestWorkerDeletedMidReconcileIsDone(t *testing.T) {
	worker := unboundWorker("tenants", "gone")
	gone := apierrors.NewNotFound(schema.GroupResource{Group: "kworkerd.io", Resource: "workers"}, "gone")
	c := indexedBuilder(t, worker).WithInterceptorFuncs(interceptor.Funcs{
		SubResourcePatch: func(context.Context, ctrlclient.Client, string, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.SubResourcePatchOption) error {
			return gone
		},
	}).Build()
	r := NewWorkerReconciler(c, c, nil, ProjectionOptions{}, testRuntime)
	result, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(worker)})
	if err != nil {
		t.Fatalf("the reconcile of a deleted Worker returned %v, want no error", err)
	}
	if result != (reconcile.Result{}) {
		t.Fatalf("the reconcile of a deleted Worker returned %+v, want an empty result", result)
	}
}

// TestNamespaceEventsReachWorkers pins which events on a Namespace
// bring its Workers back: a change of labels and the beginning of its
// deletion, and nothing else.
func TestNamespaceEventsReachWorkers(t *testing.T) {
	predicate := namespaceReachesWorkers()
	live := namespaceWithLabels("tenants", map[string]string{"kworkerd.io/enabled": "true"})
	update := func(old, new *corev1.Namespace) bool {
		return predicate.UpdateFunc(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: old, ObjectNew: new})
	}
	if !update(live, namespaceWithLabels("tenants", map[string]string{"kworkerd.io/enabled": "false"})) {
		t.Error("a change of labels reaches no Worker")
	}
	deleting := live.DeepCopy()
	deleting.DeletionTimestamp = ptr.To(metav1.Now())
	if !update(live, deleting) {
		t.Error("the beginning of the deletion of the namespace reaches no Worker")
	}
	annotated := live.DeepCopy()
	annotated.Annotations = map[string]string{"changed": "yes"}
	if update(live, annotated) {
		t.Error("a change of annotations reaches the Workers")
	}
	if update(live, live.DeepCopy()) {
		t.Error("an update that changes nothing reaches the Workers")
	}
}

// TestStoreEventsReachWorkers pins which events on a ClusterStore
// bring its Workers back, and which must not: every pin moves
// workerCount, and without the filter each bind would reconcile every
// Worker of the store.
func TestStoreEventsReachWorkers(t *testing.T) {
	predicate := storeReachesWorkers()
	ready := func(status, reason, message string) []v1alpha1.Condition {
		return []v1alpha1.Condition{NewCondition(CondReady, status, reason, message)}
	}
	store := func(mutate func(*v1alpha1.ClusterStore)) *v1alpha1.ClusterStore {
		return namedStore("prod", func(store *v1alpha1.ClusterStore) {
			store.Finalizers = []string{InUseFinalizer}
			store.Status.Conditions = ready(Unknown, ReasonReconciling, "pending")
			if mutate != nil {
				mutate(store)
			}
		})
	}
	update := func(old, new *v1alpha1.ClusterStore) bool {
		return predicate.UpdateFunc(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: old, ObjectNew: new})
	}
	base := store(nil)
	passed := []struct {
		name string
		new  *v1alpha1.ClusterStore
	}{
		{"the spec changes", store(func(s *v1alpha1.ClusterStore) { s.Generation = 2 })},
		{"the deletion begins", store(func(s *v1alpha1.ClusterStore) { s.DeletionTimestamp = ptr.To(metav1.Now()) })},
		{"the finalizer is removed by hand", store(func(s *v1alpha1.ClusterStore) { s.Finalizers = nil })},
		{"Ready changes status", store(func(s *v1alpha1.ClusterStore) { s.Status.Conditions = ready(True, "", "") })},
		{"Ready changes reason", store(func(s *v1alpha1.ClusterStore) { s.Status.Conditions = ready(Unknown, ReasonReconcileError, "pending") })},
		{"Ready changes message", store(func(s *v1alpha1.ClusterStore) { s.Status.Conditions = ready(Unknown, ReasonReconciling, "probing") })},
		{"Ready is removed", store(func(s *v1alpha1.ClusterStore) { s.Status.Conditions = nil })},
		{"BucketReachable changes while Ready stays", store(func(s *v1alpha1.ClusterStore) {
			s.Status.Conditions = append(ready(False, ReasonAmbiguousDefault, "more than one ClusterStore is the default"),
				NewCondition(CondBucketReachable, False, ReasonBucketUnreachable, "down"))
		})},
		{"BucketReachable appears", store(func(s *v1alpha1.ClusterStore) {
			s.Status.Conditions = append(s.Status.Conditions, NewCondition(CondBucketReachable, True, "", "up"))
		})},
	}
	for _, tc := range passed {
		if !update(base, tc.new) {
			t.Errorf("%s: the event reaches no Worker", tc.name)
		}
	}
	refused := []struct {
		name string
		new  *v1alpha1.ClusterStore
	}{
		{"workerCount moves", store(func(s *v1alpha1.ClusterStore) { s.Status.WorkerCount = ptr.To(int32(3)) })},
		{"the generation is observed", store(func(s *v1alpha1.ClusterStore) { s.Status.ObservedGeneration = ptr.To(int64(1)) })},
		{"nothing changes", store(nil)},
	}
	for _, tc := range refused {
		if update(base, tc.new) {
			t.Errorf("%s: the event reaches every Worker of the store", tc.name)
		}
	}
	// A store that reports BucketReachable: the count alone moves.
	withBucket := store(func(s *v1alpha1.ClusterStore) {
		s.Status.Conditions = append(s.Status.Conditions, NewCondition(CondBucketReachable, True, "", "up"))
	})
	moved := withBucket.DeepCopy()
	moved.Status.WorkerCount = ptr.To(int32(3))
	if update(withBucket, moved) {
		t.Errorf("a change of workerCount next to an unchanged BucketReachable reaches every Worker of the store")
	}
}

// TestBindDecidesOnWhatTheAPIServerHolds pins that the two decisions a
// Worker makes for good, its default store and the admission of its
// namespace the first time, are taken on what the API server holds and
// not on what the cache holds: a Worker is never pinned, and a store
// never claimed, on a stale cache.
func TestBindDecidesOnWhatTheAPIServerHolds(t *testing.T) {
	selector := &v1alpha1.AllowedNamespaces{
		From:     ptr.To("Selector"),
		Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"kworkerd.io/enabled": "true"}},
	}
	for _, tc := range []struct {
		name         string
		cached, live []ctrlclient.Object
		wantReason   string
	}{
		{
			name:       "the cache still shows a default store",
			cached:     []ctrlclient.Object{namedStore("prod", func(s *v1alpha1.ClusterStore) { s.Spec.IsDefault = ptr.To(true) })},
			live:       []ctrlclient.Object{namedStore("prod", nil)},
			wantReason: ReasonNoDefaultStore,
		},
		{
			name: "the cache does not show the second default store",
			cached: []ctrlclient.Object{
				namedStore("prod", func(s *v1alpha1.ClusterStore) { s.Spec.IsDefault = ptr.To(true) }),
			},
			live: []ctrlclient.Object{
				namedStore("prod", func(s *v1alpha1.ClusterStore) { s.Spec.IsDefault = ptr.To(true) }),
				namedStore("other", func(s *v1alpha1.ClusterStore) { s.Spec.IsDefault = ptr.To(true) }),
			},
			wantReason: ReasonAmbiguousDefault,
		},
		{
			name: "the cache still shows the label that admitted the namespace",
			cached: []ctrlclient.Object{
				namedStore("prod", func(s *v1alpha1.ClusterStore) { s.Spec.IsDefault = ptr.To(true); s.Spec.AllowedNamespaces = selector }),
				namespaceWithLabels("tenants", map[string]string{"kworkerd.io/enabled": "true"}),
			},
			live: []ctrlclient.Object{
				namedStore("prod", func(s *v1alpha1.ClusterStore) { s.Spec.IsDefault = ptr.To(true); s.Spec.AllowedNamespaces = selector }),
				namespaceWithLabels("tenants", nil),
			},
			wantReason: ReasonNamespaceNotAllowed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := unboundWorker("tenants", "tenant")
			direct := indexedBuilder(t, append(slices.Clone(tc.live), worker.DeepCopy())...).Build()
			// Route status patches from cached to direct so this split-client
			// fake models mgr.GetClient() (reads from cache, writes to API server)
			// after authoritative r.direct.Get and PatchFinalizers advance RV.
			cached := indexedBuilder(t, append(slices.Clone(tc.cached), worker)...).
				WithInterceptorFuncs(interceptor.Funcs{
					SubResourcePatch: func(ctx context.Context, client ctrlclient.Client, subResourceName string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
						return direct.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
					},
				}).Build()
			r := NewWorkerReconciler(cached, direct, nil, ProjectionOptions{}, testRuntime)
			key := ctrlclient.ObjectKeyFromObject(worker)
			if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: key}); err != nil {
				t.Fatalf("the reconcile returned %v", err)
			}
			if err := direct.Get(t.Context(), key, worker); err != nil {
				t.Fatal(err)
			}
			if !HasFinalizer(worker, PurgeFinalizer) {
				t.Fatalf("Worker %s is missing PurgeFinalizer", key)
			}
			if worker.Status.StoreName != nil {
				t.Fatalf("the Worker was pinned to %s", *worker.Status.StoreName)
			}
			condition := FindCondition(worker.Status.Conditions, CondStoreReady)
			if condition == nil || condition.Reason != tc.wantReason {
				t.Fatalf("StoreReady is %+v, want the reason %s", condition, tc.wantReason)
			}
			for _, obj := range tc.live {
				if store, ok := obj.(*v1alpha1.ClusterStore); ok && HasFinalizer(store, InUseFinalizer) {
					t.Fatalf("the store %s was claimed", store.GetName())
				}
			}
		})
	}
}

// TestStoreReconcileErrorIsWritten pins that an error of the store
// controller, other than a wait or a store that went away, is written
// as ReconcileError and returned, so that the backoff applies.
func TestStoreReconcileErrorIsWritten(t *testing.T) {
	now := metav1.Now()
	store := namedStore("prod", func(s *v1alpha1.ClusterStore) {
		s.Finalizers = []string{InUseFinalizer}
		s.DeletionTimestamp = &now
	})
	boom := errors.New("the API server is not answering")
	direct := indexedBuilder(t, store).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			if _, ok := list.(*v1alpha1.WorkerList); ok {
				return boom
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()
	cached := indexedBuilder(t, store).Build()
	r := NewClusterStoreReconciler(cached, direct, testScheme(t), StoreProbeOptions{})
	key := ctrlclient.ObjectKeyFromObject(store)
	// The store is under deletion and the cache shows no Worker: the
	// uncached list decides, and it fails.
	_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: key})
	if !errors.Is(err, boom) {
		t.Fatalf("the reconcile returned %v, want the error of the list", err)
	}
	if err := cached.Get(t.Context(), key, store); err != nil {
		t.Fatal(err)
	}
	condition := FindCondition(store.Status.Conditions, CondReady)
	if condition == nil || condition.Status != False || condition.Reason != ReasonReconcileError {
		t.Fatalf("Ready is %+v, want False/ReconcileError", condition)
	}
	if !slices.Contains(store.Finalizers, InUseFinalizer) {
		t.Fatal("the finalizer was removed although the store could not be checked")
	}
}

// TestWorkerEventReachesEveryReferencedStore pins that a Worker event
// reaches the store the Worker is pinned to and the store its storeRef
// names, when the two differ.
func TestWorkerEventReachesEveryReferencedStore(t *testing.T) {
	worker := unboundWorker("tenants", "tenant")
	worker.Status.StoreName = ptrTo("prod")
	worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptrTo("other")}
	got := workerToStore(context.Background(), worker)
	want := []reconcile.Request{{NamespacedName: types.NamespacedName{Name: "prod"}}, {NamespacedName: types.NamespacedName{Name: "other"}}}
	if !slices.Equal(got, want) {
		t.Fatalf("a Worker event reaches %+v, want %+v", got, want)
	}
	worker.Spec.Storage = nil
	if got := workerToStore(context.Background(), worker); len(got) != 1 || got[0].Name != "prod" {
		t.Fatalf("a Worker event reaches %+v, want the pinned store alone", got)
	}
}

// TestClaimRefusals pins how ClaimInUse maps what the API server
// answers to the claim: a store that is gone, one that is being
// deleted, one changed by another writer, and a refusal that nothing
// explains.
func TestClaimRefusals(t *testing.T) {
	kind := schema.GroupKind{Group: "kworkerd.io", Kind: "ClusterStore"}
	name := schema.GroupResource{Group: "kworkerd.io", Resource: "clusterstores"}
	invalid := apierrors.NewInvalid(kind, "prod", field.ErrorList{})
	notFound := apierrors.NewNotFound(name, "prod")
	now := metav1.Now()
	live := namedStore("prod", nil)
	claim := func(t *testing.T, funcs interceptor.Funcs, store *v1alpha1.ClusterStore) (*v1alpha1.ClusterStore, string, error) {
		t.Helper()
		direct := indexedBuilder(t, live).WithInterceptorFuncs(funcs).Build()
		claimed, reason, err := ClaimInUse(t.Context(), direct, store)
		return claimed, reason, err
	}
	// The store as a client of the API server read it.
	read := live.DeepCopy()
	if err := indexedBuilder(t, live).Build().Get(t.Context(), ctrlclient.ObjectKeyFromObject(live), read); err != nil {
		t.Fatal(err)
	}

	// A store that went away before the claim.
	_, reason, err := claim(t, interceptor.Funcs{Patch: func(context.Context, ctrlclient.WithWatch, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.PatchOption) error {
		return notFound
	}}, read)
	if reason != ReasonStoreNotFound || err != nil {
		t.Fatalf("a claim on a gone store returned %q, %v", reason, err)
	}

	// A claim refused while the store is being deleted.
	_, reason, err = claim(t, interceptor.Funcs{
		Patch: func(context.Context, ctrlclient.WithWatch, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.PatchOption) error {
			return invalid
		},
		Get: func(_ context.Context, _ ctrlclient.WithWatch, _ ctrlclient.ObjectKey, obj ctrlclient.Object, _ ...ctrlclient.GetOption) error {
			deleting := live.DeepCopy()
			deleting.DeletionTimestamp = &now
			*(obj.(*v1alpha1.ClusterStore)) = *deleting
			return nil
		},
	}, read)
	if reason != ReasonStoreTerminating || err != nil {
		t.Fatalf("a claim on a store under deletion returned %q, %v", reason, err)
	}

	// A claim refused because the store was read again as gone.
	_, reason, err = claim(t, interceptor.Funcs{
		Patch: func(context.Context, ctrlclient.WithWatch, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.PatchOption) error {
			return invalid
		},
		Get: func(context.Context, ctrlclient.WithWatch, ctrlclient.ObjectKey, ctrlclient.Object, ...ctrlclient.GetOption) error {
			return notFound
		},
	}, read)
	if reason != ReasonStoreNotFound || err != nil {
		t.Fatalf("a claim refused on a store that is gone returned %q, %v", reason, err)
	}

	// A claim refused because another writer moved the store on: a wait.
	_, _, err = claim(t, interceptor.Funcs{
		Patch: func(context.Context, ctrlclient.WithWatch, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.PatchOption) error {
			return invalid
		},
		Get: func(_ context.Context, _ ctrlclient.WithWatch, _ ctrlclient.ObjectKey, obj ctrlclient.Object, _ ...ctrlclient.GetOption) error {
			moved := live.DeepCopy()
			moved.ResourceVersion = "2"
			*(obj.(*v1alpha1.ClusterStore)) = *moved
			return nil
		},
	}, read)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("a claim refused on a store that moved on returned %v, want ErrConflict", err)
	}

	// A claim refused on a store that lives at the version that was
	// read: an error for the backoff, not a wait that never ends.
	_, _, err = claim(t, interceptor.Funcs{
		Patch: func(context.Context, ctrlclient.WithWatch, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.PatchOption) error {
			return invalid
		},
	}, read)
	if err == nil || errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "claiming ClusterStore prod") {
		t.Fatalf("a claim refused on an unchanged store returned %v, want an error that names the store", err)
	}

	// A live store is claimed, and is claimed again: the second claim
	// changes nothing. Whether the version moves on a patch that changes
	// nothing is the API server's to say (it does not, see the probes of
	// the plan); the fake client moves it on every patch.
	direct := indexedBuilder(t, live).Build()
	claimed, reason, err := ClaimInUse(t.Context(), direct, live)
	if err != nil || reason != "" || !HasFinalizer(claimed, InUseFinalizer) {
		t.Fatalf("the claim of a live store returned %+v, %q, %v", claimed, reason, err)
	}
	if _, reason, err := ClaimInUse(t.Context(), direct, claimed); err != nil || reason != "" {
		t.Fatalf("the second claim of a claimed store returned %q, %v", reason, err)
	}
}

// TestListWorkersFollowsThePages pins that the list of the Workers
// goes through every page: a list that stopped at the first page would
// let a store go while a Worker beyond it references it.
func TestListWorkersFollowsThePages(t *testing.T) {
	const pageSize = 2
	objects := []ctrlclient.Object{}
	for i := 0; i < 5; i++ {
		objects = append(objects, unboundWorker("tenants", "tenant-"+strconv.Itoa(i)))
	}
	calls := 0
	direct := indexedBuilder(t, objects...).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			workers, ok := list.(*v1alpha1.WorkerList)
			if !ok {
				return nil
			}
			// The API server answers with pages of two, whatever the
			// limit the client asked for.
			calls++
			from := 0
			if options, ok := opts[0].(*ctrlclient.ListOptions); ok && options.Continue != "" {
				from, _ = strconv.Atoi(options.Continue)
			}
			end := min(from+pageSize, len(workers.Items))
			all := workers.Items
			workers.Items = all[from:end]
			workers.Continue = ""
			if end < len(all) {
				workers.Continue = strconv.Itoa(end)
			}
			return nil
		},
	}).Build()
	workers, err := ListWorkers(t.Context(), direct)
	if err != nil {
		t.Fatal(err)
	}
	if len(workers) != len(objects) || calls != 3 {
		t.Fatalf("the list holds %d Workers in %d pages, want %d in 3", len(workers), calls, len(objects))
	}
	seen := map[string]bool{}
	for i := range workers {
		seen[workers[i].GetName()] = true
	}
	if len(seen) != len(objects) {
		t.Fatalf("the list repeats a Worker: %v", seen)
	}
}

// TestReleaseReadsInOrder pins the order of the release of a store:
// while the cache shows a referencing Worker the uncached list is not
// read, even when it would fail; when the cache shows none, the list
// alone decides; and the removal of the finalizer is the last write
// of the reconcile, with no status written after it.
func TestReleaseReadsInOrder(t *testing.T) {
	now := metav1.Now()
	store := namedStore("prod", func(s *v1alpha1.ClusterStore) {
		s.Finalizers = []string{InUseFinalizer}
		s.DeletionTimestamp = &now
	})
	holder := unboundWorker("tenants", "holder")
	holder.Status.StoreName = ptrTo("prod")
	var trail []string
	record := func(step string) { trail = append(trail, step) }
	direct := indexedBuilder(t, store).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			if _, ok := list.(*v1alpha1.WorkerList); ok {
				record("direct.list")
				return errors.New("the API server is not answering")
			}
			return c.List(ctx, list, opts...)
		},
		Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
			record("direct.patch")
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	cached := indexedBuilder(t, store, holder).WithInterceptorFuncs(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c ctrlclient.Client, name string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
			record("cached.status")
			return c.Status().Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	r := NewClusterStoreReconciler(cached, direct, testScheme(t), StoreProbeOptions{})
	request := reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(store)}

	// The cache shows the Worker that holds the store: the store waits,
	// and the uncached list, which fails here, is not read.
	if _, err := r.Reconcile(t.Context(), request); err != nil {
		t.Fatalf("the reconcile of a held store returned %v", err)
	}
	if !slices.Equal(trail, []string{"cached.status"}) {
		t.Fatalf("the reconcile of a held store made %v, want one write of the status", trail)
	}

	// The cache shows no Worker: the list decides, and it fails: the
	// error is reported and the finalizer stays.
	if err := cached.Delete(context.Background(), holder); err != nil {
		t.Fatal(err)
	}
	trail = nil
	if _, err := r.Reconcile(t.Context(), request); err == nil {
		t.Fatal("the reconcile of a store whose list failed returned no error")
	}
	if !slices.Equal(trail, []string{"direct.list", "cached.status"}) {
		t.Fatalf("the failed release made %v, want the list and then the error in the status", trail)
	}

	// The list answers: nothing references the store, the finalizer is
	// removed, and nothing is written after it.
	direct = indexedBuilder(t, store).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			if _, ok := list.(*v1alpha1.WorkerList); ok {
				record("direct.list")
			}
			return c.List(ctx, list, opts...)
		},
		Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
			record("direct.patch")
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	r = NewClusterStoreReconciler(cached, direct, testScheme(t), StoreProbeOptions{})
	trail = nil
	if _, err := r.Reconcile(t.Context(), request); err != nil {
		t.Fatalf("the release of an unreferenced store returned %v", err)
	}
	if !slices.Equal(trail, []string{"direct.list", "direct.patch"}) {
		t.Fatalf("the release made %v, want the list and then the removal of the finalizer, and nothing after it", trail)
	}
	remaining := &v1alpha1.ClusterStore{}
	err := direct.Get(t.Context(), request.NamespacedName, remaining)
	if err == nil && slices.Contains(remaining.Finalizers, InUseFinalizer) {
		t.Fatalf("the store keeps its finalizer: %v", remaining.Finalizers)
	}
}
