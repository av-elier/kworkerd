package crdcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	yamlv3 "go.yaml.in/yaml/v3"
)

// smallCRD is a CRD with one schema keyword of each kind that the
// comparison must tell apart.
const smallCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.kworkerd.io
  annotations:
    kworkerd.io/spec-version: v1alpha1
spec:
  group: kworkerd.io
  names:
    kind: Widget
    listKind: WidgetList
    plural: widgets
    singular: widget
    shortNames:
      - wd
  scope: Namespaced
  versions:
    - name: v1alpha1
      served: true
      storage: true
      subresources:
        status: {}
        scale:
          specReplicasPath: .spec.replicas
          statusReplicasPath: .status.replicas
          labelSelectorPath: .status.selector
      additionalPrinterColumns:
        - name: Phase
          type: string
          jsonPath: .status.phase
        - name: Age
          type: date
          jsonPath: .metadata.creationTimestamp
      schema:
        openAPIV3Schema:
          type: object
          required:
            - spec
          x-kubernetes-validations:
            - rule: 'self.metadata.name.matches("^[a-z]+$")'
              message: name must be lowercase
          properties:
            apiVersion:
              type: string
              description: APIVersion defines the versioned schema.
            kind:
              type: string
            metadata:
              type: object
            spec:
              type: object
              description: >-
                The desired state. It is
                described here.
              required:
                - size
                - name
              x-kubernetes-validations:
                - rule: 'self.size <= 10'
                  message: size is too large
                - rule: 'self.name != ""'
                  message: name is empty
              properties:
                name:
                  type: string
                  pattern: '^[a-z]+$'
                  maxLength: 8
                  minLength: 1
                  default: widget
                size:
                  type: integer
                  minimum: 0
                  maximum: 10
                color:
                  type: string
                  enum:
                    - red
                    - blue
                tags:
                  type: object
                  maxProperties: 4
                  additionalProperties:
                    type: string
                peers:
                  type: array
                  maxItems: 2
                  items:
                    type: object
                    properties:
                      name:
                        type: string
                empty:
                  type: object
                  default: {}
            status:
              type: object
              properties:
                conditions:
                  type: array
                  x-kubernetes-list-type: map
                  x-kubernetes-list-map-keys:
                    - type
                  items:
                    type: object
                    required:
                      - type
                    properties:
                      type:
                        type: string
`

func parseCRD(t *testing.T, text string) *yamlv3.Node {
	t.Helper()
	var doc yamlv3.Node
	if err := yamlv3.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	return &doc
}

func diffOf(t *testing.T, a, b string) Diff {
	t.Helper()
	return DiffNodes("widgets.kworkerd.io", parseCRD(t, a), parseCRD(t, b))
}

// replace changes one piece of text and fails when it is not there exactly
// once, so that a test cannot pass because it changed nothing.
func replace(t *testing.T, text, old, new string) string {
	t.Helper()
	if strings.Count(text, old) != 1 {
		t.Fatalf("%q occurs %d times, want once", old, strings.Count(text, old))
	}
	return strings.Replace(text, old, new, 1)
}

func TestDiffIdenticalDocumentsAreEmpty(t *testing.T) {
	if d := diffOf(t, smallCRD, smallCRD); !d.Empty() {
		t.Fatalf("identical documents differ: schema %v, descriptions %v", d.Schema, d.Descriptions)
	}
}

// TestDiffSeesEveryKeyword changes one keyword at a time and requires one
// schema difference at the path of the keyword.
func TestDiffSeesEveryKeyword(t *testing.T) {
	cases := []struct {
		name string
		old  string
		new  string
		path string
	}{
		{"pattern", "pattern: '^[a-z]+$'\n", "pattern: '^[a-z-]+$'\n", ".properties.spec.properties.name.pattern"},
		{"maxLength", "maxLength: 8\n", "maxLength: 9\n", ".properties.spec.properties.name.maxLength"},
		{"minLength", "minLength: 1\n", "minLength: 2\n", ".properties.spec.properties.name.minLength"},
		{"default", "default: widget\n", "default: other\n", ".properties.spec.properties.name.default"},
		{"minimum", "minimum: 0\n", "minimum: 1\n", ".properties.spec.properties.size.minimum"},
		{"maximum", "maximum: 10\n", "maximum: 11\n", ".properties.spec.properties.size.maximum"},
		{"enum value", "                    - red\n", "                    - green\n", ".properties.spec.properties.color.enum.0"},
		{"enum entry removed", "                    - red\n                    - blue\n", "                    - red\n", ".properties.spec.properties.color.enum"},
		{"maxProperties", "maxProperties: 4\n", "maxProperties: 5\n", ".properties.spec.properties.tags.maxProperties"},
		{"maxItems", "maxItems: 2\n", "maxItems: 3\n", ".properties.spec.properties.peers.maxItems"},
		{"type", "                  type: integer\n", "                  type: number\n", ".properties.spec.properties.size.type"},
		{"required entry", "                - size\n                - name\n", "                - size\n", ".properties.spec.required"},
		{"rule message", "message: size is too large\n", "message: size is too big\n", ".properties.spec.x-kubernetes-validations"},
		{"rule text", "rule: 'self.size <= 10'", "rule: 'self.size <= 11'", ".properties.spec.x-kubernetes-validations"},
		{"rule removed", "                - rule: 'self.name != \"\"'\n                  message: name is empty\n", "", ".properties.spec.x-kubernetes-validations"},
		{"root rule", "rule: 'self.metadata.name.matches(\"^[a-z]+$\")'", "rule: 'true'", ".x-kubernetes-validations"},
		{"list type", "x-kubernetes-list-type: map\n", "x-kubernetes-list-type: atomic\n", ".properties.status.properties.conditions.x-kubernetes-list-type"},
		{"list key", "                    - type\n                  items:", "                    - other\n                  items:", ".properties.status.properties.conditions.x-kubernetes-list-map-keys"},
		{"scale path", "specReplicasPath: .spec.replicas", "specReplicasPath: .spec.count", ".spec.versions.0.subresources.scale.specReplicasPath"},
		{"status subresource", "        status: {}\n", "", ".spec.versions.0.subresources.status"},
		{"printer column", "jsonPath: .status.phase", "jsonPath: .status.other", ".spec.versions.0.additionalPrinterColumns.0.jsonPath"},
		{"served", "      served: true\n", "      served: false\n", ".spec.versions.0.served"},
		{"scope", "  scope: Namespaced\n", "  scope: Cluster\n", ".spec.scope"},
		{"short name", "      - wd\n", "      - wdg\n", ".spec.names.shortNames.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := diffOf(t, smallCRD, replace(t, smallCRD, tc.old, tc.new))
			if len(d.Schema) != 1 {
				t.Fatalf("changing %s reports %d schema differences, want 1:\n%s", tc.name, len(d.Schema), strings.Join(d.Schema, "\n"))
			}
			if !strings.Contains(d.Schema[0], tc.path) {
				t.Fatalf("the difference does not name %s:\n%s", tc.path, d.Schema[0])
			}
			if len(d.Descriptions) != 0 {
				t.Fatalf("changing %s reports a description difference", tc.name)
			}
		})
	}
}

// TestDiffIgnoresWhatCarriesNoMeaning pins what the comparison must not
// report.
func TestDiffIgnoresWhatCarriesNoMeaning(t *testing.T) {
	t.Run("order of a set", func(t *testing.T) {
		b := replace(t, smallCRD, "                - size\n                - name\n", "                - name\n                - size\n")
		b = replace(t, b, "                - rule: 'self.size <= 10'\n                  message: size is too large\n                - rule: 'self.name != \"\"'\n                  message: name is empty\n",
			"                - rule: 'self.name != \"\"'\n                  message: name is empty\n                - rule: 'self.size <= 10'\n                  message: size is too large\n")
		if d := diffOf(t, smallCRD, b); !d.Empty() {
			t.Fatalf("the order of a set is reported:\n%s", strings.Join(d.Schema, "\n"))
		}
	})
	t.Run("folding of a description", func(t *testing.T) {
		b := replace(t, smallCRD, "                The desired state. It is\n                described here.\n", "                The desired state. It is described\n                here.\n")
		if d := diffOf(t, smallCRD, b); !d.Empty() {
			t.Fatalf("the folding of a description is reported:\n%s", strings.Join(d.Descriptions, "\n"))
		}
	})
	t.Run("tool version annotation", func(t *testing.T) {
		b := replace(t, smallCRD, "    kworkerd.io/spec-version: v1alpha1\n", "    kworkerd.io/spec-version: v1alpha1\n    controller-gen.kubebuilder.io/version: v0.23.0\n")
		if d := diffOf(t, smallCRD, b); !d.Empty() {
			t.Fatalf("the tool version is reported:\n%s", strings.Join(d.Schema, "\n"))
		}
	})
	t.Run("upstream description of apiVersion", func(t *testing.T) {
		b := replace(t, smallCRD, "              description: APIVersion defines the versioned schema.\n", "")
		b = replace(t, b, "            kind:\n              type: string\n", "            kind:\n              type: string\n              description: Kind is a string value.\n")
		if d := diffOf(t, smallCRD, b); !d.Empty() {
			t.Fatalf("the upstream descriptions are reported:\n%s", strings.Join(d.Descriptions, "\n"))
		}
	})
	t.Run("comment", func(t *testing.T) {
		b := replace(t, smallCRD, "              x-kubernetes-validations:\n                - rule: 'self.size <= 10'", "              # a comment\n              x-kubernetes-validations:\n                - rule: 'self.size <= 10'")
		if d := diffOf(t, smallCRD, b); !d.Empty() {
			t.Fatalf("a comment is reported:\n%s", strings.Join(d.Schema, "\n"))
		}
	})
}

// TestDiffKeepsAbsentAndNullAndEmptyApart pins that the comparison reads
// nodes and not decoded values.
func TestDiffKeepsAbsentAndNullAndEmptyApart(t *testing.T) {
	absent := replace(t, smallCRD, "                empty:\n                  type: object\n                  default: {}\n", "")
	null := replace(t, smallCRD, "                empty:\n                  type: object\n                  default: {}\n", "                empty:\n                  type: object\n                  default: null\n")
	empty := replace(t, smallCRD, "                empty:\n                  type: object\n                  default: {}\n", "                empty:\n                  type: object\n")
	pairs := map[string][2]string{
		"absent and null":   {absent, null},
		"absent and empty":  {absent, empty},
		"null and empty":    {null, empty},
		"null and default":  {null, smallCRD},
		"empty and default": {empty, smallCRD},
	}
	for name, pair := range pairs {
		t.Run(name, func(t *testing.T) {
			d := diffOf(t, pair[0], pair[1])
			if len(d.Schema) != 1 || !strings.Contains(d.Schema[0], "properties.empty") {
				t.Fatalf("the pair is not told apart: %v", d.Schema)
			}
		})
	}
}

// TestDiffCountsRepeatedEntries pins that a list compared as a set still
// counts its entries.
func TestDiffCountsRepeatedEntries(t *testing.T) {
	b := replace(t, smallCRD, "                - size\n                - name\n", "                - size\n                - size\n                - name\n")
	d := diffOf(t, smallCRD, b)
	if len(d.Schema) != 1 || !strings.Contains(d.Schema[0], ".properties.spec.required") {
		t.Fatalf("a repeated entry is not reported: %v", d.Schema)
	}
}

// TestDiffReportsADescriptionAsItsOwnClass changes only the text of a
// description.
func TestDiffReportsADescriptionAsItsOwnClass(t *testing.T) {
	b := replace(t, smallCRD, "The desired state. It is\n                described here.", "The desired state of the widget.")
	d := diffOf(t, smallCRD, b)
	if len(d.Schema) != 0 || len(d.Descriptions) != 1 {
		t.Fatalf("a changed description reports schema %v and descriptions %v", d.Schema, d.Descriptions)
	}
	if !strings.Contains(d.Descriptions[0], ".properties.spec") {
		t.Fatalf("the difference does not name the path: %s", d.Descriptions[0])
	}
}

// TestDiffDirsMatchesByName writes the documents to directories and checks
// that a CRD present in only one directory is reported.
func TestDiffDirsMatchesByName(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	write := func(dir, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(dirA, "a.yaml", smallCRD)
	write(dirB, "b.yaml", replace(t, smallCRD, "              description: APIVersion defines the versioned schema.\n", ""))
	other := replace(t, smallCRD, "name: widgets.kworkerd.io", "name: otherwidgets.kworkerd.io")
	write(dirB, "c.yaml", other)
	d, err := DiffDirs(dirA, dirB)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Schema) != 0 || len(d.Descriptions) != 0 || len(d.Files) != 1 || !strings.Contains(d.Files[0], "otherwidgets.kworkerd.io") {
		t.Fatalf("the widgets differ: %v %v %v", d.Schema, d.Descriptions, d.Files)
	}
	write(dirB, "b.yaml", replace(t, smallCRD, "maximum: 10", "maximum: 12"))
	d, err = DiffDirs(dirA, dirB)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Schema) != 1 || len(d.Files) != 1 || !strings.Contains(d.Files[0], "otherwidgets.kworkerd.io") {
		t.Fatalf("want one schema difference and one file: %v %v", d.Schema, d.Files)
	}
	if _, err := DiffDirs(dirA, t.TempDir()); err == nil {
		t.Fatal("an empty directory is not an error")
	}
}

// TestDiffRejectsAmbiguousDocuments pins that the comparison refuses a
// document it could read in two ways.
func TestDiffRejectsAmbiguousDocuments(t *testing.T) {
	t.Run("a key set twice", func(t *testing.T) {
		// The last value is the one of the baseline, so a comparison that
		// read the mapping once would see no difference.
		b := replace(t, smallCRD, "                  maxLength: 8\n", "                  maxLength: 9\n                  maxLength: 8\n")
		dirA, dirB := t.TempDir(), t.TempDir()
		for dir, text := range map[string]string{dirA: smallCRD, dirB: b} {
			if err := os.WriteFile(filepath.Join(dir, "a.yaml"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := DiffDirs(dirA, dirB)
		if err == nil || !strings.Contains(err.Error(), `"maxLength" is set twice`) {
			t.Fatalf("a key that is set twice is not reported: %v", err)
		}
	})
	t.Run("a second document", func(t *testing.T) {
		dirA, dirB := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(dirA, "a.yaml"), []byte(smallCRD), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirB, "b.yaml"), []byte(smallCRD+"---\n"+smallCRD), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DiffDirs(dirA, dirB); err == nil {
			t.Fatal("a file with two documents is accepted")
		}
	})
	t.Run("a description that is null", func(t *testing.T) {
		b := replace(t, smallCRD, "              description: >-\n                The desired state. It is\n                described here.\n", "              description: null\n")
		d := diffOf(t, smallCRD, b)
		if len(d.Schema) != 1 || !strings.Contains(d.Schema[0], "description") {
			t.Fatalf("a null description is not told from a text: %v", d.Schema)
		}
	})
	t.Run("an empty description", func(t *testing.T) {
		b := replace(t, smallCRD, "              description: >-\n                The desired state. It is\n                described here.\n", "              description: \"\"\n")
		d := diffOf(t, smallCRD, b)
		if len(d.Descriptions) != 1 {
			t.Fatalf("an empty description is not reported: %v", d)
		}
	})
}
