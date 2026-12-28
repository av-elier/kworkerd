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

// TestForeignSourcePathsAndMergeMaps covers RFC 6901 escaping for managed
// <name>-source/<name>-env ConfigMaps and label/annotation merging used by
// atomic projection JSONPatches.
func TestForeignSourcePathsAndMergeMaps(t *testing.T) {
	configMap := &corev1.ConfigMap{
		Data:       map[string]string{"index.js": "js", "other": "x", "with/slash": "y"},
		BinaryData: map[string][]byte{"bin": []byte("b"), "index.js": []byte("c")},
	}
	paths := foreignSourcePaths(configMap, map[string]string{"index.js": "js"})
	slices.Sort(paths)
	if got, want := strings.Join(paths, " "), "/binaryData/bin /binaryData/index.js /data/other /data/with~1slash"; got != want {
		t.Fatalf("the paths of the ConfigMap are %q, want %q", got, want)
	}
	if paths := foreignSourcePaths(&corev1.ConfigMap{Data: map[string]string{"index.js": "js"}}, map[string]string{"index.js": "js"}); len(paths) != 0 {
		t.Fatalf("a clean source ConfigMap loses %q", paths)
	}
	merged := mergeStringMaps(map[string]string{"user": "keep", "k": "old"}, map[string]string{"k": "new"})
	if merged["user"] != "keep" || merged["k"] != "new" {
		t.Fatalf("mergeStringMaps = %v, want user=keep k=new", merged)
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
