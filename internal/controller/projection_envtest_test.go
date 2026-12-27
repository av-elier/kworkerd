package controller_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// The tests of this file drive the Worker reconciler by hand against the
// API server of the package, with the projection of the credentials
// enabled, and read what the API server holds afterwards.

// projectionPEM returns the PEM of a certificate that parses.
func projectionPEM(t *testing.T) []byte {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		NotBefore:    time.Now(), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		Subject: pkix.Name{CommonName: "projection test"},
	}, &x509.Certificate{}, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// projectionJSONKey returns the JSON key of a service account that
// parses, indented, with line breaks of its own.
func projectionJSONKey(t *testing.T) string {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	out := &bytes.Buffer{}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(map[string]string{"type": "service_account", "client_email": "probe@test.invalid", "private_key": pemKey}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestProjectionAgainstTheAPIServer(t *testing.T) {
	ensureAPINamespace(t, apiCredentialsNamespace)
	ensureAPINamespace(t, "api-projection")
	ensureAPINamespace(t, "kworkerd-controller")
	_, endpoint := newAPIBucketFake(t)
	created := []string{}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, "api-projection")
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
	stores := controller.NewClusterStoreReconciler(counted, direct, harness.Scheme, controller.StoreProbeOptions{
		Interval: 60 * time.Second, CredentialsNamespace: apiCredentialsNamespace, AllowHTTP: true,
	})
	workers := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: apiCredentialsNamespace, Interval: 60 * time.Second,
	}, testRuntimeOptions)

	// source creates a Secret of the credentials with unique name.
	source := func(mutate func(*corev1.Secret)) *corev1.Secret {
		t.Helper()
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("projection-source"), Namespace: apiCredentialsNamespace},
			Data: map[string][]byte{"AWS_ACCESS_KEY_ID": []byte(apiAccessKey), "AWS_SECRET_ACCESS_KEY": []byte(apiSecretKey)}}
		if mutate != nil {
			mutate(secret)
		}
		create(t, secret)
		return secret
	}
	// bundle creates a ConfigMap of the credentials with a certificate.
	// bundleAs creates a ConfigMap of the credentials with a certificate under key.
	bundleAs := func(key, value string) *corev1.ConfigMap {
		t.Helper()
		configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("projection-ca"), Namespace: apiCredentialsNamespace},
			Data: map[string]string{key: value}}
		create(t, configMap)
		return configMap
	}
	bundle := func(value string) *corev1.ConfigMap {
		t.Helper()
		return bundleAs("ca.crt", value)
	}
	// newStore creates a static store on the fake whose sources are given.
	newStore := func(secret *corev1.Secret, configMap *corev1.ConfigMap, mutate func(*v1alpha1.ClusterStore)) *v1alpha1.ClusterStore {
		t.Helper()
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("projection-store")},
			Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://kworkerd-probe/projection", Endpoint: ptr.To(endpoint)},
		}
		if secret != nil {
			store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: secret.Name, Namespace: secret.Namespace}
		}
		if configMap != nil {
			store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: configMap.Name, Namespace: configMap.Namespace}
		}
		if mutate != nil {
			mutate(store)
		}
		create(t, store)
		created = append(created, store.Name)
		return store
	}
	// evaluateStore runs the store reconciler until the status reaches the
	// generation of the store.
	evaluateStore := func(name string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := stores.Reconcile(t.Context(), reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
				t.Fatalf("the reconcile of the store returned %v", err)
			}
			store := &v1alpha1.ClusterStore{}
			if err := direct.Get(t.Context(), types.NamespacedName{Name: name}, store); err != nil {
				t.Fatal(err)
			}
			if store.Status.ObservedGeneration != nil && *store.Status.ObservedGeneration == store.GetGeneration() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the status of %s did not reach its generation: %+v", name, store.Status)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	reconcileWorker := func(worker *v1alpha1.Worker) reconcile.Result {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			result, err := workers.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(worker)})
			if err != nil {
				t.Fatalf("the reconcile of the Worker returned %v", err)
			}
			if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), worker); err != nil {
				t.Fatal(err)
			}
			if worker.Status.ObservedGeneration != nil && *worker.Status.ObservedGeneration == worker.GetGeneration() {
				return result
			}
			if time.Now().After(deadline) {
				t.Fatalf("the status of the Worker did not reach its generation: %+v", worker.Status)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// newWorker creates a Worker that names the store, and reconciles it
	// until its status reaches its generation.
	newWorker := func(store *v1alpha1.ClusterStore) *v1alpha1.Worker {
		t.Helper()
		worker := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("pwk"), Namespace: "api-projection"},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			},
		}
		create(t, worker)
		reconcileWorker(worker)
		return worker
	}
	readWorker := func(worker *v1alpha1.Worker) *v1alpha1.Worker {
		t.Helper()
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(worker), worker); err != nil {
			t.Fatal(err)
		}
		return worker
	}
	readSecret := func(worker *v1alpha1.Worker) (*corev1.Secret, error) {
		secret := &corev1.Secret{}
		err := direct.Get(t.Context(), types.NamespacedName{Namespace: worker.Namespace, Name: worker.Name + "-store-creds"}, secret)
		return secret, err
	}
	readConfigMap := func(worker *v1alpha1.Worker) (*corev1.ConfigMap, error) {
		configMap := &corev1.ConfigMap{}
		err := direct.Get(t.Context(), types.NamespacedName{Namespace: worker.Namespace, Name: worker.Name + "-store-ca"}, configMap)
		return configMap, err
	}
	condition := func(worker *v1alpha1.Worker, conditionType string) *v1alpha1.Condition {
		return controller.FindCondition(readWorker(worker).Status.Conditions, conditionType)
	}
	wantGone := func(worker *v1alpha1.Worker, kind string) {
		t.Helper()
		var err error
		if kind == "Secret" {
			_, err = readSecret(worker)
		} else {
			_, err = readConfigMap(worker)
		}
		if !apierrors.IsNotFound(err) {
			t.Fatalf("the %s of the projection of %s is still there: %v", kind, worker.Name, err)
		}
	}

	t.Run("a static s3 store", func(t *testing.T) {
		worker := newWorker(newStore(source(nil), nil, nil))
		secret, err := readSecret(worker)
		if err != nil {
			t.Fatal(err)
		}
		want := "AWS_ACCESS_KEY_ID=" + apiAccessKey + "\nAWS_SECRET_ACCESS_KEY=" + apiSecretKey + "\n"
		if len(secret.Data) != 1 || string(secret.Data["credentials"]) != want {
			t.Fatalf("the Secret holds %v, want the one key with the two lines", secret.Data)
		}
		if secret.Labels[controller.ComponentLabel] != "store-creds" || secret.Labels[controller.NameLabel] != worker.Name {
			t.Fatalf("the labels are %v", secret.Labels)
		}
		if owner := metav1.GetControllerOf(secret); owner == nil || owner.UID != worker.UID || owner.Kind != "Worker" {
			t.Fatalf("the controller owner is %+v, want the Worker", owner)
		}
		if secret.Annotations[controller.ProjectionRevisionAnnotation] == "" {
			t.Fatal("the Secret carries no revision")
		}
		if _, err := readConfigMap(worker); !apierrors.IsNotFound(err) {
			t.Fatalf("a store without a CA bundle has a ConfigMap of a CA bundle: %v", err)
		}
		if worker.Status.StoreName == nil || *worker.Status.StoreName == "" {
			t.Fatal("the projection was not written in the reconcile that pins the Worker")
		}
		// A reconcile that changes nothing moves nothing.
		before := secret.ResourceVersion
		reconcileWorker(worker)
		if after, _ := readSecret(worker); after.ResourceVersion != before {
			t.Fatalf("an unchanged projection moved from %s to %s", before, after.ResourceVersion)
		}
		// A projection deleted by hand is written again, with no event on
		// the Worker, the store, or the source.
		if err := direct.Delete(t.Context(), secret); err != nil {
			t.Fatal(err)
		}
		reconcileWorker(worker)
		if back, err := readSecret(worker); err != nil || string(back.Data["credentials"]) != want {
			t.Fatalf("the deleted projection did not return: %v %v", err, back)
		}
	})

	t.Run("a session token", func(t *testing.T) {
		withToken := newWorker(newStore(source(func(s *corev1.Secret) {
			s.Data["AWS_SESSION_TOKEN"] = []byte("token")
		}), nil, nil))
		if secret, _ := readSecret(withToken); string(secret.Data["credentials"]) != "AWS_ACCESS_KEY_ID="+apiAccessKey+"\nAWS_SECRET_ACCESS_KEY="+apiSecretKey+"\nAWS_SESSION_TOKEN=token\n" {
			t.Fatalf("the file is %q, want the three lines", secret.Data["credentials"])
		}
		empty := newWorker(newStore(source(func(s *corev1.Secret) {
			s.Data["AWS_SESSION_TOKEN"] = []byte("")
		}), nil, nil))
		if secret, _ := readSecret(empty); string(secret.Data["credentials"]) != "AWS_ACCESS_KEY_ID="+apiAccessKey+"\nAWS_SECRET_ACCESS_KEY="+apiSecretKey+"\n" {
			t.Fatalf("with an empty session token the file is %q, want two lines", secret.Data["credentials"])
		}
	})

	t.Run("a gs store", func(t *testing.T) {
		jsonKey := projectionJSONKey(t)
		worker := newWorker(newStore(source(func(s *corev1.Secret) {
			s.Data = map[string][]byte{"GOOGLE_APPLICATION_CREDENTIALS_JSON": []byte(jsonKey)}
		}), nil, func(store *v1alpha1.ClusterStore) {
			store.Spec.Bucket = "gs://kworkerd-probe/projection"
			store.Spec.Endpoint = nil
		}))
		if secret, err := readSecret(worker); err != nil || string(secret.Data["credentials"]) != jsonKey {
			t.Fatalf("the Secret holds %v (%v), want the JSON key as it is; the Worker is %+v", secret.Data, err, readWorker(worker).Status.Conditions)
		}
	})

	t.Run("a CA bundle", func(t *testing.T) {
		pemValue := string(projectionPEM(t))
		worker := newWorker(newStore(source(nil), bundleAs("root.pem", pemValue), func(store *v1alpha1.ClusterStore) {
			store.Spec.CABundleConfigMapRef.Key = ptr.To("root.pem")
		}))
		configMap, err := readConfigMap(worker)
		if err != nil {
			t.Fatal(err)
		}
		if len(configMap.Data) != 1 || configMap.Data["ca.crt"] != pemValue {
			t.Fatalf("the ConfigMap holds %v, want the PEM under ca.crt", configMap.Data)
		}
		if owner := metav1.GetControllerOf(configMap); owner == nil || owner.UID != worker.UID {
			t.Fatalf("the controller owner of the ConfigMap is %+v", owner)
		}
		if secret, _ := readSecret(worker); secret.Annotations[controller.ProjectionRevisionAnnotation] != configMap.Annotations[controller.ProjectionRevisionAnnotation] {
			t.Fatal("the two projections of one Worker carry different revisions")
		}
	})

	t.Run("a rotation", func(t *testing.T) {
		secret := source(nil)
		store := newStore(secret, nil, nil)
		evaluateStore(store.Name)
		worker := newWorker(store)
		before, _ := readSecret(worker)
		revision := before.Annotations[controller.ProjectionRevisionAnnotation]
		generation := readWorker(worker).Generation
		// The store comes to rest first: the count of its Workers is
		// written once the Worker above is seen.
		held := &v1alpha1.ClusterStore{}
		storeVersion := ""
		for range 50 {
			evaluateStore(store.Name)
			if err := direct.Get(t.Context(), types.NamespacedName{Name: store.Name}, held); err != nil {
				t.Fatal(err)
			}
			if storeVersion != "" && held.ResourceVersion == storeVersion {
				break
			}
			storeVersion = held.ResourceVersion
		}
		current := &corev1.Secret{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(secret), current); err != nil {
			t.Fatal(err)
		}
		current.Data["AWS_SECRET_ACCESS_KEY"] = []byte(apiSecretKey + "-rotated")
		if err := direct.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		reconcileWorker(worker)
		after, err := readSecret(worker)
		if err != nil {
			t.Fatal(err)
		}
		if string(after.Data["credentials"]) != "AWS_ACCESS_KEY_ID="+apiAccessKey+"\nAWS_SECRET_ACCESS_KEY="+apiSecretKey+"-rotated\n" {
			t.Fatalf("after the rotation the file is %q", after.Data["credentials"])
		}
		if after.Annotations[controller.ProjectionRevisionAnnotation] == revision {
			t.Fatal("the revision did not change with the source")
		}
		if readWorker(worker).Generation != generation {
			t.Fatal("the generation of the Worker moved")
		}
		// The store probes the new source and its probe passes as the
		// one before did: it reports the same status and does not move,
		// so it emits no event to the Worker.
		evaluateStore(store.Name)
		if err := direct.Get(t.Context(), types.NamespacedName{Name: store.Name}, held); err != nil {
			t.Fatal(err)
		}
		if held.ResourceVersion != storeVersion {
			t.Fatalf("the store moved from %s to %s on a rotation that changed none of its conditions", storeVersion, held.ResourceVersion)
		}
	})

	t.Run("a key that is not documented", func(t *testing.T) {
		secret := source(nil)
		store := newStore(secret, nil, nil)
		evaluateStore(store.Name)
		worker := newWorker(store)
		if got := condition(worker, controller.CondStoreReady); got == nil || got.Status != controller.True {
			t.Fatalf("before the change the StoreReady is %+v, want True", got)
		}
		current := &corev1.Secret{}
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(secret), current); err != nil {
			t.Fatal(err)
		}
		current.Data["EXTRA"] = []byte("value")
		if err := direct.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		evaluateStore(store.Name)
		reconcileWorker(worker)
		if got := condition(worker, controller.CondStoreReady); got == nil || got.Status != controller.False || got.Reason != controller.ReasonCredentialsInvalid {
			t.Fatalf("after the change the StoreReady is %+v, want False/CredentialsInvalid", got)
		}
		if secret, err := readSecret(worker); err != nil || len(secret.Data) != 1 {
			t.Fatalf("the projection written before is gone or changed: %v %v", err, secret)
		}
	})

	t.Run("a CA bundle that cannot be used", func(t *testing.T) {
		worker := newWorker(newStore(source(nil), bundle("not a certificate"), nil))
		wantGone(worker, "Secret")
		wantGone(worker, "ConfigMap")
	})

	t.Run("a store that moves to Workload Identity", func(t *testing.T) {
		store := newStore(source(nil), bundle(string(projectionPEM(t))), nil)
		worker := newWorker(store)
		current := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), types.NamespacedName{Name: store.Name}, current); err != nil {
			t.Fatal(err)
		}
		current.Spec.CABundleConfigMapRef = nil
		if err := direct.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		reconcileWorker(worker)
		wantGone(worker, "ConfigMap")
		if _, err := readSecret(worker); err != nil {
			t.Fatalf("the Secret went with the CA bundle: %v", err)
		}
		if err := direct.Get(t.Context(), types.NamespacedName{Name: store.Name}, current); err != nil {
			t.Fatal(err)
		}
		current.Spec.CredentialsSecretRef = nil
		if err := direct.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		if result := reconcileWorker(worker); result.RequeueAfter != 0 {
			t.Fatalf("a Worker of a store with nothing to project asks to be looked at again in %s, want never", result.RequeueAfter)
		}
		wantGone(worker, "Secret")
	})

	t.Run("a namespace that is not admitted", func(t *testing.T) {
		var allowed v1alpha1.AllowedNamespaces
		if err := json.Unmarshal([]byte(`{"from": "Selector", "selector": {"matchLabels": {"admitted": "yes"}}}`), &allowed); err != nil {
			t.Fatal(err)
		}
		store := newStore(source(nil), bundle(string(projectionPEM(t))), func(store *v1alpha1.ClusterStore) {
			store.Spec.AllowedNamespaces = &allowed
		})
		setLabel := func(value string) {
			t.Helper()
			namespace := &corev1.Namespace{}
			if err := direct.Get(t.Context(), types.NamespacedName{Name: "api-projection"}, namespace); err != nil {
				t.Fatal(err)
			}
			if namespace.Labels == nil {
				namespace.Labels = map[string]string{}
			}
			namespace.Labels["admitted"] = value
			if err := direct.Update(t.Context(), namespace); err != nil {
				t.Fatal(err)
			}
		}
		setLabel("yes")
		worker := newWorker(store)
		if _, err := readSecret(worker); err != nil {
			t.Fatalf("the projection was not written first: %v", err)
		}
		setLabel("no")
		reconcileWorker(worker)
		if got := condition(worker, controller.CondStoreReady); got == nil || got.Reason != controller.ReasonNamespaceNotAllowed {
			t.Fatalf("the StoreReady is %+v, want NamespaceNotAllowed", got)
		}
		wantGone(worker, "Secret")
		wantGone(worker, "ConfigMap")
		setLabel("yes")
		reconcileWorker(worker)
		if _, err := readSecret(worker); err != nil {
			t.Fatalf("admitted again, the projection did not return: %v", err)
		}
		if _, err := readConfigMap(worker); err != nil {
			t.Fatalf("admitted again, the ConfigMap did not return: %v", err)
		}
	})

	for _, kind := range []string{"terminating", "gone"} {
		t.Run("a store that is "+kind, func(t *testing.T) {
			store := newStore(source(nil), bundle(string(projectionPEM(t))), nil)
			worker := newWorker(store)
			if _, err := readSecret(worker); err != nil {
				t.Fatalf("the projection was not written first: %v", err)
			}
			if kind == "terminating" {
				// The store carries the finalizer of the Worker: a delete
				// begins its deletion and keeps it.
				if err := direct.Delete(t.Context(), store); err != nil {
					t.Fatal(err)
				}
			} else {
				current := &v1alpha1.ClusterStore{}
				if err := direct.Get(t.Context(), types.NamespacedName{Name: store.Name}, current); err != nil {
					t.Fatal(err)
				}
				current.Finalizers = nil
				if err := direct.Update(t.Context(), current); err != nil {
					t.Fatal(err)
				}
				if err := direct.Delete(t.Context(), current); err != nil {
					t.Fatal(err)
				}
			}
			reconcileWorker(worker)
			wantGone(worker, "Secret")
			wantGone(worker, "ConfigMap")
		})
	}

	t.Run("a Secret of another tool under the reserved name", func(t *testing.T) {
		store := newStore(source(nil), nil, nil)
		foreign := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("pwk") + "-store-creds", Namespace: "api-projection", Labels: map[string]string{"other-tool": "yes"}},
			Data:       map[string][]byte{"other": []byte("x"), "db-password": []byte("hunter2")},
		}
		create(t, foreign)
		worker := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("pwk") + "-x", Namespace: "api-projection"},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			},
		}
		// The Worker takes the name of the foreign Secret.
		worker.Name = foreign.Name[:len(foreign.Name)-len("-store-creds")]
		if err := direct.Create(t.Context(), worker); err != nil {
			t.Fatal(err)
		}
		reconcileWorker(worker)
		secret, err := readSecret(worker)
		if err != nil {
			t.Fatal(err)
		}
		if len(secret.Data) != 1 || string(secret.Data["credentials"]) == "" {
			t.Fatalf("the Secret holds %v, want the key of the projection alone", secret.Data)
		}
		if secret.Labels["other-tool"] != "yes" || secret.Labels[controller.ComponentLabel] != "store-creds" {
			t.Fatalf("the labels are %v, want those of the other tool kept and ours added", secret.Labels)
		}
	})

	for _, tc := range []struct {
		name   string
		mutate func(*corev1.Secret)
		reason string
		cause  string
	}{
		{"a Secret of the type tls", func(s *corev1.Secret) { s.Type = corev1.SecretTypeTLS }, controller.ReasonImmutableField, "is immutable or of another type"},
		{"an immutable Secret", func(s *corev1.Secret) { s.Immutable = ptr.To(true) }, controller.ReasonImmutableField, "is immutable or of another type"},
		{"a Secret owned by another object", func(s *corev1.Secret) {
			s.OwnerReferences = []metav1.OwnerReference{{APIVersion: "kworkerd.io/v1alpha1", Kind: "Worker", Name: "another", UID: "uid-another", Controller: ptr.To(true)}}
		}, controller.ReasonForeignObject, "is owned by another controller"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(source(nil), nil, nil)
			name := envtest.UniqueName("pwk")
			foreign := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-store-creds", Namespace: "api-projection"}, Data: map[string][]byte{"key": []byte("value")}}
			tc.mutate(foreign)
			if tc.name == "a Secret of the type tls" {
				foreign.Data = map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")}
			}
			create(t, foreign)
			worker := &v1alpha1.Worker{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "api-projection"},
				Spec: v1alpha1.WorkerSpec{
					Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
					Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
				},
			}
			create(t, worker)
			result := reconcileWorker(worker)
			if result.RequeueAfter != 60*time.Second {
				t.Fatalf("a Worker whose projection is refused for good is looked at again in %s, want the interval", result.RequeueAfter)
			}
			ready := condition(worker, controller.CondReady)
			if ready == nil || ready.Status != controller.False || ready.Reason != tc.reason {
				t.Fatalf("the Ready is %+v, want False/%s", ready, tc.reason)
			}
			if want := fmt.Sprintf("the Secret api-projection/%s-store-creds, under the name of a projection, %s and cannot be replaced: remove or rename it", name, tc.cause); ready.Message != want {
				t.Fatalf("the message is %q, want %q", ready.Message, want)
			}
			// The message is fixed: a second reconcile writes nothing.
			version := readWorker(worker).ResourceVersion
			reconcileWorker(worker)
			if got := readWorker(worker).ResourceVersion; got != version {
				t.Fatalf("the Worker moved from %s to %s on a reconcile that changed nothing", version, got)
			}
			// Once the object is gone, the next reconcile writes the
			// projection, with no event on anything.
			if err := direct.Delete(t.Context(), foreign); err != nil {
				t.Fatal(err)
			}
			reconcileWorker(worker)
			if secret, err := readSecret(worker); err != nil || len(secret.Data) != 1 {
				t.Fatalf("after the object went the projection is %v (%v)", secret.Data, err)
			}
			if ready := condition(worker, controller.CondReady); ready == nil || ready.Reason == tc.reason {
				t.Fatalf("the Ready still says %s", tc.reason)
			}
		})
	}

	t.Run("a store that refused its credentials", func(t *testing.T) {
		store := newStore(source(func(s *corev1.Secret) {
			s.Data["AWS_ACCESS_KEY_ID"] = []byte("AKIAANOTHERKEY")
		}), nil, nil)
		evaluateStore(store.Name)
		worker := newWorker(store)
		if got := condition(worker, controller.CondStoreReady); got == nil || got.Reason != controller.ReasonCredentialsInvalid {
			t.Fatalf("the StoreReady is %+v, want False/CredentialsInvalid", got)
		}
		wantGone(worker, "Secret")
		// The source is corrected and the store accepts it again: the
		// projection is written at the reconcile that follows.
		storeHeld := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), types.NamespacedName{Name: store.Name}, storeHeld); err != nil {
			t.Fatal(err)
		}
		current := &corev1.Secret{}
		if err := direct.Get(t.Context(), types.NamespacedName{Namespace: apiCredentialsNamespace, Name: storeHeld.Spec.CredentialsSecretRef.Name}, current); err != nil {
			t.Fatal(err)
		}
		current.Data["AWS_ACCESS_KEY_ID"] = []byte(apiAccessKey)
		if err := direct.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		evaluateStore(store.Name)
		reconcileWorker(worker)
		if _, err := readSecret(worker); err != nil {
			t.Fatalf("the store accepts its source again and the projection is not written: %v", err)
		}
		if got := condition(worker, controller.CondStoreReady); got == nil || got.Status != controller.True {
			t.Fatalf("the StoreReady is %+v, want True", got)
		}
	})

	t.Run("a Workload Identity store with a CA bundle", func(t *testing.T) {
		pemValue := string(projectionPEM(t))
		store := newStore(nil, bundle(pemValue), nil)
		worker := newWorker(store)
		if _, err := readSecret(worker); !apierrors.IsNotFound(err) {
			t.Fatalf("a store without credentials has a Secret of them: %v", err)
		}
		configMap, err := readConfigMap(worker)
		if err != nil || len(configMap.Data) != 1 || configMap.Data["ca.crt"] != pemValue {
			t.Fatalf("the ConfigMap holds %v (%v), want the PEM", configMap.Data, err)
		}
		// The requeue brings the Worker back to the ConfigMap a tenant
		// deleted, with no event on anything.
		if result := reconcileWorker(worker); result.RequeueAfter != 60*time.Second {
			t.Fatalf("a Worker of a store with a CA bundle asks to be looked at again in %s, want the interval", result.RequeueAfter)
		}
		if err := direct.Delete(t.Context(), configMap); err != nil {
			t.Fatal(err)
		}
		reconcileWorker(worker)
		if back, err := readConfigMap(worker); err != nil || back.Data["ca.crt"] != pemValue {
			t.Fatalf("the deleted ConfigMap did not return: %v %v", err, back)
		}
		// A bundle that cannot be used makes the store refuse its
		// source, and the Worker holds no ConfigMap of it.
		refusing := newStore(nil, bundle("not a certificate"), nil)
		evaluateStore(refusing.Name)
		other := newWorker(refusing)
		wantGone(other, "ConfigMap")
		if got := condition(other, controller.CondStoreReady); got == nil || got.Reason != controller.ReasonCredentialsInvalid {
			t.Fatalf("the StoreReady is %+v, want False/CredentialsInvalid", got)
		}
	})

	t.Run("a ConfigMap of another tool under the reserved name", func(t *testing.T) {
		pemValue := string(projectionPEM(t))
		for _, tc := range []struct {
			name   string
			data   map[string]string
			binary map[string][]byte
		}{
			{"other keys", map[string]string{"other": "kept by the apply"}, map[string][]byte{"bin": []byte("b")}},
			{"the key of the projection in binaryData", nil, map[string][]byte{"ca.crt": []byte("binary")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := newStore(source(nil), bundle(pemValue), nil)
				name := envtest.UniqueName("pwk")
				create(t, &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: name + "-store-ca", Namespace: "api-projection"},
					Data:       tc.data, BinaryData: tc.binary,
				})
				worker := &v1alpha1.Worker{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "api-projection"},
					Spec: v1alpha1.WorkerSpec{
						Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
						Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
					},
				}
				create(t, worker)
				reconcileWorker(worker)
				held, err := readConfigMap(worker)
				if err != nil {
					t.Fatal(err)
				}
				if len(held.Data) != 1 || held.Data["ca.crt"] != pemValue || len(held.BinaryData) != 0 {
					t.Fatalf("the ConfigMap holds %v and %v, want the PEM under ca.crt and nothing else", held.Data, held.BinaryData)
				}
				if owner := metav1.GetControllerOf(held); owner == nil || owner.UID != worker.UID {
					t.Fatalf("the controller owner of the ConfigMap is %+v, want the Worker", owner)
				}
			})
		}
	})

	t.Run("a namespace that is being deleted", func(t *testing.T) {
		leaving := envtest.UniqueName("api-leaving")
		create(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: leaving}})
		store := newStore(source(nil), bundle(string(projectionPEM(t))), nil)
		worker := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("pwk"), Namespace: leaving},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			},
		}
		create(t, worker)
		reconcileWorker(worker)
		if _, err := readSecret(worker); err != nil {
			t.Fatalf("the projection was not written first: %v", err)
		}
		if err := direct.Delete(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: leaving}}); err != nil {
			t.Fatal(err)
		}
		reconcileWorker(worker)
		if got := condition(worker, controller.CondStoreReady); got == nil || got.Reason != controller.ReasonNamespaceNotAllowed {
			t.Fatalf("the StoreReady is %+v, want NamespaceNotAllowed", got)
		}
		wantGone(worker, "Secret")
		wantGone(worker, "ConfigMap")
	})

	t.Run("a Worker that is not bound gets nothing", func(t *testing.T) {
		var allowed v1alpha1.AllowedNamespaces
		if err := json.Unmarshal([]byte(`{"from": "Selector", "selector": {"matchLabels": {"admitted": "yes"}}}`), &allowed); err != nil {
			t.Fatal(err)
		}
		store := newStore(source(nil), bundle(string(projectionPEM(t))), func(store *v1alpha1.ClusterStore) {
			store.Spec.AllowedNamespaces = &allowed
		})
		stranger := envtest.UniqueName("api-stranger")
		create(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: stranger}})
		worker := &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("pwk"), Namespace: stranger},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			},
		}
		create(t, worker)
		reconcileWorker(worker)
		if got := condition(worker, controller.CondStoreReady); got == nil || got.Reason != controller.ReasonNamespaceNotAllowed {
			t.Fatalf("the StoreReady is %+v, want NamespaceNotAllowed", got)
		}
		wantGone(worker, "Secret")
		wantGone(worker, "ConfigMap")
	})

	t.Run("the HMAC key cannot be projected", func(t *testing.T) {
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kworkerd-hmac-key", Namespace: "kworkerd-controller"}, Data: map[string][]byte{"key": []byte("k")}}
		create(t, secret)
		store := newStore(secret, nil, nil)
		evaluateStore(store.Name)
		held := &v1alpha1.ClusterStore{}
		if err := direct.Get(t.Context(), types.NamespacedName{Name: store.Name}, held); err != nil {
			t.Fatal(err)
		}
		if ready := controller.FindCondition(held.Status.Conditions, controller.CondReady); ready == nil || ready.Reason != controller.ReasonCredentialsInvalid {
			t.Fatalf("a store that names the HMAC key is %+v, want CredentialsInvalid", held.Status)
		}
		if reachable := controller.FindCondition(held.Status.Conditions, controller.CondBucketReachable); reachable == nil || !strings.Contains(reachable.Message, "is outside the namespace of the credentials") {
			t.Fatalf("the HMAC key is refused for another cause than its namespace: %+v", reachable)
		}
		worker := newWorker(store)
		wantGone(worker, "Secret")
	})
}
