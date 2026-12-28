package stager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

type tarItem struct {
	name     string
	typeflag byte
	body     string
	pax      map[string]string
}

func rawTarHeader(name string, typeflag byte, size int64) [512]byte {
	var h [512]byte
	copy(h[0:100], name)
	copy(h[100:108], "0000644\x00")
	copy(h[108:116], "0000000\x00")
	copy(h[116:124], "0000000\x00")
	copy(h[124:136], fmt.Sprintf("%011o\x00", size))
	copy(h[136:148], "00000000000\x00")
	copy(h[148:156], "        ")
	h[156] = typeflag
	copy(h[257:263], "ustar\x00")
	copy(h[263:265], "00")
	var sum int64
	for _, b := range h {
		sum += int64(b)
	}
	copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return h
}

func makeLayerBlob(t *testing.T, items []tarItem, gz bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	var out *gzip.Writer
	var tw *tar.Writer
	if gz {
		out = gzip.NewWriter(&buf)
		tw = tar.NewWriter(out)
	} else {
		tw = tar.NewWriter(&buf)
	}
	for _, it := range items {
		tf := it.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		if len(it.pax) > 0 {
			// tar.Writer silently drops GNU.sparse.* keys, so emit a raw ustar
			// TypeXHeader block directly before the entry header.
			keys := make([]string, 0, len(it.pax))
			for k := range it.pax {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var payload string
			for _, k := range keys {
				s := fmt.Sprintf(" %s=%s\n", k, it.pax[k])
				n := len(s) + 1
				for {
					p := fmt.Sprintf("%d%s", n, s)
					if len(p) == n {
						payload += p
						break
					}
					n = len(p)
				}
			}
			if err := tw.Flush(); err != nil {
				t.Fatal(err)
			}
			xh := rawTarHeader("PaxHeader/"+it.name, tar.TypeXHeader, int64(len(payload)))
			var raw bytes.Buffer
			raw.Write(xh[:])
			raw.WriteString(payload)
			if rem := len(payload) % 512; rem != 0 {
				raw.Write(make([]byte, 512-rem))
			}
			fh := rawTarHeader(it.name, tf, int64(len(it.body)))
			raw.Write(fh[:])
			raw.WriteString(it.body)
			if rem := len(it.body) % 512; rem != 0 {
				raw.Write(make([]byte, 512-rem))
			}
			if gz {
				if _, err := out.Write(raw.Bytes()); err != nil {
					t.Fatal(err)
				}
			} else {
				buf.Write(raw.Bytes())
			}
			continue
		}
		hdr := &tar.Header{
			Name:     it.name,
			Typeflag: tf,
			Mode:     0o644,
			Size:     int64(len(it.body)),
		}
		if tf == tar.TypeDir {
			hdr.Mode = 0o755
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg || tf == '\x00' {
			if _, err := tw.Write([]byte(it.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if out != nil {
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

func runExtract(t *testing.T, stageRoot, tmpRoot *os.Root, blob []byte, gz bool, st *extractState) error {
	t.Helper()
	name := "blob-" + randomHex8()
	if err := tmpRoot.WriteFile(name, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tmpRoot.Remove(name) }()
	comp := compressNone
	if gz {
		comp = compressGzip
	}
	return extractLayer(tmpRoot, name, comp, stageRoot, st)
}

func TestExtractLayerWhiteoutsAndReplacement(t *testing.T) {
	tmpDir := t.TempDir()
	stageDir := t.TempDir()
	tmpRoot, err := os.OpenRoot(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tmpRoot.Close() }()
	stageRoot, err := os.OpenRoot(stageDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stageRoot.Close() }()

	st := &extractState{limit: 1 << 20}

	// Layer 1: base files, nested dir under assets/, and a file that becomes a dir.
	l1 := makeLayerBlob(t, []tarItem{
		{name: "keep.txt", body: "v1"},
		{name: "del.txt", body: "bye"},
		{name: "assets/", typeflag: tar.TypeDir},
		{name: "assets/old.js", body: "old"},
		{name: "assets/sub/", typeflag: tar.TypeDir},
		{name: "assets/sub/deep.js", body: "deep"},
		{name: "morph", body: "file-to-dir"},
		{name: "dirmorph/", typeflag: tar.TypeDir},
		{name: "dirmorph/child", body: "x"},
	}, true)
	if err := runExtract(t, stageRoot, tmpRoot, l1, true, st); err != nil {
		t.Fatalf("layer 1 failed: %v", err)
	}

	// Layer 2: named whiteout, OUT-OF-ORDER opaque whiteout (new file listed BEFORE .wh..wh..opq!),
	// file->dir replacement, dir->file replacement.
	l2 := makeLayerBlob(t, []tarItem{
		{name: "keep.txt", body: "v2"},
		{name: ".wh.del.txt"},
		{name: "assets/new.js", body: "new"},
		{name: "assets/.wh..wh..opq"},
		{name: "morph/", typeflag: tar.TypeDir},
		{name: "morph/inside.txt", body: "ok"},
		{name: "dirmorph", body: "dir-to-file"},
	}, true)
	if err := runExtract(t, stageRoot, tmpRoot, l2, true, st); err != nil {
		t.Fatalf("layer 2 failed: %v", err)
	}

	assertContent := func(rel, want string) {
		t.Helper()
		// #nosec G304 -- test reads extracted file from t.TempDir().
		b, err := os.ReadFile(filepath.Join(stageDir, filepath.FromSlash(rel)))
		if err != nil || string(b) != want {
			t.Fatalf("%s = (%q, %v), want %q", rel, string(b), err, want)
		}
	}
	assertGone := func(rel string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(stageDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", rel, err)
		}
	}
	assertContent("keep.txt", "v2")
	assertGone("del.txt")
	assertGone("assets/old.js")
	assertGone("assets/sub")
	assertGone("assets/sub/deep.js")
	assertContent("assets/new.js", "new")
	assertGone("assets/.wh..wh..opq")
	assertGone(".wh.del.txt")
	assertContent("morph/inside.txt", "ok")
	assertContent("dirmorph", "dir-to-file")
}

func TestExtractLayerRejectsUnsafeEntriesAndBombs(t *testing.T) {
	tmpDir := t.TempDir()
	tmpRoot, err := os.OpenRoot(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tmpRoot.Close() }()

	unsafeCases := []struct {
		name  string
		items []tarItem
	}{
		{"symlink", []tarItem{{name: "link", typeflag: tar.TypeSymlink}}},
		{"hardlink", []tarItem{{name: "hl", typeflag: tar.TypeLink}}},
		{"char device", []tarItem{{name: "dev", typeflag: tar.TypeChar}}},
		{"block device", []tarItem{{name: "blk", typeflag: tar.TypeBlock}}},
		{"fifo", []tarItem{{name: "pipe", typeflag: tar.TypeFifo}}},
		{"gnu sparse type", []tarItem{{name: "sp", typeflag: tar.TypeGNUSparse}}},
		{"pax sparse 1.0", []tarItem{{name: "sp", body: "0\n" + strings.Repeat("\x00", 510), pax: map[string]string{"GNU.sparse.major": "1", "GNU.sparse.minor": "0", "GNU.sparse.name": "sp", "GNU.sparse.realsize": "1024"}}}},
		{"pax sparse 0.1", []tarItem{{name: "sp", pax: map[string]string{"GNU.sparse.name": "sp", "GNU.sparse.realsize": "1024"}}}},
		{"abs path", []tarItem{{name: "/abs.js", body: "x"}}},
		{"dotdot path", []tarItem{{name: "../evil.js", body: "x"}}},
		{"nested dotdot", []tarItem{{name: "a/../b.js", body: "x"}}},
		{"backslash", []tarItem{{name: `a\b.js`, body: "x"}}},
		{"drive prefix", []tarItem{{name: "C:a.js", body: "x"}}},
		{"encoded traversal", []tarItem{{name: "%2e%2e/a.js", body: "x"}}},
		{"control char", []tarItem{{name: "a\x01b.js", body: "x"}}},
		{"empty whiteout target", []tarItem{{name: ".wh."}}},
		{"dot whiteout", []tarItem{{name: ".wh.."}}},
		{"dotdot whiteout", []tarItem{{name: ".wh..."}}},
		{"nested whiteout prefix", []tarItem{{name: ".wh..wh.foo"}}},
		{"non-empty whiteout", []tarItem{{name: ".wh.foo", body: "x"}}},
		{"non-empty opaque whiteout", []tarItem{{name: ".wh..wh..opq", body: "x"}}},
		{"same-layer dir/file conflict", []tarItem{{name: "x/", typeflag: tar.TypeDir}, {name: "x", body: "f"}}},
		{"same-layer file-as-parent conflict", []tarItem{{name: "a", body: "f"}, {name: "a/b", body: "g"}}},
		{"excess depth", []tarItem{{name: strings.Repeat("a/", MaxArchiveDepth+1) + "f.js", body: "x"}}},
	}
	for _, tc := range unsafeCases {
		t.Run(tc.name, func(t *testing.T) {
			stageDir := t.TempDir()
			stageRoot, err := os.OpenRoot(stageDir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stageRoot.Close() }()
			blob := makeLayerBlob(t, tc.items, false)
			err = runExtract(t, stageRoot, tmpRoot, blob, false, &extractState{limit: 1 << 20})
			if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitFailed {
				t.Fatalf("%s exit code = %d, want ExitFailed (1) (err=%v)", tc.name, got, err)
			}
		})
	}

	t.Run("direct gzip bomb fails ExitBundleTooLarge", func(t *testing.T) {
		cs := &countingStream{r: strings.NewReader(strings.Repeat("Z", 1024)), remaining: 64}
		buf := make([]byte, 512)
		if _, err := cs.Read(buf); stagercontract.ExitCodeOf(err) != stagercontract.ExitBundleTooLarge || !cs.overflow {
			t.Fatalf("countingStream read err=%v overflow=%v, want ExitBundleTooLarge and overflow=true", err, cs.overflow)
		}
		stageDir := t.TempDir()
		stageRoot, err := os.OpenRoot(stageDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stageRoot.Close() }()
		bomb := makeLayerBlob(t, []tarItem{{name: "big.js", body: strings.Repeat("A", 65536)}}, true)
		err = runExtract(t, stageRoot, tmpRoot, bomb, true, &extractState{limit: 4096})
		if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitBundleTooLarge {
			t.Fatalf("gzip bomb exit code = %d, want 12 (err=%v)", got, err)
		}
	})

	t.Run("2-layer whiteout bomb fails ExitBundleTooLarge", func(t *testing.T) {
		stageDir := t.TempDir()
		stageRoot, err := os.OpenRoot(stageDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stageRoot.Close() }()
		st := &extractState{limit: 6144}
		l1 := makeLayerBlob(t, []tarItem{{name: "big.js", body: strings.Repeat("A", 3000)}}, true)
		if err := runExtract(t, stageRoot, tmpRoot, l1, true, st); err != nil {
			t.Fatalf("layer 1 unexpectedly failed: %v", err)
		}
		l2 := makeLayerBlob(t, []tarItem{{name: ".wh.big.js"}, {name: "big2.js", body: strings.Repeat("B", 3000)}}, true)
		if err := runExtract(t, stageRoot, tmpRoot, l2, true, st); stagercontract.ExitCodeOf(err) != stagercontract.ExitBundleTooLarge {
			t.Fatalf("2-layer whiteout bomb exit code = %d, want 12 (err=%v)", stagercontract.ExitCodeOf(err), err)
		}
	})

	t.Run("global entry cap enforced", func(t *testing.T) {
		stageDir := t.TempDir()
		stageRoot, err := os.OpenRoot(stageDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stageRoot.Close() }()
		st := &extractState{limit: 1 << 20, totalEntries: MaxArchiveEntries}
		blob := makeLayerBlob(t, []tarItem{{name: "one.js", body: "x"}}, false)
		if err := runExtract(t, stageRoot, tmpRoot, blob, false, st); stagercontract.ExitCodeOf(err) != stagercontract.ExitFailed {
			t.Fatalf("entry cap exit code = %d, want 1 (err=%v)", stagercontract.ExitCodeOf(err), err)
		}
	})
}
