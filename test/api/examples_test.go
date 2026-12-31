package api

import (
	"testing"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestCRDsInstall checks that the handwritten CRDs are accepted by a real API
// server. envtest.Start fails the test with the CRD file and the API server's
// reason when one of them is rejected or does not become established.
func TestCRDsInstall(t *testing.T) {
	if harness == nil {
		t.Fatal("the control plane did not start")
	}
}

// TestExamplesApply checks that every published example is accepted by the
// published CRDs. No controller runs: admission is all that is checked.
func TestExamplesApply(t *testing.T) {
	files, err := envtest.ExampleFiles()
	if err != nil {
		t.Fatal(err)
	}
	h := harness
	applied := 0
	for _, file := range files {
		result, err := h.ApplyFile(t.Context(), file)
		if err != nil {
			t.Fatalf("applying %s: %v", file, err)
		}
		if result.Parsed == 0 {
			t.Fatalf("%s holds no document", file)
		}
		t.Logf("%s: %d documents applied", file, result.Applied)
		applied += result.Applied
	}
	t.Logf("%d documents applied from %d files", applied, len(files))
	// Also validate nested PR-preview examples against the real API server.
	for _, nested := range []string{
		"examples/pr-previews/preview-rbac.yaml",
		"examples/pr-previews/worker-preview.yaml",
	} {
		result, err := h.ApplyFile(t.Context(), nested)
		if err != nil {
			t.Fatalf("applying %s: %v", nested, err)
		}
		if result.Parsed == 0 {
			t.Fatalf("%s holds no document", nested)
		}
		t.Logf("%s: %d documents applied", nested, result.Applied)
	}
}
