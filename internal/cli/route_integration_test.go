package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func typedWorkerToUnstructured(t *testing.T, w *v1alpha1.Worker) *unstructured.Unstructured {
	t.Helper()
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal typed Worker: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal unstructured Worker: %v", err)
	}
	return &unstructured.Unstructured{Object: obj}
}

// TestCLIReadsBlock14ATypedRouteAndLifecycleContract verifies wire-level
// compatibility between Block 14A's typed Worker (spec.route, spec.lifecycle,
// status.url, status.expiresAt, RouteReady, RouteConfigured/WorkerExpired
// events) and Block 14B's unstructured CLI (SummarizeWorker, WaitForWorker,
// RunTail).
func TestCLIReadsBlock14ATypedRouteAndLifecycleContract(t *testing.T) {
	const previewURL = "https://pr-42-1a2b3c4d5e6f.workers.example.com"
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)

	mkWorker := func(phase, readyStatus, readyReason, routeStatus, routeReason string) *unstructured.Unstructured {
		w := &v1alpha1.Worker{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "kworkerd.io/v1alpha1",
				Kind:       "Worker",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:              "pr-42",
				Namespace:         "pr-previews",
				UID:               types.UID("uid-pr-42"),
				Generation:        3,
				CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Minute)),
			},
			Spec: v1alpha1.WorkerSpec{
				Source: v1alpha1.WorkerSource{
					Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok'); } };"},
				},
				Storage: &v1alpha1.WorkerStorage{
					DeletionPolicy: ptr.To("Purge"),
				},
				Route: &v1alpha1.WorkerRoute{},
				Lifecycle: &v1alpha1.WorkerLifecycle{
					TTLAfterCreated: ptr.To("24h"),
				},
			},
			Status: v1alpha1.WorkerStatus{
				ObservedGeneration: ptr.To(int64(3)),
				Phase:              ptr.To(phase),
				Replicas:           ptr.To(int32(1)),
				DesiredReplicas:    ptr.To(int32(1)),
				ReadyReplicas:      ptr.To(int32(1)),
				URL:                ptr.To(previewURL),
				ExpiresAt:          ptr.To(now.Add(24 * time.Hour).Format(time.RFC3339)),
				Conditions: []v1alpha1.Condition{
					{
						Type:               controller.CondRouteReady,
						Status:             routeStatus,
						Reason:             routeReason,
						ObservedGeneration: ptr.To(int64(3)),
					},
					{
						Type:               "Ready",
						Status:             readyStatus,
						Reason:             readyReason,
						ObservedGeneration: ptr.To(int64(3)),
					},
				},
			},
		}
		return typedWorkerToUnstructured(t, w)
	}

	// 1. status.url present while RouteReady=Unknown / Ready=Unknown MUST NOT
	// cause WaitForWorker to exit early; it must wait until Ready=True.
	attaching := mkWorker("RollingOut", "Unknown", "Reconciling", "Unknown", "Reconciling")
	ready := mkWorker("Ready", "True", "Ready", "True", "Ready")

	kc, dyn, _ := newFakeKubeClients(attaching)
	kc.Namespace = "pr-previews"
	var polls int
	dyn.PrependReactor("get", "workers", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		polls++
		if polls < 2 {
			return true, attaching.DeepCopy(), nil
		}
		return true, ready.DeepCopy(), nil
	})

	var waitOut bytes.Buffer
	res, err := WaitForWorker(t.Context(), kc, WaitOptions{
		Namespace: "pr-previews",
		Name:      "pr-42",
		Timeout:   5 * time.Second,
		PollEvery: 5 * time.Millisecond,
		Out:       &waitOut,
	})
	if err != nil {
		t.Fatalf("WaitForWorker expected Ready transition, got err=%v", err)
	}
	if polls < 2 {
		t.Fatalf("WaitForWorker returned prematurely on status.url while Ready=Unknown (polls=%d)", polls)
	}
	if res.URL != previewURL || res.Ready != "True" {
		t.Fatalf("unexpected WaitForWorker result: url=%q ready=%q", res.URL, res.Ready)
	}

	// 2. SummarizeWorker exposes canonical URL and RouteReady condition from typed JSON.
	sum := SummarizeWorker(ready, now)
	if sum.URL != previewURL {
		t.Fatalf("SummarizeWorker URL=%q, want %q", sum.URL, previewURL)
	}
	foundRouteCond := false
	for _, c := range sum.Conditions {
		if c.Type == controller.CondRouteReady && c.Status == "True" {
			foundRouteCond = true
		}
	}
	if !foundRouteCond {
		t.Fatalf("SummarizeWorker missing RouteReady=True condition: %+v", sum.Conditions)
	}

	// 3. Retained status.url alongside RouteReady=False/RouteHostConflict + Phase=Degraded
	// fails fast with exit 1 naming RouteHostConflict.
	conflict := mkWorker("Degraded", "False", controller.ReasonRouteHostConflict, "False", controller.ReasonRouteHostConflict)
	kcConflict, _, _ := newFakeKubeClients(conflict)
	kcConflict.Namespace = "pr-previews"
	conflictRes, err := WaitForWorker(t.Context(), kcConflict, WaitOptions{
		Namespace: "pr-previews",
		Name:      "pr-42",
		Timeout:   5 * time.Second,
		PollEvery: 5 * time.Millisecond,
	})
	if stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed || !strings.Contains(err.Error(), controller.ReasonRouteHostConflict) {
		t.Fatalf("expected fast Degraded/RouteHostConflict exit 1, got err=%v", err)
	}
	if conflictRes.URL != previewURL {
		t.Fatalf("expected retained status.url=%q on RouteHostConflict, got %q", previewURL, conflictRes.URL)
	}

	// 4. RunTail surfaces status.url and Block 14A events.k8s.io/v1 Events cleanly.
	kcTail, _, kube := newFakeKubeClients(ready)
	kcTail.Namespace = "pr-previews"
	if _, err := kube.EventsV1().Events("pr-previews").Create(t.Context(), &eventsv1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "ev-route", Namespace: "pr-previews", UID: "ev-uid-1"},
		Regarding:  corev1.ObjectReference{Kind: "Worker", Name: "pr-42", Namespace: "pr-previews", UID: "uid-pr-42"},
		Type:       "Normal",
		Reason:     "RouteConfigured",
		Note:       "applied HTTPRoute pr-42",
		EventTime:  metav1.NewMicroTime(now),
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create RouteConfigured event: %v", err)
	}
	if _, err := kube.EventsV1().Events("pr-previews").Create(t.Context(), &eventsv1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "ev-exp", Namespace: "pr-previews", UID: "ev-uid-2"},
		Regarding:  corev1.ObjectReference{Kind: "Worker", Name: "pr-42", Namespace: "pr-previews", UID: "uid-pr-42"},
		Type:       "Normal",
		Reason:     "WorkerExpired",
		Note:       "lifecycle TTL expired; deleting Worker",
		EventTime:  metav1.NewMicroTime(now.Add(time.Second)),
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create WorkerExpired event: %v", err)
	}

	var tailBuf bytes.Buffer
	if err := RunTail(t.Context(), kcTail, TailOptions{
		Namespace:  "pr-previews",
		WorkerName: "pr-42",
		Follow:     false,
		Events:     true,
		StageLogs:  true,
		JSON:       true,
		Out:        &tailBuf,
		Now:        func() time.Time { return now },
	}); err != nil {
		t.Fatalf("RunTail error: %v", err)
	}
	var sawStatusURL, sawRouteEv, sawExpiredEv bool
	for _, line := range strings.Split(strings.TrimSpace(tailBuf.String()), "\n") {
		if line == "" {
			continue
		}
		var ev TailEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid tail NDJSON %q: %v", line, err)
		}
		if ev.Source == "status" && ev.URL == previewURL {
			sawStatusURL = true
		}
		if ev.Source == "event" && ev.Reason == "RouteConfigured" {
			sawRouteEv = true
		}
		if ev.Source == "event" && ev.Reason == "WorkerExpired" {
			sawExpiredEv = true
		}
	}
	if !sawStatusURL || !sawRouteEv || !sawExpiredEv {
		t.Fatalf("tail missing Block 14A signals: statusURL=%v routeEv=%v expiredEv=%v\noutput:\n%s", sawStatusURL, sawRouteEv, sawExpiredEv, tailBuf.String())
	}
}
