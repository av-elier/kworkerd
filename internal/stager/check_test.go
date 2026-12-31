package stager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestCheckBundleValidOCI(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default { fetch() { return new Response('ok'); } };\n")
	writeFile(t, dir, "wrangler.json", `{"name":"orig","main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)

	res, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err != nil {
		t.Fatalf("valid OCI bundle rejected: %v", err)
	}
	if res.Files != 2 || res.Bytes <= 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.WorkerName != "my-worker" {
		t.Fatalf("WorkerName = %q, want my-worker", res.WorkerName)
	}
	if res.CompatibilityDate != "2026-01-01" {
		t.Fatalf("CompatibilityDate = %q, want 2026-01-01", res.CompatibilityDate)
	}
}

func TestCheckBundleValidInline(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default { fetch() { return new Response('ok'); } };\n")
	// Inline mode: no wrangler.json needed (defaults to {}), main is rewritten to index.js.
	res, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     true,
	})
	if err != nil {
		t.Fatalf("valid inline bundle rejected: %v", err)
	}
	if res.Files != 1 {
		t.Fatalf("Files = %d, want 1", res.Files)
	}
}

func TestCheckBundleValidWithAssets(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default { fetch() { return new Response('ok'); } };\n")
	if err := os.MkdirAll(filepath.Join(dir, "public"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "public"), "index.html", "<html></html>\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","assets":{"directory":"./public/"}}`)

	res, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err != nil {
		t.Fatalf("valid bundle with assets rejected: %v", err)
	}
	if res.Files != 3 {
		t.Fatalf("Files = %d, want 3", res.Files)
	}
}

func TestCheckBundleReportAllUnsupportedKeys(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","minify":true,"build":"x","dev":{}}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for unsupported keys")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("exit=%d, want 10", got)
	}
	// All three sorted keys must be named.
	msg := err.Error()
	for _, want := range []string{`"build"`, `"dev"`, `"minify"`} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q missing key %s", msg, want)
		}
	}
	if !strings.Contains(msg, "unsupported top-level keys:") {
		t.Fatalf("error %q missing plural form", msg)
	}
}

func TestCheckBundleSingleUnsupportedKeySingular(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","minify":true}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for unsupported key")
	}
	// Single key uses the singular form (same as stage behavior).
	if !strings.Contains(err.Error(), `unsupported top-level key "minify"`) {
		t.Fatalf("error %q missing singular form", err.Error())
	}
}

func TestCheckBundleUnknownKeyHidden(t *testing.T) {
	const canary = "CANARY_SECRET_KEY"
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","`+canary+`":1}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for unknown key")
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("canary leaked: %v", err)
	}
	if err.Error() != "wrangler.json contains unsupported top-level key" {
		t.Fatalf("error = %q, want fixed generic message", err.Error())
	}
}

func TestCheckBundleMixedKnownAndUnknownKeys(t *testing.T) {
	const canary = "CANARY_UNKNOWN"
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","rules":{},"`+canary+`":1}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error")
	}
	// Known key is named, unknown key is hidden.
	if !strings.Contains(err.Error(), `"rules"`) {
		t.Fatalf("known key missing from error: %v", err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("canary leaked: %v", err)
	}
}

func TestCheckBundleSymlinkRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)
	if err := os.Symlink(filepath.Join(dir, "index.js"), filepath.Join(dir, "link.js")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for symlink")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
		t.Fatalf("exit=%d, want 1", got)
	}
}

func TestCheckBundleSymlinkedWranglerRejected(t *testing.T) {
	dir := t.TempDir()
	target := t.TempDir()
	writeFile(t, target, "real.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)
	writeFile(t, dir, "index.js", "export default {};\n")
	if err := os.Symlink(filepath.Join(target, "real.json"), filepath.Join(dir, "wrangler.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for symlinked wrangler.json")
	}
}

func TestCheckBundleBothWranglerFilesRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)
	writeFile(t, dir, "wrangler.jsonc", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for both wrangler files")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("exit=%d, want 10", got)
	}
}

func TestCheckBundleMissingWranglerOCI(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for missing wrangler.json in OCI mode")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("exit=%d, want 10", got)
	}
}

func TestCheckBundleMissingMain(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "wrangler.json", `{"main":"missing.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for missing main")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("exit=%d, want 10", got)
	}
}

func TestCheckBundleInlineRejectsAssets(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"assets":{"directory":"./public"}}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     true,
	})
	if err == nil {
		t.Fatal("expected error for assets in inline mode")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("exit=%d, want 10", got)
	}
}

func TestCheckBundleMissingAssetsDir(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","assets":{"directory":"./nonexistent"}}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for missing assets directory")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("exit=%d, want 10", got)
	}
}

func TestCheckBundleSizeLimitExceeded(t *testing.T) {
	dir := t.TempDir()
	// Create a file larger than the limit.
	big := make([]byte, 1024)
	writeFile(t, dir, "index.js", string(big))
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:             dir,
		WorkerName:      "my-worker",
		Inline:          false,
		AppDirSizeLimit: 100, // smaller than index.js + wrangler.json
	})
	if err == nil {
		t.Fatal("expected error for size limit exceeded")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBundleTooLarge {
		t.Fatalf("exit=%d, want 12", got)
	}
}

func TestCheckBundleInvalidWorkerName(t *testing.T) {
	dir := t.TempDir()
	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "INVALID_NAME",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for invalid worker name")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitUsage {
		t.Fatalf("exit=%d, want 2", got)
	}
}

func TestCheckBundleEmptyDir(t *testing.T) {
	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        "",
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for empty dir")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitUsage {
		t.Fatalf("exit=%d, want 2", got)
	}
}

func TestCheckBundleNegativeSizeLimit(t *testing.T) {
	dir := t.TempDir()
	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:             dir,
		WorkerName:      "my-worker",
		Inline:          false,
		AppDirSizeLimit: -1,
	})
	if err == nil {
		t.Fatal("expected error for negative size limit")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitUsage {
		t.Fatalf("exit=%d, want 2", got)
	}
}

func TestCheckBundleDirSymlinkRejected(t *testing.T) {
	realDir := t.TempDir()
	writeFile(t, realDir, "index.js", "export default {};\n")
	writeFile(t, realDir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        linkDir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for symlinked dir")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
		t.Fatalf("exit=%d, want 1", got)
	}
}

func TestCheckBundleNonexistentDir(t *testing.T) {
	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        filepath.Join(t.TempDir(), "nonexistent"),
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for nonexistent dir")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
		t.Fatalf("exit=%d, want 1", got)
	}
}

func TestCheckBundleVarsBindingNameConflict(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","vars":{"bad-name":"x"}}`)

	_, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for invalid binding name")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBindingNameConflict {
		t.Fatalf("exit=%d, want 11", got)
	}
}

func TestCheckBundleDefaultSizeLimit(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)

	// AppDirSizeLimit = 0 should default to 128 MiB and succeed.
	res, err := CheckBundle(context.Background(), CheckOptions{
		Dir:             dir,
		WorkerName:      "my-worker",
		Inline:          false,
		AppDirSizeLimit: 0,
	})
	if err != nil {
		t.Fatalf("default size limit rejected valid bundle: %v", err)
	}
	if res.Files != 2 {
		t.Fatalf("Files = %d, want 2", res.Files)
	}
}

func TestCheckBundleCanceledContext(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := CheckBundle(ctx, CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err == nil {
		t.Fatal("expected error for canceled context")
	}
	if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
		t.Fatalf("exit=%d, want 1", got)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %q, want check timed out", err.Error())
	}
}

func TestCheckBundleWideDirectoryBatches(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", "export default {};\n")
	writeFile(t, dir, "wrangler.json", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`)
	// More entries than one checkReadDirBatch (1024) but under maxCheckEntries,
	// exercising the bounded multi-batch ReadDir loop.
	for i := 0; i < 1100; i++ {
		writeFile(t, dir, fmt.Sprintf("f%04d.js", i), "x")
	}

	res, err := CheckBundle(context.Background(), CheckOptions{
		Dir:        dir,
		WorkerName: "my-worker",
		Inline:     false,
	})
	if err != nil {
		t.Fatalf("wide bundle rejected: %v", err)
	}
	if res.Files != 1102 {
		t.Fatalf("Files = %d, want 1102", res.Files)
	}
}
