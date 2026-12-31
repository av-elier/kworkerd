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
		`{"main":"index.js","no_bundle":true,"compatibility_date":"2021-11-02"}`,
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

func TestCompatibilityDateFloors(t *testing.T) {
	const secretsEntry = `"secrets_store_secrets":[{"binding":"API_TOKEN","store_id":"default","secret_name":"api-token"}]`
	for _, tc := range []struct {
		name    string
		raw     string
		inline  bool
		wantErr bool
	}{
		// General floor: MinCompatibilityDate = 2021-11-03.
		{"inline min date accepted", `{"compatibility_date":"2021-11-03"}`, true, false},
		{"oci min date accepted", `{"main":"index.js","no_bundle":true,"compatibility_date":"2021-11-03"}`, false, false},
		{"inline below min rejected", `{"compatibility_date":"2021-11-02"}`, true, true},
		{"oci below min rejected", `{"main":"index.js","no_bundle":true,"compatibility_date":"2021-11-02"}`, false, true},
		// 2024-04-02 sits between the general floor and the secrets-store floor.
		{"inline 2024-04-02 no secrets accepted", `{"compatibility_date":"2024-04-02"}`, true, false},
		{"oci 2024-04-02 no secrets accepted", `{"main":"index.js","no_bundle":true,"compatibility_date":"2024-04-02"}`, false, false},
		{"inline 2024-04-02 empty secrets accepted", `{"compatibility_date":"2024-04-02","secrets_store_secrets":[]}`, true, false},
		{"oci 2024-04-02 empty secrets accepted", `{"main":"index.js","no_bundle":true,"compatibility_date":"2024-04-02","secrets_store_secrets":[]}`, false, false},
		{"inline 2024-04-02 non-empty secrets rejected", `{"compatibility_date":"2024-04-02",` + secretsEntry + `}`, true, true},
		{"oci 2024-04-02 non-empty secrets rejected", `{"main":"index.js","no_bundle":true,"compatibility_date":"2024-04-02",` + secretsEntry + `}`, false, true},
		{"inline 2024-04-03 non-empty secrets accepted", `{"compatibility_date":"2024-04-03",` + secretsEntry + `}`, true, false},
		{"oci 2024-04-03 non-empty secrets accepted", `{"main":"index.js","no_bundle":true,"compatibility_date":"2024-04-03",` + secretsEntry + `}`, false, false},
		// Only a non-empty array is gated; other JSON types keep the existing
		// contract and fail inside workerd itself if invalid.
		{"inline 2024-04-02 non-array secrets not gated", `{"compatibility_date":"2024-04-02","secrets_store_secrets":"x"}`, true, false},
		{"inline 2024-04-02 null secrets not gated", `{"compatibility_date":"2024-04-02","secrets_store_secrets":null}`, true, false},
		// Inline mode injects DefaultCompatibilityDate when the date is
		// omitted, which satisfies the secrets-store floor.
		{"inline omitted date with non-empty secrets accepted", `{` + secretsEntry + `}`, true, false},
		// Format checks are unchanged: calendar validity only, no upper bound.
		{"inline month 13 rejected", `{"compatibility_date":"2026-13-01"}`, true, true},
		{"oci month 13 rejected", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-13-01"}`, false, true},
		{"inline future date accepted", `{"compatibility_date":"2027-01-01"}`, true, false},
		{"oci future date accepted", `{"main":"index.js","no_bundle":true,"compatibility_date":"2027-01-01"}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ValidateAndNormalizeConfig([]byte(tc.raw), ConfigOptions{WorkerName: "wk", Inline: tc.inline})
			if tc.wantErr {
				if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
					t.Fatalf("exit=%d err=%v, want 10", got, err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	// The secrets-store floor failure carries one fixed message.
	_, _, err := ValidateAndNormalizeConfig(
		[]byte(`{"compatibility_date":"2024-04-02",`+secretsEntry+`}`),
		ConfigOptions{WorkerName: "wk", Inline: true},
	)
	if err == nil || err.Error() != "wrangler.json secrets_store_secrets requires compatibility_date >= 2024-04-03" {
		t.Fatalf("secrets floor err=%v, want fixed message", err)
	}
}

func TestNormalizeAssetsDirPath(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"public/", "public"},
		{"./public/", "public"},
		{"public/sub/", "public/sub"},
		{"public", "public"},
		{"./public", "public"},
		{"dist/assets", "dist/assets"},
	} {
		got, err := normalizeAssetsDirPath(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("normalizeAssetsDirPath(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"/", "./", "public//", "../dir/", "../public/", `public\`, "", ".", "./.", "a//b/", ".//"} {
		if _, err := normalizeAssetsDirPath(bad); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
			t.Errorf("normalizeAssetsDirPath(%q) should be rejected with 10, err=%v", bad, err)
		}
	}

	// validateBundleRelPath itself stays strict: a trailing slash is still
	// rejected there (main and extract.go tar entries rely on this).
	if _, err := validateBundleRelPath("public/", true, "assets.directory"); stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Errorf("validateBundleRelPath must stay strict about trailing slash, err=%v", err)
	}
	// main keeps strict validation: index.js/ is rejected.
	_, _, err := ValidateAndNormalizeConfig([]byte(`{"main":"index.js/","no_bundle":true,"compatibility_date":"2026-01-01"}`), ConfigOptions{WorkerName: "wk", Inline: false})
	if stagercontract.ExitCodeOf(err) != stagercontract.ExitWranglerJsonInvalid {
		t.Fatalf("main with trailing slash must be rejected, err=%v", err)
	}

	// The normalized directory is written back into the canonical config.
	canonical, cfg, err := ValidateAndNormalizeConfig(
		[]byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","assets":{"directory":"./public/"}}`),
		ConfigOptions{WorkerName: "wk", Inline: false},
	)
	if err != nil {
		t.Fatalf("trailing-slash assets.directory rejected: %v", err)
	}
	assets, ok := cfg["assets"].(map[string]any)
	if !ok || assets["directory"] != "public" {
		t.Fatalf("cfg assets.directory = %v, want public", cfg["assets"])
	}
	if !strings.Contains(string(canonical), `"directory":"public"`) {
		t.Fatalf("canonical wrangler.json not normalized: %s", string(canonical))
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

	// A single trailing slash is normalized before walking.
	for _, dir := range []string{"public/", "./public/", "public/sub/"} {
		if err := ValidateAssetsDir(root, map[string]any{"assets": map[string]any{"directory": dir}}); err != nil {
			t.Fatalf("trailing-slash assets dir %q failed: %v", dir, err)
		}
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

// TestReportAllUnsupportedKeys verifies that ConfigOptions.ReportAllUnsupportedKeys
// switches the rejection message from naming only the lexicographically smallest
// known-unsupported key (stage behavior) to naming ALL sorted known-unsupported
// keys (check behavior), while unknown keys and raw values stay strictly hidden.
func TestReportAllUnsupportedKeys(t *testing.T) {
	const canary = "CANARY_SECRET_VALUE"
	raw := `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","minify":true,"build":{"cmd":"` + canary + `"},"dev":{},"` + canary + `":1}`

	// Default (stage) behavior: only the smallest known key is named.
	_, _, err := ValidateAndNormalizeConfig([]byte(raw), ConfigOptions{WorkerName: "wk", Inline: false})
	if err == nil {
		t.Fatal("expected error")
	}
	if got := err.Error(); got != `wrangler.json contains unsupported top-level key "build"` {
		t.Fatalf("stage-mode err=%q, want only build named", got)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("canary leaked in stage mode: %v", err)
	}

	// ReportAllUnsupportedKeys: all sorted known keys are named, unknown hidden.
	_, _, err = ValidateAndNormalizeConfig([]byte(raw), ConfigOptions{
		WorkerName:               "wk",
		Inline:                   false,
		ReportAllUnsupportedKeys: true,
	})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "unsupported top-level keys:") {
		t.Fatalf("check-mode err=%q, want plural form", msg)
	}
	for _, want := range []string{`"build"`, `"dev"`, `"minify"`} {
		if !strings.Contains(msg, want) {
			t.Fatalf("check-mode err=%q missing %s", msg, want)
		}
	}
	if strings.Contains(msg, canary) {
		t.Fatalf("canary leaked in check mode: %v", err)
	}

	// Single known key with ReportAllUnsupportedKeys uses the singular form.
	_, _, err = ValidateAndNormalizeConfig(
		[]byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","minify":true}`),
		ConfigOptions{WorkerName: "wk", Inline: false, ReportAllUnsupportedKeys: true},
	)
	if err == nil {
		t.Fatal("expected error")
	}
	if got := err.Error(); got != `wrangler.json contains unsupported top-level key "minify"` {
		t.Fatalf("single-key check-mode err=%q, want singular form", got)
	}

	// Unknown-only keys still produce the generic fixed message even in check mode.
	_, _, err = ValidateAndNormalizeConfig(
		[]byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01","`+canary+`":1}`),
		ConfigOptions{WorkerName: "wk", Inline: false, ReportAllUnsupportedKeys: true},
	)
	if err == nil {
		t.Fatal("expected error")
	}
	if got := err.Error(); got != "wrangler.json contains unsupported top-level key" {
		t.Fatalf("unknown-key check-mode err=%q, want generic fixed message", got)
	}
}
