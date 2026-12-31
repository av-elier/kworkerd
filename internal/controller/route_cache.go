package controller

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const (
	// RouteGroup, RouteVersion, RouteKind, and RouteResource identify Gateway
	// API v1 HTTPRoute without importing sigs.k8s.io/gateway-api.
	RouteGroup        = "gateway.networking.k8s.io"
	RouteVersion      = "v1"
	RouteKind         = "HTTPRoute"
	RouteResource     = "httproutes"
	RouteGroupVersion = RouteGroup + "/" + RouteVersion

	routeDiscoveryTTL = 15 * time.Second
)

func httpRouteGVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: RouteGroup, Version: RouteVersion, Kind: RouteKind}
}

func newHTTPRouteUnstructured() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(httpRouteGVK())
	return u
}

func newHTTPRouteListUnstructured() *unstructured.UnstructuredList {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Group: RouteGroup, Version: RouteVersion, Kind: "HTTPRouteList"})
	return l
}

// hasHTTPRouteResource probes discovery directly (bypassing RESTMapper
// negative caching) to check whether gateway.networking.k8s.io/v1 httproutes
// is served.
func hasHTTPRouteResource(dc discovery.DiscoveryInterface) (bool, error) {
	if dc == nil {
		return false, nil
	}
	resList, err := dc.ServerResourcesForGroupVersion(RouteGroupVersion)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if discovery.IsGroupDiscoveryFailedError(err) {
			return false, nil
		}
		return false, err
	}
	if resList == nil {
		return false, nil
	}
	for _, r := range resList.APIResources {
		if r.Name == RouteResource {
			return true, nil
		}
	}
	return false, nil
}

// routeDiscoveryState memoizes direct discovery probes for routeDiscoveryTTL
// so absent-CRD checks do not spam the API server while still noticing CRDs
// installed after manager startup.
type routeDiscoveryState struct {
	mu            sync.Mutex
	client        discovery.DiscoveryInterface
	checkedAt     time.Time
	available     bool
	warnedRestart atomic.Bool
}

func (s *routeDiscoveryState) setClient(dc discovery.DiscoveryInterface) {
	s.mu.Lock()
	s.client = dc
	s.checkedAt = time.Time{}
	s.available = false
	s.mu.Unlock()
}

func (s *routeDiscoveryState) isAvailable(now time.Time) (bool, error) {
	s.mu.Lock()
	dc := s.client
	if dc == nil {
		s.mu.Unlock()
		return false, nil
	}
	if !s.checkedAt.IsZero() && now.Sub(s.checkedAt) < routeDiscoveryTTL {
		avail := s.available
		s.mu.Unlock()
		return avail, nil
	}
	s.mu.Unlock()

	avail, err := hasHTTPRouteResource(dc)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	s.checkedAt = now
	s.available = avail
	s.mu.Unlock()
	return avail, nil
}

// stripHTTPRoute retains only the fields needed for ownership checks, route
// conflict detection, and parent status evaluation before storing HTTPRoute
// objects in the dedicated leader-only cache.
func stripHTTPRoute(object any) (any, error) {
	u, ok := object.(*unstructured.Unstructured)
	if !ok {
		return object, nil
	}
	out := newHTTPRouteUnstructured()
	out.SetNamespace(u.GetNamespace())
	out.SetName(u.GetName())
	out.SetUID(u.GetUID())
	out.SetResourceVersion(u.GetResourceVersion())
	out.SetCreationTimestamp(u.GetCreationTimestamp())
	out.SetDeletionTimestamp(u.GetDeletionTimestamp())
	out.SetLabels(copyStringMap(u.GetLabels()))
	if refs := u.GetOwnerReferences(); len(refs) > 0 {
		out.SetOwnerReferences(append([]metav1.OwnerReference(nil), refs...))
	}
	if spec, found, _ := unstructured.NestedMap(u.Object, "spec"); found {
		trimmedSpec := map[string]any{}
		if parentRefs, ok := spec["parentRefs"]; ok {
			trimmedSpec["parentRefs"] = parentRefs
		}
		if hostnames, ok := spec["hostnames"]; ok {
			trimmedSpec["hostnames"] = hostnames
		}
		if rawRules, ok := spec["rules"].([]any); ok {
			trimmedRules := make([]any, 0, len(rawRules))
			for _, rr := range rawRules {
				rm, ok := rr.(map[string]any)
				if !ok {
					continue
				}
				rawMatches, ok := rm["matches"].([]any)
				if !ok || len(rawMatches) == 0 {
					// Keep path-less rules so conflict checks treat them as PathPrefix /.
					trimmedRules = append(trimmedRules, map[string]any{"matches": []any{}})
					continue
				}
				trimmedMatches := make([]any, 0, len(rawMatches))
				for _, m := range rawMatches {
					mm, ok := m.(map[string]any)
					if !ok {
						continue
					}
					if p, ok := mm["path"]; ok {
						trimmedMatches = append(trimmedMatches, map[string]any{"path": p})
					} else {
						// Header/query-only matches default to PathPrefix / in Gateway API.
						trimmedMatches = append(trimmedMatches, map[string]any{})
					}
				}
				trimmedRules = append(trimmedRules, map[string]any{"matches": trimmedMatches})
			}
			if len(trimmedRules) > 0 {
				trimmedSpec["rules"] = trimmedRules
			}
		}
		if len(trimmedSpec) > 0 {
			out.Object["spec"] = trimmedSpec
		}
	}
	if parents, found, _ := unstructured.NestedSlice(u.Object, "status", "parents"); found {
		out.Object["status"] = map[string]any{"parents": parents}
	}
	return out, nil
}

// NewHTTPRouteCache constructs the dedicated leader-only sanitizing cache for
// Gateway API v1 HTTPRoutes. It must only be registered when discovery confirms
// gateway.networking.k8s.io/v1 httproutes is installed.
func NewHTTPRouteCache(config *rest.Config, scheme *runtime.Scheme) (SourceCache, error) {
	c, err := cache.New(config, cache.Options{
		Scheme:                      scheme,
		DefaultTransform:            stripHTTPRoute,
		ReaderFailOnMissingInformer: true,
	})
	if err != nil {
		return nil, err
	}
	return leaderOnlyCache{Cache: c}, nil
}

func isOwnedByWorker(obj metav1.Object) (*metav1.OwnerReference, bool) {
	ref := metav1.GetControllerOf(obj)
	if ref != nil && ref.Kind == "Worker" && ref.APIVersion == v1alpha1.GroupVersion.String() {
		return ref, true
	}
	return nil, false
}

// httpRouteChangedPredicate skips initial-list replays, resync no-ops, and
// status-only updates on foreign HTTPRoutes (while retaining status.parents
// wakes on Worker-owned HTTPRoutes and evicting child memos on delete).
func httpRouteChangedPredicate(onChildDelete func(ns, workerName, kind, objName string)) predicate.TypedPredicate[*unstructured.Unstructured] {
	return predicate.TypedFuncs[*unstructured.Unstructured]{
		CreateFunc: func(e event.TypedCreateEvent[*unstructured.Unstructured]) bool {
			return !e.IsInInitialList
		},
		DeleteFunc: func(e event.TypedDeleteEvent[*unstructured.Unstructured]) bool {
			if onChildDelete != nil && e.Object != nil {
				if ref, ok := isOwnedByWorker(e.Object); ok {
					onChildDelete(e.Object.GetNamespace(), ref.Name, RouteKind, e.Object.GetName())
				}
			}
			return true
		},
		GenericFunc: func(event.TypedGenericEvent[*unstructured.Unstructured]) bool { return true },
		UpdateFunc: func(e event.TypedUpdateEvent[*unstructured.Unstructured]) bool {
			oldObj, newObj := e.ObjectOld, e.ObjectNew
			if oldObj == nil || newObj == nil {
				return true
			}
			if oldObj.GetResourceVersion() == newObj.GetResourceVersion() && oldObj.GetUID() == newObj.GetUID() {
				return false
			}
			if _, owned := isOwnedByWorker(newObj); owned {
				return true
			}
			if _, owned := isOwnedByWorker(oldObj); owned {
				return true
			}
			if (oldObj.GetDeletionTimestamp() == nil) != (newObj.GetDeletionTimestamp() == nil) {
				return true
			}
			oldSpec, _, _ := unstructured.NestedMap(oldObj.Object, "spec")
			newSpec, _, _ := unstructured.NestedMap(newObj.Object, "spec")
			return !equality.Semantic.DeepEqual(oldSpec, newSpec)
		},
	}
}

// httpRouteToWorkers enqueues the owning Worker (if any) and every Worker
// sharing a hostname with the changed HTTPRoute via RouteHostIndex. On Update,
// both old and new hostnames are enqueued so conflict releases wake blocked
// Workers immediately.
func httpRouteToWorkers(reader ctrlclient.Reader) handler.TypedEventHandler[*unstructured.Unstructured, reconcile.Request] {
	mapOne := func(ctx context.Context, obj *unstructured.Unstructured, seen map[types.NamespacedName]bool, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		if obj == nil {
			return
		}
		add := func(nn types.NamespacedName) {
			if !seen[nn] {
				seen[nn] = true
				q.Add(reconcile.Request{NamespacedName: nn})
			}
		}
		if ref, ok := isOwnedByWorker(obj); ok {
			add(types.NamespacedName{Namespace: obj.GetNamespace(), Name: ref.Name})
		}
		hostnames, _, _ := unstructured.NestedStringSlice(obj.Object, "spec", "hostnames")
		for _, host := range hostnames {
			list := &v1alpha1.WorkerList{}
			if err := reader.List(ctx, list, ctrlclient.MatchingFields{RouteHostIndex: host}); err == nil {
				for i := range list.Items {
					add(types.NamespacedName{Namespace: list.Items[i].GetNamespace(), Name: list.Items[i].GetName()})
				}
			}
		}
	}
	return handler.TypedFuncs[*unstructured.Unstructured, reconcile.Request]{
		CreateFunc: func(ctx context.Context, e event.TypedCreateEvent[*unstructured.Unstructured], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			mapOne(ctx, e.Object, map[types.NamespacedName]bool{}, q)
		},
		UpdateFunc: func(ctx context.Context, e event.TypedUpdateEvent[*unstructured.Unstructured], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			seen := map[types.NamespacedName]bool{}
			mapOne(ctx, e.ObjectOld, seen, q)
			mapOne(ctx, e.ObjectNew, seen, q)
		},
		DeleteFunc: func(ctx context.Context, e event.TypedDeleteEvent[*unstructured.Unstructured], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			mapOne(ctx, e.Object, map[types.NamespacedName]bool{}, q)
		},
		GenericFunc: func(ctx context.Context, e event.TypedGenericEvent[*unstructured.Unstructured], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			mapOne(ctx, e.Object, map[types.NamespacedName]bool{}, q)
		},
	}
}

// workerRouteChangedPredicate keeps Worker create/delete/update events that
// can affect sibling route conflict decisions.
func workerRouteChangedPredicate() predicate.TypedPredicate[ctrlclient.Object] {
	return predicate.TypedFuncs[ctrlclient.Object]{
		CreateFunc: func(e event.TypedCreateEvent[ctrlclient.Object]) bool {
			if e.IsInInitialList {
				return false
			}
			w, ok := e.Object.(*v1alpha1.Worker)
			return ok && w.Spec.Route != nil
		},
		DeleteFunc: func(e event.TypedDeleteEvent[ctrlclient.Object]) bool {
			w, ok := e.Object.(*v1alpha1.Worker)
			return ok && w.Spec.Route != nil
		},
		GenericFunc: func(event.TypedGenericEvent[ctrlclient.Object]) bool { return false },
		UpdateFunc: func(e event.TypedUpdateEvent[ctrlclient.Object]) bool {
			oldW, ok1 := e.ObjectOld.(*v1alpha1.Worker)
			newW, ok2 := e.ObjectNew.(*v1alpha1.Worker)
			if !ok1 || !ok2 {
				return false
			}
			if oldW.Spec.Route == nil && newW.Spec.Route == nil {
				return false
			}
			if (oldW.GetDeletionTimestamp() == nil) != (newW.GetDeletionTimestamp() == nil) {
				return true
			}
			return !equality.Semantic.DeepEqual(oldW.Spec.Route, newW.Spec.Route)
		},
	}
}

// routeWorkerToSiblings maps a Worker whose spec.route changed/deleted to
// sibling Workers claiming the same hostname(s) via RouteHostIndex. On Update,
// both old and new hostnames are enqueued so conflict releases wake blocked
// siblings immediately.
func routeWorkerToSiblings(reader ctrlclient.Reader, defaultRouteDomain string) handler.TypedEventHandler[ctrlclient.Object, reconcile.Request] {
	mapOne := func(ctx context.Context, obj ctrlclient.Object, seen map[types.NamespacedName]bool, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		w, ok := obj.(*v1alpha1.Worker)
		if !ok || w == nil {
			return
		}
		hosts := workerRouteIndexKeys(w, defaultRouteDomain)
		for _, host := range hosts {
			list := &v1alpha1.WorkerList{}
			if err := reader.List(ctx, list, ctrlclient.MatchingFields{RouteHostIndex: host}); err != nil {
				continue
			}
			for i := range list.Items {
				other := &list.Items[i]
				nn := types.NamespacedName{Namespace: other.GetNamespace(), Name: other.GetName()}
				if other.GetNamespace() == w.GetNamespace() && other.GetName() == w.GetName() {
					continue
				}
				if !seen[nn] {
					seen[nn] = true
					q.Add(reconcile.Request{NamespacedName: nn})
				}
			}
		}
	}
	return handler.TypedFuncs[ctrlclient.Object, reconcile.Request]{
		CreateFunc: func(ctx context.Context, e event.TypedCreateEvent[ctrlclient.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			mapOne(ctx, e.Object, map[types.NamespacedName]bool{}, q)
		},
		UpdateFunc: func(ctx context.Context, e event.TypedUpdateEvent[ctrlclient.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			seen := map[types.NamespacedName]bool{}
			mapOne(ctx, e.ObjectOld, seen, q)
			mapOne(ctx, e.ObjectNew, seen, q)
		},
		DeleteFunc: func(ctx context.Context, e event.TypedDeleteEvent[ctrlclient.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			mapOne(ctx, e.Object, map[types.NamespacedName]bool{}, q)
		},
		GenericFunc: func(ctx context.Context, e event.TypedGenericEvent[ctrlclient.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			mapOne(ctx, e.Object, map[types.NamespacedName]bool{}, q)
		},
	}
}

// logRouteRestartNotice logs a one-time notice when Gateway API CRDs become
// available after startup without an active HTTPRouteCache.
func (r *WorkerReconciler) logRouteRestartNotice(ctx context.Context) {
	if r.discovery.warnedRestart.CompareAndSwap(false, true) {
		ctrl.LoggerFrom(ctx).Info("Gateway API CRDs became available after manager startup; restart manager to enable event-driven HTTPRoute status watches")
	}
}
