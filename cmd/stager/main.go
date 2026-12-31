// Command stager stages Worker bundles into a pod-local RAM-backed /app
// directory as an init container. It holds no ServiceAccount token and reads
// no Kubernetes API object.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/av-elier/kworkerd/internal/stager"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	msgInvalidContract     = "missing or invalid --contract flag"
	msgUnsupportedContract = "unsupported contract version"
)

var (
	contractVersionPattern = regexp.MustCompile(`^[1-9][0-9]*$`)
	stageValueFlags        = map[string]bool{
		stagercontract.FlagWorkerName:          true,
		stagercontract.FlagAppDir:              true,
		stagercontract.FlagSourceDir:           true,
		stagercontract.FlagAppDirSizeLimit:     true,
		stagercontract.FlagOCIRef:              true,
		stagercontract.FlagSubPath:             true,
		stagercontract.FlagPullSecretsDir:      true,
		stagercontract.FlagTmpDir:              true,
		stagercontract.FlagRegistryCAFile:      true,
		stagercontract.FlagAllowedBearerRealms: true,
		stagercontract.FlagEnvOverlayDir:       true,
		stagercontract.FlagEnvRefsDir:          true,
	}
	stageBoolFlags = map[string]bool{
		stagercontract.FlagAllowHTTPRegistry: true,
	}
)

type onceStringFlag struct {
	set bool
	val string
}

func (f *onceStringFlag) String() string { return f.val }

func (f *onceStringFlag) Set(s string) error {
	if f.set {
		return errors.New("duplicate flag")
	}
	f.set = true
	f.val = s
	return nil
}

type onceInt64Flag struct {
	set bool
	val int64
}

func (f *onceInt64Flag) String() string { return strconv.FormatInt(f.val, 10) }

func (f *onceInt64Flag) Set(s string) error {
	if f.set {
		return errors.New("duplicate flag")
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	f.set = true
	f.val = v
	return nil
}

type onceBoolFlag struct {
	set bool
	val bool
}

func (f *onceBoolFlag) String() string { return strconv.FormatBool(f.val) }
func (f *onceBoolFlag) IsBoolFlag() bool {
	return true
}

func (f *onceBoolFlag) Set(s string) error {
	if f.set {
		return errors.New("duplicate flag")
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return err
	}
	f.set = true
	f.val = b
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: expected subcommand 'stage', 'purge', or 'check'")
		return stagercontract.ExitUsage
	}
	switch args[0] {
	case stagercontract.StageSubcommand:
	case stagercontract.PurgeSubcommand:
		return runPurge(args[1:], stdout, stderr)
	case "check":
		return runCheck(args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: expected subcommand 'stage', 'purge', or 'check'")
		return stagercontract.ExitUsage
	}
	// Check --contract before fs.Parse so a stager speaking a newer contract
	// still exits 20 when invoked with removed/renamed flags from an older
	// controller. Both stage and purge call checkContractFlag (D6).
	skipContract, err := checkContractFlag(args[1:], stageValueFlags, stageBoolFlags)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "kworkerd-stager: %s\n", formatStageError(err))
		return stagercontract.ExitCodeOf(err)
	}

	fs := flag.NewFlagSet(stagercontract.StageSubcommand, flag.ContinueOnError)
	// Discard flag package output so raw invalid values (or canary strings) are
	// never echoed to stderr.
	fs.SetOutput(io.Discard)

	var contract int
	var workerName, appDir onceStringFlag
	var appDirSizeLimit onceInt64Flag
	var sourceDir, ociRef, subPath, pullSecretsDir, tmpDir, registryCAFile, allowedBearerRealms, envOverlayDir, envRefsDir onceStringFlag
	var allowHTTPRegistry onceBoolFlag

	fs.IntVar(&contract, stagercontract.FlagContract, 0, "stager contract version")
	fs.Var(&workerName, stagercontract.FlagWorkerName, "Worker name")
	fs.Var(&appDir, stagercontract.FlagAppDir, "target /app directory")
	fs.Var(&appDirSizeLimit, stagercontract.FlagAppDirSizeLimit, "maximum staged bytes")
	fs.Var(&sourceDir, stagercontract.FlagSourceDir, "inline source directory")
	fs.Var(&ociRef, stagercontract.FlagOCIRef, "digest-pinned OCI reference")
	fs.Var(&subPath, stagercontract.FlagSubPath, "optional relative subdirectory in OCI bundle")
	fs.Var(&pullSecretsDir, stagercontract.FlagPullSecretsDir, "optional directory of mounted dockerconfigjson Secrets")
	fs.Var(&tmpDir, stagercontract.FlagTmpDir, "scratch directory for OCI layer verification")
	fs.Var(&registryCAFile, stagercontract.FlagRegistryCAFile, "optional PEM CA bundle file path for OCI registry pulls")
	fs.Var(&allowedBearerRealms, stagercontract.FlagAllowedBearerRealms, "optional comma-separated allowlist of cross-origin Bearer realms")
	fs.Var(&envOverlayDir, stagercontract.FlagEnvOverlayDir, "optional directory containing overlay.json")
	fs.Var(&envRefsDir, stagercontract.FlagEnvRefsDir, "optional directory of mounted ConfigMap/Secret overlay refs")
	fs.Var(&allowHTTPRegistry, stagercontract.FlagAllowHTTPRegistry, "force plain HTTP for OCI pulls")

	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintln(stderr, "usage: stager stage --contract=<n> --worker-name=<name> --app-dir=<dir> --app-dir-size-limit=<bytes> (--source-dir=<dir> | --oci-ref=<ref> --tmp-dir=<dir> [--sub-path=<path>] [--pull-secrets-dir=<dir>] [--registry-ca-file=<path>] [--allowed-bearer-realms=<list>] [--allow-http-registry]) [--env-overlay-dir=<dir> [--env-refs-dir=<dir>]]")
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid stage flags")
		return stagercontract.ExitUsage
	}
	if !skipContract && contract != stagercontract.ContractVersion {
		code := stagercontract.ExitContractMismatch
		msg := msgUnsupportedContract
		if contract == 0 {
			code = stagercontract.ExitUsage
			msg = msgInvalidContract
		}
		_, _ = fmt.Fprintf(stderr, "kworkerd-stager: %s\n", msg)
		return code
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: unexpected positional arguments")
		return stagercontract.ExitUsage
	}
	// Duplicate flags are rejected by onceStringFlag.Set / onceBoolFlag.Set
	// during fs.Parse above with ExitUsage (2).
	if workerName.val == "" || appDir.val == "" || appDirSizeLimit.val <= 0 {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: missing or invalid required stage flags")
		return stagercontract.ExitUsage
	}
	if sourceDir.set == ociRef.set {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: exactly one of --source-dir or --oci-ref is required")
		return stagercontract.ExitUsage
	}
	if (envOverlayDir.set && envOverlayDir.val == "") || (envRefsDir.set && envRefsDir.val == "") || (envRefsDir.set && !envOverlayDir.set) {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid env overlay flags")
		return stagercontract.ExitUsage
	}

	var res stager.Result
	if sourceDir.set {
		if sourceDir.val == "" || subPath.set || pullSecretsDir.set || tmpDir.set || allowHTTPRegistry.set || registryCAFile.set || allowedBearerRealms.set {
			_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid flags for inline staging")
			return stagercontract.ExitUsage
		}
		res, err = stager.StageInline(stager.InlineOptions{
			WorkerName:      workerName.val,
			AppDir:          appDir.val,
			SourceDir:       sourceDir.val,
			EnvOverlayDir:   envOverlayDir.val,
			EnvRefsDir:      envRefsDir.val,
			AppDirSizeLimit: appDirSizeLimit.val,
		})
	} else {
		if ociRef.val == "" || tmpDir.val == "" || (registryCAFile.set && registryCAFile.val == "") || (allowedBearerRealms.set && allowedBearerRealms.val == "") {
			_, _ = fmt.Fprintln(stderr, "kworkerd-stager: missing or invalid required OCI stage flags")
			return stagercontract.ExitUsage
		}
		res, err = stager.StageOCI(context.Background(), stager.OCIOptions{
			WorkerName:          workerName.val,
			AppDir:              appDir.val,
			TmpDir:              tmpDir.val,
			Reference:           ociRef.val,
			SubPath:             subPath.val,
			PullSecretsDir:      pullSecretsDir.val,
			EnvOverlayDir:       envOverlayDir.val,
			EnvRefsDir:          envRefsDir.val,
			AppDirSizeLimit:     appDirSizeLimit.val,
			AllowHTTPRegistry:   allowHTTPRegistry.val,
			RegistryCAFile:      registryCAFile.val,
			AllowedBearerRealms: allowedBearerRealms.val,
		})
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "kworkerd-stager: %s\n", formatStageError(err))
		return stagercontract.ExitCodeOf(err)
	}
	_, _ = fmt.Fprintf(stdout, "staged worker=%s files=%d bytes=%d\n", workerName.val, res.Files, res.Bytes)
	return stagercontract.ExitOK
}

// checkContractFlag scans a subcommand's flags-only arguments (args[1:])
// mirroring Go's flag.parseOne termination and value-consumption rules.
// Precedence:
//   - Duplicate actual --contract occurrences return ExitUsage (2).
//   - --help/-h/-help before any contract or unknown flag returns skip=true so
//     fs.Parse prints usage and exits 2.
//   - Known boolFlags advance without consuming the next token.
//   - Unknown flags without '=' stop scanning conservatively (may take a value);
//     unknown flags with '=' continue scanning so a later mismatch is detected.
//   - A sole actual contract value must match ^[1-9][0-9]*$ and fit in int
//     (else ExitUsage 2) and equal stagercontract.ContractVersion (else
//     ExitContractMismatch 20).
func checkContractFlag(args []string, valueFlags, boolFlags map[string]bool) (skip bool, err error) {
	count := 0
	var contractVal string
	sawUnknown := false
	for i := 0; i < len(args); i++ {
		s := args[i]
		if len(s) < 2 || s[0] != '-' {
			break
		}
		numMinuses := 1
		if s[1] == '-' {
			numMinuses = 2
			if len(s) == 2 { // "--" terminates flags
				break
			}
		}
		name := s[numMinuses:]
		if len(name) == 0 || name[0] == '-' || name[0] == '=' {
			break
		}
		value := ""
		hasValue := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			value = name[eq+1:]
			name = name[:eq]
			hasValue = true
		}
		if name == stagercontract.FlagContract {
			if !hasValue {
				if i+1 >= len(args) {
					return false, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: msgInvalidContract}
				}
				i++
				// #nosec G602 -- bounds verified above via if i+1 >= len(args).
				value = args[i]
			}
			count++
			if count > 1 {
				return false, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: msgInvalidContract}
			}
			contractVal = value
			continue
		}
		if valueFlags[name] {
			if !hasValue && i+1 < len(args) {
				i++
			}
			continue
		}
		if boolFlags[name] {
			continue
		}
		if name == "help" || name == "h" {
			if count == 0 && !sawUnknown {
				return true, nil
			}
			continue
		}
		sawUnknown = true
		if !hasValue {
			break
		}
	}
	if count == 0 {
		return false, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: msgInvalidContract}
	}
	if !contractVersionPattern.MatchString(contractVal) {
		return false, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: msgInvalidContract}
	}
	ver, parseErr := strconv.Atoi(contractVal)
	if parseErr != nil {
		return false, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: msgInvalidContract}
	}
	if ver != stagercontract.ContractVersion {
		return false, &stagercontract.StagerError{Code: stagercontract.ExitContractMismatch, Msg: msgUnsupportedContract}
	}
	return false, nil
}

func formatStageError(err error) string {
	var se *stagercontract.StagerError
	if errors.As(err, &se) {
		return se.Msg
	}
	return "internal staging error"
}

// runCheck executes the offline `check` subcommand: it validates a
// pre-bundled Worker directory without any network access, registry
// credentials, or --contract flag (it is a human/CI offline CLI, not a
// controller-facing contract surface).
func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	// Discard flag package output so raw invalid values (or canary strings)
	// are never echoed to stderr.
	fs.SetOutput(io.Discard)

	var dir, workerName onceStringFlag
	var appDirSizeLimit onceInt64Flag
	var inline onceBoolFlag

	fs.Var(&dir, "dir", "bundle directory to validate")
	fs.Var(&workerName, stagercontract.FlagWorkerName, "Worker name")
	fs.Var(&inline, "inline", "validate as an inline (ConfigMap-sourced) Worker")
	fs.Var(&appDirSizeLimit, stagercontract.FlagAppDirSizeLimit, "maximum cumulative bundle bytes")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintln(stderr, "usage: stager check --dir=<dir> --worker-name=<name> [--inline] [--app-dir-size-limit=<bytes>]")
			return stagercontract.ExitUsage
		}
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid check flags")
		return stagercontract.ExitUsage
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: unexpected positional arguments")
		return stagercontract.ExitUsage
	}
	if !dir.set || dir.val == "" || !workerName.set || workerName.val == "" {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: missing or invalid required check flags")
		return stagercontract.ExitUsage
	}
	// An explicitly passed --app-dir-size-limit must be positive; only an
	// omitted flag falls back to the library default (128 MiB).
	if appDirSizeLimit.set && appDirSizeLimit.val <= 0 {
		_, _ = fmt.Fprintln(stderr, "kworkerd-stager: invalid app-dir-size-limit")
		return stagercontract.ExitUsage
	}

	res, err := stager.CheckBundle(context.Background(), stager.CheckOptions{
		Dir:             dir.val,
		WorkerName:      workerName.val,
		Inline:          inline.val,
		AppDirSizeLimit: appDirSizeLimit.val,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "kworkerd-stager: %s\n", formatStageError(err))
		return stagercontract.ExitCodeOf(err)
	}
	_, _ = fmt.Fprintf(stdout, "ok worker=%s files=%d bytes=%d compatibility_date=%s\n", res.WorkerName, res.Files, res.Bytes, res.CompatibilityDate)
	return stagercontract.ExitOK
}
