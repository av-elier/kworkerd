// Package stager stages Worker bundles into the pod-local RAM-backed /app
// directory. It never accesses the Kubernetes API.
package stager

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	indexFileName     = "index.js"
	wranglerFileName  = "wrangler.json"
	wranglerJSONCName = "wrangler.jsonc"
	dataSymlinkName   = "..data"
)

var compatDatePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// renameFn is swapped in unit tests to inject second-rename failures.
var renameFn = func(root *os.Root, oldName, newName string) error {
	return root.Rename(oldName, newName)
}

// InlineOptions configures inline staging from a ConfigMap mount.
type InlineOptions struct {
	WorkerName      string
	AppDir          string
	SourceDir       string
	EnvOverlayDir   string
	EnvRefsDir      string
	AppDirSizeLimit int64
}

// Result reports sanitized counts for a completed stage operation.
type Result struct {
	Files int
	Bytes int64
}

// StageInline reads index.js and optional wrangler.json or wrangler.jsonc from
// opts.SourceDir (pinning kubelet's ..data symlink as a kernel dirfd via
// os.Root.OpenRoot when present), rejects ambiguous dual files and dangling
// symlinks via Lstat, validates through ValidateAndNormalizeConfig, checks
// total logical bytes against opts.AppDirSizeLimit, and atomically stages
// index.js and canonical wrangler.json into opts.AppDir. Every returned error
// is a *stagercontract.StagerError carrying a fixed constant message (or, for
// ValidateAndNormalizeConfig, a closed-allowlist key or field name only).
func StageInline(opts InlineOptions) (Result, error) {
	if !stagercontract.ValidWorkerName(opts.WorkerName) {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid worker name"}
	}
	if opts.AppDir == "" || opts.SourceDir == "" {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir and source-dir are required"}
	}
	if opts.AppDirSizeLimit <= 0 || opts.AppDirSizeLimit > stagercontract.MaxAppDirSizeLimit {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir-size-limit out of allowed range"}
	}
	if err := validateOverlayFlags(opts.EnvOverlayDir, opts.EnvRefsDir); err != nil {
		return Result{}, err
	}
	overlay, err := loadEnvOverlay(opts.EnvOverlayDir)
	if err != nil {
		return Result{}, err
	}

	appRoot, err := openNonSymlinkDirRoot(opts.AppDir, "app-dir")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = appRoot.Close() }()

	srcRoot, err := openSourceRoot(opts.SourceDir)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = srcRoot.Close() }()

	indexBytes, err := readRegularBounded(srcRoot, indexFileName, opts.AppDirSizeLimit, "index.js")
	if err != nil {
		return Result{}, err
	}

	rawConfig, _, err := detectAndLoadWrangler(srcRoot, opts.AppDirSizeLimit, false)
	if err != nil {
		return Result{}, err
	}

	wranglerBytes, cfg, err := ValidateAndNormalizeConfig(rawConfig, ConfigOptions{
		WorkerName: opts.WorkerName,
		Inline:     true,
	})
	if err != nil {
		return Result{}, err
	}
	if opts.EnvOverlayDir != "" {
		changed, err := applyEnvOverlay(cfg, overlay, opts.EnvRefsDir, opts.AppDirSizeLimit)
		if err != nil {
			return Result{}, err
		}
		if changed {
			wranglerBytes, err = encodeCanonicalJSON(cfg)
			if err != nil {
				return Result{}, invalidWranglerErr("failed to encode canonical wrangler.json")
			}
		}
	}

	indexLen := int64(len(indexBytes))
	wranglerLen := int64(len(wranglerBytes))
	if wranglerLen > opts.AppDirSizeLimit-indexLen {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "staged bundle exceeds app-dir-size-limit"}
	}

	if err := writePairAtomic(appRoot, indexBytes, wranglerBytes); err != nil {
		return Result{}, err
	}
	return Result{Files: 2, Bytes: indexLen + wranglerLen}, nil
}

// openNonSymlinkDirRoot verifies dir exists as a non-symlink directory and
// opens it as a kernel-confined os.Root.
func openNonSymlinkDirRoot(dir, label string) (*os.Root, error) {
	// Clean trailing separators so POSIX lstat never dereferences a symlink directory.
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is not accessible"}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a non-symlink directory"}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to open " + label}
	}
	return root, nil
}

// openPinnedNonSymlinkRoot verifies dir exists as a non-symlink directory,
// opens it as an os.Root, and pins kubelet's optional ..data symlink as a
// kernel dirfd.
func openPinnedNonSymlinkRoot(dir, label string) (*os.Root, error) {
	baseRoot, err := openNonSymlinkDirRoot(dir, label)
	if err != nil {
		return nil, err
	}
	return pinOptionalDataRoot(baseRoot, label)
}

// openSourceRoot opens sourceDir as a non-symlink os.Root and, when kubelet's
// ..data symlink is present, pins it as a kernel dirfd.
func openSourceRoot(sourceDir string) (*os.Root, error) {
	return openPinnedNonSymlinkRoot(sourceDir, "source-dir")
}

// openPinnedSubRoot verifies subdir inside parent is a non-symlink directory,
// opens it, and pins kubelet's optional ..data symlink (for Secret/ConfigMap
// mounts) as a kernel dirfd.
func openPinnedSubRoot(parent *os.Root, subdir, label string) (*os.Root, error) {
	info, err := parent.Lstat(subdir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a non-symlink directory"}
	}
	subRoot, err := parent.OpenRoot(subdir)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is not accessible"}
	}
	return pinOptionalDataRoot(subRoot, label)
}

func pinOptionalDataRoot(baseRoot *os.Root, label string) (*os.Root, error) {
	if _, err := baseRoot.Lstat(dataSymlinkName); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return baseRoot, nil
		}
		_ = baseRoot.Close()
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " metadata is not accessible"}
	}
	dataRoot, err := baseRoot.OpenRoot(dataSymlinkName)
	_ = baseRoot.Close()
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " ..data is invalid or escapes " + label}
	}
	return dataRoot, nil
}

// detectAndLoadWrangler detects wrangler.json and wrangler.jsonc via Lstat
// (rejecting dangling symlinks and both-present ambiguity). When required is
// true (OCI mode), missing both returns ExitWranglerJsonInvalid (10); when
// false (inline mode), missing both returns "{}".
func detectAndLoadWrangler(root *os.Root, maxBytes int64, required bool) ([]byte, bool, error) {
	hasJSON, err := lstatExists(root, wranglerFileName)
	if err != nil {
		return nil, false, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "wrangler.json metadata is not accessible"}
	}
	hasJSONC, err := lstatExists(root, wranglerJSONCName)
	if err != nil {
		return nil, false, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "wrangler.jsonc metadata is not accessible"}
	}
	if hasJSON && hasJSONC {
		// Check both targets are non-dangling/regular before reporting ambiguity.
		if err := ensureRegularTarget(root, wranglerFileName, "wrangler.json"); err != nil {
			return nil, false, err
		}
		if err := ensureRegularTarget(root, wranglerJSONCName, "wrangler.jsonc"); err != nil {
			return nil, false, err
		}
		return nil, false, invalidWranglerErr("both wrangler.json and wrangler.jsonc are present")
	}
	if !hasJSON && !hasJSONC {
		if required {
			return nil, false, invalidWranglerErr("wrangler.json or wrangler.jsonc is required")
		}
		return []byte("{}"), false, nil
	}
	name := wranglerFileName
	if hasJSONC {
		name = wranglerJSONCName
	}
	// Propagate ALL errors (including dangling-symlink ErrNotExist).
	raw, err := readRegularBounded(root, name, maxBytes, name)
	if err != nil {
		return nil, false, err
	}
	return raw, hasJSONC, nil
}

func lstatExists(root *os.Root, name string) (bool, error) {
	if _, err := root.Lstat(name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func ensureRegularTarget(root *os.Root, name, label string) error {
	info, err := root.Stat(name)
	if err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is not accessible"}
	}
	if !info.Mode().IsRegular() {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a regular file"}
	}
	return nil
}

// readRegularBounded opens name inside root (rejecting escaping symlinks and
// non-regular files) and reads at most maxBytes bytes. Returns fixed constant
// *stagercontract.StagerError messages on all failures.
func readRegularBounded(root *os.Root, name string, maxBytes int64, label string) ([]byte, error) {
	info, err := root.Stat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is missing"}
		}
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is not accessible"}
	}
	if !info.Mode().IsRegular() {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a regular file"}
	}
	if info.Size() > maxBytes {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "staged bundle exceeds app-dir-size-limit"}
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to open " + label}
	}
	defer func() { _ = f.Close() }()

	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a regular file"}
	}
	if finfo.Size() > maxBytes {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "staged bundle exceeds app-dir-size-limit"}
	}
	readCap := maxBytes
	if readCap < math.MaxInt64 {
		readCap++
	}
	data, err := io.ReadAll(io.LimitReader(f, readCap))
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to read " + label}
	}
	if int64(len(data)) > maxBytes {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "staged bundle exceeds app-dir-size-limit"}
	}
	return data, nil
}

func parseWranglerJSON(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, invalidWranglerErr("wrangler.json is not valid JSON")
	}
	obj, ok := doc.(map[string]any)
	if !ok || obj == nil {
		return nil, invalidWranglerErr("wrangler.json must be a JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, invalidWranglerErr("wrangler.json contains trailing data")
	}
	return obj, nil
}

func validCompatibilityDate(s string) bool {
	if !compatDatePattern.MatchString(s) {
		return false
	}
	if _, err := time.Parse("2006-01-02", s); err != nil {
		return false
	}
	return s >= stagercontract.MinCompatibilityDate
}

func encodeCanonicalJSON(cfg map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cfg); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writePairAtomic writes and closes both temporary files inside appRoot before
// renaming either. If the second rename fails, the first output is removed so
// no half-staged bundle remains.
func writePairAtomic(appRoot *os.Root, indexBytes, wranglerBytes []byte) error {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to generate temp file name"}
	}
	tag := hex.EncodeToString(suffix[:])
	tmpIndex := ".kworkerd-stage-index-" + tag
	tmpWrangler := ".kworkerd-stage-wrangler-" + tag

	if err := writeTempFile(appRoot, tmpIndex, indexBytes); err != nil {
		_ = appRoot.Remove(tmpIndex)
		return err
	}
	if err := writeTempFile(appRoot, tmpWrangler, wranglerBytes); err != nil {
		_ = appRoot.Remove(tmpIndex)
		_ = appRoot.Remove(tmpWrangler)
		return err
	}
	if err := renameFn(appRoot, tmpIndex, indexFileName); err != nil {
		_ = appRoot.Remove(tmpIndex)
		_ = appRoot.Remove(tmpWrangler)
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to install index.js"}
	}
	if err := renameFn(appRoot, tmpWrangler, wranglerFileName); err != nil {
		_ = appRoot.Remove(tmpWrangler)
		_ = appRoot.Remove(indexFileName)
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to install wrangler.json"}
	}
	return nil
}

func writeTempFile(appRoot *os.Root, name string, data []byte) error {
	f, err := appRoot.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to create temp file"}
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to write temp file"}
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to set temp file mode"}
	}
	if err := f.Close(); err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to close temp file"}
	}
	return nil
}
