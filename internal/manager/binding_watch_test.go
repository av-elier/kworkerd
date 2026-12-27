package manager_test

import (
	"testing"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// The tests of this file run the real controllers with their watches:
// what changes a Worker is an event on another object, and no test
// touches the Worker to bring it back.

func readWorkerStatus(t *testing.T, c ctrlclient.Client, namespace, name string) *v1alpha1.Worker {
	t.Helper()
	worker := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: namespace, Name: name}, worker); err != nil {
		t.Fatal(err)
	}
	return worker
}

func readStore(t *testing.T, c ctrlclient.Client, name string) *v1alpha1.ClusterStore {
	t.Helper()
	store := &v1alpha1.ClusterStore{}
	if err := c.Get(t.Context(), types.NamespacedName{Name: name}, store); err != nil {
		t.Fatal(err)
	}
	return store
}

// storeReadyReason returns the reason of the StoreReady condition of a
// Worker, or an empty string while the Worker has none.
func storeReadyReason(t *testing.T, c ctrlclient.Client, namespace, name string) string {
	ready := condition(readWorkerStatus(t, c, namespace, name).Status.Conditions, controller.CondStoreReady)
	if ready == nil {
		return ""
	}
	return ready.Reason
}

// pinnedTo wants a Worker pinned to the store, with the prefix that the
// store gives.
func pinnedTo(namespace, name string, store *v1alpha1.ClusterStore) func(*v1alpha1.Worker) bool {
	prefix := controller.BucketPrefix(store.Spec.Bucket, namespace, name)
	return func(worker *v1alpha1.Worker) bool {
		return worker.Status.StoreName != nil && *worker.Status.StoreName == store.Name &&
			worker.Status.BucketPrefix != nil && *worker.Status.BucketPrefix == prefix
	}
}

func storeReason(t *testing.T, c ctrlclient.Client, name string) *v1alpha1.Condition {
	return condition(readStore(t, c, name).Status.Conditions, controller.CondReady)
}

// labelNamespace sets the labels of a namespace through the dynamic
// client of the control plane.
func labelNamespace(t *testing.T, h *envtest.Harness, namespace string, labels map[string]string) {
	t.Helper()
	resource := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"})
	object, err := resource.Get(t.Context(), namespace, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	object.SetLabels(labels)
	if _, err := resource.Update(t.Context(), object, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestUnboundWorkerBindsWhenADefaultAppears(t *testing.T) {
	h := controlPlane(t)
	realControllers(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	worker := newWorker(t, c, ns, "by-default", nil)
	eventually(t, "the Worker to be unbound", func() bool {
		return storeReadyReason(t, c, ns, worker.Name) == controller.ReasonNoDefaultStore
	})

	store := newStore(t, c, ns, func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) })
	eventually(t, "the Worker to bind to the default", func() bool {
		return pinnedTo(ns, worker.Name, store)(readWorkerStatus(t, c, ns, worker.Name))
	})
	eventually(t, "the store to hold the finalizer and to count the Worker", func() bool {
		store := readStore(t, c, store.Name)
		return controller.HasFinalizer(store, controller.InUseFinalizer) && store.Status.WorkerCount != nil && *store.Status.WorkerCount == 1
	})
}

func TestWorkerBindsWhenItsNamespaceIsAdmitted(t *testing.T) {
	h := controlPlane(t)
	realControllers(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	store := newStore(t, c, ns, func(store *v1alpha1.ClusterStore) {
		store.Spec.AllowedNamespaces = &v1alpha1.AllowedNamespaces{
			From:     ptr.To("Selector"),
			Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"kworkerd.io/enabled": "true"}},
		}
	})
	worker := newWorker(t, c, ns, "tenant", &store.Name)
	eventually(t, "the Worker to be refused by the namespace", func() bool {
		return storeReadyReason(t, c, ns, worker.Name) == controller.ReasonNamespaceNotAllowed
	})

	labelNamespace(t, h, ns, map[string]string{"kworkerd.io/enabled": "true"})
	eventually(t, "the Worker to bind once the namespace is labelled", func() bool {
		return pinnedTo(ns, worker.Name, store)(readWorkerStatus(t, c, ns, worker.Name))
	})
}

func TestRevocationKeepsThePinAndTheSpec(t *testing.T) {
	h := controlPlane(t)
	realControllers(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	store := newStore(t, c, ns, nil)
	worker := newWorker(t, c, ns, "revoked", &store.Name)
	eventually(t, "the Worker to bind", func() bool {
		return pinnedTo(ns, worker.Name, store)(readWorkerStatus(t, c, ns, worker.Name))
	})
	spec := readWorkerStatus(t, c, ns, worker.Name).Spec.DeepCopy()

	// The store stops admitting the namespace.
	current := readStore(t, c, store.Name)
	current.Spec.AllowedNamespaces = &v1alpha1.AllowedNamespaces{
		From:     ptr.To("Selector"),
		Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"kworkerd.io/enabled": "true"}},
	}
	if err := c.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the Worker to be revoked", func() bool {
		return storeReadyReason(t, c, ns, worker.Name) == controller.ReasonNamespaceNotAllowed
	})
	w := readWorkerStatus(t, c, ns, worker.Name)
	if w.Status.StoreName == nil || *w.Status.StoreName != store.Name || w.Status.BucketPrefix == nil {
		t.Fatalf("the revocation moved the pin: %v %v", w.Status.StoreName, w.Status.BucketPrefix)
	}
	if !apiequality.Semantic.DeepEqual(*spec, w.Spec) {
		t.Fatalf("the revocation changed the spec of the Worker")
	}
}

func TestStoreGoesAfterItsLastWorker(t *testing.T) {
	h := controlPlane(t)
	realControllers(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	store := newStore(t, c, ns, nil)
	worker := newWorker(t, c, ns, "bound", &store.Name)
	eventually(t, "the Worker to bind", func() bool {
		return pinnedTo(ns, worker.Name, store)(readWorkerStatus(t, c, ns, worker.Name))
	})

	// The store is asked to go while its Worker exists: it is held.
	if err := c.Delete(t.Context(), readStore(t, c, store.Name)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the held store to say so", func() bool {
		ready := storeReason(t, c, store.Name)
		return ready != nil && ready.Reason == controller.ReasonStoreTerminating
	})
	// The last Worker goes: the controller lists the Workers without
	// the cache, finds none, and the store is removed.
	if err := c.Delete(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the store to go after its last Worker", func() bool {
		return apierrors.IsNotFound(c.Get(t.Context(), types.NamespacedName{Name: store.Name}, &v1alpha1.ClusterStore{}))
	})
}
