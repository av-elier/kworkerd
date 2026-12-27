package manager_test

import (
	"fmt"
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
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// The tests of this file run the real controllers with the probe on:
// the manager of the package probes a store with static credentials
// every storeProbeInterval, against a fake it reaches on http.

const (
	// storeProbeInterval is the interval the manager of the package is
	// configured with: the smallest the flag accepts.
	storeProbeInterval = 5 * time.Second
	// credentialsNamespace is where the Secret of a store may live.
	credentialsNamespace = "kworkerd-system"
	// accessKey and secretKey are the credentials the fake holds.
	// #nosec G101 -- AWS documentation SigV4 example key/secret for envtest.
	accessKey = "AKIAIOSFODNN7EXAMPLE"
	// #nosec G101 -- AWS documentation SigV4 example key/secret for envtest.
	secretKey = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
)

// bucketFake answers the requests of the probe as an S3 endpoint that
// verifies the access key of the request and honours conditional
// writes. It counts the requests that reach its handler.
type bucketFake struct {
	mu       sync.Mutex
	objects  map[string]string
	requests int
}

func newBucketFake(t *testing.T) (*bucketFake, string) {
	t.Helper()
	fake := &bucketFake{objects: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	return fake, server.URL
}

func (f *bucketFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential="+accessKey+"/") {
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

func (f *bucketFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *bucketFake) leftBehind() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.objects)
}

// ensureCredentialsNamespace creates the namespace of the credentials
// once; a second call finds it.
func ensureCredentialsNamespace(t *testing.T) {
	t.Helper()
	_, err := shared.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).
		Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": credentialsNamespace},
		}}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

// credentialsSecret returns the Secret of a store in the namespace of
// the credentials.
func credentialsSecret(name, accessKeyID string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: credentialsNamespace},
		Data: map[string][]byte{
			"AWS_ACCESS_KEY_ID":     []byte(accessKeyID),
			"AWS_SECRET_ACCESS_KEY": []byte(secretKey),
		},
	}
}

// staticStore returns a store whose bucket is the fake, on http, with
// its credentials in the Secret name of the namespace of the credentials.
func staticStore(name, endpoint, secret string) *v1alpha1.ClusterStore {
	return &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName(name)},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket:               "s3://" + name,
			Endpoint:             ptr.To(endpoint),
			CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Name: secret, Namespace: credentialsNamespace},
		},
	}
}

func storeCondition(t *testing.T, c ctrlclient.Client, name, conditionType string) *v1alpha1.Condition {
	t.Helper()
	for _, condition := range readStore(t, c, name).Status.Conditions {
		if condition.Type == conditionType {
			return &condition
		}
	}
	return nil
}

// TestManagerProbesAStaticStoreAgain runs the manager with a probe
// interval of five seconds: a store whose credentials the bucket
// refuses reports CredentialsInvalid, a Secret corrected between two
// probes is read at the next one and the store becomes reachable, the
// store is probed again after the interval, the probe leaves nothing
// behind, and a change of the spec probes at once.
func TestManagerProbesAStaticStoreAgain(t *testing.T) {
	ensureCredentialsNamespace(t)
	fake, endpoint := newBucketFake(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	// The Secret names an access key the bucket does not know.
	if err := c.Create(t.Context(), credentialsSecret("rotating", "AKIAANOTHERKEY")); err != nil {
		t.Fatal(err)
	}
	store := staticStore("probed-again", endpoint, "rotating")
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	realControllers(t)
	reachable := func(status, reason string) func() bool {
		return func() bool {
			condition := storeCondition(t, c, store.Name, controller.CondBucketReachable)
			return condition != nil && condition.Status == status && condition.Reason == reason
		}
	}
	eventually(t, "the store to report the credentials refused", reachable(controller.Unknown, controller.ReasonCredentialsInvalid))
	if phase := readStore(t, c, store.Name).Status.Phase; phase == nil || *phase != controller.PhaseDegraded {
		t.Fatalf("the phase is %v, want Degraded", phase)
	}
	// The Secret is corrected: the watch of the sources brings the store
	// back at once, and the next probe reads it.
	current := &corev1.Secret{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKey{Namespace: credentialsNamespace, Name: "rotating"}, current); err != nil {
		t.Fatal(err)
	}
	// The count is taken once a probe has just ended, so that the
	// next periodic one is a whole interval away: the probe that
	// follows the correction can then be only the one the watch of
	// the sources brings.
	settled := func() int {
		t.Helper()
		last := fake.count()
		deadline := time.Now().Add(2 * storeProbeInterval)
		for time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			got := fake.count()
			if got == last {
				return got
			}
			last = got
		}
		t.Fatal("the probes of the bucket did not come to rest")
		return 0
	}
	before := settled()
	current.Data["AWS_ACCESS_KEY_ID"] = []byte(accessKey)
	if err := c.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	probed := time.Now()
	eventually(t, "the store to report its bucket reachable", reachable(controller.True, ""))
	// A periodic probe comes a whole interval after the one that just
	// ended; one that follows in less than half an interval was brought
	// by the watch of the sources.
	if took := time.Since(probed); took >= storeProbeInterval/2 {
		t.Fatalf("the corrected Secret was probed %s after its change, want at once and in less than half the interval of %s", took, storeProbeInterval)
	}
	if phase := readStore(t, c, store.Name).Status.Phase; phase == nil || *phase != controller.PhaseReady {
		t.Fatalf("the phase is %v, want Ready", phase)
	}
	if got := fake.count() - before; got != 6 {
		t.Errorf("the probe after the Secret changed made %d requests, want 6", got)
	}
	if probed := readStore(t, c, store.Name).Status.LastProbedAt; probed != nil {
		t.Errorf("status.lastProbedAt is %s, want it not written", *probed)
	}
	// The interval passes and the store is probed again, with no change
	// of the store, its Secret, or its Workers.
	before = fake.count()
	eventually(t, "the periodic probe to run again", func() bool { return fake.count() >= before+6 })
	if got := fake.count() - before; got != 6 {
		t.Errorf("the periodic probe made %d requests, want 6", got)
	}
	if left := fake.leftBehind(); left != 0 {
		t.Errorf("the probe left %d object behind under _kworkerd-probe/", left)
	}
	// A change of the spec moves the generation: the store is probed
	// at once, before the interval.
	before = fake.count()
	changed := readStore(t, c, store.Name)
	changed.Spec.Region = ptr.To("auto")
	if err := c.Update(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(storeProbeInterval / 2)
	for fake.count() < before+6 {
		if time.Now().After(deadline) {
			t.Fatalf("a change of the spec caused %d requests in %s, want 6 at once", fake.count()-before, storeProbeInterval/2)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := c.Delete(t.Context(), store); err != nil {
		t.Fatal(err)
	}
}

// TestManagerRestoresTheOnlyDefault marks two stores as the default:
// both report AmbiguousDefaultStore. One is deleted, and the other is
// restored by the event of that deletion alone: a store in Workload
// Identity mode is never reconciled again on its own.
func TestManagerRestoresTheOnlyDefault(t *testing.T) {
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := shared.NewNamespace(t)
	asDefault := func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) }
	first := newStore(t, c, ns, asDefault)
	second := newStore(t, c, ns, asDefault)
	realControllers(t)
	ambiguous := func(name string) func() bool {
		return func() bool {
			ready := storeCondition(t, c, name, controller.CondReady)
			return ready != nil && ready.Status == controller.False && ready.Reason == controller.ReasonAmbiguousDefault
		}
	}
	eventually(t, "the first default to be ambiguous", ambiguous(first.Name))
	eventually(t, "the second default to be ambiguous", ambiguous(second.Name))
	for _, store := range []*v1alpha1.ClusterStore{first, second} {
		if reachable := storeCondition(t, c, store.Name, controller.CondBucketReachable); reachable == nil || reachable.Reason != controller.ReasonProbedByWorkloadPods {
			t.Errorf("the default %s reports BucketReachable %+v, want ProbedByWorkloadPods", store.Name, reachable)
		}
	}
	if err := c.Delete(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second default to go", func() bool {
		return apierrors.IsNotFound(c.Get(t.Context(), ctrlclient.ObjectKey{Name: second.Name}, &v1alpha1.ClusterStore{}))
	})
	eventually(t, "the remaining default to be Ready", func() bool {
		ready := storeCondition(t, c, first.Name, controller.CondReady)
		return ready != nil && ready.Status == controller.True
	})
}

// TestStoreWakesOnlyOnWhatChangesItsStatus runs the real controllers and
// counts how often a store is reconciled: a label on the store, or a
// status written by another hand that changes neither Ready nor
// BucketReachable, wakes nobody; a change of the spec wakes the store;
// a label on another store wakes no default, and a store that becomes
// the default wakes the other defaults.
func TestStoreWakesOnlyOnWhatChangesItsStatus(t *testing.T) {
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := shared.NewNamespace(t)
	asDefault := func(store *v1alpha1.ClusterStore) { store.Spec.IsDefault = ptr.To(true) }
	store := newStore(t, c, ns, nil)
	theDefault := newStore(t, c, ns, asDefault)
	other := newStore(t, c, ns, nil)
	counted := realControllers(t).counted
	ready := func(name string) func() bool {
		return func() bool {
			ready := storeCondition(t, c, name, controller.CondReady)
			return ready != nil && ready.Status == controller.True
		}
	}
	eventually(t, "the store to be Ready", ready(store.Name))
	eventually(t, "the default to be Ready", ready(theDefault.Name))
	eventually(t, "the other store to be Ready", ready(other.Name))
	// A store in Workload Identity mode is never requeued on its own, so
	// every read of a store that follows comes from an event.
	settled := func() {
		time.Sleep(1500 * time.Millisecond)
	}
	settled()
	reads, defaultReads := counted.readsOf(store.Name), counted.readsOf(theDefault.Name)
	labelled := readStore(t, c, store.Name)
	if labelled.Labels == nil {
		labelled.Labels = map[string]string{}
	}
	labelled.Labels["changed"] = "true"
	if err := c.Update(t.Context(), labelled); err != nil {
		t.Fatal(err)
	}
	settled()
	if got := counted.readsOf(store.Name); got != reads {
		t.Errorf("a label on the store reconciled it %d times, want 0", got-reads)
	}
	annotated := readStore(t, c, store.Name)
	patch := ctrlclient.MergeFrom(annotated.DeepCopy())
	annotated.Status.Conditions = append(annotated.Status.Conditions, v1alpha1.Condition{Type: "Note", Status: "True", Reason: "ByHand", Message: "a condition another hand wrote", LastTransitionTime: controller.FormatTime(time.Now())})
	if err := c.Status().Patch(t.Context(), annotated, patch); err != nil {
		t.Fatal(err)
	}
	settled()
	if got := counted.readsOf(store.Name); got != reads {
		t.Errorf("a status that changes neither Ready nor BucketReachable reconciled the store %d times, want 0", got-reads)
	}
	// A label on a store that is not the default reaches no default.
	labelled = readStore(t, c, other.Name)
	if labelled.Labels == nil {
		labelled.Labels = map[string]string{}
	}
	labelled.Labels["changed"] = "true"
	if err := c.Update(t.Context(), labelled); err != nil {
		t.Fatal(err)
	}
	settled()
	if got := counted.readsOf(theDefault.Name); got != defaultReads {
		t.Errorf("a label on another store reconciled the default %d times, want 0", got-defaultReads)
	}
	// The spec of the store changes: the store is reconciled.
	changed := readStore(t, c, store.Name)
	region := "auto"
	changed.Spec.Region = &region
	if err := c.Update(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the store to be reconciled for its new spec", func() bool { return counted.readsOf(store.Name) > reads })
	// The other store becomes a default too: the default is reconciled,
	// since it is no longer the only one.
	madeDefault := readStore(t, c, other.Name)
	madeDefault.Spec.IsDefault = ptr.To(true)
	if err := c.Update(t.Context(), madeDefault); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the default to be reconciled for the second default", func() bool { return counted.readsOf(theDefault.Name) > defaultReads })
	// The read of the reconcile comes before its status is written, so the
	// condition is polled too.
	eventually(t, "the first default to report the second one", func() bool {
		ambiguous := storeCondition(t, c, theDefault.Name, controller.CondReady)
		return ambiguous != nil && ambiguous.Reason == controller.ReasonAmbiguousDefault
	})
}
