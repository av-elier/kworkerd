package controller

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// Event types of the Events the controllers emit.
const (
	EventTypeNormal  = "Normal"
	EventTypeWarning = "Warning"
)

// Reasons of the Events the controllers emit on discrete actions and on
// condition transitions. A Warning Event carries the reason of the
// condition that transitioned into False, so those reasons are not
// repeated here.
const (
	EventReasonBound                     = "Bound"
	EventReasonRolloutStarted            = "RolloutStarted"
	EventReasonCredentialsRotated        = "CredentialsRotated"
	EventReasonPurgeStarted              = "PurgeStarted"
	EventReasonPurgeSucceeded            = "PurgeSucceeded"
	EventReasonPurgeSkipped              = "PurgeSkipped"
	EventReasonReservedAnnotationIgnored = "ReservedAnnotationIgnored"
	EventReasonBucketReachable           = "BucketReachable"
	EventReasonStoreUIDUnpinned          = "StoreUIDUnpinned"
	EventReasonRouteConfigured           = "RouteConfigured"
	EventReasonRouteIngressBlocked       = "RouteIngressBlocked"
	EventReasonGatewayAPINotInstalled    = "GatewayAPINotInstalled"
	EventReasonWorkerExpired             = "WorkerExpired"
)

// maxEventNoteBytes bounds the note of an Event; the events.k8s.io API
// refuses a longer one.
const maxEventNoteBytes = 1024

// emitEvent sends one Event about object through recorder. A nil recorder
// (unit tests that build a reconciler without a manager) emits nothing, so
// no test ever panics on a missing recorder, and an empty reason emits
// nothing either: the events.k8s.io API refuses an Event without a reason
// and an action. The action is the reason, and the note comes from a fixed
// template that never holds a Secret value.
func emitEvent(recorder events.EventRecorder, object runtime.Object, eventtype, reason, note string) {
	if recorder == nil || reason == "" {
		return
	}
	recorder.Eventf(object, nil, eventtype, reason, reason, "%s", truncateNote(note))
}

// truncateNote cuts a note to the byte bound of the events.k8s.io API
// without splitting a UTF-8 encoding.
func truncateNote(note string) string {
	if len(note) <= maxEventNoteBytes {
		return note
	}
	cut := note[:maxEventNoteBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// transitionedIntoFalse reports whether condition newly holds False: the
// prior condition of the same type is absent, or held another status or
// reason. A steady-state False (same status and reason) is not a
// transition and must not re-emit.
func transitionedIntoFalse(prior, condition *v1alpha1.Condition) bool {
	if condition == nil || condition.Status != False {
		return false
	}
	return prior == nil || prior.Status != condition.Status || prior.Reason != condition.Reason
}

// hasReservedPodAnnotations reports whether the stored Worker carries any
// kworkerd.io/* key in spec.runtime.podAnnotations. The CRD schema rejects
// such keys at admission, so only an object that predates the rule (or was
// written around it) carries them; the controller strips them from the pod
// template and reports them once per generation.
func hasReservedPodAnnotations(worker *v1alpha1.Worker) bool {
	if worker.Spec.Runtime == nil {
		return false
	}
	for key := range worker.Spec.Runtime.PodAnnotations {
		if strings.HasPrefix(key, ReservedAnnotationPrefix) {
			return true
		}
	}
	return false
}

// reservedAnnotations remembers, per Worker, the generation for which a
// ReservedAnnotationIgnored Event was last emitted, so a stored Worker
// that keeps the reserved keys emits once per generation and never on
// every reconcile.
var reservedAnnotations = struct {
	mu   sync.Mutex
	last map[types.NamespacedName]int64
}{last: map[types.NamespacedName]int64{}}

// noteReservedAnnotations emits the ReservedAnnotationIgnored Event at most
// once per generation of worker and reports whether it emitted.
func noteReservedAnnotations(recorder events.EventRecorder, worker *v1alpha1.Worker) bool {
	if !hasReservedPodAnnotations(worker) {
		return false
	}
	key := types.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
	generation := worker.GetGeneration()
	reservedAnnotations.mu.Lock()
	last, seen := reservedAnnotations.last[key]
	if seen && last == generation {
		reservedAnnotations.mu.Unlock()
		return false
	}
	reservedAnnotations.last[key] = generation
	reservedAnnotations.mu.Unlock()
	emitEvent(recorder, worker, EventTypeWarning, EventReasonReservedAnnotationIgnored,
		fmt.Sprintf("spec.runtime.podAnnotations of Worker %s/%s holds reserved %s keys, which are ignored", worker.GetNamespace(), worker.GetName(), ReservedAnnotationPrefix))
	return true
}

// forgetReservedAnnotations drops the emission memory of a Worker that is
// gone, so a Worker created again under the same name emits again.
func forgetReservedAnnotations(namespace, name string) {
	reservedAnnotations.mu.Lock()
	delete(reservedAnnotations.last, types.NamespacedName{Namespace: namespace, Name: name})
	reservedAnnotations.mu.Unlock()
}

// storeUIDUnpinned remembers, per Worker, the generation for which a
// StoreUIDUnpinned Event was last emitted, so a legacy Worker that holds
// no status.storeUID emits once per generation and never on every
// reconcile.
var storeUIDUnpinned = struct {
	mu   sync.Mutex
	last map[types.NamespacedName]int64
}{last: map[types.NamespacedName]int64{}}

// noteStoreUIDUnpinned emits the StoreUIDUnpinned Event at most once per
// generation of worker and reports whether it emitted. It checks only
// status.storeUID and the once-per-generation memory: the caller runs it
// solely for a legacy Worker whose kworkerd.io/pin-store-uid annotation
// names no verified UID, so a Worker that holds a pinned status.storeUID
// emits nothing here.
func noteStoreUIDUnpinned(recorder events.EventRecorder, worker *v1alpha1.Worker) bool {
	if worker.Status.StoreUID != nil && *worker.Status.StoreUID != "" {
		return false
	}
	key := types.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
	generation := worker.GetGeneration()
	storeUIDUnpinned.mu.Lock()
	last, seen := storeUIDUnpinned.last[key]
	if seen && last == generation {
		storeUIDUnpinned.mu.Unlock()
		return false
	}
	storeUIDUnpinned.last[key] = generation
	storeUIDUnpinned.mu.Unlock()
	emitEvent(recorder, worker, EventTypeWarning, EventReasonStoreUIDUnpinned,
		fmt.Sprintf("Worker %s/%s is bound to ClusterStore %s without a pinned status.storeUID (legacy pre-v0.4.0 bind); verify the store UID and set kworkerd.io/pin-store-uid=<uid>", worker.GetNamespace(), worker.GetName(), pinned(worker)))
	return true
}

// forgetStoreUIDUnpinned drops the emission memory of a Worker that is
// gone, so a Worker created again under the same name emits again.
func forgetStoreUIDUnpinned(namespace, name string) {
	storeUIDUnpinned.mu.Lock()
	delete(storeUIDUnpinned.last, types.NamespacedName{Namespace: namespace, Name: name})
	storeUIDUnpinned.mu.Unlock()
}

// routeIngressBlocked remembers, per Worker, the generation for which a
// RouteIngressBlocked Warning Event was last emitted.
var routeIngressBlocked = struct {
	mu   sync.Mutex
	last map[types.NamespacedName]int64
}{last: map[types.NamespacedName]int64{}}

// noteRouteIngressBlocked emits a once-per-generation warning when spec.route
// is set alongside an explicit empty httpIngressFrom: [] (which denies all
// HTTP :8787 ingress). Scoped non-empty lists cannot be inspected against
// arbitrary Gateway data-plane pod labels and are documented instead.
func noteRouteIngressBlocked(recorder events.EventRecorder, worker *v1alpha1.Worker) bool {
	if worker.Spec.Route == nil || worker.Spec.Runtime == nil || worker.Spec.Runtime.NetworkPolicy == nil {
		return false
	}
	peers := worker.Spec.Runtime.NetworkPolicy.HTTPIngressFrom
	if peers == nil || len(peers) != 0 {
		return false
	}
	key := types.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
	generation := worker.GetGeneration()
	routeIngressBlocked.mu.Lock()
	last, seen := routeIngressBlocked.last[key]
	if seen && last == generation {
		routeIngressBlocked.mu.Unlock()
		return false
	}
	routeIngressBlocked.last[key] = generation
	routeIngressBlocked.mu.Unlock()
	emitEvent(recorder, worker, EventTypeWarning, EventReasonRouteIngressBlocked,
		fmt.Sprintf("Worker %s/%s sets spec.route while spec.runtime.networkPolicy.httpIngressFrom is [] (all HTTP :8787 ingress is blocked); add the Gateway data-plane peer to allow traffic", worker.GetNamespace(), worker.GetName()))
	return true
}

// forgetRouteIngressBlocked drops the emission memory of a deleted Worker.
func forgetRouteIngressBlocked(namespace, name string) {
	routeIngressBlocked.mu.Lock()
	delete(routeIngressBlocked.last, types.NamespacedName{Namespace: namespace, Name: name})
	routeIngressBlocked.mu.Unlock()
}
