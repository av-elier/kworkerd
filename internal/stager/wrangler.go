package stager

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// ConfigOptions selects inline or OCI validation semantics for
// ValidateAndNormalizeConfig.
type ConfigOptions struct {
	WorkerName string
	Inline     bool
	// ReportAllUnsupportedKeys, when true (CheckBundle), names every sorted
	// known-unsupported top-level key in the rejection message instead of only
	// the lexicographically smallest one. Unknown keys and raw values stay
	// strictly hidden either way (canary-leak invariant).
	ReportAllUnsupportedKeys bool
}

var (
	bindingNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	drivePrefixPattern = regexp.MustCompile(`^[A-Za-z]:`)

	// allowedTopLevelKeys holds the 19 cluster-supported keys from
	// docs/architecture.md §3 plus the 8 deploy-only keys verified on
	// workerd 2026-12-17 in probe-5-2-types.log. "secrets" is deliberately
	// excluded per architecture.md §3.
	allowedTopLevelKeys = map[string]struct{}{
		// Cluster-supported keys (19).
		"$schema":               {},
		"name":                  {},
		"main":                  {},
		"compatibility_date":    {},
		"compatibility_flags":   {},
		"vars":                  {},
		"durable_objects":       {},
		"exports":               {},
		"migrations":            {},
		"kv_namespaces":         {},
		"r2_buckets":            {},
		"triggers":              {},
		"queues":                {},
		"workflows":             {},
		"d1_databases":          {},
		"secrets_store_secrets": {},
		"ratelimits":            {},
		"assets":                {},
		"no_bundle":             {},
		// Deploy-only keys ignored by workerd with a warning (8).
		"observability":      {},
		"account_id":         {},
		"workers_dev":        {},
		"preview_urls":       {},
		"routes":             {},
		"route":              {},
		"upload_source_maps": {},
		"logpush":            {},
	}

	// knownUnsupportedWranglerKeys is a closed allowlist of public non-secret
	// Wrangler/Cloudflare top-level keys that the stager may safely name in
	// stderr when rejecting a config. Unknown or secret-like key names fall
	// back to a generic fixed message so canaries and secrets never leak.
	//
	// Keep this list closed: a live probe on the pinned workerd 2026-12-23
	// image (Block 12.2) confirmed that rules, limits, dev, placement, build,
	// find_additional_modules, tsconfig, and minify ALL fail with rc=1
	// ("unknown field ..."), so none of them may move into
	// allowedTopLevelKeys. The full workerd field list is exactly the
	// allowedTopLevelKeys set plus "secrets" (intentionally excluded).
	knownUnsupportedWranglerKeys = map[string]struct{}{
		"rules":                     {},
		"limits":                    {},
		"dev":                       {},
		"placement":                 {},
		"build":                     {},
		"find_additional_modules":   {},
		"tsconfig":                  {},
		"minify":                    {},
		"env":                       {},
		"define":                    {},
		"ai":                        {},
		"containers":                {},
		"services":                  {},
		"worker_loaders":            {},
		"zone_id":                   {},
		"secrets":                   {},
		"hyperdrive":                {},
		"mtls_certificates":         {},
		"browser":                   {},
		"vectorize":                 {},
		"analytics_engine_datasets": {},
		"dispatch_namespaces":       {},
		"send_email":                {},
		"images":                    {},
		"pipelines":                 {},
		"vpc_services":              {},
		"alias":                     {},
		"base_dir":                  {},
		"keep_vars":                 {},
		"jsx_factory":               {},
		"jsx_fragment":              {},
		"legacy_env":                {},
		"node_compat":               {},
		"preserve_file_names":       {},
		"site":                      {},
		"text_blobs":                {},
		"wasm_modules":              {},
		"data_blobs":                {},
		"tail_consumers":            {},
		"unsafe":                    {},
		"version_metadata":          {},
		"cloudchamber":              {},
		"jurisdiction":              {},
		"compatibility_flag":        {},
		"main_module":               {},
		"workers_dev_domain":        {},
		"custom_domains":            {},
	}

	forbiddenEncodedPathTokens = []string{
		"%2e", "%2f", "%5c", "%00",
		"%252e", "%252f", "%255c", "%2500",
	}
)

// ValidateAndNormalizeConfig strips JSONC, parses strictly, rejects duplicate
// keys (exit 11 for direct children of top-level vars, exit 10 otherwise),
// enforces the top-level allowlist, validates triggers, main, assets, and vars
// binding names, applies inline or OCI field rules (including the
// secrets_store_secrets compatibility-date floor and assets.directory
// trailing-slash normalization), and returns canonical JSON.
// All returned errors are *stagercontract.StagerError carrying fixed messages,
// except unsupported top-level keys in knownUnsupportedWranglerKeys (sorted
// deterministically) and known relative-path field names ("main",
// "assets.directory"). Unknown keys and raw values are never echoed.
func ValidateAndNormalizeConfig(raw []byte, opts ConfigOptions) ([]byte, map[string]any, error) {
	if !stagercontract.ValidWorkerName(opts.WorkerName) {
		return nil, nil, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid worker name"}
	}
	stripped, err := stripJSONC(raw)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := parseWranglerJSON(stripped)
	if err != nil {
		return nil, nil, err
	}
	if _, err := checkNoDuplicateKeys(stripped); err != nil {
		return nil, nil, err
	}
	var knownBad []string
	hasUnknownBad := false
	for k := range cfg {
		if _, ok := allowedTopLevelKeys[k]; ok {
			continue
		}
		if _, known := knownUnsupportedWranglerKeys[k]; known {
			knownBad = append(knownBad, k)
		} else {
			hasUnknownBad = true
		}
	}
	if len(knownBad) > 0 {
		sort.Strings(knownBad)
		if opts.ReportAllUnsupportedKeys {
			if len(knownBad) == 1 {
				return nil, nil, invalidWranglerErr(fmt.Sprintf("wrangler.json contains unsupported top-level key %q", knownBad[0]))
			}
			quoted := make([]string, len(knownBad))
			for i, k := range knownBad {
				quoted[i] = fmt.Sprintf("%q", k)
			}
			return nil, nil, invalidWranglerErr(fmt.Sprintf("wrangler.json contains unsupported top-level keys: %s", strings.Join(quoted, ", ")))
		}
		return nil, nil, invalidWranglerErr(fmt.Sprintf("wrangler.json contains unsupported top-level key %q", knownBad[0]))
	}
	if hasUnknownBad {
		return nil, nil, invalidWranglerErr("wrangler.json contains unsupported top-level key")
	}
	if err := validateTriggers(cfg); err != nil {
		return nil, nil, err
	}
	if err := validateMainField(cfg, !opts.Inline); err != nil {
		return nil, nil, err
	}
	if err := validateAssetsField(cfg, opts.Inline); err != nil {
		return nil, nil, err
	}
	if err := validateVarsField(cfg); err != nil {
		return nil, nil, err
	}

	cfg["name"] = opts.WorkerName
	if opts.Inline {
		cfg["main"] = indexFileName
		cfg["no_bundle"] = true
		if rawDate, present := cfg["compatibility_date"]; !present {
			cfg["compatibility_date"] = stagercontract.DefaultCompatibilityDate
		} else if dateStr, ok := rawDate.(string); !ok || !validCompatibilityDate(dateStr) {
			return nil, nil, invalidWranglerErr("wrangler.json compatibility_date is invalid or earlier than supported minimum")
		}
	} else {
		nb, ok := cfg["no_bundle"].(bool)
		if !ok || !nb {
			return nil, nil, invalidWranglerErr("wrangler.json must set no_bundle to true")
		}
		rawDate, present := cfg["compatibility_date"]
		if !present {
			return nil, nil, invalidWranglerErr("wrangler.json compatibility_date is required")
		}
		if dateStr, ok := rawDate.(string); !ok || !validCompatibilityDate(dateStr) {
			return nil, nil, invalidWranglerErr("wrangler.json compatibility_date is invalid or earlier than supported minimum")
		}
	}

	// Block 12.2: a present, non-empty secrets_store_secrets array requires
	// compatibility_date >= MinSecretsStoreCompatibilityDate (per
	// `workerd serve --help`: secrets_store_secrets and ratelimits use JS RPC
	// and need compatibility_date >= 2024-04-03 or the rpc flag). Only a
	// non-empty array is gated; other JSON types keep the existing contract
	// and fail inside workerd itself if invalid. ratelimits is deliberately
	// NOT gated here because users may satisfy its JS RPC requirement with
	// compatibility_flags: ["rpc"]. In inline mode an omitted
	// compatibility_date was already replaced by DefaultCompatibilityDate
	// above, which satisfies the floor; in OCI mode it is required, so the
	// value below is always a validated date string at this point.
	if rawSecrets, present := cfg["secrets_store_secrets"]; present {
		if slice, ok := rawSecrets.([]any); ok && len(slice) > 0 {
			if dateStr, _ := cfg["compatibility_date"].(string); dateStr < stagercontract.MinSecretsStoreCompatibilityDate {
				return nil, nil, invalidWranglerErr("wrangler.json secrets_store_secrets requires compatibility_date >= 2024-04-03")
			}
		}
	}

	canonical, err := encodeCanonicalJSON(cfg)
	if err != nil {
		return nil, nil, invalidWranglerErr("failed to encode canonical wrangler.json")
	}
	return canonical, cfg, nil
}

func validateTriggers(cfg map[string]any) error {
	raw, present := cfg["triggers"]
	if !present {
		return nil
	}
	trig, ok := raw.(map[string]any)
	if !ok || trig == nil {
		return invalidWranglerErr("wrangler.json triggers must be an object")
	}
	for k := range trig {
		if k != "crons" {
			return invalidWranglerErr("wrangler.json triggers contains unsupported field")
		}
	}
	rawCrons, hasCrons := trig["crons"]
	if !hasCrons {
		return nil
	}
	crons, ok := rawCrons.([]any)
	if !ok {
		return invalidWranglerErr("wrangler.json triggers.crons must be an array")
	}
	for _, item := range crons {
		s, ok := item.(string)
		if !ok || len(strings.Fields(s)) != 5 {
			return invalidWranglerErr("wrangler.json triggers.crons entry must be a 5-field cron string")
		}
	}
	return nil
}

func validateMainField(cfg map[string]any, required bool) error {
	raw, present := cfg["main"]
	if !present {
		if required {
			return invalidWranglerErr("wrangler.json main is required")
		}
		return nil
	}
	s, ok := raw.(string)
	if !ok {
		return invalidWranglerErr("wrangler.json main must be a string")
	}
	if _, err := validateBundleRelPath(s, true, "main"); err != nil {
		return err
	}
	return nil
}

func validateAssetsField(cfg map[string]any, inline bool) error {
	raw, present := cfg["assets"]
	if !present {
		return nil
	}
	if inline {
		return invalidWranglerErr("assets is not supported for inline Workers")
	}
	assets, ok := raw.(map[string]any)
	if !ok || assets == nil {
		return invalidWranglerErr("wrangler.json assets must be an object")
	}
	rawDir, hasDir := assets["directory"]
	if !hasDir {
		return nil
	}
	dirStr, ok := rawDir.(string)
	if !ok {
		return invalidWranglerErr("wrangler.json assets.directory must be a string")
	}
	normalized, err := normalizeAssetsDirPath(dirStr)
	if err != nil {
		return err
	}
	if normalized != dirStr {
		// Write the canonical path back so the wrangler.json staged into
		// /app never carries the trailing slash.
		assets["directory"] = normalized
	}
	return nil
}

func validateVarsField(cfg map[string]any) error {
	raw, present := cfg["vars"]
	if !present {
		return nil
	}
	vars, ok := raw.(map[string]any)
	if !ok || vars == nil {
		return invalidWranglerErr("wrangler.json vars must be an object")
	}
	for k := range vars {
		if !bindingNamePattern.MatchString(k) {
			return &stagercontract.StagerError{
				Code: stagercontract.ExitBindingNameConflict,
				Msg:  "invalid binding name in wrangler.json vars",
			}
		}
	}
	return nil
}

// validateBundleRelPath performs pure slash-based lexical validation
// independent of host filepath rules. When allowDotPrefix is true (for
// assets.directory), at most one leading "./" is stripped before all other
// checks; bare ".", "./", and "./." are always rejected so wrangler.json can
// never be exposed as a static asset. No percent-decoding is performed.
// When fieldName is non-empty, it is included in the fixed error message
// without ever echoing raw.
func validateBundleRelPath(raw string, allowDotPrefix bool, fieldName string) (string, error) {
	msg := "wrangler.json contains invalid relative path"
	if fieldName != "" {
		msg = fmt.Sprintf("wrangler.json contains invalid relative path in %s", fieldName)
	}
	s := raw
	if allowDotPrefix {
		s = strings.TrimPrefix(s, "./")
	}
	if s == "" {
		return "", invalidWranglerErr(msg)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return "", invalidWranglerErr(msg)
		}
	}
	if strings.ContainsRune(s, '\\') ||
		strings.HasPrefix(s, "/") ||
		strings.HasSuffix(s, "/") ||
		strings.Contains(s, "//") ||
		drivePrefixPattern.MatchString(s) {
		return "", invalidWranglerErr(msg)
	}
	lower := strings.ToLower(s)
	for _, tok := range forbiddenEncodedPathTokens {
		if strings.Contains(lower, tok) {
			return "", invalidWranglerErr(msg)
		}
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", invalidWranglerErr(msg)
		}
	}
	return s, nil
}

// normalizeAssetsDirPath accepts an assets.directory value carrying at most
// one trailing "/" (a common wrangler.json idiom) and returns the canonical
// relative path. A single trailing slash is stripped only when the raw value
// is longer than one character, is not exactly "./", and does not end in
// "//", so "/", "./", "public//", "../public/", and `public\` stay rejected.
// validateBundleRelPath itself remains 100% strict (main and extract.go tar
// entries keep rejecting trailing slashes); validateAssetsField writes the
// normalized value back into the canonical wrangler.json.
func normalizeAssetsDirPath(raw string) (string, error) {
	trimmed := raw
	if len(raw) > 1 && raw != "./" && strings.HasSuffix(raw, "/") && !strings.HasSuffix(raw, "//") {
		trimmed = strings.TrimSuffix(raw, "/")
	}
	return validateBundleRelPath(trimmed, true, "assets.directory")
}

// ValidateAssetsDir verifies that an OCI bundle's assets.directory exists as a
// real (non-symlink) directory inside root and contains no symlinks anywhere
// beneath it (preventing links to ../wrangler.json or outside assets.directory).
// Note: os.Root does not defend against host bind mounts or device files.
func ValidateAssetsDir(root *os.Root, cfg map[string]any) error {
	raw, present := cfg["assets"]
	if !present {
		return nil
	}
	assets, ok := raw.(map[string]any)
	if !ok || assets == nil {
		return invalidWranglerErr("wrangler.json assets must be an object")
	}
	rawDir, hasDir := assets["directory"]
	if !hasDir {
		return nil
	}
	dirStr, ok := rawDir.(string)
	if !ok {
		return invalidWranglerErr("wrangler.json assets.directory must be a string")
	}
	cleanDir, err := normalizeAssetsDirPath(dirStr)
	if err != nil {
		return err
	}
	prefix := ""
	for _, seg := range strings.Split(cleanDir, "/") {
		if prefix == "" {
			prefix = seg
		} else {
			prefix = prefix + "/" + seg
		}
		info, err := root.Lstat(prefix)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return invalidWranglerErr("wrangler.json assets.directory is missing or not a regular directory")
		}
	}
	assetsRoot, err := root.OpenRoot(cleanDir)
	if err != nil {
		return invalidWranglerErr("wrangler.json assets.directory cannot be opened")
	}
	defer func() { _ = assetsRoot.Close() }()
	return walkNoSymlinks(assetsRoot, ".", 0)
}

func walkNoSymlinks(root *os.Root, rel string, depth int) error {
	if depth > MaxJSONDepth {
		return invalidWranglerErr("assets directory exceeds maximum nesting depth")
	}
	f, err := root.Open(rel)
	if err != nil {
		return invalidWranglerErr("failed to inspect assets directory")
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return invalidWranglerErr("failed to read assets directory")
	}
	for _, entry := range entries {
		child := entry.Name()
		if rel != "." {
			child = rel + "/" + child
		}
		info, err := root.Lstat(child)
		if err != nil {
			return invalidWranglerErr("failed to inspect assets entry")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return invalidWranglerErr("assets directory must not contain symlinks")
		}
		if info.IsDir() {
			if err := walkNoSymlinks(root, child, depth+1); err != nil {
				return err
			}
		} else if !info.Mode().IsRegular() {
			return invalidWranglerErr("assets directory must contain only regular files and directories")
		}
	}
	return nil
}
