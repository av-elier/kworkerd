package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/av-elier/kworkerd/internal/stager"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	maxStageFiles = 10000
	maxStageDepth = 32
)

// CmdRunner executes a local build command (injected in unit tests).
type CmdRunner interface {
	Run(ctx context.Context, dir, name string, args []string) error
}

type execCmdRunner struct{}

func (execCmdRunner) Run(ctx context.Context, dir, name string, args []string) error {
	// #nosec G204 -- executes explicit user-supplied --build-cmd or opt-in --auto-build local tooling in the project directory.
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdout = io.Discard
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// BuildOptions configures bundle preparation into a clean temp staging directory.
type BuildOptions struct {
	ProjectDir      string
	DistDir         string
	BuildCmd        string
	AutoBuild       bool
	SkipBuild       bool
	AppDirSizeLimit int64
	WorkerName      string
	NormalizedCfg   []byte
	ResolvedMap     map[string]any
	RawConfigMap    map[string]any
	Runner          CmdRunner
}

// PreparedBundle describes the validated temporary bundle directory ready for
// deterministic OCI packaging. Caller must call Cleanup().
type PreparedBundle struct {
	Dir                 string
	Files               int
	Bytes               int64
	ExcludedSecretFiles []string
	Warnings            []string
}

// Cleanup removes the temporary bundle directory.
func (p *PreparedBundle) Cleanup() {
	if p != nil && p.Dir != "" {
		_ = os.RemoveAll(p.Dir)
	}
}

// isExcludedBundleEntry reports whether a relative directory or filename must
// be excluded from OCI bundles (best-effort protection against leaking local
// secrets, VCS state, and dependencies). Zero file contents are ever read.
func isExcludedBundleEntry(rel string) (excluded bool, isSecret bool) {
	parts := strings.Split(rel, "/")
	for i, seg := range parts {
		lower := strings.ToLower(seg)
		switch lower {
		case ".git", "node_modules":
			return true, false
		case ".ssh", ".aws":
			return true, true
		case fileTOML, fileJSONC, fileJSON:
			// wrangler config is replaced explicitly with canonical wrangler.json at root.
			if i == 0 && len(parts) == 1 {
				return true, false
			}
		}
		if i == len(parts)-1 {
			if lower == ".env" || strings.HasPrefix(lower, ".env.") ||
				lower == ".dev.vars" || strings.HasPrefix(lower, ".dev.vars.") ||
				lower == ".npmrc" || lower == ".netrc" ||
				lower == "credentials.json" ||
				strings.HasSuffix(lower, ".pem") || strings.HasSuffix(lower, ".key") ||
				strings.HasSuffix(lower, ".p12") || strings.HasSuffix(lower, ".pfx") {
				return true, true
			}
		}
	}
	return false, false
}

// PrepareBundle stages the application bundle and canonical wrangler.json into
// an isolated temp directory, excludes local secret files, checks tar overhead
// against AppDirSizeLimit, and validates the directory with stager.CheckBundle.
func PrepareBundle(ctx context.Context, opts BuildOptions) (*PreparedBundle, error) {
	limit := opts.AppDirSizeLimit
	if limit == 0 {
		limit = defaultAppDirSizeLimit
	}
	if limit < 0 || limit > stagercontract.MaxAppDirSizeLimit {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir-size-limit out of allowed range"}
	}
	runner := opts.Runner
	if runner == nil {
		runner = execCmdRunner{}
	}
	stageDir, err := os.MkdirTemp("", "kworkerd-bundle-*")
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to create temp staging directory"}
	}
	pb := &PreparedBundle{Dir: stageDir}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			pb.Cleanup()
		}
	}()

	var normalizedCfg = opts.NormalizedCfg
	srcDir := opts.DistDir
	switch {
	case opts.DistDir != "":
		// Copy caller-supplied pre-built output directory verbatim.
	case opts.BuildCmd != "":
		if err := runShellBuild(ctx, runner, opts.ProjectDir, opts.BuildCmd); err != nil {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "build command failed"}
		}
		srcDir = detectOutputDir(opts.ProjectDir, opts.ResolvedMap)
	case opts.AutoBuild:
		var rewroteMain bool
		srcDir, rewroteMain, err = runAutoBuild(ctx, runner, opts.ProjectDir, stageDir, opts.ResolvedMap, opts.RawConfigMap, limit)
		if err != nil {
			return nil, err
		}
		if rewroteMain {
			var cfgMap map[string]any
			dec := json.NewDecoder(bytes.NewReader(normalizedCfg))
			dec.UseNumber()
			if err := dec.Decode(&cfgMap); err != nil || cfgMap == nil {
				return nil, &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "failed to decode normalized wrangler.json"}
			}
			cfgMap["main"] = "index.js"
			reencoded, encErr := encodeJSONNoEscape(cfgMap)
			if encErr != nil {
				return nil, &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "failed to encode normalized wrangler.json"}
			}
			normalizedCfg = reencoded
		}
	case opts.SkipBuild:
		srcDir = opts.ProjectDir
	default:
		// Zero-config passthrough ONLY when main is already JS/MJS and no_bundle was true.
		mainStr, _ := opts.ResolvedMap["main"].(string)
		lower := strings.ToLower(mainStr)
		if strings.HasSuffix(lower, ".js") || strings.HasSuffix(lower, ".mjs") {
			srcDir = opts.ProjectDir
		} else {
			return nil, &stagercontract.StagerError{
				Code: stagercontract.ExitUsage,
				Msg:  "non-JS entrypoint requires --auto-build, --build-cmd '<cmd>', or --dist-dir <dir>",
			}
		}
	}

	if opts.BuildCmd == "" && opts.RawConfigMap != nil {
		if _, ok := opts.RawConfigMap["define"]; ok {
			pb.Warnings = append(pb.Warnings, "wrangler config contains \"define\"; ensure your bundle already applied it")
		}
		if _, ok := opts.RawConfigMap["alias"]; ok {
			pb.Warnings = append(pb.Warnings, "wrangler config contains \"alias\"; ensure your bundle already applied it")
		}
	}

	copyLimit := limit - int64(len(normalizedCfg)) - 1024
	if copyLimit <= 0 {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "staged bundle exceeds app-dir-size-limit"}
	}
	if srcDir != "" && filepath.Clean(srcDir) != filepath.Clean(stageDir) {
		excludedSecrets, err := copyBundleTree(srcDir, stageDir, copyLimit)
		if err != nil {
			return nil, err
		}
		pb.ExcludedSecretFiles = excludedSecrets
	}

	// Write canonical normalized wrangler.json (replacing any source config).
	if err := writeFileAtomicConfined(stageDir, fileJSON, normalizedCfg, 0o644, true); err != nil {
		return nil, err
	}

	// Validate staged bundle via internal/stager.CheckBundle before any push.
	res, err := stager.CheckBundle(ctx, stager.CheckOptions{
		Dir:             stageDir,
		WorkerName:      opts.WorkerName,
		Inline:          false,
		AppDirSizeLimit: limit,
	})
	if err != nil {
		return nil, err
	}
	pb.Files = res.Files
	pb.Bytes = res.Bytes
	cleanupOnErr = false
	return pb, nil
}

func runShellBuild(ctx context.Context, runner CmdRunner, dir, cmdLine string) error {
	if runtime.GOOS == "windows" {
		return runner.Run(ctx, dir, "cmd", []string{"/c", cmdLine})
	}
	return runner.Run(ctx, dir, "sh", []string{"-c", cmdLine})
}

func runAutoBuild(ctx context.Context, runner CmdRunner, projectDir, stageDir string, resolvedCfg, rawCfg map[string]any, limit int64) (string, bool, error) {
	mainStr, _ := resolvedCfg["main"].(string)
	// Prefer local ./node_modules/.bin/esbuild (zero network download).
	esbuildName := "esbuild"
	if runtime.GOOS == "windows" {
		esbuildName = "esbuild.cmd"
	}
	localEsbuild := filepath.Join(projectDir, "node_modules", ".bin", esbuildName)
	if info, err := os.Stat(localEsbuild); err == nil && info.Mode().IsRegular() && mainStr != "" {
		outFile := filepath.Join(stageDir, "index.js")
		args := []string{mainStr, "--bundle", "--format=esm", "--platform=browser", "--external:cloudflare:*", "--outfile=" + outFile}
		if rawCfg != nil {
			if tc, ok := rawCfg["tsconfig"].(string); ok && tc != "" {
				args = append(args, "--tsconfig="+tc)
			}
		}
		if err := runner.Run(ctx, projectDir, localEsbuild, args); err != nil {
			return "", false, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "local esbuild failed"}
		}
		// Copy assets directory if present, checking every parent segment for symlinks.
		if assets, ok := resolvedCfg["assets"].(map[string]any); ok {
			if ad, ok := assets["directory"].(string); ok && ad != "" {
				cleanAd := strings.TrimPrefix(strings.TrimSuffix(ad, "/"), "./")
				if cleanAd != "" {
					if err := copyAssetsSubdirSafe(projectDir, stageDir, cleanAd, limit); err != nil {
						return "", false, err
					}
				}
			}
		}
		resolvedCfg["main"] = "index.js"
		return stageDir, true, nil
	}

	// Fallback: package.json scripts.build via local package manager.
	root, err := openCleanDirRoot(projectDir, "project directory")
	if err != nil {
		return "", false, err
	}
	defer func() { _ = root.Close() }()
	rawPkg, err := readRegularFileBounded(root, "package.json", maxPackageJSONBytes, "package.json")
	if err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(rawPkg, &pkg) == nil && pkg.Scripts["build"] != "" {
			pm := detectPackageManager(root)
			if err := runner.Run(ctx, projectDir, pm, []string{"run", "build"}); err != nil {
				return "", false, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: pm + " run build failed"}
			}
			return detectOutputDir(projectDir, resolvedCfg), false, nil
		}
	}
	return "", false, &stagercontract.StagerError{
		Code: stagercontract.ExitUsage,
		Msg:  "no local esbuild or package.json scripts.build found; pass --build-cmd '<cmd>' or --dist-dir <dir>",
	}
}

func copyAssetsSubdirSafe(projectDir, stageDir, cleanAd string, limit int64) error {
	projRoot, err := openCleanDirRoot(projectDir, "project directory")
	if err != nil {
		return err
	}
	defer func() { _ = projRoot.Close() }()
	prefix := ""
	for _, seg := range strings.Split(cleanAd, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "invalid assets.directory"}
		}
		if prefix == "" {
			prefix = seg
		} else {
			prefix += "/" + seg
		}
		info, err := projRoot.Lstat(prefix)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: "assets.directory is missing or not a regular directory"}
		}
	}
	dst := filepath.Join(stageDir, filepath.FromSlash(cleanAd))
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to create staged assets directory"}
	}
	_, err = copyBundleTree(filepath.Join(projectDir, filepath.FromSlash(cleanAd)), dst, limit)
	return err
}

func detectPackageManager(root *os.Root) string {
	if _, err := root.Lstat("pnpm-lock.yaml"); err == nil {
		return "pnpm"
	}
	if _, err := root.Lstat("bun.lockb"); err == nil {
		return "bun"
	}
	if _, err := root.Lstat("yarn.lock"); err == nil {
		return "yarn"
	}
	return "npm"
}

func detectOutputDir(projectDir string, resolvedCfg map[string]any) string {
	for _, candidate := range []string{"dist", "out"} {
		p := filepath.Join(projectDir, candidate)
		if info, err := os.Lstat(p); err == nil && info.IsDir() {
			return p
		}
	}
	if mainStr, ok := resolvedCfg["main"].(string); ok && strings.Contains(mainStr, "/") {
		parent := filepath.Dir(filepath.FromSlash(mainStr))
		p := filepath.Join(projectDir, parent)
		if info, err := os.Lstat(p); err == nil && info.IsDir() {
			return p
		}
	}
	return projectDir
}

func copyBundleTree(srcDir, dstDir string, limit int64) ([]string, error) {
	srcRoot, err := openCleanDirRoot(srcDir, "source bundle directory")
	if err != nil {
		return nil, err
	}
	defer func() { _ = srcRoot.Close() }()

	dstRoot, err := openCleanDirRoot(dstDir, "staging directory")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dstRoot.Close() }()

	var excluded []string
	var totalBytes int64
	entries := 0
	var walk func(rel string, depth int) error
	walk = func(rel string, depth int) error {
		if depth > maxStageDepth {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle exceeds maximum nesting depth"}
		}
		f, err := srcRoot.Open(rel)
		if err != nil {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to read bundle directory"}
		}
		dirEntries, err := f.ReadDir(-1)
		_ = f.Close()
		if err != nil {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to list bundle directory"}
		}
		sort.Slice(dirEntries, func(i, j int) bool { return dirEntries[i].Name() < dirEntries[j].Name() })
		for _, de := range dirEntries {
			child := de.Name()
			if rel != "." {
				child = rel + "/" + child
			}
			if skip, isSecret := isExcludedBundleEntry(child); skip {
				if isSecret {
					excluded = append(excluded, child)
				}
				continue
			}
			entries++
			if entries > maxStageFiles {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle exceeds maximum entry count"}
			}
			info, err := srcRoot.Lstat(child)
			if err != nil {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to inspect bundle entry"}
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle must not contain symlinks"}
			}
			if info.IsDir() {
				if err := dstRoot.Mkdir(child, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
					return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to create staged subdirectory"}
				}
				if err := walk(child, depth+1); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle must contain only regular files and directories"}
			}
			// Track cumulative conservative PAX header + 512B block padding per entry.
			const perEntryOverhead int64 = 1024
			if perEntryOverhead > limit-totalBytes {
				return &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "staged bundle exceeds app-dir-size-limit"}
			}
			totalBytes += perEntryOverhead
			if info.Size() > limit-totalBytes {
				return &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "staged bundle exceeds app-dir-size-limit"}
			}
			data, err := readRegularFileBounded(srcRoot, child, limit-totalBytes, child)
			if err != nil {
				return err
			}
			totalBytes += int64(len(data))
			outF, err := dstRoot.OpenFile(child, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to create staged file"}
			}
			_, wErr := outF.Write(data)
			cErr := outF.Close()
			if wErr != nil || cErr != nil {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to write staged file"}
			}
		}
		return nil
	}
	if err := walk(".", 0); err != nil {
		return nil, err
	}
	sort.Strings(excluded)
	return excluded, nil
}
