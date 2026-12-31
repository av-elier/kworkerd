package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"oras.land/oras-go/v2/registry"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	// Pinned v0.4.0 reusable workflow commit SHA for generated app-repo workflows.
	releaseOCIWorkflowRef = "av-elier/kworkerd/.github/workflows/release-oci-bundle.yml@8efcbcecff199c80741dd3af5d7a4496ab16e07e # v0.4.0"
	placeholderDigest     = "0000000000000000000000000000000000000000000000000000000000000000"
	maxPackageJSONBytes   = 1 << 20 // 1 MiB
)

var (
	nonRFC1035Chars   = regexp.MustCompile(`[^a-z0-9-]+`)
	dnsSubdomainRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	rfc1123LabelRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// InitOptions configures `kworkerd init`.
type InitOptions struct {
	Dir           string
	Name          string
	Namespace     string
	StoreRef      string
	Registry      string
	Replicas      *int32
	Inline        bool
	Containerfile bool
	Workflow      bool
	Force         bool
}

// InitResult reports detected hints and created files.
type InitResult struct {
	WorkerName string
	Framework  string
	Hints      []string
	Written    []string
}

type projectSummary struct {
	name            string
	framework       string
	hasAssets       bool
	hasSecretsStore bool
	hasWrangler     string
	hasBuildScript  bool
	isTypeScript    bool
}

// RunInit inspects opts.Dir and writes minimal, CRD-valid starter files
// without overwriting existing files unless opts.Force is set.
func RunInit(opts InitOptions) (InitResult, error) {
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if !rfc1123LabelRegex.MatchString(opts.Namespace) {
		return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --namespace"}
	}
	if opts.StoreRef != "" && (len(opts.StoreRef) > 253 || !dnsSubdomainRegex.MatchString(opts.StoreRef)) {
		return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --store-ref"}
	}
	if opts.Registry != "" {
		if strings.ContainsAny(opts.Registry, " \t\r\n@?#") {
			return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --registry (expected <host>/<repo> without tag or digest)"}
		}
		ref, err := registry.ParseReference(opts.Registry)
		if err != nil || !validRegistryHost(ref.Registry) || ref.Repository == "" || strings.Contains(ref.Repository, ":") || ref.Reference != "" {
			return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --registry (expected <host>/<repo> without tag or digest)"}
		}
	}
	if opts.Replicas != nil && *opts.Replicas < 0 {
		return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--replicas must be >= 0"}
	}
	if opts.Name != "" && !stagercontract.ValidWorkerName(opts.Name) {
		return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --name (must be lowercase RFC 1035 label <= 50 chars)"}
	}
	if opts.Inline && opts.Containerfile {
		return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--containerfile cannot be combined with --inline"}
	}
	if opts.Inline && opts.Workflow {
		return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--workflow cannot be combined with --inline"}
	}

	root, err := openCleanDirRoot(dir, "dir")
	if err != nil {
		return InitResult{}, err
	}
	defer func() { _ = root.Close() }()

	summary := inspectProjectDir(root, dir)
	workerName := opts.Name
	if workerName == "" {
		workerName = sanitizeWorkerName(summary.name)
	}
	if workerName == "" {
		workerName = "my-worker"
	}

	registry := opts.Registry
	if registry == "" {
		registry = "ghcr.io/acme/" + workerName
	}

	var hints []string
	if summary.hasWrangler != "" {
		hints = append(hints, fmt.Sprintf("detected %s", summary.hasWrangler))
	}
	if summary.framework != "" {
		hints = append(hints, fmt.Sprintf("detected framework: %s", summary.framework))
	}
	if summary.isTypeScript {
		hints = append(hints, "TypeScript project detected; pre-bundle with esbuild/npm run build before pushing OCI artifact")
	}
	if summary.hasAssets {
		hints = append(hints, "assets detected; use OCI bundle mode (inline Workers reject assets)")
	}
	if summary.hasSecretsStore {
		hints = append(hints, "secrets_store_secrets detected; create a Kubernetes Secret out-of-band and wire spec.env.secretsStoreRefs")
	}

	// Pre-check parent dirs and all output targets before creating any file or directory.
	parentDirs := []string{"deploy"}
	targets := []string{"deploy/worker.yaml"}
	if opts.Containerfile {
		targets = append(targets, "Containerfile")
	}
	if opts.Workflow {
		parentDirs = append(parentDirs, ".github", ".github/workflows")
		targets = append(targets, ".github/workflows/kworkerd-release.yml")
	}
	for _, pd := range parentDirs {
		if info, err := root.Lstat(pd); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: pd + " exists and is not a regular directory"}
			}
		}
	}
	if !opts.Force {
		for _, t := range targets {
			if info, err := root.Lstat(t); err == nil {
				if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
					return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: t + " exists and is not a regular file"}
				}
				return InitResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: t + " already exists (pass --force to overwrite)"}
			}
		}
	}

	var written []string
	if err := ensureSubdirNoSymlink(root, "deploy"); err != nil {
		return InitResult{}, err
	}
	workerYAML := renderStarterWorkerYAML(workerName, opts.Namespace, opts.StoreRef, registry, opts.Replicas, opts.Inline, summary.hasSecretsStore)
	if err := writeFileAtomicConfined(filepath.Join(filepath.Clean(dir), "deploy"), "worker.yaml", []byte(workerYAML), 0o644, opts.Force); err != nil {
		return InitResult{}, err
	}
	written = append(written, "deploy/worker.yaml")

	if opts.Containerfile {
		cf := "FROM scratch\nCOPY dist/ /\n"
		if err := writeFileAtomicConfined(dir, "Containerfile", []byte(cf), 0o644, opts.Force); err != nil {
			return InitResult{}, err
		}
		written = append(written, "Containerfile")
	}
	if opts.Workflow {
		if err := ensureSubdirNoSymlink(root, ".github"); err != nil {
			return InitResult{}, err
		}
		if err := ensureSubdirNoSymlink(root, ".github/workflows"); err != nil {
			return InitResult{}, err
		}
		wf := renderStarterWorkflowYAML(registry, summary.hasBuildScript)
		if err := writeFileAtomicConfined(filepath.Join(filepath.Clean(dir), ".github", "workflows"), "kworkerd-release.yml", []byte(wf), 0o644, opts.Force); err != nil {
			return InitResult{}, err
		}
		written = append(written, ".github/workflows/kworkerd-release.yml")
	}

	return InitResult{
		WorkerName: workerName,
		Framework:  summary.framework,
		Hints:      hints,
		Written:    written,
	}, nil
}

func inspectProjectDir(root *os.Root, dir string) projectSummary {
	var s projectSummary
	// Read package.json if regular non-symlink (no secret values logged).
	if raw, err := readRegularFileBounded(root, "package.json", maxPackageJSONBytes, "package.json"); err == nil {
		var pkg struct {
			Name            string            `json:"name"`
			Scripts         map[string]string `json:"scripts"`
			Dependencies    map[string]string `json:"dependencies"`
			DevDependencies map[string]string `json:"devDependencies"`
		}
		if json.Unmarshal(raw, &pkg) == nil {
			s.name = pkg.Name
			_, s.hasBuildScript = pkg.Scripts["build"]
			hasDep := func(n string) bool {
				_, ok1 := pkg.Dependencies[n]
				_, ok2 := pkg.DevDependencies[n]
				return ok1 || ok2
			}
			switch {
			case hasDep("astro"):
				s.framework = "astro"
			case hasDep("hono"):
				s.framework = "hono"
			}
			if hasDep("typescript") {
				s.isTypeScript = true
			}
		}
	}
	// Detect wrangler config without failing init if malformed.
	for _, f := range []string{fileTOML, fileJSON, fileJSONC} {
		if info, err := root.Lstat(f); err == nil && info.Mode().IsRegular() {
			s.hasWrangler = f
			if lc, err := LoadWranglerConfig(dir, filepath.Join(filepath.Clean(dir), f), "", ""); err == nil {
				if n, ok := lc.RawMap["name"].(string); ok && n != "" {
					s.name = n
				}
				if m, ok := lc.RawMap["main"].(string); ok && (strings.HasSuffix(m, ".ts") || strings.HasSuffix(m, ".tsx") || strings.HasSuffix(m, ".mts")) {
					s.isTypeScript = true
				}
				if _, ok := lc.RawMap["assets"]; ok {
					s.hasAssets = true
				}
				if rawSecrets, ok := lc.RawMap["secrets_store_secrets"].([]any); ok && len(rawSecrets) > 0 {
					s.hasSecretsStore = true
				}
			}
			break
		}
	}
	if s.name == "" {
		if abs, err := filepath.Abs(dir); err == nil {
			s.name = filepath.Base(abs)
		}
	}
	return s
}

func inferWorkerNameFromDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	return sanitizeWorkerName(filepath.Base(abs))
}

func sanitizeWorkerName(raw string) string {
	// Strip npm scope prefix (@org/pkg -> pkg).
	if strings.HasPrefix(raw, "@") {
		if _, after, ok := strings.Cut(raw, "/"); ok {
			raw = after
		}
	}
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonRFC1035Chars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return ""
	}
	if s[0] < 'a' || s[0] > 'z' {
		s = "w-" + s
	}
	if len(s) > 50 {
		s = strings.TrimRight(s[:50], "-")
	}
	if !stagercontract.ValidWorkerName(s) {
		return ""
	}
	return s
}

func renderStarterWorkerYAML(name, namespace, storeRef, registry string, replicas *int32, inline, hasSecretsStore bool) string {
	var b strings.Builder
	b.WriteString("apiVersion: kworkerd.io/v1alpha1\n")
	b.WriteString("kind: Worker\n")
	b.WriteString("metadata:\n")
	_, _ = fmt.Fprintf(&b, "  name: %s\n", name)
	_, _ = fmt.Fprintf(&b, "  namespace: %s\n", namespace)
	b.WriteString("spec:\n")
	if inline {
		b.WriteString("  source:\n")
		b.WriteString("    inline:\n")
		b.WriteString("      code: |\n")
		b.WriteString("        export default {\n")
		b.WriteString("          fetch(req) {\n")
		b.WriteString("            return new Response(`hello from kworkerd: ${new URL(req.url).pathname}\\n`);\n")
		b.WriteString("          },\n")
		b.WriteString("        };\n")
	} else {
		b.WriteString("  source:\n")
		b.WriteString("    oci:\n")
		b.WriteString("      # Placeholder digest; `kworkerd deploy` updates this line byte-surgically.\n")
		_, _ = fmt.Fprintf(&b, "      reference: %s@sha256:%s\n", registry, placeholderDigest)
		b.WriteString("      # pullSecretRefs:\n")
		b.WriteString("      #   - name: registry-pull-secret\n")
	}
	if storeRef != "" {
		b.WriteString("  storage:\n")
		_, _ = fmt.Fprintf(&b, "    storeRef: %s\n", storeRef)
		b.WriteString("    deletionPolicy: Retain\n")
	}
	if hasSecretsStore {
		b.WriteString("  # env:\n")
		b.WriteString("  #   secretsStoreRefs:\n")
		b.WriteString("  #     - name: app-secrets\n")
	}
	// Always omit spec.runtime.replicas unless --replicas was explicitly passed,
	// avoiding SSA ownership conflicts with HPA / kubectl scale (/scale subresource).
	if replicas != nil {
		b.WriteString("  runtime:\n")
		_, _ = fmt.Fprintf(&b, "    replicas: %d\n", *replicas)
	}
	return b.String()
}

func renderStarterWorkflowYAML(registry string, hasBuildScript bool) string {
	buildCmd := "npx esbuild src/index.ts --bundle --format=esm --outfile=dist/index.js && cp wrangler.json dist/"
	if hasBuildScript {
		buildCmd = "npm ci && npm run build"
	}
	return fmt.Sprintf(`name: Release Worker Bundle
on:
  push:
    branches: [main]
jobs:
  release:
    if: "!contains(github.event.head_commit.message, '[pin]')"
    permissions:
      contents: write
      packages: write
    uses: %s
    with:
      image: %s
      build: %s
      manifest: deploy/worker.yaml
`, releaseOCIWorkflowRef, registry, buildCmd)
}

func ensureSubdirNoSymlink(root *os.Root, rel string) error {
	info, err := root.Lstat(rel)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: rel + " exists and is not a regular directory"}
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to inspect " + rel}
	}
	if err := root.Mkdir(rel, 0o755); err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to create " + rel}
	}
	return nil
}
