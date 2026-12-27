package crdcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	yamlv3 "go.yaml.in/yaml/v3"
)

// A Diff is the difference between two directories of CRD manifests, by
// CRD name. Schema differences change what the API server accepts or
// stores; description differences change only documentation.
type Diff struct {
	// Schema holds one line per difference in a keyword other than
	// description.
	Schema []string
	// Descriptions holds one line per description that differs.
	Descriptions []string
	// Files names a CRD that exists in only one of the directories.
	Files []string
}

// Empty reports whether the directories hold the same CRDs.
func (d Diff) Empty() bool {
	return len(d.Schema) == 0 && len(d.Descriptions) == 0 && len(d.Files) == 0
}

// toolVersionAnnotation is added by controller-gen and says which version
// generated the file. It is not part of the contract.
const toolVersionAnnotation = "controller-gen.kubebuilder.io/version"

// upstreamDescribed are the properties whose description the generator
// takes from the upstream Go types.
var upstreamDescribed = map[string]bool{"apiVersion": true, "kind": true}

// setLists are the lists whose order carries no meaning.
var setLists = map[string]bool{"required": true, "x-kubernetes-validations": true}

// DiffDirs compares the CRDs of two directories, matched by CRD name.
// Either directory may hold a CRD the other lacks; that is reported under
// Files.
func DiffDirs(dirA, dirB string) (Diff, error) {
	var d Diff
	crdA, err := crdsOf(dirA)
	if err != nil {
		return d, err
	}
	crdB, err := crdsOf(dirB)
	if err != nil {
		return d, err
	}
	names := make([]string, 0, len(crdA)+len(crdB))
	seen := map[string]bool{}
	for name := range crdA {
		names = append(names, name)
		seen[name] = true
	}
	for name := range crdB {
		if !seen[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		a, okA := crdA[name]
		b, okB := crdB[name]
		switch {
		case !okA:
			d.Files = append(d.Files, fmt.Sprintf("%s is only in %s (%s)", name, dirB, filepath.Base(b.path)))
		case !okB:
			d.Files = append(d.Files, fmt.Sprintf("%s is only in %s (%s)", name, dirA, filepath.Base(a.path)))
		default:
			d.compare(name, a, b)
		}
	}
	return d, nil
}

// DiffNodes compares two CRD documents. It is what DiffDirs runs on each
// pair of files, and what the tests run on small documents.
func DiffNodes(name string, a, b *yamlv3.Node) Diff {
	var d Diff
	d.compare(name, crdFile{node: a.Content[0], path: "a"}, crdFile{node: b.Content[0], path: "b"})
	return d
}

type crdFile struct {
	node *yamlv3.Node
	path string
}

func crdsOf(dir string) (map[string]crdFile, error) {
	paths, err := CRDPaths(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]crdFile{}
	for _, path := range paths {
		// #nosec G304 -- CLI/library inspects caller-supplied CRD manifest path.
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		// A file must hold one document: a second one would be read by
		// some tools and ignored by others.
		var doc *yamlv3.Node
		docs := 0
		dec := yamlv3.NewDecoder(bytes.NewReader(data))
		for {
			var node yamlv3.Node
			err := dec.Decode(&node)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			if len(node.Content) == 0 || isNullScalar(node.Content[0]) {
				continue
			}
			docs++
			doc = &node
		}
		if docs != 1 {
			return nil, fmt.Errorf("%s: expected exactly one YAML document, found %d", path, docs)
		}
		if doc.Content[0].Kind != yamlv3.MappingNode {
			return nil, fmt.Errorf("%s: not a YAML mapping", path)
		}
		if err := checkKeys(doc.Content[0]); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		name := stringValue(doc.Content[0], "metadata", "name")
		if name == "" {
			return nil, fmt.Errorf("%s: no metadata.name", path)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("%s: %s is declared twice in %s", path, name, dir)
		}
		out[name] = crdFile{node: doc.Content[0], path: path}
	}
	return out, nil
}

func (d *Diff) compare(name string, a, b crdFile) {
	prefix := name + ": "
	d.walk(prefix, "", a.node, b.node)
}

// isText reports whether a node is a plain string scalar.
func isText(n *yamlv3.Node) bool {
	return n.Kind == yamlv3.ScalarNode && n.Tag == "!!str"
}

// checkKeys fails when a mapping holds a key twice, which a comparison
// would otherwise hide.
func checkKeys(n *yamlv3.Node) error {
	switch n.Kind {
	case yamlv3.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			for j := i + 2; j+1 < len(n.Content); j += 2 {
				if n.Content[i].Value == n.Content[j].Value {
					return fmt.Errorf("the key %q is set twice", n.Content[i].Value)
				}
			}
		}
		for _, child := range n.Content {
			if err := checkKeys(child); err != nil {
				return err
			}
		}
	case yamlv3.SequenceNode:
		for _, child := range n.Content {
			if err := checkKeys(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// walk compares two nodes. path is the path of the nodes, built from keys
// and indexes, such as spec.versions.0.schema.openAPIV3Schema.properties.spec.
func (d *Diff) walk(prefix, path string, a, b *yamlv3.Node) {
	if a == nil || b == nil {
		d.add(prefix, path, "present", describe(a), describe(b))
		return
	}
	if a.Kind != b.Kind {
		d.add(prefix, path, "kind", describe(a), describe(b))
		return
	}
	switch a.Kind {
	case yamlv3.MappingNode:
		am, bm := mapping(a), mapping(b)
		for _, key := range unionKeys(am, bm) {
			child := path + "." + key
			if key == "description" {
				// Only the apiVersion and kind of the object carry a
				// description that the generator takes from upstream.
				if upstreamDescribed[lastKey(path)] && strings.HasSuffix(path, ".openAPIV3Schema.properties."+lastKey(path)) {
					continue
				}
				an, bn := am[key], bm[key]
				if an == nil || bn == nil || !isText(an) || !isText(bn) {
					d.add(prefix, child, "description", describe(an), describe(bn))
					continue
				}
				av, bv := normalizeSpace(an.Value), normalizeSpace(bn.Value)
				if av != bv {
					d.Descriptions = append(d.Descriptions, fmt.Sprintf("%s%s: description differs:\n    a: %s\n    b: %s", prefix, path, av, bv))
				}
				continue
			}
			if key == toolVersionAnnotation && path == ".metadata.annotations" {
				continue
			}
			d.walk(prefix, child, am[key], bm[key])
		}
	case yamlv3.SequenceNode:
		if setLists[lastKey(path)] {
			d.compareSet(prefix, path, a, b)
			return
		}
		if len(a.Content) != len(b.Content) {
			d.add(prefix, path, "length", fmt.Sprint(len(a.Content)), fmt.Sprint(len(b.Content)))
			return
		}
		for i := range a.Content {
			d.walk(prefix, fmt.Sprintf("%s.%d", path, i), a.Content[i], b.Content[i])
		}
	case yamlv3.ScalarNode:
		if a.Tag != b.Tag || a.Value != b.Value {
			d.add(prefix, path, lastKey(path), describe(a), describe(b))
		}
	default:
		d.add(prefix, path, "kind", describe(a), describe(b))
	}
}

// compareSet compares two lists whose order carries no meaning. A changed
// entry is one difference, whatever it is in each list.
func (d *Diff) compareSet(prefix, path string, a, b *yamlv3.Node) {
	as, bs := strings.Join(canonicalList(a), "; "), strings.Join(canonicalList(b), "; ")
	if as != bs {
		d.add(prefix, path, "entries", as, bs)
	}
}

func (d *Diff) add(prefix, path, keyword, a, b string) {
	d.Schema = append(d.Schema, fmt.Sprintf("%s%s: %s differs:\n    a: %s\n    b: %s", prefix, path, keyword, a, b))
}

func mapping(n *yamlv3.Node) map[string]*yamlv3.Node {
	out := map[string]*yamlv3.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		out[n.Content[i].Value] = n.Content[i+1]
	}
	return out
}

func unionKeys(a, b map[string]*yamlv3.Node) []string {
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func lastKey(path string) string {
	parts := strings.Split(path, ".")
	return parts[len(parts)-1]
}

func describe(n *yamlv3.Node) string {
	if n == nil {
		return "(absent)"
	}
	data, err := yamlv3.Marshal(n)
	if err != nil {
		return n.Value
	}
	return strings.TrimSpace(string(data))
}

// canonicalList returns the items of a list as JSON, sorted, so that the
// comparison ignores comments, quoting, and line folding.
func canonicalList(n *yamlv3.Node) []string {
	out := make([]string, 0, len(n.Content))
	for _, item := range n.Content {
		var value any
		if err := item.Decode(&value); err != nil {
			out = append(out, normalizeSpace(describe(item)))
			continue
		}
		data, err := json.Marshal(value)
		if err != nil {
			out = append(out, normalizeSpace(describe(item)))
			continue
		}
		out = append(out, string(data))
	}
	sort.Strings(out)
	return out
}

func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func stringValue(n *yamlv3.Node, keys ...string) string {
	for _, key := range keys {
		if n == nil || n.Kind != yamlv3.MappingNode {
			return ""
		}
		n = mapping(n)[key]
	}
	return stringValueNode(n)
}

func stringValueNode(n *yamlv3.Node) string {
	if n == nil || n.Kind != yamlv3.ScalarNode {
		return ""
	}
	return n.Value
}
