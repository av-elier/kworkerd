// Package manager builds and runs the controller manager of kworkerd from
// its options.
package manager

import (
	"crypto/sha256"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// Options are the settings of the manager. The command fills them from
// its flags; the tests fill them directly.
type Options struct {
	// CredentialsSecretNamespace is the namespace where tenant
	// credentials may live.
	CredentialsSecretNamespace string
	// WorkerdImage and StagerImage are pinned by digest (roadmap D8).
	WorkerdImage string
	StagerImage  string
	// WorkerdImageChannels is the raw value of --workerd-image-channels:
	// comma-separated <channel>=<digest-ref> pairs mapping a
	// spec.runtime.channel to the workerd image its fleet tracks.
	WorkerdImageChannels string
	// SystemNamespace holds the HMAC key and the leader-election Lease. A
	// cluster sets it from the downward API; an empty value is invalid.
	SystemNamespace string
	// DisableManagedNetworkPolicy opts out of the managed NetworkPolicy
	// of each Worker.
	DisableManagedNetworkPolicy bool
	// StoreProbeInterval is how often a ClusterStore with static credentials
	// is probed again; 0 turns the periodic probe off.
	StoreProbeInterval time.Duration
	// PurgeDeadline bounds one purge Job stager invocation (15s..1h). The Job
	// ActiveDeadlineSeconds adds 30s headroom.
	PurgeDeadline time.Duration
	// AllowHTTPBucketEndpoints is for development only.
	AllowHTTPBucketEndpoints bool
	// AllowHTTPRegistry is for development only: forces plain http:// on all
	// OCI registry pulls (HTTPS registries are not contacted while set).
	AllowHTTPRegistry bool
	// RegistryCAConfigMap optionally names "<namespace>/<name>" of a ConfigMap
	// holding a PEM CA bundle projected onto OCI stager pods (never SSL_CERT_FILE).
	RegistryCAConfigMap string
	// RegistryCAKey selects the ConfigMap key for RegistryCAConfigMap (default ca.crt).
	RegistryCAKey string
	// AllowedBearerRealms is an optional comma-separated allowlist of
	// cross-origin OCI Bearer token realms (scheme://host[:port][/path]).
	AllowedBearerRealms string
	// WorkerConcurrency and StoreConcurrency set MaxConcurrentReconciles
	// (1..64, default 4) for the Worker and ClusterStore controllers.
	WorkerConcurrency int
	StoreConcurrency  int
	// MaxConcurrentFleetRollouts bounds how many Worker fleets roll out to
	// a new workerd image at the same time (0..1000, default 0 = unbounded,
	// the v0.3.0 behavior). Further rollouts queue until a slot opens.
	MaxConcurrentFleetRollouts int
	// HaltRolloutOnDegraded stops remaining Worker rollouts that target the
	// same (channel, workerdImage) when a Worker already running that image
	// reports WorkerdCrashLoop, ContainerOOMKilled, or RolloutStalled
	// (default false, the v0.3.0 behavior).
	HaltRolloutOnDegraded bool
	// DefaultGateway optionally names "<namespace>/<name>" of the default
	// Gateway used when spec.route.parentRefs is omitted.
	DefaultGateway string
	// DefaultGatewaySectionName optionally selects a listener sectionName on
	// DefaultGateway (requires DefaultGateway).
	DefaultGatewaySectionName string
	// DefaultRouteDomain optionally sets the base domain (<= 189 chars) used
	// to generate single-label hostnames when spec.route.hostnames is omitted.
	DefaultRouteDomain string
	// DefaultRouteScheme sets the default status.url scheme ("http" or
	// "https", default "https").
	DefaultRouteScheme string
	// AllowedRouteDomains optionally restricts route hostnames (CSV, max 32).
	AllowedRouteDomains string
	// AllowedRouteGateways optionally restricts target Gateways (CSV, max 32
	// of "<namespace>/<name>").
	AllowedRouteGateways string
	// LeaderElect elects a leader through a Lease in SystemNamespace.
	LeaderElect            bool
	LeaderLeaseDuration    time.Duration
	LeaderRenewDeadline    time.Duration
	LeaderRetryPeriod      time.Duration
	MetricsBindAddress     string
	HealthProbeBindAddress string
	PprofBindAddress       string
	// LogLevel is debug, info, or error.
	LogLevel string
}

// DefaultOptions returns the options that the flags use when they are not
// set.
func DefaultOptions() Options {
	return Options{
		CredentialsSecretNamespace: "kworkerd-system",
		StoreProbeInterval:         60 * time.Second,
		PurgeDeadline:              stagercontract.DefaultPurgeDeadline,
		RegistryCAKey:              controller.CAKey,
		WorkerConcurrency:          4,
		StoreConcurrency:           4,
		DefaultRouteScheme:         controller.DefaultRouteScheme,
		LeaderElect:                true,
		LeaderLeaseDuration:        15 * time.Second,
		LeaderRenewDeadline:        10 * time.Second,
		LeaderRetryPeriod:          2 * time.Second,
		MetricsBindAddress:         ":8080",
		HealthProbeBindAddress:     ":8081",
		LogLevel:                   "info",
	}
}

// ValidateImageReference reports whether a reference is pinned to a
// digest: repository[:tag]@sha256:<64 lower-case hex>. A registry host
// with a port is accepted.
func ValidateImageReference(ref string) error {
	name, digest, ok := strings.Cut(ref, "@sha256:")
	if !ok || len(digest) != sha256.Size*2 {
		return fmt.Errorf("must be pinned by digest as repository[:tag]@sha256:<64 lower-case hex>")
	}
	if !imageReferencePattern.MatchString(name) {
		return fmt.Errorf("%q is not a repository reference", name)
	}
	for _, c := range digest {
		isDigit, isLowerHex := c >= '0' && c <= '9', c >= 'a' && c <= 'f'
		if !isDigit && !isLowerHex {
			return fmt.Errorf("must be pinned by digest as repository[:tag]@sha256:<64 lower-case hex>")
		}
	}
	return nil
}

// imageReferencePattern is the name and the optional tag before a digest.
var imageReferencePattern = regexp.MustCompile(`^(?:[a-zA-Z0-9](?:[a-zA-Z0-9.-]*[a-zA-Z0-9])?(?::[0-9]+)?/)?[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*(?::[a-zA-Z0-9_][a-zA-Z0-9._-]*)?$`)

// maxWorkerdImageChannels bounds the entries of --workerd-image-channels.
const maxWorkerdImageChannels = 16

// workerdChannelNamePattern matches a runtime channel name, the same rule
// the CRD schema of spec.runtime.channel enforces.
var workerdChannelNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

// ParseWorkerdImageChannels parses the raw value of --workerd-image-channels
// into the channel-to-image map the Worker controller resolves
// spec.runtime.channel through: comma-separated <channel>=<digest-ref>
// entries, at most 16 in the raw value (the returned map holds up to 17
// when a "stable" entry is defaulted from defaultStable on top of 16 named
// ones), each name matching the CRD pattern and each reference
// pinned by digest like --workerd-image. An empty raw returns the single
// "stable" channel when defaultStable (the --workerd-image value) is set.
// A raw that names no "stable" entry gains one from defaultStable; a "stable"
// entry that disagrees with defaultStable is refused, so the two flags can
// never pin two different stable images.
func ParseWorkerdImageChannels(raw, defaultStable string) (map[string]string, error) {
	channels := map[string]string{}
	if raw == "" {
		if defaultStable != "" {
			channels["stable"] = defaultStable
		}
		return channels, nil
	}
	entries := strings.Split(raw, ",")
	if len(entries) > maxWorkerdImageChannels {
		return nil, fmt.Errorf("at most %d channels are accepted, got %d", maxWorkerdImageChannels, len(entries))
	}
	for _, entry := range entries {
		if entry == "" {
			return nil, fmt.Errorf("empty entry in %q", raw)
		}
		for _, c := range entry {
			if unicode.IsSpace(c) || unicode.IsControl(c) {
				return nil, fmt.Errorf("entry %q contains whitespace or control characters", entry)
			}
		}
		name, ref, found := strings.Cut(entry, "=")
		if !found {
			return nil, fmt.Errorf("entry %q must be <channel>=<digest-ref>", entry)
		}
		if !workerdChannelNamePattern.MatchString(name) {
			return nil, fmt.Errorf("channel name %q must match ^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$", name)
		}
		if _, duplicate := channels[name]; duplicate {
			return nil, fmt.Errorf("duplicate channel %q", name)
		}
		if err := ValidateImageReference(ref); err != nil {
			return nil, fmt.Errorf("channel %q: %w", name, err)
		}
		channels[name] = ref
	}
	if stable, ok := channels["stable"]; !ok {
		if defaultStable != "" {
			channels["stable"] = defaultStable
		}
	} else if defaultStable != "" && stable != defaultStable {
		return nil, fmt.Errorf("channel \"stable\" is %q, which conflicts with --workerd-image %q", stable, defaultStable)
	}
	return channels, nil
}

// Validate checks the options before anything touches the cluster. It
// returns one error that names the flag that is wrong.
func (o Options) Validate() error {
	if err := ValidateImageReference(o.WorkerdImage); err != nil {
		return fmt.Errorf("--workerd-image %q: %w", o.WorkerdImage, err)
	}
	if err := ValidateImageReference(o.StagerImage); err != nil {
		return fmt.Errorf("--stager-image %q: %w", o.StagerImage, err)
	}
	// The channels are parsed against the already validated --workerd-image,
	// so an invalid WorkerdImage keeps its own error above, clean.
	if _, err := ParseWorkerdImageChannels(o.WorkerdImageChannels, o.WorkerdImage); err != nil {
		return fmt.Errorf("--workerd-image-channels %q: %w", o.WorkerdImageChannels, err)
	}
	if o.CredentialsSecretNamespace == "" {
		return fmt.Errorf("--credentials-secret-namespace must name a namespace")
	}
	if o.SystemNamespace == "" {
		return fmt.Errorf("--system-namespace must name the namespace of the controller")
	}
	if o.CredentialsSecretNamespace == o.SystemNamespace {
		return fmt.Errorf("--credentials-secret-namespace %q: the credentials may not live in the namespace of the controller, which holds the HMAC key", o.CredentialsSecretNamespace)
	}
	if o.StoreProbeInterval < 0 || (o.StoreProbeInterval > 0 && o.StoreProbeInterval < 5*time.Second) {
		return fmt.Errorf("--store-probe-interval %s: must be 0 or at least 5s", o.StoreProbeInterval)
	}
	if o.PurgeDeadline < stagercontract.MinPurgeDeadline || o.PurgeDeadline > stagercontract.MaxPurgeDeadline {
		return fmt.Errorf("--purge-deadline %s: must be between %s and %s", o.PurgeDeadline, stagercontract.MinPurgeDeadline, stagercontract.MaxPurgeDeadline)
	}
	if o.RegistryCAConfigMap != "" {
		if _, _, err := controller.ParseRegistryCAConfigMap(o.RegistryCAConfigMap); err != nil {
			return fmt.Errorf("--registry-ca-configmap %q: %w", o.RegistryCAConfigMap, err)
		}
	}
	if o.RegistryCAKey != "" && !stagercontract.ValidConfigKey(o.RegistryCAKey) {
		return fmt.Errorf("--registry-ca-key %q: must be a valid ConfigMap key", o.RegistryCAKey)
	}
	if _, err := stagercontract.ParseAllowedBearerRealms(o.AllowedBearerRealms, o.AllowHTTPRegistry); err != nil {
		return fmt.Errorf("--allowed-bearer-realms: %w", err)
	}
	if o.WorkerConcurrency < 1 || o.WorkerConcurrency > 64 {
		return fmt.Errorf("--worker-concurrency %d: must be between 1 and 64", o.WorkerConcurrency)
	}
	if o.StoreConcurrency < 1 || o.StoreConcurrency > 64 {
		return fmt.Errorf("--store-concurrency %d: must be between 1 and 64", o.StoreConcurrency)
	}
	if o.MaxConcurrentFleetRollouts < 0 || o.MaxConcurrentFleetRollouts > 1000 {
		return fmt.Errorf("--max-concurrent-fleet-rollouts %d: must be between 0 and 1000 (0 = unbounded)", o.MaxConcurrentFleetRollouts)
	}
	if o.DefaultGateway != "" {
		if _, err := controller.ParseGatewayRef(o.DefaultGateway); err != nil {
			return fmt.Errorf("--default-gateway %q: %w", o.DefaultGateway, err)
		}
	}
	if o.DefaultGatewaySectionName != "" {
		if o.DefaultGateway == "" {
			return fmt.Errorf("--default-gateway-section-name %q: requires --default-gateway", o.DefaultGatewaySectionName)
		}
		if err := controller.ValidateSectionName(o.DefaultGatewaySectionName); err != nil {
			return fmt.Errorf("--default-gateway-section-name %q: %w", o.DefaultGatewaySectionName, err)
		}
	}
	if o.DefaultRouteDomain != "" {
		if err := controller.ValidateRouteDomain(o.DefaultRouteDomain, controller.MaxRouteDomainLength); err != nil {
			return fmt.Errorf("--default-route-domain %q: %w", o.DefaultRouteDomain, err)
		}
	}
	if err := controller.ValidateRouteScheme(o.DefaultRouteScheme); err != nil {
		return fmt.Errorf("--default-route-scheme %q: %w", o.DefaultRouteScheme, err)
	}
	if _, err := controller.ParseAllowedRouteDomains(o.AllowedRouteDomains); err != nil {
		return fmt.Errorf("--allowed-route-domains: %w", err)
	}
	if _, err := controller.ParseAllowedRouteGateways(o.AllowedRouteGateways); err != nil {
		return fmt.Errorf("--allowed-route-gateways: %w", err)
	}
	if o.PprofBindAddress != "" {
		host, port, err := net.SplitHostPort(o.PprofBindAddress)
		if err != nil {
			return fmt.Errorf("--pprof-bind-address %q: %w", o.PprofBindAddress, err)
		}
		if ip := net.ParseIP(host); !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("--pprof-bind-address %q: must be a loopback address", o.PprofBindAddress)
		}
		if port, err := strconv.Atoi(port); err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("--pprof-bind-address %q: must name a TCP port from 1 to 65535", o.PprofBindAddress)
		}
	}
	switch o.LogLevel {
	case "debug", "info", "error":
	default:
		return fmt.Errorf("--log-level %q: must be debug, info, or error", o.LogLevel)
	}
	if o.LeaderElect {
		if o.LeaderLeaseDuration <= 0 {
			return fmt.Errorf("--leader-lease-duration %s: must be positive", o.LeaderLeaseDuration)
		}
		if o.LeaderRenewDeadline <= 0 {
			return fmt.Errorf("--leader-renew-deadline %s: must be positive", o.LeaderRenewDeadline)
		}
		if o.LeaderRetryPeriod <= 0 {
			return fmt.Errorf("--leader-retry-period %s: must be positive", o.LeaderRetryPeriod)
		}
		if o.LeaderRenewDeadline >= o.LeaderLeaseDuration || o.LeaderRetryPeriod >= o.LeaderRenewDeadline {
			return fmt.Errorf("--leader-renew-deadline must be shorter than --leader-lease-duration, and --leader-retry-period shorter than --leader-renew-deadline")
		}
	}
	return nil
}
