package envtest

import (
	"regexp"
	"testing"
)

func TestReadDocumentsSkipsEmptyDocuments(t *testing.T) {
	stream := `apiVersion: v1
kind: ConfigMap
metadata:
  name: first
---
# a comment is not a document
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: second
---
`
	docs, err := readDocuments([]byte(stream))
	if err != nil {
		t.Fatalf("readDocuments: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("got %d documents, want 2", len(docs))
	}
	for i, want := range []string{"first", "second"} {
		if got := docs[i].GetName(); got != want {
			t.Fatalf("document %d is named %q, want %q", i, got, want)
		}
	}
}

func TestReadDocumentsRejectsInvalidYAML(t *testing.T) {
	if _, err := readDocuments([]byte("key: [unterminated\n")); err == nil {
		t.Fatal("readDocuments accepted invalid YAML")
	}
}

func TestUniqueName(t *testing.T) {
	seen := map[string]bool{}
	pattern := regexp.MustCompile(`^[a-z0-9-]+$`)
	for i := 0; i < 1000; i++ {
		name := UniqueName("wk")
		if seen[name] {
			t.Fatalf("UniqueName returned %q twice", name)
		}
		seen[name] = true
		if !pattern.MatchString(name) {
			t.Fatalf("UniqueName returned %q, which is not a lowercase DNS label", name)
		}
	}
	// A 32-character prefix must still fit the 50-character limit of Worker names.
	name := UniqueName("abcdefghijklmnopqrstuvwxyzabcdef")
	if len(name) > 50 {
		t.Fatalf("name has %d characters, want at most 50: %s", len(name), name)
	}
}
