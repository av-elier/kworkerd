package controller

import (
	"testing"

	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	dto "github.com/prometheus/client_model/go"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// gatherFamily returns the metric family of name from the controller-runtime
// registry, or nil.
func gatherFamily(t *testing.T, name string) *dto.MetricFamily {
	t.Helper()
	families, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatalf("gathering the registry: %v", err)
	}
	for _, family := range families {
		if family.GetName() == name {
			return family
		}
	}
	return nil
}

// findGauge returns the value of the gauge series of family that carries
// exactly the wanted labels, and whether it exists.
func findGauge(family *dto.MetricFamily, want map[string]string) (float64, bool) {
	if family == nil {
		return 0, false
	}
	for _, metric := range family.GetMetric() {
		if labelsMatch(metric, want) {
			return metric.GetGauge().GetValue(), true
		}
	}
	return 0, false
}

// findCounter returns the value of the counter series of family that
// carries exactly the wanted labels, and whether it exists.
func findCounter(family *dto.MetricFamily, want map[string]string) (float64, bool) {
	if family == nil {
		return 0, false
	}
	for _, metric := range family.GetMetric() {
		if labelsMatch(metric, want) {
			return metric.GetCounter().GetValue(), true
		}
	}
	return 0, false
}

// labelsMatch reports whether the metric carries exactly the wanted labels.
func labelsMatch(metric *dto.Metric, want map[string]string) bool {
	if len(metric.GetLabel()) != len(want) {
		return false
	}
	for _, pair := range metric.GetLabel() {
		if want[pair.GetName()] != pair.GetValue() {
			return false
		}
	}
	return true
}

func metricsTestWorker(name string) *v1alpha1.Worker {
	worker := unboundWorker("metrics-ns", name)
	worker.Spec.Source = v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}}
	worker.Status.StoreName = ptr.To("store-a")
	worker.Status.Phase = ptr.To(PhaseReady)
	worker.Status.Conditions = []v1alpha1.Condition{
		{Type: CondReady, Status: True},
	}
	return worker
}

// TestWorkerInfoLabelSwapDeletesOldTuple pins that a change of the info
// labels of a Worker deletes the old kworkerd_worker_info series instead of
// leaking it.
func TestWorkerInfoLabelSwapDeletesOldTuple(t *testing.T) {
	worker := metricsTestWorker("wk-metrics-info")
	observeWorkerMetrics(worker)
	family := gatherFamily(t, "kworkerd_worker_info")
	oldLabels := map[string]string{"namespace": "metrics-ns", "worker": "wk-metrics-info", "store": "store-a", "channel": "stable", "source_type": "inline"}
	if value, found := findGauge(family, oldLabels); !found || value != 1 {
		t.Fatalf("kworkerd_worker_info%v = (%v, %v), want (1, true)", oldLabels, value, found)
	}
	// The Worker is re-pinned to another store: the old tuple must go.
	moved := worker.DeepCopy()
	moved.Status.StoreName = ptr.To("store-b")
	observeWorkerMetrics(moved)
	family = gatherFamily(t, "kworkerd_worker_info")
	if _, found := findGauge(family, oldLabels); found {
		t.Errorf("the old info series %v still exists after the label change", oldLabels)
	}
	newLabels := map[string]string{"namespace": "metrics-ns", "worker": "wk-metrics-info", "store": "store-b", "channel": "stable", "source_type": "inline"}
	if value, found := findGauge(family, newLabels); !found || value != 1 {
		t.Errorf("kworkerd_worker_info%v = (%v, %v), want (1, true)", newLabels, value, found)
	}
	forgetWorkerMetrics("metrics-ns", "wk-metrics-info")
}

// TestForgetDeletesWorkerMetrics pins that forgetting a Worker deletes all
// of its kworkerd_worker_* series.
func TestForgetDeletesWorkerMetrics(t *testing.T) {
	worker := metricsTestWorker("wk-metrics-forget")
	observeWorkerMetrics(worker)
	forgetWorkerMetrics("metrics-ns", "wk-metrics-forget")
	for _, name := range []string{"kworkerd_worker_info", "kworkerd_worker_ready", "kworkerd_worker_phase"} {
		family := gatherFamily(t, name)
		if family == nil {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if pair.GetName() == "worker" && pair.GetValue() == "wk-metrics-forget" {
					t.Errorf("%s still holds a series of the forgotten Worker: %v", name, metric.GetLabel())
				}
			}
		}
	}
}

// TestWorkerReadyAndPhaseGauges pins the ready gauge and the phase
// transition: the old phase reads 0 and the new one reads 1.
func TestWorkerReadyAndPhaseGauges(t *testing.T) {
	worker := metricsTestWorker("wk-metrics-phase")
	observeWorkerMetrics(worker)
	readyLabels := map[string]string{"namespace": "metrics-ns", "worker": "wk-metrics-phase"}
	if value, found := findGauge(gatherFamily(t, "kworkerd_worker_ready"), readyLabels); !found || value != 1 {
		t.Errorf("kworkerd_worker_ready = (%v, %v), want (1, true)", value, found)
	}
	phaseLabels := func(phase string) map[string]string {
		return map[string]string{"namespace": "metrics-ns", "worker": "wk-metrics-phase", "phase": phase}
	}
	family := gatherFamily(t, "kworkerd_worker_phase")
	if value, found := findGauge(family, phaseLabels(PhaseReady)); !found || value != 1 {
		t.Errorf("phase Ready = (%v, %v), want (1, true)", value, found)
	}
	if value, found := findGauge(family, phaseLabels(PhaseDegraded)); !found || value != 0 {
		t.Errorf("phase Degraded = (%v, %v), want (0, true)", value, found)
	}
	// The Worker degrades: Ready reads 0, Degraded reads 1.
	degraded := worker.DeepCopy()
	degraded.Status.Phase = ptr.To(PhaseDegraded)
	degraded.Status.Conditions = []v1alpha1.Condition{{Type: CondReady, Status: False, Reason: ReasonStoreNotFound}}
	observeWorkerMetrics(degraded)
	family = gatherFamily(t, "kworkerd_worker_phase")
	if value, found := findGauge(family, phaseLabels(PhaseReady)); !found || value != 0 {
		t.Errorf("phase Ready after the transition = (%v, %v), want (0, true)", value, found)
	}
	if value, found := findGauge(family, phaseLabels(PhaseDegraded)); !found || value != 1 {
		t.Errorf("phase Degraded after the transition = (%v, %v), want (1, true)", value, found)
	}
	if value, found := findGauge(gatherFamily(t, "kworkerd_worker_ready"), readyLabels); !found || value != 0 {
		t.Errorf("kworkerd_worker_ready after the transition = (%v, %v), want (0, true)", value, found)
	}
	forgetWorkerMetrics("metrics-ns", "wk-metrics-phase")
}

// metricsTestStore returns a ClusterStore with static credentials and a
// BucketReachable condition of the wanted status.
func metricsTestStore(name string, reachable string) *v1alpha1.ClusterStore {
	store := namedStore(name, func(store *v1alpha1.ClusterStore) {
		store.Spec.CredentialsSecretRef = &v1alpha1.CredentialsSecretRef{Namespace: "kworkerd-system", Name: "creds"}
	})
	store.Status.Conditions = []v1alpha1.Condition{
		{Type: CondBucketReachable, Status: reachable},
	}
	return store
}

// TestStoreMetricsLifecycle pins the bucket-reachable gauge: 1 on True, 0
// on False, no series for a Workload Identity store, and no series after
// the store is forgotten.
func TestStoreMetricsLifecycle(t *testing.T) {
	store := metricsTestStore("store-metrics", True)
	observeStoreMetrics(store)
	labels := map[string]string{"store": "store-metrics", "provider": "s3"}
	if value, found := findGauge(gatherFamily(t, "kworkerd_clusterstore_bucket_reachable"), labels); !found || value != 1 {
		t.Errorf("bucket_reachable = (%v, %v), want (1, true)", value, found)
	}
	unreachable := metricsTestStore("store-metrics", False)
	observeStoreMetrics(unreachable)
	if value, found := findGauge(gatherFamily(t, "kworkerd_clusterstore_bucket_reachable"), labels); !found || value != 0 {
		t.Errorf("bucket_reachable after the failure = (%v, %v), want (0, true)", value, found)
	}
	// A Workload Identity store carries no series.
	wi := namedStore("store-metrics-wi", nil)
	wi.Status.Conditions = []v1alpha1.Condition{{Type: CondBucketReachable, Status: Unknown, Reason: ReasonProbedByWorkloadPods}}
	observeStoreMetrics(wi)
	if _, found := findGauge(gatherFamily(t, "kworkerd_clusterstore_bucket_reachable"), map[string]string{"store": "store-metrics-wi", "provider": "s3"}); found {
		t.Error("a Workload Identity store holds a bucket_reachable series")
	}
	// Forgetting the store deletes its series.
	forgetStoreMetrics("store-metrics")
	if _, found := findGauge(gatherFamily(t, "kworkerd_clusterstore_bucket_reachable"), labels); found {
		t.Error("the bucket_reachable series of a forgotten store still exists")
	}
}

// TestStoreProbeDurationObserved pins that a probe observation lands in the
// histogram with its result label and is deleted with the store.
func TestStoreProbeDurationObserved(t *testing.T) {
	store := metricsTestStore("store-metrics-probe", True)
	observeStoreProbe(store, "ok", 0.123)
	family := gatherFamily(t, "kworkerd_store_probe_duration_seconds")
	found := false
	for _, metric := range family.GetMetric() {
		if labelsMatch(metric, map[string]string{"store": "store-metrics-probe", "provider": "s3", "result": "ok"}) {
			found = true
			if metric.GetHistogram().GetSampleCount() != 1 {
				t.Errorf("probe histogram sample count = %d, want 1", metric.GetHistogram().GetSampleCount())
			}
		}
	}
	if !found {
		t.Fatal("no probe histogram series for the observation")
	}
	forgetStoreMetrics("store-metrics-probe")
	family = gatherFamily(t, "kworkerd_store_probe_duration_seconds")
	for _, metric := range family.GetMetric() {
		if labelsMatch(metric, map[string]string{"store": "store-metrics-probe", "provider": "s3", "result": "ok"}) {
			t.Error("the probe histogram series of a forgotten store still exists")
		}
	}
}

// TestPurgeTotalHasNoWorkerLabel pins that the purge counter increments per
// result and carries no Worker label, so a deleted Worker never leaks a
// series.
func TestPurgeTotalHasNoWorkerLabel(t *testing.T) {
	// All three bounded outcomes are pre-initialized at 0 in init() so
	// increase(kworkerd_purge_total{result="failed"}[15m]) sees the first failure.
	for _, result := range []string{"succeeded", "failed", "skipped"} {
		if _, found := findCounter(gatherFamily(t, "kworkerd_purge_total"), map[string]string{"result": result}); !found {
			t.Errorf("kworkerd_purge_total{result=%s} is not pre-initialized", result)
		}
	}
	before, _ := findCounter(gatherFamily(t, "kworkerd_purge_total"), map[string]string{"result": "failed"})
	recordPurgeResult("failed")
	after, found := findCounter(gatherFamily(t, "kworkerd_purge_total"), map[string]string{"result": "failed"})
	if !found {
		t.Fatal("kworkerd_purge_total{result=failed} does not exist")
	}
	if after != before+1 {
		t.Errorf("purge_total{result=failed} = %v, want %v", after, before+1)
	}
	family := gatherFamily(t, "kworkerd_purge_total")
	for _, metric := range family.GetMetric() {
		for _, pair := range metric.GetLabel() {
			if pair.GetName() != "result" {
				t.Errorf("kworkerd_purge_total carries the label %q; only result is allowed", pair.GetName())
			}
		}
	}
}
