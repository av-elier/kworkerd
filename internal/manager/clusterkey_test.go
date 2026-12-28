package manager_test

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestManagerClusterKeyRequeueAndNoLeak verifies on a Workload Identity
// ClusterStore (no credential projections) that the real controller creates
// <name>-cluster-key, detects its deletion via the owned-Secret RefCache
// watch (no 60s poll), never regenerates it, never reads a Secret by name in
// the Worker's namespace, and never logs the key value.
func TestManagerClusterKeyRequeueAndNoLeak(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	ctrl := realControllers(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("wi-ck")},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://wi-ck"},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), types.NamespacedName{Name: store.Name}, current); err != nil {
			return
		}
		if len(current.Finalizers) > 0 {
			current.Finalizers = nil
			_ = c.Update(context.Background(), current)
		}
		_ = c.Delete(context.Background(), current)
	})

	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wi-ck"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
		},
	}
	if err := c.Create(t.Context(), worker); err != nil {
		t.Fatal(err)
	}

	keySecret := &corev1.Secret{}
	eventually(t, "the cluster key Secret and ClusterKeyReady=True", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(worker)}, keySecret); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, worker); err != nil {
			return false
		}
		cond := controller.FindCondition(worker.Status.Conditions, controller.CondClusterKeyReady)
		return cond != nil && cond.Status == controller.True
	})
	hexKey := string(keySecret.Data[controller.ClusterKeyEntry])
	if len(hexKey) != controller.ClusterKeyBytes*2 {
		t.Fatalf("cluster key length = %d, want %d", len(hexKey), controller.ClusterKeyBytes*2)
	}

	// Delete the cluster key with no change to the Worker or store: the
	// requeue must detect it automatically within the test timeout (15s,
	// well over 2 * storeProbeInterval) and never regenerate it.
	if err := c.Delete(t.Context(), keySecret); err != nil {
		t.Fatal(err)
	}
	eventually(t, "ClusterKeyReady=False/ClusterKeyMissing via requeue", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, worker); err != nil {
			return false
		}
		cond := controller.FindCondition(worker.Status.Conditions, controller.CondClusterKeyReady)
		ready := controller.FindCondition(worker.Status.Conditions, controller.CondReady)
		return cond != nil && cond.Status == controller.False && cond.Reason == controller.ReasonClusterKeyMissing &&
			ready != nil && ready.Status == controller.False && ready.Reason == controller.ReasonClusterKeyMissing
	})
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(worker)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("cluster key was regenerated: %v", err)
	}
	wantKey := ns + "/" + controller.ClusterKeyName(worker)
	for _, fullName := range ctrl.sourceCounter.secretGetNames() {
		if fullName == wantKey {
			t.Fatalf("a get on Secrets read cluster key %q", wantKey)
		}
	}
	watches, _, _, _ := ctrl.sourceCounter.secretRequests()
	if watches == 0 {
		t.Fatal("expected cluster-wide RefCache Secret watch to be active")
	}
	if strings.Contains(ctrl.logs.String(), hexKey) {
		t.Fatal("cluster key value appeared in manager logs")
	}
}
