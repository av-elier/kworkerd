package stager

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"math"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

type layerCompression int

const (
	compressNone layerCompression = iota
	compressGzip
	compressZstd
)

type funcCloser func() error

func (f funcCloser) Close() error { return f() }

const (
	MaxArchiveEntries = 10000
	MaxArchiveDepth   = 100
	whiteoutPrefix    = ".wh."
	whiteoutOpaque    = ".wh..wh..opq"
	maxZstdMemory     = 32 << 20
	maxZstdWindow     = 32 << 20
)

// extractState tracks monotonic resource usage across all layers of one bundle.
type extractState struct {
	limit             int64
	totalDecompressed int64
	totalWritten      int64
	totalEntries      int
}

func addChecked(a, b, limit int64) (int64, bool) {
	if a < 0 || b < 0 || limit < 0 || a > limit || b > limit-a {
		return 0, false
	}
	return a + b, true
}

// countingStream wraps r to track total bytes consumed (including tar headers,
// PAX/GNU extension headers, padding, and payloads) before tar.NewReader sees
// them, failing immediately with ExitBundleTooLarge on overflow.
type countingStream struct {
	r         io.Reader
	remaining int64
	read      int64
	overflow  bool
}

func (c *countingStream) Read(p []byte) (int, error) {
	if c.overflow {
		return 0, bundleTooLargeErr()
	}
	if int64(len(p)) > c.remaining+1 && c.remaining < math.MaxInt64 {
		p = p[:c.remaining+1]
	}
	n, err := c.r.Read(p)
	if n > 0 {
		c.read += int64(n)
		if c.read > c.remaining {
			c.overflow = true
			return 0, bundleTooLargeErr()
		}
	}
	return n, err
}

type layerPlan struct {
	opaqueDirs []string
	whiteouts  []string
}

// extractLayer extracts one verified blob file from tmpRoot into stageRoot
// using a two-pass OCI layer merge:
//   - Pass 1 validates every header (including PAX GNU.sparse.* records),
//     enforces global entry/depth/decompressed-byte limits, rejects same-layer
//     file-vs-dir conflicts, and collects opaque and named whiteouts.
//   - Pass 2 applies whiteouts recursively against lower-layer entries in
//     stageRoot, then re-reads the blob and extracts only non-whiteout dirs
//     (0755) and regular files (0644).
func extractLayer(tmpRoot *os.Root, blobName string, comp layerCompression, stageRoot *os.Root, st *extractState) error {
	// Pass 1: validate & collect whiteouts without touching stageRoot.
	plan, pass1Bytes, err := scanLayerBlob(tmpRoot, blobName, comp, st)
	if err != nil {
		return err
	}
	nextDecompressed, ok := addChecked(st.totalDecompressed, pass1Bytes, st.limit)
	if !ok {
		return bundleTooLargeErr()
	}
	st.totalDecompressed = nextDecompressed

	// Pass 2a: apply lower-layer whiteouts strictly before writing this layer.
	sort.Strings(plan.opaqueDirs)
	for _, dir := range plan.opaqueDirs {
		if err := clearDirChildren(stageRoot, dir); err != nil {
			return err
		}
	}
	sort.Strings(plan.whiteouts)
	for _, target := range plan.whiteouts {
		if err := removeTree(stageRoot, target); err != nil {
			return err
		}
	}

	// Pass 2b: extract non-whiteout directories and regular files.
	return applyLayerBlob(tmpRoot, blobName, comp, stageRoot, st, pass1Bytes)
}

func openLayerReader(tmpRoot *os.Root, blobName string, comp layerCompression, remaining int64) (*os.File, io.Closer, *countingStream, *tar.Reader, error) {
	f, err := tmpRoot.Open(blobName)
	if err != nil {
		return nil, nil, nil, nil, failedErr("failed to open verified layer blob")
	}
	var src io.Reader = f
	var decompCloser io.Closer
	switch comp {
	case compressGzip:
		gz, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			return nil, nil, nil, nil, failedErr("layer blob is not valid gzip")
		}
		src = gz
		decompCloser = gz
	case compressZstd:
		dec, err := zstd.NewReader(f,
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxMemory(maxZstdMemory),
			zstd.WithDecoderMaxWindow(maxZstdWindow),
		)
		if err != nil {
			_ = f.Close()
			return nil, nil, nil, nil, failedErr("layer blob is not valid zstd")
		}
		src = dec
		decompCloser = funcCloser(func() error {
			dec.Close()
			return nil
		})
	}
	cs := &countingStream{r: src, remaining: remaining}
	return f, decompCloser, cs, tar.NewReader(cs), nil
}

func scanLayerBlob(tmpRoot *os.Root, blobName string, comp layerCompression, st *extractState) (layerPlan, int64, error) {
	remaining := st.limit - st.totalDecompressed
	if remaining < 0 {
		return layerPlan{}, 0, bundleTooLargeErr()
	}
	f, decompCloser, cs, tr, err := openLayerReader(tmpRoot, blobName, comp, remaining)
	if err != nil {
		return layerPlan{}, 0, err
	}
	defer func() {
		if decompCloser != nil {
			_ = decompCloser.Close()
		}
		_ = f.Close()
	}()

	var plan layerPlan
	seenType := map[string]byte{}
	var payloadSum int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if cs.overflow || errors.Is(err, errBundleTooLargeSentinel) {
				return layerPlan{}, 0, bundleTooLargeErr()
			}
			return layerPlan{}, 0, failedErr("invalid tar archive in layer")
		}
		st.totalEntries++
		if st.totalEntries > MaxArchiveEntries {
			return layerPlan{}, 0, failedErr("layer archive exceeds maximum entry count")
		}
		if hasSparsePAX(hdr) {
			return layerPlan{}, 0, failedErr("sparse tar entries are not allowed")
		}
		if hdr.Size < 0 {
			return layerPlan{}, 0, failedErr("tar entry has negative size")
		}
		isDir := hdr.Typeflag == tar.TypeDir
		isReg := hdr.Typeflag == tar.TypeReg || hdr.Typeflag == '\x00' // legacy tar.TypeRegA
		if !isDir && !isReg {
			return layerPlan{}, 0, failedErr("unsupported tar entry type")
		}
		cleanPath, isRootNoop, err := validateTarEntryPath(hdr.Name, isDir)
		if err != nil {
			return layerPlan{}, 0, err
		}
		if isRootNoop {
			if !isDir {
				return layerPlan{}, 0, failedErr("archive root entry must be a directory")
			}
			continue
		}
		dir := path.Dir(cleanPath)
		base := path.Base(cleanPath)
		if base == whiteoutOpaque {
			if !isReg || hdr.Size != 0 {
				return layerPlan{}, 0, failedErr("invalid opaque whiteout entry")
			}
			plan.opaqueDirs = append(plan.opaqueDirs, dir)
			continue
		}
		if strings.HasPrefix(base, whiteoutPrefix) {
			targetName := strings.TrimPrefix(base, whiteoutPrefix)
			if !isReg || hdr.Size != 0 || targetName == "" || targetName == "." || targetName == ".." || strings.HasPrefix(targetName, whiteoutPrefix) {
				return layerPlan{}, 0, failedErr("invalid whiteout entry")
			}
			target := targetName
			if dir != "." {
				target = dir + "/" + targetName
			}
			plan.whiteouts = append(plan.whiteouts, target)
			continue
		}

		// Ensure no ancestor segment in this layer collides with a regular file.
		parts := strings.Split(cleanPath, "/")
		prefix := ""
		for i := 0; i < len(parts)-1; i++ {
			if prefix == "" {
				prefix = parts[i]
			} else {
				prefix += "/" + parts[i]
			}
			if prev, exists := seenType[prefix]; exists && prev != tar.TypeDir {
				return layerPlan{}, 0, failedErr("conflicting file and directory entries in layer")
			}
			seenType[prefix] = tar.TypeDir
		}
		if isDir {
			if prev, exists := seenType[cleanPath]; exists && prev != tar.TypeDir {
				return layerPlan{}, 0, failedErr("conflicting directory and file entries in layer")
			}
			seenType[cleanPath] = tar.TypeDir
		} else {
			if prev, exists := seenType[cleanPath]; exists && prev != tar.TypeReg {
				return layerPlan{}, 0, failedErr("conflicting file and directory entries in layer")
			}
			seenType[cleanPath] = tar.TypeReg
			nextSum, ok := addChecked(payloadSum, hdr.Size, remaining)
			if !ok {
				return layerPlan{}, 0, bundleTooLargeErr()
			}
			payloadSum = nextSum
			if _, err := io.Copy(io.Discard, tr); err != nil {
				if cs.overflow || errors.Is(err, errBundleTooLargeSentinel) {
					return layerPlan{}, 0, bundleTooLargeErr()
				}
				return layerPlan{}, 0, failedErr("failed to scan tar entry payload")
			}
		}
	}
	// Drain trailing zero blocks/gzip trailer through countingStream so gzip
	// bombs hidden after the tar EOF marker are still caught.
	if _, err := io.Copy(io.Discard, cs); err != nil {
		if cs.overflow || errors.Is(err, errBundleTooLargeSentinel) {
			return layerPlan{}, 0, bundleTooLargeErr()
		}
		return layerPlan{}, 0, failedErr("corrupt layer stream trailer")
	}
	return plan, cs.read, nil
}

func applyLayerBlob(tmpRoot *os.Root, blobName string, comp layerCompression, stageRoot *os.Root, st *extractState, pass1Bytes int64) error {
	// Pass 1 already verified totalDecompressed <= st.limit; bound replay strictly
	// to pass1Bytes while enforcing st.totalWritten monotonically.
	f, decompCloser, cs, tr, err := openLayerReader(tmpRoot, blobName, comp, pass1Bytes)
	if err != nil {
		return err
	}
	defer func() {
		if decompCloser != nil {
			_ = decompCloser.Close()
		}
		_ = f.Close()
	}()

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if cs.overflow || errors.Is(err, errBundleTooLargeSentinel) {
				return bundleTooLargeErr()
			}
			return failedErr("invalid tar archive in layer")
		}
		isDir := hdr.Typeflag == tar.TypeDir
		cleanPath, isRootNoop, err := validateTarEntryPath(hdr.Name, isDir)
		if err != nil {
			return err
		}
		if isRootNoop {
			continue
		}
		base := path.Base(cleanPath)
		if base == whiteoutOpaque || strings.HasPrefix(base, whiteoutPrefix) {
			continue
		}
		if isDir {
			if err := ensureDir(stageRoot, cleanPath); err != nil {
				return err
			}
			continue
		}
		if err := ensureParentDirs(stageRoot, cleanPath); err != nil {
			return err
		}
		// Replace an existing lower-layer directory if this layer places a file there.
		if info, err := stageRoot.Lstat(cleanPath); err == nil && info.IsDir() {
			if err := removeTree(stageRoot, cleanPath); err != nil {
				return err
			}
		}
		outFile, err := stageRoot.OpenFile(cleanPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return failedErr("failed to create extracted file")
		}
		remWrite := st.limit - st.totalWritten
		if remWrite < 0 {
			_ = outFile.Close()
			return bundleTooLargeErr()
		}
		n, copyErr := io.Copy(outFile, io.LimitReader(tr, remWrite+1))
		closeErr := outFile.Close()
		if copyErr != nil || closeErr != nil {
			return failedErr("failed to write extracted file")
		}
		nextWritten, ok := addChecked(st.totalWritten, n, st.limit)
		if !ok {
			return bundleTooLargeErr()
		}
		st.totalWritten = nextWritten
	}
}

func hasSparsePAX(hdr *tar.Header) bool {
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// validateTarEntryPath enforces slash-based path safety on tar headers and
// returns ExitFailed (1) on any violation (never ExitWranglerJsonInvalid 10).
func validateTarEntryPath(raw string, isDir bool) (clean string, isRootNoop bool, err error) {
	if raw == "" {
		return "", false, failedErr("tar entry has empty path")
	}
	s := strings.TrimPrefix(raw, "./")
	if isDir && (s == "" || s == ".") {
		return "", true, nil
	}
	if isDir {
		s = strings.TrimSuffix(s, "/")
		if s == "" || s == "." {
			return "", true, nil
		}
	}
	clean, err = validateBundleRelPath(s, false, "")
	if err != nil {
		return "", false, failedErr("tar entry contains invalid path")
	}
	if len(strings.Split(clean, "/")) > MaxArchiveDepth {
		return "", false, failedErr("tar entry exceeds maximum nesting depth")
	}
	return clean, false, nil
}

func ensureParentDirs(root *os.Root, rel string) error {
	dir := path.Dir(rel)
	if dir == "." {
		return nil
	}
	return ensureDir(root, dir)
}

func ensureDir(root *os.Root, rel string) error {
	prefix := ""
	for _, seg := range strings.Split(rel, "/") {
		if prefix == "" {
			prefix = seg
		} else {
			prefix += "/" + seg
		}
		info, err := root.Lstat(prefix)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return failedErr("failed to inspect staging directory")
			}
			if err := root.Mkdir(prefix, 0o755); err != nil {
				return failedErr("failed to create staging directory")
			}
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return failedErr("staging path must not be a symlink")
		}
		if !info.IsDir() {
			// Replace lower-layer file with directory.
			if err := root.Remove(prefix); err != nil {
				return failedErr("failed to replace file with directory")
			}
			if err := root.Mkdir(prefix, 0o755); err != nil {
				return failedErr("failed to create staging directory")
			}
		}
	}
	return nil
}

func clearDirChildren(root *os.Root, dir string) error {
	info, err := root.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return failedErr("failed to inspect opaque whiteout directory")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return failedErr("opaque whiteout target is not a regular directory")
	}
	f, err := root.Open(dir)
	if err != nil {
		return failedErr("failed to open opaque whiteout directory")
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return failedErr("failed to list opaque whiteout directory")
	}
	for _, entry := range entries {
		child := entry.Name()
		if dir != "." {
			child = dir + "/" + child
		}
		if err := removeTree(root, child); err != nil {
			return err
		}
	}
	return nil
}

func removeTree(root *os.Root, rel string) error {
	info, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return failedErr("failed to inspect entry for removal")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		if err := root.Remove(rel); err != nil {
			return failedErr("failed to remove entry")
		}
		return nil
	}
	if err := clearDirChildren(root, rel); err != nil {
		return err
	}
	if err := root.Remove(rel); err != nil {
		return failedErr("failed to remove directory")
	}
	return nil
}

var errBundleTooLargeSentinel = &stagercontract.StagerError{
	Code: stagercontract.ExitBundleTooLarge,
	Msg:  "staged bundle exceeds app-dir-size-limit",
}

func bundleTooLargeErr() *stagercontract.StagerError {
	return errBundleTooLargeSentinel
}
