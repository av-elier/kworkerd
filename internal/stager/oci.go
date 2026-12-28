package stager

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	MaxManifestSize       = 4 << 20 // 4 MiB
	MaxIndexEntries       = 64
	MaxLayers             = 64
	MaxOCIConfigBytes     = 1 << 20 // 1 MiB
	maxRegistryCAFileByte = 1 << 20 // 1 MiB

	ociPullTimeout         = 2 * time.Minute
	ociTLSHandshakeTimeout = 15 * time.Second
	ociRespHeaderTimeout   = 30 * time.Second

	mediaTypeKworkerdBundleGzip = "application/vnd.kworkerd.bundle.v1+tar+gzip"
	mediaTypeDockerIndex        = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaTypeDockerManifest     = "application/vnd.docker.distribution.manifest.v2+json"
	mediaTypeDockerLayerGzip    = "application/vnd.docker.image.rootfs.diff.tar.gzip"
	mediaTypeDockerLayerTar     = "application/vnd.docker.image.rootfs.diff.tar"
	attestationRefTypeKey       = "vnd.docker.reference.type"
	attestationRefTypeValue     = "attestation-manifest"

	blobPrefix  = ".kworkerd-blob-"
	stagePrefix = ".kworkerd-stage-"
)

var (
	ociRefCRDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[a-f0-9]{64}$`)
	sha256HexPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

	allowedIndexMediaTypes = map[string]bool{
		v1.MediaTypeImageIndex: true,
		mediaTypeDockerIndex:   true,
	}
	allowedManifestMediaTypes = map[string]bool{
		v1.MediaTypeImageManifest: true,
		mediaTypeDockerManifest:   true,
	}
	allowedRootMediaTypes = map[string]bool{
		v1.MediaTypeImageIndex:    true,
		mediaTypeDockerIndex:      true,
		v1.MediaTypeImageManifest: true,
		mediaTypeDockerManifest:   true,
	}
	allowedLayerMediaTypes = map[string]layerCompression{
		mediaTypeKworkerdBundleGzip: compressGzip,
		v1.MediaTypeImageLayerGzip:  compressGzip,
		mediaTypeDockerLayerGzip:    compressGzip,
		v1.MediaTypeImageLayerZstd:  compressZstd,
		v1.MediaTypeImageLayer:      compressNone,
		mediaTypeDockerLayerTar:     compressNone,
	}
)

var registrySystemCertPool = x509.SystemCertPool

// newTransportFn is swapped in unit tests to inject httptest.NewTLSServer's CA
// without ever enabling InsecureSkipVerify in production.
var newTransportFn = func() http.RoundTripper {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSHandshakeTimeout = ociTLSHandshakeTimeout
	tr.ResponseHeaderTimeout = ociRespHeaderTimeout
	return tr
}

// OCIOptions configures digest-pinned OCI/ORAS staging into AppDir using
// TmpDir (a separate disk-backed emptyDir) for verify-before-extract buffering.
type OCIOptions struct {
	WorkerName          string
	AppDir              string
	TmpDir              string
	Reference           string
	SubPath             string
	PullSecretsDir      string
	EnvOverlayDir       string
	EnvRefsDir          string
	AppDirSizeLimit     int64
	AllowHTTPRegistry   bool
	RegistryCAFile      string
	AllowedBearerRealms string
	PlatformOS          string
	PlatformArch        string
}

// StageOCI pulls a digest-pinned OCI image or ORAS artifact, verifies every
// manifest and layer digest strictly before extracting into AppDir, validates
// wrangler.json/wrangler.jsonc and assets, and atomically installs the bundle.
// Every returned error is a *stagercontract.StagerError with a fixed message.
func StageOCI(ctx context.Context, opts OCIOptions) (Result, error) {
	if !stagercontract.ValidWorkerName(opts.WorkerName) {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid worker name"}
	}
	if opts.AppDir == "" || opts.TmpDir == "" {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir and tmp-dir are required"}
	}
	if opts.AppDirSizeLimit <= 0 || opts.AppDirSizeLimit > stagercontract.MaxAppDirSizeLimit {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "app-dir-size-limit out of allowed range"}
	}
	if err := validateOverlayFlags(opts.EnvOverlayDir, opts.EnvRefsDir); err != nil {
		return Result{}, err
	}
	parsedRef, wantDigest, err := parsePinnedOCIRef(opts.Reference)
	if err != nil {
		return Result{}, err
	}
	cleanSubPath := ""
	if opts.SubPath != "" {
		cleanSubPath, err = validateSubPathFlag(opts.SubPath)
		if err != nil {
			return Result{}, err
		}
	}
	platOS, platArch := opts.PlatformOS, opts.PlatformArch
	if platOS == "" {
		platOS = runtime.GOOS
	}
	if platArch == "" {
		platArch = runtime.GOARCH
	}

	appRoot, err := openNonSymlinkDirRoot(opts.AppDir, "app-dir")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = appRoot.Close() }()

	tmpRoot, err := openNonSymlinkDirRoot(opts.TmpDir, "tmp-dir")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = tmpRoot.Close() }()

	// Clean up leftovers from crashed/OOMKilled previous attempts (including
	// partially installed directories in appRoot that would otherwise hit
	// ENOTEMPTY on kubelet restarts).
	_ = cleanupPrefixed(tmpRoot, blobPrefix)
	if err := clearDirEntries(appRoot); err != nil {
		return Result{}, err
	}

	extraRealms, err := stagercontract.ParseAllowedBearerRealms(opts.AllowedBearerRealms, opts.AllowHTTPRegistry)
	if err != nil {
		return Result{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid allowed-bearer-realms"}
	}
	var registryRoots *x509.CertPool
	if opts.RegistryCAFile != "" {
		registryRoots, err = loadRegistryCAPool(opts.RegistryCAFile)
		if err != nil {
			return Result{}, err
		}
	}

	overlay, err := loadEnvOverlay(opts.EnvOverlayDir)
	if err != nil {
		return Result{}, err
	}
	targetHost := parsedRef.Host()
	if !opts.AllowHTTPRegistry && normalizeLookupHost(targetHost, false) == "registry-1.docker.io" {
		targetHost = "registry-1.docker.io"
	}
	targetLookupKey := normalizeLookupHost(targetHost, opts.AllowHTTPRegistry)
	pullCreds, err := loadPullSecrets(opts.PullSecretsDir, targetLookupKey)
	if err != nil {
		return Result{}, err
	}

	repo, err := newOCIRepositoryWithOptions(parsedRef, pullCreds, opts.AllowHTTPRegistry, registryRoots, extraRealms)
	if err != nil {
		return Result{}, err
	}

	pullCtx, cancel := context.WithTimeout(ctx, ociPullTimeout)
	defer cancel()

	manifest, err := resolveManifest(pullCtx, repo, wantDigest, platOS, platArch)
	if err != nil {
		return Result{}, err
	}

	stageDir := stagePrefix + randomHex8()
	if err := appRoot.Mkdir(stageDir, 0o755); err != nil {
		return Result{}, failedErr("failed to create staging directory")
	}
	defer func() { _ = removeTree(appRoot, stageDir) }()

	stageRoot, err := appRoot.OpenRoot(stageDir)
	if err != nil {
		return Result{}, failedErr("failed to open staging directory")
	}
	defer func() { _ = stageRoot.Close() }()

	exState := &extractState{limit: opts.AppDirSizeLimit}
	for _, layer := range manifest.Layers {
		comp := allowedLayerMediaTypes[layer.MediaType]
		if layer.Size > opts.AppDirSizeLimit {
			return Result{}, bundleTooLargeErr()
		}
		blobName := blobPrefix + randomHex8()
		if err := fetchVerifiedBlobToFile(pullCtx, repo, layer, tmpRoot, blobName, opts.AppDirSizeLimit); err != nil {
			_ = tmpRoot.Remove(blobName)
			return Result{}, err
		}
		extractErr := extractLayer(tmpRoot, blobName, comp, stageRoot, exState)
		_ = tmpRoot.Remove(blobName)
		if extractErr != nil {
			return Result{}, extractErr
		}
	}

	bundleRoot := stageRoot
	bundleRelPrefix := stageDir
	if cleanSubPath != "" {
		subRoot, err := openSubPath(stageRoot, cleanSubPath)
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = subRoot.Close() }()
		bundleRoot = subRoot
		bundleRelPrefix = stageDir + "/" + cleanSubPath
	}

	cfgLimit := opts.AppDirSizeLimit
	if cfgLimit > MaxOCIConfigBytes {
		cfgLimit = MaxOCIConfigBytes
	}
	rawConfig, hasJSONC, err := detectAndLoadWrangler(bundleRoot, cfgLimit, true)
	if err != nil {
		return Result{}, err
	}
	wranglerBytes, cfg, err := ValidateAndNormalizeConfig(rawConfig, ConfigOptions{
		WorkerName: opts.WorkerName,
		Inline:     false,
	})
	if err != nil {
		return Result{}, err
	}
	if err := validateMainExists(bundleRoot, cfg); err != nil {
		return Result{}, err
	}
	if err := ValidateAssetsDir(bundleRoot, cfg); err != nil {
		return Result{}, err
	}
	if opts.EnvOverlayDir != "" {
		changed, err := applyEnvOverlay(cfg, overlay, opts.EnvRefsDir, opts.AppDirSizeLimit)
		if err != nil {
			return Result{}, err
		}
		if changed {
			wranglerBytes, err = encodeCanonicalJSON(cfg)
			if err != nil {
				return Result{}, invalidWranglerErr("failed to encode canonical wrangler.json")
			}
		}
	}
	if int64(len(wranglerBytes)) > opts.AppDirSizeLimit {
		return Result{}, bundleTooLargeErr()
	}
	if err := writeCanonicalWrangler(bundleRoot, wranglerBytes, hasJSONC); err != nil {
		return Result{}, err
	}

	files, totalBytes, err := measureBundleSize(bundleRoot, ".", 0, opts.AppDirSizeLimit)
	if err != nil {
		return Result{}, err
	}
	if err := installBundleEntries(appRoot, bundleRoot, bundleRelPrefix); err != nil {
		return Result{}, err
	}
	return Result{Files: files, Bytes: totalBytes}, nil
}

func parsePinnedOCIRef(raw string) (registry.Reference, digest.Digest, error) {
	if !ociRefCRDPattern.MatchString(raw) {
		return registry.Reference{}, "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid oci-ref format"}
	}
	ref, err := registry.ParseReference(raw)
	if err != nil || ref.Repository == "" || !sha256HexPattern.MatchString(ref.Reference) {
		return registry.Reference{}, "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid oci-ref format"}
	}
	host := ref.Registry
	if host != "localhost" && !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		return registry.Reference{}, "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "oci-ref must include an explicit registry host"}
	}
	d, err := digest.Parse(ref.Reference)
	if err != nil {
		return registry.Reference{}, "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid oci-ref digest"}
	}
	return ref, d, nil
}

func validateSubPathFlag(raw string) (string, error) {
	for _, r := range raw {
		if unicode.IsSpace(r) {
			return "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid sub-path"}
		}
	}
	clean, err := validateBundleRelPath(raw, false, "")
	if err != nil {
		return "", &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid sub-path"}
	}
	return clean, nil
}

func loadRegistryCAPool(caFile string) (*x509.CertPool, error) {
	dir, base := filepath.Split(caFile)
	if base == "" || base == "." || base == ".." {
		return nil, failedErr("registry CA file path is invalid")
	}
	dir = filepath.Clean(dir)
	if dir == "" {
		dir = "."
	}
	root, err := openPinnedNonSymlinkRoot(dir, "registry-ca")
	if err != nil {
		return nil, failedErr("registry CA bundle directory is inaccessible")
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(base)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, failedErr("registry CA bundle must be a regular non-symlink file")
	}
	data, err := readRegularBounded(root, base, maxRegistryCAFileByte, "registry-ca")
	if err != nil {
		return nil, failedErr("registry CA bundle could not be read safely")
	}
	pool, err := registrySystemCertPool()
	if err != nil || pool == nil {
		return nil, failedErr("failed to load system certificate pool")
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, failedErr("registry CA bundle contained no valid PEM certificates")
	}
	return pool, nil
}

func newOCIRepository(ref registry.Reference, pullCreds map[string]auth.Credential, allowHTTP bool) (*remote.Repository, error) {
	return newOCIRepositoryWithOptions(ref, pullCreds, allowHTTP, nil, nil)
}

func newOCIRepositoryWithOptions(ref registry.Reference, pullCreds map[string]auth.Credential, allowHTTP bool, roots *x509.CertPool, extraRealms []stagercontract.BearerRealmRule) (*remote.Repository, error) {
	host := ref.Host()
	if !allowHTTP {
		if normalizeLookupHost(host, false) == "registry-1.docker.io" {
			host = "registry-1.docker.io"
		}
	}
	repo, err := remote.NewRepository(host + "/" + ref.Repository)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid oci-ref repository"}
	}
	repo.PlainHTTP = allowHTTP
	scheme := "https"
	if allowHTTP {
		scheme = "http"
	}
	originURL, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid oci-ref registry host"}
	}
	registryOrigin := canonicalOrigin(originURL)
	base := newTransportFn()
	if roots != nil {
		tr, ok := base.(*http.Transport)
		if !ok {
			return nil, failedErr("registry transport does not support custom CA roots")
		}
		cloned := tr.Clone()
		var tlsCfg *tls.Config
		if cloned.TLSClientConfig != nil {
			tlsCfg = cloned.TLSClientConfig.Clone()
		} else {
			tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tlsCfg.RootCAs = roots
		tlsCfg.MinVersion = tls.VersionTLS12
		cloned.TLSClientConfig = tlsCfg
		base = cloned
	}
	guard := &originGuardTransport{
		base:           base,
		registryOrigin: registryOrigin,
		allowHTTP:      allowHTTP,
		extraRealms:    extraRealms,
	}
	httpClient := &http.Client{
		Transport:     guard,
		CheckRedirect: makeCheckRedirect(registryOrigin, allowHTTP),
	}
	lookupKey := normalizeLookupHost(host, allowHTTP)
	repo.Client = &auth.Client{
		Client: httpClient,
		Cache:  auth.NewCache(),
		Credential: func(_ context.Context, targetHost string) (auth.Credential, error) {
			if normalizeLookupHost(targetHost, allowHTTP) != lookupKey || lookupKey == "" {
				return auth.EmptyCredential, nil
			}
			if cred, ok := pullCreds[lookupKey]; ok {
				return cred, nil
			}
			return auth.EmptyCredential, nil
		},
	}
	return repo, nil
}

func resolveManifest(ctx context.Context, repo *remote.Repository, wantDigest digest.Digest, platOS, platArch string) (v1.Manifest, error) {
	rootBytes, headerMT, err := fetchManifestVerified(ctx, repo, wantDigest, -1, allowedRootMediaTypes)
	if err != nil {
		return v1.Manifest{}, err
	}
	if err := checkStrictJSON(rootBytes, "OCI manifest"); err != nil {
		return v1.Manifest{}, err
	}
	var env struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(rootBytes, &env); err != nil {
		return v1.Manifest{}, failedErr("OCI manifest is invalid")
	}
	rootMT := env.MediaType
	if rootMT == "" {
		rootMT = headerMT
	}
	if !allowedRootMediaTypes[rootMT] {
		return v1.Manifest{}, failedErr("unsupported OCI manifest media type")
	}
	if headerMT != "" && env.MediaType != "" && headerMT != env.MediaType {
		return v1.Manifest{}, failedErr("OCI manifest media type mismatch")
	}

	if allowedIndexMediaTypes[rootMT] {
		var idx v1.Index
		if err := json.Unmarshal(rootBytes, &idx); err != nil {
			return v1.Manifest{}, failedErr("OCI image index is invalid")
		}
		if len(idx.Manifests) == 0 || len(idx.Manifests) > MaxIndexEntries {
			return v1.Manifest{}, failedErr("OCI image index manifest count out of range")
		}
		selected, err := selectIndexManifest(idx.Manifests, platOS, platArch)
		if err != nil {
			return v1.Manifest{}, err
		}
		if err := validateDescriptor(selected, allowedManifestMediaTypes); err != nil {
			return v1.Manifest{}, err
		}
		childBytes, childHeaderMT, err := fetchManifestVerified(ctx, repo, selected.Digest, selected.Size, allowedManifestMediaTypes)
		if err != nil {
			return v1.Manifest{}, err
		}
		if err := checkStrictJSON(childBytes, "OCI image manifest"); err != nil {
			return v1.Manifest{}, err
		}
		var childEnv struct {
			MediaType string `json:"mediaType"`
		}
		if err := json.Unmarshal(childBytes, &childEnv); err != nil {
			return v1.Manifest{}, failedErr("OCI image manifest is invalid")
		}
		childMT := childEnv.MediaType
		if childMT == "" {
			childMT = childHeaderMT
		}
		if !allowedManifestMediaTypes[childMT] || (childHeaderMT != "" && childHeaderMT != selected.MediaType) || (childEnv.MediaType != "" && childEnv.MediaType != selected.MediaType) {
			return v1.Manifest{}, failedErr("OCI child manifest media type mismatch")
		}
		rootBytes = childBytes
	}

	var manifest v1.Manifest
	if err := json.Unmarshal(rootBytes, &manifest); err != nil {
		return v1.Manifest{}, failedErr("OCI image manifest is invalid")
	}
	if len(manifest.Layers) == 0 || len(manifest.Layers) > MaxLayers {
		return v1.Manifest{}, failedErr("OCI image manifest layer count out of range")
	}
	for _, layer := range manifest.Layers {
		if err := validateLayerDescriptor(layer); err != nil {
			return v1.Manifest{}, err
		}
	}
	return manifest, nil
}

func selectIndexManifest(manifests []v1.Descriptor, platOS, platArch string) (v1.Descriptor, error) {
	var exact, nonAttestation []v1.Descriptor
	for _, d := range manifests {
		if d.Annotations[attestationRefTypeKey] == attestationRefTypeValue {
			continue
		}
		if d.Platform != nil && (d.Platform.OS == "unknown" || d.Platform.Architecture == "unknown") {
			continue
		}
		if allowedIndexMediaTypes[d.MediaType] {
			return v1.Descriptor{}, failedErr("nested OCI image indexes are not allowed")
		}
		nonAttestation = append(nonAttestation, d)
		if d.Platform != nil && d.Platform.OS == platOS && d.Platform.Architecture == platArch {
			exact = append(exact, d)
		}
	}
	if len(exact) > 1 {
		return v1.Descriptor{}, failedErr("OCI image index has ambiguous platform match")
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(nonAttestation) == 1 {
		return nonAttestation[0], nil
	}
	return v1.Descriptor{}, failedErr("OCI image index has no matching image manifest")
}

func validateDescriptor(d v1.Descriptor, allowedMedia map[string]bool) error {
	if !sha256HexPattern.MatchString(string(d.Digest)) || d.Size < 0 {
		return failedErr("OCI descriptor has invalid digest or size")
	}
	if len(d.URLs) > 0 || len(d.Data) > 0 {
		return failedErr("OCI descriptor URLs and embedded data are not allowed")
	}
	if allowedMedia != nil && !allowedMedia[d.MediaType] {
		return failedErr("unsupported OCI descriptor media type")
	}
	return nil
}

func validateLayerDescriptor(d v1.Descriptor) error {
	if !sha256HexPattern.MatchString(string(d.Digest)) || d.Size < 0 {
		return failedErr("OCI layer descriptor has invalid digest or size")
	}
	if len(d.URLs) > 0 || len(d.Data) > 0 {
		return failedErr("OCI layer URLs and embedded data are not allowed")
	}
	if _, ok := allowedLayerMediaTypes[d.MediaType]; !ok {
		return failedErr("unsupported OCI layer media type")
	}
	return nil
}

func fetchManifestVerified(ctx context.Context, repo *remote.Repository, wantDigest digest.Digest, wantSize int64, allowedMedia map[string]bool) ([]byte, string, error) {
	desc, rc, err := repo.Manifests().FetchReference(ctx, string(wantDigest))
	if err != nil {
		return nil, "", mapOCIFetchError(err)
	}
	defer func() { _ = rc.Close() }()

	headerMT := desc.MediaType
	if headerMT != "" {
		if parsed, _, err := mime.ParseMediaType(headerMT); err == nil {
			headerMT = parsed
		}
		if !allowedMedia[headerMT] {
			return nil, "", failedErr("unsupported OCI manifest response media type")
		}
	}
	data, err := io.ReadAll(io.LimitReader(rc, MaxManifestSize+1))
	if err != nil {
		return nil, "", failedErr("failed to read OCI manifest")
	}
	if int64(len(data)) > MaxManifestSize {
		return nil, "", failedErr("OCI manifest exceeds maximum size")
	}
	sum := sha256.Sum256(data)
	actual := digest.NewDigestFromBytes(digest.SHA256, sum[:])
	if actual != wantDigest || (wantSize >= 0 && int64(len(data)) != wantSize) {
		return nil, "", &stagercontract.StagerError{Code: stagercontract.ExitDigestMismatch, Msg: "registry manifest digest mismatch"}
	}
	return data, headerMT, nil
}

func fetchVerifiedBlobToFile(ctx context.Context, repo *remote.Repository, desc v1.Descriptor, tmpRoot *os.Root, blobName string, limit int64) error {
	rc, err := repo.Blobs().Fetch(ctx, desc)
	if err != nil {
		return mapOCIFetchError(err)
	}
	defer func() { _ = rc.Close() }()

	out, err := tmpRoot.OpenFile(blobName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return failedErr("failed to create layer scratch file")
	}
	vr := content.NewVerifyReader(rc, desc)
	buf := make([]byte, 32*1024)
	var written int64
	for {
		n, readErr := vr.Read(buf)
		if n > 0 {
			nextWritten, ok := addChecked(written, int64(n), limit)
			if !ok {
				_ = out.Close()
				return bundleTooLargeErr()
			}
			if _, writeErr := out.Write(buf[:n]); writeErr != nil {
				_ = out.Close()
				return failedErr("failed to write layer scratch file")
			}
			written = nextWritten
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			_ = out.Close()
			if errors.Is(readErr, io.ErrUnexpectedEOF) {
				return &stagercontract.StagerError{Code: stagercontract.ExitDigestMismatch, Msg: "registry layer digest mismatch"}
			}
			return failedErr("failed to read layer blob")
		}
	}
	if err := out.Close(); err != nil {
		return failedErr("failed to close layer scratch file")
	}
	if err := vr.Verify(); err != nil || written != desc.Size {
		return &stagercontract.StagerError{Code: stagercontract.ExitDigestMismatch, Msg: "registry layer digest mismatch"}
	}
	return nil
}

func mapOCIFetchError(err error) error {
	var se *stagercontract.StagerError
	if errors.As(err, &se) {
		return se
	}
	// oras-go/v2 blobStore.Fetch returns unexported errors for Content-Length
	// and Docker-Content-Digest mismatches.
	msg := err.Error()
	if strings.Contains(msg, "mismatch Content-Length") || strings.Contains(msg, "digest mismatch in Docker-Content-Digest") {
		return &stagercontract.StagerError{Code: stagercontract.ExitDigestMismatch, Msg: "registry digest or size mismatch"}
	}
	return failedErr("failed to fetch OCI artifact from registry")
}

func openSubPath(stageRoot *os.Root, cleanSubPath string) (*os.Root, error) {
	prefix := ""
	for _, seg := range strings.Split(cleanSubPath, "/") {
		if prefix == "" {
			prefix = seg
		} else {
			prefix += "/" + seg
		}
		info, err := stageRoot.Lstat(prefix)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, failedErr("subPath is missing or not a regular directory")
		}
	}
	subRoot, err := stageRoot.OpenRoot(cleanSubPath)
	if err != nil {
		return nil, failedErr("failed to open subPath directory")
	}
	return subRoot, nil
}

func validateMainExists(bundleRoot *os.Root, cfg map[string]any) error {
	mainPath, ok := cfg["main"].(string)
	if !ok || mainPath == "" {
		return invalidWranglerErr("wrangler.json main is required")
	}
	cleanMain, err := validateBundleRelPath(mainPath, true, "main")
	if err != nil {
		return err
	}
	parts := strings.Split(cleanMain, "/")
	prefix := ""
	for i, seg := range parts {
		if prefix == "" {
			prefix = seg
		} else {
			prefix += "/" + seg
		}
		info, err := bundleRoot.Lstat(prefix)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return invalidWranglerErr("wrangler.json main file is missing or not regular")
		}
		if i < len(parts)-1 {
			if !info.IsDir() {
				return invalidWranglerErr("wrangler.json main parent is not a directory")
			}
		} else if !info.Mode().IsRegular() {
			return invalidWranglerErr("wrangler.json main file is missing or not regular")
		}
	}
	return nil
}

func writeCanonicalWrangler(bundleRoot *os.Root, data []byte, removeJSONC bool) error {
	tmpName := ".kworkerd-wrangler-" + randomHex8()
	if err := writeTempFile(bundleRoot, tmpName, data); err != nil {
		_ = bundleRoot.Remove(tmpName)
		return err
	}
	if err := bundleRoot.Rename(tmpName, wranglerFileName); err != nil {
		_ = bundleRoot.Remove(tmpName)
		return failedErr("failed to install canonical wrangler.json")
	}
	if removeJSONC {
		if err := bundleRoot.Remove(wranglerJSONCName); err != nil && !errors.Is(err, os.ErrNotExist) {
			return failedErr("failed to remove wrangler.jsonc")
		}
	}
	return nil
}

func measureBundleSize(root *os.Root, rel string, depth int, limit int64) (int, int64, error) {
	if depth > MaxArchiveDepth {
		return 0, 0, failedErr("staged bundle exceeds maximum nesting depth")
	}
	f, err := root.Open(rel)
	if err != nil {
		return 0, 0, failedErr("failed to inspect staged bundle")
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return 0, 0, failedErr("failed to read staged bundle")
	}
	files := 0
	var total int64
	for _, entry := range entries {
		child := entry.Name()
		if rel != "." {
			child = rel + "/" + child
		}
		info, err := root.Lstat(child)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return 0, 0, failedErr("staged bundle contains invalid entry")
		}
		if info.IsDir() {
			subFiles, subBytes, err := measureBundleSize(root, child, depth+1, limit-total)
			if err != nil {
				return 0, 0, err
			}
			files += subFiles
			next, ok := addChecked(total, subBytes, limit)
			if !ok {
				return 0, 0, bundleTooLargeErr()
			}
			total = next
			continue
		}
		if !info.Mode().IsRegular() {
			return 0, 0, failedErr("staged bundle contains non-regular file")
		}
		files++
		next, ok := addChecked(total, info.Size(), limit)
		if !ok {
			return 0, 0, bundleTooLargeErr()
		}
		total = next
	}
	return files, total, nil
}

func installBundleEntries(appRoot, bundleRoot *os.Root, bundleRelPrefix string) error {
	f, err := bundleRoot.Open(".")
	if err != nil {
		return failedErr("failed to open staged bundle for install")
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return failedErr("failed to list staged bundle for install")
	}
	var installed []string
	for _, entry := range entries {
		name := entry.Name()
		if err := appRoot.Rename(bundleRelPrefix+"/"+name, name); err != nil {
			for _, done := range installed {
				_ = removeTree(appRoot, done)
			}
			return failedErr("failed to install staged bundle")
		}
		installed = append(installed, name)
	}
	return nil
}

func clearDirEntries(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return failedErr("failed to open app-dir for cleanup")
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return failedErr("failed to list app-dir for cleanup")
	}
	for _, entry := range entries {
		if err := removeTree(root, entry.Name()); err != nil {
			return failedErr("failed to clear app-dir")
		}
	}
	return nil
}

func cleanupPrefixed(root *os.Root, prefix string) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			_ = removeTree(root, entry.Name())
		}
	}
	return nil
}

func randomHex8() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
