// Package crdcheck validates the CRD manifests under api/ before anything
// installs or generates them.
package crdcheck

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	yamlv3 "go.yaml.in/yaml/v3"
	"sigs.k8s.io/yaml"
)

// Group is the API group that every CRD under api/ belongs to.
const Group = "kworkerd.io"

// CRD is the part of a CustomResourceDefinition that the structural check reads.
type CRD struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Group string `json:"group"`
		Names struct {
			Plural string `json:"plural"`
			Kind   string `json:"kind"`
		} `json:"names"`
		Versions []struct {
			Name    string `json:"name"`
			Served  bool   `json:"served"`
			Storage bool   `json:"storage"`
		} `json:"versions"`
	} `json:"spec"`
}

// Name returns the full CRD name, <plural>.<group>.
func (c CRD) Name() string {
	return c.Spec.Names.Plural + "." + c.Spec.Group
}

// StorageVersion returns the name of the version flagged as storage.
func (c CRD) StorageVersion() string {
	for _, v := range c.Spec.Versions {
		if v.Storage {
			return v.Name
		}
	}
	return ""
}

// CheckFile parses path and checks that it holds exactly one well-formed CRD
// of the kworkerd.io group. It does not contact an API server.
func CheckFile(path string) (CRD, error) {
	// #nosec G304 -- CLI/library inspects caller-supplied CRD manifest path.
	data, err := os.ReadFile(path)
	if err != nil {
		return CRD{}, err
	}
	docs, err := documents(data)
	if err != nil {
		return CRD{}, fmt.Errorf("%s: %w", path, err)
	}
	if len(docs) != 1 {
		return CRD{}, fmt.Errorf("%s: expected exactly one YAML document, found %d", path, len(docs))
	}
	crd, err := checkDocument(docs[0])
	if err != nil {
		return CRD{}, fmt.Errorf("%s: %w", path, err)
	}
	return crd, nil
}

// CRDPaths returns the YAML files of dir that hold CRDs. The directory may
// also be a kustomize base; its kustomization file is skipped.
func CRDPaths(dir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.y*ml"))
	if err != nil {
		return nil, err
	}
	crds := paths[:0]
	for _, path := range paths {
		if filepath.Base(path) != "kustomization.yaml" {
			crds = append(crds, path)
		}
	}
	if len(crds) == 0 {
		return nil, fmt.Errorf("no CRD files in %s", dir)
	}
	return crds, nil
}

// CheckDir checks every CRD file in dir and returns the names of the CRDs it
// found. It fails when dir holds no CRD file.
func CheckDir(dir string) ([]string, error) {
	paths, err := CRDPaths(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(paths))
	for _, path := range paths {
		crd, err := CheckFile(path)
		if err != nil {
			return nil, err
		}
		names = append(names, crd.Name())
	}
	return names, nil
}

// documents splits a YAML stream into its non-empty documents.
func documents(data []byte) ([][]byte, error) {
	var docs [][]byte
	dec := yamlv3.NewDecoder(bytes.NewReader(data))
	for {
		var node yamlv3.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid YAML: %w", err)
		}
		// A document without content decodes to a zero-valued node.
		if len(node.Content) == 0 || isNullScalar(node.Content[0]) {
			continue
		}
		raw, err := yamlv3.Marshal(node.Content[0])
		if err != nil {
			return nil, err
		}
		docs = append(docs, raw)
	}
	return docs, nil
}

// isNullScalar reports whether a node is the null that a document without
// content decodes to, such as an empty document between two `---` lines.
func isNullScalar(node *yamlv3.Node) bool {
	return node.Kind == yamlv3.ScalarNode && node.Tag == "!!null"
}

func checkDocument(doc []byte) (CRD, error) {
	var crd CRD
	if err := yaml.Unmarshal(doc, &crd); err != nil {
		return CRD{}, fmt.Errorf("invalid CRD: %w", err)
	}
	if crd.APIVersion != "apiextensions.k8s.io/v1" {
		return CRD{}, fmt.Errorf("apiVersion is %q, want apiextensions.k8s.io/v1", crd.APIVersion)
	}
	if crd.Kind != "CustomResourceDefinition" {
		return CRD{}, fmt.Errorf("kind is %q, want CustomResourceDefinition", crd.Kind)
	}
	if crd.Spec.Group != Group {
		return CRD{}, fmt.Errorf("spec.group is %q, want %s", crd.Spec.Group, Group)
	}
	if crd.Spec.Names.Plural == "" || crd.Spec.Names.Kind == "" {
		return CRD{}, errors.New("spec.names must set plural and kind")
	}
	if crd.Metadata.Name != crd.Name() {
		return CRD{}, fmt.Errorf("metadata.name is %q, want %q", crd.Metadata.Name, crd.Name())
	}
	storage := 0
	for _, v := range crd.Spec.Versions {
		if !v.Storage {
			continue
		}
		storage++
		if !v.Served {
			return CRD{}, fmt.Errorf("version %s is the storage version and must be served", v.Name)
		}
	}
	if storage != 1 {
		return CRD{}, fmt.Errorf("found %d storage versions, want exactly one", storage)
	}
	return crd, nil
}
