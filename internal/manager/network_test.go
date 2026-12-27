package manager_test

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestManagerNetworkOwnsSelfHealing verifies under the real manager that
// deleting a managed Service, NetworkPolicy, or PodDisruptionBudget triggers
// recreation via Owns in less than half of storeProbeInterval (so the periodic
// 5s requeue cannot mask a missing Owns registration).
func TestManagerNetworkOwnsSelfHealing(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	realControllers(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("net-mgr")},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://net-mgr"},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), types.NamespacedName{Name: store.Name}, current); err == nil {
			current.Finalizers = nil
			_ = c.Update(context.Background(), current)
			_ = c.Delete(context.Background(), current)
		}
	})
	// Use a dedicated fresh Worker per child so each delete runs right after
	// that Worker's initial reconcile (<100ms into the 5s requeue window),
	// ensuring the 5s periodic requeue can never mask a missing Owns watch.
	maxWait := storeProbeInterval / 2
	testOwn := func(name string, deleteAndCheck func(w *v1alpha1.Worker) (func() error, func() bool)) {
		t.Helper()
		w := newWorker(t, c, ns, name, &store.Name)
		// Wait until the initial reconcile has finished writing FleetAvailable
		// and all initial Owns events have settled (well inside the 5s window).
		eventually(t, "initial reconcile settled for "+name, func() bool {
			if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, w); err != nil {
				return false
			}
			fa := controller.FindCondition(w.Status.Conditions, controller.CondFleetAvailable)
			return fa != nil && fa.Status == controller.Unknown && fa.Reason == controller.ReasonReconciling
		})
		time.Sleep(250 * time.Millisecond)
		delFn, checkFn := deleteAndCheck(w)
		start := time.Now()
		if err := delFn(); err != nil {
			t.Fatal(err)
		}
		deadline := start.Add(maxWait)
		for time.Now().Before(deadline) {
			if checkFn() {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("%s was not recreated via Owns within %v (periodic requeue is %v)", name, maxWait, storeProbeInterval)
	}

	testOwn("mgr-svc", func(w *v1alpha1.Worker) (func() error, func() bool) {
		key := types.NamespacedName{Namespace: ns, Name: w.Name}
		svc := &corev1.Service{}
		eventually(t, "Service created", func() bool { return c.Get(t.Context(), key, svc) == nil })
		uid := svc.UID
		return func() error { return c.Delete(t.Context(), svc) },
			func() bool { return c.Get(t.Context(), key, svc) == nil && svc.UID != uid }
	})

	testOwn("mgr-np", func(w *v1alpha1.Worker) (func() error, func() bool) {
		key := types.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(w)}
		np := &netv1.NetworkPolicy{}
		eventually(t, "NetworkPolicy created", func() bool { return c.Get(t.Context(), key, np) == nil })
		uid := np.UID
		return func() error { return c.Delete(t.Context(), np) },
			func() bool { return c.Get(t.Context(), key, np) == nil && np.UID != uid }
	})

	testOwn("mgr-pdb", func(w *v1alpha1.Worker) (func() error, func() bool) {
		key := types.NamespacedName{Namespace: ns, Name: w.Name}
		pdb := &policyv1.PodDisruptionBudget{}
		eventually(t, "PodDisruptionBudget created", func() bool { return c.Get(t.Context(), key, pdb) == nil })
		uid := pdb.UID
		return func() error { return c.Delete(t.Context(), pdb) },
			func() bool { return c.Get(t.Context(), key, pdb) == nil && pdb.UID != uid }
	})
}
