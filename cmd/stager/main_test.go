package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func captureRun(t *testing.T, args []string) (code int, stdout, stderr, procStderr string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	origStderr := os.Stderr
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = wPipe
	code = run(args, &out, &errBuf)
	_ = wPipe.Close()
	os.Stderr = origStderr
	var pErr bytes.Buffer
	_, _ = pErr.ReadFrom(rPipe)
	_ = rPipe.Close()
	return code, out.String(), errBuf.String(), pErr.String()
}

func TestRunCLI(t *testing.T) {
	const canary = "CANARY_SECRET_CLI_VALUE"

	t.Run("bad or missing subcommand returns ExitUsage", func(t *testing.T) {
		for _, args := range [][]string{nil, {"unknown"}} {
			var out, errBuf bytes.Buffer
			if code := run(args, &out, &errBuf); code != stagercontract.ExitUsage {
				t.Fatalf("args=%v code=%d, want %d", args, code, stagercontract.ExitUsage)
			}
			if !strings.Contains(errBuf.String(), "expected subcommand 'stage', 'purge', or 'check'") {
				t.Fatalf("args=%v stderr=%q, want expected subcommand 'stage', 'purge', or 'check'", args, errBuf.String())
			}
		}
	})

	t.Run("help and invalid flags sanitize canary", func(t *testing.T) {
		code, _, errStr, _ := captureRun(t, []string{"stage", "--help"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("--help code=%d, want %d", code, stagercontract.ExitUsage)
		}
		if !strings.Contains(errStr, "--contract=<n>") {
			t.Fatalf("--help usage missing --contract=<n>: %q", errStr)
		}
		// Capture process os.Stderr too because flag.FlagSet writes there
		// unless SetOutput(io.Discard) is called.
		code, outStr, errStr, procStderr := captureRun(t, []string{"stage", "--contract=6", "--app-dir-size-limit=" + canary})
		if code != stagercontract.ExitUsage {
			t.Fatalf("invalid flag code=%d, want %d", code, stagercontract.ExitUsage)
		}
		if !strings.Contains(errStr, "invalid stage flags") {
			t.Fatalf("expected invalid stage flags message, got %q", errStr)
		}
		combined := outStr + errStr + procStderr
		if strings.Contains(combined, canary) {
			t.Fatalf("canary leaked in output: out=%q err=%q procStderr=%q", outStr, errStr, procStderr)
		}
	})

	t.Run("missing required flags returns ExitUsage", func(t *testing.T) {
		code, _, errStr, _ := captureRun(t, []string{"stage", "--contract=6", "--worker-name=hello"})
		if code != stagercontract.ExitUsage {
			t.Fatalf("missing flags code=%d, want %d", code, stagercontract.ExitUsage)
		}
		if !strings.Contains(errStr, "missing or invalid required stage flags") {
			t.Fatalf("expected missing required flags message, got %q", errStr)
		}
	})

	t.Run("contract flag validation and precedence", func(t *testing.T) {
		srcDir := t.TempDir()
		appDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(srcDir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		validTail := []string{
			"--worker-name=hello",
			"--app-dir=" + appDir,
			"--source-dir=" + srcDir,
			"--app-dir-size-limit=4096",
		}
		withValid := func(head ...string) []string {
			out := make([]string, 0, len(head)+len(validTail))
			out = append(out, head...)
			return append(out, validTail...)
		}
		cases := []struct {
			name    string
			args    []string
			want    int
			wantMsg string
			forbid  []string
		}{
			{name: "missing contract", args: withValid("stage"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "canary value", args: withValid("stage", "--contract="+canary), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract, forbid: []string{canary}},
			{name: "zero", args: withValid("stage", "--contract=0"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "negative", args: withValid("stage", "--contract=-1"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "plus sign", args: withValid("stage", "--contract=+1"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "leading zero", args: withValid("stage", "--contract=02"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "hex", args: withValid("stage", "--contract=0x2"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "trailing alpha", args: withValid("stage", "--contract=4a"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "non-ASCII digits", args: withValid("stage", "--contract=٢"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract, forbid: []string{"٢"}},
			{name: "overflow", args: withValid("stage", "--contract=99999999999999999999999"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract, forbid: []string{"99999999999999999999999"}},
			{name: "duplicate same value", args: withValid("stage", "--contract=6", "--contract=6"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "duplicate 6 then 7", args: withValid("stage", "--contract=6", "--contract=7"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "duplicate 7 then 6", args: withValid("stage", "--contract=7", "--contract=6"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "mixed-form duplicate", args: withValid("stage", "--contract=6", "-contract=7"), want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "trailing bare contract", args: []string{"stage", "--worker-name=hello", "--contract"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "mismatch 4 (old controller)", args: withValid("stage", "--contract=4"), want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"4"}},
			{name: "mismatch 5 (old controller)", args: withValid("stage", "--contract=5"), want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"5"}},
			{name: "mismatch 7 (future controller)", args: withValid("stage", "--contract=7"), want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "space-separated mismatch", args: withValid("stage", "--contract", "7"), want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "mismatch before unknown flag with canary", args: []string{"stage", "--contract=999", "--future-flag=" + canary}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{canary, "999"}},
			{name: "mismatch after unknown eq flag", args: []string{"stage", "--future-flag=" + canary, "--contract=999"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{canary, "999"}},
			{name: "mismatch before bare unknown flag", args: []string{"stage", "--contract=7", "--future-flag"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "unknown bare flag stops before contract", args: []string{"stage", "--future-flag", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "bare bool flag advances to mismatch", args: []string{"stage", "--allow-http-registry", "--contract=7"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "oci-ref value flag skips value to mismatch", args: []string{"stage", "--oci-ref", "x", "--contract=7"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "oci-ref value flag consumes --contract=7", args: []string{"stage", "--oci-ref", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "env-overlay-dir value flag skips value to mismatch", args: []string{"stage", "--env-overlay-dir", "x", "--contract=7"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "env-refs-dir value flag consumes --contract=7", args: []string{"stage", "--env-refs-dir", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "registry-ca-file value flag skips value to mismatch", args: []string{"stage", "--registry-ca-file", "/tmp/ca.crt", "--contract=4"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"4"}},
			{name: "registry-ca-file value flag consumes --contract=4", args: []string{"stage", "--registry-ca-file", "--contract=4"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "allowed-bearer-realms value flag skips value to mismatch", args: []string{"stage", "--allowed-bearer-realms", "https://a.example", "--contract=4"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"4"}},
			{name: "allowed-bearer-realms value flag consumes --contract=4", args: []string{"stage", "--allowed-bearer-realms", "--contract=4"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "mismatch before help returns 20", args: []string{"stage", "--contract=7", "--help"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "help before mismatch returns usage", args: []string{"stage", "--help", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: "--contract=<n>"},
			{name: "value-flag consumes --contract=7", args: []string{"stage", "--worker-name", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "space-separated value-flag followed by mismatch", args: []string{"stage", "--worker-name", "hello", "--contract=7"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "single-dash value-flag consumes --contract=6", args: []string{"stage", "-source-dir", "--contract=6"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "single-dash value-flag followed by mismatch", args: []string{"stage", "-source-dir", srcDir, "--contract=7"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "flag value containing --contract=7", args: []string{"stage", "--source-dir=--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "empty flag name --=foo stops before contract", args: []string{"stage", "--=foo", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "triple-dash ---=foo stops before contract", args: []string{"stage", "---=foo", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "bare dash stops before contract", args: []string{"stage", "-", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "unknown eq flag masks later help before mismatch", args: []string{"stage", "--future-flag=x", "--help", "--contract=7"}, want: stagercontract.ExitContractMismatch, wantMsg: msgUnsupportedContract, forbid: []string{"7"}},
			{name: "short -h before mismatch returns usage", args: []string{"stage", "-h", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: "--contract=<n>"},
			{name: "help=1 before mismatch returns usage", args: []string{"stage", "--help=1", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: "--contract=<n>"},
			{name: "help as flag value is not help", args: []string{"stage", "-source-dir", "--help"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "end-of-flags stops before contract", args: []string{"stage", "--", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "positional stops before contract", args: []string{"stage", "pos", "--contract=7"}, want: stagercontract.ExitUsage, wantMsg: msgInvalidContract},
			{name: "valid single-dash contract", args: withValid("stage", "-contract", "6"), want: stagercontract.ExitOK},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				code, outStr, errStr, procStderr := captureRun(t, tc.args)
				if code != tc.want {
					t.Fatalf("args=%v code=%d, want %d (stderr=%q)", tc.args, code, tc.want, errStr)
				}
				if tc.wantMsg != "" && !strings.Contains(errStr, tc.wantMsg) {
					t.Fatalf("args=%v stderr=%q, want substr %q", tc.args, errStr, tc.wantMsg)
				}
				combined := outStr + errStr + procStderr
				for _, f := range tc.forbid {
					if strings.Contains(combined, f) {
						t.Fatalf("args=%v leaked %q in output: out=%q err=%q proc=%q", tc.args, f, outStr, errStr, procStderr)
					}
				}
			})
		}
	})

	t.Run("mode exclusion, duplicate flags, and OCI flag validation", func(t *testing.T) {
		srcDir := t.TempDir()
		appDir := t.TempDir()
		tmpDir := t.TempDir()
		ref := "127.0.0.1:5000/a/b@sha256:" + strings.Repeat("a", 64)
		cases := []struct {
			name string
			args []string
			want int
		}{
			{"neither source-dir nor oci-ref", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096"}, stagercontract.ExitUsage},
			{"both source-dir and oci-ref", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--oci-ref=" + ref, "--tmp-dir=" + tmpDir}, stagercontract.ExitUsage},
			{"empty oci-ref", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=", "--tmp-dir=" + tmpDir}, stagercontract.ExitUsage},
			{"duplicate source-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--source-dir=" + srcDir}, stagercontract.ExitUsage},
			{"duplicate allow-http-registry", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=" + ref, "--tmp-dir=" + tmpDir, "--allow-http-registry=true", "--allow-http-registry=false"}, stagercontract.ExitUsage},
			{"inline rejects allow-http-registry=false", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--allow-http-registry=false"}, stagercontract.ExitUsage},
			{"inline rejects sub-path", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--sub-path=dist"}, stagercontract.ExitUsage},
			{"inline rejects tmp-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--tmp-dir=" + tmpDir}, stagercontract.ExitUsage},
			{"inline rejects registry-ca-file", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--registry-ca-file=/tmp/ca.crt"}, stagercontract.ExitUsage},
			{"inline rejects allowed-bearer-realms", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--allowed-bearer-realms=https://a.example"}, stagercontract.ExitUsage},
			{"OCI rejects empty registry-ca-file", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=" + ref, "--tmp-dir=" + tmpDir, "--registry-ca-file="}, stagercontract.ExitUsage},
			{"OCI rejects empty allowed-bearer-realms", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=" + ref, "--tmp-dir=" + tmpDir, "--allowed-bearer-realms="}, stagercontract.ExitUsage},
			{"OCI missing tmp-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=" + ref}, stagercontract.ExitUsage},
			{"OCI invalid sub-path space exits 2", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=" + ref, "--tmp-dir=" + tmpDir, "--sub-path=a b"}, stagercontract.ExitUsage},
			{"OCI invalid sub-path traversal exits 2", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=" + ref, "--tmp-dir=" + tmpDir, "--sub-path=../evil"}, stagercontract.ExitUsage},
			{"OCI invalid ref with canary sanitized", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--oci-ref=" + canary, "--tmp-dir=" + tmpDir}, stagercontract.ExitUsage},
			{"env-refs-dir without env-overlay-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--env-refs-dir=" + srcDir}, stagercontract.ExitUsage},
			{"empty env-overlay-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--env-overlay-dir="}, stagercontract.ExitUsage},
			{"empty env-refs-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--env-overlay-dir=" + srcDir, "--env-refs-dir="}, stagercontract.ExitUsage},
			{"duplicate env-overlay-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--env-overlay-dir=" + srcDir, "--env-overlay-dir=" + srcDir}, stagercontract.ExitUsage},
			{"duplicate env-refs-dir", []string{"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir, "--app-dir-size-limit=4096", "--source-dir=" + srcDir, "--env-overlay-dir=" + srcDir, "--env-refs-dir=" + srcDir, "--env-refs-dir=" + srcDir}, stagercontract.ExitUsage},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				code, outStr, errStr, procStr := captureRun(t, tc.args)
				if code != tc.want {
					t.Fatalf("code=%d want=%d stderr=%q", code, tc.want, errStr)
				}
				if tc.name == "env-refs-dir without env-overlay-dir" && !strings.Contains(errStr, "invalid env overlay flags") {
					t.Fatalf("expected CLI env overlay flags error, got %q", errStr)
				}
				if strings.Contains(outStr+errStr+procStr, canary) {
					t.Fatalf("canary leaked: %q %q %q", outStr, errStr, procStr)
				}
			})
		}
	})

	t.Run("valid inline, invalid wrangler, oversized, and no canary leak", func(t *testing.T) {
		srcDir := t.TempDir()
		appDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(srcDir, "index.js"), []byte("export default {};\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := run([]string{
			"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir,
			"--source-dir=" + srcDir, "--app-dir-size-limit=4096",
		}, &out, &errBuf)
		if code != stagercontract.ExitOK {
			t.Fatalf("valid inline code=%d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "worker=hello files=2") {
			t.Fatalf("unexpected stdout: %q", out.String())
		}

		// Inline with --env-overlay-dir merges vars into wrangler.json.
		ovDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(ovDir, "overlay.json"), []byte(`{"vars":{"APP_ENV":"prod"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errBuf.Reset()
		code = run([]string{
			"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir,
			"--source-dir=" + srcDir, "--env-overlay-dir=" + ovDir, "--app-dir-size-limit=4096",
		}, &out, &errBuf)
		if code != stagercontract.ExitOK {
			t.Fatalf("inline+overlay code=%d stderr=%q", code, errBuf.String())
		}
		// #nosec G304 -- test reads wrangler.json from t.TempDir().
		rawCfg, err := os.ReadFile(filepath.Join(appDir, "wrangler.json"))
		if err != nil || !strings.Contains(string(rawCfg), `"APP_ENV":"prod"`) {
			t.Fatalf("inline+overlay wrangler.json = %q err=%v", string(rawCfg), err)
		}

		// Invalid wrangler.json with canary -> ExitWranglerJsonInvalid (10).
		if err := os.WriteFile(filepath.Join(srcDir, "wrangler.json"), []byte("{bad "+canary), 0o600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errBuf.Reset()
		code = run([]string{
			"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir,
			"--source-dir=" + srcDir, "--app-dir-size-limit=4096",
		}, &out, &errBuf)
		if code != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("invalid wrangler code=%d, want %d", code, stagercontract.ExitWranglerJsonInvalid)
		}
		if strings.Contains(out.String()+errBuf.String(), canary) {
			t.Fatalf("canary leaked: out=%q err=%q", out.String(), errBuf.String())
		}

		// Invalid vars binding name with canary -> ExitBindingNameConflict (11).
		if err := os.WriteFile(filepath.Join(srcDir, "wrangler.json"), []byte(`{"vars":{"api-token":"`+canary+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errBuf.Reset()
		code = run([]string{
			"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir,
			"--source-dir=" + srcDir, "--app-dir-size-limit=4096",
		}, &out, &errBuf)
		if code != stagercontract.ExitBindingNameConflict {
			t.Fatalf("invalid vars key code=%d, want %d", code, stagercontract.ExitBindingNameConflict)
		}
		if strings.Contains(out.String()+errBuf.String(), canary) {
			t.Fatalf("canary leaked: out=%q err=%q", out.String(), errBuf.String())
		}

		// Oversized -> ExitBundleTooLarge (12).
		if err := os.Remove(filepath.Join(srcDir, "wrangler.json")); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errBuf.Reset()
		code = run([]string{
			"stage", "--contract=6", "--worker-name=hello", "--app-dir=" + appDir,
			"--source-dir=" + srcDir, "--app-dir-size-limit=5",
		}, &out, &errBuf)
		if code != stagercontract.ExitBundleTooLarge {
			t.Fatalf("oversized code=%d, want %d", code, stagercontract.ExitBundleTooLarge)
		}
	})

	t.Run("formatStageError hides non-StagerError text", func(t *testing.T) {
		if got := formatStageError(errors.New(canary)); got != "internal staging error" || strings.Contains(got, canary) {
			t.Fatalf("formatStageError leaked unknown error: %q", got)
		}
		if got := formatStageError(&stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "bad"}); got != "bad" {
			t.Fatalf("formatStageError dropped StagerError msg: %q", got)
		}
	})

	t.Run("duplicate required flags rejected with ExitUsage", func(t *testing.T) {
		for _, dup := range []string{"--worker-name=b", "--app-dir=/other", "--app-dir-size-limit=2048"} {
			var out, errBuf bytes.Buffer
			code := run([]string{
				"stage", "--contract=6", "--worker-name=a", "--app-dir=" + t.TempDir(),
				"--source-dir=" + t.TempDir(), "--app-dir-size-limit=1024", dup,
			}, &out, &errBuf)
			if code != stagercontract.ExitUsage {
				t.Fatalf("dup %s: got code=%d, want %d", dup, code, stagercontract.ExitUsage)
			}
		}
	})
}
