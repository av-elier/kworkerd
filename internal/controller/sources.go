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
// Secrets/ConfigMaps, and Worker-referenced Secrets/ConfigMaps via
// PartialObjectMetadata without duplicate informers). Its DefaultTransform
// drops annotations and ManagedFields before storage so no value is stored in
// any cache (D3). Wrapped in leaderOnlyCache so standbys open zero watches.
type SourceCache = cache.Cache

type leaderOnlyCache struct {
	cache.Cache
}

// NeedLeaderElection returns true so RefCache runs inside the manager's
// leader-election runnable group and standby replicas open zero watches (#12).
func (leaderOnlyCache) NeedLeaderElection() bool { return true }

// NewRefCache returns the single cluster-wide PartialObjectMetadata cache for
// Secrets and ConfigMaps on config. ReaderFailOnMissingInformer prevents
// accidental typed reads from spawning a second full Secret informer.
func NewRefCache(config *rest.Config, scheme *runtime.Scheme) (SourceCache, error) {
	c, err := cache.New(config, cache.Options{
		Scheme:                      scheme,
		DefaultTransform:            stripValues,
		ReaderFailOnMissingInformer: true,
	})
	if err != nil {
		return nil, err
	}
	return leaderOnlyCache{Cache: c}, nil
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

// refChangedPredicate skips resync no-op updates and the creates replayed
// from the initial list at watch startup, while admitting real creates,
// deletes, generic events, and updates whose UID or ResourceVersion changed.
func refChangedPredicate() predicate.TypedPredicate[ctrlclient.Object] {
	return predicate.TypedFuncs[ctrlclient.Object]{
		CreateFunc:  func(e event.TypedCreateEvent[ctrlclient.Object]) bool { return !e.IsInInitialList },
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

// watchSources adds PartialObjectMetadata watches for Secrets and ConfigMaps
// backed by sources, forwarding explicit core/v1 kind strings and optional
// predicates directly into source.Kind.
func watchSources(blder *ctrlbuilder.TypedBuilder[reconcile.Request], sources SourceCache, mapFunc func(context.Context, string, ctrlclient.Object) []reconcile.Request, predicates ...predicate.TypedPredicate[ctrlclient.Object]) *ctrlbuilder.TypedBuilder[reconcile.Request] {
	return watchSourcesWithEvict(blder, sources, mapFunc, nil, predicates...)
}

func watchSourcesWithEvict(blder *ctrlbuilder.TypedBuilder[reconcile.Request], sources SourceCache, mapFunc func(context.Context, string, ctrlclient.Object) []reconcile.Request, onChildDelete func(ns, workerName, kind, objName string), predicates ...predicate.TypedPredicate[ctrlclient.Object]) *ctrlbuilder.TypedBuilder[reconcile.Request] {
	secMeta := &metav1.PartialObjectMetadata{}
	secMeta.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	cmMeta := &metav1.PartialObjectMetadata{}
	cmMeta.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMap"))
	evictPred := func(kind string) predicate.TypedPredicate[ctrlclient.Object] {
		return predicate.TypedFuncs[ctrlclient.Object]{
			CreateFunc:  func(event.TypedCreateEvent[ctrlclient.Object]) bool { return true },
			UpdateFunc:  func(event.TypedUpdateEvent[ctrlclient.Object]) bool { return true },
			GenericFunc: func(event.TypedGenericEvent[ctrlclient.Object]) bool { return true },
			DeleteFunc: func(e event.TypedDeleteEvent[ctrlclient.Object]) bool {
				if onChildDelete != nil && e.Object != nil {
					if ref := metav1.GetControllerOf(e.Object); ref != nil && ref.Kind == "Worker" && ref.APIVersion == v1alpha1.GroupVersion.String() {
						onChildDelete(e.Object.GetNamespace(), ref.Name, kind, e.Object.GetName())
					}
				}
				return true
			},
		}
	}
	secPreds := append([]predicate.TypedPredicate[ctrlclient.Object]{evictPred("Secret")}, predicates...)
	cmPreds := append([]predicate.TypedPredicate[ctrlclient.Object]{evictPred("ConfigMap")}, predicates...)
	return blder.
		WatchesRawSource(source.Kind(sources, secMeta, sourceKindHandler("Secret", mapFunc), typedPredicates[*metav1.PartialObjectMetadata](secPreds)...)).
		WatchesRawSource(source.Kind(sources, cmMeta, sourceKindHandler("ConfigMap", mapFunc), typedPredicates[*metav1.PartialObjectMetadata](cmPreds)...))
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

// sourceKindHandler adapts a mapping taking an explicit core/v1 kind string
// to the typed PartialObjectMetadata handler expected by source.Kind.
func sourceKindHandler(kind string, mapFunc func(context.Context, string, ctrlclient.Object) []reconcile.Request) handler.TypedEventHandler[*metav1.PartialObjectMetadata, reconcile.Request] {
	typed := handler.TypedMapFunc[*metav1.PartialObjectMetadata, reconcile.Request](func(ctx context.Context, object *metav1.PartialObjectMetadata) []reconcile.Request {
		return mapFunc(ctx, kind, object)
	})
	return handler.TypedEnqueueRequestsFromMapFunc(typed)
}

// sourceToStores maps an event on a Secret or ConfigMap (explicit kind) to
// the stores that name it by namespace and name.
func sourceToStores(reader ctrlclient.Reader) func(context.Context, string, ctrlclient.Object) []reconcile.Request {
	return func(ctx context.Context, kind string, changed ctrlclient.Object) []reconcile.Request {
		requests := []reconcile.Request{}
		for _, store := range storesNaming(ctx, reader, kind, changed) {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: store.GetName()}})
		}
		return requests
	}
}

// sourceToWorkers maps an event on a ClusterStore source (explicit kind) to
// the Workers of the stores that name it.
func sourceToWorkers(reader ctrlclient.Reader) func(context.Context, string, ctrlclient.Object) []reconcile.Request {
	return func(ctx context.Context, kind string, changed ctrlclient.Object) []reconcile.Request {
		requests, seen := []reconcile.Request{}, map[types.NamespacedName]bool{}
		for _, store := range storesNaming(ctx, reader, kind, changed) {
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
// Worker Secret and ConfigMap events (covering cluster-key, store-creds,
// source, env, store-ca, and registry-ca), operator registry CA ConfigMap
// events, and Worker Secret/ConfigMap reference index lookups.
func refOrSourceToWorkers(reader ctrlclient.Reader, registryCA ...types.NamespacedName) func(context.Context, string, ctrlclient.Object) []reconcile.Request {
	var regCA types.NamespacedName
	if len(registryCA) > 0 {
		regCA = registryCA[0]
	}
	sourcesFn := sourceToWorkers(reader)
	return func(ctx context.Context, kind string, changed ctrlclient.Object) []reconcile.Request {
		requests, seen := []reconcile.Request{}, map[types.NamespacedName]bool{}
		add := func(req reconcile.Request) {
			if !seen[req.NamespacedName] {
				seen[req.NamespacedName] = true
				requests = append(requests, req)
			}
		}
		for _, req := range sourcesFn(ctx, kind, changed) {
			add(req)
		}
		if kind == "Secret" || kind == "ConfigMap" {
			if ref := metav1.GetControllerOf(changed); ref != nil && ref.Kind == "Worker" && ref.APIVersion == v1alpha1.GroupVersion.String() {
				add(reconcile.Request{NamespacedName: types.NamespacedName{Namespace: changed.GetNamespace(), Name: ref.Name}})
			}
		}
		if kind == "ConfigMap" && regCA.Name != "" && changed.GetNamespace() == regCA.Namespace && changed.GetName() == regCA.Name {
			list := &v1alpha1.WorkerList{}
			if err := reader.List(ctx, list); err == nil {
				for i := range list.Items {
					if list.Items[i].Spec.Source.OCI != nil {
						add(reconcile.Request{NamespacedName: types.NamespacedName{Namespace: list.Items[i].GetNamespace(), Name: list.Items[i].GetName()}})
					}
				}
			}
		}
		var indexName string
		switch kind {
		case "Secret":
			indexName = SecretRefIndex
		case "ConfigMap":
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
// Secret or ConfigMap (selected by explicit kind) of changed as a source of
// their credentials or of their CA bundle.
func storesNaming(ctx context.Context, reader ctrlclient.Reader, kind string, changed ctrlclient.Object) []*v1alpha1.ClusterStore {
	isSecret := kind == "Secret"
	isConfigMap := kind == "ConfigMap"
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
