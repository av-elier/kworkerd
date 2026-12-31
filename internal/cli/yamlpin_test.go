package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestPinManifestReferenceByteSurgical(t *testing.T) {
	oldRef := "ghcr.io/acme/app@sha256:" + strings.Repeat("0", 64)
	newRef := "ghcr.io/acme/app@sha256:" + strings.Repeat("a", 64)

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "plain with comments blank lines and trailing comment",
			body: "# header\n\napiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: app\n\nspec:\n  source:\n    oci:\n      # pin comment\n      reference: " + oldRef + " # keep me\n",
		},
		{
			name: "double quoted CRLF",
			body: "apiVersion: kworkerd.io/v1alpha1\r\nkind: Worker\r\nmetadata:\r\n  name: app\r\nspec:\r\n  source:\r\n    oci:\r\n      reference: \"" + oldRef + "\"\r\n",
		},
		{
			name: "single quoted",
			body: "apiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: app\nspec:\n  source:\n    oci:\n      reference: '" + oldRef + "'\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := PinManifestReference([]byte(tc.body), "app", newRef)
			if err != nil {
				t.Fatalf("PinManifestReference: %v", err)
			}
			want := strings.Replace(tc.body, oldRef, newRef, 1)
			if !res.Changed || string(res.UpdatedBody) != want {
				t.Fatalf("mismatch:\ngot:  %q\nwant: %q", string(res.UpdatedBody), want)
			}
			diff := FormatUnifiedLineDiff("deploy/worker.yaml", []byte(tc.body), res.UpdatedBody)
			if !strings.Contains(diff, "-      reference:") || !strings.Contains(diff, "+      reference:") {
				t.Fatalf("unexpected diff:\n%s", diff)
			}
		})
	}

	// Multi-doc selection by worker name.
	multi := "apiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: one\nspec:\n  source:\n    oci:\n      reference: " + oldRef + "\n---\napiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: two\nspec:\n  source:\n    oci:\n      reference: " + oldRef + "\n"
	if _, err := PinManifestReference([]byte(multi), "", newRef); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatalf("expected ambiguity exit 2 without --worker-name, got %v", err)
	}
	res, err := PinManifestReference([]byte(multi), "two", newRef)
	if err != nil || !strings.Contains(string(res.UpdatedBody), "name: one\nspec:\n  source:\n    oci:\n      reference: "+oldRef) || !strings.Contains(string(res.UpdatedBody), "name: two\nspec:\n  source:\n    oci:\n      reference: "+newRef) {
		t.Fatalf("multi-doc targeting failed: err=%v body=%s", err, string(res.UpdatedBody))
	}

	// Reject anchors (leaf and ancestor), aliases, block scalars, and mutable tags.
	anchor := "apiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: a\nspec:\n  source:\n    oci:\n      reference: &ref " + oldRef + "\n"
	if _, err := PinManifestReference([]byte(anchor), "a", newRef); err == nil || !strings.Contains(err.Error(), "anchor") {
		t.Fatalf("expected explicit leaf anchor rejection, got %v", err)
	}
	ancestorAnchor := "apiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: a\nspec:\n  source:\n    oci: &o\n      reference: " + oldRef + "\n"
	if _, err := PinManifestReference([]byte(ancestorAnchor), "a", newRef); err == nil || !strings.Contains(err.Error(), "anchor") {
		t.Fatalf("expected explicit ancestor anchor rejection, got %v", err)
	}
	block := "apiVersion: kworkerd.io/v1alpha1\nkind: Worker\nmetadata:\n  name: a\nspec:\n  source:\n    oci:\n      reference: |\n        " + oldRef + "\n"
	if _, err := PinManifestReference([]byte(block), "a", newRef); err == nil {
		t.Fatal("expected block scalar rejection")
	}
	if _, err := PinManifestReference([]byte(multi), "one", "ghcr.io/acme/app:latest"); stagercontract.ExitCodeOf(err) != stagercontract.ExitUsage {
		t.Fatal("expected mutable tag rejection")
	}

	// Atomic write round-trip.
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.yaml")
	if err := writeManifestFile(path, res.UpdatedBody); err != nil {
		t.Fatalf("writeManifestFile: %v", err)
	}
	// #nosec G304 -- test reads written manifest from t.TempDir().
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(res.UpdatedBody) {
		t.Fatalf("written manifest mismatch: err=%v", err)
	}
}
