// Package cli implements the kworkerd developer-loop CLI (init, check,
// deploy, status, tail) without touching cluster secrets or duplicating
// internal/stager validation rules.
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/av-elier/kworkerd/internal/stager"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	// maxWranglerFileBytes bounds wrangler config reads (matches stager ceiling).
	maxWranglerFileBytes = 1 << 20 // 1 MiB
	fileTOML             = "wrangler.toml"
	fileJSON             = "wrangler.json"
	fileJSONC            = "wrangler.jsonc"
)

var (
	envNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

	// buildCLIOnlyKeys is the closed 20-key allowlist of Wrangler build/CLI-only
	// keys that `kworkerd deploy` may strip with explicit warnings and `kworkerd
	// check` reports as warnings (escalated to errors under --strict). Owned
	// exclusively by internal/cli (never exported by internal/stager) and
	// parity-tested against stager.IsKnownUnsupportedWranglerKey and
	// !stager.IsAllowedWranglerKey.
	//
	// Deliberately EXCLUDED (always refused with exit 10):
	//   - secrets (must move to spec.env.secretsStoreRefs / secretRefs)
	//   - jurisdiction (data-residency control)
	//   - compatibility_flag, node_compat, main_module (runtime-semantic)
	//   - all unsupported Cloudflare runtime bindings (services, hyperdrive, ai, ...)
	buildCLIOnlyKeys = map[string]struct{}{
		"rules":                   {},
		"limits":                  {},
		"dev":                     {},
		"placement":               {},
		"build":                   {},
		"find_additional_modules": {},
		"tsconfig":                {},
		"minify":                  {},
		"env":                     {},
		"alias":                   {},
		"base_dir":                {},
		"keep_vars":               {},
		"jsx_factory":             {},
		"jsx_fragment":            {},
		"legacy_env":              {},
		"preserve_file_names":     {},
		"zone_id":                 {},
		"define":                  {},
		"workers_dev_domain":      {},
		"custom_domains":          {},
	}

	// inheritableEnvKeys are copied from top-level config into a resolved
	// [env.<name>] config unless explicitly overridden in env.<name>.
	inheritableEnvKeys = map[string]struct{}{
		"$schema":             {},
		"main":                {},
		"compatibility_date":  {},
		"compatibility_flags": {},
		"migrations":          {},
		"exports":             {},
		"triggers":            {},
		"assets":              {},
		"no_bundle":           {},
		"observability":       {},
		"account_id":          {},
		"workers_dev":         {},
		"preview_urls":        {},
		"routes":              {},
		"route":               {},
		"upload_source_maps":  {},
		"logpush":             {},
	}
)

// IsBuildCLIOnlyKey reports whether k is in the CLI's closed 20-key
// build/CLI-only strip allowlist.
func IsBuildCLIOnlyKey(k string) bool {
	_, ok := buildCLIOnlyKeys[k]
	return ok
}

// ConfigFormat identifies the source Wrangler configuration format.
type ConfigFormat string

const (
	FormatTOML  ConfigFormat = "toml"
	FormatJSON  ConfigFormat = "json"
	FormatJSONC ConfigFormat = "jsonc"
)

// LoadedConfig holds the parsed, optionally env-resolved Wrangler config.
type LoadedConfig struct {
	Path       string
	BaseDir    string
	Format     ConfigFormat
	RawMap     map[string]any
	Env        string
	HasEnvMap  bool
	WorkerName string
}

// CheckOutput is the structured result of `kworkerd check` (also serialized
// under --json). Contains zero unknown key names and zero secret values.
type CheckOutput struct {
	OK                bool                   `json:"ok"`
	WorkerName        string                 `json:"workerName"`
	Env               string                 `json:"env,omitempty"`
	ConfigFile        string                 `json:"configFile"`
	CompatibilityDate string                 `json:"compatibilityDate,omitempty"`
	BundleChecked     bool                   `json:"bundleChecked"`
	Files             int                    `json:"files,omitempty"`
	Bytes             int64                  `json:"bytes,omitempty"`
	Warnings          []stager.ConfigFinding `json:"warnings"`
	Errors            []stager.ConfigFinding `json:"errors"`
	exitCode          int
	normalizedJSON    []byte
	resolvedMap       map[string]any
	strippedKeys      []string
}

// DiscoverWranglerConfig locates a single Wrangler config file in dir (or
// validates an explicit configPath), rejecting multiple conflicting files.
func DiscoverWranglerConfig(dir, configPath string) (string, ConfigFormat, error) {
	if configPath != "" {
		clean := filepath.Clean(configPath)
		info, err := os.Lstat(clean)
		if err != nil {
			return "", "", &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "wrangler config file is not accessible"}
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", "", &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "wrangler config file must be a regular non-symlink file"}
		}
		fmtType, err := formatFromFilename(filepath.Base(clean))
		if err != nil {
			return "", "", err
		}
		return clean, fmtType, nil
	}

	root, err := openCleanDirRoot(dir, "dir")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = root.Close() }()

	candidates := []struct {
		name string
		fmt  ConfigFormat
	}{
		{fileTOML, FormatTOML},
		{fileJSON, FormatJSON},
		{fileJSONC, FormatJSONC},
	}
	var found []struct {
		name string
		fmt  ConfigFormat
	}
	for _, c := range candidates {
		info, err := root.Lstat(c.name)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", "", &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to inspect wrangler config file"}
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", "", &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: c.name + " must be a regular non-symlink file"}
		}
		found = append(found, c)
	}
	if len(found) == 0 {
		return "", "", &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "no wrangler.toml, wrangler.json, or wrangler.jsonc found"}
	}
	if len(found) > 1 {
		names := make([]string, len(found))
		for i, f := range found {
			names[i] = f.name
		}
		return "", "", &stagercontract.StagerError{
			Code: stagercontract.ExitWranglerJsonInvalid,
			Msg:  fmt.Sprintf("multiple wrangler config files present (%s); pass --config to select one", strings.Join(names, ", ")),
		}
	}
	return filepath.Join(filepath.Clean(dir), found[0].name), found[0].fmt, nil
}

func formatFromFilename(base string) (ConfigFormat, error) {
	switch strings.ToLower(base) {
	case fileTOML:
		return FormatTOML, nil
	case fileJSON:
		return FormatJSON, nil
	case fileJSONC:
		return FormatJSONC, nil
	default:
		if strings.HasSuffix(strings.ToLower(base), ".toml") {
			return FormatTOML, nil
		}
		if strings.HasSuffix(strings.ToLower(base), ".jsonc") {
			return FormatJSONC, nil
		}
		if strings.HasSuffix(strings.ToLower(base), ".json") {
			return FormatJSON, nil
		}
		return "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "config file must have .toml, .json, or .jsonc extension"}
	}
}

// LoadWranglerConfig reads and parses a Wrangler config file, enforces a 1 MiB
// bounded non-symlink read, sanitizes all parse errors (never leaking secret
// values or raw source lines), resolves optional --env, and normalizes TOML
// midnight dates and array-of-tables into JSON-compatible types.
func LoadWranglerConfig(dir, configPath, envName, workerNameOverride string) (LoadedConfig, error) {
	if envName != "" && !envNamePattern.MatchString(envName) {
		return LoadedConfig{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --env name"}
	}
	cfgPath, cfgFmt, err := DiscoverWranglerConfig(dir, configPath)
	if err != nil {
		return LoadedConfig{}, err
	}
	parent, base := filepath.Split(cfgPath)
	if parent == "" {
		parent = "."
	}
	root, err := openCleanDirRoot(parent, "config directory")
	if err != nil {
		return LoadedConfig{}, err
	}
	defer func() { _ = root.Close() }()

	raw, err := readRegularFileBounded(root, base, maxWranglerFileBytes, base)
	if err != nil {
		return LoadedConfig{}, err
	}

	var parsed map[string]any
	switch cfgFmt {
	case FormatTOML:
		parsed, err = parseTOMLConfig(raw, envName)
	case FormatJSON, FormatJSONC:
		parsed, err = parseJSONCConfig(raw)
	}
	if err != nil {
		return LoadedConfig{}, err
	}

	lc := LoadedConfig{
		Path:    cfgPath,
		BaseDir: filepath.Clean(parent),
		Format:  cfgFmt,
		RawMap:  parsed,
		Env:     envName,
	}
	_, lc.HasEnvMap = parsed["env"]

	if envName != "" {
		resolved, err := resolveEnvBlock(parsed, envName)
		if err != nil {
			return LoadedConfig{}, err
		}
		lc.RawMap = resolved
	}

	if workerNameOverride != "" {
		if !stagercontract.ValidWorkerName(workerNameOverride) {
			return LoadedConfig{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --worker-name (must be lowercase RFC 1035 label <= 50 chars)"}
		}
		lc.WorkerName = workerNameOverride
	} else if rawName, ok := lc.RawMap["name"].(string); ok && rawName != "" {
		if !stagercontract.ValidWorkerName(rawName) {
			if envName != "" {
				return LoadedConfig{}, &stagercontract.StagerError{
					Code: stagercontract.ExitUsage,
					Msg:  "derived worker name (<name>-<env>) is not a valid lowercase RFC 1035 label <= 50 chars; override with --worker-name",
				}
			}
			return LoadedConfig{}, &stagercontract.StagerError{
				Code: stagercontract.ExitUsage,
				Msg:  "wrangler config name is not a valid lowercase RFC 1035 label <= 50 chars; override with --worker-name",
			}
		}
		lc.WorkerName = rawName
	} else if dir != "" {
		if inferred := inferWorkerNameFromDir(dir); inferred != "" {
			lc.WorkerName = inferred
		}
	}
	if lc.WorkerName == "" {
		lc.WorkerName = "worker"
	}
	return lc, nil
}

func parseTOMLConfig(raw []byte, activeEnv string) (map[string]any, error) {
	var decoded map[string]any
	if _, err := toml.Decode(string(raw), &decoded); err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) {
			// Never print pe.LastKey, pe.ErrorWithPosition(), or pe.ErrorWithUsage()
			// because they can leak secret key names or raw source lines.
			if strings.Contains(pe.Message, "has already been defined") {
				if isDirectVarsDupKey(pe.LastKey, activeEnv) {
					return nil, &stagercontract.StagerError{
						Code: stagercontract.ExitBindingNameConflict,
						Msg:  fmt.Sprintf("duplicate binding name in wrangler.toml vars (line %d)", pe.Position.Line),
					}
				}
				return nil, &stagercontract.StagerError{
					Code: stagercontract.ExitWranglerJsonInvalid,
					Msg:  fmt.Sprintf("wrangler.toml contains duplicate key (line %d)", pe.Position.Line),
				}
			}
			return nil, &stagercontract.StagerError{
				Code: stagercontract.ExitWranglerJsonInvalid,
				Msg:  fmt.Sprintf("wrangler.toml is not valid TOML (line %d, col %d)", pe.Position.Line, pe.Position.Col),
			}
		}
		return nil, &stagercontract.StagerError{
			Code: stagercontract.ExitWranglerJsonInvalid,
			Msg:  "wrangler.toml is not valid TOML",
		}
	}
	if decoded == nil {
		decoded = map[string]any{}
	}
	// Convert unquoted midnight TOML dates at compatibility_date (top-level and
	// inside [env.*]) to "YYYY-MM-DD" strings; reject non-midnight timestamps.
	if err := normalizeTOMLCompatDate(decoded); err != nil {
		return nil, err
	}
	if envRaw, ok := decoded["env"].(map[string]any); ok {
		for _, v := range envRaw {
			if sub, ok := v.(map[string]any); ok {
				if err := normalizeTOMLCompatDate(sub); err != nil {
					return nil, err
				}
			}
		}
	}
	// Round-trip through encoding/json so TOML []map[string]any (from [[table]])
	// becomes []any and int64 preserves full precision as json.Number when
	// decoded downstream by internal/stager.
	return jsonRoundTripMap(decoded)
}

func normalizeTOMLCompatDate(m map[string]any) error {
	rawDate, present := m["compatibility_date"]
	if !present {
		return nil
	}
	switch v := rawDate.(type) {
	case string:
		return nil
	case time.Time:
		if v.Hour() != 0 || v.Minute() != 0 || v.Second() != 0 || v.Nanosecond() != 0 {
			return &stagercontract.StagerError{
				Code: stagercontract.ExitWranglerJsonInvalid,
				Msg:  "wrangler.toml compatibility_date must be a YYYY-MM-DD date string",
			}
		}
		m["compatibility_date"] = v.Format("2006-01-02")
		return nil
	default:
		return &stagercontract.StagerError{
			Code: stagercontract.ExitWranglerJsonInvalid,
			Msg:  "wrangler.toml compatibility_date must be a YYYY-MM-DD date string",
		}
	}
}

func isDirectVarsDupKey(lastKey, activeEnv string) bool {
	if strings.HasPrefix(lastKey, "vars.") && strings.Count(lastKey, ".") == 1 {
		return true
	}
	if activeEnv != "" {
		prefix := "env." + activeEnv + ".vars."
		if strings.HasPrefix(lastKey, prefix) && !strings.Contains(strings.TrimPrefix(lastKey, prefix), ".") {
			return true
		}
	}
	return false
}

func parseJSONCConfig(raw []byte) (map[string]any, error) {
	stripped, err := stager.StripJSONC(raw)
	if err != nil {
		return nil, err
	}
	// Check duplicate keys (exit 11 for direct vars children, exit 10 otherwise)
	// before decoding into map[string]any collapses duplicate keys silently.
	if _, err := stager.CheckNoDuplicateKeys(stripped); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(stripped))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "wrangler config is not valid JSON"}
	}
	m, ok := doc.(map[string]any)
	if !ok || m == nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "wrangler config must be a JSON object"}
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "wrangler config contains trailing data"}
	}
	return m, nil
}

func jsonRoundTripMap(in map[string]any) (map[string]any, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(in); err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "failed to normalize wrangler config"}
	}
	dec := json.NewDecoder(&buf)
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "failed to normalize wrangler config"}
	}
	return out, nil
}

func resolveEnvBlock(top map[string]any, envName string) (map[string]any, error) {
	rawEnvs, present := top["env"]
	if !present {
		return nil, &stagercontract.StagerError{
			Code: stagercontract.ExitUsage,
			Msg:  fmt.Sprintf("requested --env %q is not defined in wrangler config", envName),
		}
	}
	envs, ok := rawEnvs.(map[string]any)
	if !ok || envs == nil {
		return nil, &stagercontract.StagerError{
			Code: stagercontract.ExitWranglerJsonInvalid,
			Msg:  "wrangler config env must be an object",
		}
	}
	rawTarget, exists := envs[envName]
	if !exists {
		return nil, &stagercontract.StagerError{
			Code: stagercontract.ExitUsage,
			Msg:  fmt.Sprintf("requested --env %q is not defined in wrangler config", envName),
		}
	}
	target, ok := rawTarget.(map[string]any)
	if !ok || target == nil {
		return nil, &stagercontract.StagerError{
			Code: stagercontract.ExitWranglerJsonInvalid,
			Msg:  fmt.Sprintf("wrangler config env.%s must be an object", envName),
		}
	}

	resolved := map[string]any{}
	// Copy only inheritable keys from the top level.
	for k, v := range top {
		if _, inherit := inheritableEnvKeys[k]; inherit {
			resolved[k] = v
		}
	}
	// Overlay all keys explicitly declared in env.<name> (including non-inheritable
	// bindings and any unsupported keys so InspectConfig still rejects them).
	for k, v := range target {
		resolved[k] = v
	}
	// Default name becomes <top-level-name>-<env> unless overridden inside env.<name>.
	if _, hasEnvName := target["name"]; !hasEnvName {
		if topName, ok := top["name"].(string); ok && topName != "" {
			resolved["name"] = topName + "-" + envName
		}
	}
	return resolved, nil
}

// EvaluateConfig runs the unified check/deploy validation pipeline against lc.
// Build/CLI-only keys are reported as warnings (escalated to exit 10 under
// strict=true) and stripped before calling internal/stager.InspectConfig so
// check and deploy share identical semantics without drift.
// Unresolved top-level "env" (when --env is omitted) returns exit 10 in check
// mode and exit 2 in deploy mode.
func EvaluateConfig(lc LoadedConfig, inline, strict, deployMode bool) CheckOutput {
	out := CheckOutput{
		WorkerName: lc.WorkerName,
		Env:        lc.Env,
		ConfigFile: lc.Path,
		Warnings:   []stager.ConfigFinding{},
		Errors:     []stager.ConfigFinding{},
	}

	// Refuse unresolved top-level env explicitly before stripping build keys.
	if lc.HasEnvMap && lc.Env == "" {
		code := stagercontract.ExitWranglerJsonInvalid
		msg := `wrangler config contains top-level "env"; pass --env <name> to resolve a target environment`
		if deployMode {
			code = stagercontract.ExitUsage
			msg = `wrangler config defines multiple environments ("env"); --env <name> is required to deploy`
		}
		out.Errors = append(out.Errors, stager.ConfigFinding{
			Severity: "error",
			Code:     code,
			Key:      "env",
			Message:  msg,
			Hint:     "re-run with --env <name> matching an [env.<name>] / env.<name> block",
		})
		out.exitCode = code
		return out
	}

	// Partition build/CLI-only keys (never strip secrets, runtime-semantic, or
	// unsupported runtime bindings!).
	cleaned := make(map[string]any, len(lc.RawMap))
	var stripped []string
	for k, v := range lc.RawMap {
		if IsBuildCLIOnlyKey(k) {
			stripped = append(stripped, k)
			continue
		}
		cleaned[k] = v
	}
	sort.Strings(stripped)
	out.strippedKeys = stripped

	for _, k := range stripped {
		hint := "kworkerd deploy strips this build/CLI-only key automatically before staging"
		switch k {
		case "define", "alias":
			hint = "ensure your pre-bundle step (--build-cmd / --auto-build) applies " + k + "; kworkerd deploy strips it from runtime wrangler.json"
		case "tsconfig":
			hint = "kworkerd deploy passes tsconfig to local esbuild under --auto-build and strips it from runtime wrangler.json"
		}
		if strict {
			out.Errors = append(out.Errors, stager.ConfigFinding{
				Severity: "error",
				Code:     stagercontract.ExitWranglerJsonInvalid,
				Key:      k,
				Message:  fmt.Sprintf("wrangler config contains build/CLI-only key %q (rejected in --strict mode)", k),
				Hint:     hint,
			})
		} else {
			out.Warnings = append(out.Warnings, stager.ConfigFinding{
				Severity: "warning",
				Code:     0,
				Key:      k,
				Message:  fmt.Sprintf("wrangler config contains build/CLI-only key %q (ignored/stripped by kworkerd deploy)", k),
				Hint:     hint,
			})
		}
	}

	// For deploy --env, remind users that Wrangler inherits routes/triggers.
	if lc.Env != "" {
		for _, k := range []string{"routes", "route", "triggers"} {
			if _, ok := cleaned[k]; ok {
				out.Warnings = append(out.Warnings, stager.ConfigFinding{
					Severity: "warning",
					Code:     0,
					Key:      k,
					Message:  fmt.Sprintf("key %q is inheritable across Wrangler environments; verify env.%s intends to keep it", k, lc.Env),
				})
			}
		}
	}

	cleanedBytes, err := encodeJSONNoEscape(cleaned)
	if err != nil {
		out.Errors = append(out.Errors, stager.ConfigFinding{
			Severity: "error",
			Code:     stagercontract.ExitWranglerJsonInvalid,
			Message:  "failed to encode normalized wrangler.json",
		})
		out.exitCode = stagercontract.ExitWranglerJsonInvalid
		return out
	}

	// Single source of truth: delegate all runtime/schema validation to internal/stager.
	rep := stager.InspectConfig(cleanedBytes, stager.ConfigOptions{
		WorkerName: lc.WorkerName,
		Inline:     inline,
	})
	out.CompatibilityDate = rep.CompatibilityDate
	for _, f := range rep.Findings {
		if f.Severity == "error" {
			out.Errors = append(out.Errors, f)
		} else if strict && f.Key != "" && stager.IsDeployOnlyWranglerKey(f.Key) {
			f.Severity = "error"
			f.Code = stagercontract.ExitWranglerJsonInvalid
			out.Errors = append(out.Errors, f)
		} else {
			out.Warnings = append(out.Warnings, f)
		}
	}

	if len(out.Errors) > 0 {
		// Deterministic exit-code precedence: 11 > 12 > 10 > 2 > 1.
		code := out.Errors[0].Code
		for _, e := range out.Errors {
			if e.Code == stagercontract.ExitBindingNameConflict {
				code = e.Code
				break
			}
			if e.Code == stagercontract.ExitBundleTooLarge && code != stagercontract.ExitBindingNameConflict {
				code = e.Code
			}
		}
		if code == 0 {
			code = stagercontract.ExitWranglerJsonInvalid
		}
		out.exitCode = code
		return out
	}

	out.OK = true
	out.normalizedJSON = rep.CanonicalJSON
	out.resolvedMap = rep.Config
	return out
}

func encodeJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
