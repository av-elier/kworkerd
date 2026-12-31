package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestRunInitProjectDetectionNoOverwriteAndPinRoundTrip(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "package.json", `{"name":"@acme/my_hono_api","scripts":{"build":"vite build"},"dependencies":{"hono":"4.0.0"},"devDependencies":{"typescript":"5.0.0"}}`)
	writeTempFile(t, dir, "wrangler.json", `{"name":"my-hono-api","main":"src/index.ts","assets":{"directory":"./public"},"secrets_store_secrets":[{"binding":"TOK","store_id":"s","secret_name":"tok"}]}`)

	res, err := RunInit(InitOptions{
		Dir:           dir,
		Containerfile: true,
		Workflow:      true,
		Registry:      "ghcr.io/acme/my-hono-api",
	})
	if err != nil {
		t.Fatalf("RunInit: %v", err)
	}
	if res.WorkerName != "my-hono-api" || res.Framework != "hono" || len(res.Written) != 3 {
		t.Fatalf("unexpected init result: %+v", res)
	}

	// Verify spec.runtime.replicas is omitted by default (avoids SSA fights with HPA).
	// #nosec G304 -- test reads generated manifest from t.TempDir().
	rawYAML, err := os.ReadFile(filepath.Join(dir, "deploy", "worker.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawYAML), "replicas:") {
		t.Fatalf("init must omit spec.runtime.replicas unless --replicas passed:\n%s", string(rawYAML))
	}
	if !strings.Contains(string(rawYAML), "secretsStoreRefs") {
		t.Fatalf("expected secretsStoreRefs comment hint:\n%s", string(rawYAML))
	}

	// Generated worker.yaml must round-trip through PinManifestReference cleanly.
	newRef := "ghcr.io/acme/my-hono-api@sha256:" + strings.Repeat("a", 64)
	pinRes, err := PinManifestReference(rawYAML, res.WorkerName, newRef)
	if err != nil || !pinRes.Changed {
		t.Fatalf("PinManifestReference on init YAML failed: changed=%v err=%v", pinRes.Changed, err)
	}

	// Generated workflow pins v0.4.0 SHA.
	// #nosec G304 -- test reads generated workflow from t.TempDir().
	wf, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "kworkerd-release.yml"))
	if err != nil || !strings.Contains(string(wf), "8efcbcecff199c80741dd3af5d7a4496ab16e07e") || !strings.Contains(string(wf), "npm run build") {
		t.Fatalf("unexpected workflow: err=%v body=%s", err, string(wf))
	}

	// Without --force, refuses overwrite.
	if _, err := RunInit(InitOptions{Dir: dir}); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
		t.Fatalf("expected overwrite refusal without --force, got %v", err)
	}

	// With --force and explicit --replicas, overwrites and includes replicas.
	r := int32(3)
	if _, err := RunInit(InitOptions{Dir: dir, Force: true, Replicas: &r}); err != nil {
		t.Fatalf("RunInit --force: %v", err)
	}
	// #nosec G304 -- test reads overwritten manifest from t.TempDir().
	raw2, _ := os.ReadFile(filepath.Join(dir, "deploy", "worker.yaml"))
	if !strings.Contains(string(raw2), "replicas: 3") {
		t.Fatalf("expected replicas: 3 when --replicas passed:\n%s", string(raw2))
	}

	// --inline rejects --containerfile/--workflow.
	if _, err := RunInit(InitOptions{Dir: dir, Inline: true, Containerfile: true}); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("expected usage error for --inline --containerfile, got %v", err)
	}
	if _, err := RunInit(InitOptions{Dir: dir, Inline: true, Workflow: true}); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("expected usage error for --inline --workflow, got %v", err)
	}
}
