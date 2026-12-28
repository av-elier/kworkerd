# Block 11 & R10 Slice — Day-2 Reliability, Crash Visibility & Compatibility Dates (Revised)

> **Pre-squash SHA note:** Individual Block 11 commit SHAs cited below (`158cb51`, `28505b8`, `169807e`, `672c35e`, `0f0b0d7`, `fbb7031`, `5844bbd`, `9ea0567`, `1a4da52`, `597e60d`, `5dc6fca`) are historical pre-squash IDs. Their verified tree is squashed onto `main` as `1585dfa` on top of `v0.1.0` (`73f193f`).

Revised plan covering the four prioritized pre-pilot items on `main` (original base `e48f1d5`, plan v1 `d7d93d6`):
1. **11.1 (`P0.1`)** — `workerd` container crash & OOM visibility (`WorkerdCrashLoop`, `ContainerOOMKilled`)
2. **R10 slice (from `12.2` / `P1.2`)** — Decouple `MaxCompatibilityDate` from the stager binary + safe closed-allowlist Wrangler key/field names in stager stderr
3. **11.2 (`P0.2`, `#17`, `#20`)** — First-bind pin/prefix persisted before children + fail-safe scale-to-zero on suspended `Degraded` Workers
4. **11.3 (`P0.6`)** — Non-destructive `PartialObjectMetadata` + atomic `Create`/UID+RV-preconditioned writes for `<name>-store-creds` and `<name>-store-ca` (`ForeignObject`)

*(Part A only)* Zero CRD schema changes and zero RBAC changes across all four items; `ContractVersion` stays `4` (zero new stager CLI flags). Part B (`11.4`–`11.6`) bumps `ContractVersion` to `5`.

---

## Plan v1 Review Dispositions (`d7d93d6`)

- **API design (Mistral 5 Flash):** `sound with changes` (0 blockers/high, 3 medium, 3 low, 3 info) — **all accepted**.
- **Work plan (Gemini 4 Neon):** `sound with changes` (1 critical, 4 high, 3 medium, 2 low) — **all accepted**.
- **Cloud-native & security (Mistral 5 Nano):** `not sound` (7 high, 1 medium) — **all accepted** (with the documented pre-existing `binding_envtest_test.go:600-655` default-store-deletion interleaving explicitly kept out of scope of `#20` / zero-CRD change; see Item 3).

---

## Pre-Plan Probe (`probe-11-workerd-dates-v2.log`)

Verified against upstream `cloudflare/workerd` latest release (`v1.20261223.1`, matching `config/release/workerd-image.txt`: `docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112`, `workerd 2026-12-23`, `v8 16.1.169.4`; note: log captures standalone `workerd serve`, cluster-mode exit `1` will also be exercised live by `TestE2EWorkerdCrashLoop` in `kind-e2e`):

- `2023-01-01`, `2024-04-02`, `2024-04-03`, `2026-12-23`, `2026-12-27`: `rc=124` (started listening on `http://localhost:8787`).
- `2026-12-31`, `2027-01-01`: `rc=1` — `Can't set compatibility date in the future: "...". Today's date (UTC) is "2026-12-27".`
- `2027-06-01`: `rc=1` — `This Worker requires compatibility date "2027-06-01", but the newest date supported by this server binary is "2027-01-06".`
- `2026-13-01`: `rc=1` — `Invalid compatibility date: 2026-13-01`
- `secrets_store_secrets` with `2024-04-02` and `2024-04-03`: `rc=124` (warns `env.S: S is not set; "s" is not found` and listens; keeping `MinCompatibilityDate = "2024-04-03"` preserves existing contract).
- Broken JS import (`import { missing } from "./does-not-exist.js"`): `rc=1` — `service p: Uncaught Error: Module not found: file:///bundle/does-not-exist.js`.

**Conclusion:** No `workerd` pin bump is required. `workerd 2026-12-23` already supports dates through `2027-01-06` and enforces both future-date and server-ceiling bounds with exit `1`.

---

## Item 1 — `11.1`: `workerd` Crash & OOM Detection (`P0.1`)

### Changes
- `internal/controller/conditions.go`:
  - Add `ReasonWorkerdCrashLoop = "WorkerdCrashLoop"` and `ReasonContainerOOMKilled = "ContainerOOMKilled"` to `const` and `reasons`.
- `internal/controller/rollout.go`:
  - Add `whitelistTerminatedReason(reason string) string` returning `"OOMKilled"` for `"OOMKilled"` and `""` otherwise.
  - Update `sanitizeContainerStatuses` (`rollout.go:61-79`):
    - Preserve `Ready: cs.Ready`.
    - Preserve sanitized `State.Running = &corev1.ContainerStateRunning{}` (zero timestamps/strings) when `cs.State.Running != nil`.
    - Preserve `Reason: whitelistTerminatedReason(...)` on both `State.Terminated` and `LastTerminationState.Terminated` (keeping all raw messages and non-whitelisted reasons stripped).
  - Update `statusesEqual` (`rollout.go:448-478`) to compare `Ready`, `State.Running != nil`, `terminatedReason(State)`, and `terminatedReason(LastTerminationState)` in addition to existing fields, so recovery to `Running && Ready: true` and `Reason -> "OOMKilled"` transitions always enqueue reconciles.
  - Rewrite `classifyPodFailure` to collect **candidates across all init and app containers without early-returning on `ImagePullBackOff`** (ranking per pod and across pods in `inspectPods` with sorted-name tie-breaking):
    - Keep `InitContainerStatuses` precedence ahead of app containers (`StagerContractMismatch`, `DigestMismatch`, mapped `InputsReady` `StagingFailed`, generic `StagingFailed`).
    - For `cs.Name == WorkerdContainerName`:
      - If `cs.Ready` or `(cs.State.Terminated != nil && cs.State.Terminated.ExitCode == 0)`: container is **healthy** — ignore `LastTerminationState` completely so recovered pods never stay stuck in `Degraded`.
      - **OOM rule (explicit `Reason == "OOMKilled"` only — `exit 137` alone is NOT proof of OOM, avoiding false positives on manual/node `SIGKILL`):**
        - Active `cs.State.Terminated != nil && cs.State.Terminated.Reason == "OOMKilled"` -> `ReasonContainerOOMKilled` (`Pod %s container %s was OOMKilled (exit %d)`).
        - `cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff"` and `cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason == "OOMKilled"` -> `ReasonContainerOOMKilled` (`Pod %s container %s was OOMKilled (exit %d, CrashLoopBackOff)`).
        - `cs.State.Terminated == nil && !cs.Ready && cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason == "OOMKilled"` -> `ReasonContainerOOMKilled` (`Pod %s container %s was OOMKilled (exit %d, restarting)`).
      - **Crash rule:**
        - `cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff"` -> `ReasonWorkerdCrashLoop` (include `LastTerminationState.Terminated.ExitCode` when non-zero; otherwise fixed `"Pod %s container %s is in CrashLoopBackOff"`).
        - `cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0` -> `ReasonWorkerdCrashLoop` (`Pod %s container %s exited with code %d`).
        - `cs.State.Terminated == nil && !cs.Ready && cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.ExitCode != 0` -> `ReasonWorkerdCrashLoop` (`Pod %s container %s failed previously (exit %d, restarting)`).
    - Image pull waiting (`ImagePullBackOff`, `ErrImagePull`, `InvalidImageName`) on any init or app container populates the lowest-tier `pullFail` candidate without short-circuiting higher-severity `workerd` failures (or init failures).
  - `inspectPods` tier precedence (sorted by pod name within each tier):
    1. `StagerContractMismatch` (exit 20; immediate return)
    2. `DigestMismatch` (exit 21)
    3. `StagingFailed` with mapped `inputsReason` (exits 10/11/12)
    4. Generic `StagingFailed`
    5. `ContainerOOMKilled`
    6. `WorkerdCrashLoop`
    7. `ImagePullBackOff`
  - `evaluateFleet`:
    - `desired == 0` -> `ScaledToZero` / `Suspended` (highest).
    - `StagerContractMismatch`, `DigestMismatch`, `ContainerOOMKilled`, `WorkerdCrashLoop` all beat `isRolloutStalled`.
    - `StagingFailed` and `ImagePullBackOff` intentionally remain below `isRolloutStalled` (unchanged existing contract; mapped staging exits surface via `InputsReady` -> `Ready`).
- `internal/controller/worker.go`:
  - In `InputsReady` switch (`worker.go:558-580`): when `pf.fleetReason == ReasonContainerOOMKilled || pf.fleetReason == ReasonWorkerdCrashLoop`:
    - If `stageSucceeded`, set `InputsReady=True` (`"all referenced objects exist and bundle staging succeeded"`). `deriveReady` yields `Ready=False/<WorkerdCrashLoop|ContainerOOMKilled>` and `status.phase=Degraded`.
    - If `!stageSucceeded`, set `removeInputs = true` (clear stale `InputsReady=False`).
- `docs/api-reference.md`:
  - §6: document `WorkerdCrashLoop`/`ContainerOOMKilled` on `FleetAvailable` and explicitly document the intentional `InputsReady` asymmetry (`workerd` crashes are unambiguously post-staging when `stageSucceeded`; `ImagePullBackOff` may occur on `initContainer/stage` itself or mask an unrun `stage`, so it clears `InputsReady`).
  - §7: add `WorkerdCrashLoop` and `ContainerOOMKilled` to the `Reason` column table (explicitly noting `exit 137` without `Reason: OOMKilled` is classified as `WorkerdCrashLoop` with exit `137`, not `ContainerOOMKilled`).
- Tests & e2e:
  - `internal/controller/rollout_test.go`: `sanitizeContainerStatuses` (`Ready`, `Running`, `OOMKilled` whitelist, non-whitelisted reason/canary stripped), `statusesEqual` (`Ready`, `Running`, `Terminated.Reason`), recovered healthy pod (`State.Running && Ready: true`) with stale `LastTerminationState{Reason: "OOMKilled", ExitCode: 137}` and `{ExitCode: 1}` returning empty failure, `Terminated{ExitCode: 0}` ignoring `LastTerminationState`, `ExitCode: 137` without `Reason: OOMKilled` classifying as `WorkerdCrashLoop` (not `ContainerOOMKilled`), `CrashLoopBackOff` with/without `LastTerminationState`, sidecar `ImagePullBackOff` before `workerd` crash/OOM not masking `workerd`, `inspectPods` full 7-tier ranking, `evaluateFleet` beating `isRolloutStalled`.
  - `internal/controller/rollout_envtest_test.go`: `WorkerdCrashLoop`, `ContainerOOMKilled`, recovery back to `Ready=True` on `Running && Ready: true` pod with stale `LastTerminationState`, and canary stripping.
  - `test/e2e/matrix_test.go`: add `TestE2EWorkerdCrashLoop` (isolated namespace + cleanup, deploys 1-replica inline Worker with `import { missing } from "./does-not-exist.js";`, waits up to 2m for `FleetAvailable=False/WorkerdCrashLoop`, `Ready=False/WorkerdCrashLoop`, `phase=Degraded`). Add `TestE2EWorkerdCrashLoop` to `PASS1_RE` in **both** `.github/workflows/ci.yml:251` and `hack/e2e.sh:30`.

### Mutations (`11.1`)
- Drop `cs.Ready` preservation in `sanitizeContainerStatuses` -> recovery envtest/unit fails.
- Drop `cs.Ready` guard in `classifyPodFailure` -> recovered pod test fails.
- Drop `Ready` / `State.Running` / `terminatedReason` comparisons in `statusesEqual` -> predicate test fails.
- Drop `OOMKilled` from `whitelistTerminatedReason` -> unit/envtest fails.
- Map bare `ExitCode == 137` (without `Reason == "OOMKilled"`) to `ContainerOOMKilled` -> SIGKILL-137 test fails.
- Drop `cs.Name == WorkerdContainerName` guard -> sidecar crash test fails.
- Early-return on `pullFail` before inspecting `workerd` container -> sidecar-first test fails.
- Move `isRolloutStalled` above `WorkerdCrashLoop`/`ContainerOOMKilled` -> unit test fails.
- Swap `WorkerdCrashLoop` ahead of `ContainerOOMKilled` in `inspectPods` -> unit test fails.
- Drop `stageSucceeded` branch for `WorkerdCrashLoop`/`ContainerOOMKilled` -> envtest fails.

---

## Item 2 — `R10` Slice: Decouple `MaxCompatibilityDate` + Closed-Allowlist Non-Secret Key/Field Names in Stderr

### Changes
- `internal/stagercontract/contract.go`:
  - Remove `MaxCompatibilityDate = "2026-12-31"` (keep `MinCompatibilityDate = "2024-04-03"` and `DefaultCompatibilityDate = "2026-12-17"`).
  - Document clearly that **stager acceptance is NOT runtime compatibility**: stager validates calendar date syntax and `>= MinCompatibilityDate` only (zero `time.Now()` call inside the stager); `--workerd-image` owns both the future-date check (`today UTC`) and binary ceiling (`2027-01-06` on `workerd 2026-12-23`), surfacing rejected dates as `WorkerdCrashLoop` via `11.1`.
- `internal/stager/inline.go`:
  - Update `validCompatibilityDate(s string) bool` (`inline.go:318-325`): check `compatDatePattern`, `time.Parse("2006-01-02", s)`, and `s >= stagercontract.MinCompatibilityDate` only. Update doc comment at `inline.go:54` (no longer says solely "fixed constant message" for known Wrangler keys).
- `internal/stager/wrangler.go`:
  - Update doc comment at `wrangler.go:66`.
  - Add a **closed allowlist of known public non-secret Wrangler/Cloudflare top-level keys** (`knownUnsupportedWranglerKeys`, e.g. `rules`, `limits`, `dev`, `placement`, `build`, `find_additional_modules`, `tsconfig`, `minify`, `env`, `define`, `ai`, `containers`, `services`, `worker_loaders`, `zone_id`, `secrets`, `hyperdrive`, `mtls_certificates`, `browser`, `vectorize`, `analytics_engine_datasets`, `dispatch_namespaces`, `send_email`, `images`, `pipelines`, `vpc_services`, `alias`, `base_dir`, `keep_vars`, `jsx_factory`, `jsx_fragment`, `legacy_env`, `node_compat`, `preserve_file_names`, `site`, `text_blobs`, `wasm_modules`, `data_blobs`, `tail_consumers`, `unsafe`, `version_metadata`, `cloudchamber`, `jurisdiction`, `compatibility_flag`, `main_module`, `workers_dev_domain`, `custom_domains`).
  - Collect all unsupported top-level keys that exist in `knownUnsupportedWranglerKeys`, sort lexicographically:
    - If that slice is non-empty, return `fmt.Sprintf("wrangler.json contains unsupported top-level key %q", known[0])`.
    - Otherwise (including `CANARY_BAD_KEY`, `AWS_SECRET_ACCESS_KEY`, or any unknown/secret-like name), return fixed `"wrangler.json contains unsupported top-level key"` (zero secret/canary leakage, upholding `docs/security.md:80`).
    - Deterministically handles mixed known+unknown keys (e.g. `["zzz_secret", "rules"]` always prints `"rules"`, never `"zzz_secret"`).
  - Leave `validateTriggers` (`wrangler.go:143`) with its fixed message (only `"crons"` is allowed under `triggers`, zero secret leak).
  - Add `fieldName string` parameter to `validateBundleRelPath(raw string, allowDotPrefix bool, fieldName string)`: when `fieldName != ""`, return `fmt.Sprintf("wrangler.json contains invalid relative path in %s", fieldName)`; when `fieldName == ""`, return `"wrangler.json contains invalid relative path"`. Never echo `raw`.
  - Update **all 6 production callers** (`wrangler.go:175` `"main"`, `wrangler.go:201` `"assets.directory"`, `wrangler.go:287` `"assets.directory"`, `oci.go:607` `"main"`, `extract.go:354` `""`, `oci.go:301` `""`) and **all 4 test callers** (`wrangler_test.go:135,140,147,152`).
  - Update `compatibility_date` error messages (`wrangler.go:109,121`) to `"wrangler.json compatibility_date is invalid or earlier than supported minimum"`.
- Docs:
  - Update `docs/api-reference.md` §7 (`WranglerJsonInvalid`), `docs/operations.md:55`, and `docs/production-readiness.md:20-21` to replace the hardcoded `2026-12-31` upper bound with the decoupled runtime-enforced explanation (noting `workerd 2026-12-23` enforces today UTC and ceiling `2027-01-06`).
- Tests:
  - `internal/stagercontract/contract_test.go`: remove `MaxCompatibilityDate` assertion; keep `MinCompatibilityDate <= DefaultCompatibilityDate`.
  - `internal/stager/inline_test.go`: replace `MaxCompatibilityDate` boundary test with `2027-01-01` (labeled clearly as **stager format acceptance, not runtime compatibility**); keep `2024-04-02` and `2026-13-01` rejection tests.
  - `internal/stager/wrangler_test.go`: move `2027-01-01` (`wrangler_test.go:201`) to accepted OCI dates (labeled format acceptance only); keep `CANARY_BAD_KEY` (`wrangler_test.go:14,47-59`) asserted as **not leaked**; add test for known unsupported key `"rules"` -> message contains `"rules"`, multi-bad-key determinism (`["services", "rules"]` always picks `"rules"`), mixed known+unknown (`["zzz_secret", "rules"]` prints `"rules"` and never `"zzz_secret"`), `AWS_SECRET_ACCESS_KEY` -> generic message with zero key echo, and `main`/`assets.directory` field-name assertions without echoing raw path.

### Mutations (`R10`)
- Re-add `s <= "2026-12-31"` -> `2027-01-01` stager format test fails.
- Drop `s >= MinCompatibilityDate` -> `2024-04-02` test fails.
- Drop `time.Parse("2006-01-02", s)` -> `2026-13-01` test fails.
- Echo raw `k` without `knownUnsupportedWranglerKeys` -> `CANARY_BAD_KEY` and `AWS_SECRET_ACCESS_KEY` tests fail.
- Omit `sort.Strings` on bad keys -> multi-bad-key determinism test fails (repeated iterations).
- Omit `fieldName` from `validateBundleRelPath` -> `main`/`assets.directory` field-name test fails.

---

## Item 3 — `11.2`: First-Bind Pin Persistence (`#20`) + Fail-Safe Scale-to-Zero (`#17`)

### Scope Note on `claim -> pin` Interleaving
`binding_envtest_test.go:600-655` explicitly tests the pre-existing `ClusterStore` release interleaving for a default-bound Worker without `storeRef` (where `ReferencesStore` does not track an unbound Worker until `status.storeName` is set). Closing *that* cross-controller race requires a `ClusterStore`/claim-annotation protocol change and is explicitly **out of scope** for this zero-CRD slice. Item `11.2`a specifically closes **`#20`**: **never creating any projection, `<name>-cluster-key`, `Deployment`, `Service`, `NetworkPolicy`, or `PDB` before `status.storeName` and `status.bucketPrefix` are persisted**, plus re-checking `deletionStarted` right before persisting the pin and re-checking store existence/termination immediately after persisting the pin before writing children.

### Changes
- `internal/controller/status.go`:
  - At `status.go:139-145`, also write back `StoreName` and `BucketPrefix` onto `object` when `object` is `*v1alpha1.Worker` so the in-memory `worker` stays consistent after `WriteStatus`.
- `internal/controller/worker.go`:
  - **(a) First-bind pin persistence (`#20`):**
    - Add `writeStatusWithCompleted(ctx, worker, conditions, storeName, prefix, completed bool, applyStatus ...func(StatusNext)) error` (leaving `r.writeStatus` calling it with `completed=true` so all existing callers stay unchanged).
    - Move `prefix := BucketPrefix(store.Spec.Bucket, namespaceName, name)` directly after step 4 (`r.claim`).
    - When `pin == ""` and children/projections may be written (`store.Spec.CredentialsSecretRef != nil || store.Spec.CABundleConfigMapRef != nil || (storeReady != nil && storeReady.Status == True)`):
      - Re-check `r.deletionStarted(ctx, worker)` immediately before persisting; if deleting, route to `r.reconcileDeletion`.
      - Call `r.writeStatusWithCompleted(ctx, worker, conditions, storeName, prefix, false)` so `status.storeName` and `status.bucketPrefix` are persisted **without** advancing `observedGeneration` (if a prior `Ready=True` existed with lost status, `completed=false` safely demotes it to `Unknown/GenerationStale` per `status.go:104-119`).
      - If that write fails, return the error immediately — zero projections and zero children are created.
      - Update `pin = storeName`. (Wait: for an unevaluated WI store with zero credentials/CA and `StoreReady != True`, skip this intermediate write so `binding_envtest_test.go:334,342,356` retains its exact `1`/`2` status-write counts.)
      - Immediately after persisting the pin, re-read `store` directly (`r.direct.Get`) to confirm the store was not deleted/terminated in the `claim -> pin` window; if gone or terminating, run `r.unbound(ctx, worker, pin, ...)` instead of proceeding to projections/fleet!
  - **(b) Fail-safe scale-to-zero (`#17`):**
    - Scope: strictly **`effectiveReplicas(worker) == 0`** (`Suspended` intent while `Degraded`). Active `replicas > 0` Degraded Workers are intentionally not scaled to 0.
    - Extract shared helper `patchDeploymentReplicasZero(ctx context.Context, direct ctrlclient.Client, liveDep *appsv1.Deployment) error` in `internal/controller/purge.go`:
      - Uses RFC 6902 `JSONPatch` with leading **`test` ops on `/metadata/uid` and `/metadata/resourceVersion`**, **`add`** `/spec/replicas` = `0`, and **`add`** `/spec/paused` = `false` (never `replace`, since `spec.paused` and `spec.replicas` are optional and may be absent; `add` works identically when absent, `false`, or `true`).
      - Error handling follows `storeclaim.go:66-103` (zero string matching on JSONPatch error text): on `IsNotFound` or `IsConflict` return `ErrConflict`; on any other patch error (`IsInvalid`, `IsInternalError`, etc.), re-read the `Deployment` via `PartialObjectMetadata` — if `NotFound` or `UID`/`ResourceVersion` changed, return `ErrConflict`; otherwise return the original error.
    - Refactor `Purge`'s `(r *WorkerReconciler) scaleDeploymentToZero(ctx, worker)` to call `patchDeploymentReplicasZero(ctx, r.direct, liveDep)`, preserving its exact `blockedMsg` for foreign/unowned Deployments and its `waiting` pod/observedGeneration waits (`purge.go:187-198`).
    - Add `(r *WorkerReconciler) scaleDownIfSuspended(ctx, worker) error`:
      - Return `nil` if `effectiveReplicas(worker) != 0`.
      - `classifyLive` on `Deployment{Namespace, Name}`: if `err != nil`, return `err`.
      - If `state == Missing`, return `nil`.
      - If `state != Managed || !metav1.IsControlledBy(liveDep, worker)`, return `nil` (do not touch foreign/uncontrolled Deployments and do not mask the primary `StoreReady`/`InputsReady`/`ClusterKeyReady` condition — `ForeignObject` is reported on `reconcileFleet`'s own `depState == Foreign` path).
      - If `liveDep.Spec.Replicas == nil || *liveDep.Spec.Replicas != 0 || liveDep.Spec.Paused`, call `patchDeploymentReplicasZero(ctx, r.direct, liveDep)`.
    - Call `r.scaleDownIfSuspended(ctx, worker)` (keeping the existing Degraded conditions unchanged!) on **every** `bind()` and `reconcileFleet()` early-return path that exits without applying the Deployment:
      - `bind()`: `r.unbound(...)` (store missing/terminating/namespace disallowed), `storeMismatch`, `bucketMismatch`, `noDefault`, `r.claim` refusal (`reason != ""`), `refused != nil`, and the `storeReady.Status != True` fall-through (`worker.go:297-316`).
      - `reconcileFleet()`: `clusterKey.Status != True`, `!sources.valid`, `RuntimeClassNotFound`, `InvalidResources`, `refInputsCond != nil`, `applyConfigMap`/`NetworkPolicy`/`Service`/`PDB` `failed != nil`, **and** Deployment `applyFresh` `failed != nil` (`worker.go:522-529`).
      - Error handling: `ErrConflict` retries after `ConflictWait` without overwriting `Ready`; transient API errors from `scaleDownIfSuspended` return `err` (retried by `Reconcile.fail` with backoff rather than falsely marking `observedGeneration` complete while pods still run).
      - Note: `PDB` (`maxUnavailable: 1`) and Deployment `maxUnavailable: 0` apply to rolling updates/evictions, not direct `spec.replicas: 0` scaling; pods terminate cleanly.
- Docs:
  - Update `docs/operations.md` §4, `docs/production-readiness.md` (`#17`, `#20`), and `docs/api-reference.md` §6 (`ScaledToZero` vs `Degraded`).
- Tests:
  - Update `internal/controller/deployment_envtest_test.go:1176-1203`: assert `*dep.Spec.Replicas == 0` after line 1182, then restore `replicas: 2` (or refresh `depRV`) before testing that `ReferenceNotFound` leaves `Deployment` untouched.
  - Add envtest cases in `internal/controller/deployment_envtest_test.go` (and `binding_envtest_test.go`):
    - First bind with simulated `status` patch failure -> zero projections, zero `<name>-cluster-key`, zero `Deployment`/`Service`.
    - Happy first bind interceptor -> `status` patch carrying `storeName`+`bucketPrefix` and `observedGeneration == nil` occurs **before** `create Deployment` / projection write.
    - Store deleted/terminated between `persistFirstBind` and child write -> routes to `unbound` with zero projections/children.
    - Unevaluated WI store first bind -> `binding_envtest_test.go:334,342,356` still pass untouched.
    - `scaleDownIfSuspended`: scales existing managed `Deployment` (including `Paused: true`, `Paused: false`, absent `Paused`, absent `Replicas`, and mid-rollout) to `replicas: 0` and `Paused: false` across `StoreReady=False` (`BucketUnreachable`/`StoreNotFound`), `ClusterKeyMissing`, `RuntimeClassNotFound`, `InvalidResources`, `InputsReady=False`, and Deployment `applyFresh` failure (`worker.go:522-529`), while keeping `Degraded` condition; leaves already-`0` Deployment untouched (no extra patch); leaves **labeled-but-unowned** and **foreign** Deployments untouched.

### Mutations (`11.2`)
- Move `persistFirstBind` after `reconcileFleet` -> ordering/failure test fails.
- Pass `completed=true` to `persistFirstBind` -> intermediate `observedGeneration == nil` assertion fails.
- Skip post-pin store re-read -> store-deleted-after-pin test fails.
- Drop `spec.paused = false` in `patchDeploymentReplicasZero` -> paused Deployment test fails.
- Drop `UID`/`RV` `test` ops in `patchDeploymentReplicasZero` -> replace-with-foreign race test fails.
- Skip `scaleDownIfSuspended` on `storeReady.Status != True`, `ClusterKeyMissing`, or `InputsReady=False` -> scale-to-zero tests fail.
- Remove `!metav1.IsControlledBy(liveDep, worker)` check -> labeled-unowned Deployment test fails.

---

## Item 4 — `11.3`: Safe Projection Ownership (`ForeignObject`, `P0.6`)

### Changes
- `internal/controller/ownership.go`:
  - Add metadata-only classifier `classifyMeta(ctx context.Context, reader ctrlclient.Reader, owner ctrlclient.Object, gvk schema.GroupVersionKind, ns, name string) (projectionSnapshot, error)` using `metav1.PartialObjectMetadata` with full core/v1 GVK (`meta.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(kind))`, where `kind` is explicit `"Secret"` or `"ConfigMap"` — zero Secret `.data` decoded into Go memory!). Returns `state == Missing` on `NotFound`; checks `IsManaged` and `metav1.IsControlledBy(meta, owner)`.
  - `projectionSnapshot` holds `{kind, name string, state State, uid apitypes.UID, rv string, controlled bool, labels map[string]string, annotations map[string]string}` (deep-copied from `PartialObjectMetadata` so whole-map `add` patches preserve non-kworkerd user labels/annotations).
- `internal/controller/worker.go`:
  - Replace blind `ForceOwnership` SSA and unconditional `removePaths` on reserved projections (`<name>-store-creds`, `<name>-store-ca`) with **metadata preflight + atomic create-only / UID+RV-preconditioned JSONPatch**:
    - Preflight both `<name>-store-creds` (when `CredentialsSecretRef != nil`) and `<name>-store-ca` (when `CABundleConfigMapRef != nil`) in `r.project()` (and `purge.go` Step E) via `classifyMeta` using explicit `"Secret"` / `"ConfigMap"` kind strings (never passing `PartialObjectMetadata` to `kindOf`).
    - If either snapshot is `state != Missing && (state != Managed || !snap.controlled)`: return fixed `ForeignObject` condition on `CondReady` (`"the %s %s/%s, under the name of a projection, is not managed by this Worker and cannot be replaced: remove or rename it"`), **zero writes, zero `OwnerReference`, zero removed keys**.
    - Single pre-check only (no duplicate `classifyMeta` inside `applySecretProjection`/`applyConfigMapProjection` — pass the `projectionSnapshot` directly into `applyProjection`!).
    - Inside `applyProjection(ctx, snap, desired)`:
      - If `snap.state == Missing`: call `r.direct.Create(ctx, desired)`. On `AlreadyExists`, return `ErrConflict` (next reconcile re-classifies via `classifyMeta` — impossible to adopt/overwrite a racing foreign object!).
      - If `snap.state == Managed && snap.controlled`: build merged `labels` (copy of `snap.labels` overlaid with `desired.GetLabels()`) and merged `annotations` (copy of `snap.annotations` overlaid with `desired.GetAnnotations()`, i.e. `kworkerd.io/revision`), and issue one atomic `JSONPatch` using RFC 6902 **`add`** (never `replace`, so absent `/data`, `/metadata/labels`, or `/metadata/annotations` all work cleanly):
        - `{"op":"test","path":"/metadata/uid","value": snap.uid}`
        - `{"op":"test","path":"/metadata/resourceVersion","value": snap.rv}`
        - `{"op":"add","path":"/metadata/labels","value": mergedLabels}`
        - `{"op":"add","path":"/metadata/annotations","value": mergedAnnotations}`
        - `{"op":"add","path":"/data","value": desiredDataMap}` (replaces the entire `/data` map in one atomic request — removing any stray foreign keys on a managed projection with zero separate unconditional `removePaths`!).
      - Error handling (version-safe, zero string matching on `"test operation failed"`, matching `storeclaim.go:66-103`):
        - On `IsNotFound` or `IsConflict`: return `ErrConflict`.
        - On any patch error (`IsInvalid`, `IsInternalError`, etc.): **first re-read metadata** via `classifyMeta`. If `state == Missing` or `uid != snap.uid` or `rv != snap.rv`, return `ErrConflict` (next reconcile re-classifies; prevents misreporting a concurrent foreign replacement as `ImmutableFieldMismatch`!).
        - If `uid`/`rv` still match and `IsImmutableFieldError(err)`: return `ImmutableFieldMismatch` via `r.refused`.
        - If `uid`/`rv` still match on a `ConfigMap` and `err` mentions `binaryData`: send an atomic `JSONPatch` with `test /metadata/uid` + `test /metadata/resourceVersion` + `remove /binaryData` (re-reading UID/RV on error -> `ErrConflict` if changed), then return `ErrConflict` so the next reconcile writes clean `/data`.
    - Partial-write semantics: both projections are preflighted via `classifyMeta` immediately before the write sequence, and because each write is atomic (`Create` or `UID+RV` `JSONPatch`), a racing foreign object created on `store-ca` after preflight is **never overwritten** — the Worker reports `ForeignObject` on `store-ca` (and `store-creds` was only written if missing or already managed by this Worker, cleaned up by `remove` if the store drops credentials or the Worker deletes).
    - Update `internal/controller/purge.go` Step E (`purge.go:265-285,326-345`) to pass the same `projectionSnapshot`s into `applySecretProjection`/`applyConfigMapProjection` (eliminating duplicate reads and closing the TOCTOU gap in Purge Step E too!).
- Tests & docs:
  - `internal/controller/projection_envtest_test.go`:
    - Lines `521-545`: flip from destructive takeover to non-destructive `ForeignObject` (foreign user labels, `data`, `OwnerReferences: nil` untouched; recovers once operator removes it).
    - Lines `547-604`: unowned TLS/immutable Secret -> `ForeignObject` (untouched); add **managed** immutable/wrong-type Secret test -> `ImmutableFieldMismatch`.
    - Lines `668-704`: foreign `ConfigMap/<name>-store-ca` (with user `data` and `binaryData`) -> untouched + `ForeignObject`, and `<name>-store-creds` not written prematurely; keep separate **managed** `binaryData["ca.crt"]` heal test (using UID+RV test ops).
    - Add labeled-but-unowned (`app.kubernetes.io/managed-by: kworkerd`, `OwnerReferences: nil`) Secret and ConfigMap tests -> `ForeignObject`, untouched.
    - Add empty managed Secret/ConfigMap tests (no `/data`, no `/metadata/annotations`), extra user label/annotation preservation test, `Create` `AlreadyExists` race test, and UID/RV mismatch test (object replaced with foreign between `classifyMeta` and patch -> foreign untouched, `ErrConflict` -> `ForeignObject`).
  - `internal/manager/projection_test.go:203-209` and `internal/manager/controllers_test.go`: match `internal/manager/rollout_test.go:200-206` (keep forbidding `-cluster-key` GETs) **and** record the `Accept` header on GETs to `wa-store-creds` / `wb-store-creds`, asserting `as=PartialObjectMetadata` on every GET on both `1.28.3` and `1.35.0` (proving zero typed Secret `.data` decoding).
  - `docs/api-reference.md:229` and §2 ("Objects under a reserved name"): document non-destructive `ForeignObject` refusal for any foreign/unowned `Secret` or `ConfigMap` under a projection name.

### Mutations (`11.3`)
- Remove preflight `classifyMeta` for Secret -> foreign Secret test fails.
- Remove preflight `classifyMeta` for ConfigMap -> foreign ConfigMap test fails.
- Remove `!snap.controlled` check -> labeled-unowned Secret/ConfigMap test fails.
- Switch `Create` back to `ForceOwnership` SSA on `Missing` -> `AlreadyExists` foreign-race test fails.
- Drop `UID`/`RV` `test` ops from managed `JSONPatch` (or from `binaryData` removal patch) -> replaced-with-foreign race test fails.
- Check `store-ca` after writing `store-creds` -> premature `store-creds` write test fails.

---

## Verification Matrix (Applied Per Item)
- `gofmt -l .` empty
- `hack/build.sh`, `hack/lint.sh`, `hack/verify-crds.sh`
- `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh` and `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh`
- Isolated copy mutation runs outside worktree (`BUILD_FAILED` distinguished from `KILLED`)
- Helium implementation review after implementing the 4 items (clean focused review per commit or consolidated)
- Direct commits onto `main` (no temporary branches pushed), ending with a push to `origin/main` so GitHub Actions verifies `race`, `security`, `lint`, `coverage`, `test (1.28.3/1.35.0)`, and `kind-e2e` (including `TestE2EWorkerdCrashLoop`).

---

## Execution Results

| Item | Commit | Verification | Isolated Mutations |
| :--- | :--- | :--- | :--- |
| **11.1 (`P0.1`)** — `WorkerdCrashLoop` / `ContainerOOMKilled` | `158cb51` | `gofmt` clean, `build`/`lint` (`0 issues` x2)/`verify-crds`/`test 1.28.3`/`test 1.35.0` exit `0` | **11/11 killed** (after removing redundant `!cs.Ready` in `rollout.go`) |
| **R10 slice** — decoupled `MaxCompatibilityDate` + closed allowlist | `28505b8` | `gofmt` clean, `build`/`lint` (`0 issues` x2)/`verify-crds`/`test 1.28.3`/`test 1.35.0` exit `0` | **6/6 killed** |
| **11.2 (`#20`, `#17`)** — first-bind pin + `scaleDownIfSuspended` | `169807e` | `gofmt` clean, `build`/`lint` (`0 issues` x2)/`verify-crds`/`test 1.28.3`/`test 1.35.0` exit `0` | **8/8 killed** |
| **11.3 (`P0.6`)** — non-destructive `ForeignObject` projections | `672c35e` | `gofmt` clean, `build`/`lint` (`0 issues` x2)/`verify-crds`/`test 1.28.3`/`test 1.35.0` exit `0` | **7/7 killed** (`M1`/`M3` verified by removing both preflight and `applyProjection` guards) |

- **Consolidated implementation review (Gemini Helium, `e48f1d5..672c35e`):** `sound with changes` — 0 critical / 0 high / 0 medium, 2 low doc nits (`docs/development.md` `Max=2026-12-31` and stale `removePaths` comment in `worker.go`), both resolved in the follow-up commit alongside this results section.
- **Protected paths (`e48f1d5..672c35e`):** zero diff in `api/`, `config/`, `go.mod`, `go.sum`.
- **Two real bugs caught during implementation testing:**
  1. `11.3`: initial JSONPatch omitted `add /type = "Opaque"` on managed `Secret`s, causing wrong-type (`kubernetes.io/tls`) managed Secrets to fail missing-key validation instead of `ImmutableFieldMismatch`. Fixed in `672c35e`.
  2. `11.1`: redundant `!cs.Ready` inside `classifyPodFailure` masked the `M2` mutation; removed in `158cb51`.
- **CI hygiene:** `PASS1_RE` matches byte-for-byte between `.github/workflows/ci.yml` and `hack/e2e.sh` (including `TestE2EWorkerdCrashLoop`); `hack/e2e.sh` passes `bash -n`.

---

# Part B — `11.4`, `11.5`, and `11.6` Plan (Revised) (`P0.3`, `P0.4`, `P0.5`, `#12`)

Plan covering the remaining `P0` items of Block 11 (`v0.2.0` / `M8`):
1. **`11.4` (`P0.3`, `R12`)** — Batched S3 `DeleteObjects` + concurrent `PurgeGCS` with invalidation-backed per-page/401 singleflight token refresh + configurable purge deadline.
2. **`11.5` (`P0.4`, `R13`)** — Real-registry OCI stager compatibility (trusted Bearer realm policy + `--allowed-bearer-realms`, custom registry CA bundle projected separately from bucket `SSL_CERT_FILE`, `zstd` OCI layers via `github.com/klauspost/compress`, resilient `.dockerconfigjson` `credsStore`/`credHelpers`).
3. **`11.6` (`P0.5`, `#12`, `R11`)** — `PartialObjectMetadata` `RefCache` with `NeedLeaderElection() == true` and `ReaderFailOnMissingInformer: true`, owned-`Secret` watch, removal of unconditional 60s requeue on healthy Workers, diff-before-SSA memo keyed by `(workerNS, workerName, kind, objName)`, and `--worker-concurrency` / `--store-concurrency`.

Zero CRD schema changes and zero RBAC changes (`config/rbac/role.yaml` already grants cluster-wide `configmaps`/`secrets: create, delete, get, list, patch, watch`).

## Plan Review Dispositions (`0f0b0d7`)

- **API design (Mistral 5 Flash):** `sound with changes` (3 high, 3 medium, 2 low) — **all accepted**.
- **Cloud-native & security (Mistral 5 Nano):** `sound with changes` (11.4 `sound`, 11.5 `sound with changes`, 11.6 `sound with changes`; 2 medium, 6 low, 1 info) — **all accepted**.
- **Work plan (Gemini 4 Neon):** `sound with changes` (9 high, 3 medium, 1 low) — **all accepted**.

## Pre-Plan Checks
- `github.com/klauspost/compress` latest version: `v1.21.0` (released 2026-12-14, pure Go + optional asm, zero external deps; run `govulncheck` immediately after adding).
- `controller-runtime@v0.25.3`: `informerCache.NeedLeaderElection()` returns `false` by default; wrapping in `leaderOnlyCache{cache.Cache}` returning `true` does not implement `hasCache`, enters `cm.runnables.LeaderElection` (0 standby watches), starts concurrently without deadlock, and shuts down cleanly.
- RustFS image pin in `hack/e2e-kind.sh:42`: `docker.io/rustfs/rustfs@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c`.

## Shared Contract Change (`internal/stagercontract/contract.go`)
- Bump `ContractVersion = 4 -> 5` once for both `11.4` and `11.5`.
- Add:
  - `FlagPurgeDeadline = "purge-deadline"` (`DefaultPurgeDeadline = 4m30s`, `MinPurgeDeadline = 15s`, `MaxPurgeDeadline = 1h`).
  - `FlagRegistryCAFile = "registry-ca-file"`.
  - `FlagAllowedBearerRealms = "allowed-bearer-realms"`.
- Register all three flags in `cmd/stager/main.go` (`stageValueFlags`, rejecting both OCI flags in inline mode) and `cmd/stager/purge.go` (`purgeValueFlags`) so `checkContractFlag` consumes space-separated invocations.
- Update ~45 hardcoded `--contract=4`/`--contract=5` test assertions in `cmd/stager/main_test.go`, `cmd/stager/purge_test.go`, and `internal/controller/deployment_test.go` (valid -> `5` or `strconv.Itoa(stagercontract.ContractVersion)`, mismatch -> `6` plus keeping `4` as old-controller mismatch).
- Update docs/diagram refs carrying `ContractVersion=4`: `docs/api-reference.md`, `docs/development.md`, `docs/architecture.md`, `docs/security.md`, `docs/operations.md`, `README.md`, `docs/audit-completeness.md`, `docs/design-system.md`, `docs/site/diagrams/03-pod-staging-anatomy.html`, `docs/site/diagrams/06-security-cas-purge.html`, and comments in `test/e2e/matrix_test.go`.

---

## Sub-block `11.4` — Batched S3 `DeleteObjects`, Concurrent `PurgeGCS`, and Purge Deadline (`P0.3`, `R12`)

### Changes
- **`internal/objstore/s3.go` (`PurgeS3`):**
  - Place `// #nosec G501 -- ...` on `import "crypto/md5"` and `// #nosec G401 -- ...` on `md5.Sum(body)` (mandated by AWS S3 `DeleteObjects` API for request integrity).
  - Replace sequential `DELETE /<key>` loop with S3 `DeleteObjects` (`POST /?delete=`, `EncodeCanonicalQuery(url.Values{"delete": {""}})`):
    - Validate **every** key in the page against `fullPrefix` before constructing any XML batch.
    - Chunk batches to at most `min(pageSize, MaxDeleteBatchSize)` (`1000`) keys and `<= MaxDeleteBodyBytes` (`4 MiB`), explicitly guarding against a single key whose marshaled XML exceeds `MaxDeleteBodyBytes` (return sanitized error, never infinite-loop).
    - Marshal `<Delete><Quiet>true</Quiet><Object><Key>...</Key></Object>...</Delete>` via `encoding/xml`.
    - Set `Content-Type: application/xml` and `Content-MD5` (base64 MD5); sign both plus `x-amz-content-sha256` via `SignS3`.
    - Check 3xx before reading body; cap response at `MaxListBodyBytes` (`16 MiB`); require HTTP `200`; parse `<DeleteResult><Error>...</Error></DeleteResult>`. Fail closed on invalid XML on HTTP `200` without incrementing `res.Deleted`.
    - If `len(parsed.Errors) > 0`, add `max(0, len(batch)-len(parsed.Errors))` to `res.Deleted` and return sanitized `&PurgeError{Step: "delete batch", Status: fmt.Sprintf("%d object(s) failed", len(parsed.Errors))}`.
    - Keep `MaxPurgePages`, `MaxEmptyPages`, `MaxContinuationTokenBytes`, and `seenTokens` guards unchanged.
  - In `purgeHTTPClient`, clone `*http.Transport` and set `MaxIdleConnsPerHost >= DefaultGCSDeleteConcurrency` (`16`) to avoid TLS connection churn at concurrency `16`.
- **`internal/objstore/gcs.go` (`PurgeGCS`):**
  - Add `TokenCache.Invalidate(account *ServiceAccount)` and optional `GCSTarget.InvalidateToken func()`. Wire `InvalidateToken` in `cmd/stager/purge.go` to `TokenCache.Invalidate(account)` so HTTP `401` refresh actually invalidates unexpired cached SA-file tokens.
  - Replace closure-captured token with a singleflight-style `tokenHolder` (delegating to `TokenCache.Token()` / `target.Token(ctx)` under `tokenHolder`'s own lock without holding nested locks during refresh):
    - Refresh at the start of **every** page.
    - `refreshIf(ctx, failedToken)` collapses 16 concurrent `401`s into a single `InvalidateToken()` + `Token(ctx)` call when `h.token == failedToken`, and allows at most one retry per request.
  - Validate **every** object name in the page against `fullPrefix` before starting any concurrent DELETE goroutine.
  - Run page deletes through a pure-stdlib bounded worker pool (`DefaultGCSDeleteConcurrency = 16`, capped at `len(names)`), using `context.WithCancel`, `sync.WaitGroup`, `atomic.Int64` counter, and first-error capture (cancelling siblings on first non-404 error). Keep `internal/objstore` 100% pure stdlib.
- **Deadline plumbing (`cmd/stager/purge.go`, `internal/manager/options.go`, `cmd/manager/main.go`, `internal/controller/purge.go`, `internal/controller/deployment.go`):**
  - Add `--purge-deadline=<duration>` (validated in `[15s, 1h]`, default `4m30s`) on `cmd/stager purge` (registered in `purgeValueFlags`), `manager.Options`, and `cmd/manager/main.go`.
  - Add `PurgeDeadline time.Duration` to `controller.RuntimeOptions` (0 defaults to `DefaultPurgeDeadline`).
  - `BuildPurgeJob`: pass `--purge-deadline=<duration>` and set `ActiveDeadlineSeconds = int64(deadline.Seconds()) + 30` (preserving `300s` default).
- **Existing tests to update (avoid `-race` panics / mock mismatches):**
  - `internal/objstore/objstore_test.go`: update both S3 mocks (`:154-164, :200-203`) to handle `POST /?delete=` XML and return `200 OK` `<DeleteResult/>`; add `sync.Mutex` to both GCS mock handlers (`:474-507, :650-655`).
  - `cmd/stager/purge_test.go:88`: return `200 OK` `<DeleteResult/>` on `POST ?delete=` instead of `204 No Content`.

### Tests & Mutations (`11.4`)
- S3 `DeleteObjects`: 2,500 keys -> 3 `POST /?delete=` calls (0 single `DELETE`s), valid `Content-MD5` + SigV4 + XML escaping, partial `<Error>` returns sanitized error, invalid XML on HTTP 200 fails closed without incrementing `res.Deleted`, out-of-prefix key aborts before batch POST, 3xx refused before body read, 10,000-object test completes `< 15s`.
- GCS concurrent purge: 10,000 objects completes `< 15s` with `1 < maxInFlight <= 16`, per-page token refresh observed on page 2, concurrent HTTP `401` across 16 workers collapses to 1 `InvalidateToken` + 1 `Token` refresh and succeeds (plus `TokenCache.Invalidate` test), out-of-prefix key aborts before any goroutine launches, HTTP `500` cancels siblings and returns sanitized `PurgeError`.
- `cmd/stager/main_test.go`, `cmd/stager/purge_test.go`, `internal/manager/options_test.go`, `internal/controller/purge_envtest_test.go`: `--purge-deadline` bounds, space-separated `--purge-deadline` with `checkContractFlag`, and `BuildPurgeJob` `ActiveDeadlineSeconds`.
- Mutations: drop prefix check before S3 batch / GCS worker pool, drop S3 batch chunking, drop `len(parsed.Errors) > 0` check, drop `Content-MD5`, echo `<Error><Key>`, skip per-page GCS refresh, skip `401` retry / `InvalidateToken`, drop GCS cancel-on-500, remove concurrency bound, hardcode `ActiveDeadlineSeconds = 300`.

---

## Sub-block `11.5` — Real-Registry OCI Stager Compatibility (`P0.4`, `R13`)

### Changes
- **Trusted Bearer realm policy (`internal/stager/auth.go`, `internal/stager/oci.go`, `cmd/stager/main.go`, `internal/manager/`, `cmd/manager/`):**
  - Always allow same-origin (`realmOrigin == registryOrigin`, matching scheme).
  - Built-in HTTPS-only cross-origin rules (`!allowHTTP`):
    - `https://registry-1.docker.io:443` -> `https://auth.docker.io:443`
    - `https://registry.gitlab.com:443` -> `https://gitlab.com:443/jwt/auth` (exact origin + exact path match).
  - Add `--allowed-bearer-realms` (comma-separated list, max 32 entries) on manager and stager (registered in `stageValueFlags`, rejected in inline mode):
    - Each entry is parsed strictly as `scheme://host[:port][/path]`; reject wildcards (`*`), userinfo, query strings, fragments, empty entries, and `http://` when `!allowHTTP` (and `https://` when `allowHTTP`).
    - Challenge realm URL must have empty `RawQuery` and `Fragment` and no userinfo; the token request *to* the realm may carry `service`/`scope` query params. Matching compares canonical origin + exact path (ignoring query params on the outgoing token request). Zero heuristic same-eTLD+1 guessing.
  - `originGuardTransport.RoundTrip` enforces **both** `canonicalOrigin(req.URL)` **and** `req.URL.Path == rule.Path` (when `rule.Path != ""`) for built-in auth rules (e.g. GitLab `/jwt/auth`) and `--allowed-bearer-realms` entries. `makeCheckRedirect` keeps stripping `Authorization` on any hop leaving `registryOrigin`.
- **Custom registry CA bundle (`internal/stager/oci.go`, `cmd/stager/main.go`, `internal/controller/{projection,refs,worker,deployment,purge,sources,rollout}.go`, `internal/manager/`, `cmd/manager/`):**
  - Manager flags `--registry-ca-configmap` (`<namespace>/<name>`, optional, DNS-1123 validated) and `--registry-ca-key` (default `ca.crt`, `ValidConfigKey`).
  - Controller reads the ConfigMap via `r.direct.Get`, validates PEM certificates, and projects `<worker>-registry-ca` (`ComponentRegistryCA = "registry-ca"`, `RegistryCAName(worker)`) into each OCI Worker's namespace via `11.3`'s `classifyMeta` + `applyProjection` path (`ForeignObject` safe!).
  - Full lifecycle wiring for `<worker>-registry-ca`:
    - Block `RegistryCAName(worker)` in `validateWorkerConfigMapRefName` (`refs.go`).
    - Clean up `<worker>-registry-ca` in `remove()`, `unbound()`, `forget()`, `hasManagedChildrenOrPods`, and when switching OCI -> inline.
    - Pass optional `registryCA types.NamespacedName` into `refOrSourceToWorkers` (`sources.go`) so rotating `--registry-ca-configmap` wakes OCI Workers even with `requeue = 0` (`11.6`).
    - Feed registry CA UID+RV into `computeReconciledDigest` via `refVersions` (`kind: "registry-ca"`) **for OCI Workers only** when `--registry-ca-configmap` is configured (clusters without `--registry-ca-configmap` experience zero rollout; enabling or rotating `--registry-ca-configmap` rolls OCI Workers once — documented migration note!).
    - Emit `FleetAvailable=False/InvalidResources` (with `requeue = r.projectionDelay()`) on missing/invalid source ConfigMap, and `Ready=False/ForeignObject` on foreign `<worker>-registry-ca`.
  - `BuildDeployment` mounts `<worker>-registry-ca` read-only at `/var/run/kworkerd/registry-ca` on **`stage` only** (never `workerd`, never `SSL_CERT_FILE`) and passes `--registry-ca-file=/var/run/kworkerd/registry-ca/ca.crt`.
  - Stager loads `--registry-ca-file` by splitting `dir, base := filepath.Split(caFile)` and using `openPinnedNonSymlinkRoot` + `pinOptionalDataRoot` (supporting kubelet `..data` symlinks cleanly) + `readRegularBounded` (`<= 1 MiB`), cloning `x509.SystemCertPool()` (failing closed on `SystemCertPool()` error, mirroring `internal/objstore/ca.go`), appending PEM certs (failing closed with exit `1` if zero certs parsed, symlink, missing, or oversize), and setting `TLSClientConfig{RootCAs: pool, MinVersion: tls.VersionTLS12}` (never `InsecureSkipVerify`).
- **`zstd` OCI layer decoding (`go.mod`, `internal/stager/oci.go`, `internal/stager/extract.go`):**
  - Add `github.com/klauspost/compress v1.21.0` (pure Go; run `govulncheck` right after).
  - Support `v1.MediaTypeImageLayerZstd` (`application/vnd.oci.image.layer.v1.tar+zstd`) alongside gzip and raw tar using `layerCompression` (`compressNone`, `compressGzip`, `compressZstd`).
  - Wrap `dec.Close()` in a small `funcCloser` adapter (`zstd.Decoder.Close()` returns nothing and does not satisfy `io.Closer`).
  - Construct `zstd.NewReader(f, zstd.WithDecoderLowmem(true), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(32<<20), zstd.WithDecoderMaxWindow(32<<20))` (fits within `StageMemoryMargin = 32 MiB`) feeding the existing `countingStream` bomb guard (scan, apply, and trailer drain).
- **Resilient `.dockerconfigjson` (`internal/stager/auth.go`, `internal/stager/oci.go`):**
  - Pass `targetLookupKey` into `loadPullSecrets(dir, targetLookupKey)` (updating all 10 call sites across `oci.go`, `auth_test.go`, and `oci_test.go`).
  - Never execute credential helper binaries.
  - Handle Docker Desktop empty `{}` auth entries: when an entry in `doc.Auths` is `{}` and covered by `credsStore` or `credHelpers`, skip it for unrelated registries (treat as helper-only if it matches `targetLookupKey`); keep rejecting empty `{}` when no helper applies.
  - Evaluate helper-only rejection **after aggregating static credentials across all mounted pull secrets** (so Secret `0001` can satisfy static auth even if Secret `0002` has `credsStore`).
  - Symmetric `credsStore` rule: fail with fixed exit `1` when **no** mounted pull secret provides static auth for `targetLookupKey` and either `credHelpers` targets `targetLookupKey` (normalized) OR `credsStore != ""` (regardless of `len(doc.Auths)`).

### Tests & Mutations (`11.5`)
- Note: `oras-go/v2@v2.7.1`'s `validateRealm` blocks loopback when `realm.Hostname() != registry.Hostname()`, so cross-origin TLS tests use same-host different-port (`127.0.0.1:P1` -> `127.0.0.1:P2`) or transport mocks.
- Tests: GitLab-style cross-origin realm (`registry.gitlab.com` -> `gitlab.com/jwt/auth`), `originGuardTransport` rejecting wrong path on `gitlab.com` and allowlisted realm, untrusted cross-origin realm refused, `--allowed-bearer-realms` allow/reject (wildcards, userinfo, query, fragment, wrong scheme, wrong path), custom registry CA TLS `httptest.NewTLSServer` (accepted with CA, rejected without CA, kubelet `..data` symlink works, file symlink/invalid PEM rejected, bucket `SSL_CERT_FILE` untouched), `zstd` OCI layer happy path + bomb rejected with `ExitBundleTooLarge` (12), multi-registry + Docker Desktop empty `{}` `.dockerconfigjson` with `credsStore: "desktop"` and unrelated `credHelpers` + multi-secret aggregation + symmetric `credsStore` failure when target lacks static auth.
- Envtest: `<worker>-registry-ca` projected for OCI only, foreign ConfigMap collision -> `ForeignObject` untouched, missing/invalid source ConfigMap -> `FleetAvailable=False/InvalidResources`, rotating `--registry-ca-configmap` wakes healthy OCI Worker (`RefCache` watch), `RegistryCAName` blocked in `validateWorkerConfigMapRefName`, cleaned up on `unbound()` and inline switch, `SSL_CERT_FILE` not set on `stage`.
- Mutations: allow arbitrary cross-origin realm, disable path check in `allowedBearerRealm` and in `originGuardTransport.RoundTrip`, skip CA pool failure on empty PEM, drop `countingStream` around `zstd`, reject any `credsStore`, skip `RegistryCAName` in `validateWorkerConfigMapRefName`, skip `RefCache` watch for `--registry-ca-configmap`, mount `<worker>-registry-ca` on `workerd`, omit `RegistryCAName` cleanup in `unbound()`.

---

## Sub-block `11.6` — `PartialObjectMetadata` `RefCache`, Steady-State QPS & Concurrency (`P0.5`, `#12`, `R11`)

### Changes
- **`leaderOnlyCache` + `PartialObjectMetadata` `RefCache` (`internal/controller/sources.go`, `internal/controller/register.go`):**
  - Wrap `cache.New(...)` in `leaderOnlyCache{cache.Cache}` implementing `NeedLeaderElection() bool { return true }` (`#12`).
  - Set `ReaderFailOnMissingInformer: true` on `NewRefCache` so accidental typed reads fail fast instead of silently spawning a second non-metadata Secret informer.
  - Switch `watchSources` to `&metav1.PartialObjectMetadata{}` with explicit `corev1.SchemeGroupVersion.WithKind("Secret")` / `WithKind("ConfigMap")`, and update all 5 type-switch sites in `internal/controller/sources.go`:
    1. `watchSources` (`:104-109`) — construct POM watch specs with explicit `kind` string.
    2. `sourceToStores` (`:163-175`) — accept explicit `kind` string via helper closure.
    3. `refOrSourceToWorkers` (`:195-200`) — handle owned `Secret` **and** owned `ConfigMap` via `metav1.GetControllerOf(obj)` for `Worker`, plus optional `registryCA` `NamespacedName` watch mapping for OCI Workers.
    4. `refOrSourceToWorkers` index switch (`:217-224`) — use explicit `kind` string (`"Secret"`/`"ConfigMap"`).
    5. `storesNaming` (`:245-247`) — accept explicit `kind` string.
  - Update `internal/controller/sources_test.go` and `internal/manager/{projection_test,refs_test,rollout_test}.go` to read `RefCache` via `PartialObjectMetadata` (with explicit GVK) and assert `Accept` contains `as=PartialObjectMetadata`.
- **Event-driven reconcile — remove unconditional 60s requeue on healthy Workers (`internal/controller/worker.go`):**
  - Remove unconditional `requeue = r.projectionDelay()` at `worker.go:322-326` and `worker.go:347`; return `requeue = 0` when healthy (`Ready=True` or healthy `Suspended`) and no unwatched failure is active.
  - Keep `DefaultProjectionInterval` (60s) unchanged as the `projectionDelay()` fallback for unwatched states: `refused != nil`, `registryCARefused != nil`, missing/invalid `--registry-ca-configmap`, `depState == Foreign`, `clusterKey.Status != True`, `!sources.valid`, `RuntimeClassNotFound`, missing `ServiceAccount` (`ReferenceNotFound`), or child `applyFresh` returning `ForeignObject`/`ImmutableFieldMismatch`.
  - Document accepted residual blind spot: out-of-band `ServiceAccount`/`RuntimeClass` deletion on `replicas=0` Suspended Workers (`get`-only RBAC, no pods).
- **Diff-before-SSA memo (`internal/controller/deployment.go`, `internal/controller/worker.go`):**
  - Add thread-safe `appliedMemo` on `WorkerReconciler` keyed by `(workerNS, workerName, kind, objName)` storing `{ownerUID, objUID, rv, specHash}` (SHA-256 of canonical desired payload — post-`setNullServiceAccount` for Deployment, canonical labels+annotations+data+type for projections; zero Secret values retained in memory!).
  - `applyFreshMemo` (6 kinds: `source`, `env`, `np`, `svc`, `pdb`, `dep`): skip `direct.Patch(ApplyPatchType)` when `state == Managed` and `(ownerUID, live.UID, live.RV, specHash)` matches; update memo only on `err == nil && failed == nil`.
  - `applyProjection` (3 projections: `-store-creds`, `-store-ca`, `-registry-ca`): skip `direct.Patch(JSONPatchType)` when `snap.state == Managed && snap.controlled` and `(ownerUID, snap.uid, snap.rv, specHash)` matches; record memo on both `Create` and `JSONPatch` success.
  - Evict in `r.forget(worker)` for all entries matching `(workerNS, workerName)` when `worker.UID == "" || entry.ownerUID == worker.UID` (handles `NotFound` where `worker.UID == ""`!).
  - Also evict deleted/recreated child entries inside `refOrSourceToWorkers` (or on `Missing` in `classifyLive`/`classifyMeta`!) so stale entries never accumulate unboundedly.
- **Configurable concurrency (`internal/controller/reconcile.go`, `internal/controller/register.go`, `internal/manager/options.go`, `cmd/manager/main.go`):**
  - Add `ControllerOptionsWithConcurrency(n int)` (keeping `ControllerOptions()` at `1`; default `<= 0` to `1` so zero-value `RuntimeOptions{}` keeps existing tests unchanged).
  - Add `--worker-concurrency` (default `4`, range `1..64`) and `--store-concurrency` (default `4`, range `1..64`). Note ~4x worst-case direct API QPS per controller at default concurrency `4`.
- **Existing tests to update for `RequeueAfter == 0`:**
  - `internal/controller/clusterkey_envtest_test.go:147,181`, `internal/controller/deployment_envtest_test.go:160`, `internal/controller/projection_envtest_test.go:731` (and comments in `internal/manager/clusterkey_test.go:22,80`, `internal/manager/projection_test.go:211`).

### Tests & Mutations (`11.6`)
- `internal/controller/sources_test.go`: `PartialObjectMetadata` owned-`Secret` mapping, `stripValues`, explicit `kind` handling, `NeedLeaderElection() == true`, `registryCA` mapping, child memo eviction.
- `internal/controller/reconcile_test.go`: `ControllerOptionsWithConcurrency` bounds (`<= 0 -> 1`, `4 -> 4`).
- `internal/manager/scale_test.go`:
  - `SkipNameValidation: ptr.To(true)` on standby manager so two managers coexist in one test process.
  - Extend `countingTransport` to count all `PATCH`es (including `direct.Patch`) and record `Accept` headers on `/secrets` and `/configmaps` list/watch.
  - 50 healthy Workers: after convergence, steady-state `PATCH` count is `0` during idle window.
  - Concurrency proof: block **store A**'s probe and assert **store B** still converges `Ready` (exercises `StoreConcurrency=4`); wave of Workers converges cleanly (`WorkerConcurrency=4`).
  - Wire check: every `RefCache` Secret/ConfigMap list/watch sends `Accept` containing `as=PartialObjectMetadata`.
  - Standby manager with `LeaderElect: true` (without lease) opens `0` Secret/ConfigMap watches (`NeedLeaderElection() == true`).
  - Deleting `<name>-cluster-key` on a healthy Worker triggers fast reconcile via owned-`Secret` watch without 60s requeue.
  - Out-of-band edit to managed `Deployment`/`Secret` moves `resourceVersion` and triggers re-apply (memo never hides drift).
- Mutations: return `NeedLeaderElection() == false`, switch `watchSources` back to typed `&corev1.Secret{}`, drop owned-`Secret` branch in `refOrSourceToWorkers`, restore unconditional `requeue = r.projectionDelay()` (caught by direct `RequeueAfter == 0` envtests!), ignore `rv` in `appliedMemo`, drop `specHash` in `appliedMemo`, hardcode `MaxConcurrentReconciles` to `1`.

---

## Verification & Close-Out
- Per commit (`11.4`, `11.5`, `11.6` — coarse commits directly on `main`): `gofmt -l .`, `hack/build.sh`, `hack/lint.sh`, `hack/verify-crds.sh`, `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh`, `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh`, `govulncheck` (after adding `klauspost/compress`), and isolated mutations outside worktree.
- Consolidated Gemini Helium implementation review across `11.4–11.6`.
- Final doc/roadmap sync commit updating `docs/roadmap.md`, `docs/walkthrough/README.md`, `docs/walkthrough/block-11-day2-reliability.md`, `docs/production-readiness.md`, `docs/api-reference.md`, `docs/architecture.md`, `docs/security.md`, `docs/operations.md`, `docs/development.md`, plus remaining `ContractVersion=5` refs.
- Push `origin main` and confirm GitHub Actions CI **10/10** (including `trivy`, `govulncheck`, `gitleaks`, `race`, `coverage`, `kind-e2e`).

---

## Part B Execution Results & Review Close-Out

| Commit | Scope | Verification & Mutations |
| :--- | :--- | :--- |
| `0f0b0d7`, `fbb7031` | Part B plan + revision after 3 plan reviews (API: Mistral 5 Flash `sound with changes`; Cloud-native: Mistral 5 Nano `sound with changes`; Work plan: Gemini 4 Neon `sound with changes`) | All findings accepted and folded in before code edits |
| `5844bbd` | `11.4` (`P0.3`, `R12`): `ContractVersion = 5`, S3 `DeleteObjects`, 16-worker `PurgeGCS` + `TokenCache.Invalidate` + singleflight `401`, `--purge-deadline` | `gofmt`, `build`, `lint` (`0 issues` x2), `verify-crds`, `1.28.3` & `1.35.0` exit `0`; `13/13` mutations killed |
| `9ea0567` | `11.5` (`P0.4`, `R13`): GitLab `/jwt/auth` + `--allowed-bearer-realms`, `--registry-ca-configmap` -> `<worker>-registry-ca`, `zstd` (`klauspost/compress v1.21.0`), resilient `.dockerconfigjson` | `gofmt`, `build`, `lint` (`0 issues` x2), `verify-crds`, `govulncheck` (`No vulnerabilities found.`), `1.28.3` & `1.35.0` exit `0`; `10/10` mutations killed |
| `1a4da52` | `11.6` (`P0.5`, `#12`, `R11`): leader-only `PartialObjectMetadata` `RefCache`, owned-`Secret` watch, `RequeueAfter == 0`, SHA-256 `appliedMemo`, `--worker-concurrency`/`--store-concurrency` (default `4`), `scale_test.go` | `gofmt`, `build`, `lint` (`0 issues` x2), `verify-crds`, `1.28.3` & `1.35.0` exit `0` (`0` steady-state idle PATCHes on 50 Workers); `8/8` mutations killed |
| `597e60d` | Consolidated Gemini Helium implementation review fixes (`c90dbe1..1a4da52`, verdict `sound with changes`: 0 Blocker, 1 High, 1 Medium, 3 Low) | High #1 (`<worker>-registry-ca` classified/projected before `NetworkPolicy`/`Service`/`PDB`/`Deployment`), Medium #2 (`filepath.Clean(dir)` in `loadRegistryCAPool` + `openNonSymlinkDirRoot`), Low #3 (`ForceQuery`/`RawPath`/`EscapedPath()`/port canonicalization), Low #4 (`oci_test.go` symlink/SystemCertPool tests, `deployment_envtest_test.go` foreign `Deployment` NotFound + rotation + `unbound()`, `scale_test.go` `leasePolled` + `WorkerConcurrency > 1`), Low #5 (`math.Ceil`, non-`*http.Transport` error, foreign `memoDelete`, stale comment); `gofmt`, `build`, `lint`, `verify-crds`, `govulncheck`, `1.28.3` & `1.35.0` exit `0`; `6/6` mutations killed across `<appDataDir>/brain/4ebf3c24-1928-4c73-9315-04792a68b110/scratch/mutations-11b-helium.log` (`M2`/`M3`), `mutations-11b-helium-r2.log` (`M4`/`M5`/`M6`; `M1_regca_after_dep` `BUILD_FAILED`), and `mutations-11b-helium-m1.log` (`M1_regca_after_dep` killed) |
| `5dc6fca` | Doc, `ContractVersion=5`, diagram `03`/`06`, and roadmap sync | GitHub Actions `ci` `52174058214` (10/10 green, `kind-e2e` 14 PASS / 2 SKIP / 0 FAIL) and `pages` `52174058223` (2/2 green) |

## Block 11 PM Review & `v0.2.0` Release-Gate Close-Out (`release/v0.2.0`)

- **5 parallel Mistral 5 Flash (`thinking: max`) audits** covered `11.4` Purge, `11.5` OCI Stager + `R10`, `11.1–11.3 & 11.6` Controller, Docs & Release Readiness, and `v0.1.0 (73f193f) -> v0.2.0 (1585dfa)` Upgrade & Release safety:
  - Code audits: `ready with minor fixes` (0 Blocker / 0 High / 0 Major); caught `PREV_COMMIT` defaulting to absent `fe041ca` instead of `73f193f` (`v0.1.0`) in `hack/e2e-kind.sh:47`.
  - Docs audit: `not ready` (missing `CHANGELOG.md`, 6 new flags undocumented in `install.md`/`api-reference.md §8`/`operations.md`, stale `development.md:107,111,160`, `production-readiness.md`, `security.md:24`, `business-value.md:55`, `README.md`, `docs/site/index.html`, pre-squash SHA disclaimers).
- **Block-11 PM review (Gemini 4 Neon, `thought_level: high`):** verdict **`SOUND WITH MINOR DOC & CI-UPGRADE FIXES`** — Go implementation `v0.2.0`-ready, zero CRD/RBAC drift, `ContractVersion = 5` verified. Adopted 3 process corrections for Block 12 in [README.md](README.md): (1) whole-doc contradiction sweep before close-out, (2) 1-line pre-squash SHA mapping note when squashing, (3) `PREV_COMMIT` ancestry check (`git merge-base --is-ancestor`).
- **Close-out fixes applied on `release/v0.2.0`:** `PREV_COMMIT` -> `73f193f` (`v0.1.0`) + `test/e2e/matrix_test.go` strings; `CHANGELOG.md` created with `v0.1.0 -> v0.2.0` upgrade notes; `docs/api-reference.md §8`, `docs/install.md`, `docs/operations.md`, `docs/production-readiness.md`, `docs/development.md`, `docs/security.md`, `docs/business-value.md`, `docs/roadmap.md`, `README.md`, `docs/site/index.html`, `AGENTS.md`, and `docs/walkthrough/README.md` reconciled.

**Open items carried forward:**
- Pre-existing default-store deletion interleaving in `binding_envtest_test.go:600-655` (outside `#20`; accepted `v1alpha1` limit, assigned to `14.1`).
- Deferred non-blocking code/test polish to Block 12 (`12.6`+): `gcs.go` `ExpiresIn` overflow clamp, `TokenCache.Token` cold-fetch singleflight, `refChangedPredicate` `e.IsInInitialList` startup optimization, structured `Details.Causes` error classification, `role_test.go` parallel teardown flake, `hack/render-install.sh` optional flags (`12.7`), and extra Purge/WWW-Authenticate unit tests.
- `12.2` remaining Wrangler DX items (allowlist expansion, trailing `/` normalization on `assets.directory`, gating `MinCompatibilityDate` on `secrets_store_secrets`).
- Future image-publishing automation (`preview-images.yml`) tracked under roadmap `13.4` (GHCR currently serves `v0.1.0`).
- External/cloud gates `#3` (caller-repo GHCR / real `gs://`), `#4` (`v1beta1`), `#14` (VAP), `#15` (`storeUID`), `#16` (multi-release upstream `workerd` matrix), `#21` (published release-to-release manager upgrades; partial live `v0.1.0 -> v0.2.0` proof activated via `PREV_COMMIT=73f193f`), and `R7` (EKS Pod Identity / GKE WI).
