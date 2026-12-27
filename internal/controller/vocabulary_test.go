package controller

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// apiReferenceSection7 returns the text of section 7 of the API reference,
// which holds every reason the controllers write.
func apiReferenceSection7(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	path := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "docs", "api-reference.md"))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, "\n## 7. ")
	if start < 0 {
		t.Fatal("section 7 not found in the API reference")
	}
	end := strings.Index(text[start+1:], "\n## ")
	if end < 0 {
		return text[start:]
	}
	return text[start : start+1+end]
}

// TestVocabularyMatchesTheAPIReference requires that every reason constant
// appears in a Reason column of section 7, and that every reason there is
// a constant: the code and the document cannot drift apart unnoticed.
func TestVocabularyMatchesTheAPIReference(t *testing.T) {
	section := apiReferenceSection7(t)
	inDocument := map[string]bool{}
	token := regexp.MustCompile("`([A-Z][A-Za-z0-9]*)`")
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(line, "|")
		last := cells[len(cells)-2]
		for _, match := range token.FindAllStringSubmatch(last, -1) {
			inDocument[match[1]] = true
		}
	}
	for _, reason := range reasons {
		if !inDocument[reason] {
			t.Errorf("%s is a reason of the code and is not in section 7 of the API reference", reason)
		}
	}
	known := map[string]bool{}
	for _, reason := range reasons {
		known[reason] = true
	}
	for reason := range inDocument {
		if !known[reason] {
			t.Errorf("%s is a reason of section 7 of the API reference and is not a constant of the code", reason)
		}
	}
}
