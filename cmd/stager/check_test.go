package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestRunCheckCLI(t *testing.T) {
	const canary = "CANARY_SECRET_CHECK_VALUE"

	t.Run("valid OCI bundle prints ok line", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wrangler.json"), []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker"})
		if code != stagercontract.ExitOK {
			t.Fatalf("code=%d, want 0; stderr=%q", code, stderr)
		}
		if !strings.Contains(stdout, "ok worker=my-worker") {
			t.Fatalf("stdout=%q, want ok worker=my-worker", stdout)
		}
		if !strings.Contains(stdout, "compatibility_date=2026-01-01") {
			t.Fatalf("stdout=%q, want compatibility_date=2026-01-01", stdout)
		}
		if !strings.HasSuffix(stdout, "\n") {
			t.Fatalf("stdout=%q, want trailing newline", stdout)
		}
	})

	t.Run("valid inline bundle prints ok line", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker", "--inline"})
		if code != stagercontract.ExitOK {
			t.Fatalf("code=%d, want 0; stderr=%q", code, stderr)
		}
		if !strings.Contains(stdout, "ok worker=my-worker") {
			t.Fatalf("stdout=%q, want ok worker=my-worker", stdout)
		}
	})

	t.Run("missing required flags returns ExitUsage", func(t *testing.T) {
		for _, args := range [][]string{
			{"check"},
			{"check", "--dir=" + t.TempDir()},
			{"check", "--worker-name=my-worker"},
			{"check", "--dir=", "--worker-name=my-worker"},
			{"check", "--dir=" + t.TempDir(), "--worker-name="},
		} {
			code, _, stderr := runCheckResult(t, args)
			if code != stagercontract.ExitUsage {
				t.Fatalf("args=%v code=%d, want 2", args, code)
			}
			if !strings.Contains(stderr, "missing or invalid required check flags") {
				t.Fatalf("args=%v stderr=%q", args, stderr)
			}
		}
	})

	t.Run("invalid flags sanitize canary", func(t *testing.T) {
		code, stdout, stderr := runCheckResult(t, []string{"check", "--dir=" + canary, "--worker-name=my-worker", "--app-dir-size-limit=" + canary})
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		combined := stdout + stderr
		if strings.Contains(combined, canary) {
			t.Fatalf("canary leaked: stdout=%q stderr=%q", stdout, stderr)
		}
	})

	t.Run("unexpected positional args returns ExitUsage", func(t *testing.T) {
		code, _, stderr := runCheckResult(t, []string{"check", "--dir=" + t.TempDir(), "--worker-name=my-worker", "extra"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		if !strings.Contains(stderr, "unexpected positional arguments") {
			t.Fatalf("stderr=%q", stderr)
		}
	})

	t.Run("duplicate flags return ExitUsage", func(t *testing.T) {
		dir := t.TempDir()
		code, _, _ := runCheckResult(t, []string{"check", "--dir=" + dir, "--dir=" + dir, "--worker-name=my-worker"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
	})

	t.Run("invalid worker name returns ExitUsage", func(t *testing.T) {
		dir := t.TempDir()
		code, _, stderr := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=INVALID"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		if !strings.Contains(stderr, "invalid worker name") {
			t.Fatalf("stderr=%q", stderr)
		}
	})

	t.Run("wrangler invalid returns exit 10", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wrangler.json"), []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","minify":true,"build":"x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker"})
		if code != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("code=%d, want 10", code)
		}
		// Both keys must be named (ReportAllUnsupportedKeys).
		if !strings.Contains(stderr, `"build"`) || !strings.Contains(stderr, `"minify"`) {
			t.Fatalf("stderr=%q, want both keys named", stderr)
		}
	})

	t.Run("unknown key stays hidden", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wrangler.json"), []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","`+canary+`":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker"})
		if code != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("code=%d, want 10", code)
		}
		combined := stdout + stderr
		if strings.Contains(combined, canary) {
			t.Fatalf("canary leaked: stdout=%q stderr=%q", stdout, stderr)
		}
	})

	t.Run("bundle too large returns exit 12", func(t *testing.T) {
		dir := t.TempDir()
		big := make([]byte, 4096)
		if err := os.WriteFile(filepath.Join(dir, "index.js"), big, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wrangler.json"), []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, _ := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker", "--app-dir-size-limit=100"})
		if code != stagercontract.ExitBundleTooLarge {
			t.Fatalf("code=%d, want 12", code)
		}
	})

	t.Run("explicit zero app-dir-size-limit returns ExitUsage", func(t *testing.T) {
		dir := t.TempDir()
		code, _, stderr := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker", "--app-dir-size-limit=0"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		if !strings.Contains(stderr, "invalid app-dir-size-limit") {
			t.Fatalf("stderr=%q, want invalid app-dir-size-limit", stderr)
		}
	})

	t.Run("explicit negative app-dir-size-limit returns ExitUsage", func(t *testing.T) {
		dir := t.TempDir()
		code, _, stderr := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker", "--app-dir-size-limit=-1"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		if !strings.Contains(stderr, "invalid app-dir-size-limit") {
			t.Fatalf("stderr=%q, want invalid app-dir-size-limit", stderr)
		}
	})

	t.Run("missing dir returns exit 1", func(t *testing.T) {
		code, _, _ := runCheckResult(t, []string{"check", "--dir=" + filepath.Join(t.TempDir(), "nonexistent"), "--worker-name=my-worker"})
		if code != stagercontract.ExitFailed {
			t.Fatalf("code=%d, want 1", code)
		}
	})

	t.Run("binding name conflict returns exit 11", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wrangler.json"), []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","vars":{"bad-name":"x"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, _ := runCheckResult(t, []string{"check", "--dir=" + dir, "--worker-name=my-worker"})
		if code != stagercontract.ExitBindingNameConflict {
			t.Fatalf("code=%d, want 11", code)
		}
	})

	t.Run("help returns ExitUsage with usage line", func(t *testing.T) {
		code, _, stderr := runCheckResult(t, []string{"check", "--help"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		if !strings.Contains(stderr, "usage: stager check") {
			t.Fatalf("stderr=%q, want usage line", stderr)
		}
	})

	t.Run("subcommand routing via run()", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := run([]string{"check", "--dir=" + dir, "--worker-name=my-worker", "--inline"}, &out, &errBuf)
		if code != stagercontract.ExitOK {
			t.Fatalf("code=%d, want 0; stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "ok worker=my-worker") {
			t.Fatalf("stdout=%q", out.String())
		}
	})

	t.Run("unknown subcommand message mentions check", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run([]string{"bogus"}, &out, &errBuf)
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		if !strings.Contains(errBuf.String(), "'stage', 'purge', or 'check'") {
			t.Fatalf("stderr=%q", errBuf.String())
		}
	})

	t.Run("no args message mentions check", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run(nil, &out, &errBuf)
		if code != stagercontract.ExitUsage {
			t.Fatalf("code=%d, want 2", code)
		}
		if !strings.Contains(errBuf.String(), "'stage', 'purge', or 'check'") {
			t.Fatalf("stderr=%q", errBuf.String())
		}
	})
}

// runCheckResult is a test helper that invokes run() and captures stdout/stderr.
func runCheckResult(t *testing.T, args []string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code = run(args, &out, &errBuf)
	return code, out.String(), errBuf.String()
}
