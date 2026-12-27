// Package objstore implements pure-stdlib S3 and GCS signing, endpoint
// validation, credential/CA loading, and bounded prefix purge shared by
// internal/controller/storeprobe.go and cmd/stager. It imports zero Kubernetes
// packages.
package objstore

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrHTTPRefused is returned for an http:// endpoint when plain HTTP is not
// permitted. No network request is made.
var ErrHTTPRefused = errors.New("the endpoint of the store is on http, which the manager allows only with --allow-http-bucket-endpoints")

// errRedirectRefused marks a redirect rejected by CheckRedirect without
// following it or reading its body.
var errRedirectRefused = errors.New("redirect refused")

// ProbeError says which step of a store probe failed and how the server
// answered. Message holds nothing that varies between two probes of one store.
// CredentialsRefused is set when the server answered that the credentials are
// not accepted.
type ProbeError struct {
	Step               string
	Status             string
	CredentialsRefused bool
}

func (e *ProbeError) Error() string {
	return "the " + e.Step + " of the probe " + e.Status
}

// StatusError builds a ProbeError from the HTTP status code a server returned.
func StatusError(step string, status int) *ProbeError {
	return &ProbeError{
		Step:               step,
		Status:             fmt.Sprintf("answered HTTP %d", status),
		CredentialsRefused: status == http.StatusUnauthorized || status == http.StatusForbidden,
	}
}

// PurgeError carries a fixed sanitized step and status for prefix purge and
// credential/CA loading failures. It never holds URLs, object keys, tokens,
// secrets, query values, or response bodies.
type PurgeError struct {
	Step   string
	Status string
}

func (e *PurgeError) Error() string {
	return "purge " + e.Step + " " + e.Status
}

func purgeStatusError(step string, status int) *PurgeError {
	return &PurgeError{
		Step:   step,
		Status: fmt.Sprintf("answered HTTP %d", status),
	}
}
