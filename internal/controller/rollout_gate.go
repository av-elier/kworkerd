package controller

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// Rollout gate annotations, condition reasons, and blocked-metric reasons
// of the fleet rollout gate (roadmap 13.2). Exported for the coordinator
// wiring in register.go, worker.go, and conditions.go.
const (
	// RolloutPausedAnnotation pauses a Worker's fleet rollout when set to
	// exactly "true" (the same exact-match convention as SkipPurgeAnnotation).
	RolloutPausedAnnotation = "kworkerd.io/rollout-paused"
	// RolloutReasonPaused is the FleetAvailable/Ready reason of a Worker
	// whose rollout the annotation holds.
	RolloutReasonPaused = "RolloutPaused"
	// RolloutReasonQueued is the reason of a Worker waiting for a
	// concurrent-rollout slot.
	RolloutReasonQueued = "RolloutQueued"
	// RolloutReasonHalted is the reason of a Worker whose rollout the
	// circuit breaker holds.
	RolloutReasonHalted = "RolloutHalted"

	// RolloutBlockPaused is the blocked-metric reason of a paused rollout.
	RolloutBlockPaused = "paused"
	// RolloutBlockConcurrency is the blocked-metric reason of a queued rollout.
	RolloutBlockConcurrency = "concurrency_limit"
	// RolloutBlockCircuitBreaker is the blocked-metric reason of a halted rollout.
	RolloutBlockCircuitBreaker = "circuit_breaker"
)

// The fleet rollout gauges of the gate, registered on the controller-runtime
// registry that the metrics endpoint of the manager serves. No label ever
// carries a digest or an image reference: a deleted Worker or a promoted
// image must not leave a series that holds one. The channel label is the
// runtime channel name (bounded by the CRD pattern), and the reason label
// is one of the three RolloutBlock* constants.
var (
	// fleetRolloutInFlight counts the Worker fleets mid-rollout per channel.
	fleetRolloutInFlight = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "kworkerd",
		Name:      "fleet_rollout_in_flight",
		Help:      "Worker fleet rollouts currently in flight, by runtime channel.",
	}, []string{"channel"})
	// fleetRolloutBlocked counts the Worker rollouts held by the gate per
	// channel and block reason (paused, concurrency_limit, circuit_breaker).
	fleetRolloutBlocked = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "kworkerd",
		Name:      "fleet_rollout_blocked",
		Help:      "Worker fleet rollouts held by the rollout gate, by runtime channel and block reason.",
	}, []string{"channel", "reason"})
)

func init() {
	metrics.Registry.MustRegister(fleetRolloutInFlight, fleetRolloutBlocked)
}

// RolloutTarget identifies a fleet rollout by the runtime channel and the
// target workerd image digest. It is the circuit-breaker key: a Worker
// degraded on one (channel, image) pair halts only rollouts to that pair.
type RolloutTarget struct {
	Channel      string
	WorkerdImage string
}

// RolloutDecision is the verdict of RolloutCoordinator.Evaluate. Allow
// admits the rollout; otherwise Reason is the condition reason to report
// (RolloutReasonPaused, RolloutReasonQueued, or RolloutReasonHalted),
// BlockReason is the blocked-metric reason, and Message explains the hold.
// AdmittedNew reports whether an allowing verdict newly reserved the
// in-flight slot of the Worker (rather than bypassing or re-admitting a
// slot it already held), so the caller can roll the reservation back when
// a later apply step fails before the Deployment rolls.
type RolloutDecision struct {
	Allow       bool
	AdmittedNew bool
	Reason      string
	BlockReason string
	Message     string
}

// RolloutCoordinator is the leader-only gate of Worker fleet rollouts. It
// bounds how many fleets roll out to a new workerd image at the same time
// and halts rollouts to a (channel, image) pair whose current runners report
// WorkerdCrashLoop, ContainerOOMKilled, or RolloutStalled. All state is
// per-instance; the only package-level mutable state is the pair of
// Prometheus collectors and the series tracking of refreshGaugesLocked,
// which updates the collectors incrementally so no stale series survives a
// deleted channel, a leader failover, or a test, and no scrape ever observes
// a transient drop that would reset a Prometheus for: timer.
//
// The reconciler calls Evaluate before applying a new target image and
// ReportLiveHealth after every reconcile; Forget releases a deleted Worker.
// Waiters woken through WakeupChannel re-reconcile and re-evaluate, so a
// wakeup is only a hint — Evaluate stays the single admission decision.
type RolloutCoordinator struct {
	mu             sync.Mutex
	maxConcurrent  int
	haltOnDegraded bool
	rehydrated     bool
	inFlight       map[types.NamespacedName]RolloutTarget
	queued         map[types.NamespacedName]RolloutTarget
	paused         map[types.NamespacedName]RolloutTarget
	// breakerWorkers maps a degraded (channel, image) target to the Workers
	// running that image whose FleetAvailable is False with a breaker reason.
	breakerWorkers map[RolloutTarget]map[types.NamespacedName]bool
	halted         map[types.NamespacedName]RolloutTarget
	wakeupCh       chan event.GenericEvent
}

// NewRolloutCoordinator returns a gate with the given concurrency bound
// (0 = unbounded) and circuit-breaker switch. The wakeup channel is buffered
// so a burst of frees never blocks the reconciler holding mu.
func NewRolloutCoordinator(maxConcurrent int, haltOnDegraded bool) *RolloutCoordinator {
	return &RolloutCoordinator{
		maxConcurrent:  maxConcurrent,
		haltOnDegraded: haltOnDegraded,
		inFlight:       map[types.NamespacedName]RolloutTarget{},
		queued:         map[types.NamespacedName]RolloutTarget{},
		paused:         map[types.NamespacedName]RolloutTarget{},
		breakerWorkers: map[RolloutTarget]map[types.NamespacedName]bool{},
		halted:         map[types.NamespacedName]RolloutTarget{},
		wakeupCh:       make(chan event.GenericEvent, 1024),
	}
}

// WakeupChannel returns the channel of generic events that wake queued and
// halted Workers when a slot opens or a breaker clears. The coordinator
// wiring consumes it through source.Channel; sends are always non-blocking.
func (c *RolloutCoordinator) WakeupChannel() <-chan event.GenericEvent {
	return c.wakeupCh
}

// Enabled reports whether the gate holds any rollout: false when both the
// concurrency bound is unbounded and the circuit breaker is off (the v0.3.0
// behavior), so the reconciler can skip every gate call.
func (c *RolloutCoordinator) Enabled() bool {
	return c.maxConcurrent > 0 || c.haltOnDegraded
}

// NeedsRehydrate reports whether Rehydrate must still run before the first
// rollout is admitted after leader election.
func (c *RolloutCoordinator) NeedsRehydrate() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.rehydrated
}

// IsRolloutPaused reports whether the Worker's rollout is paused by the
// kworkerd.io/rollout-paused annotation, which must read exactly "true" —
// the same exact-match convention as SkipPurgeAnnotation in purge.go.
func IsRolloutPaused(worker *v1alpha1.Worker) bool {
	return worker.GetAnnotations()[RolloutPausedAnnotation] == "true"
}

// workerdImageOfDeployment returns the image of the workerd container of a
// Deployment, or "" when the Deployment is nil or has no workerd container.
func workerdImageOfDeployment(dep *appsv1.Deployment) string {
	if dep == nil {
		return ""
	}
	for _, container := range dep.Spec.Template.Spec.Containers {
		if container.Name == WorkerdContainerName {
			return container.Image
		}
	}
	return ""
}

// isMidRollout reports whether a Deployment is still rolling out to its
// desired replica count: the status lags the generation, or any of the
// updated, ready, or available counts is short, or a replica is unavailable.
func isMidRollout(dep *appsv1.Deployment, desired int32) bool {
	return dep.Status.ObservedGeneration < dep.Generation ||
		dep.Status.UpdatedReplicas < desired ||
		dep.Status.ReadyReplicas < desired ||
		dep.Status.AvailableReplicas < desired ||
		dep.Status.UnavailableReplicas > 0
}

// isBreakerReason reports whether a FleetAvailable=False reason trips the
// circuit breaker: only the workload-health reasons, never store, reference,
// or input failures such as StoreReady=False, ReferenceNotFound, or
// WranglerJsonInvalid.
func isBreakerReason(reason string) bool {
	return reason == ReasonWorkerdCrashLoop ||
		reason == ReasonContainerOOMKilled ||
		reason == ReasonRolloutStalled
}

// Rehydrate reconstructs the in-flight and circuit-breaker state from the
// cached Workers and their Deployments before the first rollout is admitted
// after leader election, so a failover never oversubscribes the concurrency
// bound or forgets an active breaker. A Worker counts as in flight when its
// Deployment exists, is mid-rollout, and is not paused; a Worker counts as a
// breaker when it runs a live image and reports FleetAvailable=False with a
// breaker reason (only while haltOnDegraded is on).
func (c *RolloutCoordinator) Rehydrate(ctx context.Context, reader ctrlclient.Reader) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rehydrated {
		return nil
	}
	var workers v1alpha1.WorkerList
	if err := reader.List(ctx, &workers); err != nil {
		return fmt.Errorf("listing Workers for rollout rehydration: %w", err)
	}
	for i := range workers.Items {
		w := &workers.Items[i]
		desired := effectiveReplicas(w)
		if desired == 0 {
			continue
		}
		key := types.NamespacedName{Namespace: w.GetNamespace(), Name: w.GetName()}
		// The managed Deployment shares the Worker's name and namespace.
		var dep appsv1.Deployment
		if err := reader.Get(ctx, key, &dep); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("reading Deployment %s for rollout rehydration: %w", key, err)
		}
		channel := workerdChannelOf(w)
		liveImage := workerdImageOfDeployment(&dep)
		if c.haltOnDegraded && liveImage != "" {
			if cond := FindCondition(w.Status.Conditions, CondFleetAvailable); cond != nil &&
				cond.Status == False && isBreakerReason(cond.Reason) {
				target := RolloutTarget{Channel: channel, WorkerdImage: liveImage}
				if c.breakerWorkers[target] == nil {
					c.breakerWorkers[target] = map[types.NamespacedName]bool{}
				}
				c.breakerWorkers[target][key] = true
			}
		}
		if liveImage != "" && !IsRolloutPaused(w) && isMidRollout(&dep, desired) {
			c.inFlight[key] = RolloutTarget{Channel: channel, WorkerdImage: liveImage}
		}
	}
	c.rehydrated = true
	c.refreshGaugesLocked()
	return nil
}

// ReportLiveHealth records the post-reconcile health of one Worker: its
// desired replica count, the image its Deployment currently runs, its
// FleetAvailable condition, and whether its Deployment is mid-rollout. A
// Worker scaled to zero releases every claim it holds; a degraded Worker
// trips or clears the circuit breaker of the (channel, image) it runs;
// a Worker that stopped deploying frees its in-flight slot. held reports
// whether this reconcile held the Worker's rollout (the caller just
// received a non-allowing Evaluate verdict): an unheld report also clears
// any stale paused, queued, or halted entry, so a reverted target image or
// channel digest, or an unpaused Worker under a disabled gate, never leaks
// a hold entry forever. Whenever a slot opens or a breaker set empties, the
// sorted waiters are woken.
func (c *RolloutCoordinator) ReportLiveHealth(key types.NamespacedName, channel, liveWorkerdImage string, desired int32, fleetCond v1alpha1.Condition, isDeploying bool, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Detach the key from every breaker set it belongs to; a set that
	// empties is a cleared breaker whose halted waiters must be woken.
	clearedBreakers := c.detachBreakerLocked(key)

	if desired == 0 {
		_, wasInFlight := c.inFlight[key]
		delete(c.inFlight, key)
		delete(c.queued, key)
		delete(c.paused, key)
		delete(c.halted, key)
		c.refreshGaugesLocked()
		c.wakeLocked(c.slotsFreeLocked(wasInFlight), clearedBreakers)
		return
	}

	if c.haltOnDegraded && liveWorkerdImage != "" &&
		fleetCond.Status == False && isBreakerReason(fleetCond.Reason) {
		target := RolloutTarget{Channel: channel, WorkerdImage: liveWorkerdImage}
		if c.breakerWorkers[target] == nil {
			c.breakerWorkers[target] = map[types.NamespacedName]bool{}
		}
		c.breakerWorkers[target][key] = true
	}

	// An unheld Worker keeps no hold entry: the hold of a previous target
	// (or of a pause annotation since removed) is stale and would otherwise
	// leak its blocked series forever.
	if !held {
		delete(c.paused, key)
		delete(c.queued, key)
		delete(c.halted, key)
	}

	_, wasInFlight := c.inFlight[key]
	if isDeploying {
		c.inFlight[key] = RolloutTarget{Channel: channel, WorkerdImage: liveWorkerdImage}
	} else {
		delete(c.inFlight, key)
	}
	c.refreshGaugesLocked()
	c.wakeLocked(c.slotsFreeLocked(wasInFlight && !isDeploying), clearedBreakers)
}

// Evaluate is the single admission decision of the gate, called by the
// reconciler before it applies a target workerd image that differs from the
// live Deployment image. It always allows the initial creation (no live
// Deployment), an emergency scale-to-zero, and a Worker already running the
// target image — digest ordering is never inferred from @sha256: strings.
// Otherwise it holds the rollout for the pause annotation, the circuit
// breaker, or the concurrency bound, in that order, and records the hold.
func (c *RolloutCoordinator) Evaluate(worker *v1alpha1.Worker, liveDep *appsv1.Deployment, targetWorkerdImage string) RolloutDecision {
	key := types.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
	channel := workerdChannelOf(worker)
	target := RolloutTarget{Channel: channel, WorkerdImage: targetWorkerdImage}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Bypass: initial creation, emergency scale-to-zero, or already on the
	// target image. A hold entry of a previous target is stale here — a
	// reverted digest or a removed pause annotation must not leak it — so
	// the bypass clears paused, queued, and halted. The in-flight slot is
	// cleared only when no live Deployment can still be mid-rollout on the
	// target: ReportLiveHealth owns the slot of a Deployment that is.
	if liveDep == nil || effectiveReplicas(worker) == 0 ||
		workerdImageOfDeployment(liveDep) == targetWorkerdImage {
		cleared := false
		if _, ok := c.paused[key]; ok {
			delete(c.paused, key)
			cleared = true
		}
		if _, ok := c.queued[key]; ok {
			delete(c.queued, key)
			cleared = true
		}
		if _, ok := c.halted[key]; ok {
			delete(c.halted, key)
			cleared = true
		}
		freedSlot := false
		if liveDep == nil || effectiveReplicas(worker) == 0 {
			if _, ok := c.inFlight[key]; ok {
				delete(c.inFlight, key)
				freedSlot = true
				cleared = true
			}
		}
		if cleared {
			c.refreshGaugesLocked()
			c.wakeLocked(c.slotsFreeLocked(freedSlot), nil)
		}
		return RolloutDecision{Allow: true}
	}

	if IsRolloutPaused(worker) {
		delete(c.queued, key)
		delete(c.halted, key)
		c.paused[key] = target
		c.refreshGaugesLocked()
		return RolloutDecision{
			Allow:       false,
			Reason:      RolloutReasonPaused,
			BlockReason: RolloutBlockPaused,
			Message:     fmt.Sprintf("rollout paused by annotation %s=true on Worker %s", RolloutPausedAnnotation, key),
		}
	}
	delete(c.paused, key)

	if c.haltOnDegraded {
		if breakers, ok := c.breakerWorkers[target]; ok && len(breakers) > 0 && !breakers[key] {
			delete(c.queued, key)
			c.halted[key] = target
			c.refreshGaugesLocked()
			return RolloutDecision{
				Allow:       false,
				Reason:      RolloutReasonHalted,
				BlockReason: RolloutBlockCircuitBreaker,
				Message: fmt.Sprintf("rollout halted: %d Worker(s) on channel %q already run the target image and report WorkerdCrashLoop, ContainerOOMKilled, or RolloutStalled",
					len(breakers), channel),
			}
		}
	}
	delete(c.halted, key)

	if c.maxConcurrent > 0 {
		if _, held := c.inFlight[key]; !held && len(c.inFlight) >= c.maxConcurrent {
			c.queued[key] = target
			c.refreshGaugesLocked()
			return RolloutDecision{
				Allow:       false,
				Reason:      RolloutReasonQueued,
				BlockReason: RolloutBlockConcurrency,
				Message: fmt.Sprintf("rollout queued: all %d concurrent fleet rollout slots are in use",
					c.maxConcurrent),
			}
		}
	}
	delete(c.queued, key)

	_, alreadyHeld := c.inFlight[key]
	c.inFlight[key] = target
	c.refreshGaugesLocked()
	return RolloutDecision{Allow: true, AdmittedNew: !alreadyHeld}
}

// Forget releases every claim a deleted Worker holds and wakes the next
// sorted waiters when a slot or a breaker clears.
func (c *RolloutCoordinator) Forget(key types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	clearedBreakers := c.detachBreakerLocked(key)
	_, wasInFlight := c.inFlight[key]
	delete(c.inFlight, key)
	delete(c.queued, key)
	delete(c.paused, key)
	delete(c.halted, key)
	c.refreshGaugesLocked()
	c.wakeLocked(c.slotsFreeLocked(wasInFlight), clearedBreakers)
}

// ReleaseSlotIfIdle rolls back the in-flight slot an allowing Evaluate
// verdict newly reserved for key when a later apply step failed before the
// Deployment rolled: the slot is released only when the live Deployment is
// not genuinely mid-rollout (a real rollout keeps its slot until
// ReportLiveHealth observes it settle), and the freed slot wakes the next
// sorted queued waiters. liveDep is the newest Deployment state the caller
// has seen — the applied object once the Deployment SSA succeeded.
func (c *RolloutCoordinator) ReleaseSlotIfIdle(key types.NamespacedName, liveDep *appsv1.Deployment, desired int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if liveDep != nil && desired > 0 && isMidRollout(liveDep, desired) {
		return
	}
	if _, ok := c.inFlight[key]; !ok {
		return
	}
	delete(c.inFlight, key)
	c.refreshGaugesLocked()
	c.wakeLocked(c.slotsFreeLocked(true), nil)
}

// detachBreakerLocked removes key from every breaker set and returns the
// targets whose set emptied. Must be called with mu held.
func (c *RolloutCoordinator) detachBreakerLocked(key types.NamespacedName) []RolloutTarget {
	var cleared []RolloutTarget
	for target, workers := range c.breakerWorkers {
		if !workers[key] {
			continue
		}
		delete(workers, key)
		if len(workers) == 0 {
			delete(c.breakerWorkers, target)
			cleared = append(cleared, target)
		}
	}
	return cleared
}

// slotsFreeLocked returns how many queued waiters a freed in-flight slot
// admits: the bound minus the current in-flight count when the key held a
// slot and the bound is finite, else 0. Must be called with mu held.
func (c *RolloutCoordinator) slotsFreeLocked(freed bool) int {
	if !freed || c.maxConcurrent <= 0 {
		return 0
	}
	if free := c.maxConcurrent - len(c.inFlight); free > 0 {
		return free
	}
	return 0
}

// wakeLocked sends non-blocking wakeup events to the waiters that may now be
// admitted: up to slotsFree queued waiters and every halted waiter whose
// target breaker cleared, all in deterministic namespace/name order. It
// never blocks: a full channel drops the hint, and the next reconcile or
// watch event re-evaluates the Worker anyway. Must be called with mu held.
func (c *RolloutCoordinator) wakeLocked(slotsFree int, clearedBreakers []RolloutTarget) {
	if slotsFree <= 0 && len(clearedBreakers) == 0 {
		return
	}
	var toWake []types.NamespacedName
	for key, target := range c.halted {
		for _, cleared := range clearedBreakers {
			if target == cleared {
				toWake = append(toWake, key)
				break
			}
		}
	}
	if slotsFree > 0 && len(c.queued) > 0 {
		queued := make([]types.NamespacedName, 0, len(c.queued))
		for key := range c.queued {
			queued = append(queued, key)
		}
		sortNamespacedNames(queued)
		for i := 0; i < len(queued) && i < slotsFree; i++ {
			toWake = append(toWake, queued[i])
		}
	}
	sortNamespacedNames(toWake)
	for _, key := range toWake {
		select {
		case c.wakeupCh <- event.GenericEvent{Object: &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name},
		}}:
		default:
		}
	}
}

// sortNamespacedNames orders keys by namespace, then name, so wakeups are
// deterministic across reconciles and leader failovers.
func sortNamespacedNames(keys []types.NamespacedName) {
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Namespace != keys[j].Namespace {
			return keys[i].Namespace < keys[j].Namespace
		}
		return keys[i].Name < keys[j].Name
	})
}

// blockedSeriesKey identifies one fleetRolloutBlocked series by its labels.
type blockedSeriesKey struct {
	channel string
	reason  string
}

// rolloutGaugeSeries tracks the series the package-level fleet rollout
// collectors currently hold, so refreshGaugesLocked updates them
// incrementally — active keys are Set in place and only disappeared keys are
// deleted — instead of Reset()ing both collectors on every change. A Reset
// would make every scrape observe a transient drop of a live series and
// reset its Prometheus for: timer. The tracking is package-level, like the
// collectors, because a leader failover hands the collectors to a fresh
// coordinator whose own tracking would be empty; guarded by mu, always
// taken after the coordinator mutex inside refreshGaugesLocked.
var rolloutGaugeSeries = struct {
	mu               sync.Mutex
	inFlightChannels map[string]bool
	blocked          map[blockedSeriesKey]bool
}{
	inFlightChannels: map[string]bool{},
	blocked:          map[blockedSeriesKey]bool{},
}

// refreshGaugesLocked reconciles both fleet rollout gauges with the current
// state incrementally: series that stay active keep their identity (only
// their value is Set), and DeleteLabelValues runs only for keys that
// disappeared — across deleted Workers, promoted images, leader failovers,
// and unit tests sharing the package-level collectors. Must be called with
// the coordinator mu held.
func (c *RolloutCoordinator) refreshGaugesLocked() {
	rolloutGaugeSeries.mu.Lock()
	defer rolloutGaugeSeries.mu.Unlock()

	inFlightByChannel := map[string]int{}
	for _, target := range c.inFlight {
		inFlightByChannel[target.Channel]++
	}
	for channel := range rolloutGaugeSeries.inFlightChannels {
		if _, ok := inFlightByChannel[channel]; !ok {
			fleetRolloutInFlight.DeleteLabelValues(channel)
			delete(rolloutGaugeSeries.inFlightChannels, channel)
		}
	}
	for channel, count := range inFlightByChannel {
		fleetRolloutInFlight.WithLabelValues(channel).Set(float64(count))
		rolloutGaugeSeries.inFlightChannels[channel] = true
	}

	blocked := map[blockedSeriesKey]int{}
	addBlocked := func(channel, reason string) {
		blocked[blockedSeriesKey{channel: channel, reason: reason}]++
	}
	for _, target := range c.paused {
		addBlocked(target.Channel, RolloutBlockPaused)
	}
	for _, target := range c.queued {
		addBlocked(target.Channel, RolloutBlockConcurrency)
	}
	for _, target := range c.halted {
		addBlocked(target.Channel, RolloutBlockCircuitBreaker)
	}
	for key := range rolloutGaugeSeries.blocked {
		if _, ok := blocked[key]; !ok {
			fleetRolloutBlocked.DeleteLabelValues(key.channel, key.reason)
			delete(rolloutGaugeSeries.blocked, key)
		}
	}
	for key, count := range blocked {
		fleetRolloutBlocked.WithLabelValues(key.channel, key.reason).Set(float64(count))
		rolloutGaugeSeries.blocked[key] = true
	}
}
