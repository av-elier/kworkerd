package stager

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const envOverlayFileName = "overlay.json"

var (
	envCMSubdirPattern  = regexp.MustCompile(`^cm/[0-9]{4}$`)
	envSecSubdirPattern = regexp.MustCompile(`^sec/[0-9]{4}$`)
)

func validateOverlayFlags(overlayDir, refsDir string) error {
	if refsDir != "" && overlayDir == "" {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "env-refs-dir requires env-overlay-dir"}
	}
	return nil
}

// loadEnvOverlay reads and strictly validates overlay.json from overlayDir
// (rejecting a symlink overlay root while pinning kubelet's optional ..data
// symlink). All errors, including oversize overlay.json, return ExitFailed (1)
// with fixed constant messages.
func loadEnvOverlay(overlayDir string) (stagercontract.EnvOverlay, error) {
	if overlayDir == "" {
		return stagercontract.EnvOverlay{}, nil
	}
	ovRoot, err := openPinnedNonSymlinkRoot(overlayDir, "env-overlay-dir")
	if err != nil {
		return stagercontract.EnvOverlay{}, err
	}
	defer func() { _ = ovRoot.Close() }()

	info, err := ovRoot.Lstat(envOverlayFileName)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return stagercontract.EnvOverlay{}, failedErr("overlay.json must be a regular non-symlink file")
	}
	raw, err := readRegularBounded(ovRoot, envOverlayFileName, stagercontract.MaxEnvOverlayBytes, envOverlayFileName)
	if err != nil {
		return stagercontract.EnvOverlay{}, failedErr("overlay.json exceeds size limit or cannot be read")
	}
	if !utf8.Valid(raw) {
		return stagercontract.EnvOverlay{}, failedErr("overlay.json is not valid UTF-8")
	}
	if err := checkStrictJSON(raw, envOverlayFileName); err != nil {
		return stagercontract.EnvOverlay{}, err
	}
	if err := validateOverlayJSONShape(raw); err != nil {
		return stagercontract.EnvOverlay{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var overlay stagercontract.EnvOverlay
	if err := dec.Decode(&overlay); err != nil {
		return stagercontract.EnvOverlay{}, failedErr("overlay.json is invalid")
	}
	if len(overlay.ConfigMapRefs) > stagercontract.MaxConfigMapRefs {
		return stagercontract.EnvOverlay{}, failedErr("too many configMapRefs in overlay.json")
	}
	if len(overlay.SecretRefs) > stagercontract.MaxSecretRefs {
		return stagercontract.EnvOverlay{}, failedErr("too many secretRefs in overlay.json")
	}
	if len(overlay.Vars) > stagercontract.MaxEnvOverlayEntries {
		return stagercontract.EnvOverlay{}, failedErr("too many vars entries in overlay.json")
	}
	return overlay, nil
}

// applyEnvOverlay merges configMapRefs < spec.env.vars < secretRefs on top of
// cfg["vars"]. Within configMapRefs and within secretRefs, duplicate target
// names fail with ExitBindingNameConflict (11); higher tiers override lower
// tiers. Returns changed=true only when at least one overlay entry was written.
// Every error is a *stagercontract.StagerError with a fixed constant message.
func applyEnvOverlay(cfg map[string]any, overlay stagercontract.EnvOverlay, envRefsDir string, sizeLimit int64) (bool, error) {
	if len(overlay.ConfigMapRefs) == 0 && len(overlay.Vars) == 0 && len(overlay.SecretRefs) == 0 {
		return false, nil
	}
	maxTotalBytes := min(sizeLimit, stagercontract.MaxEnvOverlayTotalBytes)
	var totalBytes int64
	totalEntries := 0

	var envRefsRoot *os.Root
	if len(overlay.ConfigMapRefs) > 0 || len(overlay.SecretRefs) > 0 {
		if envRefsDir == "" {
			return false, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "env-refs-dir is required for configMapRefs or secretRefs"}
		}
		var err error
		envRefsRoot, err = openNonSymlinkDirRoot(envRefsDir, "env-refs-dir")
		if err != nil {
			return false, err
		}
		defer func() { _ = envRefsRoot.Close() }()
	}

	cmVars, err := readRefGroup(envRefsRoot, "cm", envCMSubdirPattern, overlay.ConfigMapRefs, maxTotalBytes, &totalBytes, &totalEntries)
	if err != nil {
		return false, err
	}

	for k := range overlay.Vars {
		if err := validateBindingName(k); err != nil {
			return false, err
		}
		if totalEntries >= stagercontract.MaxEnvOverlayEntries {
			return false, failedErr("env overlay exceeds maximum entry count")
		}
		totalEntries++
	}

	secVars, err := readRefGroup(envRefsRoot, "sec", envSecSubdirPattern, overlay.SecretRefs, maxTotalBytes, &totalBytes, &totalEntries)
	if err != nil {
		return false, err
	}

	if len(cmVars) == 0 && len(overlay.Vars) == 0 && len(secVars) == 0 {
		return false, nil
	}

	merged := map[string]any{}
	if existing, ok := cfg["vars"].(map[string]any); ok && existing != nil {
		for k, v := range existing {
			merged[k] = v
		}
	}
	for k, v := range cmVars {
		merged[k] = v
	}
	for k, v := range overlay.Vars {
		merged[k] = v
	}
	for k, v := range secVars {
		merged[k] = v
	}
	cfg["vars"] = merged
	return true, nil
}

func readRefGroup(
	envRefsRoot *os.Root,
	kind string,
	subdirPattern *regexp.Regexp,
	refs []stagercontract.EnvRefSpec,
	maxTotalBytes int64,
	totalBytes *int64,
	totalEntries *int,
) (map[string]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	kindRoot, err := openNonSymlinkSubDir(envRefsRoot, kind, "env ref kind directory")
	if err != nil {
		return nil, err
	}
	defer func() { _ = kindRoot.Close() }()

	out := map[string]string{}
	seenNames := map[string]struct{}{}
	seenSubdirs := map[string]struct{}{}
	for _, ref := range refs {
		if !subdirPattern.MatchString(ref.Subdir) {
			return nil, failedErr("env overlay contains invalid ref subdir")
		}
		if _, dup := seenSubdirs[ref.Subdir]; dup {
			return nil, failedErr("env overlay contains duplicate ref subdir")
		}
		seenSubdirs[ref.Subdir] = struct{}{}

		if ref.Prefix != "" {
			if err := validateBindingName(ref.Prefix); err != nil {
				return nil, err
			}
		}
		if len(ref.Keys) > stagercontract.MaxEnvRefKeys {
			return nil, failedErr("env overlay ref exceeds maximum key count")
		}

		_, idxStr, _ := strings.Cut(ref.Subdir, "/")
		subRoot, err := openPinnedSubRoot(kindRoot, idxStr, "env ref directory")
		if err != nil {
			return nil, err
		}
		readErr := readOneRef(subRoot, ref, maxTotalBytes, totalBytes, totalEntries, seenNames, out)
		_ = subRoot.Close()
		if readErr != nil {
			return nil, readErr
		}
	}
	return out, nil
}

func readOneRef(
	subRoot *os.Root,
	ref stagercontract.EnvRefSpec,
	maxTotalBytes int64,
	totalBytes *int64,
	totalEntries *int,
	seenNames map[string]struct{},
	out map[string]string,
) error {
	if len(ref.Keys) > 0 {
		seenKeys := map[string]struct{}{}
		for _, km := range ref.Keys {
			if !stagercontract.ValidConfigKey(km.Key) {
				return failedErr("env overlay contains invalid key name")
			}
			if _, dup := seenKeys[km.Key]; dup {
				return failedErr("env overlay contains duplicate key mapping")
			}
			seenKeys[km.Key] = struct{}{}

			// Lstat BEFORE readRegularBounded so os.ErrNotExist is handled
			// directly and dangling/direct symlinks always fail closed.
			info, err := subRoot.Lstat(km.Key)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) && ref.Optional {
					continue
				}
				return failedErr("required env overlay key is missing or inaccessible")
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return failedErr("env overlay entry must be a regular non-symlink file")
			}

			baseName := km.Key
			if km.As != "" {
				baseName = km.As
			}
			if err := importOverlayEntry(subRoot, km.Key, ref.Prefix+baseName, maxTotalBytes, totalBytes, totalEntries, seenNames, out); err != nil {
				return err
			}
		}
		return nil
	}

	dirFile, err := subRoot.Open(".")
	if err != nil {
		return failedErr("failed to open env ref directory")
	}
	entries, err := dirFile.ReadDir(stagercontract.MaxEnvRefKeys + 1)
	_ = dirFile.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return failedErr("failed to list env ref directory")
	}
	if len(entries) > stagercontract.MaxEnvRefKeys {
		return failedErr("env overlay ref exceeds maximum key count")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := entry.Name()
		info, err := subRoot.Lstat(name)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return failedErr("env overlay entry must be a regular non-symlink file")
		}
		if err := importOverlayEntry(subRoot, name, ref.Prefix+name, maxTotalBytes, totalBytes, totalEntries, seenNames, out); err != nil {
			return err
		}
	}
	return nil
}

func importOverlayEntry(
	subRoot *os.Root,
	key string,
	target string,
	maxTotalBytes int64,
	totalBytes *int64,
	totalEntries *int,
	seenNames map[string]struct{},
	out map[string]string,
) error {
	if err := validateBindingName(target); err != nil {
		return err
	}
	if _, dup := seenNames[target]; dup {
		return &stagercontract.StagerError{
			Code: stagercontract.ExitBindingNameConflict,
			Msg:  "duplicate binding name in env overlay",
		}
	}
	seenNames[target] = struct{}{}

	if *totalEntries >= stagercontract.MaxEnvOverlayEntries {
		return failedErr("env overlay exceeds maximum entry count")
	}
	*totalEntries++

	remaining := maxTotalBytes - *totalBytes
	if remaining < 0 {
		return bundleTooLargeErr()
	}
	raw, err := readRegularBounded(subRoot, key, remaining, "env overlay entry")
	if err != nil {
		return err
	}
	nextTotal, ok := addChecked(*totalBytes, int64(len(raw)), maxTotalBytes)
	if !ok {
		return bundleTooLargeErr()
	}
	*totalBytes = nextTotal

	if !utf8.Valid(raw) {
		return failedErr("env overlay value is not valid UTF-8")
	}
	out[target] = string(raw)
	return nil
}

// validateOverlayJSONShape enforces exact case-sensitive field names (blocking
// encoding/json case-insensitive field aliasing) and rejects null values in vars.
func validateOverlayJSONShape(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return failedErr("overlay.json is invalid")
	}
	for k, v := range top {
		switch k {
		case "vars":
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				return failedErr("overlay.json vars must be an object")
			}
			var vars map[string]json.RawMessage
			if err := json.Unmarshal(v, &vars); err != nil {
				return failedErr("overlay.json vars must be an object")
			}
			for _, vv := range vars {
				if bytes.Equal(bytes.TrimSpace(vv), []byte("null")) {
					return failedErr("overlay.json vars values must be strings")
				}
			}
		case "configMapRefs", "secretRefs":
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				continue
			}
			var refs []map[string]json.RawMessage
			if err := json.Unmarshal(v, &refs); err != nil {
				return failedErr("overlay.json refs must be an array")
			}
			for _, ref := range refs {
				for rk, rv := range ref {
					switch rk {
					case "subdir", "optional", "prefix":
					case "keys":
						if bytes.Equal(bytes.TrimSpace(rv), []byte("null")) {
							continue
						}
						var keys []map[string]json.RawMessage
						if err := json.Unmarshal(rv, &keys); err != nil {
							return failedErr("overlay.json keys must be an array")
						}
						for _, km := range keys {
							for kk := range km {
								if kk != "key" && kk != "as" {
									return failedErr("overlay.json contains unknown key mapping field")
								}
							}
						}
					default:
						return failedErr("overlay.json contains unknown ref field")
					}
				}
			}
		default:
			return failedErr("overlay.json contains unknown top-level field")
		}
	}
	return nil
}

func validateBindingName(name string) error {
	if name == "" || len(name) > stagercontract.MaxBindingNameLen || !bindingNamePattern.MatchString(name) {
		return &stagercontract.StagerError{
			Code: stagercontract.ExitBindingNameConflict,
			Msg:  "invalid binding name in env overlay",
		}
	}
	return nil
}

func openNonSymlinkSubDir(parent *os.Root, name, label string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, failedErr(label + " must be a non-symlink directory")
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, failedErr(label + " is not accessible")
	}
	return sub, nil
}
