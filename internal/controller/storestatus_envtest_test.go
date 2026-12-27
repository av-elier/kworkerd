package controller_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// The tests of this file drive the store reconciler by hand against
// the API server of the package, with the probe reaching a fake of the
// S3 API on http.

const (
	apiCredentialsNamespace = "kworkerd-system"
	// #nosec G101 -- AWS documentation SigV4 example key/secret for envtest.
	apiAccessKey = "AKIAIOSFODNN7EXAMPLE"
	// #nosec G101 -- AWS documentation SigV4 example key/secret for envtest.
	apiSecretKey = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
)

// apiBucketFake answers the requests of the probe as an S3 endpoint
// that verifies the access key of the request and honours conditional
// writes. It counts the requests that reach its handler.
type apiBucketFake struct {
	mu       sync.Mutex
	objects  map[string]string
	requests int
}

func newAPIBucketFake(t *testing.T) (*apiBucketFake, string) {
	t.Helper()
	fake := &apiBucketFake{objects: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	return fake, server.URL
}

func (f *apiBucketFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential="+apiAccessKey+"/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	key := r.URL.Path
	etag, exists := f.objects[key]
	switch r.Method {
	case http.MethodGet:
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", etag)
	case http.MethodPut:
		if r.Header.Get("If-None-Match") == "*" && exists || r.Header.Get("If-Match") != "" && r.Header.Get("If-Match") != etag {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		etag = fmt.Sprintf(`"%d"`, time.Now().UnixNano())
		f.objects[key] = etag
		w.Header().Set("ETag", etag)
	case http.MethodDelete:
		if r.Header.Get("If-Match") != etag {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *apiBucketFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *apiBucketFake) leftBehind() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.objects)
}

// ensureAPINamespace creates a namespace on the API server of the
// package; a second call finds it.
func ensureAPINamespace(t *testing.T, name string) {
	t.Helper()
	_, err := harness.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).
		Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": name},
		}}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func createSecret(t *testing.T, namespace, name string, data map[string][]byte) {
	t.Helper()
	if err := direct.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Data:       data,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoreStatusAgainstTheAPIServer(t *testing.T) {
	ensureAPINamespace(t, apiCredentialsNamespace)
	fake, endpoint := newAPIBucketFake(t)
	created := []string{}
	// Every store of the test goes when the test ends, whatever holds it:
	// two of them are defaults, which every later case would count.
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, "api-tenants")
		for _, name := range created {
			store := &v1alpha1.ClusterStore{}
			if err := direct.Get(context.Background(), types.NamespacedName{Name: name}, store); err != nil {
				continue
			}
			store.Finalizers = nil
			_ = direct.Update(context.Background(), store)
			_ = direct.Delete(context.Background(), store)
		}
	})
	const interval = 60 * time.Second
	r := controller.NewClusterStoreReconciler(counted, direct, harness.Scheme, controller.StoreProbeOptions{
		Interval:             interval,
		CredentialsNamespace: apiCredentialsNamespace,
		AllowHTTP:            true,
	})
	// reconcileStore reconciles a store until its status is that of its
	// generation. The reconciler reads the store through the cache of the
	// package, which may not have seen a store created a moment ago: such
	// a reconcile does nothing, and the next one is asked for.
	reconcileStore := func(name string) reconcile.Result {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			result, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
			if err != nil {
				t.Fatalf("the reconcile of %s returned %v", name, err)
			}
			store := &v1alpha1.ClusterStore{}
			if err := direct.Get(t.Context(), types.NamespacedName{Name: name}, store); apierrors.IsNotFound(err) {
				return result
			} else if err != nil {
				t.Fatal(err)
			}
			if store.Status.ObservedGeneration != nil && *store.Status.ObservedGeneration == store.GetGeneration() {
				return result
			}
			if time.Now().After(deadline) {
				t.Fatalf("the status of %s did not reach its generation %d within 10 seconds: %+v", name, store.GetGeneration(), store.Status)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	readStore := func(name string) *v1alpha1.ClusterStore {
		t.Helper()
		store := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), types.NamespacedName{Name: name}, store); err != nil {
			t.Fatal(err)
		}
		return store
	}
	// newAPIStore creates a store on the fake whose Secret is the one
	// named; without a Secret it is created without credentials.
	newAPIStore := func(name, secretNamespace, secretName string, mutate func(*v1alpha1.ClusterStore)) *v1alpha1.ClusterStore {
		t.Helper()
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName(name)},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://kworkerd-probe/" + name, Endpoint: ptr.To(endpoint)},
		}
		if secretName != "" {
			store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: secretName, Namespace: secretNamespace}
		}
		if mutate != nil {
			mutate(store)
		}
		create(t, store)
		created = append(created, store.Name)
		return store
	}
	expect := func(name, conditionType, status, reason string) {
		t.Helper()
		condition := controller.FindCondition(readStore(name).Status.Conditions, conditionType)
		if condition == nil || condition.Status != status || condition.Reason != reason {
			t.Fatalf("%s of %s is %+v, want %s/%s; the status is %+v", conditionType, name, condition, status, reason, readStore(name).Status)
		}
	}
	expectPhase := func(name, phase string) {
		t.Helper()
		if got := readStore(name).Status.Phase; got == nil || *got != phase {
			t.Fatalf("the phase of %s is %v, want %s", name, got, phase)
		}
	}

	// A store in Workload Identity mode is ready and leaves its bucket
	// to its pods; it is never asked to be probed again.
	identity := newAPIStore("api-identity", "", "", nil)
	if result := reconcileStore(identity.Name); result.RequeueAfter != 0 {
		t.Fatalf("a store in Workload Identity mode asks to be probed again in %s", result.RequeueAfter)
	}
	expect(identity.Name, controller.CondBucketReachable, controller.Unknown, controller.ReasonProbedByWorkloadPods)
	expect(identity.Name, controller.CondReady, controller.True, "")
	expectPhase(identity.Name, controller.PhaseReady)

	// A store whose bucket honours the conditional writes: the probe
	// made its six requests, nothing is left behind, and the store asks
	// to be probed again after the interval.
	createSecret(t, apiCredentialsNamespace, "api-good", map[string][]byte{
		"AWS_ACCESS_KEY_ID":     []byte(apiAccessKey),
		"AWS_SECRET_ACCESS_KEY": []byte(apiSecretKey),
	})
	good := newAPIStore("api-good", apiCredentialsNamespace, "api-good", nil)
	if result := reconcileStore(good.Name); result.RequeueAfter != interval {
		t.Fatalf("the store asks to be probed again in %s, want %s", result.RequeueAfter, interval)
	}
	if got := fake.count(); got != 6 {
		t.Fatalf("the probe made %d requests, want 6", got)
	}
	if left := fake.leftBehind(); left != 0 {
		t.Fatalf("the probe left %d object behind", left)
	}
	expect(good.Name, controller.CondBucketReachable, controller.True, "")
	expect(good.Name, controller.CondReady, controller.True, "")
	expectPhase(good.Name, controller.PhaseReady)
	if store := readStore(good.Name); store.Status.ObservedGeneration == nil || *store.Status.ObservedGeneration != store.Generation || store.Status.LastProbedAt != nil {
		t.Fatalf("the status of the store is %+v, want the generation observed and no probe time", store.Status)
	}
	// A reconcile that finds nothing to probe writes nothing: the
	// resource version of the store does not move.
	before := readStore(good.Name).GetResourceVersion()
	reconcileStore(good.Name)
	if after := readStore(good.Name).GetResourceVersion(); after != before {
		t.Fatalf("a reconcile with nothing to probe moved the store from %s to %s", before, after)
	}
	if got := fake.count(); got != 6 {
		t.Fatalf("a reconcile with nothing to probe made %d requests, want 6 in total", got)
	}

	// Credentials that cannot be used are refused before any request to
	// the bucket: the count of the requests of the fake does not move.
	for _, tc := range []struct {
		name, secretNamespace, secretName string
		data                              map[string][]byte
		message                           string
	}{
		{"api-missing", apiCredentialsNamespace, "api-absent", nil, "was not found"},
		{"api-outside", "default", "api-outside", map[string][]byte{"AWS_ACCESS_KEY_ID": []byte(apiAccessKey), "AWS_SECRET_ACCESS_KEY": []byte(apiSecretKey)}, "is outside the namespace of the credentials"},
		{"api-empty", apiCredentialsNamespace, "api-empty", map[string][]byte{"AWS_ACCESS_KEY_ID": []byte(""), "AWS_SECRET_ACCESS_KEY": []byte(apiSecretKey)}, "holds an empty value for AWS_ACCESS_KEY_ID"},
		{"api-lacking", apiCredentialsNamespace, "api-lacking", map[string][]byte{"AWS_ACCESS_KEY_ID": []byte(apiAccessKey)}, "lacks the key AWS_SECRET_ACCESS_KEY"},
	} {
		if tc.data != nil {
			createSecret(t, tc.secretNamespace, tc.secretName, tc.data)
		}
		store := newAPIStore(tc.name, tc.secretNamespace, tc.secretName, nil)
		reconcileStore(store.Name)
		expect(store.Name, controller.CondBucketReachable, controller.Unknown, controller.ReasonCredentialsInvalid)
		expect(store.Name, controller.CondReady, controller.False, controller.ReasonCredentialsInvalid)
		expectPhase(store.Name, controller.PhaseDegraded)
		if reachable := controller.FindCondition(readStore(store.Name).Status.Conditions, controller.CondBucketReachable); !strings.Contains(reachable.Message, tc.message) {
			t.Fatalf("the message of BucketReachable is %q, want it to say %q", reachable.Message, tc.message)
		}
	}
	if got := fake.count(); got != 6 {
		t.Fatalf("the stores with credentials that cannot be used made %d requests, want 0", got-6)
	}

	// The fake is still reached: the store that can use its credentials
	// is probed again after its spec changed, which the API server
	// records as a new generation.
	changed := readStore(good.Name)
	changed.Spec.Region = ptr.To("auto")
	if err := direct.Update(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	if generation := readStore(good.Name).GetGeneration(); generation != 2 {
		t.Fatalf("the change of the spec moved the generation to %d, want 2", generation)
	}
	reconcileStore(good.Name)
	if got := fake.count(); got != 12 {
		t.Fatalf("after its spec changed the probe made %d requests, want 12 in total", got)
	}

	// A bucket that refuses the credentials.
	createSecret(t, apiCredentialsNamespace, "api-refused", map[string][]byte{
		"AWS_ACCESS_KEY_ID":     []byte("AKIAANOTHERKEY"),
		"AWS_SECRET_ACCESS_KEY": []byte(apiSecretKey),
	})
	refused := newAPIStore("api-refused", apiCredentialsNamespace, "api-refused", nil)
	reconcileStore(refused.Name)
	expect(refused.Name, controller.CondBucketReachable, controller.Unknown, controller.ReasonCredentialsInvalid)
	expect(refused.Name, controller.CondReady, controller.False, controller.ReasonCredentialsInvalid)
	expectPhase(refused.Name, controller.PhaseDegraded)

	// A CA bundle the API server keeps in binaryData is read like one in
	// data: PEM bytes there are accepted and the probe runs, while the
	// bare DER of the certificate, which is not PEM, is refused.
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}, &x509.Certificate{}, public, private)
	if err != nil {
		t.Fatal(err)
	}
	pemCertificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	binary := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "api-binary-ca", Namespace: apiCredentialsNamespace},
		BinaryData: map[string][]byte{"ca.crt": pemCertificate}}
	if err := direct.Create(t.Context(), binary); err != nil {
		t.Fatal(err)
	}
	bare := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "api-der-ca", Namespace: apiCredentialsNamespace},
		BinaryData: map[string][]byte{"ca.crt": der}}
	if err := direct.Create(t.Context(), bare); err != nil {
		t.Fatal(err)
	}
	inBinary := newAPIStore("api-binary-ca", apiCredentialsNamespace, "api-good", func(store *v1alpha1.ClusterStore) {
		store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: "api-binary-ca", Namespace: apiCredentialsNamespace}
	})
	reconcileStore(inBinary.Name)
	expect(inBinary.Name, controller.CondBucketReachable, controller.True, "")
	inDER := newAPIStore("api-der-ca", apiCredentialsNamespace, "api-good", func(store *v1alpha1.ClusterStore) {
		store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: "api-der-ca", Namespace: apiCredentialsNamespace}
	})
	reconcileStore(inDER.Name)
	expect(inDER.Name, controller.CondBucketReachable, controller.Unknown, controller.ReasonCredentialsInvalid)

	// A Worker bound by name to a store that is one of two defaults is
	// ready all the same: the reason of the Ready of the store concerns
	// the choice of a default, not the bucket.
	asDefault := func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) }
	first := newAPIStore("api-first", apiCredentialsNamespace, "api-good", asDefault)
	second := newAPIStore("api-second", apiCredentialsNamespace, "api-good", asDefault)
	// The count of the defaults is made through the cache, which sees the
	// second default a moment after its creation: the first store is
	// reconciled until the cache does.
	ambiguous := func(name string) bool {
		ready := controller.FindCondition(readStore(name).Status.Conditions, controller.CondReady)
		return ready != nil && ready.Status == controller.False && ready.Reason == controller.ReasonAmbiguousDefault
	}
	deadline := time.Now().Add(10 * time.Second)
	for !ambiguous(first.Name) {
		if time.Now().After(deadline) {
			t.Fatalf("the first default still reports %+v", readStore(first.Name).Status.Conditions)
		}
		reconcileStore(first.Name)
		reconcileStore(second.Name)
		time.Sleep(20 * time.Millisecond)
	}
	for _, name := range []string{first.Name, second.Name} {
		expect(name, controller.CondReady, controller.False, controller.ReasonAmbiguousDefault)
		expect(name, controller.CondBucketReachable, controller.True, "")
		expectPhase(name, controller.PhaseDegraded)
	}
	ensureAPINamespace(t, "api-tenants")
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: "api-tenants"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(first.Name)},
		},
	}
	create(t, worker)
	workers := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{}, testRuntimeOptions)
	if _, err := workers.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(worker)}); err != nil {
		t.Fatalf("the reconcile of the Worker returned %v", err)
	}
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), worker); err != nil {
		t.Fatal(err)
	}
	storeReady := controller.FindCondition(worker.Status.Conditions, controller.CondStoreReady)
	if storeReady == nil || storeReady.Status != controller.True {
		t.Fatalf("the StoreReady of a Worker bound to an ambiguous default is %+v, want True", storeReady)
	}
}
