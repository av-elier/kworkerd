package manager_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

type hmacHelperConfig struct {
	Host        string `json:"host"`
	CAData      []byte `json:"caData"`
	CertData    []byte `json:"certData"`
	KeyData     []byte `json:"keyData"`
	BearerToken string `json:"bearerToken"`
	SystemNS    string `json:"systemNS"`
	ReadyFile   string `json:"readyFile"`
}

// TestHMACKeyLossSubprocessHelper runs a single leader-elected manager in an
// isolated subprocess so controller names never collide with realControllers.
func TestHMACKeyLossSubprocessHelper(t *testing.T) {
	cfgPath := os.Getenv("KWORKERD_HMAC_HELPER_CFG")
	if cfgPath == "" {
		t.Skip("subprocess helper invoked only by TestHMACKeyLossRollsEachWorkerOnce")
	}
	// #nosec G304,G703 -- test reads kubeconfig written to t.TempDir().
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var hc hmacHelperConfig
	if err := json.Unmarshal(raw, &hc); err != nil {
		t.Fatal(err)
	}
	restCfg := &rest.Config{
		Host:        hc.Host,
		BearerToken: hc.BearerToken,
		TLSClientConfig: rest.TLSClientConfig{
			CAData:   hc.CAData,
			CertData: hc.CertData,
			KeyData:  hc.KeyData,
		},
	}
	opts := manager.DefaultOptions()
	opts.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	opts.StagerImage = "ghcr.io/av-elier/kworkerd-stager@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	opts.LeaderElect = true
	opts.LeaderLeaseDuration = 2 * time.Second
	opts.LeaderRenewDeadline = 1 * time.Second
	opts.LeaderRetryPeriod = 250 * time.Millisecond
	opts.SystemNamespace = hc.SystemNS
	opts.MetricsBindAddress = "0"
	opts.HealthProbeBindAddress = "127.0.0.1:0"
	opts.StoreProbeInterval = 5 * time.Second
	m, err := manager.New(opts, &logBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		direct, err := m.Direct()
		if err != nil {
			return err
		}
		return controller.Register(ctx, mgr, direct, m.Holder(), controller.StoreProbeOptions{
			Interval:             opts.StoreProbeInterval,
			CredentialsNamespace: opts.CredentialsSecretNamespace,
		}, controller.RuntimeOptions{
			WorkerdImage:             opts.WorkerdImage,
			StagerImage:              opts.StagerImage,
			SystemNamespace:          opts.SystemNamespace,
			AllowHTTPBucketEndpoints: opts.AllowHTTPBucketEndpoints,
		})
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, restCfg) }()
	select {
	case <-m.Elected():
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatal("subprocess manager was not elected within 20s")
	}
	eventually(t, "subprocess HMAC holder ready", func() bool { return m.Holder().Ready() })
	if err := os.WriteFile(hc.ReadyFile, []byte("ok"), 0o600); err != nil {
		cancel()
		t.Fatal(err)
	}
	// Block until parent closes stdin, then shut down gracefully.
	var buf [1]byte
	_, _ = os.Stdin.Read(buf[:])
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("subprocess manager exited with error: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("subprocess manager did not exit within 20s")
	}
}

// TestHMACKeyLossRollsEachWorkerOnce verifies Roadmap 2.5 across two real
// leader-elected manager subprocesses (avoiding duplicate process-global
// controller names and using an isolated control plane so realControllers
// never races on wa/wb): deleting kworkerd-hmac-key between elections changes
// sourceDigest and increments each Worker's Deployment generation by exactly 1,
// and an idle second reconcile leaves both unchanged.
func TestHMACKeyLossRollsEachWorkerOnce(t *testing.T) {
	h := envtest.Start(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	sysNS := h.NewNamespace(t)
	workerNS := h.NewNamespace(t)
	store := newStore(t, c, workerNS, nil)
	newWorker(t, c, workerNS, "wa", &store.Name)
	newWorker(t, c, workerNS, "wb", &store.Name)

	tmpDir := t.TempDir()
	startSub := func(tag string) (func(), *logBuffer) {
		t.Helper()
		readyFile := filepath.Join(tmpDir, tag+".ready")
		cfgFile := filepath.Join(tmpDir, tag+".json")
		hc := hmacHelperConfig{
			Host:        h.Config.Host,
			CAData:      h.Config.CAData,
			CertData:    h.Config.CertData,
			KeyData:     h.Config.KeyData,
			BearerToken: h.Config.BearerToken,
			SystemNS:    sysNS,
			ReadyFile:   readyFile,
		}
		// #nosec G117 -- synthetic test kubeconfig struct marshaled into t.TempDir().
		raw, err := json.Marshal(hc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgFile, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		// #nosec G204 -- test re-executes its own test binary for HMAC key-loss check.
		cmd := exec.Command(exe, "-test.run=^TestHMACKeyLossSubprocessHelper$", "-test.v")
		cmd.Env = append(os.Environ(), "KWORKERD_HMAC_HELPER_CFG="+cfgFile)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out := &logBuffer{}
		cmd.Stdout = out
		cmd.Stderr = out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			_ = stdin.Close()
			if err := cmd.Wait(); err != nil {
				t.Errorf("subprocess %s failed: %v\n%s", tag, err, out.String())
			}
		}
		t.Cleanup(stop)
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyFile); err == nil {
				return stop, out
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("subprocess %s did not become ready within 30s:\n%s", tag, out.String())
		return stop, out
	}

	readDep := func(name string) (string, int64) {
		t.Helper()
		dep := &appsv1.Deployment{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: workerNS, Name: name}, dep); err != nil {
			return "", 0
		}
		return dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation], dep.Generation
	}

	stop1, out1 := startSub("run1")
	var rev1a, rev1b string
	var gen1a, gen1b int64
	eventually(t, "wa and wb reconciled under first HMAC key", func() bool {
		rev1a, gen1a = readDep("wa")
		rev1b, gen1b = readDep("wb")
		return rev1a != "" && rev1b != ""
	})
	_ = out1
	stop1()

	// Delete kworkerd-hmac-key while no manager is running.
	hmacSec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: sysNS, Name: hmackey.SecretName}}
	if err := c.Delete(t.Context(), hmacSec); err != nil {
		t.Fatalf("deleting %s: %v", hmackey.SecretName, err)
	}

	// Start subprocess 2: creates a new key on election and rolls wa and wb once each.
	stop2, out2 := startSub("run2")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("run1 logs:\n%s\nrun2 logs:\n%s", out1.String(), out2.String())
		}
	})
	var rev2a, rev2b string
	var gen2a, gen2b int64
	eventually(t, "wa and wb rolled after HMAC key loss", func() bool {
		rev2a, gen2a = readDep("wa")
		rev2b, gen2b = readDep("wb")
		return rev2a != "" && rev2a != rev1a && rev2b != "" && rev2b != rev1b
	})
	if gen2a != gen1a+1 || gen2b != gen1b+1 {
		t.Fatalf("expected exactly +1 generation per Worker: wa %d->%d, wb %d->%d", gen1a, gen2a, gen1b, gen2b)
	}

	// Idle wait covering > 1 periodic reconcile must leave both unchanged.
	time.Sleep(6 * time.Second)
	rev3a, gen3a := readDep("wa")
	rev3b, gen3b := readDep("wb")
	if rev3a != rev2a || gen3a != gen2a || rev3b != rev2b || gen3b != gen2b {
		t.Fatalf("idle reconcile drifted after HMAC rollout: wa (%q,%d)->(%q,%d), wb (%q,%d)->(%q,%d)",
			rev2a, gen2a, rev3a, gen3a, rev2b, gen2b, rev3b, gen3b)
	}
	stop2()
}
