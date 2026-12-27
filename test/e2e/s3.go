//go:build e2e

package e2e

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/av-elier/kworkerd/internal/objstore"
)

func ensureBucketCtx(ctx context.Context, e *testEnv) error {
	sec, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Get(ctx, e.cfg.S3CredsSecret, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading S3 credentials Secret: %w", err)
	}
	ak := strings.TrimSpace(string(sec.Data["AWS_ACCESS_KEY_ID"]))
	sk := strings.TrimSpace(string(sec.Data["AWS_SECRET_ACCESS_KEY"]))
	if ak == "" || sk == "" {
		return fmt.Errorf("S3 credentials Secret missing keys")
	}
	var lastErr error
	err = wait.PollUntilContextTimeout(ctx, time.Second, 45*time.Second, true, func(ctx context.Context) (bool, error) {
		svc, gerr := e.kube.CoreV1().Services(e.cfg.S3Namespace).Get(ctx, "rustfs", metav1.GetOptions{})
		if gerr != nil || len(svc.Spec.Selector) == 0 {
			lastErr = gerr
			return false, nil
		}
		pods, perr := e.kube.CoreV1().Pods(e.cfg.S3Namespace).List(ctx, metav1.ListOptions{
			LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String(),
		})
		if perr != nil {
			lastErr = perr
			return false, nil
		}
		var podName string
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
				continue
			}
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					podName = p.Name
					break
				}
			}
			if podName != "" {
				break
			}
		}
		if podName == "" {
			lastErr = fmt.Errorf("no Ready rustfs pod")
			return false, nil
		}
		port, cleanup, ferr := startKubectlPortForward(e.cfg.Kubeconfig, e.cfg.S3Namespace, podName, 9000)
		if ferr != nil {
			lastErr = ferr
			return false, nil
		}
		defer cleanup()
		scheme, host, endpointPath, eerr := objstore.ParseEndpoint(fmt.Sprintf("http://127.0.0.1:%d", port), true)
		if eerr != nil {
			lastErr = eerr
			return false, nil
		}
		c := &s3Client{
			target: objstore.BucketTarget{
				Bucket:       e.cfg.S3Bucket,
				Region:       e.cfg.S3Region,
				Scheme:       scheme,
				Host:         host,
				EndpointPath: endpointPath,
				PathStyle:    true,
				HTTP: &http.Client{
					Timeout: 10 * time.Second,
					CheckRedirect: func(*http.Request, []*http.Request) error {
						return http.ErrUseLastResponse
					},
				},
			},
			creds: s3Credentials{accessKey: ak, secretKey: sk},
		}
		if berr := c.ensureBucket(ctx); berr != nil {
			lastErr = berr
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("%w (lastErr=%v)", err, lastErr)
	}
	return nil
}

type s3Credentials struct {
	accessKey string
	secretKey string
}

func readS3Credentials(t *testing.T, e *testEnv) s3Credentials {
	t.Helper()
	sec, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Get(t.Context(), e.cfg.S3CredsSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading S3 credentials Secret %s/%s: %v", e.cfg.S3CredsNamespace, e.cfg.S3CredsSecret, err)
	}
	ak := strings.TrimSpace(string(sec.Data["AWS_ACCESS_KEY_ID"]))
	sk := strings.TrimSpace(string(sec.Data["AWS_SECRET_ACCESS_KEY"]))
	if ak == "" || sk == "" {
		t.Fatalf("S3 credentials Secret %s/%s missing AWS_ACCESS_KEY_ID or AWS_SECRET_ACCESS_KEY", e.cfg.S3CredsNamespace, e.cfg.S3CredsSecret)
	}
	return s3Credentials{accessKey: ak, secretKey: sk}
}

type s3Client struct {
	target objstore.BucketTarget
	creds  s3Credentials
}

func newS3PortForwardClient(t *testing.T, e *testEnv) *s3Client {
	t.Helper()
	creds := readS3Credentials(t, e)
	port := openServicePortForward(t, e, e.cfg.S3Namespace, "rustfs", 9000)
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	scheme, host, endpointPath, err := objstore.ParseEndpoint(endpoint, true)
	if err != nil {
		t.Fatalf("parsing local S3 port-forward endpoint: %v", err)
	}
	return &s3Client{
		target: objstore.BucketTarget{
			Bucket:       e.cfg.S3Bucket,
			Region:       e.cfg.S3Region,
			Scheme:       scheme,
			Host:         host,
			EndpointPath: endpointPath,
			PathStyle:    true,
			HTTP: &http.Client{
				Timeout: 15 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			},
		},
		creds: creds,
	}
}

func (c *s3Client) ensureBucket(ctx context.Context) error {
	st, _, err := c.target.Do(ctx, http.MethodPut, "", nil, c.creds.accessKey, c.creds.secretKey, "", nil, nil)
	if err != nil {
		return fmt.Errorf("PUT bucket: %w", err)
	}
	if st != http.StatusOK && st != http.StatusNoContent && st != http.StatusConflict {
		return fmt.Errorf("PUT bucket unexpected status %d", st)
	}
	st2, _, err := c.target.Do(ctx, http.MethodGet, "", url.Values{"list-type": {"2"}}, c.creds.accessKey, c.creds.secretKey, "", nil, nil)
	if err != nil {
		return fmt.Errorf("GET bucket list: %w", err)
	}
	if st2 != http.StatusOK {
		return fmt.Errorf("GET bucket list unexpected status %d", st2)
	}
	return nil
}

func (c *s3Client) putObject(ctx context.Context, key string, body []byte) error {
	st, _, err := c.target.Do(ctx, http.MethodPut, key, nil, c.creds.accessKey, c.creds.secretKey, "", nil, body)
	if err != nil {
		return fmt.Errorf("PUT object %q: %w", key, err)
	}
	if st != http.StatusOK && st != http.StatusCreated && st != http.StatusNoContent {
		return fmt.Errorf("PUT object %q unexpected status %d", key, st)
	}
	return nil
}

type listBucketV2Result struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

// listPrefix uses exported objstore.SignS3, EncodeCanonicalQuery, and
// EncodePath directly because BucketTarget.doRaw is unexported and Do drains
// response bodies.
func (c *s3Client) listPrefix(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	token := ""
	for pages := 0; pages < objstore.MaxPurgePages; pages++ {
		q := url.Values{"list-type": {"2"}}
		if prefix != "" {
			q.Set("prefix", prefix)
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		rawPath := "/" + c.target.Bucket
		canonQuery := objstore.EncodeCanonicalQuery(q)
		encodedPath := objstore.EncodePath(rawPath)
		signed := map[string]string{}
		auth, amzDate := objstore.SignS3(http.MethodGet, c.target.Host, rawPath, canonQuery, signed, nil, c.creds.accessKey, c.creds.secretKey, c.target.Region, "s3", time.Now().UTC())
		reqURL := c.target.Scheme + "://" + c.target.Host + encodedPath + "?" + canonQuery
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			return nil, err
		}
		req.URL.RawPath = encodedPath
		req.URL.RawQuery = canonQuery
		req.Header.Set("Authorization", auth)
		req.Header.Set("x-amz-date", amzDate)
		req.Header.Set("x-amz-content-sha256", signed["x-amz-content-sha256"])
		resp, err := c.target.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("listPrefix %q status=%d", prefix, resp.StatusCode)
		}
		var page listBucketV2Result
		if err := xml.Unmarshal(data, &page); err != nil {
			return nil, fmt.Errorf("decoding listPrefix XML: %w", err)
		}
		for _, obj := range page.Contents {
			keys = append(keys, obj.Key)
		}
		if !page.IsTruncated {
			return keys, nil
		}
		if page.NextContinuationToken == "" {
			return nil, fmt.Errorf("listPrefix %q truncated response omitted NextContinuationToken", prefix)
		}
		token = page.NextContinuationToken
	}
	return nil, fmt.Errorf("listPrefix %q exceeded MaxPurgePages (%d)", prefix, objstore.MaxPurgePages)
}
