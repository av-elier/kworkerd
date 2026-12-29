package controller

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/objstore"
)

// probeKey is the path of the object of the probe, under the base
// prefix of the bucket.
const probeKey = "_kworkerd-probe/controller"

// probeBody is what the probe writes: short, and the same on every
// run.
const probeBody = "kworkerd-probe"

// A request of the probe has probeRequestTimeout to answer, and the
// six requests of one probe share probeDeadline. A test shortens both.
var (
	probeRequestTimeout = 5 * time.Second
	probeDeadline       = 10 * time.Second
)

// Type aliases preserving the controller package's existing public surface
// while sharing one pure-stdlib implementation with cmd/stager.
type (
	ProbeError     = objstore.ProbeError
	BucketTarget   = objstore.BucketTarget
	GCSTarget      = objstore.GCSTarget
	Credentials    = objstore.Credentials
	ProbeResult    = objstore.ProbeResult
	ServiceAccount = objstore.ServiceAccount
	TokenCache     = objstore.TokenCache
)

// errHTTPRefused is returned for an endpoint on http where the flag
// does not allow one. No request is made.
var errHTTPRefused = objstore.ErrHTTPRefused

// ParseServiceAccount reads the JSON of a service-account key.
func ParseServiceAccount(data string) (*ServiceAccount, error) {
	return objstore.ParseServiceAccount(data)
}

// SignAssertion signs the JWT of a service account.
func SignAssertion(account *ServiceAccount, audience string, now time.Time) (string, error) {
	return objstore.SignAssertion(account, audience, now)
}

// statusError builds the error of a step from the status the server
// answered.
func statusError(step string, status int) *ProbeError {
	return objstore.StatusError(step, status)
}

// signS3 preserves the 10-argument wrapper used by storeprobe_test.go.
func signS3(method, host, path string, headers map[string]string, body []byte, accessKey, secretKey, region, service string, now time.Time) (string, string) {
	return objstore.SignS3(method, host, path, "", headers, body, accessKey, secretKey, region, service, now)
}

// s3AddressingStyle returns the effective S3 addressing style of a store:
// "Auto" (historical behavior: path-style with a custom endpoint,
// virtual-hosted against AWS), "Path", or "VirtualHosted".
func s3AddressingStyle(store *v1alpha1.ClusterStore) string {
	if store.Spec.S3 != nil && store.Spec.S3.AddressingStyle != nil {
		switch *store.Spec.S3.AddressingStyle {
		case "Path":
			return "Path"
		case "VirtualHosted":
			return "VirtualHosted"
		}
	}
	return "Auto"
}

// Targets read the targets of a store from its spec. region is the
// region to sign with when the store names none. roots holds the
// certificates to trust in addition to the system roots: the CA
// bundle of the store, or nil. allowHTTP permits an endpoint on
// http, for development.
func Targets(store *v1alpha1.ClusterStore, region string, roots *x509.CertPool, allowHTTP bool) (*BucketTarget, *GCSTarget, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if roots != nil {
		transport.TLSClientConfig = tlsConfigWithRoots(roots).TLSClientConfig
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   probeRequestTimeout,
		// A redirect would carry the signed headers to another server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	bucket := strings.TrimSuffix(store.Spec.Bucket, "/")
	switch {
	case strings.HasPrefix(bucket, "s3://"):
		name, base, _ := strings.Cut(strings.TrimPrefix(bucket, "s3://"), "/")
		target := &BucketTarget{Bucket: name, Base: base, Region: region, HTTP: client}
		if store.Spec.Region != nil && *store.Spec.Region != "" {
			target.Region = *store.Spec.Region
		}
		endpoint := ""
		if store.Spec.Endpoint != nil {
			endpoint = *store.Spec.Endpoint
		}
		style := s3AddressingStyle(store)
		if endpoint == "" {
			target.Scheme, target.Host = "https", "s3."+target.Region+".amazonaws.com"
			target.PathStyle = style == "Path"
			return target, nil, nil
		}
		scheme, host, endpointPath, err := objstore.ParseEndpoint(endpoint, allowHTTP)
		if err != nil {
			return nil, nil, err
		}
		target.Scheme, target.Host, target.EndpointPath = scheme, host, endpointPath
		target.PathStyle = style != "VirtualHosted"
		return target, nil, nil
	case strings.HasPrefix(bucket, "gs://"):
		name, base, _ := strings.Cut(strings.TrimPrefix(bucket, "gs://"), "/")
		return nil, &GCSTarget{BaseURL: "https://storage.googleapis.com", Bucket: name, Base: base, HTTP: client}, nil
	}
	return nil, nil, errors.New("the bucket of the store is neither s3:// nor gs://")
}

// ProbeS3 runs the conditional writes workerd needs against the S3 API
// of a bucket, on one object, and removes the object. Four requests
// must succeed and two must be refused: a server that answers 200 to
// every write does not honour conditional writes.
func ProbeS3(ctx context.Context, target *BucketTarget, credentials Credentials) ProbeResult {
	accessKey, secretKey := credentials["AWS_ACCESS_KEY_ID"], credentials["AWS_SECRET_ACCESS_KEY"]
	if accessKey == "" || secretKey == "" {
		return ProbeResult{Message: "AWS_ACCESS_KEY_ID or AWS_SECRET_ACCESS_KEY is not set"}
	}
	sessionToken := credentials["AWS_SESSION_TOKEN"]
	object := probeKey
	if target.Base != "" {
		object = target.Base + "/" + object
	}
	request := func(ctx context.Context, method string, headers map[string]string, body []byte) (int, http.Header, error) {
		return target.Do(ctx, method, object, nil, accessKey, secretKey, sessionToken, headers, body)
	}
	ctx, cancel := context.WithTimeout(ctx, probeDeadline)
	defer cancel()

	read := func(ctx context.Context) (int, string, error) {
		status, header, err := request(ctx, http.MethodGet, nil, nil)
		switch {
		case err != nil:
			return 0, "", err
		case status == http.StatusNotFound:
			return status, "", nil
		case status == http.StatusOK:
			return status, header.Get("ETag"), nil
		}
		return status, "", statusError("read", status)
	}
	_, etag, err := read(ctx)
	if err != nil {
		return probeFailure(err)
	}

	write := func(ctx context.Context, headers map[string]string) (int, http.Header, error) {
		return request(ctx, http.MethodPut, headers, []byte(probeBody))
	}
	for attempt := 0; attempt < 2; attempt++ {
		headers := map[string]string{"If-None-Match": "*"}
		if etag != "" {
			headers = map[string]string{"If-Match": etag}
		}
		status, header, err := write(ctx, headers)
		if err != nil {
			return probeFailure(err)
		}
		if status == http.StatusOK {
			etag = header.Get("ETag")
			break
		}
		if status != http.StatusPreconditionFailed || attempt == 1 {
			return probeFailure(statusError("conditional put", status))
		}
		_, etag, err = read(ctx)
		if err != nil {
			return probeFailure(err)
		}
	}
	if etag == "" {
		return ProbeResult{Message: "the conditional put answered 200 without an ETag"}
	}

	for _, refused := range []struct {
		step    string
		headers map[string]string
	}{
		{"create-only put that must be refused", map[string]string{"If-None-Match": "*"}},
		{"compare-and-swap put on a stale ETag that must be refused", map[string]string{"If-Match": `"kworkerd-probe-stale"`}},
	} {
		status, _, err := write(ctx, refused.headers)
		if err != nil {
			return probeFailure(err)
		}
		if status != http.StatusPreconditionFailed {
			return probeFailure(statusError(refused.step, status))
		}
	}

	status, header, err := write(ctx, map[string]string{"If-Match": etag})
	if err != nil {
		return probeFailure(err)
	}
	if status != http.StatusOK || header.Get("ETag") == "" {
		return probeFailure(statusError("compare-and-swap put", status))
	}
	status, _, err = request(ctx, http.MethodDelete, map[string]string{"If-Match": header.Get("ETag")}, nil)
	if err != nil {
		return probeFailure(err)
	}
	if status != http.StatusNoContent && status != http.StatusOK {
		return probeFailure(statusError("conditional delete", status))
	}
	return ProbeResult{OK: true}
}

// probeFailure never exposes raw non-ProbeError strings (URLs, tokens, or
// transport internals).
func probeFailure(err error) ProbeResult {
	var probe *ProbeError
	if errors.As(err, &probe) {
		return ProbeResult{CredentialsRefused: probe.CredentialsRefused, Message: probe.Error()}
	}
	return ProbeResult{Message: "the probe failed"}
}

// ProbeGCS runs the conditional writes workerd needs against the JSON
// API of a bucket, on one object, and removes the object.
func ProbeGCS(ctx context.Context, target *GCSTarget) ProbeResult {
	object := probeKey
	if target.Base != "" {
		object = target.Base + "/" + object
	}
	ctx, cancel := context.WithTimeout(ctx, probeDeadline)
	defer cancel()
	token, err := target.Token(ctx)
	if err != nil {
		return probeFailure(err)
	}
	return probeGCSWithToken(ctx, target, object, token)
}
