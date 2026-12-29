package controller

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// recordedEvent is one Event a fake recorder captured.
type recordedEvent struct {
	eventtype string
	reason    string
	note      string
}

// fakeRecorder is an events.EventRecorder that records instead of sending.
type fakeRecorder struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (f *fakeRecorder) Eventf(_ runtime.Object, _ runtime.Object, eventtype, reason, _ string, note string, args ...interface{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, recordedEvent{eventtype: eventtype, reason: reason, note: fmt.Sprintf(note, args...)})
}

func (f *fakeRecorder) recorded() []recordedEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedEvent(nil), f.events...)
}

func (f *fakeRecorder) count(reason string) int {
	n := 0
	for _, e := range f.recorded() {
		if e.reason == reason {
			n++
		}
	}
	return n
}

// TestEmitEventNilRecorderIsSafe pins that a reconciler built without a
// manager (nil recorder) never panics on an emission.
func TestEmitEventNilRecorderIsSafe(t *testing.T) {
	worker := unboundWorker("tenants", "wk-nil-recorder")
	emitEvent(nil, worker, EventTypeNormal, EventReasonBound, "bound")
}

// eventTestWorker returns a Worker with a pinned store and a Ready
// condition, the shape afterStatusWrite diffs.
func eventTestWorker(name string) *v1alpha1.Worker {
	worker := unboundWorker("tenants", name)
	worker.Spec.Source = v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}}
	worker.Status.StoreName = ptr.To("store-a")
	worker.Status.Conditions = []v1alpha1.Condition{
		{Type: CondReady, Status: True, Reason: "", Message: "ok"},
	}
	return worker
}

// TestBoundEventEmittedOnceOnFirstPin pins that the Bound Event fires on
// the first pin only, never on a steady-state reconcile.
func TestBoundEventEmittedOnceOnFirstPin(t *testing.T) {
	recorder := &fakeRecorder{}
	r := &WorkerReconciler{recorder: recorder}
	before := eventTestWorker("wk-events-bound")
	before.Status.StoreName = nil
	after := before.DeepCopy()
	after.Status.StoreName = ptr.To("store-a")
	r.afterStatusWrite(before, after)
	if got := recorder.count(EventReasonBound); got != 1 {
		t.Fatalf("Bound events = %d, want 1", got)
	}
	// A steady-state reconcile (nothing changed) emits nothing.
	r.afterStatusWrite(after, after.DeepCopy())
	if got := recorder.count(EventReasonBound); got != 1 {
		t.Errorf("Bound events after a no-op write = %d, want 1", got)
	}
}

// TestRolloutStartedNamesChannelOnly pins that the RolloutStarted Event
// fires when the reconciled revision moves, names the channel, and never
// carries the raw digest or the image reference.
func TestRolloutStartedNamesChannelOnly(t *testing.T) {
	recorder := &fakeRecorder{}
	r := &WorkerReconciler{recorder: recorder}
	before := eventTestWorker("wk-events-rollout")
	before.Spec.Runtime = &v1alpha1.WorkerRuntime{Channel: ptr.To("canary")}
	before.Status.ReconciledRevision = &v1alpha1.ReconciledRevision{
		SourceDigest: ptr.To("digest-old"), WorkerdImage: ptr.To(stableImage),
	}
	after := before.DeepCopy()
	after.Status.ReconciledRevision = &v1alpha1.ReconciledRevision{
		SourceDigest: ptr.To("digest-new-secret"), WorkerdImage: ptr.To(canaryImage),
	}
	r.afterStatusWrite(before, after)
	events := recorder.recorded()
	if len(events) != 1 || events[0].reason != EventReasonRolloutStarted || events[0].eventtype != EventTypeNormal {
		t.Fatalf("events = %+v, want one Normal/RolloutStarted", events)
	}
	note := events[0].note
	if !strings.Contains(note, "canary") {
		t.Errorf("the note %q does not name the channel", note)
	}
	for _, leaked := range []string{"digest-new-secret", "digest-old", canaryImage, stableImage} {
		if strings.Contains(note, leaked) {
			t.Errorf("the note %q leaks %q", note, leaked)
		}
	}
	// An unchanged revision emits nothing.
	r.afterStatusWrite(after, after.DeepCopy())
	if got := recorder.count(EventReasonRolloutStarted); got != 1 {
		t.Errorf("RolloutStarted events after a no-op write = %d, want 1", got)
	}
}

// TestWriteStatusAndEmitFiresRolloutStarted verifies WriteStatus writes back
// Status.ReconciledRevision so writeStatusAndEmit observes the transition and
// emits Normal/RolloutStarted (catching the real-reconcile bug Helium found).
func TestWriteStatusAndEmitFiresRolloutStarted(t *testing.T) {
	scheme := testScheme(t)
	worker := eventTestWorker("wk-events-write-rollout")
	worker.Spec.Runtime = &v1alpha1.WorkerRuntime{Channel: ptr.To("canary")}
	worker.Generation = 1
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(worker).WithObjects(worker).Build()
	recorder := &fakeRecorder{}
	r := &WorkerReconciler{client: c, recorder: recorder}

	if err := r.writeStatusAndEmit(t.Context(), worker, true, func(n StatusNext) {
		*n.Conditions = []v1alpha1.Condition{NewCondition(CondReady, True, "", "ok")}
		n.Object.(*v1alpha1.Worker).Status.ReconciledRevision = &v1alpha1.ReconciledRevision{
			SourceDigest: ptr.To("digest-a"), WorkerdImage: ptr.To(canaryImage),
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got := recorder.count(EventReasonRolloutStarted); got != 1 {
		t.Fatalf("RolloutStarted events after writeStatusAndEmit = %d, want 1 (events=%+v)", got, recorder.recorded())
	}
	// Repeating the same revision emits nothing.
	if err := r.writeStatusAndEmit(t.Context(), worker, true, func(n StatusNext) {
		*n.Conditions = []v1alpha1.Condition{NewCondition(CondReady, True, "", "ok")}
		n.Object.(*v1alpha1.Worker).Status.ReconciledRevision = &v1alpha1.ReconciledRevision{
			SourceDigest: ptr.To("digest-a"), WorkerdImage: ptr.To(canaryImage),
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got := recorder.count(EventReasonRolloutStarted); got != 1 {
		t.Errorf("RolloutStarted events after repeat write = %d, want 1", got)
	}
}

// TestWarningEmittedOnTransitionIntoFalse pins that a Warning Event fires
// once when a condition transitions into False, not on a steady-state
// False, and again when the reason changes.
func TestWarningEmittedOnTransitionIntoFalse(t *testing.T) {
	recorder := &fakeRecorder{}
	r := &WorkerReconciler{recorder: recorder}
	healthy := eventTestWorker("wk-events-warning")
	broken := healthy.DeepCopy()
	broken.Status.Conditions = []v1alpha1.Condition{
		{Type: CondReady, Status: False, Reason: ReasonStoreNotFound, Message: "ClusterStore store-a was not found"},
	}
	r.afterStatusWrite(healthy, broken)
	if got := recorder.count(ReasonStoreNotFound); got != 1 {
		t.Fatalf("Warning/StoreNotFound events = %d, want 1", got)
	}
	// Steady state: the same False condition writes nothing new.
	r.afterStatusWrite(broken, broken.DeepCopy())
	if got := recorder.count(ReasonStoreNotFound); got != 1 {
		t.Errorf("Warning events on a steady False = %d, want 1", got)
	}
	// A different reason is a new transition.
	other := broken.DeepCopy()
	other.Status.Conditions = []v1alpha1.Condition{
		{Type: CondReady, Status: False, Reason: ReasonNamespaceNotAllowed, Message: "the namespace is not admitted"},
	}
	r.afterStatusWrite(broken, other)
	if got := recorder.count(ReasonNamespaceNotAllowed); got != 1 {
		t.Errorf("Warning/NamespaceNotAllowed events = %d, want 1", got)
	}
	// Recovery to True emits no Warning.
	r.afterStatusWrite(other, healthy.DeepCopy())
	if got := len(recorder.recorded()); got != 2 {
		t.Errorf("total events = %d, want 2 (no event on recovery)", got)
	}
}

// TestEventsCarryNoSecretCanary pins that no Event note carries a value
// from the spec of the Worker, even when one is planted as a canary.
func TestEventsCarryNoSecretCanary(t *testing.T) {
	const canary = "canary-secret-value-7f3a9"
	recorder := &fakeRecorder{}
	r := &WorkerReconciler{recorder: recorder}
	before := eventTestWorker("wk-events-canary")
	before.Spec.Env = &v1alpha1.WorkerEnv{Vars: map[string]string{"TOKEN": canary}}
	before.Annotations = map[string]string{"example.com/secret": canary}
	after := before.DeepCopy()
	after.Status.Conditions = []v1alpha1.Condition{
		{Type: CondReady, Status: False, Reason: ReasonReferenceNotFound, Message: "Secret tenants/creds was not found"},
	}
	after.Status.ReconciledRevision = &v1alpha1.ReconciledRevision{SourceDigest: ptr.To(canary), WorkerdImage: ptr.To(canaryImage)}
	r.afterStatusWrite(before, after)
	for _, e := range recorder.recorded() {
		if strings.Contains(e.note, canary) {
			t.Errorf("the %s event note %q leaks the canary", e.reason, e.note)
		}
	}
	if len(recorder.recorded()) == 0 {
		t.Fatal("no events were recorded; the canary check is vacuous")
	}
}

// TestReservedAnnotationIgnoredOncePerGeneration pins that a stored Worker
// carrying reserved kworkerd.io/* pod annotations emits the warning once
// per generation, and again after its memory is forgotten.
func TestReservedAnnotationIgnoredOncePerGeneration(t *testing.T) {
	recorder := &fakeRecorder{}
	r := &WorkerReconciler{recorder: recorder}
	worker := eventTestWorker("wk-events-reserved")
	worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
		PodAnnotations: map[string]string{"kworkerd.io/reconciled-revision": "spoofed"},
	}
	worker.Generation = 1
	r.afterStatusWrite(worker, worker.DeepCopy())
	if got := recorder.count(EventReasonReservedAnnotationIgnored); got != 1 {
		t.Fatalf("ReservedAnnotationIgnored events = %d, want 1", got)
	}
	r.afterStatusWrite(worker, worker.DeepCopy())
	if got := recorder.count(EventReasonReservedAnnotationIgnored); got != 1 {
		t.Errorf("events on the same generation = %d, want 1", got)
	}
	next := worker.DeepCopy()
	next.Generation = 2
	r.afterStatusWrite(next, next.DeepCopy())
	if got := recorder.count(EventReasonReservedAnnotationIgnored); got != 2 {
		t.Errorf("events after a generation bump = %d, want 2", got)
	}
	forgetReservedAnnotations("tenants", "wk-events-reserved")
	r.afterStatusWrite(next, next.DeepCopy())
	if got := recorder.count(EventReasonReservedAnnotationIgnored); got != 3 {
		t.Errorf("events after forget = %d, want 3", got)
	}
	// A Worker without reserved keys never emits.
	plain := eventTestWorker("wk-events-plain")
	r.afterStatusWrite(plain, plain.DeepCopy())
	if got := recorder.count(EventReasonReservedAnnotationIgnored); got != 3 {
		t.Errorf("events for a clean Worker = %d, want 3", got)
	}
}

// TestClusterStoreEvents pin the store Events: Normal/BucketReachable on
// the transition to True, a Warning on the transition into False, and
// nothing on a steady-state reconcile.
func TestClusterStoreEvents(t *testing.T) {
	recorder := &fakeRecorder{}
	r := &ClusterStoreReconciler{recorder: recorder}
	store := namedStore("store-events", nil)
	store.Status.Conditions = []v1alpha1.Condition{
		{Type: CondBucketReachable, Status: False, Reason: ReasonBucketUnreachable, Message: "the bucket cannot be used"},
		{Type: CondReady, Status: False, Reason: ReasonBucketUnreachable, Message: "the bucket cannot be used"},
	}
	// Transition into False from nothing: two Warnings (both conditions).
	r.afterStatusWrite(&v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: "store-events"}}, store)
	if got := recorder.count(ReasonBucketUnreachable); got != 2 {
		t.Fatalf("Warning/BucketUnreachable events = %d, want 2", got)
	}
	// Steady state emits nothing.
	r.afterStatusWrite(store, store.DeepCopy())
	if got := len(recorder.recorded()); got != 2 {
		t.Errorf("events on a steady store = %d, want 2", got)
	}
	// Transition to reachable: one Normal/BucketReachable.
	reachable := store.DeepCopy()
	reachable.Status.Conditions = []v1alpha1.Condition{
		{Type: CondBucketReachable, Status: True, Message: "the bucket honours the conditional writes"},
		{Type: CondReady, Status: True, Message: "the bucket honours the conditional writes"},
	}
	r.afterStatusWrite(store, reachable)
	if got := recorder.count(EventReasonBucketReachable); got != 1 {
		t.Errorf("Normal/BucketReachable events = %d, want 1", got)
	}
	if got := len(recorder.recorded()); got != 3 {
		t.Errorf("total events = %d, want 3", got)
	}
}
