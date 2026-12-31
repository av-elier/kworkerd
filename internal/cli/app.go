package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/av-elier/kworkerd/internal/stager"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// Version is set via -ldflags "-X github.com/av-elier/kworkerd/internal/cli.Version=..."
// during release/distribution builds.
var Version = "dev"

// Dependencies holds injectable external dependencies for unit testing CLI commands.
type Dependencies struct {
	KubeClientFactory func(KubeFlags) (*KubeClients, error)
	CmdRunner         CmdRunner
	LogOpener         LogOpener
	Now               func() time.Time
}

// Run executes the kworkerd CLI with args (including argv[0]). Returns the
// process exit code (0, 1, 2, 10, 11, or 12).
func Run(args []string, stdout, stderr io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return RunWithDeps(ctx, args, stdout, stderr, Dependencies{})
}

// RunWithDeps executes the CLI with injectable context and client factories.
func RunWithDeps(ctx context.Context, args []string, stdout, stderr io.Writer, deps Dependencies) int {
	prog := programName(args)
	rest := []string{}
	if len(args) > 1 {
		rest = args[1:]
	}
	if len(rest) == 0 {
		printRootUsage(stderr, prog)
		return stagercontract.ExitUsage
	}
	if deps.KubeClientFactory == nil {
		deps.KubeClientFactory = NewKubeClients
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}

	switch rest[0] {
	case "init":
		return cmdInit(rest[1:], prog, stdout, stderr)
	case "check":
		return cmdCheck(ctx, rest[1:], prog, stdout, stderr)
	case "deploy":
		return cmdDeploy(ctx, rest[1:], prog, stdout, stderr, deps)
	case "status":
		return cmdStatus(ctx, rest[1:], prog, stdout, stderr, deps)
	case "tail":
		return cmdTail(ctx, rest[1:], prog, stdout, stderr, deps)
	case "version":
		_, _ = fmt.Fprintf(stdout, "kworkerd %s (stager contract %d)\n", Version, stagercontract.ContractVersion)
		return stagercontract.ExitOK
	case "help", "-h", "--help":
		printRootUsage(stdout, prog)
		return stagercontract.ExitOK
	default:
		_, _ = fmt.Fprintf(stderr, "%s: unknown subcommand %q\n", prog, rest[0])
		printRootUsage(stderr, prog)
		return stagercontract.ExitUsage
	}
}

func programName(args []string) string {
	if len(args) == 0 || args[0] == "" {
		return "kworkerd"
	}
	base := strings.TrimSuffix(filepath.Base(args[0]), ".exe")
	if base == "kubectl-kworkerd" {
		return "kubectl kworkerd"
	}
	return "kworkerd"
}

func printRootUsage(w io.Writer, prog string) {
	_, _ = fmt.Fprintf(w, `usage: %s <command> [flags]

Commands:
  init      Generate starter deploy/worker.yaml (and optional Containerfile / CI workflow)
  check     Validate wrangler.toml/json/jsonc (+ --env) against stager rules offline
  deploy    Build, verify, push pure-Go FROM scratch OCI bundle, pin YAML or SSA-apply
  status    Show Worker status, Conditions, and status.url (when present)
  tail      Stream workerd logs, failed stage logs, Events, and status transitions
  version   Print CLI version and stager contract version

Plugin note: when invoked as "kubectl kworkerd", place kubectl global flags
(-n/--namespace, --kubeconfig, --context, -s/--server, --token, ...) AFTER the
plugin name.
`, prog)
}

func bindKubeFlags(fs *flag.FlagSet, kf *KubeFlags) {
	fs.StringVar(&kf.Kubeconfig, "kubeconfig", "", "path to kubeconfig")
	fs.StringVar(&kf.Context, "context", "", "kubeconfig context name")
	fs.StringVar(&kf.Namespace, "namespace", "", "Kubernetes namespace")
	fs.StringVar(&kf.Namespace, "n", "", "Kubernetes namespace (shorthand)")
	fs.StringVar(&kf.Server, "server", "", "Kubernetes API server URL")
	fs.StringVar(&kf.Server, "s", "", "Kubernetes API server URL (shorthand)")
	fs.StringVar(&kf.Token, "token", "", "bearer token for API server authentication")
	fs.StringVar(&kf.User, "user", "", "kubeconfig user override")
	fs.StringVar(&kf.Cluster, "cluster", "", "kubeconfig cluster override")
	fs.StringVar(&kf.Impersonate, "as", "", "username to impersonate")
	fs.StringVar(&kf.CertificateAuthority, "certificate-authority", "", "CA file for API server")
	fs.BoolVar(&kf.InsecureSkipTLSVerify, "insecure-skip-tls-verify", false, "skip API server TLS verification")
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	// Discard default flag error output so sensitive values (e.g. --token) are
	// never echoed verbatim on stderr.
	fs.SetOutput(io.Discard)
	return fs
}

func printErr(stderr io.Writer, prog string, err error) int {
	var se *stagercontract.StagerError
	if errors.As(err, &se) {
		_, _ = fmt.Fprintf(stderr, "%s: %s\n", prog, se.Msg)
		return se.Code
	}
	_, _ = fmt.Fprintf(stderr, "%s: %s\n", prog, err.Error())
	return stagercontract.ExitFailed
}

func flagSetMap(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

func cmdInit(args []string, prog string, stdout, stderr io.Writer) int {
	fs := newFlagSet("init")
	var opts InitOptions
	var replicas int
	fs.StringVar(&opts.Dir, "dir", ".", "project directory")
	fs.StringVar(&opts.Name, "name", "", "Worker metadata.name")
	fs.StringVar(&opts.Namespace, "namespace", "default", "Worker namespace")
	fs.StringVar(&opts.Namespace, "n", "default", "Worker namespace (shorthand)")
	fs.StringVar(&opts.StoreRef, "store-ref", "", "optional ClusterStore name")
	fs.StringVar(&opts.Registry, "registry", "", "optional OCI repository (e.g. ghcr.io/org/app)")
	fs.IntVar(&replicas, "replicas", -1, "explicit spec.runtime.replicas (omitted by default for HPA safety)")
	fs.BoolVar(&opts.Inline, "inline", false, "generate inline single-file JS Worker")
	fs.BoolVar(&opts.Containerfile, "containerfile", false, "generate FROM scratch Containerfile")
	fs.BoolVar(&opts.Workflow, "workflow", false, "generate pinned GitHub Actions workflow")
	fs.BoolVar(&opts.Force, "force", false, "overwrite existing files")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintf(stderr, "usage: %s init [--dir=.] [--name=<name>] [-n <ns>] [--store-ref=<store>] [--registry=<repo>] [--replicas=<n>] [--inline] [--containerfile] [--workflow] [--force]\n", prog)
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintf(stderr, "%s: invalid init flags\n", prog)
		return stagercontract.ExitUsage
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "%s: unexpected positional arguments\n", prog)
		return stagercontract.ExitUsage
	}
	if flagSetMap(fs)["replicas"] {
		if replicas < 0 || replicas > 1000 {
			_, _ = fmt.Fprintf(stderr, "%s: --replicas must be between 0 and 1000\n", prog)
			return stagercontract.ExitUsage
		}
		r32 := int32(replicas) // #nosec G115 -- bounds checked 0..1000 above.
		opts.Replicas = &r32
	}
	res, err := RunInit(opts)
	if err != nil {
		return printErr(stderr, prog, err)
	}
	for _, f := range res.Written {
		_, _ = fmt.Fprintf(stdout, "created %s\n", f)
	}
	for _, h := range res.Hints {
		_, _ = fmt.Fprintf(stdout, "note: %s\n", h)
	}
	_, _ = fmt.Fprintf(stdout, "next: %s check && %s deploy --registry <host>/<repo>\n", prog, prog)
	return stagercontract.ExitOK
}

func cmdCheck(ctx context.Context, args []string, prog string, stdout, stderr io.Writer) int {
	fs := newFlagSet("check")
	var dir, configPath, envName, workerName, bundleDir string
	var inline, strict, asJSON bool
	var sizeLimit int64

	fs.StringVar(&dir, "dir", ".", "project directory")
	fs.StringVar(&configPath, "config", "", "explicit path to wrangler.toml/json/jsonc")
	fs.StringVar(&envName, "env", "", "Wrangler environment name to resolve")
	fs.StringVar(&workerName, "worker-name", "", "override Worker metadata.name")
	fs.BoolVar(&inline, "inline", false, "validate with inline Worker semantics")
	fs.Int64Var(&sizeLimit, "app-dir-size-limit", defaultAppDirSizeLimit, "maximum cumulative bundle bytes")
	fs.StringVar(&bundleDir, "bundle-dir", "", "optional built bundle directory to verify via stager.CheckBundle")
	fs.BoolVar(&strict, "strict", false, "escalate build/CLI-only and deploy-only key warnings to errors (exit 10)")
	fs.BoolVar(&asJSON, "json", false, "emit structured JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintf(stderr, "usage: %s check [--dir=.] [--config=<path>] [--env=<name>] [--worker-name=<name>] [--inline] [--bundle-dir=<dir>] [--app-dir-size-limit=<bytes>] [--strict] [--json]\n", prog)
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintf(stderr, "%s: invalid check flags\n", prog)
		return stagercontract.ExitUsage
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "%s: unexpected positional arguments\n", prog)
		return stagercontract.ExitUsage
	}
	if sizeLimit <= 0 || sizeLimit > stagercontract.MaxAppDirSizeLimit {
		_, _ = fmt.Fprintf(stderr, "%s: --app-dir-size-limit out of allowed range\n", prog)
		return stagercontract.ExitUsage
	}

	lc, err := LoadWranglerConfig(dir, configPath, envName, workerName)
	if err != nil {
		return printErr(stderr, prog, err)
	}
	out := EvaluateConfig(lc, inline, strict, false)

	// Optional bundle directory verification using stager.CheckBundle.
	if bundleDir != "" && out.OK {
		bres, bErr := stager.CheckBundle(ctx, stager.CheckOptions{
			Dir:             bundleDir,
			WorkerName:      out.WorkerName,
			Inline:          inline,
			AppDirSizeLimit: sizeLimit,
		})
		if bErr != nil {
			out.OK = false
			code := stagercontract.ExitCodeOf(bErr)
			out.Errors = append(out.Errors, stager.ConfigFinding{
				Severity: "error",
				Code:     code,
				Message:  bErr.Error(),
			})
			out.exitCode = code
		} else {
			out.BundleChecked = true
			out.Files = bres.Files
			out.Bytes = bres.Bytes
		}
	}

	if asJSON {
		b, _ := json.MarshalIndent(out, "", "  ")
		_, _ = fmt.Fprintf(stdout, "%s\n", b)
	} else {
		for _, w := range out.Warnings {
			_, _ = fmt.Fprintf(stderr, "WARN: %s\n", w.Message)
			if w.Hint != "" {
				_, _ = fmt.Fprintf(stderr, "  hint: %s\n", w.Hint)
			}
		}
		for _, e := range out.Errors {
			_, _ = fmt.Fprintf(stderr, "ERROR: %s\n", e.Message)
			if e.Hint != "" {
				_, _ = fmt.Fprintf(stderr, "  hint: %s\n", e.Hint)
			}
		}
		if out.OK {
			_, _ = fmt.Fprintf(stdout, "ok worker=%s compatibility_date=%s warnings=%d", out.WorkerName, out.CompatibilityDate, len(out.Warnings))
			if out.BundleChecked {
				_, _ = fmt.Fprintf(stdout, " files=%d bytes=%d", out.Files, out.Bytes)
			}
			_, _ = fmt.Fprintln(stdout)
		}
	}
	if !out.OK {
		return out.exitCode
	}
	return stagercontract.ExitOK
}

type deployJSONOutput struct {
	Mode                string   `json:"mode"`
	WorkerName          string   `json:"workerName"`
	Namespace           string   `json:"namespace,omitempty"`
	Digest              string   `json:"digest,omitempty"`
	Reference           string   `json:"reference,omitempty"`
	PushedReference     string   `json:"pushedReference,omitempty"`
	ManifestPath        string   `json:"manifestPath,omitempty"`
	StrippedKeys        []string `json:"strippedKeys,omitempty"`
	ExcludedSecretFiles []string `json:"excludedSecretFiles,omitempty"`
	Phase               string   `json:"phase,omitempty"`
	Ready               string   `json:"ready,omitempty"`
	URL                 string   `json:"url,omitempty"`
	PortForwardURL      string   `json:"portForwardUrl,omitempty"`
}

func cmdDeploy(ctx context.Context, args []string, prog string, stdout, stderr io.Writer, deps Dependencies) int {
	fs := newFlagSet("deploy")
	var (
		dir, configPath, envName, workerName, distDir, buildCmd string
		autoBuild, skipBuild                                    bool
		sizeLimit                                               int64
		registryRepo, pinRegistry, tag, caFile, bearerRealms    string
		plainHTTP, allowInsecureHTTPCreds                       bool
		noCredHelpers                                           bool
		dockerConfigPath                                        string
		dryRun, diff, noWrite                                   bool
		manifestPath                                            string
		apply, forceConflicts, inline                           bool
		storeRef                                                string
		replicas                                                int
		waitReady                                               bool
		timeout                                                 time.Duration
		pfEnable                                                bool
		pfPort                                                  int
		asJSON                                                  bool
		kf                                                      KubeFlags
	)

	fs.StringVar(&dir, "dir", ".", "project directory")
	fs.StringVar(&configPath, "config", "", "explicit path to wrangler.toml/json/jsonc")
	fs.StringVar(&envName, "env", "", "Wrangler environment name")
	fs.StringVar(&workerName, "worker-name", "", "override Worker metadata.name")
	fs.StringVar(&distDir, "dist-dir", "", "pre-built bundle directory")
	fs.StringVar(&buildCmd, "build-cmd", "", "explicit build command to execute locally")
	fs.BoolVar(&autoBuild, "auto-build", false, "opt-in to local ./node_modules/.bin/esbuild or package.json scripts.build")
	fs.BoolVar(&skipBuild, "skip-build", false, "skip build and stage project directory as-is")
	fs.Int64Var(&sizeLimit, "app-dir-size-limit", defaultAppDirSizeLimit, "maximum cumulative bundle bytes")
	fs.StringVar(&registryRepo, "registry", "", "target OCI repository (<host>/<repo>, no tag/digest)")
	fs.StringVar(&pinRegistry, "pin-registry", "", "optional registry authority written into pinned @sha256: reference")
	fs.StringVar(&tag, "tag", "", "optional tag also pushed alongside digest")
	fs.StringVar(&caFile, "ca-file", "", "custom PEM CA bundle file for registry TLS (max 1 MiB)")
	fs.StringVar(&bearerRealms, "allowed-bearer-realms", "", "comma-separated allowlist of cross-origin Bearer realms")
	fs.BoolVar(&plainHTTP, "plain-http", false, "allow plain HTTP registry (local dev only)")
	fs.BoolVar(&allowInsecureHTTPCreds, "allow-insecure-http-creds", false, "allow sending credentials over non-loopback --plain-http")
	fs.StringVar(&dockerConfigPath, "docker-config", "", "explicit Docker/Podman config JSON path")
	fs.BoolVar(&noCredHelpers, "no-credential-helpers", false, "disable docker-credential-* helper execution")
	fs.BoolVar(&dryRun, "dry-run", false, "validate/build/compute digest (or server dry-run with --apply) without mutating")
	fs.StringVar(&manifestPath, "manifest", "", "Worker YAML manifest to pin byte-surgically (default deploy/worker.yaml when present)")
	fs.BoolVar(&diff, "diff", false, "print line diff for manifest update")
	fs.BoolVar(&noWrite, "no-write", false, "do not write updated manifest to disk")
	fs.BoolVar(&apply, "apply", false, "Server-Side Apply Worker CR via kubeconfig (fieldManager=kworkerd-cli)")
	fs.BoolVar(&forceConflicts, "force-conflicts", false, "force ownership on SSA field conflicts")
	fs.BoolVar(&inline, "inline", false, "deploy single-file ESM JS inline without an OCI registry")
	fs.StringVar(&storeRef, "store-ref", "", "optional ClusterStore name on create")
	fs.IntVar(&replicas, "replicas", -1, "explicit replica count (uses /scale on existing Workers)")
	fs.BoolVar(&waitReady, "wait", false, "wait for Worker to become Ready (requires --apply)")
	fs.DurationVar(&timeout, "timeout", 3*time.Minute, "wait timeout")
	fs.BoolVar(&pfEnable, "port-forward", false, "open loopback-only 127.0.0.1 tunnel to :8787 (requires --apply)")
	fs.IntVar(&pfPort, "port-forward-port", 8787, "local port for --port-forward (0 for ephemeral)")
	fs.BoolVar(&asJSON, "json", false, "emit structured JSON output")
	bindKubeFlags(fs, &kf)

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintf(stderr, "usage: %s deploy [--dir=.] [--env=<name>] [--registry=<host>/<repo>] [--pin-registry=<host>] [--manifest=<path>] [--apply] [--inline] [--wait] [--port-forward] [--dry-run] [--json]\n", prog)
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintf(stderr, "%s: invalid deploy flags\n", prog)
		return stagercontract.ExitUsage
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "%s: unexpected positional arguments\n", prog)
		return stagercontract.ExitUsage
	}
	set := flagSetMap(fs)
	if err := validateDeployFlagMatrix(set, inline, apply, noWrite, dryRun, waitReady, pfEnable, diff, asJSON, manifestPath, autoBuild, skipBuild, buildCmd, distDir, plainHTTP, allowInsecureHTTPCreds, sizeLimit, replicas); err != nil {
		return printErr(stderr, prog, err)
	}

	var replicasPtr *int32
	if set["replicas"] {
		r32 := int32(replicas) // #nosec G115 -- validated 0..1000 in validateDeployFlagMatrix.
		replicasPtr = &r32
	}

	// Default manifest path in GitOps mode when not explicitly skipped.
	if manifestPath == "" && !apply && !inline && !noWrite {
		candidate := filepath.Join(filepath.Clean(dir), "deploy", "worker.yaml")
		if CheckFileExistsRegular(candidate) {
			manifestPath = candidate
		}
	}
	if diff && manifestPath == "" {
		return printErr(stderr, prog, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--diff requires --manifest or an existing deploy/worker.yaml"})
	}

	lc, err := LoadWranglerConfig(dir, configPath, envName, workerName)
	if err != nil {
		return printErr(stderr, prog, err)
	}
	eval := EvaluateConfig(lc, inline, false, true)
	if !asJSON {
		for _, w := range eval.Warnings {
			_, _ = fmt.Fprintf(stderr, "WARN: %s\n", w.Message)
		}
	}
	if !eval.OK {
		for _, e := range eval.Errors {
			_, _ = fmt.Fprintf(stderr, "ERROR: %s\n", e.Message)
		}
		return eval.exitCode
	}

	out := deployJSONOutput{
		WorkerName:   eval.WorkerName,
		Namespace:    kf.Namespace,
		StrippedKeys: eval.strippedKeys,
		ManifestPath: manifestPath,
	}

	var inlineCode, inlineWrangler string
	var baseManifest *unstructured.Unstructured
	var rawManifestBefore []byte
	if manifestPath != "" {
		manifestPresent := true
		if inline {
			// Reject existing symlinks/non-regular files even in --inline --dry-run --diff.
			if info, err := os.Lstat(filepath.Clean(manifestPath)); err != nil {
				if !os.IsNotExist(err) {
					return printErr(stderr, prog, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to stat manifest path"})
				}
				manifestPresent = false
			} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return printErr(stderr, prog, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "manifest path must be a regular non-symlink file"})
			}
		}
		if manifestPresent {
			// Fail fast on unreadable or invalid manifest BEFORE pushing any OCI artifact.
			cleanPath := filepath.Clean(manifestPath)
			pDir, pBase := filepath.Split(cleanPath)
			if pDir == "" {
				pDir = "."
			}
			mRoot, err := openCleanDirRoot(pDir, "manifest directory")
			if err != nil {
				return printErr(stderr, prog, err)
			}
			rawBytes, rErr := readRegularFileBounded(mRoot, pBase, maxWranglerFileBytes, pBase)
			_ = mRoot.Close()
			if rErr != nil {
				return printErr(stderr, prog, rErr)
			}
			rawManifestBefore = rawBytes
			bm, err := loadWorkerUnstructuredBytes(rawBytes, workerName, eval.WorkerName)
			if err != nil {
				return printErr(stderr, prog, err)
			}
			baseManifest = bm
			if envName != "" && workerName == "" && bm.GetName() != "" && bm.GetName() != eval.WorkerName {
				return printErr(stderr, prog, &stagercontract.StagerError{
					Code: stagercontract.ExitUsage,
					Msg:  fmt.Sprintf("manifest metadata.name %q does not match resolved --env name %q; pass --worker-name to override", bm.GetName(), eval.WorkerName),
				})
			}
			if workerName == "" && bm.GetName() != "" {
				out.WorkerName = bm.GetName()
				eval.WorkerName = bm.GetName()
			}
			if kf.Namespace == "" && bm.GetNamespace() != "" {
				kf.Namespace = bm.GetNamespace()
				out.Namespace = bm.GetNamespace()
			}
		}
	}

	if inline {
		out.Mode = "inline"
		codePath, err := resolveInlineEntry(lc.BaseDir, eval.resolvedMap)
		if err != nil {
			return printErr(stderr, prog, err)
		}
		parent, base := filepath.Split(codePath)
		if parent == "" {
			parent = "."
		}
		root, err := openCleanDirRoot(parent, "inline source directory")
		if err != nil {
			return printErr(stderr, prog, err)
		}
		rawCode, rErr := readRegularFileBounded(root, base, maxInlineCodeBytes, base)
		_ = root.Close()
		if rErr != nil {
			return printErr(stderr, prog, rErr)
		}
		inlineCode = string(rawCode)
		if len(eval.normalizedJSON) > maxInlineWranglerBytes {
			return printErr(stderr, prog, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "normalized inline wrangler.json exceeds 16384 UTF-8 bytes"})
		}
		inlineWrangler = string(eval.normalizedJSON)
		if manifestPath != "" && !apply {
			ns := kf.Namespace
			if ns == "" {
				ns = "default"
			}
			rendered := renderInlineWorkerYAML(out.WorkerName, ns, storeRef, replicasPtr, inlineCode, inlineWrangler)
			if diff && !asJSON {
				_, _ = io.WriteString(stdout, FormatUnifiedLineDiff(manifestPath, rawManifestBefore, []byte(rendered)))
			}
			if !dryRun && !noWrite {
				if err := writeManifestFile(manifestPath, []byte(rendered)); err != nil {
					return printErr(stderr, prog, err)
				}
			}
		}
		if dryRun && !apply {
			out.Mode = "dry-run"
			return emitDeployOutput(stdout, asJSON, out)
		}
	} else {
		// OCI mode: prepare, validate via CheckBundle, build deterministic artifact, optionally push.
		if !dryRun && registryRepo == "" {
			return printErr(stderr, prog, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--registry <host>/<repo> is required in OCI mode (or pass --inline / --dry-run)"})
		}
		pb, err := PrepareBundle(ctx, BuildOptions{
			ProjectDir:      lc.BaseDir,
			DistDir:         distDir,
			BuildCmd:        buildCmd,
			AutoBuild:       autoBuild,
			SkipBuild:       skipBuild,
			AppDirSizeLimit: sizeLimit,
			WorkerName:      eval.WorkerName,
			NormalizedCfg:   eval.normalizedJSON,
			ResolvedMap:     eval.resolvedMap,
			RawConfigMap:    lc.RawMap,
			Runner:          deps.CmdRunner,
		})
		if err != nil {
			return printErr(stderr, prog, err)
		}
		defer pb.Cleanup()
		out.ExcludedSecretFiles = pb.ExcludedSecretFiles
		if !asJSON {
			for _, sf := range pb.ExcludedSecretFiles {
				_, _ = fmt.Fprintf(stderr, "WARN: excluded potential local secret file from bundle: %s\n", sf)
			}
			for _, w := range pb.Warnings {
				_, _ = fmt.Fprintf(stderr, "WARN: %s\n", w)
			}
		}

		art, err := BuildDeterministicOCIArtifact(pb.Dir, sizeLimit)
		if err != nil {
			return printErr(stderr, prog, err)
		}
		out.Digest = string(art.ManifestDesc.Digest)

		if dryRun {
			out.Mode = "dry-run"
			if registryRepo != "" {
				pinned, err := ComputePinnedReference(registryRepo, pinRegistry, out.Digest)
				if err != nil {
					return printErr(stderr, prog, err)
				}
				out.Reference = pinned
			}
			// Dry-run falls through to print read-only diff (never writes manifest) before returning.
		} else {
			pushRes, err := PushOCIArtifact(ctx, art, PushOptions{
				RegistryRepo:           registryRepo,
				PinRegistry:            pinRegistry,
				Tag:                    tag,
				CAFile:                 caFile,
				AllowedBearerRealms:    bearerRealms,
				PlainHTTP:              plainHTTP,
				AllowInsecureHTTPCreds: allowInsecureHTTPCreds,
				DockerConfigPath:       dockerConfigPath,
				NoCredentialHelpers:    noCredHelpers,
				WarningSink:            stderr,
			})
			if err != nil {
				return printErr(stderr, prog, err)
			}
			out.Digest = pushRes.Digest
			out.PushedReference = pushRes.PushedReference
			out.Reference = pushRes.PinnedReference
			out.Mode = "gitops"
		}

		// Byte-surgical manifest pin (also prints read-only diff under --dry-run --diff).
		if manifestPath != "" && out.Reference != "" {
			pinRes, err := PinManifestReference(rawManifestBefore, eval.WorkerName, out.Reference)
			if err != nil {
				return printErr(stderr, prog, err)
			}
			if diff && pinRes.Changed && !asJSON {
				_, _ = io.WriteString(stdout, FormatUnifiedLineDiff(manifestPath, rawManifestBefore, pinRes.UpdatedBody))
			}
			if !dryRun && !noWrite && pinRes.Changed {
				if err := writeManifestFile(manifestPath, pinRes.UpdatedBody); err != nil {
					return printErr(stderr, prog, err)
				}
			}
		}
	}

	if !apply {
		return emitDeployOutput(stdout, asJSON, out)
	}

	kc, err := deps.KubeClientFactory(kf)
	if err != nil {
		return printErr(stderr, prog, err)
	}
	out.Namespace = kc.Namespace
	if !inline && !dryRun {
		out.Mode = "apply"
	}

	warnSink := stderr
	if asJSON {
		warnSink = io.Discard
	}
	applyRes, err := ApplyWorkerSSA(ctx, kc, ApplyWorkerOptions{
		Namespace:      kc.Namespace,
		WorkerName:     out.WorkerName,
		OCIReference:   out.Reference,
		InlineCode:     inlineCode,
		InlineWrangler: inlineWrangler,
		StoreRef:       storeRef,
		Replicas:       replicasPtr,
		ForceConflicts: forceConflicts,
		DryRun:         dryRun,
		BaseManifest:   baseManifest,
		WarningSink:    warnSink,
	})
	if err != nil {
		return printErr(stderr, prog, err)
	}
	out.Phase = applyRes.Phase
	out.Ready = applyRes.Ready
	out.URL = applyRes.URL

	if waitReady && !dryRun {
		progress := stdout
		if asJSON {
			progress = io.Discard
		}
		waitRes, err := WaitForWorker(ctx, kc, WaitOptions{
			Namespace: kc.Namespace,
			Name:      out.WorkerName,
			Timeout:   timeout,
			Out:       progress,
			Now:       deps.Now,
		})
		out.Phase = waitRes.Phase
		out.Ready = waitRes.Ready
		out.URL = waitRes.URL
		if err != nil {
			_ = emitDeployOutput(stdout, asJSON, out)
			return printErr(stderr, prog, err)
		}
	}

	if pfEnable && !dryRun {
		var readyURL string
		pfOut := stdout
		if asJSON {
			pfOut = io.Discard
		}
		if err := RunPortForwardLoop(ctx, kc, kc.Namespace, out.WorkerName, pfPort, pfOut, stderr, func(u string) {
			readyURL = u
		}); err != nil {
			return printErr(stderr, prog, err)
		}
		out.PortForwardURL = readyURL
	}

	return emitDeployOutput(stdout, asJSON, out)
}

func validateDeployFlagMatrix(set map[string]bool, inline, apply, noWrite, dryRun, waitReady, pfEnable, diff, asJSON bool, manifestPath string, autoBuild, skipBuild bool, buildCmd, distDir string, plainHTTP, allowInsecureHTTPCreds bool, sizeLimit int64, replicas int) error {
	if sizeLimit <= 0 || sizeLimit > stagercontract.MaxAppDirSizeLimit {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--app-dir-size-limit out of allowed range"}
	}
	if set["replicas"] && (replicas < 0 || replicas > 1000) {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--replicas must be between 0 and 1000"}
	}
	if pfEnable && asJSON {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--port-forward (blocking tunnel) cannot be combined with --json"}
	}
	if inline {
		for _, bad := range []string{"registry", "pin-registry", "tag", "dist-dir", "build-cmd", "auto-build", "ca-file", "allowed-bearer-realms", "plain-http", "allow-insecure-http-creds", "docker-config", "no-credential-helpers"} {
			if set[bad] {
				return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: fmt.Sprintf("--inline cannot be combined with --%s", bad)}
			}
		}
		if !apply && manifestPath == "" && !dryRun {
			return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--inline requires --apply, --manifest, or --dry-run"}
		}
		if diff && manifestPath == "" {
			return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--diff with --inline requires --manifest"}
		}
	}
	buildModes := 0
	if buildCmd != "" {
		buildModes++
	}
	if autoBuild {
		buildModes++
	}
	if distDir != "" {
		buildModes++
	}
	if skipBuild {
		buildModes++
	}
	if buildModes > 1 {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--build-cmd, --auto-build, --dist-dir, and --skip-build are mutually exclusive"}
	}
	if apply && noWrite {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--apply cannot be combined with --no-write"}
	}
	if (waitReady || pfEnable) && !apply {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--wait and --port-forward require --apply"}
	}
	if (waitReady || pfEnable) && dryRun {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--wait and --port-forward cannot be combined with --dry-run"}
	}
	if allowInsecureHTTPCreds && !plainHTTP {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--allow-insecure-http-creds requires --plain-http"}
	}
	return nil
}

func resolveInlineEntry(baseDir string, cfg map[string]any) (string, error) {
	mainStr, _ := cfg["main"].(string)
	if mainStr == "" {
		mainStr = "index.js"
	}
	candidate := filepath.Join(baseDir, filepath.FromSlash(mainStr))
	if CheckFileExistsRegular(candidate) {
		return candidate, nil
	}
	if fallback := filepath.Join(baseDir, "index.js"); CheckFileExistsRegular(fallback) {
		return fallback, nil
	}
	return "", &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "inline entrypoint file is missing"}
}

func loadWorkerUnstructuredBytes(raw []byte, explicitName, fallbackName string) (*unstructured.Unstructured, error) {
	docs, err := parseAllYAMLDocs(raw)
	if err != nil {
		return nil, err
	}
	var allWorkers []*yaml.Node
	var exactMatches []*yaml.Node
	for _, d := range docs {
		if d.Kind != yaml.DocumentNode || len(d.Content) == 0 {
			continue
		}
		root := d.Content[0]
		if root.Kind != yaml.MappingNode {
			continue
		}
		if !strings.HasPrefix(scalarValueAt(root, "apiVersion"), "kworkerd.io/") || scalarValueAt(root, "kind") != "Worker" {
			continue
		}
		docName := scalarValueAt(root, "metadata", "name")
		if explicitName != "" && docName != explicitName {
			continue
		}
		allWorkers = append(allWorkers, root)
		if fallbackName != "" && docName == fallbackName {
			exactMatches = append(exactMatches, root)
		}
	}
	matches := allWorkers
	if explicitName == "" && len(exactMatches) > 0 {
		matches = exactMatches
	}
	if len(matches) == 0 {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "no matching kworkerd Worker document found in manifest"}
	}
	if len(matches) > 1 {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "manifest contains multiple Worker documents; pass --worker-name to select one"}
	}
	var m map[string]any
	if err := matches[0].Decode(&m); err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "manifest Worker document is invalid YAML"}
	}
	return &unstructured.Unstructured{Object: m}, nil
}

func renderInlineWorkerYAML(name, namespace, storeRef string, replicas *int32, code, wranglerJSON string) string {
	obj := map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"spec": map[string]any{
			"source": map[string]any{
				"inline": map[string]any{
					"code":         code,
					"wranglerJson": wranglerJSON,
				},
			},
		},
	}
	if storeRef != "" {
		_ = unstructured.SetNestedField(obj, storeRef, "spec", "storage", "storeRef")
	}
	if replicas != nil {
		_ = unstructured.SetNestedField(obj, int64(*replicas), "spec", "runtime", "replicas")
	}
	b, _ := yaml.Marshal(obj)
	return string(b)
}

func emitDeployOutput(stdout io.Writer, asJSON bool, out deployJSONOutput) int {
	if asJSON {
		b, _ := json.MarshalIndent(out, "", "  ")
		_, _ = fmt.Fprintf(stdout, "%s\n", b)
		return stagercontract.ExitOK
	}
	_, _ = fmt.Fprintf(stdout, "mode=%s worker=%s", out.Mode, out.WorkerName)
	if out.Reference != "" {
		_, _ = fmt.Fprintf(stdout, " reference=%s", out.Reference)
	} else if out.Digest != "" {
		_, _ = fmt.Fprintf(stdout, " digest=%s", out.Digest)
	}
	if out.Phase != "" {
		_, _ = fmt.Fprintf(stdout, " phase=%s ready=%s", out.Phase, orDash(out.Ready))
	}
	if out.URL != "" {
		_, _ = fmt.Fprintf(stdout, " url=%s", out.URL)
	}
	_, _ = fmt.Fprintln(stdout)
	return stagercontract.ExitOK
}

// reorderFlagsBeforeArgs moves flags (and their values) ahead of positional
// arguments while honoring the "--" terminator, so users can naturally write
// `kworkerd status demo --json` or `kworkerd tail demo --follow=false --json`.
func reorderFlagsBeforeArgs(fs *flag.FlagSet, args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			positional = append(positional, a)
			continue
		}
		flags = append(flags, a)
		if strings.ContainsRune(a, '=') {
			continue
		}
		name := strings.TrimLeft(a, "-")
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, positional...)
}

func cmdStatus(ctx context.Context, args []string, prog string, stdout, stderr io.Writer, deps Dependencies) int {
	fs := newFlagSet("status")
	var allNS, asJSON bool
	var kf KubeFlags
	fs.BoolVar(&allNS, "all-namespaces", false, "list Workers across all namespaces")
	fs.BoolVar(&allNS, "A", false, "list Workers across all namespaces (shorthand)")
	fs.BoolVar(&asJSON, "json", false, "emit structured JSON output")
	bindKubeFlags(fs, &kf)

	if err := fs.Parse(reorderFlagsBeforeArgs(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintf(stderr, "usage: %s status [worker-name] [-n <ns>] [-A] [--json]\n", prog)
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintf(stderr, "%s: invalid status flags\n", prog)
		return stagercontract.ExitUsage
	}
	if fs.NArg() > 1 {
		_, _ = fmt.Fprintf(stderr, "%s: status accepts at most one Worker name\n", prog)
		return stagercontract.ExitUsage
	}
	if allNS && fs.NArg() == 1 {
		_, _ = fmt.Fprintf(stderr, "%s: -A/--all-namespaces cannot be combined with a Worker name\n", prog)
		return stagercontract.ExitUsage
	}

	kc, err := deps.KubeClientFactory(kf)
	if err != nil {
		return printErr(stderr, prog, err)
	}
	if fs.NArg() == 1 {
		name := fs.Arg(0)
		u, err := kc.Dynamic.Resource(workerGVR).Namespace(kc.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return printErr(stderr, prog, err)
		}
		sum := SummarizeWorker(u, deps.Now())
		if asJSON {
			b, _ := json.MarshalIndent(sum, "", "  ")
			_, _ = fmt.Fprintf(stdout, "%s\n", b)
			return stagercontract.ExitOK
		}
		_, _ = fmt.Fprintf(stdout, "NAME:      %s/%s\n", sum.Namespace, sum.Name)
		_, _ = fmt.Fprintf(stdout, "PHASE:     %s (Ready=%s)\n", orDash(sum.Phase), orDash(sum.Ready))
		_, _ = fmt.Fprintf(stdout, "REPLICAS:  %d/%d (current=%d)\n", sum.ReadyReplicas, sum.DesiredReplicas, sum.Replicas)
		_, _ = fmt.Fprintf(stdout, "SOURCE:    %s\n", sum.Source)
		if sum.URL != "" {
			_, _ = fmt.Fprintf(stdout, "URL:       %s\n", sum.URL)
		}
		if sum.StoreName != "" {
			uidNote := "unpinned"
			if sum.StoreUID != "" {
				uidNote = sum.StoreUID
			}
			_, _ = fmt.Fprintf(stdout, "STORE:     %s (uid=%s)\n", sum.StoreName, uidNote)
		}
		if sum.BucketPrefix != "" {
			_, _ = fmt.Fprintf(stdout, "PREFIX:    %s\n", sum.BucketPrefix)
		}
		if sum.ServiceName != "" {
			_, _ = fmt.Fprintf(stdout, "SERVICE:   %s\n", sum.ServiceName)
		}
		if len(sum.Conditions) > 0 {
			_, _ = fmt.Fprintln(stdout, "CONDITIONS:")
			for _, c := range sum.Conditions {
				_, _ = fmt.Fprintf(stdout, "  %-16s %-8s %-24s %s\n", c.Type, c.Status, orDash(c.Reason), c.Message)
			}
		}
		return stagercontract.ExitOK
	}

	items, err := ListWorkerStatuses(ctx, kc, kc.Namespace, allNS, deps.Now())
	if err != nil {
		return printErr(stderr, prog, err)
	}
	if asJSON {
		b, _ := json.MarshalIndent(items, "", "  ")
		_, _ = fmt.Fprintf(stdout, "%s\n", b)
		return stagercontract.ExitOK
	}
	if len(items) == 0 {
		_, _ = fmt.Fprintln(stdout, "No Workers found.")
		return stagercontract.ExitOK
	}
	_, _ = fmt.Fprintf(stdout, "%-16s %-20s %-11s %-7s %-8s %-22s %-28s %s\n", "NAMESPACE", "NAME", "PHASE", "READY", "REPLICAS", "SOURCE", "URL", "AGE")
	for _, it := range items {
		_, _ = fmt.Fprintf(stdout, "%-16s %-20s %-11s %-7s %d/%-6d %-22s %-28s %s\n",
			it.Namespace, it.Name, orDash(it.Phase), orDash(it.Ready), it.ReadyReplicas, it.DesiredReplicas, it.Source, orDash(it.URL), it.Age)
	}
	return stagercontract.ExitOK
}

func cmdTail(ctx context.Context, args []string, prog string, stdout, stderr io.Writer, deps Dependencies) int {
	fs := newFlagSet("tail")
	var (
		follow    bool
		since     time.Duration
		tailLines int64
		events    bool
		stageLogs bool
		podFilter string
		asJSON    bool
		kf        KubeFlags
	)
	fs.BoolVar(&follow, "follow", true, "follow log and event streams")
	fs.BoolVar(&follow, "f", true, "follow log and event streams (shorthand)")
	fs.DurationVar(&since, "since", 5*time.Minute, "include logs newer than duration")
	fs.Int64Var(&tailLines, "tail-lines", 50, "number of trailing log lines per pod")
	fs.BoolVar(&events, "events", true, "include Kubernetes Events (events.k8s.io/v1 + core/v1)")
	fs.BoolVar(&stageLogs, "stage-logs", true, "dump failed initContainer/stage logs")
	fs.StringVar(&podFilter, "pod", "", "filter output to a single pod name")
	fs.BoolVar(&asJSON, "json", false, "emit NDJSON stream")
	bindKubeFlags(fs, &kf)

	if err := fs.Parse(reorderFlagsBeforeArgs(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintf(stderr, "usage: %s tail <worker-name> [-n <ns>] [-f] [--since=5m] [--tail-lines=50] [--events=true] [--stage-logs=true] [--pod=<pod>] [--json]\n", prog)
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintf(stderr, "%s: invalid tail flags\n", prog)
		return stagercontract.ExitUsage
	}
	if fs.NArg() != 1 {
		_, _ = fmt.Fprintf(stderr, "%s: tail requires exactly one Worker name\n", prog)
		return stagercontract.ExitUsage
	}

	kc, err := deps.KubeClientFactory(kf)
	if err != nil {
		return printErr(stderr, prog, err)
	}
	err = RunTail(ctx, kc, TailOptions{
		Namespace:  kc.Namespace,
		WorkerName: fs.Arg(0),
		Follow:     follow,
		Since:      since,
		TailLines:  tailLines,
		Events:     events,
		StageLogs:  stageLogs,
		PodFilter:  podFilter,
		JSON:       asJSON,
		Out:        stdout,
		ErrOut:     stderr,
		LogOpener:  deps.LogOpener,
		Now:        deps.Now,
	})
	if err != nil {
		return printErr(stderr, prog, err)
	}
	return stagercontract.ExitOK
}
