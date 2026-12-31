package cli

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"

	"github.com/av-elier/kworkerd/internal/stager"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

type fakeCmdRunner struct {
	calls []string
	fn    func(ctx context.Context, dir, name string, args []string) error
}

func (f *fakeCmdRunner) Run(ctx context.Context, dir, name string, args []string) error {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if f.fn != nil {
		return f.fn(ctx, dir, name, args)
	}
	return nil
}

func TestPrepareBundleSecretExclusionAndNoSilentExec(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "index.ts", "export default {};\n")
	writeTempFile(t, dir, "package.json", `{"scripts":{"build":"echo pwned"}}`)

	runner := &fakeCmdRunner{}
	// Without --auto-build / --build-cmd / --dist-dir, TS entrypoint MUST fail without executing scripts.build.
	_, err := PrepareBundle(t.Context(), BuildOptions{
		ProjectDir:    dir,
		WorkerName:    "demo",
		NormalizedCfg: []byte(`{"name":"demo","main":"index.ts","no_bundle":true,"compatibility_date":"2026-12-17"}`),
		ResolvedMap:   map[string]any{"main": "index.ts"},
		Runner:        runner,
	})
	if stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage || len(runner.calls) != 0 {
		t.Fatalf("expected usage error with 0 exec calls, got err=%v calls=%v", err, runner.calls)
	}

	// With --dist-dir containing local secret files, all are excluded without reading contents.
	dist := t.TempDir()
	writeTempFile(t, dist, "index.js", "export default { fetch() { return new Response('ok'); } };\n")
	for _, sf := range []string{".env", ".env.local", ".dev.vars", ".dev.vars.prod", ".npmrc", ".netrc", ".ssh/id_rsa", ".aws/credentials", "tls.pem", "priv.key", "cert.p12", "cert.pfx", "credentials.json"} {
		writeTempFile(t, dist, sf, "SECRET_CANARY")
	}
	pb, err := PrepareBundle(t.Context(), BuildOptions{
		ProjectDir:    dir,
		DistDir:       dist,
		WorkerName:    "demo",
		NormalizedCfg: []byte(`{"name":"demo","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`),
		ResolvedMap:   map[string]any{"main": "index.js"},
	})
	if err != nil {
		t.Fatalf("PrepareBundle dist: %v", err)
	}
	defer pb.Cleanup()
	if len(pb.ExcludedSecretFiles) < 10 {
		t.Fatalf("expected secret exclusions recorded, got %v", pb.ExcludedSecretFiles)
	}
	for _, leaked := range []string{".env", ".dev.vars", ".npmrc", ".netrc", ".ssh", ".aws", "tls.pem", "priv.key", "credentials.json"} {
		if _, err := os.Lstat(filepath.Join(pb.Dir, leaked)); !os.IsNotExist(err) {
			t.Fatalf("secret path %s leaked into staged bundle", leaked)
		}
	}

	// --auto-build runs local package manager script when opted in.
	runner2 := &fakeCmdRunner{fn: func(_ context.Context, projDir, _ string, _ []string) error {
		writeTempFile(t, projDir, "dist/index.js", "export default {};\n")
		return nil
	}}
	pb2, err := PrepareBundle(t.Context(), BuildOptions{
		ProjectDir:    dir,
		AutoBuild:     true,
		WorkerName:    "demo",
		NormalizedCfg: []byte(`{"name":"demo","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`),
		ResolvedMap:   map[string]any{"main": "index.js"},
		RawConfigMap:  map[string]any{"define": map[string]any{"X": "1"}, "alias": map[string]any{"a": "b"}},
		Runner:        runner2,
	})
	if err != nil {
		t.Fatalf("PrepareBundle auto-build: %v", err)
	}
	defer pb2.Cleanup()
	if len(runner2.calls) != 1 || len(pb2.Warnings) != 2 {
		t.Fatalf("expected 1 build call and 2 define/alias warnings, got calls=%v warnings=%v", runner2.calls, pb2.Warnings)
	}
}

func TestDeterministicOCIBuildTarLimitAndPush(t *testing.T) {
	d1 := t.TempDir()
	writeTempFile(t, d1, "wrangler.json", `{"name":"demo","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","assets":{"directory":"./public"}}`)
	writeTempFile(t, d1, "index.js", "export default { fetch() { return new Response('det-ok'); } };\n")
	writeTempFile(t, d1, "public/index.html", "<h1>hi</h1>\n")

	d2 := t.TempDir()
	writeTempFile(t, d2, "public/index.html", "<h1>hi</h1>\n")
	writeTempFile(t, d2, "index.js", "export default { fetch() { return new Response('det-ok'); } };\n")
	writeTempFile(t, d2, "wrangler.json", `{"name":"demo","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","assets":{"directory":"./public"}}`)

	a1, err := BuildDeterministicOCIArtifact(d1, 1<<20)
	if err != nil {
		t.Fatalf("BuildDeterministicOCIArtifact 1: %v", err)
	}
	a2, err := BuildDeterministicOCIArtifact(d2, 1<<20)
	if err != nil {
		t.Fatalf("BuildDeterministicOCIArtifact 2: %v", err)
	}
	if a1.ManifestDesc.Digest != a2.ManifestDesc.Digest || !bytes.Equal(a1.LayerBytes, a2.LayerBytes) {
		t.Fatalf("non-deterministic OCI build: %s vs %s", a1.ManifestDesc.Digest, a2.ManifestDesc.Digest)
	}

	// Uncompressed tar stream exceeding size limit returns exit 12.
	if _, err := BuildDeterministicOCIArtifact(d1, 512); stagercontract.ExitCodeOf(err) != stagercontract.ExitBundleTooLarge {
		t.Fatalf("expected ExitBundleTooLarge (12), got %v", err)
	}

	// Spin up httptest OCI v2 registry verifying digest-only push, --tag push, and --pin-registry.
	var mu sync.Mutex
	blobs := map[string][]byte{}
	manifests := map[string]struct {
		mt   string
		body []byte
	}{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := r.URL.Path
		switch {
		case p == "/v2/":
			w.WriteHeader(http.StatusOK)
		case strings.Contains(p, "/blobs/uploads/"):
			if r.Method == http.MethodPost {
				w.Header().Set("Location", "/v2/acme/demo/blobs/uploads/u1")
				w.WriteHeader(http.StatusAccepted)
				return
			}
			dgst := r.URL.Query().Get("digest")
			b, _ := io.ReadAll(r.Body)
			blobs[dgst] = b
			w.Header().Set("Docker-Content-Digest", dgst)
			w.WriteHeader(http.StatusCreated)
		case strings.Contains(p, "/blobs/sha256:"):
			dgst := p[strings.LastIndex(p, "/")+1:]
			b, ok := blobs[dgst]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Docker-Content-Digest", dgst)
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(b)
			}
		case strings.Contains(p, "/manifests/"):
			ref := p[strings.LastIndex(p, "/")+1:]
			if r.Method == http.MethodPut {
				b, _ := io.ReadAll(r.Body)
				d := digest.FromBytes(b).String()
				manifests[d] = struct {
					mt   string
					body []byte
				}{r.Header.Get("Content-Type"), b}
				manifests[ref] = manifests[d]
				w.Header().Set("Docker-Content-Digest", d)
				w.WriteHeader(http.StatusCreated)
				return
			}
			m, ok := manifests[ref]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", m.mt)
			w.Header().Set("Docker-Content-Digest", digest.FromBytes(m.body).String())
			w.Header().Set("Content-Length", strconv.Itoa(len(m.body)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(m.body)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	pushRes, err := PushOCIArtifact(t.Context(), a1, PushOptions{
		RegistryRepo: host + "/acme/demo",
		PinRegistry:  "registry.internal:5000",
		Tag:          "v1",
		PlainHTTP:    true,
	})
	if err != nil {
		t.Fatalf("PushOCIArtifact: %v", err)
	}
	if !strings.HasPrefix(pushRes.PinnedReference, "registry.internal:5000/acme/demo@sha256:") {
		t.Fatalf("unexpected pinned ref: %+v", pushRes)
	}
	if _, ok := manifests["v1"]; !ok {
		t.Fatal("expected tag v1 manifest pushed")
	}

	// Plain-HTTP non-loopback credential guard.
	cfgDir := t.TempDir()
	cfgPath := writeTempFile(t, cfgDir, "config.json", `{"credsStore":"missing-helper","auths":{"registry.corp.example:5000":{"auth":"dXNlcjpwYXNz"}}}`)
	_, err = PushOCIArtifact(t.Context(), a1, PushOptions{
		RegistryRepo:     "registry.corp.example:5000/acme/demo",
		PlainHTTP:        true,
		DockerConfigPath: cfgPath,
	})
	if stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage || !strings.Contains(err.Error(), "refusing to send registry credentials") {
		t.Fatalf("expected plain-http non-loopback cred refusal, got %v", err)
	}

	// Custom CA TLS verification (bounded non-symlink read in stager.loadRegistryCAPool).
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()
	cert, err := x509.ParseCertificate(tlsSrv.TLS.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	caFile := writeTempFile(t, t.TempDir(), "ca.crt", string(caPEM))
	_, err = PushOCIArtifact(t.Context(), a1, PushOptions{
		RegistryRepo: strings.TrimPrefix(tlsSrv.URL, "https://") + "/acme/demo",
		CAFile:       caFile,
	})
	if err == nil {
		t.Fatal("expected push to minimal 200-stub TLS server to fail on OCI upload, not CA verification")
	}
	if strings.Contains(strings.ToLower(err.Error()), "x509") || strings.Contains(strings.ToLower(err.Error()), "certificate") {
		t.Fatalf("expected custom CA to be trusted (no x509 error), got %v", err)
	}
	// Negative test: omitting CAFile against self-signed TLS server MUST fail certificate verification.
	_, errNoCA := PushOCIArtifact(t.Context(), a1, PushOptions{
		RegistryRepo: strings.TrimPrefix(tlsSrv.URL, "https://") + "/acme/demo",
	})
	if errNoCA == nil || (!strings.Contains(strings.ToLower(errNoCA.Error()), "x509") && !strings.Contains(strings.ToLower(errNoCA.Error()), "certificate")) {
		t.Fatalf("expected x509/certificate failure without CAFile, got %v", errNoCA)
	}

	// Cross-origin redirect Authorization stripping on push (same host, different port per oras-go loopback behavior).
	// Challenge with 401 Basic first so oras-go auth.Client actually attaches Authorization before redirecting.
	var srcSawAuth string
	var redirectedSawAuth string
	var redirectHit bool
	redirTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		redirectHit = true
		redirectedSawAuth = r.Header.Get("Authorization")
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer redirTarget.Close()
	redirSrc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.Contains(r.URL.Path, "/blobs/") {
			authHdr := r.Header.Get("Authorization")
			if authHdr == "" {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			mu.Lock()
			srcSawAuth = authHdr
			mu.Unlock()
			http.Redirect(w, r, redirTarget.URL+"/leaked", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer redirSrc.Close()
	redirHost := strings.TrimPrefix(redirSrc.URL, "http://")
	redirAuth := base64.StdEncoding.EncodeToString([]byte("user:test-redirect-cred"))
	redirCfg := writeTempFile(t, t.TempDir(), "config.json", `{"auths":{"`+redirHost+`":{"auth":"`+redirAuth+`"}}}`)
	_, _ = PushOCIArtifact(t.Context(), a1, PushOptions{
		RegistryRepo:     redirHost + "/acme/demo",
		PlainHTTP:        true,
		DockerConfigPath: redirCfg,
	})
	mu.Lock()
	gotSrcAuth, gotRedirect, gotAuth := srcSawAuth, redirectHit, redirectedSawAuth
	mu.Unlock()
	if gotSrcAuth == "" {
		t.Fatal("expected oras-go push client to send Authorization on authenticated origin retry")
	}
	if !gotRedirect {
		t.Fatal("expected push client to follow redirect to target server")
	}
	if gotAuth != "" {
		t.Fatalf("cross-origin redirect leaked Authorization header: %q", gotAuth)
	}

	// Linux-only StageOCI round-trip verification (Probe 3 confirmed Windows os.Root.Rename dir quirk).
	if runtime.GOOS == "windows" {
		t.Skip("StageOCI directory rename is Linux-only (verified in WSL/Linux CI)")
	}
	appDir, tmpDir := t.TempDir(), t.TempDir()
	res, err := stager.StageOCI(t.Context(), stager.OCIOptions{
		WorkerName:        "demo",
		AppDir:            appDir,
		TmpDir:            tmpDir,
		Reference:         pushRes.PushedReference,
		AppDirSizeLimit:   1 << 20,
		AllowHTTPRegistry: true,
	})
	if err != nil || res.Files != 3 {
		t.Fatalf("StageOCI round-trip failed: res=%+v err=%v", res, err)
	}
}
