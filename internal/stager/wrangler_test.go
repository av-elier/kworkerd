package stager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestAllowedAndRejectedTopLevelKeys(t *testing.T) {
	const canary = "CANARY_BAD_KEY"
	allAllowed := `{
		"$schema": "https://json.schemastore.org/wrangler.json",
		"name": "orig",
		"main": "index.js",
		"compatibility_date": "2026-01-01",
		"compatibility_flags": ["nodejs_compat"],
		"vars": { "S": "v", "N": 42, "B": true, "O": {"k": 1}, "A": [1, 2], "Z": null },
		"durable_objects": { "bindings": [] },
		"exports": {},
		"migrations": [],
		"kv_namespaces": [],
		"r2_buckets": [],
		"triggers": { "crons": ["*/5 * * * *"] },
		"queues": {},
		"workflows": [],
		"d1_databases": [],
		"secrets_store_secrets": [],
		"ratelimits": [],
		"no_bundle": true,
		"observability": {},
		"account_id": "123",
		"workers_dev": false,
		"preview_urls": false,
		"routes": [],
		"route": "example.com/*",
		"upload_source_maps": false,
		"logpush": false
	}`
	// Inline mode (all 18 non-assets cluster keys + 8 deploy-only keys).
	if _, _, err := ValidateAndNormalizeConfig([]byte(allAllowed), ConfigOptions{WorkerName: "wk", Inline: true}); err != nil {
		t.Fatalf("inline allowed keys rejected: %v", err)
	}
	// OCI mode adds assets.
	ociAllowed := strings.Replace(allAllowed, `"no_bundle": true,`, `"no_bundle": true, "assets": { "directory": "./public" },`, 1)
	if _, _, err := ValidateAndNormalizeConfig([]byte(ociAllowed), ConfigOptions{WorkerName: "wk", Inline: false}); err != nil {
		t.Fatalf("OCI allowed keys rejected: %v", err)
	}

	for _, badKey := range []string{"env", "define", "rules", "ai", "containers", "services", "worker_loaders", "zone_id", "secrets", "VARS", "Assets", "AWS_SECRET_ACCESS_KEY", canary} {
		t.Run("reject "+badKey, func(t *testing.T) {
			raw := `{"` + badKey + `": 1}`
			_, _, err := ValidateAndNormalizeConfig([]byte(raw), ConfigOptions{WorkerName: "wk", Inline: true})
			if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
				t.Fatalf("key %q exit=%d err=%v, want 10", badKey, got, err)
			}
			if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "AWS_SECRET_ACCESS_KEY") {
				t.Fatalf("unknown/secret key leaked: %v", err)
			}
			if _, known := knownUnsupportedWranglerKeys[badKey]; known {
				if !strings.Contains(err.Error(), `"`+badKey+`"`) {
					t.Fatalf("known unsupported key %q missing from err: %v", badKey, err)
				}
			} else if err.Error() != "wrangler.json contains unsupported top-level key" {
				t.Fatalf("unknown key %q err=%q, want fixed generic message", badKey, err.Error())
			}
		})
	}

	// Deterministic selection across multiple known unsupported keys and mixed
	// known + unknown keys (always reports lexicographically smallest known key,
	// never echoing unknown/secret keys).
	for i := 0; i < 20; i++ {
		_, _, err := ValidateAndNormalizeConfig([]byte(`{"services":1,"rules":1}`), ConfigOptions{WorkerName: "wk", Inline: true})
		if err == nil || err.Error() != `wrangler.json contains unsupported top-level key "rules"` {
			t.Fatalf("iteration %d: multi known key err=%v, want rules", i, err)
		}
		_, _, err = ValidateAndNormalizeConfig([]byte(`{"zzz_secret":1,"rules":1}`), ConfigOptions{WorkerName: "wk", Inline: true})
		if err == nil || err.Error() != `wrangler.json contains unsupported top-level key "rules"` || strings.Contains(err.Error(), "zzz_secret") {
			t.Fatalf("iteration %d: mixed known+unknown key err=%v, want rules without zzz_secret", i, err)
		}
	}
}

func TestTriggersValidation(t *testing.T) {
	for _, ok := range []string{
		`{"triggers":{"crons":[]}}`,
		`{"triggers":{"crons":["*/5 * * * *"]}}`,
		`{"triggers":{}}`,
	} {
		if _, _, err := ValidateAndNormalizeConfig([]byte(ok), ConfigOptions{WorkerName: "wk", Inline: true}); err != nil {
			t.Fatalf("valid triggers %s rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{
		`{"triggers":null}`,
		`{"triggers":[]}`,
		`{"triggers":{"extra":1}}`,
		`{"triggers":{"crons":"* * * * *"}}`,
		`{"triggers":{"crons":[123]}}`,
		`{"triggers":{"crons":["not a cron"]}}`,
		`{"triggers":{"crons":[""]}}`,
	} {
		_, _, err := ValidateAndNormalizeConfig([]byte(bad), ConfigOptions{WorkerName: "wk", Inline: true})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("bad triggers %s exit=%d err=%v, want 10", bad, got, err)
		}
	}
}

func TestVarsValidation(t *testing.T) {
	const canary = "CANARY_VAR_VALUE"
	canonical, _, err := ValidateAndNormalizeConfig(
		[]byte(`{"vars":{"FOO":"1","_a1":9007199254740993,"a_B_2":true,"O":{"k":1},"A":[1],"Z":null}}`),
		ConfigOptions{WorkerName: "wk", Inline: true},
	)
	if err != nil {
		t.Fatalf("valid vars rejected: %v", err)
	}
	if !strings.Contains(string(canonical), `"_a1":9007199254740993`) {
		t.Fatalf("json.Number lost precision: %s", string(canonical))
	}
	for _, bad := range []string{`{"vars":null}`, `{"vars":[]}`, `{"vars":"str"}`} {
		_, _, err := ValidateAndNormalizeConfig([]byte(bad), ConfigOptions{WorkerName: "wk", Inline: true})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("non-object vars %s exit=%d, want 10", bad, got)
		}
	}
	for _, badKey := range []string{"api-token", "1ABC", "db.url", "", "a b", "bad-" + canary} {
		_, _, err := ValidateAndNormalizeConfig([]byte(`{"vars":{"`+badKey+`":"`+canary+`"}}`), ConfigOptions{WorkerName: "wk", Inline: true})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBindingNameConflict {
			t.Fatalf("invalid vars key %q exit=%d err=%v, want 11", badKey, got, err)
		}
		if strings.Contains(err.Error(), canary) {
			t.Fatalf("canary leaked: %v", err)
		}
	}
}

func TestPathEscapeMatrixAndAssetsRules(t *testing.T) {
	const canary = "CANARY_PATH"
	badPaths := []string{
		"", ".", "./", "./.",
		"../a.js", "/abs.js", "a/../b.js", `a\b.js`,
		`C:\a.js`, "C:/a.js", "C:a.js", "./C:a.js",
		"//server/share", "a/", "a//b.js",
		"a\x00b", "a\nb", "a\x7fb",
		"%2e%2e/a.js", "a%2fb.js", "a%5cb.js", "a%00b.js",
		"%252e%252e/a.js", "%252f", "%255c", "%2500", "././public",
		"../" + canary,
	}
	for _, p := range badPaths {
		if _, err := validateBundleRelPath(p, false, "main"); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
			t.Errorf("main path %q should be rejected, err=%v", p, err)
		} else if strings.Contains(err.Error(), canary) || !strings.Contains(err.Error(), "in main") {
			t.Errorf("main path error %q must name main and omit canary", err.Error())
		}
		if _, err := validateBundleRelPath(p, true, "assets.directory"); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
			t.Errorf("assets path %q should be rejected, err=%v", p, err)
		} else if strings.Contains(err.Error(), canary) || !strings.Contains(err.Error(), "in assets.directory") {
			t.Errorf("assets path error %q must name assets.directory and omit canary", err.Error())
		}
	}
	for _, ok := range []string{"index.js", "src/worker.js"} {
		if _, err := validateBundleRelPath(ok, false, "main"); err != nil {
			t.Errorf("main path %q rejected: %v", ok, err)
		}
	}
	for _, ok := range []string{"./public", "public", "dist/assets"} {
		if _, err := validateBundleRelPath(ok, true, "assets.directory"); err != nil {
			t.Errorf("assets path %q rejected: %v", ok, err)
		}
	}

	// Inline main escaping path MUST be rejected before inline overwrite!
	_, _, err := ValidateAndNormalizeConfig([]byte(`{"main":"../evil.js"}`), ConfigOptions{WorkerName: "wk", Inline: true})
	if stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("inline escaping main must fail before overwrite: %v", err)
	}
	// Non-string main / non-object assets / non-string assets.directory.
	for _, raw := range []string{`{"main":123}`, `{"assets":null}`, `{"assets":[]}`, `{"assets":{"directory":123}}`} {
		_, _, err := ValidateAndNormalizeConfig([]byte(raw), ConfigOptions{WorkerName: "wk", Inline: false})
		if stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("expected 10 for %s, got %v", raw, err)
		}
	}
	// Inline rejects ALL assets (even valid subdir or ".").
	for _, raw := range []string{`{"assets":{"directory":"./public"}}`, `{"assets":{"directory":"."}}`, `{"assets":{}}`} {
		_, _, err := ValidateAndNormalizeConfig([]byte(raw), ConfigOptions{WorkerName: "wk", Inline: true})
		if stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("inline assets %s must be rejected with 10, got %v", raw, err)
		}
	}
}

func TestOCIConfigValidation(t *testing.T) {
	// Valid OCI config overwrites name.
	raw := `{"name":"bundle-name","main":"src/index.js","no_bundle":true,"compatibility_date":"2026-01-01","assets":{"directory":"./public"}}`
	canonical, _, err := ValidateAndNormalizeConfig([]byte(raw), ConfigOptions{WorkerName: "prod-wk", Inline: false})
	if err != nil {
		t.Fatalf("valid OCI config failed: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(canonical, &got); err != nil {
		t.Fatal(err)
	}
	if got["name"] != "prod-wk" {
		t.Fatalf("OCI name = %v, want prod-wk", got["name"])
	}

	// Future calendar dates like 2027-01-01 pass stager format validation only;
	// runtime date checks belong to --workerd-image (WorkerdCrashLoop on exit 1).
	futureRaw := `{"main":"index.js","no_bundle":true,"compatibility_date":"2027-01-01"}`
	if _, _, err := ValidateAndNormalizeConfig([]byte(futureRaw), ConfigOptions{WorkerName: "wk", Inline: false}); err != nil {
		t.Fatalf("OCI future date format rejected by stager: %v", err)
	}

	// Missing main, missing/false/"true" no_bundle, missing/too-old compat date -> 10.
	for _, bad := range []string{
		`{"no_bundle":true,"compatibility_date":"2026-01-01"}`,
		`{"main":"index.js","compatibility_date":"2026-01-01"}`,
		`{"main":"index.js","no_bundle":false,"compatibility_date":"2026-01-01"}`,
		`{"main":"index.js","no_bundle":"true","compatibility_date":"2026-01-01"}`,
		`{"main":"index.js","no_bundle":true}`,
		`{"main":"index.js","no_bundle":true,"compatibility_date":"2024-04-02"}`,
	} {
		_, _, err := ValidateAndNormalizeConfig([]byte(bad), ConfigOptions{WorkerName: "wk", Inline: false})
		if stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
			t.Fatalf("bad OCI config %s got err=%v, want 10", bad, err)
		}
	}

	// Invalid worker name -> ExitUsage.
	_, _, err = ValidateAndNormalizeConfig([]byte(raw), ConfigOptions{WorkerName: "BAD_NAME", Inline: false})
	if stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("invalid worker name got %v, want ExitUsage", err)
	}
}

func TestValidateAssetsDir(t *testing.T) {
	dir := t.TempDir()
	pub := filepath.Join(dir, "public")
	if err := os.MkdirAll(filepath.Join(pub, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(pub, "sub"), "app.js", "console.log(1);")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	cfg := map[string]any{"assets": map[string]any{"directory": "./public"}}
	if err := ValidateAssetsDir(root, cfg); err != nil {
		t.Fatalf("valid assets dir failed: %v", err)
	}

	// Missing directory -> error.
	if err := ValidateAssetsDir(root, map[string]any{"assets": map[string]any{"directory": "./missing"}}); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("missing assets dir got %v, want 10", err)
	}

	// Regular file instead of dir -> error.
	writeFile(t, dir, "file.txt", "hi")
	if err := ValidateAssetsDir(root, map[string]any{"assets": map[string]any{"directory": "file.txt"}}); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("file as assets dir got %v, want 10", err)
	}

	// Symlink tests (Linux).
	writeFile(t, dir, "wrangler.json", "{}")
	if err := os.Symlink(".", filepath.Join(dir, "publink")); err != nil {
		t.Skipf("symlinks unavailable on this host: %v", err)
	}
	if err := ValidateAssetsDir(root, map[string]any{"assets": map[string]any{"directory": "publink"}}); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("symlinked assets dir publink -> . must fail, got %v", err)
	}
	// Intermediate symlink segment (sublink -> .) must also be rejected.
	if err := os.Symlink(".", filepath.Join(dir, "sublink")); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAssetsDir(root, map[string]any{"assets": map[string]any{"directory": "sublink/public"}}); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("intermediate symlink sublink/public must fail, got %v", err)
	}
	// Internal symlink inside public/ (accepted by Stat, rejected by Lstat).
	alias := filepath.Join(pub, "alias.js")
	if err := os.Symlink(filepath.Join("sub", "app.js"), alias); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAssetsDir(root, cfg); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("internal symlink inside assets dir must fail, got %v", err)
	}
	_ = os.Remove(alias)
	// Dangling symlink inside public/.
	dead := filepath.Join(pub, "dead")
	if err := os.Symlink("nonexistent", dead); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAssetsDir(root, cfg); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("dangling symlink inside assets dir must fail, got %v", err)
	}
	_ = os.Remove(dead)
	// Absolute escaping symlink inside public/.
	abs := filepath.Join(pub, "abs")
	if err := os.Symlink("/etc/hosts", abs); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAssetsDir(root, cfg); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("absolute symlink inside assets dir must fail, got %v", err)
	}
	_ = os.Remove(abs)
	if err := os.Symlink(filepath.Join("..", "wrangler.json"), filepath.Join(pub, "leak.json")); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAssetsDir(root, cfg); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("symlink inside assets dir pointing to ../wrangler.json must fail, got %v", err)
	}
}
