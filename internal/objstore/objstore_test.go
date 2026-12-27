package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEncodeCanonicalQueryAndSignS3(t *testing.T) {
	if got := EncodeCanonicalQuery(nil); got != "" {
		t.Fatalf("empty = %q, want empty", got)
	}
	q := url.Values{
		"prefix":             {"a b/c+d=e~f"},
		"list-type":          {"2"},
		"continuation-token": {"tok+1/2=3"},
		"dup":                {"b", "a"},
		"k space":            {"v"},
	}
	got := EncodeCanonicalQuery(q)
	want := "continuation-token=tok%2B1%2F2%3D3&dup=a&dup=b&k%20space=v&list-type=2&prefix=a%20b%2Fc%2Bd%3De~f"
	if got != want {
		t.Fatalf("EncodeCanonicalQuery = %q, want %q", got, want)
	}
	if strings.Contains(got, "+") || strings.Contains(got, "%7E") {
		t.Fatalf("non-SigV4 encoding in %q", got)
	}

	var seenRawQuery, seenAuth string
	target := &BucketTarget{
		Scheme:    "https",
		Host:      "s3.us-east-1.amazonaws.com",
		PathStyle: false,
		Bucket:    "mybucket",
		Region:    "us-east-1",
		HTTP: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			seenRawQuery = req.URL.RawQuery
			seenAuth = req.Header.Get("Authorization")
			if req.URL.EscapedPath() != "/" {
				t.Errorf("virtual-hosted list EscapedPath = %q, want /", req.URL.EscapedPath())
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		})},
	}
	if _, _, err := target.Do(t.Context(), http.MethodGet, "", q, "ak", "sk", "st", nil, nil); err != nil {
		t.Fatal(err)
	}
	if seenRawQuery != want {
		t.Fatalf("wire RawQuery = %q, want %q", seenRawQuery, want)
	}
	if !strings.Contains(seenAuth, "x-amz-security-token") {
		t.Fatalf("Authorization missing x-amz-security-token: %q", seenAuth)
	}

	// Verify SignS3 actually hashes canonicalQuery into the signature.
	fixedNow := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	sigEmpty, _ := SignS3(http.MethodGet, "mybucket.s3.us-east-1.amazonaws.com", "/", "", map[string]string{}, nil, "ak", "sk", "us-east-1", "s3", fixedNow)
	sigQuery, _ := SignS3(http.MethodGet, "mybucket.s3.us-east-1.amazonaws.com", "/", "prefix=a%20b", map[string]string{}, nil, "ak", "sk", "us-east-1", "s3", fixedNow)
	if sigEmpty == sigQuery {
		t.Fatalf("SignS3 ignored canonicalQuery: both produced %q", sigEmpty)
	}
}

func TestParseEndpointRejectsUserinfoAndHTTP(t *testing.T) {
	if _, _, _, err := ParseEndpoint("https://user:pass@example.com/s3", true); err == nil {
		t.Fatal("expected userinfo rejection")
	}
	if _, _, _, err := ParseEndpoint("http://example.com/s3", false); !errors.Is(err, ErrHTTPRefused) {
		t.Fatalf("got %v, want ErrHTTPRefused", err)
	}
	if _, _, _, err := ParseEndpoint("https://example.com/s3?a=1", false); err == nil {
		t.Fatal("expected query rejection")
	}
	if _, _, _, err := ParseEndpoint("https://example.com/s3#frag", false); err == nil {
		t.Fatal("expected fragment rejection")
	}
	s, h, p, err := ParseEndpoint("https://proxy.example.com/s3-prefix/", false)
	if err != nil || s != "https" || h != "proxy.example.com" || p != "/s3-prefix" {
		t.Fatalf("got (%q,%q,%q,%v)", s, h, p, err)
	}
}

func TestPurgeS3PaginationSpecialKeysAndGuards(t *testing.T) {
	const prefix = "prod.v1/ns/w1/"
	creds := Credentials{"AWS_ACCESS_KEY_ID": "AK", "AWS_SECRET_ACCESS_KEY": "SK", "AWS_SESSION_TOKEN": "TOK"}

	t.Run("multi-page pagination preserves siblings and handles special keys and 404", func(t *testing.T) {
		objects := map[string]bool{
			prefix + "a/1":           true,
			prefix + "a b/c+d%e?f#g": true,
			prefix + "b/2":           true,
			prefix + "c/3":           true,
			prefix + "d/4":           true,
			"prod.v1/ns/w10/keep":    true,
			"prod.v1/ns/w2/keep":     true,
			"other/keep":             true,
		}
		deleted := []string{}
		pageIdx := 0
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if r.Header.Get("x-amz-security-token") != "TOK" {
				t.Errorf("missing session token header")
			}
			if r.Method == http.MethodGet {
				if r.URL.Path != "/s3proxy/mybucket" {
					t.Errorf("GET path = %q, want /s3proxy/mybucket", r.URL.Path)
				}
				if got := r.URL.Query().Get("prefix"); got != prefix {
					t.Errorf("prefix = %q, want %q (must not double-prepend target.Base)", got, prefix)
				}
				switch pageIdx {
				case 0:
					pageIdx++
					_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>p2</NextContinuationToken><Contents><Key>%sa/1</Key></Contents><Contents><Key>%sa b/c+d%%e?f#g</Key></Contents></ListBucketResult>`, prefix, prefix)
				case 1:
					if r.URL.Query().Get("continuation-token") != "p2" {
						t.Errorf("expected continuation-token=p2, got %q", r.URL.RawQuery)
					}
					pageIdx++
					_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>p3</NextContinuationToken><Contents><Key>%sb/2</Key></Contents><Contents><Key>%sc/3</Key></Contents></ListBucketResult>`, prefix, prefix)
				default:
					if r.URL.Query().Get("continuation-token") != "p3" {
						t.Errorf("expected continuation-token=p3, got %q", r.URL.RawQuery)
					}
					_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>%sd/4</Key></Contents></ListBucketResult>`, prefix)
				}
				return
			}
			if r.Method == http.MethodDelete {
				key := strings.TrimPrefix(r.URL.Path, "/s3proxy/mybucket/")
				deleted = append(deleted, key)
				delete(objects, key)
				if strings.HasSuffix(key, "d/4") {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		t.Cleanup(srv.Close)
		u, _ := url.Parse(srv.URL)
		target := &BucketTarget{
			Scheme: "http", Host: u.Host, EndpointPath: "/s3proxy", PathStyle: true,
			Bucket: "mybucket", Base: "prod.v1", Region: "us-east-1", HTTP: srv.Client(),
		}
		res, err := PurgeS3(t.Context(), target, creds, prefix, 2)
		if err != nil {
			t.Fatal(err)
		}
		if res.Deleted != 5 || res.Pages != 3 {
			t.Fatalf("res = %+v, want deleted=5 pages=3", res)
		}
		for _, keep := range []string{"prod.v1/ns/w10/keep", "prod.v1/ns/w2/keep", "other/keep"} {
			if !objects[keep] {
				t.Fatalf("sibling %q was deleted", keep)
			}
		}
		for k := range objects {
			if strings.HasPrefix(k, prefix) {
				t.Fatalf("object %q still present after purge", k)
			}
		}
	})

	t.Run("page-atomic out-of-prefix abort same-page and later-page", func(t *testing.T) {
		for _, later := range []bool{false, true} {
			name := "same-page"
			if later {
				name = "later-page"
			}
			t.Run(name, func(t *testing.T) {
				var deletes []string
				page := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodDelete {
						deletes = append(deletes, r.URL.Path)
						w.WriteHeader(http.StatusNoContent)
						return
					}
					if later && page == 0 {
						page++
						_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>t2</NextContinuationToken><Contents><Key>%sok1</Key></Contents></ListBucketResult>`, prefix)
						return
					}
					// Good key listed BEFORE bad key on the offending page.
					_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>%sok-bad-page</Key></Contents><Contents><Key>prod.v1/ns/w10/evil</Key></Contents></ListBucketResult>`, prefix)
				}))
				t.Cleanup(srv.Close)
				u, _ := url.Parse(srv.URL)
				target := &BucketTarget{Scheme: "http", Host: u.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1", HTTP: srv.Client()}
				_, err := PurgeS3(t.Context(), target, creds, prefix, 10)
				if err == nil {
					t.Fatal("expected out-of-prefix error")
				}
				if strings.Contains(err.Error(), "evil") || strings.Contains(err.Error(), "ok-bad-page") {
					t.Fatalf("error leaked object key: %v", err)
				}
				wantDeletes := 0
				if later {
					wantDeletes = 1
				}
				if len(deletes) != wantDeletes {
					t.Fatalf("deletes = %v (len %d), want %d", deletes, len(deletes), wantDeletes)
				}
				for _, d := range deletes {
					if strings.Contains(d, "ok-bad-page") || strings.Contains(d, "evil") {
						t.Fatalf("deleted key from offending page: %q", d)
					}
				}
			})
		}
	})

	t.Run("list errors oversize redirect and pagination bounds", func(t *testing.T) {
		const bodyCanary = "CANARY_S3_XML_BODY"
		redirHits := 0
		redirTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirHits++
			_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`))
		}))
		t.Cleanup(redirTarget.Close)
		repeatHits := 0
		cases := []struct {
			name    string
			handler http.HandlerFunc
		}{
			{"list 404", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`))
			}},
			{"list 500", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(bodyCanary))
			}},
			{"redirect 302 refused", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, redirTarget.URL+"/"+bodyCanary, http.StatusFound)
			}},
			{"oversize list body", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<ListBucketResult><!--`))
				_, _ = w.Write(bytes.Repeat([]byte("a"), int(MaxListBodyBytes)))
				_, _ = w.Write([]byte(`--><IsTruncated>false</IsTruncated></ListBucketResult>`))
			}},
			{"truncated empty token", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>`))
			}},
			{"oversize token", func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>%s</NextContinuationToken></ListBucketResult>`, strings.Repeat("t", MaxContinuationTokenBytes+1))
			}},
			{"repeated token", func(w http.ResponseWriter, r *http.Request) {
				repeatHits++
				if repeatHits >= 3 {
					_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`))
					return
				}
				_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken></ListBucketResult>`))
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(tc.handler)
				t.Cleanup(srv.Close)
				u, _ := url.Parse(srv.URL)
				// Intentionally pass default srv.Client() (which follows redirects!) to
				// prove PurgeS3 enforces its own redirect-refusing CheckRedirect.
				target := &BucketTarget{Scheme: "http", Host: u.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1", HTTP: srv.Client()}
				_, err := PurgeS3(t.Context(), target, creds, prefix, 10)
				if err == nil {
					t.Fatal("expected error")
				}
				if strings.Contains(err.Error(), bodyCanary) || strings.Contains(err.Error(), "SK") {
					t.Fatalf("error leaked canary/secret: %v", err)
				}
				if tc.name == "redirect 302 refused" && redirHits != 0 {
					t.Fatalf("redirect target was contacted %d times", redirHits)
				}
				if tc.name == "oversize list body" && !strings.Contains(err.Error(), "response exceeded limit") {
					t.Fatalf("oversize err = %v, want response exceeded limit", err)
				}
				if tc.name == "oversize token" && !strings.Contains(err.Error(), "invalid continuation token") {
					t.Fatalf("oversize token err = %v, want invalid continuation token", err)
				}
			})
		}

		// Empty prefix returns 0 deleted, 1 page.
		emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`))
		}))
		t.Cleanup(emptySrv.Close)
		eu, _ := url.Parse(emptySrv.URL)
		res, err := PurgeS3(t.Context(), &BucketTarget{Scheme: "http", Host: eu.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1"}, creds, prefix, 10)
		if err != nil || res.Deleted != 0 || res.Pages != 1 {
			t.Fatalf("empty purge = (%+v, %v)", res, err)
		}

		// Empty-page cap.
		n := 0
		epSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>t%d</NextContinuationToken></ListBucketResult>`, n)
		}))
		t.Cleanup(epSrv.Close)
		epu, _ := url.Parse(epSrv.URL)
		if _, err := PurgeS3(t.Context(), &BucketTarget{Scheme: "http", Host: epu.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1"}, creds, prefix, 10); err == nil {
			t.Fatal("expected empty-page cap error")
		}
	})

	t.Run("virtual-hosted list uses slash URI and validates pageSize", func(t *testing.T) {
		var gotURI string
		target := &BucketTarget{
			Scheme: "https", Host: "s3.us-east-1.amazonaws.com", Bucket: "mybucket", Region: "us-east-1",
			HTTP: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotURI = req.URL.EscapedPath()
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`))}, nil
			})},
		}
		if _, err := PurgeS3(t.Context(), target, creds, prefix, 10); err != nil {
			t.Fatal(err)
		}
		if gotURI != "/" {
			t.Fatalf("virtual-hosted URI = %q, want /", gotURI)
		}
		if _, err := PurgeS3(t.Context(), target, creds, prefix, 0); err == nil {
			t.Fatal("expected pageSize=0 error")
		}
		if _, err := PurgeS3(t.Context(), target, creds, prefix, 1001); err == nil {
			t.Fatal("expected pageSize=1001 error")
		}
	})
}

func TestParseS3CredentialsFileAndAWSPodIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "creds")
	if err := os.WriteFile(path, []byte("# comment\n\nAWS_ACCESS_KEY_ID=AKIA123\nAWS_SECRET_ACCESS_KEY=sec==ret=\nAWS_SESSION_TOKEN=tok==\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := ParseS3CredentialsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if creds["AWS_SECRET_ACCESS_KEY"] != "sec==ret=" || creds["AWS_SESSION_TOKEN"] != "tok==" {
		t.Fatalf("unexpected creds: %+v", creds)
	}
	for name, content := range map[string]string{
		"unknown":   "AWS_ACCESS_KEY_ID=a\nAWS_SECRET_ACCESS_KEY=b\nFOO=bar\n",
		"duplicate": "AWS_ACCESS_KEY_ID=a\nAWS_ACCESS_KEY_ID=c\nAWS_SECRET_ACCESS_KEY=b\n",
		"missing":   "AWS_ACCESS_KEY_ID=a\n",
		"no-eq":     "GARBAGE\n",
	} {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, []byte(content), 0o600)
		if _, err := ParseS3CredentialsFile(p); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	// Half-set static env fails closed.
	t.Setenv("AWS_ACCESS_KEY_ID", "only-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	if _, err := LoadAWSPodIdentity(t.Context(), nil); err == nil {
		t.Fatal("expected error for half-set static AWS env")
	}

	// Full static env succeeds with session token.
	t.Setenv("AWS_ACCESS_KEY_ID", "AK")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SK")
	t.Setenv("AWS_SESSION_TOKEN", "ST")
	if got, err := LoadAWSPodIdentity(t.Context(), nil); err != nil || got["AWS_SESSION_TOKEN"] != "ST" {
		t.Fatalf("static env = (%+v, %v)", got, err)
	}

	// FULL_URI allowlist + SSRF checks.
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_SESSION_TOKEN", "")
	for _, tc := range []struct {
		uri     string
		wantSub string
	}{
		{"http://169.254.169.254/latest/meta-data/", "rejected container credentials host"},
		{"http://evil.example.com/creds", "rejected container credentials host"},
		{"http://user@127.0.0.1:8080/creds", "rejected container credentials URI"},
		{"http://127.0.0.1:8080/creds#frag", "rejected container credentials URI"},
		{"ftp://127.0.0.1:8080/creds", "rejected container credentials URI"},
	} {
		t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", tc.uri)
		t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "")
		if _, err := LoadAWSPodIdentity(t.Context(), nil); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("FULL_URI %q got err=%v, want %q", tc.uri, err, tc.wantSub)
		}
	}

	// RELATIVE_URI SSRF checks.
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", "")
	for _, bad := range []string{"@evil.example", "//evil.example/x", "http://evil.example/x", `/\evil.example`, "no-slash"} {
		t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", bad)
		if _, err := LoadAWSPodIdentity(t.Context(), nil); err == nil {
			t.Errorf("RELATIVE_URI %q should be rejected", bad)
		}
	}

	// RELATIVE_URI happy path dials ECS link-local 169.254.170.2 (not .170.23).
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", "")
	t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "/v2/credentials/abc")
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", "")
	var relGotURL string
	relClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		relGotURL = req.URL.String()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"AccessKeyId":"RELAK","SecretAccessKey":"RELSK"}`)),
		}, nil
	})}
	if relCreds, err := LoadAWSPodIdentity(t.Context(), relClient); err != nil || relGotURL != "http://169.254.170.2/v2/credentials/abc" || relCreds["AWS_ACCESS_KEY_ID"] != "RELAK" {
		t.Fatalf("RELATIVE_URI happy path = (%+v, %v, url=%q)", relCreds, err, relGotURL)
	}

	// FULL_URI happy path sends raw Authorization header and strips caller Proxy hook.
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"AccessKeyId":"PODAK","SecretAccessKey":"PODSK","Token":"PODTOK"}`))
	}))
	t.Cleanup(srv.Close)
	tokPath := filepath.Join(dir, "eks-tok")
	_ = os.WriteFile(tokPath, []byte("raw-eks-token\r\n"), 0o600)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", srv.URL+"/v1/credentials")
	t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "")
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", tokPath)
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	proxyTrapClient := &http.Client{Transport: &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) {
			t.Error("LoadAWSPodIdentity invoked Transport.Proxy")
			return nil, errors.New("proxy must not be called")
		},
	}}
	got, err := LoadAWSPodIdentity(t.Context(), proxyTrapClient)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "raw-eks-token" {
		t.Fatalf("Authorization = %q, want raw-eks-token (no Bearer)", gotAuth)
	}
	if got["AWS_ACCESS_KEY_ID"] != "PODAK" || got["AWS_SESSION_TOKEN"] != "PODTOK" {
		t.Fatalf("unexpected pod identity creds: %+v", got)
	}

	// Embedded CR/LF in token file rejected.
	_ = os.WriteFile(tokPath, []byte("tok\r\nX-Injected: 1"), 0o600)
	if _, err := LoadAWSPodIdentity(t.Context(), srv.Client()); err == nil {
		t.Fatal("expected rejection of embedded CR/LF in token")
	}

	// Oversize (> 64 KiB) response rejected.
	_ = os.WriteFile(tokPath, []byte("ok"), 0o600)
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte(" "), int(maxCredsFileBytes)+1))
	}))
	t.Cleanup(bigSrv.Close)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", bigSrv.URL)
	if _, err := LoadAWSPodIdentity(t.Context(), bigSrv.Client()); err == nil {
		t.Fatal("expected oversize credential JSON error")
	}

	// Redirect refused.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL, http.StatusFound)
	}))
	t.Cleanup(redirSrv.Close)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", redirSrv.URL)
	if _, err := LoadAWSPodIdentity(t.Context(), redirSrv.Client()); err == nil {
		t.Fatal("expected redirect refusal")
	}
}

func TestPurgeGCSAndMetadataLoader(t *testing.T) {
	const prefix = "prod.v1/ns/w1/"
	t.Run("pagination siblings and 404 idempotency", func(t *testing.T) {
		objects := map[string]bool{
			prefix + "a/1":        true,
			prefix + "b/2":        true,
			prefix + "c/3":        true,
			"prod.v1/ns/w10/keep": true,
			"prod.v1/ns/w2/keep":  true,
		}
		page := 0
		var deleted []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-ok" {
				t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
			}
			if r.Method == http.MethodGet {
				if page == 0 {
					page++
					_ = json.NewEncoder(w).Encode(map[string]any{
						"nextPageToken": "p2",
						"items":         []map[string]string{{"name": prefix + "a/1"}, {"name": prefix + "b/2"}},
					})
					return
				}
				if r.URL.Query().Get("pageToken") != "p2" {
					t.Errorf("missing pageToken=p2: %q", r.URL.RawQuery)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]string{{"name": prefix + "c/3"}},
				})
				return
			}
			if r.Method == http.MethodDelete {
				esc := r.URL.EscapedPath()
				deleted = append(deleted, esc)
				name, _ := url.PathUnescape(strings.TrimPrefix(esc, "/storage/v1/b/my-gcs/o/"))
				delete(objects, name)
				if strings.Contains(esc, "c%2F3") {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		t.Cleanup(srv.Close)
		res, err := PurgeGCS(t.Context(), &GCSTarget{
			BaseURL: srv.URL, Bucket: "my-gcs", Base: "prod.v1",
			Token: func(context.Context) (string, error) { return "tok-ok", nil },
			HTTP:  srv.Client(),
		}, prefix, 2)
		if err != nil {
			t.Fatal(err)
		}
		if res.Deleted != 3 || res.Pages != 2 || len(deleted) != 3 {
			t.Fatalf("res=%+v deleted=%v", res, deleted)
		}
		for _, keep := range []string{"prod.v1/ns/w10/keep", "prod.v1/ns/w2/keep"} {
			if !objects[keep] {
				t.Fatalf("sibling %q was deleted", keep)
			}
		}
	})

	t.Run("list errors oversize redirect pagination bounds and SA file", func(t *testing.T) {
		const bodyCanary = "CANARY_GCS_JSON_BODY"
		redirHits := 0
		redirTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirHits++
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}))
		t.Cleanup(redirTarget.Close)
		repeatHits := 0
		cases := []struct {
			name    string
			wantSub string
			handler http.HandlerFunc
		}{
			{"list 404 valid JSON", "HTTP 404", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"items":[]}`))
			}},
			{"list 500", "HTTP 500", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(bodyCanary))
			}},
			{"redirect 302 refused", "refused redirect", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, redirTarget.URL+"/"+bodyCanary, http.StatusFound)
			}},
			{"oversize list JSON", "response exceeded limit", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"items":[],"nextPageToken":"`))
				_, _ = w.Write(bytes.Repeat([]byte("a"), int(MaxListBodyBytes)))
				_, _ = w.Write([]byte(`"}`))
			}},
			{"oversize page token", "invalid page token", func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"nextPageToken": strings.Repeat("p", MaxContinuationTokenBytes+1)})
			}},
			{"repeated page token", "repeated page token", func(w http.ResponseWriter, r *http.Request) {
				repeatHits++
				if repeatHits >= 3 {
					_ = json.NewEncoder(w).Encode(map[string]any{})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"nextPageToken": "same"})
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(tc.handler)
				t.Cleanup(srv.Close)
				// Intentionally pass redirect-following srv.Client() to prove PurgeGCS
				// enforces its own redirect-refusing CheckRedirect.
				_, err := PurgeGCS(t.Context(), &GCSTarget{
					BaseURL: srv.URL, Bucket: "my-gcs",
					Token: func(context.Context) (string, error) { return "tok-secret", nil },
					HTTP:  srv.Client(),
				}, prefix, 10)
				if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("got err=%v, want substr %q", err, tc.wantSub)
				}
				if strings.Contains(err.Error(), bodyCanary) || strings.Contains(err.Error(), "tok-secret") {
					t.Fatalf("error leaked canary/token: %v", err)
				}
				if tc.name == "redirect 302 refused" && redirHits != 0 {
					t.Fatalf("redirect target was contacted %d times", redirHits)
				}
			})
		}

		// Empty-page cap.
		n := 0
		epSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			_ = json.NewEncoder(w).Encode(map[string]any{"nextPageToken": fmt.Sprintf("p%d", n)})
		}))
		t.Cleanup(epSrv.Close)
		if _, err := PurgeGCS(t.Context(), &GCSTarget{
			BaseURL: epSrv.URL, Bucket: "my-gcs",
			Token: func(context.Context) (string, error) { return "tok", nil },
			HTTP:  epSrv.Client(),
		}, prefix, 10); err == nil || !strings.Contains(err.Error(), "empty page limit") {
			t.Fatalf("empty-page cap err=%v", err)
		}

		// ParseServiceAccountFile negative cases.
		dir := t.TempDir()
		for name, content := range map[string]string{
			"invalid-json": "{bad",
			"missing":      `{"client_email":"a@b"}`,
			"not-rsa":      `{"client_email":"a@b","private_key":"not-pem"}`,
		} {
			p := filepath.Join(dir, name)
			_ = os.WriteFile(p, []byte(content), 0o600)
			if _, err := ParseServiceAccountFile(p); err == nil {
				t.Errorf("ParseServiceAccountFile(%s) expected error", name)
			}
		}
	})

	t.Run("page-atomic out-of-prefix abort same-page and later-page", func(t *testing.T) {
		for _, later := range []bool{false, true} {
			name := "same-page"
			if later {
				name = "later-page"
			}
			t.Run(name, func(t *testing.T) {
				var deletes []string
				page := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodDelete {
						deletes = append(deletes, r.URL.EscapedPath())
						w.WriteHeader(http.StatusNoContent)
						return
					}
					if later && page == 0 {
						page++
						_ = json.NewEncoder(w).Encode(map[string]any{
							"nextPageToken": "t2",
							"items":         []map[string]string{{"name": prefix + "ok1"}},
						})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]string{{"name": prefix + "ok-bad-page"}, {"name": "prod.v1/ns/w10/evil"}},
					})
				}))
				t.Cleanup(srv.Close)
				_, err := PurgeGCS(t.Context(), &GCSTarget{
					BaseURL: srv.URL, Bucket: "my-gcs",
					Token: func(context.Context) (string, error) { return "tok", nil },
					HTTP:  srv.Client(),
				}, prefix, 10)
				if err == nil {
					t.Fatal("expected out-of-prefix error")
				}
				want := 0
				if later {
					want = 1
				}
				if len(deletes) != want {
					t.Fatalf("deletes = %v, want %d", deletes, want)
				}
				for _, d := range deletes {
					if strings.Contains(d, "ok-bad-page") || strings.Contains(d, "evil") {
						t.Fatalf("deleted key from offending page: %q", d)
					}
				}
			})
		}
	})

	t.Run("GCP metadata loader requires header 200 size cap and no redirect", func(t *testing.T) {
		var reqFlavor string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqFlavor = r.Header.Get("Metadata-Flavor")
			w.Header().Set("Metadata-Flavor", "Google")
			_, _ = w.Write([]byte(`{"access_token":"meta-tok"}`))
		}))
		t.Cleanup(srv.Close)
		t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
		proxyTrapClient := &http.Client{Transport: &http.Transport{
			Proxy: func(*http.Request) (*url.URL, error) {
				t.Error("LoadGCPMetadataToken invoked Transport.Proxy")
				return nil, errors.New("proxy must not be called")
			},
		}}
		tok, err := LoadGCPMetadataToken(t.Context(), proxyTrapClient, srv.URL)
		if err != nil || tok != "meta-tok" || reqFlavor != "Google" {
			t.Fatalf("got (%q, %v, reqFlavor=%q)", tok, err, reqFlavor)
		}

		noHdr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"access_token":"meta-tok"}`))
		}))
		t.Cleanup(noHdr.Close)
		if _, err := LoadGCPMetadataToken(t.Context(), noHdr.Client(), noHdr.URL); err == nil {
			t.Fatal("expected missing Metadata-Flavor response header error")
		}

		badStatus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Metadata-Flavor", "Google")
			w.WriteHeader(http.StatusForbidden)
		}))
		t.Cleanup(badStatus.Close)
		if _, err := LoadGCPMetadataToken(t.Context(), badStatus.Client(), badStatus.URL); err == nil {
			t.Fatal("expected non-200 error")
		}

		oversize := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Metadata-Flavor", "Google")
			_, _ = w.Write(bytes.Repeat([]byte(" "), int(maxCredsFileBytes)+1))
		}))
		t.Cleanup(oversize.Close)
		if _, err := LoadGCPMetadataToken(t.Context(), oversize.Client(), oversize.URL); err == nil {
			t.Fatal("expected oversize metadata error")
		}

		redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, srv.URL, http.StatusFound)
		}))
		t.Cleanup(redir.Close)
		if _, err := LoadGCPMetadataToken(t.Context(), redir.Client(), redir.URL); err == nil {
			t.Fatal("expected redirect refusal")
		}
	})
}

func testSelfSignedPEM(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "kworkerd-objstore-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestLoadCAPool(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(good, testSelfSignedPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if pool, err := LoadCAPool(good); err != nil || pool == nil {
		t.Fatalf("LoadCAPool(good) = (%v, %v)", pool, err)
	}
	bad := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(bad, []byte("not pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCAPool(bad); err == nil {
		t.Fatal("expected invalid PEM error")
	}
	orig := systemCertPool
	t.Cleanup(func() { systemCertPool = orig })
	systemCertPool = func() (*x509.CertPool, error) { return nil, errors.New("no pool") }
	if _, err := LoadCAPool(good); err == nil {
		t.Fatal("expected SystemCertPool error propagation")
	}
}

func TestReadPinnedRegularFileCrossPlatform(t *testing.T) {
	plainDir := t.TempDir()
	ok := filepath.Join(plainDir, "ok")
	if err := os.WriteFile(ok, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := readPinnedRegularFile(ok, 5); err != nil || string(data) != "hello" {
		t.Fatalf("read ok = (%q, %v)", string(data), err)
	}
	if _, err := readPinnedRegularFile(plainDir, 64); err == nil {
		t.Fatal("expected directory rejection")
	}
	big := filepath.Join(plainDir, "big")
	_ = os.WriteFile(big, bytes.Repeat([]byte("a"), 65), 0o600)
	if _, err := readPinnedRegularFile(big, 64); err == nil {
		t.Fatal("expected oversize rejection")
	}
	if _, err := readPinnedRegularFile(filepath.Join(plainDir, "missing"), 64); err == nil {
		t.Fatal("expected missing file error")
	}
}
