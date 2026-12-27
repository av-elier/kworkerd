package objstore

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxCredsFileBytes int64 = 64 << 10

// readPinnedRegularFile reads at most maxBytes from path inside a non-symlink
// directory confined via os.OpenRoot. When kubelet's ..data symlink is present
// (Secret, ConfigMap, and EKS Pod Identity projected mounts), it pins ..data
// as a kernel dirfd so leaf symlinks such as credentials -> ..data/credentials
// are read atomically from a single generation while escaping ..data targets
// and direct symlinks (without ..data) are rejected. It verifies the opened
// descriptor is a regular file matching the Lstat entry (preventing pre-open
// leaf TOCTOU swaps) and reads maxBytes+1 to detect overflow explicitly.
func readPinnedRegularFile(path string, maxBytes int64) ([]byte, error) {
	if path == "" || maxBytes <= 0 {
		return nil, &PurgeError{Step: "file read", Status: "failed"}
	}
	dir, base := filepath.Split(path)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return nil, &PurgeError{Step: "file read", Status: "has invalid path"}
	}
	if dir == "" {
		dir = "."
	}
	dir = filepath.Clean(dir)
	// #nosec G703 -- path comes from kubelet/operator env inside the purge Job pod; leaf dir is Lstat-checked and confined with os.OpenRoot (+ ..data dirfd). Parent symlinks (e.g. /var/run -> /run) remain allowed for real kubelet mounts.
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, &PurgeError{Step: "file read", Status: "must reside in a non-symlink directory"}
	}
	baseRoot, err := os.OpenRoot(dir)
	if err != nil {
		return nil, &PurgeError{Step: "file read", Status: "failed"}
	}
	defer func() { _ = baseRoot.Close() }()

	readRoot := baseRoot
	if dataInfo, err := baseRoot.Lstat("..data"); err == nil {
		if dataInfo.Mode()&os.ModeSymlink == 0 {
			return nil, &PurgeError{Step: "file read", Status: "encountered invalid mount layout"}
		}
		dataRoot, err := baseRoot.OpenRoot("..data")
		if err != nil {
			return nil, &PurgeError{Step: "file read", Status: "rejected escaping mount"}
		}
		defer func() { _ = dataRoot.Close() }()
		readRoot = dataRoot
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, &PurgeError{Step: "file read", Status: "failed"}
	}

	fi, err := readRoot.Lstat(base)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, &PurgeError{Step: "file read", Status: "must be a regular non-symlink file"}
	}
	f, err := readRoot.Open(base)
	if err != nil {
		return nil, &PurgeError{Step: "file read", Status: "failed"}
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(fi, st) {
		return nil, &PurgeError{Step: "file read", Status: "changed during read"}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, &PurgeError{Step: "file read", Status: "failed"}
	}
	if int64(len(data)) > maxBytes {
		return nil, &PurgeError{Step: "file read", Status: "exceeded size limit"}
	}
	return data, nil
}
