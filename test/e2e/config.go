package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Config holds non-secret settings for the live kind e2e suite. Tests read S3
// credentials from the cluster Secret named by S3CredsSecret/S3CredsNamespace
// (never passed via environment variables or plaintext env files).
type Config struct {
	Kubeconfig          string
	S3Endpoint          string
	S3Bucket            string
	S3Region            string
	S3CredsSecret       string
	S3CredsNamespace    string
	S3Namespace         string
	ProbeImage          string
	WorkerdImage        string
	StagerImage         string
	ManagerImage        string
	ControlPlaneIP      string
	RegistryHost        string
	RegistryNamespace   string
	WorkerdV2Image      string
	ManagerPrevImage    string
	StagerPrevImage     string
	StagerMismatchImage string
	StubImage           string
}

func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", fmt.Errorf("cannot expand ~ in E2E_KUBECONFIG: %w", err)
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}

func stripWindowsExtendedPrefix(p string) string {
	if runtime.GOOS == "windows" {
		if strings.HasPrefix(strings.ToLower(p), `\\?\unc\`) {
			return `\\` + p[8:]
		}
		if strings.HasPrefix(p, `\\?\`) {
			return p[4:]
		}
	}
	return p
}

// resolveWithAncestors calls EvalSymlinks on p, or if p does not exist yet,
// resolves the deepest existing ancestor directory and re-joins the tail.
func resolveWithAncestors(abs string) string {
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...)
		}
	}
}

func canonicalPath(p string) (string, error) {
	expanded, err := expandHome(stripWindowsExtendedPrefix(strings.TrimSpace(p)))
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(filepath.Clean(expanded))
	if err != nil {
		return "", fmt.Errorf("resolving path %q: %w", p, err)
	}
	abs = resolveWithAncestors(stripWindowsExtendedPrefix(abs))
	if runtime.GOOS == "windows" {
		return strings.ToLower(stripWindowsExtendedPrefix(abs)), nil
	}
	return abs, nil
}

func defaultKubeconfigPaths() []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".kube", "config"))
	}
	paths = append(paths, "/root/.kube/config")
	if envHome := os.Getenv("HOME"); envHome != "" {
		paths = append(paths, filepath.Join(envHome, ".kube", "config"))
	}
	return paths
}

// validateKubeconfigEnv enforces that E2E_KUBECONFIG names a single isolated
// kubeconfig file and never points to a user or root default kubeconfig
// (including via ~, traversal, symlinks, hardlinks, or Windows \\?\ paths).
// There is intentionally no override environment variable.
func validateKubeconfigEnv(raw string, extraForbidden []string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("E2E_KUBECONFIG must be set to an isolated kubeconfig path")
	}
	if len(filepath.SplitList(trimmed)) != 1 {
		return "", fmt.Errorf("E2E_KUBECONFIG must contain exactly one path, not a list")
	}
	// Reject POSIX colon multi-path forms on non-Windows OSes.
	if runtime.GOOS != "windows" && strings.Contains(trimmed, ":") {
		return "", fmt.Errorf("E2E_KUBECONFIG must contain exactly one path")
	}
	stripped := stripWindowsExtendedPrefix(trimmed)
	got, err := canonicalPath(stripped)
	if err != nil {
		return "", err
	}
	expanded, err := expandHome(stripped)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(filepath.Clean(expanded))
	if err != nil {
		return "", err
	}
	gotInfo, gotInfoErr := os.Stat(abs)

	forbidden := append(defaultKubeconfigPaths(), extraForbidden...)
	for _, f := range forbidden {
		if strings.TrimSpace(f) == "" {
			continue
		}
		fStripped := stripWindowsExtendedPrefix(strings.TrimSpace(f))
		cf, err := canonicalPath(fStripped)
		if err != nil {
			continue
		}
		if got == cf {
			return "", fmt.Errorf("E2E_KUBECONFIG must not point to default kubeconfig %q", f)
		}
		if gotInfoErr == nil {
			if fExpanded, err := expandHome(fStripped); err == nil {
				if fAbs, err := filepath.Abs(filepath.Clean(fExpanded)); err == nil {
					if fInfo, err := os.Stat(fAbs); err == nil && os.SameFile(gotInfo, fInfo) {
						return "", fmt.Errorf("E2E_KUBECONFIG must not alias default kubeconfig %q", f)
					}
				}
			}
		}
	}
	return abs, nil
}

func configFromEnv(getenv func(string) string) (Config, error) {
	kc, err := validateKubeconfigEnv(getenv("E2E_KUBECONFIG"), nil)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Kubeconfig:          kc,
		S3Endpoint:          strings.TrimSpace(getenv("E2E_S3_ENDPOINT")),
		S3Bucket:            strings.TrimSpace(getenv("E2E_S3_BUCKET")),
		S3Region:            strings.TrimSpace(getenv("E2E_S3_REGION")),
		S3CredsSecret:       strings.TrimSpace(getenv("E2E_S3_CREDS_SECRET")),
		S3CredsNamespace:    strings.TrimSpace(getenv("E2E_S3_CREDS_NAMESPACE")),
		S3Namespace:         strings.TrimSpace(getenv("E2E_S3_NAMESPACE")),
		ProbeImage:          strings.TrimSpace(getenv("E2E_PROBE_IMAGE")),
		WorkerdImage:        strings.TrimSpace(getenv("E2E_WORKERD_IMAGE")),
		StagerImage:         strings.TrimSpace(getenv("E2E_STAGER_IMAGE")),
		ManagerImage:        strings.TrimSpace(getenv("E2E_MANAGER_IMAGE")),
		ControlPlaneIP:      strings.TrimSpace(getenv("E2E_CONTROL_PLANE_IP")),
		RegistryHost:        strings.TrimSpace(getenv("E2E_REGISTRY_HOST")),
		RegistryNamespace:   strings.TrimSpace(getenv("E2E_REGISTRY_NAMESPACE")),
		WorkerdV2Image:      strings.TrimSpace(getenv("E2E_WORKERD_V2_IMAGE")),
		ManagerPrevImage:    strings.TrimSpace(getenv("E2E_MANAGER_PREV_IMAGE")),
		StagerPrevImage:     strings.TrimSpace(getenv("E2E_STAGER_PREV_IMAGE")),
		StagerMismatchImage: strings.TrimSpace(getenv("E2E_STAGER_MISMATCH_IMAGE")),
		StubImage:           strings.TrimSpace(getenv("E2E_STUB_IMAGE")),
	}
	if cfg.S3Region == "" {
		cfg.S3Region = "us-east-1"
	}
	required := []struct{ name, val string }{
		{"E2E_S3_ENDPOINT", cfg.S3Endpoint},
		{"E2E_S3_BUCKET", cfg.S3Bucket},
		{"E2E_S3_CREDS_SECRET", cfg.S3CredsSecret},
		{"E2E_S3_CREDS_NAMESPACE", cfg.S3CredsNamespace},
		{"E2E_S3_NAMESPACE", cfg.S3Namespace},
		{"E2E_PROBE_IMAGE", cfg.ProbeImage},
	}
	for _, r := range required {
		if r.val == "" {
			return Config{}, fmt.Errorf("%s must be set", r.name)
		}
	}
	return cfg, nil
}

func validateMatrixConfig(cfg Config) error {
	required := []struct{ name, val string }{
		{"E2E_REGISTRY_HOST", cfg.RegistryHost},
		{"E2E_REGISTRY_NAMESPACE", cfg.RegistryNamespace},
		{"E2E_WORKERD_V2_IMAGE", cfg.WorkerdV2Image},
		{"E2E_STUB_IMAGE", cfg.StubImage},
	}
	for _, r := range required {
		if strings.TrimSpace(r.val) == "" {
			return fmt.Errorf("%s must be set (boot cluster with E2E_ENABLE_MATRIX=1)", r.name)
		}
	}
	prevMgrSet := strings.TrimSpace(cfg.ManagerPrevImage) != ""
	prevStgSet := strings.TrimSpace(cfg.StagerPrevImage) != ""
	if prevMgrSet != prevStgSet {
		return fmt.Errorf("E2E_MANAGER_PREV_IMAGE and E2E_STAGER_PREV_IMAGE must either both be set or both be empty")
	}
	return nil
}
