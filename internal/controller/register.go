package controller

import (
	"context"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
)

// DefaultProjectionInterval is how long a Worker whose store is ready
// (for its cluster key and any static-credential projections) is looked
// at again when the periodic probe is off.
const DefaultProjectionInterval = 60 * time.Second

// Register registers the field indexes and the two controllers with
// the manager. It is what cmd/manager registers through
// Manager.Register. The controllers read Workers and ClusterStores
// through the client of the manager, which is backed by the cache, and
// what a decision depends on through direct, the client without a
// cache (Manager.Direct). The key holder is the one the key loader
// fills. probe says how a store with static credentials is probed, and
// where its sources live: the two controllers watch Secrets and ConfigMaps
// through the single cluster-wide value-stripping RefCache (D3).
func Register(ctx context.Context, mgr ctrl.Manager, direct ctrlclient.Client, holder *hmackey.Holder, probe StoreProbeOptions, runtimeOpts RuntimeOptions) error {
	if err := RegisterIndexes(ctx, mgr, runtimeOpts.DefaultRouteDomain); err != nil {
		return err
	}
	refs, err := NewRefCache(mgr.GetConfig(), mgr.GetScheme())
	if err != nil {
		return err
	}
	if err := mgr.Add(refs); err != nil {
		return err
	}
	dc, err := discovery.NewDiscoveryClientForConfig(mgr.GetConfig())
	if err != nil {
		return err
	}
	var routeCache SourceCache
	if avail, derr := hasHTTPRouteResource(dc); derr != nil {
		mgr.GetLogger().Error(derr, "Gateway API discovery failed at startup; HTTPRouteCache disabled until restart (conflict checks fall back to uncached List)")
	} else if avail {
		rc, err := NewHTTPRouteCache(mgr.GetConfig(), mgr.GetScheme())
		if err != nil {
			return err
		}
		if err := mgr.Add(rc); err != nil {
			return err
		}
		routeCache = rc
	}
	interval := probe.Interval
	if interval <= 0 {
		// Without the periodic probe a Worker whose store is ready
		// (including Workload Identity Workers) is still looked at again,
		// now and then, for a deleted cluster key, projection, or
		// ServiceAccount in its namespace.
		interval = DefaultProjectionInterval
	}
	projection := ProjectionOptions{CredentialsNamespace: probe.CredentialsNamespace, Interval: interval}
	if err := RegisterWorkerWithRoutes(mgr, mgr.GetClient(), direct, holder, projection, runtimeOpts, refs, dc, routeCache); err != nil {
		return err
	}
	return RegisterClusterStoreWithConcurrency(mgr, mgr.GetClient(), direct, probe, refs, runtimeOpts.StoreConcurrency)
}

// RegisterWorker registers the controller of Worker without Gateway API
// discovery or HTTPRouteCache (kept for signature compatibility with tests).
func RegisterWorker(mgr ctrl.Manager, client, direct ctrlclient.Client, holder *hmackey.Holder, projection ProjectionOptions, runtimeOpts RuntimeOptions, sources SourceCache) error {
	return RegisterWorkerWithRoutes(mgr, client, direct, holder, projection, runtimeOpts, sources, nil, nil)
}

// RegisterWorkerWithRoutes registers the controller of Worker, attaching the
// optional Gateway API discovery client and leader-only HTTPRouteCache.
func RegisterWorkerWithRoutes(mgr ctrl.Manager, client, direct ctrlclient.Client, holder *hmackey.Holder, projection ProjectionOptions, runtimeOpts RuntimeOptions, sources SourceCache, dc discovery.DiscoveryInterface, routeCache SourceCache) error {
	reconciler := NewWorkerReconciler(client, direct, holder, projection, runtimeOpts)
	// The recorder emits events.k8s.io/v1 Events (never the deprecated core
	// events API) about the Workers this controller reconciles.
	reconciler.SetRecorder(mgr.GetEventRecorder("kworkerd-controller"))
	gate := NewRolloutCoordinator(runtimeOpts.MaxConcurrentFleetRollouts, runtimeOpts.HaltRolloutOnDegraded)
	reconciler.SetRolloutCoordinator(gate)
	reconciler.SetDiscoveryClient(dc)
	reconciler.SetRouteCache(routeCache)
	blder := ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Worker{}).
		Named("worker").
		WithOptions(ControllerOptionsWithConcurrency(runtimeOpts.WorkerConcurrency)).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&netv1.NetworkPolicy{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		Owns(&batchv1.Job{}).
		Watches(
			&corev1.Pod{},
			handler.TypedEnqueueRequestsFromMapFunc(podToWorker),
			builder.WithPredicates(podReachesWorker()),
		).
		Watches(
			&v1alpha1.ClusterStore{},
			handler.TypedEnqueueRequestsFromMapFunc(storeToWorkers(client)),
			builder.WithPredicates(storeReachesWorkers()),
		).
		Watches(
			&corev1.Namespace{},
			handler.TypedEnqueueRequestsFromMapFunc(namespaceToWorkers(client)),
			builder.WithPredicates(namespaceReachesWorkers()),
		).
		Watches(
			&v1alpha1.Worker{},
			routeWorkerToSiblings(client, runtimeOpts.DefaultRouteDomain),
			builder.WithPredicates(workerRouteChangedPredicate()),
		)
	if sources != nil {
		var regCA types.NamespacedName
		if runtimeOpts.RegistryCAConfigMap != "" {
			if ns, name, err := ParseRegistryCAConfigMap(runtimeOpts.RegistryCAConfigMap); err == nil {
				regCA = types.NamespacedName{Namespace: ns, Name: name}
			}
		}
		blder = watchSourcesWithEvict(blder, sources, refOrSourceToWorkers(client, regCA), reconciler.evictChildMemo, refChangedPredicate())
	}
	if routeCache != nil {
		blder = blder.WatchesRawSource(source.Kind(
			routeCache,
			newHTTPRouteUnstructured(),
			httpRouteToWorkers(client),
			httpRouteChangedPredicate(reconciler.evictChildMemo),
		))
	}
	if gate.Enabled() {
		blder = blder.WatchesRawSource(source.Channel(gate.WakeupChannel(), &handler.EnqueueRequestForObject{}))
	}
	return blder.Complete(reconciler)
}

// RegisterClusterStore registers the controller of ClusterStore with default
// concurrency 1.
func RegisterClusterStore(mgr ctrl.Manager, client, direct ctrlclient.Client, probe StoreProbeOptions, sources SourceCache) error {
	return RegisterClusterStoreWithConcurrency(mgr, client, direct, probe, sources, 1)
}

// RegisterClusterStoreWithConcurrency registers the ClusterStore controller
// with MaxConcurrentReconciles set to concurrency (values <= 0 default to 1).
func RegisterClusterStoreWithConcurrency(mgr ctrl.Manager, client, direct ctrlclient.Client, probe StoreProbeOptions, sources SourceCache, concurrency int) error {
	blder := ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ClusterStore{}, builder.WithPredicates(storeChanged())).
		Named("clusterstore").
		WithOptions(ControllerOptionsWithConcurrency(concurrency)).
		Watches(&v1alpha1.Worker{}, handler.TypedEnqueueRequestsFromMapFunc(workerToStore)).
		Watches(
			&v1alpha1.ClusterStore{},
			handler.TypedEnqueueRequestsFromMapFunc(otherDefaultStores(client)),
			builder.WithPredicates(defaultChanged()),
		)
	if sources != nil {
		blder = watchSources(blder, sources, sourceToStores(client), refChangedPredicate())
	}
	reconciler := NewClusterStoreReconciler(client, direct, mgr.GetScheme(), probe)
	reconciler.SetRecorder(mgr.GetEventRecorder("kworkerd-controller"))
	return blder.Complete(reconciler)
}

// storeChanged keeps the events of a ClusterStore that can change what
// its own controller does: the store is created or deleted, its spec
// changes, or its deletion begins. The status the controller writes
// reaches it through no event, or every probe would wake the store.
func storeChanged() predicate.TypedFuncs[ctrlclient.Object] {
	return predicate.TypedFuncs[ctrlclient.Object]{
		UpdateFunc: func(e event.TypedUpdateEvent[ctrlclient.Object]) bool {
			return e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() ||
				e.ObjectOld.GetDeletionTimestamp() == nil && e.ObjectNew.GetDeletionTimestamp() != nil
		},
	}
}

// defaultChanged keeps the ClusterStore events that can change whether
// another default store is the only default: the store is created or
// deleted, its isDefault changes, or its deletion begins.
func defaultChanged() predicate.TypedFuncs[ctrlclient.Object] {
	return predicate.TypedFuncs[ctrlclient.Object]{
		UpdateFunc: func(e event.TypedUpdateEvent[ctrlclient.Object]) bool {
			if e.ObjectOld.GetDeletionTimestamp() == nil && e.ObjectNew.GetDeletionTimestamp() != nil {
				return true
			}
			return isDefault(e.ObjectOld) != isDefault(e.ObjectNew)
		},
	}
}

func isDefault(object ctrlclient.Object) bool {
	store, ok := object.(*v1alpha1.ClusterStore)
	return ok && store.Spec.IsDefault != nil && *store.Spec.IsDefault
}

// otherDefaultStores maps a ClusterStore event to every other store
// marked as the default, read through the cache: whether such a store
// is the only default changes with the store of the event.
func otherDefaultStores(reader ctrlclient.Reader) handler.TypedMapFunc[ctrlclient.Object, reconcile.Request] {
	return func(ctx context.Context, changed ctrlclient.Object) []reconcile.Request {
		stores := &v1alpha1.ClusterStoreList{}
		if err := reader.List(ctx, stores); err != nil {
			return nil
		}
		requests := []reconcile.Request{}
		for i := range stores.Items {
			store := &stores.Items[i]
			if store.GetName() != changed.GetName() && isDefault(store) {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: store.GetName()}})
			}
		}
		return requests
	}
}

// storeToWorkers maps a ClusterStore event to the Workers it concerns,
// all read through the cache: those pinned to the store, those whose
// storeRef names it, and every unbound Worker without a storeRef, for
// which this store may be the default.
func storeToWorkers(reader ctrlclient.Reader) handler.TypedMapFunc[ctrlclient.Object, reconcile.Request] {
	return func(ctx context.Context, store ctrlclient.Object) []reconcile.Request {
		name := store.GetName()
		requests, seen := []reconcile.Request{}, map[types.NamespacedName]bool{}
		addOne := func(worker *v1alpha1.Worker) {
			key := types.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
			if !seen[key] {
				seen[key] = true
				requests = append(requests, reconcile.Request{NamespacedName: key})
			}
		}
		for _, worker := range workersOfStore(ctx, reader, name) {
			addOne(worker)
		}
		unbound := &v1alpha1.WorkerList{}
		if err := reader.List(ctx, unbound, ctrlclient.MatchingFields{UnboundIndex: UnboundValue}); err == nil {
			for i := range unbound.Items {
				if storeRef(&unbound.Items[i]) == "" {
					addOne(&unbound.Items[i])
				}
			}
		}
		return requests
	}
}

// workerToStore maps a Worker event to every ClusterStore the Worker
// references: the one it is pinned to and the one its storeRef names.
func workerToStore(_ context.Context, worker ctrlclient.Object) []reconcile.Request {
	typed, ok := worker.(*v1alpha1.Worker)
	if !ok {
		return nil
	}
	requests := []reconcile.Request{}
	for _, name := range StoresOf(typed) {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
	}
	return requests
}

// namespaceToWorkers maps a Namespace event to the Workers in the
// namespace.
func namespaceToWorkers(reader ctrlclient.Reader) handler.TypedMapFunc[ctrlclient.Object, reconcile.Request] {
	return func(ctx context.Context, namespace ctrlclient.Object) []reconcile.Request {
		list := &v1alpha1.WorkerList{}
		if err := reader.List(ctx, list, ctrlclient.InNamespace(namespace.GetName())); err != nil {
			return nil
		}
		requests := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: list.Items[i].GetNamespace(), Name: list.Items[i].GetName()}})
		}
		return requests
	}
}

// storeReachesWorkers keeps the ClusterStore events that can change a
// Worker: the store is created or deleted, its spec changes, its
// deletion begins, its finalizer goes, or the Ready of the store or
// its BucketReachable changes status, reason, or message (a Worker
// bound to one of several defaults follows the bucket). A change of
// workerCount, of observedGeneration, or of a probe time reaches no
// Worker: every pin moves the count, and without this filter each bind
// would reconcile every Worker of the store.
func storeReachesWorkers() predicate.TypedFuncs[ctrlclient.Object] {
	return predicate.TypedFuncs[ctrlclient.Object]{
		UpdateFunc: func(e event.TypedUpdateEvent[ctrlclient.Object]) bool {
			oldStore, oldOK := e.ObjectOld.(*v1alpha1.ClusterStore)
			newStore, newOK := e.ObjectNew.(*v1alpha1.ClusterStore)
			if !oldOK || !newOK {
				return true
			}
			if oldStore.GetGeneration() != newStore.GetGeneration() {
				return true
			}
			if oldStore.GetDeletionTimestamp() == nil && newStore.GetDeletionTimestamp() != nil {
				return true
			}
			if HasFinalizer(oldStore, InUseFinalizer) && !HasFinalizer(newStore, InUseFinalizer) {
				return true
			}
			for _, conditionType := range []string{CondReady, CondBucketReachable} {
				if conditionChanged(FindCondition(oldStore.Status.Conditions, conditionType), FindCondition(newStore.Status.Conditions, conditionType)) {
					return true
				}
			}
			return false
		},
	}
}

// conditionChanged reports whether two conditions of one type differ in
// status, reason, or message, or whether one of them is absent.
func conditionChanged(oldCondition, newCondition *v1alpha1.Condition) bool {
	switch {
	case oldCondition == nil || newCondition == nil:
		return oldCondition != newCondition
	default:
		return oldCondition.Status != newCondition.Status || oldCondition.Reason != newCondition.Reason || oldCondition.Message != newCondition.Message
	}
}

// namespaceReachesWorkers keeps the Namespace events that can change
// a Worker in the namespace: the namespace is created or deleted, its
// labels change, or its deletion begins. A namespace that is being
// deleted admits no Worker, and the API server reports the beginning
// of a deletion as an update that changes no label.
func namespaceReachesWorkers() predicate.TypedFuncs[ctrlclient.Object] {
	return predicate.TypedFuncs[ctrlclient.Object]{
		UpdateFunc: func(e event.TypedUpdateEvent[ctrlclient.Object]) bool {
			if e.ObjectOld.GetDeletionTimestamp() == nil && e.ObjectNew.GetDeletionTimestamp() != nil {
				return true
			}
			return !apiequality.Semantic.DeepEqual(e.ObjectOld.GetLabels(), e.ObjectNew.GetLabels())
		},
	}
}
