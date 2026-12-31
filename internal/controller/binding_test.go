package controller

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

func TestBucketPrefix(t *testing.T) {
	got := BucketPrefix("s3://bucket/cluster-eu1", "team-a", "hello")
	if want := "s3://bucket/cluster-eu1/team-a/hello/"; got != want {
		t.Errorf("BucketPrefix = %q, want %q", got, want)
	}
	if got := BucketPrefix("s3://bucket/", "ns", "w"); got != "s3://bucket/ns/w/" {
		t.Errorf("a trailing slash of the bucket is dropped: got %q", got)
	}
}

func storeWith(policy *v1alpha1.AllowedNamespaces) *v1alpha1.ClusterStore {
	store := &v1alpha1.ClusterStore{}
	store.Spec.AllowedNamespaces = policy
	return store
}

func selectorPolicy(selector *v1alpha1.NamespaceSelector) *v1alpha1.AllowedNamespaces {
	from := "Selector"
	return &v1alpha1.AllowedNamespaces{From: &from, Selector: selector}
}

func allPolicy() *v1alpha1.AllowedNamespaces {
	from := "All"
	return &v1alpha1.AllowedNamespaces{From: &from}
}

func TestNamespaceAllowed(t *testing.T) {
	now := metav1.Now()
	live := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Labels: map[string]string{"kworkerd.io/enabled": "true", "team": "alpha"}}}
	deleting := live.DeepCopy()
	deleting.DeletionTimestamp = &now
	matchExpressions := func(operator string, values []string) []v1alpha1.NamespaceSelectorRequirement {
		return []v1alpha1.NamespaceSelectorRequirement{{Key: "team", Operator: operator, Values: values}}
	}
	for _, tc := range []struct {
		name      string
		store     *v1alpha1.ClusterStore
		namespace *corev1.Namespace
		want      bool
	}{
		{"no policy", storeWith(nil), live, true},
		{"All", storeWith(allPolicy()), live, true},
		{"All on a deleting namespace", storeWith(allPolicy()), deleting, false},
		{"no policy on a missing namespace", storeWith(nil), nil, false},
		{"matchLabels that match", storeWith(selectorPolicy(&v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"team": "alpha"}})), live, true},
		{"matchLabels that differ", storeWith(selectorPolicy(&v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"team": "beta"}})), live, false},
		{"In", storeWith(selectorPolicy(&v1alpha1.NamespaceSelector{MatchExpressions: matchExpressions("In", []string{"alpha", "beta"})})), live, true},
		{"NotIn", storeWith(selectorPolicy(&v1alpha1.NamespaceSelector{MatchExpressions: matchExpressions("NotIn", []string{"alpha"})})), live, false},
		{"Exists", storeWith(selectorPolicy(&v1alpha1.NamespaceSelector{MatchExpressions: matchExpressions("Exists", nil)})), live, true},
		{"DoesNotExist", storeWith(selectorPolicy(&v1alpha1.NamespaceSelector{MatchExpressions: matchExpressions("DoesNotExist", nil)})), live, false},
		{"a selector that fails closed", storeWith(selectorPolicy(&v1alpha1.NamespaceSelector{MatchExpressions: []v1alpha1.NamespaceSelectorRequirement{{Key: "team", Operator: "In"}}})), live, false},
		{"Selector without a selector", storeWith(&v1alpha1.AllowedNamespaces{From: ptrTo("Selector")}), live, false},
	} {
		if got := NamespaceAllowed(tc.store, tc.namespace); got != tc.want {
			t.Errorf("%s: NamespaceAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func ptrTo(value string) *string { return &value }

func TestDefaultStore(t *testing.T) {
	plain := func(name string) v1alpha1.ClusterStore {
		store := v1alpha1.ClusterStore{}
		store.SetName(name)
		return store
	}
	def := func(name string) v1alpha1.ClusterStore {
		store := plain(name)
		store.Spec.IsDefault = ptr.To(true)
		return store
	}
	if store, reason := DefaultStore([]v1alpha1.ClusterStore{plain("a"), plain("b")}); store != nil || reason != ReasonNoDefaultStore {
		t.Errorf("no default: got %v, %q", store, reason)
	}
	if store, reason := DefaultStore([]v1alpha1.ClusterStore{plain("a"), def("b"), plain("c")}); store == nil || store.GetName() != "b" || reason != "" {
		t.Errorf("one default: got %v, %q", store, reason)
	}
	if store, reason := DefaultStore([]v1alpha1.ClusterStore{def("a"), def("b")}); store != nil || reason != ReasonAmbiguousDefault {
		t.Errorf("two defaults: got %v, %q", store, reason)
	}
	// isDefault false is not a default.
	flagged := plain("a")
	flagged.Spec.IsDefault = ptr.To(false)
	if store, reason := DefaultStore([]v1alpha1.ClusterStore{flagged}); store != nil || reason != ReasonNoDefaultStore {
		t.Errorf("isDefault false: got %v, %q", store, reason)
	}
}

func TestReferencesAndCount(t *testing.T) {
	pinnedTo := func(name string) *v1alpha1.Worker {
		worker := &v1alpha1.Worker{}
		worker.Status.StoreName = ptrTo(name)
		return worker
	}
	naming := func(name string) *v1alpha1.Worker {
		worker := &v1alpha1.Worker{}
		worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptrTo(name)}
		return worker
	}
	workers := []v1alpha1.Worker{*pinnedTo("prod"), *naming("prod"), *pinnedTo("other"), *naming("other"), {}}
	// A Worker pinned to prod whose storeRef names prod too counts once.
	both := pinnedTo("prod")
	both.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptrTo("prod")}
	workers = append(workers, *both)
	if got := CountReferences(workers, "prod"); got != 3 {
		t.Errorf("CountReferences = %d, want 3", got)
	}
	// StoresOf names both stores of a Worker in StoreMismatch, each
	// once, and none for a Worker that names no store.
	mismatch := pinnedTo("prod")
	mismatch.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: ptrTo("other")}
	if got := StoresOf(mismatch); !slices.Equal(got, []string{"prod", "other"}) {
		t.Errorf("StoresOf of a Worker in StoreMismatch = %q", got)
	}
	if got := StoresOf(both); !slices.Equal(got, []string{"prod"}) {
		t.Errorf("StoresOf of a Worker pinned to the store it names = %q", got)
	}
	if got := StoresOf(&v1alpha1.Worker{}); len(got) != 0 {
		t.Errorf("StoresOf of a Worker without a store = %q", got)
	}
}

func TestStoreCondition(t *testing.T) {
	now := metav1.Now()
	deleting := &v1alpha1.ClusterStore{}
	deleting.SetName("prod")
	deleting.DeletionTimestamp = &now
	if got := StoreCondition(deleting); got.Status != False || got.Reason != ReasonStoreTerminating {
		t.Errorf("a deleting store: got %+v", got)
	}
	if got := StoreCondition(&v1alpha1.ClusterStore{}); got.Status != Unknown || got.Reason != ReasonReconciling {
		t.Errorf("a store without Ready: got %+v", got)
	}
	withReady := func(condition v1alpha1.Condition) *v1alpha1.ClusterStore {
		store := &v1alpha1.ClusterStore{}
		store.Status.Conditions = []v1alpha1.Condition{condition}
		return store
	}
	if got := StoreCondition(withReady(NewCondition(CondReady, Unknown, ReasonReconciling, "x"))); got.Status != Unknown || got.Reason != ReasonReconciling {
		t.Errorf("a store whose Ready is Unknown: got %+v", got)
	}
	if got := StoreCondition(withReady(NewCondition(CondReady, True, "", "x"))); got.Status != True || got.Reason != "" {
		t.Errorf("a ready store: got %+v", got)
	}
	if got := StoreCondition(withReady(NewCondition(CondReady, False, ReasonBucketUnreachable, "dial"))); got.Status != False || got.Reason != ReasonBucketUnreachable || !strings.Contains(got.Message, "dial") {
		t.Errorf("a store that is not ready: got %+v", got)
	}
	if got := StoreCondition(withReady(NewCondition(CondReady, False, "", "x"))); got.Reason != ReasonReconcileError {
		t.Errorf("a store that is not ready without a reason: got %+v", got)
	}
	conditions := WorkerConditions(withReady(NewCondition(CondReady, True, "", "x")))
	if ready := FindCondition(conditions, CondReady); ready == nil || ready.Status != Unknown || ready.Reason != ReasonReconciling || ready.Message != fleetPendingMessage {
		t.Errorf("Ready of a Worker whose store is ready: got %+v", ready)
	}
	conditions = WorkerConditions(deleting)
	if ready := FindCondition(conditions, CondReady); ready == nil || ready.Status != False || ready.Reason != ReasonStoreTerminating {
		t.Errorf("Ready of a Worker whose store is terminating: got %+v", ready)
	}
}

// TestFailureMessagesHoldNoCount pins the rule that a message holds
// nothing that varies between attempts.
func TestFailureMessagesHoldNoCount(t *testing.T) {
	for name, conditions := range map[string][]v1alpha1.Condition{
		"missing":   storeMissing("prod"),
		"terminate": storeTerminating("prod"),
		"namespace": namespaceNotAdmitted("team-a", "prod"),
		"mismatch":  storeMismatch("a", "b"),
		"nodefault": noDefault(ReasonNoDefaultStore),
		"ambiguous": noDefault(ReasonAmbiguousDefault),
	} {
		for _, condition := range conditions {
			if condition.Message == "" || strings.ContainsAny(condition.Message, "0123456789") {
				t.Errorf("%s: the message %q is empty or holds a digit", name, condition.Message)
			}
		}
	}
	// The bucket mismatch names two URIs, which may hold digits; it holds
	// nothing else that varies.
	if got := bucketMismatch("prod", "s3://other", "s3://prod/ns/w/")[0].Message; got != "ClusterStore prod has the bucket s3://other, which does not give the pinned prefix s3://prod/ns/w/" {
		t.Errorf("the message of a bucket mismatch is %q", got)
	}
	if got := heldMessage("prod"); got != "ClusterStore prod is under deletion and is held by the Workers that reference it" {
		t.Errorf("the message of a held store is %q", got)
	}
}

func TestClaimPatch(t *testing.T) {
	body, err := claimPatch("12", "uid-prod", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var patch []map[string]json.RawMessage
	if err := json.Unmarshal(body, &patch); err != nil {
		t.Fatal(err)
	}
	if len(patch) != 4 {
		t.Fatalf("the claim holds %d operations, want 4: %s", len(patch), body)
	}
	// The UID test comes first: a store deleted and created again under
	// the same name holds another UID and is never claimed (#15).
	if string(patch[0]["value"]) != `"uid-prod"` || patch[0]["op"] == nil || string(patch[0]["path"]) != `"/metadata/uid"` {
		t.Errorf("the first operation is not the test of the UID: %s", body)
	}
	if string(patch[1]["value"]) != `"12"` || patch[1]["op"] == nil || string(patch[1]["path"]) != `"/metadata/resourceVersion"` {
		t.Errorf("the second operation is not the test of the version: %s", body)
	}
	// The null of the deletion test must be written out.
	if string(patch[2]["value"]) != "null" || string(patch[2]["path"]) != `"/metadata/deletionTimestamp"` {
		t.Errorf("the third operation is not the test of the deletion: %s", body)
	}
	if string(patch[3]["path"]) != `"/metadata/finalizers"` || string(patch[3]["value"]) != `["kworkerd.io/in-use"]` {
		t.Errorf("the fourth operation does not set the finalizer: %s", body)
	}
	body, err = claimPatch("12", "uid-prod", []string{"other.io/keep"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &patch); err != nil {
		t.Fatal(err)
	}
	if len(patch) != 3 {
		t.Errorf("a store that holds the finalizer is claimed by %d operations, want 3: %s", len(patch), body)
	}
}
