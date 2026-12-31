package objstore

import (
	"bytes"
	"context"
	// #nosec G501 -- test verifies AWS S3 DeleteObjects Content-MD5 header.
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
				t.Errorf("unexpected single-object DELETE %s; expected POST /?delete=", r.URL.Path)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				body, _ := io.ReadAll(r.Body)
				// #nosec G401 -- test verifies AWS S3 DeleteObjects Content-MD5 header.
				sum := md5.Sum(body)
				if wantMD5 := base64.StdEncoding.EncodeToString(sum[:]); r.Header.Get("Content-MD5") != wantMD5 {
					t.Errorf("Content-MD5 = %q, want %q", r.Header.Get("Content-MD5"), wantMD5)
				}
				if r.Header.Get("Content-Type") != "application/xml" {
					t.Errorf("Content-Type = %q, want application/xml", r.Header.Get("Content-Type"))
				}
				var reqXML struct {
					Quiet   bool `xml:"Quiet"`
					Objects []struct {
						Key string `xml:"Key"`
					} `xml:"Object"`
				}
				if err := xml.Unmarshal(body, &reqXML); err != nil {
					t.Errorf("invalid DeleteObjects XML %q: %v", string(body), err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if !reqXML.Quiet {
					t.Errorf("expected <Quiet>true</Quiet> in %q", string(body))
				}
				for _, obj := range reqXML.Objects {
					deleted = append(deleted, obj.Key)
					delete(objects, obj.Key)
				}
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<DeleteResult/>`))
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
					if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
						body, _ := io.ReadAll(r.Body)
						var reqXML struct {
							Objects []struct {
								Key string `xml:"Key"`
							} `xml:"Object"`
						}
						if err := xml.Unmarshal(body, &reqXML); err == nil {
							for _, obj := range reqXML.Objects {
								deletes = append(deletes, obj.Key)
							}
						}
						w.Header().Set("Content-Type", "application/xml")
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`<DeleteResult/>`))
						return
					}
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

	t.Run("batched DeleteObjects 2500 keys partial error bad XML redirect and 10k scale", func(t *testing.T) {
		const canary = "CANARY_S3_ERR_MSG"
		// 2,500 keys across 3 pages -> 3 POST /?delete= batches, 0 single DELETEs.
		var batchCount, singleDeletes atomic.Int64
		var mu sync.Mutex
		var gotBatchSizes []int
		var specialSeen bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				singleDeletes.Add(1)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				batchCount.Add(1)
				body, _ := io.ReadAll(r.Body)
				// #nosec G401 -- test verifies AWS S3 DeleteObjects Content-MD5 header.
				sum := md5.Sum(body)
				if r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(sum[:]) {
					t.Errorf("bad Content-MD5")
				}
				var reqXML struct {
					Objects []struct {
						Key string `xml:"Key"`
					} `xml:"Object"`
				}
				if err := xml.Unmarshal(body, &reqXML); err != nil {
					t.Errorf("invalid XML: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				gotBatchSizes = append(gotBatchSizes, len(reqXML.Objects))
				for _, obj := range reqXML.Objects {
					if strings.HasSuffix(obj.Key, "a&b<c>.txt") {
						specialSeen = true
					}
				}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(`<DeleteResult/>`))
				return
			}
			tok := r.URL.Query().Get("continuation-token")
			var start, count int
			next := ""
			switch tok {
			case "":
				start, count, next = 0, 1000, "p2"
			case "p2":
				start, count, next = 1000, 1000, "p3"
			case "p3":
				start, count, next = 2000, 500, ""
			}
			var b strings.Builder
			b.WriteString(`<ListBucketResult>`)
			if next != "" {
				fmt.Fprintf(&b, `<IsTruncated>true</IsTruncated><NextContinuationToken>%s</NextContinuationToken>`, next)
			} else {
				b.WriteString(`<IsTruncated>false</IsTruncated>`)
			}
			for i := 0; i < count; i++ {
				key := fmt.Sprintf("%sobj-%04d", prefix, start+i)
				if start == 0 && i == 0 {
					key = prefix + "a&b<c>.txt"
				}
				b.WriteString(`<Contents><Key>`)
				_ = xml.EscapeText(&b, []byte(key))
				b.WriteString(`</Key></Contents>`)
			}
			b.WriteString(`</ListBucketResult>`)
			_, _ = w.Write([]byte(b.String()))
		}))
		t.Cleanup(srv.Close)
		u, _ := url.Parse(srv.URL)
		res, err := PurgeS3(t.Context(), &BucketTarget{Scheme: "http", Host: u.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1", HTTP: srv.Client()}, creds, prefix, 1000)
		if err != nil {
			t.Fatalf("2500-key PurgeS3 err: %v", err)
		}
		if res.Deleted != 2500 || res.Pages != 3 || batchCount.Load() != 3 || singleDeletes.Load() != 0 || !specialSeen {
			t.Fatalf("res=%+v batches=%d singles=%d sizes=%v special=%v", res, batchCount.Load(), singleDeletes.Load(), gotBatchSizes, specialSeen)
		}

		// Partial <Error> returns sanitized error with zero key/message leak.
		partialSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>%sk1</Key></Contents><Contents><Key>%sk2</Key></Contents><Contents><Key>%sk3</Key></Contents></ListBucketResult>`, prefix, prefix, prefix)
				return
			}
			_, _ = fmt.Fprintf(w, `<DeleteResult><Error><Key>%sk2</Key><Code>AccessDenied</Code><Message>%s</Message></Error></DeleteResult>`, prefix, canary)
		}))
		t.Cleanup(partialSrv.Close)
		pu, _ := url.Parse(partialSrv.URL)
		pRes, err := PurgeS3(t.Context(), &BucketTarget{Scheme: "http", Host: pu.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1", HTTP: partialSrv.Client()}, creds, prefix, 1000)
		if err == nil || !strings.Contains(err.Error(), "1 object(s) failed") || pRes.Deleted != 2 {
			t.Fatalf("partial error = (%+v, %v), want deleted=2 and '1 object(s) failed'", pRes, err)
		}
		if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "k2") {
			t.Fatalf("partial error leaked canary/key: %v", err)
		}

		// Invalid XML on HTTP 200 fails closed without incrementing res.Deleted.
		badXMLSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>%sk1</Key></Contents></ListBucketResult>`, prefix)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<DeleteResult><broken`))
		}))
		t.Cleanup(badXMLSrv.Close)
		bu, _ := url.Parse(badXMLSrv.URL)
		bRes, err := PurgeS3(t.Context(), &BucketTarget{Scheme: "http", Host: bu.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1", HTTP: badXMLSrv.Client()}, creds, prefix, 1000)
		if err == nil || bRes.Deleted != 0 || !strings.Contains(err.Error(), "response XML was invalid") {
			t.Fatalf("bad XML = (%+v, %v)", bRes, err)
		}

		// Redirect on POST /?delete= refused.
		var redirHit atomic.Int64
		redirDst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirHit.Add(1) }))
		t.Cleanup(redirDst.Close)
		redirBatchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>%sk1</Key></Contents></ListBucketResult>`, prefix)
				return
			}
			http.Redirect(w, r, redirDst.URL, http.StatusFound)
		}))
		t.Cleanup(redirBatchSrv.Close)
		ru, _ := url.Parse(redirBatchSrv.URL)
		if _, err := PurgeS3(t.Context(), &BucketTarget{Scheme: "http", Host: ru.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1", HTTP: redirBatchSrv.Client()}, creds, prefix, 1000); err == nil || !strings.Contains(err.Error(), "refused redirect") || redirHit.Load() != 0 {
			t.Fatalf("batch redirect err=%v hits=%d", err, redirHit.Load())
		}

		// Single key > maxBytes fails cleanly without infinite loop.
		if _, err := chunkS3DeleteBatches([]string{prefix + strings.Repeat("x", 200)}, 1000, 100); err == nil {
			t.Fatal("expected single oversized key error")
		}
		// Chunking splits by both maxKeys and maxBytes.
		byCount, err := chunkS3DeleteBatches([]string{"a", "b", "c", "d", "e"}, 2, 1024)
		if err != nil || len(byCount) != 3 || len(byCount[0].keys) != 2 || len(byCount[1].keys) != 2 || len(byCount[2].keys) != 1 {
			t.Fatalf("chunk byCount = (%d batches, %v)", len(byCount), err)
		}
		byBytes, err := chunkS3DeleteBatches([]string{prefix + "111111", prefix + "222222", prefix + "333333"}, 100, 120)
		if err != nil || len(byBytes) < 2 {
			t.Fatalf("chunk byBytes = (%d batches, %v), want >= 2", len(byBytes), err)
		}

		// 10,000-object purge finishes well under 15s (10 batches).
		start := time.Now()
		scaleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = w.Write([]byte(`<DeleteResult/>`))
				return
			}
			pageNum := 0
			if tok := r.URL.Query().Get("continuation-token"); tok != "" {
				_, _ = fmt.Sscanf(tok, "p%d", &pageNum)
			}
			var b strings.Builder
			b.WriteString(`<ListBucketResult>`)
			if pageNum < 9 {
				fmt.Fprintf(&b, `<IsTruncated>true</IsTruncated><NextContinuationToken>p%d</NextContinuationToken>`, pageNum+1)
			} else {
				b.WriteString(`<IsTruncated>false</IsTruncated>`)
			}
			for i := 0; i < 1000; i++ {
				fmt.Fprintf(&b, `<Contents><Key>%sp%d/o%04d</Key></Contents>`, prefix, pageNum, i)
			}
			b.WriteString(`</ListBucketResult>`)
			_, _ = w.Write([]byte(b.String()))
		}))
		t.Cleanup(scaleSrv.Close)
		su, _ := url.Parse(scaleSrv.URL)
		sRes, err := PurgeS3(t.Context(), &BucketTarget{Scheme: "http", Host: su.Host, PathStyle: true, Bucket: "mybucket", Region: "us-east-1", HTTP: scaleSrv.Client()}, creds, prefix, 1000)
		if err != nil || sRes.Deleted != 10000 || sRes.Pages != 10 {
			t.Fatalf("10k S3 purge = (%+v, %v)", sRes, err)
		}
		if elapsed := time.Since(start); elapsed > 15*time.Second {
			t.Fatalf("10k S3 purge took %s, want < 15s", elapsed)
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
		var mu sync.Mutex
		var deleted []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-ok" {
				t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
			}
			if r.Method == http.MethodGet {
				mu.Lock()
				curPage := page
				if page == 0 {
					page++
				}
				mu.Unlock()
				if curPage == 0 {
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
				name, _ := url.PathUnescape(strings.TrimPrefix(esc, "/storage/v1/b/my-gcs/o/"))
				mu.Lock()
				deleted = append(deleted, esc)
				delete(objects, name)
				mu.Unlock()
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
				var mu sync.Mutex
				var deletes []string
				page := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodDelete {
						mu.Lock()
						deletes = append(deletes, r.URL.EscapedPath())
						mu.Unlock()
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

	t.Run("GCS concurrency 10k per-page refresh singleflight 401 and cancel on 500", func(t *testing.T) {
		// (a) 10,000 objects across 10 pages with per-page token refresh & 1 < maxInFlight <= 16.
		var inFlight, maxInFlight, tokenCalls atomic.Int64
		start := time.Now()
		scaleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(100 * time.Microsecond)
				inFlight.Add(-1)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			pageNum := 0
			if tok := r.URL.Query().Get("pageToken"); tok != "" {
				_, _ = fmt.Sscanf(tok, "p%d", &pageNum)
			}
			items := make([]map[string]string, 1000)
			for i := 0; i < 1000; i++ {
				items[i] = map[string]string{"name": fmt.Sprintf("%sp%d/o%04d", prefix, pageNum, i)}
			}
			resp := map[string]any{"items": items}
			if pageNum < 9 {
				resp["nextPageToken"] = fmt.Sprintf("p%d", pageNum+1)
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		t.Cleanup(scaleSrv.Close)
		res, err := PurgeGCS(t.Context(), &GCSTarget{
			BaseURL: scaleSrv.URL, Bucket: "my-gcs",
			Token: func(context.Context) (string, error) {
				return fmt.Sprintf("tok-%d", tokenCalls.Add(1)), nil
			},
			HTTP: scaleSrv.Client(),
		}, prefix, 1000)
		if err != nil || res.Deleted != 10000 || res.Pages != 10 {
			t.Fatalf("10k GCS purge = (%+v, %v)", res, err)
		}
		if elapsed := time.Since(start); elapsed > 15*time.Second {
			t.Fatalf("10k GCS purge took %s, want < 15s", elapsed)
		}
		if mf := maxInFlight.Load(); mf < 2 || mf > DefaultGCSDeleteConcurrency {
			t.Fatalf("maxInFlight = %d, want in [2, %d]", mf, DefaultGCSDeleteConcurrency)
		}
		if tokenCalls.Load() != 10 {
			t.Fatalf("tokenCalls = %d, want 10 (one refresh per page)", tokenCalls.Load())
		}

		// (b) Concurrent 401 across 16 workers collapses to 1 InvalidateToken + 1 Token refresh.
		var tokSeq, invCalls atomic.Int64
		var authMu sync.Mutex
		var hit401 int
		authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				items := make([]map[string]string, 16)
				for i := range items {
					items[i] = map[string]string{"name": fmt.Sprintf("%sauth-%d", prefix, i)}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
				return
			}
			if r.Header.Get("Authorization") == "Bearer tok-1" {
				authMu.Lock()
				hit401++
				authMu.Unlock()
				time.Sleep(15 * time.Millisecond)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer tok-2" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(authSrv.Close)
		authRes, err := PurgeGCS(t.Context(), &GCSTarget{
			BaseURL: authSrv.URL, Bucket: "my-gcs",
			Token: func(context.Context) (string, error) {
				return fmt.Sprintf("tok-%d", tokSeq.Add(1)), nil
			},
			InvalidateToken: func() { invCalls.Add(1) },
			HTTP:            authSrv.Client(),
		}, prefix, 16)
		if err != nil || authRes.Deleted != 16 {
			t.Fatalf("GCS 401 singleflight purge = (%+v, %v)", authRes, err)
		}
		if invCalls.Load() != 1 || tokSeq.Load() != 2 {
			t.Fatalf("expected 1 invalidate and 2 total token fetches, got inv=%d tok=%d (hit401=%d)", invCalls.Load(), tokSeq.Load(), hit401)
		}

		// (c) HTTP 500 cancels sibling deletes promptly and returns sanitized error.
		var delHits atomic.Int64
		cancelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				items := make([]map[string]string, 200)
				for i := range items {
					items[i] = map[string]string{"name": fmt.Sprintf("%sc-%03d", prefix, i)}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
				return
			}
			n := delHits.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(cancelSrv.Close)
		cancelStart := time.Now()
		_, err = PurgeGCS(t.Context(), &GCSTarget{
			BaseURL: cancelSrv.URL, Bucket: "my-gcs",
			Token: func(context.Context) (string, error) { return "tok", nil },
			HTTP:  cancelSrv.Client(),
		}, prefix, 200)
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("expected HTTP 500 cancel error, got %v", err)
		}
		if delHits.Load() >= 100 || time.Since(cancelStart) > time.Second {
			t.Fatalf("sibling cancel ineffective: hits=%d elapsed=%s", delHits.Load(), time.Since(cancelStart))
		}

		// (d) TokenCache.Invalidate evicts an unexpired cached token.
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		pkcs8, err := x509.MarshalPKCS8PrivateKey(rsaKey)
		if err != nil {
			t.Fatal(err)
		}
		sa := &ServiceAccount{
			ClientEmail: "inv@example.iam.gserviceaccount.com",
			PrivateKey:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
		}
		var oauthCalls atomic.Int64
		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := oauthCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("cached-%d", n), "expires_in": 3600})
		}))
		t.Cleanup(oauthSrv.Close)
		tc := &TokenCache{TokenURL: oauthSrv.URL, HTTP: oauthSrv.Client()}
		t1, err := tc.Token(t.Context(), sa)
		if err != nil || t1 != "cached-1" {
			t.Fatalf("t1 = (%q, %v)", t1, err)
		}
		t1b, err := tc.Token(t.Context(), sa)
		if err != nil || t1b != "cached-1" || oauthCalls.Load() != 1 {
			t.Fatalf("expected cache hit, got (%q, %v, calls=%d)", t1b, err, oauthCalls.Load())
		}
		tc.Invalidate(sa)
		t2, err := tc.Token(t.Context(), sa)
		if err != nil || t2 != "cached-2" || oauthCalls.Load() != 2 {
			t.Fatalf("expected refresh after Invalidate, got (%q, %v, calls=%d)", t2, err, oauthCalls.Load())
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

// newTestServiceAccount returns a service account with a fresh RSA key for
// the token-exchange tests.
func newTestServiceAccount(t *testing.T) *ServiceAccount {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &ServiceAccount{
		ClientEmail:  "test@example.iam.gserviceaccount.com",
		PrivateKeyID: "test-key-id",
		PrivateKey:   string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
	}
}

// TestTokenCacheExpiresInClampAndDefault checks that a huge expires_in is
// clamped instead of overflowing the duration multiplication, and that a
// non-positive expires_in keeps the one-hour default.
func TestTokenCacheExpiresInClampAndDefault(t *testing.T) {
	sa := newTestServiceAccount(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	newCache := func(expiresIn int64, calls *atomic.Int64) (*TokenCache, *time.Time) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": fmt.Sprintf("tok-%d", n),
				"expires_in":   expiresIn,
			})
		}))
		t.Cleanup(srv.Close)
		clock := now
		return &TokenCache{TokenURL: srv.URL, HTTP: srv.Client(), Now: func() time.Time { return clock }}, &clock
	}

	t.Run("huge expires_in is clamped to 24h, not overflowed", func(t *testing.T) {
		var calls atomic.Int64
		tc, clock := newCache(math.MaxInt64, &calls)
		tok, err := tc.Token(t.Context(), sa)
		if err != nil || tok != "tok-1" || calls.Load() != 1 {
			t.Fatalf("first token = (%q, %v, calls %d)", tok, err, calls.Load())
		}
		// 23 hours in, the clamped 24h token is still cached. An overflowed
		// (negative) lifetime would have expired it immediately.
		*clock = now.Add(23 * time.Hour)
		tok, err = tc.Token(t.Context(), sa)
		if err != nil || tok != "tok-1" || calls.Load() != 1 {
			t.Fatalf("token at +23h = (%q, %v, calls %d), want the cached tok-1", tok, err, calls.Load())
		}
		// Past the 24h clamp the token is renewed.
		*clock = now.Add(24*time.Hour + 2*time.Minute)
		tok, err = tc.Token(t.Context(), sa)
		if err != nil || tok != "tok-2" || calls.Load() != 2 {
			t.Fatalf("token past the clamp = (%q, %v, calls %d), want a renewed tok-2", tok, err, calls.Load())
		}
	})

	t.Run("non-positive expires_in keeps the one-hour default", func(t *testing.T) {
		var calls atomic.Int64
		tc, clock := newCache(0, &calls)
		if _, err := tc.Token(t.Context(), sa); err != nil {
			t.Fatal(err)
		}
		*clock = now.Add(30 * time.Minute)
		tok, err := tc.Token(t.Context(), sa)
		if err != nil || tok != "tok-1" || calls.Load() != 1 {
			t.Fatalf("token at +30m = (%q, %v, calls %d), want the cached tok-1", tok, err, calls.Load())
		}
		*clock = now.Add(61 * time.Minute)
		tok, err = tc.Token(t.Context(), sa)
		if err != nil || tok != "tok-2" || calls.Load() != 2 {
			t.Fatalf("token at +61m = (%q, %v, calls %d), want a renewed tok-2", tok, err, calls.Load())
		}
	})
}

// TestTokenCacheColdFetchSingleflight checks that concurrent cold misses
// share one fetch, that an Invalidate mid-flight keeps the stale answer out
// of the cache, and that a waiter can cancel its own wait.
func TestTokenCacheColdFetchSingleflight(t *testing.T) {
	sa := newTestServiceAccount(t)

	t.Run("Invalidate on a zero-value cache is a safe no-op", func(t *testing.T) {
		(&TokenCache{}).Invalidate(sa)
		(&TokenCache{}).Invalidate(nil)
	})

	t.Run("concurrent cold misses share one fetch", func(t *testing.T) {
		var calls atomic.Int64
		hit := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				close(hit)
			}
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "shared", "expires_in": 3600})
		}))
		t.Cleanup(srv.Close)
		tc := &TokenCache{TokenURL: srv.URL, HTTP: srv.Client()}

		const goroutines = 16
		start := make(chan struct{})
		errs := make(chan error, goroutines)
		var wg sync.WaitGroup
		for i := 0; i < goroutines; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				tok, err := tc.Token(context.Background(), sa)
				if err != nil || tok != "shared" {
					errs <- fmt.Errorf("token = (%q, %v)", tok, err)
					return
				}
				errs <- nil
			}()
		}
		close(start)
		<-hit // the leader's fetch is in flight and held
		// Give every caller time to pile onto the in-flight call.
		time.Sleep(100 * time.Millisecond)
		close(release)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Error(err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("token endpoint hit %d times, want exactly 1", calls.Load())
		}
	})

	t.Run("Invalidate mid-flight does not cache the stale token", func(t *testing.T) {
		var calls atomic.Int64
		firstHit := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				close(firstHit)
				<-release
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "stale", "expires_in": 3600})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("fresh-%d", n), "expires_in": 3600})
		}))
		t.Cleanup(srv.Close)
		tc := &TokenCache{TokenURL: srv.URL, HTTP: srv.Client()}

		leaderDone := make(chan error, 1)
		go func() {
			tok, err := tc.Token(context.Background(), sa)
			if err != nil || tok != "stale" {
				leaderDone <- fmt.Errorf("leader token = (%q, %v)", tok, err)
				return
			}
			leaderDone <- nil
		}()
		<-firstHit // the fetch is in flight
		tc.Invalidate(sa)
		close(release)
		if err := <-leaderDone; err != nil {
			t.Fatal(err)
		}
		// The stale answer must not be cached: the next call fetches anew.
		tok, err := tc.Token(t.Context(), sa)
		if err != nil || tok != "fresh-2" || calls.Load() != 2 {
			t.Fatalf("after Invalidate mid-flight = (%q, %v, calls %d), want fresh-2 with 2 calls", tok, err, calls.Load())
		}
		// The fresh answer is cached.
		tok, err = tc.Token(t.Context(), sa)
		if err != nil || tok != "fresh-2" || calls.Load() != 2 {
			t.Fatalf("fresh token not cached = (%q, %v, calls %d)", tok, err, calls.Load())
		}
	})

	t.Run("a waiter cancellation returns ctx.Err", func(t *testing.T) {
		var calls atomic.Int64
		firstHit := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			close(firstHit)
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 3600})
		}))
		t.Cleanup(srv.Close)
		tc := &TokenCache{TokenURL: srv.URL, HTTP: srv.Client()}

		leaderDone := make(chan error, 1)
		go func() {
			_, err := tc.Token(context.Background(), sa)
			leaderDone <- err
		}()
		<-firstHit // the leader's fetch is in flight and held

		ctx, cancel := context.WithCancel(context.Background())
		waiterDone := make(chan error, 1)
		go func() {
			_, err := tc.Token(ctx, sa)
			waiterDone <- err
		}()
		// Let the waiter block on the in-flight call, then cancel its ctx.
		time.Sleep(50 * time.Millisecond)
		cancel()
		if err := <-waiterDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter error = %v, want context.Canceled", err)
		}
		close(release)
		if err := <-leaderDone; err != nil {
			t.Fatalf("leader error = %v", err)
		}
	})
}

// TestPurgeGCSDeleteEscapesObjectName checks that a GCS DELETE escapes an
// object name holding +, & and = exactly once, as url.PathEscape does.
func TestPurgeGCSDeleteEscapesObjectName(t *testing.T) {
	const prefix = "ns/w1/"
	name := "ns/w1/a+b&c=d.txt"
	var deletedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]string{{"name": name}}})
			return
		}
		deletedPath = r.URL.EscapedPath()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	res, err := PurgeGCS(t.Context(), &GCSTarget{
		BaseURL: srv.URL,
		Bucket:  "my-gcs",
		Token:   func(context.Context) (string, error) { return "tok", nil },
		HTTP:    srv.Client(),
	}, prefix, 10)
	if err != nil || res.Deleted != 1 {
		t.Fatalf("purge = (%+v, %v)", res, err)
	}
	want := "/storage/v1/b/my-gcs/o/" + url.PathEscape(name)
	// url.PathEscape encodes a path segment: / becomes %2F while the
	// sub-delims +, & and = stay literal, as RFC 3986 allows in a segment.
	if want != "/storage/v1/b/my-gcs/o/ns%2Fw1%2Fa+b&c=d.txt" {
		t.Fatalf("unexpected PathEscape output %q", want)
	}
	if deletedPath != want {
		t.Fatalf("DELETE path = %q, want %q", deletedPath, want)
	}
}

// TestChunkS3DeleteBatchesEscapedLength checks that the delete batching
// counts the XML-escaped length of keys near MaxDeleteBodyBytes and never
// exceeds it.
func TestChunkS3DeleteBatchesEscapedLength(t *testing.T) {
	// "&" escapes to "&amp;" (5 bytes), "<" to "&lt;" and ">" to "&gt;"
	// (4 bytes each).
	amp := strings.Repeat("&", 838844) // escaped: 4,194,220 bytes
	tricky := "<>&"                    // escaped: "&lt;&gt;&amp;", 13 bytes

	batches, err := chunkS3DeleteBatches([]string{amp, tricky}, MaxDeleteBatchSize, MaxDeleteBodyBytes)
	if err != nil {
		t.Fatal(err)
	}
	// By raw length both keys would fit in one 4 MiB batch (838,939 bytes
	// with overhead); two batches prove the escaped length is counted.
	if len(batches) != 2 {
		t.Fatalf("got %d batches, want 2: the escaped length must push %q into its own batch", len(batches), tricky)
	}
	if len(batches[0].keys) != 1 || batches[0].keys[0] != amp ||
		len(batches[1].keys) != 1 || batches[1].keys[0] != tricky {
		t.Fatalf("batch keys = %d and %d, want [amp] and [tricky]", len(batches[0].keys), len(batches[1].keys))
	}
	for i, batch := range batches {
		if len(batch.body) > MaxDeleteBodyBytes {
			t.Errorf("batch %d body is %d bytes, over MaxDeleteBodyBytes %d", i, len(batch.body), MaxDeleteBodyBytes)
		}
	}
	if !strings.Contains(string(batches[0].body), "&amp;") {
		t.Error("batch 0 body does not hold the escaped &amp;")
	}
	if !strings.Contains(string(batches[1].body), "&lt;&gt;&amp;") {
		t.Errorf("batch 1 body does not hold the escaped key: %q", batches[1].body)
	}

	// A single key whose escaped form alone exceeds the limit is refused;
	// its raw length (1 MiB) would fit.
	tooBig := strings.Repeat("<", 1048576) // escaped: 4,194,304 bytes
	if _, err := chunkS3DeleteBatches([]string{tooBig}, MaxDeleteBatchSize, MaxDeleteBodyBytes); err == nil {
		t.Fatal("expected a key-exceeded-limit error for an escaped key over MaxDeleteBodyBytes")
	} else if !strings.Contains(err.Error(), "exceeded request size limit") {
		t.Fatalf("error = %v, want the key-exceeded-limit status", err)
	}
}

// TestTokenCachePanicRecovery proves that when a leader's token fetch panics
// (e.g. via a misbehaving RoundTripper), the deferred cleanup in TokenCache.Token
// still removes the inflight entry and closes the done channel, so a subsequent
// caller starts a fresh fetch instead of deadlocking forever on a stale inflight
// call that will never complete.
func TestTokenCachePanicRecovery(t *testing.T) {
	sa := newTestServiceAccount(t)

	var serverCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := serverCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("recovered-%d", n),
			"expires_in":   3600,
		})
	}))
	t.Cleanup(srv.Close)

	var transportCalls atomic.Int64
	panickingTransport := &panickyRoundTripper{
		fallback: srv.Client().Transport,
		calls:    &transportCalls,
	}
	tc := &TokenCache{
		TokenURL: srv.URL,
		HTTP:     &http.Client{Transport: panickingTransport},
	}

	// First call: the leader's fetch panics inside fetchToken. The deferred
	// cleanup must still run during panic unwind, removing the inflight entry.
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected the first Token call to panic")
			}
		}()
		_, _ = tc.Token(context.Background(), sa)
	}()

	// Second call: must succeed with a fresh fetch, proving the inflight
	// entry was cleaned up and no deadlock occurred.
	tok, err := tc.Token(context.Background(), sa)
	if err != nil {
		t.Fatalf("second Token call failed after panic recovery: %v", err)
	}
	if tok != "recovered-1" {
		t.Fatalf("second token = %q, want recovered-1 (fresh fetch after panic)", tok)
	}

	// Third call: the recovered token is now cached.
	tok, err = tc.Token(context.Background(), sa)
	if err != nil || tok != "recovered-1" {
		t.Fatalf("third Token call = (%q, %v), want cached recovered-1", tok, err)
	}
	if serverCalls.Load() != 1 {
		t.Fatalf("token endpoint hit %d times, want exactly 1 (only the post-panic fetch reached the server)", serverCalls.Load())
	}
	if transportCalls.Load() != 2 {
		t.Fatalf("transport called %d times, want exactly 2 (panic + fresh fetch)", transportCalls.Load())
	}
}

// panickyRoundTripper panics on the first RoundTrip call, then delegates to
// the fallback transport. It simulates a leader fetch that crashes mid-flight.
type panickyRoundTripper struct {
	fallback http.RoundTripper
	calls    *atomic.Int64
}

func (p *panickyRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if p.calls.Add(1) == 1 {
		panic("simulated leader fetch panic")
	}
	return p.fallback.RoundTrip(r)
}
