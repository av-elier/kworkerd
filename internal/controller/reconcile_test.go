package controller

import (
	"errors"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// TestRateLimiterSequence pins the waits of one failing item and the cap.
func TestRateLimiterSequence(t *testing.T) {
	limiter := NewRateLimiter()
	item := reconcile.Request{NamespacedName: ctrlKey("default", "wk")}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second, BackoffCap, BackoffCap, BackoffCap}
	for i, expected := range want {
		if got := limiter.When(item); got != expected {
			t.Errorf("failure %d waits %s, want %s", i+1, got, expected)
		}
	}
	// The bucket bounds the whole controller: many items at once never wait
	// more than the bucket makes them, which is far below the item backoff.
	other := reconcile.Request{NamespacedName: ctrlKey("default", "other")}
	if got := limiter.When(other); got > time.Second {
		t.Errorf("a fresh item waits %s during a burst, want at most a second", got)
	}
	limiter.Forget(item)
	if limiter.NumRequeues(item) != 0 {
		t.Errorf("after Forget the item has %d requeues", limiter.NumRequeues(item))
	}
	if got := limiter.When(item); got != time.Second {
		t.Errorf("after Forget the item waits %s, want a second", got)
	}
}

func ctrlKey(namespace, name string) types.NamespacedName {
	return types.NamespacedName{Namespace: namespace, Name: name}
}

func TestOutcome(t *testing.T) {
	if result, err := Outcome(nil); err != nil || result.RequeueAfter != 0 {
		t.Errorf("nil error: %+v, %v", result, err)
	}
	if result, err := Outcome(ErrConflict); err != nil || result.RequeueAfter != ConflictWait {
		t.Errorf("conflict: %+v, %v; want a wait of %s", result, err, ConflictWait)
	}
	apiConflict := apierrors.NewConflict(schema.GroupResource{Resource: "workers"}, "wk", errors.New("the object has been modified"))
	if result, err := Outcome(apiConflict); err != nil || result.RequeueAfter != ConflictWait {
		t.Errorf("API conflict: %+v, %v; want a wait of %s", result, err, ConflictWait)
	}
	plain := errors.New("a failure")
	if _, err := Outcome(plain); !errors.Is(err, plain) {
		t.Errorf("plain error: %v, want the error itself", err)
	}
	if result := RequeueAfter(3 * time.Second); result.RequeueAfter != 3*time.Second {
		t.Errorf("RequeueAfter: %+v", result)
	}
}

func TestControllerOptionsWithConcurrency(t *testing.T) {
	if got := ControllerOptions().MaxConcurrentReconciles; got != 1 {
		t.Fatalf("ControllerOptions().MaxConcurrentReconciles = %d, want 1", got)
	}
	if got := ControllerOptionsWithConcurrency(0).MaxConcurrentReconciles; got != 1 {
		t.Fatalf("concurrency=0 defaulted to %d, want 1", got)
	}
	if got := ControllerOptionsWithConcurrency(-5).MaxConcurrentReconciles; got != 1 {
		t.Fatalf("concurrency=-5 defaulted to %d, want 1", got)
	}
	if got := ControllerOptionsWithConcurrency(4).MaxConcurrentReconciles; got != 4 {
		t.Fatalf("concurrency=4 got %d, want 4", got)
	}
}
