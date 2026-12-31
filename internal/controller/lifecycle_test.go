package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

func TestParseLifecycleTTL(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"1m", time.Minute},
		{"60s", time.Minute},
		{"2h30m", 2*time.Hour + 30*time.Minute},
		{"8760h", 8760 * time.Hour},
	} {
		got, err := parseLifecycleTTL(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("parseLifecycleTTL(%q) = (%s, %v), want (%s, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "59s", "8761h", "1.5h", "100ms", "1d", "-1h", "0s"} {
		if _, err := parseLifecycleTTL(bad); err == nil {
			t.Errorf("parseLifecycleTTL(%q) succeeded, want error", bad)
		}
	}
}

func TestParseLifecycleExpiresAt(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"2030-01-01T12:00:00Z", "2030-01-01T12:00:00Z"},
		{"2030-01-01T12:00:00+05:00", "2030-01-01T07:00:00Z"},
		{"2030-01-01T12:00:00-08:00", "2030-01-01T20:00:00Z"},
		{"2030-01-01T12:00:00.456z", "2030-01-01T12:00:00Z"},
	} {
		got, err := parseLifecycleExpiresAt(tc.raw)
		if err != nil {
			t.Errorf("parseLifecycleExpiresAt(%q) error: %v", tc.raw, err)
			continue
		}
		if FormatTime(got) != tc.want {
			t.Errorf("parseLifecycleExpiresAt(%q) formatted = %q, want %q", tc.raw, FormatTime(got), tc.want)
		}
	}
	if _, err := parseLifecycleExpiresAt("2030-02-30T00:00:00Z"); err == nil {
		t.Error("invalid calendar date accepted")
	}
	if _, err := parseLifecycleExpiresAt("not-a-date"); err == nil {
		t.Error("garbage timestamp accepted")
	}
}

func TestEvaluateLifecycle(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	created := metav1.NewTime(now.Add(-30 * time.Minute))

	// Unset: zero requeue (v0.4.0 parity).
	w := &v1alpha1.Worker{}
	if lc := evaluateLifecycle(w, now); lc.active || lc.requeue != 0 || lc.expired || lc.invalidMsg != "" {
		t.Fatalf("unset lifecycle = %+v, want zero", lc)
	}
	// Empty struct rejected defensively.
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{}
	if lc := evaluateLifecycle(w, now); lc.invalidMsg == "" {
		t.Fatalf("empty lifecycle accepted: %+v", lc)
	}
	// Both fields rejected defensively.
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{
		TTLAfterCreated: ptr.To("1h"),
		ExpiresAt:       ptr.To("2030-01-02T00:00:00Z"),
	}
	if lc := evaluateLifecycle(w, now); lc.invalidMsg == "" {
		t.Fatalf("both lifecycle fields accepted: %+v", lc)
	}
	// TTL active with 30m remaining.
	w.CreationTimestamp = created
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{TTLAfterCreated: ptr.To("1h")}
	lc := evaluateLifecycle(w, now)
	if !lc.active || lc.expired || lc.requeue != 30*time.Minute || lc.expiresAtStr != "2030-01-01T12:30:00Z" {
		t.Fatalf("ttl active = %+v", lc)
	}
	// TTL capped at 24h requeue.
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{TTLAfterCreated: ptr.To("72h")}
	lc = evaluateLifecycle(w, now)
	if lc.requeue != MaxLifecycleRequeue {
		t.Fatalf("requeue = %s, want %s", lc.requeue, MaxLifecycleRequeue)
	}
	// Sub-second remaining floors requeue to 1s.
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To("2030-01-01T12:00:00.250Z")}
	lc = evaluateLifecycle(w, now)
	if lc.expired || lc.requeue != time.Second {
		t.Fatalf("sub-second remaining = %+v, want requeue=1s", lc)
	}
	// Exact boundary triggers expiry.
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To("2030-01-01T12:00:00Z")}
	lc = evaluateLifecycle(w, now)
	if !lc.expired {
		t.Fatalf("exact expiry boundary not expired: %+v", lc)
	}
	// Offset normalized to UTC.
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To("2030-01-01T18:00:00+05:00")}
	lc = evaluateLifecycle(w, now)
	if lc.expired || lc.expiresAtStr != "2030-01-01T13:00:00Z" || lc.requeue != time.Hour {
		t.Fatalf("offset expiresAt = %+v", lc)
	}
}

func TestMinNonZeroDuration(t *testing.T) {
	if got := minNonZeroDuration(0, 0); got != 0 {
		t.Errorf("got %s, want 0", got)
	}
	if got := minNonZeroDuration(0, 5*time.Second); got != 5*time.Second {
		t.Errorf("got %s, want 5s", got)
	}
	if got := minNonZeroDuration(5*time.Second, 0); got != 5*time.Second {
		t.Errorf("got %s, want 5s", got)
	}
	if got := minNonZeroDuration(10*time.Second, 3*time.Second); got != 3*time.Second {
		t.Errorf("got %s, want 3s", got)
	}
}
