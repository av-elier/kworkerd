package controller

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// The custom kworkerd_* collectors of the controllers, registered on the
// controller-runtime registry that the metrics endpoint of the manager
// serves. No label ever carries a digest, a revision, a pod label, or a
// Secret value: a deleted Worker or ClusterStore must not leave a series
// that holds one.
var (
	// workerInfo is 1 for every tracked Worker, labelled by its binding.
	// The prior label tuple of a Worker is remembered so a change of store
	// or channel deletes the old series instead of leaking it.
	workerInfo = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "kworkerd",
		Name:      "worker_info",
		Help:      "One series per tracked Worker, labelled by namespace, worker, pinned store, runtime channel, and source type; the value is always 1.",
	}, []string{"namespace", "worker", "store", "channel", "source_type"})
	// workerReady is 1 when the Ready condition of the Worker is True.
	workerReady = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "kworkerd",
		Name:      "worker_ready",
		Help:      "Whether the Ready condition of the Worker is True (1) or not (0).",
	}, []string{"namespace", "worker"})
	// workerPhase holds one series per phase of a Worker; the current phase
	// reads 1 and every other phase reads 0.
	workerPhase = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "kworkerd",
		Name:      "worker_phase",
		Help:      "The phase of the Worker: the current phase reads 1, every other phase reads 0.",
	}, []string{"namespace", "worker", "phase"})
	// storeBucketReachable is 1 when the bucket probe of a ClusterStore with
	// static credentials passed and 0 when it did not. A store in Workload
	// Identity mode is probed by its pods and carries no series.
	storeBucketReachable = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "kworkerd",
		Name:      "clusterstore_bucket_reachable",
		Help:      "Whether the bucket probe of the ClusterStore passed (1) or not (0); stores in Workload Identity mode carry no series.",
	}, []string{"store", "provider"})
	// storeProbeDuration observes the duration of one bucket probe.
	storeProbeDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "kworkerd",
		Name:      "store_probe_duration_seconds",
		Help:      "Duration of one bucket probe of a ClusterStore, by result.",
		Buckets:   []float64{.05, .1, .25, .5, 1, 2.5, 5, 10},
	}, []string{"store", "provider", "result"})
	// purgeTotal counts purge outcomes. It carries no Worker label, so a
	// deleted Worker never leaks a series.
	purgeTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "kworkerd",
		Name:      "purge_total",
		Help:      "Purge outcomes, by result: succeeded, failed, or skipped.",
	}, []string{"result"})
	// workerRouteReady is 1 when spec.route is set and RouteReady is True, 0
	// when spec.route is set and RouteReady is False/Unknown, and deleted when
	// spec.route is unset (no hostnames or URLs in labels).
	workerRouteReady = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "kworkerd",
		Name:      "worker_route_ready",
		Help:      "Whether the RouteReady condition of a Worker with spec.route is True (1) or not (0).",
	}, []string{"namespace", "worker"})
	// workerExpiredTotal counts Workers deleted due to spec.lifecycle
	// expiration. Carries no Worker label so deleted Workers never leak series.
	workerExpiredTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "kworkerd",
		Name:      "worker_expired_total",
		Help:      "Total number of Workers deleted upon spec.lifecycle expiration.",
	})
)

func init() {
	metrics.Registry.MustRegister(
		workerInfo, workerReady, workerPhase, workerRouteReady, workerExpiredTotal,
		storeBucketReachable, storeProbeDuration, purgeTotal,
	)
	// Pre-initialize bounded counters so Prometheus increase(...[15m]) sees
	// the very first 0 -> 1 transition after a manager start or restart.
	for _, result := range []string{"succeeded", "failed", "skipped"} {
		purgeTotal.WithLabelValues(result).Add(0)
	}
	workerExpiredTotal.Add(0)
}

// workerPhases is every phase a Worker metric series can carry.
var workerPhases = []string{
	PhasePending, PhaseRollingOut, PhaseReady, PhaseDegraded, PhaseSuspended, PhasePurging,
}

// workerMetricState remembers the label tuples the collectors hold per
// Worker, so a label change deletes the old series and a forgotten Worker
// deletes all of its series.
var workerMetricState = struct {
	mu    sync.Mutex
	info  map[types.NamespacedName][5]string
	phase map[types.NamespacedName]string
}{
	info:  map[types.NamespacedName][5]string{},
	phase: map[types.NamespacedName]string{},
}

// storeMetricState remembers the provider label of each store series and
// the stores a probe observation exists for, so a removal deletes exactly
// the series of that store.
var storeMetricState = struct {
	mu       sync.Mutex
	provider map[string]string
	probed   map[string]bool
}{
	provider: map[string]string{},
	probed:   map[string]bool{},
}

// sourceTypeOf returns the source_type label of a Worker: oci or inline.
func sourceTypeOf(worker *v1alpha1.Worker) string {
	if worker.Spec.Source.OCI != nil {
		return "oci"
	}
	return "inline"
}

// observeWorkerMetrics refreshes the kworkerd_worker_* series of a Worker
// after a status write. It is idempotent: a steady-state reconcile changes
// no series.
func observeWorkerMetrics(worker *v1alpha1.Worker) {
	key := types.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
	namespace, name := key.Namespace, key.Name
	tuple := [5]string{namespace, name, pinned(worker), workerdChannelOf(worker), sourceTypeOf(worker)}
	ready := 0.0
	if condition := FindCondition(worker.Status.Conditions, CondReady); condition != nil && condition.Status == True {
		ready = 1.0
	}
	phase := PhasePending
	if worker.Status.Phase != nil {
		phase = *worker.Status.Phase
	}
	known := false
	for _, p := range workerPhases {
		if p == phase {
			known = true
			break
		}
	}
	if !known {
		phase = PhasePending
	}

	workerMetricState.mu.Lock()
	defer workerMetricState.mu.Unlock()
	if prior, ok := workerMetricState.info[key]; ok && prior != tuple {
		workerInfo.DeleteLabelValues(prior[:]...)
	}
	workerMetricState.info[key] = tuple
	workerInfo.WithLabelValues(tuple[:]...).Set(1)
	workerReady.WithLabelValues(namespace, name).Set(ready)
	if prior, ok := workerMetricState.phase[key]; !ok {
		for _, p := range workerPhases {
			value := 0.0
			if p == phase {
				value = 1.0
			}
			workerPhase.WithLabelValues(namespace, name, p).Set(value)
		}
	} else if prior != phase {
		workerPhase.WithLabelValues(namespace, name, prior).Set(0)
		workerPhase.WithLabelValues(namespace, name, phase).Set(1)
	}
	workerMetricState.phase[key] = phase
	if worker.Spec.Route == nil {
		workerRouteReady.DeleteLabelValues(namespace, name)
	} else {
		routeReady := 0.0
		if rc := FindCondition(worker.Status.Conditions, CondRouteReady); rc != nil && rc.Status == True {
			routeReady = 1.0
		}
		workerRouteReady.WithLabelValues(namespace, name).Set(routeReady)
	}
}

// forgetWorkerMetrics deletes every kworkerd_worker_* series of a Worker
// that is gone or going, and drops its tracking entries.
func forgetWorkerMetrics(namespace, name string) {
	key := types.NamespacedName{Namespace: namespace, Name: name}
	workerMetricState.mu.Lock()
	defer workerMetricState.mu.Unlock()
	if prior, ok := workerMetricState.info[key]; ok {
		workerInfo.DeleteLabelValues(prior[:]...)
		delete(workerMetricState.info, key)
	}
	workerReady.DeleteLabelValues(namespace, name)
	workerRouteReady.DeleteLabelValues(namespace, name)
	for _, p := range workerPhases {
		workerPhase.DeleteLabelValues(namespace, name, p)
	}
	delete(workerMetricState.phase, key)
}

// recordWorkerExpired increments kworkerd_worker_expired_total.
func recordWorkerExpired() {
	workerExpiredTotal.Inc()
}

// observeStoreMetrics refreshes the kworkerd_clusterstore_bucket_reachable
// series of a ClusterStore after a status write. A store in Workload
// Identity mode is probed by its pods and carries no series; a store with
// static credentials reads 1 when its BucketReachable condition is True
// and 0 otherwise.
func observeStoreMetrics(store *v1alpha1.ClusterStore) {
	name := store.GetName()
	storeMetricState.mu.Lock()
	defer storeMetricState.mu.Unlock()
	if store.Spec.CredentialsSecretRef == nil {
		if prior, ok := storeMetricState.provider[name]; ok {
			storeBucketReachable.DeleteLabelValues(name, prior)
			delete(storeMetricState.provider, name)
		}
		return
	}
	provider := providerOf(store)
	if prior, ok := storeMetricState.provider[name]; ok && prior != provider {
		storeBucketReachable.DeleteLabelValues(name, prior)
	}
	storeMetricState.provider[name] = provider
	reachable := 0.0
	if condition := FindCondition(store.Status.Conditions, CondBucketReachable); condition != nil && condition.Status == True {
		reachable = 1.0
	}
	storeBucketReachable.WithLabelValues(name, provider).Set(reachable)
}

// observeStoreProbe records the duration and the result of one bucket probe.
func observeStoreProbe(store *v1alpha1.ClusterStore, result string, seconds float64) {
	name := store.GetName()
	provider := providerOf(store)
	storeMetricState.mu.Lock()
	storeProbeDuration.WithLabelValues(name, provider, result).Observe(seconds)
	storeMetricState.probed[name] = true
	storeMetricState.mu.Unlock()
}

// forgetStoreMetrics deletes every series of a ClusterStore that is gone.
func forgetStoreMetrics(name string) {
	storeMetricState.mu.Lock()
	defer storeMetricState.mu.Unlock()
	storeBucketReachable.DeletePartialMatch(prometheus.Labels{"store": name})
	if storeMetricState.probed[name] {
		storeProbeDuration.DeletePartialMatch(prometheus.Labels{"store": name})
	}
	delete(storeMetricState.provider, name)
	delete(storeMetricState.probed, name)
}

// recordPurgeResult counts one purge outcome. The counter carries no
// Worker label, so a deleted Worker never leaks a series.
func recordPurgeResult(result string) {
	purgeTotal.WithLabelValues(result).Inc()
}
