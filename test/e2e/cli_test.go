//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/cli"
)

// TestE2ECLIDevLoop verifies the real developer-loop CLI workflow on live kind:
// init -> check -> deploy (pure-Go push via port-forward + --pin-registry +
// byte-surgical YAML pin + SSA --apply --wait) -> HTTP 200 -> status -> tail.
func TestE2ECLIDevLoop(t *testing.T) {
	e := loadEnv(t)
	if e.cfg.RegistryHost == "" || e.cfg.RegistryNamespace == "" {
		t.Skip("E2E_REGISTRY_HOST / E2E_REGISTRY_NAMESPACE not set")
	}

	createS3Store(t, e, "e2e-cli-s3", true)
	ns := e.newNamespace(t, "e2e-cli", true)
	localRegPort := openServicePortForward(t, e, e.cfg.RegistryNamespace, "registry", 5000)

	projDir := t.TempDir()
	wranglerTOML := `name = "cli-loop"
main = "index.js"
no_bundle = true
compatibility_date = "2026-12-17"
rules = [{ type = "Text", globs = ["**/*.txt"] }]
`
	indexJS := `export default {
  fetch(req) {
    console.log("cli-loop-request:" + new URL(req.url).pathname);
    return new Response("cli-dev-loop-ok\n");
  },
};
`
	if err := os.WriteFile(filepath.Join(projDir, "wrangler.toml"), []byte(wranglerTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "index.js"), []byte(indexJS), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. kworkerd init
	var stdout, stderr bytes.Buffer
	if rc := cli.Run([]string{"kworkerd", "init", "--dir", projDir, "-n", ns, "--store-ref", "e2e-cli-s3", "--registry", e.cfg.RegistryHost + "/kcelld/cli-loop"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("kworkerd init rc=%d out=%s err=%s", rc, stdout.String(), stderr.String())
	}
	manifestPath := filepath.Join(projDir, "deploy", "worker.yaml")
	// #nosec G304 -- e2e test reads generated manifest from t.TempDir().
	beforeYAML, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}

	// 2. kworkerd check (non-strict warns on build key `rules` and exits 0; --strict exits 10)
	stdout.Reset()
	stderr.Reset()
	if rc := cli.Run([]string{"kworkerd", "check", "--dir", projDir}, &stdout, &stderr); rc != 0 {
		t.Fatalf("kworkerd check rc=%d out=%s err=%s", rc, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), `"rules"`) {
		t.Fatalf("expected warning mentioning rules, got stderr=%s", stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if rc := cli.Run([]string{"kworkerd", "check", "--dir", projDir, "--strict"}, &stdout, &stderr); rc != 10 {
		t.Fatalf("kworkerd check --strict rc=%d, want 10 (stderr=%s)", rc, stderr.String())
	}

	// 3. kworkerd deploy: push to 127.0.0.1:<port>, pin e.cfg.RegistryHost, byte-surgical YAML diff, SSA --apply --wait
	stdout.Reset()
	stderr.Reset()
	rc := cli.Run([]string{
		"kworkerd", "deploy",
		"--dir", projDir,
		"--kubeconfig", e.cfg.Kubeconfig,
		"-n", ns,
		"--registry", fmt.Sprintf("127.0.0.1:%d/kcelld/cli-loop", localRegPort),
		"--pin-registry", e.cfg.RegistryHost,
		"--plain-http",
		"--manifest", manifestPath,
		"--diff",
		"--apply",
		"--wait",
		"--timeout", "3m",
	}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("kworkerd deploy rc=%d out=%s err=%s", rc, stdout.String(), stderr.String())
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		_ = e.client.Delete(bgCtx, &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "cli-loop"}})
	})

	// #nosec G304 -- e2e test reads generated manifest from t.TempDir().
	afterYAML, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := e.cfg.RegistryHost + "/kcelld/cli-loop@sha256:"
	if !strings.Contains(string(afterYAML), wantPrefix) || bytes.Equal(beforeYAML, afterYAML) {
		t.Fatalf("manifest not pinned cleanly:\n%s", string(afterYAML))
	}
	// Verify byte-surgical edit preserved line count and placeholder comment.
	if bytes.Count(beforeYAML, []byte("\n")) != bytes.Count(afterYAML, []byte("\n")) || !strings.Contains(string(afterYAML), "Placeholder digest") {
		t.Fatalf("manifest formatting/comments altered:\n%s", string(afterYAML))
	}

	// 4. Verify live HTTP 200 over port-forward to workerd pod port 8787 (Service maps 80 -> 8787;
	// openServicePortForward targets the backing pod directly).
	svcPort := openServicePortForward(t, e, ns, "cli-loop", 8787)
	code, body, err := httpGetLocal(t.Context(), fmt.Sprintf("http://127.0.0.1:%d/ping", svcPort), 10*time.Second)
	if err != nil || code != 200 || !strings.Contains(body, "cli-dev-loop-ok") {
		t.Fatalf("HTTP check failed: code=%d body=%q err=%v", code, body, err)
	}
	t.Logf("cli_deploy_http=200 ns=%s", ns)

	// 5. kworkerd status --json
	stdout.Reset()
	stderr.Reset()
	if rc := cli.Run([]string{"kworkerd", "status", "cli-loop", "--kubeconfig", e.cfg.Kubeconfig, "-n", ns, "--json"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("kworkerd status rc=%d out=%s err=%s", rc, stdout.String(), stderr.String())
	}
	var sum cli.WorkerStatusSummary
	if err := json.Unmarshal(stdout.Bytes(), &sum); err != nil || sum.Ready != "True" || sum.Phase != "Ready" {
		t.Fatalf("unexpected status JSON: err=%v out=%s", err, stdout.String())
	}

	// 6. kworkerd tail --follow=false --json captures workerd log line + status + events (poll up to 10s for log flush).
	var gotStatus, gotWorkerd, gotEvent bool
	var lastTailOut string
	pollErr := wait.PollUntilContextTimeout(t.Context(), 500*time.Millisecond, 10*time.Second, true, func(_ context.Context) (bool, error) {
		stdout.Reset()
		stderr.Reset()
		if rc := cli.Run([]string{"kworkerd", "tail", "cli-loop", "--kubeconfig", e.cfg.Kubeconfig, "-n", ns, "--follow=false", "--json"}, &stdout, &stderr); rc != 0 {
			return false, fmt.Errorf("kworkerd tail rc=%d out=%s err=%s", rc, stdout.String(), stderr.String())
		}
		lastTailOut = stdout.String()
		gotStatus, gotWorkerd, gotEvent = false, false, false
		for _, line := range strings.Split(strings.TrimSpace(lastTailOut), "\n") {
			if line == "" {
				continue
			}
			var ev cli.TailEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				return false, fmt.Errorf("invalid tail NDJSON %q: %w", line, err)
			}
			switch ev.Source {
			case "status":
				gotStatus = true
			case "event":
				gotEvent = true
			case "workerd":
				if strings.Contains(ev.Message, "cli-loop-request:/ping") {
					gotWorkerd = true
				}
			}
		}
		return gotStatus && gotWorkerd && gotEvent, nil
	})
	if pollErr != nil {
		t.Fatalf("tail missing expected entries (status=%v workerd=%v event=%v, err=%v): %s", gotStatus, gotWorkerd, gotEvent, pollErr, lastTailOut)
	}
	t.Logf("cli_dev_loop_e2e=ok")
}
