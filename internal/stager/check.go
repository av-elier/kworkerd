package stager

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	// maxCheckEntries bounds the total number of directory entries CheckBundle
	// will walk before failing, preventing DoS via deeply nested or wide trees.
	maxCheckEntries = 10000
	// maxCheckDepth bounds directory nesting depth during the CheckBundle walk.
	// It is intentionally stricter than extract.go's MaxArchiveDepth (100):
	// CheckBundle walks caller-provided directory trees (not registry-controlled
	// archives), so a tighter bound fails closed earlier at no legitimate cost.
	maxCheckDepth = 32
	// checkReadDirBatch bounds each ReadDir call during the CheckBundle walk so
	// a single wide directory cannot allocate an unbounded entry slice.
	checkReadDirBatch = 1024
	// defaultCheckAppDirSizeLimit is the default cumulative byte cap when
	// CheckOptions.AppDirSizeLimit is zero (128 MiB).
	defaultCheckAppDirSizeLimit int64 = 128 * 1024 * 1024
	// checkTimeout bounds the total wall-clock time of a CheckBundle call.
	checkTimeout = 30 * time.Second
)

// CheckOptions configures an offline bundle validation pass.
type CheckOptions struct {
	Dir             string
	WorkerName      string
	Inline          bool
	AppDirSizeLimit int64
}

// CheckResult reports sanitized counts and metadata for a valid bundle.
type CheckResult struct {
	Files             int
	Bytes             int64
	WorkerName        string
	CompatibilityDate string
}

// checkWalkState tracks monotonic resource usage across the whole tree walk.
type checkWalkState struct {
	entries int
	bytes   int64
	files   int
	limit   int64
}

// CheckBundle validates a pre-bundled Worker directory offline without any
// network access, registry credentials, or Kubernetes API. It confines all
// filesystem access to opts.Dir via os.Root + Lstat (never following
// symlinks), enforces hard entry/depth/byte caps, loads and validates
// wrangler.json (reporting ALL sorted known-unsupported keys), verifies main
// exists, and for non-inline bundles verifies assets.directory. Every
// returned error is a *stagercontract.StagerError with a fixed sanitized
// message; unknown keys and raw values are never echoed.
//
// Note: the walk accepts entries whose mode IsRegular(); a hardlink is
// indistinguishable from the original regular file (same inode), so hardlinks
// are permitted — each directory entry's size still counts toward the
// cumulative byte cap.
func CheckBundle(ctx context.Context, opts CheckOptions) (CheckResult, error) {
	if !stagercontract.ValidWorkerName(opts.WorkerName) {
		return CheckResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid worker name"}
	}
	if opts.Dir == "" {
		return CheckResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "dir is required"}
	}
	if opts.AppDirSizeLimit < 0 {
		return CheckResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir-size-limit out of allowed range"}
	}
	limit := opts.AppDirSizeLimit
	if limit == 0 {
		limit = defaultCheckAppDirSizeLimit
	}
	if limit > stagercontract.MaxAppDirSizeLimit {
		return CheckResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir-size-limit out of allowed range"}
	}

	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	root, err := openNonSymlinkDirRoot(opts.Dir, "dir")
	if err != nil {
		return CheckResult{}, err
	}
	defer func() { _ = root.Close() }()

	// Walk every entry under the root with Lstat (never following symlinks),
	// enforcing entry count, depth, and cumulative byte caps.
	st := &checkWalkState{limit: limit}
	if err := walkCheckBundle(ctx, root, ".", 0, st); err != nil {
		return CheckResult{}, err
	}

	// Load wrangler.json / wrangler.jsonc (rejecting both-present ambiguity
	// and symlinked config files via detectAndLoadWrangler's Lstat checks).
	// In inline mode the config is optional (defaults to {}), matching
	// StageInline; in OCI mode it is required.
	rawConfig, _, err := detectAndLoadWrangler(root, limit, !opts.Inline)
	if err != nil {
		return CheckResult{}, err
	}

	_, cfg, err := ValidateAndNormalizeConfig(rawConfig, ConfigOptions{
		WorkerName:               opts.WorkerName,
		Inline:                   opts.Inline,
		ReportAllUnsupportedKeys: true,
	})
	if err != nil {
		return CheckResult{}, err
	}

	// In inline mode ValidateAndNormalizeConfig rewrites main to index.js, so
	// validateMainExists verifies index.js is present. In OCI mode it verifies
	// the configured main path exists as a regular non-symlink file.
	if err := validateMainExists(root, cfg); err != nil {
		return CheckResult{}, err
	}

	// ValidateAssetsDir is a no-op when assets is absent; in inline mode
	// ValidateAndNormalizeConfig already rejected any assets key above.
	if !opts.Inline {
		if err := ValidateAssetsDir(root, cfg); err != nil {
			return CheckResult{}, err
		}
	}

	compatDate, _ := cfg["compatibility_date"].(string)
	return CheckResult{
		Files:             st.files,
		Bytes:             st.bytes,
		WorkerName:        opts.WorkerName,
		CompatibilityDate: compatDate,
	}, nil
}

// walkCheckBundle recursively walks root starting at rel, counting entries
// and summing regular-file bytes into st. It uses Lstat exclusively (never
// Stat or Open on a symlink) and enforces maxCheckEntries, maxCheckDepth, and
// the cumulative byte limit. All errors carry fixed sanitized messages.
func walkCheckBundle(ctx context.Context, root *os.Root, rel string, depth int, st *checkWalkState) error {
	if err := ctx.Err(); err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "check timed out"}
	}
	if depth > maxCheckDepth {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle exceeds maximum nesting depth"}
	}
	f, err := root.Open(rel)
	if err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to inspect bundle directory"}
	}
	// Read the directory in bounded batches so a single wide directory cannot
	// allocate an unbounded entry slice; the context deadline and the total
	// entry cap are enforced inside the loop.
	var dirEntries []os.DirEntry
	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "check timed out"}
		}
		batch, err := f.ReadDir(checkReadDirBatch)
		if len(batch) > 0 {
			st.entries += len(batch)
			if st.entries > maxCheckEntries {
				_ = f.Close()
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle exceeds maximum entry count"}
			}
			dirEntries = append(dirEntries, batch...)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = f.Close()
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to read bundle directory"}
		}
	}
	_ = f.Close()
	for _, entry := range dirEntries {
		if err := ctx.Err(); err != nil {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "check timed out"}
		}
		child := entry.Name()
		if rel != "." {
			child = rel + "/" + child
		}
		info, err := root.Lstat(child)
		if err != nil {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to inspect bundle entry"}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle must not contain symlinks"}
		}
		if info.IsDir() {
			if err := walkCheckBundle(ctx, root, child, depth+1, st); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle must contain only regular files and directories"}
		}
		st.files++
		next, ok := addChecked(st.bytes, info.Size(), st.limit)
		if !ok {
			return bundleTooLargeErr()
		}
		st.bytes = next
	}
	return nil
}
