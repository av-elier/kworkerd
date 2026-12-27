package manifests

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

const (
	testMgrImg = "ghcr.io/av-elier/kworkerd-manager@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testStgImg = "ghcr.io/av-elier/kworkerd-stager@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	testWkdImg = "docker.io/cloudflare/workerd@sha256:3333333333333333333333333333333333333333333333333333333333333333"
)

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// findBash avoids WindowsApps\bash.exe (WSL shim) when running under Go on Windows.
func findBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		for _, candidate := range []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files\Git\usr\bin\bash.exe`,
		} {
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
	}
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash not found: %v", err)
	}
	return p
}

func runRenderInstall(t *testing.T, extraEnv []string, args ...string) ([]byte, error) {
	t.Helper()
	bash := findBash(t)
	script := filepath.ToSlash(filepath.Join(repoRoot(), "hack", "render-install.sh"))
	// #nosec G204 -- test invokes repository hack/render-install.sh via resolved bash.
	cmd := exec.Command(bash, append([]string{script}, args...)...)
	env := make([]string, 0, len(os.Environ())+len(extraEnv))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "REQUIRE_PINNED_KUSTOMIZE=") || strings.HasPrefix(kv, "ALLOW_AMBIENT_KUSTOMIZE=") || strings.HasPrefix(kv, "KUSTOMIZE_CMD=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, extraEnv...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

func TestRenderInstallOrderPinsAndEgress(t *testing.T) {
	outDir := t.TempDir()
	taggedMgrImg := "ghcr.io/av-elier/kworkerd-manager:v0.1.0@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image="+taggedMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--api-cidr", "10.96.0.1/32",
		"--credentials-secret-namespace", "tenant-creds",
		"--output-dir", outDir,
	)
	if err != nil {
		t.Fatalf("render-install.sh failed: %v\n%s", err, out)
	}
	// #nosec G304 -- test reads generated install.yaml inside t.TempDir().
	raw, err := os.ReadFile(filepath.Join(outDir, "install.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(":dev")) {
		t.Fatalf("install.yaml leaked a mutable :dev reference")
	}
	docs, err := envtest.Documents(raw)
	if err != nil {
		t.Fatalf("parsing install.yaml: %v", err)
	}
	if len(docs) < 8 {
		t.Fatalf("expected at least 8 documents in install.yaml, got %d", len(docs))
	}
	if docs[0].GetKind() != "CustomResourceDefinition" || docs[1].GetKind() != "CustomResourceDefinition" {
		t.Fatalf("CRDs must come first in install.yaml, got %q and %q", docs[0].GetKind(), docs[1].GetKind())
	}
	var sawDep, sawNP bool
	for _, doc := range docs {
		switch doc.GetKind() {
		case "Deployment":
			sawDep = true
			c, _ := container(t, doc)
			if got := c["image"].(string); got != taggedMgrImg {
				t.Errorf("Deployment image = %q, want %q", got, taggedMgrImg)
			}
			if got := environment(t, c, "WORKERD_IMAGE"); got != testWkdImg {
				t.Errorf("WORKERD_IMAGE = %q, want %q", got, testWkdImg)
			}
			if got := environment(t, c, "STAGER_IMAGE"); got != testStgImg {
				t.Errorf("STAGER_IMAGE = %q, want %q", got, testStgImg)
			}
			args, _, _ := unstructured.NestedStringSlice(c, "args")
			if !slicesContains(args, "--credentials-secret-namespace=tenant-creds") {
				t.Errorf("Deployment args missing --credentials-secret-namespace=tenant-creds: %v", args)
			}
		case "NetworkPolicy":
			sawNP = true
			egress, _, _ := unstructured.NestedSlice(doc.Object, "spec", "egress")
			if len(egress) != 3 {
				t.Fatalf("NetworkPolicy egress has %d rules, want 3 (API, DNS, public 443)", len(egress))
			}
			apiRule, err := json.Marshal(egress[0])
			if err != nil {
				t.Fatal(err)
			}
			dnsRule, err := json.Marshal(egress[1])
			if err != nil {
				t.Fatal(err)
			}
			pubRule, err := json.Marshal(egress[2])
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(apiRule), "10.96.0.1/32") {
				t.Errorf("API egress rule missing 10.96.0.1/32: %s", apiRule)
			}
			if !strings.Contains(string(dnsRule), "kube-dns") {
				t.Errorf("DNS egress rule missing kube-dns: %s", dnsRule)
			}
			if !strings.Contains(string(pubRule), "0.0.0.0/0") {
				t.Errorf("public bucket egress rule missing 0.0.0.0/0: %s", pubRule)
			}
		case "Role":
			if doc.GetNamespace() != controllerNamespace {
				t.Errorf("unexpected Role in namespace %q", doc.GetNamespace())
			}
		}
	}
	if !sawDep || !sawNP {
		t.Fatalf("missing expected manifests: sawDep=%v sawNP=%v", sawDep, sawNP)
	}
}

func TestRenderInstallValidationFailures(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		args []string
	}{
		{
			name: "mutable manager tag",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "ghcr.io/av-elier/kworkerd-manager:latest", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "mutable stager tag",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", "ghcr.io/av-elier/kworkerd-stager:v0.1.0", "--workerd-image", testWkdImg},
		},
		{
			name: "zero api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "0.0.0.0/0"},
		},
		{
			name: "ipv6 api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "fd00::/48"},
		},
		{
			name: "non canonical api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "10.96.0.5/24"},
		},
		{
			name: "credentials ns equals controller ns",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--credentials-secret-namespace", "kworkerd-controller"},
		},
		{
			name: "credentials ns invalid dns label",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--credentials-secret-namespace", "BAD_NS"},
		},
		{
			name: "double slash image",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "ghcr.io//bad@sha256:1111111111111111111111111111111111111111111111111111111111111111", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "port out of range",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "ghcr.io:99999/org/mgr@sha256:1111111111111111111111111111111111111111111111111111111111111111", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "port inside path",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "a/b:123/c@sha256:1111111111111111111111111111111111111111111111111111111111111111", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "duplicate flag",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--credentials-secret-namespace", "a", "--credentials-secret-namespace", "b"},
		},
		{
			name: "require pinned blocks ambient fallback",
			env:  []string{"REQUIRE_PINNED_KUSTOMIZE=1", "ALLOW_AMBIENT_KUSTOMIZE=1", "KUSTOMIZE_CMD=echo"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outDir := t.TempDir()
			args := append(tc.args, "--output-dir", outDir)
			env := tc.env
			if tc.name == "require pinned blocks ambient fallback" {
				// Fake wrong-version kustomize shim (v5.8.30 must not match v5.8.3).
				shimDir := t.TempDir()
				shim := filepath.Join(shimDir, "kustomize")
				// #nosec G306 -- executable test shim inside t.TempDir().
				if err := os.WriteFile(shim, []byte("#!/usr/bin/env sh\nif [ \"$1\" = version ]; then echo '{Version:kustomize/v5.8.30 GitCommit:abc}'; exit 0; fi\necho unexpected\nexit 0\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				env = append(append([]string{}, env...), "PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			}
			out, err := runRenderInstall(t, env, args...)
			if err == nil {
				t.Fatalf("expected failure for %s, got exit 0:\n%s", tc.name, out)
			}
		})
	}
}

func slicesContains(in []string, want string) bool {
	for _, s := range in {
		if s == want {
			return true
		}
	}
	return false
}
