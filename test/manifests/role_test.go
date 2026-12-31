package manifests

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestManagerRunsUnderItsRole runs the real manager with the identity of
// its service account, with only the generated roles bound, and requires
// that it is elected, creates the HMAC key, binds a Worker to its store,
// probes a store whose Secret lives in the namespace of the credentials,
// refuses the credentials named outside that namespace, and lets the
// stores go after their Workers.
func TestManagerRunsUnderItsRole(t *testing.T) {
	h := controlPlane(t)
	installRBAC(t, h)

	config := rest.CopyConfig(h.Config)
	config.Impersonate = rest.ImpersonationConfig{UserName: controllerAccount}
	logs := &syncBuffer{}
	options := manager.DefaultOptions()
	options.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("a", 64)
	options.StagerImage = "ghcr.io/av-elier/kworkerd-stager@sha256:" + strings.Repeat("b", 64)
	options.SystemNamespace = controllerNamespace
	options.LeaderLeaseDuration = 2 * time.Second
	options.LeaderRenewDeadline = 1 * time.Second
	options.LeaderRetryPeriod = 250 * time.Millisecond
	options.MetricsBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	options.HealthProbeBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	// The probe of a store runs against the fake of this test, on http.
	options.StoreProbeInterval = 0
	options.AllowHTTPBucketEndpoints = true
	m, err := manager.New(options, logs)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		direct, err := m.Direct()
		if err != nil {
			return err
		}
		return controller.Register(ctx, mgr, direct, m.Holder(), controller.StoreProbeOptions{
			Interval:             options.StoreProbeInterval,
			CredentialsNamespace: options.CredentialsSecretNamespace,
			AllowHTTP:            options.AllowHTTPBucketEndpoints,
		}, controller.RuntimeOptions{
			WorkerdImage:                options.WorkerdImage,
			StagerImage:                 options.StagerImage,
			SystemNamespace:             options.SystemNamespace,
			DisableManagedNetworkPolicy: options.DisableManagedNetworkPolicy,
			AllowHTTPRegistry:           options.AllowHTTPRegistry,
			AllowHTTPBucketEndpoints:    options.AllowHTTPBucketEndpoints,
		})
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, config) }()
	// stop ends the run and reports how it ended; the cleanup stops it
	// when the test failed before.
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the manager stopped with %v; it logged:\n%s", err, lastLines(logs.String()))
			}
		case <-time.After(20 * time.Second):
			t.Error("the manager did not stop within 20 seconds")
		}
	}
	t.Cleanup(stop)
	waitFor(t, 20*time.Second, "the manager to be elected", func() bool {
		select {
		case <-m.Elected():
			return true
		default:
			return false
		}
	})

	// The Lease and the HMAC key exist in the namespace of the controller.
	// The key is created by the holder after the election, in its own
	// goroutine, so the test waits for it.
	leases := h.Client.Resource(schema.GroupVersionResource{Group: "coordination.k8s.io", Version: "v1", Resource: "leases"}).Namespace(controllerNamespace)
	exists := func(resource dynamic.ResourceInterface, name string) func() bool {
		return func() bool {
			_, err := resource.Get(t.Context(), name, metav1.GetOptions{})
			return err == nil
		}
	}
	waitFor(t, 20*time.Second, "the Lease of the leader election", exists(leases, "kworkerd-controller"))
	secrets := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}).Namespace(controllerNamespace)
	waitFor(t, 20*time.Second, "the HMAC key Secret", exists(secrets, hmackey.SecretName))

	// A Worker and a ClusterStore created by the administrator reach
	// Pending under the role alone: the controller pins the Worker and
	// claims the store.
	ns := h.NewNamespace(t)
	worker := &v1alpha1.Worker{}
	worker.Name = "under-the-role"
	worker.Namespace = ns
	worker.Spec.Source.Inline = &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}
	store := &v1alpha1.ClusterStore{}
	store.Name = "under-the-role"
	store.Spec.Bucket = "s3://under-the-role"
	worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To("under-the-role")}
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	// A Worker and a ClusterStore created by the administrator bind
	// under the role alone: the Worker is pinned, which takes a patch on
	// the status of the Worker, and the store holds the finalizer, which
	// takes the claim, a patch on the main resource of the store.
	pending := func(phase *string) bool { return phase != nil && *phase == controller.PhasePending }
	ready := func(phase *string) bool { return phase != nil && *phase == controller.PhaseReady }
	waitFor(t, 30*time.Second, "the ClusterStore to be Ready", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Name: store.Name}, store); err != nil {
			return false
		}
		return ready(store.Status.Phase)
	})
	waitFor(t, 30*time.Second, "the Worker to be Pending and pinned, and the store claimed", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, worker); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Name: store.Name}, store); err != nil {
			return false
		}
		return pending(worker.Status.Phase) && worker.Status.StoreName != nil && *worker.Status.StoreName == store.Name &&
			controller.HasFinalizer(store, controller.InUseFinalizer)
	})
	// Under the generated role alone, the cluster key Secret, inline source
	// ConfigMap, NetworkPolicy, Service, PDB, and Deployment are created; the
	// Secret is immutable, owned by the Worker with blockOwnerDeletion: true,
	// and cannot be fetched via get.
	clusterKey := &corev1.Secret{}
	sourceCM := &corev1.ConfigMap{}
	np := &netv1.NetworkPolicy{}
	svc := &corev1.Service{}
	pdb := &policyv1.PodDisruptionBudget{}
	dep := &appsv1.Deployment{}
	waitFor(t, 30*time.Second, "the cluster key, source ConfigMap, NetworkPolicy, Service, PDB, Deployment, and ClusterKeyReady=True", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(worker)}, clusterKey); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.SourceConfigMapName(worker)}, sourceCM); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(worker)}, np); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, svc); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, pdb); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, dep); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, worker); err != nil {
			return false
		}
		cond := controller.FindCondition(worker.Status.Conditions, controller.CondClusterKeyReady)
		return cond != nil && cond.Status == controller.True &&
			worker.Status.Selector != nil && *worker.Status.Selector != "" &&
			worker.Status.ServiceName != nil && *worker.Status.ServiceName == worker.Name &&
			worker.Status.ReconciledRevision != nil && worker.Status.ReconciledRevision.SourceDigest != nil && *worker.Status.ReconciledRevision.SourceDigest != ""
	})
	depRV, svcRV, npRV, pdbRV := dep.ResourceVersion, svc.ResourceVersion, np.ResourceVersion, pdb.ResourceVersion
	if clusterKey.Immutable == nil || !*clusterKey.Immutable {
		t.Fatal("cluster key Secret is not immutable")
	}
	hexKey := string(clusterKey.Data[controller.ClusterKeyEntry])
	if len(hexKey) != controller.ClusterKeyBytes*2 || hexKey != strings.ToLower(hexKey) {
		t.Fatalf("cluster key length/case invalid: len=%d", len(hexKey))
	}
	if ref := metav1.GetControllerOf(clusterKey); ref == nil || ref.UID != worker.UID || ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Fatalf("cluster key OwnerReference = %+v, want Worker UID %s with blockOwnerDeletion=true", ref, worker.UID)
	}
	// Step 6.3 grants cluster-wide get/list/watch on secrets and get on
	// serviceaccounts; update on secrets and list on serviceaccounts remain refused.
	asManager, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := asManager.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}).Namespace(ns).
		Update(t.Context(), &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "nope", "namespace": ns}}}, metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("an update of Secrets as the manager answered %v, want Forbidden", err)
	}
	if _, err := asManager.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "serviceaccounts"}).Namespace(ns).
		List(t.Context(), metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("a list of ServiceAccounts as the manager answered %v, want Forbidden", err)
	}
	// Deleting the cluster key is detected on the next reconcile (triggered
	// by a label bump since StoreProbeInterval=0) and never regenerated.
	if err := c.Delete(t.Context(), clusterKey); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, worker); err != nil {
		t.Fatal(err)
	}
	patch := ctrlclient.MergeFrom(worker.DeepCopy())
	if worker.Labels == nil {
		worker.Labels = map[string]string{}
	}
	worker.Labels["trigger-reconcile"] = "1"
	if err := c.Patch(t.Context(), worker, patch); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "ClusterKeyReady=False/ClusterKeyMissing under the role", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, worker); err != nil {
			return false
		}
		cond := controller.FindCondition(worker.Status.Conditions, controller.CondClusterKeyReady)
		readyCond := controller.FindCondition(worker.Status.Conditions, controller.CondReady)
		return cond != nil && cond.Status == controller.False && cond.Reason == controller.ReasonClusterKeyMissing &&
			readyCond != nil && readyCond.Status == controller.False && readyCond.Reason == controller.ReasonClusterKeyMissing
	})
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(worker)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("cluster key was regenerated under the role: %v", err)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, dep); err != nil || dep.ResourceVersion != depRV {
		t.Fatalf("Deployment changed after cluster key deletion: %v (%s -> %s)", err, depRV, dep.ResourceVersion)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, svc); err != nil || svc.ResourceVersion != svcRV {
		t.Fatalf("Service changed after cluster key deletion: %v (%s -> %s)", err, svcRV, svc.ResourceVersion)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(worker)}, np); err != nil || np.ResourceVersion != npRV {
		t.Fatalf("NetworkPolicy changed after cluster key deletion: %v (%s -> %s)", err, npRV, np.ResourceVersion)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, pdb); err != nil || pdb.ResourceVersion != pdbRV {
		t.Fatalf("PDB changed after cluster key deletion: %v (%s -> %s)", err, pdbRV, pdb.ResourceVersion)
	}

	// Verify RuntimeClass get and PDB delete work under the generated role alone.
	rc := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "role-test-rc"}, Handler: "runc"}
	if err := c.Create(t.Context(), rc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Delete(context.Background(), rc) })
	rcWorker := &v1alpha1.Worker{}
	rcWorker.Name, rcWorker.Namespace = "rc-under-the-role", ns
	rcWorker.Spec.Source.Inline = &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}
	rcWorker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)}
	rcWorker.Spec.Runtime = &v1alpha1.WorkerRuntime{RuntimeClassName: ptr.To(rc.Name)}
	if err := c.Create(t.Context(), rcWorker); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "Deployment, Service, NetworkPolicy, and PDB created for rcWorker under the role", func() bool {
		return c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: rcWorker.Name}, &appsv1.Deployment{}) == nil &&
			c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: rcWorker.Name}, &corev1.Service{}) == nil &&
			c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(rcWorker)}, &netv1.NetworkPolicy{}) == nil &&
			c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: rcWorker.Name}, &policyv1.PodDisruptionBudget{}) == nil
	})
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: rcWorker.Name}, rcWorker); err != nil {
		t.Fatal(err)
	}
	rcPatch := ctrlclient.MergeFrom(rcWorker.DeepCopy())
	rcWorker.Spec.Runtime.Replicas = ptr.To[int32](1)
	if err := c.Patch(t.Context(), rcWorker, rcPatch); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "PDB deleted for rcWorker when scaled 2->1 under the role", func() bool {
		return apierrors.IsNotFound(c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: rcWorker.Name}, &policyv1.PodDisruptionBudget{}))
	})
	if err := c.Delete(t.Context(), rcWorker); err != nil {
		t.Fatal(err)
	}

	// A store with static credentials is probed under the role alone:
	// the controller reads its Secret in kworkerd-system, through the
	// ClusterRole (Step 9.1 #13 removed the redundant kworkerd-system
	// Role), and reaches the bucket. A second store whose Secret is
	// named in another namespace is not probed: the credentials may
	// live in the namespace of the credentials only (code-enforced).
	fake := newS3Fake(t)
	defer fake.Close()
	endpoint := ptr.To(fake.URL)
	secretsInCredentials := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}).Namespace(credentialsNamespace)
	if _, err := secretsInCredentials.Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": "under-the-role"},
		"data": map[string]any{
			"AWS_ACCESS_KEY_ID":     base64.StdEncoding.EncodeToString([]byte("an-access-key")),
			"AWS_SECRET_ACCESS_KEY": base64.StdEncoding.EncodeToString([]byte("a-secret-key")),
		},
	}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	static := func(name, namespace string) *v1alpha1.ClusterStore {
		s := &v1alpha1.ClusterStore{}
		s.Name = name
		s.Spec.Bucket = "s3://" + name
		s.Spec.Endpoint = endpoint
		s.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: "under-the-role", Namespace: namespace}
		if err := c.Create(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	probed := static("probed-under-the-role", credentialsNamespace)
	outside := static("outside-the-credentials", "default")
	conditionOfStore := func(s *v1alpha1.ClusterStore, conditionType string) *v1alpha1.Condition {
		for i := range s.Status.Conditions {
			if s.Status.Conditions[i].Type == conditionType {
				return &s.Status.Conditions[i]
			}
		}
		return nil
	}
	waitFor(t, 30*time.Second, "the static store to report BucketReachable", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Name: probed.Name}, probed); err != nil {
			return false
		}
		reachable := conditionOfStore(probed, controller.CondBucketReachable)
		return reachable != nil && reachable.Status == controller.True && ready(probed.Status.Phase)
	})
	if got := fake.requests(); got == 0 {
		t.Errorf("the probe made no request to the bucket")
	} else {
		t.Logf("the probe made %d requests to the bucket under the role", got)
	}
	waitFor(t, 30*time.Second, "the store whose Secret is outside the namespace to be Degraded", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Name: outside.Name}, outside); err != nil {
			return false
		}
		reachable := conditionOfStore(outside, controller.CondBucketReachable)
		return reachable != nil && reachable.Status == controller.Unknown && reachable.Reason == controller.ReasonCredentialsInvalid &&
			outside.Status.Phase != nil && *outside.Status.Phase == controller.PhaseDegraded
	})
	// A Worker of the static store gets the projection of its
	// credentials under the role alone: the Secret is written in the
	// namespace of the Worker, with create and patch and no read.
	projected := &v1alpha1.Worker{}
	projected.Name, projected.Namespace = "projected-under-the-role", ns
	projected.Spec.Source.Inline = &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}
	projected.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To(probed.Name)}
	if err := c.Create(t.Context(), projected); err != nil {
		t.Fatal(err)
	}
	projection := &corev1.Secret{}
	waitFor(t, 30*time.Second, "the Secret of the credentials of the Worker", func() bool {
		err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: projected.Name + "-store-creds"}, projection)
		return err == nil && string(projection.Data["credentials"]) == "AWS_ACCESS_KEY_ID=an-access-key\nAWS_SECRET_ACCESS_KEY=a-secret-key\n"
	})
	projectedKey := &corev1.Secret{}
	waitFor(t, 30*time.Second, "the cluster key Secret and children of the static-store Worker", func() bool {
		return c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.ClusterKeyName(projected)}, projectedKey) == nil &&
			c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: projected.Name}, &appsv1.Deployment{}) == nil &&
			c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: projected.Name}, &corev1.Service{}) == nil &&
			c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(projected)}, &netv1.NetworkPolicy{}) == nil &&
			c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: projected.Name}, &policyv1.PodDisruptionBudget{}) == nil
	})
	projectedHexKey := string(projectedKey.Data[controller.ClusterKeyEntry])
	// Verify keyless secretsStoreRefs resolves under the generated role alone.
	// Create the Secret BEFORE the Worker because StoreProbeInterval=0 maps to
	// DefaultProjectionInterval=60s (>30s waitFor timeout).
	const ssCanary = "ROLE_TEST_SS_CANARY_VALUE"
	ssSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "role-ss-secret"},
		StringData: map[string]string{"api-token": ssCanary},
	}
	if err := c.Create(t.Context(), ssSecret); err != nil {
		t.Fatal(err)
	}
	ssWorker := &v1alpha1.Worker{}
	ssWorker.Name, ssWorker.Namespace = "ss-under-the-role", ns
	ssWorker.Spec.Source.Inline = &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}
	ssWorker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)}
	ssWorker.Spec.Env = &v1alpha1.WorkerEnv{
		SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: ssSecret.Name}},
	}
	if err := c.Create(t.Context(), ssWorker); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "keyless secretsStoreRefs resolved to API_TOKEN under the role", func() bool {
		ssDep := &appsv1.Deployment{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: ssWorker.Name}, ssDep); err != nil {
			return false
		}
		for _, e := range ssDep.Spec.Template.Spec.Containers[0].Env {
			if e.Name == "API_TOKEN" && e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil &&
				e.ValueFrom.SecretKeyRef.Name == ssSecret.Name && e.ValueFrom.SecretKeyRef.Key == "api-token" {
				return true
			}
		}
		return false
	})
	// Rotating the referenced Secret under the generated role triggers a
	// revision update via the cluster-wide RefCache watch (even with
	// StoreProbeInterval=0).
	ssDep0 := &appsv1.Deployment{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: ssWorker.Name}, ssDep0); err != nil {
		t.Fatal(err)
	}
	ssRev0 := ssDep0.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
	ssPatch := ctrlclient.MergeFrom(ssSecret.DeepCopy())
	ssSecret.StringData = map[string]string{"api-token": ssCanary + "-rotated"}
	if err := c.Patch(t.Context(), ssSecret, ssPatch); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "canary Secret rotation updated Deployment revision under the role", func() bool {
		ssDep := &appsv1.Deployment{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: ssWorker.Name}, ssDep); err != nil {
			return false
		}
		rev := ssDep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
		return rev != "" && rev != ssRev0
	})
	if err := c.Delete(t.Context(), ssWorker); err != nil {
		t.Fatal(err)
	}

	// Missing serviceAccountName reports ReferenceNotFound under the generated
	// role (exercising serviceaccounts get).
	saWorker := &v1alpha1.Worker{}
	saWorker.Name, saWorker.Namespace = "sa-missing-role", ns
	saWorker.Spec.Source.Inline = &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}
	saWorker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)}
	saWorker.Spec.Runtime = &v1alpha1.WorkerRuntime{ServiceAccountName: ptr.To("does-not-exist")}
	if err := c.Create(t.Context(), saWorker); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "missing serviceAccountName reports ReferenceNotFound under the role", func() bool {
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: saWorker.Name}, saWorker); err != nil {
			return false
		}
		ic := controller.FindCondition(saWorker.Status.Conditions, controller.CondInputsReady)
		return ic != nil && ic.Status == controller.False && ic.Reason == controller.ReasonReferenceNotFound
	})
	if err := c.Delete(t.Context(), saWorker); err != nil {
		t.Fatal(err)
	}

	// As the manager: update on Secrets and list on ServiceAccounts are refused;
	// the data of the HMAC key cannot be patched (immutable), while labels can.
	if _, err := asManager.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}).Namespace(ns).
		Update(t.Context(), &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "nope", "namespace": ns}}}, metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("an update of Secrets in the namespace of a Worker, as the manager, answered %v, want Forbidden", err)
	}
	if _, err := asManager.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "serviceaccounts"}).Namespace(ns).
		List(t.Context(), metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("a list of ServiceAccounts in the namespace of a Worker, as the manager, answered %v, want Forbidden", err)
	}
	hmac := asManager.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}).Namespace(controllerNamespace)
	if _, err := hmac.Patch(t.Context(), hmackey.SecretName, types.MergePatchType, []byte(`{"data":{"key":"bm90LXRoZS1rZXk="}}`), metav1.PatchOptions{}); err == nil { // gitleaks:allow -- base64("not-the-key") negative-test payload
		t.Error("the data of the HMAC key was patched as the manager")
	}
	if _, err := hmac.Patch(t.Context(), hmackey.SecretName, types.MergePatchType, []byte(`{"metadata":{"labels":{"probed":"yes"}}}`), metav1.PatchOptions{}); err != nil {
		t.Errorf("the labels of the HMAC key could not be patched as the manager, which the role allows: %v", err)
	}
	if err := c.Delete(t.Context(), projected); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{probed.Name, outside.Name} {
		if err := c.Delete(t.Context(), &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
			t.Fatal(err)
		}
	}
	// Verify a Purge Worker deletes under the generated role: Deployment
	// scale-to-0 patch, deterministic <name>-purge Job creation under
	// OwnerReferencesPermissionEnforcement, PurgeFinalizer removal on
	// JobComplete, and clean ClusterStore release once all Workers are gone.
	purgeWorker := &v1alpha1.Worker{}
	purgeWorker.Name, purgeWorker.Namespace = "purge-under-the-role", ns
	purgeWorker.Spec.Source.Inline = &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}
	purgeWorker.Spec.Storage = &v1alpha1.WorkerStorage{
		StoreRef:       ptr.To(store.Name),
		DeletionPolicy: ptr.To("Purge"),
	}
	if err := c.Create(t.Context(), purgeWorker); err != nil {
		t.Fatal(err)
	}
	purgeKey := types.NamespacedName{Namespace: ns, Name: purgeWorker.Name}
	purgeDep := &appsv1.Deployment{}
	waitFor(t, 30*time.Second, "purgeWorker bound with Deployment and PurgeFinalizer under the role", func() bool {
		return c.Get(t.Context(), purgeKey, purgeDep) == nil &&
			c.Get(t.Context(), purgeKey, purgeWorker) == nil &&
			controller.HasFinalizer(purgeWorker, controller.PurgeFinalizer) &&
			purgeWorker.Status.StoreName != nil && *purgeWorker.Status.StoreName != "" &&
			purgeWorker.Status.BucketPrefix != nil && *purgeWorker.Status.BucketPrefix != ""
	})
	if err := c.Delete(t.Context(), purgeWorker); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "purgeWorker Deployment scaled to 0 under the role", func() bool {
		return c.Get(t.Context(), purgeKey, purgeDep) == nil &&
			purgeDep.Spec.Replicas != nil && *purgeDep.Spec.Replicas == 0
	})
	purgeDepBase := purgeDep.DeepCopy()
	purgeDep.Status.ObservedGeneration = purgeDep.Generation
	purgeDep.Status.Replicas = 0
	if err := c.Status().Patch(t.Context(), purgeDep, ctrlclient.MergeFrom(purgeDepBase)); err != nil {
		t.Fatal(err)
	}
	purgeJobKey := types.NamespacedName{Namespace: ns, Name: controller.PurgeJobName(purgeWorker)}
	purgeJob := &batchv1.Job{}
	waitFor(t, 30*time.Second, "deterministic purge Job created under the role", func() bool {
		return c.Get(t.Context(), purgeJobKey, purgeJob) == nil
	})
	if ref := metav1.GetControllerOf(purgeJob); ref == nil || ref.UID != purgeWorker.UID || ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Fatalf("purge Job OwnerReference = %+v, want Worker UID %s with blockOwnerDeletion=true", ref, purgeWorker.UID)
	}
	if err := asManager.Resource(schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}).Namespace(ns).
		Delete(t.Context(), purgeJob.Name, metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("deleting a purge Job as the manager answered %v, want Forbidden", err)
	}
	now := metav1.Now()
	purgeJobBase := purgeJob.DeepCopy()
	purgeJob.Status = batchv1.JobStatus{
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
	if err := c.Status().Patch(t.Context(), purgeJob, ctrlclient.MergeFrom(purgeJobBase)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "purgeWorker removed after JobComplete under the role", func() bool {
		return apierrors.IsNotFound(c.Get(t.Context(), purgeKey, &v1alpha1.Worker{}))
	})

	// The Worker goes, then the store is asked to go: nothing references
	// it, and the controller removes the finalizer under the role.
	if err := c.Delete(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "the store to go after its last Worker", func() bool {
		err := c.Get(t.Context(), types.NamespacedName{Name: store.Name}, &v1alpha1.ClusterStore{})
		return apierrors.IsNotFound(err)
	})
	// The run is over before the log is read, so that the events of the
	// release of the lease are covered too. A clean run logs no error.
	// Snapshot the byte offset before stop() so shutdown-only skips cannot
	// hide a genuine mid-run lease error.
	preStopLen := len(logs.String())
	stop()
	allLogs := logs.String()
	for _, segment := range []struct {
		text     string
		shutdown bool
	}{
		{text: allLogs[:min(preStopLen, len(allLogs))], shutdown: false},
		{text: allLogs[min(preStopLen, len(allLogs)):], shutdown: true},
	} {
		for _, line := range strings.Split(segment.text, "\n") {
			if segment.shutdown {
				// Under -race scheduling delays, controller-runtime can emit this benign
				// shutdown-only line when releasing the lease after stop() engages.
				if strings.Contains(line, `"msg":"error received after stop sequence was engaged"`) &&
					strings.Contains(line, `"err":"leader election lost"`) {
					continue
				}
				// Releasing the lease after stop() can also log a benign retrieval
				// failure on the already-cancelled teardown context.
				if strings.Contains(line, `"logger":"leaderelection"`) &&
					strings.Contains(line, `"msg":"Error retrieving lease lock"`) &&
					strings.Contains(line, `"err":"context canceled"`) {
					continue
				}
			}
			if strings.Contains(line, "\"level\":\"ERROR\"") || strings.Contains(strings.ToLower(line), "forbidden") {
				t.Errorf("the manager logged an error under its role:\n%s", line)
			}
		}
	}
	if strings.Contains(logs.String(), hexKey) {
		t.Error("the cluster key value appeared in the manager log")
	}
	if projectedHexKey != "" && strings.Contains(logs.String(), projectedHexKey) {
		t.Error("the static-store cluster key value appeared in the manager log")
	}
	if strings.Contains(logs.String(), ssCanary) {
		t.Error("the secretsStoreRefs canary value appeared in the manager log")
	}
}

// TestManagerHTTPRouteAndLifecycleDeleteUnderRole starts a dedicated control
// plane with Gateway API v1.7.1 core CRDs installed (matching scale_test.go
// isolation) and verifies HTTPRoute CRUD, HTTPRoute update refusal, and
// workers: delete on an expired lifecycle Worker under the generated role.
func TestManagerHTTPRouteAndLifecycleDeleteUnderRole(t *testing.T) {
	h := envtest.Start(t)
	if _, err := h.ApplyFile(t.Context(), "test/fixtures/gateway-api/gw-core-v1.7.1.yaml"); err != nil {
		t.Fatalf("installing Gateway API CRDs: %v", err)
	}
	installRBAC(t, h)

	config := rest.CopyConfig(h.Config)
	config.Impersonate = rest.ImpersonationConfig{UserName: controllerAccount}
	logs := &syncBuffer{}
	options := manager.DefaultOptions()
	options.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("a", 64)
	options.StagerImage = "ghcr.io/av-elier/kworkerd-stager@sha256:" + strings.Repeat("b", 64)
	options.SystemNamespace = controllerNamespace
	options.LeaderLeaseDuration = 2 * time.Second
	options.LeaderRenewDeadline = 1 * time.Second
	options.LeaderRetryPeriod = 250 * time.Millisecond
	options.MetricsBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	options.HealthProbeBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	options.StoreProbeInterval = 0
	options.DefaultGateway = "gateway-system/shared"
	options.DefaultRouteDomain = "workers.example.com"
	m, err := manager.New(options, logs)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Configure(func(o *ctrl.Options) {
		o.Controller.SkipNameValidation = ptr.To(true)
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		direct, err := m.Direct()
		if err != nil {
			return err
		}
		return controller.Register(ctx, mgr, direct, m.Holder(), controller.StoreProbeOptions{
			Interval:             options.StoreProbeInterval,
			CredentialsNamespace: options.CredentialsSecretNamespace,
		}, controller.RuntimeOptions{
			WorkerdImage:       options.WorkerdImage,
			StagerImage:        options.StagerImage,
			SystemNamespace:    options.SystemNamespace,
			DefaultGateway:     options.DefaultGateway,
			DefaultRouteDomain: options.DefaultRouteDomain,
			DefaultRouteScheme: options.DefaultRouteScheme,
		})
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, config) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Logf("manager stopped with error: %v", err)
			}
		case <-time.After(15 * time.Second):
		}
	})
	waitFor(t, 20*time.Second, "manager elected", func() bool {
		select {
		case <-m.Elected():
			return true
		case err := <-done:
			t.Fatalf("manager exited before election: %v\nlogs:\n%s", err, lastLines(logs.String()))
			return false
		default:
			return false
		}
	})
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "gw-role-store"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://gw-role-store"},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "routed-role-w"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)},
			Route:   &v1alpha1.WorkerRoute{},
		},
	}
	if err := c.Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	rtGVK := schema.GroupVersionKind{Group: controller.RouteGroup, Version: controller.RouteVersion, Kind: controller.RouteKind}
	waitFor(t, 30*time.Second, "HTTPRoute created and status.url populated under role", func() bool {
		rt := &unstructured.Unstructured{}
		rt.SetGroupVersionKind(rtGVK)
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: w.Name}, rt); err != nil {
			return false
		}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: w.Name}, w); err != nil {
			return false
		}
		return w.Status.URL != nil && strings.HasPrefix(*w.Status.URL, "https://routed-role-w-")
	})
	// HTTPRoute update verb must be refused under the generated role.
	asManager, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	rtRes := asManager.Resource(schema.GroupVersionResource{Group: controller.RouteGroup, Version: controller.RouteVersion, Resource: controller.RouteResource}).Namespace(ns)
	liveRT, err := rtRes.Get(t.Context(), w.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rtRes.Update(t.Context(), liveRT, metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("HTTPRoute update as manager returned %v, want Forbidden", err)
	}
	// Expired lifecycle Worker is deleted under the generated role.
	expW := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "expired-role-w"},
		Spec: v1alpha1.WorkerSpec{
			Source:    v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Lifecycle: &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To(time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))},
		},
	}
	if err := c.Create(t.Context(), expW); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "expired Worker deleted under role", func() bool {
		return apierrors.IsNotFound(c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: expW.Name}, &v1alpha1.Worker{}))
	})
	// Removing spec.route deletes managed HTTPRoute under role.
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: w.Name}, w); err != nil {
		t.Fatal(err)
	}
	patch := ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Route = nil
	if err := c.Patch(t.Context(), w, patch); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "HTTPRoute deleted under role after spec.route removed", func() bool {
		rt := &unstructured.Unstructured{}
		rt.SetGroupVersionKind(rtGVK)
		return apierrors.IsNotFound(c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: w.Name}, rt))
	})
}

// s3Fake answers the requests of the probe as an S3 endpoint that
// honours conditional writes: a create on an existing object and a
// write on an ETag that is not the current one are refused. It counts
// the requests it receives.
type s3Fake struct {
	*httptest.Server
	mu       sync.Mutex
	etags    map[string]string
	received int
}

func newS3Fake(t *testing.T) *s3Fake {
	t.Helper()
	fake := &s3Fake{etags: map[string]string{}}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.received++
		key := r.URL.Path
		current, exists := fake.etags[key]
		w.Header().Set("ETag", current)
		switch r.Method {
		case http.MethodGet:
			if !exists {
				w.WriteHeader(http.StatusNotFound)
			}
		case http.MethodPut:
			etag := fmt.Sprintf(`"%d"`, time.Now().UnixNano())
			switch match := r.Header.Get("If-Match"); {
			case r.Header.Get("If-None-Match") == "*" && exists:
				w.WriteHeader(http.StatusPreconditionFailed)
			case match != "" && match != current:
				w.WriteHeader(http.StatusPreconditionFailed)
			default:
				fake.etags[key] = etag
				w.Header().Set("ETag", etag)
			}
		case http.MethodDelete:
			if r.Header.Get("If-Match") != current {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			delete(fake.etags, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(fake.Close)
	return fake
}

func (f *s3Fake) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.received
}

// syncBuffer is a writer for the manager's log that a test may read while
// the manager still runs.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// freePort returns a port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// waitFor polls the condition until it holds or the timeout ends.
func waitFor(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %s", what, timeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lastLines returns the last 40 lines of a log.
func lastLines(log string) string {
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}
