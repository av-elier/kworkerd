package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"

	"github.com/av-elier/kworkerd/internal/stager"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	defaultAppDirSizeLimit int64 = 128 * 1024 * 1024
	maxDockerConfigBytes   int64 = 4 << 20
)

var (
	ociPinnedRefPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[a-f0-9]{64}$`)
	ociTagPattern       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	registryHostPattern = regexp.MustCompile(`^[a-zA-Z0-9\[][a-zA-Z0-9.:[\]-]*$`)
)

// BuiltArtifact holds a deterministic FROM scratch OCI image built purely in Go.
type BuiltArtifact struct {
	ConfigBytes   []byte
	ConfigDesc    v1.Descriptor
	LayerBytes    []byte
	LayerDesc     v1.Descriptor
	ManifestBytes []byte
	ManifestDesc  v1.Descriptor
	RawTarBytes   int64
}

// BuildDeterministicOCIArtifact walks bundleDir safely via os.Root + Lstat,
// packs all regular files/dirs in sorted lexicographic order with zeroed
// PAX/gzip metadata, checks uncompressed tar stream size against sizeLimit,
// and returns the OCI v1 config (DiffID included for OCI compliance; note that
// StageOCI does not fetch or verify the config blob), gzip layer, and manifest.
func BuildDeterministicOCIArtifact(bundleDir string, sizeLimit int64) (*BuiltArtifact, error) {
	if sizeLimit <= 0 {
		sizeLimit = defaultAppDirSizeLimit
	}
	if sizeLimit > stagercontract.MaxAppDirSizeLimit {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir-size-limit out of allowed range"}
	}
	root, err := openCleanDirRoot(bundleDir, "bundle directory")
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	type entry struct {
		rel   string
		isDir bool
		size  int64
	}
	var entries []entry
	var walk func(rel string, depth int) error
	walk = func(rel string, depth int) error {
		if depth > maxStageDepth {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle exceeds maximum nesting depth"}
		}
		f, err := root.Open(rel)
		if err != nil {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to open bundle directory"}
		}
		list, err := f.ReadDir(-1)
		_ = f.Close()
		if err != nil {
			return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to list bundle directory"}
		}
		for _, de := range list {
			child := de.Name()
			if rel != "." {
				child = rel + "/" + child
			}
			if len(entries) >= maxStageFiles {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle exceeds maximum entry count"}
			}
			info, err := root.Lstat(child)
			if err != nil {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to inspect bundle entry"}
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle must not contain symlinks"}
			}
			if info.IsDir() {
				entries = append(entries, entry{rel: child, isDir: true})
				if err := walk(child, depth+1); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "bundle must contain only regular files and directories"}
			}
			entries = append(entries, entry{rel: child, isDir: false, size: info.Size()})
		}
		return nil
	}
	if err := walk(".", 0); err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	var layerBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&layerBuf, gzip.BestCompression)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to initialize gzip writer"}
	}
	gw.ModTime = time.Time{}
	gw.OS = 255

	diffDigester := digest.SHA256.Digester()
	mw := io.MultiWriter(gw, diffDigester.Hash())
	cw := &countingWriter{w: mw, limit: sizeLimit}
	tw := tar.NewWriter(cw)

	for _, e := range entries {
		if e.isDir {
			hdr := &tar.Header{
				Name:     e.rel + "/",
				Typeflag: tar.TypeDir,
				Mode:     0o755,
				ModTime:  time.Unix(0, 0).UTC(),
				Format:   tar.FormatPAX,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				if cw.overflow {
					return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "bundle tar stream exceeds app-dir-size-limit"}
				}
				return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to write tar directory header"}
			}
			continue
		}
		data, err := readRegularFileBounded(root, e.rel, sizeLimit, e.rel)
		if err != nil {
			return nil, err
		}
		hdr := &tar.Header{
			Name:     e.rel,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(data)),
			ModTime:  time.Unix(0, 0).UTC(),
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			if cw.overflow {
				return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "bundle tar stream exceeds app-dir-size-limit"}
			}
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to write tar file header"}
		}
		if _, err := tw.Write(data); err != nil {
			if cw.overflow {
				return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "bundle tar stream exceeds app-dir-size-limit"}
			}
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to write tar file body"}
		}
	}
	if err := tw.Close(); err != nil {
		if cw.overflow {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "bundle tar stream exceeds app-dir-size-limit"}
		}
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to finalize tar archive"}
	}
	if err := gw.Close(); err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to finalize gzip layer"}
	}

	layerBytes := layerBuf.Bytes()
	layerDesc := content.NewDescriptorFromBytes(v1.MediaTypeImageLayerGzip, layerBytes)
	cfgObj := v1.Image{
		Platform: v1.Platform{OS: "linux", Architecture: "amd64"},
		RootFS:   v1.RootFS{Type: "layers", DiffIDs: []digest.Digest{diffDigester.Digest()}},
	}
	cfgBytes, err := json.Marshal(cfgObj)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to marshal OCI image config"}
	}
	cfgDesc := content.NewDescriptorFromBytes(v1.MediaTypeImageConfig, cfgBytes)
	mfObj := v1.Manifest{
		Versioned: ocispec.Versioned{SchemaVersion: 2},
		MediaType: v1.MediaTypeImageManifest,
		Config:    cfgDesc,
		Layers:    []v1.Descriptor{layerDesc},
	}
	mfBytes, err := json.Marshal(mfObj)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to marshal OCI image manifest"}
	}
	mfDesc := content.NewDescriptorFromBytes(v1.MediaTypeImageManifest, mfBytes)

	return &BuiltArtifact{
		ConfigBytes:   cfgBytes,
		ConfigDesc:    cfgDesc,
		LayerBytes:    layerBytes,
		LayerDesc:     layerDesc,
		ManifestBytes: mfBytes,
		ManifestDesc:  mfDesc,
		RawTarBytes:   cw.written,
	}, nil
}

type countingWriter struct {
	w        io.Writer
	limit    int64
	written  int64
	overflow bool
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.limit-c.written {
		c.overflow = true
		return 0, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: "bundle tar stream exceeds app-dir-size-limit"}
	}
	n, err := c.w.Write(p)
	c.written += int64(n)
	return n, err
}

// PushOptions configures an OCI artifact push reusing internal/stager transport
// and Bearer realm guards.
type PushOptions struct {
	RegistryRepo           string
	PinRegistry            string
	Tag                    string
	CAFile                 string
	AllowedBearerRealms    string
	PlainHTTP              bool
	AllowInsecureHTTPCreds bool
	DockerConfigPath       string
	NoCredentialHelpers    bool
	WarningSink            io.Writer
}

// PushResult reports the pushed and pinned digest references.
type PushResult struct {
	Digest          string
	PushedReference string
	PinnedReference string
}

// PushOCIArtifact pushes artifact to opts.RegistryRepo using
// stager.NewOCIRepositoryWithOptions (HTTPS-only unless opts.PlainHTTP,
// TLS >= 1.2, bounded non-symlink 1 MiB --ca-file, fail-closed WWW-Authenticate
// & Bearer realm validation, cross-origin redirect Authorization stripping).
func PushOCIArtifact(ctx context.Context, artifact *BuiltArtifact, opts PushOptions) (PushResult, error) {
	ref, err := registry.ParseReference(opts.RegistryRepo)
	if err != nil || ref.Repository == "" || ref.Reference != "" {
		return PushResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--registry must be <host>/<repo> without tag or digest"}
	}
	if opts.Tag != "" && !ociTagPattern.MatchString(opts.Tag) {
		return PushResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --tag"}
	}
	if opts.PinRegistry != "" && !validRegistryHost(opts.PinRegistry) {
		return PushResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --pin-registry host"}
	}

	targetHost := ref.Host()
	if !opts.PlainHTTP && stager.NormalizeLookupHost(targetHost, false) == "registry-1.docker.io" {
		targetHost = "registry-1.docker.io"
	}
	lookupKey := stager.NormalizeLookupHost(targetHost, opts.PlainHTTP)
	creds, warning := resolveRegistryCredentials(ctx, lookupKey, opts.DockerConfigPath, opts.NoCredentialHelpers)
	if warning != "" && opts.WarningSink != nil {
		_, _ = fmt.Fprintf(opts.WarningSink, "warning: %s\n", warning)
	}

	// Refuse sending credentials over cleartext HTTP unless loopback or explicitly acked.
	if opts.PlainHTTP && len(creds) > 0 && !isLoopbackHost(ref.Host()) && !opts.AllowInsecureHTTPCreds {
		return PushResult{}, &stagercontract.StagerError{
			Code: stagercontract.ExitUsage,
			Msg:  "refusing to send registry credentials over --plain-http to non-loopback host (pass --allow-insecure-http-creds to override)",
		}
	}

	repo, err := stager.NewOCIRepositoryWithOptions(ref, creds, stager.OCIRepositoryOptions{
		AllowHTTP:           opts.PlainHTTP,
		RegistryCAFile:      opts.CAFile,
		AllowedBearerRealms: opts.AllowedBearerRealms,
	})
	if err != nil {
		return PushResult{}, err
	}

	if err := repo.Blobs().Push(ctx, artifact.ConfigDesc, bytes.NewReader(artifact.ConfigBytes)); err != nil {
		return PushResult{}, fmt.Errorf("pushing OCI config blob: %w", err)
	}
	if err := repo.Blobs().Push(ctx, artifact.LayerDesc, bytes.NewReader(artifact.LayerBytes)); err != nil {
		return PushResult{}, fmt.Errorf("pushing OCI layer blob: %w", err)
	}
	// Always push by digest (verified against live registry:2 in Probe 7b).
	dgst := string(artifact.ManifestDesc.Digest)
	if err := repo.Manifests().PushReference(ctx, artifact.ManifestDesc, bytes.NewReader(artifact.ManifestBytes), dgst); err != nil {
		return PushResult{}, fmt.Errorf("pushing OCI manifest by digest: %w", err)
	}
	if opts.Tag != "" {
		if err := repo.Manifests().PushReference(ctx, artifact.ManifestDesc, bytes.NewReader(artifact.ManifestBytes), opts.Tag); err != nil {
			return PushResult{}, fmt.Errorf("pushing OCI manifest tag %q: %w", opts.Tag, err)
		}
	}

	pushedRef := fmt.Sprintf("%s/%s@%s", ref.Registry, ref.Repository, dgst)
	pinHost := ref.Registry
	if opts.PinRegistry != "" {
		pinHost = opts.PinRegistry
	}
	pinnedRef := fmt.Sprintf("%s/%s@%s", pinHost, ref.Repository, dgst)
	return PushResult{
		Digest:          dgst,
		PushedReference: pushedRef,
		PinnedReference: pinnedRef,
	}, nil
}

// resolveRegistryCredentials checks static auths FIRST (so missing credsStore
// helpers never break static auths, per Probe 7a), and falls back to
// oras-go/v2 credentials.NewStore only when no static entry matches and
// helpers are enabled.
func resolveRegistryCredentials(ctx context.Context, lookupKey, explicitPath string, noHelpers bool) (map[string]auth.Credential, string) {
	if lookupKey == "" {
		return nil, ""
	}
	paths := candidateDockerConfigPaths(explicitPath)
	var existingPaths []string
	for _, p := range paths {
		dir, base := filepath.Split(p)
		if dir == "" {
			dir = "."
		}
		root, err := openCleanDirRoot(dir, "docker config directory")
		if err != nil {
			continue
		}
		raw, rErr := readRegularFileBounded(root, base, maxDockerConfigBytes, base)
		_ = root.Close()
		if rErr != nil {
			continue
		}
		existingPaths = append(existingPaths, p)
		staticCreds, _, _, pErr := stager.ParseDockerConfigStatic(raw, lookupKey)
		if pErr != nil {
			continue
		}
		if cred, ok := staticCreds[lookupKey]; ok {
			return map[string]auth.Credential{lookupKey: cred}, ""
		}
	}
	if noHelpers || len(existingPaths) == 0 {
		return nil, ""
	}
	sawHelperErr := false
	for _, p := range existingPaths {
		store, err := credentials.NewStore(p, credentials.StoreOptions{})
		if err != nil {
			sawHelperErr = true
			continue
		}
		cred, err := store.Get(ctx, lookupKey)
		if err != nil {
			sawHelperErr = true
			continue
		}
		if cred.Username != "" || cred.Password != "" || cred.RefreshToken != "" || cred.AccessToken != "" {
			return map[string]auth.Credential{lookupKey: cred}, ""
		}
	}
	if sawHelperErr {
		return nil, "registry credential helper failed; proceeding without credentials"
	}
	return nil, ""
}

func validRegistryHost(h string) bool {
	if !registryHostPattern.MatchString(h) || strings.Contains(h, "..") || strings.ContainsAny(h, "?#/@ \t\r\n") {
		return false
	}
	_, err := registry.ParseReference(h + "/test/repo")
	return err == nil
}

func candidateDockerConfigPaths(explicitPath string) []string {
	if explicitPath != "" {
		return []string{filepath.Clean(explicitPath)}
	}
	var paths []string
	if dc := os.Getenv("DOCKER_CONFIG"); dc != "" {
		paths = append(paths, filepath.Join(dc, "config.json"))
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".docker", "config.json"))
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		paths = append(paths, filepath.Join(xdg, "containers", "auth.json"))
	}
	return paths
}

func isLoopbackHost(hostPort string) bool {
	h := hostPort
	if parsedHost, _, err := net.SplitHostPort(hostPort); err == nil {
		h = parsedHost
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ComputePinnedReference returns <pinHost>/<repo>@<digest> without pushing (for --dry-run).
func ComputePinnedReference(registryRepo, pinRegistry, dgst string) (string, error) {
	ref, err := registry.ParseReference(registryRepo)
	if err != nil || ref.Repository == "" || ref.Reference != "" {
		return "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "--registry must be <host>/<repo> without tag or digest"}
	}
	host := ref.Registry
	if pinRegistry != "" {
		if !validRegistryHost(pinRegistry) {
			return "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid --pin-registry host"}
		}
		host = pinRegistry
	}
	return fmt.Sprintf("%s/%s@%s", host, ref.Repository, dgst), nil
}

// CheckFileExistsRegular checks regular non-symlink existence without reading contents.
func CheckFileExistsRegular(path string) bool {
	info, err := os.Lstat(filepath.Clean(path))
	return err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
}

// openCleanDirRoot verifies dir is a non-symlink directory (cleaning trailing
// separators so POSIX lstat never dereferences a symlink directory) and opens
// it as an os.Root.
func openCleanDirRoot(dir, label string) (*os.Root, error) {
	clean := filepath.Clean(dir)
	info, err := os.Lstat(clean)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is not accessible"}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a non-symlink directory"}
	}
	root, err := os.OpenRoot(clean)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to open " + label}
	}
	return root, nil
}

func readRegularFileBounded(root *os.Root, name string, maxBytes int64, label string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is missing"}
		}
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " is not accessible"}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a regular non-symlink file"}
	}
	if info.Size() > maxBytes {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: label + " exceeds size limit"}
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to open " + label}
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: label + " must be a regular non-symlink file"}
	}
	if finfo.Size() > maxBytes {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: label + " exceeds size limit"}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to read " + label}
	}
	if int64(len(data)) > maxBytes {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitBundleTooLarge, Msg: label + " exceeds size limit"}
	}
	return data, nil
}
