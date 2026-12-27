# Block 5 — Bundle stager

This file records Block 5 of [roadmap.md](../roadmap.md) (rows 5.1 to 5.4) under the Working Loop of [README.md](README.md).

## Entry audit (after the close-out of Block 4, at `ad7d3a4`)

An audit of the process and of the plan only: no code, test, or manifest was changed. It read the close-outs of Blocks 1 to 4, the roadmap, the Working Loop, `docs/architecture.md` §3, `docs/api-reference.md` §7, and the Block 4 code the stager plugs into (`internal/controller/deployment.go`, `internal/controller/rollout.go`, `internal/hmackey/loader.go`, `cmd/stager/main.go`, `.github/workflows/release-oci-bundle.yml`).

### Open items of Blocks 1 to 4

Every open item of every earlier close-out, with its owner. Items marked *new* had no owner or no row before this audit; they were added to the close-out of Block 4 and to the roadmap.

| Item | From | Owner | Touches Block 5 |
| :--- | :--- | :--- | :--- |
| Real staging and `workerd` serving HTTP `:80` | Block 4 (R1, Step 4.5) | 5.1, then 8.1 | yes: the k3d run of the block closes it |
| `secrets_store_secrets` reads `<NAME>` or `WORKERD_SECRET_<NAME>` | Block 4 (R1) | 6.2 | no |
| `otlpHeadersSecretRef` `ReferenceNotFound`; `stagerImage` in `status.reconciledRevision` | Block 4 (Step 4.4) | 6.3 and a decision in 6 | the digest already covers `--stager-image` |
| *new:* one rollout of every `Worker` after the loss of the HMAC key (test), and its runbook | Block 2 (Step 2.1), lost in the close-outs of Blocks 3 and 4 | 6.3, 9.3 | no |
| `NetworkPolicy` enforcement, `:7000` negative tests and kubelet probe, manager egress to the API server, `OwnerReferencesPermissionEnforcement` | Blocks 2 to 4 | 8.1 (user earlier if a cluster is at hand) | no |
| Live kubelet `ImagePullBackOff`, 20 s bound behind silent stores, `gs://`/custom CA/OTEL on live `workerd` | Blocks 3, 4 | 8.2 | optional: a stager image with a wrong digest in the k3d run of this block shows the first one cheaply |
| Remote CI, `go test -race` (the 1.25.0 CEL flake is closed by D11 = 1.28 below) | Blocks 1 to 4 | the user | no |
| *new (made explicit):* `make` targets and `+x` of `hack/*.sh` on Linux; the image build on Linux is done (`podman build -f Containerfile`, Step 4.5) | Block 1 | the user, with CI | no |
| *closed at entry of Block 5:* decision D11 — user chose **1.28** (`1.28.3` and `1.35.0` matrix) | Block 1 | closed (user) | yes: CI/Makefile/scripts updated |
| `status.lastProbedAt` unwritten | Block 3 | none (decision of Step 3.2) | no |

Record defects fixed by this audit: the close-outs of Blocks 3 and 4 named "the closing commit" instead of `2b554dd` and `ad7d3a4`; the status row of Block 3 in [README.md](README.md) still showed the hand-off to 4.1 as open; roadmap row 2.5 did not say that 4.4 already built the rollout mechanism.

### Process findings of Block 4 that carry into Block 5

| Finding | Correction |
| :--- | :--- |
| An item of Block 2 lost its owner, because each gate looks only at the previous close-out | Adopted in the Working Loop: open items are carried by name until closed, and gates and plans check all earlier close-outs (the table above is the register at the entry of Block 5) |
| Step numbers did not match roadmap rows (Step 4.1 built 4.3, Step 4.2 built 4.1, Step 4.4 built 4.4 and 4.5) | Adopted: each heading names its roadmap row when the numbers differ |
| Step 4.5 needed four whole-cluster runs on one plan revision (cap two), and two review-fix commits lacked `Reviewed commit:` | Already adopted at the close-out of Block 4 (numbered run directories, isolated probe of a changed step, `Reviewed commit:`); this audit adds nothing |
| Steps 4.3 and 4.4 kept the plan body as initial and the accepted revisions only in the review table | Kept as is (the rule of Block 4 forbids retitling an unchanged plan); the implementation comparison must still walk both |

### Is the roadmap plan of Block 5 right?

In substance yes: the four rows match architecture.md §3 and the API reference. They had nine gaps against what Blocks 1 to 4 built, now written into the rows of the roadmap as "Corrected by the entry audit of Block 5":

1. **The stager reads no API object.** It has no service-account token; it reads the `<name>-source` volume at `/var/run/kworkerd/source` (`--source-dir`) that Step 4.2 mounts, and later the pull Secrets as volumes.
2. **How a stager check becomes a condition was unspecified.** API reference §7 names the stager as maker of `WranglerJsonInvalid`, `BindingNameConflict`, `BundleTooLarge`, but only the controller writes status, and the `Pod` cache of Step 4.4 keeps exit codes only. A fixed exit-code table shared by both binaries is the channel; `classifyPodFailure` (Block 4 code) maps it to `InputsReady` plus `FleetAvailable=False/StagingFailed`. `InputsReady` has no writer yet.
3. **`compatibility_date`** must be at least `2024-04-03` and not later than the build of the pinned `workerd` image, which rejects future dates; probe it.
4. **5.2 overreached into 6.1.** Names produced by `prefix`/`keys[].as` and duplicates within one precedence level need overlay inputs; moved to 6.1. 5.2 checks the `vars` of `wrangler.json` itself and the both-files ambiguity.
5. **`release-oci-bundle.yml` pushes an image index with attestation manifests** (default of `docker/build-push-action@v6`); 5.3 must select the image manifest and skip attestations.
6. **Extraction safety and size** are streamed: absolute paths, `..`, escaping links, device files rejected; uncompressed bytes counted against `appDirSizeLimit`.
7. **Registry CA has no API field** (decision 1 below), and the k3d run needs a registry that the stager can reach.
8. **5.4 conflicts with the principle "the controller never pulls OCI images"** (decision 2 below).
9. **kind → k3d** for the acceptance of 5.1 and 5.3 (kind with an enforcing CNI is 8.1); `stageResources` of 5.3 already landed in 4.2; architecture.md §3 still names kubelet image volumes, which D5 defers.

### Decisions recorded at the entry of Block 5 (user)

| # | Question | Decision |
| :--- | :--- | :--- |
| 1 | Registry CA for the stager | **System roots only in `v1alpha1`**, plus a dev-only manager flag (`--allow-http-registry`) that lets the stager use a plain-HTTP registry (mirrors `--allow-http-bucket-endpoints`); the bucket CA is never given to the stager |
| 2 | Stager version marker | **Contract flag `--contract=<n>`** passed by the controller; stager exits with a dedicated code if incompatible; controller reports a new reason while the old `ReplicaSet` keeps serving (`maxUnavailable: 0`); covers `stage` and `purge` (D6) |
| 3 | D11 minimum Kubernetes version | **1.28** (raised from 1.25; `Makefile`, `ci.yml`, `hack/test.sh`, `hack/verify-crds.sh` switch default to `1.28.3` and matrix to `["1.28.3", "1.35.0"]`) |

### Proposed steps

| Step | Roadmap row | Notes |
| :--- | :--- | :--- |
| 5.1 | 5.1 | Stager skeleton, flag and exit-code contract, inline mode, `InputsReady` mapping in the controller |
| 5.2 | 5.2 | `wrangler.jsonc`, allowed keys, path checks, `vars` names of `wrangler.json` |
| 5.3 | 5.4 | Contract version (small; fixes the flag set before OCI adds flags) |
| 5.4 | 5.3 | OCI and ORAS pull |
| 5.5 | — | k3d run of the block: inline `hello from kworkerd` through `Service:80` (M2), live `StagingFailed`/`InputsReady`, OCI image and ORAS artifact from an in-cluster registry pinned by digest, digest mismatch, `restricted` PSS, log scan for values; optionally a live `ImagePullBackOff` |

### Probes the plans need (Working Loop rule 1)

- The pinned `workerd` image: latest accepted `compatibility_date`; startup on a `wrangler.json` written by the stager with `assets.directory`.
- The JSONC parser and the OCI library (`go-containerregistry` or `oras-go`): pull by digest, an index from `docker buildx` with attestations, both ORAS media types, whiteouts, against a registry on a k3d cluster.
- A registry image pinned by digest that the kubelet (stager image) and pods (bundle) can both reach on k3d, and the `oras` CLI in WSL `FedoraLinux-43`.
- On a real kubelet: the exit code of a failed init container in `state` and `lastState`, as the Pod cache of 4.4 keeps it.

## Step 5.1 — Stager skeleton, flag/exit-code contract, inline mode, and `InputsReady` mapping (roadmap 5.1)

### Plan (revised after three plan reviews)

#### 1. Pre-plan probes (`<scratch>/probe-5-1.log` and `probe-5-1-meta.log`)

Ran against the pinned image `cloudflare/workerd@sha256:21173d88ca2c990bfc90e8fa5e3d12ce9d782d6af1811f0a4e5f262adf6d622d` (`4e066acbb49c`) in WSL `FedoraLinux-43` (`podman`, `--network=none` / `--network=host`, `--user 65532:65532`, `--read-only`, writable `/data` bind-mount):

- **Binary & entrypoint (`probe-5-1-meta.log`):** `workerd 2026-12-17`, `v8 16.0.141.12`. `Digest=["docker.io/cloudflare/workerd@sha256:21173d88ca2c990bfc90e8fa5e3d12ce9d782d6af1811f0a4e5f262adf6d622d",...]`, `Entrypoint=["/usr/local/bin/workerd","serve","/app","--socket-addr=http=*:8787"]`, `Cmd=null`, `WorkingDir="/home/nonroot"`, `Env=["PATH=...","SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"]`. So `deployment.go`'s `workerdArgs` (`--experimental --cluster-addr=$(POD_IP):7000 --data-dir=/data`) append directly to `serve /app --socket-addr=http=*:8787`.
- **`compatibility_date` (`probe-5-1.log`, `probe-5-1-meta.log`):** `2024-04-02`, `2024-04-03`, `2026-01-01`, `2026-12-16`, `2026-12-17`, `2026-12-18`, `2026-12-20` all listened on `:8787` (`RC=124` on `timeout`). `2027-01-01` exited `1` with both `"newest date supported by this server binary is 2026-12-31"` and `"Can't set compatibility date in the future: 2027-01-01. Today's date (UTC) is 2026-12-20"`. `workerd serve --help` confirms `secrets_store_secrets` and `ratelimits` need `>= 2024-04-03` (or `rpc` flag).
- **Inline serving & examples (`probe-5-1.log`, `probe-5-1-meta.log`):** `examples/worker-inline.yaml` served `hello from kworkerd: /hello` (`HTTP 200`); `examples/worker-inline-do.yaml` served `{"count":1,"env":"staging","hasToken":true}` (`HTTP 200`, with `-e API_TOKEN=dummy`, confirming Block 6.2's R1 note); deploy-only keys (`observability`, `account_id`, `workers_dev`, `routes`) logged warnings and served `HTTP 200`; `assets.directory: "./public"` served `<h1>hi</h1>` (`HTTP 200`).
- **Rejection checks (`probe-5-1-meta.log`):** missing `compatibility_date` (`RC=1`), missing `main` (`RC=1`), and `no_bundle: false` (`RC=1`, read-only `/app`).
- **WSL tooling (`probe-5-1-meta.log`):** `podman`, `k3d`, `kubectl`, `python3`, `curl`, `jq`, `openssl` present; `oras` and `go` missing. `podman` rejects `--tmpfs ... uid=65532` (seen in earlier failed probe attempt; switched to bind-mounted `chown 65532:65532`).
- **Unprobed assumptions (verified live in Step 5.5):** real kubelet `InitContainerStatuses` transitions (including `State.Terminated`, `CrashLoopBackOff`, and brief `State.Running` with `LastTerminationState.Terminated.ExitCode != 0`), real kubelet ConfigMap `..data/` symlink layout, and OOMKilled (`137`) / SIGTERM (`143`) exit codes on k3s.

#### 2. Scope & design

**In scope for Step 5.1** (Step 5.2 adds JSONC, allowed-keys, path-escape, `vars` binding-name checks, and ambiguous `wrangler.json`+`wrangler.jsonc`; Step 5.3 adds `--contract=<n>`; Step 5.4 adds OCI/ORAS pull and `--allow-http-registry`; Step 5.5 runs k3d and closes Block 4's open item "Real staging and `workerd` serving HTTP `:80`"):

1. **Shared contract package `internal/stagercontract`** (imported by both `cmd/stager` and `internal/controller`; zero controller-runtime/client-go dependency so the stager stays tiny and reads no API object):
   - Subcommand constant: `StageSubcommand = "stage"`.
   - Flag name constants: `FlagWorkerName = "worker-name"`, `FlagAppDir = "app-dir"`, `FlagSourceDir = "source-dir"`, `FlagAppDirSizeLimit = "app-dir-size-limit"`.
   - Compatibility date constants (no wall-clock `time.Now()` comparison; updated when `--workerd-image` advances):
     - `MinCompatibilityDate = "2024-04-03"` (minimum required by `secrets_store_secrets` and `ratelimits` in `workerd serve --help`).
     - `DefaultCompatibilityDate = "2026-12-17"` (release date of the pinned `workerd 2026-12-17` image; satisfies `Min <= Default <= Max`).
     - `MaxCompatibilityDate = "2026-12-31"` (probed upper bound accepted by `workerd 2026-12-17` in `probe-5-1.log`).
   - Exit codes:
     - `ExitOK = 0`
     - `ExitFailed = 1` (generic/unexpected/IO/runtime failure)
     - `ExitUsage = 2` (missing/invalid CLI flags or subcommand, `--help`)
     - `ExitWranglerJsonInvalid = 10` (invalid `wrangler.json` syntax, non-object top level, trailing data, invalid or out-of-range `compatibility_date`)
     - `ExitBundleTooLarge = 12` (staged output exceeds `--app-dir-size-limit`)
     - Unmapped generic codes: `1`, `2`, `137` (OOMKilled), `143` (SIGTERM), and Go panics (`2`) remain generic `StagingFailed` with no `InputsReady` mapping. Reserved for later steps (not mapped in `ExitCodeToReason` until emitted): `11` (`BindingNameConflict`, Step 5.2/6.1), `20` (contract mismatch, Step 5.3), `21` (digest mismatch, Step 5.4).
   - `ExitCodeToReason(code int32) (reason string, ok bool)`: maps `10` -> `"WranglerJsonInvalid"` and `12` -> `"BundleTooLarge"`.
   - `ValidWorkerName(name string) bool`: RFC 1035 label, 1..50 chars (`^[a-z]([a-z0-9-]{0,48}[a-z0-9])?$`), matching the CRD rule.
   - `StagerError` error type (`Code int`, `Msg string`) + `ExitCodeOf(err error) int` helper.

2. **Staging logic `internal/stager`** (pure Go stdlib + `internal/stagercontract`):
   - `type InlineOptions struct { WorkerName, AppDir, SourceDir string; AppDirSizeLimit int64 }`.
   - Package-level hook variables (unexported, used by unit tests only) for fault injection on write/rename rollback (`renameFn`).
   - `StageInline(opts InlineOptions) (Result, error)`:
     - Validate `ValidWorkerName(opts.WorkerName)`, non-empty `AppDir` and `SourceDir`, and **`opts.AppDirSizeLimit > 0`** (reject `<= 0` with `ExitUsage` — size limit cannot be disabled).
     - Check `AppDir` with `os.Lstat`: must exist, must **not** be a symlink (`ModeSymlink == 0`), and must be a directory. Open `appRoot, err := os.OpenRoot(opts.AppDir)` (Go 1.26 kernel-enforced confinement on Linux and Windows).
     - Pin `SourceDir` generation once so a concurrent ConfigMap update cannot mix `index.js` and `wrangler.json` across `..data` generations:
       - If `os.Lstat(filepath.Join(opts.SourceDir, "..data"))` succeeds, resolve `sourceRoot, err := filepath.EvalSymlinks(filepath.Join(opts.SourceDir, "..data"))` and ensure `sourceRoot` stays inside `EvalSymlinks(opts.SourceDir)` via `filepath.Rel` (rejecting `..` escape).
       - Otherwise `sourceRoot, err := filepath.EvalSymlinks(opts.SourceDir)`.
       - Open `srcRoot, err := os.OpenRoot(sourceRoot)` (rejects absolute paths, `..`, and any symlink escaping `sourceRoot`).
     - Bounded read helper `readRegularBounded(root *os.Root, name string, maxBytes int64) ([]byte, error)`:
       - Stat via `root.Stat(name)` (must be a regular file, not a dir/device/FIFO); open via `root.Open(name)`; verify `f.Stat().Mode().IsRegular()`.
       - Read via `io.LimitReader(f, maxBytes+1)` (if `maxBytes < math.MaxInt64`); if `int64(len(b)) > maxBytes`, return `ExitBundleTooLarge` immediately before allocating unbounded memory.
       - Note: `os.OpenRoot` rejects symlinks escaping `sourceRoot`; once `..data` is pinned, kubelet's ConfigMap files inside `..data/` are plain regular files.
     - Read `index.js` with `maxBytes = opts.AppDirSizeLimit` (missing or non-regular -> `ExitFailed`, nothing written).
     - Read optional `wrangler.json` with `maxBytes = opts.AppDirSizeLimit`:
       - If `os.IsNotExist(err)`: start with `cfg := map[string]any{}`.
       - Otherwise parse strictly via `encoding/json`: `dec := json.NewDecoder(bytes.NewReader(raw)); dec.UseNumber()`, decode one value into `var doc any`, verify `doc` is `map[string]any` (not `null`/array/scalar), check no trailing tokens remain (`dec.Decode(&struct{}{}) == io.EOF`). Any error -> `ExitWranglerJsonInvalid` with a fixed sanitized message (never echoing file contents or `vars` values).
     - Apply enforced fields (always overwriting any user-supplied `name`, `main`, `no_bundle`):
       - `cfg["name"] = opts.WorkerName`
       - `cfg["main"] = "index.js"`
       - `cfg["no_bundle"] = true`
     - `compatibility_date`:
       - If absent: set `cfg["compatibility_date"] = stagercontract.DefaultCompatibilityDate` (`"2026-12-17"`).
       - If present: must be a string matching `^\d{4}-\d{2}-\d{2}$`, parse with `time.Parse("2006-01-02", s)`, and satisfy `stagercontract.MinCompatibilityDate <= s && s <= stagercontract.MaxCompatibilityDate`; otherwise return `ExitWranglerJsonInvalid` with a fixed sanitized message. (No wall-clock `time.Now()` comparison.)
     - Encode canonical `wrangler.json` via `json.NewEncoder` (`SetEscapeHTML(false)`, deterministic sorted map keys, trailing newline).
     - Checked `int64` size check (no overflow): `indexLen := int64(len(indexBytes))`, `wranglerLen := int64(len(wranglerBytes))`; if `wranglerLen > opts.AppDirSizeLimit-indexLen`, return `ExitBundleTooLarge` **before** creating any file in `AppDir`. (Note: exact logical bytes are enforced here; `AppDirMemoryMargin = 64Mi` and `StageMemoryMargin = 32Mi` absorb tmpfs page rounding and transient 2x temp-file peak for inline bundles whose API maxima are `64KiB + 16KiB`.)
     - Two-file atomic staging inside `appRoot`:
       - Create, write, `Chmod(0o644)`, and `Close` **both** temp files (`.kworkerd-stage-index-<hex>` and `.kworkerd-stage-wrangler-<hex>`, opened with `O_CREATE|O_EXCL|O_WRONLY`) **before** renaming either. On any write/close failure, remove both temp files and leave `AppDir` untouched.
       - Rename temp index -> `index.js`, then temp wrangler -> `wrangler.json`. If the second rename fails, remove `index.js` and the remaining temp wrangler so no mismatched half-staged bundle remains.
     - Return `Result{Files: 2, Bytes: indexLen + wranglerLen}` so `cmd/stager` prints only fixed metadata (`worker`, `files`, `bytes`).

3. **CLI entrypoint `cmd/stager/main.go`:**
   - Replace stub with `os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))` for in-process unit testing.
   - Require `args[0] == stagercontract.StageSubcommand` (else print fixed usage to stderr, return `ExitUsage`).
   - Create `fs := flag.NewFlagSet("stage", flag.ContinueOnError)` and call **`fs.SetOutput(io.Discard)`** so Go's `flag` package never echoes raw invalid flag values (or canary strings) to stderr. On `fs.Parse` error, print fixed `"invalid stage flags"` (or usage for `errors.Is(err, flag.ErrHelp)`) and return `ExitUsage (2)`.
   - Flags: `--worker-name`, `--app-dir`, `--source-dir`, `--app-dir-size-limit` (all four required; `--app-dir-size-limit` must be `> 0`; reject unexpected positional args with `ExitUsage`).
   - Print one concise line to `stdout` on success (no code/config contents); print sanitized error category to `stderr` on failure and return `stagercontract.ExitCodeOf(err)`.
   - Zero service-account token, zero Kubernetes API client, zero secret/source contents in stdout/stderr.

4. **Controller wiring (touches Block 4 code: `internal/controller/deployment.go`, `internal/controller/rollout.go`, `internal/controller/worker.go`, `internal/controller/clusterkey.go`):**
   - `BuildDeployment` (`deployment.go:470`): use `stagercontract.StageSubcommand` and `stagercontract.Flag*` constants; append `"--" + stagercontract.FlagAppDirSizeLimit + "=" + strconv.FormatInt(res.appDirLimit.Value(), 10)` to `stageArgs`.
     - Existing callers updated: `internal/controller/deployment_test.go:205` (default `134217728`), `:322` (OCI keeps `--app-dir-size-limit`, omits `--source-dir`), `:352` (custom `268435456`).
     - `reconciledRevision` HMAC is unaffected (does not digest `appDirSizeLimit`; `emptyDir.sizeLimit` already rolls pods when changed).
   - `rollout.go`:
     - Define `type podFailure struct { fleetReason, fleetMsg, inputsReason, inputsMsg string }`.
     - `classifyPodFailure(pod *corev1.Pod) podFailure`: for `State.Terminated` with `ExitCode != 0` or `State.Waiting.Reason == "CrashLoopBackOff"` with `LastTerminationState.Terminated.ExitCode != 0`, set `fleetReason = ReasonStagingFailed` and `fleetMsg`. Only when `cs.Name == StageContainerName` and `inputsReason, ok := stagercontract.ExitCodeToReason(exitCode); ok`, also populate `inputsReason` and `inputsMsg = fmt.Sprintf("Pod %s init container %s exited with code %d (%s)", pod.Name, cs.Name, exitCode, inputsReason)`.
     - `inspectPods(ctx context.Context, reader ctrlclient.Reader, worker *v1alpha1.Worker, dep *appsv1.Deployment) (podFailure, error)`: scans non-terminating Pods of the current `ReplicaSet` sorted by name; tier precedence is (1) mapped `inputsReason != ""`, (2) generic `ReasonStagingFailed`, (3) `ReasonImagePullBackOff` (first by sorted name within each tier).
     - `evaluateFleet(worker *v1alpha1.Worker, dep *appsv1.Deployment, pf podFailure) (fleet v1alpha1.Condition, explicitPhase string)`: pure fleet-state function (no `Ready` or `InputsReady` returned; order stays `ScaledToZero`/`Suspended` -> `RolloutStalled` -> `StagingFailed`/`ImagePullBackOff` -> `True` -> `Unknown/Reconciling`).
   - `clusterkey.go` / `worker.go`:
     - Replace `workerReady` with a single `deriveReady(storeReady, clusterKey v1alpha1.Condition, inputs *v1alpha1.Condition, fleet *v1alpha1.Condition) v1alpha1.Condition` enforcing the exact Step 5.1 evaluation order on every path: `StoreReady` -> `ClusterKeyReady` -> `InputsReady` -> `FleetAvailable` -> `Unknown/Reconciling`. (Call from `reconcileFleet` on `clusterKey != True`, `!sources.valid`, `fleetFail`, and after `evaluateFleet`.)
     - Remove `&& !isRolloutStalled(liveDep)` at `worker.go:448` so `inspectPods` runs whenever `desired > 0 && liveDep.Status.ObservedGeneration >= liveDep.Generation`. Thus, after 600s `progressDeadlineSeconds`, a persistent `stage` exit `10`/`12` keeps `InputsReady=False/<reason>` and `Ready=False/<reason>` alongside `FleetAvailable=False/RolloutStalled`.
     - Derive `inputsCond` in `reconcileFleet` directly from `pf.inputsReason`:
       - When `pf.inputsReason != ""`: `inputsCond = &Condition{InputsReady, False, pf.inputsReason, pf.inputsMsg}`; append to `conditions`.
       - When `pf.inputsReason == ""`: `inputsCond = nil` (never falsely claim `InputsReady=True` before Block 6.3 checks references!).
     - **Clearing persisted `InputsReady=False` (`status.go:90` merges conditions, never replaces):** inside `applyStatus` (`worker.go:465-491`, which runs inside `WriteStatus` **after** the `SetCondition` loop at `worker.go:845`), when `inputsCond == nil`, call `RemoveCondition(status.Conditions, CondInputsReady)`. This clears stale `InputsReady=False` on recovery, on generic exit `1`, and on `desired == 0`.
     - **Early returns (`applyStatus == nil`):** `bind` early returns (`StoreNotFound`, `NamespaceNotAllowed`, `StoreTerminating`, `refused != nil`) and `reconcileFleet` early returns (`clusterKey.Status != True`, `!sources.valid`, `ForeignObject`, `RuntimeClassNotFound`, `InvalidResources`) leave any prior `InputsReady` untouched (matching `FleetAvailable` preservation on revocation/refusal), while `deriveReady` reports the active higher-priority condition (`StoreReady` / `ClusterKeyReady` / `fleetFail`).
   - Zero RBAC change: stager reads local volume only; controller already has `pods`/`replicasets` `get;list;watch`.

5. **Docs updates:**
   - `docs/api-reference.md` §6: update `InputsReady` row (Step 5.1 writes `InputsReady=False/<reason>` from stager exit codes `10`/`12`, clears it when absent, leaves reference checks for Block 6.3); update `Ready` row to the exact priority chain `StoreReady` -> `ClusterKeyReady` -> `InputsReady` -> `FleetAvailable` (noting Block 6.3 adds pre-fleet reference checks).
   - `docs/api-reference.md` §7: note the exit-code channel (`10` = `WranglerJsonInvalid`, `12` = `BundleTooLarge`; `1`, `2`, `137`, `143` remain unmapped generic `StagingFailed`).
   - `docs/development.md`: document `internal/stagercontract` (exit-code table, `compatibility_date` bounds), `internal/stager` (`..data` pinning, `os.OpenRoot`, bounded reads, two-file atomic staging), and `cmd/stager`.

#### 3. Acceptance criteria & test plan

1. `internal/stagercontract`: unit tests for `ExitCodeToReason` (`10`, `12`, unknown `0/1/2/11/99/137/143`), `ValidWorkerName`, `ExitCodeOf`, and `MinCompatibilityDate <= DefaultCompatibilityDate <= MaxCompatibilityDate`.
2. `internal/stager`: unit tests covering:
   - inline with `index.js` only -> writes `index.js` and canonical `wrangler.json` (`name`, `main: "index.js"`, `no_bundle: true`, `compatibility_date: "2026-12-17"`).
   - dedicated overwrite fixture (`"name":"wrong","main":"wrong.js","no_bundle":false,"compatibility_date":"2026-01-01"`) -> overwrites `name`/`main`/`no_bundle`, preserves user `compatibility_date`; plus `examples/worker-inline-do.yaml` fixture and large integer preserved via `dec.UseNumber()` (no float64 scientific notation).
   - ConfigMap-style `..data` symlink layout (`..data -> ..gen1`, `index.js -> ..data/index.js`, `wrangler.json -> ..data/wrangler.json`) -> succeeds, writes regular files, pins `..data` once (concurrent swap probe test or `..data` escaping symlink rejected); symlink `AppDir` rejected.
   - missing `index.js` -> `ExitFailed`, nothing written.
   - invalid `wrangler.json` (syntax error, array root, `null` root, trailing garbage, non-string `compatibility_date`, bad date `2026-13-45`, below min `2024-04-02`, above max `2027-01-01`) -> `ExitWranglerJsonInvalid`, nothing written, canary string absent from error message; boundaries `2024-04-03` and `2026-12-31` accepted.
   - `AppDirSizeLimit <= 0` -> `ExitUsage`; bounded read stops oversized `index.js`/`wrangler.json` with `ExitBundleTooLarge`; exact match succeeds; +1 byte fails with nothing written; injected second-rename failure leaves no partial `index.js`.
3. `cmd/stager`: unit tests for `run()` (bad/missing subcommand -> `2`, missing flags -> `2`, `--help` -> `2`, invalid flag containing canary -> `2` with canary absent from stderr, valid inline -> `0`, invalid `wrangler.json` -> `10`, oversized -> `12`, canary absent from stdout/stderr).
4. `internal/controller/deployment_test.go`: update `wantStageArgs` at `:205` (`--app-dir-size-limit=134217728`); assert OCI subtest at `:322` keeps `--app-dir-size-limit` and omits `--source-dir`; assert custom override at `:352` emits `--app-dir-size-limit=268435456`.
5. `internal/controller/rollout_test.go`: update existing `evaluateFleet` (`:176`) and `classifyPodFailure` (`:246`) call sites; add tests for `stage` exit `10` (`WranglerJsonInvalid`), exit `12` (`BundleTooLarge`), `CrashLoopBackOff` with last exit `10`, exit `1` / `137` / `143` (generic `StagingFailed`, empty `inputsReason`), non-`stage` init container exit `10` (NOT mapped), multi-pod tie-break (pod `a` exit `1` + pod `b` exit `10` -> `WranglerJsonInvalid`), stalled + exit `10`, and `TestDeriveReadyPriority` (every pairwise combination of `StoreReady`, `ClusterKeyReady`, `InputsReady`, `FleetAvailable`).
6. `internal/controller/rollout_envtest_test.go`: envtest subtests on `1.28.3` and `1.35.0`:
   - `stage` exit `10` -> `InputsReady=False/WranglerJsonInvalid`, `FleetAvailable=False/StagingFailed`, `Ready=False/WranglerJsonInvalid`.
   - `stage` exit `12` -> `InputsReady=False/BundleTooLarge`, `FleetAvailable=False/StagingFailed`, `Ready=False/BundleTooLarge`.
   - stalled (`ProgressDeadlineExceeded`) + `stage` exit `10` -> `InputsReady=False/WranglerJsonInvalid`, `FleetAvailable=False/RolloutStalled`, `Ready=False/WranglerJsonInvalid`.
   - recovery (pod fixed -> healthy Deployment, AND `desired == 0` path) clears persisted `InputsReady=False` via `RemoveCondition` in `applyStatus`.
   - early return (`ClusterKeyMissing` while `InputsReady=False` is stored) preserves `InputsReady=False` and sets `Ready=False/ClusterKeyMissing`.
7. Planned mutations (run one at a time outside worktree, `cygpath -w`, no bash `TMP` var):
   - M1: omit overwriting `cfg["no_bundle"] = true` -> caught by dedicated overwrite fixture.
   - M2: omit `DefaultCompatibilityDate` injection -> caught by `index.js`-only test.
   - M3: remove `MinCompatibilityDate` or `MaxCompatibilityDate` bound -> caught by `2024-04-02` / `2027-01-01` tests.
   - M4: remove `..data` pinning or `AppDir` symlink rejection -> caught by symlink tests.
   - M5: disable `AppDirSizeLimit` check or change `>` to `>=` -> caught by exact-size / +1-byte tests.
   - M6: omit `ExitCodeToReason` mapping for `10` or `12`, or restore `&& !isRolloutStalled(liveDep)` -> caught by `stagercontract` / `rollout_test.go` / envtest.
   - M7: move `RemoveCondition(status.Conditions, CondInputsReady)` back onto local slice (or omit it) -> caught by envtest recovery check.
   - M8: omit or hardcode `--app-dir-size-limit` to `134217728` in `BuildDeployment` -> caught by `deployment_test.go` (`:205` and `:352`).
   - M9: remove `fs.SetOutput(io.Discard)` or leak `wrangler.json` error text -> caught by canary tests.

#### 4. Explicit non-goals (deferred to Steps 5.2–5.5 & Block 6)

- JSONC comments/trailing commas, allowed-keys list, path-escape checks, `vars` binding names, `wrangler.json`+`wrangler.jsonc` ambiguity, and missing `index.js` `InputsReady` mapping -> **Step 5.2** (known gap: exit `1` for missing `index.js` maps to generic `StagingFailed` in 5.1 since §7 has no reason for it yet).
- `--contract=<n>` version check -> **Step 5.3**.
- OCI/ORAS pull, `pullSecretRefs`, `subPath`, `--allow-http-registry`, `architecture.md §3` image-volume wording -> **Step 5.4**.
- Real k3d `hello from kworkerd` HTTP `:80` (Block 4 open item), live `InputsReady=False/WranglerJsonInvalid`, real kubelet `InitContainerStatuses` and `..data/` layout -> **Step 5.5**.
- `configMapRefs`/`secretRefs`/`otlpHeadersSecretRef` reference checks -> **Block 6.3**.

### Plan review

Pinned to `e098c4b` (before revision):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| API design (Mistral 5 Flash) | `not sound` (1 blocker, 2 majors, 3 minors — triggers focused second review) | Step 5.1 API design review (Mistral 5 Flash) |
| Cloud-native & security (Mistral 5 Nano) | `sound with changes` (4 high, 3 medium, 1 low) | Step 5.1 cloud-native review (Mistral 5 Nano) |
| Work plan (Gemini 4 Neon) | `sound with changes` (1 blocker, 4 majors, 3 minors) | Step 5.1 work-plan review (Gemini 4 Neon) |

Disposition of findings (all accepted unless noted):
- **Blocker — `WriteStatus` merges conditions (Flash, Nano, Neon):** accepted. `RemoveCondition(status.Conditions, CondInputsReady)` moves into `applyStatus` when `inputsCond == nil`; early returns (`applyStatus == nil`) preserve prior `InputsReady` matching `FleetAvailable` on revocation.
- **Major/High — `compatibility_date` bounds (Flash, Nano, Neon):** accepted. Added `MaxCompatibilityDate = "2026-12-31"` and enforced `MinCompatibilityDate <= s <= MaxCompatibilityDate` without wall-clock `time.Now()`.
- **Major — `Ready` priority chain consistency (Flash, Neon):** accepted. Single `deriveReady` enforces `StoreReady -> ClusterKeyReady -> InputsReady -> FleetAvailable` across every path in `reconcileFleet`, matching `worker.go` and updated §6.
- **Major/Medium — `isRolloutStalled` masking exit 10/12 (Nano, Neon):** accepted. Removed `&& !isRolloutStalled(liveDep)` at `worker.go:448`; `evaluateFleet` reports `FleetAvailable=False/RolloutStalled` while `InputsReady` and `Ready` keep `pf.inputsReason`.
- **High — `..data` pinning, symlink escape, `AppDir` symlink check (Nano):** accepted using `..data` single-generation resolution + `filepath.Rel` + Go 1.26 `os.OpenRoot` + `os.Lstat` on `AppDir`.
- **High — size limit positive, bounded reads, checked int64 math (Nano):** accepted. `AppDirSizeLimit > 0` required in both CLI and `StageInline`, `io.LimitReader(f, maxBytes+1)`, overflow-safe subtraction, margin note for tmpfs rounding/2x peak.
- **Medium — two-file atomic staging (Nano):** accepted. Write & close both temp files before either rename; roll back `index.js` on second-rename failure.
- **Medium — `FlagSet` output discard & exit-code doc wording (Nano):** accepted. `fs.SetOutput(io.Discard)`, `ErrHelp -> 2`, unmapped `1/2/137/143` stated explicitly.
- **Major — unlogged §1 probe claims & unprobed kubelet assumptions (Neon):** accepted. Added `scratch\probe-5-1-meta.log` and explicit **Unprobed assumptions (verified live in Step 5.5)** bullet.
- **Major — M8, custom `appDirSizeLimit` test, existing `rollout_test.go` callers (Neon):** accepted. Added `268435456` assertion, M8, and caller updates.
- **Minor — `evaluateFleet` separation, `inspectPods` signature, multi-pod tie-break, `dec.UseNumber()`, dedicated M1 fixture, stale line 3, missing `index.js` note (Flash, Neon):** accepted.
- **Low — `EnableServiceLinks: false` & high-request/no-limit stage memory (Nano):** declined for Step 5.1 to avoid changing Block 4's `Deployment` Burstable contract (covered by `TestBuildDeploymentCustomOverridesAndFilteredAnnotations`); revisit `EnableServiceLinks: false` in Step 5.4 when `stage` gains network access.

Focused second API design review (pinned to `e51dfb9`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| API design (Mistral 5 Flash) | `sound with changes` (0 blockers, 0 majors, 4 minors N1–N4) | Step 5.1 plan focused 2nd review (Mistral 5 Flash) |

All four minor findings (N1–N4) were folded directly into the implementation and docs:
- **N1:** early-return `deriveReady` calls explicitly pass `inputs=nil`; `docs/api-reference.md` §6 matches; added `RuntimeClassNotFound` + stale `InputsReady=False` envtest.
- **N2:** `clearInputs := inputsCond == nil && (desired == 0 || inspected)` prevents flapping during `ObservedGeneration < Generation`; envtest covers it.
- **N3:** `docs/api-reference.md` §7 rows `WranglerJsonInvalid`, `BundleTooLarge`, and `RolloutStalled`/`StagingFailed`/`ImagePullBackOff` updated to document `Ready (False)` precedence.
- **N4:** wall-clock residual (`(today, 2026-12-31]` rejected by `workerd` as exit `1`) noted in `docs/api-reference.md` §7.

### Implementation & verification

**Files added/changed:**
- `internal/stagercontract/contract.go`, `contract_test.go` — stdlib-only subcommand/flag constants, `Min/Default/MaxCompatibilityDate`, exit codes (`0/1/2/10/12`), `ExitCodeToReason`, `ValidWorkerName`, `StagerError`, `ExitCodeOf`.
- `internal/stager/inline.go`, `inline_test.go` — `StageInline` (`..data` single-generation pinning + `filepath.Rel`, `os.Lstat` non-symlink `AppDir`, Go 1.26 `os.OpenRoot`, bounded regular reads, `dec.UseNumber()`, enforced `name`/`main`/`no_bundle`, `compatibility_date` bounds, overflow-safe logical byte limit, two-file temp-write-close-then-rename with rollback on second-rename failure).
- `cmd/stager/main.go`, `main_test.go` — replaces stub with `run()` (`fs.SetOutput(io.Discard)` sanitizes flag errors).
- `internal/controller/deployment.go`, `rollout.go`, `clusterkey.go`, `worker.go`, `binding.go` — `BuildDeployment` passes `--app-dir-size-limit` via `stagercontract`; `podFailure` + tier-ordered `inspectPods` running even when `isRolloutStalled`; pure `evaluateFleet`; single `deriveReady`; `applyStatus` clearing `InputsReady` when `inputsCond == nil && (desired == 0 || inspected)`.
- Tests updated: `internal/controller/clusterkey_test.go` (`workerReady` -> `deriveReady`), `deployment_test.go`, `rollout_test.go`, `rollout_envtest_test.go`.
- Docs updated: `docs/api-reference.md` (§6, §7), `docs/development.md`.

**Departures / discoveries during implementation:**
- `internal/controller/clusterkey_test.go:155` and comment `binding.go:167` still referenced `workerReady`; updated to `deriveReady`.
- Windows host lacks symlink creation privilege, so `TestStageInlineSymlinkPinAndAppDirRejection` skipped on Windows and ran (plus symlink/rollback mutations) on Linux inside cached `golang:1.26` (`8b1e44c59c8a`) with `--network=none`.
- Mutation `M4b_datalink_pin` initially survived because missing `index.js` returned the same `ExitFailed`; tightened test to assert `"escapes"` in error message.
- Mutation `M9_flag_discard` initially survived because `flag.FlagSet` writes to process `os.Stderr` and echoes bad typed flag *values* (not unknown flag values); updated `TestRunCLI` to capture `os.Stderr` with `--app-dir-size-limit=<canary>`.

**Mutations (one at a time, temp copy outside worktree; full transcripts in `<scratch>/`):**
- `mutations-5-1.log`: KILLED `M1_no_bundle`, `M2_default_compat`, `M3a_min_compat`, `M3b_max_compat`.
- `mutations-5-1-win2.log`: KILLED `M5_size_limit`, `M6a_exit10`.
- `mutations-5-1-final2.log`: KILLED `M6b_stalled_skip`, `M7_clear_inputs`, `M8_dep_limit`.
- `mutations-5-1-m9.log`: KILLED `M9_flag_discard`.
- `mutations-5-1-linux2.log` & `mutations-5-1-linux3.log` (Linux `golang:1.26`): KILLED `M4a_appdir_lstat`, `M4b_datalink_pin`, `M10_rename_rollback`.

### Implementation review and fixes

Pinned to `3537082`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Implementation (Gemini Helium) | `sound with changes` (0 blockers, 0 majors, 4 minors, 4 lows) | Step 5.1 implementation review (Gemini Helium) |

Fixes closed after `3537082`:
- **Bounded-read mutations (`M_wrangler_no_limit`, `M_readcap_no_inc`):** added `wrangler.json` oversize test asserting `ExitBundleTooLarge` (12, not 10) and empty `appDir`, plus `info.Size()` / `finfo.Size() > maxBytes` fast-fail before reading in `readRegularBounded`.
- **`deriveReady` invariant (`worker.go:411,423`):** replaced direct `NewCondition(CondReady, ...)` on Service and PDB `applyFresh` failures with `deriveReady(storeReady, clusterKey, nil, failed)`.
- **Error wrapping (`inline.go:174`):** changed `%s` to `%w` and unwrapped `*stagercontract.StagerError` for missing `index.js` so `cmd/stager` emits `"kworkerd-stager: index.js is missing"`.
- **Docs (`api-reference.md:178`):** reworded `Ready` to state `InputsReady` is absent or `True` in Step 5.1 (`True` and reference checks arrive in Block 6.3).
- **Lows:** added `TestStageInlineRejectsNonRegularSources` (directory at `index.js` and `wrangler.json`), asserted `wrangler.json` regular `0644` + `"compatibility_date":"2026-01-01"` in `TestStageInlineSymlinkPinAndAppDirRejection`, expanded `TestDeriveReadyPriority` to cover `Unknown` and `inputs=True`, and asserted `Ready=Unknown/Reconciling` during `ObservedGeneration < Generation`. (Multi-init `classifyPodFailure` scan and dangling-symlink/O_NOFOLLOW revisited in Step 5.4.)
- **Fix mutations:** `<scratch>/mutations-5-1-fix.log`.

Step 5.1 commits: `e098c4b` (plan), `e51dfb9` (revised plan), `3537082` (implementation), `9a3e89e` (review fixes).

## Step 5.2 — `wrangler.jsonc` validation, allowed keys, path-escape checks, and `vars` binding names (roadmap 5.2)

### Plan (revised after three plan reviews)

#### 1. Pre-plan probes (`<scratch>/probe-5-2.log` and `probe-5-2-types.log`)

Ran against pinned `cloudflare/workerd` (`4e066acbb49c`, `workerd 2026-12-17`) in WSL `FedoraLinux-43` (`podman`, `--network=none`, `--user 65532:65532`, `--read-only`, writable `/data`):

- **`vars` invalid binding name (`api-token`):** `workerd` accepted it (`Listening on http://localhost:8787`), so stager-side validation is load-bearing.
- **`vars` value types (`probe-5-2-types.log`):** `workerd` accepted string, number, boolean, object, array, and `null` values in `vars` (`Listening on http://localhost:8787`).
- **Exact `workerd 2026-12-17` top-level key schema** (printed on `unknown field` errors for `zone_id`, `ai`, `services`, `containers`, `env`):
  - 19 cluster-supported keys (matching `docs/architecture.md:130`): `$schema`, `name`, `main`, `compatibility_date`, `compatibility_flags`, `vars`, `durable_objects`, `exports`, `migrations`, `kv_namespaces`, `r2_buckets`, `triggers`, `queues`, `workflows`, `d1_databases`, `secrets_store_secrets`, `ratelimits`, `assets`, `no_bundle`.
  - 8 deploy-only keys — **all 8 verified** in `probe-5-2-types.log` to print `ignoring "<key>", which applies only to deploys to Cloudflare` and keep serving: `observability`, `account_id`, `workers_dev`, `preview_urls`, `routes`, `route`, `upload_source_maps`, `logpush`.
  - 1 key accepted by `workerd` but excluded by `docs/architecture.md §3`: `secrets` (deliberately rejected by the stager).
  - Rejected by `workerd`: `zone_id`, `ai`, `services`, `containers`, `env`.
- **`triggers` subfields and `crons` (`probe-5-2.log`, `probe-5-2-types.log`):** `triggers` accepts only `crons` (`unknown field 'extra', expected 'crons'`); `[]` and `["*/5 * * * *"]` accepted; `[123]` rejected (`expected a string`); `["not a cron"]` rejected (`3 fields, not 5`).
- **Both `wrangler.json` and `wrangler.jsonc` present:** `workerd` accepted the directory silently (`Listening on http://localhost:8787`), so rejecting both-present as ambiguous is load-bearing.

#### 2. Scope & design

**In scope for Step 5.2** (tarball-entry/symlink extraction path-escape checks from roadmap 5.2 belong to Step 5.4; `prefix`, `keys[].as`, and overlay-level duplicate checks belong to Block 6.1; `--contract=<n>` belongs to Step 5.3; OCI/ORAS pull belongs to Step 5.4):

1. **Contract update (`internal/stagercontract/contract.go`):**
   - Add `ExitBindingNameConflict = 11` and `ReasonBindingNameConflict = "BindingNameConflict"`.
   - Map `11 -> "BindingNameConflict"` in `ExitCodeToReason`; remove `11` from the reserved/unmapped comment in `contract.go:33-34`. (`BindingNameConflict` is already in `conditions.go` and `api-reference.md §7`, so `vocabulary_test.go` stays green and `rollout.go` picks it up with zero code change.)

2. **JSONC preprocessor & duplicate-key detector (`internal/stager/jsonc.go`, stdlib only):**
   - `const MaxJSONDepth = 100`.
   - `stripJSONC(in []byte) ([]byte, error)`:
     - Check `utf8.Valid(in)` first; reject invalid UTF-8 with `ExitWranglerJsonInvalid (10)`.
     - Strip **at most one** leading UTF-8 BOM (`\xef\xbb\xbf`).
     - Single-pass linear-time state machine tracking normal / double-quoted string (handling `\\`, `\"`, any `\x` escape without panicking on trailing `\` at EOF, and rejecting raw unescaped control chars `< 0x20` and unpaired UTF-16 surrogates `\uD800`–`\uDFFF`!) / `//` line comment (ending at `\r`, `\n`, or `\r\n`) / `/* ... */` block comment (rejecting unterminated `/*` and `/*/`).
     - Replace every comment with **a single ASCII space** (while preserving CR/LF bytes inside comments) so `{"a":1/*x*/2}` stays `{"a":1 2}` and **never** merges into `{"a":12}`.
     - Track nesting depth of `{`/`[` and reject `depth > MaxJSONDepth` with `ExitWranglerJsonInvalid (10)`.
     - Single-pass trailing-comma removal: track `lastTokenKind` (last non-whitespace/non-comment token byte: value-closing `}`, `]`, `"`, digit, `e` of `true`/`false`, `l` of `null`, vs delimiter/punctuation). Record a `,` only when `lastTokenKind` is a value-closing token (so `[1 ,]` with whitespace/comments before `,` works!), and strip **that single comma** only when the next non-whitespace/non-comment byte is `}` or `]`. Thus `{,}`, `[,]`, `[1,,]`, and `[1,/*x*/,]` remain invalid JSON and fail strict parsing.
     - Fixed sanitized `StagerError{Code: ExitWranglerJsonInvalid}` on every failure (never echoing input bytes or comments).
   - `checkNoDuplicateKeys(stripped []byte) (dupInVars bool, err error)`:
     - Runs **after** `parseWranglerJSON` succeeds (so malformed JSON or trailing tokens like `{"vars":{"a":1,"a":2}} trailing` always return exit `10`, never `11`).
     - Uses `encoding/json` `NewDecoder` (`UseNumber()`) token walker with an explicit stack of frames (`struct { isObj bool; expectKey bool; keys map[string]struct{}; curKey string }`), enforcing `depth <= MaxJSONDepth`.
     - Compares **decoded** keys case-sensitively (so `"FOO"` and `"foo"` are distinct, while `"A"` and `"\u0041"` are duplicates).
     - Returns `dupInVars = true` **only** when the duplicate key is a **direct child** of the top-level `"vars"` object (frame stack length 2, `frames[0].curKey == "vars"`). Duplicates in `foo.vars`, in `vars.OBJ`, or anywhere else return `(false, err)` -> exit `10`.
     - Never returns or logs raw key names (`dupPath` dropped completely).

3. **Wrangler validation & normalization (`internal/stager/wrangler.go`):**
   - `type ConfigOptions struct { WorkerName string; Inline bool }`.
   - `var bindingNamePattern = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")`.
   - `allowedTopLevelKeys`: the 19 cluster-supported keys from `docs/architecture.md §3` **plus** the 8 exact deploy-only keys verified in `probe-5-2-types.log` (`observability`, `account_id`, `workers_dev`, `preview_urls`, `routes`, `route`, `upload_source_maps`, `logpush`). `secrets` is deliberately excluded per `architecture.md §3`. Top-level keys are case-sensitive.
   - `ValidateAndNormalizeConfig(raw []byte, opts ConfigOptions) (canonical []byte, cfg map[string]any, err error)`:
     1. Validate `stagercontract.ValidWorkerName(opts.WorkerName)` -> else `ExitUsage (2)`.
     2. `stripped, err := stripJSONC(raw)` -> `ExitWranglerJsonInvalid (10)`.
     3. `cfg, err := parseWranglerJSON(stripped)` (`UseNumber()`, single JSON object, no trailing tokens) -> `ExitWranglerJsonInvalid (10)`.
     4. `dupInVars, err := checkNoDuplicateKeys(stripped)` -> if `err != nil`, return `ExitBindingNameConflict (11)` when `dupInVars`, else `ExitWranglerJsonInvalid (10)`.
     5. Reject any top-level key not in `allowedTopLevelKeys` with `ExitWranglerJsonInvalid (10)` (`"wrangler.json contains unsupported top-level key"`).
     6. `triggers` (if present): must be `map[string]any` containing only `"crons"`. If `"crons"` is present, must be `[]any` where every element is a non-empty `string` with 5 whitespace-separated fields (matching `workerd` error `"3 fields, not 5"`; full cron field range/step syntax is deferred to `workerd` at startup). Else `ExitWranglerJsonInvalid (10)`.
     7. `main` (if present): must be a `string` passing `validateBundleRelPath(s, false)` (rejects before inline overwrite so escaping `main` is never silently accepted).
     8. `assets` (if present):
        - When `opts.Inline == true`: **reject `assets` unconditionally** with `ExitWranglerJsonInvalid (10)` (`"assets is not supported for inline Workers"`), because inline ConfigMaps carry only `index.js` and `wrangler.json`.
        - When `opts.Inline == false`: must be `map[string]any`; if `directory` is present, must be a `string` passing `validateBundleRelPath(s, true)`. Even for OCI, `"."` and `"./"` are **rejected** so `/app/wrangler.json` (which will hold merged `secretRefs` in Block 6.1) is never exposed as a static HTTP asset.
     9. `vars` (if present): must be `map[string]any`; every key must match `bindingNamePattern` (`^[A-Za-z_][A-Za-z0-9_]*$`), else `ExitBindingNameConflict (11)` (`"invalid binding name in wrangler.json vars"`). Values may be any JSON type (string, number, bool, object, array, `null`), verified in `probe-5-2-types.log` and preserving `json.Number`.
     10. Mode enforcement (settled declaratively):
         - **`opts.Inline == true`:** overwrite `name = opts.WorkerName`, `main = "index.js"`, `no_bundle = true`; inject `DefaultCompatibilityDate` when absent; validate `MinCompatibilityDate <= compatibility_date <= MaxCompatibilityDate`.
         - **`opts.Inline == false` (OCI/ORAS, wired in Step 5.4):** overwrite `name = opts.WorkerName` (lets one digest-pinned bundle promote across Workers/namespaces; documented in `architecture.md §3/§4` and `api-reference.md §3`); require `main` present (string, already path-checked), require `no_bundle` present and boolean `true`, require `compatibility_date` present and within `[Min, Max]`.
     11. Encode canonical JSON via `encodeCanonicalJSON(cfg)`.
   - `validateBundleRelPath(raw string, allowDotPrefix bool) (string, error)` (pure slash-based lexical validator, independent of host `filepath`; returns fixed constant messages only, never raw paths):
     - If `allowDotPrefix == true` (`assets.directory`), strip **at most one** leading `./` FIRST (so `"./C:foo"` is caught by the drive-prefix check below, and `"."`, `"./"`, and `"./."` fail as empty or `.`!).
     - Reject empty string, any byte `< 0x20` or `0x7f` (NUL and control chars), backslash `\`, drive prefix (`^[A-Za-z]:` — covers `C:\a`, `C:/a`, `C:a`, `./C:a`), leading `/`, trailing `/`, repeated `//`, and percent-encoded dot/separator/NUL (`%2e`, `%2f`, `%5c`, `%00`, plus `%252e`/`%252f`/`%255c`/`%2500` double-encoding, case-insensitive). No filesystem percent-decoding is performed; any surviving `%` is literal unless rejected above.
     - Split on `/` and reject any segment equal to `"."` or `".."` (checked on raw segments, never after `path.Clean`).
   - `ValidateAssetsDir(root *os.Root, cfg map[string]any) error` (helper for Step 5.4 OCI bundles, unit-tested in Step 5.2; fixed constant error messages only): if `cfg["assets"]` has `directory`, verify `root.Lstat(cleanDir)` is a real directory (not a symlink such as `public -> .`), open `assetsRoot, err := root.OpenRoot(cleanDir)`, and recursively walk `assetsRoot` using `Lstat` rejecting any symlink (so no link inside `public/` can point to `../wrangler.json` or outside `assets.directory`). Note: `os.Root` does not defend against host bind mounts or device files; documented in `development.md`.

4. **Inline stager & CLI updates (`internal/stager/inline.go`, `cmd/stager/main.go`):**
   - `openSourceRoot` opens `baseRoot, err := os.OpenRoot(sourceDir)` (after `os.Lstat` check) and checks `baseRoot.Lstat("..data")`: if `..data` exists, open and return `baseRoot.OpenRoot("..data")` (closing `baseRoot`) — verified on Linux Go 1.26 in `scratch\probe-5-2-openroot.log` to pin `..data` as a kernel `dirfd` and reject escaping `..data` with `openat ..data: path escapes from parent`, with **zero `EvalSymlinks`/`Rel` fallback or race**.
   - Detect `wrangler.json` and `wrangler.jsonc` presence using **`srcRoot.Lstat`** (NOT `Stat`):
     - Both present -> if either is dangling/non-regular, fail with `ExitFailed`; if both are regular/valid, return `ExitWranglerJsonInvalid (10)` (`"both wrangler.json and wrangler.jsonc are present"`). Primary consumer is Step 5.4 OCI mode; in inline mode it is defense-in-depth since `BuildSourceConfigMap` writes only `index.js` and `wrangler.json`.
     - Neither present -> pass `[]byte("{}")` through `ValidateAndNormalizeConfig(..., Inline: true)` (single normalization path).
     - Exactly one present -> read bounded via `readRegularBounded` (preserving `Size()` fast-fail and `io.LimitReader`) and **propagate ALL errors** (never ignore `os.ErrNotExist`, so a dangling symlink always fails with `ExitFailed`). Pass bytes to `ValidateAndNormalizeConfig(raw, ConfigOptions{WorkerName: opts.WorkerName, Inline: true})`. Always emit canonical `wrangler.json` (never write `wrangler.jsonc` into `appDir`).
   - **Sanitization invariant:** every `StagerError` across `jsonc.go`, `wrangler.go`, and `inline.go` holds a **fixed constant string** (never formatting raw paths, keys, values, comments, or `os`/`json` error strings). In `cmd/stager/main.go`, print `se.Msg` **only** when `errors.As(err, &se)` matches `*stagercontract.StagerError`; print fixed `"kworkerd-stager: internal staging error"` for any unknown error.

5. **Docs updates (propagating all findings cleanly):**
   - `docs/architecture.md §3` (line 130) & `§4` (line 143): replace `triggers.crons` with `triggers`, name all 8 deploy-only keys explicitly, state `secrets` is rejected by the stager although `workerd` accepts it, and document `name=<metadata.name>` enforcement for OCI bundles too (updating §4 line 143 to explain the operator enforces `name`).
   - `docs/api-reference.md`:
     - §3 (lines 62, 64, 72): `triggers.crons` -> `triggers`; list exact 8 deploy-only keys and note unknown keys fail staging with `WranglerJsonInvalid`; note OCI `name=<metadata.name>` enforcement.
     - §6 (`InputsReady`, line 176): add `BindingNameConflict` (exit `11`).
     - §7 (`BindingNameConflict` line 213): condition column `` `InputsReady` (`False`), `Ready` (`False`) ``, include `wrangler.json` `vars` keys and exit code `11`; update `RolloutStalled`/`StagingFailed` row (line 230) to mention exit `11` alongside `10`/`12`.
   - `docs/development.md`: document `stripJSONC`, `MaxJSONDepth = 100`, BOM/CR/LF/UTF-8/surrogate handling, duplicate-key depth rules, key allowlist (19+8, `secrets` excluded), lexical path rules, `os.Root` limitations (does not block bind mounts/device files), `Lstat` dangling-symlink check, and exit `11`.

#### 3. Acceptance criteria & test plan

1. `internal/stagercontract/contract_test.go`: assert `ExitCodeToReason(11) == ("BindingNameConflict", true)`.
2. `internal/stager/jsonc_test.go`:
   - `//` (at LF, CRLF, lone CR, EOF without newline), `/* ... */`, `$schema` URL with `//`, escaped quotes/backslashes, comment-between-tokens (`{"a":1/*x*/2}` rejected as invalid JSON, not merged to `12`).
   - Trailing commas in objects/arrays (including `[1 ,]` with whitespace/comment before `,`, and comment before `}`/`]`); invalid `{,}`, `[,]`, `{"a":1,,}`, `[1,/*x*/,]` rejected.
   - Unterminated string, trailing `\` at EOF inside string (no panic), unterminated `/*` (including after comma) and `/*/`.
   - Leading single UTF-8 BOM accepted; double BOM rejected; invalid UTF-8 bytes and unpaired surrogates (`"\uD800"`) rejected.
   - `MaxJSONDepth`: depth `100` accepted, depth `101` rejected (both objects and arrays).
   - Duplicate keys: root (`10`), nested object (`10`), `foo.vars` (`10`), `vars.OBJ` nested (`10`), top-level `vars` direct child (`11`), escaped equivalent `"A"` + `"\u0041"` in `vars` (`11`), case-distinct `"FOO"` + `"foo"` accepted, trailing tokens after duplicate `vars` (`10`), canary never echoed.
3. `internal/stager/wrangler_test.go`:
   - All 19 cluster keys and all 8 deploy-only keys accepted; rejected keys (`env`, `define`, `rules`, `ai`, `containers`, `services`, `worker_loaders`, `zone_id`, `secrets`, case variant `VARS`/`Assets`) -> `10`.
   - `triggers`: `crons: []` and `["*/5 * * * *"]` accepted; non-object `triggers`, `triggers.extra`, non-array `crons`, `[123]`, `["not a cron"]` -> `10`.
   - `vars`: string/number/bool/object/array/null values accepted (`json.Number` preserved); non-object `vars` -> `10`; invalid keys (`api-token`, `1ABC`, `db.url`, `""`, `a b`) -> `11` (canary absent).
   - Path matrix for `main` and `assets.directory`: `../a.js`, `/abs.js`, `a/../b.js`, `a\b.js`, `C:\a.js`, `C:/a.js`, `C:a.js`, `./C:a.js`, `//server/share`, `a/`, `a//b.js`, `a\x00b`, `a\nb`, `%2e%2e/a.js`, `a%2fb.js`, `%252e%252e/a.js`, `""`, `.`, `./`, `./.` (all rejected); `index.js`, `src/worker.js` accepted for `main`; `./public`, `public` accepted for OCI `assets.directory`; inline `main: "../evil.js"` rejected *before* overwrite; non-string `main` / `assets.directory` and non-object `assets` -> `10`.
   - Inline `assets` (any value, including `./public` and `.`) rejected with `10`.
   - `Inline: false` (OCI mode): overwrites `name`, requires `main`, `no_bundle: true` (rejects missing, `false`, `"true"`), requires `compatibility_date` in `[Min, Max]`, invalid `WorkerName` -> `ExitUsage`.
   - `ValidateAssetsDir` (Linux test via `os.OpenRoot`): valid subdir passes; missing dir, regular file, symlinked `public -> .`, symlink inside `public/` pointing to `../wrangler.json`, and escaping/dangling symlink fail.
4. `internal/stager/inline_test.go`:
   - `wrangler.jsonc` only -> emits canonical `wrangler.json` only (no `wrangler.jsonc` in `appDir`).
   - JSONC comments/trailing commas in `wrangler.json` -> succeeds.
   - Both `wrangler.json` and `wrangler.jsonc` -> `ExitWranglerJsonInvalid (10)`, nothing written.
   - Oversized `wrangler.jsonc` -> `ExitBundleTooLarge (12)`.
   - Dangling `wrangler.json` alone, dangling `wrangler.jsonc` alone, and valid `wrangler.json` + dangling `wrangler.jsonc` -> `ExitFailed`, nothing written (Linux symlink test).
5. `cmd/stager/main_test.go`: invalid `vars` key (`api-token`) with canary value -> exit `11`, canary absent from stdout/stderr; unknown non-`StagerError` prints fixed `"internal staging error"`.
6. `internal/controller/rollout_test.go` & `rollout_envtest_test.go`: exit `11` -> `InputsReady=False/BindingNameConflict`, `FleetAvailable=False/StagingFailed`, `Ready=False/BindingNameConflict`.
7. Planned mutations (one at a time outside worktree, `cygpath -w`, no bash `TMP` var):
   - M1: omit comment-to-space replacement (`/*x*/` deleted instead of spaced) -> caught by `{"a":1/*x*/2}` test.
   - M2: break `//` URL preservation or trailing-comma single-pass check -> caught by `$schema` / `[1,,]` tests.
   - M3: drop `MaxJSONDepth` check or BOM/unpaired-surrogate check -> caught by depth-101 / surrogate tests.
   - M4: drop duplicate-key check in `vars` or misclassify `vars.OBJ` / `foo.vars` as `11` -> caught by duplicate-key tests.
   - M5: allow `secrets` / `ai` / `triggers.extra` or accept non-object `vars`/`triggers`/`assets` -> caught by allowlist/type tests.
   - M6: drop `..` / drive-letter / `%2e` / trailing-`/` check or skip inline `main` pre-overwrite check -> caught by path matrix tests.
   - M7: allow inline `assets` or `assets.directory: "."` / `"./"` -> caught by inline/OCI assets tests.
   - M8: drop `vars` binding-name regex check -> caught by `api-token` -> `11` test.
   - M9: drop both-files check or switch `srcRoot.Lstat` to `Stat` -> caught by ambiguity / dangling-symlink tests (Linux).
   - M10: omit `ExitCodeToReason(11)` mapping -> caught by `contract_test.go` / `rollout_test.go` / envtest.
   - M11: disable `no_bundle: true` requirement in `Inline: false` mode -> caught by OCI config test.
   - M12: remove `wrangler.jsonc` emission restriction (or `ValidateAssetsDir` subdir check) -> caught by `inline_test.go` / `wrangler_test.go`.

#### 4. Explicit non-goals

- Tarball-entry/symlink extraction path-escape checks (roadmap 5.2) -> **Step 5.4** (roadmap 5.3).
- `prefix`, `keys[].as`, `configMapRefs`/`secretRefs`/`vars` overlay precedence & overlay duplicate checks -> **Block 6.1**.
- `--contract=<n>` version check -> **Step 5.3**.
- OCI/ORAS pull and calling `ValidateAndNormalizeConfig(..., Inline: false)` + `ValidateAssetsDir` on extracted bundles -> **Step 5.4**.
- Live k3d run -> **Step 5.5**.

### Plan review

Pinned to `d1b8635` (before revision):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| API design (Mistral 5 Flash) | `sound with changes` (0 blockers, 3 majors, 6 minors) | Step 5.2 API design review (Mistral 5 Flash) |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (1 blocker, 6 high, 4 medium — triggers focused second review) | Step 5.2 cloud-native review (Mistral 5 Nano) |
| Work plan (Gemini 4 Neon) | `sound with changes` (4 majors, 1 minor) | Step 5.2 work-plan review (Gemini 4 Neon) |

Disposition: every finding across all three reviewers was accepted and resolved declaratively above (including probing `vars` value types, `triggers.crons`, and all 8 deploy-only warnings in `scratch\probe-5-2-types.log`).

Focused second cloud-native review (pinned to `49222dd`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (6 partial/unresolved items) | Step 5.2 plan focused 2nd review (Mistral 5 Nano) |

All 6 remaining items resolved above (and verified `os.Root.OpenRoot("..data")` on Linux Go 1.26 in `<scratch>/probe-5-2-openroot.log`, eliminating the `EvalSymlinks`/`Rel` fallback completely): `ValidateAssetsDir` rejects symlinked `assets.directory` and walks entries via `Lstat`; `stripJSONC` tracks `lastTokenKind` so `[1 ,]` works; `validateBundleRelPath` strips optional `./` before drive-prefix checks (catching `./C:foo`); exactly-one `wrangler.*` branch propagates all `readRegularBounded` errors; every `StagerError` holds a fixed constant message; and 5-field cron note clarifies full syntax check runs in `workerd`.

Third delta check (pinned to `de6dfe2`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Cloud-native & security (Mistral 5 Nano) | `sound with changes` (5 of 6 resolved; item 4 noted probe log lives outside the repo per Working Loop rule 1) | Step 5.2 plan delta check (Mistral 5 Nano) |

### Implementation & verification

**Files added/changed:**
- `internal/stagercontract/contract.go`, `contract_test.go` — added `ExitBindingNameConflict = 11` and `ReasonBindingNameConflict = "BindingNameConflict"`, mapped in `ExitCodeToReason`, removed `11` from reserved comment.
- `internal/stager/jsonc.go`, `jsonc_test.go` — `MaxJSONDepth = 100`, two linear passes (`stripCommentsAndValidate` replacing comments with `' '` preserving CR/LF, rejecting invalid UTF-8, second BOM, control chars, unpaired surrogates, unterminated strings/block comments, and depth `> 100`; `stripTrailingCommas` tracking value-closing token before `,`), and `checkNoDuplicateKeys` (frame stack, decoded case-sensitive keys, `dupInVars` strictly for direct children of top-level `vars`).
- `internal/stager/wrangler.go`, `wrangler_test.go` — `ValidateAndNormalizeConfig` (19+8 allowlist excluding `secrets`, `triggers.crons` 5-field strings, `vars` any JSON value with `^[A-Za-z_][A-Za-z0-9_]*$` keys, inline `assets` rejected, `name=<metadata.name>` enforced in both modes), pure slash-based `validateBundleRelPath` (strips optional `./` first, no percent-decoding, rejects `.`/`./`/`..`/controls/drive/`%2e`/`%2f`/`%5c`/`%00`), and `ValidateAssetsDir` (`Lstat` + `OpenRoot` + recursive no-symlink walk).
- `internal/stager/inline.go`, `inline_test.go` — `openSourceRoot` uses `baseRoot.OpenRoot("..data")` directly (zero `EvalSymlinks`/`Rel` fallback), `srcRoot.Lstat` for both `wrangler.json` and `wrangler.jsonc`, propagates all `readRegularBounded` errors, emits canonical `wrangler.json` only, fixed constant `StagerError` messages.
- `cmd/stager/main.go`, `main_test.go` — prints `se.Msg` only for `*stagercontract.StagerError` (fixed `"internal staging error"` otherwise); added exit-`11` canary test.
- `internal/controller/rollout_test.go`, `rollout_envtest_test.go` — exit `11` -> `InputsReady=False/BindingNameConflict`, `FleetAvailable=False/StagingFailed`, `Ready=False/BindingNameConflict`.
- Docs updated: `docs/architecture.md` (§3, §4), `docs/api-reference.md` (§3, §6, §7), `docs/development.md`.

**Departures / discoveries:**
- `TestStripJSONCValid` initially placed `}` inside `// eof}` (line comment); fixed to test `// eof` separately.
- Windows `os.Symlink` skips symlink subtests as in Step 5.1; all symlink and dangling-symlink tests and mutations ran on Linux inside cached `golang:1.26` (`8b1e44c59c8a`).

**Mutations (`<scratch>/mutations-5-2-linux.log`):**
- All 17 killed (exit `1`): `M1_comment_space`, `M2_trailing_comma`, `M3a_depth`, `M3b_surrogate`, `M4a_dup_depth`, `M4b_dup_drop`, `M5_allow_secrets`, `M6a_pct2e`, `M6b_dot_slash`, `M6c_inline_main`, `M7_inline_assets`, `M8_vars_regex`, `M9a_both_files`, `M9b_lstat_dangling`, `M10_exit11`, `M11_oci_nobundle`, `M12_assets_walk_symlink`.

### Implementation review and fixes

Pinned to `8b9f42f`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Implementation (Gemini Helium) | `sound with changes` (0 blockers, 0 majors, 4 minors, 5 lows) | Step 5.2 implementation review (Gemini Helium) |

Fixes closed after `8b9f42f`:
- **Minors:** added sibling-after-`vars` duplicate case (`M_dup_sibling_curkey`); added internal/dangling/absolute symlink cases in `TestValidateAssetsDir` (`M_assets_walk_stat`); walked every segment of `assets.directory` via `Lstat` (blocking `sublink/public`) and bounded/regular-checked `walkNoSymlinks`; updated `docs/development.md:147` (`exit 10/11/12`) and `docs/api-reference.md:178` (`Step 5.1/5.2`).
- **Lows:** added `false,`/`null,` trailing-comma cases, CR/LF-in-block-comment assertion, `\x7f`/`%255c`/`%2500`/`././public` path cases, dangling `wrangler.json` + regular `wrangler.jsonc` case, `formatStageError` helper tested with canary `errors.New(canary)`, and reworded `openSourceRoot` fixed error to `"source-dir ..data is invalid or escapes source-dir"`.
- **Fix mutations:** `<scratch>/mutations-5-2-fix.log`.

Step 5.2 commits: `d1b8635` (plan), `49222dd` (revised plan), `de6dfe2` (delta plan), `8b9f42f` (implementation), `9d908e1` (review fixes).

## Step 5.3 — Stager contract version `--contract=<n>` (roadmap 5.4)

### Plan

#### 1. Pre-plan probe (`<scratch>/probe-5-3.log`)

Built a static Go binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`) inside cached `golang:1.26` (`8b1e44c59c8a`) and ran it inside `gcr.io/distroless/static-debian12` (`12aa113e298c`, `--network=none`, `--read-only`, `--user 65532:65532`, WSL `FedoraLinux-43` root `podman`):
- `build_rc=0`
- `requested=0 actual_rc=0 stderr=exiting 0`
- `requested=2 actual_rc=2 stderr=exiting 2`
- `requested=20 actual_rc=20 stderr=exiting 20`

Confirmed exit codes `2` (`ExitUsage`) and `20` (`ExitContractMismatch`) propagate verbatim through the distroless base image.

#### 2. Scope & design

Implements user decision #2 recorded at Block 5 entry (`5431373`): the controller never pulls OCI images, so instead of reading an image label, it passes `--contract=<n>` and the stager exits `20` when it does not speak `<n>`. Covers `stage` now and establishes the reusable contract helper for `purge` (roadmap D6, Block 7.2).

**Existing files from earlier blocks touched (named for work-plan review):**
- `internal/controller/conditions.go` (Block 2) — add `ReasonStagerContractMismatch` and append to `reasons`.
- `internal/controller/deployment.go` (Block 4, `BuildDeployment` lines 472–477) — append `--contract=1` to `stageArgs`.
- `internal/controller/rollout.go` (Block 4, `inspectPods`, `classifyPodFailure`, `initStageFailure`, `evaluateFleet`) — map `ExitContractMismatch (20)` to `FleetAvailable=False/StagerContractMismatch` (and `Ready=False/StagerContractMismatch`), never `InputsReady`.

1. **Shared contract (`internal/stagercontract/contract.go`):**
   - Add `ContractVersion = 1` (`int`), `FlagContract = "contract"`, `ExitContractMismatch = 20`, and `ReasonStagerContractMismatch = "StagerContractMismatch"`.
   - Remove `20` from the reserved/unmapped comment (keep `21` reserved for Step 5.4 digest mismatch).
   - Keep `ExitCodeToReason(code int32)` strictly for `InputsReady` reasons (`10`, `11`, `12`); **do not** include `20` there, because a contract mismatch is an operator `--stager-image` fault, not a Worker input error.
   - Add `FleetExitCodeToReason(code int32) (reason string, ok bool)`: maps `ExitContractMismatch (20)` -> `(ReasonStagerContractMismatch, true)`, returning `("", false)` for all other codes.

2. **CLI entrypoint (`cmd/stager/main.go`):**
   - Add `checkContractFlag(args []string) (skip bool, err error)` executed **after** subcommand validation (`args[0] == "stage"`) and **before** `fs.Parse(args[1:])`, so a future contract-`2` stager invoked by a contract-`1` controller with a removed/renamed flag still exits `20` instead of `2` (`ExitUsage` / generic `StagingFailed`).
   - Behavior of `checkContractFlag(args []string)` (scanning `args` up to `--`; skipping the value token of known value flags `--worker-name`, `--app-dir`, `--source-dir`, `--app-dir-size-limit` when passed without `=`):
     - Matches `--contract=<v>`, `-contract=<v>`, `--contract <v>`, or `-contract <v>` (if `--contract`/`-contract` is the final token with no value, returns `StagerError{Code: ExitUsage, Msg: "missing or invalid --contract flag"}`).
     - Duplicate `--contract` flags (`count > 1`) -> `ExitUsage` (`"missing or invalid --contract flag"`).
     - Missing (`count == 0`): if `--help`, `-h`, or `-help` appears before `--`, return `(skip: true, err: nil)` so `--help` prints updated usage (including `--contract=<n>`) and exits `2`; otherwise return `ExitUsage` (`"missing or invalid --contract flag"`).
     - Parse `<v>` strictly as a canonical positive decimal integer (`^[1-9][0-9]*$` and `strconv.Atoi(v)` succeeding; rejects `0`, negatives, `+1`, whitespace, hex, non-digits, overflow) -> else `ExitUsage` (`"missing or invalid --contract flag"`, never echoing `<v>`).
     - If `n != stagercontract.ContractVersion` -> `StagerError{Code: ExitContractMismatch, Msg: "unsupported contract version"}` (fixed constant message; never echoes `n` or any canary).
   - Register `var contract int; fs.IntVar(&contract, stagercontract.FlagContract, 0, "stager contract version")` so `fs.Parse` accepts `--contract=1` cleanly.
   - Document in `main.go` and `docs/development.md` that Block 7.2's `purge` subcommand will call the exact same `checkContractFlag(args[1:])` before parsing `purge` flags (D6). Calling `purge` on the current contract-`1` stager continues to exit `2` (`expected subcommand 'stage'`) because `purge` does not exist yet.
   - **Older unversioned stager images** (pre-Step 5.3, lacking `--contract`): reject `--contract=1` via `fs.Parse` and exit `2` (`ExitUsage`), which the controller surfaces as generic `FleetAvailable=False/StagingFailed` (not `StagerContractMismatch`).

3. **Controller wiring (`internal/controller/conditions.go`, `deployment.go`, `rollout.go`):**
   - `conditions.go`: add `ReasonStagerContractMismatch = "StagerContractMismatch"` to the constants and `reasons` slice.
   - `deployment.go`: `BuildDeployment` adds `"--" + stagercontract.FlagContract + "=" + strconv.Itoa(stagercontract.ContractVersion)` immediately after `StageSubcommand` in `stageArgs` (applies to both inline and OCI Workers). Note: `reconciledRevision` already digests `opts.StagerImage`, so switching `--stager-image` triggers a rollout; under `maxSurge: 1, maxUnavailable: 0`, the old `ReplicaSet` keeps serving while the new pod's `stage` container exits `20`.
   - `rollout.go`:
     - `initStageFailure(podName, containerName string, exitCode int32, fleetMsg string)`: when `containerName == StageContainerName`, check `stagercontract.FleetExitCodeToReason(exitCode)` **first** — if matched (`20`), return `podFailure{fleetReason: reason, fleetMsg: fmt.Sprintf("Pod %s init container %s exited with code %d (%s)", podName, containerName, exitCode, reason)}` with empty `inputsReason`/`inputsMsg`. Otherwise fall through to existing `ExitCodeToReason(exitCode)`. (Applies to both `State.Terminated` and `CrashLoopBackOff` with `LastTerminationState.Terminated`.)
     - `inspectPods`: four-tier precedence (first pod by sorted name within each tier):
       1. `pf.fleetReason == ReasonStagerContractMismatch` (returns immediately; an incompatible stager cannot be trusted to validate inputs)
       2. `pf.inputsReason != ""` (exits `10`, `11`, `12`)
       3. generic `ReasonStagingFailed` (`1`, `2`, `137`, `143`)
       4. `ReasonImagePullBackOff`
     - `evaluateFleet`: check `pf.fleetReason == ReasonStagerContractMismatch` **before** `isRolloutStalled(dep)` so the operator does not lose the contract-mismatch diagnosis after 600s `progressDeadlineSeconds`. (Other failures keep the existing `RolloutStalled`-first behavior.)
     - `reconcileFleet` (no code change needed): because `pf.inputsReason == ""`, `InputsReady` is NOT set `False`, any previously stored `InputsReady=False` clears via `applyStatus` (`clearInputs`), `FleetAvailable` is `False/StagerContractMismatch`, and `Ready` repeats `StagerContractMismatch` (`False`).
   - Zero CRD change, zero RBAC change.

4. **Docs updates:**
   - `docs/api-reference.md` §6 (`FleetAvailable` row, line 179): add `False/StagerContractMismatch`.
   - `docs/api-reference.md` §7: add row for `StagerContractMismatch` (made by `stager`, condition `` `FleetAvailable` (`False`), `Ready` (`False`) ``, notes exit code `20`, pre-`fs.Parse` check, `maxUnavailable: 0` keeping the old `ReplicaSet` serving, `StagerContractMismatch` staying ahead of `RolloutStalled`, and older unversioned stager images exiting `2` -> `StagingFailed`). Also note in the `RolloutStalled`/`StagingFailed` row (line 230) that `StagerContractMismatch` stays surfaced ahead of `RolloutStalled`.
   - `docs/development.md` (§Bundle stager): document `ContractVersion = 1`, `--contract=<n>` pre-`fs.Parse` check, exit `20` -> `StagerContractMismatch`, reuse for `purge` (D6), and older-image exit-`2` behavior.

#### 3. Acceptance criteria & test plan

1. `internal/stagercontract/contract_test.go`:
   - `ExitCodeToReason(20)` returns `("", false)` (never maps to `InputsReady`).
   - `FleetExitCodeToReason` returns `("StagerContractMismatch", true)` for `20` and `("", false)` for `0`, `1`, `2`, `10`, `11`, `12`, `21`, `99`, `137`, `143`.
   - `ContractVersion == 1`.
2. `cmd/stager/main_test.go`:
   - Update existing `run()` calls to pass `--contract=1`.
   - Missing `--contract` -> `ExitUsage (2)` with no raw value echoed.
   - `--contract=<canary>`, `--contract=0`, `--contract=-1`, `--contract=+1`, `--contract=1a`, duplicate `--contract=1 --contract=2`, trailing bare `--contract` -> `ExitUsage (2)`, canary absent from stderr/stdout.
   - `--contract=2` (and `--contract=999` with unknown flag `--future-flag=<canary>`) -> `ExitContractMismatch (20)` with fixed `"unsupported contract version"`, canary absent from stderr/stdout (proves pre-`fs.Parse` check!).
   - Space-separated `--contract 2` -> `20`; `--worker-name --contract=2` does not mis-parse `--contract=2` as the contract flag (returns `2`).
   - `stage --help` without `--contract` -> `ExitUsage (2)` with `--contract=<n>` in usage text.
   - `stage --contract=1` with valid inline bundle -> `0`.
3. `internal/controller/deployment_test.go`:
   - Update `wantStageArgs` at `:205` to include `--contract=1` after `stage`.
   - Assert OCI subtest at `:322` includes `--contract=1`.
4. `internal/controller/rollout_test.go`:
   - `stage` exit `20` (`State.Terminated`) -> `fleetReason=StagerContractMismatch`, `inputsReason=""`.
   - `stage` `CrashLoopBackOff` with last exit `20` -> `fleetReason=StagerContractMismatch`, `inputsReason=""`.
   - Non-`stage` init container exit `20` -> generic `StagingFailed`, NOT `StagerContractMismatch`.
   - `evaluateFleet` with `ProgressDeadlineExceeded` + `StagerContractMismatch` -> stays `FleetAvailable=False/StagerContractMismatch`.
   - Multi-pod tie-break: pod `a` exit `10` + pod `b` exit `20` -> `StagerContractMismatch` wins; pod `a` exit `1` + pod `b` exit `20` -> `StagerContractMismatch` wins.
5. `internal/controller/rollout_envtest_test.go` (`1.28.3` and `1.35.0`):
   - `stage` exit `20` -> `FleetAvailable=False/StagerContractMismatch`, `Ready=False/StagerContractMismatch`, `InputsReady` absent (and clears any previously stored `InputsReady=False`).
   - Stalled (`ProgressDeadlineExceeded`) + exit `20` -> `FleetAvailable` and `Ready` stay `StagerContractMismatch`.
   - `vocabulary_test.go` passes with `ReasonStagerContractMismatch` in `docs/api-reference.md` §7.
6. Planned mutations (run one at a time outside worktree, `cygpath -w`, no bash `TMP` var):
   - M1: omit `--contract=1` in `BuildDeployment` -> caught by `deployment_test.go`.
   - M2: move `checkContractFlag` after `fs.Parse` -> caught by `--contract=999 --future-flag=<canary>` returning `2` instead of `20`.
   - M3: accept `n != ContractVersion` (or change `!=` to `<`) -> caught by `--contract=2` test.
   - M4: allow duplicate or `0`/`+1` `--contract` -> caught by `main_test.go`.
   - M5: put `20` into `ExitCodeToReason` or drop `FleetExitCodeToReason(20)` -> caught by `contract_test.go` / `rollout_test.go` / envtest.
   - M6: remove non-`stage` container guard on `FleetExitCodeToReason` -> caught by non-`stage` init exit `20` test.
   - M7: check `isRolloutStalled` before `ReasonStagerContractMismatch` in `evaluateFleet` -> caught by `rollout_test.go` / envtest.
   - M8: remove `ReasonStagerContractMismatch` priority over `inputsReason` in `inspectPods` -> caught by multi-pod tie-break test.

#### 4. Explicit non-goals

- Implementing the `purge` subcommand -> **Block 7.2** (will reuse `checkContractFlag`).
- Pre-pulling `--stager-image` or inspecting image labels in the controller -> ruled out by design ("the controller never pulls OCI images").
- OCI/ORAS pull and `ExitDigestMismatch (21)` -> **Step 5.4**.
- Live k3d check of contract mismatch -> **Step 5.5**.

### Plan review

Pinned to `be8f527`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| API design (Mistral 5 Flash) | `sound with changes` (0 blockers, 2 minors, 4 lows) | Step 5.3 API design review (Mistral 5 Flash) |
| Cloud-native & security (Mistral 5 Nano) | `sound with changes` (1 major, 3 medium, 3 lows) | Step 5.3 cloud-native review (Mistral 5 Nano) |
| Work plan (Gemini 4 Neon) | `sound with changes` (0 blockers, 2 majors, 3 minors, 2 lows) | Step 5.3 work-plan review (Gemini 4 Neon) |

Disposition (every finding accepted; no blockers or `>= 5` majors, so no second plan review needed):
- **Carried open items check (Neon):** none of Blocks 1–4's open items are owned by Step 5.3 (`stagerImage` in `status.reconciledRevision` stays with Block 6; live `old ReplicaSet` availability and actual `Containerfile` stager image exit-`20`/exit-`2` check are added to Step 5.5 k3d). Note: `Containerfile:18-21` already builds `stager` on pinned `gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab`, satisfying roadmap row 5.4's distroless image task; `probe-5-3.log` is a base-only summary probe against local image `12aa113e298c`.
- **Major — `checkContractFlag` parity with `flag.parseOne` & post-`fs.Parse` guard (Nano, Neon, Flash):** accepted. Signature changed to `checkContractFlag(args []string, valueFlags map[string]bool) (skip bool, err error)` (flags-only `args[1:]`, handles `-`/`--`, `--` termination, positional stop, exact flag name before `=`, skips single- and double-dash value flags, stops conservatively on unknown bare flags while scanning past `--unknown=val`, handles `--help` only before contract/unknown flags, rejects duplicates and non-canonical integers); post-`fs.Parse` guard checks `contract == ContractVersion`; errors route through `formatStageError`/`ExitCodeOf`. Reusable for Step 5.4 and Block 7.2 `purge` (D6).
- **Major — M4 masking & silent disarming of `main_test.go:41,58` (Neon):** accepted. Added `--contract=1` to lines `41`, `58`, `70`, `87`, `104`, `121` with message assertions at `:41` and `:58`; ran all invalid/missing/duplicate `--contract` cases against complete valid flags + temp bundle with `os.Pipe` `os.Stderr` capture (Nano).
- **Medium — `State.Running` + nonzero `LastTerminationState` (Nano):** accepted. Added `cs.State.Terminated == nil && cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.ExitCode != 0` branch in `classifyPodFailure`, preserving recovery on `Terminated/0`.
- **Minor/Low — `CrashLoopBackOff` message preservation, cross-package `Reason*` test, `TestInspectPodsTierPrecedence`, `replicas == 0` guard, docs (Flash, Neon):** accepted. `initStageFailure` preserves incoming `fleetMsg` (`"%s (%s)"`); added `TestStagerContractReasonsMatchController`, `TestInspectPodsTierPrecedence` (via `fake.NewClientBuilder`), `replicas == 0` beats `StagerContractMismatch`; updated `docs/api-reference.md` §6 (`InputsReady` + `FleetAvailable`) and §7 Table 2 (lines 220–231, keeping prose out of the Reason column and documenting both upgrade-skew directions), `docs/development.md` (line 147 4-tier precedence + §Bundle stager contract/upgrade skew/Block 7.2 `purge` tests), and `worker.go:449-450` comment.

### Implementation & verification

**Files changed:**
- `internal/stagercontract/contract.go`, `contract_test.go` — added `ContractVersion = 1`, `FlagContract = "contract"`, `ExitContractMismatch = 20`, `ReasonStagerContractMismatch = "StagerContractMismatch"`, and `FleetExitCodeToReason` (keeping `ExitCodeToReason` strictly for `InputsReady` codes `10`/`11`/`12`).
- `cmd/stager/main.go`, `main_test.go` — added `checkContractFlag(args []string, valueFlags map[string]bool)` (pre-`fs.Parse`), post-`fs.Parse` belt-and-suspenders guard, updated `--help` usage, `--contract=1` on existing tests (`:41`, `:58`, `:70`, `:87`, `104`, `121`), and 30-case table covering precedence, sanitization, single/double-dash parity, non-ASCII/overflow/leading-zero/`+1`, and `--`/`--help`/positional/unknown flags using `os.Pipe` `os.Stderr` capture.
- `internal/controller/conditions.go`, `conditions_test.go` — added `ReasonStagerContractMismatch` and `TestStagerContractReasonsMatchController`.
- `internal/controller/deployment.go`, `deployment_test.go` — appended `--contract=1` immediately after `stage` for inline and OCI Workers.
- `internal/controller/rollout.go`, `rollout_test.go`, `rollout_envtest_test.go`, `worker.go` — 4-tier `inspectPods`, `State.Terminated == nil && LastTerminationState.Terminated != nil` handling, `initStageFailure` checking `FleetExitCodeToReason` first and preserving `fleetMsg` context, `StagerContractMismatch` ahead of `isRolloutStalled` in `evaluateFleet`, `TestInspectPodsTierPrecedence`, envtest exit-`20` clearing persisted `InputsReady=False` and surviving `ProgressDeadlineExceeded`.
- `docs/api-reference.md`, `docs/development.md` — documented `StagerContractMismatch`, §6 `InputsReady`/`FleetAvailable`, §7 Table 2, 4-tier precedence, upgrade-skew in both directions, and D6 `purge` reuse.

**Departures / discoveries:**
- Removed one `ineffassign` (`sawUnknown = true` immediately before `break` on malformed `---`/`--=`).
- `M10_main41_canary` confirmed `main_test.go:41` (`fs.SetOutput(io.Discard)`) remains armed after adding `--contract=1`.

**Mutations (`<scratch>/mutations-5-3.log`):**
- All 15 killed (`ALL_MUTATIONS_KILLED=15`): `M1_dep_contract`, `M2_after_parse`, `M3_lt_version`, `M4a_dup_keep_first`, `M4b_atoi_plus1`, `M4c_single_dash_skip`, `M4d_crash_msg_drop`, `M5a_exit20_inputs`, `M5b_fleet_map_drop`, `M6_nonstage_guard`, `M7_stalled_first`, `M8a_tier_mismatch`, `M8b_tier_first_inputs`, `M9_running_last`, `M10_main41_canary`.

### Implementation review and fixes

Pinned to `39a1cf4`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Implementation (Gemini Helium) | `sound with changes` (0 blockers, 0 majors, 4 minors, 2 lows) | Step 5.3 implementation review (Gemini Helium) |

Fixes closed after `39a1cf4`:
- **Surviving `checkContractFlag` mutants (`S1`, `S2`, `S3`, `S4`, `S6`, `S17`/`S17b`, `S21`):** added space-separated `--worker-name hello --contract=2` (`20`), `-source-dir <dir> --contract=2` (`20`), `--=foo --contract=2` (`2`), `---=foo --contract=2` (`2`), `- --contract=2` (`2`), `--future-flag=x --help --contract=2` (`20`), `-h --contract=2` (`2`), and `--help=1 --contract=2` (`2`) to `cmd/stager/main_test.go`.
- **Surviving `rollout.go` mutants (`R1`, `R3`, `R4`):** added `stage Running with last exit 0`, `a-contract`/`b-contract` first-pod winner, and `a-pull` (`ImagePullBackOff`) + `b-gen` (exit `1`) to `internal/controller/rollout_test.go`.
- **`gofmt` & docs:** ran `gofmt -w internal/controller/conditions.go`; documented `boolFlags` requirement on `checkContractFlag` for Step 5.4 / Block 7.2 `purge`; updated `docs/development.md:158` (`--contract=1 and --app-dir-size-limit`) and Table 2 line range (`220–231`) above.
- **Fix mutations (`<scratch>/mutations-5-3-fix.log`):** all 10 killed (`S1`, `S2`, `S3`, `S4`, `S6`, `S17b`, `S21`, `R1`, `R3`, `R4`).

Step 5.3 commits: `be8f527` (plan), `39a1cf4` (implementation), `f33d507` (review fixes).

## Step 5.4 — OCI and ORAS pull (roadmap 5.3)

### Plan (revised after three plan reviews)

#### 1. Pre-plan probes (`probe-5-4-pull.log`, `probe-5-4-oras.log`, `probe-5-4-meta.log` under `<scratch>/`)

- **Dependency selection (`probe-5-4-meta.log`):** `oras.land/oras-go/v2@v2.7.1` (`go 1.26.0`, 3 deps only: `go-digest v1.0.0`, `image-spec v1.1.1`, `golang.org/x/sync v0.25.0`) vs `github.com/oras-project/oras-go/v3@v3.1.0` (adds `toml`, `yaml.v3`, `ProtonMail/go-crypto`, `cloudflare/circl`, `x/crypto`). Chosen: **`oras.land/oras-go/v2@v2.7.1`**.
- **Registry image (`probe-5-4-pull.log`, `probe-5-4-meta.log`):** pulled `docker.io/library/registry:3.1.4@sha256:5899cc96578f6bebce9d7cf8a910ced5f15b42ca5914544d2552ba8e89cfb92a` (`9615db73ee64`) into WSL `FedoraLinux-43` root `podman`. `probe-5-4-meta.log` records `htpasswd_bin=missing`, `in_reg_htpasswd=no`, `apr1_ok=$apr1$`, `v2_unauth=401`, `v2_auth=401`, `py_bcrypt=no` (so Step 5.5 generates bcrypt hashes via Go `x/crypto/bcrypt` outside the repo module).
- **`oras-go/v2` live probe (`probe-5-4-oras.log`, `probe-5-4-meta.log`):**
  - Pushed and pulled by `@sha256:` digest against unauthenticated `registry:3.1.4`: `pulled_index` (`application/vnd.oci.image.index.v1+json`, size 666, `err=<nil>`), `pulled_oras-custom` (`application/vnd.oci.image.manifest.v1+json`, size 444, `err=<nil>`), `pulled_oras-generic` (`application/vnd.oci.image.manifest.v1+json`, size 392, `err=<nil>`). (Note: `wrong_creds_err=...: not found` in `probe-5-4-oras.log` hit the unauthenticated test instance.)
  - `tampered_readall_err=mismatched digest`, `verify_reader_err=<nil>`, and in `probe-5-4-meta.log`: `vr_readall_err=<nil> vr_verify_err=mismatched digest` (confirming callers **must** call `vr.Verify()` explicitly and import `_ "crypto/sha256"`).
  - `registry.ParseReference` (`probe-5-4-meta.log`): strips `:v1` on `ghcr.io/acme/app:v1@sha256:...` (`reg="ghcr.io"`, `repo="acme/app"`), handles `127.0.0.1:5000/acme/app@sha256:...`, and treats bare `org/app@sha256:...` as `reg="org"` (so Step 5.4 rejects bare registry hosts without `.`, `:`, or `localhost`).
- **Unprobed (verified in Step 5.4 `httptest` tests and live in Step 5.5 k3d):** bcrypt-authenticated `registry:3.1.4` `401` Basic auth via mounted `pullSecretRefs`, real `docker buildx` attestation manifests, HTTPS system-root pull against a real TLS registry (no custom CA in `v1alpha1`), and kubelet behavior with `EnableServiceLinks: false` and `stage-tmp` `emptyDir`.

#### 2. Carried open items & scope

- **Carried open items check:** none of Blocks 1–4's open items are closed by unit/envtest code here; Step 5.4 builds the OCI/ORAS staging path for Step 5.5 k3d (and Block 8.2). `EnableServiceLinks: false` (deferred from Step 5.1) and `boolFlags` on `checkContractFlag` (deferred from Step 5.3) land now.
- **Zero CRD changes, zero RBAC changes:** pull Secrets are mounted read-only into `stage` and read by kubelet; missing pull Secrets leave pods in `ContainerCreating` until Block 6.3 adds `ReferenceNotFound`.
- **Bucket CA separation (Block 5 user decision #1):** `stage` uses distroless system root CAs only (`SSL_CERT_FILE` / `store-ca` is never mounted into `stage`). Dev-only `--allow-http-registry` forces plain HTTP on **all** OCI pulls (HTTPS registries are not contacted while set) — distinct from `--allow-http-bucket-endpoints`, whose URLs carry a scheme.
- **Contract version bump to `2`:** Step 5.4 adds `--oci-ref`, `--sub-path`, `--pull-secrets-dir`, `--tmp-dir`, and `--allow-http-registry`. Bumping `ContractVersion` from `1` to `2` ensures a pre-Step-5.4 stager exits `20` (`StagerContractMismatch`) rather than skipping `=` flags and exiting `2` (`StagingFailed`) in `fs.Parse`.

**Earlier-block files touched (named for work-plan review):**
- `go.mod` / `go.sum` — add `oras.land/oras-go/v2 v2.7.1` (`internal/stagercontract` stays stdlib-only).
- `internal/stagercontract/contract.go` (Steps 5.1–5.3) — bump `ContractVersion = 2`; add `FlagOCIRef`, `FlagSubPath`, `FlagPullSecretsDir`, `FlagTmpDir`, `FlagAllowHTTPRegistry`, `ExitDigestMismatch = 21`, `ReasonDigestMismatch = "DigestMismatch"`; map `21` in `FleetExitCodeToReason` (never `ExitCodeToReason`).
- `internal/controller/conditions.go` (Block 2) — add `ReasonDigestMismatch` to constants and `reasons`.
- `internal/controller/deployment.go` (Block 4) — add `AllowHTTPRegistry bool` to `RuntimeOptions`, set `podSpec.EnableServiceLinks = ptr.To(false)`, wire OCI `stageArgs`, `stage-tmp` disk-backed `emptyDir`, and `pull-secret-<i>` volumes/mounts.
- `internal/controller/rollout.go` (Block 4) — 5-tier `inspectPods` (`20 > 21 > 10/11/12 > StagingFailed > ImagePullBackOff`; tier 1 returns immediately, tiers 2–5 collect first-by-name), `DigestMismatch` ahead of `isRolloutStalled` and behind `replicas == 0`.
- `internal/controller/worker.go` (Block 4) — update comment lines 449–451 to mention `21`.
- `internal/manager/options.go`, `internal/manager/manager.go`, `cmd/manager/main.go` (Blocks 2–4) — add `AllowHTTPRegistry` / `--allow-http-registry` flag, log field, `WARN` log, and controller wiring.
- `internal/manager/binding_test.go:128-132` & `test/manifests/role_test.go:75-79` — wire `AllowHTTPRegistry: options.AllowHTTPRegistry`.
- `cmd/stager/main.go` (Steps 5.1–5.3) — add `boolFlags` to `checkContractFlag`, add OCI flags to `stageValueFlags`/`stageBoolFlags`, track flag presence/duplicates via custom `flag.Value` + `fs.Visit`, call `stager.StageOCI`.
- `internal/stager/inline.go` (Steps 5.1–5.2) — update package comment (`inline.go:2`, no longer stdlib-only); generalize `openSourceRoot` to pin optional `..data` (reused by `auth.go`); extract shared `openAppRoot`, `detectAndLoadWrangler(..., required bool)`, and regular-file helpers reused by `StageOCI`.

#### 3. Design

1. **Contract (`internal/stagercontract/contract.go`):**
   - `ContractVersion = 2`.
   - Flags: `FlagOCIRef = "oci-ref"`, `FlagSubPath = "sub-path"`, `FlagPullSecretsDir = "pull-secrets-dir"`, `FlagTmpDir = "tmp-dir"`, `FlagAllowHTTPRegistry = "allow-http-registry"`.
   - Exit code: `ExitDigestMismatch = 21` (remove reserved comment).
   - Reason: `ReasonDigestMismatch = "DigestMismatch"`. Mapped in `FleetExitCodeToReason(21)` only (supply-chain/registry failure, never `InputsReady`).

2. **CLI (`cmd/stager/main.go`):**
   - Update `checkContractFlag(args []string, valueFlags, boolFlags map[string]bool)` so bare boolean flags (`--allow-http-registry`) advance without stopping or consuming the next token (`--allow-http-registry=true`/`=false` also work). Add `FlagOCIRef`, `FlagSubPath`, `FlagPullSecretsDir`, and `FlagTmpDir` to `stageValueFlags`, and `FlagAllowHTTPRegistry` to `stageBoolFlags`.
   - Track presence and duplicate flags using custom `onceStringFlag` (`flag.Value`) for `--source-dir`, `--oci-ref`, `--sub-path`, `--pull-secrets-dir`, `--tmp-dir` and custom `onceBoolFlag` (`IsBoolFlag() bool { return true }`) for `--allow-http-registry`:
     - Reject **any** duplicate flag (including repeated `--allow-http-registry=true --allow-http-registry=false`) with `ExitUsage (2)`.
     - Require **exact presence** of one mode (`sourceDir.set != ociRef.set`), and reject empty value for whichever mode is present (`ExitUsage`).
     - In inline mode (`sourceDir.set`), reject `subPath.set`, `pullSecretsDir.set`, `tmpDir.set`, or `allowHTTPRegistry.set` (even `=false`) with `ExitUsage`.
     - In OCI mode (`ociRef.set`), require non-empty `tmpDir.val` (separate disk-backed scratch dir for verify-before-extract blob buffering; see item 4 below).
   - `BuildDeployment` emits `--allow-http-registry=true` when `opts.AllowHTTPRegistry` is set and the source is OCI; omitted otherwise. All flags use `--flag=value` form.
   - All errors keep fixed constant messages via `formatStageError` / `ExitCodeOf`.

3. **Registry auth & origin isolation (`internal/stager/auth.go`):**
   - Constants (shared with controller validation in `internal/stagercontract` so invalid Workers fail immediately as `FleetAvailable=False/InvalidResources` with zero CRD change!): `MaxPullSecrets = 32`, `MaxAppDirSizeLimit int64 = 1 << 30` (1 GiB); stager-only `MaxAuthEntries = 256`, `MaxPullSecretBytes = 1 << 20`, `MaxTotalPullSecretBytes = 4 << 20`.
   - `loadPullSecrets(dir string) (map[string]auth.Credential, error)`:
     - Return empty map if `dir == ""`. Open `dir` via `os.OpenRoot`, list subdirs sorted by name (`0000`, `0001`, ...), reject `len(subdirs) > MaxPullSecrets`.
     - For each subdir, `Lstat`-verify non-symlink directory, then **pin optional `..data` via generalized `openPinnedRoot(baseRoot, subdir)`** (reusing `inline.go:146-164`'s `OpenRoot("..data")` pattern so real kubelet `Secret` volume mounts succeed while escaping `..data` and direct symlink `config.json` without `..data` fail!).
     - Inside the pinned root, `Lstat`-verify `config.json` is a non-symlink regular file, read bounded (`<= MaxPullSecretBytes`, aggregate `<= MaxTotalPullSecretBytes`).
     - Parse JSON strictly with duplicate-key rejection via neutral helper (or `checkNoDuplicateKeys` with **every** error remapped to `StagerError{Code: ExitFailed}` — never leaking `10`/`11`!); reject trailing data, `credsStore`, and `credHelpers` (no helpers inside distroless `stage`).
     - Enforce total auth entry count `<= MaxAuthEntries`. Normalize each `auths` key with `net/url.Parse`: reject userinfo, query, fragment, and non-`http`/`https` schemes (accept bare `host[:port][/path]` by prepending `https://` for parsing only); strip path; lowercase `host` and preserve non-default port; canonicalize Docker Hub aliases (`docker.io`, `index.docker.io`, `registry-1.docker.io`) only for Docker Hub. Earlier subdir index wins on duplicate host.
     - Credential precedence per entry: if `auth` is non-empty, decode strict base64, require exact `user:pass` (`strings.Cut`), ignore `username`/`password`; else use `username`/`password` (reject if empty or invalid). Fixed constant `StagerError{Code: ExitFailed}` on any error (never echo JSON, usernames, or passwords).
   - **Bearer & redirect isolation (`RoundTripper` + `CheckRedirect`):**
     - `auth.Client.Credential` matches strictly by normalized registry authority (matching `host:port` together).
     - Wrap the underlying `http.RoundTripper` with `originGuardTransport{registryOrigin, allowHTTP}`:
       - On outbound requests: refuse plain `http://` when `!allowHTTP` and refuse `https://` when `allowHTTP` (making `--allow-http-registry` truly force plain HTTP on all pulls, including redirects!). Refuse/strip **all** `Authorization` headers (not only Basic) on any origin (`scheme + host + canonical port`) other than `registryOrigin` (or the single explicit Bearer realm exception below).
       - On `401` responses: fail closed on ambiguous `WWW-Authenticate` — reject multiple `WWW-Authenticate` header lines, comma-combined multiple challenges (respecting quoted strings/escapes), and duplicate `realm` parameters! Allow `Basic`; allow `Bearer` **only** if `realm` parses as a valid URL with no userinfo/fragment matching (a) the exact same origin as `registryOrigin` (`https` when `!allowHTTP`, `http` when `allowHTTP`), OR (b) the single explicit Docker Hub exception `https://auth.docker.io:443` when `registryOrigin == "https://registry-1.docker.io:443"` and `!allowHTTP`. Reject all other Bearer challenges with fixed `ExitFailed` before `auth.Client` can contact them (never forwards credentials to an arbitrary registry-chosen realm!).
     - Wrap `http.Client.CheckRedirect` preserving the 10-hop cap (`len(via) >= 10`), stripping `Authorization` if ANY hop in `via` or `req` left `registryOrigin` (tracks leave-and-return `A -> B -> A` and port changes!), refusing `https -> http` downgrade when `!allowHTTP`, and refusing `http -> https` upgrade when `allowHTTP`.
     - Unexported test hook `newTransportFn` (paralleling `renameFn` in `inline.go:31`) lets `httptest.NewTLSServer` verify TLS/redirect/realm guards without ever setting `InsecureSkipVerify` in production.

4. **OCI / ORAS pull, descriptor verification, & separate scratch volume (`internal/stager/oci.go`):**
   - `type OCIOptions struct { WorkerName, AppDir, TmpDir, Reference, SubPath, PullSecretsDir string; AppDirSizeLimit int64; AllowHTTPRegistry bool; PlatformOS, PlatformArch string }` (`PlatformOS`/`PlatformArch` default to `runtime.GOOS`/`runtime.GOARCH`).
   - Constants: `MaxManifestSize = 4 << 20`, `MaxIndexEntries = 64`, `MaxLayers = 64`, `MaxOCIConfigBytes = 1 << 20` (1 MiB cap on `wrangler.json`/`wrangler.jsonc` in OCI mode so a malicious config cannot consume `AppDirSizeLimit` in RAM).
   - **Network transport & deadlines (restored from `b9208db`):** clone `http.DefaultTransport` (preserving distroless system roots; never `InsecureSkipVerify`), set `TLSHandshakeTimeout: 15 * time.Second` and `ResponseHeaderTimeout: 30 * time.Second`, wrap pull in `context.WithTimeout(ctx, 2*time.Minute)`, and set `repo.PlainHTTP = opts.AllowHTTPRegistry` (never auto-downgrade HTTPS to HTTP).
   - Input checks:
     - `ValidWorkerName` -> `ExitUsage (2)`.
     - `0 < AppDirSizeLimit && AppDirSizeLimit <= stagercontract.MaxAppDirSizeLimit` -> `ExitUsage (2)`.
     - `Reference` matches CRD regex `^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[a-f0-9]{64}$`, parses via `registry.ParseReference`, and `ref.Registry` contains `.` or `:` or equals `localhost` (rejects bare `org/app@sha256:...` with `ExitUsage (2)`). Also verify `ref.Reference` is exact `sha256:<64-lower-hex>`.
     - If `SubPath != ""`, reject ASCII/Unicode whitespace (`unicode.IsSpace`) and convert any `validateBundleRelPath(SubPath, false)` error into `StagerError{Code: ExitUsage, Msg: "invalid sub-path"}` (never `ExitWranglerJsonInvalid (10)`!).
   - Require non-symlink directories for both `AppDir` and `TmpDir` (`os.Lstat` + `os.OpenRoot`). **Startup cleanup:** remove any leftover `.kworkerd-blob-*` and `.kworkerd-stage-*` entries inside `tmpRoot` and `appRoot` before beginning (cleans up crash/OOM leftovers on kubelet retry).
   - **Strict descriptor & media-type verification:**
     - Helper `validateDescriptor(desc v1.Descriptor, allowedMedia map[string]bool) error`: requires `desc.Digest` valid `sha256:<64-lower-hex>`, `desc.Size >= 0`, **`len(desc.URLs) == 0 && len(desc.Data) == 0`** (rejects foreign URLs and embedded data; fetches strictly by verified digest!), and `desc.MediaType` in `allowedMedia` (for root fetch before descriptor media type is known, verify response `Content-Type` header matches allowlist and JSON `mediaType` field agrees and is allowlisted).
     - Bound manifest reads at `MaxManifestSize` (4 MiB) with JSON depth `<= MaxJSONDepth` (`100`), duplicate-key rejection (remapped to `ExitFailed (1)`), and no trailing JSON tokens. Compute SHA-256 over downloaded bytes directly against caller-pinned `wantDigest` (never trusting `Docker-Content-Digest`!). On mismatch -> `ExitDigestMismatch (21)`.
     - Index (`application/vnd.oci.image.index.v1+json`, `application/vnd.docker.distribution.manifest.list.v2+json`): require `1 <= len(Manifests) <= MaxIndexEntries`; validate **every** selected descriptor (SHA-256, 64 lowercase hex, `size >= 0`, `len(URLs)==0 && len(Data)==0`, image-manifest media type — rejecting nested indexes both declared and after verifying fetched bytes); skip `Annotations["vnd.docker.reference.type"] == "attestation-manifest"` and `Platform != nil && (Platform.OS == "unknown" || Platform.Architecture == "unknown")`. Select exact `PlatformOS`/`PlatformArch` match (error if `> 1`), else sole non-attestation manifest. Max 2 manifest fetches total (root + 1 child). Child digest/size mismatch -> `ExitDigestMismatch (21)`.
     - Manifest (`application/vnd.oci.image.manifest.v1+json`, `application/vnd.docker.distribution.manifest.v2+json`): require `1 <= len(Layers) <= MaxLayers`; validate every layer descriptor (`sha256`, `size >= 0`, no URLs/data, allowlisted media type: `application/vnd.kworkerd.bundle.v1+tar+gzip`, `application/vnd.oci.image.layer.v1.tar+gzip`, `application/vnd.docker.image.rootfs.diff.tar.gzip`, `application/vnd.oci.image.layer.v1.tar`, `application/vnd.docker.image.rootfs.diff.tar`).
   - **Verify-before-extract using separate `stage-tmp` disk-backed `emptyDir`:**
     - `BuildDeployment` adds `stage-tmp` (`emptyDir: {sizeLimit: res.appDirLimit}`, NO `medium: Memory`) mounted **only** on `stage` at `/var/run/kworkerd/tmp` (`--tmp-dir=/var/run/kworkerd/tmp`) for OCI Workers only. `/app` (`medium: Memory`, `sizeLimit: appDirSizeLimit`) holds **only** extracted bundle files, so verifying a compressed blob strictly before calling `tar.NewReader` never doubles `/app` tmpfs usage or `stage`'s memory cgroup! (Secrets from Block 6.1 never enter `stage-tmp`.)
     - Import `_ "crypto/sha256"` for `go-digest`. For each layer `i`:
       - If `desc.Size > opts.AppDirSizeLimit`, return `ExitBundleTooLarge (12)` before downloading.
       - Stream blob into `.kworkerd-blob-<hex>` inside `tmpRoot`, **checking `written + int64(n) > opts.AppDirSizeLimit` before writing** (so overflow never writes even 1 byte past `stage-tmp.sizeLimit`!) and passing bytes through `content.NewVerifyReader(lr, desc)` with exact size check `== desc.Size` and explicit **`vr.Verify()`**. On overflow -> remove blob & staging dir, return `ExitBundleTooLarge (12)`. On digest/size mismatch -> remove blob & staging dir, return `ExitDigestMismatch (21)` **before reading any tar header**.
       - Run two-pass `extractLayer` (item 5 below) from the verified blob file into `.kworkerd-stage-<hex>` inside `appRoot`, then immediately remove `.kworkerd-blob-<hex>`.
     - On any failure, `defer` removes `.kworkerd-blob-<hex>` and `.kworkerd-stage-<hex>`, leaving both `tmpDir` and `appDir` empty.

5. **Two-pass origin-aware hardened tar extraction & whiteouts (`internal/stager/extract.go`):**
   - Constants: `MaxArchiveEntries = 10000`, `MaxArchiveDepth = 100`.
   - Checked `int64` arithmetic helper `addChecked(a, b, limit int64) (int64, bool)`.
   - Decompress gzip via `gzip.NewReader` (raw tar otherwise) wrapped in a counting reader (`io.LimitReader(stream, remainingDecompressed+1)`) ***before* `tar.NewReader`**, tracking monotonic `totalDecompressed` (covers headers, extension/PAX headers, padding, and payloads!) and `totalWritten` across ALL layers against `opts.AppDirSizeLimit` (`ExitBundleTooLarge (12)`). Enforce **global** `totalEntries <= MaxArchiveEntries` across all layers.
   - Validate every tar header name with slash-based rules (strip one optional leading `./`; allow bare `.`/`./` dir no-op; strip one trailing `/` for `TypeDir`; reject leading `/`, `\\`, control chars `< 0x20`/`0x7f`, drive prefix, `//`, `.`/`..` segments, `%2e`/`%2f`/`%5c`/`%00`/double-encoded tokens). All tar path/type/whiteout errors return **`ExitFailed (1)`** (never `10`!). Enforce segment count `<= MaxArchiveDepth`.
   - Allow **only** `tar.TypeDir`, `tar.TypeReg`, and `tar.TypeRegA` (reject `TypeSymlink`, `TypeLink`, `TypeChar`, `TypeBlock`, `TypeFifo`, `TypeGNUSparse`, and all other types). **Reject GNU sparse PAX records** (`hdr.PAXRecords` containing any key starting with `"GNU.sparse."`, which Go's `archive/tar` can surface as `TypeReg`!). Reject negative `hdr.Size`. Reject non-empty whiteout files (`hdr.Size != 0`). Account extension headers in `totalDecompressed` via the pre-`tar.NewReader` counting stream.
   - **Two-pass layer merge (100% OCI image-spec compliant, zero out-of-order bugs):**
     - **Pass 1** over the verified blob file: validate every header (including PAX sparse records), count entries/decompressed bytes/extension headers monotonically, reject duplicate conflicting file-vs-dir entries inside the same layer, and collect `opaqueDirs` (`.wh..wh..opq`, must be empty `TypeReg`/`TypeRegA`) and `whiteouts` (`.wh.<name>`, empty `TypeReg`/`TypeRegA`, single-segment target not empty / `.` / `..` / `.wh.*`). If Pass 1 fails, **zero bytes from this layer touch `stageRoot`**.
     - **Pass 2**: first apply all `opaqueDirs` (recursively remove all existing lower-layer children inside `stageRoot` via `os.Root`) and `whiteouts` (recursively remove target in `stageRoot`), then re-open the verified blob file and extract only non-whiteout dirs (`0o755`) and regular files (`0o644`), replacing conflicting lower-layer file/dir types cleanly. (Because whiteouts run strictly before extracting this layer's entries, lower-layer descendants are always removed and same-layer entries are never deleted!)

6. **Bundle validation & atomic install (`internal/stager/oci.go` + shared helpers in `inline.go`):**
   - `openSubPath(stageRoot *os.Root, cleanSubPath string) (*os.Root, error)`: walks each segment via `Lstat` (rejecting missing, non-dir, and symlink segments with `ExitFailed (1)`), opens `OpenRoot(cleanSubPath)`.
   - Reuse shared `detectAndLoadWrangler(root *os.Root, limit int64, required bool)` (passing `min(opts.AppDirSizeLimit, MaxOCIConfigBytes)` = max `1 MiB` in OCI mode! `Lstat` both `wrangler.json` and `wrangler.jsonc`; missing or both-present returns `ExitWranglerJsonInvalid (10)` when `required == true`).
   - Run `ValidateAndNormalizeConfig(raw, ConfigOptions{WorkerName: opts.WorkerName, Inline: false})`.
   - Verify `main` exists as a regular non-symlink file inside `bundleRoot` via segment-by-segment `Lstat` (`ExitFailed (1)`).
   - Run `ValidateAssetsDir(bundleRoot, cfg)`.
   - Write canonical `wrangler.json` atomically via temp file + `Rename` inside `bundleRoot`, and remove `wrangler.jsonc` (if present).
   - Walk `bundleRoot` to verify final logical byte sum `<= opts.AppDirSizeLimit` (`ExitBundleTooLarge (12)`), then rename top-level entries from `bundleRoot` into `appRoot`, removing already-installed entries on failure and removing `.kworkerd-stage-<hex>` in `defer`.

7. **Controller & Manager wiring:**
   - `internal/controller/deployment.go`:
     - In `resolveResources`: reject `appDir.Cmp(MaxAppDirSizeLimit) > 0` (`1 GiB`) and `len(worker.Spec.Source.OCI.PullSecretRefs) > stagercontract.MaxPullSecrets` (`32`) immediately as `FleetAvailable=False/InvalidResources` (aligns API feedback with stager caps without changing CRD schema!).
     - `RuntimeOptions.AllowHTTPRegistry bool`.
     - `podSpec.EnableServiceLinks = ptr.To(false)`.
     - When `worker.Spec.Source.OCI != nil`: add `stage-tmp` volume (`EmptyDir{SizeLimit: ptr.To(res.appDirLimit)}`) mounted only on `stage` at `/var/run/kworkerd/tmp`; append `--oci-ref=<ref>`, `--tmp-dir=/var/run/kworkerd/tmp`, optional `--sub-path=<subPath>`, optional `--pull-secrets-dir=/var/run/kworkerd/pull-secrets` with read-only volumes `pull-secret-<i>` projecting `.dockerconfigjson -> config.json` (`DefaultMode: 0400`) mounted at `/var/run/kworkerd/pull-secrets/%04d`, and `--allow-http-registry=true` when `opts.AllowHTTPRegistry`.
     - Verify `store-ca` (`SSL_CERT_FILE`), `store-creds`, and `cluster-key` are never mounted on `stage`.
   - `internal/controller/rollout.go` & `worker.go`:
     - 5-tier `inspectPods`: tier 1 `StagerContractMismatch` (`20`, immediate return) > tier 2 `DigestMismatch` (`21`, collected first-by-name!) > tier 3 mapped `InputsReady` (`10`/`11`/`12`, first-by-name) > tier 4 generic `StagingFailed` (first-by-name) > tier 5 `ImagePullBackOff` (first-by-name).
     - `evaluateFleet`: `desired == 0` (`ScaledToZero`) > `StagerContractMismatch` (`20`) > `DigestMismatch` (`21`) > `isRolloutStalled`.

8. **Docs updates:**
   - `docs/architecture.md §3` (lines 64 & 121): remove stale kubelet OCI Image Volume text (D5) and update line 64 ("unless in-pod pulling is added in Block 5"); document HTTPS system roots, dev-only `--allow-http-registry` (forces plain HTTP), and no bucket CA on `stage`.
   - `docs/api-reference.md` §6 (`InputsReady` notes exit `21` never populates it; `FleetAvailable` lists `False/DigestMismatch`) and §7 Table 2 (add `DigestMismatch` row with `` `DigestMismatch` `` alone in the last cell; update `RolloutStalled` row mentioning `20`/`21` ahead of `RolloutStalled`).
   - `docs/development.md` (line 138 + §Bundle stager): update line 138 for in-pod OCI pulling; document `--allow-http-registry` (forces plain HTTP), `ContractVersion = 2`, 5-tier `inspectPods`, `oras-go/v2@v2.7.1`, `pullSecretRefs` (`..data`-safe, `%04d`, ~9999 implicit max, `MaxPullSecrets = 32` cap), `subPath` validation superset of CRD, `vr.Verify()`, `stage-tmp` disk-backed scratch volume, Basic + same-origin Bearer auth policy, two-pass whiteout merge, `EnableServiceLinks: false`, `ExitDigestMismatch = 21`, and `boolFlags`.

#### 4. Acceptance criteria & test plan

1. `internal/stagercontract/contract_test.go`: `ContractVersion == 2`, `ExitCodeToReason(21) == ("", false)`, `FleetExitCodeToReason(21) == ("DigestMismatch", true)`.
2. `internal/controller/conditions_test.go`: add `DigestMismatch` equality check in `TestStagerContractReasonsMatchController`.
3. `cmd/stager/main_test.go`: update existing `--contract=1` -> `--contract=2` (and shift all 14 mismatch cases at `:116-138` to `1` or `3` so they keep testing mismatch!); mutual exclusion (`--source-dir` + `--oci-ref`, neither, empty `--oci-ref=""`, duplicate `--source-dir`/`--oci-ref`/`--sub-path`/`--allow-http-registry`); OCI flags rejected with `--source-dir` (incl. `--allow-http-registry=false`); bare `--allow-http-registry --contract=3` returns `20` (tests `boolFlags`!); `--oci-ref x --contract=3` returns `20` and `--oci-ref --contract=3` returns `2` (tests `stageValueFlags`); invalid `--sub-path` (with space, `..`, `%2e`) exits `2` (not `10`); canary absent on invalid `--oci-ref` / `--pull-secrets-dir` (`os.Pipe` stderr capture).
4. `internal/stager/auth_test.go`: `auth` base64 vs `username`/`password` precedence, duplicate JSON keys rejected with **`ExitFailed (1)`** (even under `"vars"`!), `credsStore`/`credHelpers` rejected, userinfo/query/fragment/non-HTTP(S) rejected, Docker Hub aliases + `host:port` normalization, host isolation, earliest index wins, `MaxPullSecrets`/`MaxAuthEntries`/`MaxTotalPullSecretBytes` caps, corrupt `config.json` sanitized. **Isolated Linux symlink subtests (`8b1e44c59c8a`):** kubelet `..data` layout succeeds, escaping `..data` fails, direct symlink `config.json` without `..data` fails.
5. `internal/stager/extract_test.go`: multi-layer order, `.wh.<name>` (incl. `.wh.`, `.wh..`, `.wh...`, non-empty whiteout rejected), `.wh..wh..opq` (out-of-order within same layer, recursive removal of lower descendants while preserving same-layer entries), file/dir replacement across layers, rejected types (`TypeSymlink`, `TypeLink`, `TypeChar`, `TypeBlock`, `TypeFifo`, `TypeGNUSparse`, and **PAX `GNU.sparse.*` records**), path-escape matrix returning `ExitFailed (1)` (never `10`), direct `extractLayer` gzip-bomb test + 2-layer whiteout bomb (Layer 1 > limit, Layer 2 `.wh.<file>`) hitting `ExitBundleTooLarge (12)`, global entry-count cap, depth cap, `MaxAppDirSizeLimit` overflow guard.
6. `internal/stager/oci_test.go` (`httptest` OCI registry + unexported `newTransportFn` TLS test hook):
   - Single image manifest (`.tar.gz` and raw `.tar`) stages cleanly, emits canonical `wrangler.json` (`name` overwritten), removes `wrangler.jsonc`.
   - Image index with `attestation-manifest` skips attestation; selects matching platform; falls back to sole image manifest; rejects ambiguous/no-match index, > `MaxIndexEntries`, nested index (both declared and verified), `desc.URLs`/`desc.Data`, duplicate/trailing manifest JSON, and response `Content-Type` / JSON `mediaType` mismatch.
   - Both ORAS media types (`application/vnd.kworkerd.bundle.v1+tar+gzip`, `application/vnd.oci.image.layer.v1.tar+gzip`) stage cleanly; unsupported media type fails `ExitFailed`.
   - `Reference` parsing: `host:port/repo@sha256:...` and `repo:tag@sha256:...` accepted; bare `org/repo@sha256:...` rejected with `ExitUsage (2)`.
   - `subPath` slices cleanly; missing/escaping `subPath` fails `ExitFailed (1)`. **Isolated Linux symlink subtests (`8b1e44c59c8a`):** direct `openSubPath` and `main` `Lstat` symlink checks fail.
   - Tampered manifest (lying `Docker-Content-Digest`!), tampered child manifest, and **valid equal-length alternate `.tar.gz` layer** (so omitting `vr.Verify()` would return `ExitOK (0)`!) all return `ExitDigestMismatch (21)` with `appDir` and `tmpDir` completely empty. Leftover `.kworkerd-blob-*`/`.kworkerd-stage-*` cleaned up on startup.
   - Basic auth (`401` challenge + matching `pullSecretRefs` succeeds; wrong creds sanitized, canary absent); **malicious cross-origin Bearer realm**, **multiple `WWW-Authenticate` lines**, **comma-combined challenges**, and **duplicate `realm` params** all fail `ExitFailed` with zero credentials sent to evil realm; **same-origin Bearer** and **Docker Hub `registry-1.docker.io -> https://auth.docker.io:443` exception** work; stalled server hits response-header timeout; HTTPS enforced when `!AllowHTTPRegistry` and plain HTTP forced when `AllowHTTPRegistry`; `CheckRedirect` strips ALL `Authorization` on port change / leave-and-return `A -> B -> A`, rejects `https -> http` when `!AllowHTTPRegistry` and `http -> https` when `AllowHTTPRegistry`, and stops after 10 hops.
   - Missing `wrangler.json`, both `wrangler.json`+`wrangler.jsonc`, `> MaxOCIConfigBytes` config, missing `main`, invalid `assets.directory`, and `appDirSizeLimit` exceeded leave `appDir` and `tmpDir` empty.
7. `internal/controller/deployment_test.go`, `deployment_envtest_test.go`, `rollout_test.go`, `rollout_envtest_test.go`, `test/manifests/role_test.go`, `internal/manager/binding_test.go`, `options_test.go`, `run_test.go`:
   - `deployment_test.go:205,353` updated to `--contract=2`; inline Worker does NOT mount `stage-tmp`; `EnableServiceLinks: false`; OCI + `s3-ca` store verifies `stage` mounts `app`, `stage-tmp`, and `pull-secret-0` (`/var/run/kworkerd/pull-secrets/0000`, `.dockerconfigjson -> config.json`, `0400`, read-only), emits `--contract=2`, `--oci-ref`, `--tmp-dir`, `--sub-path`, `--pull-secrets-dir`, `--allow-http-registry=true` when enabled (omitted when false), and NEVER mounts `store-ca`/`store-creds`/`cluster-key`; `appDirSizeLimit > 1Gi` and `len(pullSecretRefs) > 32` return `InvalidResources`.
   - `deployment_envtest_test.go`: OCI + `subPath` + `pullSecretRefs` passes `restricted` PSS and clears `pull-secret-0`/`--sub-path` via fresh SSA when removed.
   - `role_test.go` (or `internal/manager/rollout_test.go`): OCI Worker with `pullSecretRefs` causes zero controller `Secret` reads.
   - `rollout_test.go`: `a-digest`/`b-contract` -> `StagerContractMismatch`; `a-wrangler`/`b-digest` -> `DigestMismatch`; `a-digest`/`b-digest` -> `a-digest`; `DigestMismatch` beats `RolloutStalled`, behind `ScaledToZero`, non-`stage` ignored.
   - `rollout_envtest_test.go`: exit `21` sets `FleetAvailable`/`Ready=DigestMismatch`, clears `InputsReady`, survives `ProgressDeadlineExceeded`.
   - `internal/manager/options_test.go` & `run_test.go`: `AllowHTTPRegistry` logged and emits `WARN` mentioning `--allow-http-registry` and plain HTTP forced.
8. Planned mutations (one at a time outside worktree, `cygpath -w`, no bash `TMP` var; Linux symlink mutations in `8b1e44c59c8a`):
   - M1: omit `vr.Verify()` -> caught by equal-length alternate-layer test.
   - M2: trust `Docker-Content-Digest` instead of `wantDigest` -> caught by lying-header manifest test.
   - M3: accept attestation manifest or skip platform match / nested index check -> caught by index tests.
   - M4: allow `tar.TypeSymlink` or skip `..` check -> caught by extract tests.
   - M5: skip Pass-1 whiteout collection or recursive lower removal -> caught by out-of-order `.wh..wh..opq` test.
   - M6: disable decompressed-stream `io.LimitReader` -> caught by direct `extractLayer` gzip-bomb & 2-layer whiteout-bomb tests.
   - M7: default `repo.PlainHTTP = true` when `!AllowHTTPRegistry`, or allow cross-origin Bearer realm -> caught by HTTP-refused & malicious-realm tests.
   - M8: send credentials to mismatched host, drop `len(via) >= 10`, or allow `A -> B -> A` auth restore -> caught by auth/redirect tests.
   - M9: mount `store-ca` on `stage` or omit `EnableServiceLinks: false` -> caught by OCI+`s3-ca` `deployment_test.go`.
   - M10: drop `boolFlags` in `checkContractFlag` or presence tracking -> caught by `main_test.go`.
   - M11: put `21` into `ExitCodeToReason`, check `isRolloutStalled` before `21`, or break `20 > 21 > 10` tier order -> caught by `contract_test.go` / `rollout_test.go` / envtest.
   - M12: omit `..data` pinning in `loadPullSecrets`, skip `subPath`, or leave `wrangler.jsonc` in `appDir` -> caught by Linux `auth_test.go` / `oci_test.go`.

#### 5. Explicit non-goals

- Custom registry CA CRD field -> ruled out by Block 5 user decision #1 (system roots only in `v1alpha1`).
- Kubelet OCI Image Volumes -> deferred by D5.
- Pre-existing CRD `reference` uppercase allowance (`^[a-zA-Z0-9]`) -> noted by Flash, deferred to future API cleanup.
- `ReferenceNotFound` check for missing `pullSecretRefs` -> **Block 6.3**.
- `vars` overlay merging (`configMapRefs`, `spec.env.vars`, `secretRefs`) on OCI bundles -> **Block 6.1**.
- Live k3d pulls from `registry:3.1.4` (index w/ attestation, both ORAS media types, bcrypt auth, digest mismatch, `restricted` PSS, `ContractVersion=2` skew) -> **Step 5.5**.

### Plan review

Pinned to `b9208db` (before revision):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| API design (Mistral 5 Flash) | `sound with changes` (0 blockers, 3 minors) | Step 5.4 API design review (Mistral 5 Flash) |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (4 blockers, 5 majors, 1 minor — triggers focused second review) | Step 5.4 cloud-native review (Mistral 5 Nano) |
| Work plan (Gemini 4 Neon) | `sound with changes` (1 blocker, 4 majors, 2 minors — triggers focused second review) | Step 5.4 work-plan review (Gemini 4 Neon) |

Every blocker, major, minor, and relevant info finding across all three reviewers was accepted and folded into the revised plan above (including supplemental `probe-5-4-meta.log`, `ContractVersion = 2`, generalized `..data` pinning in `loadPullSecrets`, Basic + same-origin-only Bearer auth guard, dedicated disk-backed `stage-tmp` `emptyDir`, two-pass OCI whiteout merge, strict descriptor/index/JSON/auth caps, `onceStringFlag` + `onceBoolFlag` mode exclusion, `SubPath` -> `ExitUsage (2)`, tar errors -> `ExitFailed (1)`, `binding_test.go`/`role_test.go`/`deployment_envtest_test.go` wiring & tests, `architecture.md:64`/`development.md:138`/`inline.go:2` cleanup, and isolated Linux symlink tests).

Focused second plan reviews (pinned to `89e5593`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (1 blocker, 3 majors, 1 medium, 1 minor — delta check next) | Step 5.4 plan focused 2nd review (Mistral 5 Nano) |
| Work plan (Gemini 4 Neon) | `sound with changes` (all 7 prior findings closed; 1 new major, 2 new minors) | Step 5.4 plan focused 2nd review (Gemini 4 Neon) |

All 9 second-review findings resolved above: restored 15s TLS-handshake / 30s response-header / 2m context / `repo.PlainHTTP` + plain-HTTP-enforced `http -> https` redirect block; fail-closed `WWW-Authenticate` multi-header / comma / duplicate-`realm` parsing and all-`Authorization` cross-origin refusal; explicit Docker Hub `https://registry-1.docker.io:443 -> https://auth.docker.io:443` single exception; `checkNoDuplicateKeys` errors remapped strictly to `ExitFailed (1)`; `desc.URLs`/`desc.Data` rejected + duplicate/trailing manifest JSON rejected; PAX `GNU.sparse.*` records rejected; shared `MaxAppDirSizeLimit = 1 GiB` and `MaxPullSecrets = 32` checked in controller `resolveResources` (`InvalidResources`); `MaxOCIConfigBytes = 1 MiB`, pre-write `stage-tmp` size check, and startup leftover cleanup; `onceBoolFlag` duplicate rejection; and complete `main_test.go:116-138` + `deployment_test.go:205,353` `ContractVersion = 2` updates.

Delta check (pinned to `be2e8b3`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (items 1, 2, 3, 5, 6 resolved; item 4 flagged pseudo-code `Cmp(int64)` and unguarded `Source.OCI`) | Step 5.4 plan delta check (Mistral 5 Nano) |

Item 4 implemented safely as `appDir.CmpInt64(stagercontract.MaxAppDirSizeLimit) > 0` and `worker.Spec.Source.OCI != nil && len(worker.Spec.Source.OCI.PullSecretRefs) > stagercontract.MaxPullSecrets` in `internal/controller/deployment.go`.

### Implementation & verification

**Files changed:**
- `go.mod`, `go.sum` — added `oras.land/oras-go/v2 v2.7.1`, `github.com/opencontainers/go-digest v1.0.0`, `github.com/opencontainers/image-spec v1.1.1`, and upgraded `golang.org/x/sync` `v0.22.0` → `v0.25.0`.
- `internal/stagercontract/contract.go`, `contract_test.go` — bumped `ContractVersion = 2`; added `FlagOCIRef`, `FlagSubPath`, `FlagPullSecretsDir`, `FlagTmpDir`, `FlagAllowHTTPRegistry`, `MaxAppDirSizeLimit = 1 << 30`, `MaxPullSecrets = 32`, `ExitDigestMismatch = 21`, `ReasonDigestMismatch = "DigestMismatch"`; mapped `21` only in `FleetExitCodeToReason`.
- `cmd/stager/main.go`, `main_test.go` — added `boolFlags` to `checkContractFlag`, `stageValueFlags`/`stageBoolFlags` for OCI flags, `onceStringFlag` and `onceBoolFlag` duplicate/mode-exclusion enforcement, and `stager.StageOCI` dispatch; updated existing tests to `--contract=2` and mismatch cases to `1`/`3`.
- `internal/stager/inline.go` — updated package comment; extracted `openNonSymlinkDirRoot`, `openPinnedSubRoot`/`pinOptionalDataRoot`, and `detectAndLoadWrangler(..., required bool)`.
- `internal/stager/auth.go`, `auth_test.go` — `loadPullSecrets` with `..data` pinning, strict JSON/duplicate-key rejection remapped to `ExitFailed`, credential helper rejection, strict `net/url` host normalization + Docker Hub aliases, `originGuardTransport` (scheme lock, fail-closed `WWW-Authenticate` parsing, all-`Authorization` cross-origin refusal, explicit `registry-1.docker.io -> auth.docker.io` exception), and `makeCheckRedirect` (10-hop cap, scheme lock, `A -> B -> A` stripping).
- `internal/stager/extract.go`, `extract_test.go` — `countingStream` pre-`tar.NewReader` byte accounting, checked `int64` arithmetic, slash-based path rules returning `ExitFailed`, allowed regular/dir types only (`tar.TypeReg` and legacy `'\x00'`), PAX `GNU.sparse.*` rejection, and two-pass OCI whiteout merge (Pass 1 validate + collect, Pass 2 apply lower-layer removals strictly before extracting).
- `internal/stager/oci.go`, `oci_test.go` — `StageOCI` with 15s TLS handshake / 30s response header / 2m context, `repo.PlainHTTP = allowHTTP`, startup leftover cleanup, strict descriptor/media-type/index validation (no URLs/Data, no nested indexes, attestation skip, exact platform or sole fallback), verify-before-extract into `stage-tmp` with pre-write size check and explicit `vr.Verify()`, `openSubPath`, `MaxOCIConfigBytes = 1 MiB`, `validateMainExists`, `ValidateAssetsDir`, atomic canonical `wrangler.json` (removing `wrangler.jsonc`), and bundle size check + atomic install.
- `internal/controller/conditions.go`, `conditions_test.go`, `deployment.go`, `deployment_test.go`, `deployment_envtest_test.go`, `rollout.go`, `rollout_test.go`, `rollout_envtest_test.go`, `worker.go` — `ReasonDigestMismatch`, `RuntimeOptions.AllowHTTPRegistry`, `EnableServiceLinks: false`, `MaxAppDirSizeLimit`/`MaxPullSecrets` checks in `resolveResources`, OCI `stage-tmp` + `pull-secret-<i>` mounts (zero `store-ca`/`store-creds`/`cluster-key` on `stage`), 5-tier `inspectPods` (`20 > 21 > 10/11/12 > StagingFailed > ImagePullBackOff`), `DigestMismatch` ahead of `RolloutStalled` and behind `ScaledToZero`.
- `internal/manager/options.go`, `options_test.go`, `manager.go`, `binding_test.go`, `rollout_test.go`, `run_test.go`, `cmd/manager/main.go`, `test/manifests/role_test.go` — `--allow-http-registry` manager flag + `WARN` log + controller wiring + zero controller `Secret` reads check for OCI `pullSecretRefs`.
- `docs/architecture.md`, `docs/api-reference.md`, `docs/development.md` — documented `ContractVersion = 2`, `DigestMismatch`, `--allow-http-registry` (forces plain HTTP), system-root-only registry TLS, 5-tier `inspectPods`, `stage-tmp`, auth policy, two-pass whiteouts, and `EnableServiceLinks: false`.

**Departures / discoveries:**
- Removed unused `"bytes"` import from `internal/stager/oci.go` and added missing `stagercontract` import in `internal/controller/deployment_test.go`.
- Replaced deprecated `tar.TypeRegA` with `'\x00'` in `extract.go:171` and `extract_test.go:52` to satisfy `staticcheck` (`SA1019`).
- `archive/tar.Writer` silently strips `GNU.sparse.*` PAX keys and refuses manual `TypeXHeader`; updated `makeLayerBlob` in `extract_test.go` to emit a raw 512-byte ustar `TypeXHeader` block directly (probe confirmed `archive/tar.Reader` surfaces `0.1`/`0.0`/`custom` `GNU.sparse.*` into `hdr.PAXRecords` with `Typeflag='0'`, and `1.0` with its sparse map body).
- Raised `2-layer whiteout bomb` limit in `extract_test.go` from `4096` to `6144` bytes (layer 1 raw tar is `4608` bytes; layer 2 raises total to `9728` bytes).
- Mutation-driven test tightening: added `attNoPlat` (`Platform=nil`) to `soleIdx` for `M3a_attestation`, added `okChild` beside `innerIdx` for `M3b_nested_index`, added direct `countingStream` overflow check for `M6_stream_limit`, added `newOCIRepository` `PlainHTTP`/`Credential("evil.example")` checks for `M7a_plain_http` and `M8a_cred_host`, targeted `onceBoolFlag.Set` for `M10b_once_bool_dup`, and mutated `bundleRoot.Lstat` → `bundleRoot.Stat` for Linux `M12b_main_symlink`.

**Linux symlink tests & mutations (`<scratch>/mutations-5-4-linux.log`, offline `8b1e44c59c8a` `--network=none -mod=vendor`):**
- `TestLoadPullSecretsSymlinkPinning` (3 subtests), `TestStageInlineSymlinkPinAndAppDirRejection`, `TestOpenSubPathAndMainSymlinkGuards`, `TestValidateAssetsDir`, plus `./internal/stager`, `./cmd/stager`, `./internal/stagercontract`: all PASS.
- All 4 Linux symlink mutations killed (`ALL_LINUX_MUTATIONS_KILLED=4`): `M12a_omit_data_pin`, `M12a_config_symlink`, `M12b_subpath_symlink`, `M12b_main_symlink`.

**Windows mutations (`mutations-5-4.log` + `mutations-5-4-recheck.log` in the same scratch dir):**
- Run 1 (`mutations-5-4.log`): 21/25 killed (`M1_vr_verify`, `M2_manifest_digest`, `M3a_attestation`, `M3b_nested_index`, `M4a_allow_symlink`, `M4b_pax_sparse`, `M4c_tar_dotdot`, `M5a_opaque_wh`, `M5b_named_wh`, `M7b_cross_origin_realm`, `M7c_multi_www_auth`, `M8b_redirect_cap`, `M8c_redirect_return`, `M9a_stage_ca`, `M9b_service_links`, `M10a_bool_flags`, `M11a_exit21_inputs`, `M11b_stalled_before_digest`, `M11c_digest_tier`, `M12c_remove_jsonc`, `M12d_dup_auth_exit`); 4 survived (`M6_stream_limit`, `M7a_plain_http`, `M8a_cred_host`, `M10b_once_dup`).
- Run 2 (`mutations-5-4-recheck.log`): 4/4 killed (`RECHECK_KILLED=4 SURVIVED=0`: `M6_stream_limit`, `M7a_plain_http`, `M8a_cred_host`, `M10b_once_bool_dup`).

### Implementation review and fixes

Pinned to `3b8707c`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Implementation (Gemini Helium) | `sound with changes` (0 blockers, 2 majors, 4 minors, 3 nits) | Step 5.4 implementation review (Gemini Helium) |

Fixes closed after `3b8707c`:
- **Major — `docker.io/...` `originGuardTransport` mismatch (`internal/stager/oci.go:290,305`):** switched `originURL` and `lookupKey` from `ref.Registry` to `ref.Host()`, mapping `docker.io` → `registry-1.docker.io`; added `docker.io/library/app@sha256:...` test verifying `guard.registryOrigin == dockerHubRegistryOrigin` and acceptance of `https://auth.docker.io/token`.
- **Major — truncated layer blob & `Content-Length`/`Docker-Content-Digest` mismatch exit codes (`internal/stager/oci.go:517,531`):** mapped `io.ErrUnexpectedEOF` in `fetchVerifiedBlobToFile` and `oras-go/v2`'s unexported `mismatch Content-Length` / `digest mismatch in Docker-Content-Digest` errors in `mapOCIFetchError` to `ExitDigestMismatch (21)`; added chunked truncated blob, short `Content-Length`, and tampered child-manifest tests (all verifying exit `21` and empty `appDir`/`tmpDir`).
- **Minor — `checkStrictJSON` depth-before-decode (`internal/stager/auth.go:123`):** moved `checkNoDuplicateKeys(raw)` ahead of `dec.Decode(&doc)`.
- **Minor — Pass 2b replay bound (`internal/stager/extract.go:255`):** passed `pass1Bytes` instead of `st.limit` to `openLayerReader` and added `cs.overflow || errors.Is(err, errBundleTooLargeSentinel)` handling in `applyLayerBlob`.
- **Minor — same-layer file-as-parent conflict (`internal/stager/extract.go:207`):** tracked ancestor path segments in `seenType` and added `"same-layer file-as-parent conflict"` test case in `extract_test.go`.
- **Minor — missing plan test cases (`internal/stager/oci_test.go`, `extract_test.go`):** added explicit `.wh..`, `.wh..wh.foo`, HTTPS refusal when `AllowHTTPRegistry=true`, and end-to-end `StageOCI` same-origin Bearer tests.
- **Nits:** dropped unreachable `.dup` field/branch in `cmd/stager/main.go` (comment notes `Set` rejects duplicates during `fs.Parse` with exit `2`); switched `auth.go` `canonicalOrigin` and `normalizeRegistryAuthority` to `net.JoinHostPort`; noted `oras-go/v2` `ref.Host()` leaves `index.docker.io` unchanged (whereas `loadPullSecrets` canonicalizes `index.docker.io` → `registry-1.docker.io`).
- **Fix mutations (`<scratch>/mutations-5-4-fix.log`):** 5/5 killed (`FIX_MUTATIONS_KILLED=5 SURVIVED=0`: `F1_docker_io_registry`, `F2a_unexpected_eof`, `F2b_content_length_map`, `F3_file_as_parent`, `F4_allow_http_refuses_https`).

Step 5.4 commits: `b9208db` (plan), `89e5593` (revised plan), `be2e8b3` (delta plan), `3b8707c` (implementation), `b82ed17` (review fixes).

## Step 5.5 — k3d verification run (Block 5)

### Plan (revised after Mistral 5 Flash review)

#### 1. Pre-plan probes (`<scratch>/probe-5-5-reg.log` and `probe-5-5-k3d.log`)

- **Registry auth, fixture push & blob tamper (`probe-5-5-reg.log`):** built static Linux helper `scratch\k3d-5-5-tools\k3d55tools` (`golang.org/x/crypto@v0.58.0` bcrypt + `oras.land/oras-go/v2@v2.7.1`) and probed `registry:3.1.4@sha256:5899cc96578f6bebce9d7cf8a910ced5f15b42ca5914544d2552ba8e89cfb92a` (`9615db73ee64`) on `--network=host`: `bcrypt_prefix=$2a$ len=60`, `v2_unauth=401`, `v2_bad=401`, `v2_auth=200`; pushed `oci-index` (`sha256:ca5e58a0...`), `oras-custom` (`sha256:3e2bb67a...`), `oras-generic` (`sha256:2032c8ac...`), and `tamper` (`sha256:79a3cc1a...`, equal-length `256`-byte `good`/`evil` `.tar.gz`); verified `/var/lib/registry/docker/registry/v2/blobs/sha256/<xx>/<hex>/data` exists (`blob_exists=yes`), overwritten bytes match `evil-layer.tar.gz` (`after_eq_evil=yes`), and `Docker-Content-Digest` continues returning the requested digest (`sha256:434adb79...`). (Note: `k3d55tools` was subsequently rebuilt after adding `/old` → `env.ASSETS.fetch('/old.txt')` for the negative whiteout assertion in Step 09; `oci-index` digest will be read from Step 05 stdout.)
- **Images & k3d kubeconfig (`probe-5-5-k3d.log`):** built all 4 images from `Containerfile` (`ghcr.io/av-elier/kworkerd-manager:block5`, `ghcr.io/av-elier/kworkerd-stager:block5`, `localhost/kcelld-local/stager-mismatch:block5` exiting `20`, `localhost/kcelld-local/stager-unversioned:block5` exiting `2` on unknown `--contract=2`); created `kcelld-probe55` (`--no-lb --kubeconfig-update-default=false --kubeconfig-switch-context=false`), ran `kubectl --kubeconfig="$KC" get nodes -o wide` (`k3d-kcelld-probe55-server-0 Ready v1.35.5+k3s1 containerd://2.2.3-k3s1`), and deleted the probe cluster cleanly.
- **Note on `podman` networking:** `podman run -p` with `NETAVARK_FW=iptables` stalled inbound connections in `probe-5-5-reg.sh`, whereas `--network=host` worked immediately; k3d uses `k3d kubeconfig get` rewritten to `server-0`'s podman network IP (proven in Run 4 and `probe-5-5-k3d.log`) and `kubectl port-forward` for host access to `svc/rustfs`, `svc/registry`, and Worker Services.

#### 2. Carried open items check

- **Closed by this run:** Block 4's real `cmd/stager` staging and live `workerd` serving HTTP `:80` (`examples/worker-inline.yaml`, M2 exit with 5.2); Step 5.3's live `Containerfile` contract-skew check (`20` and `2`, old `ReplicaSet` serving under `maxUnavailable: 0`); Step 5.4's live k3d pulls (`oci-index` with attestation + 2-layer whiteouts + `wrangler.jsonc` + `assets.directory` + `subPath`, both ORAS media types, bcrypt `pullSecretRefs` with kubelet `..data/` layout, and live `DigestMismatch` exit `21`); and optionally Block 8.2's live `ImagePullBackOff` on a `Worker` pod.
- **Still open after Step 5.5 (not exercised here):** `6.2` (`secrets_store_secrets` `<NAME>` vs `WORKERD_SECRET_<NAME>`), `6.3` (`otlpHeadersSecretRef`/`pullSecretRefs` `ReferenceNotFound`, `stagerImage` in `status.reconciledRevision`, HMAC-key-loss one-rollout test), `8.1` (enforcing CNI, `:7000` negative tests & kubelet `:7000/ready` probe, manager API-server `NetworkPolicy` traffic, `OwnerReferencesPermissionEnforcement`), `8.2` (real `release-oci-bundle.yml` GHCR image, 20s silent-store latency bound, `gs://`/custom CA/OTEL on live `workerd`), `9.3` (HMAC runbook), the user (remote CI, `go test -race`, Linux `make` targets and `+x` mode on `hack/*.sh`), and none (`status.lastProbedAt`).

#### 3. Run layout, hygiene & steps (`scratch\k3d-5-5-run1\`)

- **Cluster:** `kcelld-block5`, k3s `v1.35.5-k3s1` (`--no-lb --kubeconfig-update-default=false --kubeconfig-switch-context=false`), never touching host kubeconfigs or `avelier-k3s`. Note: k3d's default flannel does not enforce `NetworkPolicy`, and managed Worker `NetworkPolicy` is ingress-only; egress policy and enforcement remain in Block 8.1.
- **Secrets hygiene:** `S3_SECRET` and `REG_PASS` generated at runtime via `python3 -c 'import secrets; print(secrets.token_hex(12))'` (zero hardcoded plaintext secrets). `reg-pull` `dockerconfigjson` Secret is created from a temporary `0600` file (removed immediately after creation), never putting `REG_PASS` on a command line.
- **Parsing hygiene:** `python3` + `kubectl ... -o json` for all assertions (no nested shell-escaped `jsonpath` quotes); `set -o pipefail` on logs; numbered run directory `scratch\k3d-5-5-run1\` (never overwrite failed runs). Init-container exit-code checks inspect **both** `state.terminated.exitCode` and `lastState.terminated.exitCode` (handling kubelet restarts / `CrashLoopBackOff`).
- **Step table:**
  1. **`01-gate`:** `bash -n` on runner; clean worktree (`git_status_lines=0`); WSL free RAM >= 2048 MiB; ports `19000`/`15000`/`18080` free; `k3d cluster list` has 0 clusters named `kcelld-block5`; record WSL root, WSL user, **and** Windows kubeconfig SHA-256 + `avelier-k3s` context (passed via env vars and **re-verified** in Step 13!); start scoped `/run/podman/podman.sock` if absent (`NETAVARK_FW=iptables`).
  2. **`02-images`:** tag/reuse `manager:block5`, `stager:block5`, `stager-mismatch:block5`, `stager-unversioned:block5`, `rustfs:block5` (`4e6d414b92e6`), `registry:block5` (`9615db73ee64`), and `workerd:latest` (`4e066acbb49c`).
  3. **`03-cluster-crds-load`:** create `kcelld-block5`, rewrite generated kubeconfig to `server-0` IP, wait `Ready`, validate & server-side apply `config/crd`, load all 7 images, resolve & pin exact containerd `RepoDigests` via `ctr -n k8s.io images ls` + `tag` (`digests.txt`, exact mechanism proven in Step 4.5 Run 4).
  4. **`04-emulators-and-manager`:** deploy `rustfs` (`kcelld-emulator`, `emptyDir`, create bucket via port-forward `19000:9000` + `s3tool.py`) and `registry:3.1.4` (`kcelld-emulator`, running as root with writable `emptyDir` at `/var/lib/registry`, no `runAsNonRoot`/`readOnlyRootFilesystem`, env `REGISTRY_AUTH=htpasswd`, `REGISTRY_AUTH_HTPASSWD_REALM=kcelld`, `REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd`, bcrypt htpasswd Secret `registry-htpasswd` generated via `k3d55tools bcrypt`, port `5000`); render kustomize overlay with `--allow-http-bucket-endpoints`, `--allow-http-registry`, `--store-probe-interval=10s`, pinned `WORKERD_IMAGE`/`STAGER_IMAGE`, validate rendered YAML via Python/PyYAML before applying, wait `Available` + Lease holder, confirm startup log contains `WARN` mentioning `--allow-http-registry` and plain HTTP forced.
  5. **`05-push-fixtures`:** port-forward `svc/registry` `15000:5000`, run `k3d55tools push 127.0.0.1:15000 kcelldreg "$REG_PASS"`, record all 5 digests + save `evil-layer.tar.gz`; pre-check `kubectl exec -n kcelld-emulator "$reg_pod" -- sh -c 'test -w /var/lib/registry/docker/registry/v2/blobs'`; then overwrite the tamper layer blob inside the `registry` pod via `kubectl exec -i -n kcelld-emulator "$reg_pod" -- sh -c "cat > /var/lib/registry/docker/registry/v2/blobs/sha256/<xx>/<hex>/data" < evil-layer.tar.gz` (verified by SHA-256 check via `kubectl exec`).
  6. **`06-rbac-and-store`:** `kubectl auth can-i` confirming controller has zero `get` on `secrets` in `tenants` (even with `pullSecretRefs`), zero `delete` on `deployments`/`services`/`pods`, and expected grants; create `kcelld-rustfs` Secret (`kworkerd-system`), `ClusterStore/rustfs` (substituting `examples/clusterstore-s3.yaml`, which carries a real R2 `ACCOUNT_ID` placeholder; wait `Ready=True`), namespace `tenants` (`kworkerd.io/enabled: "true"`, `pod-security.kubernetes.io/{enforce,audit,warn}=restricted`), and `kubernetes.io/dockerconfigjson` Secret `reg-pull` in `tenants` created from a temporary `0600` file (deleted immediately after creation).
  7. **`07-inline-happy-m2`:** rewrite only `metadata.namespace` of `examples/worker-inline.yaml` from `default` to `tenants` via Python (keeping `spec` verbatim, 2 default replicas) and apply; wait `Ready=True` and `FleetAvailable=True`; assert **every** managed object for `hello` exists (`cm/hello-source`, `secret/hello-cluster-key`, `secret/hello-store-creds`, `deploy/hello`, `svc/hello`, `netpol/hello-cluster`, `pdb/hello`); confirm `stage` exited `0`, `EnableServiceLinks: false`, zero `stage-tmp` volume, zero `store-ca`/`store-creds`/`cluster-key` on `stage`; port-forward `svc/hello` `18080:80` and verify `curl http://127.0.0.1:18080/hi` returns `hello from kworkerd: /hi`.
  8. **`08-inline-inputs-errors`:** create 3 Workers (`w-bad-json` invalid `wranglerJson` -> `InputsReady=False/WranglerJsonInvalid`, `stage` exit `10`; `w-bad-var` `wranglerJson: '{"main":"index.js","no_bundle":true,"compatibility_date":"2026-12-17","vars":{"123bad":"x"}}'` (bypasses CRD CEL on `spec.env.vars` so the stager checks it!) -> `InputsReady=False/BindingNameConflict`, `stage` exit `11`; `w-too-big` `appDirSizeLimit: "64"` -> `InputsReady=False/BundleTooLarge`, `stage` exit `12`), each also verifying `FleetAvailable=False/StagingFailed` and `Ready=False/<reason>` (reading both `state.terminated` and `lastState.terminated`). Delete all 3 afterwards to keep memory lean.
  9. **`09-oci-and-oras-live`:** create 3 OCI Workers (`w-oci-idx` referencing `registry.kcelld-emulator.svc.cluster.local:5000/kcelld/oci-index@<digest>` with `subPath: "bundle"` and `pullSecretRefs: [reg-pull]`; `w-oras-cust` referencing `oras-custom@<digest>`; `w-oras-gen` referencing `oras-generic@<digest>`, all `replicas: 1` for fast turnaround); confirm `stage-tmp` mounted only on `stage`, zero `store-ca`/`store-creds`/`cluster-key` on `stage`, `EnableServiceLinks: false`, `Ready=True`; port-forward each Service `:80` and verify `w-oci-idx` serves `oci-index-ok` on `/`, `asset-ok` on `/asset`, **and HTTP `404` on `/old`** (negative assertion proving `.wh..wh..opq` deleted layer 1's `public/old.txt` alongside attestation skip, `wrangler.jsonc`, `assets.directory`, `subPath`, and kubelet `..data/` `pullSecretRefs`), `w-oras-cust` serves `oras-custom-ok`, and `w-oras-gen` serves `oras-generic-ok`.
  10. **`10-digest-mismatch`:** create `w-tamper` (`replicas: 1`) referencing `registry.kcelld-emulator.svc.cluster.local:5000/kcelld/tamper@<TAMPER_MANIFEST_DIGEST>` with `pullSecretRefs: [reg-pull]`; wait `stage` exit `21` (`state.terminated` or `lastState.terminated`), `FleetAvailable=False/DigestMismatch`, `Ready=False/DigestMismatch`, and `InputsReady` condition absent; verify `Deployment` has `0` available replicas. Delete `w-tamper` and the 3 passing OCI Workers afterwards (keeping `hello` running for Step 11).
  11. **`11-contract-skew-and-pullback`:**
      - Update `deployment/kworkerd-controller` `STAGER_IMAGE` via strategic-merge `kubectl patch --type=strategic` (bypasses SSA field-manager conflicts) to `stager-mismatch@<digest>` (exits `20`); save previous manager pod logs before patching, wait for new manager pod `Ready` and `Lease` `holderIdentity` matching the new pod; verify `hello` rolls a new `ReplicaSet` automatically (`computeReconciledDigest` covers `opts.StagerImage`) with `stage` exit `20`, `FleetAvailable=False/StagerContractMismatch`, `Ready=False/StagerContractMismatch`, `InputsReady` absent, **and** `svc/hello:80` still returns `hello from kworkerd: /hi` (`maxUnavailable: 0`).
      - Save manager pod logs, strategic-merge patch `STAGER_IMAGE` to `stager-unversioned@<digest>` (exits `2`); wait for new manager pod `Ready` + `Lease`; verify `stage` exit `2`, `FleetAvailable=False/StagingFailed`, `InputsReady` absent, **and** `svc/hello:80` still returns `hello from kworkerd: /hi`.
      - Optional cheap Block 8.2 check: save manager pod logs, strategic-merge patch `STAGER_IMAGE` to `localhost/kcelld-local/missing@sha256:0000...`, wait for new manager pod `Ready` + `Lease`, and create `w-pullback` (`replicas: 1`); verify `FleetAvailable=False/ImagePullBackOff` (recording exact kubelet `waiting.reason` and message); delete `w-pullback`, save manager pod logs, and strategic-merge restore `STAGER_IMAGE` to `stager:block5` digest, waiting for manager pod `Ready` + `Lease` before Step 12.
  12. **`12-pss-logs-gc`:** verify `0` `violates PodSecurity` events in `tenants`; dump final manager pod logs and scan logs of **every** manager pod captured across all restarts for `ERROR`, `Forbidden`/`forbidden`, and exact secret needles (`S3_SECRET`, `REG_PASS`, `HMAC_KEY` base64+hex, `hello-cluster-key`); delete all remaining `Worker`s and `ClusterStore/rustfs`, verify GC completes.
  13. **`13-cleanup`:** delete `kcelld-block5`, remove temporary tags/files/socket (keeping cached base images), verify WSL root + WSL user kubeconfig SHAs unchanged, **AND** Windows wrapper script compares pre-/post-run Windows kubeconfig SHA-256 and `kubectl config current-context` (`avelier-k3s`), printing `win_kubeconfig: unchanged` / `win_context: unchanged`.

- **Failure rule:** stop after `FATAL` (still run `13-cleanup`); isolate-probe any script bug before retrying in a new numbered dir `k3d-5-5-run2\` (never overwrite `run1\`). Cap: two whole-cluster runs on one plan revision.

### Plan review

Pinned to `49cae88`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| k3d test plan (Mistral 5 Flash) | `sound with changes` (1 blocker, 2 majors, 4 minors, 3 nits — triggers focused second review) | Step 5.5 k3d plan review (Mistral 5 Flash) |

All 10 findings resolved above (`w-bad-var` moved into `wranglerJson`; `/old` negative `404` assertion added to `oci-index` and `k3d55tools`; `registry` pod root/writable `emptyDir`/auth env vars + `test -w` pre-check specified; manager pod `Ready`+`Lease` wait + restore `stager:block5` before Step 12; `ClusterStore/rustfs` substitution + all 7 `hello` managed objects asserted; Python namespace rewrite on `examples/worker-inline.yaml`; `kubectl patch --type=strategic`; flannel non-enforcement sentence; `state`/`lastState` exit-code check; `reg-pull` Secret via `0600` temp file; redundant inline-comment patch dropped in Step 11).

Focused second plan review (pinned to `93503a7`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| k3d test plan, 2nd pass (Mistral 5 Flash) | `sound with changes` (all 10 prior findings resolved; 1 minor: dropped `"ClusterStore prefix check"` parenthetical) | Step 5.5 k3d plan focused 2nd review (Mistral 5 Flash) |

Finding #11 handled in the runner script (`step_07_inline_happy_m2` asserts `WORKERD_CLUSTER_BUCKET` is non-empty and has no trailing `/`: `bucket=s3://kcelld-block5/kcelld/tenants/hello`).

### Execution & results

Run history at `93503a7165dbbfdfb7aa616864848a2057226fa4` (numbered directories under `<scratch>/`, none overwritten):
- **`k3d-5-5-run1\`:** all non-curl assertions passed (`hello from kworkerd: /hi`, exits `10`/`11`/`12`, all 3 OCI/ORAS Workers `Ready=True`, `oci_root=200:oci-index-ok`, exit `21` `DigestMismatch`, exit `20` `StagerContractMismatch`, `pss_violations=0`, `0` errors/forbidden/leaks, all 3 kubeconfigs + `avelier-k3s` unchanged); a bash bug in `curl_svc` (`|| echo 000` doubled Fedora curl's `000` into `000000`, exiting the retry loop before `kubectl port-forward` opened on reused port `18080`) caused `step-09-oci-and-oras-live` and `step-11-contract-skew-and-pullback` to record `FAILURES` in `summary.txt`.
- **`k3d-5-5-run2\`:** fixed `curl_svc` (`|| true` + distinct ports `18081..18087`); failed in Step 02 (`exit=1`, `FATAL: localhost/kcelld-local/stager-mismatch:block5 missing` — Run 1 cleanup had removed the skew images); no cluster created.
- **`k3d-5-5-run3\`:** added rebuild of both skew images in Step 02; interrupted in Step 03 by a ~20-hour host sleep (cancelled and cleaned up).
- **`k3d-5-5-run4\`:** **green** (`run_exit=0`, `no failed wait, no unexpected count, no failed gate, nothing CHANGED`). Process disclosure: 4 invocations total on `93503a7` (cap is 2; Run 2 failed before cluster creation and Run 3 stopped on host sleep).

Run 4 results (`<scratch>/k3d-5-5-run4\`):

| Step | Transcript | Key output |
| :--- | :--- | :--- |
| `01-gate` | `step-01-gate.txt` | `head=93503a7...`, `git_status_lines=0`, `wsl_free_mib=14897`, ports `19000`/`15000`/`18080` free, `existing_clusters_named_kcelld-block5=0`, `gate: ok` |
| `02-images` | `step-02-images.txt` | built `kworkerd-manager:block5` (`684ed0e40af5`), `kworkerd-stager:block5` (`bc78c95ed26e`), `stager-mismatch:block5` (`2eec28c78eb5`), `stager-unversioned:block5` (`1418e68c8efd`); reused `rustfs` (`4e6d414b92e6`), `registry` (`9615db73ee64`), `workerd` (`4e066acbb49c`) |
| `03-cluster-crds-load` | `step-03-cluster-crds-load.txt` | `k3d-kcelld-block5-server-0 Ready v1.35.5+k3s1 containerd://2.2.3-k3s1`; `crd_docs= 2` server-side applied & `Established`; 7 images imported & pinned by containerd digest (`manager@sha256:76fb69e0...`, `stager@sha256:57df9890...`, `mismatch@sha256:dcfb010c...`, `unversioned@sha256:024be744...`, `rustfs@sha256:9075812f...`, `registry@sha256:f4fc6fad...`, `workerd@sha256:b4aabd0e...`) |
| `04-emulators-and-manager` | `step-04-emulators-and-manager.txt` | `rustfs` + `registry` (image ID `9615db73ee64`, probed as `registry:3.1.4`) `Available`, bucket created (`putbucket succeeded on attempt 1`), `rendered_docs= 11` server-side applied, Lease acquired (`kworkerd-controller-64c66c744-p6b7c`), `WARN`: `"--allow-http-registry is set: plain http is forced for all OCI registry pulls..."`, `hmac_immutable=True bytes=32` |
| `05-push-fixtures` | `step-05-push-fixtures.txt` | `push succeeded on attempt 1`; `OCI_INDEX_DIGEST=sha256:a4726852...`, `ORAS_CUSTOM_DIGEST=sha256:3e2bb67a...`, `ORAS_GENERIC_DIGEST=sha256:2032c8ac...`, `TAMPER_MANIFEST_DIGEST=sha256:79a3cc1a...`, `TAMPER_LAYER_DIGEST=sha256:434adb79...` (`256`/`256` bytes); `blob_dir_writable=yes`, `tamper_blob_overwritten=yes` |
| `06-rbac-and-store` | `step-06-rbac-and-store.txt` | `get`/`list secrets`, `delete deployments`/`services`/`pods` in `tenants` all `no`; `create`/`patch deployments`, `get pods`/`replicasets` all `yes`; `ClusterStore/rustfs Ready=True`; `tenants` labeled `restricted`; `reg-pull` created from `0600` temp file (`store_and_pull_secret=ok`) |
| `07-inline-happy-m2` | `step-07-inline-happy-m2.txt` | `examples/worker-inline.yaml` (namespace → `tenants`, spec semantically preserved via PyYAML round-trip; comments stripped, formatting normalized): all 7 managed objects present, `Ready=True`, `FleetAvailable=True`, `hello_ck_len=64`, `enableServiceLinks=False`, `stage_mounts=['app', 'source']`, `bucket=s3://kcelld-block5/kcelld/tenants/hello` (no trailing `/`), `hello_stage_exit=0`, **`hello_http=200 body='hello from kworkerd: /hi'`** (**closes M2** with 5.2 and Block 4 HTTP `:80`) |
| `08-inline-inputs-errors` | `step-08-inline-inputs-errors.txt` | `w-bad-json` (`10`/`WranglerJsonInvalid`), `w-bad-var` (`11`/`BindingNameConflict`), `w-too-big` (`12`/`BundleTooLarge`), each also `FleetAvailable=False/StagingFailed` and `Ready=False/<reason>`; deleted cleanly |
| `09-oci-and-oras-live` | `step-09-oci-and-oras-live.txt` | `w-oci-idx`, `w-oras-cust`, `w-oras-gen` all `Ready=True`, `stage_mounts=['app', 'pull-secret-0', 'stage-tmp']` (`enableServiceLinks=False` asserted silently in runner, not echoed to transcript); `oci_root=200:oci-index-ok oci_asset=200:asset-ok oci_old=404 oras_cust=200:oras-custom-ok oras_gen=200:oras-generic-ok` |
| `10-digest-mismatch` | `step-10-digest-mismatch.txt` | `w-tamper` `DigestMismatch (exit 21)`, `Ready=False/DigestMismatch`, `InputsReady` absent, `w_tamper_available_replicas=0`; OCI Workers deleted cleanly |
| `11-contract-skew-and-pullback` | `step-11-contract-skew-and-pullback.txt` | `mismatch`: `hello StagerContractMismatch (exit 20)`, `skew20_hello_http=200 body='hello from kworkerd: /skew20'`; `unversioned`: `hello StagingFailed (exit 2)`, `skew2_hello_http=200 body='hello from kworkerd: /skew2'`; `missing`: `w-pullback` `FleetAvailable=False/ImagePullBackOff` (`waiting: ErrImagePull`); restored `stager:block5` and acquired Lease |
| `12-pss-logs-gc` | `step-12-pss-logs-gc.txt` | `pss_violations=0`; all **5** manager pod logs (`manager-1-pre-mismatch.log` .. `manager-5-final.log`, 28 lines each): `error_lines=0 forbidden_lines=0 secret_leaks=0`; `hello GC complete`, `ClusterStore rustfs deleted`, `gc=ok` |
| `13-cleanup` | `step-13-cleanup.txt`, `win-verify.txt` | `kcelld-block5` deleted, 6 temporary tags/images removed, `wsl_root_kubeconfig: unchanged`, `wsl_user_kubeconfig: unchanged`, `win_kubeconfig: unchanged` (`934DDDAD...`), `win_context: unchanged (avelier-k3s)`, `git_status_lines=0` |

Note on `step-11`: `w-pullback`'s live kubelet waiting reason was `ErrImagePull` (not `ImagePullBackOff` backoff yet), which `classifyPodFailure` maps to `FleetAvailable=False/ImagePullBackOff`; full `ImagePullBackOff` backoff remains in Block 8.2. Note also `step-09` uses an `oras-go/v2`-pushed multi-arch index with `attestation-manifest`, not a GitHub Actions `release-oci-bundle.yml` GHCR image (also Block 8.2).

### Results review

Pinned to `59040de`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| k3d results (Mistral 5 Flash) | `confirmed with corrections` (0 blockers, 1 major, 4 minors) | Step 5.5 k3d results review (Mistral 5 Flash) |

All 5 corrections applied above (Run 2 marked failed in Step 02, Run 1 `summary.txt` `FAILURES` noted accurately, Step 07 PyYAML round-trip wording, Step 09 `enableServiceLinks=False` silent-assertion note, Step 04 `registry` image ID `9615db73ee64` probed as `3.1.4`).

Step 5.5 commits: `49cae88` (plan), `93503a7` (revised plan), `59040de` (results), `e53e252` (results-review corrections).

## Block 5 close-out

### Project-manager review

Pinned to `e53e252`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Project manager (Gemini 4 Neon) | `closed with conditions` (0 blockers, 4 doc/record majors, 2 doc minors, 1 historical record note, 1 carried low) | Block 5 PM review (Gemini 4 Neon) |

All close-out conditions applied in the close-out commit on top of `e53e252` (synced `docs/roadmap.md`, `docs/walkthrough/README.md`, `README.md`, `docs/api-reference.md` §7 `InvalidResources`, Step 5.1/5.2/5.5 commit lines & fix-mutation log paths, and this close-out section).

### Acceptance summary

- **Roadmap `5.1`–`5.4`:** all four rows complete locally and on k3d (`1.28.3` & `1.35.0` envtest matrix, Linux offline symlink tests/mutations, Windows mutations, zero RBAC expansion in `config/rbac/role.yaml`, zero CRD expansion in `api/kworkerd.io/v1alpha1/`, and Step 5.5 Run 4 green).
- **Milestone M2:** closed locally and on k3d (`examples/worker-inline.yaml` serves `hello from kworkerd: /hi` through `svc/hello:80` against RustFS with all 7 managed objects present, `pss_violations=0`, `0` errors/forbidden/leaks; kind with enforcing CNI in `8.1`).
- **Milestone M3:** partially complete (`5.3` and `5.4` done locally and on k3d; Block 6 overlays/secrets/rollouts pending; kind e2e in `8.2`).

### Commits of Block 5

| Commit | Summary |
| :--- | :--- |
| `573e422` | Block 5 entry audit: carry open items of Blocks 1-4, correct the Block 5 plan |
| `5431373` | Block 5: record entry decisions (registry CA, --contract, D11=1.28) |
| `e098c4b` | Plan Step 5.1: stager skeleton, exit-code contract, inline mode, and InputsReady |
| `e51dfb9` | Step 5.1: revise plan after three plan reviews (e098c4b) |
| `3537082` | Step 5.1: stager skeleton, exit-code contract, inline mode, and InputsReady |
| `9a3e89e` | Step 5.1: close Helium implementation review findings (3537082) |
| `d1b8635` | Plan Step 5.2: wrangler.jsonc validation, allowed keys, paths, and vars names |
| `49222dd` | Step 5.2: revise plan after three plan reviews (d1b8635) |
| `de6dfe2` | Step 5.2: close remaining cloud-native review items (49222dd) |
| `8b9f42f` | Step 5.2: wrangler.jsonc validation, allowed keys, path checks, vars names |
| `9d908e1` | Step 5.2: close Helium implementation review findings (8b9f42f) |
| `be8f527` | Plan Step 5.3: stager contract version --contract=<n> |
| `39a1cf4` | Step 5.3: stager contract version --contract=<n> |
| `f33d507` | Step 5.3: close Helium implementation review findings (39a1cf4) |
| `b9208db` | Plan Step 5.4: OCI and ORAS pull (roadmap 5.3) |
| `89e5593` | Step 5.4: revise plan after three plan reviews (b9208db) |
| `be2e8b3` | Step 5.4: close second plan review findings (89e5593) |
| `3b8707c` | Step 5.4: OCI and ORAS pull with verify-before-extract and auth isolation |
| `b82ed17` | Step 5.4: close Helium implementation review findings (3b8707c) |
| `49cae88` | Plan Step 5.5: k3d verification run for Block 5 |
| `93503a7` | Step 5.5: revise k3d plan after Mistral 5 Flash review (49cae88) |
| `59040de` | Step 5.5: record k3d verification results (run 4 green at 93503a7) |
| `e53e252` | Step 5.5: apply Mistral 5 Flash results-review corrections (59040de) |
| `1dfa83b` | Close Block 5: apply PM review conditions, sync docs, adopt Block 6 tweaks |

### Closed in Block 5

- **D11 minimum Kubernetes version (`1.28`) & `1.25.0` CEL flake** (Block 1) — closed at Block 5 entry (`5431373`; matrix now `["1.28.3", "1.35.0"]`).
- **Real staging (`cmd/stager`) and live `workerd` serving HTTP `:80`** (Block 4 R1 / Step 4.5) — closed locally and on k3d in Step 5.5 Run 4 (`step-07-inline-happy-m2.txt`; kind CI e2e remains `8.1`).

### Open items carried into Block 6

| Item | Origin | Owner | Notes |
| :--- | :--- | :--- | :--- |
| `vars` overlay merge (`configMapRefs`, `spec.env.vars`, `secretRefs`), `prefix`/`keys[].as` names, and within-precedence duplicates (`BindingNameConflict`) | Block 5 entry audit (moved from 5.2) | `6.1` | — |
| R1 `secrets_store_secrets` env-var mismatch (`workerd serve --help` says `<NAME>` vs docs `WORKERD_SECRET_<NAME>`) | Block 4 (R1 spike) | `6.2` | Re-probe empirically against pinned `workerd` |
| Missing-object `ReferenceNotFound` checks (`otlpHeadersSecretRef`, `pullSecretRefs`, `configMapRefs`, `secretRefs`, `secretsStoreRefs`, `serviceAccountName`) & `stagerImage` visibility decision in `status.reconciledRevision` | Block 4 (Step 4.4), Block 5 (Step 5.4) | `6.3` (and Block 6 decision on `stagerImage`) | Missing `pullSecretRefs` currently stays `ContainerCreating` |
| One rollout of every `Worker` after loss of `kworkerd-hmac-key` (test) and its operations runbook | Block 2 (Step 2.1; restored in Block 5 entry audit) | `6.3` (test), `9.3` (runbook) | Mechanism exists since 4.4 |
| `purge` subcommand reusing `checkContractFlag` (D6) and `purge` contract tests | Block 5 (Step 5.3) | `7.2` | — |
| `NetworkPolicy` enforcement (k3d flannel is non-enforcing; managed policy is ingress-only), `:7000` negative tests, kubelet `:7000/ready` probe, manager API-server `NetworkPolicy` traffic, `OwnerReferencesPermissionEnforcement`, and kind CI inline happy path | Blocks 2–4, Step 5.5 | `8.1` (or user earlier on enforcing cluster) | — |
| Full kubelet `ImagePullBackOff` backoff (Step 5.5 observed live `ErrImagePull` mapped to `FleetAvailable=False/ImagePullBackOff`, not full backoff), real GitHub Actions `release-oci-bundle.yml` GHCR image (Step 5.5 used local `oras-go/v2`-pushed index), 20s silent-store latency bound, and `gs://`/custom CA/OTEL on live `workerd` | Blocks 3–4, Block 5 (Step 5.5) | `8.2` (real GCS needs cloud account) | — |
| *New (Block 5.4):* `index.docker.io/...` reference host normalization (`oras-go/v2` `ref.Host()` leaves `index.docker.io` un-normalized so `originGuardTransport` rejects `auth.docker.io` Bearer realm; `docker.io` and `registry-1.docker.io` work) | Block 5 (Step 5.4, Helium nit) | `6.1` or `8.2` cleanup (small stager polish) | Fails closed; zero security impact |
| *New (Block 5.4):* Pre-existing CRD `spec.source.oci.reference` uppercase regex (`^[a-zA-Z0-9]`) | Block 5 (Step 5.4, Flash note) | Future API cleanup (Block 8/9) | Deferred to keep Block 5 zero-CRD-change |
| Remote CI run, `go test -race` (no C compiler on host), and Linux `make` targets + `+x` mode of `hack/*.sh` | Blocks 1–4 | the user (with remote CI) | Image build on Linux closed via `podman build -f Containerfile` |
| `status.lastProbedAt` remains unwritten in `v1alpha1` | Block 3 (Step 3.2) | none (design decision) | Documented in `api-reference.md` §2 |

**Historical process notes (git history left untouched):** four docs/plan-revision commits (`89e5593`, `be2e8b3`, `93503a7`, `e53e252`) put the reviewed SHA only in the subject line and omitted the `Reviewed commit:` body trailer; `3b8707c` ran scoped package tests + `lint.sh` after post-mutation test edits rather than rerunning the full `1.28.3`/`1.35.0` suite (re-verified in full by `b82ed17`); Step 5.5 took 4 invocations on `93503a7` (cap is 2; Run 1 hit a `curl_svc` `000000` bash bug, Run 2 failed in Step 02 because Run 1's cleanup had removed the skew images, Run 3 was interrupted by a ~20-hour host sleep, and Run 4 passed green); `README.md` `## Demo` still describes Block 2 output until `hack/demo.sh` is updated in `9.3`.

**Process corrections adopted for Block 6** (recorded in `docs/walkthrough/README.md`): require `Reviewed commit: <sha>` on *all* review-response commits (including plan revisions and k3d results corrections), not only code fix commits; echo every silent runner assertion to its step transcript, isolate-probe `curl`/port-forward helpers before Run 1, and make Step 02 rebuild ephemeral test images unconditionally when absent; run a 3-line step-closing checklist (`Step X.Y commits:`, full scratch paths for fix-mutation logs, and `docs/api-reference.md` §7 check for any new controller validation guard); and always rerun the full `1.28.3` + `1.35.0` `./hack/test.sh` matrix on the exact tree of an implementation commit after any post-mutation test tightening.
