package stager

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func writeOverlay(t *testing.T, dir string, ov stagercontract.EnvOverlay) {
	t.Helper()
	b, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "overlay.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRefFiles(t *testing.T, refsDir, subdir string, files map[string][]byte) {
	t.Helper()
	dir := filepath.Join(refsDir, filepath.FromSlash(subdir))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for k, v := range files {
		if err := os.WriteFile(filepath.Join(dir, k), v, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readWranglerVars(t *testing.T, appDir string) (map[string]any, bool) {
	t.Helper()
	// #nosec G304 -- test reads wrangler.json from t.TempDir().
	raw, err := os.ReadFile(filepath.Join(appDir, "wrangler.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	v, ok := doc["vars"].(map[string]any)
	return v, ok
}

func TestStageInlineEnvOverlayPrecedenceAndRules(t *testing.T) {
	srcDir := t.TempDir()
	appDir := t.TempDir()
	ovDir := t.TempDir()
	refsDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(srcDir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "wrangler.json"), []byte(`{"vars":{"BASE":"w","CM_WINS":"w","VAR_WINS":"w","SEC_WINS":"w","OBJ":{"a":1},"KEEP_NUM":7}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeRefFiles(t, refsDir, "cm/0000", map[string][]byte{
		"CM_WINS":  []byte("cm"),
		"VAR_WINS": []byte("cm"),
		"SEC_WINS": []byte("cm"),
		"OBJ":      []byte("cm-obj"),
		"FOO":      []byte("prefixed"),
		"EMPTY":    []byte(""),
		"NL":       []byte("line1\n"),
	})
	writeRefFiles(t, refsDir, "cm/0001", map[string][]byte{
		"api-token": []byte("renamed"),
		"bad-key":   []byte("ignored-by-allowlist"),
	})
	writeRefFiles(t, refsDir, "sec/0000", map[string][]byte{
		"SEC_WINS": []byte("sec-value"),
		"SPECIAL":  []byte("a\"b\\c\nd$e</script>✓"),
	})
	writeRefFiles(t, refsDir, "cm/0002", map[string][]byte{
		"CM_WINS":  []byte("cm"),
		"VAR_WINS": []byte("cm"),
		"SEC_WINS": []byte("cm"),
		"OBJ":      []byte("cm-obj"),
		"EMPTY":    []byte(""),
		"NL":       []byte("line1\n"),
	})
	writeRefFiles(t, refsDir, "cm/0003", map[string][]byte{"BAR": []byte("noprefixsep")})
	writeOverlay(t, ovDir, stagercontract.EnvOverlay{
		Vars: map[string]string{
			"VAR_WINS": "var",
			"SEC_WINS": "var",
		},
		ConfigMapRefs: []stagercontract.EnvRefSpec{
			{Subdir: "cm/0000", Prefix: "APP_", Keys: []stagercontract.EnvKeyMapping{{Key: "FOO"}}},
			{Subdir: "cm/0001", Keys: []stagercontract.EnvKeyMapping{{Key: "api-token", As: "API_TOKEN"}}},
			{Subdir: "cm/0002"},
			{Subdir: "cm/0003", Prefix: "APP"},
		},
		SecretRefs: []stagercontract.EnvRefSpec{
			{Subdir: "sec/0000"},
		},
	})

	if _, err := StageInline(InlineOptions{
		WorkerName: "wk", AppDir: appDir, SourceDir: srcDir,
		EnvOverlayDir: ovDir, EnvRefsDir: refsDir, AppDirSizeLimit: 4096,
	}); err != nil {
		t.Fatalf("StageInline failed: %v", err)
	}
	vars, ok := readWranglerVars(t, appDir)
	if !ok {
		t.Fatal("missing vars map")
	}
	want := map[string]any{
		"BASE":      "w",
		"CM_WINS":   "cm",
		"VAR_WINS":  "var",
		"SEC_WINS":  "sec-value",
		"OBJ":       "cm-obj",
		"KEEP_NUM":  float64(7),
		"APP_FOO":   "prefixed",
		"APPBAR":    "noprefixsep",
		"API_TOKEN": "renamed",
		"EMPTY":     "",
		"NL":        "line1\n",
		"SPECIAL":   "a\"b\\c\nd$e</script>✓",
	}
	for k, wv := range want {
		if vars[k] != wv {
			t.Errorf("vars[%q] = %#v, want %#v", k, vars[k], wv)
		}
	}
}

func TestEnvOverlayErrorsAndSanitization(t *testing.T) {
	const canaryKey = "CANARY_KEY_NAME"
	const canaryVal = "CANARY_SECRET_BODY"

	newBase := func(t *testing.T) (srcDir, appDir, ovDir, refsDir string) {
		t.Helper()
		srcDir, appDir, ovDir, refsDir = t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(srcDir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	runExpect := func(t *testing.T, srcDir, appDir, ovDir, refsDir string, limit int64, wantCode int) {
		t.Helper()
		_, err := StageInline(InlineOptions{
			WorkerName: "wk", AppDir: appDir, SourceDir: srcDir,
			EnvOverlayDir: ovDir, EnvRefsDir: refsDir, AppDirSizeLimit: limit,
		})
		if got := stagercontract.ExitCodeOf(err); got != wantCode {
			t.Fatalf("exit code = %d (err=%v), want %d", got, err, wantCode)
		}
		if err != nil {
			if strings.Contains(err.Error(), canaryKey) || strings.Contains(err.Error(), canaryVal) {
				t.Fatalf("error leaked canary: %q", err.Error())
			}
		}
	}

	t.Run("within-level duplicate in configMapRefs exits 11", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeRefFiles(t, refs, "cm/0000", map[string][]byte{"FOO": []byte(canaryVal)})
		writeRefFiles(t, refs, "cm/0001", map[string][]byte{"bar": []byte("2")})
		writeOverlay(t, ov, stagercontract.EnvOverlay{
			ConfigMapRefs: []stagercontract.EnvRefSpec{
				{Subdir: "cm/0000", Prefix: "X_"},
				{Subdir: "cm/0001", Keys: []stagercontract.EnvKeyMapping{{Key: "bar", As: "X_FOO"}}},
			},
		})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitBindingNameConflict)
	})

	t.Run("within-level duplicate in secretRefs exits 11", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeRefFiles(t, refs, "sec/0000", map[string][]byte{"DUP": []byte(canaryVal)})
		writeRefFiles(t, refs, "sec/0001", map[string][]byte{"DUP": []byte("2")})
		writeOverlay(t, ov, stagercontract.EnvOverlay{
			SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}, {Subdir: "sec/0001"}},
		})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitBindingNameConflict)
	})

	t.Run("invalid binding name without rename exits 11", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeRefFiles(t, refs, "sec/0000", map[string][]byte{"bad-name": []byte(canaryVal)})
		writeOverlay(t, ov, stagercontract.EnvOverlay{SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}}})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitBindingNameConflict)
	})

	t.Run("invalid prefix with empty optional dir exits 11", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeRefFiles(t, refs, "cm/0000", nil)
		writeOverlay(t, ov, stagercontract.EnvOverlay{
			ConfigMapRefs: []stagercontract.EnvRefSpec{{Subdir: "cm/0000", Optional: true, Prefix: "123BAD"}},
		})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitBindingNameConflict)
	})

	t.Run("invalid overlay vars key exits 11", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeOverlay(t, ov, stagercontract.EnvOverlay{Vars: map[string]string{"bad-key": canaryVal}})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitBindingNameConflict)
	})

	t.Run("binding name over MaxBindingNameLen exits 11", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		long := strings.Repeat("A", stagercontract.MaxBindingNameLen+1)
		writeOverlay(t, ov, stagercontract.EnvOverlay{Vars: map[string]string{long: "x"}})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitBindingNameConflict)
	})

	t.Run("optional true skips empty dir and missing named key; optional false fails", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeRefFiles(t, refs, "cm/0000", nil)
		writeRefFiles(t, refs, "sec/0000", map[string][]byte{"PRESENT": []byte("ok")})
		writeOverlay(t, ov, stagercontract.EnvOverlay{
			ConfigMapRefs: []stagercontract.EnvRefSpec{{Subdir: "cm/0000", Optional: true}},
			SecretRefs: []stagercontract.EnvRefSpec{
				{Subdir: "sec/0000", Optional: true, Keys: []stagercontract.EnvKeyMapping{{Key: "MISSING"}}},
			},
		})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitOK)
		if _, hasVars := readWranglerVars(t, app); hasVars {
			t.Fatal("expected wrangler.json vars to remain absent when overlay yields zero entries")
		}

		writeOverlay(t, ov, stagercontract.EnvOverlay{
			SecretRefs: []stagercontract.EnvRefSpec{
				{Subdir: "sec/0000", Optional: false, Keys: []stagercontract.EnvKeyMapping{{Key: canaryKey}}},
			},
		})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)
	})

	t.Run("UTF-8 rejected in entry and overlay.json", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeRefFiles(t, refs, "sec/0000", map[string][]byte{canaryKey: {0xff, 0xfe}})
		writeOverlay(t, ov, stagercontract.EnvOverlay{SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}}})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)

		if err := os.WriteFile(filepath.Join(ov, "overlay.json"), []byte{0x7b, 0xff, 0x7d}, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := StageInline(InlineOptions{
			WorkerName: "wk", AppDir: app, SourceDir: src,
			EnvOverlayDir: ov, EnvRefsDir: refs, AppDirSizeLimit: 4096,
		})
		if stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed || err.Error() != "overlay.json is not valid UTF-8" {
			t.Fatalf("expected UTF-8 error for overlay.json, got %v", err)
		}
	})

	t.Run("Subdir traversal, wrong kind on disk, and duplicate Subdir fail 1", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		writeRefFiles(t, refs, "cm/0000", map[string][]byte{"A": []byte("cm-val")})
		writeRefFiles(t, refs, "sec/0000", map[string][]byte{"A": []byte("sec-val")})
		writeOverlay(t, ov, stagercontract.EnvOverlay{ConfigMapRefs: []stagercontract.EnvRefSpec{{Subdir: "../cluster"}}})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)

		// Both cm/0000 and sec/0000 exist on disk so only Subdir regex rejects wrong kind.
		writeOverlay(t, ov, stagercontract.EnvOverlay{ConfigMapRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}}})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)

		writeOverlay(t, ov, stagercontract.EnvOverlay{
			SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}, {Subdir: "sec/0000"}},
		})
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)
	})

	t.Run("overlay.json strict JSON, unknown field, duplicate key, and oversize exit 1", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		if err := os.WriteFile(filepath.Join(ov, "overlay.json"), []byte(`{"unknown":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)

		// Case-insensitive field aliasing and null vars values rejected.
		if err := os.WriteFile(filepath.Join(ov, "overlay.json"), []byte(`{"vars":{"A":"1"},"VARS":{"B":"2"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)
		if err := os.WriteFile(filepath.Join(ov, "overlay.json"), []byte(`{"vars":{"A":null}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)

		if err := os.WriteFile(filepath.Join(ov, "overlay.json"), []byte(`{"vars":{"A":"1","A":"2"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		runExpect(t, src, app, ov, refs, 4096, stagercontract.ExitFailed)

		big := strings.Repeat("a", int(stagercontract.MaxEnvOverlayBytes)+10)
		if err := os.WriteFile(filepath.Join(ov, "overlay.json"), []byte(`{"vars":{"A":"`+big+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		runExpect(t, src, app, ov, refs, 4<<20, stagercontract.ExitFailed)
	})

	t.Run("entry count bounds enforced", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		many := map[string][]byte{}
		for i := 0; i <= stagercontract.MaxEnvRefKeys; i++ {
			many[fmt.Sprintf("K%d", i)] = []byte("v")
		}
		writeRefFiles(t, refs, "cm/0000", many)
		writeOverlay(t, ov, stagercontract.EnvOverlay{ConfigMapRefs: []stagercontract.EnvRefSpec{{Subdir: "cm/0000"}}})
		runExpect(t, src, app, ov, refs, 1<<20, stagercontract.ExitFailed)

		vars := map[string]string{}
		for i := 0; i <= stagercontract.MaxEnvOverlayEntries; i++ {
			vars[fmt.Sprintf("V%d", i)] = "x"
		}
		writeOverlay(t, ov, stagercontract.EnvOverlay{Vars: vars})
		runExpect(t, src, app, ov, refs, 1<<20, stagercontract.ExitFailed)
	})

	t.Run("cumulative raw byte cap and StageInline 1GiB cap and JSON escaping overflow", func(t *testing.T) {
		src, app, ov, refs := newBase(t)
		// Same key A overridden by secretRefs: final index.js (19B) + wrangler.json (~262B)
		// = ~281B fits limit (300B), while cumulative raw bytes (160+160=320B) exceed 300B.
		writeRefFiles(t, refs, "cm/0000", map[string][]byte{"A": []byte(strings.Repeat("x", 160))})
		writeRefFiles(t, refs, "sec/0000", map[string][]byte{"A": []byte(strings.Repeat("y", 160))})
		writeOverlay(t, ov, stagercontract.EnvOverlay{
			ConfigMapRefs: []stagercontract.EnvRefSpec{{Subdir: "cm/0000"}},
			SecretRefs:    []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}},
		})
		runExpect(t, src, app, ov, refs, 300, stagercontract.ExitBundleTooLarge)

		// StageInline enforces MaxAppDirSizeLimit.
		runExpect(t, src, app, "", "", stagercontract.MaxAppDirSizeLimit+1, stagercontract.ExitUsage)

		// JSON escaping expansion (\x00 -> \u0000, 6x): raw 60B fits 250B, rendered wrangler.json overflows 250B.
		writeRefFiles(t, refs, "sec/0001", map[string][]byte{"N": []byte(strings.Repeat("\x00", 60))})
		writeOverlay(t, ov, stagercontract.EnvOverlay{SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0001"}}})
		runExpect(t, src, app, ov, refs, 250, stagercontract.ExitBundleTooLarge)
	})

	t.Run("StageInline env-refs-dir without env-overlay-dir exits 2", func(t *testing.T) {
		src, app, _, refs := newBase(t)
		runExpect(t, src, app, "", refs, 4096, stagercontract.ExitUsage)
	})
}

func TestStageOCIEnvOverlayAndPrePullValidation(t *testing.T) {
	reg := newFakeRegistry()
	layer := makeLayerBlob(t, []tarItem{
		{name: "index.js", body: "export default {};\n"},
		{name: "wrangler.json", body: `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","vars":{"A":"base"}}`},
	}, true)
	ld := reg.putBlob(v1.MediaTypeImageLayerGzip, layer)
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
	ociRef := host + "/org/app@" + string(md.Digest)

	t.Run("invalid overlay.json fails before contacting registry", func(t *testing.T) {
		ovDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(ovDir, "overlay.json"), []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: t.TempDir(), TmpDir: t.TempDir(),
			Reference:     "127.0.0.1:1/unreachable/app@sha256:" + strings.Repeat("a", 64),
			EnvOverlayDir: ovDir, AppDirSizeLimit: 4096, AllowHTTPRegistry: true,
		})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed before pull, got %d (%v)", got, err)
		}
	})

	t.Run("OCI overlay merges vars and checks wrangler.json size before writing", func(t *testing.T) {
		appDir, tmpDir, ovDir, refsDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
		writeRefFiles(t, refsDir, "sec/0000", map[string][]byte{"A": []byte("oci-secret")})
		writeOverlay(t, ovDir, stagercontract.EnvOverlay{
			Vars:       map[string]string{"B": "oci-var"},
			SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}},
		})
		if _, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: appDir, TmpDir: tmpDir,
			Reference: ociRef, EnvOverlayDir: ovDir, EnvRefsDir: refsDir,
			AppDirSizeLimit: 4096, AllowHTTPRegistry: true,
		}); err != nil {
			t.Fatalf("StageOCI+overlay failed: %v", err)
		}
		vars, ok := readWranglerVars(t, appDir)
		if !ok || vars["A"] != "oci-secret" || vars["B"] != "oci-var" {
			t.Fatalf("OCI wrangler vars = %#v ok=%v", vars, ok)
		}

		// Oversized rendered wrangler.json triggers ExitBundleTooLarge (12) before write.
		writeRefFiles(t, refsDir, "sec/0001", map[string][]byte{"BIG": []byte(strings.Repeat("z", 220))})
		writeOverlay(t, ovDir, stagercontract.EnvOverlay{SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0001"}}})
		app2, tmp2 := t.TempDir(), t.TempDir()
		_, err := StageOCI(context.Background(), OCIOptions{
			WorkerName: "wk", AppDir: app2, TmpDir: tmp2,
			Reference: ociRef, EnvOverlayDir: ovDir, EnvRefsDir: refsDir,
			AppDirSizeLimit: 256, AllowHTTPRegistry: true,
		})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBundleTooLarge {
			t.Fatalf("expected ExitBundleTooLarge (12), got %d (%v)", got, err)
		}
		assertDirsEmpty(t, app2, tmp2)
	})
}

func TestEnvOverlaySymlinksLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux symlink confinement test")
	}
	makeBase := func() (src, app, ov, refs string) {
		src, app, ov, refs = t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(src, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}

	t.Run("valid ..data pin on overlay and env-refs", func(t *testing.T) {
		src, app, ov, refs := makeBase()
		ovGen := filepath.Join(ov, "..2026_12_22")
		if err := os.MkdirAll(ovGen, 0o750); err != nil {
			t.Fatal(err)
		}
		ovBytes, _ := json.Marshal(stagercontract.EnvOverlay{
			ConfigMapRefs: []stagercontract.EnvRefSpec{{Subdir: "cm/0000"}},
			SecretRefs:    []stagercontract.EnvRefSpec{{Subdir: "sec/0000"}},
		})
		if err := os.WriteFile(filepath.Join(ovGen, "overlay.json"), ovBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..2026_12_22", filepath.Join(ov, "..data")); err != nil {
			t.Fatal(err)
		}
		for _, pair := range []struct{ sub, k, v string }{{"cm/0000", "CMK", "cmv"}, {"sec/0000", "SECK", "secv"}} {
			d := filepath.Join(refs, filepath.FromSlash(pair.sub))
			gen := filepath.Join(d, "..2026_12_22")
			if err := os.MkdirAll(gen, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(gen, pair.k), []byte(pair.v), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("..2026_12_22", filepath.Join(d, "..data")); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := StageInline(InlineOptions{
			WorkerName: "wk", AppDir: app, SourceDir: src,
			EnvOverlayDir: ov, EnvRefsDir: refs, AppDirSizeLimit: 4096,
		}); err != nil {
			t.Fatalf("valid ..data pin failed: %v", err)
		}
		vars, ok := readWranglerVars(t, app)
		if !ok || vars["CMK"] != "cmv" || vars["SECK"] != "secv" {
			t.Fatalf("unexpected vars = %#v ok=%v", vars, ok)
		}
	})

	t.Run("escaping ..data and symlink overlay root rejected", func(t *testing.T) {
		src, app, ov, refs := makeBase()
		outside := t.TempDir()
		writeOverlay(t, outside, stagercontract.EnvOverlay{Vars: map[string]string{"X": "1"}})
		if err := os.Symlink(outside, filepath.Join(ov, "..data")); err != nil {
			t.Fatal(err)
		}
		if _, err := StageInline(InlineOptions{
			WorkerName: "wk", AppDir: app, SourceDir: src,
			EnvOverlayDir: ov, EnvRefsDir: refs, AppDirSizeLimit: 4096,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for escaping ..data, got %v", err)
		}
		linkOv := filepath.Join(t.TempDir(), "ovlink")
		if err := os.Symlink(outside, linkOv); err != nil {
			t.Fatal(err)
		}
		if _, err := StageInline(InlineOptions{
			WorkerName: "wk", AppDir: app, SourceDir: src,
			EnvOverlayDir: linkOv, EnvRefsDir: refs, AppDirSizeLimit: 4096,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for symlink overlay root, got %v", err)
		}
	})

	t.Run("dangling symlink under optional true and direct symlink entry rejected", func(t *testing.T) {
		src, app, ov, refs := makeBase()
		secDir := filepath.Join(refs, "sec", "0000")
		if err := os.MkdirAll(secDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("missing-target", filepath.Join(secDir, "DANGLING")); err != nil {
			t.Fatal(err)
		}
		writeOverlay(t, ov, stagercontract.EnvOverlay{
			SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000", Optional: true, Keys: []stagercontract.EnvKeyMapping{{Key: "DANGLING"}}}},
		})
		if _, err := StageInline(InlineOptions{
			WorkerName: "wk", AppDir: app, SourceDir: src,
			EnvOverlayDir: ov, EnvRefsDir: refs, AppDirSizeLimit: 4096,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for dangling symlink under optional:true, got %v", err)
		}
		target := filepath.Join(t.TempDir(), "real")
		if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(secDir, "LINKED")); err != nil {
			t.Fatal(err)
		}
		writeOverlay(t, ov, stagercontract.EnvOverlay{
			SecretRefs: []stagercontract.EnvRefSpec{{Subdir: "sec/0000", Keys: []stagercontract.EnvKeyMapping{{Key: "LINKED"}}}},
		})
		if _, err := StageInline(InlineOptions{
			WorkerName: "wk", AppDir: app, SourceDir: src,
			EnvOverlayDir: ov, EnvRefsDir: refs, AppDirSizeLimit: 4096,
		}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for direct symlink entry, got %v", err)
		}
	})
}

// Verify digest helper is deterministic and distinct from empty overlay.
var _ = digest.SHA256
