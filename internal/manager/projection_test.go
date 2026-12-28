package manager_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
)

// TestManagerProjectsTheCredentials runs the real controllers on two
// Workers of two static stores: each gets the projection of the
// credentials of its store; a rotation of one source reaches the Worker
// of its store alone, in less than the interval of the probe and with
// no change of the store; a store that moves to Workload Identity loses
// the Secret of its Worker. The cache of the sources holds no value, and
// the manager sends no list or watch of Secrets outside the namespace
// of the credentials.
func TestManagerProjectsTheCredentials(t *testing.T) {
	ensureCredentialsNamespace(t)
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	fake, endpoint := newBucketFake(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"projected-a", "projected-b"} {
		if err := c.Create(t.Context(), credentialsSecret(name, accessKey)); err != nil {
			t.Fatal(err)
		}
	}
	// Two bundles that differ, kept: a certificate is generated afresh
	// on every call, so the test compares with the one it wrote.
	bundles := [2]string{projectionBundle(t, 1), projectionBundle(t, 2)}
	if err := c.Create(t.Context(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: credentialsNamespace, Name: "projected-ca"},
		Data: map[string]string{"ca.crt": bundles[0]}}); err != nil {
		t.Fatal(err)
	}
	storeA := staticStore("projected-a", endpoint, "projected-a")
	storeA.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: "projected-ca", Namespace: credentialsNamespace}
	storeB := staticStore("projected-b", endpoint, "projected-b")
	for _, store := range []*v1alpha1.ClusterStore{storeA, storeB} {
		if err := c.Create(t.Context(), store); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx := context.Background()
			background := metav1.DeletePropagationBackground
			_ = c.DeleteAllOf(ctx, &v1alpha1.Worker{}, ctrlclient.InNamespace(ns), ctrlclient.PropagationPolicy(background))
			list := &v1alpha1.WorkerList{}
			if err := c.List(ctx, list, ctrlclient.InNamespace(ns)); err == nil {
				for i := range list.Items {
					name := list.Items[i].Name
					_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
						cur := &v1alpha1.Worker{}
						if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, cur); err != nil {
							return ctrlclient.IgnoreNotFound(err)
						}
						if len(cur.Finalizers) == 0 {
							return nil
						}
						cur.Finalizers = nil
						return ctrlclient.IgnoreNotFound(c.Update(ctx, cur))
					})
				}
			}
			current := &v1alpha1.ClusterStore{}
			if err := c.Get(ctx, types.NamespacedName{Name: store.Name}, current); err == nil {
				current.Finalizers = nil
				_ = c.Update(ctx, current)
				_ = c.Delete(ctx, current)
			}
		})
	}
	newWorker(t, c, ns, "wa", &storeA.Name)
	newWorker(t, c, ns, "wb", &storeB.Name)
	realControllers(t)

	file := func(worker string) string {
		secret := &corev1.Secret{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker + "-store-creds"}, secret); err != nil {
			return ""
		}
		return string(secret.Data["credentials"])
	}
	want := "AWS_ACCESS_KEY_ID=" + accessKey + "\nAWS_SECRET_ACCESS_KEY=" + secretKey + "\n"
	rotated := "AWS_ACCESS_KEY_ID=" + accessKey + "\nAWS_SECRET_ACCESS_KEY=" + secretKey + "-rotated\n"
	eventually(t, "the Worker of the first store to hold the credentials", func() bool { return file("wa") == want })
	eventually(t, "the Worker of the second store to hold the credentials", func() bool { return file("wb") == want })
	ca := func() string {
		configMap := &corev1.ConfigMap{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "wa-store-ca"}, configMap); err != nil {
			return ""
		}
		return configMap.Data["ca.crt"]
	}
	eventually(t, "the Worker of the first store to hold the CA bundle", func() bool { return ca() == bundles[0] })
	if fake.leftBehind() != 0 {
		t.Fatalf("the probes left %d objects behind", fake.leftBehind())
	}

	// The source of the first store is rotated. Its Worker holds the new
	// value in less than the interval of the probe, the Worker of the
	// other store keeps the old one, and the store does not move: its
	// probe passes before and after, and it emits no event.
	storeVersions := map[string]string{}
	for _, store := range []*v1alpha1.ClusterStore{storeA, storeB} {
		held := readStore(t, c, store.Name)
		if ready := controller.FindCondition(held.Status.Conditions, controller.CondReady); ready == nil || ready.Status != controller.True {
			t.Fatalf("the store %s is not Ready before the rotation: %+v", store.Name, held.Status)
		}
		storeVersions[store.Name] = held.ResourceVersion
	}
	source := &corev1.Secret{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: credentialsNamespace, Name: "projected-a"}, source); err != nil {
		t.Fatal(err)
	}
	source.Data["AWS_SECRET_ACCESS_KEY"] = []byte(secretKey + "-rotated")
	if err := c.Update(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	eventually(t, "the Worker of the rotated store to hold the new value", func() bool { return file("wa") == rotated })
	if took := time.Since(started); took >= storeProbeInterval {
		t.Fatalf("the rotation reached the Worker in %s, want less than the interval of the probe", took)
	}
	if got := file("wb"); got != want {
		t.Fatalf("the Worker of the other store holds %q, want its own credentials", got)
	}
	// The CA bundle is rotated in its turn: the ConfigMap of the Worker
	// of the first store follows in less than the interval, and the
	// store moves all the same.
	bundle := &corev1.ConfigMap{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: credentialsNamespace, Name: "projected-ca"}, bundle); err != nil {
		t.Fatal(err)
	}
	bundle.Data["ca.crt"] = bundles[1]
	if err := c.Update(t.Context(), bundle); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	eventually(t, "the ConfigMap of the Worker to hold the rotated CA bundle", func() bool { return ca() == bundles[1] })
	if took := time.Since(started); took >= storeProbeInterval {
		t.Fatalf("the rotation of the CA bundle reached the Worker in %s, want less than the interval of the probe", took)
	}
	time.Sleep(300 * time.Millisecond)
	for name, version := range storeVersions {
		if got := readStore(t, c, name).ResourceVersion; got != version {
			t.Fatalf("the store %s moved from %s to %s on a rotation that changed none of its conditions", name, version, got)
		}
	}

	// The cluster-wide PartialObjectMetadata RefCache holds metadata only
	// (no annotations, no ManagedFields) while retaining UID and ResourceVersion.
	cached := &metav1.PartialObjectMetadata{}
	cached.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	if err := controllersInst.sources.Get(t.Context(), types.NamespacedName{Namespace: credentialsNamespace, Name: "projected-a"}, cached); err != nil {
		t.Fatalf("the source is not in the RefCache: %v", err)
	}
	if len(cached.Annotations) != 0 || len(cached.ManagedFields) != 0 || cached.ResourceVersion == "" || cached.UID == "" {
		t.Fatalf("the cached source is %+v, want no annotations/managedFields and its UID/version", cached)
	}
	// A Secret of another namespace reaches no projection, and if present in
	// RefCache it is stripped of annotations and ManagedFields.
	before := file("wa")
	if err := c.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        "projected-a",
			Annotations: map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "x"},
		},
		Data: map[string][]byte{"x": []byte("y")},
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "ns/projected-a to enter RefCache stripped", func() bool {
		other := &metav1.PartialObjectMetadata{}
		other.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
		if err := controllersInst.sources.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "projected-a"}, other); err != nil {
			return false
		}
		return len(other.Annotations) == 0 && len(other.ManagedFields) == 0 && other.ResourceVersion != ""
	})
	time.Sleep(500 * time.Millisecond)
	if got := file("wa"); got != before {
		t.Fatalf("a Secret of another namespace changed the projection: %q", got)
	}
	// RefCache watches Secrets cluster-wide using PartialObjectMetadata.
	watches, lists, _, _ := controllersInst.sourceCounter.secretRequests()
	if watches == 0 {
		t.Fatalf("RefCache sent %d watches and %d lists of Secrets; it informs itself with a watch", watches, lists)
	}
	_, _, accepts := controllersInst.sourceCounter.refWatchCounts()
	for _, acc := range accepts {
		if !strings.Contains(acc, "as=PartialObjectMetadata") {
			t.Fatalf("RefCache list/watch missing as=PartialObjectMetadata Accept header: %q", acc)
		}
	}
	// Zero direct GETs of cluster-key Secrets; every direct GET to a
	// projection Secret must use PartialObjectMetadata so .data is never decoded.
	for _, rec := range controllersInst.sourceCounter.secretGetRecords() {
		if rec.name == ns+"/wa-cluster-key" || rec.name == ns+"/wb-cluster-key" {
			t.Fatalf("unexpected direct GET of operator-managed Secret %q", rec.name)
		}
		if rec.name == ns+"/wa-store-creds" || rec.name == ns+"/wb-store-creds" {
			if !strings.Contains(rec.accept, "as=PartialObjectMetadata") {
				t.Fatalf("projection Secret GET %q missing as=PartialObjectMetadata Accept header: %q", rec.name, rec.accept)
			}
		}
	}

	// A projection deleted in the namespace of the Worker is restored
	// promptly by the owned-Secret RefCache watch without waiting 60s.
	if err := c.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wa-store-creds"}}); err != nil {
		t.Fatal(err)
	}
	if file("wa") != "" {
		t.Fatal("the Secret was not deleted")
	}
	eventually(t, "the deleted projection to return", func() bool { return file("wa") == rotated })

	// The first store moves to Workload Identity: its Worker loses its
	// Secret.
	current := &v1alpha1.ClusterStore{}
	if err := c.Get(t.Context(), types.NamespacedName{Name: storeA.Name}, current); err != nil {
		t.Fatal(err)
	}
	current.Spec.CredentialsSecretRef = nil
	if err := c.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the Secret of the Worker to be removed", func() bool {
		err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "wa-store-creds"}, &corev1.Secret{})
		return err != nil && ctrlclient.IgnoreNotFound(err) == nil
	})
	if got := file("wb"); got != want {
		t.Fatalf("the Worker of the other store lost its credentials: %q", got)
	}
}

// projectionBundle returns the PEM of a certificate that parses. Every
// call makes a new certificate: a test keeps the value it wrote.
func projectionBundle(t *testing.T, serial int64) string {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(serial), NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, Subject: pkix.Name{CommonName: "projection test"},
	}, &x509.Certificate{}, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
