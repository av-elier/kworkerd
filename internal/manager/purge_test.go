package manager_test

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestManagerJobCacheAndWatch verifies under the real manager that:
//   - third-party Jobs never enter the manager's Job informer cache,
//   - cached purge Jobs keep TypeMeta/ResourceVersion/Labels/OwnerReferences/
//     Status.Conditions while stripping Spec, Annotations, and ManagedFields,
//   - patching JobComplete=True wakes Owns(&batchv1.Job{}) in less than
//     storeProbeInterval/2 (not the periodic requeue) and releases the Worker.
func TestManagerJobCacheAndWatch(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	ctrl := realControllers(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("purge-mgr")},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://purge-mgr"},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cur := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), types.NamespacedName{Name: store.Name}, cur); err == nil {
			cur.Finalizers = nil
			_ = c.Update(context.Background(), cur)
			_ = c.Delete(context.Background(), cur)
		}
	})

	// Third-party Job without kworkerd labels must stay out of the manager cache.
	foreignJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        "third-party-job",
			Annotations: map[string]string{"secret-note": "do-not-cache"},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{
						{Name: "app", Image: "busybox", Env: []corev1.EnvVar{{Name: "TOKEN", Value: "FOREIGN_JOB_CANARY"}}},
					},
				},
			},
		},
	}
	if err := c.Create(t.Context(), foreignJob); err != nil {
		t.Fatal(err)
	}

	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "mgr-purge-w"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"},
			},
			Storage: &v1alpha1.WorkerStorage{
				StoreRef:       ptr.To(store.Name),
				DeletionPolicy: ptr.To("Purge"),
			},
		},
	}
	if err := c.Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	wKey := types.NamespacedName{Namespace: ns, Name: w.Name}
	dep := &appsv1.Deployment{}
	eventually(t, "mgr-purge-w Deployment and PurgeFinalizer ready", func() bool {
		return c.Get(t.Context(), wKey, dep) == nil &&
			c.Get(t.Context(), wKey, w) == nil &&
			controller.HasFinalizer(w, controller.PurgeFinalizer)
	})
	if err := c.Delete(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "mgr-purge-w Deployment scaled to 0", func() bool {
		return c.Get(t.Context(), wKey, dep) == nil &&
			dep.Spec.Replicas != nil && *dep.Spec.Replicas == 0
	})
	depBase := dep.DeepCopy()
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.Replicas = 0
	if err := c.Status().Patch(t.Context(), dep, ctrlclient.MergeFrom(depBase)); err != nil {
		t.Fatal(err)
	}

	jobKey := types.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(w)}
	liveJob := &batchv1.Job{}
	eventually(t, "mgr-purge-w purge Job created", func() bool {
		return c.Get(t.Context(), jobKey, liveJob) == nil
	})
	// Annotate the live Job so we can verify sanitizeCachedJob strips Annotations.
	liveBase := liveJob.DeepCopy()
	if liveJob.Annotations == nil {
		liveJob.Annotations = map[string]string{}
	}
	liveJob.Annotations["kworkerd-test/strip-me"] = "yes"
	if err := c.Patch(t.Context(), liveJob, ctrlclient.MergeFrom(liveBase)); err != nil {
		t.Fatal(err)
	}

	cachedJob := &batchv1.Job{}
	eventually(t, "purge Job present and sanitized in manager cache", func() bool {
		if err := ctrl.counted.Client.Get(t.Context(), jobKey, cachedJob); err != nil {
			return false
		}
		return cachedJob.ResourceVersion == liveJob.ResourceVersion &&
			cachedJob.UID == liveJob.UID &&
			!cachedJob.CreationTimestamp.IsZero() &&
			cachedJob.Kind == "Job" &&
			len(cachedJob.Spec.Template.Spec.Containers) == 0 &&
			len(cachedJob.Annotations) == 0 &&
			len(cachedJob.ManagedFields) == 0 &&
			cachedJob.Labels[controller.ComponentLabel] == controller.ComponentPurge &&
			metav1.GetControllerOf(cachedJob) != nil &&
			metav1.GetControllerOf(cachedJob).UID == w.UID
	})
	if err := ctrl.counted.Client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: foreignJob.Name}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Fatalf("third-party Job entered manager cache: %v", err)
	}
	jobList := &batchv1.JobList{}
	if err := ctrl.counted.List(t.Context(), jobList, ctrlclient.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	for i := range jobList.Items {
		if jobList.Items[i].Name == foreignJob.Name {
			t.Fatalf("third-party Job %s appeared in cached Job list", foreignJob.Name)
		}
	}

	// Patch JobComplete=True and verify prompt wakeup via Owns(&batchv1.Job{}).
	maxWait := storeProbeInterval / 2
	now := metav1.Now()
	statusBase := liveJob.DeepCopy()
	liveJob.Status = batchv1.JobStatus{
		StartTime:      &now,
		CompletionTime: &now,
		Succeeded:      1,
		Conditions: []batchv1.JobCondition{
			{
				Type:               batchv1.JobSuccessCriteriaMet,
				Status:             corev1.ConditionTrue,
				LastProbeTime:      now,
				LastTransitionTime: now,
			},
			{
				Type:               batchv1.JobComplete,
				Status:             corev1.ConditionTrue,
				LastProbeTime:      now,
				LastTransitionTime: now,
			},
		},
	}
	start := time.Now()
	if err := c.Status().Patch(t.Context(), liveJob, ctrlclient.MergeFrom(statusBase)); err != nil {
		t.Fatal(err)
	}
	deadline := start.Add(maxWait)
	for time.Now().Before(deadline) {
		if err := c.Get(t.Context(), wKey, &v1alpha1.Worker{}); apierrors.IsNotFound(err) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("Worker %s was not released via Job watch within %v (periodic requeue is %v)", wKey, maxWait, storeProbeInterval)
}
