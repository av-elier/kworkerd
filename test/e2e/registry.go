//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"
)

const mediaTypeKworkerdBundleGzip = "application/vnd.kworkerd.bundle.v1+tar+gzip"

type tarFile struct {
	name string
	body []byte
}

func makeLayerTarGzip(t *testing.T, files []tarFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, f := range files {
		hdr := &tar.Header{
			Name: f.name,
			Mode: 0o644,
			Size: int64(len(f.body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar write header %s: %v", f.name, err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatalf("tar write body %s: %v", f.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func newLocalRegistryRepo(t *testing.T, e *testEnv, repoPath string) *remote.Repository {
	t.Helper()
	localPort := openServicePortForward(t, e, e.cfg.RegistryNamespace, "registry", 5000)
	ref := fmt.Sprintf("127.0.0.1:%d/%s", localPort, repoPath)
	repo, err := remote.NewRepository(ref)
	if err != nil {
		t.Fatalf("creating ORAS repository %s: %v", ref, err)
	}
	repo.PlainHTTP = true
	return repo
}

func pushDescriptor(ctx context.Context, t *testing.T, repo *remote.Repository, mediaType string, data []byte) v1.Descriptor {
	t.Helper()
	desc := content.NewDescriptorFromBytes(mediaType, data)
	if err := repo.Push(ctx, desc, bytes.NewReader(data)); err != nil {
		t.Fatalf("pushing %s (%s): %v", mediaType, desc.Digest, err)
	}
	return desc
}

// pushOCIIndexBundle pushes a multi-layer OCI image index mirroring
// release-oci-bundle.yml: base layer + whiteout layer (.wh.old.txt) with
// wrangler.jsonc, assets.directory "./public", subPath "dist", and an
// attestation-manifest child entry in the index.
func pushOCIIndexBundle(t *testing.T, e *testEnv) string {
	t.Helper()
	ctx := t.Context()
	repo := newLocalRegistryRepo(t, e, "kcelld/oci-index")

	baseLayer := makeLayerTarGzip(t, []tarFile{
		{
			name: "dist/index.js",
			body: []byte(`export default {
  async fetch(req, env) {
    const url = new URL(req.url);
    if (url.pathname === "/asset.txt" || url.pathname === "/old.txt") {
      return env.ASSETS.fetch(req);
    }
    return new Response("oci-index-ok: " + url.pathname + "\n");
  },
};
`),
		},
		{
			name: "dist/wrangler.jsonc",
			body: []byte(`{
  // JSONC comment and trailing comma verified end-to-end.
  "main": "index.js",
  "no_bundle": true,
  "compatibility_date": "2026-01-01",
  "assets": {
    "directory": "./public",
    "binding": "ASSETS",
  },
}
`),
		},
		{name: "dist/public/old.txt", body: []byte("should-be-removed\n")},
		{name: "dist/public/asset.txt", body: []byte("asset-v1\n")},
	})
	whiteoutLayer := makeLayerTarGzip(t, []tarFile{
		{name: "dist/public/.wh.old.txt", body: nil},
		{name: "dist/public/asset.txt", body: []byte("asset-v2\n")},
	})

	cfgBytes := []byte(`{"os":"linux","architecture":"amd64","rootfs":{"type":"layers","diff_ids":[]}}`)
	cfgDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageConfig, cfgBytes)
	l1Desc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageLayerGzip, baseLayer)
	l2Desc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageLayerGzip, whiteoutLayer)

	manifest := v1.Manifest{
		Versioned: ocispec.Versioned{SchemaVersion: 2},
		MediaType: v1.MediaTypeImageManifest,
		Config:    cfgDesc,
		Layers:    []v1.Descriptor{l1Desc, l2Desc},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageManifest, manifestBytes)
	manifestDesc.Platform = &v1.Platform{OS: "linux", Architecture: "amd64"}

	// Attestation manifest child that the stager must skip.
	attCfg := pushDescriptor(ctx, t, repo, v1.MediaTypeEmptyJSON, []byte(`{}`))
	attLayer := pushDescriptor(ctx, t, repo, "application/vnd.in-toto+json", []byte(`{"_type":"https://in-toto.io/Statement/v0.1"}`))
	attManifest := v1.Manifest{
		Versioned: ocispec.Versioned{SchemaVersion: 2},
		MediaType: v1.MediaTypeImageManifest,
		Config:    attCfg,
		Layers:    []v1.Descriptor{attLayer},
	}
	attBytes, err := json.Marshal(attManifest)
	if err != nil {
		t.Fatal(err)
	}
	attDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageManifest, attBytes)
	attDesc.Annotations = map[string]string{
		"vnd.docker.reference.type": "attestation-manifest",
	}

	idx := v1.Index{
		Versioned: ocispec.Versioned{SchemaVersion: 2},
		MediaType: v1.MediaTypeImageIndex,
		Manifests: []v1.Descriptor{attDesc, manifestDesc},
	}
	idxBytes, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	idxDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageIndex, idxBytes)
	return fmt.Sprintf("%s/kcelld/oci-index@%s", e.cfg.RegistryHost, idxDesc.Digest)
}

// pushORASBundle pushes an ORAS artifact using the kworkerd bundle media type.
func pushORASBundle(t *testing.T, e *testEnv) string {
	t.Helper()
	ctx := t.Context()
	repo := newLocalRegistryRepo(t, e, "kcelld/oras-bundle")

	layer := makeLayerTarGzip(t, []tarFile{
		{
			name: "index.js",
			body: []byte(`export default {
  fetch() {
    return new Response("oras-ok\n");
  },
};
`),
		},
		{
			name: "wrangler.json",
			body: []byte(`{"main":"index.js","no_bundle":true,"compatibility_date":"2026-01-01"}`),
		},
	})
	cfgDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeEmptyJSON, []byte(`{}`))
	layerDesc := pushDescriptor(ctx, t, repo, mediaTypeKworkerdBundleGzip, layer)
	manifest := v1.Manifest{
		Versioned: ocispec.Versioned{SchemaVersion: 2},
		MediaType: v1.MediaTypeImageManifest,
		Config:    cfgDesc,
		Layers:    []v1.Descriptor{layerDesc},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageManifest, manifestBytes)
	return fmt.Sprintf("%s/kcelld/oras-bundle@%s", e.cfg.RegistryHost, manifestDesc.Digest)
}

// bogusDigest returns a valid sha256 digest guaranteed not to match the stub manifest.
func bogusDigest() string {
	return digest.FromString("not-the-stub-manifest").String()
}
