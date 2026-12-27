package manager_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// shortLease shortens the election so a failover fits in a test.
func shortLease(t *testing.T) manager.Options {
	t.Helper()
	o := manager.DefaultOptions()
	o.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("a", 64)
	o.StagerImage = "ghcr.io/av-elier/kworkerd-stager@sha256:" + strings.Repeat("b", 64)
	o.LeaderLeaseDuration = 2 * time.Second
	o.LeaderRenewDeadline = 1 * time.Second
	o.LeaderRetryPeriod = 250 * time.Millisecond
	o.HealthProbeBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	o.MetricsBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	return o
}

// freePort returns a port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// logBuffer collects the output of a manager under a lock.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// instance is one running manager of a test.
type instance struct {
	manager *manager.Manager
	cancel  context.CancelFunc
	logs    *logBuffer
	done    chan error
	// stopped is set once the result of Run was read, so the cleanup does not wait for it again.
	stopped bool
}

func start(t *testing.T, ctx context.Context, h *envtest.Harness, o manager.Options) *instance {
	t.Helper()
	logs := &logBuffer{}
	m, err := manager.New(o, logs)
	if err != nil {
		t.Fatalf("manager.New: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	in := &instance{manager: m, cancel: cancel, logs: logs, done: make(chan error, 1)}
	go func() { in.done <- m.Run(runCtx, h.Config) }()
	t.Cleanup(func() {
		if t.Failed() {
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if len(lines) > 60 {
				lines = lines[len(lines)-60:]
			}
			t.Logf("the manager logged:\n%s", strings.Join(lines, "\n"))
		}
		if in.stopped {
			return
		}
		cancel()
		select {
		case err := <-in.done:
			if err != nil {
				t.Errorf("the manager stopped with an error: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the manager did not stop within 20 seconds")
		}
	})
	return in
}

func (in *instance) stop(t *testing.T) {
	t.Helper()
	in.cancel()
	in.stopped = true
	select {
	case err := <-in.done:
		if err != nil {
			t.Errorf("the manager stopped with an error: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the manager did not stop within 20 seconds")
	}
}

func (in *instance) waitElected(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case <-in.manager.Elected():
	case err := <-in.done:
		in.stopped = true
		t.Fatalf("the manager stopped before it was elected: %v", err)
	case <-time.After(within):
		if pprof.Lookup("goroutine") != nil {
			_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
		}
		t.Fatalf("the manager was not elected within %s", within)
	}
}

func (in *instance) waitKey(t *testing.T, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !in.manager.Holder().Ready() {
		if time.Now().After(deadline) {
			t.Fatalf("the key was not read within %s", within)
		}
		select {
		case err := <-in.done:
			in.stopped = true
			t.Fatalf("the manager stopped before the key was read: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// get sends one GET and retries for up to two seconds while the listener
// is not up yet.
func get(t *testing.T, address, path string) (int, string) {
	t.Helper()
	var last error
	for deadline := time.Now().Add(2 * time.Second); ; {
		resp, err := http.Get("http://" + address + path)
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("GET %s: reading the body: %v", path, err)
			}
			return resp.StatusCode, string(body)
		}
		last = err
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: %v", path, last)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// checkLog requires that every line of the log is a JSON object with
// level, time, and msg, and returns the entries.
func checkLog(t *testing.T, name, output string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for i, line := range strings.Split(strings.TrimSpace(output), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Errorf("%s: log line %d is not JSON: %q", name, i, line)
			continue
		}
		for _, field := range []string{"level", "time", "msg"} {
			if _, ok := entry[field]; !ok {
				t.Errorf("%s: log line %d has no %q: %q", name, i, field, line)
			}
		}
		entries = append(entries, entry)
	}
	return entries
}

func readSecret(t *testing.T, c client.Client, namespace string) (*corev1.Secret, error) {
	t.Helper()
	secret := &corev1.Secret{}
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: hmackey.SecretName}, secret)
	return secret, err
}

func waitSecret(t *testing.T, c client.Client, namespace string) *corev1.Secret {
	t.Helper()
	var last error
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		secret, err := readSecret(t, c, namespace)
		if err == nil {
			return secret
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the key Secret did not appear: %v", last)
	return nil
}

func TestRunElectsCreatesTheKeyAndServesItsEndpoints(t *testing.T) {
	h := controlPlane(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	o := shortLease(t)
	o.SystemNamespace = ns
	o.AllowHTTPBucketEndpoints = true
	o.AllowHTTPRegistry = true

	first := start(t, t.Context(), h, o)
	first.waitElected(t, 15*time.Second)
	first.waitKey(t, 15*time.Second)

	secret := waitSecret(t, c, ns)
	if secret.Immutable == nil || !*secret.Immutable {
		t.Error("the key Secret is not immutable")
	}
	key, ok := secret.Data[hmackey.KeyEntry]
	if !ok || len(key) != hmackey.Size || len(secret.Data) != 1 {
		t.Fatalf("the Secret holds %d entries; %q has %d bytes, want one entry of %d bytes", len(secret.Data), hmackey.KeyEntry, len(key), hmackey.Size)
	}
	version := secret.ResourceVersion
	if got, err := first.manager.Holder().Digest("worker", "x"); err != nil || got != hmackey.Digest(key, "worker", "x") {
		t.Errorf("the holder digests %q with error %v, want the digest under the Secret's key", got, err)
	}

	for _, path := range []string{"/healthz", "/readyz"} {
		if code, body := get(t, o.HealthProbeBindAddress, path); code != http.StatusOK || body != "ok" {
			t.Errorf("GET %s answered %d %q, want 200 ok", path, code, body)
		}
	}
	if code, body := get(t, o.MetricsBindAddress, "/metrics"); code != http.StatusOK || !strings.Contains(body, "controller_runtime_") {
		t.Errorf("GET /metrics answered %d with %d bytes, want 200 and the metrics of controller-runtime", code, len(body))
	}

	// A second instance runs at the same time: it is not elected, stays
	// ready, creates no key, and does not touch the Secret.
	secondOptions := o
	secondOptions.HealthProbeBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	secondOptions.MetricsBindAddress = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	second := start(t, t.Context(), h, secondOptions)
	select {
	case <-second.manager.Elected():
		t.Fatal("the second instance was elected while the first one leads")
	case err := <-second.done:
		second.stopped = true
		t.Fatalf("the second instance stopped: %v", err)
	case <-time.After(2 * time.Second):
	}
	if code, body := get(t, secondOptions.HealthProbeBindAddress, "/readyz"); code != http.StatusOK || body != "ok" {
		t.Errorf("GET /readyz of the standby instance answered %d %q, want 200 ok", code, body)
	}
	if second.manager.Holder().Ready() {
		t.Error("the standby instance read the key")
	}
	again, err := readSecret(t, c, ns)
	if err != nil {
		t.Fatal(err)
	}
	if again.ResourceVersion != version {
		t.Errorf("the Secret changed while the first instance leads: %s became %s", version, again.ResourceVersion)
	}

	// The first instance stops: the second is elected and reads the Secret
	// without changing it.
	first.stop(t)
	second.waitElected(t, 10*time.Second)
	second.waitKey(t, 10*time.Second)
	again, err = readSecret(t, c, ns)
	if err != nil {
		t.Fatal(err)
	}
	if again.ResourceVersion != version {
		t.Errorf("the Secret changed at the failover: %s became %s", version, again.ResourceVersion)
	}
	if got, err := second.manager.Holder().Digest("worker", "x"); err != nil || got != hmackey.Digest(key, "worker", "x") {
		t.Errorf("the second holder digests %q with error %v, want the digest under the unchanged key", got, err)
	}
	second.stop(t)

	// Every line of both logs is a JSON object with level, time, and msg;
	// the options and the warning are logged and the key never is.
	var sawOptions, sawWarning, sawRegWarning bool
	for name, logs := range map[string]*logBuffer{"first": first.logs, "second": second.logs} {
		for _, entry := range checkLog(t, name, logs.String()) {
			switch entry["msg"] {
			case "starting the manager":
				sawOptions = true
				if entry["systemNamespace"] != ns || entry["workerdImage"] != o.WorkerdImage || entry["allowHTTPBucketEndpoints"] != true || entry["allowHTTPRegistry"] != true {
					t.Errorf("the options are logged as %v", entry)
				}
			case "--allow-http-bucket-endpoints is set: bucket endpoints over plain http are permitted; use it for development only":
				sawWarning = true
				if entry["level"] != "WARN" {
					t.Errorf("the warning is at level %v, want WARN", entry["level"])
				}
			case "--allow-http-registry is set: plain http is forced for all OCI registry pulls (HTTPS registries are not contacted); use it for development only":
				sawRegWarning = true
				if entry["level"] != "WARN" {
					t.Errorf("the registry warning is at level %v, want WARN", entry["level"])
				}
			}
		}
	}
	if !sawOptions {
		t.Error("the options are not logged")
	}
	if !sawWarning {
		t.Error("the warning about --allow-http-bucket-endpoints is not logged")
	}
	if !sawRegWarning {
		t.Error("the warning about --allow-http-registry is not logged")
	}
	all := first.logs.String() + second.logs.String()
	if strings.Contains(all, base64.StdEncoding.EncodeToString(key)) || strings.Contains(all, hex.EncodeToString(key)) {
		t.Error("the key appears in the log")
	}
}

func TestRunReadsAKeyThatExistsWithoutChangingIt(t *testing.T) {
	h := controlPlane(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	key, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	immutable := true
	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: hmackey.SecretName},
		Immutable:  &immutable,
		Data:       map[string][]byte{hmackey.KeyEntry: key},
	}
	if err := c.Create(t.Context(), existing); err != nil {
		t.Fatal(err)
	}
	o := shortLease(t)
	o.SystemNamespace = ns
	m := start(t, t.Context(), h, o)
	m.waitElected(t, 15*time.Second)
	m.waitKey(t, 15*time.Second)
	again, err := readSecret(t, c, ns)
	if err != nil {
		t.Fatal(err)
	}
	if again.ResourceVersion != existing.ResourceVersion {
		t.Errorf("the Secret changed: %s became %s", existing.ResourceVersion, again.ResourceVersion)
	}
	if got, err := m.manager.Holder().Digest("x"); err != nil || got != hmackey.Digest(key, "x") {
		t.Errorf("the holder digests %q with error %v, want the digest under the existing key", got, err)
	}
	m.stop(t)
}

// Another holder takes the lease: the leader sees a valid lease that is not
// its own, fails to renew within the renew deadline, and Run returns the
// error of the lost lease. Deleting the Lease is not a loss: the leader
// recreates it.
// now returns the current time in the format of Lease times.
func now() *metav1.MicroTime {
	t := metav1.NowMicro()
	return &t
}

func TestRunStopsWhenTheLeaseIsLost(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	o := shortLease(t)
	o.SystemNamespace = ns
	m := start(t, t.Context(), h, o)
	m.waitElected(t, 15*time.Second)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	// The manager renews the Lease every quarter of a second, so the
	// take-over is retried while it conflicts with a renewal.
	deadline := time.Now().Add(10 * time.Second)
	for {
		lease := &coordinationv1.Lease{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: manager.LeaderElectionID}, lease); err != nil {
			t.Fatal(err)
		}
		lease.Spec.HolderIdentity = ptr.To("another-instance")
		lease.Spec.AcquireTime = now()
		lease.Spec.RenewTime = now()
		err := c.Update(t.Context(), lease)
		if err == nil {
			break
		}
		if !apierrors.IsConflict(err) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer m.cancel()
	start := time.Now()
	select {
	case err := <-m.done:
		m.stopped = true
		if err == nil || !strings.Contains(err.Error(), "leader election lost") {
			t.Errorf("the manager returned %v after %s, want the error of the lost lease", err, time.Since(start).Round(time.Millisecond))
		}
		if time.Since(start) > 10*time.Second {
			t.Errorf("the manager stopped after %s, want within 10 seconds", time.Since(start).Round(time.Millisecond))
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the manager did not stop within 15 seconds after another holder took its lease")
	}
}

func TestRunStopsOnAKeyOfTheWrongShape(t *testing.T) {
	for name, data := range map[string]map[string][]byte{
		"short key": {hmackey.KeyEntry: []byte("short")},
		"no entry":  {"other": make([]byte, hmackey.Size)},
	} {
		t.Run(name, func(t *testing.T) {
			h := controlPlane(t)
			c, err := h.ManagerClient()
			if err != nil {
				t.Fatal(err)
			}
			ns := h.NewNamespace(t)
			existing := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: hmackey.SecretName},
				Data:       data,
			}
			if err := c.Create(t.Context(), existing); err != nil {
				t.Fatal(err)
			}
			o := shortLease(t)
			o.SystemNamespace = ns
			m := start(t, t.Context(), h, o)
			select {
			case err := <-m.done:
				m.stopped = true
				if err == nil || !strings.Contains(err.Error(), hmackey.SecretName) {
					t.Errorf("the manager returned %v, want an error that names the Secret", err)
				}
				if m.manager.Holder().Ready() {
					t.Error("the holder read a key of the wrong shape")
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the manager kept running on a key of the wrong shape")
			}
			m.cancel()
		})
	}
}

func TestRunRefusesInvalidOptionsBeforeTheAPIServer(t *testing.T) {
	o := shortLease(t)
	o.StagerImage = "ghcr.io/av-elier/kworkerd-stager:v1"
	if _, err := manager.New(o, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "--stager-image") {
		t.Errorf("New returned %v, want an error that names --stager-image", err)
	}
}
