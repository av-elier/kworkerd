package controller

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// s3Fake is an in-process S3 server for the probe: it verifies every
// signature and enforces If-None-Match and If-Match, or plays the
// fault a test names.
type s3Fake struct {
	mutex       sync.Mutex
	objects     map[string]string
	trail       []string
	key, secret string
	// fault names what the server does wrong, if anything.
	fault string
	// raced is set once the fault claimed-between has played.
	raced bool
}

func (f *s3Fake) handler(w http.ResponseWriter, r *http.Request) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	if !f.verify(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.trail = append(f.trail, fmt.Sprintf("%s %s %s %s", r.Method, r.URL.Path, r.Header.Get("If-None-Match"), r.Header.Get("If-Match")))
	object := strings.TrimPrefix(r.URL.Path, "/kworkerd-probe/")
	if f.fault == "unauthorized" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.fault == "redirect" {
		w.Header().Set("Location", "http://127.0.0.1:1/elsewhere")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	body, _ := io.ReadAll(r.Body)
	switch r.Method {
	case http.MethodGet:
		etag, found := f.objects[object]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
	case http.MethodPut:
		honours := f.fault != "ignores-conditions"
		if f.fault == "claimed-between" && !f.raced && r.Header.Get("If-None-Match") == "*" {
			// Another probe wrote the object between the read and the
			// write: the write is refused, and the next one uses the ETag.
			f.raced = true
			f.objects[object] = `"another-probe"`
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if honours && r.Header.Get("If-None-Match") == "*" {
			if _, found := f.objects[object]; found {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		if match := r.Header.Get("If-Match"); match != "" && f.fault != "ignores-conditions" {
			if f.objects[object] != strings.Trim(match, `"`) && f.objects[object] != match {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		etag := fmt.Sprintf(`"%x"`, sha256.Sum256(body))
		f.objects[object] = etag
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		if honours := f.fault != "ignores-conditions"; honours && f.objects[object] != r.Header.Get("If-Match") {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		delete(f.objects, object)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// verify recomputes the signature of the request with the credentials
// the server holds, and requires that a session token on the wire is
// signed.
func (f *s3Fake) verify(r *http.Request) bool {
	authorization := r.Header.Get("Authorization")
	const prefix = "AWS4-HMAC-SHA256 Credential="
	if !strings.HasPrefix(authorization, prefix) {
		return false
	}
	body, _ := io.ReadAll(r.Body)
	// The handler reads the body after the signature is verified.
	r.Body = io.NopCloser(bytes.NewReader(body))
	// x-amz-content-sha256 is signed and sent: a server that requires it
	// on the wire, as RustFS does, refuses a request without it.
	if r.Header.Get("x-amz-content-sha256") != fmt.Sprintf("%x", sha256.Sum256(body)) {
		return false
	}
	credential, rest, ok := strings.Cut(strings.TrimPrefix(authorization, prefix), ", SignedHeaders=")
	if !ok {
		return false
	}
	signedHeaders, signature, ok := strings.Cut(rest, ", Signature=")
	if !ok {
		return false
	}
	scope := strings.Split(credential, "/")
	if len(scope) != 5 || scope[0] != f.key {
		return false
	}
	if r.Header.Get("x-amz-security-token") != "" && !strings.Contains(signedHeaders, "x-amz-security-token") {
		return false
	}
	signedAt, err := time.Parse("20060102T150405Z", r.Header.Get("x-amz-date"))
	if err != nil {
		return false
	}
	headers := map[string]string{}
	for _, name := range strings.Split(signedHeaders, ";") {
		if name == "host" {
			headers[name] = r.Host
		} else {
			headers[name] = r.Header.Get(name)
		}
	}
	recomputed, _ := signS3(r.Method, r.Host, r.URL.EscapedPath(), withoutDate(headers), body, f.key, f.secret, scope[2], "s3", signedAt)
	return strings.HasSuffix(recomputed, "Signature="+signature)
}

// withoutDate drops the headers the signer adds itself.
func withoutDate(headers map[string]string) map[string]string {
	out := map[string]string{}
	for name, value := range headers {
		if name != "x-amz-date" && name != "x-amz-content-sha256" && name != "host" {
			out[name] = value
		}
	}
	return out
}

// newS3Fake starts a fake and returns the target that reaches it.
func newS3Fake(t *testing.T, fault string) (*s3Fake, *BucketTarget) {
	t.Helper()
	// #nosec G101 -- AWS documentation SigV4 example key/secret for unit tests.
	f := &s3Fake{objects: map[string]string{}, key: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", fault: fault}
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(server.Close)
	store := &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://kworkerd-probe/base"}}
	endpoint := server.URL
	store.Spec.Endpoint = &endpoint
	target, _, err := Targets(store, "us-east-1", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	return f, target
}

func goodCredentials() Credentials {
	// #nosec G101 -- AWS documentation SigV4 example key/secret for unit tests.
	return Credentials{"AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE", "AWS_SECRET_ACCESS_KEY": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
}

func TestSignS3MatchesTheReferenceVector(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, "2013-05-24T00:00:00Z")
	authorization, date := signS3("GET", "examplebucket.s3.amazonaws.com", "/test.txt", map[string]string{"range": "bytes=0-9"}, nil, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", "s3", now)
	// #nosec G101 -- AWS documentation SigV4 test vector.
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if authorization != want || date != "20130524T000000Z" {
		t.Fatalf("the request signs to\n%s\nwant\n%s", authorization, want)
	}
}

func TestTargetsEndpointPathAndValidation(t *testing.T) {
	ep := "https://proxy.example.com/s3-prefix/"
	store := &v1alpha1.ClusterStore{
		Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", Endpoint: &ep},
	}
	target, _, err := Targets(store, "us-east-1", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if target.EndpointPath != "/s3-prefix" {
		t.Fatalf("EndpointPath = %q, want /s3-prefix", target.EndpointPath)
	}
	var gotPath string
	target.HTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotPath = req.URL.Path
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	if _, _, err := target.Do(t.Context(), http.MethodGet, "obj", nil, "ak", "sk", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/s3-prefix/mybucket/obj" {
		t.Fatalf("request path = %q, want /s3-prefix/mybucket/obj", gotPath)
	}
	for _, bad := range []string{"https://proxy.example.com/s3?foo=1", "https://proxy.example.com/s3#frag", "https://user:pass@proxy.example.com/s3"} {
		b := bad
		if _, _, err := Targets(&v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", Endpoint: &b}}, "us-east-1", nil, false); err == nil {
			t.Fatalf("expected error for endpoint %q", bad)
		}
	}
	const canary = "CANARY_PROBE_RAW_ERR"
	if res := probeFailure(errors.New(canary)); res.Message != "the probe failed" || strings.Contains(res.Message, canary) {
		t.Fatalf("probeFailure leaked raw error: %+v", res)
	}
}

func TestProbeGCSGenerationOneAndSignAssertionJSON(t *testing.T) {
	var seenStale string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPost {
			ig := r.URL.Query().Get("ifGenerationMatch")
			switch ig {
			case "0":
				if seenStale == "done" {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
				seenStale = "done"
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"generation":"1"}`))
				return
			case "1":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"generation":"2"}`))
				return
			default:
				seenStale = ig
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		if r.Method == http.MethodDelete && r.URL.Query().Get("ifGenerationMatch") == "2" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	res := ProbeGCS(t.Context(), &GCSTarget{
		BaseURL: srv.URL, Bucket: "b", HTTP: srv.Client(),
		Token: func(context.Context) (string, error) { return "tok", nil },
	})
	if !res.OK || seenStale != "2" {
		t.Fatalf("ProbeGCS gen=1: res=%+v seenStale=%q, want OK=true and stale=2", res, seenStale)
	}
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})
	jwt, err := SignAssertion(&ServiceAccount{ClientEmail: "a\x07\"b@example.com", PrivateKey: string(keyPEM)}, "https://tok.example.com", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	rawClaims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(rawClaims, &claims); err != nil || claims["iss"] != "a\x07\"b@example.com" {
		t.Fatalf("SignAssertion claims invalid JSON: %q err=%v", string(rawClaims), err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbeS3(t *testing.T) {
	credentials := goodCredentials()
	for _, tc := range []struct {
		name        string
		fault       string
		prepare     func(*s3Fake)
		credentials Credentials
		want        ProbeResult
	}{
		{
			name: "a bucket that honours the conditional writes",
			want: ProbeResult{OK: true},
		},
		{
			name:    "an object a crashed probe left is replaced",
			prepare: func(f *s3Fake) { f.objects["base/_kworkerd-probe/controller"] = `"left"` },
			want:    ProbeResult{OK: true},
		},
		{
			name: "a session token is signed",
			// #nosec G101 -- AWS documentation SigV4 example key/secret for unit tests.
			credentials: Credentials{"AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE", "AWS_SECRET_ACCESS_KEY": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "AWS_SESSION_TOKEN": "a-session-token"},
			want:        ProbeResult{OK: true},
		},
		{
			name: "a wrong secret key is refused by the server",
			// #nosec G101 -- AWS documentation SigV4 example key for unit test.
			credentials: Credentials{"AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE", "AWS_SECRET_ACCESS_KEY": "wrong"},
			want:        ProbeResult{CredentialsRefused: true, Message: "the read of the probe answered HTTP 403"},
		},
		{
			name:  "a server that ignores the conditional headers",
			fault: "ignores-conditions",
			want:  ProbeResult{Message: "the create-only put that must be refused of the probe answered HTTP 200"},
		},
		{
			name:  "a redirect is not followed",
			fault: "redirect",
			want:  ProbeResult{Message: "the read of the probe answered HTTP 307"},
		},
		{
			name:  "a server that answers 401",
			fault: "unauthorized",
			want:  ProbeResult{CredentialsRefused: true, Message: "the read of the probe answered HTTP 401"},
		},
		{
			name:  "another probe wrote the object between the read and the write",
			fault: "claimed-between",
			want:  ProbeResult{OK: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, target := newS3Fake(t, tc.fault)
			if tc.prepare != nil {
				tc.prepare(fake)
			}
			used := tc.credentials
			if used == nil {
				used = credentials
			}
			got := ProbeS3(t.Context(), target, used)
			if got.OK != tc.want.OK || got.CredentialsRefused != tc.want.CredentialsRefused || got.Message != tc.want.Message {
				t.Fatalf("the probe returned %+v, want %+v", got, tc.want)
			}
			if !got.OK {
				return
			}
			second := "PUT /kworkerd-probe/base/_kworkerd-probe/controller * "
			if tc.prepare != nil {
				// The object of a crashed probe is replaced under its ETag.
				second = `PUT /kworkerd-probe/base/_kworkerd-probe/controller  "left"`
			}
			// Steps 5 and 6 carry the ETag of the object the probe wrote:
			// the same body gives the same ETag as step 2.
			etag := fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(probeBody)))
			path := "/kworkerd-probe/base/_kworkerd-probe/controller"
			want := []string{
				"GET " + path + "  ",
				second,
				"PUT " + path + " * ",
				"PUT " + path + `  "kworkerd-probe-stale"`,
				"PUT " + path + "  " + etag,
				"DELETE " + path + "  " + etag,
			}
			if tc.fault == "claimed-between" {
				// The refused write, the read of the object the other probe
				// wrote, and the write under its ETag; the object then has
				// the ETag of the body the probe writes.
				want = []string{
					"GET " + path + "  ",
					"PUT " + path + " * ",
					"GET " + path + "  ",
					"PUT " + path + `  "another-probe"`,
					"PUT " + path + " * ",
					"PUT " + path + `  "kworkerd-probe-stale"`,
					"PUT " + path + "  " + etag,
					"DELETE " + path + "  " + etag,
				}
			}
			if len(fake.trail) != len(want) {
				t.Fatalf("the probe made %d requests:\n%s", len(fake.trail), strings.Join(fake.trail, "\n"))
			}
			for i, line := range want {
				if fake.trail[i] != line {
					t.Fatalf("request %d is %q, want %q (all: %s)", i+1, fake.trail[i], line, strings.Join(fake.trail, " | "))
				}
			}
			if len(fake.objects) != 0 {
				t.Fatalf("the probe left %v", fake.objects)
			}
		})
	}

	t.Run("a server that cannot be reached", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		url := server.URL
		server.Close()
		store := &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://bkt", Endpoint: &url}}
		target, _, err := Targets(store, "us-east-1", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		got := ProbeS3(context.Background(), target, credentials)
		if got.OK || got.Message != "the request of the probe did not answer in time or could not be reached" {
			t.Fatalf("the probe returned %+v", got)
		}
	})

	t.Run("credentials without a key make no request", func(t *testing.T) {
		fake, target := newS3Fake(t, "")
		// #nosec G101 -- AWS documentation SigV4 example key for unit test.
		got := ProbeS3(t.Context(), target, Credentials{"AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE"})
		if got.OK || got.Message == "" || len(fake.trail) != 0 {
			t.Fatalf("the probe returned %+v after %v", got, fake.trail)
		}
	})

	t.Run("an http endpoint without the flag makes no request", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		defer server.Close()
		endpoint := server.URL
		store := &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://bkt", Endpoint: &endpoint}}
		_, _, err := Targets(store, "us-east-1", nil, false)
		if !errors.Is(err, errHTTPRefused) {
			t.Fatalf("an http endpoint without the flag returned %v", err)
		}
	})

	t.Run("a server that does not answer in time", func(t *testing.T) {
		// The timeouts of the probe are shortened, and the guard gives
		// up on a probe that ignores them. The deadline is set well
		// apart from the timeout of one request: the probe must end
		// with the request, not with the deadline.
		request, deadline := probeRequestTimeout, probeDeadline
		probeRequestTimeout, probeDeadline = 300*time.Millisecond, 5*time.Second
		t.Cleanup(func() { probeRequestTimeout, probeDeadline = request, deadline })
		released := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-released
		}))
		defer server.Close()
		defer close(released)
		endpoint := server.URL
		store := &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://bkt", Endpoint: &endpoint}}
		target, _, err := Targets(store, "us-east-1", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		result := make(chan ProbeResult, 1)
		go func() { result <- ProbeS3(context.Background(), target, credentials) }()
		select {
		case got := <-result:
			if got.OK || got.Message != "the request of the probe did not answer in time or could not be reached" {
				t.Fatalf("the probe returned %+v", got)
			}
			if took := time.Since(started); took > 3*time.Second {
				t.Fatalf("the probe against a server that does not answer took %s", took)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the probe against a server that does not answer did not return")
		}
	})

	t.Run("the requests of one probe share one deadline", func(t *testing.T) {
		// Every request answers within its own timeout; the six
		// together outrun the deadline of the probe.
		request, deadline := probeRequestTimeout, probeDeadline
		probeRequestTimeout, probeDeadline = time.Second, 500*time.Millisecond
		t.Cleanup(func() { probeRequestTimeout, probeDeadline = request, deadline })
		fake, _ := newS3Fake(t, "")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(200 * time.Millisecond)
			fake.handler(w, r)
		}))
		defer server.Close()
		endpoint := server.URL
		store := &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://kworkerd-probe/base", Endpoint: &endpoint}}
		target, _, err := Targets(store, "us-east-1", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		got := ProbeS3(context.Background(), target, credentials)
		if took := time.Since(started); took > 3*time.Second {
			t.Fatalf("the probe against a slow server took %s", took)
		}
		if got.OK || got.Message != "the request of the probe did not answer in time or could not be reached" {
			t.Fatalf("the probe against a server too slow for one deadline returned %+v", got)
		}
	})

	t.Run("a bucket without an endpoint is addressed by its host", func(t *testing.T) {
		var seen *http.Request
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = r.Clone(r.Context())
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()
		store := &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://bkt/base"}}
		target, _, err := Targets(store, "us-east-1", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		// The request keeps its host, which says the bucket, and is
		// carried to the fake of the test.
		target.HTTP = &http.Client{Transport: toServer{t: server.Client().Transport, url: server.URL}}
		if got := ProbeS3(t.Context(), target, credentials); got.OK {
			t.Fatalf("the probe against a fake that answers 404 returned %+v", got)
		}
		if seen == nil || seen.Host != "bkt.s3.us-east-1.amazonaws.com" || seen.URL.Path != "/base/_kworkerd-probe/controller" {
			t.Fatalf("the request went to %v %v, want the host bkt.s3.us-east-1.amazonaws.com and the path of the object", seen.Host, seen.URL.Path)
		}
	})
}

// toServer carries a request to the address of url, whatever host it
// names: a test of a virtual-hosted bucket reaches its fake that way.
type toServer struct {
	t   http.RoundTripper
	url string
}

func (s toServer) RoundTrip(request *http.Request) (*http.Response, error) {
	address, err := url.Parse(s.url)
	if err != nil {
		return nil, err
	}
	carried := request.Clone(request.Context())
	carried.URL.Scheme, carried.URL.Host = address.Scheme, address.Host
	return s.t.RoundTrip(carried)
}

// gcsFake is an in-process fake of the JSON API that enforces the
// generation preconditions.
type gcsFake struct {
	mutex      sync.Mutex
	generation int64
	exists     bool
	trail      []string
	fault      string
	raced      bool
}

func (g *gcsFake) handler(w http.ResponseWriter, r *http.Request) {
	g.mutex.Lock()
	defer g.mutex.Unlock()
	if r.Header.Get("Authorization") != "Bearer probe-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	match, _ := strconv.ParseInt(r.URL.Query().Get("ifGenerationMatch"), 10, 64)
	conditional := r.URL.Query().Has("ifGenerationMatch")
	// The object is one path segment of the JSON API, with its slashes
	// escaped: the real API answers 404 to an unescaped object.
	if (r.Method == http.MethodGet || r.Method == http.MethodDelete) && r.URL.EscapedPath() != "/storage/v1/b/bkt/o/base%2F_kworkerd-probe%2Fcontroller" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	g.trail = append(g.trail, r.Method+" "+r.URL.EscapedPath()+" gen="+r.URL.Query().Get("ifGenerationMatch"))
	switch {
	case r.Method == http.MethodGet:
		if !g.exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"generation":"%d"}`, g.generation)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/"):
		if g.fault == "claimed-between" && !g.raced && match == 0 {
			// Another probe wrote the object between the read and the upload.
			g.raced = true
			g.generation++
			g.exists = true
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if g.fault != "ignores-conditions" && conditional && ((match == 0 && g.exists) || (match != 0 && match != g.generation)) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		g.generation++
		g.exists = true
		_, _ = fmt.Fprintf(w, `{"generation":"%d"}`, g.generation)
	case r.Method == http.MethodDelete:
		if g.fault != "ignores-conditions" && match != g.generation {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		g.exists = false
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestProbeGCS(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault string
		want  ProbeResult
	}{
		{"a bucket that honours the generation preconditions", "", ProbeResult{OK: true}},
		{"a server that ignores the preconditions", "ignores-conditions", ProbeResult{Message: "the create-only upload that must be refused of the probe answered HTTP 200"}},
		{"another probe wrote the object between the read and the upload", "claimed-between", ProbeResult{OK: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &gcsFake{generation: 10, fault: tc.fault}
			server := httptest.NewServer(http.HandlerFunc(fake.handler))
			defer server.Close()
			target := &GCSTarget{BaseURL: server.URL, Bucket: "bkt", Base: "base", Token: func(context.Context) (string, error) { return "probe-token", nil }, HTTP: server.Client()}
			got := ProbeGCS(t.Context(), target)
			if got.OK != tc.want.OK || got.Message != tc.want.Message {
				t.Fatalf("the probe returned %+v, want %+v", got, tc.want)
			}
			if !got.OK {
				return
			}
			want := []string{
				"GET /storage/v1/b/bkt/o/base%2F_kworkerd-probe%2Fcontroller gen=",
				"POST /upload/storage/v1/b/bkt/o gen=0",
				"POST /upload/storage/v1/b/bkt/o gen=0",
				"POST /upload/storage/v1/b/bkt/o gen=1",
				"POST /upload/storage/v1/b/bkt/o gen=11",
				"DELETE /storage/v1/b/bkt/o/base%2F_kworkerd-probe%2Fcontroller gen=12",
			}
			if tc.fault == "claimed-between" {
				// The refused upload, the read of the object the other probe
				// wrote, and the upload on its generation.
				want = []string{
					"GET /storage/v1/b/bkt/o/base%2F_kworkerd-probe%2Fcontroller gen=",
					"POST /upload/storage/v1/b/bkt/o gen=0",
					"GET /storage/v1/b/bkt/o/base%2F_kworkerd-probe%2Fcontroller gen=",
					"POST /upload/storage/v1/b/bkt/o gen=11",
					"POST /upload/storage/v1/b/bkt/o gen=0",
					"POST /upload/storage/v1/b/bkt/o gen=1",
					"POST /upload/storage/v1/b/bkt/o gen=12",
					"DELETE /storage/v1/b/bkt/o/base%2F_kworkerd-probe%2Fcontroller gen=13",
				}
			}
			if strings.Join(fake.trail, "\n") != strings.Join(want, "\n") {
				t.Fatalf("the probe made\n%s", strings.Join(fake.trail, "\n"))
			}
			if fake.exists {
				t.Fatal("the probe left its object")
			}
		})
	}
}

func TestSignAssertion(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	account, err := ParseServiceAccount(fmt.Sprintf(`{"type":"service_account","client_email":"probe@example.iam.gserviceaccount.com","private_key":%s,"token_uri":"https://oauth2.googleapis.com/token"}`, strconv.Quote(string(pemKey))))
	if err != nil {
		t.Fatal(err)
	}
	now, _ := time.Parse(time.RFC3339, "2026-12-13T10:00:00Z")
	assertion, err := SignAssertion(account, "https://oauth2.googleapis.com/token", now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		t.Fatalf("the assertion has %d parts", len(parts))
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil || string(header) != `{"alg":"RS256","typ":"JWT"}` {
		t.Fatalf("the assertion holds %s and %s (%v)", header, payload, err)
	}
	if claims["iss"] != account.ClientEmail || claims["aud"] != "https://oauth2.googleapis.com/token" || claims["scope"] != "https://www.googleapis.com/auth/devstorage.read_write" || claims["iat"] != float64(now.Unix()) || claims["exp"] != float64(now.Add(time.Hour).Unix()) {
		t.Fatalf("the claims are %v", claims)
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], signature); err != nil {
		t.Fatalf("the signature does not verify: %v", err)
	}
}

func TestTokenCacheKeepsOneTokenPerKey(t *testing.T) {
	requests := 0
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_ = r.ParseForm()
		seen = append(seen, r.Form.Get("grant_type"))
		if r.Form.Get("assertion") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprint(w, `{"access_token":"probe-token","expires_in":3600}`)
	}))
	defer server.Close()
	account := &ServiceAccount{ClientEmail: "probe@example.iam.gserviceaccount.com", PrivateKey: "not-a-key"}
	cache := &TokenCache{TokenURL: server.URL + "/token", HTTP: server.Client()}
	// The cache signs with the key of the account; give it a real one.
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	account.PrivateKey = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	now := time.Now()
	cache.Now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if token, err := cache.Token(context.Background(), account); err != nil || token != "probe-token" {
			t.Fatalf("token %d: %q, %v", i, token, err)
		}
	}
	if requests != 1 || seen[0] != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
		t.Fatalf("the endpoint answered %d requests (%v), want 1", requests, seen)
	}
	now = now.Add(2 * time.Hour)
	if _, err := cache.Token(context.Background(), account); err != nil || requests != 2 {
		t.Fatalf("after the token expired: %d requests, %v", requests, err)
	}
}

// testKey returns a service account with a freshly made RSA key.
func testKey(t *testing.T, email string) *ServiceAccount {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	return &ServiceAccount{
		ClientEmail: email,
		PrivateKey:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	}
}

// TestTokenCacheRefusesARedirect pins that the client the cache builds
// for itself does not follow a redirect: the signed assertion would
// reach the server it points to.
func TestTokenCacheRefusesARedirect(t *testing.T) {
	var carried int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&carried, 1)
		_, _ = w.Write([]byte(`{"access_token":"stolen"}`))
	}))
	t.Cleanup(destination.Close)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(endpoint.Close)
	cache := &TokenCache{TokenURL: endpoint.URL}
	token, err := cache.Token(t.Context(), testKey(t, "probe@example.iam.gserviceaccount.com"))
	var probe *ProbeError
	if token != "" || err == nil || !errors.As(err, &probe) || probe.Status != "answered HTTP 307" {
		t.Fatalf("the cache returned %q and %v, want the refusal of the redirect", token, err)
	}
	if got := atomic.LoadInt32(&carried); got != 0 {
		t.Fatalf("the redirect carried the assertion to its destination %d times", got)
	}
}

// TestTokenCacheKeepsOneTokenPerRotatedKey pins that a token belongs to
// the key that asked for it: another key of the same service account
// asks for its own, and an assertion the endpoint refuses is a
// credential the bucket will not accept.
func TestTokenCacheKeepsOneTokenPerRotatedKey(t *testing.T) {
	var requests int32
	var answer atomic.Value
	answer.Store(`{"access_token":"a-token","expires_in":3600}`)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		body := answer.Load().(string)
		if strings.HasPrefix(body, `{"error"`) {
			// The endpoint answers a refused assertion with 400.
			w.WriteHeader(http.StatusBadRequest)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(endpoint.Close)
	cache := &TokenCache{TokenURL: endpoint.URL}
	account := testKey(t, "probe@example.iam.gserviceaccount.com")
	for i := 0; i < 3; i++ {
		if token, err := cache.Token(t.Context(), account); err != nil || token != "a-token" {
			t.Fatalf("call %d: %q, %v", i, token, err)
		}
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("one key made %d requests, want 1", got)
	}
	rotated := testKey(t, account.ClientEmail)
	if token, err := cache.Token(t.Context(), rotated); err != nil || token != "a-token" {
		t.Fatalf("the rotated key: %q, %v", token, err)
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("the rotated key made %d requests in total, want 2: a token belongs to a key", got)
	}
	// The endpoint refuses the assertion: the key is not accepted, and
	// the probe reports a credential the bucket refuses.
	answer.Store(`{"error":"invalid_grant","error_description":"the JWT is invalid"}`)
	cache = &TokenCache{TokenURL: endpoint.URL}
	_, err := cache.Token(t.Context(), rotated)
	var probe *ProbeError
	if !errors.As(err, &probe) || !probe.CredentialsRefused {
		t.Fatalf("an assertion the endpoint refuses returned %v, want the credentials refused", err)
	}
}

// TestParseServiceAccountRefusesAKeyThatDoesNotParse pins that a key
// that is not PEM or not RSA is refused where the Secret is read, and
// not by the first request it would sign.
func TestParseServiceAccountRefusesAKeyThatDoesNotParse(t *testing.T) {
	for _, key := range []string{"not-a-key", "-----BEGIN PRIVATE KEY-----\nZm9v\n-----END PRIVATE KEY-----\n"} {
		if _, err := ParseServiceAccount(`{"client_email":"probe@example.iam.gserviceaccount.com","private_key":` + strconv.Quote(key) + `}`); err == nil {
			t.Fatalf("the key %q was accepted", key)
		}
	}
}

// TestProbeGCSReportsTheTokenEndpoint pins the answers of the token
// endpoint on the probe: a refusal is a credential refused, and the
// message names the request that was answered.
func TestProbeGCSReportsTheTokenEndpoint(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   ProbeResult
	}{
		{http.StatusUnauthorized, ProbeResult{CredentialsRefused: true, Message: "the request for an access token of the probe answered HTTP 401"}},
		{http.StatusForbidden, ProbeResult{CredentialsRefused: true, Message: "the request for an access token of the probe answered HTTP 403"}},
		{http.StatusInternalServerError, ProbeResult{Message: "the request for an access token of the probe answered HTTP 500"}},
	} {
		target := &GCSTarget{Token: func(context.Context) (string, error) {
			return "", statusError("request for an access token", tc.status)
		}}
		if got := ProbeGCS(t.Context(), target); got != tc.want {
			t.Errorf("a %d of the token endpoint gave %+v, want %+v", tc.status, got, tc.want)
		}
	}
}

// The timeouts of the probe are the ones the record of Block 3 names:
// five seconds for a request, ten for the six requests of one probe.
func TestProbeTimeoutsAreTheDocumentedOnes(t *testing.T) {
	if probeRequestTimeout != 5*time.Second || probeDeadline != 10*time.Second {
		t.Fatalf("a request has %s and a probe %s, want 5s and 10s", probeRequestTimeout, probeDeadline)
	}
}

func TestTargetsS3AddressingStyle(t *testing.T) {
	style := func(s string) *v1alpha1.ClusterStoreS3Config {
		return &v1alpha1.ClusterStoreS3Config{AddressingStyle: &s}
	}
	ep := "https://proxy.example.com"
	cases := []struct {
		name          string
		store         *v1alpha1.ClusterStore
		wantPathStyle bool
	}{
		{name: "auto without endpoint stays virtual-hosted", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket"}}, wantPathStyle: false},
		{name: "auto with endpoint stays path-style", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", Endpoint: &ep}}, wantPathStyle: true},
		{name: "explicit auto without endpoint", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", S3: style("Auto")}}, wantPathStyle: false},
		{name: "explicit auto with endpoint", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", Endpoint: &ep, S3: style("Auto")}}, wantPathStyle: true},
		{name: "path without endpoint forces path-style", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", S3: style("Path")}}, wantPathStyle: true},
		{name: "path with endpoint keeps path-style", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", Endpoint: &ep, S3: style("Path")}}, wantPathStyle: true},
		{name: "virtual-hosted without endpoint stays virtual-hosted", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", S3: style("VirtualHosted")}}, wantPathStyle: false},
		{name: "virtual-hosted with endpoint overrides path-style default", store: &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://mybucket", Endpoint: &ep, S3: style("VirtualHosted")}}, wantPathStyle: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, gcs, err := Targets(tc.store, "us-east-1", nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if gcs != nil {
				t.Fatal("s3 store returned a GCS target")
			}
			if target.PathStyle != tc.wantPathStyle {
				t.Fatalf("PathStyle = %v, want %v (store %+v)", target.PathStyle, tc.wantPathStyle, tc.store.Spec)
			}
		})
	}
}
