package controller_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
)

func hasReady(namespace, name, status, reason string) bool {
	w := readWorkerT(namespace, name)
	for _, condition := range w.Status.Conditions {
		if condition.Type == controller.CondReady {
			return condition.Status == status && (reason == "" || condition.Reason == reason)
		}
	}
	return false
}

// readWorkerT is readWorker without a testing.T, for polls.
func readWorkerT(namespace, name string) *v1alpha1.Worker {
	w := &v1alpha1.Worker{}
	if err := direct.Get(contextBG(), types.NamespacedName{Namespace: namespace, Name: name}, w); err != nil {
		return w
	}
	return w
}

func contextBG() context.Context { return context.Background() }

// TestOneWritePerGeneration is acceptance 1: a completed reconcile writes
// the status once, nothing follows while nothing changes, a label change
// writes nothing, and a spec change writes once.
func TestOneWritePerGeneration(t *testing.T) {
	ns := harness.NewNamespace(t)
	create(t, newWorker(ns, "steady", nil))
	eventually(t, "steady to be Ready", func() bool { return hasReady(ns, "steady", controller.True, "") })
	if got := counted.total(ns); got != 1 {
		t.Errorf("the first generation caused %d writes, want 1", got)
	}
	time.Sleep(3 * time.Second)
	if got := counted.total(ns); got != 1 {
		t.Errorf("%d writes happened while nothing changed", got-1)
	}
	w := readWorker(t, ns, "steady")
	w.Labels = map[string]string{"changed": "true", frameworkLabel: "true"}
	if err := direct.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if got := counted.total(ns); got != 1 {
		t.Errorf("a label change caused %d writes, want 0", got-1)
	}
	baseline := counted.total(ns)
	w = readWorker(t, ns, "steady")
	w.Spec.Source.Inline.Code = "export default { fetch() { return new Response('changed') } }"
	if err := direct.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new generation to be reconciled", func() bool {
		w := readWorkerT(ns, "steady")
		return w.Status.ObservedGeneration != nil && *w.Status.ObservedGeneration == w.Generation
	})
	time.Sleep(1500 * time.Millisecond)
	if got := counted.total(ns) - baseline; got != 1 {
		t.Errorf("a spec change caused %d writes, want 1", got)
	}
}

// TestForeignObjectIsLeftUntouched is acceptance 2.
func TestForeignObjectIsLeftUntouched(t *testing.T) {
	ns := harness.NewNamespace(t)
	foreign := foreignDeployment(ns, "foreign-wk-cluster")
	create(t, foreign)
	before := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: foreign.Name}, before); err != nil {
		t.Fatal(err)
	}
	create(t, newWorker(ns, "foreign-wk", map[string]string{"foreign": "yes"}))
	eventually(t, "the Worker to be Degraded with ForeignObject", func() bool {
		return hasReady(ns, "foreign-wk", controller.False, controller.ReasonForeignObject)
	})
	condition := ready(t, ns, "foreign-wk")
	for _, want := range []string{"Deployment", "foreign-wk-cluster", ns} {
		if !strings.Contains(condition.Message, want) {
			t.Errorf("the message %q does not name %q", condition.Message, want)
		}
	}
	// The status write raises one watch event; after it has settled, nothing
	// brings the Worker back and nothing is written.
	time.Sleep(1500 * time.Millisecond)
	key := types.NamespacedName{Namespace: ns, Name: "foreign-wk"}
	calls := len(tester.times(key))
	writes := counted.total(ns)
	time.Sleep(2 * time.Second)
	if got := len(tester.times(key)); got > calls {
		t.Errorf("the foreign object was reconciled again: %d calls, want %d", got, calls)
	}
	if got := counted.total(ns); got != writes {
		t.Errorf("%d writes followed the foreign outcome, want 0", got-writes)
	}
	after := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: foreign.Name}, after); err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion || len(after.Labels) != 0 {
		t.Errorf("the foreign Deployment changed: %s became %s, labels %v", before.ResourceVersion, after.ResourceVersion, after.Labels)
	}
	if readWorker(t, ns, "foreign-wk").Status.Phase == nil || *readWorker(t, ns, "foreign-wk").Status.Phase != controller.PhaseDegraded {
		t.Error("the Worker is not Degraded")
	}
}

// TestSteadyErrorIsBounded is acceptance 3: from its first call, between
// three and five reconciles in nine seconds, and a resourceVersion that
// stops moving after the first second.
func TestSteadyErrorIsBounded(t *testing.T) {
	ns := harness.NewNamespace(t)
	key := types.NamespacedName{Namespace: ns, Name: "always-fails"}
	create(t, newWorker(ns, "always-fails", nil))
	eventually(t, "the first call", func() bool { return len(tester.times(key)) >= 1 })
	first := tester.times(key)[0]
	eventually(t, "the error condition", func() bool { return hasReady(ns, "always-fails", controller.False, controller.ReasonReconcileError) })
	time.Sleep(time.Until(first.Add(2 * time.Second)))
	stable := readWorker(t, ns, "always-fails").ResourceVersion
	time.Sleep(time.Until(first.Add(9 * time.Second)))
	calls := 0
	for _, at := range tester.times(key) {
		if at.Sub(first) < 9*time.Second {
			calls++
		}
	}
	if calls < 3 || calls > 5 {
		t.Errorf("%d reconciles in 9 seconds, want 3 to 5", calls)
	}
	if got := readWorker(t, ns, "always-fails").ResourceVersion; got != stable {
		t.Errorf("the resourceVersion moved from %s to %s while the error stayed the same", stable, got)
	}
	if w := readWorker(t, ns, "always-fails"); w.Status.ObservedGeneration != nil {
		t.Errorf("observedGeneration is %d after a failed reconcile, want unset", *w.Status.ObservedGeneration)
	}
}

// TestPanicIsRecoveredAndRetried: the manager keeps running after a
// panic, and the item is retried with the backoff.
func TestPanicIsRecoveredAndRetried(t *testing.T) {
	ns := harness.NewNamespace(t)
	key := types.NamespacedName{Namespace: ns, Name: "panics"}
	create(t, newWorker(ns, "panics", nil))
	eventually(t, "two calls", func() bool { return len(tester.times(key)) >= 2 })
	time.Sleep(2 * time.Second)
	if got := len(tester.times(key)); got > 4 {
		t.Errorf("%d reconciles of a panicking Worker, want at most 4", got)
	}
	if got := len(readWorker(t, ns, "panics").Status.Conditions); got != 0 {
		t.Errorf("a recovered panic wrote %d conditions, want none", got)
	}
	create(t, newWorker(ns, "after-panic", nil))
	eventually(t, "a Worker after the panic to be Ready", func() bool { return hasReady(ns, "after-panic", controller.True, "") })
}

// TestRequeueAfterWaits: three waits of 200 milliseconds, then success.
func TestRequeueAfterWaits(t *testing.T) {
	ns := harness.NewNamespace(t)
	key := types.NamespacedName{Namespace: ns, Name: "waits"}
	start := time.Now()
	create(t, newWorker(ns, "waits", nil))
	eventually(t, "waits to be Ready", func() bool { return hasReady(ns, "waits", controller.True, "") })
	elapsed := time.Since(start)
	if elapsed < 500*time.Millisecond || elapsed > 3*time.Second {
		t.Errorf("the Worker became Ready after %s, want between 500 milliseconds and 3 seconds", elapsed.Round(time.Millisecond))
	}
	time.Sleep(1500 * time.Millisecond)
	if got := len(tester.times(key)); got < 4 || got > 6 {
		t.Errorf("%d reconciles, want 4 to 6", got)
	}
}

// TestIndexesAnswer is acceptance 5, on the cached client only.
func TestIndexesAnswer(t *testing.T) {
	ns := harness.NewNamespace(t)
	pinned := newWorker(ns, "pinned", nil)
	create(t, pinned)
	plain := newWorker(ns, "plain", nil)
	create(t, plain)
	withRef := newWorker(ns, "with-ref", nil)
	withRef.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: strPtr("store-a")}
	create(t, withRef)
	// The test reconciler has written the status by now: the pin is written
	// on a fresh read.
	eventually(t, "pinned to be Ready", func() bool { return hasReady(ns, "pinned", controller.True, "") })
	pinned = readWorker(t, ns, "pinned")
	pinned.Status.StoreName = strPtr("store-a")
	if err := direct.Status().Update(t.Context(), pinned); err != nil {
		t.Fatal(err)
	}
	list := func(index, value string) []string {
		var workers v1alpha1.WorkerList
		if err := counted.List(t.Context(), &workers, ctrlclient.InNamespace(ns), ctrlclient.MatchingFields{index: value}); err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, w := range workers.Items {
			names = append(names, w.Name)
		}
		return names
	}
	eventually(t, "the store index to list pinned", func() bool { return equal(list(controller.StoreIndex, "store-a"), []string{"pinned"}) })
	eventually(t, "the unbound index to list plain and with-ref", func() bool {
		return equal(list(controller.UnboundIndex, controller.UnboundValue), []string{"plain", "with-ref"})
	})
	eventually(t, "the storeRef index to list with-ref", func() bool { return equal(list(controller.StoreRefIndex, "store-a"), []string{"with-ref"}) })
	if got := list(controller.StoreIndex, "store-a"); len(got) != 1 {
		t.Errorf("the store index lists %v", got)
	}
	var workers v1alpha1.WorkerList
	if err := direct.List(t.Context(), &workers, ctrlclient.InNamespace(ns), ctrlclient.MatchingFields{controller.UnboundIndex: controller.UnboundValue}); err == nil {
		t.Error("the direct client answered a field selector, which it does not support")
	}
}

func equal(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]bool{}
	for _, name := range got {
		seen[name] = true
	}
	for _, name := range want {
		if !seen[name] {
			return false
		}
	}
	return true
}

func strPtr(s string) *string { return &s }

// TestSecondApplyChildWritesNothing proves on a real API server that the
// second pass of ApplyChild on a managed Deployment writes nothing: the
// next state is built from the stored object, so the defaults the API
// server filled in are kept and are no difference.
func TestSecondApplyChildWritesNothing(t *testing.T) {
	ns := harness.NewNamespace(t)
	create(t, newWorker(ns, "child-wk", map[string]string{"child": "yes"}))
	eventually(t, "the child Worker to be Ready", func() bool {
		w := readWorkerT(ns, "child-wk")
		for _, c := range w.Status.Conditions {
			if c.Type == controller.CondReady && c.Status == controller.False {
				t.Fatalf("the child Worker is not Ready: %s", c.Message)
			}
		}
		return hasReady(ns, "child-wk", controller.True, "")
	})
	deployment := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "child-wk-cluster"}, deployment); err != nil {
		t.Fatal(err)
	}
	if deployment.Spec.Strategy.Type == "" || deployment.Spec.RevisionHistoryLimit == nil || deployment.Spec.ProgressDeadlineSeconds == nil {
		t.Errorf("the API server filled no defaults: strategy %q, revisionHistoryLimit %v, progressDeadlineSeconds %v", deployment.Spec.Strategy.Type, deployment.Spec.RevisionHistoryLimit, deployment.Spec.ProgressDeadlineSeconds)
	}
	if ref := metav1.GetControllerOf(deployment); ref == nil || ref.Kind != "Worker" {
		t.Errorf("the Deployment has no controller owner reference: %+v", deployment.OwnerReferences)
	}
	// Every further pass applies the child on the server; an apply that
	// changes nothing moves no resource version, so the child stays as it
	// is and no watch event follows. The status of the Worker is not
	// written again.
	time.Sleep(1500 * time.Millisecond)
	// The child is read after the settle, not before: the first apply
	// of the manager on a child the test reconciler created is a change
	// (it adds the manager to the fields), and the version read before
	// the settle is the one before that apply.
	if err := direct.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "child-wk-cluster"}, deployment); err != nil {
		t.Fatal(err)
	}
	writes := counted.total(ns)
	stored := deployment.ResourceVersion
	time.Sleep(3 * time.Second)
	if got := counted.total(ns); got != writes {
		t.Errorf("%d requests on the unchanged Worker, want 0", got-writes)
	}
	if err := direct.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "child-wk-cluster"}, deployment); err != nil {
		t.Fatal(err)
	}
	if deployment.ResourceVersion != stored {
		t.Errorf("the unchanged child moved from %s to %s", stored, deployment.ResourceVersion)
	}
	// A different desired state is one update of the child.
	desired := desiredDeployment(readWorker(t, ns, "child-wk"))
	replicas := int32(5)
	desired.Spec.Replicas = &replicas
	changed, err := controller.ApplyChild(t.Context(), direct, schemeOf(t), readWorker(t, ns, "child-wk"), controller.ComponentDeployment, desired, func(existing, desired ctrlclient.Object) {
		existing.(*appsv1.Deployment).Spec = desired.(*appsv1.Deployment).Spec
	})
	if err != nil || !changed {
		t.Fatalf("ApplyChild on a different spec: changed %v, err %v", changed, err)
	}
	changed, err = controller.ApplyChild(t.Context(), direct, schemeOf(t), readWorker(t, ns, "child-wk"), controller.ComponentDeployment, desired, func(existing, desired ctrlclient.Object) {
		existing.(*appsv1.Deployment).Spec = desired.(*appsv1.Deployment).Spec
	})
	if err != nil || changed {
		t.Fatalf("ApplyChild again: changed %v, err %v; want no write", changed, err)
	}
}

func schemeOf(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

// TestClassifyReadsAFreshObject pins the defect a review found: a Get
// into an object that already holds labels keeps them where the server
// sends none, so an unlabelled foreign Secret would pass for managed
// when the probe was labelled. The client here is the uncached one, as
// for Secrets in the manager.
func TestClassifyReadsAFreshObject(t *testing.T) {
	ns := harness.NewNamespace(t)
	foreign := &corev1.Secret{Data: map[string][]byte{"key": []byte("value")}}
	foreign.Name = "probe-secret"
	foreign.Namespace = ns
	create(t, foreign)
	worker := newWorker(ns, "owner-wk", nil)
	worker.UID = "the-owner"
	probe := &corev1.Secret{}
	probe.Name = foreign.Name
	probe.Namespace = ns
	controller.SetManagedLabels(probe, worker, controller.ComponentClusterKey)
	state, foreignErr, err := controller.Classify(t.Context(), direct, schemeOf(t), worker, probe)
	if err != nil {
		t.Fatal(err)
	}
	if state != controller.Foreign || foreignErr == nil || foreignErr.Kind != "Secret" {
		t.Errorf("Classify returned %s with %+v for an unlabelled Secret probed with labels", state, foreignErr)
	}
	_, err = controller.ApplyChild(t.Context(), direct, schemeOf(t), worker, controller.ComponentClusterKey, probe, func(existing, desired ctrlclient.Object) {
		existing.(*corev1.Secret).Data = desired.(*corev1.Secret).Data
	})
	if !errors.As(err, &foreignErr) {
		t.Errorf("ApplyChild returned %v for an unlabelled Secret, want ErrForeignObject", err)
	}
	after := &corev1.Secret{}
	if err := direct.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: foreign.Name}, after); err != nil {
		t.Fatal(err)
	}
	if len(after.Labels) != 0 || after.ResourceVersion != foreign.ResourceVersion {
		t.Errorf("the foreign Secret changed: labels %v, resourceVersion %s became %s", after.Labels, foreign.ResourceVersion, after.ResourceVersion)
	}
}
