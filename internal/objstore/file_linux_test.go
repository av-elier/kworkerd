//go:build linux

package objstore

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadPinnedRegularFileLinuxSymlinksAndNonRegular(t *testing.T) {
	// 1. Valid kubelet ..data projected layout: leaf symlink -> ..data/secret.
	mountDir := t.TempDir()
	genDir := filepath.Join(mountDir, "..2026_12_26_00_00_00.1")
	if err := os.Mkdir(genDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(genDir, "secret"), []byte("pinned-ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..2026_12_26_00_00_00.1", filepath.Join(mountDir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/secret", filepath.Join(mountDir, "secret")); err != nil {
		t.Fatal(err)
	}
	data, err := readPinnedRegularFile(filepath.Join(mountDir, "secret"), 64)
	if err != nil || string(data) != "pinned-ok" {
		t.Fatalf("valid ..data read = (%q, %v)", string(data), err)
	}

	// 2. Escaping ..data symlink rejected.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("escaped"), 0o600); err != nil {
		t.Fatal(err)
	}
	escDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(escDir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/secret", filepath.Join(escDir, "secret")); err != nil {
		t.Fatal(err)
	}
	if _, err := readPinnedRegularFile(filepath.Join(escDir, "secret"), 64); err == nil {
		t.Fatal("expected escaping ..data rejection")
	}

	// 3. Direct symlink without ..data rejected.
	plainDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(plainDir, "real"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(plainDir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := readPinnedRegularFile(filepath.Join(plainDir, "link"), 64); err == nil {
		t.Fatal("expected direct symlink rejection")
	}

	// 4. Symlink inside ..data rejected.
	inDataDir := t.TempDir()
	inGen := filepath.Join(inDataDir, "..gen")
	if err := os.Mkdir(inGen, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inGen, "real"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(inGen, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..gen", filepath.Join(inDataDir, "..data")); err != nil {
		t.Fatal(err)
	}
	if _, err := readPinnedRegularFile(filepath.Join(inDataDir, "link"), 64); err == nil {
		t.Fatal("expected symlink inside ..data rejection")
	}

	// 5. Non-regular FIFO and directory rejected.
	fifo := filepath.Join(plainDir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPinnedRegularFile(fifo, 64); err == nil {
		t.Fatal("expected FIFO rejection")
	}
	if _, err := readPinnedRegularFile(plainDir, 64); err == nil {
		t.Fatal("expected directory rejection")
	}

	// 6. Oversize rejected.
	big := filepath.Join(plainDir, "big")
	if err := os.WriteFile(big, bytes.Repeat([]byte("a"), 65), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPinnedRegularFile(big, 64); err == nil {
		t.Fatal("expected oversize rejection")
	}

	// 7. Non-symlink ..data file rejected.
	badDataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDataDir, "..data"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDataDir, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPinnedRegularFile(filepath.Join(badDataDir, "secret"), 64); err == nil {
		t.Fatal("expected non-symlink ..data rejection")
	}
}
