package controller

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// Field indexes on Worker in the manager's cache.
const (
	// StoreIndex lists the Workers pinned to a store by status.storeName.
	StoreIndex = "status.storeName"
	// UnboundIndex lists the Workers that are not pinned to a store yet,
	// with or without a storeRef, under the value "true".
	UnboundIndex = "status.unbound"
	// StoreRefIndex lists the Workers that name a store in storeRef.
	StoreRefIndex = "spec.storage.storeRef"
	// SecretRefIndex lists the Workers referencing a Secret ("<ns>/<name>").
	// #nosec G101 -- controller-runtime field index key name, not a credential.
	SecretRefIndex = "spec.secretRefs"
	// ConfigMapRefIndex lists the Workers referencing a ConfigMap ("<ns>/<name>").
	ConfigMapRefIndex = "spec.configMapRefs"
	// RouteHostIndex lists Workers claiming a lowercase hostname via
	// spec.route.hostnames or generated from --default-route-domain.
	RouteHostIndex = "spec.route.hostnames"
)

// UnboundValue is the value an unbound Worker has in UnboundIndex.
const UnboundValue = "true"

func refIndexKey(namespace, name string) string {
	return namespace + "/" + name
}

// SecretRefIndexKeys returns deduplicated "<namespace>/<name>" keys for every
// Secret referenced by obj (secretRefs, secretsStoreRefs, pullSecretRefs,
// imagePullSecrets, otlpHeadersSecretRef).
func SecretRefIndexKeys(obj ctrlclient.Object) []string {
	worker := obj.(*v1alpha1.Worker)
	ns := worker.GetNamespace()
	seen := map[string]struct{}{}
	var out []string
	add := func(name string) {
		if name == "" {
			return
		}
		k := refIndexKey(ns, name)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	if worker.Spec.Env != nil {
		for _, ref := range worker.Spec.Env.SecretRefs {
			add(ref.Name)
		}
		for _, ref := range worker.Spec.Env.SecretsStoreRefs {
			add(ref.Name)
		}
	}
	if worker.Spec.Source.OCI != nil {
		for _, ref := range worker.Spec.Source.OCI.PullSecretRefs {
			add(ref.Name)
		}
	}
	if rt := worker.Spec.Runtime; rt != nil {
		for _, ref := range rt.ImagePullSecrets {
			add(ref.Name)
		}
		if rt.Telemetry != nil && rt.Telemetry.OTLPHeadersSecretRef != nil {
			add(rt.Telemetry.OTLPHeadersSecretRef.Name)
		}
	}
	return out
}

// ConfigMapRefIndexKeys returns deduplicated "<namespace>/<name>" keys for
// every ConfigMap referenced by obj (spec.env.configMapRefs).
func ConfigMapRefIndexKeys(obj ctrlclient.Object) []string {
	worker := obj.(*v1alpha1.Worker)
	if worker.Spec.Env == nil || len(worker.Spec.Env.ConfigMapRefs) == 0 {
		return nil
	}
	ns := worker.GetNamespace()
	seen := map[string]struct{}{}
	var out []string
	for _, ref := range worker.Spec.Env.ConfigMapRefs {
		if ref.Name == "" {
			continue
		}
		k := refIndexKey(ns, ref.Name)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

// workerRouteIndexKeys returns deduplicated lowercase hostnames claimed by
// worker's spec.route (using defaultRouteDomain when explicit hostnames are
// omitted).
func workerRouteIndexKeys(worker *v1alpha1.Worker, defaultRouteDomain string) []string {
	if worker.Spec.Route == nil {
		return nil
	}
	if len(worker.Spec.Route.Hostnames) == 0 {
		if defaultRouteDomain == "" {
			return nil
		}
		return []string{generatedRouteHostname(worker.GetNamespace(), worker.GetName(), defaultRouteDomain)}
	}
	seen := make(map[string]struct{}, len(worker.Spec.Route.Hostnames))
	out := make([]string, 0, len(worker.Spec.Route.Hostnames))
	for _, h := range worker.Spec.Route.Hostnames {
		if h == "" {
			continue
		}
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	return out
}

// RegisterIndexes registers all Worker field indexes. It must run before the
// cache starts. The optional defaultRouteDomain argument preserves signature
// compatibility with existing test callers.
func RegisterIndexes(ctx context.Context, mgr ctrl.Manager, defaultRouteDomain ...string) error {
	var domain string
	if len(defaultRouteDomain) > 0 {
		domain = defaultRouteDomain[0]
	}
	indexer := mgr.GetFieldIndexer()
	if err := indexer.IndexField(ctx, &v1alpha1.Worker{}, StoreIndex, func(obj ctrlclient.Object) []string {
		worker := obj.(*v1alpha1.Worker)
		if worker.Status.StoreName == nil || *worker.Status.StoreName == "" {
			return nil
		}
		return []string{*worker.Status.StoreName}
	}); err != nil {
		return err
	}
	if err := indexer.IndexField(ctx, &v1alpha1.Worker{}, UnboundIndex, func(obj ctrlclient.Object) []string {
		worker := obj.(*v1alpha1.Worker)
		if worker.Status.StoreName != nil && *worker.Status.StoreName != "" {
			return nil
		}
		return []string{UnboundValue}
	}); err != nil {
		return err
	}
	if err := indexer.IndexField(ctx, &v1alpha1.Worker{}, StoreRefIndex, func(obj ctrlclient.Object) []string {
		worker := obj.(*v1alpha1.Worker)
		if worker.Spec.Storage == nil || worker.Spec.Storage.StoreRef == nil || *worker.Spec.Storage.StoreRef == "" {
			return nil
		}
		return []string{*worker.Spec.Storage.StoreRef}
	}); err != nil {
		return err
	}
	if err := indexer.IndexField(ctx, &v1alpha1.Worker{}, SecretRefIndex, SecretRefIndexKeys); err != nil {
		return err
	}
	if err := indexer.IndexField(ctx, &v1alpha1.Worker{}, ConfigMapRefIndex, ConfigMapRefIndexKeys); err != nil {
		return err
	}
	return indexer.IndexField(ctx, &v1alpha1.Worker{}, RouteHostIndex, func(obj ctrlclient.Object) []string {
		return workerRouteIndexKeys(obj.(*v1alpha1.Worker), domain)
	})
}
