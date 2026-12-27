package controller

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const (
	probeNamespace      = "kworkerd-system"
	staticProbeInterval = 60 * time.Second
)

// staticStore returns a store whose bucket is the fake of the probe,
// on http, with credentials in the Secret of the namespace of the
// credentials.
func staticStore(t *testing.T, fake *countingFake) *v1alpha1.ClusterStore {
	t.Helper()
	endpoint := fake.server.URL
	return namedStore("static", func(store *v1alpha1.ClusterStore) {
		store.Spec.Bucket = "s3://kworkerd-probe/base"
		store.Spec.Endpoint = &endpoint
		store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: "static", Namespace: probeNamespace}
	})
}

func credentialsSecret(mutate func(*corev1.Secret)) *corev1.Secret {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "static", Namespace: probeNamespace, ResourceVersion: "100"},
		Data: map[string][]byte{
			"AWS_ACCESS_KEY_ID":     []byte("AKIAIOSFODNN7EXAMPLE"),
			"AWS_SECRET_ACCESS_KEY": []byte("wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"),
		},
	}
	if mutate != nil {
		mutate(secret)
	}
	return secret
}

// storeFixture is a reconciler on fake clients, the store it reconciles,
// and what counts its writes and the requests of its probe.
type storeFixture struct {
	t        *testing.T
	r        *ClusterStoreReconciler
	store    *v1alpha1.ClusterStore
	direct   ctrlclient.Client
	writes   int32
	requests *int32
	now      time.Time
}

// newStoreFixture builds the reconciler of store with the other objects
// on the fake clients, a clock the test moves, and a probe that counts
// its requests. interval is the probe interval of the options.
func newStoreFixture(t *testing.T, store *v1alpha1.ClusterStore, interval time.Duration, objects ...ctrlclient.Object) *storeFixture {
	t.Helper()
	f := &storeFixture{t: t, store: store, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	all := append([]ctrlclient.Object{store}, objects...)
	// The fake client hands out resource versions in creation order.
	c := indexedBuilder(t, all...).WithInterceptorFuncs(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c ctrlclient.Client, name string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
			if name == "status" && obj.GetNamespace() == "" {
				atomic.AddInt32(&f.writes, 1)
			}
			return c.SubResource(name).Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	f.r = NewClusterStoreReconciler(c, c, testScheme(t), StoreProbeOptions{
		Interval:             interval,
		CredentialsNamespace: probeNamespace,
		AllowHTTP:            true,
	})
	f.r.now = func() time.Time { return f.now }
	f.direct = c
	return f
}

// (The s3Fake of the probe tests starts its own server; the fixture
// wraps it to count every request, those the fake refuses included.)
type countingFake struct {
	*s3Fake
	server *httptest.Server
}

func newCountingFake(t *testing.T, fault string, counter *int32) *countingFake {
	t.Helper()
	fake, _ := newS3Fake(t, fault)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(counter, 1)
		fake.handler(w, r)
	}))
	t.Cleanup(server.Close)
	return &countingFake{s3Fake: fake, server: server}
}

func (f *storeFixture) reconcile() reconcile.Result {
	f.t.Helper()
	result, err := f.r.Reconcile(f.t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(f.store)})
	if err != nil {
		f.t.Fatalf("the reconcile returned %v", err)
	}
	if err := f.direct.Get(f.t.Context(), ctrlclient.ObjectKeyFromObject(f.store), f.store); err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *storeFixture) writesSoFar() int32   { return atomic.LoadInt32(&f.writes) }
func (f *storeFixture) requestsSoFar() int32 { return atomic.LoadInt32(f.requests) }

// expectCondition requires the condition of a type on the store.
func (f *storeFixture) expectCondition(conditionType, status, reason, message string) {
	f.t.Helper()
	condition := FindCondition(f.store.Status.Conditions, conditionType)
	if condition == nil || condition.Status != status || condition.Reason != reason || !strings.Contains(condition.Message, message) {
		f.t.Fatalf("%s is %+v, want %s/%s %q", conditionType, condition, status, reason, message)
	}
	if condition.ObservedGeneration == nil || *condition.ObservedGeneration != f.store.Generation {
		f.t.Fatalf("%s observed generation %v, want %d", conditionType, condition.ObservedGeneration, f.store.Generation)
	}
}

func (f *storeFixture) expectPhase(phase string) {
	f.t.Helper()
	if f.store.Status.Phase == nil || *f.store.Status.Phase != phase {
		f.t.Fatalf("the phase is %v, want %s", f.store.Status.Phase, phase)
	}
}

func TestReportOfWorkloadIdentityStore(t *testing.T) {
	store := namedStore("identity", nil)
	f := newStoreFixture(t, store, staticProbeInterval)
	if result := f.reconcile(); result.RequeueAfter != 0 {
		t.Fatalf("a store in Workload Identity mode asks to be reconciled again in %s, want never", result.RequeueAfter)
	}
	f.expectCondition(CondBucketReachable, Unknown, ReasonProbedByWorkloadPods, "the bucket s3://identity/eu-1 is probed by each workerd pod on its start")
	f.expectCondition(CondReady, True, "", "")
	f.expectPhase(PhaseReady)
	if f.store.Status.LastProbedAt != nil {
		t.Fatalf("status.lastProbedAt is %s, want it not written", *f.store.Status.LastProbedAt)
	}
	if wrote := f.writesSoFar(); wrote != 1 {
		t.Fatalf("the first reconcile wrote the status %d times, want 1", wrote)
	}
	// Nothing changed: the second reconcile writes nothing.
	f.now = f.now.Add(time.Second)
	f.reconcile()
	if wrote := f.writesSoFar(); wrote != 1 {
		t.Fatalf("a reconcile with nothing to change wrote the status %d times, want 1 in total", wrote)
	}
}

func TestReportOfStaticStore(t *testing.T) {
	base := "the bucket s3://kworkerd-probe/base"
	for _, tc := range []struct {
		name        string
		fault       string
		secret      *corev1.Secret
		mutateStore func(*v1alpha1.ClusterStore)
		allowHTTP   bool
		reachable   string
		reason      string
		message     string
		phase       string
	}{
		{"a bucket that honours the conditional writes", "", credentialsSecret(nil), nil, true, True, "", "", PhaseReady},
		{"a server that ignores the preconditions", "ignores-conditions", credentialsSecret(nil), nil, true, False, ReasonBucketUnreachable,
			base + " cannot be used: the create-only put that must be refused of the probe answered HTTP 200", PhaseDegraded},
		{"a bucket that answers with a redirect", "redirect", credentialsSecret(nil), nil, true, False, ReasonBucketUnreachable,
			base + " cannot be used: the read of the probe answered HTTP 307", PhaseDegraded},
		{"a wrong secret key", "", credentialsSecret(func(s *corev1.Secret) {
			s.Data["AWS_SECRET_ACCESS_KEY"] = []byte("another-secret")
		}), nil, true, Unknown, ReasonCredentialsInvalid,
			base + " refused the credentials: the read of the probe answered HTTP 403", PhaseDegraded},
		{"a Secret in another namespace", "", func() *corev1.Secret {
			s := credentialsSecret(nil)
			s.Namespace = "default"
			return s
		}(), func(store *v1alpha1.ClusterStore) {
			store.Spec.CredentialsSecretRef.Namespace = "default"
		}, true, Unknown, ReasonCredentialsInvalid,
			"the Secret default/static of the credentials is outside the namespace of the credentials, kworkerd-system", PhaseDegraded},
		{"a service-account token", "", func() *corev1.Secret {
			s := credentialsSecret(nil)
			s.Type = corev1.SecretTypeServiceAccountToken
			return s
		}(), nil, true, Unknown, ReasonCredentialsInvalid, "is a service-account token", PhaseDegraded},
		{"an empty value", "", credentialsSecret(func(s *corev1.Secret) {
			s.Data["AWS_ACCESS_KEY_ID"] = []byte("")
		}), nil, true, Unknown, ReasonCredentialsInvalid, "holds an empty value for AWS_ACCESS_KEY_ID", PhaseDegraded},
		{"a key that is not documented", "", credentialsSecret(func(s *corev1.Secret) {
			s.Data["EXTRA"] = []byte("value")
		}), nil, true, Unknown, ReasonCredentialsInvalid,
			"the Secret kworkerd-system/static of the credentials holds the key EXTRA, which is not documented for s3://", PhaseDegraded},
		{"two keys that are not documented, named in order", "", credentialsSecret(func(s *corev1.Secret) {
			s.Data["ZZZ"] = []byte("last")
			s.Data["AAA"] = []byte("first")
		}), nil, true, Unknown, ReasonCredentialsInvalid,
			"the Secret kworkerd-system/static of the credentials holds the key AAA, which is not documented for s3://", PhaseDegraded},
		{"a value with a line break inside", "", credentialsSecret(func(s *corev1.Secret) {
			s.Data["AWS_SECRET_ACCESS_KEY"] = []byte("first\nsecond")
		}), nil, true, Unknown, ReasonCredentialsInvalid,
			"holds a value of AWS_SECRET_ACCESS_KEY with a line break inside", PhaseDegraded},
		{"values that end with a line break, as a file made by an editor", "", credentialsSecret(func(s *corev1.Secret) {
			s.Data["AWS_ACCESS_KEY_ID"] = append(s.Data["AWS_ACCESS_KEY_ID"], '\n')
			s.Data["AWS_SECRET_ACCESS_KEY"] = append(s.Data["AWS_SECRET_ACCESS_KEY"], '\r', '\n')
			s.Data["AWS_SESSION_TOKEN"] = []byte("")
		}), nil, true, True, "", "", PhaseReady},
		{"a missing key", "", credentialsSecret(func(s *corev1.Secret) {
			delete(s.Data, "AWS_SECRET_ACCESS_KEY")
		}), nil, true, Unknown, ReasonCredentialsInvalid, "lacks the key AWS_SECRET_ACCESS_KEY", PhaseDegraded},
		{"a missing CA bundle", "", credentialsSecret(nil), func(store *v1alpha1.ClusterStore) {
			store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: "ca", Namespace: probeNamespace}
		}, true, Unknown, ReasonCredentialsInvalid, "the ConfigMap kworkerd-system/ca of the CA bundle was not found", PhaseDegraded},
		{"an http endpoint the flag refuses", "", credentialsSecret(nil), nil, false, False, ReasonBucketUnreachable,
			"cannot be used: the endpoint of the store is on http", PhaseDegraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests int32
			fake := newCountingFake(t, tc.fault, &requests)
			store := staticStore(t, fake)
			if tc.mutateStore != nil {
				tc.mutateStore(store)
			}
			f := newStoreFixture(t, store, staticProbeInterval, tc.secret)
			f.requests = &requests
			if !tc.allowHTTP {
				f.r.probe.AllowHTTP = false
			}
			result := f.reconcile()
			f.expectCondition(CondBucketReachable, tc.reachable, tc.reason, tc.message)
			if tc.reachable == True {
				f.expectCondition(CondReady, True, "", "")
			} else if tc.reason == ReasonCredentialsInvalid {
				f.expectCondition(CondReady, False, ReasonCredentialsInvalid, tc.message)
			} else {
				f.expectCondition(CondReady, False, ReasonBucketUnreachable, tc.message)
			}
			f.expectPhase(tc.phase)
			if result.RequeueAfter != staticProbeInterval {
				t.Fatalf("the store asks to be probed again in %s, want %s", result.RequeueAfter, staticProbeInterval)
			}
			switch {
			case tc.reachable == True:
				if got := f.requestsSoFar(); got != 6 {
					t.Errorf("the probe made %d requests, want 6", got)
				}
			case tc.reason == ReasonCredentialsInvalid && !strings.Contains(tc.message, "refused the credentials"):
				if got := f.requestsSoFar(); got != 0 {
					t.Errorf("the controller made %d requests to the bucket with credentials it cannot use, want 0", got)
				}
			case tc.name == "an http endpoint the flag refuses":
				if got := f.requestsSoFar(); got != 0 {
					t.Errorf("the controller made %d requests to an http endpoint it refuses, want 0", got)
				}
			}
		})
	}
}

// TestReportProbesOncePerInterval moves the clock of the reconciler:
// a static store is probed when it is first reconciled, not before the
// interval has passed, again once it has, and at once when its Secret
// or its spec changed.
func TestReportProbesOncePerInterval(t *testing.T) {
	var requests int32
	fake := newCountingFake(t, "", &requests)
	store := staticStore(t, fake)
	secret := credentialsSecret(nil)
	f := newStoreFixture(t, store, staticProbeInterval, secret)
	f.requests = &requests
	result := f.reconcile()
	if got := f.requestsSoFar(); got != 6 {
		t.Fatalf("the first probe made %d requests, want 6", got)
	}
	if result.RequeueAfter != staticProbeInterval {
		t.Fatalf("the store asks to be probed again in %s, want the interval", result.RequeueAfter)
	}
	writes := f.writesSoFar()

	// Halfway through the interval: no request, no write, and the
	// remaining time is what the reconcile asks for.
	f.now = f.now.Add(20 * time.Second)
	result = f.reconcile()
	if got := f.requestsSoFar(); got != 6 {
		t.Fatalf("before the interval passed the controller made %d requests, want 6 in total", got)
	}
	if f.writesSoFar() != writes {
		t.Fatalf("before the interval passed the controller wrote the status %d times, want 0", f.writesSoFar()-writes)
	}
	if want := staticProbeInterval - 20*time.Second; result.RequeueAfter != want {
		t.Fatalf("the store asks to be probed again in %s, want %s: what is left of the interval", result.RequeueAfter, want)
	}

	// The interval has passed: one probe, and one write only if the
	// status changed, which it did not.
	f.now = f.now.Add(staticProbeInterval)
	result = f.reconcile()
	if got := f.requestsSoFar(); got != 12 {
		t.Fatalf("after the interval passed the controller made %d requests, want 12 in total", got)
	}
	if f.writesSoFar() != writes {
		t.Fatalf("a probe that found the same answer wrote the status %d times, want 0", f.writesSoFar()-writes)
	}

	// The Secret changed: the next reconcile probes, before the interval.
	changed := credentialsSecret(nil)
	if err := f.direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(changed), changed); err != nil {
		t.Fatal(err)
	}
	changed.Data["AWS_SESSION_TOKEN"] = []byte("a-session-token")
	if err := f.direct.Update(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Second)
	f.reconcile()
	if got := f.requestsSoFar(); got != 18 {
		t.Fatalf("after its Secret changed the controller made %d requests, want 18 in total", got)
	}

	// The spec changed: the next generation probes at once. The fake
	// client does not move metadata.generation itself, as an API server
	// does on a change of the spec, so the test sets it.
	current := &v1alpha1.ClusterStore{}
	if err := f.direct.Get(t.Context(), types.NamespacedName{Name: store.GetName()}, current); err != nil {
		t.Fatal(err)
	}
	region := "eu-west-1"
	current.Spec.Region = &region
	current.Generation++
	if err := f.direct.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Second)
	f.reconcile()
	if got := f.requestsSoFar(); got != 24 {
		t.Fatalf("after its spec changed the controller made %d requests, want 24 in total", got)
	}

	// With the periodic probe off, nothing probes the store again before
	// its Secret or its spec changes.
	off := newStoreFixture(t, current, 0, changed)
	off.requests = &requests
	if result := off.reconcile(); result.RequeueAfter != 0 {
		t.Fatalf("with the periodic probe off the store asks to be probed again in %s, want never", result.RequeueAfter)
	}
	after := f.requestsSoFar()
	off.now = off.now.Add(time.Hour)
	off.reconcile()
	if got := f.requestsSoFar(); got != after {
		t.Fatalf("with the periodic probe off the controller made %d requests after an hour, want 0", got-after)
	}
}

func TestReportOfSecondDefaultStore(t *testing.T) {
	first := namedStore("first", func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = boolPointer(true) })
	second := namedStore("second", func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = boolPointer(true) })
	f := newStoreFixture(t, first, staticProbeInterval, second)
	f.reconcile()
	f.expectCondition(CondReady, False, ReasonAmbiguousDefault, "more than one ClusterStore is the default")
	f.expectCondition(CondBucketReachable, Unknown, ReasonProbedByWorkloadPods, "")
	f.expectPhase(PhaseDegraded)
	// The Worker bound to such a store by name is ready all the same.
	condition := StoreCondition(f.store)
	if condition.Status != True || condition.Reason != "" {
		t.Fatalf("the StoreReady of a Worker bound to an ambiguous default is %+v, want True", condition)
	}
	// The other default goes: the store is the only default again and
	// the next reconcile restores it, with no probe in between.
	if err := f.direct.Delete(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	f.expectCondition(CondReady, True, "", "")
	f.expectPhase(PhaseReady)
}

// TestStoreConditionOfAmbiguousDefault pins that a Worker bound to a
// store that is one of several defaults follows the BucketReachable of
// the store, not the reason of its Ready.
func TestStoreConditionOfAmbiguousDefault(t *testing.T) {
	for _, tc := range []struct {
		reachable v1alpha1.Condition
		status    string
		reason    string
	}{
		{NewCondition(CondBucketReachable, True, "", "honours"), True, ""},
		{NewCondition(CondBucketReachable, Unknown, ReasonProbedByWorkloadPods, "pods"), True, ""},
		{NewCondition(CondBucketReachable, False, ReasonBucketUnreachable, "down"), False, ReasonBucketUnreachable},
		{NewCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, "bad"), False, ReasonCredentialsInvalid},
	} {
		store := namedStore("ambiguous", func(store *v1alpha1.ClusterStore) {
			store.Status.Conditions = []v1alpha1.Condition{
				NewCondition(CondReady, False, ReasonAmbiguousDefault, "more than one ClusterStore is the default"),
				tc.reachable,
			}
		})
		got := StoreCondition(store)
		if got.Status != tc.status || got.Reason != tc.reason {
			t.Errorf("with BucketReachable %s/%s the StoreReady is %s/%s, want %s/%s", tc.reachable.Status, tc.reachable.Reason, got.Status, got.Reason, tc.status, tc.reason)
		}
	}
}

func boolPointer(value bool) *bool { return &value }

func TestStoreEventsReachItselfOnlyOnChanges(t *testing.T) {
	live := namedStore("live", nil)
	deleting := live.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	probed := live.DeepCopy()
	probed.Status.Conditions = []v1alpha1.Condition{NewCondition(CondReady, True, "", "ready")}
	claimed := live.DeepCopy()
	claimed.Finalizers = []string{InUseFinalizer}
	changed := live.DeepCopy()
	changed.Generation = 2
	for _, tc := range []struct {
		name string
		old  *v1alpha1.ClusterStore
		new  *v1alpha1.ClusterStore
		want bool
	}{
		{"a status it wrote", live, probed, false},
		{"a finalizer", live, claimed, false},
		{"a label", live, func() *v1alpha1.ClusterStore {
			labelled := live.DeepCopy()
			labelled.Labels = map[string]string{"changed": "true"}
			return labelled
		}(), false},
		{"a new generation", live, changed, true},
		{"the beginning of a deletion", live, deleting, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := storeChanged().UpdateFunc(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: tc.old, ObjectNew: tc.new}); got != tc.want {
				t.Errorf("the update reaches the store: %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDefaultEventsReachOtherDefaults(t *testing.T) {
	plain := namedStore("plain", nil)
	madeDefault := plain.DeepCopy()
	madeDefault.Spec.IsDefault = boolPointer(true)
	probed := madeDefault.DeepCopy()
	probed.Status.Conditions = []v1alpha1.Condition{NewCondition(CondReady, True, "", "ready")}
	now := metav1.Now()
	deleting := madeDefault.DeepCopy()
	deleting.DeletionTimestamp = &now
	for _, tc := range []struct {
		name string
		old  *v1alpha1.ClusterStore
		new  *v1alpha1.ClusterStore
		want bool
	}{
		{"a status", madeDefault, probed, false},
		{"a label", plain, func() *v1alpha1.ClusterStore {
			labelled := plain.DeepCopy()
			labelled.Labels = map[string]string{"changed": "true"}
			return labelled
		}(), false},
		{"a spec change", plain, func() *v1alpha1.ClusterStore {
			changed := plain.DeepCopy()
			changed.Generation = 2
			return changed
		}(), false},
		{"a store that becomes the default", plain, madeDefault, true},
		{"a store that stops being the default", madeDefault, plain, true},
		{"the beginning of a deletion", madeDefault, deleting, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := defaultChanged().UpdateFunc(event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: tc.old, ObjectNew: tc.new}); got != tc.want {
				t.Errorf("the update reaches the other defaults: %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOtherDefaultStoresAreMapped(t *testing.T) {
	changed := namedStore("changed", func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = boolPointer(true) })
	other := namedStore("other", func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = boolPointer(true) })
	third := namedStore("third", func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = boolPointer(true) })
	plain := namedStore("plain", nil)
	reader := indexedBuilder(t, changed, other, third, plain).Build()
	got := otherDefaultStores(reader)(t.Context(), changed)
	names := []string{}
	for _, request := range got {
		names = append(names, request.Name)
	}
	if len(names) != 2 || strings.Join(names, ",") != "other,third" {
		t.Fatalf("the event on %s reaches %v, want other and third", changed.GetName(), names)
	}
	// An event on a store that is not the default still reaches the
	// defaults: whether they are the only default may depend on it.
	got = otherDefaultStores(reader)(t.Context(), plain)
	if len(got) != 3 {
		t.Fatalf("the event on %s reaches %d stores, want the three defaults", plain.GetName(), len(got))
	}
}

// TestReportOfGCSStore probes a gs:// store against the fake of the
// JSON API: the controller reads the key of the service account from
// the Secret, exchanges an assertion for a token, and reports the six
// requests as it does for S3.
func TestReportOfGCSStore(t *testing.T) {
	bucket := &gcsFake{generation: 10}
	bucketServer := httptest.NewServer(http.HandlerFunc(bucket.handler))
	t.Cleanup(bucketServer.Close)
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || r.Form.Get("assertion") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"probe-token","expires_in":3600}`))
	}))
	t.Cleanup(tokens.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	account := fmt.Sprintf(`{"client_email":"probe@example.iam.gserviceaccount.com","private_key":%s}`, strconv.Quote(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))))
	secret := credentialsSecret(func(s *corev1.Secret) {
		s.Data = map[string][]byte{"GOOGLE_APPLICATION_CREDENTIALS_JSON": []byte(account)}
	})
	store := namedStore("gcs", func(store *v1alpha1.ClusterStore) {
		store.Spec.Bucket = "gs://bkt/base"
		store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: "static", Namespace: probeNamespace}
	})
	f := newStoreFixture(t, store, staticProbeInterval, secret)
	f.r.tokens.TokenURL = tokens.URL
	f.r.targets = func(store *v1alpha1.ClusterStore, roots *x509.CertPool) (*BucketTarget, *GCSTarget, error) {
		_, gcs, err := Targets(store, defaultRegion, roots, true)
		if gcs != nil {
			gcs.BaseURL = bucketServer.URL
			gcs.HTTP = bucketServer.Client()
		}
		return nil, gcs, err
	}
	f.reconcile()
	f.expectCondition(CondBucketReachable, True, "", "the bucket gs://bkt/base")
	f.expectCondition(CondReady, True, "", "")
	f.expectPhase(PhaseReady)
	if bucket.exists {
		t.Fatalf("the probe left its object behind")
	}
	bucket.mutex.Lock()
	writes := 0
	for _, step := range bucket.trail {
		if strings.HasPrefix(step, http.MethodPost+" ") || strings.HasPrefix(step, http.MethodDelete+" ") {
			writes++
		}
	}
	bucket.mutex.Unlock()
	if writes != 5 {
		t.Fatalf("the probe made %d uploads and deletes, want 5: four uploads and one delete", writes)
	}

	// A key that does not parse is refused before any request.
	broken := credentialsSecret(func(s *corev1.Secret) {
		s.Data = map[string][]byte{"GOOGLE_APPLICATION_CREDENTIALS_JSON": []byte("{not json")}
	})
	other := namedStore("gcs-broken", func(store *v1alpha1.ClusterStore) {
		store.Spec.Bucket = "gs://bkt/other"
		store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: "static", Namespace: probeNamespace}
	})
	g := newStoreFixture(t, other, staticProbeInterval, broken)
	g.reconcile()
	g.expectCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, "does not parse as a key of a service account")
	g.expectPhase(PhaseDegraded)
}

// caBundle is a ConfigMap of the namespace of the credentials.
func caBundle(name, key string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: probeNamespace, ResourceVersion: "200"},
		Data:       map[string]string{key: data[key]},
	}
}

// tlsFake starts the fake of the probe tests behind TLS with a
// certificate nothing trusts by default.
func tlsFake(t *testing.T, counter *int32) (*countingFake, []byte) {
	t.Helper()
	inner, _ := newS3Fake(t, "")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(counter, 1)
		inner.handler(w, r)
	}))
	t.Cleanup(server.Close)
	return &countingFake{s3Fake: inner, server: server}, server.TLS.Certificates[0].Certificate[0]
}

// TestReportTrustsTheCABundle probes a store behind a private
// certificate: the CA bundle of the store is what makes the endpoint
// trusted, and a bundle that cannot be used is refused before any
// request.
func TestReportTrustsTheCABundle(t *testing.T) {
	var requests int32
	fake, certificate := tlsFake(t, &requests)
	pemCertificate := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}))
	publicKey := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: certificate}))
	endpoint := fake.server.URL
	withBundle := func(name, key string, bundle *corev1.ConfigMap, mutate func(*v1alpha1.ClusterStore)) *storeFixture {
		store := namedStore(name, func(store *v1alpha1.ClusterStore) {
			store.Spec.Bucket = "s3://kworkerd-probe/base"
			store.Spec.Endpoint = &endpoint
			store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: "static", Namespace: probeNamespace}
			store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: bundle.GetName(), Namespace: bundle.GetNamespace(), Key: ptr.To(key)}
			if mutate != nil {
				mutate(store)
			}
		})
		objects := []ctrlclient.Object{credentialsSecret(nil)}
		// A bundle without a version is one the test does not create.
		if bundle.GetResourceVersion() != "" {
			objects = append(objects, bundle)
		}
		f := newStoreFixture(t, store, staticProbeInterval, objects...)
		f.requests = &requests
		return f
	}

	// Without the bundle the endpoint is not trusted.
	bare := namedStore("bare-tls", func(store *v1alpha1.ClusterStore) {
		store.Spec.Bucket = "s3://kworkerd-probe/base"
		store.Spec.Endpoint = &endpoint
		store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Name: "static", Namespace: probeNamespace}
	})
	f := newStoreFixture(t, bare, staticProbeInterval, credentialsSecret(nil))
	f.requests = &requests
	f.reconcile()
	f.expectCondition(CondBucketReachable, False, ReasonBucketUnreachable, "cannot be used")
	f.expectPhase(PhaseDegraded)

	// The certificate of the server in the bundle, under the default key:
	// the probe passes over TLS.
	good := withBundle("good-ca", "ca.crt", caBundle("good-ca", "ca.crt", map[string]string{"ca.crt": pemCertificate}), nil)
	before := atomic.LoadInt32(&requests)
	good.reconcile()
	good.expectCondition(CondBucketReachable, True, "", "")
	good.expectCondition(CondReady, True, "", "")
	good.expectPhase(PhaseReady)
	if got := atomic.LoadInt32(&requests) - before; got != 6 {
		good.t.Fatalf("the probe over TLS made %d requests, want 6", got)
	}

	// The bundle is part of the gate: a ConfigMap that changed is probed
	// again at once, before the interval.
	changed := &corev1.ConfigMap{}
	if err := good.direct.Get(t.Context(), ctrlclient.ObjectKey{Namespace: probeNamespace, Name: "good-ca"}, changed); err != nil {
		t.Fatal(err)
	}
	changed.Data["ca.crt"] = pemCertificate + "\n"
	if err := good.direct.Update(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	before = atomic.LoadInt32(&requests)
	good.now = good.now.Add(time.Second)
	good.reconcile()
	if got := atomic.LoadInt32(&requests) - before; got != 6 {
		t.Fatalf("after its CA bundle changed the probe made %d requests, want 6", got)
	}

	for _, tc := range []struct {
		name   string
		bundle *corev1.ConfigMap
		key    string
		want   string
	}{
		{"outside the namespace", func() *corev1.ConfigMap {
			bundle := caBundle("other-ca", "ca.crt", map[string]string{"ca.crt": pemCertificate})
			bundle.Namespace = "default"
			return bundle
		}(), "ca.crt", "is outside the namespace of the credentials"},
		{"missing", &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "absent-ca", Namespace: probeNamespace}}, "ca.crt", "was not found"},
		{"a public key", caBundle("key-ca", "ca.crt", map[string]string{"ca.crt": publicKey}), "ca.crt", "holds no PEM certificate"},
		{"a key that is not there", caBundle("empty-ca", "ca.crt", map[string]string{"other": pemCertificate}), "ca.crt", "holds no PEM certificate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := atomic.LoadInt32(&requests)
			f := withBundle("ca-"+tc.name, tc.key, tc.bundle, nil)
			f.reconcile()
			f.expectCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, tc.want)
			f.expectCondition(CondReady, False, ReasonCredentialsInvalid, tc.want)
			if got := atomic.LoadInt32(&requests) - before; got != 0 {
				t.Fatalf("a CA bundle that cannot be used made %d requests, want 0", got)
			}
		})
	}

	// A custom key of the bundle is honoured, in Data or in BinaryData.
	custom := withBundle("custom-ca", "roots.pem", caBundle("custom-ca", "roots.pem", map[string]string{"roots.pem": pemCertificate}), nil)
	custom.reconcile()
	custom.expectCondition(CondBucketReachable, True, "", "")
	// A bundle in binaryData is read on the API server, which keeps it
	// apart from data: TestStoreStatusAgainstTheAPIServer holds that case.
}

// TestReportProbesAgainAfterARefusedWrite pins that the probe is
// remembered only once its result is stored: a status write the API
// server refuses on a conflict leaves no state, and the next reconcile
// probes again instead of reporting the result of the probe before.
func TestReportProbesAgainAfterARefusedWrite(t *testing.T) {
	var requests int32
	fake := newCountingFake(t, "", &requests)
	store := staticStore(t, fake)
	f := newStoreFixture(t, store, staticProbeInterval, credentialsSecret(nil))
	f.requests = &requests
	// The first write of the status is refused as the API server refuses
	// it when another writer moved the store on.
	refused := true
	f.r.client = interceptor.NewClient(f.r.client.(ctrlclient.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c ctrlclient.Client, name string, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
			if name == "status" && refused {
				refused = false
				return apierrors.NewConflict(schema.GroupResource{Resource: "clusterstores"}, store.GetName(), errors.New("changed by another writer"))
			}
			return c.SubResource(name).Patch(ctx, obj, patch, opts...)
		},
	})
	// The first write is refused: the reconcile ends in a wait, with no
	// status written and no probe remembered.
	if result := f.reconcile(); result.RequeueAfter != ConflictWait {
		t.Fatalf("the reconcile asks to be looked at again in %s, want the wait of a conflict", result.RequeueAfter)
	}
	if got := f.requestsSoFar(); got != 6 {
		t.Fatalf("the first probe made %d requests, want 6", got)
	}
	if condition := FindCondition(f.store.Status.Conditions, CondBucketReachable); condition != nil {
		t.Fatalf("a refused write left a condition: %+v", condition)
	}
	// The second reconcile probes again and stores the result.
	f.reconcile()
	f.expectCondition(CondBucketReachable, True, "", "")
	if got := f.requestsSoFar(); got != 12 {
		t.Fatalf("after the refused write the controller made %d requests in total, want 12: the probe ran again", got)
	}
	// From then on the gate holds.
	f.now = f.now.Add(time.Second)
	f.reconcile()
	if got := f.requestsSoFar(); got != 12 {
		t.Fatalf("a reconcile with nothing to probe made %d requests in total, want 12", got)
	}
	// The Secret then loses a key: the next probe is refused before any
	// request, its write is refused too, and the reconcile that follows
	// must not keep the result of the earlier probe in its place.
	secret := &corev1.Secret{}
	if err := f.direct.Get(t.Context(), ctrlclient.ObjectKey{Namespace: probeNamespace, Name: "static"}, secret); err != nil {
		t.Fatal(err)
	}
	secret.Data = map[string][]byte{"AWS_ACCESS_KEY_ID": []byte("AKIAIOSFODNN7EXAMPLE")}
	if err := f.direct.Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	refused = true
	if result := f.reconcile(); result.RequeueAfter != ConflictWait {
		t.Fatalf("after the rotation the reconcile asks to be looked at again in %s, want the wait of a conflict", result.RequeueAfter)
	}
	f.reconcile()
	f.expectCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, "AWS_SECRET_ACCESS_KEY")
}

// A store created again under the name of one that went away is probed
// although the interval of the earlier store has not passed: the gate
// keys on the UID, which the API server gives each object of its own.
// (The fake client keeps the UID a test sets and gives none itself.)
func TestReportProbesAStoreCreatedAgain(t *testing.T) {
	var requests int32
	fake := newCountingFake(t, "", &requests)
	store := staticStore(t, fake)
	store.UID = "uid-of-the-first"
	secret := credentialsSecret(nil)
	f := newStoreFixture(t, store, staticProbeInterval, secret)
	f.requests = &requests
	f.reconcile()
	f.expectCondition(CondBucketReachable, True, "", "")
	if got := f.requestsSoFar(); got != 6 {
		t.Fatalf("the first probe made %d requests, want 6", got)
	}
	recreated := f.store.DeepCopy()
	recreated.UID = "uid-of-the-second"
	if err := f.direct.Update(t.Context(), recreated); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if got := f.requestsSoFar(); got != 12 {
		t.Fatalf("a store created again made %d requests in total, want 12: it is probed again", got)
	}
}
