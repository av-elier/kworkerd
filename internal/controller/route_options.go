package controller

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// DefaultRouteScheme is the default URL scheme written into
	// Worker.status.url when neither spec.route.scheme nor
	// --default-route-scheme is set.
	DefaultRouteScheme = "https"

	// MaxRouteDomainLength caps --default-route-domain so the longest
	// generated hostname (<50-char name>-<12-char hash>.<domain>) stays
	// within the 253-character DNS-1123 subdomain limit (63 + 1 + 189 = 253).
	MaxRouteDomainLength = 189

	// MaxAllowedRouteEntries bounds --allowed-route-domains and
	// --allowed-route-gateways.
	MaxAllowedRouteEntries = 32
)

// dnsLabelPattern matches a lowercase RFC 1123 DNS label (1..63 chars).
var dnsLabelPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// GatewayRef identifies a Gateway object by namespace and name.
type GatewayRef struct {
	Namespace string
	Name      string
}

// String formats ref as "<namespace>/<name>".
func (r GatewayRef) String() string {
	return r.Namespace + "/" + r.Name
}

// ParseGatewayRef parses "<namespace>/<name>" into a validated GatewayRef.
func ParseGatewayRef(raw string) (GatewayRef, error) {
	ns, name, ok := strings.Cut(raw, "/")
	if !ok || strings.Contains(name, "/") {
		return GatewayRef{}, fmt.Errorf("must be <namespace>/<name>")
	}
	if ns == "" || name == "" {
		return GatewayRef{}, fmt.Errorf("must be <namespace>/<name>")
	}
	if len(ns) > 63 || !dnsLabelPattern.MatchString(ns) {
		return GatewayRef{}, fmt.Errorf("namespace %q must be a lowercase DNS-1123 label", ns)
	}
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return GatewayRef{}, fmt.Errorf("name %q is not a valid DNS-1123 subdomain: %s", name, strings.Join(errs, ", "))
	}
	return GatewayRef{Namespace: ns, Name: name}, nil
}

// ValidateSectionName validates a Gateway API listener sectionName.
func ValidateSectionName(name string) error {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("must be a lowercase DNS-1123 subdomain: %s", strings.Join(errs, ", "))
	}
	return nil
}

// ValidateRouteDomain validates a lowercase FQDN route domain (at least one
// dot, no leading "*.", no trailing ".", every label <= 63 chars). When
// maxLen > 0, len(domain) must not exceed maxLen.
func ValidateRouteDomain(domain string, maxLen int) error {
	if domain == "" {
		return fmt.Errorf("must not be empty")
	}
	if strings.HasPrefix(domain, "*.") {
		return fmt.Errorf("must not start with \"*.\"")
	}
	if strings.HasSuffix(domain, ".") {
		return fmt.Errorf("must not end with \".\"")
	}
	if maxLen > 0 && len(domain) > maxLen {
		return fmt.Errorf("length %d exceeds maximum %d", len(domain), maxLen)
	}
	if !strings.Contains(domain, ".") {
		return fmt.Errorf("must contain at least one dot")
	}
	if errs := validation.IsDNS1123Subdomain(domain); len(errs) > 0 {
		return fmt.Errorf("must be a lowercase DNS-1123 subdomain: %s", strings.Join(errs, ", "))
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) > 63 || !dnsLabelPattern.MatchString(label) {
			return fmt.Errorf("label %q must be a lowercase DNS-1123 label (1..63 chars)", label)
		}
	}
	return nil
}

// ValidateRouteScheme accepts "http" or "https".
func ValidateRouteScheme(scheme string) error {
	switch scheme {
	case "http", "https":
		return nil
	default:
		return fmt.Errorf("must be \"http\" or \"https\"")
	}
}

// ParseAllowedRouteDomains parses a comma-separated list of up to 32 unique
// lowercase route domains. Exact apex matches are allowed only when explicitly
// listed here.
func ParseAllowedRouteDomains(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	entries := strings.Split(raw, ",")
	if len(entries) > MaxAllowedRouteEntries {
		return nil, fmt.Errorf("at most %d domains are accepted, got %d", MaxAllowedRouteEntries, len(entries))
	}
	seen := make(map[string]struct{}, len(entries))
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry == "" {
			return nil, fmt.Errorf("empty entry in %q", raw)
		}
		for _, c := range entry {
			if unicode.IsSpace(c) || unicode.IsControl(c) {
				return nil, fmt.Errorf("entry %q contains whitespace or control characters", entry)
			}
		}
		if err := ValidateRouteDomain(entry, 253); err != nil {
			return nil, fmt.Errorf("domain %q: %w", entry, err)
		}
		if _, dup := seen[entry]; dup {
			return nil, fmt.Errorf("duplicate domain %q", entry)
		}
		seen[entry] = struct{}{}
		out = append(out, entry)
	}
	return out, nil
}

// ParseAllowedRouteGateways parses a comma-separated list of up to 32 unique
// "<namespace>/<name>" Gateway references.
func ParseAllowedRouteGateways(raw string) ([]GatewayRef, error) {
	if raw == "" {
		return nil, nil
	}
	entries := strings.Split(raw, ",")
	if len(entries) > MaxAllowedRouteEntries {
		return nil, fmt.Errorf("at most %d gateways are accepted, got %d", MaxAllowedRouteEntries, len(entries))
	}
	seen := make(map[string]struct{}, len(entries))
	out := make([]GatewayRef, 0, len(entries))
	for _, entry := range entries {
		if entry == "" {
			return nil, fmt.Errorf("empty entry in %q", raw)
		}
		for _, c := range entry {
			if unicode.IsSpace(c) || unicode.IsControl(c) {
				return nil, fmt.Errorf("entry %q contains whitespace or control characters", entry)
			}
		}
		ref, err := ParseGatewayRef(entry)
		if err != nil {
			return nil, fmt.Errorf("gateway %q: %w", entry, err)
		}
		if _, dup := seen[entry]; dup {
			return nil, fmt.Errorf("duplicate gateway %q", entry)
		}
		seen[entry] = struct{}{}
		out = append(out, ref)
	}
	return out, nil
}
