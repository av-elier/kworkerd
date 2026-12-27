package controller

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// toUpstream converts a condition to the type of apimachinery.
func toUpstream(c v1alpha1.Condition) metav1.Condition {
	parsed, err := time.Parse(time.RFC3339, c.LastTransitionTime)
	if err != nil {
		parsed = time.Time{}
	}
	condition := metav1.Condition{
		Type: c.Type, Status: metav1.ConditionStatus(c.Status), Reason: c.Reason, Message: c.Message,
		LastTransitionTime: metav1.NewTime(parsed),
	}
	if c.ObservedGeneration != nil {
		condition.ObservedGeneration = *c.ObservedGeneration
	}
	return condition
}

// TestSetConditionMatchesUpstream runs one sequence through SetCondition
// and through meta.SetStatusCondition and requires the same result at
// every step: a new type, the same status with another message, the same
// status and message, a status change, another generation, a second new
// type, and a status change back.
func TestSetConditionMatchesUpstream(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tick := 0
	// The clock advances on every call: the same status keeps the stored
	// transition time, and a status change moves it.
	clock = func() time.Time {
		tick++
		return start.Add(time.Duration(tick) * time.Minute)
	}
	defer func() { clock = time.Now }()
	var ours []v1alpha1.Condition
	var theirs []metav1.Condition
	steps := []struct {
		generation int64
		condition  v1alpha1.Condition
	}{
		{1, NewCondition(CondReady, Unknown, ReasonReconciling, "a")},
		{1, NewCondition(CondReady, Unknown, ReasonReconciling, "another message")},
		{1, NewCondition(CondReady, Unknown, ReasonReconciling, "another message")},
		{1, NewCondition(CondStoreReady, True, "", "b")},
		{1, NewCondition(CondReady, True, "", "now ready")},
		{2, NewCondition(CondReady, False, ReasonReconcileError, "failed")},
		{2, NewCondition(CondReady, Unknown, ReasonReconciling, "a")},
	}
	for i, step := range steps {
		now := clock()
		oursChanged := SetCondition(&ours, step.condition, step.generation, now)
		upstreamCondition := toUpstream(step.condition)
		upstreamCondition.LastTransitionTime = metav1.NewTime(now)
		upstreamCondition.ObservedGeneration = step.generation
		theirsChanged := meta.SetStatusCondition(&theirs, upstreamCondition)
		if oursChanged != theirsChanged {
			t.Errorf("step %d: SetCondition reports %v, upstream %v", i, oursChanged, theirsChanged)
		}
		if len(ours) != len(theirs) {
			t.Fatalf("step %d: %d conditions, upstream %d", i, len(ours), len(theirs))
		}
		for j := range ours {
			a, b := toUpstream(ours[j]), theirs[j]
			if a.Status != b.Status || a.Reason != b.Reason || a.Message != b.Message || a.ObservedGeneration != b.ObservedGeneration || !a.LastTransitionTime.Equal(&b.LastTransitionTime) {
				t.Errorf("step %d, condition %d (%s): %+v vs upstream %+v", i, j, ours[j].Type, a, b)
			}
		}
	}
}

func TestSetConditionFormatsAndCuts(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("CET", 3600))
	var conditions []v1alpha1.Condition
	long := NewCondition(CondReady, False, ReasonReconcileError, strings.Repeat("x", MaxMessageLength+10))
	SetCondition(&conditions, long, 1, now)
	if conditions[0].LastTransitionTime != "2026-01-02T02:04:05Z" {
		t.Errorf("the time is %q, want RFC 3339 in UTC with the zone", conditions[0].LastTransitionTime)
	}
	if len(conditions[0].Message) != MaxMessageLength {
		t.Errorf("the message has %d characters, want %d", len(conditions[0].Message), MaxMessageLength)
	}
	if conditions[0].ObservedGeneration == nil || *conditions[0].ObservedGeneration != 1 {
		t.Error("observedGeneration is not set")
	}
}

func TestNewConditionsKeepsTheFirstOfEachType(t *testing.T) {
	stored := []v1alpha1.Condition{
		{Type: CondReady, Status: True, Reason: "first"},
		{Type: CondReady, Status: False, Reason: "second"},
		{Type: CondStoreReady, Status: True},
	}
	got := NewConditions(stored)
	if len(got) != 2 || got[0].Reason != "first" || got[1].Type != CondStoreReady {
		t.Errorf("NewConditions returned %v", got)
	}
	if len(stored) != 3 {
		t.Error("NewConditions changed the stored list")
	}
}

func TestPhaseFromReady(t *testing.T) {
	for _, tc := range []struct {
		ready *v1alpha1.Condition
		phase string
	}{
		{nil, PhasePending},
		{&v1alpha1.Condition{Status: Unknown}, PhasePending},
		{&v1alpha1.Condition{Status: False}, PhaseDegraded},
		{&v1alpha1.Condition{Status: True}, PhaseReady},
	} {
		if got := PhaseFromReady(tc.ready); got != tc.phase {
			t.Errorf("phase of %v is %q, want %q", tc.ready, got, tc.phase)
		}
	}
}

func TestReasonsAreCamelCase(t *testing.T) {
	for _, reason := range reasons {
		if !CamelCase(reason) {
			t.Errorf("%q is not CamelCase", reason)
		}
	}
}

func TestSetConditionCutsOnARuneBoundary(t *testing.T) {
	var conditions []v1alpha1.Condition
	message := strings.Repeat("é", MaxMessageLength/2+10)
	SetCondition(&conditions, NewCondition(CondReady, False, ReasonReconcileError, message), 1, fixed)
	cut := conditions[0].Message
	if !utf8.ValidString(cut) || len([]rune(cut)) != MaxMessageLength/2 {
		t.Errorf("the cut message has %d runes and is valid UTF-8: %v", len([]rune(cut)), utf8.ValidString(cut))
	}
}

func TestStagerContractReasonsMatchController(t *testing.T) {
	pairs := []struct {
		name, contractReason, controllerReason string
	}{
		{"WranglerJsonInvalid", stagercontract.ReasonWranglerJsonInvalid, ReasonWranglerJsonInvalid},
		{"BindingNameConflict", stagercontract.ReasonBindingNameConflict, ReasonBindingNameConflict},
		{"BundleTooLarge", stagercontract.ReasonBundleTooLarge, ReasonBundleTooLarge},
		{"StagerContractMismatch", stagercontract.ReasonStagerContractMismatch, ReasonStagerContractMismatch},
		{"DigestMismatch", stagercontract.ReasonDigestMismatch, ReasonDigestMismatch},
	}
	for _, p := range pairs {
		if p.contractReason != p.controllerReason {
			t.Errorf("%s mismatch: stagercontract=%q controller=%q", p.name, p.contractReason, p.controllerReason)
		}
	}
}
