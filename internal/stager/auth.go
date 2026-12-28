package stager

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	dockerConfigFileName    = "config.json"
	MaxAuthEntries          = 256
	MaxPullSecretBytes      = 1 << 20 // 1 MiB per Secret
	MaxTotalPullSecretBytes = 4 << 20 // 4 MiB aggregate across all Secrets
	maxRedirects            = 10

	dockerHubRegistryOrigin = "https://registry-1.docker.io:443"
	dockerHubAuthOrigin     = "https://auth.docker.io:443"
	gitlabRegistryOrigin    = "https://registry.gitlab.com:443"
	gitlabAuthOrigin        = "https://gitlab.com:443"
	gitlabAuthPath          = "/jwt/auth"
)

type dockerConfigDoc struct {
	Auths       map[string]dockerAuthEntry `json:"auths"`
	CredsStore  string                     `json:"credsStore"`
	CredHelpers map[string]string          `json:"credHelpers"`
}

type dockerAuthEntry struct {
	Auth     string `json:"auth"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// loadPullSecrets reads mounted Kubernetes dockerconfigjson Secret directories
// (<dir>/0000/config.json, ...), pinning kubelet's optional ..data symlink per
// Secret via openPinnedSubRoot and rejecting direct symlink config.json files.
// Static auth entries are aggregated across all mounted Secrets; helper-only
// configs (credsStore / credHelpers) are tolerated for unrelated registries
// and fail with ExitFailed (1) only when no Secret supplies static auth for
// targetLookupKey while a helper applies to targetLookupKey.
// Every error is a fixed *stagercontract.StagerError with ExitFailed (1).
func loadPullSecrets(dir, targetLookupKey string) (map[string]auth.Credential, error) {
	creds := map[string]auth.Credential{}
	if dir == "" {
		return creds, nil
	}
	baseRoot, err := openNonSymlinkDirRoot(dir, "pull-secrets-dir")
	if err != nil {
		return nil, err
	}
	defer func() { _ = baseRoot.Close() }()

	rootFile, err := baseRoot.Open(".")
	if err != nil {
		return nil, failedErr("failed to read pull-secrets-dir")
	}
	entries, err := rootFile.ReadDir(-1)
	_ = rootFile.Close()
	if err != nil {
		return nil, failedErr("failed to list pull-secrets-dir")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	if len(entries) > stagercontract.MaxPullSecrets {
		return nil, failedErr("too many pull secrets")
	}

	var totalBytes int64
	totalEntries := 0
	anyTargetNeedsHelper := false
	for _, entry := range entries {
		subRoot, err := openPinnedSubRoot(baseRoot, entry.Name(), "pull secret directory")
		if err != nil {
			return nil, err
		}
		data, err := readConfigJSON(subRoot)
		_ = subRoot.Close()
		if err != nil {
			return nil, err
		}
		nextBytes, ok := addChecked(totalBytes, int64(len(data)), MaxTotalPullSecretBytes)
		if !ok {
			return nil, failedErr("pull secrets exceed aggregate size limit")
		}
		totalBytes = nextBytes

		parsed, count, needsHelper, err := parseDockerConfig(data, targetLookupKey)
		if err != nil {
			return nil, err
		}
		if needsHelper {
			anyTargetNeedsHelper = true
		}
		totalEntries += count
		if totalEntries > MaxAuthEntries {
			return nil, failedErr("pull secrets contain too many auth entries")
		}
		for host, cred := range parsed {
			if _, exists := creds[host]; !exists {
				creds[host] = cred
			}
		}
	}
	if targetLookupKey != "" && anyTargetNeedsHelper {
		if _, hasStatic := creds[targetLookupKey]; !hasStatic {
			return nil, failedErr("pull secret credential helpers are not supported")
		}
	}
	return creds, nil
}

func readConfigJSON(subRoot *os.Root) ([]byte, error) {
	info, err := subRoot.Lstat(dockerConfigFileName)
	if err != nil {
		return nil, failedErr("pull secret config.json is missing or inaccessible")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, failedErr("pull secret config.json must be a regular non-symlink file")
	}
	data, err := readRegularBounded(subRoot, dockerConfigFileName, MaxPullSecretBytes, "config.json")
	if err != nil {
		return nil, failedErr("pull secret config.json exceeds size limit or cannot be read")
	}
	return data, nil
}

// checkStrictJSON rejects duplicate keys, excess nesting depth, and trailing
// tokens, remapping all errors strictly to ExitFailed (1).
func checkStrictJSON(raw []byte, label string) error {
	// Check duplicate keys and MaxJSONDepth before encoding/json decodes the tree.
	if _, err := checkNoDuplicateKeys(raw); err != nil {
		return failedErr(label + " contains duplicate or invalid JSON keys")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return failedErr(label + " is not valid JSON")
	}
	if _, ok := doc.(map[string]any); !ok {
		return failedErr(label + " must be a JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return failedErr(label + " contains trailing data")
	}
	return nil
}

func parseDockerConfig(raw []byte, targetLookupKey string) (map[string]auth.Credential, int, bool, error) {
	if err := checkStrictJSON(raw, "pull secret config.json"); err != nil {
		return nil, 0, false, err
	}
	var doc dockerConfigDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, 0, false, failedErr("pull secret config.json is invalid")
	}
	if len(doc.Auths) > MaxAuthEntries {
		return nil, 0, false, failedErr("pull secrets contain too many auth entries")
	}
	credHelpersNorm := make(map[string]string, len(doc.CredHelpers))
	for rawHost, helper := range doc.CredHelpers {
		if helper == "" {
			continue
		}
		if normHost, err := normalizeRegistryAuthority(rawHost); err == nil {
			credHelpersNorm[normHost] = helper
		}
	}
	targetNeedsHelper := false
	hasCredsStore := doc.CredsStore != ""
	out := make(map[string]auth.Credential, len(doc.Auths))
	for rawHost, entry := range doc.Auths {
		normHost, err := normalizeRegistryAuthority(rawHost)
		if err != nil {
			return nil, 0, false, err
		}
		isEmpty := entry.Auth == "" && entry.Username == "" && entry.Password == ""
		if isEmpty && (hasCredsStore || credHelpersNorm[normHost] != "") {
			// Docker Desktop writes empty {} entries under auths when backed by
			// credsStore/credHelpers. Skip unrelated entries without executing helpers.
			if targetLookupKey != "" && normHost == targetLookupKey {
				targetNeedsHelper = true
			}
			continue
		}
		cred, err := decodeAuthEntry(entry)
		if err != nil {
			return nil, 0, false, err
		}
		if _, exists := out[normHost]; !exists {
			out[normHost] = cred
		}
	}
	if targetLookupKey != "" {
		if _, hasStatic := out[targetLookupKey]; !hasStatic && (hasCredsStore || credHelpersNorm[targetLookupKey] != "") {
			targetNeedsHelper = true
		}
	}
	return out, len(doc.Auths), targetNeedsHelper, nil
}

// normalizeRegistryAuthority parses a dockerconfigjson auths key strictly via
// net/url, rejecting userinfo, query, fragment, and non-HTTP(S) schemes,
// preserving non-default ports, and canonicalizing Docker Hub aliases.
func normalizeRegistryAuthority(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", failedErr("pull secret contains empty registry key")
	}
	hasScheme := strings.Contains(s, "://")
	parseTarget := s
	if !hasScheme {
		parseTarget = "https://" + s
	}
	u, err := url.Parse(parseTarget)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", failedErr("pull secret contains invalid registry key")
	}
	scheme := strings.ToLower(u.Scheme)
	if hasScheme && scheme != "http" && scheme != "https" {
		return "", failedErr("pull secret registry key must use http or https")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", failedErr("pull secret contains empty registry host")
	}
	port := u.Port()
	if port == "" {
		switch host {
		case "docker.io", "index.docker.io", "registry-1.docker.io":
			return "registry-1.docker.io", nil
		}
		return host, nil
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		switch host {
		case "docker.io", "index.docker.io", "registry-1.docker.io":
			return "registry-1.docker.io", nil
		}
		return host, nil
	}
	return net.JoinHostPort(host, port), nil
}

// normalizeLookupHost canonicalizes an ORAS Registry authority (host[:port])
// to match keys produced by normalizeRegistryAuthority.
func normalizeLookupHost(registryHost string, plainHTTP bool) string {
	scheme := "https"
	if plainHTTP {
		scheme = "http"
	}
	norm, err := normalizeRegistryAuthority(scheme + "://" + registryHost)
	if err != nil {
		return ""
	}
	return norm
}

func decodeAuthEntry(entry dockerAuthEntry) (auth.Credential, error) {
	if entry.Auth != "" {
		decoded, err := base64.StdEncoding.Strict().DecodeString(entry.Auth)
		if err != nil {
			return auth.Credential{}, failedErr("pull secret auth entry is not valid base64")
		}
		user, pass, ok := strings.Cut(string(decoded), ":")
		if !ok {
			return auth.Credential{}, failedErr("pull secret auth entry must contain user:password")
		}
		return auth.Credential{Username: user, Password: pass}, nil
	}
	if entry.Username == "" && entry.Password == "" {
		return auth.Credential{}, failedErr("pull secret auth entry is empty")
	}
	return auth.Credential{Username: entry.Username, Password: entry.Password}, nil
}

func canonicalOrigin(u *url.URL) string {
	return stagercontract.CanonicalOrigin(u)
}

func matchesBuiltinRealm(registryOrigin string, realmURL *url.URL, allowHTTP bool) bool {
	if allowHTTP {
		return false
	}
	origin := canonicalOrigin(realmURL)
	if registryOrigin == dockerHubRegistryOrigin && origin == dockerHubAuthOrigin {
		return true
	}
	if registryOrigin == gitlabRegistryOrigin && origin == gitlabAuthOrigin && realmURL.EscapedPath() == gitlabAuthPath {
		return true
	}
	return false
}

func matchesAllowedRealm(registryOrigin string, realmURL *url.URL, allowHTTP bool, extra []stagercontract.BearerRealmRule) bool {
	if canonicalOrigin(realmURL) == registryOrigin {
		return true
	}
	if matchesBuiltinRealm(registryOrigin, realmURL, allowHTTP) {
		return true
	}
	for _, rule := range extra {
		if rule.Matches(realmURL) {
			return true
		}
	}
	return false
}

func allowedBearerRealm(registryOrigin, realmRaw string, allowHTTP bool, extra []stagercontract.BearerRealmRule) bool {
	realmURL, err := url.Parse(realmRaw)
	if err != nil || realmURL.Host == "" || realmURL.User != nil || realmURL.RawQuery != "" || realmURL.ForceQuery || realmURL.Fragment != "" {
		return false
	}
	scheme := strings.ToLower(realmURL.Scheme)
	if allowHTTP && scheme != "http" {
		return false
	}
	if !allowHTTP && scheme != "https" {
		return false
	}
	return matchesAllowedRealm(registryOrigin, realmURL, allowHTTP, extra)
}

// originGuardTransport wraps the base RoundTripper to enforce:
//   - HTTPS-only when !allowHTTP, and plain-HTTP-only when allowHTTP;
//   - refusal/stripping of ALL Authorization headers outside allowed origins
//     (and paths for path-pinned built-in or --allowed-bearer-realms rules);
//   - fail-closed WWW-Authenticate parsing (rejects multi-header, comma-combined
//     challenges, duplicate realm params, query/fragment on realm URLs, and
//     untrusted cross-origin Bearer realms).
type originGuardTransport struct {
	base           http.RoundTripper
	registryOrigin string
	allowHTTP      bool
	extraRealms    []stagercontract.BearerRealmRule
}

func (t *originGuardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	scheme := strings.ToLower(req.URL.Scheme)
	if t.allowHTTP && scheme != "http" {
		return nil, failedErr("plain HTTP mode refuses HTTPS registry requests")
	}
	if !t.allowHTTP && scheme != "https" {
		return nil, failedErr("registry requests must use HTTPS")
	}
	allowed := matchesAllowedRealm(t.registryOrigin, req.URL, t.allowHTTP, t.extraRealms)
	if !allowed && req.Header.Get("Authorization") != "" {
		return nil, failedErr("refusing to send Authorization header to untrusted origin")
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		if err := validateWWWAuthenticate(resp.Header.Values("WWW-Authenticate"), t.registryOrigin, t.allowHTTP, t.extraRealms); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
	}
	return resp, nil
}

// validateWWWAuthenticate rejects ambiguous multiple headers, comma-combined
// multi-challenges, duplicate realm parameters, and untrusted Bearer realms.
func validateWWWAuthenticate(headers []string, registryOrigin string, allowHTTP bool, extra ...[]stagercontract.BearerRealmRule) error {
	var rules []stagercontract.BearerRealmRule
	for _, s := range extra {
		rules = append(rules, s...)
	}
	if len(headers) == 0 {
		return nil
	}
	if len(headers) > 1 {
		return failedErr("ambiguous multiple WWW-Authenticate headers")
	}
	raw := strings.TrimSpace(headers[0])
	if raw == "" {
		return nil
	}
	schemeEnd := strings.IndexAny(raw, " \t")
	if schemeEnd < 0 {
		scheme := strings.ToLower(raw)
		if scheme == "basic" {
			return nil
		}
		return failedErr("unsupported registry authentication challenge")
	}
	scheme := strings.ToLower(raw[:schemeEnd])
	rest := strings.TrimSpace(raw[schemeEnd:])
	if scheme != "basic" && scheme != "bearer" {
		return failedErr("unsupported registry authentication challenge")
	}
	params, err := parseAuthParamsStrict(rest)
	if err != nil {
		return err
	}
	if scheme == "bearer" {
		realm, ok := params["realm"]
		if !ok || realm == "" {
			return failedErr("bearer challenge missing realm")
		}
		if !allowedBearerRealm(registryOrigin, realm, allowHTTP, rules) {
			return failedErr("refusing untrusted bearer authentication realm")
		}
	}
	return nil
}

// parseAuthParamsStrict parses comma-separated key=value or key="quoted"
// parameters, rejecting extra unkeyed challenges (comma-combined schemes) and
// duplicate parameter names.
func parseAuthParamsStrict(s string) (map[string]string, error) {
	params := map[string]string{}
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			break
		}
		keyStart := i
		for i < len(s) && s[i] != '=' && s[i] != ',' && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		if i >= len(s) || s[i] != '=' || i == keyStart {
			return nil, failedErr("malformed or ambiguous WWW-Authenticate challenge")
		}
		key := strings.ToLower(s[keyStart:i])
		if _, dup := params[key]; dup {
			return nil, failedErr("duplicate parameter in WWW-Authenticate challenge")
		}
		i++ // skip '='
		if i >= len(s) {
			return nil, failedErr("malformed WWW-Authenticate challenge")
		}
		var val string
		if s[i] == '"' {
			i++
			var b strings.Builder
			closed := false
			for i < len(s) {
				if s[i] == '\\' {
					if i+1 >= len(s) {
						return nil, failedErr("unterminated escape in WWW-Authenticate challenge")
					}
					b.WriteByte(s[i+1])
					i += 2
					continue
				}
				if s[i] == '"' {
					i++
					closed = true
					break
				}
				b.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, failedErr("unterminated quote in WWW-Authenticate challenge")
			}
			val = b.String()
		} else {
			valStart := i
			for i < len(s) && s[i] != ',' && s[i] != ' ' && s[i] != '\t' {
				i++
			}
			val = s[valStart:i]
		}
		params[key] = val
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < len(s) {
			if s[i] != ',' {
				return nil, failedErr("malformed or ambiguous WWW-Authenticate challenge")
			}
			i++
		}
	}
	return params, nil
}

// makeCheckRedirect enforces the 10-redirect cap, scheme lock (no https->http
// downgrade when !allowHTTP, no http->https upgrade when allowHTTP), and strips
// Authorization whenever ANY hop left registryOrigin (including A -> B -> A).
func makeCheckRedirect(registryOrigin string, allowHTTP bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return failedErr("too many registry redirects")
		}
		scheme := strings.ToLower(req.URL.Scheme)
		if !allowHTTP && scheme != "https" {
			return failedErr("refusing redirect to non-HTTPS registry URL")
		}
		if allowHTTP && scheme != "http" {
			return failedErr("plain HTTP mode refuses redirect to HTTPS URL")
		}
		left := false
		for _, prev := range via {
			if canonicalOrigin(prev.URL) != registryOrigin {
				left = true
				break
			}
		}
		if canonicalOrigin(req.URL) != registryOrigin {
			left = true
		}
		if left {
			req.Header.Del("Authorization")
		}
		return nil
	}
}

func failedErr(msg string) *stagercontract.StagerError {
	return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: msg}
}
