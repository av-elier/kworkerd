package stagercontract

import (
	"errors"
	"strings"
	"testing"
)

func TestContractVersionAndExitCodeToReason(t *testing.T) {
	if ContractVersion != 5 {
		t.Fatalf("ContractVersion = %d, want 5", ContractVersion)
	}
	cases := []struct {
		code   int32
		want   string
		wantOK bool
	}{
		{ExitOK, "", false},
		{ExitFailed, "", false},
		{ExitUsage, "", false},
		{ExitWranglerJsonInvalid, ReasonWranglerJsonInvalid, true},
		{ExitBindingNameConflict, ReasonBindingNameConflict, true},
		{ExitBundleTooLarge, ReasonBundleTooLarge, true},
		{ExitContractMismatch, "", false},
		{ExitDigestMismatch, "", false},
		{99, "", false},
		{137, "", false},
		{143, "", false},
	}
	for _, tc := range cases {
		got, ok := ExitCodeToReason(tc.code)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("ExitCodeToReason(%d) = (%q, %v), want (%q, %v)", tc.code, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestFleetExitCodeToReason(t *testing.T) {
	cases := []struct {
		code   int32
		want   string
		wantOK bool
	}{
		{ExitOK, "", false},
		{ExitFailed, "", false},
		{ExitUsage, "", false},
		{ExitWranglerJsonInvalid, "", false},
		{ExitBindingNameConflict, "", false},
		{ExitBundleTooLarge, "", false},
		{ExitContractMismatch, ReasonStagerContractMismatch, true},
		{ExitDigestMismatch, ReasonDigestMismatch, true},
		{99, "", false},
		{137, "", false},
		{143, "", false},
	}
	for _, tc := range cases {
		got, ok := FleetExitCodeToReason(tc.code)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("FleetExitCodeToReason(%d) = (%q, %v), want (%q, %v)", tc.code, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestValidWorkerName(t *testing.T) {
	for _, ok := range []string{"a", "hello", "my-worker-1", strings.Repeat("a", 50)} {
		if !ValidWorkerName(ok) {
			t.Errorf("ValidWorkerName(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "Upper", "-lead", "trail-", "a_b", "a.b", strings.Repeat("a", 51)} {
		if ValidWorkerName(bad) {
			t.Errorf("ValidWorkerName(%q) = true, want false", bad)
		}
	}
}

func TestCompatibilityDateOrder(t *testing.T) {
	if MinCompatibilityDate != "2021-11-03" {
		t.Fatalf("MinCompatibilityDate = %q, want 2021-11-03", MinCompatibilityDate)
	}
	if MinSecretsStoreCompatibilityDate != "2024-04-03" {
		t.Fatalf("MinSecretsStoreCompatibilityDate = %q, want 2024-04-03", MinSecretsStoreCompatibilityDate)
	}
	if DefaultCompatibilityDate != "2026-12-17" {
		t.Fatalf("DefaultCompatibilityDate = %q, want 2026-12-17", DefaultCompatibilityDate)
	}
	if MinCompatibilityDate >= MinSecretsStoreCompatibilityDate || MinSecretsStoreCompatibilityDate > DefaultCompatibilityDate {
		t.Fatalf("compatibility date order violated: min=%s secretsMin=%s default=%s",
			MinCompatibilityDate, MinSecretsStoreCompatibilityDate, DefaultCompatibilityDate)
	}
}

func TestValidConfigKey(t *testing.T) {
	for _, ok := range []string{"api-token", "db.url", "_ok", "123", ".hidden", "A_B-1.2", strings.Repeat("a", 253)} {
		if !ValidConfigKey(ok) {
			t.Errorf("ValidConfigKey(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", ".", "..", "..foo", "a/b", "a b", "a\\b", strings.Repeat("a", 254)} {
		if ValidConfigKey(bad) {
			t.Errorf("ValidConfigKey(%q) = true, want false", bad)
		}
	}
}

func TestParseAllowedBearerRealms(t *testing.T) {
	if rules, err := ParseAllowedBearerRealms("", false); err != nil || len(rules) != 0 {
		t.Fatalf("empty = (%v, %v)", rules, err)
	}
	rules, err := ParseAllowedBearerRealms("https://auth.corp.example:0443/jwt/auth,https://token.corp.example:8443", false)
	if err != nil || len(rules) != 2 {
		t.Fatalf("valid = (%v, %v)", rules, err)
	}
	if rules[0].Origin != "https://auth.corp.example:443" || rules[0].Path != "/jwt/auth" {
		t.Fatalf("rule[0] = %+v", rules[0])
	}
	if rules[1].Origin != "https://token.corp.example:8443" || rules[1].Path != "" {
		t.Fatalf("rule[1] = %+v", rules[1])
	}
	httpRules, err := ParseAllowedBearerRealms("http://127.0.0.1:9000/tok", true)
	if err != nil || len(httpRules) != 1 || httpRules[0].Origin != "http://127.0.0.1:9000" {
		t.Fatalf("httpRules = (%v, %v)", httpRules, err)
	}
	tooMany := strings.Repeat("https://a.example,", MaxAllowedBearerRealms+1)
	tooMany = strings.TrimSuffix(tooMany, ",")
	for _, tc := range []struct {
		raw       string
		allowHTTP bool
	}{
		{"https://*.corp.example/tok", false},
		{"https://user:pass@auth.corp.example/tok", false},
		{"https://auth.corp.example/tok?a=1", false},
		{"https://auth.corp.example/tok?", false},
		{"https://auth.corp.example/jwt/%61uth", false},
		{"https://auth.corp.example/tok#frag", false},
		{"http://auth.corp.example/tok", false},
		{"https://auth.corp.example/tok", true},
		{"ftp://auth.corp.example/tok", false},
		{"https://auth.corp.example, ", false},
		{"https://auth.corp.example,,https://b.example", false},
		{"https://auth.corp.example:99999/tok", false},
		{tooMany, false},
	} {
		if _, err := ParseAllowedBearerRealms(tc.raw, tc.allowHTTP); err == nil {
			t.Errorf("ParseAllowedBearerRealms(%q, %v) succeeded, want error", tc.raw, tc.allowHTTP)
		}
	}
}

func TestExitCodeOf(t *testing.T) {
	if got := ExitCodeOf(nil); got != ExitOK {
		t.Fatalf("ExitCodeOf(nil) = %d, want %d", got, ExitOK)
	}
	if got := ExitCodeOf(errors.New("boom")); got != ExitFailed {
		t.Fatalf("ExitCodeOf(generic) = %d, want %d", got, ExitFailed)
	}
	if got := ExitCodeOf(&StagerError{Code: ExitWranglerJsonInvalid, Msg: "bad"}); got != ExitWranglerJsonInvalid {
		t.Fatalf("ExitCodeOf(StagerError) = %d, want %d", got, ExitWranglerJsonInvalid)
	}
}

func TestValidatePurgePrefix(t *testing.T) {
	valid := []struct {
		uri, ns, name, wantScheme, wantBucket, wantPrefix string
	}{
		{"s3://my-bucket/tenants/hello/", "tenants", "hello", "s3", "my-bucket", "tenants/hello/"},
		{"s3://my-bucket/cluster-a/prod.v1/tenants/hello/", "tenants", "hello", "s3", "my-bucket", "cluster-a/prod.v1/tenants/hello/"},
		{"gs://my.bucket-1/a/ns-1/w/", "ns-1", "w", "gs", "my.bucket-1", "a/ns-1/w/"},
	}
	for _, tc := range valid {
		sc, b, p, err := ValidatePurgePrefix(tc.uri, tc.ns, tc.name)
		if err != nil {
			t.Errorf("ValidatePurgePrefix(%q, %q, %q) unexpected err: %v", tc.uri, tc.ns, tc.name, err)
			continue
		}
		if sc != tc.wantScheme || b != tc.wantBucket || p != tc.wantPrefix {
			t.Errorf("got (%q,%q,%q), want (%q,%q,%q)", sc, b, p, tc.wantScheme, tc.wantBucket, tc.wantPrefix)
		}
	}

	invalid := []struct {
		name, uri, ns, worker string
	}{
		{"empty", "", "ns", "w1"},
		{"wrong scheme", "https://mybucket/ns/w1/", "ns", "w1"},
		{"missing trailing slash", "s3://mybucket/ns/w1", "ns", "w1"},
		{"whole bucket", "s3://mybucket/", "ns", "w1"},
		{"base only", "s3://mybucket/base/", "ns", "w1"},
		{"cross-ns suffix bad-ns", "s3://mybucket/bad-ns/hello/", "ns", "hello"},
		{"cross-ns suffix notns", "s3://mybucket/base/notns/w1/", "ns", "w1"},
		{"double slash", "s3://mybucket/base//ns/w1/", "ns", "w1"},
		{"dotdot", "s3://mybucket/../ns/w1/", "ns", "w1"},
		{"dotdot in segment", "s3://mybucket/a..b/ns/w1/", "ns", "w1"},
		{"dot segment", "s3://mybucket/./ns/w1/", "ns", "w1"},
		{"backslash", `s3://mybucket/a\b/ns/w1/`, "ns", "w1"},
		{"query", "s3://mybucket/ns/w1/?x=1", "ns", "w1"},
		{"fragment", "s3://mybucket/ns/w1/#f", "ns", "w1"},
		{"userinfo at", "s3://user@mybucket/ns/w1/", "ns", "w1"},
		{"colon", "s3://mybucket:9000/ns/w1/", "ns", "w1"},
		{"percent encoded slash", "s3://mybucket/base%2Fns/w1/", "ns", "w1"},
		{"percent sign", "s3://mybucket/a%20b/ns/w1/", "ns", "w1"},
		{"space", "s3://mybucket/a b/ns/w1/", "ns", "w1"},
		{"control char", "s3://mybucket/a\nb/ns/w1/", "ns", "w1"},
		{"bad bucket short", "s3://ab/ns/w1/", "ns", "w1"},
		{"bad bucket upper", "s3://MyBucket/ns/w1/", "ns", "w1"},
		{"bad base segment leading dot", "s3://mybucket/.hidden/ns/w1/", "ns", "w1"},
		{"bad namespace upper", "s3://mybucket/NS/w1/", "NS", "w1"},
		{"bad worker name", "s3://mybucket/ns/Bad/", "ns", "Bad"},
	}
	for _, tc := range invalid {
		if _, _, _, err := ValidatePurgePrefix(tc.uri, tc.ns, tc.worker); err == nil {
			t.Errorf("%s: ValidatePurgePrefix(%q, %q, %q) = nil, want error", tc.name, tc.uri, tc.ns, tc.worker)
		}
	}
}
