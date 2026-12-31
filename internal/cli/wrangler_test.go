package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stager"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func writeTempFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestBuildCLIOnlyAllowlistParityWithStager(t *testing.T) {
	if len(buildCLIOnlyKeys) != 20 {
		t.Fatalf("expected exactly 20 buildCLIOnlyKeys, got %d", len(buildCLIOnlyKeys))
	}
	for k := range buildCLIOnlyKeys {
		if !stager.IsKnownUnsupportedWranglerKey(k) {
			t.Errorf("buildCLIOnlyKeys entry %q is not in stager.knownUnsupportedWranglerKeys", k)
		}
		if stager.IsAllowedWranglerKey(k) {
			t.Errorf("buildCLIOnlyKeys entry %q must not be in stager.allowedTopLevelKeys", k)
		}
	}
	for _, refused := range []string{"secrets", "jurisdiction", "compatibility_flag", "node_compat", "main_module", "services", "hyperdrive", "ai"} {
		if IsBuildCLIOnlyKey(refused) {
			t.Errorf("refused key %q must never be in buildCLIOnlyKeys", refused)
		}
	}
}

func TestWranglerDiscoveryAmbiguityAndCanaryHygiene(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "wrangler.toml", `name = "app"`)
	writeTempFile(t, dir, "wrangler.json", `{"name":"app"}`)
	if _, _, err := DiscoverWranglerConfig(dir, ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected ambiguity exit 10, got %v", err)
	}

	// Explicit --config disambiguates cleanly.
	if p, f, err := DiscoverWranglerConfig(dir, filepath.Join(dir, "wrangler.toml")); err != nil || f != FormatTOML || !strings.HasSuffix(p, "wrangler.toml") {
		t.Fatalf("explicit config failed: p=%s f=%s err=%v", p, f, err)
	}

	// TOML syntax/duplicate error sanitization (zero canary/key leak).
	const canary = "SUPER_SECRET_CANARY_42"
	d2 := t.TempDir()
	writeTempFile(t, d2, "wrangler.toml", "vars = { "+canary+" = \""+canary+"\" = bad }\n")
	if _, err := LoadWranglerConfig(d2, "", "", ""); err == nil || strings.Contains(err.Error(), canary) || stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected sanitized TOML syntax exit 10, got %v", err)
	}

	d3 := t.TempDir()
	writeTempFile(t, d3, "wrangler.toml", "[vars]\n"+canary+" = \"a\"\n"+canary+" = \"b\"\n")
	if _, err := LoadWranglerConfig(d3, "", "", ""); err == nil || strings.Contains(err.Error(), canary) || stagercontract.ExitCodeOf(err) != stagercontract.ExitBindingNameConflict {
		t.Fatalf("expected sanitized dup vars exit 11, got %v", err)
	}

	d4 := t.TempDir()
	writeTempFile(t, d4, "wrangler.toml", "name = \"a\"\nname = \"b\"\n")
	if _, err := LoadWranglerConfig(d4, "", "", ""); err == nil || stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected dup top-level exit 10, got %v", err)
	}
}

func TestWranglerTOMLCompatDateAndTableNormalization(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "wrangler.toml", `
name = "demo-app"
main = "index.js"
no_bundle = true
compatibility_date = 2026-12-17

[vars]
BIG_ID = 9007199254740993

[[secrets_store_secrets]]
binding = "API_TOKEN"
store_id = "default"
secret_name = "api-token"
`)
	lc, err := LoadWranglerConfig(dir, "", "", "")
	if err != nil {
		t.Fatalf("LoadWranglerConfig: %v", err)
	}
	out := EvaluateConfig(lc, false, false, false)
	if !out.OK || out.CompatibilityDate != "2026-12-17" {
		t.Fatalf("expected OK with date 2026-12-17, got %+v", out)
	}
	if !strings.Contains(string(out.normalizedJSON), `"BIG_ID":9007199254740993`) {
		t.Fatalf("big int precision lost: %s", string(out.normalizedJSON))
	}

	// Non-midnight timestamp rejected with exit 10.
	dBad := t.TempDir()
	writeTempFile(t, dBad, "wrangler.toml", "name = \"a\"\ncompatibility_date = 2026-12-17T12:00:00Z\n")
	if _, err := LoadWranglerConfig(dBad, "", "", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("expected exit 10 for timestamp compatibility_date, got %v", err)
	}
}

func TestWranglerEnvInheritanceAndNameLengthValidation(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "wrangler.toml", `
name = "api"
main = "index.js"
no_bundle = true
compatibility_date = "2026-12-17"
routes = ["api.example.com/*"]

[vars]
TOP_ONLY = "should-not-inherit"

[[kv_namespaces]]
binding = "TOP_KV"
id = "123"

[env.staging]
[env.staging.vars]
STAGE_VAR = "yes"

[env.bare]
`)
	// Missing --env: check exits 10, deploy exits 2.
	lcNoEnv, err := LoadWranglerConfig(dir, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := EvaluateConfig(lcNoEnv, false, false, false); got.OK || got.exitCode != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("check without --env: got ok=%v code=%d, want exit 10", got.OK, got.exitCode)
	}
	if got := EvaluateConfig(lcNoEnv, false, false, true); got.OK || got.exitCode != stagercontract.ExitUsage {
		t.Fatalf("deploy without --env: got ok=%v code=%d, want exit 2", got.OK, got.exitCode)
	}

	// Resolved --env staging: inherits main/compatibility_date/routes, drops top vars/kv_namespaces, derives api-staging.
	lcEnv, err := LoadWranglerConfig(dir, "", "staging", "")
	if err != nil {
		t.Fatalf("LoadWranglerConfig --env staging: %v", err)
	}
	if lcEnv.WorkerName != "api-staging" {
		t.Fatalf("derived name = %q, want api-staging", lcEnv.WorkerName)
	}
	out := EvaluateConfig(lcEnv, false, false, true)
	if !out.OK {
		t.Fatalf("expected staging OK, got errors=%+v", out.Errors)
	}
	raw := string(out.normalizedJSON)
	if strings.Contains(raw, "TOP_ONLY") || strings.Contains(raw, "TOP_KV") || !strings.Contains(raw, "STAGE_VAR") {
		t.Fatalf("env inheritance wrong: %s", raw)
	}
	// Bare environment with NO vars block must NOT inherit top-level vars or kv_namespaces.
	lcBare, err := LoadWranglerConfig(dir, "", "bare", "")
	if err != nil {
		t.Fatalf("LoadWranglerConfig --env bare: %v", err)
	}
	outBare := EvaluateConfig(lcBare, false, false, true)
	if !outBare.OK || strings.Contains(string(outBare.normalizedJSON), "TOP_ONLY") || strings.Contains(string(outBare.normalizedJSON), "TOP_KV") {
		t.Fatalf("bare env leaked top-level non-inheritable bindings: %s errors=%+v", string(outBare.normalizedJSON), outBare.Errors)
	}
	hasRouteWarn := false
	for _, w := range out.Warnings {
		if w.Key == "routes" {
			hasRouteWarn = true
		}
	}
	if !hasRouteWarn {
		t.Fatalf("expected inheritable routes warning, got %+v", out.Warnings)
	}

	// Over-50 derived <name>-<env> hard-fails exit 2 unless --worker-name overrides.
	dLong := t.TempDir()
	writeTempFile(t, dLong, "wrangler.jsonc", `{
		// long name test
		"name": "`+strings.Repeat("a", 45)+`",
		"main": "index.js",
		"no_bundle": true,
		"compatibility_date": "2026-12-17",
		"env": { "production": {}, }
	}`)
	if _, err := LoadWranglerConfig(dLong, "", "production", ""); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("expected exit 2 for >50 derived name, got %v", err)
	}
	if lc, err := LoadWranglerConfig(dLong, "", "production", "short-name"); err != nil || lc.WorkerName != "short-name" {
		t.Fatalf("expected --worker-name override to succeed, got %v %v", lc.WorkerName, err)
	}
}

func TestWranglerBuildKeysStrictVsDeployAndRefusedKeys(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "wrangler.jsonc", `{
		"name": "demo",
		"main": "index.js",
		"no_bundle": true,
		"compatibility_date": "2026-12-17",
		"rules": [{"type": "Text", "globs": ["**/*.txt"]}],
		"minify": true,
		"tsconfig": "tsconfig.json",
		"observability": {"enabled": true},
	}`)
	var stdout, stderr bytes.Buffer
	rc := RunWithDeps(t.Context(), []string{"kworkerd", "check", "--dir", dir, "--json"}, &stdout, &stderr, Dependencies{})
	if rc != 0 {
		t.Fatalf("non-strict check rc=%d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}
	var chk CheckOutput
	if err := json.Unmarshal(stdout.Bytes(), &chk); err != nil || !chk.OK || len(chk.Warnings) < 3 {
		t.Fatalf("unexpected check JSON: err=%v out=%s", err, stdout.String())
	}

	// --strict escalates build/CLI-only & deploy-only warnings to exit 10.
	stdout.Reset()
	stderr.Reset()
	rc = RunWithDeps(t.Context(), []string{"kworkerd", "check", "--dir", dir, "--strict"}, &stdout, &stderr, Dependencies{})
	if rc != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("strict check rc=%d, want 10 (stderr=%s)", rc, stderr.String())
	}

	// Refused keys (secrets, jurisdiction, compatibility_flag, node_compat, main_module, services) always exit 10.
	for _, keySnippet := range []string{
		`"secrets": {"required": ["TOK"]}`,
		`"jurisdiction": "eu"`,
		`"compatibility_flag": "x"`,
		`"node_compat": true`,
		`"main_module": "index.js"`,
		`"services": []`,
	} {
		d := t.TempDir()
		writeTempFile(t, d, "wrangler.json", `{"name":"demo","main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17",`+keySnippet+`}`)
		lc, err := LoadWranglerConfig(d, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if res := EvaluateConfig(lc, false, false, true); res.OK || res.exitCode != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("key %s must be refused in deploy mode with exit 10, got %+v", keySnippet, res)
		}
	}
}
