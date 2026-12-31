package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	fakedyn "k8s.io/client-go/dynamic/fake"
	fakekube "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func newFakeKubeClients(objs ...runtime.Object) (*KubeClients, *fakedyn.FakeDynamicClient, *fakekube.Clientset) {
	scheme := runtime.NewScheme()
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "kworkerd.io", Version: "v1alpha1", Kind: "Worker"}, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "kworkerd.io", Version: "v1alpha1", Kind: "WorkerList"}, &unstructured.UnstructuredList{})
	dyn := fakedyn.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		workerGVR: "WorkerList",
	}, objs...)
	kube := fakekube.NewSimpleClientset()
	return &KubeClients{
		Kube:      kube,
		Dynamic:   dyn,
		Namespace: "app-ns",
	}, dyn, kube
}

func TestProgramNameAndFlagCanaryHygiene(t *testing.T) {
	var stdout, stderr bytes.Buffer
	rc := RunWithDeps(t.Context(), []string{"/usr/local/bin/kubectl-kworkerd", "help"}, &stdout, &stderr, Dependencies{})
	if rc != 0 || !strings.Contains(stdout.String(), "usage: kubectl kworkerd") {
		t.Fatalf("expected kubectl kworkerd usage, rc=%d out=%s", rc, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	const canary = "TOK_CANARY_999"
	// Capture real os.Stderr too: Go's flag package writes to os.Stderr unless SetOutput(io.Discard) is called.
	origStderr := os.Stderr
	rPipe, wPipe, pErr := os.Pipe()
	if pErr != nil {
		t.Fatal(pErr)
	}
	os.Stderr = wPipe
	// Test an invalid typed flag value (where Go's flag package would echo the value unless SetOutput(io.Discard) is set).
	rc = RunWithDeps(t.Context(), []string{"kworkerd", "init", "--replicas=" + canary}, &stdout, &stderr, Dependencies{})
	_ = wPipe.Close()
	os.Stderr = origStderr
	realStderrBytes, _ := io.ReadAll(rPipe)
	_ = rPipe.Close()
	if rc != stagercontract.ExitUsage || strings.Contains(stderr.String(), canary) || strings.Contains(string(realStderrBytes), canary) {
		t.Fatalf("flag canary leaked or wrong rc: rc=%d stderr=%s osStderr=%s", rc, stderr.String(), string(realStderrBytes))
	}

	// Flag mutual exclusions.
	for _, args := range [][]string{
		{"kworkerd", "deploy", "--inline", "--registry", "ghcr.io/a/b"},
		{"kworkerd", "deploy", "--inline"},
		{"kworkerd", "deploy", "--apply", "--no-write"},
		{"kworkerd", "deploy", "--wait"},
		{"kworkerd", "deploy", "--apply", "--dry-run", "--wait"},
		{"kworkerd", "deploy", "--allow-insecure-http-creds"},
		{"kworkerd", "deploy", "--auto-build", "--dist-dir", "dist"},
		{"kworkerd", "status", "-A", "my-worker"},
	} {
		stdout.Reset()
		stderr.Reset()
		if rc := RunWithDeps(t.Context(), args, &stdout, &stderr, Dependencies{}); rc != stagercontract.ExitUsage {
			t.Fatalf("args %v: expected exit 2, got %d (stderr=%s)", args, rc, stderr.String())
		}
	}
}

func TestApplyWorkerSSAScaleAndWait(t *testing.T) {
	existing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata": map[string]any{
			"name":       "demo",
			"namespace":  "app-ns",
			"generation": int64(2),
			"annotations": map[string]any{
				"argocd.argoproj.io/tracking-id": "app:kworkerd.io/Worker:app-ns/demo",
			},
		},
		"status": map[string]any{
			"observedGeneration": int64(2),
			"phase":              "Ready",
			"readyReplicas":      int64(2),
			"desiredReplicas":    int64(2),
			"url":                "https://demo.example.com",
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True"},
			},
		},
	}}
	// Wire-level httptest server verifies exact fieldManager, force, dryRun, and /scale query/path invariants.
	existingBytes, err := json.Marshal(existing.Object)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu              sync.Mutex
		sawApplyManager string
		sawForceQuery   string
		sawDryRunQuery  string
		sawScalePatch   bool
		returnConflict  bool
	)
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		conflict := returnConflict
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workers/demo"):
			_, _ = w.Write(existingBytes)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/workers/demo/scale"):
			mu.Lock()
			sawScalePatch = true
			mu.Unlock()
			_, _ = w.Write(existingBytes)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/workers/demo"):
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"replicas"`) {
				t.Errorf("existing Worker SSA payload must not carry spec.runtime.replicas: %s", string(body))
			}
			mu.Lock()
			sawApplyManager = r.URL.Query().Get("fieldManager")
			sawForceQuery = r.URL.Query().Get("force")
			sawDryRunQuery = r.URL.Query().Get("dryRun")
			mu.Unlock()
			if conflict {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409,"details":{"causes":[{"message":"conflict with flux-controller"}]}}`))
				return
			}
			_, _ = w.Write(existingBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()
	wireDyn, err := dynamic.NewForConfig(&rest.Config{Host: apiSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	kc := &KubeClients{Dynamic: wireDyn, Namespace: "app-ns"}

	var warnBuf bytes.Buffer
	r3 := int32(3)
	res, err := ApplyWorkerSSA(t.Context(), kc, ApplyWorkerOptions{
		Namespace:    "app-ns",
		WorkerName:   "demo",
		OCIReference: "ghcr.io/acme/demo@sha256:" + strings.Repeat("b", 64),
		Replicas:     &r3,
		WarningSink:  &warnBuf,
	})
	if err != nil {
		t.Fatalf("ApplyWorkerSSA: %v", err)
	}
	if sawApplyManager != CLIFieldManager || sawForceQuery != "" || !sawScalePatch {
		t.Fatalf("SSA invariants violated: manager=%q force=%q scalePatch=%v", sawApplyManager, sawForceQuery, sawScalePatch)
	}
	if !strings.Contains(warnBuf.String(), "Argo CD") || res.URL != "https://demo.example.com" {
		t.Fatalf("expected Argo CD warning and status.url, got warn=%q url=%q", warnBuf.String(), res.URL)
	}

	// DryRun + ForceConflicts wire check.
	if _, err := ApplyWorkerSSA(t.Context(), kc, ApplyWorkerOptions{
		Namespace:      "app-ns",
		WorkerName:     "demo",
		OCIReference:   "ghcr.io/acme/demo@sha256:" + strings.Repeat("b", 64),
		ForceConflicts: true,
		DryRun:         true,
	}); err != nil {
		t.Fatalf("ApplyWorkerSSA dry-run: %v", err)
	}
	if sawForceQuery != "true" || sawDryRunQuery != "All" {
		t.Fatalf("expected force=true dryRun=All, got force=%q dryRun=%q", sawForceQuery, sawDryRunQuery)
	}

	// Conflict error message names conflicting manager.
	mu.Lock()
	returnConflict = true
	mu.Unlock()
	if _, err := ApplyWorkerSSA(t.Context(), kc, ApplyWorkerOptions{
		Namespace:    "app-ns",
		WorkerName:   "demo",
		OCIReference: "ghcr.io/acme/demo@sha256:" + strings.Repeat("b", 64),
	}); err == nil || !strings.Contains(err.Error(), "flux-controller") {
		t.Fatalf("expected conflict message naming manager, got %v", err)
	}

	// WaitForWorker timeout & mapped stager exit code.
	kcWait, _, _ := newFakeKubeClients(existing)
	var progress bytes.Buffer
	wr, wErr := WaitForWorker(t.Context(), kcWait, WaitOptions{Namespace: "app-ns", Name: "demo", Timeout: 5 * time.Second, PollEvery: time.Millisecond, Out: &progress})
	if wErr != nil || wr.URL != "https://demo.example.com" || !strings.Contains(progress.String(), "url=https://demo.example.com") {
		t.Fatalf("WaitForWorker ready failed: err=%v url=%q out=%s", wErr, wr.URL, progress.String())
	}

	// Clock-driven timeout test.
	pending := existing.DeepCopy()
	_ = unstructured.SetNestedField(pending.Object, "RollingOut", "status", "phase")
	_ = unstructured.SetNestedSlice(pending.Object, []any{map[string]any{"type": "Ready", "status": "Unknown"}}, "status", "conditions")
	kcSlow, _, _ := newFakeKubeClients(pending)
	clockMu := sync.Mutex{}
	cur := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	_, err = WaitForWorker(t.Context(), kcSlow, WaitOptions{
		Namespace: "app-ns",
		Name:      "demo",
		Timeout:   2 * time.Second,
		PollEvery: time.Millisecond,
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			v := cur
			cur = cur.Add(3 * time.Second)
			return v
		},
	})
	if stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}

	// Mapped stager failure returns exit 10.
	bad := existing.DeepCopy()
	_ = unstructured.SetNestedField(bad.Object, "Degraded", "status", "phase")
	_ = unstructured.SetNestedSlice(bad.Object, []any{map[string]any{"type": "Ready", "status": "False", "reason": "WranglerJsonInvalid"}}, "status", "conditions")
	kcBad, _, _ := newFakeKubeClients(bad)
	if _, err := WaitForWorker(t.Context(), kcBad, WaitOptions{Namespace: "app-ns", Name: "demo", Timeout: time.Second, PollEvery: time.Millisecond}); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected exit 10 for WranglerJsonInvalid, got %v", err)
	}
}

type fakeLogOpener struct {
	logs map[string]string
}

func (f fakeLogOpener) Open(_ context.Context, _, podName string, opts *corev1.PodLogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.logs[podName+"/"+opts.Container])), nil
}

type fakePFRunner struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakePFRunner) Forward(ctx context.Context, _, podName string, _, _ int, readyCh chan<- int, _ io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, podName)
	first := len(f.calls) == 1
	f.mu.Unlock()
	readyCh <- 18787
	if first {
		return io.ErrUnexpectedEOF // trigger re-resolution
	}
	<-ctx.Done()
	return nil
}

func TestStatusTailAndPortForward(t *testing.T) {
	w := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata":   map[string]any{"name": "demo", "namespace": "app-ns"},
		"spec":       map[string]any{"source": map[string]any{"oci": map[string]any{"reference": "ghcr.io/acme/demo@sha256:" + strings.Repeat("c", 64)}}},
		"status": map[string]any{
			"phase":           "Ready",
			"readyReplicas":   int64(1),
			"desiredReplicas": int64(1),
			"url":             "https://demo.apps.local",
			"conditions":      []any{map[string]any{"type": "Ready", "status": "True", "reason": ""}},
		},
	}}
	kc, _, kube := newFakeKubeClients(w)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-abc",
			Namespace: "app-ns",
			UID:       types.UID("pod-uid-1"),
			Labels: map[string]string{
				labelManagedBy: managedByValue,
				labelComponent: componentWorkerd,
				labelName:      "demo",
			},
		},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name:  stageContainer,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 10}},
			}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  workerdContainer,
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}
	if _, err := kube.CoreV1().Pods("app-ns").Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	now := metav1.NewTime(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	// Emit duplicate event across BOTH core/v1 and events.k8s.io/v1 (dedup test) + unique kubelet event.
	_, _ = kube.CoreV1().Events("app-ns").Create(t.Context(), &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "e1", Namespace: "app-ns"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "demo-abc", UID: types.UID("pod-uid-1")},
		Type:           "Warning",
		Reason:         "BackOff",
		Message:        "Back-off restarting failed container",
		LastTimestamp:  now,
	}, metav1.CreateOptions{})
	_, _ = kube.EventsV1().Events("app-ns").Create(t.Context(), &eventsv1.Event{
		ObjectMeta:              metav1.ObjectMeta{Name: "e2", Namespace: "app-ns"},
		Regarding:               corev1.ObjectReference{Kind: "Pod", Name: "demo-abc", UID: types.UID("pod-uid-1")},
		Type:                    "Warning",
		Reason:                  "BackOff",
		Note:                    "Back-off restarting failed container",
		DeprecatedLastTimestamp: now,
	}, metav1.CreateOptions{})

	var outBuf bytes.Buffer
	err := RunTail(t.Context(), kc, TailOptions{
		Namespace:  "app-ns",
		WorkerName: "demo",
		Follow:     false,
		Events:     true,
		StageLogs:  true,
		JSON:       true,
		Out:        &outBuf,
		LogOpener: fakeLogOpener{logs: map[string]string{
			"demo-abc/stage":   "wrangler.json invalid key\n",
			"demo-abc/workerd": "listening on :8787\n",
		}},
	})
	if err != nil {
		t.Fatalf("RunTail: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	var sources = map[string]int{}
	for _, l := range lines {
		var ev TailEvent
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", l, err)
		}
		sources[ev.Source]++
	}
	if sources["status"] != 1 || sources["stage"] != 1 || sources["workerd"] != 1 || sources["event"] != 1 {
		t.Fatalf("expected 1 each (deduped event across APIs), got %+v raw=%s", sources, outBuf.String())
	}

	// Port-forward re-resolves after EOF.
	pf := &fakePFRunner{}
	kc.PFRunner = pf
	ctx, cancel := context.WithCancel(t.Context())
	var readyURL string
	go func() {
		time.Sleep(1200 * time.Millisecond)
		cancel()
	}()
	if err := RunPortForwardLoop(ctx, kc, "app-ns", "demo", 0, io.Discard, io.Discard, func(u string) { readyURL = u }); err != nil {
		t.Fatalf("RunPortForwardLoop: %v", err)
	}
	pf.mu.Lock()
	defer pf.mu.Unlock()
	if len(pf.calls) < 2 || readyURL != "http://127.0.0.1:18787/" {
		t.Fatalf("expected re-resolution >=2 calls and 127.0.0.1 url, got calls=%v url=%q", pf.calls, readyURL)
	}

	// status CLI (list & single) displays forward-compatible status.url.
	var sOut, sErr bytes.Buffer
	deps := Dependencies{KubeClientFactory: func(_ KubeFlags) (*KubeClients, error) { return kc, nil }}
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "status"}, &sOut, &sErr, deps); rc != 0 || !strings.Contains(sOut.String(), "https://demo.apps.local") {
		t.Fatalf("status list failed: rc=%d out=%s err=%s", rc, sOut.String(), sErr.String())
	}
	sOut.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "status", "demo", "--json"}, &sOut, &sErr, deps); rc != 0 || !strings.Contains(sOut.String(), `"url": "https://demo.apps.local"`) {
		t.Fatalf("status detail JSON failed: rc=%d out=%s err=%s", rc, sOut.String(), sErr.String())
	}
}
