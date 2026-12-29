package stager

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestLoadPullSecretsAndParsing(t *testing.T) {
	const canary = "CANARY_REG_PASS_99"
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	t.Run("precedence, aliases, port preservation, earliest index wins", func(t *testing.T) {
		dir := t.TempDir()
		s0 := filepath.Join(dir, "0000")
		s1 := filepath.Join(dir, "0001")
		if err := os.MkdirAll(s0, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(s1, 0o750); err != nil {
			t.Fatal(err)
		}
		cfg0 := fmt.Sprintf(`{"auths":{
			"https://index.docker.io/v1/":{"auth":"%s","username":"ignored","password":"ignored"},
			"127.0.0.1:5000":{"username":"u5000","password":"p5000"},
			"https://ghcr.io/org":{"auth":"%s"}
		}}`, b64("hubu:hubp"), b64("ghu:ghp"))
		cfg1 := fmt.Sprintf(`{"auths":{
			"docker.io":{"auth":"%s"},
			"127.0.0.1:6000":{"username":"u6000","password":"p6000"}
		}}`, b64("later:later"))
		if err := os.WriteFile(filepath.Join(s0, "config.json"), []byte(cfg0), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s1, "config.json"), []byte(cfg1), 0o600); err != nil {
			t.Fatal(err)
		}
		creds, err := loadPullSecrets(dir, "ghcr.io")
		if err != nil {
			t.Fatalf("loadPullSecrets failed: %v", err)
		}
		if c := creds["registry-1.docker.io"]; c.Username != "hubu" || c.Password != "hubp" {
			t.Fatalf("docker hub alias mismatch or precedence failed: %+v", c)
		}
		if c := creds["127.0.0.1:5000"]; c.Username != "u5000" || c.Password != "p5000" {
			t.Fatalf("port 5000 cred = %+v", c)
		}
		if c := creds["127.0.0.1:6000"]; c.Username != "u6000" || c.Password != "p6000" {
			t.Fatalf("port 6000 cred = %+v", c)
		}
		if c := creds["ghcr.io"]; c.Username != "ghu" || c.Password != "ghp" {
			t.Fatalf("ghcr cred = %+v", c)
		}
		if _, ok := creds["evil.example"]; ok {
			t.Fatal("host isolation violated")
		}
	})

	t.Run("rejects duplicates (ExitFailed not 10/11), helpers, bad URLs, and sanitizes canary", func(t *testing.T) {
		// #nosec G101 -- synthetic malformed Docker config JSON fixtures for negative tests.
		badConfigs := map[string]string{
			"dup auths":        `{"auths":{"a.io":{"username":"u","password":"` + canary + `"},"a.io":{"username":"x","password":"y"}}}`,
			"dup vars key":     `{"vars":{"a":"` + canary + `","a":"2"}}`,
			"trailing token":   `{"auths":{}} trailing`,
			"credsStore":       `{"credsStore":"desktop","auths":{}}`,
			"credHelpers":      `{"credHelpers":{"ghcr.io":"pass"},"auths":{}}`,
			"userinfo":         `{"auths":{"https://user:` + canary + `@ghcr.io":{"auth":"` + b64("u:p") + `"}}}`,
			"query":            `{"auths":{"https://ghcr.io?x=` + canary + `":{"auth":"` + b64("u:p") + `"}}}`,
			"fragment":         `{"auths":{"https://ghcr.io#` + canary + `":{"auth":"` + b64("u:p") + `"}}}`,
			"ftp scheme":       `{"auths":{"ftp://ghcr.io":{"auth":"` + b64("u:p") + `"}}}`,
			"bad base64":       `{"auths":{"ghcr.io":{"auth":"%%%` + canary + `%%%"}}}`,
			"missing colon":    `{"auths":{"ghcr.io":{"auth":"` + b64(canary) + `"}}}`,
			"empty auth entry": `{"auths":{"ghcr.io":{}}}`,
		}
		for name, body := range badConfigs {
			t.Run(name, func(t *testing.T) {
				_, _, needsHelper, err := parseDockerConfig([]byte(body), "ghcr.io")
				if err == nil && needsHelper {
					err = failedErr("pull secret credential helpers are not supported")
				}
				if err == nil {
					t.Fatalf("%s unexpectedly accepted", name)
				}
				if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
					t.Fatalf("%s exit code = %d, want %d (err=%q)", name, got, stagercontract.ExitFailed, err.Error())
				}
				if strings.Contains(err.Error(), canary) {
					t.Fatalf("%s leaked canary: %q", name, err.Error())
				}
			})
		}
	})

	t.Run("caps pull secret count, auth entries, and aggregate bytes", func(t *testing.T) {
		manyDir := t.TempDir()
		for i := 0; i <= stagercontract.MaxPullSecrets; i++ {
			sd := filepath.Join(manyDir, fmt.Sprintf("%04d", i))
			if err := os.MkdirAll(sd, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sd, "config.json"), []byte(`{"auths":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := loadPullSecrets(manyDir, "ghcr.io"); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for too many pull secrets, got %v", err)
		}

		var entries []string
		for i := 0; i <= MaxAuthEntries; i++ {
			entries = append(entries, fmt.Sprintf(`"r%d.io":{"username":"u","password":"p"}`, i))
		}
		if _, _, _, err := parseDockerConfig([]byte(`{"auths":{`+strings.Join(entries, ",")+`}}`), "ghcr.io"); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for too many auth entries, got %v", err)
		}

		aggDir := t.TempDir()
		pad := strings.Repeat(" ", MaxPullSecretBytes-32)
		for i := 0; i < 5; i++ {
			sd := filepath.Join(aggDir, fmt.Sprintf("%04d", i))
			if err := os.MkdirAll(sd, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sd, "config.json"), []byte(`{"auths":{}}`+pad), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := loadPullSecrets(aggDir, "ghcr.io"); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("expected ExitFailed for aggregate size limit, got %v", err)
		}
	})

	t.Run("resilient credsStore credHelpers Docker Desktop empty entries and multi-secret aggregation", func(t *testing.T) {
		// #nosec G101 -- synthetic Docker config fixtures.
		desktopCfg := `{"credsStore":"desktop","credHelpers":{"other.io":"pass"},"auths":{"https://index.docker.io/v1/":{},"ghcr.io":{"username":"ghu","password":"ghp"}}}`
		creds, _, needsHelper, err := parseDockerConfig([]byte(desktopCfg), "ghcr.io")
		if err != nil || needsHelper || creds["ghcr.io"].Username != "ghu" {
			t.Fatalf("desktop static target = (%+v, needsHelper=%v, err=%v)", creds, needsHelper, err)
		}
		// Empty {} entry backed by credsStore fails symmetrically when it IS the target.
		if _, _, needsHelper, err := parseDockerConfig([]byte(desktopCfg), "registry-1.docker.io"); err != nil || !needsHelper {
			t.Fatalf("desktop empty target = (needsHelper=%v, err=%v), want (true, nil)", needsHelper, err)
		}
		// Non-empty auths lacking targetLookupKey with credsStore fails symmetrically.
		if _, _, needsHelper, err := parseDockerConfig([]byte(desktopCfg), "quay.io"); err != nil || !needsHelper {
			t.Fatalf("desktop missing target = (needsHelper=%v, err=%v), want (true, nil)", needsHelper, err)
		}
		// Empty {} entry WITHOUT helper still fails closed.
		if _, _, _, err := parseDockerConfig([]byte(`{"auths":{"ghcr.io":{}}}`), "ghcr.io"); err == nil {
			t.Fatal("empty entry without helper must fail")
		}
		// Multi-secret aggregation: Secret 0000 satisfies ghcr.io even when Secret 0001 has credsStore.
		dir := t.TempDir()
		s0, s1 := filepath.Join(dir, "0000"), filepath.Join(dir, "0001")
		_ = os.MkdirAll(s0, 0o750)
		_ = os.MkdirAll(s1, 0o750)
		_ = os.WriteFile(filepath.Join(s0, "config.json"), []byte(`{"auths":{"ghcr.io":{"username":"u0","password":"p0"}}}`), 0o600)
		_ = os.WriteFile(filepath.Join(s1, "config.json"), []byte(`{"credsStore":"desktop","auths":{}}`), 0o600)
		got, err := loadPullSecrets(dir, "ghcr.io")
		if err != nil || got["ghcr.io"].Username != "u0" {
			t.Fatalf("multi-secret aggregation = (%+v, %v)", got, err)
		}
		if _, err := loadPullSecrets(dir, "quay.io"); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("missing target with credsStore in Secret 0001 must fail, got %v", err)
		}
	})
}

func TestLoadPullSecretsSymlinkPinning(t *testing.T) {
	// Isolated Linux symlink subtest (skips cleanly on Windows without symlink privilege).
	dir := t.TempDir()
	probeLink := filepath.Join(dir, "probe")
	if err := os.Symlink("target", probeLink); err != nil {
		t.Skipf("symlinks unavailable on host: %v", err)
	}
	_ = os.Remove(probeLink)

	t.Run("kubelet ..data layout succeeds", func(t *testing.T) {
		base := t.TempDir()
		sec := filepath.Join(base, "0000")
		gen := filepath.Join(sec, "..gen1")
		if err := os.MkdirAll(gen, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gen, "config.json"), []byte(`{"auths":{"ghcr.io":{"username":"u","password":"p"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..gen1", filepath.Join(sec, "..data")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..data/config.json", filepath.Join(sec, "config.json")); err != nil {
			t.Fatal(err)
		}
		creds, err := loadPullSecrets(base, "ghcr.io")
		if err != nil {
			t.Fatalf("kubelet ..data Secret layout failed: %v", err)
		}
		if creds["ghcr.io"].Username != "u" {
			t.Fatalf("unexpected creds: %+v", creds)
		}
	})

	t.Run("escaping ..data fails", func(t *testing.T) {
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "config.json"), []byte(`{"auths":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		base := t.TempDir()
		sec := filepath.Join(base, "0000")
		if err := os.MkdirAll(sec, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(sec, "..data")); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPullSecrets(base, "ghcr.io"); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("escaping ..data must fail with ExitFailed, got %v", err)
		}
	})

	t.Run("direct symlink config.json without ..data fails", func(t *testing.T) {
		outside := t.TempDir()
		target := filepath.Join(outside, "config.json")
		if err := os.WriteFile(target, []byte(`{"auths":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		base := t.TempDir()
		sec := filepath.Join(base, "0000")
		if err := os.MkdirAll(sec, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(sec, "config.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPullSecrets(base, "ghcr.io"); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("direct symlink config.json must fail with ExitFailed, got %v", err)
		}
	})
}

func TestValidateWWWAuthenticateAndRedirect(t *testing.T) {
	t.Run("WWW-Authenticate strict rules", func(t *testing.T) {
		cases := []struct {
			name      string
			origin    string
			allowHTTP bool
			headers   []string
			wantErr   bool
		}{
			{"basic ok", "https://ghcr.io:443", false, []string{`Basic realm="ghcr.io"`}, false},
			{"same-origin bearer ok", "https://ghcr.io:443", false, []string{`Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:a/b:pull"`}, false},
			{"docker hub exception ok", dockerHubRegistryOrigin, false, []string{`Bearer realm="https://auth.docker.io/token",service="registry.docker.io"`}, false},
			{"gitlab exception ok", gitlabRegistryOrigin, false, []string{`Bearer realm="https://gitlab.com/jwt/auth",service="container_registry"`}, false},
			{"gitlab wrong path refused", gitlabRegistryOrigin, false, []string{`Bearer realm="https://gitlab.com/other/auth",service="container_registry"`}, true},
			{"gitlab realm refused for other registry", "https://ghcr.io:443", false, []string{`Bearer realm="https://gitlab.com/jwt/auth"`}, true},
			{"query inside realm refused", "https://ghcr.io:443", false, []string{`Bearer realm="https://ghcr.io/t?a=1,2",service="ghcr.io"`}, true},
			{"trailing empty query inside realm refused", "https://ghcr.io:443", false, []string{`Bearer realm="https://ghcr.io/t?",service="ghcr.io"`}, true},
			{"percent-encoded gitlab path refused", gitlabRegistryOrigin, false, []string{`Bearer realm="https://gitlab.com/jwt/%61uth",service="container_registry"`}, true},
			{"cross-origin bearer refused", "https://ghcr.io:443", false, []string{`Bearer realm="https://evil.example/token"`}, true},
			{"docker hub realm refused for other registry", "https://ghcr.io:443", false, []string{`Bearer realm="https://auth.docker.io/token"`}, true},
			{"http bearer refused when !allowHTTP", "https://ghcr.io:443", false, []string{`Bearer realm="http://ghcr.io/token"`}, true},
			{"same-origin http bearer ok when allowHTTP", "http://127.0.0.1:5000", true, []string{`Bearer realm="http://127.0.0.1:5000/token"`}, false},
			{"multiple WWW-Authenticate headers refused", "https://ghcr.io:443", false, []string{`Basic realm="a"`, `Bearer realm="https://ghcr.io/t"`}, true},
			{"comma-combined challenges refused", "https://ghcr.io:443", false, []string{`Basic realm="a", Bearer realm="https://ghcr.io/t"`}, true},
			{"duplicate realm refused", "https://ghcr.io:443", false, []string{`Bearer realm="https://ghcr.io/t",realm="https://evil.example/t"`}, true},
			{"quoted comma inside service handled", "https://ghcr.io:443", false, []string{`Bearer realm="https://ghcr.io/t",service="a,b"`}, false},
			{"escaped quote inside param ok", "https://ghcr.io:443", false, []string{`Basic realm="a\"b"`}, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := validateWWWAuthenticate(tc.headers, tc.origin, tc.allowHTTP)
				if (err != nil) != tc.wantErr {
					t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
				}
			})
		}
	})

	t.Run("WWW-Authenticate honors extra allowed bearer realm rules", func(t *testing.T) {
		extra, err := stagercontract.ParseAllowedBearerRealms("https://auth.corp.example/v2/token", false)
		if err != nil {
			t.Fatal(err)
		}
		// Matching origin+path accepted even though cross-origin vs the registry.
		if err := validateWWWAuthenticate(
			[]string{`Bearer realm="https://auth.corp.example/v2/token",service="reg"`},
			"https://ghcr.io:443", false, extra,
		); err != nil {
			t.Fatalf("matching extra realm rejected: %v", err)
		}
		// Wrong path on the same allowlisted origin rejected.
		if err := validateWWWAuthenticate(
			[]string{`Bearer realm="https://auth.corp.example/other"`},
			"https://ghcr.io:443", false, extra,
		); err == nil {
			t.Fatal("wrong-path extra realm must be rejected")
		}
		// Wrong origin rejected even with the extra rule present.
		if err := validateWWWAuthenticate(
			[]string{`Bearer realm="https://evil.example/v2/token"`},
			"https://ghcr.io:443", false, extra,
		); err == nil {
			t.Fatal("wrong-origin realm must be rejected")
		}
		// Without the extra rule the same realm is refused.
		if err := validateWWWAuthenticate(
			[]string{`Bearer realm="https://auth.corp.example/v2/token"`},
			"https://ghcr.io:443", false,
		); err == nil {
			t.Fatal("extra realm without a matching rule must be rejected")
		}
	})

	t.Run("originGuardTransport enforces path pinning on built-in and allowlisted realms", func(t *testing.T) {
		okRT := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
		extra, err := stagercontract.ParseAllowedBearerRealms("https://auth.corp.example/v2/token", false)
		if err != nil {
			t.Fatal(err)
		}
		glGuard := &originGuardTransport{
			base:           roundTripFunc(func(*http.Request) (*http.Response, error) { return okRT, nil }),
			registryOrigin: gitlabRegistryOrigin,
			extraRealms:    extra,
		}
		// Allowed: GitLab exact /jwt/auth (query params on outgoing token request permitted).
		reqOK, _ := http.NewRequest(http.MethodGet, "https://gitlab.com/jwt/auth?service=container_registry&scope=repository:a/b:pull", nil)
		reqOK.Header.Set("Authorization", "Basic abc")
		if _, err := glGuard.RoundTrip(reqOK); err != nil {
			t.Fatalf("GitLab /jwt/auth unexpectedly rejected: %v", err)
		}
		// Rejected: wrong path on gitlab.com with Authorization header.
		reqBadGL, _ := http.NewRequest(http.MethodGet, "https://gitlab.com/api/v4/user", nil)
		reqBadGL.Header.Set("Authorization", "Basic abc")
		if _, err := glGuard.RoundTrip(reqBadGL); err == nil {
			t.Fatal("GitLab wrong path with Authorization must be rejected")
		}
		// Allowed: allowlisted realm exact path with query params.
		reqCorpOK, _ := http.NewRequest(http.MethodGet, "https://auth.corp.example/v2/token?service=reg", nil)
		reqCorpOK.Header.Set("Authorization", "Basic abc")
		if _, err := glGuard.RoundTrip(reqCorpOK); err != nil {
			t.Fatalf("allowlisted realm path unexpectedly rejected: %v", err)
		}
		// Rejected: wrong path on allowlisted realm.
		reqCorpBad, _ := http.NewRequest(http.MethodGet, "https://auth.corp.example/admin", nil)
		reqCorpBad.Header.Set("Authorization", "Basic abc")
		if _, err := glGuard.RoundTrip(reqCorpBad); err == nil {
			t.Fatal("allowlisted realm wrong path with Authorization must be rejected")
		}
		// Rejected: percent-encoded path bypassing exact wire path check.
		reqEncBad, _ := http.NewRequest(http.MethodGet, "https://gitlab.com/jwt/%61uth?service=container_registry", nil)
		reqEncBad.Header.Set("Authorization", "Basic abc")
		if _, err := glGuard.RoundTrip(reqEncBad); err == nil {
			t.Fatal("percent-encoded GitLab path with Authorization must be rejected")
		}
	})

	t.Run("makeCheckRedirect strips auth on port change, leave-and-return, scheme lock, and 10 hops", func(t *testing.T) {
		mustURL := func(s string) *url.URL {
			u, err := url.Parse(s)
			if err != nil {
				t.Fatal(err)
			}
			return u
		}
		cr := makeCheckRedirect("https://reg.example:443", false)

		// Leave and return A -> B -> A must still strip Authorization.
		req := &http.Request{URL: mustURL("https://reg.example/blob"), Header: http.Header{"Authorization": {"Bearer tok"}}}
		via := []*http.Request{{URL: mustURL("https://reg.example/a")}, {URL: mustURL("https://other.example/b")}}
		if err := cr(req, via); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if req.Header.Get("Authorization") != "" {
			t.Fatal("Authorization restored on A -> B -> A redirect")
		}

		// Port change must strip Authorization.
		req2 := &http.Request{URL: mustURL("https://reg.example:8443/blob"), Header: http.Header{"Authorization": {"Basic x"}}}
		if err := cr(req2, []*http.Request{{URL: mustURL("https://reg.example/a")}}); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if req2.Header.Get("Authorization") != "" {
			t.Fatal("Authorization kept across port change")
		}

		// https -> http downgrade rejected when !allowHTTP.
		if err := cr(&http.Request{URL: mustURL("http://reg.example/blob"), Header: http.Header{}}, []*http.Request{{URL: mustURL("https://reg.example/a")}}); err == nil {
			t.Fatal("expected https -> http downgrade refusal")
		}

		// http -> https upgrade rejected when allowHTTP.
		crHTTP := makeCheckRedirect("http://127.0.0.1:5000", true)
		if err := crHTTP(&http.Request{URL: mustURL("https://127.0.0.1:5000/blob"), Header: http.Header{}}, []*http.Request{{URL: mustURL("http://127.0.0.1:5000/a")}}); err == nil {
			t.Fatal("expected http -> https upgrade refusal in allowHTTP mode")
		}

		// More than 10 hops rejected.
		ten := make([]*http.Request, 10)
		for i := range ten {
			ten[i] = &http.Request{URL: mustURL("https://reg.example/h")}
		}
		if err := cr(&http.Request{URL: mustURL("https://reg.example/11"), Header: http.Header{}}, ten); err == nil {
			t.Fatal("expected error after 10 redirects")
		}
	})
}
