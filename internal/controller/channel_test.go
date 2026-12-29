package controller

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
)

var (
	stableImage = "docker.io/cloudflare/workerd@sha256:" + strings.Repeat("a", 64)
	canaryImage = "docker.io/cloudflare/workerd@sha256:" + strings.Repeat("c", 64)
)

func channelWorker(channel *string) *v1alpha1.Worker {
	worker := baseWorkerForDeployment()
	worker.Spec.Runtime = &v1alpha1.WorkerRuntime{Channel: channel}
	return worker
}

// TestResolveWorkerdImage pins the channel resolution: stable by default,
// the zero-config fallback of an empty channels map, a lookup hit, and a
// lookup miss that fails closed.
func TestResolveWorkerdImage(t *testing.T) {
	zeroConfig := RuntimeOptions{WorkerdImage: stableImage}
	withChannels := RuntimeOptions{
		WorkerdImage:         stableImage,
		WorkerdImageChannels: map[string]string{"stable": stableImage, "canary": canaryImage},
	}
	cases := []struct {
		name        string
		worker      *v1alpha1.Worker
		opts        RuntimeOptions
		wantImage   string
		wantChannel string
		wantOK      bool
	}{
		{"nil runtime is stable", channelWorker(nil), zeroConfig, stableImage, "stable", true},
		{"empty channel is stable", channelWorker(ptr.To("")), zeroConfig, stableImage, "stable", true},
		{"stable channel zero-config", channelWorker(ptr.To("stable")), zeroConfig, stableImage, "stable", true},
		{"unknown channel zero-config fails", channelWorker(ptr.To("canary")), zeroConfig, "", "canary", false},
		{"stable channel looked up", channelWorker(nil), withChannels, stableImage, "stable", true},
		{"canary channel looked up", channelWorker(ptr.To("canary")), withChannels, canaryImage, "canary", true},
		{"undefined channel fails closed", channelWorker(ptr.To("beta")), withChannels, "", "beta", false},
	}
	for _, tc := range cases {
		image, channel, ok := resolveWorkerdImage(tc.worker, tc.opts)
		if image != tc.wantImage || channel != tc.wantChannel || ok != tc.wantOK {
			t.Errorf("%s: resolveWorkerdImage = (%q, %q, %v), want (%q, %q, %v)",
				tc.name, image, channel, ok, tc.wantImage, tc.wantChannel, tc.wantOK)
		}
	}
}

// TestChannelRolloutIsolatesDigestAndImage pins that two channels resolve
// to different images, that the reconciled digest moves with the image, and
// that the shallow copy of the runtime options never mutates the shared
// options of the reconciler.
func TestChannelRolloutIsolatesDigestAndImage(t *testing.T) {
	key, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	holder := &hmackey.Holder{}
	holder.Set(key)
	worker := channelWorker(ptr.To("canary"))
	base := RuntimeOptions{WorkerdImage: stableImage, StagerImage: testRuntime.StagerImage}

	// The shallow copy the reconciler makes per reconcile.
	workerOpts := base
	resolved, channel, ok := resolveWorkerdImage(worker, RuntimeOptions{
		WorkerdImage:         stableImage,
		WorkerdImageChannels: map[string]string{"stable": stableImage, "canary": canaryImage},
	})
	if !ok || channel != "canary" {
		t.Fatalf("resolveWorkerdImage = (%q, %q, %v), want the canary channel", resolved, channel, ok)
	}
	workerOpts.WorkerdImage = resolved
	if base.WorkerdImage != stableImage {
		t.Fatalf("the shared runtime options were mutated: %q", base.WorkerdImage)
	}
	if workerOpts.WorkerdImage != canaryImage {
		t.Fatalf("the copy holds %q, want the canary image", workerOpts.WorkerdImage)
	}

	digestStable, err := computeReconciledDigest(holder, worker, base, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	digestCanary, err := computeReconciledDigest(holder, worker, workerOpts, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if digestStable == digestCanary {
		t.Error("the reconciled digest does not move with the channel image")
	}
	digestCanaryAgain, err := computeReconciledDigest(holder, worker, workerOpts, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if digestCanary != digestCanaryAgain {
		t.Error("the reconciled digest of one channel is not stable")
	}

	// The Deployment of each channel carries its own image.
	store := namedStore("store-a", nil)
	for _, tc := range []struct {
		name  string
		opts  RuntimeOptions
		image string
	}{
		{"stable", base, stableImage},
		{"canary", workerOpts, canaryImage},
	} {
		dep, err := BuildDeployment(worker, store, "s3://store-a/eu-1/prod/payments/", projectedSources{valid: true}, tc.opts, resolvedResources{}, "digest", deploymentTestScheme(t))
		if err != nil {
			t.Fatalf("%s: BuildDeployment: %v", tc.name, err)
		}
		found := false
		for _, container := range dep.Spec.Template.Spec.Containers {
			if container.Name == WorkerdContainerName {
				found = true
				if container.Image != tc.image {
					t.Errorf("%s: workerd image = %q, want %q", tc.name, container.Image, tc.image)
				}
			}
		}
		if !found {
			t.Errorf("%s: no workerd container in the Deployment", tc.name)
		}
	}
}

// readyStore returns a store whose status holds a True Ready condition, so
// a Worker bound to it reaches the fleet reconciliation.
func readyStore(name string) *v1alpha1.ClusterStore {
	return namedStore(name, func(store *v1alpha1.ClusterStore) {
		store.Status.Conditions = []v1alpha1.Condition{
			{Type: CondBucketReachable, Status: True, LastTransitionTime: FormatTime(clock())},
			{Type: CondReady, Status: True, LastTransitionTime: FormatTime(clock())},
		}
	})
}

// TestRuntimeChannelNotFoundFailsClosed reconciles a bound Worker whose
// spec.runtime.channel is not defined in --workerd-image-channels and pins
// the fail-closed outcome: InputsReady and Ready are False with
// RuntimeChannelNotFound naming the channel, the reconcile never requeues
// on a timer, and no Deployment is created.
func TestRuntimeChannelNotFoundFailsClosed(t *testing.T) {
	worker := unboundWorker("tenants", "wk-channel")
	worker.Spec.Source = v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}}
	worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To("store-a")}
	worker.Spec.Runtime = &v1alpha1.WorkerRuntime{Channel: ptr.To("canary")}
	c := indexedBuilder(t, namespaceWithLabels("tenants", nil), readyStore("store-a"), worker).Build()
	r := NewWorkerReconciler(c, c, nil, ProjectionOptions{CredentialsNamespace: "kworkerd-system"}, RuntimeOptions{
		WorkerdImage:         stableImage,
		StagerImage:          testRuntime.StagerImage,
		WorkerdImageChannels: map[string]string{"stable": stableImage},
	})
	key := ctrlclient.ObjectKeyFromObject(worker)
	result, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: key})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %s, want 0 (the Worker comes back on a watch)", result.RequeueAfter)
	}
	stored := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), key, stored); err != nil {
		t.Fatal(err)
	}
	ready := FindCondition(stored.Status.Conditions, CondReady)
	if ready == nil || ready.Status != False || ready.Reason != ReasonRuntimeChannelNotFound {
		t.Errorf("Ready = %+v, want False/%s", ready, ReasonRuntimeChannelNotFound)
	}
	inputs := FindCondition(stored.Status.Conditions, CondInputsReady)
	if inputs == nil || inputs.Status != False || inputs.Reason != ReasonRuntimeChannelNotFound {
		t.Errorf("InputsReady = %+v, want False/%s", inputs, ReasonRuntimeChannelNotFound)
	}
	if ready != nil && !strings.Contains(ready.Message, "canary") {
		t.Errorf("the message %q does not name the unknown channel", ready.Message)
	}
	// Fail-closed: no Deployment was created.
	dep := &appsv1.Deployment{}
	if err := c.Get(t.Context(), key, dep); err == nil {
		t.Error("a Deployment was created for an undefined channel")
	}
}

// TestRuntimeChannelNotFoundScalesDownSuspended pins that a suspended
// Worker (replicas: 0) with an undefined channel still scales its managed
// Deployment to zero on the fail-closed path.
func TestRuntimeChannelNotFoundScalesDownSuspended(t *testing.T) {
	worker := unboundWorker("tenants", "wk-suspended")
	worker.Spec.Source = v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}}
	worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To("store-a")}
	worker.Spec.Runtime = &v1alpha1.WorkerRuntime{Channel: ptr.To("canary"), Replicas: ptr.To(int32(0))}
	worker.Status.StoreName = ptr.To("store-a")
	// The managed fleet that runs while the channel is undefined: the
	// cluster key Secret and the Deployment, both controlled by the Worker.
	key := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: ClusterKeyName(worker), UID: types.UID("uid-key")}}
	SetManagedLabels(key, worker, ComponentClusterKey)
	key.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(worker, v1alpha1.GroupVersion.WithKind("Worker"))}
	replicas := int32(2)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenants", Name: "wk-suspended", UID: types.UID("uid-dep")},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
	}
	SetManagedLabels(dep, worker, ComponentDeployment)
	dep.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(worker, v1alpha1.GroupVersion.WithKind("Worker"))}
	c := indexedBuilder(t, namespaceWithLabels("tenants", nil), readyStore("store-a"), worker, key, dep).Build()
	r := NewWorkerReconciler(c, c, nil, ProjectionOptions{CredentialsNamespace: "kworkerd-system"}, RuntimeOptions{
		WorkerdImage:         stableImage,
		StagerImage:          testRuntime.StagerImage,
		WorkerdImageChannels: map[string]string{"stable": stableImage},
	})
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(worker)}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	stored := &appsv1.Deployment{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(dep), stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Replicas == nil || *stored.Spec.Replicas != 0 {
		t.Errorf("the suspended Deployment holds replicas %v, want 0", stored.Spec.Replicas)
	}
	storedWorker := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), storedWorker); err != nil {
		t.Fatal(err)
	}
	ready := FindCondition(storedWorker.Status.Conditions, CondReady)
	if ready == nil || ready.Reason != ReasonRuntimeChannelNotFound {
		t.Errorf("Ready = %+v, want the reason %s", ready, ReasonRuntimeChannelNotFound)
	}
}
