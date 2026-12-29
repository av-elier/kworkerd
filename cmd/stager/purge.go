package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/av-elier/kworkerd/internal/objstore"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func cloneDefaultTransportWithRoots(roots *x509.CertPool) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return tr
}

const (
	defaultS3Region   = "us-east-1"
	defaultGCSBaseURL = "https://storage.googleapis.com"
)

// Unexported test-only overrides so cmd/stager/main_test.go exercises GCS
// happy and error paths against httptest.Server without adding SSRF-able flags
// or environment variables.
var (
	gcsBaseURL     = defaultGCSBaseURL
	gcsTokenURL    = ""
	gcpMetadataURL = ""
)

var (
	purgeValueFlags = map[string]bool{
		stagercontract.FlagBucketPrefix:      true,
		stagercontract.FlagWorkerNamespace:   true,
		stagercontract.FlagWorkerName:        true,
		stagercontract.FlagEndpoint:          true,
		stagercontract.FlagRegion:            true,
		stagercontract.FlagCredsFile:         true,
		stagercontract.FlagCAFile:            true,
		stagercontract.FlagPageSize:          true,
		stagercontract.FlagPurgeDeadline:     true,
		stagercontract.FlagS3AddressingStyle: true,
	}
	purgeBoolFlags = map[string]bool{
		stagercontract.FlagAllowHTTPBucket: true,
	}
)

func runPurge(args []string, stdout, stderr io.Writer) int {
	skipContract, err := checkContractFlag(args, purgeValueFlags, purgeBoolFlags)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "kworkerd-stager: %s\n", formatPurgeError(err))
		return stagercontract.ExitCodeOf(err)
	}

	fs := flag.NewFlagSet(stagercontract.PurgeSubcommand, flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	var contract int
	var bucketPrefix, workerNS, workerName, endpoint, region, credsFile, caFile, purgeDeadlineStr, s3AddressingStyle onceStringFlag
	var pageSize onceInt64Flag
	var allowHTTPBucket onceBoolFlag

	fs.IntVar(&contract, stagercontract.FlagContract, 0, "stager contract version")
	fs.Var(&bucketPrefix, stagercontract.FlagBucketPrefix, "Worker bucket prefix (s3:// or gs:// with trailing slash)")
	fs.Var(&workerNS, stagercontract.FlagWorkerNamespace, "Worker namespace")
	fs.Var(&workerName, stagercontract.FlagWorkerName, "Worker name")
	fs.Var(&endpoint, stagercontract.FlagEndpoint, "optional S3 endpoint URL")
	fs.Var(&region, stagercontract.FlagRegion, "optional S3 region")
	fs.Var(&credsFile, stagercontract.FlagCredsFile, "optional credentials file path")
	fs.Var(&caFile, stagercontract.FlagCAFile, "optional PEM CA bundle file path")
	fs.Var(&pageSize, stagercontract.FlagPageSize, "optional list page size (1..1000)")
	fs.Var(&purgeDeadlineStr, stagercontract.FlagPurgeDeadline, "optional purge deadline duration (15s..1h)")
	fs.Var(&s3AddressingStyle, stagercontract.FlagS3AddressingStyle, "optional S3 addressing style (path or virtual-hosted)")
	fs.Var(&allowHTTPBucket, stagercontract.FlagAllowHTTPBucket, "allow plain HTTP S3 endpoints (dev only)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintln(stderr, "usage: stager purge --contract=<n> --bucket-prefix=<uri/> --worker-namespace=<ns> --worker-name=<name> [--endpoint=<url>] [--region=<region>] [--creds-file=<path>] [--ca-file=<path>] [--allow-http-bucket-endpoints] [--page-size=<1..1000>] [--purge-deadline=<15s..1h>] [--s3-addressing-style=<path|virtual-hosted>]")
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid purge flags")
		return stagercontract.ExitUsage
	}
	if !skipContract && contract != stagercontract.ContractVersion {
		code := stagercontract.ExitContractMismatch
		msg := msgUnsupportedContract
		if contract == 0 {
			code = stagercontract.ExitUsage
			msg = msgInvalidContract
		}
		_, _ = fmt.Fprintf(stderr, "kworkerd-stager: %s\n", msg)
		return code
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: unexpected positional arguments")
		return stagercontract.ExitUsage
	}
	if !bucketPrefix.set || !workerNS.set || !workerName.set {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: missing required purge flags")
		return stagercontract.ExitUsage
	}
	if (endpoint.set && endpoint.val == "") ||
		(region.set && region.val == "") ||
		(credsFile.set && credsFile.val == "") ||
		(caFile.set && caFile.val == "") ||
		(purgeDeadlineStr.set && purgeDeadlineStr.val == "") ||
		(s3AddressingStyle.set && s3AddressingStyle.val == "") {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: empty optional purge flag")
		return stagercontract.ExitUsage
	}
	if s3AddressingStyle.set && s3AddressingStyle.val != stagercontract.S3AddressingPath && s3AddressingStyle.val != stagercontract.S3AddressingVirtualHosted {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid --s3-addressing-style")
		return stagercontract.ExitUsage
	}
	ps := int(stagercontract.DefaultPurgePageSize)
	if pageSize.set {
		if pageSize.val < 1 || pageSize.val > stagercontract.MaxPurgePageSize {
			_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid --page-size")
			return stagercontract.ExitUsage
		}
		ps = int(pageSize.val)
	}
	deadline := stagercontract.DefaultPurgeDeadline
	if purgeDeadlineStr.set {
		d, err := time.ParseDuration(purgeDeadlineStr.val)
		if err != nil || d < stagercontract.MinPurgeDeadline || d > stagercontract.MaxPurgeDeadline {
			_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid --purge-deadline")
			return stagercontract.ExitUsage
		}
		deadline = d
	}

	scheme, bucket, fullPrefix, err := stagercontract.ValidatePurgePrefix(bucketPrefix.val, workerNS.val, workerName.val)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid purge prefix")
		return stagercontract.ExitUsage
	}

	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()

	var res objstore.PurgeResult
	switch scheme {
	case "s3":
		res, err = executePurgeS3(ctx, bucket, fullPrefix, endpoint.val, region.val, credsFile.val, caFile.val, s3AddressingStyle.val, allowHTTPBucket.val, ps)
	case "gs":
		if endpoint.set || region.set || caFile.set || allowHTTPBucket.set || s3AddressingStyle.set {
			_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid flags for gs:// purge")
			return stagercontract.ExitUsage
		}
		res, err = executePurgeGCS(ctx, bucket, fullPrefix, credsFile.val, ps)
	default:
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid purge prefix")
		return stagercontract.ExitUsage
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "kworkerd-stager: %s\n", formatPurgeError(err))
		return stagercontract.ExitCodeOf(err)
	}
	_, _ = fmt.Fprintf(stdout, "purged bucket=%s deleted=%d pages=%d\n", bucket, res.Deleted, res.Pages)
	return stagercontract.ExitOK
}

func executePurgeS3(ctx context.Context, bucket, fullPrefix, endpoint, region, credsFile, caFile, addressingStyle string, allowHTTP bool, pageSize int) (objstore.PurgeResult, error) {
	if region == "" {
		region = defaultS3Region
	}
	target := &objstore.BucketTarget{
		Bucket: bucket,
		Region: region,
	}
	if endpoint == "" {
		target.Scheme = "https"
		target.Host = "s3." + region + ".amazonaws.com"
	} else {
		scheme, host, endpointPath, err := objstore.ParseEndpoint(endpoint, allowHTTP)
		if err != nil {
			if errors.Is(err, objstore.ErrHTTPRefused) {
				return objstore.PurgeResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "plain http S3 endpoint refused"}
			}
			return objstore.PurgeResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid S3 endpoint"}
		}
		target.Scheme = scheme
		target.Host = host
		target.EndpointPath = endpointPath
		target.PathStyle = true
	}
	// An explicit addressing style overrides the endpoint-derived default;
	// omitted keeps the historical behavior (path-style with a custom
	// endpoint, virtual-hosted against AWS).
	switch addressingStyle {
	case stagercontract.S3AddressingPath:
		target.PathStyle = true
	case stagercontract.S3AddressingVirtualHosted:
		target.PathStyle = false
	}

	var roots *x509.CertPool
	if caFile != "" {
		var err error
		roots, err = objstore.LoadCAPool(caFile)
		if err != nil {
			return objstore.PurgeResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: sanitizePurgeErr(err)}
		}
	}
	if roots != nil {
		tr := cloneDefaultTransportWithRoots(roots)
		target.HTTP = &http.Client{Transport: tr}
	}

	var creds objstore.Credentials
	var err error
	if credsFile != "" {
		creds, err = objstore.ParseS3CredentialsFile(credsFile)
	} else {
		creds, err = objstore.LoadAWSPodIdentity(ctx, nil)
	}
	if err != nil {
		return objstore.PurgeResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: sanitizePurgeErr(err)}
	}

	res, err := objstore.PurgeS3(ctx, target, creds, fullPrefix, pageSize)
	if err != nil {
		return objstore.PurgeResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: sanitizePurgeErr(err)}
	}
	return res, nil
}

func executePurgeGCS(ctx context.Context, bucket, fullPrefix, credsFile string, pageSize int) (objstore.PurgeResult, error) {
	var tokenFn func(context.Context) (string, error)
	var invalidateFn func()
	if credsFile != "" {
		sa, err := objstore.ParseServiceAccountFile(credsFile)
		if err != nil {
			return objstore.PurgeResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: sanitizePurgeErr(err)}
		}
		cache := &objstore.TokenCache{TokenURL: gcsTokenURL}
		tokenFn = func(ctx context.Context) (string, error) {
			return cache.Token(ctx, sa)
		}
		invalidateFn = func() {
			cache.Invalidate(sa)
		}
	} else {
		tokenFn = func(ctx context.Context) (string, error) {
			return objstore.LoadGCPMetadataToken(ctx, nil, gcpMetadataURL)
		}
	}
	target := &objstore.GCSTarget{
		BaseURL:         strings.TrimRight(gcsBaseURL, "/"),
		Bucket:          bucket,
		Token:           tokenFn,
		InvalidateToken: invalidateFn,
	}
	res, err := objstore.PurgeGCS(ctx, target, fullPrefix, pageSize)
	if err != nil {
		return objstore.PurgeResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: sanitizePurgeErr(err)}
	}
	return res, nil
}

func sanitizePurgeErr(err error) string {
	var pe *objstore.PurgeError
	if errors.As(err, &pe) {
		return pe.Error()
	}
	return "internal purge error"
}

func formatPurgeError(err error) string {
	var se *stagercontract.StagerError
	if errors.As(err, &se) {
		return se.Msg
	}
	return "internal purge error"
}
