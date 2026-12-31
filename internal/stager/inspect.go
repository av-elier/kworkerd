package stager

import (
	"fmt"
	"sort"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// deployOnlyWranglerKeys holds the 8 deploy-only keys accepted by
// allowedTopLevelKeys and ignored by workerd with a warning (wrangler.go).
var deployOnlyWranglerKeys = map[string]struct{}{
	"observability":      {},
	"account_id":         {},
	"workers_dev":        {},
	"preview_urls":       {},
	"routes":             {},
	"route":              {},
	"upload_source_maps": {},
	"logpush":            {},
}

// ConfigFinding describes one sanitized validation finding from InspectConfig.
// Key is populated only from closed allowlists (never unknown keys or raw
// values).
type ConfigFinding struct {
	Severity string `json:"severity"` // "error" or "warning"
	Code     int    `json:"code"`     // stagercontract exit code (10/11/2) or 0 for warning
	Key      string `json:"key,omitempty"`
	Message  string `json:"message"`
	Hint     string `json:"hint,omitempty"`
}

// ConfigReport holds the read-only analysis of a wrangler.json/wrangler.jsonc
// byte slice using the exact same validators as ValidateAndNormalizeConfig.
type ConfigReport struct {
	OK                       bool
	WorkerName               string
	CanonicalJSON            []byte
	Config                   map[string]any
	CompatibilityDate        string
	Main                     string
	AssetsDir                string
	NoBundle                 bool
	HasSecretsStore          bool
	AllowedKeys              []string
	DeployOnlyKeys           []string
	UnsupportedKnownKeys     []string
	HasUnknownUnsupportedKey bool
	Findings                 []ConfigFinding
}

// StripJSONC exposes the stager's strict JSONC stripper so callers such as
// cmd/kworkerd share the exact same comment, trailing-comma, UTF-8, and
// nesting-depth semantics as cmd/stager.
func StripJSONC(raw []byte) ([]byte, error) {
	return stripJSONC(raw)
}

// CheckNoDuplicateKeys validates stripped JSON syntax, nesting depth, and
// duplicate keys using the exact same scanner as ValidateAndNormalizeConfig
// (exit 11 for direct children of top-level vars, exit 10 otherwise).
func CheckNoDuplicateKeys(stripped []byte) (dupInVars bool, err error) {
	return checkNoDuplicateKeys(stripped)
}

// IsAllowedWranglerKey reports whether k is in the stager's top-level
// allowlist (19 cluster-supported + 8 deploy-only keys).
func IsAllowedWranglerKey(k string) bool {
	_, ok := allowedTopLevelKeys[k]
	return ok
}

// IsDeployOnlyWranglerKey reports whether k is one of the 8 deploy-only keys
// accepted by the stager and ignored by workerd with a warning.
func IsDeployOnlyWranglerKey(k string) bool {
	_, ok := deployOnlyWranglerKeys[k]
	return ok
}

// IsKnownUnsupportedWranglerKey reports whether k is in the stager's closed
// allowlist of public non-secret unsupported Wrangler top-level keys.
func IsKnownUnsupportedWranglerKey(k string) bool {
	_, ok := knownUnsupportedWranglerKeys[k]
	return ok
}

// InspectConfig validates raw wrangler.json/wrangler.jsonc bytes without
// mutating any file or changing ValidateAndNormalizeConfig semantics. It
// reuses every unexported validator in internal/stager, accumulates all
// independent findings (sorted deterministically), and never echoes unknown
// keys or raw values.
func InspectConfig(raw []byte, opts ConfigOptions) ConfigReport {
	rep := ConfigReport{WorkerName: opts.WorkerName}
	addErr := func(code int, key, msg, hint string) {
		rep.Findings = append(rep.Findings, ConfigFinding{
			Severity: "error",
			Code:     code,
			Key:      key,
			Message:  msg,
			Hint:     hint,
		})
	}
	addWarn := func(key, msg, hint string) {
		rep.Findings = append(rep.Findings, ConfigFinding{
			Severity: "warning",
			Code:     0,
			Key:      key,
			Message:  msg,
			Hint:     hint,
		})
	}

	if !stagercontract.ValidWorkerName(opts.WorkerName) {
		addErr(stagercontract.ExitUsage, "name", "invalid worker name", "use a lowercase RFC 1035 label of at most 50 characters")
		return rep
	}
	stripped, err := stripJSONC(raw)
	if err != nil {
		addErr(stagercontract.ExitCodeOf(err), "", err.Error(), "")
		return rep
	}
	cfg, err := parseWranglerJSON(stripped)
	if err != nil {
		addErr(stagercontract.ExitCodeOf(err), "", err.Error(), "")
		return rep
	}
	if _, err := checkNoDuplicateKeys(stripped); err != nil {
		addErr(stagercontract.ExitCodeOf(err), "", err.Error(), "")
		return rep
	}

	for k := range cfg {
		if _, ok := allowedTopLevelKeys[k]; ok {
			if _, deployOnly := deployOnlyWranglerKeys[k]; deployOnly {
				rep.DeployOnlyKeys = append(rep.DeployOnlyKeys, k)
			} else {
				rep.AllowedKeys = append(rep.AllowedKeys, k)
			}
			continue
		}
		if _, known := knownUnsupportedWranglerKeys[k]; known {
			rep.UnsupportedKnownKeys = append(rep.UnsupportedKnownKeys, k)
		} else {
			rep.HasUnknownUnsupportedKey = true
		}
	}
	sort.Strings(rep.AllowedKeys)
	sort.Strings(rep.DeployOnlyKeys)
	sort.Strings(rep.UnsupportedKnownKeys)

	for _, k := range rep.DeployOnlyKeys {
		addWarn(k, fmt.Sprintf("wrangler.json key %q is deploy-only and ignored by workerd", k), "safe to keep or remove; kworkerd ignores Cloudflare deploy routing/account keys")
	}
	for _, k := range rep.UnsupportedKnownKeys {
		addErr(stagercontract.ExitWranglerJsonInvalid, k, fmt.Sprintf("wrangler.json contains unsupported top-level key %q", k), unsupportedKeyHint(k))
	}
	if rep.HasUnknownUnsupportedKey {
		addErr(stagercontract.ExitWranglerJsonInvalid, "", "wrangler.json contains unsupported top-level key", "remove unrecognized top-level keys (names are hidden to protect secrets)")
	}

	if err := validateTriggers(cfg); err != nil {
		addErr(stagercontract.ExitCodeOf(err), "triggers", err.Error(), "triggers only supports crons with 5-field cron strings")
	}
	if err := validateMainField(cfg, !opts.Inline); err != nil {
		addErr(stagercontract.ExitCodeOf(err), "main", err.Error(), "set main to a relative POSIX path inside the bundle (for example index.js)")
	} else if m, ok := cfg["main"].(string); ok {
		rep.Main = m
	}

	if err := validateAssetsField(cfg, opts.Inline); err != nil {
		addErr(stagercontract.ExitCodeOf(err), "assets", err.Error(), assetsHint(opts.Inline))
	} else if assets, ok := cfg["assets"].(map[string]any); ok {
		if dir, ok := assets["directory"].(string); ok {
			rep.AssetsDir = dir
		}
	}

	if err := validateVarsField(cfg); err != nil {
		addErr(stagercontract.ExitCodeOf(err), "vars", err.Error(), "every vars key must match ^[A-Za-z_][A-Za-z0-9_]*$")
	}

	if rawSecrets, present := cfg["secrets_store_secrets"]; present {
		if slice, ok := rawSecrets.([]any); ok && len(slice) > 0 {
			rep.HasSecretsStore = true
		}
	}

	// Enforce inline vs OCI rules matching ValidateAndNormalizeConfig.
	cfg["name"] = opts.WorkerName
	if opts.Inline {
		cfg["main"] = indexFileName
		rep.Main = indexFileName
		cfg["no_bundle"] = true
		rep.NoBundle = true
		if rawDate, present := cfg["compatibility_date"]; !present {
			cfg["compatibility_date"] = stagercontract.DefaultCompatibilityDate
			rep.CompatibilityDate = stagercontract.DefaultCompatibilityDate
		} else if dateStr, ok := rawDate.(string); !ok || !validCompatibilityDate(dateStr) {
			addErr(stagercontract.ExitWranglerJsonInvalid, "compatibility_date", "wrangler.json compatibility_date is invalid or earlier than supported minimum", fmt.Sprintf("use YYYY-MM-DD >= %s", stagercontract.MinCompatibilityDate))
		} else {
			rep.CompatibilityDate = dateStr
		}
	} else {
		if nb, ok := cfg["no_bundle"].(bool); ok && nb {
			rep.NoBundle = true
		} else {
			addErr(stagercontract.ExitWranglerJsonInvalid, "no_bundle", "wrangler.json must set no_bundle to true", "pre-bundle JS/TS/Wasm locally or in CI and set \"no_bundle\": true")
		}
		rawDate, present := cfg["compatibility_date"]
		if !present {
			addErr(stagercontract.ExitWranglerJsonInvalid, "compatibility_date", "wrangler.json compatibility_date is required", fmt.Sprintf("set compatibility_date to YYYY-MM-DD >= %s", stagercontract.MinCompatibilityDate))
		} else if dateStr, ok := rawDate.(string); !ok || !validCompatibilityDate(dateStr) {
			addErr(stagercontract.ExitWranglerJsonInvalid, "compatibility_date", "wrangler.json compatibility_date is invalid or earlier than supported minimum", fmt.Sprintf("use YYYY-MM-DD >= %s", stagercontract.MinCompatibilityDate))
		} else {
			rep.CompatibilityDate = dateStr
		}
	}

	if rep.HasSecretsStore && rep.CompatibilityDate != "" && rep.CompatibilityDate < stagercontract.MinSecretsStoreCompatibilityDate {
		addErr(stagercontract.ExitWranglerJsonInvalid, "secrets_store_secrets", "wrangler.json secrets_store_secrets requires compatibility_date >= 2024-04-03", "bump compatibility_date to 2024-04-03 or newer")
	}

	hasErr := false
	for _, f := range rep.Findings {
		if f.Severity == "error" {
			hasErr = true
			break
		}
	}
	if !hasErr {
		canonical, encErr := encodeCanonicalJSON(cfg)
		if encErr != nil {
			addErr(stagercontract.ExitWranglerJsonInvalid, "", "failed to encode canonical wrangler.json", "")
			return rep
		}
		rep.CanonicalJSON = canonical
		rep.Config = cfg
		rep.OK = true
	}
	return rep
}

func unsupportedKeyHint(k string) string {
	switch k {
	case "secrets":
		return "move secrets to Worker spec.env.secretsStoreRefs (async Secrets Store) or spec.env.secretRefs (sync vars); never store secrets in wrangler.json, Git, or OCI"
	case "env":
		return "resolve multi-environment blocks before staging using kworkerd check --env <name> or kworkerd deploy --env <name>"
	case "services":
		return "workerd wrangler.json mode does not support Service Bindings (R9); see docs/r9-private-egress-spike.md"
	case "hyperdrive", "ai", "vectorize", "browser", "send_email", "images", "pipelines", "vpc_services", "analytics_engine_datasets", "dispatch_namespaces", "mtls_certificates", "containers", "worker_loaders":
		return "Cloudflare-platform-only binding with no workerd cluster-mode equivalent"
	case "rules", "limits", "dev", "placement", "build", "find_additional_modules", "tsconfig", "minify":
		return "build/CLI-only Wrangler key rejected by workerd itself; remove it (kworkerd deploy strips it automatically)"
	case "jurisdiction":
		return "data-residency setting cannot be silently ignored; remove it only after confirming bucket locality satisfies your compliance requirements"
	case "node_compat", "compatibility_flag", "main_module":
		return "runtime-semantic legacy key; migrate explicitly (for example compatibility_flags: [\"nodejs_compat\"] instead of node_compat)"
	default:
		return "remove this Wrangler key before staging"
	}
}

func assetsHint(inline bool) string {
	if inline {
		return "assets is only supported in OCI bundle mode (not inline Workers)"
	}
	return "set assets.directory to a relative path inside the bundle (for example ./public)"
}
