package controller

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

func tlsConfigWithRoots(roots *x509.CertPool) *http.Transport {
	return &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}
}

func probeGCSWithToken(ctx context.Context, target *GCSTarget, object, token string) ProbeResult {
	do := func(ctx context.Context, method, path string, query url.Values, body io.Reader) (int, string, error) {
		req, err := http.NewRequestWithContext(ctx, method, target.BaseURL+path+"?"+query.Encode(), body)
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/octet-stream")
		}
		resp, err := target.HTTP.Do(req)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return 0, "", &ProbeError{Step: "request", Status: "did not answer in time or could not be reached"}
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return resp.StatusCode, "", nil
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		var metadata struct {
			Generation string `json:"generation"`
		}
		_ = json.Unmarshal(data, &metadata)
		return resp.StatusCode, metadata.Generation, nil
	}
	upload := func(ctx context.Context, precondition string) (int, string, error) {
		query := url.Values{"uploadType": {"media"}, "name": {object}}
		if precondition != "" {
			query.Set("ifGenerationMatch", precondition)
		}
		return do(ctx, http.MethodPost, "/upload/storage/v1/b/"+target.Bucket+"/o", query, strings.NewReader(probeBody))
	}
	read := func(ctx context.Context) (int, string, error) {
		status, generation, err := do(ctx, http.MethodGet, "/storage/v1/b/"+target.Bucket+"/o/"+url.PathEscape(object), url.Values{}, nil)
		switch {
		case err != nil:
			return 0, "", err
		case status == http.StatusNotFound:
			return status, "", nil
		case status == http.StatusOK && generation != "":
			return status, generation, nil
		}
		return status, "", statusError("read", status)
	}
	_, generation, err := read(ctx)
	if err != nil {
		return probeFailure(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		precondition := "0"
		if generation != "" {
			precondition = generation
		}
		status, written, err := upload(ctx, precondition)
		if err != nil {
			return probeFailure(err)
		}
		if status == http.StatusOK && written != "" {
			generation = written
			break
		}
		if status != http.StatusPreconditionFailed || attempt == 1 {
			return probeFailure(statusError("conditional upload", status))
		}
		_, generation, err = read(ctx)
		if err != nil {
			return probeFailure(err)
		}
	}
	staleGen := "1"
	if generation == "1" {
		staleGen = "2"
	}
	for _, refused := range []struct {
		step         string
		precondition string
	}{
		{"create-only upload that must be refused", "0"},
		{"upload on a stale generation that must be refused", staleGen},
	} {
		status, _, err := upload(ctx, refused.precondition)
		if err != nil {
			return probeFailure(err)
		}
		if status != http.StatusPreconditionFailed {
			return probeFailure(statusError(refused.step, status))
		}
	}
	status, generation, err := upload(ctx, generation)
	if err != nil {
		return probeFailure(err)
	}
	if status != http.StatusOK || generation == "" {
		return probeFailure(statusError("upload that replaces the generation", status))
	}
	status, _, err = do(ctx, http.MethodDelete, "/storage/v1/b/"+target.Bucket+"/o/"+url.PathEscape(object), url.Values{"ifGenerationMatch": {generation}}, nil)
	if err != nil {
		return probeFailure(err)
	}
	if status != http.StatusNoContent && status != http.StatusOK {
		return probeFailure(statusError("conditional delete", status))
	}
	return ProbeResult{OK: true}
}
