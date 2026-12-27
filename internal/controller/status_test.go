package controller

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// testScheme holds the core types and the types of the API.
func testScheme(t *testing.T) *runtime.Scheme {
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

func int64Ptr(i int64) *int64 { return &i }

// storedCondition is a condition written for generation 1 at a fixed time.
func storedCondition(status, reason string) *v1alpha1.Condition {
	c := NewCondition(CondReady, status, reason, "message")
	c.ObservedGeneration = int64Ptr(1)
	c.LastTransitionTime = "2026-01-02T03:04:05Z"
	return &c
}

func newWorker(generation int64, observed *int64, ready *v1alpha1.Condition) *v1alpha1.Worker {
	w := &v1alpha1.Worker{}
	w.Name = "wk"
	w.Namespace = "default"
	w.Generation = generation
	w.Status.ObservedGeneration = observed
	if ready != nil {
		w.Status.Conditions = []v1alpha1.Condition{*ready}
		phase := PhaseFromReady(ready)
		w.Status.Phase = &phase
	}
	return w
}

func workerClient(t *testing.T, worker *v1alpha1.Worker) ctrlclient.WithWatch {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(worker).WithStatusSubresource(&v1alpha1.Worker{}).Build()
}

var fixed = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func useFixedClock(t *testing.T) {
	t.Helper()
	previous := clock
	tick := 0
	clock = func() time.Time {
		tick++
		return fixed.Add(time.Duration(tick) * time.Second)
	}
	t.Cleanup(func() { clock = previous })
}

func TestWriteStatusGuardsReadyBehindTheGeneration(t *testing.T) {
	useFixedClock(t)
	for _, tc := range []struct {
		name       string
		observed   *int64
		ready      *v1alpha1.Condition
		wantStatus string
		wantReason string
		wantPhase  string
	}{
		{"behind with Ready True", int64Ptr(1), storedCondition(True, ""), Unknown, ReasonGenerationStale, PhasePending},
		{"behind with Ready False", int64Ptr(1), storedCondition(False, ReasonReconcileError), False, ReasonReconcileError, PhaseDegraded},
		{"ahead", int64Ptr(3), storedCondition(True, ""), True, "", PhaseReady},
		{"equal", int64Ptr(2), storedCondition(True, ""), True, "", PhaseReady},
		{"unset with Ready True", nil, storedCondition(True, ""), Unknown, ReasonGenerationStale, PhasePending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := newWorker(2, tc.observed, tc.ready)
			c := workerClient(t, worker)
			fetched := &v1alpha1.Worker{}
			key := ctrlclient.ObjectKeyFromObject(worker)
			if err := c.Get(context.Background(), key, fetched); err != nil {
				t.Fatal(err)
			}
			_, err := WriteStatus(t.Context(), c, fetched, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			ready := FindCondition(fetched.Status.Conditions, CondReady)
			if ready == nil || ready.Status != tc.wantStatus || ready.Reason != tc.wantReason {
				t.Errorf("Ready is %+v, want %s/%s", ready, tc.wantStatus, tc.wantReason)
			}
			if fetched.Status.Phase == nil || *fetched.Status.Phase != tc.wantPhase {
				t.Errorf("phase is %v, want %s", fetched.Status.Phase, tc.wantPhase)
			}
			wantObserved := int64(0)
			if tc.observed != nil {
				wantObserved = *tc.observed
			}
			if (fetched.Status.ObservedGeneration == nil) != (tc.observed == nil) || tc.observed != nil && *fetched.Status.ObservedGeneration != wantObserved {
				t.Errorf("observedGeneration changed to %v", fetched.Status.ObservedGeneration)
			}
		})
	}
}

func TestWriteStatusWritesOncePerGeneration(t *testing.T) {
	useFixedClock(t)
	worker := newWorker(1, nil, nil)
	c := workerClient(t, worker)
	fetched := &v1alpha1.Worker{}
	key := ctrlclient.ObjectKeyFromObject(worker)
	ctx := context.Background()
	if err := c.Get(ctx, key, fetched); err != nil {
		t.Fatal(err)
	}
	setReady := func(status StatusNext) {
		SetCondition(status.Conditions, NewCondition(CondReady, True, "", "ready"), fetched.Generation, clock())
	}
	// A completed reconcile writes Ready=True and observedGeneration once,
	// and nothing on the next pass.
	written, err := WriteStatus(ctx, c, fetched, true, setReady)
	if err != nil || !written {
		t.Fatalf("first write: written %v, err %v", written, err)
	}
	if fetched.Status.ObservedGeneration == nil || *fetched.Status.ObservedGeneration != 1 || *fetched.Status.Phase != PhaseReady {
		t.Fatalf("after the first write: observed %v, phase %v", fetched.Status.ObservedGeneration, fetched.Status.Phase)
	}
	written, err = WriteStatus(ctx, c, fetched, true, setReady)
	if err != nil || written {
		t.Fatalf("second write: written %v, err %v; want no write", written, err)
	}
	// A new generation that did not complete turns the stored Ready=True
	// into Unknown/GenerationStale with one write, keeps observedGeneration,
	// and a repeated pass writes nothing.
	fetched.Generation = 2
	written, err = WriteStatus(ctx, c, fetched, false, setReady)
	if err != nil || !written {
		t.Fatalf("write on a new generation: written %v, err %v; want a write", written, err)
	}
	if ready := FindCondition(fetched.Status.Conditions, CondReady); ready == nil || ready.Status != Unknown || ready.Reason != ReasonGenerationStale {
		t.Errorf("Ready is %+v behind the generation, want Unknown/GenerationStale", ready)
	}
	if *fetched.Status.ObservedGeneration != 1 {
		t.Errorf("observedGeneration moved to %d without a completed reconcile", *fetched.Status.ObservedGeneration)
	}
	written, err = WriteStatus(ctx, c, fetched, false, setReady)
	if err != nil || written {
		t.Fatalf("repeated pass behind the generation: written %v, err %v; want no write", written, err)
	}
	// The completed reconcile of the new generation writes once.
	written, err = WriteStatus(ctx, c, fetched, true, setReady)
	if err != nil || !written {
		t.Fatalf("write after completion: written %v, err %v; want a write", written, err)
	}
	if ready := FindCondition(fetched.Status.Conditions, CondReady); ready.Status != True || *fetched.Status.Phase != PhaseReady || *fetched.Status.ObservedGeneration != 2 {
		t.Errorf("after completion: Ready %+v, phase %s, observed %d", ready, *fetched.Status.Phase, *fetched.Status.ObservedGeneration)
	}
	// A stored list with a duplicate type is reduced to one entry.
	dup := newWorker(1, int64Ptr(1), nil)
	dup.Status.Conditions = []v1alpha1.Condition{*storedCondition(True, ""), *storedCondition(False, "")}
	c2 := workerClient(t, dup)
	if err := c2.Get(ctx, ctrlclient.ObjectKeyFromObject(dup), dup); err != nil {
		t.Fatal(err)
	}
	written, err = WriteStatus(ctx, c2, dup, true, setReady)
	if err != nil || !written || len(dup.Status.Conditions) != 1 {
		t.Errorf("duplicate types: written %v, err %v, %d conditions", written, err, len(dup.Status.Conditions))
	}
}

func TestWriteStatusRefusesAnObjectWithoutStatus(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	if _, err := WriteStatus(t.Context(), c, &unstructured.Unstructured{}, false, nil); err == nil {
		t.Error("WriteStatus accepted an unstructured object")
	}
	if _, err := StatusOfObject(&corev1.Pod{}); err == nil {
		t.Error("StatusOfObject accepted a Pod")
	}
}
