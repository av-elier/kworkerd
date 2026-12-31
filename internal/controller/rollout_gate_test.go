package controller

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// Image fixtures: digest-pinned references, never ordered by the gate.
var (
	gateImageV1 = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("1", 64)
	gateImageV2 = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("2", 64)
	gateImageV3 = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("3", 64)
)

// resetRolloutGauges clears the package-level fleet rollout collectors so
// one test never reads the series of another.
func resetRolloutGauges() {
	fleetRolloutInFlight.Reset()
	fleetRolloutBlocked.Reset()
}

// rolloutGaugeValue returns the value of the fleet rollout gauge series that
// carries exactly the wanted labels, and whether the series exists. It reads
// the controller-runtime registry through the gatherFamily helper of
// metrics_test.go, so a Reset()ed collector reports no series rather than a
// zero-valued one re-created by WithLabelValues.
func rolloutGaugeValue(t *testing.T, familyName string, wantLabels map[string]string) (float64, bool) {
	t.Helper()
	return findGauge(gatherFamily(t, familyName), wantLabels)
}

// rolloutSeriesCount returns how many series the named gauge family holds.
func rolloutSeriesCount(t *testing.T, family string) int {
	t.Helper()
	f := gatherFamily(t, family)
	if f == nil {
		return 0
	}
	return len(f.GetMetric())
}

// gateWorker returns a Worker of the given namespace, name, channel, and
// desired replicas, with no conditions.
func gateWorker(namespace, name, channel string, replicas int32) *v1alpha1.Worker {
	w := unboundWorker(namespace, name)
	w.Spec.Runtime = &v1alpha1.WorkerRuntime{
		Channel:  ptr.To(channel),
		Replicas: ptr.To(replicas),
	}
	return w
}

// gateDeployment returns a Deployment named after its Worker, running the
// given workerd image, with a fully settled status at the desired replicas.
func gateDeployment(namespace, name, image string, desired int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: WorkerdContainerName, Image: image},
						{Name: StageContainerName, Image: "stage:latest"},
					},
				},
			},
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Replicas:           desired,
			UpdatedReplicas:    desired,
			ReadyReplicas:      desired,
			AvailableReplicas:  desired,
		},
	}
}

// gateKey returns the NamespacedName of a namespace/name pair.
func gateKey(namespace, name string) types.NamespacedName {
	return types.NamespacedName{Namespace: namespace, Name: name}
}

// drainWakeups reads every pending wakeup event without blocking.
func drainWakeups(c *RolloutCoordinator) []event.GenericEvent {
	var events []event.GenericEvent
	for {
		select {
		case e := <-c.WakeupChannel():
			events = append(events, e)
		default:
			return events
		}
	}
}

// wakeupNames returns the namespace/name strings of wakeup events.
func wakeupNames(events []event.GenericEvent) []string {
	names := make([]string, 0, len(events))
	for _, e := range events {
		names = append(names, e.Object.GetNamespace()+"/"+e.Object.GetName())
	}
	return names
}

// TestRolloutCoordinatorConcurrencyCap pins the concurrency bound: with
// maxConcurrent=1 the first Worker is admitted, the next two queue in
// deterministic namespace/name order, and finishing the first wakes exactly
// the next sorted waiter.
func TestRolloutCoordinatorConcurrencyCap(t *testing.T) {
	resetRolloutGauges()
	c := NewRolloutCoordinator(1, false)
	if !c.Enabled() {
		t.Fatal("a bounded coordinator must be Enabled")
	}
	if !c.NeedsRehydrate() {
		t.Fatal("a fresh coordinator must need rehydration")
	}

	w1 := gateWorker("a", "w1", "stable", 2)
	w2 := gateWorker("a", "w2", "stable", 2)
	w3 := gateWorker("a", "w3", "stable", 2)
	// All three target v2 while their live Deployments run v1.
	dep1 := gateDeployment("a", "w1", gateImageV1, 2)
	dep2 := gateDeployment("a", "w2", gateImageV1, 2)
	dep3 := gateDeployment("a", "w3", gateImageV1, 2)

	if d := c.Evaluate(w1, dep1, gateImageV2); !d.Allow {
		t.Fatalf("w1 must be admitted first, got %+v", d)
	}
	if d := c.Evaluate(w2, dep2, gateImageV2); d.Allow || d.Reason != RolloutReasonQueued || d.BlockReason != RolloutBlockConcurrency {
		t.Fatalf("w2 must queue, got %+v", d)
	}
	if d := c.Evaluate(w3, dep3, gateImageV2); d.Allow || d.Reason != RolloutReasonQueued {
		t.Fatalf("w3 must queue, got %+v", d)
	}

	// The gauges read one in-flight and two queued on the stable channel.
	if got, ok := rolloutGaugeValue(t, "kworkerd_fleet_rollout_in_flight", map[string]string{"channel": "stable"}); !ok || got != 1 {
		t.Errorf("in_flight{stable} = %v (exists %v), want 1", got, ok)
	}
	if got, ok := rolloutGaugeValue(t, "kworkerd_fleet_rollout_blocked", map[string]string{"channel": "stable", "reason": RolloutBlockConcurrency}); !ok || got != 2 {
		t.Errorf("blocked{stable,concurrency_limit} = %v (exists %v), want 2", got, ok)
	}

	// w1 finishes deploying: its slot opens and w2 (sorted before w3) wakes.
	c.ReportLiveHealth(gateKey("a", "w1"), "stable", gateImageV2, 2,
		NewCondition(CondFleetAvailable, True, "", "ready"), false)
	woke := wakeupNames(drainWakeups(c))
	if len(woke) != 1 || woke[0] != "a/w2" {
		t.Fatalf("wakeups after w1 finished = %v, want exactly [a/w2]", woke)
	}

	// w2 re-evaluates and is admitted; w3 stays queued.
	if d := c.Evaluate(w2, dep2, gateImageV2); !d.Allow {
		t.Fatalf("w2 must be admitted after the wakeup, got %+v", d)
	}
	if d := c.Evaluate(w3, dep3, gateImageV2); d.Allow {
		t.Fatal("w3 must still queue while w2 holds the only slot")
	}

	// Forget (deletion) of w2 frees the slot and wakes w3.
	c.Forget(gateKey("a", "w2"))
	woke = wakeupNames(drainWakeups(c))
	if len(woke) != 1 || woke[0] != "a/w3" {
		t.Fatalf("wakeups after Forget(w2) = %v, want exactly [a/w3]", woke)
	}

	// All state drains: no series survive.
	c.Forget(gateKey("a", "w1"))
	c.Forget(gateKey("a", "w3"))
	if got := rolloutSeriesCount(t, "kworkerd_fleet_rollout_in_flight"); got != 0 {
		t.Errorf("in_flight series after forgets = %d, want 0", got)
	}
	if got := rolloutSeriesCount(t, "kworkerd_fleet_rollout_blocked"); got != 0 {
		t.Errorf("blocked series after forgets = %d, want 0", got)
	}
}

// TestRolloutCoordinatorCircuitBreaker pins the targeted circuit breaker: only
// workload-health reasons on the exact (channel, image) pair trip it, and
// recovery, scale-to-zero, or deletion clear it with a wakeup.
func TestRolloutCoordinatorCircuitBreaker(t *testing.T) {
	resetRolloutGauges()
	c := NewRolloutCoordinator(0, true)
	if !c.Enabled() {
		t.Fatal("a breaker-only coordinator must be Enabled")
	}

	// A Worker on (stable, v2) reports each non-breaker reason: none trip.
	for _, reason := range []string{
		ReasonStoreNotFound, ReasonReferenceNotFound, ReasonWranglerJsonInvalid,
		ReasonRuntimeChannelNotFound, ReasonStagingFailed, ReasonImagePullBackOff,
		ReasonScaledToZero, ReasonReconciling,
	} {
		c.ReportLiveHealth(gateKey("a", "degraded"), "stable", gateImageV2, 2,
			NewCondition(CondFleetAvailable, False, reason, "not a breaker"), true)
		w := gateWorker("b", "candidate", "stable", 2)
		dep := gateDeployment("b", "candidate", gateImageV1, 2)
		if d := c.Evaluate(w, dep, gateImageV2); !d.Allow {
			t.Errorf("reason %s must not trip the breaker, got %+v", reason, d)
		}
		c.Forget(gateKey("b", "candidate"))
		c.Forget(gateKey("a", "degraded"))
	}
	// FleetAvailable=True also never trips.
	c.ReportLiveHealth(gateKey("a", "degraded"), "stable", gateImageV2, 2,
		NewCondition(CondFleetAvailable, True, "", "ready"), true)
	w := gateWorker("b", "candidate", "stable", 2)
	dep := gateDeployment("b", "candidate", gateImageV1, 2)
	if d := c.Evaluate(w, dep, gateImageV2); !d.Allow {
		t.Fatalf("FleetAvailable=True must not trip the breaker, got %+v", d)
	}
	c.Forget(gateKey("b", "candidate"))
	c.Forget(gateKey("a", "degraded"))

	// Now a Worker on (stable, v2) reports WorkerdCrashLoop: the breaker trips.
	c.ReportLiveHealth(gateKey("a", "degraded"), "stable", gateImageV2, 2,
		NewCondition(CondFleetAvailable, False, ReasonWorkerdCrashLoop, "crash"), true)

	// Another stable Worker targeting v2 is halted.
	w = gateWorker("b", "candidate", "stable", 2)
	dep = gateDeployment("b", "candidate", gateImageV1, 2)
	d := c.Evaluate(w, dep, gateImageV2)
	if d.Allow || d.Reason != RolloutReasonHalted || d.BlockReason != RolloutBlockCircuitBreaker {
		t.Fatalf("stable->v2 must be halted by the breaker, got %+v", d)
	}
	if got, ok := rolloutGaugeValue(t, "kworkerd_fleet_rollout_blocked", map[string]string{"channel": "stable", "reason": RolloutBlockCircuitBreaker}); !ok || got != 1 {
		t.Errorf("blocked{stable,circuit_breaker} = %v (exists %v), want 1", got, ok)
	}

	// A canary Worker targeting v2 is NOT halted (different channel).
	canary := gateWorker("b", "canary-candidate", "canary", 2)
	canaryDep := gateDeployment("b", "canary-candidate", gateImageV1, 2)
	if d := c.Evaluate(canary, canaryDep, gateImageV2); !d.Allow {
		t.Fatalf("canary->v2 must not be halted by the stable breaker, got %+v", d)
	}
	c.Forget(gateKey("b", "canary-candidate"))

	// A stable Worker targeting v3 is NOT halted (different image).
	v3Worker := gateWorker("b", "v3-candidate", "stable", 2)
	v3Dep := gateDeployment("b", "v3-candidate", gateImageV1, 2)
	if d := c.Evaluate(v3Worker, v3Dep, gateImageV3); !d.Allow {
		t.Fatalf("stable->v3 must not be halted by the v2 breaker, got %+v", d)
	}
	c.Forget(gateKey("b", "v3-candidate"))

	// The degraded Worker itself bypasses: it already runs v2.
	degraded := gateWorker("a", "degraded", "stable", 2)
	degradedDep := gateDeployment("a", "degraded", gateImageV2, 2)
	if d := c.Evaluate(degraded, degradedDep, gateImageV2); !d.Allow {
		t.Fatalf("the degraded Worker itself must bypass, got %+v", d)
	}

	// Recovery clears the breaker and wakes the halted waiter.
	c.ReportLiveHealth(gateKey("a", "degraded"), "stable", gateImageV2, 2,
		NewCondition(CondFleetAvailable, True, "", "recovered"), true)
	woke := wakeupNames(drainWakeups(c))
	if len(woke) != 1 || woke[0] != "b/candidate" {
		t.Fatalf("wakeups after recovery = %v, want exactly [b/candidate]", woke)
	}
	if d := c.Evaluate(w, dep, gateImageV2); !d.Allow {
		t.Fatalf("candidate must be admitted after recovery, got %+v", d)
	}

	// Trip the breaker again with ContainerOOMKilled, then clear by scale-to-0.
	c.Forget(gateKey("b", "candidate"))
	c.ReportLiveHealth(gateKey("a", "degraded"), "stable", gateImageV2, 2,
		NewCondition(CondFleetAvailable, False, ReasonContainerOOMKilled, "oom"), true)
	if d := c.Evaluate(w, dep, gateImageV2); d.Allow {
		t.Fatal("candidate must be halted again after OOMKilled")
	}
	drainWakeups(c)
	c.ReportLiveHealth(gateKey("a", "degraded"), "stable", "", 0,
		NewCondition(CondFleetAvailable, False, ReasonScaledToZero, "scaled"), false)
	woke = wakeupNames(drainWakeups(c))
	if len(woke) != 1 || woke[0] != "b/candidate" {
		t.Fatalf("wakeups after scale-to-0 = %v, want exactly [b/candidate]", woke)
	}

	// Trip again with RolloutStalled, then clear by Forget (deletion).
	if d := c.Evaluate(w, dep, gateImageV2); !d.Allow {
		t.Fatalf("candidate must be admitted after scale-to-0 cleared the breaker, got %+v", d)
	}
	c.Forget(gateKey("b", "candidate"))
	c.ReportLiveHealth(gateKey("a", "degraded"), "stable", gateImageV2, 2,
		NewCondition(CondFleetAvailable, False, ReasonRolloutStalled, "stalled"), true)
	if d := c.Evaluate(w, dep, gateImageV2); d.Allow {
		t.Fatal("candidate must be halted after RolloutStalled")
	}
	drainWakeups(c)
	c.Forget(gateKey("a", "degraded"))
	woke = wakeupNames(drainWakeups(c))
	if len(woke) != 1 || woke[0] != "b/candidate" {
		t.Fatalf("wakeups after Forget(degraded) = %v, want exactly [b/candidate]", woke)
	}
}

// TestRolloutCoordinatorRehydrate pins the failover path: a fresh coordinator
// reconstructs both the in-flight set and the circuit breaker from cached
// Workers and Deployments before admitting any new rollout.
func TestRolloutCoordinatorRehydrate(t *testing.T) {
	resetRolloutGauges()

	// Worker mid-rollout on stable from v1 to v2 (status lags the spec).
	midWorker := gateWorker("a", "mid", "stable", 2)
	midDep := gateDeployment("a", "mid", gateImageV2, 2)
	midDep.Generation = 2
	midDep.Status.ObservedGeneration = 1 // stale: mid-rollout
	midDep.Status.UpdatedReplicas = 1
	midDep.Status.ReadyReplicas = 1
	midDep.Status.AvailableReplicas = 1

	// Worker degraded on (stable, v2) with WorkerdCrashLoop.
	degradedWorker := gateWorker("a", "degraded", "stable", 2)
	degradedWorker.Status.Conditions = []v1alpha1.Condition{
		{Type: CondFleetAvailable, Status: False, Reason: ReasonWorkerdCrashLoop, Message: "crash"},
	}
	degradedDep := gateDeployment("a", "degraded", gateImageV2, 2)

	// Worker settled on v1: neither in flight nor a breaker.
	settledWorker := gateWorker("a", "settled", "stable", 2)
	settledDep := gateDeployment("a", "settled", gateImageV1, 2)

	// Worker scaled to zero: skipped entirely.
	zeroWorker := gateWorker("a", "zero", "stable", 0)
	zeroDep := gateDeployment("a", "zero", gateImageV1, 0)

	// Paused Worker mid-rollout: not in flight.
	pausedWorker := gateWorker("a", "paused", "stable", 2)
	pausedWorker.Annotations = map[string]string{RolloutPausedAnnotation: "true"}
	pausedDep := gateDeployment("a", "paused", gateImageV2, 2)
	pausedDep.Generation = 2
	pausedDep.Status.ObservedGeneration = 1

	client := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		midWorker, midDep,
		degradedWorker, degradedDep,
		settledWorker, settledDep,
		zeroWorker, zeroDep,
		pausedWorker, pausedDep,
	).Build()

	c := NewRolloutCoordinator(1, true)
	if err := c.Rehydrate(context.Background(), client); err != nil {
		t.Fatalf("Rehydrate: %v", err)
	}
	if c.NeedsRehydrate() {
		t.Fatal("Rehydrate must mark the coordinator rehydrated")
	}
	// Second call is a no-op.
	if err := c.Rehydrate(context.Background(), client); err != nil {
		t.Fatalf("second Rehydrate: %v", err)
	}

	// The mid-rollout Worker holds the only in-flight slot: a new rollout queues.
	candidate := gateWorker("b", "candidate", "stable", 2)
	candidateDep := gateDeployment("b", "candidate", gateImageV1, 2)
	if d := c.Evaluate(candidate, candidateDep, gateImageV3); d.Allow || d.Reason != RolloutReasonQueued {
		t.Fatalf("candidate must queue behind the rehydrated in-flight slot, got %+v", d)
	}
	c.Forget(gateKey("b", "candidate"))

	// The rehydrated breaker halts a new stable->v2 rollout.
	if d := c.Evaluate(candidate, candidateDep, gateImageV2); d.Allow || d.Reason != RolloutReasonHalted {
		t.Fatalf("candidate must be halted by the rehydrated breaker, got %+v", d)
	}
	if got, ok := rolloutGaugeValue(t, "kworkerd_fleet_rollout_blocked", map[string]string{"channel": "stable", "reason": RolloutBlockCircuitBreaker}); !ok || got != 1 {
		t.Errorf("blocked{stable,circuit_breaker} = %v (exists %v), want 1 after rehydrate", got, ok)
	}
	if got, ok := rolloutGaugeValue(t, "kworkerd_fleet_rollout_in_flight", map[string]string{"channel": "stable"}); !ok || got != 1 {
		t.Errorf("in_flight{stable} = %v (exists %v), want 1 after rehydrate", got, ok)
	}
}

// TestRolloutCoordinatorBypass pins the bypass rules: no live Deployment,
// scale-to-zero, already on the target image, and the pause annotation.
func TestRolloutCoordinatorBypass(t *testing.T) {
	resetRolloutGauges()
	c := NewRolloutCoordinator(1, true)

	w := gateWorker("a", "w", "stable", 2)

	// No live Deployment: initial creation always allows.
	if d := c.Evaluate(w, nil, gateImageV2); !d.Allow {
		t.Fatalf("initial creation must bypass, got %+v", d)
	}

	// Scale-to-zero: emergency always allows.
	zero := gateWorker("a", "zero", "stable", 0)
	dep := gateDeployment("a", "zero", gateImageV1, 0)
	if d := c.Evaluate(zero, dep, gateImageV2); !d.Allow {
		t.Fatalf("scale-to-zero must bypass, got %+v", d)
	}

	// Already on the target image: allows regardless of digest ordering.
	onTarget := gateWorker("a", "ontarget", "stable", 2)
	onTargetDep := gateDeployment("a", "ontarget", gateImageV2, 2)
	if d := c.Evaluate(onTarget, onTargetDep, gateImageV2); !d.Allow {
		t.Fatalf("already-on-target must bypass, got %+v", d)
	}

	// Pause annotation with exact "true" holds the rollout.
	paused := gateWorker("a", "paused", "stable", 2)
	paused.Annotations = map[string]string{RolloutPausedAnnotation: "true"}
	pausedDep := gateDeployment("a", "paused", gateImageV1, 2)
	d := c.Evaluate(paused, pausedDep, gateImageV2)
	if d.Allow || d.Reason != RolloutReasonPaused || d.BlockReason != RolloutBlockPaused {
		t.Fatalf("paused Worker must be held, got %+v", d)
	}
	if got, ok := rolloutGaugeValue(t, "kworkerd_fleet_rollout_blocked", map[string]string{"channel": "stable", "reason": RolloutBlockPaused}); !ok || got != 1 {
		t.Errorf("blocked{stable,paused} = %v (exists %v), want 1", got, ok)
	}

	// Non-exact annotation values do not pause (SkipPurgeAnnotation convention).
	for _, value := range []string{"True", "TRUE", "1", " true", "false", ""} {
		notPaused := gateWorker("a", "notpaused", "stable", 2)
		notPaused.Annotations = map[string]string{RolloutPausedAnnotation: value}
		notPausedDep := gateDeployment("a", "notpaused", gateImageV1, 2)
		if d := c.Evaluate(notPaused, notPausedDep, gateImageV2); !d.Allow {
			t.Errorf("annotation value %q must not pause, got %+v", value, d)
		}
		c.Forget(gateKey("a", "notpaused"))
	}

	// IsRolloutPaused matches the same exact semantics.
	if !IsRolloutPaused(paused) {
		t.Error("IsRolloutPaused must accept exactly \"true\"")
	}
	notPaused := gateWorker("a", "x", "stable", 2)
	notPaused.Annotations = map[string]string{RolloutPausedAnnotation: "True"}
	if IsRolloutPaused(notPaused) {
		t.Error("IsRolloutPaused must reject \"True\"")
	}
}

// TestRolloutCoordinatorDisabled pins the v0.3.0 parity: with the zero value
// (unbounded, no breaker) every rollout is allowed except an annotated pause
// on an existing Deployment with desired replicas.
func TestRolloutCoordinatorDisabled(t *testing.T) {
	resetRolloutGauges()
	c := NewRolloutCoordinator(0, false)
	if c.Enabled() {
		t.Fatal("a zero-value coordinator must not be Enabled")
	}

	for i, name := range []string{"w1", "w2", "w3", "w4", "w5"} {
		w := gateWorker("a", name, "stable", 2)
		dep := gateDeployment("a", name, gateImageV1, 2)
		if d := c.Evaluate(w, dep, gateImageV2); !d.Allow {
			t.Errorf("Worker %d must be allowed when the gate is disabled, got %+v", i, d)
		}
	}
	// No in-flight bound means the gauge still tracks, but nothing queues.
	if got, ok := rolloutGaugeValue(t, "kworkerd_fleet_rollout_in_flight", map[string]string{"channel": "stable"}); !ok || got != 5 {
		t.Errorf("in_flight{stable} = %v (exists %v), want 5", got, ok)
	}
	if got := rolloutSeriesCount(t, "kworkerd_fleet_rollout_blocked"); got != 0 {
		t.Errorf("blocked series = %d, want 0 when disabled", got)
	}

	// Even disabled, the pause annotation holds on an existing Deployment.
	paused := gateWorker("a", "paused", "stable", 2)
	paused.Annotations = map[string]string{RolloutPausedAnnotation: "true"}
	pausedDep := gateDeployment("a", "paused", gateImageV1, 2)
	if d := c.Evaluate(paused, pausedDep, gateImageV2); d.Allow || d.Reason != RolloutReasonPaused {
		t.Fatalf("pause must hold even when the gate is disabled, got %+v", d)
	}

	// But not on initial creation (no live Deployment) or scale-to-zero.
	fresh := gateWorker("a", "fresh", "stable", 2)
	fresh.Annotations = map[string]string{RolloutPausedAnnotation: "true"}
	if d := c.Evaluate(fresh, nil, gateImageV2); !d.Allow {
		t.Fatalf("pause must not block initial creation, got %+v", d)
	}
	zero := gateWorker("a", "zero", "stable", 0)
	zero.Annotations = map[string]string{RolloutPausedAnnotation: "true"}
	zeroDep := gateDeployment("a", "zero", gateImageV1, 0)
	if d := c.Evaluate(zero, zeroDep, gateImageV2); !d.Allow {
		t.Fatalf("pause must not block scale-to-zero, got %+v", d)
	}
}

// TestRolloutCoordinatorReportLiveHealthScaleToZero pins that scaling a Worker
// to zero releases its in-flight slot, its queue entry, and its breaker.
func TestRolloutCoordinatorReportLiveHealthScaleToZero(t *testing.T) {
	resetRolloutGauges()
	c := NewRolloutCoordinator(1, true)

	// w1 holds the slot and trips the breaker on (stable, v2).
	c.ReportLiveHealth(gateKey("a", "w1"), "stable", gateImageV2, 2,
		NewCondition(CondFleetAvailable, False, ReasonWorkerdCrashLoop, "crash"), true)

	// w2 queues behind the slot; w3 is halted by the breaker.
	w2 := gateWorker("a", "w2", "stable", 2)
	dep2 := gateDeployment("a", "w2", gateImageV1, 2)
	if d := c.Evaluate(w2, dep2, gateImageV3); d.Allow {
		t.Fatal("w2 must queue behind w1's slot")
	}
	w3 := gateWorker("a", "w3", "stable", 2)
	dep3 := gateDeployment("a", "w3", gateImageV1, 2)
	if d := c.Evaluate(w3, dep3, gateImageV2); d.Allow {
		t.Fatal("w3 must be halted by w1's breaker")
	}
	drainWakeups(c)

	// w1 scales to zero: slot and breaker both clear, both waiters wake in order.
	c.ReportLiveHealth(gateKey("a", "w1"), "stable", "", 0,
		NewCondition(CondFleetAvailable, False, ReasonScaledToZero, "zero"), false)
	woke := wakeupNames(drainWakeups(c))
	if len(woke) != 2 || woke[0] != "a/w2" || woke[1] != "a/w3" {
		t.Fatalf("wakeups after scale-to-0 = %v, want [a/w2 a/w3]", woke)
	}
	// w1's in-flight slot is gone; the woken waiters stay blocked until they
	// re-evaluate, so the blocked gauges still count them.
	if got := rolloutSeriesCount(t, "kworkerd_fleet_rollout_in_flight"); got != 0 {
		t.Errorf("in_flight series = %d, want 0 after scale-to-0", got)
	}
	if got := rolloutSeriesCount(t, "kworkerd_fleet_rollout_blocked"); got != 2 {
		t.Errorf("blocked series = %d, want 2 until the woken waiters re-evaluate", got)
	}

	// w2 re-evaluates: the breaker never targeted v3 and the slot is free.
	if d := c.Evaluate(w2, dep2, gateImageV3); !d.Allow {
		t.Fatalf("w2 must be admitted after scale-to-0, got %+v", d)
	}
	// w3 re-evaluates: the breaker cleared, but w2 now holds the only slot.
	if d := c.Evaluate(w3, dep3, gateImageV2); d.Allow || d.Reason != RolloutReasonQueued {
		t.Fatalf("w3 must queue behind w2's slot, got %+v", d)
	}

	// w2 finishes; w3 wakes and is admitted; all state drains.
	c.ReportLiveHealth(gateKey("a", "w2"), "stable", gateImageV3, 2,
		NewCondition(CondFleetAvailable, True, "", "ready"), false)
	woke = wakeupNames(drainWakeups(c))
	if len(woke) != 1 || woke[0] != "a/w3" {
		t.Fatalf("wakeups after w2 finished = %v, want [a/w3]", woke)
	}
	if d := c.Evaluate(w3, dep3, gateImageV2); !d.Allow {
		t.Fatalf("w3 must be admitted after w2 finished, got %+v", d)
	}
	c.Forget(gateKey("a", "w2"))
	c.Forget(gateKey("a", "w3"))
	if got := rolloutSeriesCount(t, "kworkerd_fleet_rollout_in_flight"); got != 0 {
		t.Errorf("in_flight series = %d, want 0 after all forgets", got)
	}
	if got := rolloutSeriesCount(t, "kworkerd_fleet_rollout_blocked"); got != 0 {
		t.Errorf("blocked series = %d, want 0 after all forgets", got)
	}
}

// TestWorkerdImageOfDeployment pins the container-image extraction helper.
func TestWorkerdImageOfDeployment(t *testing.T) {
	if got := workerdImageOfDeployment(nil); got != "" {
		t.Errorf("nil Deployment = %q, want \"\"", got)
	}
	dep := gateDeployment("a", "w", gateImageV1, 2)
	if got := workerdImageOfDeployment(dep); got != gateImageV1 {
		t.Errorf("workerd image = %q, want %q", got, gateImageV1)
	}
	// A Deployment without a workerd container yields "".
	noWorkerd := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "other", Image: "other:latest"}},
				},
			},
		},
	}
	if got := workerdImageOfDeployment(noWorkerd); got != "" {
		t.Errorf("no workerd container = %q, want \"\"", got)
	}
}

// TestRolloutCoordinatorRehydrateError pins that a cluster read failure
// surfaces instead of admitting rollouts on partial state.
func TestRolloutCoordinatorRehydrateError(t *testing.T) {
	resetRolloutGauges()
	c := NewRolloutCoordinator(1, true)
	reader := &failingReader{}
	if err := c.Rehydrate(context.Background(), reader); err == nil {
		t.Fatal("Rehydrate must surface a list error")
	}
	if !c.NeedsRehydrate() {
		t.Fatal("a failed Rehydrate must leave NeedsRehydrate set")
	}
}

// failingReader is a ctrlclient.Reader whose List always fails.
type failingReader struct{}

func (f *failingReader) Get(context.Context, ctrlclient.ObjectKey, ctrlclient.Object, ...ctrlclient.GetOption) error {
	return nil
}

func (f *failingReader) List(context.Context, ctrlclient.ObjectList, ...ctrlclient.ListOption) error {
	return errFailingReader
}

var errFailingReader = &failingError{}

type failingError struct{}

func (e *failingError) Error() string { return "failing reader" }
