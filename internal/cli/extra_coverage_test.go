package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestResolveRegistryCredentialsAndLoopback(t *testing.T) {
	if !isLoopbackHost("127.0.0.1:5000") || !isLoopbackHost("localhost:5000") || !isLoopbackHost("[::1]:5000") || isLoopbackHost("ghcr.io") {
		t.Fatal("isLoopbackHost mismatch")
	}

	dir := t.TempDir()
	// Static auths MUST survive missing credsStore.
	cfgPath := writeTempFile(t, dir, "config.json", `{"credsStore":"missing-helper-abc","auths":{"127.0.0.1:5000":{"auth":"dXNlcjpwYXNz"}}}`)
	creds, warn := resolveRegistryCredentials(t.Context(), "127.0.0.1:5000", cfgPath, false)
	if warn != "" || creds["127.0.0.1:5000"].Username != "user" {
		t.Fatalf("expected static cred hit without warning, got creds=%+v warn=%q", creds, warn)
	}

	// Missing static entry + missing helper -> warning, nil creds, no panic/secret leak.
	creds2, warn2 := resolveRegistryCredentials(t.Context(), "ghcr.io", cfgPath, false)
	if len(creds2) != 0 || !strings.Contains(warn2, "helper") {
		t.Fatalf("expected helper warning, got creds=%+v warn=%q", creds2, warn2)
	}

	// --no-credential-helpers suppresses helper lookup silently.
	creds3, warn3 := resolveRegistryCredentials(t.Context(), "ghcr.io", cfgPath, true)
	if len(creds3) != 0 || warn3 != "" {
		t.Fatalf("expected silent empty creds with noHelpers, got creds=%+v warn=%q", creds3, warn3)
	}

	// XDG_RUNTIME_DIR/containers/auth.json fallback.
	xdg := t.TempDir()
	writeTempFile(t, xdg, "containers/auth.json", `{"auths":{"127.0.0.1:5001":{"auth":"YWxpY2U6c2Vj"}}}`)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	paths := candidateDockerConfigPaths("")
	if len(paths) != 2 {
		t.Fatalf("expected docker + xdg candidate paths, got %v", paths)
	}
	creds4, _ := resolveRegistryCredentials(t.Context(), "127.0.0.1:5001", "", true)
	if creds4["127.0.0.1:5001"].Username != "alice" {
		t.Fatalf("expected XDG auth.json credential, got %+v", creds4)
	}
}

func TestAutoBuildEsbuildAndHelpers(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "src/index.ts", "export default {};\n")
	writeTempFile(t, dir, "public/hello.txt", "hi\n")
	esbName := "esbuild"
	if runtime.GOOS == "windows" {
		esbName = "esbuild.cmd"
	}
	writeTempFile(t, dir, "node_modules/.bin/"+esbName, "stub")

	runner := &fakeCmdRunner{fn: func(_ context.Context, _ string, _ string, args []string) error {
		for _, a := range args {
			if strings.HasPrefix(a, "--outfile=") {
				p := strings.TrimPrefix(a, "--outfile=")
				if err := os.WriteFile(p, []byte("export default {};\n"), 0o600); err != nil {
					return err
				}
			}
		}
		return nil
	}}
	pb, err := PrepareBundle(t.Context(), BuildOptions{
		ProjectDir:    dir,
		AutoBuild:     true,
		WorkerName:    "esb-app",
		NormalizedCfg: []byte(`{"name":"esb-app","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","assets":{"directory":"./public"}}`),
		ResolvedMap:   map[string]any{"main": "src/index.ts", "assets": map[string]any{"directory": "./public"}},
		RawConfigMap:  map[string]any{"tsconfig": "tsconfig.json"},
		Runner:        runner,
	})
	if err != nil {
		t.Fatalf("PrepareBundle local esbuild: %v", err)
	}
	defer pb.Cleanup()
	if len(runner.calls) != 1 || !strings.Contains(runner.calls[0], "--tsconfig=tsconfig.json") {
		t.Fatalf("expected esbuild call with tsconfig, got %v", runner.calls)
	}

	// BuildCmd path + detectOutputDir.
	dir2 := t.TempDir()
	writeTempFile(t, dir2, "dist/index.js", "export default {};\n")
	pb2, err := PrepareBundle(t.Context(), BuildOptions{
		ProjectDir:    dir2,
		BuildCmd:      "echo ok",
		WorkerName:    "cmd-app",
		NormalizedCfg: []byte(`{"name":"cmd-app","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`),
		ResolvedMap:   map[string]any{"main": "index.js"},
		Runner:        &fakeCmdRunner{},
	})
	if err != nil {
		t.Fatalf("PrepareBundle --build-cmd: %v", err)
	}
	defer pb2.Cleanup()

	// SkipBuild + invalid range.
	if _, err := PrepareBundle(t.Context(), BuildOptions{AppDirSizeLimit: -1}); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("expected ExitUsage for negative size limit, got %v", err)
	}
}

func TestTailFollowDynamicWatchAndHumanOutput(t *testing.T) {
	w := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata":   map[string]any{"name": "demo", "namespace": "app-ns"},
		"status": map[string]any{
			"phase":      "RollingOut",
			"conditions": []any{map[string]any{"type": "Ready", "status": "Unknown", "reason": "Reconciling"}},
		},
	}}
	kc, dyn, kube := newFakeKubeClients(w)
	podW := watch.NewFake()
	evCoreW := watch.NewFake()
	evV1W := watch.NewFake()
	wkW := watch.NewFake()
	kube.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(podW, nil))
	kube.PrependWatchReactor("events", func(a k8stesting.Action) (bool, watch.Interface, error) {
		if a.GetResource().Group == "events.k8s.io" {
			return true, evV1W, nil
		}
		return true, evCoreW, nil
	})
	dyn.PrependWatchReactor("workers", k8stesting.DefaultWatchReactor(wkW, nil))

	ctx, cancel := context.WithCancel(t.Context())
	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunTail(ctx, kc, TailOptions{
			Namespace:  "app-ns",
			WorkerName: "demo",
			Follow:     true,
			Events:     true,
			StageLogs:  true,
			JSON:       false,
			Out:        &buf,
			LogOpener:  fakeLogOpener{logs: map[string]string{"demo-p2/workerd": "dynamic-pod-log\n"}},
		})
	}()
	time.Sleep(50 * time.Millisecond)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-p2",
			Namespace: "app-ns",
			UID:       types.UID("p2"),
			Labels:    map[string]string{labelManagedBy: managedByValue, labelComponent: componentWorkerd, labelName: "demo"},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{Name: workerdContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}
	podW.Add(pod)
	time.Sleep(50 * time.Millisecond)
	evCoreW.Add(&corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ec1", Namespace: "app-ns"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "demo-p2", UID: types.UID("p2")},
		Type:           "Normal",
		Reason:         "Started",
		Message:        "Started container workerd",
	})
	evV1W.Add(&eventsv1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "ev1", Namespace: "app-ns"},
		Regarding:  corev1.ObjectReference{Kind: "Worker", Name: "demo", UID: types.UID("w1")},
		Type:       "Normal",
		Reason:     "Bound",
		Note:       "Bound to store",
	})
	w2 := w.DeepCopy()
	_ = unstructured.SetNestedField(w2.Object, "Ready", "status", "phase")
	_ = unstructured.SetNestedField(w2.Object, "https://demo.live", "status", "url")
	_ = unstructured.SetNestedSlice(w2.Object, []any{map[string]any{"type": "Ready", "status": "True"}}, "status", "conditions")
	wkW.Modify(w2)
	time.Sleep(80 * time.Millisecond)
	podW.Delete(pod)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunTail follow err: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"dynamic-pod-log", "Started container workerd", "Bound to store", "url=https://demo.live"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in tail output:\n%s", want, out)
		}
	}
}

func TestNewKubeClientsAndStatusHumanDetailAndTerminalWait(t *testing.T) {
	// Valid temp kubeconfig with overrides.
	kcFile := writeTempFile(t, t.TempDir(), "kubeconfig", `apiVersion: v1
kind: Config
clusters:
- name: c1
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: ctx1
  context:
    cluster: c1
    user: u1
    namespace: custom-ns
current-context: ctx1
users:
- name: u1
  user:
    token: fake-tok
`)
	cliObj, err := NewKubeClients(KubeFlags{
		Kubeconfig:            kcFile,
		Context:               "ctx1",
		Server:                "https://127.0.0.1:6443",
		Token:                 "override-tok",
		Impersonate:           "alice",
		InsecureSkipTLSVerify: true,
	})
	if err != nil || cliObj.Namespace != "custom-ns" {
		t.Fatalf("NewKubeClients failed: err=%v ns=%q", err, cliObj.Namespace)
	}

	// Bad kubeconfig path fails cleanly without leaking contents.
	if _, err := NewKubeClients(KubeFlags{Kubeconfig: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("expected missing kubeconfig error")
	}

	// Terminal failure checks: Suspended, Purging, BindingNameConflict, BundleTooLarge, Degraded.
	for _, tc := range []struct {
		phase, reason string
		wantCode      int
	}{
		{"Suspended", "", stagercontract.ExitFailed},
		{"Purging", "", stagercontract.ExitFailed},
		{"Degraded", "BindingNameConflict", stagercontract.ExitBindingNameConflict},
		{"Degraded", "BundleTooLarge", stagercontract.ExitBundleTooLarge},
		{"Degraded", "StoreNotFound", stagercontract.ExitFailed},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{
			"status": map[string]any{
				"phase":      tc.phase,
				"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": tc.reason}},
			},
		}}
		if code, _, failed := terminalFailureFromWorker(u); !failed || code != tc.wantCode {
			t.Fatalf("case %+v: got failed=%v code=%d, want %d", tc, failed, code, tc.wantCode)
		}
	}

	// Human status detail + empty list.
	w := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata":   map[string]any{"name": "demo", "namespace": "app-ns", "creationTimestamp": time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)},
		"spec":       map[string]any{"source": map[string]any{"inline": map[string]any{"code": "export default {}"}}},
		"status": map[string]any{
			"phase":        "Ready",
			"storeName":    "s3-main",
			"bucketPrefix": "s3://b/app-ns/demo/",
			"serviceName":  "demo",
			"url":          "https://demo.local",
			"conditions":   []any{map[string]any{"type": "Ready", "status": "True", "message": "ok"}},
		},
	}}
	kc, _, _ := newFakeKubeClients(w)
	deps := Dependencies{KubeClientFactory: func(_ KubeFlags) (*KubeClients, error) { return kc, nil }}
	var out, errBuf bytes.Buffer
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "status", "demo"}, &out, &errBuf, deps); rc != 0 || !strings.Contains(out.String(), "URL:       https://demo.local") || !strings.Contains(out.String(), "unpinned") {
		t.Fatalf("human status detail failed: rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}
	emptyKC, _, _ := newFakeKubeClients()
	emptyDeps := Dependencies{KubeClientFactory: func(_ KubeFlags) (*KubeClients, error) { return emptyKC, nil }}
	out.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "status", "-A"}, &out, &errBuf, emptyDeps); rc != 0 || !strings.Contains(out.String(), "No Workers found") {
		t.Fatalf("empty status list failed: rc=%d out=%s", rc, out.String())
	}
	if formatCompactAge(30*time.Second) != "30s" || formatCompactAge(5*time.Minute) != "5m" || formatCompactAge(3*time.Hour) != "3h" || formatCompactAge(72*time.Hour) != "3d" {
		t.Fatal("formatCompactAge mismatch")
	}
}
