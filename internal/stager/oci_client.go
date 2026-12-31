package stager

import (
	"crypto/x509"

	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// OCIRepositoryOptions configures a hardened remote.Repository built with the
// exact same originGuardTransport, fail-closed WWW-Authenticate parser,
// Bearer realm allowlist, custom CA pool (bounded non-symlink 1 MiB read,
// TLS >= 1.2), and cross-origin redirect Authorization stripping used by
// StageOCI.
type OCIRepositoryOptions struct {
	AllowHTTP           bool
	RegistryCAFile      string
	AllowedBearerRealms string
}

// NewOCIRepositoryWithOptions builds an oras-go remote.Repository reusing all
// stager transport and auth guards so CLI pushes inherit the same security
// boundary as in-cluster pulls.
func NewOCIRepositoryWithOptions(ref registry.Reference, pullCreds map[string]auth.Credential, opts OCIRepositoryOptions) (*remote.Repository, error) {
	extraRealms, err := stagercontract.ParseAllowedBearerRealms(opts.AllowedBearerRealms, opts.AllowHTTP)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid allowed-bearer-realms"}
	}
	var roots *x509.CertPool
	if opts.RegistryCAFile != "" {
		roots, err = loadRegistryCAPool(opts.RegistryCAFile)
		if err != nil {
			return nil, err
		}
	}
	return newOCIRepositoryWithOptions(ref, pullCreds, opts.AllowHTTP, roots, extraRealms)
}

// ParseDockerConfigStatic parses a Docker/Podman config JSON strictly using
// auth.go's parser without executing any credential helper binaries.
func ParseDockerConfigStatic(raw []byte, targetLookupKey string) (creds map[string]auth.Credential, totalEntries int, targetNeedsHelper bool, err error) {
	return parseDockerConfig(raw, targetLookupKey)
}

// NormalizeLookupHost canonicalizes a registry authority (host[:port]) to
// match the keys returned by ParseDockerConfigStatic.
func NormalizeLookupHost(registryHost string, plainHTTP bool) string {
	return normalizeLookupHost(registryHost, plainHTTP)
}
