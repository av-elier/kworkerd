package stager

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func setupDirs(t *testing.T) (srcDir, appDir string) {
	t.Helper()
	return t.TempDir(), t.TempDir()
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty dir %s, got %d entries: %v", dir, len(entries), entries)
	}
}

func TestStageInlineDefaultWrangler(t *testing.T) {
	srcDir, appDir := setupDirs(t)
	code := "export default { fetch() { return new Response('hello from kworkerd'); } };\n"
	writeFile(t, srcDir, "index.js", code)

	res, err := StageInline(InlineOptions{
		WorkerName:      "hello",
		AppDir:          appDir,
		SourceDir:       srcDir,
		AppDirSizeLimit: 4096,
	})
	if err != nil {
		t.Fatalf("StageInline: %v", err)
	}
	if res.Files != 2 || res.Bytes <= int64(len(code)) {
		t.Fatalf("unexpected Result: %+v", res)
	}
	// #nosec G304 -- test reads staged index.js from t.TempDir().
	gotCode, err := os.ReadFile(filepath.Join(appDir, "index.js"))
	if err != nil || string(gotCode) != code {
		t.Fatalf("index.js mismatch: %q err=%v", string(gotCode), err)
	}
	// #nosec G304 -- test reads staged wrangler.json from t.TempDir().
	gotCfgBytes, err := os.ReadFile(filepath.Join(appDir, "wrangler.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantCfg := `{"compatibility_date":"` + stagercontract.DefaultCompatibilityDate + `","main":"index.js","name":"hello","no_bundle":true}` + "\n"
	if string(gotCfgBytes) != wantCfg {
		t.Fatalf("wrangler.json = %q, want %q", string(gotCfgBytes), wantCfg)
	}
}

func TestStageInlineOverwritesRequiredFieldsAndPreservesNumber(t *testing.T) {
	srcDir, appDir := setupDirs(t)
	writeFile(t, srcDir, "index.js", "export default {};\n")
	writeFile(t, srcDir, "wrangler.json", `{
		"name": "wrong",
		"main": "wrong.js",
		"no_bundle": false,
		"compatibility_date": "2026-01-01",
		"vars": { "BIG_ID": 9007199254740993 },
		"durable_objects": { "bindings": [{ "name": "COUNTER", "class_name": "Counter" }] }
	}`)

	if _, err := StageInline(InlineOptions{
		WorkerName:      "payments",
		AppDir:          appDir,
		SourceDir:       srcDir,
		AppDirSizeLimit: 4096,
	}); err != nil {
		t.Fatalf("StageInline: %v", err)
	}
	// #nosec G304 -- test reads staged wrangler.json from t.TempDir().
	raw, err := os.ReadFile(filepath.Join(appDir, "wrangler.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"BIG_ID":9007199254740993`) {
		t.Fatalf("large integer lost precision in %s", string(raw))
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["name"] != "payments" || got["main"] != "index.js" || got["no_bundle"] != true || got["compatibility_date"] != "2026-01-01" {
		t.Fatalf("enforced fields wrong: %+v", got)
	}
	if _, ok := got["durable_objects"]; !ok {
		t.Fatalf("durable_objects binding dropped: %+v", got)
	}
}

func TestStageInlineInvalidWranglerAndCompatBounds(t *testing.T) {
	const canary = "CANARY_SUPER_SECRET_VALUE"
	for _, tc := range []struct {
		name    string
		content string
		wantErr int
	}{
		{"syntax error", `{not json ` + canary, stagercontract.ExitWranglerJsonInvalid},
		{"array root", `["` + canary + `"]`, stagercontract.ExitWranglerJsonInvalid},
		{"null root", `null`, stagercontract.ExitWranglerJsonInvalid},
		{"trailing garbage", `{"vars":{"x":"` + canary + `"}} trailing`, stagercontract.ExitWranglerJsonInvalid},
		{"non-string compat date", `{"compatibility_date":20260101}`, stagercontract.ExitWranglerJsonInvalid},
		{"bad calendar date", `{"compatibility_date":"2026-13-01"}`, stagercontract.ExitWranglerJsonInvalid},
		{"below min date", `{"compatibility_date":"2021-11-02"}`, stagercontract.ExitWranglerJsonInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srcDir, appDir := setupDirs(t)
			writeFile(t, srcDir, "index.js", "export default {};\n")
			writeFile(t, srcDir, "wrangler.json", tc.content)

			_, err := StageInline(InlineOptions{
				WorkerName:      "hello",
				AppDir:          appDir,
				SourceDir:       srcDir,
				AppDirSizeLimit: 4096,
			})
			if got := stagercontract.ExitCodeOf(err); got != tc.wantErr {
				t.Fatalf("exit code = %d (err=%v), want %d", got, err, tc.wantErr)
			}
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("canary leaked in error: %v", err)
			}
			assertDirEmpty(t, appDir)
		})
	}

	// MinCompatibilityDate, DefaultCompatibilityDate, and future calendar dates
	// such as 2027-01-01 are accepted by stager format validation only; runtime
	// compatibility (today UTC and server ceiling) is enforced by workerd itself.
	for _, dt := range []string{stagercontract.MinCompatibilityDate, stagercontract.DefaultCompatibilityDate, "2027-01-01"} {
		t.Run("accept format "+dt, func(t *testing.T) {
			srcDir, appDir := setupDirs(t)
			writeFile(t, srcDir, "index.js", "export default {};\n")
			writeFile(t, srcDir, "wrangler.json", `{"compatibility_date":"`+dt+`"}`)
			if _, err := StageInline(InlineOptions{
				WorkerName:      "hello",
				AppDir:          appDir,
				SourceDir:       srcDir,
				AppDirSizeLimit: 4096,
			}); err != nil {
				t.Fatalf("date %s rejected: %v", dt, err)
			}
		})
	}
}

func TestStageInlineSecretsStoreCompatFloor(t *testing.T) {
	const secretsEntry = `"secrets_store_secrets":[{"binding":"API_TOKEN","store_id":"default","secret_name":"api-token"}]`
	for _, tc := range []struct {
		name    string
		content string
		wantErr int
	}{
		{"min date without secrets accepted", `{"compatibility_date":"2021-11-03"}`, 0},
		{"2024-04-02 without secrets accepted", `{"compatibility_date":"2024-04-02"}`, 0},
		{"2024-04-02 with empty secrets accepted", `{"compatibility_date":"2024-04-02","secrets_store_secrets":[]}`, 0},
		{"2024-04-02 with non-empty secrets rejected", `{"compatibility_date":"2024-04-02",` + secretsEntry + `}`, stagercontract.ExitWranglerJsonInvalid},
		{"2024-04-03 with non-empty secrets accepted", `{"compatibility_date":"2024-04-03",` + secretsEntry + `}`, 0},
		{"omitted date with non-empty secrets gets default and is accepted", `{` + secretsEntry + `}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srcDir, appDir := setupDirs(t)
			writeFile(t, srcDir, "index.js", "export default {};\n")
			writeFile(t, srcDir, "wrangler.json", tc.content)

			_, err := StageInline(InlineOptions{
				WorkerName:      "hello",
				AppDir:          appDir,
				SourceDir:       srcDir,
				AppDirSizeLimit: 4096,
			})
			if tc.wantErr == 0 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if got := stagercontract.ExitCodeOf(err); got != tc.wantErr {
				t.Fatalf("exit code = %d (err=%v), want %d", got, err, tc.wantErr)
			}
			if err.Error() != "wrangler.json secrets_store_secrets requires compatibility_date >= 2024-04-03" {
				t.Fatalf("err = %q, want fixed secrets-store floor message", err.Error())
			}
			assertDirEmpty(t, appDir)
		})
	}
}

func TestStageInlineMissingIndexAndInvalidOpts(t *testing.T) {
	srcDir, appDir := setupDirs(t)
	_, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed || err.Error() != "index.js is missing" {
		t.Fatalf("missing index.js exit = %d err=%q, want %d 'index.js is missing'", got, err, stagercontract.ExitFailed)
	}
	assertDirEmpty(t, appDir)

	writeFile(t, srcDir, "index.js", "export default {};\n")
	for _, limit := range []int64{0, -10} {
		_, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: limit})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitUsage {
			t.Fatalf("limit %d exit = %d, want %d", limit, got, stagercontract.ExitUsage)
		}
	}
	_, err = StageInline(InlineOptions{WorkerName: "INVALID_NAME", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitUsage {
		t.Fatalf("invalid worker name exit = %d, want %d", got, stagercontract.ExitUsage)
	}
}

func TestStageInlineSizeLimitExactAndOver(t *testing.T) {
	srcDir, appDir := setupDirs(t)
	code := "export default {};\n"
	writeFile(t, srcDir, "index.js", code)
	expectedWrangler := `{"compatibility_date":"` + stagercontract.DefaultCompatibilityDate + `","main":"index.js","name":"hello","no_bundle":true}` + "\n"
	exact := int64(len(code) + len(expectedWrangler))

	// One byte short -> BundleTooLarge, nothing written.
	_, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: exact - 1})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBundleTooLarge {
		t.Fatalf("over-limit exit = %d (err=%v), want %d", got, err, stagercontract.ExitBundleTooLarge)
	}
	assertDirEmpty(t, appDir)

	// Exact fit -> succeeds.
	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: exact}); err != nil {
		t.Fatalf("exact-limit failed: %v", err)
	}

	// Oversized index.js rejected during bounded read before loading full file.
	srcBig, appBig := setupDirs(t)
	writeFile(t, srcBig, "index.js", strings.Repeat("x", 200))
	_, err = StageInline(InlineOptions{WorkerName: "hello", AppDir: appBig, SourceDir: srcBig, AppDirSizeLimit: 100})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBundleTooLarge {
		t.Fatalf("bounded index.js exit = %d, want %d", got, stagercontract.ExitBundleTooLarge)
	}
	assertDirEmpty(t, appBig)

	// Oversized invalid wrangler.json must fail with ExitBundleTooLarge (12),
	// not ExitWranglerJsonInvalid (10), killing bounded-read mutations.
	srcBigW, appBigW := setupDirs(t)
	writeFile(t, srcBigW, "index.js", "a")
	writeFile(t, srcBigW, "wrangler.json", strings.Repeat("{", 200))
	_, err = StageInline(InlineOptions{WorkerName: "hello", AppDir: appBigW, SourceDir: srcBigW, AppDirSizeLimit: 100})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBundleTooLarge {
		t.Fatalf("bounded wrangler.json exit = %d (err=%v), want %d", got, err, stagercontract.ExitBundleTooLarge)
	}
	assertDirEmpty(t, appBigW)
}

func TestStageInlineRejectsNonRegularSources(t *testing.T) {
	srcDir, appDir := setupDirs(t)
	if err := os.Mkdir(filepath.Join(srcDir, "index.js"), 0o750); err != nil {
		t.Fatal(err)
	}
	_, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("dir index.js exit=%d err=%v, want ExitFailed 'regular file'", got, err)
	}
	assertDirEmpty(t, appDir)

	srcW, appW := setupDirs(t)
	writeFile(t, srcW, "index.js", "export default {};\n")
	if err := os.Mkdir(filepath.Join(srcW, "wrangler.json"), 0o750); err != nil {
		t.Fatal(err)
	}
	_, err = StageInline(InlineOptions{WorkerName: "hello", AppDir: appW, SourceDir: srcW, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("dir wrangler.json exit=%d err=%v, want ExitFailed 'regular file'", got, err)
	}
	assertDirEmpty(t, appW)
}

func TestStageInlineSymlinkPinAndAppDirRejection(t *testing.T) {
	srcDir, appDir := setupDirs(t)
	gen1 := filepath.Join(srcDir, "..gen1")
	if err := os.Mkdir(gen1, 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, gen1, "index.js", "export default { fetch() { return new Response('gen1'); } };\n")
	writeFile(t, gen1, "wrangler.json", `{"compatibility_date":"2026-01-01"}`)

	if err := os.Symlink(filepath.Base(gen1), filepath.Join(srcDir, "..data")); err != nil {
		t.Skipf("symlinks unavailable on this host: %v", err)
	}
	if err := os.Symlink(filepath.Join("..data", "index.js"), filepath.Join(srcDir, "index.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "wrangler.json"), filepath.Join(srcDir, "wrangler.json")); err != nil {
		t.Fatal(err)
	}

	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: 4096}); err != nil {
		t.Fatalf("ConfigMap ..data layout failed: %v", err)
	}
	info, err := os.Lstat(filepath.Join(appDir, "index.js"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("staged index.js must be a regular file: info=%v err=%v", info, err)
	}
	wInfo, err := os.Lstat(filepath.Join(appDir, "wrangler.json"))
	if err != nil || !wInfo.Mode().IsRegular() || wInfo.Mode().Perm() != 0o644 {
		t.Fatalf("staged wrangler.json must be a regular 0644 file: info=%v err=%v", wInfo, err)
	}
	// #nosec G304 -- test reads staged wrangler.json from t.TempDir().
	wRaw, err := os.ReadFile(filepath.Join(appDir, "wrangler.json"))
	if err != nil || !strings.Contains(string(wRaw), `"compatibility_date":"2026-01-01"`) {
		t.Fatalf("staged wrangler.json content mismatch: %q err=%v", string(wRaw), err)
	}

	// ..data escaping SourceDir must fail.
	outside := t.TempDir()
	writeFile(t, outside, "index.js", "export default {};\n")
	escSrc, escApp := setupDirs(t)
	if err := os.Symlink(outside, filepath.Join(escSrc, "..data")); err != nil {
		t.Fatal(err)
	}
	_, err = StageInline(InlineOptions{WorkerName: "hello", AppDir: escApp, SourceDir: escSrc, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("escaping ..data exit=%d err=%v, want %d containing 'escapes'", got, err, stagercontract.ExitFailed)
	}

	// Symlink AppDir must be rejected.
	realApp := t.TempDir()
	linkApp := filepath.Join(t.TempDir(), "app-link")
	if err := os.Symlink(realApp, linkApp); err != nil {
		t.Fatal(err)
	}
	_, err = StageInline(InlineOptions{WorkerName: "hello", AppDir: linkApp, SourceDir: srcDir, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
		t.Fatalf("symlink AppDir exit = %d, want %d", got, stagercontract.ExitFailed)
	}
	assertDirEmpty(t, realApp)
}

func TestStageInlineSecondRenameRollback(t *testing.T) {
	srcDir, appDir := setupDirs(t)
	writeFile(t, srcDir, "index.js", "export default {};\n")

	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	calls := 0
	renameFn = func(root *os.Root, oldName, newName string) error {
		calls++
		if calls == 2 {
			return errors.New("injected second rename failure")
		}
		return orig(root, oldName, newName)
	}

	_, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDir, SourceDir: srcDir, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
		t.Fatalf("second rename failure exit = %d, want %d", got, stagercontract.ExitFailed)
	}
	assertDirEmpty(t, appDir)
}

func TestStageInlineJSONCAmbiguityAndDanglingSymlinks(t *testing.T) {
	// wrangler.jsonc only -> emits canonical wrangler.json (no wrangler.jsonc in appDir).
	srcC, appC := setupDirs(t)
	writeFile(t, srcC, "index.js", "export default {};\n")
	writeFile(t, srcC, "wrangler.jsonc", "{\n  // comment\n  \"compatibility_date\": \"2026-01-01\",\n}\n")
	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appC, SourceDir: srcC, AppDirSizeLimit: 4096}); err != nil {
		t.Fatalf("wrangler.jsonc staging failed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(appC, "wrangler.jsonc")); !os.IsNotExist(err) {
		t.Fatalf("wrangler.jsonc must not be written to appDir, err=%v", err)
	}
	// #nosec G304 -- test reads staged wrangler.json from t.TempDir().
	raw, err := os.ReadFile(filepath.Join(appC, "wrangler.json"))
	if err != nil || !strings.Contains(string(raw), `"compatibility_date":"2026-01-01"`) {
		t.Fatalf("canonical wrangler.json mismatch: %q err=%v", string(raw), err)
	}

	// JSONC inside wrangler.json (inline spec.source.inline.wranglerJson case).
	srcInlineC, appInlineC := setupDirs(t)
	writeFile(t, srcInlineC, "index.js", "export default {};\n")
	writeFile(t, srcInlineC, "wrangler.json", "{\n  /* comment */\n  \"vars\": {\"A\": \"1\",},\n}\n")
	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appInlineC, SourceDir: srcInlineC, AppDirSizeLimit: 4096}); err != nil {
		t.Fatalf("inline JSONC inside wrangler.json failed: %v", err)
	}

	// Both wrangler.json and wrangler.jsonc present -> ExitWranglerJsonInvalid (10).
	srcBoth, appBoth := setupDirs(t)
	writeFile(t, srcBoth, "index.js", "export default {};\n")
	writeFile(t, srcBoth, "wrangler.json", `{}`)
	writeFile(t, srcBoth, "wrangler.jsonc", `{}`)
	_, err = StageInline(InlineOptions{WorkerName: "hello", AppDir: appBoth, SourceDir: srcBoth, AppDirSizeLimit: 4096})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("both wrangler files exit=%d err=%v, want 10", got, err)
	}
	assertDirEmpty(t, appBoth)

	// Oversized wrangler.jsonc -> ExitBundleTooLarge (12).
	srcBigC, appBigC := setupDirs(t)
	writeFile(t, srcBigC, "index.js", "a")
	writeFile(t, srcBigC, "wrangler.jsonc", strings.Repeat("{", 200))
	_, err = StageInline(InlineOptions{WorkerName: "hello", AppDir: appBigC, SourceDir: srcBigC, AppDirSizeLimit: 100})
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBundleTooLarge {
		t.Fatalf("oversized wrangler.jsonc exit=%d err=%v, want 12", got, err)
	}
	assertDirEmpty(t, appBigC)

	// Dangling symlink checks (Linux).
	srcDangJ, appDangJ := setupDirs(t)
	writeFile(t, srcDangJ, "index.js", "export default {};\n")
	if err := os.Symlink("missing.json", filepath.Join(srcDangJ, "wrangler.json")); err != nil {
		t.Skipf("symlinks unavailable on this host: %v", err)
	}
	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDangJ, SourceDir: srcDangJ, AppDirSizeLimit: 4096}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("dangling wrangler.json must fail with ExitFailed, got %v", err)
	}
	assertDirEmpty(t, appDangJ)

	srcDangC, appDangC := setupDirs(t)
	writeFile(t, srcDangC, "index.js", "export default {};\n")
	if err := os.Symlink("missing.jsonc", filepath.Join(srcDangC, "wrangler.jsonc")); err != nil {
		t.Fatal(err)
	}
	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appDangC, SourceDir: srcDangC, AppDirSizeLimit: 4096}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("dangling wrangler.jsonc must fail with ExitFailed, got %v", err)
	}
	assertDirEmpty(t, appDangC)

	srcMix, appMix := setupDirs(t)
	writeFile(t, srcMix, "index.js", "export default {};\n")
	writeFile(t, srcMix, "wrangler.json", `{}`)
	if err := os.Symlink("missing.jsonc", filepath.Join(srcMix, "wrangler.jsonc")); err != nil {
		t.Fatal(err)
	}
	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appMix, SourceDir: srcMix, AppDirSizeLimit: 4096}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("valid wrangler.json + dangling wrangler.jsonc must fail with ExitFailed, got %v", err)
	}
	assertDirEmpty(t, appMix)

	srcMix2, appMix2 := setupDirs(t)
	writeFile(t, srcMix2, "index.js", "export default {};\n")
	writeFile(t, srcMix2, "wrangler.jsonc", `{}`)
	if err := os.Symlink("missing.json", filepath.Join(srcMix2, "wrangler.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := StageInline(InlineOptions{WorkerName: "hello", AppDir: appMix2, SourceDir: srcMix2, AppDirSizeLimit: 4096}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("dangling wrangler.json + valid wrangler.jsonc must fail with ExitFailed, got %v", err)
	}
	assertDirEmpty(t, appMix2)
}
