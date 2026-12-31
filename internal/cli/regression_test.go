package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestJSONCDuplicateKeysTrailingDataAndTOMLDepth(t *testing.T) {
	// Duplicate top-level key in JSON/JSONC -> exit 10.
	dDupTop := t.TempDir()
	writeTempFile(t, dDupTop, "wrangler.jsonc", `{"name":"a","secrets":{},"secrets":null,"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`)
	if _, err := LoadWranglerConfig(dDupTop, "", "", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected exit 10 for dup top-level secrets in JSONC, got %v", err)
	}

	// Duplicate direct child in vars -> exit 11.
	dDupVar := t.TempDir()
	writeTempFile(t, dDupVar, "wrangler.json", `{"name":"a","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","vars":{"K":"1","K":"2"}}`)
	if _, err := LoadWranglerConfig(dDupVar, "", "", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitBindingNameConflict {
		t.Fatalf("expected exit 11 for dup vars key in JSON, got %v", err)
	}

	// Trailing garbage -> exit 10.
	dTrail := t.TempDir()
	writeTempFile(t, dTrail, "wrangler.json", `{"name":"a","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"} {"extra":1}`)
	if _, err := LoadWranglerConfig(dTrail, "", "", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected exit 10 for trailing JSON data, got %v", err)
	}

	// TOML [env.staging.vars] dup key -> exit 11 when --env staging, exit 10 when --env prod.
	dTOMLEnv := t.TempDir()
	writeTempFile(t, dTOMLEnv, "wrangler.toml", `
name = "svc"
main = "index.js"
no_bundle = true
compatibility_date = "2026-12-17"

[env.staging.vars]
DUP = "a"
DUP = "b"
`)
	if _, err := LoadWranglerConfig(dTOMLEnv, "", "staging", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitBindingNameConflict {
		t.Fatalf("expected exit 11 for active env dup vars key, got %v", err)
	}
	if _, err := LoadWranglerConfig(dTOMLEnv, "", "prod", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected exit 10 for inactive env dup vars key, got %v", err)
	}

	// TOML nested vars.OBJ.X dup key -> exit 10 (only direct children of vars return 11).
	dTOMLNested := t.TempDir()
	writeTempFile(t, dTOMLNested, "wrangler.toml", `
name = "svc"
[vars.OBJ]
X = "a"
X = "b"
`)
	if _, err := LoadWranglerConfig(dTOMLNested, "", "", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected exit 10 for nested vars.OBJ.X dup key, got %v", err)
	}
}

func TestAutoBuildRewritesMainDefineAliasWarningAndAssetsSymlink(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "src/index.ts", "export default { fetch() { return new Response('ts-ok'); } };\n")
	writeTempFile(t, dir, "public/hello.txt", "hi\n")
	esbName := "esbuild"
	if runtime.GOOS == "windows" {
		esbName = "esbuild.cmd"
	}
	writeTempFile(t, dir, "node_modules/.bin/"+esbName, "stub")

	runner := &fakeCmdRunner{fn: func(_ context.Context, _ string, _ string, args []string) error {
		for _, a := range args {
			if strings.HasPrefix(a, "--outfile=") {
				if err := os.WriteFile(strings.TrimPrefix(a, "--outfile="), []byte("export default {};\n"), 0o600); err != nil {
					return err
				}
			}
		}
		return nil
	}}
	pb, err := PrepareBundle(t.Context(), BuildOptions{
		ProjectDir:    dir,
		AutoBuild:     true,
		WorkerName:    "ts-app",
		NormalizedCfg: []byte(`{"name":"ts-app","main":"src/index.ts","no_bundle":true,"compatibility_date":"2026-12-17","assets":{"directory":"./public"}}`),
		ResolvedMap:   map[string]any{"name": "ts-app", "main": "src/index.ts", "no_bundle": true, "compatibility_date": "2026-12-17", "assets": map[string]any{"directory": "./public"}},
		Runner:        runner,
	})
	if err != nil {
		t.Fatalf("PrepareBundle auto-build ts: %v", err)
	}
	defer pb.Cleanup()
	// #nosec G304 -- test reads staged wrangler.json inside t.TempDir() bundle.
	stagedCfg, err := os.ReadFile(filepath.Join(pb.Dir, "wrangler.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(stagedCfg, &parsed); err != nil || parsed["main"] != "index.js" {
		t.Fatalf("expected staged wrangler.json main=index.js, got err=%v raw=%s", err, string(stagedCfg))
	}

	// define/alias warnings must fire under --skip-build and --dist-dir (not only --auto-build).
	jsDir := t.TempDir()
	writeTempFile(t, jsDir, "index.js", "export default {};\n")
	for _, tc := range []struct {
		name string
		opts BuildOptions
	}{
		{"skip-build", BuildOptions{ProjectDir: jsDir, SkipBuild: true}},
		{"dist-dir", BuildOptions{ProjectDir: jsDir, DistDir: jsDir}},
	} {
		opts := tc.opts
		opts.WorkerName = "warn-app"
		opts.NormalizedCfg = []byte(`{"name":"warn-app","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`)
		opts.ResolvedMap = map[string]any{"main": "index.js"}
		opts.RawConfigMap = map[string]any{"define": map[string]any{"A": "1"}, "alias": map[string]any{"x": "y"}}
		b, err := PrepareBundle(t.Context(), opts)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(b.Warnings) != 2 {
			b.Cleanup()
			t.Fatalf("%s: expected 2 define/alias warnings, got %v", tc.name, b.Warnings)
		}
		b.Cleanup()
	}

	// Per-entry cumulative tar overhead rejects many tiny files near the limit.
	manyDir := t.TempDir()
	writeTempFile(t, manyDir, "index.js", "export default {};\n")
	for i := 0; i < 6; i++ {
		writeTempFile(t, manyDir, "f"+string(rune('0'+i))+".txt", "x")
	}
	if _, err := PrepareBundle(t.Context(), BuildOptions{
		ProjectDir:      manyDir,
		DistDir:         manyDir,
		WorkerName:      "tiny",
		NormalizedCfg:   []byte(`{"name":"tiny","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`),
		ResolvedMap:     map[string]any{"main": "index.js"},
		AppDirSizeLimit: 4096, // 7 files * 1024 overhead > 4096
	}); stagercontract.ExitCodeOf(err) != stagercontract.ExitBundleTooLarge {
		t.Fatalf("expected ExitBundleTooLarge (12) from cumulative per-entry overhead, got %v", err)
	}

	// Parent-segment symlink rejection in copyAssetsSubdirSafe (skipped only if OS forbids symlinks).
	symBase := t.TempDir()
	realDir := t.TempDir()
	writeTempFile(t, realDir, "sub/a.txt", "secret")
	if err := os.Symlink(realDir, filepath.Join(symBase, "linked")); err == nil {
		if err := copyAssetsSubdirSafe(symBase, t.TempDir(), "linked/sub", 1<<20); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("expected symlink parent rejection (exit 10), got %v", err)
		}
	}
}

func TestApplyWorkerBaseManifestReplicasStrippedOnExisting(t *testing.T) {
	existing := []byte(`{"apiVersion":"kworkerd.io/v1alpha1","kind":"Worker","metadata":{"name":"demo","namespace":"app-ns","generation":1},"status":{"observedGeneration":1,"phase":"Ready","conditions":[{"type":"Ready","status":"True"}]}}`)
	var (
		mu         sync.Mutex
		sawReplic  bool
		scaleValue int64
	)
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write(existing)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/scale"):
			body, _ := io.ReadAll(r.Body)
			var obj map[string]any
			_ = json.Unmarshal(body, &obj)
			if spec, ok := obj["spec"].(map[string]any); ok {
				if v, ok := spec["replicas"].(float64); ok {
					mu.Lock()
					scaleValue = int64(v)
					mu.Unlock()
				}
			}
			_, _ = w.Write(existing)
		case r.Method == http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"replicas"`) {
				mu.Lock()
				sawReplic = true
				mu.Unlock()
			}
			_, _ = w.Write(existing)
		}
	}))
	defer apiSrv.Close()
	dyn, err := dynamic.NewForConfig(&rest.Config{Host: apiSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	r5 := int32(5)
	base := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata":   map[string]any{"name": "demo", "namespace": "app-ns"},
		"spec": map[string]any{
			"runtime": map[string]any{"replicas": int64(2)},
		},
	}}
	_, err = ApplyWorkerSSA(t.Context(), &KubeClients{Dynamic: dyn, Namespace: "app-ns"}, ApplyWorkerOptions{
		Namespace:    "app-ns",
		WorkerName:   "demo",
		OCIReference: "ghcr.io/acme/demo@sha256:" + strings.Repeat("d", 64),
		BaseManifest: base,
		Replicas:     &r5,
	})
	if err != nil {
		t.Fatalf("ApplyWorkerSSA: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if sawReplic || scaleValue != 5 {
		t.Fatalf("expected parent SSA without replicas and /scale=5, got sawReplicas=%v scale=%d", sawReplic, scaleValue)
	}
}

func TestInitValidationAndTransactionalPrecheck(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		opts InitOptions
	}{
		{"bad namespace newline", InitOptions{Dir: dir, Namespace: "ok\nname: evil"}},
		{"bad namespace caps", InitOptions{Dir: dir, Namespace: "BadNS"}},
		{"bad store-ref", InitOptions{Dir: dir, StoreRef: "bad ref: x"}},
		{"bad registry tag", InitOptions{Dir: dir, Registry: "ghcr.io/acme/app:latest"}},
		{"bad registry newline", InitOptions{Dir: dir, Registry: "ghcr.io/acme/app\nevil: 1"}},
	} {
		if _, err := RunInit(tc.opts); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
			t.Fatalf("%s: expected exit 2, got %v", tc.name, err)
		}
	}

	// Pre-check: if Containerfile already exists without --force, deploy/worker.yaml MUST NOT be created.
	dir2 := t.TempDir()
	writeTempFile(t, dir2, "Containerfile", "FROM scratch\n")
	if _, err := RunInit(InitOptions{Dir: dir2, Containerfile: true}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("expected failure when Containerfile exists, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir2, "deploy", "worker.yaml")); !os.IsNotExist(err) {
		t.Fatalf("deploy/worker.yaml should not be created when secondary target exists: err=%v", err)
	}
	// Pre-check parent dirs: if .github exists as a regular file, deploy/worker.yaml MUST NOT be created.
	dir3 := t.TempDir()
	writeTempFile(t, dir3, ".github", "not-a-dir\n")
	if _, err := RunInit(InitOptions{Dir: dir3, Workflow: true}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("expected failure when .github is not a directory, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir3, "deploy", "worker.yaml")); !os.IsNotExist(err) {
		t.Fatalf("deploy/worker.yaml should not be created when .github is not a directory: err=%v", err)
	}
}

func TestDeployManifestFailFastInlineWriteDryRunDiffAndFlags(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "index.js", "export default { fetch() { return new Response('ok'); } };\n")
	writeTempFile(t, dir, "wrangler.toml", "name = \"app\"\nmain = \"index.js\"\nno_bundle = true\ncompatibility_date = \"2026-12-17\"\n[env.staging]\n")

	// --port-forward + --json rejected (exit 2).
	var out, errBuf bytes.Buffer
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "deploy", "--dir", dir, "--inline", "--apply", "--port-forward", "--json"}, &out, &errBuf, Dependencies{}); rc != stagercontract.ExitUsage {
		t.Fatalf("expected exit 2 for --port-forward --json, got %d", rc)
	}

	// Fail fast on missing manifest BEFORE touching registry.
	var regHits atomic.Int32
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		regHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer regSrv.Close()
	regHost := strings.TrimPrefix(regSrv.URL, "http://")
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "deploy", "--dir", dir, "--env", "staging", "--registry", regHost + "/acme/app", "--plain-http", "--manifest", filepath.Join(dir, "missing.yaml")}, &out, &errBuf, Dependencies{}); rc == 0 || regHits.Load() != 0 {
		t.Fatalf("expected fail-fast before registry push: rc=%d hits=%d err=%s", rc, regHits.Load(), errBuf.String())
	}

	// --env name mismatch in manifest refused without --worker-name.
	oldRef := "ghcr.io/acme/app@sha256:" + strings.Repeat("1", 64)
	multiManifest := writeTempFile(t, dir, "deploy/multi.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n---\napiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: wrong-name\nspec:\n  source:\n    oci:\n      reference: "+oldRef+"\n")
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "deploy", "--dir", dir, "--env", "staging", "--dry-run", "--manifest", multiManifest}, &out, &errBuf, Dependencies{}); rc != stagercontract.ExitUsage {
		t.Fatalf("expected exit 2 for --env manifest name mismatch, got %d err=%s", rc, errBuf.String())
	}

	// Multi-doc matching name + --dry-run --diff prints diff without mutating disk.
	matchManifest := writeTempFile(t, dir, "deploy/match.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n---\napiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: app-staging\nspec:\n  source:\n    oci:\n      reference: "+oldRef+"\n")
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "deploy", "--dir", dir, "--env", "staging", "--registry", "registry.internal:5000/acme/app", "--dry-run", "--diff", "--manifest", matchManifest}, &out, &errBuf, Dependencies{}); rc != 0 || !strings.Contains(out.String(), "+      reference: registry.internal:5000/acme/app@sha256:") {
		t.Fatalf("expected dry-run diff output, rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}
	// #nosec G304 -- test verifies dry-run did not modify manifest in t.TempDir().
	afterDry, _ := os.ReadFile(matchManifest)
	if !strings.Contains(string(afterDry), oldRef) {
		t.Fatal("dry-run --diff modified manifest on disk")
	}

	// --inline --manifest <new> writes YAML cleanly without --apply.
	newInlineYAML := filepath.Join(dir, "deploy", "inline.yaml")
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "deploy", "--dir", dir, "--env", "staging", "--inline", "--manifest", newInlineYAML, "-n", "dev"}, &out, &errBuf, Dependencies{}); rc != 0 {
		t.Fatalf("inline --manifest write failed: rc=%d err=%s", rc, errBuf.String())
	}
	// #nosec G304 -- test reads newly rendered inline manifest in t.TempDir().
	inlineBytes, err := os.ReadFile(newInlineYAML)
	if err != nil || !strings.Contains(string(inlineBytes), "name: app-staging") || !strings.Contains(string(inlineBytes), "wranglerJson:") {
		t.Fatalf("unexpected inline manifest: err=%v body=%s", err, string(inlineBytes))
	}
}

func TestOCIGrammarAndCredHelperFallback(t *testing.T) {
	for _, badHost := range []string{"-evil.io", "a..b.io", "reg.io?x=1", "reg.io#frag", "reg.io/path"} {
		if validRegistryHost(badHost) {
			t.Fatalf("expected validRegistryHost(%q)=false", badHost)
		}
	}
	if !validRegistryHost("[::1]:5000") {
		t.Fatal("expected bracketed IPv6 host [::1]:5000 to be valid")
	}
	if _, err := ComputePinnedReference("127.0.0.1:5000/acme/app", "bad?host", "sha256:"+strings.Repeat("a", 64)); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("expected exit 2 for bad --pin-registry, got %v", err)
	}
	if _, err := PushOCIArtifact(t.Context(), &BuiltArtifact{}, PushOptions{RegistryRepo: "127.0.0.1:5000/acme/app", Tag: "bad?tag"}); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("expected exit 2 for bad --tag, got %v", err)
	}

	// Non-regular file rejected cleanly by readRegularFileBounded.
	dir := t.TempDir()
	_ = os.Mkdir(filepath.Join(dir, "adir"), 0o750)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if _, err := readRegularFileBounded(root, "adir", 1024, "adir"); err == nil {
		t.Fatal("expected readRegularFileBounded to reject directory")
	}

	// Helper fallback checks secondary XDG auth.json if primary docker config has missing helper.
	dCfg := t.TempDir()
	xdg := t.TempDir()
	writeTempFile(t, dCfg, "config.json", `{"credsStore":"definitely-missing-helper-xyz"}`)
	writeTempFile(t, xdg, "containers/auth.json", `{"credsStore":"also-missing-helper-abc"}`)
	t.Setenv("DOCKER_CONFIG", dCfg)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	creds, warn := resolveRegistryCredentials(t.Context(), "ghcr.io", "", false)
	if len(creds) != 0 || !strings.Contains(warn, "helper") {
		t.Fatalf("expected empty creds + helper warning across fallback configs, got creds=%v warn=%q", creds, warn)
	}
}

type recordingLogOpener struct {
	mu       sync.Mutex
	previous map[string]bool
	logs     map[string]string
}

func (r *recordingLogOpener) Open(_ context.Context, _, podName string, opts *corev1.PodLogOptions) (io.ReadCloser, error) {
	r.mu.Lock()
	if r.previous == nil {
		r.previous = map[string]bool{}
	}
	r.previous[podName+"/"+opts.Container] = opts.Previous
	msg := r.logs[podName+"/"+opts.Container]
	r.mu.Unlock()
	return io.NopCloser(strings.NewReader(msg)), nil
}

func TestTailPreviousStageLogsWatchReconnectAndWarnings(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-crash",
			Namespace: "app-ns",
			UID:       types.UID("u1"),
			Labels:    map[string]string{labelManagedBy: managedByValue, labelComponent: componentWorkerd, labelName: "demo"},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name:                 stageContainer,
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 10}},
			}},
		},
	}
	kc, _, kube := newFakeKubeClients()
	_, _ = kube.CoreV1().Pods("app-ns").Create(t.Context(), pod, metav1.CreateOptions{})
	opener := &recordingLogOpener{logs: map[string]string{"demo-crash/stage": "prev-stage-err\n"}}

	var out, errBuf bytes.Buffer
	if err := RunTail(t.Context(), kc, TailOptions{
		Namespace:  "app-ns",
		WorkerName: "demo",
		Follow:     false,
		StageLogs:  true,
		Out:        &out,
		ErrOut:     &errBuf,
		LogOpener:  opener,
	}); err != nil {
		t.Fatalf("RunTail: %v", err)
	}
	opener.mu.Lock()
	usedPrev := opener.previous["demo-crash/stage"]
	opener.mu.Unlock()
	if !usedPrev || !strings.Contains(out.String(), "prev-stage-err") {
		t.Fatalf("expected Previous=true stage log dump, got prev=%v out=%s", usedPrev, out.String())
	}
	if !strings.Contains(errBuf.String(), "warning:") {
		t.Fatalf("expected warning on missing Worker Get, got errBuf=%q", errBuf.String())
	}

	// Watch reconnect after watch.Error (410 Gone) and channel close.
	var podWatchCalls atomic.Int32
	w1 := watch.NewFake()
	w2 := watch.NewFake()
	kube.PrependWatchReactor("pods", func(_ k8stesting.Action) (bool, watch.Interface, error) {
		if podWatchCalls.Add(1) == 1 {
			return true, w1, nil
		}
		return true, w2, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	var followOut bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunTail(ctx, kc, TailOptions{
			Namespace:  "app-ns",
			WorkerName: "demo",
			Follow:     true,
			Events:     false,
			StageLogs:  false,
			Out:        &followOut,
			ErrOut:     io.Discard,
			LogOpener:  fakeLogOpener{logs: map[string]string{"demo-reconn/workerd": "after-reconnect\n"}},
		})
	}()
	time.Sleep(80 * time.Millisecond)
	w1.Error(&metav1.Status{Code: http.StatusGone, Message: "too old resource version"})
	time.Sleep(350 * time.Millisecond)
	w2.Add(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-reconn",
			Namespace: "app-ns",
			UID:       types.UID("u2"),
			Labels:    map[string]string{labelManagedBy: managedByValue, labelComponent: componentWorkerd, labelName: "demo"},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{Name: workerdContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	})
	time.Sleep(150 * time.Millisecond)
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("RunTail reconnect err: %v", err)
	}
	if podWatchCalls.Load() < 2 || !strings.Contains(followOut.String(), "after-reconnect") {
		t.Fatalf("expected watch reconnect >=2 and log line, got calls=%d out=%s", podWatchCalls.Load(), followOut.String())
	}
}
