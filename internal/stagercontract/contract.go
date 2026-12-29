// Package stagercontract holds the subcommand, flag names, compatibility-date
// bounds, and exit-code mapping shared by cmd/stager and internal/controller.
// It imports only the Go standard library so the stager stays small and reads
// no Kubernetes API object.
package stagercontract

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Subcommand, contract version, and CLI flag names shared by BuildDeployment
// and cmd/stager. ContractVersion covers both stage and purge (D6).
// Bumped to 2 in Step 5.4 for OCI flags, to 3 in Step 6.1 for env overlay
// flags, and to 4 in Step 7.1 when the purge subcommand was added (detecting
// stage-path skew in both directions with pre-Block-7 stager images), to
// 5 in Block 11.4/11.5 for purge-deadline, registry-ca-file, and
// allowed-bearer-realms flags, and to 6 in Block 12.6 for the
// s3-addressing-style purge flag.
const (
	StageSubcommand         = "stage"
	PurgeSubcommand         = "purge"
	ContractVersion         = 6
	FlagContract            = "contract"
	FlagWorkerName          = "worker-name"
	FlagAppDir              = "app-dir"
	FlagSourceDir           = "source-dir"
	FlagAppDirSizeLimit     = "app-dir-size-limit"
	FlagOCIRef              = "oci-ref"
	FlagSubPath             = "sub-path"
	FlagPullSecretsDir      = "pull-secrets-dir"
	FlagTmpDir              = "tmp-dir"
	FlagAllowHTTPRegistry   = "allow-http-registry"
	FlagRegistryCAFile      = "registry-ca-file"
	FlagAllowedBearerRealms = "allowed-bearer-realms"
	FlagEnvOverlayDir       = "env-overlay-dir"
	FlagEnvRefsDir          = "env-refs-dir"
	FlagBucketPrefix        = "bucket-prefix"
	FlagWorkerNamespace     = "worker-namespace"
	FlagEndpoint            = "endpoint"
	FlagRegion              = "region"
	FlagCredsFile           = "creds-file"
	FlagCAFile              = "ca-file"
	FlagAllowHTTPBucket     = "allow-http-bucket-endpoints"
	FlagPageSize            = "page-size"
	FlagPurgeDeadline       = "purge-deadline"
	FlagS3AddressingStyle   = "s3-addressing-style"
)

// S3 addressing style values accepted by --s3-addressing-style (Block 12.6).
const (
	S3AddressingPath          = "path"
	S3AddressingVirtualHosted = "virtual-hosted"
)

// Shared limits enforced by both controller resolveResources (Immediate
// InvalidResources feedback) and cmd/stager (defense-in-depth).
const (
	MaxAppDirSizeLimit      int64 = 1 << 30 // 1 GiB
	MaxPullSecrets                = 32
	MaxConfigMapRefs              = 32
	MaxSecretRefs                 = 32
	MaxEnvRefKeys                 = 256
	MaxEnvOverlayEntries          = 1024
	MaxBindingNameLen             = 256
	MaxEnvOverlayBytes      int64 = 512 << 10 // 512 KiB (safely under 1 MiB ConfigMap limit)
	MaxEnvOverlayTotalBytes int64 = 2 << 20   // 2 MiB raw overlay bytes (~12 MiB worst-case JSON escape)
	DefaultPurgePageSize          = 1000
	MaxPurgePageSize              = 1000
	DefaultPurgeDeadline          = 4*time.Minute + 30*time.Second
	MinPurgeDeadline              = 15 * time.Second
	MaxPurgeDeadline              = time.Hour
	MaxAllowedBearerRealms        = 32
)

// EnvOverlay is the non-secret overlay descriptor written to <name>-env
// (overlay.json) by the controller and consumed by cmd/stager. Zero Secret
// values ever enter this struct.
type EnvOverlay struct {
	Vars          map[string]string `json:"vars,omitempty"`
	ConfigMapRefs []EnvRefSpec      `json:"configMapRefs,omitempty"`
	SecretRefs    []EnvRefSpec      `json:"secretRefs,omitempty"`
}

// EnvRefSpec describes one mounted ConfigMap or Secret volume relative to
// --env-refs-dir (Subdir is "cm/0000".."cm/0031" or "sec/0000".."sec/0031").
type EnvRefSpec struct {
	Subdir   string          `json:"subdir"`
	Optional bool            `json:"optional,omitempty"`
	Prefix   string          `json:"prefix,omitempty"`
	Keys     []EnvKeyMapping `json:"keys,omitempty"`
}

// EnvKeyMapping selects and optionally renames one key from a mounted ref.
type EnvKeyMapping struct {
	Key string `json:"key"`
	As  string `json:"as,omitempty"`
}

var (
	workerNamePattern  = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,48}[a-z0-9])?$`)
	namespacePattern   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	bucketPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	baseSegmentPattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9._-]*[a-zA-Z0-9])?$`)
	configKeyPattern   = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)
)

// ValidatePurgePrefix validates a Worker purge prefix without percent-decoding
// and returns the storage scheme ("s3" or "gs"), bucket name, and normalized
// object prefix (with trailing slash, without leading slash). It enforces the
// ClusterStore bucket/base-segment grammar and requires an exact
// segment-boundary "<namespace>/<workerName>/" suffix so a purge can never
// target a whole bucket, a base prefix, or a sibling namespace/Worker.
func ValidatePurgePrefix(bucketPrefix, namespace, workerName string) (scheme, bucket, fullPrefix string, err error) {
	if bucketPrefix == "" || namespace == "" || !namespacePattern.MatchString(namespace) || !ValidWorkerName(workerName) {
		return "", "", "", errors.New("invalid purge prefix")
	}
	var rest string
	switch {
	case strings.HasPrefix(bucketPrefix, "s3://"):
		scheme, rest = "s3", strings.TrimPrefix(bucketPrefix, "s3://")
	case strings.HasPrefix(bucketPrefix, "gs://"):
		scheme, rest = "gs", strings.TrimPrefix(bucketPrefix, "gs://")
	default:
		return "", "", "", errors.New("invalid purge prefix")
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c <= 0x20 || c == 0x7f || c == '\\' || c == '?' || c == '#' || c == '@' || c == ':' || c == '%' {
			return "", "", "", errors.New("invalid purge prefix")
		}
	}
	if !strings.HasSuffix(rest, "/") || strings.Contains(rest, "..") || strings.Contains(rest, "//") {
		return "", "", "", errors.New("invalid purge prefix")
	}
	b, pathRest, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || !bucketPattern.MatchString(b) {
		return "", "", "", errors.New("invalid purge prefix")
	}
	want := namespace + "/" + workerName + "/"
	if pathRest != want && !strings.HasSuffix(pathRest, "/"+want) {
		return "", "", "", errors.New("invalid purge prefix")
	}
	base := strings.TrimSuffix(strings.TrimSuffix(pathRest, want), "/")
	if base != "" {
		for _, seg := range strings.Split(base, "/") {
			if seg == "." || !baseSegmentPattern.MatchString(seg) {
				return "", "", "", errors.New("invalid purge prefix")
			}
		}
	}
	return scheme, b, pathRest, nil
}

// BearerRealmRule is one validated --allowed-bearer-realms entry. Path is ""
// to match any path on Origin, or a concrete path for exact matching.
type BearerRealmRule struct {
	Origin string
	Path   string
}

// CanonicalOrigin returns scheme://host:port (lowercase, explicit default port).
func CanonicalOrigin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	} else if n, err := strconv.Atoi(port); err == nil && n >= 1 && n <= 65535 {
		port = strconv.Itoa(n)
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// Matches reports whether realmURL matches this rule's origin and optional
// exact wire path. Callers separately enforce query/fragment/userinfo policies.
func (r BearerRealmRule) Matches(realmURL *url.URL) bool {
	if realmURL == nil || realmURL.Host == "" || realmURL.User != nil || realmURL.Fragment != "" {
		return false
	}
	if CanonicalOrigin(realmURL) != r.Origin {
		return false
	}
	if r.Path != "" && realmURL.EscapedPath() != r.Path {
		return false
	}
	return true
}

// ParseAllowedBearerRealms parses a comma-separated list of explicit Bearer
// token realm entries (scheme://host[:port][/path]). Wildcards, whitespace,
// empty entries, userinfo, query strings, fragments, and mismatched schemes
// are rejected. Empty raw returns (nil, nil).
func ParseAllowedBearerRealms(raw string, allowHTTP bool) ([]BearerRealmRule, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > MaxAllowedBearerRealms {
		return nil, errors.New("too many allowed bearer realms")
	}
	rules := make([]BearerRealmRule, 0, len(parts))
	for _, entry := range parts {
		if entry == "" || strings.ContainsAny(entry, " \t\r\n*") {
			return nil, errors.New("invalid allowed bearer realm entry")
		}
		u, err := url.Parse(entry)
		if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
			return nil, errors.New("invalid allowed bearer realm entry")
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return nil, errors.New("invalid allowed bearer realm scheme")
		}
		if allowHTTP && scheme != "http" {
			return nil, errors.New("allowed bearer realm must use http when allow-http-registry is set")
		}
		if !allowHTTP && scheme != "https" {
			return nil, errors.New("allowed bearer realm must use https")
		}
		if p := u.Port(); p != "" {
			n, perr := strconv.Atoi(p)
			if perr != nil || n < 1 || n > 65535 {
				return nil, errors.New("invalid allowed bearer realm port")
			}
		}
		rules = append(rules, BearerRealmRule{
			Origin: CanonicalOrigin(u),
			Path:   u.Path,
		})
	}
	return rules, nil
}

// ValidWorkerName reports whether name is a lowercase RFC 1035 label of at
// most 50 characters, matching the Worker CRD metadata.name rule.
func ValidWorkerName(name string) bool {
	return len(name) >= 1 && len(name) <= 50 && workerNamePattern.MatchString(name)
}

// ValidConfigKey reports whether key satisfies Kubernetes ConfigMap/Secret key
// rules (matching envtest 1.28.3 and 1.35.0 validation and KeyToPath.Path).
func ValidConfigKey(key string) bool {
	if key == "" || len(key) > 253 || key == "." || key == ".." || strings.HasPrefix(key, "..") {
		return false
	}
	return configKeyPattern.MatchString(key)
}

// Compatibility date bounds for cmd/stager.
// Stager acceptance is NOT runtime compatibility: the stager validates
// YYYY-MM-DD calendar syntax and >= MinCompatibilityDate only (no wall-clock
// comparison is performed inside the stager). --workerd-image owns both the
// future-date check (today UTC) and the binary ceiling (2027-01-06 on workerd
// 2026-12-23), surfacing rejected dates as WorkerdCrashLoop.
//
// MinCompatibilityDate was lowered from 2024-04-03 to 2021-11-03 in Block
// 12.2: a live probe on the pinned workerd 2026-12-23 image verified that
// 2020-01-01, 2021-11-03, and 2023-01-01 all pass workerd config validation,
// so the general floor no longer couples to the Secrets Store requirement.
// MinSecretsStoreCompatibilityDate is the separate, higher floor enforced
// only when secrets_store_secrets is present and non-empty: per
// `workerd serve --help`, "secrets_store_secrets and ratelimits use JS RPC
// and need compatibility_date >= 2024-04-03 (or the rpc flag)".
const (
	MinCompatibilityDate             = "2021-11-03"
	MinSecretsStoreCompatibilityDate = "2024-04-03"
	DefaultCompatibilityDate         = "2026-12-17"
)

// Exit codes emitted by cmd/stager. Codes 1, 2, 137 (OOMKilled), and 143
// (SIGTERM) remain unmapped generic StagingFailed in the controller.
const (
	ExitOK                  = 0
	ExitFailed              = 1
	ExitUsage               = 2
	ExitWranglerJsonInvalid = 10
	ExitBindingNameConflict = 11
	ExitBundleTooLarge      = 12
	ExitContractMismatch    = 20
	ExitDigestMismatch      = 21
)

// Condition reason strings matching docs/api-reference.md §7.
const (
	ReasonWranglerJsonInvalid    = "WranglerJsonInvalid"
	ReasonBindingNameConflict    = "BindingNameConflict"
	ReasonBundleTooLarge         = "BundleTooLarge"
	ReasonStagerContractMismatch = "StagerContractMismatch"
	ReasonDigestMismatch         = "DigestMismatch"
)

// ExitCodeToReason maps a stager container exit code to its InputsReady
// condition reason. Operator-level codes such as ExitContractMismatch (20) are
// intentionally excluded here; use FleetExitCodeToReason for those.
func ExitCodeToReason(code int32) (reason string, ok bool) {
	switch code {
	case ExitWranglerJsonInvalid:
		return ReasonWranglerJsonInvalid, true
	case ExitBindingNameConflict:
		return ReasonBindingNameConflict, true
	case ExitBundleTooLarge:
		return ReasonBundleTooLarge, true
	default:
		return "", false
	}
}

// FleetExitCodeToReason maps a stager container exit code to a FleetAvailable
// condition reason when the failure belongs to the operator image or registry
// supply chain rather than Worker inputs. Unmapped codes return ("", false).
func FleetExitCodeToReason(code int32) (reason string, ok bool) {
	switch code {
	case ExitContractMismatch:
		return ReasonStagerContractMismatch, true
	case ExitDigestMismatch:
		return ReasonDigestMismatch, true
	default:
		return "", false
	}
}

// StagerError carries a sanitized failure message and a stager exit code.
type StagerError struct {
	Code int
	Msg  string
}

func (e *StagerError) Error() string { return e.Msg }

// ExitCodeOf returns the exit code corresponding to err (0 for nil,
// ExitFailed for non-StagerError errors).
func ExitCodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	var se *StagerError
	if errors.As(err, &se) {
		return se.Code
	}
	return ExitFailed
}
