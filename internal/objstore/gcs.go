package objstore

import (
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
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const defaultGCPMetadataURL = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"

// maxTokenExpiresInSeconds clamps the expires_in of a token answer so a huge
// or malicious value cannot overflow the time.Duration multiplication.
const maxTokenExpiresInSeconds = 86400

// GCSTarget is what probes and prefix purge need to reach the JSON API for gs://.
type GCSTarget struct {
	BaseURL         string
	Bucket          string
	Base            string
	Token           func(context.Context) (string, error)
	InvalidateToken func()
	HTTP            *http.Client
}

type gcpToken struct {
	Token     string
	ExpiresAt time.Time
}

// ServiceAccount is a Google service-account key as held in
// GOOGLE_APPLICATION_CREDENTIALS_JSON.
type ServiceAccount struct {
	ClientEmail  string `json:"client_email"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	TokenURI     string `json:"token_uri"`
}

// ParseServiceAccount reads the JSON of a service-account key and validates
// that its RSA private key parses.
func ParseServiceAccount(data string) (*ServiceAccount, error) {
	var account ServiceAccount
	if err := json.Unmarshal([]byte(data), &account); err != nil {
		return nil, err
	}
	if account.ClientEmail == "" || account.PrivateKey == "" {
		return nil, errors.New("the key holds no client_email or no private_key")
	}
	if _, err := privateKey(&account); err != nil {
		return nil, err
	}
	return &account, nil
}

// ParseServiceAccountFile reads a Google service-account JSON key file
// (<= 64 KiB) from a pinned regular file.
func ParseServiceAccountFile(path string) (*ServiceAccount, error) {
	data, err := readPinnedRegularFile(path, maxCredsFileBytes)
	if err != nil {
		return nil, &PurgeError{Step: "service account file", Status: "could not be read safely"}
	}
	account, err := ParseServiceAccount(string(data))
	if err != nil {
		return nil, &PurgeError{Step: "service account file", Status: "was invalid"}
	}
	return account, nil
}

func privateKey(account *ServiceAccount) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(account.PrivateKey))
	if block == nil {
		return nil, errors.New("the private_key of the service account is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		key, other := x509.ParsePKCS1PrivateKey(block.Bytes)
		if other != nil {
			return nil, errors.New("the private_key of the service account does not parse")
		}
		parsed = key
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the private_key of the service account is not an RSA key")
	}
	return key, nil
}

// inflightToken is one cold token fetch shared by every caller that missed
// the cache for the same key while it ran.
type inflightToken struct {
	done  chan struct{}
	token string
	err   error
}

// TokenCache keeps one access token per service-account key and renews it
// shortly before expiry. It is safe for concurrent use.
type TokenCache struct {
	mutex  sync.Mutex
	tokens map[string]gcpToken
	// inflight holds the cold fetch running for a key, if any, so concurrent
	// misses share one HTTP exchange instead of stampeding the token endpoint.
	inflight map[string]*inflightToken
	// gen counts the Invalidates of a key: a fetch that started before an
	// Invalidate must not cache its answer afterwards.
	gen map[string]uint64
	// TokenURL overrides oauth2.googleapis.com/token for tests.
	TokenURL string
	// HTTP posts the assertion.
	HTTP *http.Client
	// Now is the clock; tests move it.
	Now func() time.Time
	// RequestTimeout bounds token-exchange requests when HTTP is nil.
	// Values <= 0 default to 5s so zero-value TokenCache{} is never unbounded.
	RequestTimeout time.Duration
}

// Token returns an access token for the service account. It keeps
// http.ErrUseLastResponse and rejects 3xx statuses before reading the body.
// Concurrent cold misses for the same key share one fetch: late callers wait
// on the in-flight call, but never past the cancellation of their own ctx.
// The fetch itself runs on the leader caller's ctx, so cancelling the leader
// cancels that shared attempt for its waiters.
func (c *TokenCache) Token(ctx context.Context, account *ServiceAccount) (string, error) {
	key := tokenKey(account)
	c.mutex.Lock()
	if c.tokens == nil {
		c.tokens = map[string]gcpToken{}
	}
	if c.inflight == nil {
		c.inflight = map[string]*inflightToken{}
	}
	if c.gen == nil {
		c.gen = map[string]uint64{}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	now := c.Now()
	for k, tok := range c.tokens {
		if !now.Before(tok.ExpiresAt) {
			delete(c.tokens, k)
		}
	}
	if token, found := c.tokens[key]; found && now.Add(time.Minute).Before(token.ExpiresAt) {
		c.mutex.Unlock()
		return token.Token, nil
	}
	if call, flying := c.inflight[key]; flying {
		c.mutex.Unlock()
		select {
		case <-call.done:
			return call.token, call.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	call := &inflightToken{done: make(chan struct{})}
	c.inflight[key] = call
	gen := c.gen[key]
	tokenURL := c.tokenURL()
	client := c.HTTP
	timeout := c.RequestTimeout
	if timeout <= 0 {
		timeout = metadataRequestTimeout
	}
	c.mutex.Unlock()

	var (
		token     string
		expiresIn time.Duration
		err       error
		completed bool
	)
	defer func() {
		c.mutex.Lock()
		// Pointer identity: an Invalidate may have detached this flight and a
		// newer one may already occupy the key.
		if c.inflight[key] == call {
			delete(c.inflight, key)
		}
		if completed && err == nil && c.gen[key] == gen {
			c.tokens[key] = gcpToken{Token: token, ExpiresAt: now.Add(expiresIn)}
		}
		if !completed {
			call.err = &ProbeError{Step: "token exchange", Status: "aborted"}
		} else {
			call.token, call.err = token, err
		}
		c.mutex.Unlock()
		close(call.done)
	}()

	token, expiresIn, err = c.fetchToken(ctx, account, tokenURL, client, timeout, now)
	completed = true
	return token, err
}

// fetchToken runs one token-exchange POST and returns the access token and
// its lifetime. It never touches the cache.
func (c *TokenCache) fetchToken(ctx context.Context, account *ServiceAccount, tokenURL string, client *http.Client, timeout time.Duration, now time.Time) (string, time.Duration, error) {
	assertion, err := SignAssertion(account, tokenURL, now)
	if err != nil {
		return "", 0, err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	if client == nil {
		client = &http.Client{
			Timeout: timeout,
			// Stop without following redirects so the signed assertion never
			// leaves for another server; 3xx is rejected below before reading.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return "", 0, &ProbeError{Step: "request of the probe for an access token", Status: "did not answer in time or could not be reached"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", 0, StatusError("request for an access token", resp.StatusCode)
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusBadRequest && strings.Contains(string(data), `"invalid_grant"`) {
			return "", 0, &ProbeError{Step: "request for an access token", Status: "answered HTTP 400 invalid_grant", CredentialsRefused: true}
		}
		return "", 0, StatusError("request for an access token", resp.StatusCode)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(data, &body); err != nil || body.AccessToken == "" {
		return "", 0, errors.New("answered without an access token")
	}
	expiresIn := time.Hour
	if body.ExpiresIn > 0 {
		seconds := body.ExpiresIn
		if seconds > maxTokenExpiresInSeconds {
			seconds = maxTokenExpiresInSeconds
		}
		expiresIn = time.Duration(seconds) * time.Second
	}
	return body.AccessToken, expiresIn, nil
}

// Invalidate evicts any cached token for account so the next Token call
// fetches a fresh one (e.g. after an HTTP 401 from GCS). A fetch already in
// flight for the key is detached: its answer is neither cached nor handed to
// callers that arrive after this Invalidate, which start a fresh fetch at once.
func (c *TokenCache) Invalidate(account *ServiceAccount) {
	if account == nil {
		return
	}
	key := tokenKey(account)
	c.mutex.Lock()
	delete(c.tokens, key)
	if c.gen != nil {
		c.gen[key]++
	}
	delete(c.inflight, key)
	c.mutex.Unlock()
}

func tokenKey(account *ServiceAccount) string {
	sum := sha256.Sum256([]byte(account.ClientEmail + "\x00" + account.PrivateKeyID + "\x00" + account.PrivateKey))
	return string(sum[:])
}

func (c *TokenCache) tokenURL() string {
	if c.TokenURL != "" {
		return c.TokenURL
	}
	return "https://oauth2.googleapis.com/token"
}

// SignAssertion signs an RS256 JWT assertion for a Google service account.
func SignAssertion(account *ServiceAccount, audience string, now time.Time) (string, error) {
	key, err := privateKey(account)
	if err != nil {
		return "", err
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(struct {
		Iss   string `json:"iss"`
		Sub   string `json:"sub"`
		Aud   string `json:"aud"`
		Scope string `json:"scope"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
	}{
		Iss:   account.ClientEmail,
		Sub:   account.ClientEmail,
		Aud:   audience,
		Scope: "https://www.googleapis.com/auth/devstorage.read_write",
		Iat:   now.Unix(),
		Exp:   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(header + "." + payload))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// LoadGCPMetadataToken fetches a short-lived access token from the GKE
// metadata server. Empty tokenURL selects the standard metadata server URL.
// It bypasses HTTP(S)_PROXY, refuses redirects, requires HTTP 200 and response
// header Metadata-Flavor: Google, and caps the JSON response at 64 KiB.
func LoadGCPMetadataToken(ctx context.Context, client *http.Client, tokenURL string) (string, error) {
	if tokenURL == "" {
		tokenURL = defaultGCPMetadataURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return "", &PurgeError{Step: "metadata token", Status: "failed to build request"}
	}
	req.Header.Set("Metadata-Flavor", "Google")
	hc := directNoProxyClient(client, metadataRequestTimeout)
	resp, err := hc.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if errors.Is(err, errRedirectRefused) {
			return "", &PurgeError{Step: "metadata token", Status: "refused redirect"}
		}
		return "", &PurgeError{Step: "metadata token", Status: "endpoint unreachable"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", &PurgeError{Step: "metadata token", Status: "refused redirect"}
	}
	if resp.StatusCode != http.StatusOK {
		return "", purgeStatusError("metadata token", resp.StatusCode)
	}
	if resp.Header.Get("Metadata-Flavor") != "Google" {
		return "", &PurgeError{Step: "metadata token", Status: "missing metadata flavor header"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCredsFileBytes+1))
	if err != nil || int64(len(body)) > maxCredsFileBytes {
		return "", &PurgeError{Step: "metadata token", Status: "response exceeded limit or failed"}
	}
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.AccessToken == "" {
		return "", &PurgeError{Step: "metadata token", Status: "response was invalid"}
	}
	return payload.AccessToken, nil
}

type gcsListResponse struct {
	NextPageToken string `json:"nextPageToken"`
	Items         []struct {
		Name string `json:"name"`
	} `json:"items"`
}

type tokenHolder struct {
	mu         sync.RWMutex
	refreshMu  sync.Mutex
	token      string
	get        func(context.Context) (string, error)
	invalidate func()
}

func (h *tokenHolder) current() string {
	h.mu.RLock()
	tok := h.token
	h.mu.RUnlock()
	return tok
}

func sanitizeTokenErr(err error) error {
	var pe *PurgeError
	if errors.As(err, &pe) {
		return pe
	}
	var pr *ProbeError
	if errors.As(err, &pr) {
		return &PurgeError{Step: "token", Status: pr.Status}
	}
	return &PurgeError{Step: "token", Status: "failed"}
}

func (h *tokenHolder) refresh(ctx context.Context) (string, error) {
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	tok, err := h.get(ctx)
	if err != nil || tok == "" {
		return "", sanitizeTokenErr(err)
	}
	h.mu.Lock()
	h.token = tok
	h.mu.Unlock()
	return tok, nil
}

// refreshIf collapses concurrent HTTP 401 refreshes into a single
// invalidate+Token call whenever failedToken is still the active token.
func (h *tokenHolder) refreshIf(ctx context.Context, failedToken string) (string, error) {
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	if cur := h.current(); cur != "" && cur != failedToken {
		return cur, nil
	}
	if h.invalidate != nil {
		h.invalidate()
	}
	tok, err := h.get(ctx)
	if err != nil || tok == "" {
		return "", sanitizeTokenErr(err)
	}
	h.mu.Lock()
	h.token = tok
	h.mu.Unlock()
	return tok, nil
}

// PurgeGCS deletes every object under fullPrefix via the GCS JSON API using
// nextPageToken pagination, per-page and singleflight HTTP 401 token refresh,
// and a bounded concurrent DELETE pool (DefaultGCSDeleteConcurrency = 16).
// fullPrefix is the complete prefix (target.Base is not prepended). Every
// object name in a page is validated against fullPrefix before any DELETE on
// that page is launched.
func PurgeGCS(ctx context.Context, target *GCSTarget, fullPrefix string, pageSize int) (PurgeResult, error) {
	if target == nil || target.BaseURL == "" || target.Bucket == "" || target.Token == nil {
		return PurgeResult{}, &PurgeError{Step: "target", Status: "is invalid"}
	}
	if err := validatePurgeArgPrefix(fullPrefix); err != nil {
		return PurgeResult{}, err
	}
	if pageSize < 1 || pageSize > MaxPurgePageSize {
		return PurgeResult{}, &PurgeError{Step: "page size", Status: "is out of bounds"}
	}

	holder := &tokenHolder{
		get:        target.Token,
		invalidate: target.InvalidateToken,
	}
	client := purgeHTTPClient(target.HTTP)
	baseURL := strings.TrimRight(target.BaseURL, "/")

	listPage := func(pageToken string) (gcsListResponse, error) {
		tok := holder.current()
		for attempt := 0; attempt < 2; attempt++ {
			q := url.Values{
				"prefix":     {fullPrefix},
				"maxResults": {strconv.Itoa(pageSize)},
			}
			if pageToken != "" {
				q.Set("pageToken", pageToken)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/storage/v1/b/"+target.Bucket+"/o?"+q.Encode(), nil)
			if err != nil {
				return gcsListResponse{}, &PurgeError{Step: "list", Status: "failed to build request"}
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := client.Do(req)
			if err != nil {
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				if errors.Is(err, errRedirectRefused) {
					return gcsListResponse{}, &PurgeError{Step: "list", Status: "refused redirect"}
				}
				return gcsListResponse{}, &PurgeError{Step: "list", Status: "request failed"}
			}
			if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
				_ = resp.Body.Close()
				nextTok, refErr := holder.refreshIf(ctx, tok)
				if refErr != nil {
					return gcsListResponse{}, refErr
				}
				tok = nextTok
				continue
			}
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				_ = resp.Body.Close()
				return gcsListResponse{}, &PurgeError{Step: "list", Status: "refused redirect"}
			}
			if resp.StatusCode != http.StatusOK {
				_ = resp.Body.Close()
				return gcsListResponse{}, purgeStatusError("list", resp.StatusCode)
			}
			data, err := io.ReadAll(io.LimitReader(resp.Body, MaxListBodyBytes+1))
			_ = resp.Body.Close()
			if err != nil {
				return gcsListResponse{}, &PurgeError{Step: "list", Status: "read failed"}
			}
			if int64(len(data)) > MaxListBodyBytes {
				return gcsListResponse{}, &PurgeError{Step: "list", Status: "response exceeded limit"}
			}
			var parsed gcsListResponse
			if err := json.Unmarshal(data, &parsed); err != nil {
				return gcsListResponse{}, &PurgeError{Step: "list", Status: "response JSON was invalid"}
			}
			return parsed, nil
		}
		return gcsListResponse{}, purgeStatusError("list", http.StatusUnauthorized)
	}

	deleteName := func(delCtx context.Context, name string) error {
		tok := holder.current()
		for attempt := 0; attempt < 2; attempt++ {
			req, err := http.NewRequestWithContext(delCtx, http.MethodDelete, baseURL+"/storage/v1/b/"+target.Bucket+"/o/"+url.PathEscape(name), nil)
			if err != nil {
				return &PurgeError{Step: "delete", Status: "failed to build request"}
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := client.Do(req)
			if err != nil {
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				if errors.Is(err, errRedirectRefused) {
					return &PurgeError{Step: "delete", Status: "refused redirect"}
				}
				return &PurgeError{Step: "delete", Status: "request failed"}
			}
			if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
				_ = resp.Body.Close()
				nextTok, refErr := holder.refreshIf(delCtx, tok)
				if refErr != nil {
					return refErr
				}
				tok = nextTok
				continue
			}
			status := resp.StatusCode
			_ = resp.Body.Close()
			if status >= 300 && status < 400 {
				return &PurgeError{Step: "delete", Status: "refused redirect"}
			}
			if status != http.StatusOK && status != http.StatusNoContent && status != http.StatusNotFound {
				return purgeStatusError("delete", status)
			}
			return nil
		}
		return purgeStatusError("delete", http.StatusUnauthorized)
	}

	var res PurgeResult
	seenTokens := map[string]bool{}
	pageToken := ""
	emptyPages := 0
	for {
		if res.Pages >= MaxPurgePages {
			return res, &PurgeError{Step: "list", Status: "exceeded page limit"}
		}
		if _, err := holder.refresh(ctx); err != nil {
			return res, err
		}
		page, err := listPage(pageToken)
		if err != nil {
			return res, err
		}
		res.Pages++

		// Validate every object name in the page before launching any DELETE goroutine.
		names := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			if !strings.HasPrefix(item.Name, fullPrefix) {
				return res, &PurgeError{Step: "prefix guard", Status: "rejected out-of-prefix key"}
			}
			names = append(names, item.Name)
		}
		if len(names) > 0 {
			workers := DefaultGCSDeleteConcurrency
			if len(names) < workers {
				workers = len(names)
			}
			pageCtx, cancel := context.WithCancel(ctx)
			jobs := make(chan string, len(names))
			for _, name := range names {
				jobs <- name
			}
			close(jobs)

			var wg sync.WaitGroup
			var deleted atomic.Int64
			var errOnce sync.Once
			var firstErr error
			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for name := range jobs {
						if pageCtx.Err() != nil {
							return
						}
						if err := deleteName(pageCtx, name); err != nil {
							errOnce.Do(func() {
								firstErr = err
								cancel()
							})
							return
						}
						deleted.Add(1)
					}
				}()
			}
			wg.Wait()
			cancel()
			res.Deleted += int(deleted.Load())
			if firstErr != nil {
				return res, firstErr
			}
		}
		if page.NextPageToken == "" {
			return res, nil
		}
		if len(page.NextPageToken) > MaxContinuationTokenBytes {
			return res, &PurgeError{Step: "list", Status: "returned invalid page token"}
		}
		if seenTokens[page.NextPageToken] {
			return res, &PurgeError{Step: "list", Status: "repeated page token"}
		}
		if len(names) == 0 {
			emptyPages++
			if emptyPages > MaxEmptyPages {
				return res, &PurgeError{Step: "list", Status: "exceeded empty page limit"}
			}
		} else {
			emptyPages = 0
		}
		seenTokens[page.NextPageToken] = true
		pageToken = page.NextPageToken
	}
}
