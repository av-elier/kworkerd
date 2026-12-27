package crdcheck

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const crdDir = "../../api/kworkerd.io/v1alpha1"

// validCRD is the smallest CRD that passes the structural check.
const validCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.kworkerd.io
spec:
  group: kworkerd.io
  names:
    plural: widgets
    kind: Widget
  versions:
    - name: v1alpha1
      served: true
      storage: true
`

func TestCheckDirFindsBothCRDs(t *testing.T) {
	names, err := CheckDir(crdDir)
	if err != nil {
		t.Fatalf("CheckDir: %v", err)
	}
	want := []string{"clusterstores.kworkerd.io", "workers.kworkerd.io"}
	if !slices.Equal(names, want) {
		t.Fatalf("CRD names = %v, want %v", names, want)
	}
}

func TestCheckFileAcceptsWellFormedCRDs(t *testing.T) {
	// The file names are not fixed: walkthrough Step 1.3 replaces them.
	paths, err := CRDPaths(crdDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("found %d CRD files in %s, want 2", len(paths), crdDir)
	}
	for _, path := range paths {
		crd, err := CheckFile(path)
		if err != nil {
			t.Fatalf("CheckFile: %v", err)
		}
		if got := crd.StorageVersion(); got != "v1alpha1" {
			t.Fatalf("%s: storage version = %q, want v1alpha1", path, got)
		}
	}
}

func TestCheckFileRejectsMalformedCRDs(t *testing.T) {
	tests := map[string]struct {
		content string
		wantErr string
	}{
		"two documents":        {validCRD + "---\n" + validCRD, "expected exactly one YAML document, found 2"},
		"empty file":           {"# nothing here\n", "expected exactly one YAML document, found 0"},
		"invalid yaml":         {"apiVersion: [", "invalid YAML"},
		"wrong apiVersion":     {strings.Replace(validCRD, "apiextensions.k8s.io/v1\n", "apiextensions.k8s.io/v1beta1\n", 1), `apiVersion is "apiextensions.k8s.io/v1beta1"`},
		"wrong kind":           {strings.Replace(validCRD, "kind: CustomResourceDefinition", "kind: Deployment", 1), `kind is "Deployment"`},
		"foreign group":        {strings.Replace(validCRD, "group: kworkerd.io", "group: example.com", 1), `spec.group is "example.com"`},
		"name does not match":  {strings.Replace(validCRD, "name: widgets.kworkerd.io", "name: other.kworkerd.io", 1), `metadata.name is "other.kworkerd.io", want "widgets.kworkerd.io"`},
		"no plural":            {strings.Replace(validCRD, "    plural: widgets\n", "", 1), "spec.names must set plural and kind"},
		"no versions":          {strings.Replace(validCRD, "  versions:\n    - name: v1alpha1\n      served: true\n      storage: true\n", "", 1), "found 0 storage versions"},
		"two storage versions": {validCRD + "    - name: v1\n      served: true\n      storage: true\n", "found 2 storage versions"},
		"no storage version":   {strings.Replace(validCRD, "      storage: true", "      storage: false", 1), "found 0 storage versions"},
		"storage not served":   {strings.Replace(validCRD, "      served: true", "      served: false", 1), "must be served"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crd.yaml")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := CheckFile(path); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("CheckFile error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// A document without content, such as a trailing `---`, is not a document.
func TestCheckFileSkipsEmptyDocuments(t *testing.T) {
	for name, content := range map[string]string{
		"trailing separator":     validCRD + "---\n",
		"empty document between": validCRD + "---\n# comment only\n---\n",
		"comment only after":     validCRD + "# nothing follows\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crd.yaml")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := CheckFile(path); err != nil {
				t.Fatalf("CheckFile: %v, want no error", err)
			}
		})
	}
}

func TestCheckDirRejectsEmptyDirectory(t *testing.T) {
	if _, err := CheckDir(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no CRD files") {
		t.Fatalf("CheckDir error = %v, want it to report that there are no CRD files", err)
	}
	// A directory that holds only a kustomization file holds no CRD.
	only := t.TempDir()
	if err := os.WriteFile(filepath.Join(only, "kustomization.yaml"), []byte("resources: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckDir(only); err == nil || !strings.Contains(err.Error(), "no CRD files") {
		t.Fatalf("CheckDir error = %v, want it to ignore the kustomization file", err)
	}
}
