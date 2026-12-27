//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"
)

var pfAddrPattern = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:([0-9]+) ->`)

// openServicePortForward starts a loopback-only kubectl port-forward to a Ready
// pod backing Service ns/svcName on remotePort, parsing the kernel-assigned
// local port (avoiding TOCTOU port races) with bounded retries and guaranteed
// teardown via t.Cleanup. Using kubectl keeps go.mod/go.sum free of
// client-go/tools/portforward's websocket/streaming transitive dependencies.
func openServicePortForward(t *testing.T, e *testEnv, ns, svcName string, remotePort int) int {
	t.Helper()
	var localPort int
	var lastErr error
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 45*time.Second, true, func(ctx context.Context) (bool, error) {
		svc, err := e.kube.CoreV1().Services(ns).Get(ctx, svcName, metav1.GetOptions{})
		if err != nil {
			lastErr = err
			return false, nil
		}
		if len(svc.Spec.Selector) == 0 {
			lastErr = fmt.Errorf("service %s/%s has empty selector", ns, svcName)
			return false, nil
		}
		pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
			LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String(),
		})
		if err != nil {
			lastErr = err
			return false, nil
		}
		var targetPod string
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
				continue
			}
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					targetPod = p.Name
					break
				}
			}
			if targetPod != "" {
				break
			}
		}
		if targetPod == "" {
			lastErr = fmt.Errorf("no Ready pod for %s/%s", ns, svcName)
			return false, nil
		}
		port, cleanup, err := startKubectlPortForward(e.cfg.Kubeconfig, ns, targetPod, remotePort)
		if err != nil {
			lastErr = err
			return false, nil
		}
		t.Cleanup(cleanup)
		localPort = port
		return true, nil
	})
	if err != nil {
		t.Fatalf("port-forward to %s/%s:%d failed: %v (lastErr=%v)", ns, svcName, remotePort, err, lastErr)
	}
	return localPort
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startKubectlPortForward(kubeconfig, ns, podName string, remotePort int) (int, func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	// #nosec G204 -- e2e helper invokes kubectl with validated isolated kubeconfig and cluster object names.
	cmd := exec.CommandContext(ctx, "kubectl",
		"--kubeconfig", kubeconfig,
		"-n", ns,
		"port-forward",
		"--address", "127.0.0.1",
		"pod/"+podName,
		fmt.Sprintf(":%d", remotePort),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return 0, nil, err
	}
	var stderr syncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		return 0, nil, fmt.Errorf("starting kubectl port-forward: %w", err)
	}

	portCh := make(chan int, 1)
	readErrCh := make(chan error, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if m := pfAddrPattern.FindStringSubmatch(line); len(m) == 2 {
				p, convErr := strconv.Atoi(m[1])
				if convErr == nil {
					portCh <- p
					_, _ = io.Copy(io.Discard, stdout)
					return
				}
			}
		}
		if sErr := sc.Err(); sErr != nil {
			readErrCh <- sErr
			return
		}
		readErrCh <- fmt.Errorf("kubectl port-forward exited without reporting local port")
	}()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			cancel()
			<-readerDone
			_ = cmd.Wait()
		})
	}

	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case p := <-portCh:
		return p, cleanup, nil
	case err := <-readErrCh:
		cleanup()
		return 0, nil, fmt.Errorf("%w (stderr=%s)", err, strings.TrimSpace(stderr.String()))
	case <-timer.C:
		cleanup()
		return 0, nil, fmt.Errorf("kubectl port-forward timed out waiting for ready (stderr=%s)", strings.TrimSpace(stderr.String()))
	}
}

// podExec runs command inside container of pod ns/podName via kubectl exec
// using the isolated e2e kubeconfig (keeping go.mod/go.sum untouched).
func podExec(ctx context.Context, e *testEnv, ns, podName, container string, command []string) (stdout, stderr string, err error) {
	args := []string{
		"--kubeconfig", e.cfg.Kubeconfig,
		"-n", ns,
		"exec", podName,
		"-c", container,
		"--",
	}
	args = append(args, command...)
	// #nosec G204 -- e2e helper invokes kubectl with validated isolated kubeconfig and cluster object names.
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func httpGetLocal(ctx context.Context, urlStr string, timeout time.Duration) (int, string, error) {
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, "", err
	}
	return resp.StatusCode, string(data), nil
}
