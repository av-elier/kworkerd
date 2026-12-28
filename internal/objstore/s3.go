package objstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	// #nosec G501 -- AWS S3 DeleteObjects mandates Content-MD5 for request integrity, not cryptography.
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultPurgePageSize and MaxPurgePageSize bound list pagination.
	DefaultPurgePageSize = 1000
	MaxPurgePageSize     = 1000
	// MaxDeleteBatchSize and MaxDeleteBodyBytes bound a single S3 DeleteObjects POST.
	MaxDeleteBatchSize = 1000
	MaxDeleteBodyBytes = 4 << 20
	// DefaultGCSDeleteConcurrency bounds concurrent GCS object DELETE calls per page.
	DefaultGCSDeleteConcurrency = 16
	// MaxPurgePages caps total list requests per purge run.
	MaxPurgePages = 10000
	// MaxEmptyPages caps consecutive empty pages returned with a continuation token.
	MaxEmptyPages = 16
	// MaxContinuationTokenBytes bounds pagination tokens.
	MaxContinuationTokenBytes = 4096
	// MaxListBodyBytes bounds a single ListObjectsV2 XML, DeleteResult XML, or GCS JSON response body.
	MaxListBodyBytes int64 = 16 << 20

	purgeRequestTimeout    = 15 * time.Second
	metadataRequestTimeout = 5 * time.Second
	ecsRelativeBaseURL     = "http://169.254.170.2"
)

// PurgeResult summarizes a completed prefix purge without exposing object keys.
type PurgeResult struct {
	Deleted int
	Pages   int
}

// BucketTarget is what probes and prefix purge need to reach the S3 API of a
// bucket, without its credentials.
type BucketTarget struct {
	Scheme       string
	Host         string
	EndpointPath string
	PathStyle    bool
	Bucket       string
	Base         string
	Region       string
	HTTP         *http.Client
}

// Credentials are the S3 credentials of a store by environment variable name.
type Credentials map[string]string

// ProbeResult is what a probe found.
type ProbeResult struct {
	OK                 bool
	CredentialsRefused bool
	Message            string
}

// ParseEndpoint validates a custom S3-compatible endpoint URL and returns its
// scheme, host, and normalized path prefix (without trailing slash). Userinfo,
// query strings, fragments, and non-http(s) schemes are rejected. Plain http://
// is rejected with ErrHTTPRefused unless allowHTTP is true.
func ParseEndpoint(endpoint string, allowHTTP bool) (scheme, host, endpointPath string, err error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", "", "", errors.New("the endpoint of the store is not an http or https URL")
	}
	if u.User != nil {
		return "", "", "", errors.New("the endpoint of the store must not contain userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", "", "", errors.New("the endpoint of the store must not contain a query string or fragment")
	}
	if u.Scheme == "http" && !allowHTTP {
		return "", "", "", ErrHTTPRefused
	}
	return u.Scheme, u.Host, strings.TrimRight(u.Path, "/"), nil
}

// doRaw builds and sends one SigV4-signed S3 request using client and returns
// the raw response without closing or draining its body.
func (t *BucketTarget) doRaw(ctx context.Context, client *http.Client, method, object string, query url.Values, accessKey, secretKey, sessionToken string, headers map[string]string, body []byte) (*http.Response, error) {
	prefix := strings.TrimRight(t.EndpointPath, "/")
	host, rawPath := t.Host, prefix+"/"+t.Bucket
	if object != "" {
		rawPath += "/" + object
	}
	if !t.PathStyle {
		host = t.Bucket + "." + t.Host
		if prefix == "" {
			rawPath = "/" + object
		} else if object == "" {
			rawPath = prefix + "/"
		} else {
			rawPath = prefix + "/" + object
		}
	}
	canonicalQuery := EncodeCanonicalQuery(query)
	encodedPath := EncodePath(rawPath)
	signed := map[string]string{}
	for name, value := range headers {
		signed[strings.ToLower(name)] = value
	}
	if sessionToken != "" {
		signed["x-amz-security-token"] = sessionToken
	}
	authorization, amzDate := SignS3(method, host, rawPath, canonicalQuery, signed, body, accessKey, secretKey, t.Region, "s3", time.Now().UTC())
	reqURL := t.Scheme + "://" + host + encodedPath
	if canonicalQuery != "" {
		reqURL += "?" + canonicalQuery
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.URL.RawPath = encodedPath
	if canonicalQuery != "" {
		req.URL.RawQuery = canonicalQuery
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", signed["x-amz-content-sha256"])
	if sessionToken != "" {
		req.Header.Set("x-amz-security-token", sessionToken)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	return client.Do(req)
}

// Do makes one signed probe request to the S3 API of the target. It returns
// 3xx status codes without reading or draining the body (assuming t.HTTP uses
// http.ErrUseLastResponse), drains at most 4096 bytes for other statuses, and
// maps transport errors to *ProbeError.
func (t *BucketTarget) Do(ctx context.Context, method, object string, query url.Values, accessKey, secretKey, sessionToken string, headers map[string]string, body []byte) (int, http.Header, error) {
	resp, err := t.doRaw(ctx, t.HTTP, method, object, query, accessKey, secretKey, sessionToken, headers, body)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return 0, nil, &ProbeError{Step: "request", Status: "did not answer in time or could not be reached"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	}
	return resp.StatusCode, resp.Header, nil
}

// SignS3 builds the SigV4 Authorization header and x-amz-date value.
// canonicalQuery must be encoded with EncodeCanonicalQuery (or empty). headers
// holds every header signed besides host, x-amz-date, and x-amz-content-sha256
// by lowercase name; it gains those three.
func SignS3(method, host, path, canonicalQuery string, headers map[string]string, body []byte, accessKey, secretKey, region, service string, now time.Time) (string, string) {
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	payload := fmt.Sprintf("%x", sha256.Sum256(body))
	headers["host"] = host
	headers["x-amz-date"] = amzDate
	headers["x-amz-content-sha256"] = payload
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var canonical, signed strings.Builder
	for i, name := range names {
		canonical.WriteString(name + ":" + strings.Join(strings.Fields(headers[name]), " ") + "\n")
		if i > 0 {
			signed.WriteString(";")
		}
		signed.WriteString(name)
	}
	canonicalRequest := strings.Join([]string{method, EncodePath(path), canonicalQuery, canonical.String(), signed.String(), payload}, "\n")
	scope := strings.Join([]string{date, region, service, "aws4_request"}, "/")
	stringToSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, HashHex(canonicalRequest)}, "\n")
	key := HMACSHA256(HMACSHA256(HMACSHA256([]byte("AWS4"+secretKey), []byte(date)), []byte(region)), []byte(service))
	signature := fmt.Sprintf("%x", HMACSHA256(HMACSHA256(key, []byte("aws4_request")), []byte(stringToSign)))
	return "AWS4-HMAC-SHA256 Credential=" + accessKey + "/" + scope + ", SignedHeaders=" + signed.String() + ", Signature=" + signature, amzDate
}

// EncodeCanonicalQuery encodes query parameters per AWS SigV4 (RFC 3986:
// A-Za-z0-9-._~ unescaped, spaces as %20, uppercase %XX), sorted by
// (encodedKey, encodedValue). Use the returned string for both SigV4 signing
// and req.URL.RawQuery.
func EncodeCanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type pair struct{ k, v string }
	var pairs []pair
	for k, vals := range q {
		ek := rfc3986Escape(k)
		for _, v := range vals {
			pairs = append(pairs, pair{k: ek, v: rfc3986Escape(v)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

// EncodePath escapes a canonical path as SigV4 wants it: every segment once,
// keeping RFC 3986 unreserved characters intact.
func EncodePath(path string) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		segments[i] = rfc3986Escape(segment)
	}
	return strings.Join(segments, "/")
}

func rfc3986Escape(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			out.WriteByte(c)
		} else {
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}

// HMACSHA256 returns the HMAC-SHA256 digest of data under key.
func HMACSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

// HashHex returns the lowercase hexadecimal SHA-256 digest of text.
func HashHex(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

// ParseS3CredentialsFile parses a NAME=value S3 credentials file (<= 64 KiB)
// from a pinned regular file. Blank and '#' lines are ignored; unknown or
// duplicate keys are rejected; strings.Cut preserves '=' inside base64 values.
func ParseS3CredentialsFile(path string) (Credentials, error) {
	data, err := readPinnedRegularFile(path, maxCredsFileBytes)
	if err != nil {
		return nil, &PurgeError{Step: "credentials file", Status: "could not be read safely"}
	}
	creds := Credentials{}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, &PurgeError{Step: "credentials file", Status: "has invalid entry"}
		}
		switch k {
		case "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN":
		default:
			return nil, &PurgeError{Step: "credentials file", Status: "contains unexpected key"}
		}
		if _, dup := creds[k]; dup {
			return nil, &PurgeError{Step: "credentials file", Status: "contains duplicate key"}
		}
		creds[k] = v
	}
	if creds["AWS_ACCESS_KEY_ID"] == "" || creds["AWS_SECRET_ACCESS_KEY"] == "" {
		return nil, &PurgeError{Step: "credentials file", Status: "is missing required keys"}
	}
	return creds, nil
}

// directNoProxyClient clones base (or builds a default client) with Proxy: nil,
// timeout, and CheckRedirect returning errRedirectRefused.
func directNoProxyClient(base *http.Client, timeout time.Duration) *http.Client {
	c := &http.Client{}
	if base != nil {
		*c = *base
	}
	var tr *http.Transport
	if base != nil && base.Transport != nil {
		if existing, ok := base.Transport.(*http.Transport); ok {
			tr = existing.Clone()
			tr.Proxy = nil
			c.Transport = tr
		} else {
			c.Transport = base.Transport
		}
	} else {
		tr = http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		c.Transport = tr
	}
	c.Timeout = timeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirectRefused }
	return c
}

// purgeHTTPClient clones base (or builds a default client) with a 15s timeout,
// MaxIdleConnsPerHost >= DefaultGCSDeleteConcurrency (when backed by
// *http.Transport), and CheckRedirect returning errRedirectRefused.
func purgeHTTPClient(base *http.Client) *http.Client {
	c := &http.Client{}
	if base != nil {
		*c = *base
	}
	if base != nil && base.Transport != nil {
		if existing, ok := base.Transport.(*http.Transport); ok {
			tr := existing.Clone()
			if tr.MaxIdleConnsPerHost < DefaultGCSDeleteConcurrency {
				tr.MaxIdleConnsPerHost = DefaultGCSDeleteConcurrency
			}
			if tr.MaxIdleConns > 0 && tr.MaxIdleConns < DefaultGCSDeleteConcurrency {
				tr.MaxIdleConns = DefaultGCSDeleteConcurrency
			}
			c.Transport = tr
		}
	} else {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if tr.MaxIdleConnsPerHost < DefaultGCSDeleteConcurrency {
			tr.MaxIdleConnsPerHost = DefaultGCSDeleteConcurrency
		}
		if tr.MaxIdleConns > 0 && tr.MaxIdleConns < DefaultGCSDeleteConcurrency {
			tr.MaxIdleConns = DefaultGCSDeleteConcurrency
		}
		c.Transport = tr
	}
	c.Timeout = purgeRequestTimeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirectRefused }
	return c
}

func isAllowedAWSPodIdentityHost(host string) bool {
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.Zone() != "" {
		return false
	}
	switch addr.Unmap().String() {
	case "127.0.0.1", "::1", "169.254.170.23", "fd00:ec2::23", "169.254.170.2":
		return true
	default:
		return false
	}
}

// LoadAWSPodIdentity loads S3 credentials from static AWS_* env vars or from
// the EKS Pod Identity / ECS container credentials endpoint. It never falls
// back to EC2 IMDS (169.254.169.254) or IRSA, ignores HTTP(S)_PROXY, refuses
// redirects, and caps JSON responses at 64 KiB.
func LoadAWSPodIdentity(ctx context.Context, client *http.Client) (Credentials, error) {
	ak := os.Getenv("AWS_ACCESS_KEY_ID")
	sk := os.Getenv("AWS_SECRET_ACCESS_KEY")
	if ak != "" || sk != "" {
		if ak == "" || sk == "" {
			return nil, &PurgeError{Step: "credentials", Status: "has incomplete static AWS environment"}
		}
		creds := Credentials{
			"AWS_ACCESS_KEY_ID":     ak,
			"AWS_SECRET_ACCESS_KEY": sk,
		}
		if tok := os.Getenv("AWS_SESSION_TOKEN"); tok != "" {
			creds["AWS_SESSION_TOKEN"] = tok
		}
		return creds, nil
	}

	var credURL string
	if fullURI := os.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI"); fullURI != "" {
		u, err := url.Parse(fullURI)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
			return nil, &PurgeError{Step: "credentials", Status: "rejected container credentials URI"}
		}
		if !isAllowedAWSPodIdentityHost(u.Hostname()) {
			return nil, &PurgeError{Step: "credentials", Status: "rejected container credentials host"}
		}
		credURL = u.String()
	} else if relURI := os.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"); relURI != "" {
		if !strings.HasPrefix(relURI, "/") || strings.HasPrefix(relURI, "//") || strings.Contains(relURI, `\`) {
			return nil, &PurgeError{Step: "credentials", Status: "rejected relative container credentials URI"}
		}
		u, err := url.Parse(ecsRelativeBaseURL + relURI)
		if err != nil || u.User != nil || u.Scheme != "http" || u.Hostname() != "169.254.170.2" || u.Port() != "" || u.Fragment != "" {
			return nil, &PurgeError{Step: "credentials", Status: "rejected relative container credentials URI"}
		}
		credURL = u.String()
	} else {
		return nil, &PurgeError{Step: "credentials", Status: "are not configured"}
	}

	// #nosec G704 -- credURL is host-allowlisted by isAllowedAWSPodIdentityHost; AWS_CONTAINER_CREDENTIALS_* comes from kubelet/EKS Pod Identity webhook inside the purge Job pod (loopback/arbitrary ports preserved for sidecar proxies and tests).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, credURL, nil)
	if err != nil {
		return nil, &PurgeError{Step: "credentials", Status: "failed to build request"}
	}
	if tokenFile := os.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"); tokenFile != "" {
		rawTok, err := readPinnedRegularFile(tokenFile, maxCredsFileBytes)
		if err != nil {
			return nil, &PurgeError{Step: "credentials token file", Status: "could not be read safely"}
		}
		tok := strings.TrimRight(string(rawTok), "\r\n")
		if tok == "" || strings.ContainsAny(tok, "\r\n") {
			return nil, &PurgeError{Step: "credentials token file", Status: "contained invalid token"}
		}
		req.Header.Set("Authorization", tok)
	}

	hc := directNoProxyClient(client, metadataRequestTimeout)
	// #nosec G704 -- directNoProxyClient disables HTTP(S)_PROXY and refuses redirects on the allowlisted Pod Identity endpoint.
	resp, err := hc.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if errors.Is(err, errRedirectRefused) {
			return nil, &PurgeError{Step: "credentials", Status: "refused redirect"}
		}
		return nil, &PurgeError{Step: "credentials", Status: "endpoint unreachable"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, &PurgeError{Step: "credentials", Status: "refused redirect"}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, purgeStatusError("credentials", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCredsFileBytes+1))
	if err != nil || int64(len(body)) > maxCredsFileBytes {
		return nil, &PurgeError{Step: "credentials", Status: "response exceeded limit or failed"}
	}
	var payload struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		Token           string `json:"Token"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.AccessKeyID == "" || payload.SecretAccessKey == "" {
		return nil, &PurgeError{Step: "credentials", Status: "response was invalid"}
	}
	creds := Credentials{
		"AWS_ACCESS_KEY_ID":     payload.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY": payload.SecretAccessKey,
	}
	if payload.Token != "" {
		creds["AWS_SESSION_TOKEN"] = payload.Token
	}
	return creds, nil
}

func validatePurgeArgPrefix(fullPrefix string) error {
	if fullPrefix == "" || strings.HasPrefix(fullPrefix, "/") || !strings.HasSuffix(fullPrefix, "/") {
		return &PurgeError{Step: "prefix validation", Status: "failed"}
	}
	if strings.Contains(fullPrefix, "..") || strings.Contains(fullPrefix, "//") || strings.Contains(fullPrefix, `\`) {
		return &PurgeError{Step: "prefix validation", Status: "failed"}
	}
	trimmed := strings.TrimSuffix(fullPrefix, "/")
	segs := strings.Split(trimmed, "/")
	if len(segs) < 2 {
		return &PurgeError{Step: "prefix validation", Status: "failed"}
	}
	for _, seg := range segs {
		if seg == "" || seg == "." {
			return &PurgeError{Step: "prefix validation", Status: "failed"}
		}
	}
	return nil
}

type listObjectsV2Response struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

type deleteObjectsResponse struct {
	XMLName xml.Name   `xml:"DeleteResult"`
	Errors  []struct{} `xml:"Error"`
}

type deleteObjectBatch struct {
	keys []string
	body []byte
}

func chunkS3DeleteBatches(keys []string, maxKeys, maxBytes int) ([]deleteObjectBatch, error) {
	const (
		xmlHeader = `<Delete><Quiet>true</Quiet>`
		xmlFooter = `</Delete>`
	)
	var batches []deleteObjectBatch
	var buf bytes.Buffer
	var elem bytes.Buffer
	var curKeys []string

	reset := func() {
		buf.Reset()
		buf.WriteString(xmlHeader)
		curKeys = nil
	}
	flush := func() {
		if len(curKeys) == 0 {
			return
		}
		buf.WriteString(xmlFooter)
		body := make([]byte, buf.Len())
		copy(body, buf.Bytes())
		batches = append(batches, deleteObjectBatch{keys: curKeys, body: body})
		reset()
	}

	reset()
	for _, key := range keys {
		elem.Reset()
		elem.WriteString(`<Object><Key>`)
		if err := xml.EscapeText(&elem, []byte(key)); err != nil {
			return nil, &PurgeError{Step: "delete batch", Status: "could not encode key"}
		}
		elem.WriteString(`</Key></Object>`)
		if len(xmlHeader)+elem.Len()+len(xmlFooter) > maxBytes {
			return nil, &PurgeError{Step: "delete batch", Status: "key exceeded request size limit"}
		}
		if len(curKeys) >= maxKeys || buf.Len()+elem.Len()+len(xmlFooter) > maxBytes {
			flush()
		}
		buf.Write(elem.Bytes())
		curKeys = append(curKeys, key)
	}
	flush()
	return batches, nil
}

// PurgeS3 deletes every object under fullPrefix using paginated ListObjectsV2
// and batched S3 DeleteObjects (POST /?delete=) requests. fullPrefix is the
// complete prefix (it must already include any cluster base prefix; target.Base
// is not prepended). Every key in a page is checked against fullPrefix before
// any delete batch on that page is constructed or sent. If a later page fails
// validation, earlier valid keys under fullPrefix are already deleted, while
// zero out-of-prefix keys are ever deleted.
func PurgeS3(ctx context.Context, target *BucketTarget, creds Credentials, fullPrefix string, pageSize int) (PurgeResult, error) {
	if target == nil || target.Bucket == "" || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return PurgeResult{}, &PurgeError{Step: "target", Status: "is invalid"}
	}
	accessKey, secretKey := creds["AWS_ACCESS_KEY_ID"], creds["AWS_SECRET_ACCESS_KEY"]
	if accessKey == "" || secretKey == "" {
		return PurgeResult{}, &PurgeError{Step: "credentials", Status: "are missing required keys"}
	}
	sessionToken := creds["AWS_SESSION_TOKEN"]
	if err := validatePurgeArgPrefix(fullPrefix); err != nil {
		return PurgeResult{}, err
	}
	if pageSize < 1 || pageSize > MaxPurgePageSize {
		return PurgeResult{}, &PurgeError{Step: "page size", Status: "is out of bounds"}
	}

	client := purgeHTTPClient(target.HTTP)
	listPage := func(token string) (listObjectsV2Response, error) {
		q := url.Values{
			"list-type": {"2"},
			"prefix":    {fullPrefix},
			"max-keys":  {strconv.Itoa(pageSize)},
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := target.doRaw(ctx, client, http.MethodGet, "", q, accessKey, secretKey, sessionToken, nil, nil)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if errors.Is(err, errRedirectRefused) {
				return listObjectsV2Response{}, &PurgeError{Step: "list", Status: "refused redirect"}
			}
			return listObjectsV2Response{}, &PurgeError{Step: "list", Status: "request failed"}
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return listObjectsV2Response{}, &PurgeError{Step: "list", Status: "refused redirect"}
		}
		if resp.StatusCode != http.StatusOK {
			return listObjectsV2Response{}, purgeStatusError("list", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, MaxListBodyBytes+1))
		if err != nil {
			return listObjectsV2Response{}, &PurgeError{Step: "list", Status: "read failed"}
		}
		if int64(len(data)) > MaxListBodyBytes {
			return listObjectsV2Response{}, &PurgeError{Step: "list", Status: "response exceeded limit"}
		}
		var parsed listObjectsV2Response
		if err := xml.Unmarshal(data, &parsed); err != nil {
			return listObjectsV2Response{}, &PurgeError{Step: "list", Status: "response XML was invalid"}
		}
		return parsed, nil
	}

	deleteBatch := func(batch deleteObjectBatch) (int, error) {
		// #nosec G401 -- AWS S3 DeleteObjects requires base64 MD5 in Content-MD5 for request integrity.
		sum := md5.Sum(batch.body)
		headers := map[string]string{
			"Content-Type": "application/xml",
			"Content-MD5":  base64.StdEncoding.EncodeToString(sum[:]),
		}
		resp, err := target.doRaw(ctx, client, http.MethodPost, "", url.Values{"delete": {""}}, accessKey, secretKey, sessionToken, headers, batch.body)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if errors.Is(err, errRedirectRefused) {
				return 0, &PurgeError{Step: "delete batch", Status: "refused redirect"}
			}
			return 0, &PurgeError{Step: "delete batch", Status: "request failed"}
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return 0, &PurgeError{Step: "delete batch", Status: "refused redirect"}
		}
		if resp.StatusCode != http.StatusOK {
			return 0, purgeStatusError("delete batch", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, MaxListBodyBytes+1))
		if err != nil {
			return 0, &PurgeError{Step: "delete batch", Status: "read failed"}
		}
		if int64(len(data)) > MaxListBodyBytes {
			return 0, &PurgeError{Step: "delete batch", Status: "response exceeded limit"}
		}
		var parsed deleteObjectsResponse
		if err := xml.Unmarshal(data, &parsed); err != nil {
			return 0, &PurgeError{Step: "delete batch", Status: "response XML was invalid"}
		}
		if len(parsed.Errors) > 0 {
			okCount := len(batch.keys) - len(parsed.Errors)
			if okCount < 0 {
				okCount = 0
			}
			return okCount, &PurgeError{Step: "delete batch", Status: fmt.Sprintf("%d object(s) failed", len(parsed.Errors))}
		}
		return len(batch.keys), nil
	}

	maxBatch := pageSize
	if maxBatch > MaxDeleteBatchSize {
		maxBatch = MaxDeleteBatchSize
	}

	var res PurgeResult
	seenTokens := map[string]bool{}
	token := ""
	emptyPages := 0
	for {
		if res.Pages >= MaxPurgePages {
			return res, &PurgeError{Step: "list", Status: "exceeded page limit"}
		}
		page, err := listPage(token)
		if err != nil {
			return res, err
		}
		res.Pages++

		// Validate every key in the page before constructing or sending any batch.
		keys := make([]string, 0, len(page.Contents))
		for _, item := range page.Contents {
			if !strings.HasPrefix(item.Key, fullPrefix) {
				return res, &PurgeError{Step: "prefix guard", Status: "rejected out-of-prefix key"}
			}
			keys = append(keys, item.Key)
		}
		if len(keys) > 0 {
			batches, err := chunkS3DeleteBatches(keys, maxBatch, MaxDeleteBodyBytes)
			if err != nil {
				return res, err
			}
			for _, batch := range batches {
				deleted, err := deleteBatch(batch)
				res.Deleted += deleted
				if err != nil {
					return res, err
				}
			}
		}
		if !page.IsTruncated {
			return res, nil
		}
		if page.NextContinuationToken == "" || len(page.NextContinuationToken) > MaxContinuationTokenBytes {
			return res, &PurgeError{Step: "list", Status: "returned invalid continuation token"}
		}
		if seenTokens[page.NextContinuationToken] {
			return res, &PurgeError{Step: "list", Status: "repeated continuation token"}
		}
		if len(keys) == 0 {
			emptyPages++
			if emptyPages > MaxEmptyPages {
				return res, &PurgeError{Step: "list", Status: "exceeded empty page limit"}
			}
		} else {
			emptyPages = 0
		}
		seenTokens[page.NextContinuationToken] = true
		token = page.NextContinuationToken
	}
}
