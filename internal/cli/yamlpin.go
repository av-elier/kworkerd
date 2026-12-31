package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// PinManifestResult describes the byte-surgical update applied to a Worker YAML
// manifest (or previewed under dry-run/diff).
type PinManifestResult struct {
	Path        string
	WorkerName  string
	OldRef      string
	NewRef      string
	Changed     bool
	UpdatedBody []byte
}

// PinManifestReference locates spec.source.oci.reference inside the matching
// kworkerd.io/... Worker YAML document using go.yaml.in/yaml/v3 node
// coordinates and replaces only that scalar span in raw, preserving all
// comments, blank lines, quotes, indentation, and CRLF/LF endings byte-for-byte.
// Rejects anchors/aliases, block scalars, and ambiguous multi-document files.
func PinManifestReference(raw []byte, workerName, newRef string) (PinManifestResult, error) {
	if !ociPinnedRefPattern.MatchString(newRef) {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "pinned OCI reference must use @sha256:<64-hex>"}
	}
	docs, err := parseAllYAMLDocs(raw)
	if err != nil {
		return PinManifestResult{}, err
	}
	var matches []*yaml.Node
	var matchedNames []string
	for _, doc := range docs {
		if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode {
			continue
		}
		apiVer := scalarValueAt(root, "apiVersion")
		kind := scalarValueAt(root, "kind")
		if !strings.HasPrefix(apiVer, "kworkerd.io/") || kind != "Worker" {
			continue
		}
		name := scalarValueAt(root, "metadata", "name")
		if workerName != "" && name != workerName {
			continue
		}
		matches = append(matches, root)
		matchedNames = append(matchedNames, name)
	}
	if len(matches) == 0 {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "no matching kworkerd Worker document found in manifest"}
	}
	if len(matches) > 1 {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "manifest contains multiple Worker documents; pass --worker-name to select one"}
	}

	target := findNodePath(matches[0], "spec", "source", "oci", "reference")
	if target == nil {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "manifest Worker document has no spec.source.oci.reference field"}
	}
	if target.Kind != yaml.ScalarNode || target.Tag != "!!str" {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "spec.source.oci.reference must be a string scalar"}
	}
	if target.Anchor != "" {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "spec.source.oci.reference must not use a YAML anchor"}
	}
	if target.Style == yaml.LiteralStyle || target.Style == yaml.FoldedStyle {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "spec.source.oci.reference must not use a block scalar style"}
	}
	if hasAliasOrAnchorInPath(matches[0], "spec", "source", "oci", "reference") {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "YAML anchors or aliases are not allowed along spec.source.oci.reference"}
	}

	res := PinManifestResult{
		WorkerName: matchedNames[0],
		OldRef:     target.Value,
		NewRef:     newRef,
	}
	if target.Value == newRef {
		res.UpdatedBody = append([]byte(nil), raw...)
		return res, nil
	}

	updated, err := replaceScalarAtLineCol(raw, target, newRef)
	if err != nil {
		return PinManifestResult{}, err
	}

	// Post-condition: re-parse and verify the exact field equals newRef.
	postDocs, err := parseAllYAMLDocs(updated)
	if err != nil {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "surgical YAML edit produced invalid YAML"}
	}
	verified := false
	for _, d := range postDocs {
		if d.Kind != yaml.DocumentNode || len(d.Content) == 0 {
			continue
		}
		root := d.Content[0]
		if !strings.HasPrefix(scalarValueAt(root, "apiVersion"), "kworkerd.io/") || scalarValueAt(root, "kind") != "Worker" {
			continue
		}
		if res.WorkerName != "" && scalarValueAt(root, "metadata", "name") != res.WorkerName {
			continue
		}
		if got := scalarValueAt(root, "spec", "source", "oci", "reference"); got == newRef {
			verified = true
			break
		}
	}
	if !verified {
		return PinManifestResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "surgical YAML edit failed post-condition check"}
	}
	res.Changed = true
	res.UpdatedBody = updated
	return res, nil
}

func parseAllYAMLDocs(raw []byte) ([]*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "manifest is not valid YAML"}
		}
		docs = append(docs, &doc)
	}
	return docs, nil
}

func findNodePath(root *yaml.Node, path ...string) *yaml.Node {
	cur := root
	for _, seg := range path {
		if cur == nil || cur.Kind != yaml.MappingNode {
			return nil
		}
		var next *yaml.Node
		for i := 0; i+1 < len(cur.Content); i += 2 {
			k := cur.Content[i]
			if k.Kind == yaml.ScalarNode && k.Value == seg {
				next = cur.Content[i+1]
				break
			}
		}
		cur = next
	}
	return cur
}

func hasAliasOrAnchorInPath(root *yaml.Node, path ...string) bool {
	if root == nil || root.Anchor != "" {
		return true
	}
	cur := root
	for _, seg := range path {
		if cur == nil || cur.Kind == yaml.AliasNode || cur.Anchor != "" {
			return true
		}
		if cur.Kind != yaml.MappingNode {
			return false
		}
		var next *yaml.Node
		for i := 0; i+1 < len(cur.Content); i += 2 {
			if cur.Content[i].Kind == yaml.AliasNode || cur.Content[i].Anchor != "" {
				return true
			}
			if cur.Content[i].Value == seg {
				next = cur.Content[i+1]
				break
			}
		}
		if next != nil && (next.Kind == yaml.AliasNode || next.Anchor != "") {
			return true
		}
		cur = next
	}
	return false
}

func scalarValueAt(root *yaml.Node, path ...string) string {
	n := findNodePath(root, path...)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

func replaceScalarAtLineCol(raw []byte, node *yaml.Node, newVal string) ([]byte, error) {
	if node.Line <= 0 || node.Column <= 0 {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "missing YAML node position"}
	}
	// Find byte offset of line start while preserving CRLF/LF verbatim.
	lineStart := 0
	for l := 1; l < node.Line; l++ {
		idx := bytes.IndexByte(raw[lineStart:], '\n')
		if idx < 0 {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "YAML node line out of bounds"}
		}
		lineStart += idx + 1
	}
	lineEndRel := bytes.IndexByte(raw[lineStart:], '\n')
	lineEnd := len(raw)
	if lineEndRel >= 0 {
		lineEnd = lineStart + lineEndRel
	}
	line := raw[lineStart:lineEnd]
	// Strip trailing CR only for token scanning (re-preserved in raw[lineEnd:]).
	hasCR := len(line) > 0 && line[len(line)-1] == '\r'
	scanLine := line
	if hasCR {
		scanLine = line[:len(line)-1]
	}

	col := node.Column - 1
	if col < 0 || col > len(scanLine) {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "YAML node column out of bounds"}
	}

	var start, end int
	var replacement string
	switch node.Style {
	case yaml.DoubleQuotedStyle:
		if col >= len(scanLine) || scanLine[col] != '"' {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "unexpected YAML double-quoted token"}
		}
		start = col + 1
		end = -1
		for i := start; i < len(scanLine); i++ {
			if scanLine[i] == '\\' {
				i++
				continue
			}
			if scanLine[i] == '"' {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "unterminated double-quoted YAML reference"}
		}
		replacement = newVal
	case yaml.SingleQuotedStyle:
		if col >= len(scanLine) || scanLine[col] != '\'' {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "unexpected YAML single-quoted token"}
		}
		start = col + 1
		end = -1
		for i := start; i < len(scanLine); i++ {
			if scanLine[i] == '\'' {
				if i+1 < len(scanLine) && scanLine[i+1] == '\'' {
					i++
					continue
				}
				end = i
				break
			}
		}
		if end < 0 {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "unterminated single-quoted YAML reference"}
		}
		replacement = newVal
	default:
		// Plain scalar: node.Value must match verbatim at col.
		if !bytes.HasPrefix(scanLine[col:], []byte(node.Value)) {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "plain YAML reference token did not match raw bytes"}
		}
		start = col
		end = col + len(node.Value)
		replacement = newVal
	}

	var out bytes.Buffer
	out.Grow(len(raw) + len(replacement))
	out.Write(raw[:lineStart+start])
	out.WriteString(replacement)
	out.Write(raw[lineStart+end:])
	return out.Bytes(), nil
}

// FormatUnifiedLineDiff returns a compact line-level diff between oldBytes and
// newBytes suitable for `kworkerd deploy --diff`.
func FormatUnifiedLineDiff(path string, oldBytes, newBytes []byte) string {
	oldLines := strings.Split(strings.ReplaceAll(string(oldBytes), "\r\n", "\n"), "\n")
	newLines := strings.Split(strings.ReplaceAll(string(newBytes), "\r\n", "\n"), "\n")
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", path, path)
	n := len(oldLines)
	if len(newLines) > n {
		n = len(newLines)
	}
	for i := 0; i < n; i++ {
		var ol, nl string
		hasO := i < len(oldLines)
		hasN := i < len(newLines)
		if hasO {
			ol = oldLines[i]
		}
		if hasN {
			nl = newLines[i]
		}
		if hasO == hasN && ol == nl {
			continue
		}
		_, _ = fmt.Fprintf(&b, "@@ -%d,1 +%d,1 @@\n", i+1, i+1)
		if hasO {
			_, _ = fmt.Fprintf(&b, "-%s\n", ol)
		}
		if hasN {
			_, _ = fmt.Fprintf(&b, "+%s\n", nl)
		}
	}
	return b.String()
}

// writeFileAtomicConfined writes data atomically inside root via temp file +
// chmod + rename, rejecting symlink targets.
func writeFileAtomicConfined(dir, name string, data []byte, perm os.FileMode, overwrite bool) error {
	root, err := openCleanDirRoot(dir, "output directory")
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	if info, err := root.Lstat(name); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: name + " exists and is not a regular file"}
		}
		if !overwrite {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: name + " already exists (pass --force to overwrite)"}
		}
		perm = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to inspect target file"}
	}

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to allocate temp file name"}
	}
	tmpName := ".kworkerd-tmp-" + hex.EncodeToString(nonce[:])
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to create temp file"}
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to write temp file"}
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to set file permissions"}
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpName)
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to close temp file"}
	}
	if err := root.Rename(tmpName, name); err != nil {
		_ = root.Remove(tmpName)
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to install file atomically"}
	}
	return nil
}

// writeManifestFile atomically replaces manifestPath with data, refusing
// symlinks.
func writeManifestFile(manifestPath string, data []byte) error {
	clean := filepath.Clean(manifestPath)
	dir, base := filepath.Split(clean)
	if dir == "" {
		dir = "."
	}
	return writeFileAtomicConfined(dir, base, data, 0o644, true)
}
