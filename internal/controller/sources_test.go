package controller

import (
	"errors"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// sourceStore returns a store whose sources, in the namespace of the
// credentials, are named by secret and bundle (empty for none).
func sourceStore(name, secret, bundle string) *v1alpha1.ClusterStore {
	store := namedStore(name, func(store *v1alpha1.ClusterStore) {
		if secret != "" {
			store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: secret, Namespace: probeNamespace}
		}
		if bundle != "" {
			store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: bundle, Namespace: probeNamespace}
		}
	})
	store.UID = types.UID("uid-" + name)
	return store
}

func TestSourceEventsAreMapped(t *testing.T) {
	first := sourceStore("first", "source", "ca")
	second := sourceStore("second", "source", "")
	other := sourceStore("other", "another-source", "ca")
	plain := sourceStore("plain", "", "")
	pinned := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "pinned"},
		Status: v1alpha1.WorkerStatus{StoreName: &first.Name}}
	naming := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "naming"},
		Spec: v1alpha1.WorkerSpec{Storage: &v1alpha1.WorkerStorage{StoreRef: &second.Name}}}
	elsewhere := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "elsewhere", Name: "pinned"},
		Status: v1alpha1.WorkerStatus{StoreName: &other.Name}}
	reader := indexedBuilder(t, first, second, other, plain, pinned, naming, elsewhere).Build()

	source := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: probeNamespace, Name: "source"}}
	names := []string{}
	for _, request := range sourceToStores(reader)(t.Context(), source) {
		names = append(names, request.Name)
	}
	sort.Strings(names)
	if got, want := strings.Join(names, ","), "first,second"; got != want {
		t.Fatalf("the event on the Secret reaches %q, want %q", got, want)
	}
	got := sourceToWorkers(reader)(t.Context(), source)
	keys := []string{}
	for _, request := range got {
		keys = append(keys, request.Namespace+"/"+request.Name)
	}
	if strings.Join(keys, ",") != "tenants/pinned,tenants/naming" {
		t.Fatalf("the event on the Secret reaches %v, want the Worker pinned to first and the Worker that names second", keys)
	}
	// A Secret of another namespace, one no store names, and a ConfigMap
	// no store names reach nothing.
	for _, unknown := range []ctrlclient.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "source"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: probeNamespace, Name: "unknown"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: probeNamespace, Name: "source"}},
		&v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: "first"}},
	} {
		if got := sourceToStores(reader)(t.Context(), unknown); len(got) != 0 {
			t.Errorf("an event on %T %s/%s reaches %v, want nothing", unknown, unknown.GetNamespace(), unknown.GetName(), got)
		}
	}
	// The ConfigMap of the CA bundle reaches the two stores that name it
	// and the Worker of the one that is not in Workload Identity mode.
	bundle := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: probeNamespace, Name: "ca"}}
	if got := sourceToStores(reader)(t.Context(), bundle); len(got) != 2 {
		t.Fatalf("the event on the ConfigMap reaches %v, want first and other", got)
	}
	// The Worker of the other namespace: it is pinned to other, and the
	// ConfigMap is the bundle of other.
	if got := sourceToWorkers(reader)(t.Context(), bundle); len(got) != 2 {
		t.Fatalf("the event on the ConfigMap reaches %v, want the Worker of first and the Worker of other", got)
	}
}

func TestStripValues(t *testing.T) {
	mf := []metav1.ManagedFieldsEntry{{Manager: "kubectl"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "n", ResourceVersion: "7",
		ManagedFields: mf,
		Annotations:   map[string]string{"kubectl.kubernetes.io/last-applied-configuration": `{"data":{"k":"dg=="}}`}},
		Data: map[string][]byte{"k": []byte("v")}, StringData: map[string]string{"k": "v"}}
	stripped, err := stripValues(secret)
	if err != nil {
		t.Fatal(err)
	}
	cached := stripped.(*corev1.Secret)
	if len(cached.Data) != 0 || len(cached.StringData) != 0 || len(cached.Annotations) != 0 || len(cached.ManagedFields) != 0 || cached.Name != "s" || cached.ResourceVersion != "7" {
		t.Fatalf("the cached Secret is %+v, want no value/annotations/managedFields and name/version kept", cached)
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		ManagedFields: mf,
		Annotations:   map[string]string{"kubectl.kubernetes.io/last-applied-configuration": `{"data":{"k":"v"}}`}},
		Data: map[string]string{"k": "v"}, BinaryData: map[string][]byte{"b": []byte("v")}}
	cachedMap := (func() *corev1.ConfigMap {
		object, _ := stripValues(configMap)
		return object.(*corev1.ConfigMap)
	})()
	if len(cachedMap.Data) != 0 || len(cachedMap.BinaryData) != 0 || len(cachedMap.Annotations) != 0 || len(cachedMap.ManagedFields) != 0 {
		t.Fatalf("the cached ConfigMap is %+v, want no value/annotations/managedFields", cachedMap)
	}
	partial := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{
		Name: "p", Namespace: "n", ResourceVersion: "9",
		ManagedFields: mf,
		Annotations:   map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "secret"},
	}}
	strippedPartial, _ := stripValues(partial)
	cp := strippedPartial.(*metav1.PartialObjectMetadata)
	if len(cp.Annotations) != 0 || len(cp.ManagedFields) != 0 || cp.Name != "p" || cp.ResourceVersion != "9" {
		t.Fatalf("the cached PartialObjectMetadata is %+v, want annotations/managedFields stripped", cp)
	}
	other := &v1alpha1.Worker{}
	if object, _ := stripValues(other); object != other {
		t.Fatal("an object of another kind is changed")
	}
}

func TestRefChangedPredicateAndMapping(t *testing.T) {
	pred := refChangedPredicate()
	oldS := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "t", UID: "u1", ResourceVersion: "1"}}
	sameS := oldS.DeepCopy()
	rvS := oldS.DeepCopy()
	rvS.ResourceVersion = "2"
	uidS := oldS.DeepCopy()
	uidS.UID = "u2"
	if pred.Update(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: oldS, ObjectNew: sameS}) {
		t.Fatal("resync no-op update should be filtered")
	}
	if !pred.Update(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: oldS, ObjectNew: rvS}) {
		t.Fatal("RV change must pass")
	}
	if !pred.Update(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: oldS, ObjectNew: uidS}) {
		t.Fatal("UID change must pass")
	}
	if !pred.Update(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: nil, ObjectNew: sameS}) ||
		!pred.Update(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: oldS, ObjectNew: nil}) {
		t.Fatal("nil ObjectOld/ObjectNew must pass safely")
	}

	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "wk", UID: "wuid"},
		Spec: v1alpha1.WorkerSpec{
			Env: &v1alpha1.WorkerEnv{
				SecretRefs:    []v1alpha1.SecretKeyRef{{Name: "ref-sec"}},
				ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "ref-cm"}},
			},
		},
	}
	reader := indexedBuilder(t, w).Build()
	secReqs := refOrSourceToWorkers(reader)(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "ref-sec"}})
	if len(secReqs) != 1 || secReqs[0].Namespace != "tenants" || secReqs[0].Name != "wk" {
		t.Fatalf("secret ref mapping = %+v", secReqs)
	}
	cmReqs := refOrSourceToWorkers(reader)(t.Context(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "ref-cm"}})
	if len(cmReqs) != 1 || cmReqs[0].Name != "wk" {
		t.Fatalf("cm ref mapping = %+v", cmReqs)
	}
	// Owned ConfigMap (also referenced in configMapRefs) deduplicates to 1 request.
	ownedCM := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Namespace:       "tenants",
		Name:            "ref-cm",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
	}}
	dedupReqs := refOrSourceToWorkers(reader)(t.Context(), ownedCM)
	if len(dedupReqs) != 1 {
		t.Fatalf("expected deduplicated 1 request for owned+referenced ConfigMap, got %+v", dedupReqs)
	}
	// Owned-only ConfigMap (not listed in configMapRefs) maps via controller OwnerReference.
	ownedOnly := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Namespace:       "tenants",
		Name:            "wk-source",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(w, v1alpha1.GroupVersion.WithKind("Worker"))},
	}}
	ownedReqs := refOrSourceToWorkers(reader)(t.Context(), ownedOnly)
	if len(ownedReqs) != 1 || ownedReqs[0].Namespace != "tenants" || ownedReqs[0].Name != "wk" {
		t.Fatalf("expected owned-only ConfigMap to map to tenants/wk, got %+v", ownedReqs)
	}
	// Typed nil Secret must not panic through typedPredicates.
	tp := typedPredicates[*corev1.Secret]([]predicate.TypedPredicate[ctrlclient.Object]{pred})[0]
	var nilSecret *corev1.Secret
	if !tp.Update(event.TypedUpdateEvent[*corev1.Secret]{ObjectOld: nilSecret, ObjectNew: &corev1.Secret{}}) {
		t.Fatal("typed-nil ObjectOld must pass safely without panic")
	}
}

func TestIsImmutableFieldErrorLearnedTheForbiddenAnswer(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "wk-store-creds", errors.New("field is immutable when 'immutable' is set"))
	if !IsImmutableFieldError(forbidden) {
		t.Errorf("the Forbidden answer of an immutable Secret is not recognized: %v", forbidden)
	}
	other := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "s", errors.New("another reason"))
	if IsImmutableFieldError(other) {
		t.Error("another Forbidden answer is taken for an immutable field")
	}
}
