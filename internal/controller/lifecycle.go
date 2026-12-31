package controller

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const (
	// MinLifecycleTTL and MaxLifecycleTTL bound spec.lifecycle.ttlAfterCreated.
	MinLifecycleTTL = time.Minute
	MaxLifecycleTTL = 8760 * time.Hour

	// MaxLifecycleRequeue caps how far in advance a Worker schedules its
	// expiry check so long-lived Workers never hit timer overflow or drift.
	MaxLifecycleRequeue = 24 * time.Hour
)

// lifecycleTTLPattern matches the CRD schema for ttlAfterCreated (s/m/h only).
var lifecycleTTLPattern = regexp.MustCompile(`^([0-9]+(s|m|h))+$`)

// parseLifecycleTTL parses and bounds spec.lifecycle.ttlAfterCreated.
func parseLifecycleTTL(raw string) (time.Duration, error) {
	if !lifecycleTTLPattern.MatchString(raw) {
		return 0, fmt.Errorf("spec.lifecycle.ttlAfterCreated %q must use only s, m, or h integer units", raw)
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("spec.lifecycle.ttlAfterCreated %q is invalid: %w", raw, err)
	}
	if d < MinLifecycleTTL || d > MaxLifecycleTTL {
		return 0, fmt.Errorf("spec.lifecycle.ttlAfterCreated %s must be between %s and %s", d, MinLifecycleTTL, MaxLifecycleTTL)
	}
	return d, nil
}

// parseLifecycleExpiresAt parses RFC 3339 timestamps (accepting timezone
// offsets, fractional seconds, and lowercase z) and normalizes to UTC.
func parseLifecycleExpiresAt(raw string) (time.Time, error) {
	norm := raw
	if strings.HasSuffix(norm, "z") {
		norm = norm[:len(norm)-1] + "Z"
	}
	t, err := time.Parse(time.RFC3339Nano, norm)
	if err != nil {
		return time.Time{}, fmt.Errorf("spec.lifecycle.expiresAt %q is not a valid RFC 3339 timestamp: %w", raw, err)
	}
	return t.UTC(), nil
}

// lifecycleEval captures the result of evaluating Worker.spec.lifecycle at
// reconcile time.
type lifecycleEval struct {
	active       bool
	invalidMsg   string
	expiresAt    time.Time
	expiresAtStr string
	expired      bool
	requeue      time.Duration
}

// evaluateLifecycle resolves spec.lifecycle relative to now. It returns a
// zero lifecycleEval (requeue == 0) when spec.lifecycle is unset, preserving
// v0.4.0 behavior identically.
func evaluateLifecycle(worker *v1alpha1.Worker, now time.Time) lifecycleEval {
	lc := worker.Spec.Lifecycle
	if lc == nil {
		return lifecycleEval{}
	}
	hasTTL := lc.TTLAfterCreated != nil
	hasExp := lc.ExpiresAt != nil
	if hasTTL == hasExp {
		return lifecycleEval{active: true, invalidMsg: "exactly one of spec.lifecycle.ttlAfterCreated or spec.lifecycle.expiresAt must be set"}
	}
	var expiresAt time.Time
	if hasTTL {
		d, err := parseLifecycleTTL(*lc.TTLAfterCreated)
		if err != nil {
			return lifecycleEval{active: true, invalidMsg: err.Error()}
		}
		if worker.CreationTimestamp.IsZero() {
			return lifecycleEval{active: true, invalidMsg: "metadata.creationTimestamp is unset; cannot evaluate spec.lifecycle.ttlAfterCreated"}
		}
		expiresAt = worker.CreationTimestamp.Time.UTC().Add(d)
	} else {
		parsed, err := parseLifecycleExpiresAt(*lc.ExpiresAt)
		if err != nil {
			return lifecycleEval{active: true, invalidMsg: err.Error()}
		}
		expiresAt = parsed
	}
	nowUTC := now.UTC()
	remaining := expiresAt.Sub(nowUTC)
	out := lifecycleEval{
		active:       true,
		expiresAt:    expiresAt,
		expiresAtStr: FormatTime(expiresAt),
	}
	if remaining <= 0 {
		out.expired = true
		return out
	}
	requeue := min(remaining, MaxLifecycleRequeue)
	if requeue < time.Second {
		requeue = time.Second
	}
	out.requeue = requeue
	return out
}

// minNonZeroDuration returns the smallest strictly positive duration, or 0
// when both inputs are <= 0.
func minNonZeroDuration(a, b time.Duration) time.Duration {
	switch {
	case a <= 0 && b <= 0:
		return 0
	case a <= 0:
		return b
	case b <= 0:
		return a
	case a < b:
		return a
	default:
		return b
	}
}

// invalidLifecycle handles an invalid spec.lifecycle without writing any child
// object: it scales down a suspended Worker if needed, clears status.expiresAt,
// and reports InputsReady=False/InvalidResources.
func (r *WorkerReconciler) invalidLifecycle(ctx context.Context, worker *v1alpha1.Worker, lc lifecycleEval) (reconcile.Result, error) {
	if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
		return reconcile.Result{}, err
	}
	inputs := NewCondition(CondInputsReady, False, ReasonInvalidResources, lc.invalidMsg)
	ready := NewCondition(CondReady, False, ReasonInvalidResources, lc.invalidMsg)
	if err := r.writeStatus(ctx, worker, []v1alpha1.Condition{inputs, ready}, "", "", "", func(status StatusNext) {
		bound := status.Object.(*v1alpha1.Worker)
		bound.Status.ExpiresAt = nil
	}); err != nil {
		return reconcile.Result{}, err
	}
	return Outcome(nil)
}

// expireWorker deletes an expired Worker using background propagation and
// UID/resourceVersion preconditions so a concurrent expiresAt extension turns
// into a 409 conflict retry rather than premature deletion.
func (r *WorkerReconciler) expireWorker(ctx context.Context, worker *v1alpha1.Worker, lc lifecycleEval) (reconcile.Result, error) {
	uid := worker.GetUID()
	rv := worker.GetResourceVersion()
	opts := &ctrlclient.DeleteOptions{
		PropagationPolicy: ptr.To(metav1.DeletePropagationBackground),
		Preconditions: &metav1.Preconditions{
			UID:             &uid,
			ResourceVersion: &rv,
		},
	}
	err := r.direct.Delete(ctx, worker, opts)
	if apierrors.IsNotFound(err) {
		return Outcome(nil)
	}
	if apierrors.IsConflict(err) {
		return Outcome(ErrConflict)
	}
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("deleting expired Worker %s/%s: %w", worker.GetNamespace(), worker.GetName(), err)
	}
	emitEvent(r.recorder, worker, EventTypeNormal, EventReasonWorkerExpired,
		fmt.Sprintf("Worker %s/%s expired at %s and was deleted (deletionPolicy=%s)", worker.GetNamespace(), worker.GetName(), lc.expiresAtStr, deletionPolicy(worker)))
	recordWorkerExpired()
	return Outcome(nil)
}

// stampLifecycleStatus writes or clears status.expiresAt for a non-deleting
// Worker according to its current spec.lifecycle.
func stampLifecycleStatus(bound *v1alpha1.Worker, now time.Time) {
	if bound.GetDeletionTimestamp() != nil {
		return
	}
	lc := evaluateLifecycle(bound, now)
	if !lc.active || lc.invalidMsg != "" {
		bound.Status.ExpiresAt = nil
		return
	}
	bound.Status.ExpiresAt = ptr.To(lc.expiresAtStr)
}
