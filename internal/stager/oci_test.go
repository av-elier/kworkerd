package stager

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeRegistry struct {
	manifests  map[string][]byte
	manifestMT map[string]string
	blobs      map[string][]byte
	lieHeader  map[string]string
	authUser   string
	authPass   string
	authHeader string
	stalled    bool
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{
		manifests:  map[string][]byte{},
		manifestMT: map[string]string{},
		blobs:      map[string][]byte{},
		lieHeader:  map[string]string{},
	}
}

func (f *fakeRegistry) putBlob(mediaType string, data []byte) v1.Descriptor {
	d := digest.FromBytes(data)
	f.blobs[string(d)] = data
	return v1.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(data))}
}

func (f *fakeRegistry) putManifest(mediaType string, data []byte) v1.Descriptor {
	d := digest.FromBytes(data)
	f.manifests[string(d)] = data
	f.manifestMT[string(d)] = mediaType
	return v1.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(data))}
}

func (f *fakeRegistry) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.stalled {
			time.Sleep(500 * time.Millisecond)
			return
		}
		if f.authHeader != "" || f.authUser != "" {
			u, p, ok := r.BasicAuth()
			if !ok || u != f.authUser || p != f.authPass {
				if f.authHeader != "" {
					w.Header().Set("WWW-Authenticate", f.authHeader)
				} else {
					w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
				}
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		if strings.Contains(r.URL.Path, "/manifests/") {
			ref := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			body, ok := f.manifests[ref]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", f.manifestMT[ref])
			if lie, has := f.lieHeader[ref]; has {
				w.Header().Set("Docker-Content-Digest", lie)
			} else {
				w.Header().Set("Docker-Content-Digest", string(digest.FromBytes(body)))
			}
			_, _ = w.Write(body)
			return
		}
		if strings.Contains(r.URL.Path, "/blobs/") {
			ref := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			body, ok := f.blobs[ref]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Docker-Content-Digest", ref)
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	})
}

func assertDirsEmpty(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", d, err)
		}
		if len(entries) != 0 {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("expected %s empty on failure, found %v", d, names)
		}
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStageOCIManifestsIndexesAndORAS(t *testing.T) {
	reg := newFakeRegistry()
	srv := httptest.NewServer(reg.handler())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	bundleItems := []tarItem{
		{name: "index.js", body: "export default { fetch() { return new Response('ok'); } };"},
		{name: "wrangler.jsonc", body: "{ // comment\n \"name\": \"wrong\", \"main\": \"index.js\", \"no_bundle\": true, \"compatibility_date\": \"2026-12-17\", }"},
	}

	makeSimpleManifest := func(layerMT string, gz bool, items []tarItem) v1.Descriptor {
		ld := reg.putBlob(layerMT, makeLayerBlob(t, items, gz))
		cfg := reg.putBlob(v1.MediaTypeEmptyJSON, []byte("{}"))
		m := v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    cfg,
			Layers:    []v1.Descriptor{ld},
		}
		return reg.putManifest(v1.MediaTypeImageManifest, mustMarshal(t, m))
	}

	t.Run("ORAS custom media type, canonical wrangler.json, removes jsonc, cleans leftovers", func(t *testing.T) {
		md := makeSimpleManifest(mediaTypeKworkerdBundleGzip, true, bundleItems)
		appDir, tmpDir := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(tmpDir, blobPrefix+"stale"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(appDir, stagePrefix+"stale"), 0o750); err != nil {
			t.Fatal(err)
		}
		res, err := StageOCI(context.Background(), OCIOptions{
			WorkerName:        "payments",
			AppDir:            appDir,
			TmpDir:            tmpDir,
			Reference:         fmt.Sprintf("%s/acme/app:v1@%s", host, md.Digest),
			AppDirSizeLimit:   1 << 20,
			AllowHTTPRegistry: true,
		})
		if err != nil {
			t.Fatalf("StageOCI failed: %v", err)
		}
		if res.Files != 2 {
			t.Fatalf("res.Files = %d, want 2", res.Files)
		}
		// #nosec G304 -- test reads wrangler.json from t.TempDir().
		raw, err := os.ReadFile(filepath.Join(appDir, "wrangler.json"))
		if err != nil || !strings.Contains(string(raw), `"name":"payments"`) {
			t.Fatalf("wrangler.json = (%q, %v)", string(raw), err)
		}
		if _, err := os.Lstat(filepath.Join(appDir, "wrangler.jsonc")); !os.IsNotExist(err) {
			t.Fatal("wrangler.jsonc must be removed after canonicalization")
		}
		assertDirsEmpty(t, tmpDir)
	})

	t.Run("ORAS generic gzip and raw tar layers succeed", func(t *testing.T) {
		for _, tc := range []struct {
			mt string
			gz bool
		}{
			{v1.MediaTypeImageLayerGzip, true},
			{v1.MediaTypeImageLayer, false},
		} {
			md := makeSimpleManifest(tc.mt, tc.gz, bundleItems)
			appDir, tmpDir := t.TempDir(), t.TempDir()
			if _, err := StageOCI(context.Background(), OCIOptions{
				WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
				Reference: host + "/a/b@" + string(md.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
			}); err != nil {
				t.Fatalf("mt=%s failed: %v", tc.mt, err)
			}
		}
	})

	t.Run("image index skips attestation, matches platform, and falls back to sole manifest", func(t *testing.T) {
		amd := makeSimpleManifest(v1.MediaTypeImageLayerGzip, true, bundleItems)
		amd.Platform = &v1.Platform{OS: "linux", Architecture: "amd64"}
		arm := makeSimpleManifest(v1.MediaTypeImageLayerGzip, true, bundleItems)
		arm.Platform = &v1.Platform{OS: "linux", Architecture: "arm64"}
		att := makeSimpleManifest("application/vnd.in-toto+json", true, bundleItems)
		att.Platform = &v1.Platform{OS: "unknown", Architecture: "unknown"}
		att.Annotations = map[string]string{attestationRefTypeKey: attestationRefTypeValue}

		idx := reg.putManifest(v1.MediaTypeImageIndex, mustMarshal(t, v1.Index{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageIndex,
			Manifests: []v1.Descriptor{att, amd, arm},
		}))
		appDir, tmpDir := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/idx@" + string(idx.Digest), AppDirSizeLimit: 1 << 20,
			AllowHTTPRegistry: true, PlatformOS: "linux", PlatformArch: "amd64",
		}); err != nil {
			t.Fatalf("index pull failed: %v", err)
		}

		// Sole non-attestation manifest fallback when arch differs; include an
		// attestation manifest without Platform=unknown to test annotation filtering.
		attNoPlat := att
		attNoPlat.Platform = nil
		soleIdx := reg.putManifest(v1.MediaTypeImageIndex, mustMarshal(t, v1.Index{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageIndex,
			Manifests: []v1.Descriptor{att, attNoPlat, amd},
		}))
		appDir2, tmpDir2 := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir2, TmpDir: tmpDir2,
			Reference: host + "/a/idx@" + string(soleIdx.Digest), AppDirSizeLimit: 1 << 20,
			AllowHTTPRegistry: true, PlatformOS: "linux", PlatformArch: "riscv64",
		}); err != nil {
			t.Fatalf("sole manifest fallback failed: %v", err)
		}

		// Ambiguous / no-match multi-arch index fails.
		appDir3, tmpDir3 := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir3, TmpDir: tmpDir3,
			Reference: host + "/a/idx@" + string(idx.Digest), AppDirSizeLimit: 1 << 20,
			AllowHTTPRegistry: true, PlatformOS: "linux", PlatformArch: "riscv64",
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for no-match index, got %v", err)
		}
		assertDirsEmpty(t, appDir3, tmpDir3)
	})

	t.Run("subPath slices bundle; bare org/app ref rejected ExitUsage; unsupported media fails", func(t *testing.T) {
		md := makeSimpleManifest(v1.MediaTypeImageLayerGzip, true, []tarItem{
			{name: "dist/index.js", body: "export default {};"},
			{name: "dist/wrangler.json", body: `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`},
			{name: "README.md", body: "ignore"},
		})
		appDir, tmpDir := t.TempDir(), t.TempDir()
		res, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/sub@" + string(md.Digest), SubPath: "dist",
			AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		})
		if err != nil || res.Files != 2 {
			t.Fatalf("subPath res=%+v err=%v", res, err)
		}
		if _, err := os.Lstat(filepath.Join(appDir, "README.md")); !os.IsNotExist(err) {
			t.Fatal("file outside subPath leaked into appDir")
		}
		if _, _, err := parsePinnedOCIRef("org/app@sha256:" + strings.Repeat("a", 64)); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
			t.Fatalf("expected ExitUsage for bare org/app ref, got %v", err)
		}
		badMT := makeSimpleManifest("application/vnd.oci.image.layer.v1.tar+zstd", true, bundleItems)
		appDir2, tmpDir2 := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir2, TmpDir: tmpDir2,
			Reference: host + "/a/b@" + string(badMT.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for zstd layer, got %v", err)
		}
		assertDirsEmpty(t, appDir2, tmpDir2)
	})

	t.Run("descriptor URLs/Data, nested index, Content-Type mismatch, and duplicate JSON fail", func(t *testing.T) {
		if err := validateDescriptor(v1.Descriptor{
			MediaType: v1.MediaTypeImageManifest,
			Digest:    digest.FromBytes([]byte("x")),
			Size:      1,
			URLs:      []string{"https://evil.example/blob"},
		}, allowedManifestMediaTypes); err == nil {
			t.Fatal("expected rejection of desc.URLs")
		}
		if err := validateDescriptor(v1.Descriptor{
			MediaType: v1.MediaTypeImageManifest,
			Digest:    digest.FromBytes([]byte("x")),
			Size:      1,
			Data:      []byte("x"),
		}, allowedManifestMediaTypes); err == nil {
			t.Fatal("expected rejection of desc.Data")
		}
		innerIdx := reg.putManifest(v1.MediaTypeImageIndex, mustMarshal(t, v1.Index{Versioned: ocispec.Versioned{SchemaVersion: 2}, MediaType: v1.MediaTypeImageIndex}))
		okChild := makeSimpleManifest(v1.MediaTypeImageLayerGzip, true, bundleItems)
		okChild.Platform = &v1.Platform{OS: "linux", Architecture: "amd64"}
		outerIdx := reg.putManifest(v1.MediaTypeImageIndex, mustMarshal(t, v1.Index{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageIndex,
			Manifests: []v1.Descriptor{okChild, innerIdx},
		}))
		appDir, tmpDir := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/nest@" + string(outerIdx.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
			PlatformOS: "linux", PlatformArch: "amd64",
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for nested index, got %v", err)
		}

		// Duplicate key in manifest JSON.
		dupRaw := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[]}`)
		dupDesc := reg.putManifest(v1.MediaTypeImageManifest, dupRaw)
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/dup@" + string(dupDesc.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for duplicate manifest keys, got %v", err)
		}

		// Response Content-Type mismatch against JSON mediaType.
		goodM := makeSimpleManifest(v1.MediaTypeImageLayerGzip, true, bundleItems)
		reg.manifestMT[string(goodM.Digest)] = v1.MediaTypeImageIndex
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/mt@" + string(goodM.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for Content-Type mismatch, got %v", err)
		}
		assertDirsEmpty(t, appDir, tmpDir)
	})
}

func TestStageOCIDigestMismatchAndAuthAndTimeouts(t *testing.T) {
	t.Run("lying Docker-Content-Digest header fails ExitDigestMismatch (21)", func(t *testing.T) {
		reg := newFakeRegistry()
		want := digest.FromBytes([]byte(`{"schemaVersion":2}`))
		tampered := []byte(`{"schemaVersion":3}`)
		reg.manifests[string(want)] = tampered
		reg.manifestMT[string(want)] = v1.MediaTypeImageManifest
		reg.lieHeader[string(want)] = string(want)

		srv := httptest.NewServer(reg.handler())
		defer srv.Close()
		host := strings.TrimPrefix(srv.URL, "http://")
		appDir, tmpDir := t.TempDir(), t.TempDir()
		_, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/b@" + string(want), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitDigestMismatch {
			t.Fatalf("exit code = %d, want 21 (err=%v)", got, err)
		}
		assertDirsEmpty(t, appDir, tmpDir)
	})

	t.Run("equal-length valid alternate layer fails ExitDigestMismatch (21) before extraction", func(t *testing.T) {
		reg := newFakeRegistry()
		goodBlob := makeLayerBlob(t, []tarItem{
			{name: "index.js", body: "export default { /*AAAA*/ };"},
			{name: "wrangler.json", body: `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`},
		}, true)
		evilBlob := makeLayerBlob(t, []tarItem{
			{name: "index.js", body: "export default { /*BBBB*/ };"},
			{name: "wrangler.json", body: `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`},
		}, true)
		if len(goodBlob) != len(evilBlob) {
			t.Fatalf("fixture blobs must have equal length: %d vs %d", len(goodBlob), len(evilBlob))
		}
		goodDigest := digest.FromBytes(goodBlob)
		// Serve evilBlob under goodDigest!
		reg.blobs[string(goodDigest)] = evilBlob
		cfg := reg.putBlob(v1.MediaTypeEmptyJSON, []byte("{}"))
		md := reg.putManifest(v1.MediaTypeImageManifest, mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    cfg,
			Layers:    []v1.Descriptor{{MediaType: v1.MediaTypeImageLayerGzip, Digest: goodDigest, Size: int64(len(goodBlob))}},
		}))
		srv := httptest.NewServer(reg.handler())
		defer srv.Close()
		host := strings.TrimPrefix(srv.URL, "http://")
		appDir, tmpDir := t.TempDir(), t.TempDir()
		_, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/b@" + string(md.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitDigestMismatch {
			t.Fatalf("equal-length alternate layer exit code = %d, want 21 (err=%v)", got, err)
		}
		assertDirsEmpty(t, appDir, tmpDir)

		// Chunked truncated layer blob returns ExitDigestMismatch (21).
		truncSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/blobs/"+string(goodDigest)) {
				w.Header().Set("Content-Type", v1.MediaTypeImageLayerGzip)
				w.Header().Set("Docker-Content-Digest", string(goodDigest))
				fl, _ := w.(http.Flusher)
				_, _ = w.Write(goodBlob[:len(goodBlob)-10])
				if fl != nil {
					fl.Flush()
				}
				return
			}
			reg.handler().ServeHTTP(w, r)
		}))
		defer truncSrv.Close()
		truncHost := strings.TrimPrefix(truncSrv.URL, "http://")
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: truncHost + "/a/b@" + string(md.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitDigestMismatch {
			t.Fatalf("truncated chunked blob exit code = %d, want 21 (err=%v)", stagercontract.ExitCodeOf(err), err)
		}
		assertDirsEmpty(t, appDir, tmpDir)

		// Short Content-Length mismatch returns ExitDigestMismatch (21).
		shortCL := reg.blobs[string(goodDigest)][:len(goodBlob)-10]
		reg.blobs[string(goodDigest)] = shortCL
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/b@" + string(md.Digest), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitDigestMismatch {
			t.Fatalf("short Content-Length blob exit code = %d, want 21 (err=%v)", stagercontract.ExitCodeOf(err), err)
		}
		assertDirsEmpty(t, appDir, tmpDir)

		// Tampered child manifest in an image index returns ExitDigestMismatch (21).
		realChild := mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    cfg,
			Layers:    []v1.Descriptor{{MediaType: v1.MediaTypeImageLayerGzip, Digest: goodDigest, Size: int64(len(goodBlob))}},
		})
		childDigest := digest.FromBytes(realChild)
		tamperedChild := append([]byte(" "), realChild...)
		reg.manifests[string(childDigest)] = tamperedChild
		reg.manifestMT[string(childDigest)] = v1.MediaTypeImageManifest
		idxChildDesc := reg.putManifest(v1.MediaTypeImageIndex, mustMarshal(t, v1.Index{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageIndex,
			Manifests: []v1.Descriptor{{
				MediaType: v1.MediaTypeImageManifest,
				Digest:    childDigest,
				Size:      int64(len(realChild)),
				Platform:  &v1.Platform{OS: "linux", Architecture: "amd64"},
			}},
		}))
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/idx@" + string(idxChildDesc.Digest), AppDirSizeLimit: 1 << 20,
			AllowHTTPRegistry: true, PlatformOS: "linux", PlatformArch: "amd64",
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitDigestMismatch {
			t.Fatalf("tampered child manifest exit code = %d, want 21 (err=%v)", stagercontract.ExitCodeOf(err), err)
		}
		assertDirsEmpty(t, appDir, tmpDir)
	})

	t.Run("basic auth succeeds, wrong creds sanitized, cross-origin bearer rejected with zero leak", func(t *testing.T) {
		const canary = "CANARY_SECRET_REGISTRY_PASS"
		reg := newFakeRegistry()
		reg.authUser = "bot"
		reg.authPass = canary
		blob := makeLayerBlob(t, []tarItem{
			{name: "index.js", body: "export default {};"},
			{name: "wrangler.json", body: `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`},
		}, true)
		ld := reg.putBlob(v1.MediaTypeImageLayerGzip, blob)
		cfg := reg.putBlob(v1.MediaTypeEmptyJSON, []byte("{}"))
		md := reg.putManifest(v1.MediaTypeImageManifest, mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    cfg,
			Layers:    []v1.Descriptor{ld},
		}))
		srv := httptest.NewServer(reg.handler())
		defer srv.Close()
		host := strings.TrimPrefix(srv.URL, "http://")

		psDir := t.TempDir()
		sd := filepath.Join(psDir, "0000")
		if err := os.MkdirAll(sd, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, "config.json"), []byte(fmt.Sprintf(`{"auths":{"%s":{"username":"bot","password":"%s"}}}`, host, canary)), 0o600); err != nil {
			t.Fatal(err)
		}

		// Valid Basic auth succeeds.
		appDir, tmpDir := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/b@" + string(md.Digest), PullSecretsDir: psDir,
			AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); err != nil {
			t.Fatalf("authenticated pull failed: %v", err)
		}

		// Wrong password fails sanitized without canary.
		if err := os.WriteFile(filepath.Join(sd, "config.json"), []byte(fmt.Sprintf(`{"auths":{"%s":{"username":"bot","password":"bad-%s"}}}`, host, canary)), 0o600); err != nil {
			t.Fatal(err)
		}
		appDir2, tmpDir2 := t.TempDir(), t.TempDir()
		_, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir2, TmpDir: tmpDir2,
			Reference: host + "/a/b@" + string(md.Digest), PullSecretsDir: psDir,
			AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		})
		if err == nil || strings.Contains(err.Error(), canary) {
			t.Fatalf("expected sanitized auth failure, got %v", err)
		}

		// Malicious cross-origin Bearer realm rejected before calling evil server.
		evilCalled := false
		evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			evilCalled = true
			http.Error(w, "nope", http.StatusForbidden)
		}))
		defer evilSrv.Close()
		reg.authHeader = fmt.Sprintf(`Bearer realm="%s/token",service="reg"`, evilSrv.URL)
		_, err = StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir2, TmpDir: tmpDir2,
			Reference: host + "/a/b@" + string(md.Digest), PullSecretsDir: psDir,
			AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		})
		if err == nil || evilCalled || strings.Contains(err.Error(), canary) {
			t.Fatalf("expected cross-origin bearer refusal without calling evil realm, evilCalled=%v err=%v", evilCalled, err)
		}

		// Same-origin Bearer token flow succeeds end-to-end.
		const bearerTok = "same-origin-test-token"
		bearerMux := http.NewServeMux()
		bearerMux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
			u, p, ok := r.BasicAuth()
			if !ok || u != "bot" || p != canary {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"` + bearerTok + `"}`))
		})
		bearerMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+bearerTok {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="http://%s/token",service="reg"`, r.Host))
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			regNoAuth := *reg
			regNoAuth.authUser = ""
			regNoAuth.authPass = ""
			regNoAuth.authHeader = ""
			regNoAuth.handler().ServeHTTP(w, r)
		})
		bearerSrv := httptest.NewServer(bearerMux)
		defer bearerSrv.Close()
		bearerHost := strings.TrimPrefix(bearerSrv.URL, "http://")
		if err := os.WriteFile(filepath.Join(sd, "config.json"), []byte(fmt.Sprintf(`{"auths":{"%s":{"username":"bot","password":"%s"}}}`, bearerHost, canary)), 0o600); err != nil {
			t.Fatal(err)
		}
		appDir3, tmpDir3 := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir3, TmpDir: tmpDir3,
			Reference: bearerHost + "/a/b@" + string(md.Digest), PullSecretsDir: psDir,
			AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); err != nil {
			t.Fatalf("same-origin bearer pull failed: %v", err)
		}
	})

	t.Run("HTTPS required when !AllowHTTPRegistry; config cap enforced; stalled header times out", func(t *testing.T) {
		reg := newFakeRegistry()
		// Plain HTTP server rejected when AllowHTTPRegistry is false (no HTTP fallback).
		srv := httptest.NewServer(reg.handler())
		defer srv.Close()
		host := strings.TrimPrefix(srv.URL, "http://")
		sum := sha256.Sum256([]byte("x"))
		fakeD := digest.NewDigestFromBytes(digest.SHA256, sum[:])
		appDir, tmpDir := t.TempDir(), t.TempDir()
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/b@" + string(fakeD), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: false,
		}); err == nil {
			t.Fatal("expected HTTPS-only refusal against plain HTTP server")
		}
		// Verify repo.PlainHTTP matches allowHTTP and Credential isolates target host.
		checkedRepo, err := newOCIRepository(
			registry.Reference{Registry: "ghcr.io", Repository: "acme/app"},
			map[string]auth.Credential{"ghcr.io": {Username: "u", Password: "p"}},
			false,
		)
		if err != nil {
			t.Fatal(err)
		}
		if checkedRepo.PlainHTTP {
			t.Fatal("repo.PlainHTTP must be false when allowHTTP is false")
		}
		if c, err := checkedRepo.Client.(*auth.Client).Credential(context.Background(), "evil.example"); err != nil || c != auth.EmptyCredential {
			t.Fatalf("Credential(evil.example) = (%+v, %v), want empty", c, err)
		}
		// Docker Hub aliases (docker.io, index.docker.io, :443, uppercase) must
		// normalize repo host, originGuardTransport.registryOrigin, and lookupKey
		// to registry-1.docker.io while leaving non-default ports unmapped.
		origTransport := newTransportFn
		defer func() { newTransportFn = origTransport }()
		var seenHosts []string
		newTransportFn = func() http.RoundTripper {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				seenHosts = append(seenHosts, req.URL.Host)
				return &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     http.Header{"Www-Authenticate": []string{`Bearer realm="https://auth.docker.io/token",service="registry.docker.io"`}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			})
		}
		hubCreds, _, _, err := parseDockerConfig([]byte(`{"auths":{"https://index.docker.io/v1/":{"username":"u","password":"p"}}}`), "registry-1.docker.io")
		if err != nil {
			t.Fatal(err)
		}
		for _, rawRef := range []string{
			"docker.io/library/app@sha256:" + strings.Repeat("a", 64),
			"index.docker.io/library/app@sha256:" + strings.Repeat("a", 64),
			"index.docker.io:443/library/app@sha256:" + strings.Repeat("a", 64),
			"INDEX.DOCKER.IO/library/app@sha256:" + strings.Repeat("a", 64),
		} {
			hubRef, err := registry.ParseReference(rawRef)
			if err != nil {
				t.Fatal(err)
			}
			hubRepo, err := newOCIRepository(hubRef, hubCreds, false)
			if err != nil {
				t.Fatalf("%s: newOCIRepository err=%v", rawRef, err)
			}
			if hubRepo.Reference.Registry != "registry-1.docker.io" {
				t.Fatalf("%s: repo.Reference.Registry = %q, want registry-1.docker.io", rawRef, hubRepo.Reference.Registry)
			}
			hubGuard := hubRepo.Client.(*auth.Client).Client.Transport.(*originGuardTransport)
			if hubGuard.registryOrigin != dockerHubRegistryOrigin {
				t.Fatalf("%s: guard.registryOrigin = %q, want %q", rawRef, hubGuard.registryOrigin, dockerHubRegistryOrigin)
			}
			if c, err := hubRepo.Client.(*auth.Client).Credential(context.Background(), "registry-1.docker.io"); err != nil || c.Username != "u" {
				t.Fatalf("%s: credential lookup failed: (%+v, %v)", rawRef, c, err)
			}
			if c, err := hubRepo.Client.(*auth.Client).Credential(context.Background(), "evil.example"); err != nil || c != auth.EmptyCredential {
				t.Fatalf("%s: Credential(evil.example) leaked: (%+v, %v)", rawRef, c, err)
			}
			if err := validateWWWAuthenticate([]string{`Bearer realm="https://auth.docker.io/token",service="registry.docker.io"`}, hubGuard.registryOrigin, false); err != nil {
				t.Fatalf("%s: auth.docker.io challenge rejected: %v", rawRef, err)
			}
			req, _ := http.NewRequest(http.MethodGet, "https://"+hubRepo.Reference.Registry+"/v2/", nil)
			resp, err := hubGuard.RoundTrip(req)
			if err != nil {
				t.Fatalf("%s: RoundTrip failed: %v", rawRef, err)
			}
			_ = resp.Body.Close()
		}
		for _, h := range seenHosts {
			if h != "registry-1.docker.io" {
				t.Fatalf("unexpected transport host %q, want registry-1.docker.io", h)
			}
		}
		customPortRef, err := registry.ParseReference("index.docker.io:5000/library/app@sha256:" + strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		customPortRepo, err := newOCIRepository(customPortRef, hubCreds, false)
		if err != nil {
			t.Fatal(err)
		}
		if customPortRepo.Reference.Registry != "index.docker.io:5000" {
			t.Fatalf("non-default port rewritten: %q", customPortRepo.Reference.Registry)
		}
		// Full auth.Client 401 -> auth.docker.io/token -> 200 Bearer exchange with
		// bare auths["index.docker.io"].
		bareCreds, _, _, err := parseDockerConfig([]byte(`{"auths":{"index.docker.io":{"username":"hubuser","password":"hubpass"}}}`), "registry-1.docker.io")
		if err != nil {
			t.Fatal(err)
		}
		wantManifest := mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
		})
		wantMD := digest.FromBytes(wantManifest)
		var flowSteps []string
		newTransportFn = func() http.RoundTripper {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				flowSteps = append(flowSteps, req.URL.Host+req.URL.Path)
				if req.URL.Host == "auth.docker.io" {
					if !strings.HasPrefix(req.Header.Get("Authorization"), "Basic ") {
						t.Errorf("token request missing Basic auth: %q", req.Header.Get("Authorization"))
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"token":"tok123"}`)),
					}, nil
				}
				if req.URL.Host != "registry-1.docker.io" {
					t.Errorf("unexpected host %q", req.URL.Host)
				}
				if req.Header.Get("Authorization") != "Bearer tok123" {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Header:     http.Header{"Www-Authenticate": []string{`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/app:pull"`}},
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":          []string{v1.MediaTypeImageManifest},
						"Docker-Content-Digest": []string{string(wantMD)},
					},
					Body: io.NopCloser(strings.NewReader(string(wantManifest))),
				}, nil
			})
		}
		flowRef, err := registry.ParseReference("index.docker.io/library/app@" + string(wantMD))
		if err != nil {
			t.Fatal(err)
		}
		flowRepo, err := newOCIRepository(flowRef, bareCreds, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := fetchManifestVerified(context.Background(), flowRepo, wantMD, -1, allowedManifestMediaTypes); err != nil {
			t.Fatalf("full Docker Hub Bearer flow failed: %v", err)
		}
		if len(flowSteps) != 3 || flowSteps[1] != "auth.docker.io/token" || flowSteps[2] != "registry-1.docker.io/v2/library/app/manifests/"+string(wantMD) {
			t.Fatalf("unexpected Docker Hub Bearer flow steps: %v", flowSteps)
		}
		newTransportFn = origTransport
		// HTTPS request refused when AllowHTTPRegistry is true.
		tlsSrv := httptest.NewTLSServer(reg.handler())
		defer tlsSrv.Close()
		tlsHost := strings.TrimPrefix(tlsSrv.URL, "https://")
		guardHTTP := &originGuardTransport{base: tlsSrv.Client().Transport, registryOrigin: "http://" + tlsHost, allowHTTP: true}
		httpsReq, _ := http.NewRequest(http.MethodGet, tlsSrv.URL+"/v2/", nil)
		if _, err := guardHTTP.RoundTrip(httpsReq); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected HTTPS refusal in AllowHTTPRegistry mode, got %v", err)
		}

		// MaxOCIConfigBytes enforced.
		bigCfg := makeLayerBlob(t, []tarItem{
			{name: "index.js", body: "export default {};"},
			{name: "wrangler.json", body: strings.Repeat("{", MaxOCIConfigBytes+10)},
		}, true)
		ld := reg.putBlob(v1.MediaTypeImageLayerGzip, bigCfg)
		cfg := reg.putBlob(v1.MediaTypeEmptyJSON, []byte("{}"))
		md := reg.putManifest(v1.MediaTypeImageManifest, mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    cfg,
			Layers:    []v1.Descriptor{ld},
		}))
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/bigcfg@" + string(md.Digest), AppDirSizeLimit: 4 << 20, AllowHTTPRegistry: true,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitBundleTooLarge {
			t.Fatalf("expected ExitBundleTooLarge (12) for >MaxOCIConfigBytes config, got %v", err)
		}
		assertDirsEmpty(t, appDir, tmpDir)

		// Verify stalled server hits ResponseHeaderTimeout via newTransportFn hook.
		origHook := newTransportFn
		newTransportFn = func() http.RoundTripper {
			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.ResponseHeaderTimeout = 80 * time.Millisecond
			return tr
		}
		defer func() { newTransportFn = origHook }()
		reg.stalled = true
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := StageOCI(ctx, OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: host + "/a/stall@" + string(fakeD), AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		}); err == nil {
			t.Fatal("expected timeout on stalled server")
		}
	})
}

func TestOpenSubPathAndMainSymlinkGuards(t *testing.T) {
	probe := t.TempDir()
	if err := os.Symlink("x", filepath.Join(probe, "lnk")); err != nil {
		t.Skipf("symlinks unavailable on host: %v", err)
	}
	stageDir := t.TempDir()
	stageRoot, err := os.OpenRoot(stageDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stageRoot.Close() }()

	if err := os.Mkdir(filepath.Join(stageDir, "real"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(stageDir, "symdir")); err != nil {
		t.Fatal(err)
	}
	if _, err := openSubPath(stageRoot, "symdir"); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("symlink subPath must fail ExitFailed, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "real", "index.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/index.js", filepath.Join(stageDir, "main.js")); err != nil {
		t.Fatal(err)
	}
	if err := validateMainExists(stageRoot, map[string]any{"main": "main.js"}); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("symlink main must fail ExitWranglerJsonInvalid, got %v", err)
	}
}

func TestClearDirEntriesAndMainDotPrefix(t *testing.T) {
	// First verify the real StageOCI startup path removes stale non-empty
	// directories left by an interrupted prior install (kills F04 on both OSes).
	reg := newFakeRegistry()
	srv := httptest.NewServer(reg.handler())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	items := []tarItem{
		{name: "index.js", body: "export default {};"},
		{name: "wrangler.json", body: `{"name":"payments","main":"./index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`},
	}
	ld := reg.putBlob(mediaTypeKworkerdBundleGzip, makeLayerBlob(t, items, true))
	cfg := reg.putBlob(v1.MediaTypeEmptyJSON, []byte("{}"))
	manifestDesc := reg.putManifest(v1.MediaTypeImageManifest, mustMarshal(t, v1.Manifest{
		Versioned: ocispec.Versioned{SchemaVersion: 2},
		MediaType: v1.MediaTypeImageManifest,
		Config:    cfg,
		Layers:    []v1.Descriptor{ld},
	}))

	ociAppDir, tmpDir := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(ociAppDir, "assets"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ociAppDir, "assets", "old.txt"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := StageOCI(context.Background(), OCIOptions{
		WorkerName:        "payments",
		AppDir:            ociAppDir,
		TmpDir:            tmpDir,
		Reference:         fmt.Sprintf("%s/acme/app:v1@%s", host, manifestDesc.Digest),
		AppDirSizeLimit:   1 << 20,
		AllowHTTPRegistry: true,
	}); err != nil {
		t.Fatalf("StageOCI failed with stale non-empty assets dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ociAppDir, "assets")); !os.IsNotExist(err) {
		t.Fatalf("StageOCI left stale assets dir behind: err=%v", err)
	}

	appDir := t.TempDir()
	// Simulate partial previous install leaving a non-empty assets/ directory in appDir.
	if err := os.MkdirAll(filepath.Join(appDir, "assets"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "assets", "old.txt"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	appRoot, err := os.OpenRoot(appDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = appRoot.Close() }()
	// Recreate fresh staged dir after clearDirEntries (mirroring StageOCI startup).
	if err := clearDirEntries(appRoot); err != nil {
		t.Fatalf("clearDirEntries failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appDir, "assets")); !os.IsNotExist(err) {
		t.Fatalf("clearDirEntries left stale assets dir behind: err=%v", err)
	}
	if err := os.MkdirAll(filepath.Join(appDir, ".kworkerd-stage-test"), 0o750); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		// Go 1.26 os.Root.Rename returns "The handle is invalid" for directories on Windows;
		// stager executes on Linux where renameat moves directories natively.
		if err := os.MkdirAll(filepath.Join(appDir, ".kworkerd-stage-test", "assets"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, ".kworkerd-stage-test", "assets", "new.txt"), []byte("fresh"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(appDir, ".kworkerd-stage-test", "index.js"), []byte("export default {};"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundleRoot, err := appRoot.OpenRoot(".kworkerd-stage-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bundleRoot.Close() }()
	if err := installBundleEntries(appRoot, bundleRoot, ".kworkerd-stage-test"); err != nil {
		t.Fatalf("installBundleEntries failed after clearDirEntries: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appDir, "index.js")); err != nil {
		t.Fatalf("expected index.js installed: %v", err)
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Stat(filepath.Join(appDir, "assets", "new.txt")); err != nil {
			t.Fatalf("expected assets/new.txt installed: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(appDir, "assets", "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("stale assets/old.txt still present: err=%v", err)
	}

	// ./index.js allowed; missing main returns ExitWranglerJsonInvalid (10).
	if err := validateMainField(map[string]any{"main": "./index.js"}, true); err != nil {
		t.Fatalf("./index.js rejected by validateMainField: %v", err)
	}
	if err := validateMainExists(appRoot, map[string]any{"main": "./index.js"}); err != nil {
		t.Fatalf("./index.js rejected by validateMainExists: %v", err)
	}
	if err := validateMainExists(appRoot, map[string]any{"main": "./missing.js"}); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("missing main must return ExitWranglerJsonInvalid, got %v", err)
	}
}

func makeZstdTarBlob(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStageOCIZstdCustomCAAndRealms(t *testing.T) {
	t.Run("zstd OCI layer happy path and decompression bomb rejected", func(t *testing.T) {
		reg := newFakeRegistry()
		layerBytes := makeZstdTarBlob(t, map[string][]byte{
			"wrangler.json": []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`),
			"index.js":      []byte(`export default { fetch() { return new Response("zstd-ok"); } };`),
		})
		ld := reg.putBlob(v1.MediaTypeImageLayerZstd, layerBytes)
		manifest := mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    reg.putBlob(v1.MediaTypeImageConfig, []byte(`{}`)),
			Layers:    []v1.Descriptor{ld},
		})
		md := reg.putManifest(v1.MediaTypeImageManifest, manifest)
		srv := httptest.NewServer(reg.handler())
		t.Cleanup(srv.Close)
		ref := strings.TrimPrefix(srv.URL, "http://") + "/org/zstd-app@" + md.Digest.String()

		appDir, tmpDir := t.TempDir(), t.TempDir()
		res, err := StageOCI(t.Context(), OCIOptions{
			WorkerName: "zstd-wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: ref, AppDirSizeLimit: 1 << 20, AllowHTTPRegistry: true,
		})
		if err != nil || res.Files != 2 {
			t.Fatalf("zstd StageOCI = (%+v, %v)", res, err)
		}

		// Bomb: tiny compressed zstd layer expands past 4096-byte appDirSizeLimit.
		bombBytes := makeZstdTarBlob(t, map[string][]byte{
			"wrangler.json": []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`),
			"index.js":      bytes.Repeat([]byte("a"), 128<<10),
		})
		if len(bombBytes) >= 4096 {
			t.Fatalf("expected bomb blob < 4096 bytes compressed, got %d", len(bombBytes))
		}
		bombReg := newFakeRegistry()
		bld := bombReg.putBlob(v1.MediaTypeImageLayerZstd, bombBytes)
		bm := mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    bombReg.putBlob(v1.MediaTypeImageConfig, []byte(`{}`)),
			Layers:    []v1.Descriptor{bld},
		})
		bmd := bombReg.putManifest(v1.MediaTypeImageManifest, bm)
		bombSrv := httptest.NewServer(bombReg.handler())
		t.Cleanup(bombSrv.Close)
		bombRef := strings.TrimPrefix(bombSrv.URL, "http://") + "/org/zstd-bomb@" + bmd.Digest.String()
		_, err = StageOCI(t.Context(), OCIOptions{
			WorkerName: "zstd-bomb", AppDir: t.TempDir(), TmpDir: t.TempDir(),
			Reference: bombRef, AppDirSizeLimit: 4096, AllowHTTPRegistry: true,
		})
		if stagercontract.ExitCodeOf(err) != stagercontract.ExitBundleTooLarge {
			t.Fatalf("zstd bomb exit code = %d (err=%v), want %d", stagercontract.ExitCodeOf(err), err, stagercontract.ExitBundleTooLarge)
		}

		// Trailing zstd bomb after valid tiny tar EOF must also be caught by countingStream.
		var tBuf bytes.Buffer
		tzw, err := zstd.NewWriter(&tBuf)
		if err != nil {
			t.Fatal(err)
		}
		ttw := tar.NewWriter(tzw)
		wCfg := []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`)
		_ = ttw.WriteHeader(&tar.Header{Name: "wrangler.json", Mode: 0o644, Size: int64(len(wCfg))})
		_, _ = ttw.Write(wCfg)
		js := []byte(`export default {};`)
		_ = ttw.WriteHeader(&tar.Header{Name: "index.js", Mode: 0o644, Size: int64(len(js))})
		_, _ = ttw.Write(js)
		_ = ttw.Close()
		_, _ = tzw.Write(bytes.Repeat([]byte{0}, 128<<10))
		_ = tzw.Close()
		tReg := newFakeRegistry()
		tld := tReg.putBlob(v1.MediaTypeImageLayerZstd, tBuf.Bytes())
		tm := mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    tReg.putBlob(v1.MediaTypeImageConfig, []byte(`{}`)),
			Layers:    []v1.Descriptor{tld},
		})
		tmd := tReg.putManifest(v1.MediaTypeImageManifest, tm)
		tSrv := httptest.NewServer(tReg.handler())
		t.Cleanup(tSrv.Close)
		tRef := strings.TrimPrefix(tSrv.URL, "http://") + "/org/zstd-trailer@" + tmd.Digest.String()
		_, err = StageOCI(t.Context(), OCIOptions{
			WorkerName: "zstd-trailer", AppDir: t.TempDir(), TmpDir: t.TempDir(),
			Reference: tRef, AppDirSizeLimit: 4096, AllowHTTPRegistry: true,
		})
		if stagercontract.ExitCodeOf(err) != stagercontract.ExitBundleTooLarge {
			t.Fatalf("zstd trailer bomb exit code = %d (err=%v), want %d", stagercontract.ExitCodeOf(err), err, stagercontract.ExitBundleTooLarge)
		}
	})

	t.Run("custom registry CA TLS and cross-origin allowed-bearer-realms", func(t *testing.T) {
		var authHits int
		var regTLS *httptest.Server
		authSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/jwt/auth" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			authHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"realm-tok"}`))
		}))
		t.Cleanup(authSrv.Close)

		reg := newFakeRegistry()
		// Build a valid minimal zstd layer for the TLS + realm pull.
		zLayer := makeZstdTarBlob(t, map[string][]byte{
			"wrangler.json": []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`),
			"index.js":      []byte(`export default {};`),
		})
		zDesc := reg.putBlob(v1.MediaTypeImageLayerZstd, zLayer)
		manifest := mustMarshal(t, v1.Manifest{
			Versioned: ocispec.Versioned{SchemaVersion: 2},
			MediaType: v1.MediaTypeImageManifest,
			Config:    reg.putBlob(v1.MediaTypeImageConfig, []byte(`{}`)),
			Layers:    []v1.Descriptor{zDesc},
		})
		md := reg.putManifest(v1.MediaTypeImageManifest, manifest)
		inner := reg.handler()
		regTLS = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer realm-tok" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/jwt/auth",service="reg",scope="repository:org/tls-app:pull"`, authSrv.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			inner.ServeHTTP(w, r)
		}))
		t.Cleanup(regTLS.Close)

		// Combine both self-signed certs into one PEM bundle.
		var pemBuf bytes.Buffer
		for _, cert := range []*httptest.Server{regTLS, authSrv} {
			if err := pem.Encode(&pemBuf, &pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate().Raw}); err != nil {
				t.Fatal(err)
			}
		}
		caDir := t.TempDir()
		caFile := filepath.Join(caDir, "ca.crt")
		if err := os.WriteFile(caFile, pemBuf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		ref := strings.TrimPrefix(regTLS.URL, "https://") + "/org/tls-app@" + md.Digest.String()

		// Without RegistryCAFile, TLS verification fails closed.
		if _, err := StageOCI(t.Context(), OCIOptions{
			WorkerName: "tls-wk", AppDir: t.TempDir(), TmpDir: t.TempDir(),
			Reference: ref, AppDirSizeLimit: 1 << 20, AllowedBearerRealms: authSrv.URL + "/jwt/auth",
		}); err == nil {
			t.Fatal("expected TLS failure without RegistryCAFile")
		}
		// With RegistryCAFile but without AllowedBearerRealms, cross-origin realm fails closed.
		if _, err := StageOCI(t.Context(), OCIOptions{
			WorkerName: "tls-wk", AppDir: t.TempDir(), TmpDir: t.TempDir(),
			Reference: ref, AppDirSizeLimit: 1 << 20, RegistryCAFile: caFile,
		}); err == nil {
			t.Fatal("expected untrusted cross-origin realm rejection")
		}
		// With both RegistryCAFile and exact AllowedBearerRealms, pull succeeds end to end.
		res, err := StageOCI(t.Context(), OCIOptions{
			WorkerName: "tls-wk", AppDir: t.TempDir(), TmpDir: t.TempDir(),
			Reference: ref, AppDirSizeLimit: 1 << 20, RegistryCAFile: caFile,
			AllowedBearerRealms: authSrv.URL + "/jwt/auth",
		})
		if err != nil || res.Files != 2 || authHits == 0 {
			t.Fatalf("TLS + realm StageOCI = (%+v, %v, authHits=%d)", res, err, authHits)
		}

		// Invalid PEM fails closed with ExitFailed.
		badCA := filepath.Join(t.TempDir(), "ca.crt")
		_ = os.WriteFile(badCA, []byte("not-a-cert"), 0o600)
		if _, err := loadRegistryCAPool(badCA); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("invalid PEM CA err=%v, want ExitFailed", err)
		}

		// registrySystemCertPool error fails closed with ExitFailed.
		origPoolFn := registrySystemCertPool
		registrySystemCertPool = func() (*x509.CertPool, error) { return nil, errors.New("no system pool") }
		_, poolErr := loadRegistryCAPool(caFile)
		registrySystemCertPool = origPoolFn
		if stagercontract.ExitCodeOf(poolErr) != stagercontract.ExitFailed {
			t.Fatalf("SystemCertPool error err=%v, want ExitFailed", poolErr)
		}

		// Non-*http.Transport fails closed when roots != nil.
		origTrFn := newTransportFn
		newTransportFn = func() http.RoundTripper {
			return roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("unused") })
		}
		refParsed, perr := registry.ParseReference(ref)
		if perr != nil {
			t.Fatal(perr)
		}
		pool, lerr := loadRegistryCAPool(caFile)
		if lerr != nil {
			t.Fatal(lerr)
		}
		_, repoErr := newOCIRepositoryWithOptions(refParsed, nil, false, pool, nil)
		newTransportFn = origTrFn
		if stagercontract.ExitCodeOf(repoErr) != stagercontract.ExitFailed {
			t.Fatalf("non-*http.Transport with roots err=%v, want ExitFailed", repoErr)
		}

		// Kubelet ..data layout works; direct ca.crt symlink and symlink parent dir fail closed.
		t.Run("symlinks and kubelet ..data layout", func(t *testing.T) {
			kubeDir := t.TempDir()
			tsDir := filepath.Join(kubeDir, "..2026_01_01")
			if err := os.Mkdir(tsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tsDir, "ca.crt"), pemBuf.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("..2026_01_01", filepath.Join(kubeDir, "..data")); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlinks unavailable on Windows: %v", err)
				}
				t.Fatal(err)
			}
			if _, err := loadRegistryCAPool(filepath.Join(kubeDir, "ca.crt")); err != nil {
				t.Fatalf("kubelet ..data layout rejected: %v", err)
			}
			fileSymDir := t.TempDir()
			symFile := filepath.Join(fileSymDir, "ca.crt")
			if err := os.Symlink(caFile, symFile); err != nil {
				t.Fatal(err)
			}
			if _, err := loadRegistryCAPool(symFile); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
				t.Fatalf("direct ca.crt symlink err=%v, want ExitFailed", err)
			}
			realParent := t.TempDir()
			if err := os.WriteFile(filepath.Join(realParent, "ca.crt"), pemBuf.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			symParent := filepath.Join(t.TempDir(), "symdir")
			if err := os.Symlink(realParent, symParent); err != nil {
				t.Fatal(err)
			}
			if _, err := loadRegistryCAPool(filepath.Join(symParent, "ca.crt")); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
				t.Fatalf("symlink parent dir err=%v, want ExitFailed", err)
			}
			if root, err := openNonSymlinkDirRoot(symParent+"/", "registry-ca"); err == nil {
				_ = root.Close()
				t.Fatal("trailing-slash symlink parent dir bypassed openNonSymlinkDirRoot")
			}
		})
	})
}
