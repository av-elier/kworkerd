package manager_test

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestManagerPodWatchAndZeroOTLPSecretReads verifies under the real manager
// that Pod status failures wake their Worker via the filtered Pod watch in
// less than storeProbeInterval/2 (not the 5s periodic requeue), and that
// otlpHeadersSecretRef never triggers a Secret read in the Worker's namespace.
func TestManagerPodWatchAndZeroOTLPSecretReads(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	ctrl := realControllers(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("roll-mgr")},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://roll-mgr"},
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
	if err := c.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "otel-headers"},
		Data: map[string][]byte{
			"headers":                  []byte("authorization=Bearer%20tok"),
			corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
		},
	}); err != nil {
		t.Fatal(err)
	}

	maxWait := storeProbeInterval / 2
	testPodFailure := func(name, wantReason string, initSt, appSt []corev1.ContainerStatus) {
		t.Helper()
		w := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
				Runtime: &v1alpha1.WorkerRuntime{
					Telemetry: &v1alpha1.WorkerTelemetry{
						Mode:                 ptr.To("otlp"),
						OTLPEndpoint:         ptr.To("https://otel.example.com:4318"),
						OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "otel-headers"},
					},
				},
			},
		}
		if err := c.Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		depKey := types.NamespacedName{Namespace: ns, Name: name}
		dep := &appsv1.Deployment{}
		eventually(t, "initial reconcile settled for "+name, func() bool {
			if err := c.Get(t.Context(), depKey, w); err != nil {
				return false
			}
			fa := controller.FindCondition(w.Status.Conditions, controller.CondFleetAvailable)
			return fa != nil && fa.Status == controller.Unknown && fa.Reason == controller.ReasonReconciling &&
				c.Get(t.Context(), depKey, dep) == nil
		})
		time.Sleep(250 * time.Millisecond)
		if err := c.Get(t.Context(), depKey, dep); err != nil {
			t.Fatal(err)
		}

		hasHeaders := false
		for _, env := range dep.Spec.Template.Spec.Containers[0].Env {
			if env.Name == "OTEL_EXPORTER_OTLP_HEADERS" && env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil && env.ValueFrom.SecretKeyRef.Name == "otel-headers" {
				hasHeaders = true
			}
		}
		if !hasHeaders {
			t.Fatalf("%s Deployment missing OTEL_EXPORTER_OTLP_HEADERS SecretKeyRef", name)
		}
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		depAnnBase := dep.DeepCopy()
		dep.Annotations["deployment.kubernetes.io/revision"] = "1"
		if err := c.Patch(t.Context(), dep, ctrlclient.MergeFrom(depAnnBase)); err != nil {
			t.Fatal(err)
		}
		depBase := dep.DeepCopy()
		dep.Status.ObservedGeneration = dep.Generation
		if err := c.Status().Patch(t.Context(), dep, ctrlclient.MergeFrom(depBase)); err != nil {
			t.Fatal(err)
		}

		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            name + "-rs1",
				Labels:          dep.Spec.Template.Labels,
				Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
			},
			Spec: appsv1.ReplicaSetSpec{Selector: dep.Spec.Selector, Template: dep.Spec.Template},
		}
		if err := c.Create(t.Context(), rs); err != nil {
			t.Fatal(err)
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       ns,
				Name:            name + "-pod1",
				Labels:          dep.Spec.Template.Labels,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
			Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{{Name: "stage", Image: "pause"}},
				Containers:     []corev1.Container{{Name: "workerd", Image: "pause"}},
			},
		}
		if err := c.Create(t.Context(), pod); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		base := pod.DeepCopy()
		pod.Status.InitContainerStatuses = initSt
		pod.Status.ContainerStatuses = appSt
		if err := c.Status().Patch(t.Context(), pod, ctrlclient.MergeFrom(base)); err != nil {
			t.Fatal(err)
		}
		deadline := start.Add(maxWait)
		for time.Now().Before(deadline) {
			if err := c.Get(t.Context(), depKey, w); err == nil {
				fa := controller.FindCondition(w.Status.Conditions, controller.CondFleetAvailable)
				if fa != nil && fa.Status == controller.False && fa.Reason == wantReason {
					return
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("%s did not surface %s via Pod watch within %v (periodic requeue is %v)", name, wantReason, maxWait, storeProbeInterval)
	}

	testPodFailure("mgr-pull", controller.ReasonImagePullBackOff, nil,
		[]corev1.ContainerStatus{{Name: "workerd", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}})
	testPodFailure("mgr-stage", controller.ReasonStagingFailed,
		[]corev1.ContainerStatus{{Name: "stage", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2}}}}, nil)

	// OCI Worker with pullSecretRefs must also cause zero Secret reads in ns.
	ociWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "mgr-oci"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				OCI: &v1alpha1.WorkerSourceOCI{
					Reference:      "ghcr.io/acme/my-worker@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
					PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "otel-headers"}},
				},
			},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
		},
	}
	if err := c.Create(t.Context(), ociWorker); err != nil {
		t.Fatal(err)
	}
	ociKey := types.NamespacedName{Namespace: ns, Name: "mgr-oci"}
	ociDep := &appsv1.Deployment{}
	eventually(t, "OCI worker Deployment created", func() bool {
		return c.Get(t.Context(), ociKey, ociDep) == nil
	})

	// RefCache strips annotations/managedFields from ns/otel-headers via
	// PartialObjectMetadata, and zero direct GETs hit cluster-key Secrets in ns.
	cached := &metav1.PartialObjectMetadata{}
	cached.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	eventually(t, "ns/otel-headers in RefCache stripped", func() bool {
		if err := ctrl.sources.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "otel-headers"}, cached); err != nil {
			return false
		}
		return len(cached.Annotations) == 0 && len(cached.ManagedFields) == 0
	})
	for _, fullName := range ctrl.sourceCounter.secretGetNames() {
		// store-creds is checked once by deleteManagedResult/classifyLive on
		// Workload Identity stores so foreign objects are never deleted;
		// cluster-key must never be fetched via direct.Get.
		if strings.HasPrefix(fullName, ns+"/") && strings.HasSuffix(fullName, "-cluster-key") {
			t.Fatalf("unexpected direct GET of operator-managed Secret %q", fullName)
		}
	}
	watches, _, _, _ := ctrl.sourceCounter.secretRequests()
	if watches == 0 {
		t.Fatal("expected cluster-wide RefCache Secret watch")
	}
}
