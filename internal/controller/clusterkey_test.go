package controller

import (
	"encoding/hex"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

func clusterKeyTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func TestClusterKeyNameAndGeneration(t *testing.T) {
	worker := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "payments"}}
	if got := ClusterKeyName(worker); got != "payments-cluster-key" {
		t.Fatalf("ClusterKeyName = %q, want payments-cluster-key", got)
	}
	first, err := newClusterKey()
	if err != nil {
		t.Fatal(err)
	}
	second, err := newClusterKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{first, second} {
		if len(key) != ClusterKeyBytes*2 {
			t.Fatalf("key length = %d, want %d", len(key), ClusterKeyBytes*2)
		}
		if key != strings.ToLower(key) {
			t.Fatalf("key %q is not lowercase hex", key)
		}
		raw, err := hex.DecodeString(key)
		if err != nil || len(raw) != ClusterKeyBytes {
			t.Fatalf("key %q did not decode to %d bytes: %v", key, ClusterKeyBytes, err)
		}
	}
	if first == second {
		t.Fatal("two generated cluster keys were identical")
	}
}

func TestNewClusterKeySecret(t *testing.T) {
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "payments",
			UID:       types.UID("11111111-2222-3333-4444-555555555555"),
		},
	}
	hexKey := strings.Repeat("a", ClusterKeyBytes*2)
	secret, err := NewClusterKeySecret(worker, hexKey, clusterKeyTestScheme(t))
	if err != nil {
		t.Fatal(err)
	}
	if secret.Namespace != "prod" || secret.Name != "payments-cluster-key" {
		t.Fatalf("Secret metadata = %s/%s, want prod/payments-cluster-key", secret.Namespace, secret.Name)
	}
	if secret.Type != corev1.SecretTypeOpaque {
		t.Fatalf("Secret type = %q, want Opaque", secret.Type)
	}
	if secret.Immutable == nil || !*secret.Immutable {
		t.Fatal("Secret.Immutable must be true")
	}
	if got := string(secret.Data[ClusterKeyEntry]); got != hexKey || len(secret.Data) != 1 {
		t.Fatalf("Secret.Data = %v, want single key %q", secret.Data, ClusterKeyEntry)
	}
	for k, want := range map[string]string{
		ManagedByLabel: ManagedByValue,
		NameLabel:      "payments",
		ComponentLabel: ComponentClusterKey,
	} {
		if got := secret.Labels[k]; got != want {
			t.Errorf("label %s = %q, want %q", k, got, want)
		}
	}
	ref := metav1.GetControllerOf(secret)
	if ref == nil {
		t.Fatal("Secret has no controller OwnerReference")
	}
	if ref.Kind != "Worker" || ref.Name != "payments" || ref.UID != worker.UID {
		t.Errorf("OwnerReference = %+v, want Worker/payments (%s)", ref, worker.UID)
	}
	if ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Error("OwnerReference.BlockOwnerDeletion must be true")
	}
}

func TestKeyWasCreated(t *testing.T) {
	cases := []struct {
		name             string
		cond             *v1alpha1.Condition
		deploymentExists bool
		want             bool
	}{
		{name: "absent", cond: nil, want: false},
		{name: "absent with managed deployment", cond: nil, deploymentExists: true, want: true},
		{name: "True", cond: conditionPointer(NewCondition(CondClusterKeyReady, True, "", "exists")), want: true},
		{name: "False ClusterKeyMissing", cond: conditionPointer(NewCondition(CondClusterKeyReady, False, ReasonClusterKeyMissing, "missing")), want: true},
		{name: "False ForeignObject", cond: conditionPointer(NewCondition(CondClusterKeyReady, False, ReasonForeignObject, "foreign")), want: false},
		{name: "False ForeignObject with managed deployment", cond: conditionPointer(NewCondition(CondClusterKeyReady, False, ReasonForeignObject, "foreign")), deploymentExists: true, want: true},
		{name: "Unknown Reconciling", cond: conditionPointer(NewCondition(CondClusterKeyReady, Unknown, ReasonReconciling, "pending")), want: false},
		{name: "False ReconcileError", cond: conditionPointer(NewCondition(CondClusterKeyReady, False, ReasonReconcileError, "err")), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			worker := &v1alpha1.Worker{}
			if tc.cond != nil {
				worker.Status.Conditions = []v1alpha1.Condition{*tc.cond}
			}
			if got := keyWasCreated(worker, tc.deploymentExists); got != tc.want {
				t.Fatalf("keyWasCreated(%v) = %v, want %v", tc.deploymentExists, got, tc.want)
			}
		})
	}
}

func TestWorkerReady(t *testing.T) {
	storeOK := NewCondition(CondStoreReady, True, "", "store ready")
	storeBad := NewCondition(CondStoreReady, False, ReasonNamespaceNotAllowed, "denied")
	keyOK := NewCondition(CondClusterKeyReady, True, "", "key exists")
	keyMissing := NewCondition(CondClusterKeyReady, False, ReasonClusterKeyMissing, "key missing")
	keyForeign := NewCondition(CondClusterKeyReady, False, ReasonForeignObject, "key foreign")

	cases := []struct {
		name       string
		store, key v1alpha1.Condition
		status     string
		reason     string
		msg        string
	}{
		{name: "store fails wins over key ok", store: storeBad, key: keyOK, status: False, reason: ReasonNamespaceNotAllowed, msg: "denied"},
		{name: "store fails wins over key missing", store: storeBad, key: keyMissing, status: False, reason: ReasonNamespaceNotAllowed, msg: "denied"},
		{name: "key missing when store ok", store: storeOK, key: keyMissing, status: False, reason: ReasonClusterKeyMissing, msg: "key missing"},
		{name: "key foreign when store ok", store: storeOK, key: keyForeign, status: False, reason: ReasonForeignObject, msg: "key foreign"},
		{name: "both ok waits for fleet", store: storeOK, key: keyOK, status: Unknown, reason: ReasonReconciling, msg: fleetPendingMessage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveReady(tc.store, tc.key, nil, nil)
			if got.Type != CondReady || got.Status != tc.status || got.Reason != tc.reason || got.Message != tc.msg {
				t.Fatalf("deriveReady = (%s, %s, %s, %q), want (%s, %s, %s, %q)", got.Type, got.Status, got.Reason, got.Message, CondReady, tc.status, tc.reason, tc.msg)
			}
		})
	}
}
