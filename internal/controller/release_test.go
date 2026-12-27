package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// TestReleaseDecidesOnTheUncachedList runs the release of a store on
// two clients that hold different states: the cache has not received
// a Worker that the API server holds. The cache alone would let the
// store go; the list without the cache must hold it, for a Worker
// that is pinned and for one that names the store in its storeRef.
// When neither client holds a Worker, the store is released.
func TestReleaseDecidesOnTheUncachedList(t *testing.T) {
	scheme := testScheme(t)
	now := metav1.Now()
	newStore := func() *v1alpha1.ClusterStore {
		return &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: "prod", UID: "store", Finalizers: []string{InUseFinalizer}, DeletionTimestamp: &now},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://release/eu-1"},
		}
	}
	pinnedWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: "tenants", UID: "pinned"},
		Status:     v1alpha1.WorkerStatus{StoreName: ptr.To("prod")},
	}
	namingWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Name: "naming", Namespace: "tenants", UID: "naming"},
		Spec:       v1alpha1.WorkerSpec{Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To("prod")}},
	}
	// client builds a client with the indexes of the controllers around
	// the objects it holds.
	client := func(objects ...ctrlclient.Object) ctrlclient.Client {
		return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
			WithStatusSubresource(&v1alpha1.ClusterStore{}).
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
			}).Build()
	}
	request := reconcile.Request{NamespacedName: types.NamespacedName{Name: "prod"}}
	held := func(t *testing.T, direct ctrlclient.Client) *v1alpha1.ClusterStore {
		t.Helper()
		store := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), request.NamespacedName, store); err != nil {
			t.Fatalf("reading the store: %v", err)
		}
		if !HasFinalizer(store, InUseFinalizer) {
			t.Fatalf("the store was released: %+v", store.ObjectMeta)
		}
		return store
	}

	for _, tc := range []struct {
		name   string
		worker *v1alpha1.Worker
	}{
		{"pinned", pinnedWorker},
		{"storeRef", namingWorker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cached := client(newStore())
			direct := client(newStore(), tc.worker)
			r := NewClusterStoreReconciler(cached, direct, scheme, StoreProbeOptions{})
			if _, err := r.Reconcile(t.Context(), request); err != nil {
				t.Fatalf("the reconcile of a store the cache shows as unreferenced returned %v", err)
			}
			held(t, direct)
			store := &v1alpha1.ClusterStore{}
			// The status is written through the cached client.
			if err := cached.Get(t.Context(), request.NamespacedName, store); err != nil {
				t.Fatal(err)
			}
			if store.Status.WorkerCount == nil || *store.Status.WorkerCount != 1 {
				t.Fatalf("status.workerCount is %v, want 1: the count comes from the list", store.Status.WorkerCount)
			}

			// The API server lost the Worker as well: the store is released.
			if err := direct.Delete(t.Context(), tc.worker); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Reconcile(t.Context(), request); err != nil {
				t.Fatalf("the reconcile of an unreferenced store returned %v", err)
			}
			store = &v1alpha1.ClusterStore{}
			err := direct.Get(t.Context(), request.NamespacedName, store)
			if err == nil && HasFinalizer(store, InUseFinalizer) {
				t.Fatalf("the store keeps its finalizer although nothing references it: %+v", store.ObjectMeta)
			}
		})
	}
}
