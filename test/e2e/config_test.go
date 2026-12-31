package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateKubeconfigEnv(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	defaultKC := filepath.Join(home, ".kube", "config")
	tempDir := t.TempDir()
	isolated := filepath.Join(tempDir, "e2e.kubeconfig")
	if err := os.WriteFile(isolated, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}

	fakeForbidden := filepath.Join(tempDir, "fake-default-kc")
	if err := os.WriteFile(fakeForbidden, []byte("forbidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	hardlinkAlias := filepath.Join(tempDir, "hardlink-kc")
	if err := os.Link(fakeForbidden, hardlinkAlias); err != nil {
		t.Fatalf("creating hardlink alias: %v", err)
	}

	multi := isolated + string(os.PathListSeparator) + defaultKC
	relTraversal := filepath.Join(home, ".kube", "sub", "..", "config")
	tildeDefault := "~/.kube/config"
	if runtime.GOOS == "windows" {
		tildeDefault = `~\.kube\config`
	}

	cases := []struct {
		name    string
		raw     string
		extra   []string
		wantErr bool
	}{
		{name: "empty rejected", raw: "", wantErr: true},
		{name: "whitespace rejected", raw: "   ", wantErr: true},
		{name: "default rejected", raw: defaultKC, wantErr: true},
		{name: "tilde default rejected", raw: tildeDefault, wantErr: true},
		{name: "traversal to default rejected", raw: relTraversal, wantErr: true},
		{name: "root default rejected", raw: "/root/.kube/config", wantErr: true},
		{name: "multi-entry list rejected", raw: multi, wantErr: true},
		{name: "extra forbidden rejected", raw: isolated, extra: []string{isolated}, wantErr: true},
		{name: "hardlink alias rejected", raw: hardlinkAlias, extra: []string{fakeForbidden}, wantErr: true},
		{name: "isolated valid", raw: isolated, wantErr: false},
	}
	if runtime.GOOS == "windows" {
		nonExistForb := filepath.Join(tempDir, "nonexistent-default-kc")
		cases = append(cases,
			struct {
				name    string
				raw     string
				extra   []string
				wantErr bool
			}{
				name:    "windows extended prefix default rejected",
				raw:     `\\?\` + defaultKC,
				wantErr: true,
			},
			struct {
				name    string
				raw     string
				extra   []string
				wantErr bool
			}{
				name:    "windows extended prefix nonexistent forbidden rejected",
				raw:     `\\?\` + nonExistForb,
				extra:   []string{nonExistForb},
				wantErr: true,
			},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validateKubeconfigEnv(tc.raw, tc.extra)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %q, got %q", tc.raw, got)
			}
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("unexpected error for %q: %v", tc.raw, err)
				}
				if !strings.HasSuffix(got, "e2e.kubeconfig") {
					t.Fatalf("unexpected path %q", got)
				}
			}
		})
	}

	t.Run("symlink alias rejected", func(t *testing.T) {
		symAlias := filepath.Join(tempDir, "sym-kc")
		if err := os.Symlink(fakeForbidden, symAlias); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		if _, err := validateKubeconfigEnv(symAlias, []string{fakeForbidden}); err == nil {
			t.Fatal("expected symlink alias to forbidden kubeconfig to be rejected")
		}
	})
}

func TestConfigFromEnvRefusesDefaultEvenWithOverrideVar(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G101 -- synthetic test env map containing Secret object name, not credentials.
	env := map[string]string{
		"E2E_KUBECONFIG":               filepath.Join(home, ".kube", "config"),
		"E2E_ALLOW_DEFAULT_KUBECONFIG": "1",
		"E2E_S3_ENDPOINT":              "http://rustfs.e2e-s3.svc.cluster.local:9000",
		"E2E_S3_BUCKET":                "kworkerd-e2e",
		"E2E_S3_CREDS_SECRET":          "e2e-s3-creds",
		"E2E_S3_CREDS_NAMESPACE":       "kworkerd-system",
		"E2E_S3_NAMESPACE":             "e2e-s3",
		"E2E_PROBE_IMAGE":              "docker.io/library/busybox@sha256:0000000000000000000000000000000000000000000000000000000000000000",
	}
	if _, err := configFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("expected default kubeconfig to be refused even when E2E_ALLOW_DEFAULT_KUBECONFIG=1")
	}

	iso := filepath.Join(t.TempDir(), "kc")
	env["E2E_KUBECONFIG"] = iso
	cfg, err := configFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.S3Region != "us-east-1" {
		t.Fatalf("got default region %q, want us-east-1", cfg.S3Region)
	}
	if err := validateMatrixConfig(cfg); err == nil {
		t.Fatal("expected validateMatrixConfig to fail when matrix fields are omitted")
	}

	env["E2E_REGISTRY_HOST"] = "registry.e2e-registry.svc.cluster.local:5000"
	env["E2E_REGISTRY_NAMESPACE"] = "e2e-registry"
	env["E2E_WORKERD_V2_IMAGE"] = "docker.io/cloudflare/workerd-v2@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	env["E2E_MANAGER_PREV_IMAGE"] = "ghcr.io/av-elier/kworkerd-manager-prev@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	env["E2E_STAGER_PREV_IMAGE"] = "ghcr.io/av-elier/kworkerd-stager-prev@sha256:5555555555555555555555555555555555555555555555555555555555555555"
	env["E2E_STAGER_MISMATCH_IMAGE"] = "ghcr.io/av-elier/kworkerd-stager-mismatch@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	env["E2E_STUB_IMAGE"] = "ghcr.io/av-elier/kworkerd-e2e-stub@sha256:4444444444444444444444444444444444444444444444444444444444444444"
	mcfg, err := configFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("unexpected error with matrix vars: %v", err)
	}
	if err := validateMatrixConfig(mcfg); err != nil {
		t.Fatalf("expected validateMatrixConfig to pass, got: %v", err)
	}
	if mcfg.RegistryHost != env["E2E_REGISTRY_HOST"] || mcfg.StubImage != env["E2E_STUB_IMAGE"] {
		t.Fatalf("matrix config mismatch: %+v", mcfg)
	}

	// Both optional prev/mismatch images omitted together is valid (e.g. initial root commit before a prior release tag).
	noPrev := make(map[string]string, len(env))
	for ek, ev := range env {
		noPrev[ek] = ev
	}
	noPrev["E2E_MANAGER_PREV_IMAGE"] = ""
	noPrev["E2E_STAGER_PREV_IMAGE"] = ""
	noPrev["E2E_STAGER_MISMATCH_IMAGE"] = ""
	npCfg, err := configFromEnv(func(k string) string { return noPrev[k] })
	if err != nil {
		t.Fatalf("unexpected error with both prev/mismatch empty: %v", err)
	}
	if err := validateMatrixConfig(npCfg); err != nil {
		t.Fatalf("expected validateMatrixConfig to accept both prev/mismatch empty, got: %v", err)
	}

	// E2E_STAGER_MISMATCH_IMAGE is independently optional (e.g. when STAGER_MISMATCH_COMMIT is absent while PREV_COMMIT is present, or vice versa).
	noMismatch := make(map[string]string, len(env))
	for ek, ev := range env {
		noMismatch[ek] = ev
	}
	noMismatch["E2E_STAGER_MISMATCH_IMAGE"] = ""
	nmCfg, err := configFromEnv(func(k string) string { return noMismatch[k] })
	if err != nil {
		t.Fatalf("unexpected error with E2E_STAGER_MISMATCH_IMAGE empty: %v", err)
	}
	if err := validateMatrixConfig(nmCfg); err != nil {
		t.Fatalf("expected validateMatrixConfig to allow empty E2E_STAGER_MISMATCH_IMAGE, got: %v", err)
	}

	matrixVars := []string{
		"E2E_REGISTRY_HOST",
		"E2E_REGISTRY_NAMESPACE",
		"E2E_WORKERD_V2_IMAGE",
		"E2E_MANAGER_PREV_IMAGE",
		"E2E_STAGER_PREV_IMAGE",
		"E2E_STUB_IMAGE",
	}
	for _, k := range matrixVars {
		t.Run("missing_"+k, func(t *testing.T) {
			for _, badVal := range []string{"", "   "} {
				cp := make(map[string]string, len(env))
				for ek, ev := range env {
					cp[ek] = ev
				}
				cp[k] = badVal
				got, err := configFromEnv(func(name string) string { return cp[name] })
				if err != nil {
					t.Fatalf("configFromEnv should keep matrix fields optional, got: %v", err)
				}
				if merr := validateMatrixConfig(got); merr == nil || !strings.Contains(merr.Error(), k) {
					t.Fatalf("expected validateMatrixConfig error naming %s for value %q, got %v", k, badVal, merr)
				}
			}
		})
	}
}
