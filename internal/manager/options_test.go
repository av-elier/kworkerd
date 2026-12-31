package manager

import (
	"bytes"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

func validOptions() Options {
	o := DefaultOptions()
	o.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("a", 64)
	o.StagerImage = "ghcr.io/av-elier/kworkerd-stager:v0.1.0@sha256:" + strings.Repeat("b", 64)
	o.SystemNamespace = "kworkerd-controller"
	return o
}

func TestValidateAcceptsValidOptions(t *testing.T) {
	if err := validOptions().Validate(); err != nil {
		t.Fatalf("valid options are refused: %v", err)
	}
}

// TestValidateNamesTheFlag returns one error that names the flag for each
// invalid option.
func TestValidateNamesTheFlag(t *testing.T) {
	cases := []struct {
		flag         string
		breakOptions func(*Options)
	}{
		{"--workerd-image", func(o *Options) { o.WorkerdImage = "" }},
		{"--workerd-image", func(o *Options) { o.WorkerdImage = "ghcr.io/av-elier/workerd:latest" }},
		{"--workerd-image", func(o *Options) { o.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:abc" }},
		{"--workerd-image", func(o *Options) { o.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("A", 64) }},
		{"--stager-image", func(o *Options) { o.StagerImage = "ghcr.io/av-elier/kworkerd-stager" }},
		{"--credentials-secret-namespace", func(o *Options) { o.CredentialsSecretNamespace = "" }},
		{"--system-namespace", func(o *Options) { o.SystemNamespace = "" }},
		{"--credentials-secret-namespace", func(o *Options) { o.CredentialsSecretNamespace = o.SystemNamespace }},
		{"--store-probe-interval", func(o *Options) { o.StoreProbeInterval = -time.Second }},
		{"--store-probe-interval", func(o *Options) { o.StoreProbeInterval = time.Second }},
		{"--store-probe-interval", func(o *Options) { o.StoreProbeInterval = 4 * time.Second }},
		{"--purge-deadline", func(o *Options) { o.PurgeDeadline = 0 }},
		{"--purge-deadline", func(o *Options) { o.PurgeDeadline = 14 * time.Second }},
		{"--purge-deadline", func(o *Options) { o.PurgeDeadline = time.Hour + time.Second }},
		{"--registry-ca-configmap", func(o *Options) { o.RegistryCAConfigMap = "no-slash" }},
		{"--registry-ca-configmap", func(o *Options) { o.RegistryCAConfigMap = "ns/a/b" }},
		{"--registry-ca-configmap", func(o *Options) { o.RegistryCAConfigMap = "BAD_NS/cm" }},
		{"--registry-ca-key", func(o *Options) { o.RegistryCAKey = "../bad" }},
		{"--allowed-bearer-realms", func(o *Options) { o.AllowedBearerRealms = "http://insecure.example/tok" }},
		{"--allowed-bearer-realms", func(o *Options) { o.AllowedBearerRealms = "https://*.example/tok" }},
		{"--worker-concurrency", func(o *Options) { o.WorkerConcurrency = 0 }},
		{"--worker-concurrency", func(o *Options) { o.WorkerConcurrency = 65 }},
		{"--store-concurrency", func(o *Options) { o.StoreConcurrency = 0 }},
		{"--store-concurrency", func(o *Options) { o.StoreConcurrency = 65 }},
		{"--max-concurrent-fleet-rollouts", func(o *Options) { o.MaxConcurrentFleetRollouts = -1 }},
		{"--max-concurrent-fleet-rollouts", func(o *Options) { o.MaxConcurrentFleetRollouts = 1001 }},
		{"--default-gateway", func(o *Options) { o.DefaultGateway = "no-slash" }},
		{"--default-gateway", func(o *Options) { o.DefaultGateway = "BAD_NS/gw" }},
		{"--default-gateway", func(o *Options) { o.DefaultGateway = "gw-ns/a/b" }},
		{"--default-gateway-section-name", func(o *Options) { o.DefaultGatewaySectionName = "https" }},
		{"--default-gateway-section-name", func(o *Options) { o.DefaultGateway = "gw/main"; o.DefaultGatewaySectionName = "HTTPS" }},
		{"--default-route-domain", func(o *Options) { o.DefaultRouteDomain = "*.workers.example.com" }},
		{"--default-route-domain", func(o *Options) { o.DefaultRouteDomain = "workers.example.com." }},
		{"--default-route-domain", func(o *Options) { o.DefaultRouteDomain = "localhost" }},
		{"--default-route-domain", func(o *Options) {
			o.DefaultRouteDomain = strings.Repeat("a", 62) + "." + strings.Repeat("b", 62) + "." + strings.Repeat("c", 52) + ".example.com"
		}}, // 190 chars
		{"--default-route-scheme", func(o *Options) { o.DefaultRouteScheme = "ws" }},
		{"--default-route-scheme", func(o *Options) { o.DefaultRouteScheme = "" }},
		{"--allowed-route-domains", func(o *Options) { o.AllowedRouteDomains = "*.example.com" }},
		{"--allowed-route-domains", func(o *Options) { o.AllowedRouteDomains = "a.example.com,a.example.com" }},
		{"--allowed-route-domains", func(o *Options) { o.AllowedRouteDomains = "a.example.com, b.example.com" }},
		{"--allowed-route-domains", func(o *Options) { o.AllowedRouteDomains = "a.example.com," }},
		{"--allowed-route-gateways", func(o *Options) { o.AllowedRouteGateways = "onlyname" }},
		{"--allowed-route-gateways", func(o *Options) { o.AllowedRouteGateways = "ns/gw,ns/gw" }},
		{"--allowed-route-gateways", func(o *Options) { o.AllowedRouteGateways = "ns/gw, ns/gw2" }},
		{"--pprof-bind-address", func(o *Options) { o.PprofBindAddress = "0.0.0.0:6060" }},
		{"--pprof-bind-address", func(o *Options) { o.PprofBindAddress = "example.com:6060" }},
		{"--pprof-bind-address", func(o *Options) { o.PprofBindAddress = ":6060" }},
		{"--pprof-bind-address", func(o *Options) { o.PprofBindAddress = "127.0.0.1:" }},
		{"--pprof-bind-address", func(o *Options) { o.PprofBindAddress = "127.0.0.1:notaport" }},
		{"--pprof-bind-address", func(o *Options) { o.PprofBindAddress = "127.0.0.1:70000" }},
		{"--pprof-bind-address", func(o *Options) { o.PprofBindAddress = "127.0.0.1" }},
		{"--log-level", func(o *Options) { o.LogLevel = "verbose" }},
		{"--leader-lease-duration", func(o *Options) { o.LeaderLeaseDuration = 0 }},
		{"--leader-renew-deadline", func(o *Options) { o.LeaderRenewDeadline = -time.Second }},
		{"--leader-retry-period", func(o *Options) { o.LeaderRetryPeriod = 0 }},
		{"--leader-renew-deadline", func(o *Options) { o.LeaderRenewDeadline = o.LeaderLeaseDuration }},
		{"--leader-retry-period", func(o *Options) { o.LeaderRetryPeriod = o.LeaderRenewDeadline }},
	}
	for _, tc := range cases {
		o := validOptions()
		tc.breakOptions(&o)
		err := o.Validate()
		if err == nil {
			t.Errorf("%s: the invalid options are accepted", tc.flag)
			continue
		}
		if !strings.Contains(err.Error(), tc.flag) {
			t.Errorf("%s: the error %q does not name the flag", tc.flag, err)
		}
	}
}

// TestValidateAcceptsLoopbackPprofAddresses accepts the addresses a
// developer may bind.
func TestValidateAcceptsLoopbackPprofAddresses(t *testing.T) {
	for _, address := range []string{"127.0.0.1:6060", "[::1]:6060", "localhost:6060", "LOCALHOST:6060"} {
		o := validOptions()
		o.PprofBindAddress = address
		if err := o.Validate(); err != nil {
			t.Errorf("%s is refused: %v", address, err)
		}
	}
}

func TestValidateImageReference(t *testing.T) {
	d := "@sha256:" + strings.Repeat("0", 64)
	for _, ref := range []string{
		"ghcr.io/av-elier/workerd" + d,
		"ghcr.io/av-elier/workerd:v1.0.0" + d,
		"localhost:5000/name" + d,
		"registry:5000/library/workerd:tag" + d,
		"workerd" + d,
	} {
		if err := ValidateImageReference(ref); err != nil {
			t.Errorf("%s is refused: %v", ref, err)
		}
	}
	for _, ref := range []string{
		"", "ghcr.io/av-elier/workerd:latest", "ghcr.io/av-elier/workerd@sha256:short",
		"ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("A", 64),
		"ghcr.io/av-elier/workerd@" + strings.Repeat("0", 64),
	} {
		if err := ValidateImageReference(ref); err == nil {
			t.Errorf("%s is accepted", ref)
		}
	}
}

func TestLogOptionsWarnsWhenManagedNetworkPolicyDisabled(t *testing.T) {
	o := validOptions()
	o.DisableManagedNetworkPolicy = true
	o.AllowHTTPRegistry = true
	var buf bytes.Buffer
	m, err := New(o, &buf)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	handler := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	m.logOptions(logr.FromSlogHandler(handler), slog.New(handler))
	got := buf.String()
	if !strings.Contains(got, `"level":"WARN"`) || !strings.Contains(got, "--disable-managed-network-policy") {
		t.Fatalf("expected WARN log mentioning --disable-managed-network-policy, got %q", got)
	}
	if !strings.Contains(got, "--allow-http-registry") || !strings.Contains(got, "plain http is forced") {
		t.Fatalf("expected WARN log mentioning --allow-http-registry forcing plain http, got %q", got)
	}
}

func TestDefaultOptions(t *testing.T) {
	o := DefaultOptions()
	if o.StoreProbeInterval != 60*time.Second {
		t.Errorf("the default of the probe interval changed: %s", o.StoreProbeInterval)
	}
	if o.PurgeDeadline != 4*time.Minute+30*time.Second {
		t.Errorf("the default of the purge deadline changed: %s", o.PurgeDeadline)
	}
	if o.RegistryCAKey != "ca.crt" {
		t.Errorf("the default of registry CA key changed: %q", o.RegistryCAKey)
	}
	if o.WorkerConcurrency != 4 || o.StoreConcurrency != 4 {
		t.Errorf("default concurrencies = (%d, %d), want (4, 4)", o.WorkerConcurrency, o.StoreConcurrency)
	}
	if o.MaxConcurrentFleetRollouts != 0 || o.HaltRolloutOnDegraded {
		t.Errorf("default fleet rollout gate = (%d, %v), want (0, false) — the v0.3.0 parity",
			o.MaxConcurrentFleetRollouts, o.HaltRolloutOnDegraded)
	}
	if o.DefaultGateway != "" || o.DefaultGatewaySectionName != "" || o.DefaultRouteDomain != "" || o.DefaultRouteScheme != "https" || o.AllowedRouteDomains != "" || o.AllowedRouteGateways != "" {
		t.Errorf("unexpected route defaults: %+v", o)
	}
	if o.LeaderElect != true || o.LeaderLeaseDuration != 15*time.Second || o.LeaderRenewDeadline != 10*time.Second || o.LeaderRetryPeriod != 2*time.Second {
		t.Errorf("the defaults of the lease changed: %+v", o)
	}
}

// TestValidateAcceptsTheProbeInterval pins the two values the probe
// interval may take besides a longer one: zero, which turns the periodic
// probe off, and five seconds, the smallest accepted.
func TestValidateAcceptsTheProbeInterval(t *testing.T) {
	for _, interval := range []time.Duration{0, 5 * time.Second, time.Hour} {
		options := validOptions()
		options.StoreProbeInterval = interval
		if err := options.Validate(); err != nil {
			t.Errorf("an interval of %s is refused: %v", interval, err)
		}
	}
}

// TestValidateAcceptsFleetRolloutBounds pins the accepted range of
// --max-concurrent-fleet-rollouts: 0 (unbounded, the v0.3.0 parity default),
// 1, and 1000, the largest accepted.
func TestValidateAcceptsFleetRolloutBounds(t *testing.T) {
	for _, bound := range []int{0, 1, 1000} {
		options := validOptions()
		options.MaxConcurrentFleetRollouts = bound
		if err := options.Validate(); err != nil {
			t.Errorf("a bound of %d is refused: %v", bound, err)
		}
	}
	options := validOptions()
	options.HaltRolloutOnDegraded = true
	if err := options.Validate(); err != nil {
		t.Errorf("halt-rollout-on-degraded is refused: %v", err)
	}
}

func TestValidateRouteOptionsBounds(t *testing.T) {
	// Exactly 189 chars fits (63-char generated label + '.' + 189 = 253).
	domain189 := strings.Repeat("a", 62) + "." + strings.Repeat("b", 62) + "." + strings.Repeat("c", 51) + ".example.com"
	if len(domain189) != 189 {
		t.Fatalf("expected len 189, got %d", len(domain189))
	}
	o := validOptions()
	o.DefaultGateway = "gateway-system/shared"
	o.DefaultGatewaySectionName = "https.wildcard"
	o.DefaultRouteDomain = domain189
	o.DefaultRouteScheme = "http"
	o.AllowedRouteDomains = "example.com,workers.example.com"
	o.AllowedRouteGateways = "gateway-system/shared,team-a/edge"
	if err := o.Validate(); err != nil {
		t.Fatalf("valid route options refused: %v", err)
	}
	// 32 entries accepted, 33 rejected for both allowlists.
	var domains32, gateways32 []string
	for i := range 32 {
		domains32 = append(domains32, "d"+strconv.Itoa(i)+".example.com")
		gateways32 = append(gateways32, "ns"+strconv.Itoa(i)+"/gw")
	}
	o = validOptions()
	o.AllowedRouteDomains = strings.Join(domains32, ",")
	o.AllowedRouteGateways = strings.Join(gateways32, ",")
	if err := o.Validate(); err != nil {
		t.Fatalf("32 allowlist entries refused: %v", err)
	}
	o.AllowedRouteDomains += ",extra.example.com"
	if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "--allowed-route-domains") {
		t.Errorf("33 domains accepted: %v", err)
	}
	o = validOptions()
	o.AllowedRouteGateways = strings.Join(append(gateways32, "ns32/gw"), ",")
	if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "--allowed-route-gateways") {
		t.Errorf("33 gateways accepted: %v", err)
	}
}

var (
	testDigestA = "@sha256:" + strings.Repeat("a", 64)
	testDigestB = "@sha256:" + strings.Repeat("b", 64)
	testDigestC = "@sha256:" + strings.Repeat("c", 64)
)

// TestParseWorkerdImageChannelsDefaults pins the defaulting of the parser:
// an empty raw value yields the single stable channel of --workerd-image,
// and a raw value without a stable entry gains one.
func TestParseWorkerdImageChannelsDefaults(t *testing.T) {
	stable := "ghcr.io/av-elier/workerd" + testDigestA
	channels, err := ParseWorkerdImageChannels("", stable)
	if err != nil {
		t.Fatalf("empty raw: %v", err)
	}
	if len(channels) != 1 || channels["stable"] != stable {
		t.Errorf("empty raw = %v, want {stable: %s}", channels, stable)
	}
	channels, err = ParseWorkerdImageChannels("", "")
	if err != nil {
		t.Fatalf("empty raw without default: %v", err)
	}
	if len(channels) != 0 {
		t.Errorf("empty raw without default = %v, want no channels", channels)
	}
	canary := "ghcr.io/av-elier/workerd-canary" + testDigestB
	channels, err = ParseWorkerdImageChannels("canary="+canary, stable)
	if err != nil {
		t.Fatalf("canary only: %v", err)
	}
	if channels["canary"] != canary || channels["stable"] != stable {
		t.Errorf("canary only = %v, want canary and the defaulted stable", channels)
	}
	// A stable entry equal to --workerd-image is accepted.
	channels, err = ParseWorkerdImageChannels("stable="+stable+",canary="+canary, stable)
	if err != nil {
		t.Fatalf("stable equal to the default: %v", err)
	}
	if channels["stable"] != stable || channels["canary"] != canary {
		t.Errorf("stable+canary = %v", channels)
	}
}

// TestParseWorkerdImageChannelsRefuses lists the invalid raw values: a
// duplicate channel, a stable entry that conflicts with --workerd-image, an
// invalid reference, an invalid channel name, too many channels, an empty
// entry, a missing =, and whitespace.
func TestParseWorkerdImageChannelsRefuses(t *testing.T) {
	stable := "ghcr.io/av-elier/workerd" + testDigestA
	canary := "ghcr.io/av-elier/workerd-canary" + testDigestB
	other := "ghcr.io/av-elier/workerd-other" + testDigestC
	tooMany := ""
	for i := 0; i < 17; i++ {
		if i > 0 {
			tooMany += ","
		}
		tooMany += "c" + strconv.Itoa(i) + "=" + canary
	}
	cases := []struct {
		name string
		raw  string
	}{
		{"duplicate channel", "canary=" + canary + ",canary=" + other},
		{"stable conflicts with workerd image", "stable=" + other},
		{"invalid reference", "canary=ghcr.io/av-elier/workerd:latest"},
		{"reference not pinned", "canary=ghcr.io/av-elier/workerd"},
		{"invalid channel name upper case", "Canary=" + canary},
		{"invalid channel name leading dash", "-canary=" + canary},
		{"invalid channel name trailing dash", "canary-=" + canary},
		{"invalid channel name too long", "a123456789012345678901234567890123=" + canary},
		{"too many channels", tooMany},
		{"empty entry", "canary=" + canary + ","},
		{"empty entry leading", ",canary=" + canary},
		{"missing equals", "canary"},
		{"empty reference", "canary="},
		{"whitespace", "canary=" + canary + ", stable=" + stable},
		{"control character", "canary=" + canary + "\t"},
	}
	for _, tc := range cases {
		if _, err := ParseWorkerdImageChannels(tc.raw, stable); err == nil {
			t.Errorf("%s: raw %q is accepted", tc.name, tc.raw)
		}
	}
	// Seventeen entries are one too many; sixteen are accepted.
	sixteen := ""
	for i := 0; i < 16; i++ {
		if i > 0 {
			sixteen += ","
		}
		sixteen += "c" + strconv.Itoa(i) + "=" + canary
	}
	channels, err := ParseWorkerdImageChannels(sixteen, stable)
	if err != nil {
		t.Errorf("sixteen channels are refused: %v", err)
	}
	if len(channels) != 17 { // sixteen named plus the defaulted stable
		t.Errorf("sixteen channels + stable = %d entries, want 17", len(channels))
	}
}

// TestValidateNamesTheChannelsFlag pins that an invalid
// --workerd-image-channels fails validation with an error that names the
// flag, and that an invalid --workerd-image keeps its own clean error.
func TestValidateNamesTheChannelsFlag(t *testing.T) {
	o := validOptions()
	o.WorkerdImageChannels = "stable=" + "ghcr.io/av-elier/other" + testDigestC
	if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "--workerd-image-channels") {
		t.Errorf("a conflicting stable channel is not refused by name: %v", err)
	}
	o = validOptions()
	o.WorkerdImage = "ghcr.io/av-elier/workerd:latest"
	o.WorkerdImageChannels = "canary=also-bad"
	if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "--workerd-image ") || strings.Contains(err.Error(), "--workerd-image-channels") {
		t.Errorf("an invalid --workerd-image must keep its clean error, got: %v", err)
	}
}
