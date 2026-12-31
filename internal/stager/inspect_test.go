package stager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestInspectConfigParityWithValidateAndNormalize(t *testing.T) {
	const canary = "CANARY_SECRET_XYZ_9876"
	cases := []struct {
		name   string
		raw    string
		inline bool
	}{
		{"valid oci minimal", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`, false},
		{"valid oci assets trailing slash", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","assets":{"directory":"./public/"}}`, false},
		{"valid oci deploy-only keys", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","observability":{},"routes":[],"account_id":"123"}`, false},
		{"valid inline default date", `{"vars":{"FOO":"bar"}}`, true},
		{"inline assets rejected", `{"assets":{"directory":"./public"}}`, true},
		{"missing no_bundle oci", `{"main":"index.js","compatibility_date":"2026-12-17"}`, false},
		{"missing compat date oci", `{"main":"index.js","no_bundle":true}`, false},
		{"secrets_store floor rejected", `{"main":"index.js","no_bundle":true,"compatibility_date":"2024-04-02","secrets_store_secrets":[{"binding":"A","store_id":"s","secret_name":"a"}]}`, false},
		{"secrets_store floor accepted", `{"main":"index.js","no_bundle":true,"compatibility_date":"2024-04-03","secrets_store_secrets":[{"binding":"A","store_id":"s","secret_name":"a"}]}`, false},
		{"known unsupported keys", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","rules":[],"secrets":{},"services":[]}`, false},
		{"unknown canary key", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","` + canary + `":"` + canary + `"}`, false},
		{"dup vars conflict", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","vars":{"A":"` + canary + `","A":"2"}}`, false},
		{"bad trigger cron", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","triggers":{"crons":["bad"]}}`, false},
		{"invalid vars key", `{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","vars":{"1BAD":"` + canary + `"}}`, false},
		{"syntax error canary", `{bad "` + canary + `": 1}`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, vErr := ValidateAndNormalizeConfig([]byte(tc.raw), ConfigOptions{
				WorkerName:               "demo-app",
				Inline:                   tc.inline,
				ReportAllUnsupportedKeys: true,
			})
			rep := InspectConfig([]byte(tc.raw), ConfigOptions{
				WorkerName: "demo-app",
				Inline:     tc.inline,
			})
			if (vErr == nil) != rep.OK {
				t.Fatalf("parity mismatch: vErr=%v rep.OK=%v findings=%+v", vErr, rep.OK, rep.Findings)
			}
			if vErr != nil {
				wantCode := stagercontract.ExitCodeOf(vErr)
				hasCode := false
				for _, f := range rep.Findings {
					if f.Severity == "error" && f.Code == wantCode {
						hasCode = true
					}
					if strings.Contains(f.Message, canary) || strings.Contains(f.Key, canary) || strings.Contains(f.Hint, canary) {
						t.Fatalf("canary leaked in finding: %+v", f)
					}
				}
				if !hasCode {
					t.Fatalf("expected error code %d in findings %+v (vErr=%v)", wantCode, rep.Findings, vErr)
				}
			}
			rawJSON, _ := json.Marshal(rep.Findings)
			if strings.Contains(string(rawJSON), canary) {
				t.Fatalf("canary leaked in serialized findings: %s", string(rawJSON))
			}
		})
	}
}

func TestInspectConfigHelpersAndStripJSONC(t *testing.T) {
	if !IsAllowedWranglerKey("durable_objects") || IsAllowedWranglerKey("services") {
		t.Fatal("IsAllowedWranglerKey mismatch")
	}
	if !IsDeployOnlyWranglerKey("routes") || IsDeployOnlyWranglerKey("durable_objects") {
		t.Fatal("IsDeployOnlyWranglerKey mismatch")
	}
	if !IsKnownUnsupportedWranglerKey("services") || IsKnownUnsupportedWranglerKey("main") {
		t.Fatal("IsKnownUnsupportedWranglerKey mismatch")
	}
	stripped, err := StripJSONC([]byte("{ // comment\n \"a\": 1, }"))
	if err != nil {
		t.Fatalf("StripJSONC: %v", err)
	}
	var m map[string]int
	if err := json.Unmarshal(stripped, &m); err != nil || m["a"] != 1 {
		t.Fatalf("stripped invalid: %q err=%v", string(stripped), err)
	}
	rep := InspectConfig([]byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17"}`), ConfigOptions{WorkerName: "BAD_NAME"})
	if rep.OK || len(rep.Findings) != 1 || rep.Findings[0].Code != stagercontract.ExitUsage {
		t.Fatalf("expected invalid worker name usage error, got %+v", rep)
	}
}

func TestNewOCIRepositoryWithOptionsBlocksUntrustedRealmOnPush(t *testing.T) {
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("untrusted realm must never be contacted: %s", r.URL.String())
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer evil.Close()

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+evil.URL+`/token",service="reg",scope="repository:acme/app:pull,push"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer reg.Close()

	host := strings.TrimPrefix(reg.URL, "http://")
	ref, err := registry.ParseReference(host + "/acme/app:latest")
	if err != nil {
		t.Fatal(err)
	}
	lookup := NormalizeLookupHost(host, true)
	creds := map[string]auth.Credential{lookup: {Username: "alice", Password: "secret"}}
	repo, err := NewOCIRepositoryWithOptions(ref, creds, OCIRepositoryOptions{AllowHTTP: true})
	if err != nil {
		t.Fatalf("NewOCIRepositoryWithOptions: %v", err)
	}
	body := []byte("blob")
	desc := content.NewDescriptorFromBytes("application/octet-stream", body)
	err = repo.Blobs().Push(context.Background(), desc, bytes.NewReader(body))
	if err == nil || !strings.Contains(err.Error(), "untrusted bearer") {
		t.Fatalf("expected untrusted bearer realm error on push, got %v", err)
	}
}

func TestParseDockerConfigStaticResilience(t *testing.T) {
	raw := []byte(`{"credsStore":"missing-helper","auths":{"ghcr.io":{},"127.0.0.1:5000":{"auth":"dXNlcjpwYXNz"}}}`)
	creds, count, needsHelper, err := ParseDockerConfigStatic(raw, "127.0.0.1:5000")
	if err != nil {
		t.Fatalf("ParseDockerConfigStatic: %v", err)
	}
	if count != 2 || needsHelper {
		t.Fatalf("count=%d needsHelper=%v, want 2 false", count, needsHelper)
	}
	if creds["127.0.0.1:5000"].Username != "user" {
		t.Fatalf("static cred missing: %+v", creds)
	}
	_, _, ghcrNeedsHelper, err := ParseDockerConfigStatic(raw, "ghcr.io")
	if err != nil || !ghcrNeedsHelper {
		t.Fatalf("expected ghcr.io needsHelper=true, got %v err=%v", ghcrNeedsHelper, err)
	}
}
