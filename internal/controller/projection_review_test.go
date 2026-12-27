package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// bundlePEM returns the PEM of a certificate that parses.
func bundlePEM(t *testing.T) string {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, Subject: pkix.Name{CommonName: "bundle test"},
	}, &x509.Certificate{}, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// TestReportOfWorkloadIdentityStoreReadsItsBundle evaluates a store in
// Workload Identity mode that names a CA bundle: the bundle is read on
// every evaluation, a bundle that cannot be used makes the store refuse
// its source, and no request reaches the bucket in either case.
func TestReportOfWorkloadIdentityStoreReadsItsBundle(t *testing.T) {
	for _, tc := range []struct {
		name, value, reason, message string
		ready, missing               bool
	}{
		{"a bundle that can be used", bundlePEM(t), ReasonProbedByWorkloadPods, "is probed by each workerd pod on its start", true, false},
		{"a bundle that cannot be parsed", "not a certificate", ReasonCredentialsInvalid, "the key ca.crt of the ConfigMap kworkerd-system/ca of the CA bundle holds no PEM certificate", false, false},
		{"a bundle that is missing", "", ReasonCredentialsInvalid, "the ConfigMap kworkerd-system/ca of the CA bundle was not found", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests int32
			newCountingFake(t, "", &requests)
			store := namedStore("identity", func(store *v1alpha1.ClusterStore) {
				store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: "ca", Namespace: probeNamespace}
			})
			objects := []ctrlclient.Object{}
			if !tc.missing {
				objects = append(objects, &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "ca", Namespace: probeNamespace},
					Data:       map[string]string{"ca.crt": tc.value},
				})
			}
			f := newStoreFixture(t, store, staticProbeInterval, objects...)
			f.requests = &requests
			f.reconcile()
			f.expectCondition(CondBucketReachable, Unknown, tc.reason, tc.message)
			if tc.ready {
				f.expectCondition(CondReady, True, "", "")
				f.expectPhase(PhaseReady)
			} else {
				f.expectCondition(CondReady, False, ReasonCredentialsInvalid, tc.message)
				f.expectPhase(PhaseDegraded)
			}
			if requests != 0 {
				t.Fatalf("the store in Workload Identity mode made %d requests to the bucket, want none", requests)
			}
		})
	}
}

// TestForeignPaths lists what a projection of another tool loses: under
// data every key but the one of the projection, and under the
// binaryData of a ConfigMap every key.
func TestForeignPaths(t *testing.T) {
	configMap := &corev1.ConfigMap{
		Data:       map[string]string{"ca.crt": "pem", "other": "x", "with/slash": "y"},
		BinaryData: map[string][]byte{"bin": []byte("b"), "ca.crt": []byte("c")},
	}
	paths := foreignPaths(configMap, CAKey)
	slices.Sort(paths)
	if got, want := strings.Join(paths, " "), "/binaryData/bin /binaryData/ca.crt /data/other /data/with~1slash"; got != want {
		t.Fatalf("the paths of the ConfigMap are %q, want %q", got, want)
	}
	secret := &corev1.Secret{Data: map[string][]byte{"credentials": []byte("f"), "db-password": []byte("p")}}
	if paths := foreignPaths(secret, ProjectionKey); len(paths) != 1 || paths[0] != "/data/db-password" {
		t.Fatalf("the paths of the Secret are %q, want the one key of another manager", paths)
	}
	if paths := foreignPaths(&corev1.ConfigMap{Data: map[string]string{"ca.crt": "pem"}}, CAKey); len(paths) != 0 {
		t.Fatalf("a ConfigMap of the projection alone loses %q", paths)
	}
}

// TestProjectedConfigMapKeepsItsKey projects a bundle whatever key of
// the source it was read from: the default key and a custom one.
func TestProjectedConfigMapKeepsItsKey(t *testing.T) {
	for _, key := range []*string{nil, stringPointer("root.pem")} {
		store := staticProjectionStore()
		store.Spec.CABundleConfigMapRef.Key = key
		object, _, err := ProjectedConfigMap(projectionWorker(), store, []byte("PEM"), sourceVersion{version: "12"}, sourceVersion{version: "30"}, testScheme(t))
		if err != nil {
			t.Fatal(err)
		}
		if len(object.Data) != 1 || object.Data[CAKey] != "PEM" {
			t.Fatalf("with the key %v of the source the ConfigMap holds %v, want the PEM under %s", key, object.Data, CAKey)
		}
	}
}
