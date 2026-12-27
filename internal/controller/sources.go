package controller

import (
	"context"
	"reflect"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrlbuilder "sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// SourceCache is the unified cluster-wide value-stripping cache for Secrets
// and ConfigMaps (covering ClusterStore credential sources, Worker-owned
// ConfigMaps, and Worker-referenced Secrets/ConfigMaps without duplicate
// informers). Its DefaultTransform drops all values, annotations, and
// ManagedFields before storage so no value is stored in any cache (D3).
// Because the manager Deployment runs replicas=1 with Recreate, standby
// non-leader informers do not run in normal operation.
type SourceCache = cache.Cache

// NewRefCache returns the single cluster-wide value-stripping cache for
// Secrets and ConfigMaps on config. Add it to the manager before Start.
func NewRefCache(config *rest.Config, scheme *runtime.Scheme) (SourceCache, error) {
	return cache.New(config, cache.Options{
		Scheme:           scheme,
		DefaultTransform: stripValues,
	})
}

func allowlistedObjectMeta(m metav1.ObjectMeta) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Namespace:         m.Namespace,
		Name:              m.Name,
		UID:               m.UID,
		ResourceVersion:   m.ResourceVersion,
		Labels:            m.Labels,
		OwnerReferences:   m.OwnerReferences,
		DeletionTimestamp: m.DeletionTimestamp,
	}
}

// stripValues keeps only allowlisted metadata on Secret, ConfigMap, and
// PartialObjectMetadata objects, dropping Data, StringData, BinaryData,
// Annotations (which may hold kubectl last-applied-configuration values), and
// ManagedFields before objects enter cache storage.
func stripValues(object any) (any, error) {
	switch typed := object.(type) {
	case *corev1.Secret:
		return &corev1.Secret{
			TypeMeta:   typed.TypeMeta,
			ObjectMeta: allowlistedObjectMeta(typed.ObjectMeta),
		}, nil
	case *corev1.ConfigMap:
		return &corev1.ConfigMap{
			TypeMeta:   typed.TypeMeta,
			ObjectMeta: allowlistedObjectMeta(typed.ObjectMeta),
		}, nil
	case *metav1.PartialObjectMetadata:
		return &metav1.PartialObjectMetadata{
			TypeMeta:   typed.TypeMeta,
			ObjectMeta: allowlistedObjectMeta(typed.ObjectMeta),
		}, nil
	}
	return object, nil
}

// refChangedPredicate skips resync no-op updates while admitting creates,
// deletes, generic events, and updates whose UID or ResourceVersion changed.
func refChangedPredicate() predicate.TypedPredicate[ctrlclient.Object] {
	return predicate.TypedFuncs[ctrlclient.Object]{
		CreateFunc:  func(event.TypedCreateEvent[ctrlclient.Object]) bool { return true },
		DeleteFunc:  func(event.TypedDeleteEvent[ctrlclient.Object]) bool { return true },
		GenericFunc: func(event.TypedGenericEvent[ctrlclient.Object]) bool { return true },
		UpdateFunc: func(e event.TypedUpdateEvent[ctrlclient.Object]) bool {
			if e.ObjectOld == nil || e.ObjectNew == nil {
				return true
			}
			return e.ObjectOld.GetResourceVersion() != e.ObjectNew.GetResourceVersion() ||
				e.ObjectOld.GetUID() != e.ObjectNew.GetUID()
		},
	}
}

// watchSources adds watches for Secrets and ConfigMaps backed by sources,
// forwarding optional predicates directly into source.Kind.
func watchSources(blder *ctrlbuilder.TypedBuilder[reconcile.Request], sources SourceCache, mapFunc handler.TypedMapFunc[ctrlclient.Object, reconcile.Request], predicates ...predicate.TypedPredicate[ctrlclient.Object]) *ctrlbuilder.TypedBuilder[reconcile.Request] {
	return blder.
		WatchesRawSource(source.Kind(sources, &corev1.Secret{}, sourceHandler[*corev1.Secret](mapFunc), typedPredicates[*corev1.Secret](predicates)...)).
		WatchesRawSource(source.Kind(sources, &corev1.ConfigMap{}, sourceHandler[*corev1.ConfigMap](mapFunc), typedPredicates[*corev1.ConfigMap](predicates)...))
}

func asClientObject[O ctrlclient.Object](o O) ctrlclient.Object {
	if any(o) == nil {
		return nil
	}
	v := reflect.ValueOf(o)
	if v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return o
}

func typedPredicates[O ctrlclient.Object](in []predicate.TypedPredicate[ctrlclient.Object]) []predicate.TypedPredicate[O] {
	if len(in) == 0 {
		return nil
	}
	out := make([]predicate.TypedPredicate[O], 0, len(in))
	for _, p := range in {
		pred := p
		out = append(out, predicate.TypedFuncs[O]{
			CreateFunc: func(e event.TypedCreateEvent[O]) bool {
				return pred.Create(event.TypedCreateEvent[ctrlclient.Object]{Object: asClientObject(e.Object), IsInInitialList: e.IsInInitialList})
			},
			DeleteFunc: func(e event.TypedDeleteEvent[O]) bool {
				return pred.Delete(event.TypedDeleteEvent[ctrlclient.Object]{Object: asClientObject(e.Object), DeleteStateUnknown: e.DeleteStateUnknown})
			},
			GenericFunc: func(e event.TypedGenericEvent[O]) bool {
				return pred.Generic(event.TypedGenericEvent[ctrlclient.Object]{Object: asClientObject(e.Object)})
			},
			UpdateFunc: func(e event.TypedUpdateEvent[O]) bool {
				return pred.Update(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: asClientObject(e.ObjectOld), ObjectNew: asClientObject(e.ObjectNew)})
			},
		})
	}
	return out
}

// sourceHandler adapts a mapping of any object to the typed handler a
// source of one kind needs.
func sourceHandler[O ctrlclient.Object](mapFunc handler.TypedMapFunc[ctrlclient.Object, reconcile.Request]) handler.TypedEventHandler[O, reconcile.Request] {
	typed := handler.TypedMapFunc[O, reconcile.Request](func(ctx context.Context, object O) []reconcile.Request {
		return mapFunc(ctx, object)
	})
	return handler.TypedEnqueueRequestsFromMapFunc(typed)
}

// sourceToStores maps an event on a source to the stores that name it,
// by namespace and name: a change of the source is probed and
// evaluated at once, not at the next interval.
func sourceToStores(reader ctrlclient.Reader) handler.TypedMapFunc[ctrlclient.Object, reconcile.Request] {
	return func(ctx context.Context, changed ctrlclient.Object) []reconcile.Request {
		requests := []reconcile.Request{}
		for _, store := range storesNaming(ctx, reader, changed) {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: store.GetName()}})
		}
		return requests
	}
}

// sourceToWorkers maps an event on a ClusterStore source to the Workers of the
// stores that name it.
func sourceToWorkers(reader ctrlclient.Reader) handler.TypedMapFunc[ctrlclient.Object, reconcile.Request] {
	return func(ctx context.Context, changed ctrlclient.Object) []reconcile.Request {
		requests, seen := []reconcile.Request{}, map[types.NamespacedName]bool{}
		for _, store := range storesNaming(ctx, reader, changed) {
			for _, worker := range workersOfStore(ctx, reader, store.GetName()) {
				key := types.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
				if !seen[key] {
					seen[key] = true
					requests = append(requests, reconcile.Request{NamespacedName: key})
				}
			}
		}
		return requests
	}
}

// refOrSourceToWorkers combines ClusterStore source events, controller-owned
// Worker ConfigMap events (replacing Owns(&corev1.ConfigMap{}, OnlyMetadata)),
// and Worker Secret/ConfigMap reference index lookups, deduplicated by Worker.
func refOrSourceToWorkers(reader ctrlclient.Reader) handler.TypedMapFunc[ctrlclient.Object, reconcile.Request] {
	sourcesFn := sourceToWorkers(reader)
	return func(ctx context.Context, changed ctrlclient.Object) []reconcile.Request {
		requests, seen := []reconcile.Request{}, map[types.NamespacedName]bool{}
		add := func(req reconcile.Request) {
			if !seen[req.NamespacedName] {
				seen[req.NamespacedName] = true
				requests = append(requests, req)
			}
		}
		for _, req := range sourcesFn(ctx, changed) {
			add(req)
		}
		if cm, ok := changed.(*corev1.ConfigMap); ok {
			if ref := metav1.GetControllerOf(cm); ref != nil && ref.Kind == "Worker" && ref.APIVersion == v1alpha1.GroupVersion.String() {
				add(reconcile.Request{NamespacedName: types.NamespacedName{Namespace: cm.GetNamespace(), Name: ref.Name}})
			}
		}
		var indexName string
		switch changed.(type) {
		case *corev1.Secret:
			indexName = SecretRefIndex
		case *corev1.ConfigMap:
			indexName = ConfigMapRefIndex
		}
		if indexName != "" {
			list := &v1alpha1.WorkerList{}
			key := refIndexKey(changed.GetNamespace(), changed.GetName())
			if err := reader.List(ctx, list, ctrlclient.MatchingFields{indexName: key}); err == nil {
				for i := range list.Items {
					add(reconcile.Request{NamespacedName: types.NamespacedName{Namespace: list.Items[i].GetNamespace(), Name: list.Items[i].GetName()}})
				}
			}
		}
		return requests
	}
}

// storesNaming returns the stores read through the cache that name the
// Secret or the ConfigMap of changed as a source of their credentials
// or of their CA bundle.
func storesNaming(ctx context.Context, reader ctrlclient.Reader, changed ctrlclient.Object) []*v1alpha1.ClusterStore {
	_, isSecret := changed.(*corev1.Secret)
	_, isConfigMap := changed.(*corev1.ConfigMap)
	if !isSecret && !isConfigMap {
		return nil
	}
	stores := &v1alpha1.ClusterStoreList{}
	if err := reader.List(ctx, stores); err != nil {
		return nil
	}
	matching := []*v1alpha1.ClusterStore{}
	for i := range stores.Items {
		store := &stores.Items[i]
		if isSecret && store.Spec.CredentialsSecretRef != nil &&
			store.Spec.CredentialsSecretRef.Name == changed.GetName() && store.Spec.CredentialsSecretRef.Namespace == changed.GetNamespace() {
			matching = append(matching, store)
		}
		if isConfigMap && store.Spec.CABundleConfigMapRef != nil &&
			store.Spec.CABundleConfigMapRef.Name == changed.GetName() && store.Spec.CABundleConfigMapRef.Namespace == changed.GetNamespace() {
			matching = append(matching, store)
		}
	}
	return matching
}

// workersOfStore returns the Workers read through the cache that name
// the store, by their pin or by their storeRef.
func workersOfStore(ctx context.Context, reader ctrlclient.Reader, name string) []*v1alpha1.Worker {
	workers := []*v1alpha1.Worker{}
	for _, index := range []string{StoreIndex, StoreRefIndex} {
		list := &v1alpha1.WorkerList{}
		if err := reader.List(ctx, list, ctrlclient.MatchingFields{index: name}); err != nil {
			continue
		}
		for i := range list.Items {
			workers = append(workers, &list.Items[i])
		}
	}
	return workers
}
