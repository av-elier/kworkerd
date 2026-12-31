package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestCmdInitCheckDeployEndToEnd(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "index.js", "export default { fetch() { return new Response('cli-e2e-ok'); } };\n")
	writeTempFile(t, dir, "wrangler.toml", "name = \"cli-demo\"\nmain = \"index.js\"\nno_bundle = true\ncompatibility_date = \"2026-12-17\"\n")

	// init
	var out, errBuf bytes.Buffer
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "init", "--dir", dir, "--registry", "registry.internal:5000/acme/cli-demo"}, &out, &errBuf, Dependencies{}); rc != 0 {
		t.Fatalf("init failed: rc=%d err=%s", rc, errBuf.String())
	}

	// check TOML source dir (without --bundle-dir)
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "check", "--dir", dir}, &out, &errBuf, Dependencies{}); rc != 0 || !strings.Contains(out.String(), "ok worker=cli-demo") {
		t.Fatalf("check TOML failed: rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}

	// check with --bundle-dir pointing to pre-built wrangler.json bundle
	bDir := t.TempDir()
	writeTempFile(t, bDir, "index.js", "export default {};\n")
	writeTempFile(t, bDir, "wrangler.json", `{"name":"cli-demo","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`)
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "check", "--dir", bDir, "--bundle-dir", bDir}, &out, &errBuf, Dependencies{}); rc != 0 || !strings.Contains(out.String(), "files=2") {
		t.Fatalf("check --bundle-dir failed: rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}

	// deploy --dry-run (JSON)
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "deploy", "--dir", dir, "--registry", "127.0.0.1:5000/acme/cli-demo", "--pin-registry", "registry.internal:5000", "--dry-run", "--json"}, &out, &errBuf, Dependencies{}); rc != 0 {
		t.Fatalf("deploy --dry-run failed: rc=%d err=%s", rc, errBuf.String())
	}
	var dryOut deployJSONOutput
	if err := json.Unmarshal(out.Bytes(), &dryOut); err != nil || dryOut.Mode != "dry-run" || !strings.HasPrefix(dryOut.Reference, "registry.internal:5000/acme/cli-demo@sha256:") {
		t.Fatalf("unexpected dry-run JSON: err=%v out=%s", err, out.String())
	}

	// Spin up local httptest OCI registry + httptest K8s API server for deploy --diff --apply --wait.
	var mu sync.Mutex
	blobs := map[string][]byte{}
	manifests := map[string][]byte{}
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/v2/":
			w.WriteHeader(http.StatusOK)
		case strings.Contains(r.URL.Path, "/blobs/uploads/"):
			if r.Method == http.MethodPost {
				w.Header().Set("Location", "/v2/acme/cli-demo/blobs/uploads/u1")
				w.WriteHeader(http.StatusAccepted)
				return
			}
			d := r.URL.Query().Get("digest")
			b, _ := io.ReadAll(r.Body)
			blobs[d] = b
			w.Header().Set("Docker-Content-Digest", d)
			w.WriteHeader(http.StatusCreated)
		case strings.Contains(r.URL.Path, "/blobs/sha256:"):
			d := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			b, ok := blobs[d]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Docker-Content-Digest", d)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(b)
			}
		case strings.Contains(r.URL.Path, "/manifests/"):
			ref := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			if r.Method == http.MethodPut {
				b, _ := io.ReadAll(r.Body)
				d := digest.FromBytes(b).String()
				manifests[d] = b
				manifests[ref] = b
				w.Header().Set("Docker-Content-Digest", d)
				w.WriteHeader(http.StatusCreated)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer regSrv.Close()
	regHost := strings.TrimPrefix(regSrv.URL, "http://")

	workerObj := map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata":   map[string]any{"name": "cli-demo", "namespace": "default", "generation": int64(1)},
		"status": map[string]any{
			"observedGeneration": int64(1),
			"phase":              "Ready",
			"readyReplicas":      int64(2),
			"desiredReplicas":    int64(2),
			"url":                "https://cli-demo.example.com",
			"conditions":         []any{map[string]any{"type": "Ready", "status": "True"}},
		},
	}
	wBytes, _ := json.Marshal(workerObj)
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(wBytes)
	}))
	defer k8sSrv.Close()
	dyn, err := dynamic.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	deps := Dependencies{
		KubeClientFactory: func(_ KubeFlags) (*KubeClients, error) {
			return &KubeClients{Dynamic: dyn, Namespace: "default"}, nil
		},
	}

	manifestPath := filepath.Join(dir, "deploy", "worker.yaml")
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{
		"kworkerd", "deploy",
		"--dir", dir,
		"--registry", regHost + "/acme/cli-demo",
		"--pin-registry", "registry.internal:5000",
		"--plain-http",
		"--manifest", manifestPath,
		"--diff",
		"--apply",
		"--wait",
	}, &out, &errBuf, deps); rc != 0 {
		t.Fatalf("deploy --apply --wait failed: rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "url=https://cli-demo.example.com") || !strings.Contains(out.String(), "reference: registry.internal:5000/acme/cli-demo@sha256:") {
		t.Fatalf("unexpected deploy output: %s", out.String())
	}
	// #nosec G304 -- test reads pinned manifest from t.TempDir().
	pinnedDisk, _ := os.ReadFile(manifestPath)
	if !strings.Contains(string(pinnedDisk), "registry.internal:5000/acme/cli-demo@sha256:") {
		t.Fatalf("manifest on disk not pinned:\n%s", string(pinnedDisk))
	}

	// Inline deploy --apply --wait flow.
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{
		"kworkerd", "deploy",
		"--dir", dir,
		"--inline",
		"--apply",
		"--wait",
		"--json",
	}, &out, &errBuf, deps); rc != 0 {
		t.Fatalf("inline deploy failed: rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}
	var inOut deployJSONOutput
	if err := json.Unmarshal(out.Bytes(), &inOut); err != nil || inOut.Mode != "inline" || inOut.URL != "https://cli-demo.example.com" {
		t.Fatalf("unexpected inline JSON: err=%v out=%s", err, out.String())
	}

	// cmdTail via RunWithDeps with fake client.
	fakeKC, _, _ := newFakeKubeClients([]runtime.Object{&unstructured.Unstructured{Object: workerObj}}...)
	fakeKC.Namespace = "default"
	tDeps := Dependencies{
		KubeClientFactory: func(_ KubeFlags) (*KubeClients, error) { return fakeKC, nil },
	}
	out.Reset()
	errBuf.Reset()
	if rc := RunWithDeps(t.Context(), []string{"kworkerd", "tail", "cli-demo", "--follow=false"}, &out, &errBuf, tDeps); rc != 0 || !strings.Contains(out.String(), "url=https://cli-demo.example.com") {
		t.Fatalf("cmdTail failed: rc=%d out=%s err=%s", rc, out.String(), errBuf.String())
	}
}
