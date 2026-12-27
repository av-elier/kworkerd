# Block 6 — Environment and secrets overlay

This file records Block 6 of [roadmap.md](../roadmap.md) (rows 6.1 to 6.3) under the Working Loop of [README.md](README.md). Branch `block-6` starts from `1dfa83b` (Block 5 close-out).

## Reviewer assignment update (2026-12-22)

At the start of Block 6 (2026-12-22), the user replaced Gemini 4 Neon (`gemini-4-neon`) with **Gemini Helium Extra** (`gemini-helium`, `thought_level: xhigh`) for the work-plan review and the project-manager review. During Block 6 Step 6.3 (2026-12-25), the user returned both the work-plan review and the project-manager review back to **Gemini 4 Neon** (`gemini-4-neon`). Updated in `~/.vibe/knowledge/kcelld.md` and [README.md](README.md).

## Entry audit (after the close-out of Block 5, at `1dfa83b`)

An audit of the process and of the roadmap plan only: no code, test, or manifest was changed. It read the close-out of Block 5, the roadmap, the Working Loop, `docs/architecture.md`, `docs/api-reference.md`, `docs/development.md`, `api/v1alpha1/worker_types.go`, `internal/controller/{rbac,sources,indexes,worker,deployment,rollout,conditions,register,storestatus,projection}.go`, `internal/manager/manager.go`, `internal/stagercontract/contract.go`, `internal/stager/{inline,wrangler,oci}.go`, `cmd/stager/main.go`, `test/manifests/rbac_test.go`, and `examples/worker-inline-do.yaml`, and ran an empirical `secrets_store_secrets` probe against the pinned `workerd` image.

Record defect fixed by this audit: the Block 5 close-out commit SHA (`1dfa83b`) replaced the placeholder line in [block-05-stager.md](block-05-stager.md).

### Open items of Blocks 1 to 5

Every open item carried from Blocks 1 to 5, with its owner.

| Item | From | Owner | Touches Block 6 |
| :--- | :--- | :--- | :--- |
| `vars` overlay merge (`configMapRefs`, `spec.env.vars`, `secretRefs`), `prefix`/`keys[].as` names, and within-precedence duplicates (`BindingNameConflict`) | Block 5 entry audit (moved from 5.2) | `6.1` | yes: Step 6.1 |
| R1 `secrets_store_secrets` env-var mismatch (`workerd serve --help` says `<NAME>` vs docs `WORKERD_SECRET_<NAME>`) | Block 4 (R1 spike) | `6.2` | yes: probed below; Step 6.2 |
| Missing-object `ReferenceNotFound` checks (`otlpHeadersSecretRef`, `pullSecretRefs`, `configMapRefs`, `secretRefs`, `secretsStoreRefs`, `serviceAccountName`) & `stagerImage` visibility decision in `status.reconciledRevision` | Block 4 (Step 4.4), Block 5 (Step 5.4) | `6.3` (decision at entry) | yes: Step 6.3 |
| One rollout of every `Worker` after loss of `kworkerd-hmac-key` (test) and its operations runbook | Block 2 (Step 2.1; restored in Block 5 entry audit) | `6.3` (test), `9.3` (runbook) | yes: test in Step 6.3 |
| `index.docker.io/...` reference host normalization (`oras-go/v2` `ref.Host()` leaves `index.docker.io` un-normalized) | Block 5 (Step 5.4, Helium nit) | `6.1` (Decision #4) | yes: Step 6.1 (plus `docker.io` and `:443`) |
| `purge` subcommand reusing `checkContractFlag` (D6) and `purge` contract tests | Block 5 (Step 5.3) | `7.2` | no |
| `NetworkPolicy` enforcement, `:7000` negative tests, kubelet `:7000/ready` probe, manager API-server `NetworkPolicy` traffic, `OwnerReferencesPermissionEnforcement`, and kind CI inline happy path | Blocks 2–4, Step 5.5 | `8.1` (or user earlier on enforcing cluster) | no |
| Full kubelet `ImagePullBackOff` backoff, real GitHub Actions `release-oci-bundle.yml` GHCR image, 20s silent-store latency bound, and `gs://`/custom CA/OTEL on live `workerd` | Blocks 3–4, Block 5 (Step 5.5) | `8.2` (real GCS needs cloud account) | no |
| Pre-existing CRD `spec.source.oci.reference` uppercase regex (`^[a-zA-Z0-9]`) | Block 5 (Step 5.4, Flash note) | Future API cleanup (Block 8/9) | no |
| Remote CI run, `go test -race` (no C compiler on host), and Linux `make` targets + `+x` mode of `hack/*.sh` | Blocks 1–4 | the user (with remote CI) | no |
| `status.lastProbedAt` remains unwritten in `v1alpha1` | Block 3 (Step 3.2) | none (design decision) | no |
| `README.md` `## Demo` still describes Block 2 output | Block 5 close-out | `9.3` (with `hack/demo.sh`) | no |
| Windows `podman-machine-default` 2 GiB memory note (WSL `FedoraLinux-43` podman has `14897 MiB` free RAM in Step 5.5 Run 4; Windows machine stays untouched) | Block 1 / Block 2 close-out | the user (historical; k3d runs in WSL) | no |

### Empirical entry probe: `secrets_store_secrets` (`<scratch>/probe-6-entry-secrets.log`)

Ran against pinned `cloudflare/workerd@sha256:21173d88ca2c990bfc90e8fa5e3d12ce9d782d6af1811f0a4e5f262adf6d622d` (`workerd 2026-12-17`) in WSL `FedoraLinux-43` (`podman`, `--user 65532:65532`, `--read-only`, `--entrypoint /usr/local/bin/workerd`, `--network=host`):

- **`WORKERD_SECRET_` prefix was removed upstream.** Passing `WORKERD_SECRET_API_TOKEN=ws-tok` returned `Error: Secret "api-token" not found` and logged:
  `env.API_TOKEN: API_TOKEN is not set (WORKERD_SECRET_API_TOKEN is set; the WORKERD_SECRET_ prefix was removed); "api-token" is not found`.
- **Bare `<NAME>` works and wins over `WORKERD_SECRET_<NAME>`.** Passing `API_TOKEN=bare-tok` (alone or alongside `WORKERD_SECRET_API_TOKEN=ws-tok`) returned `{"ok":true,"val":"bare-tok"}`.
- **Normalization is 1:1 non-alphanumeric → `_` (no collapsing, no leading/trailing trimming):**
  - `"api-token"` → `API_TOKEN`
  - `"my..dot--key"` → `MY__DOT__KEY` (not `MY_DOT_KEY`)
  - `"db.pass"` → `DB_PASS`
  - `"-lead_trail-"` → `_LEAD_TRAIL_` (not `LEAD_TRAIL`)
  - `"123num"` → `123NUM` (accepted by `workerd`, though Kubernetes `EnvVar.Name` requires a valid `C_IDENTIFIER` or non-digit leading character; check in Step 6.2 plan!)
- **Missing env vars do not crash startup.** `workerd` starts, logs `env.API_TOKEN: API_TOKEN is not set; "api-token" is not found`, and `env.API_TOKEN.get()` rejects with `Error: Secret "api-token" not found`.

### Is the roadmap plan of Block 6 right?

The three rows (`6.1`, `6.2`, `6.3`) fit the architecture, with seven concrete gaps against what Blocks 1–5 built:

1. **Cluster-wide `Secret` read RBAC is still refused.** `internal/controller/rbac.go` has no cluster-wide `get;list;watch` on `secrets`, and `test/manifests/rbac_test.go` keeps them in `refused` (`default` and `kworkerd-controller`). Without cluster-wide `Secret` read, `6.2` cannot enumerate keys when `keys[]` is omitted or detect normalized collisions, and `6.3` cannot check `ReferenceNotFound` on `Secret`s or watch/digest their `resourceVersion`. Keeping `Client.Cache.DisableFor: [&corev1.Secret{}]` on `r.client` and watching through a dedicated value-stripping cache (mirroring `SourceCache` in Block 3.3, dropping `Data`, `StringData`, and `Annotations`) satisfies roadmap D3.
2. **`serviceaccounts` `get` RBAC is missing.** `api-reference.md` §7 includes `serviceAccountName` under `ReferenceNotFound`, but `internal/controller/rbac.go` has no `get` rule on `serviceaccounts` (`refused` only forbids `create`).
3. **`WORKERD_SECRET_` prefix removal creates an env-var collision risk.** `docs/architecture.md`, `docs/api-reference.md`, `docs/roadmap.md`, `api/v1alpha1/worker_types.go`, generated CRD descriptions, and `examples/worker-inline-do.yaml` still document `WORKERD_SECRET_<NAME>`. Because `workerd 2026-12-17` reads bare `<NAME>`, an unguarded `secretsStoreRefs` entry named e.g. `workerd-cluster-bucket`, `pod-ip`, `ssl-cert-file`, `aws-endpoint-url`, or `otel-exporter-otlp-headers` would shadow operator-managed runtime env vars unless Step 6.2 rejects reserved names/prefixes with `BindingNameConflict`.
4. **The stager reads no API object in `6.1`.** `BuildDeployment` must mount every `configMapRefs[]` and `secretRefs[]` as read-only volumes (setting `Optional` from `ref.Optional`) into `stage` only, pass the overlay structure (precedence order, `spec.env.vars`, `prefix`, `keys[].key`/`as`, `optional`, volume paths) without putting any `Secret` value in CLI args, env, or logs, and bump `stagercontract.ContractVersion` from `2` to `3` so an older stager exits `20` (`StagerContractMismatch`).
5. **Controller-side vs pod-derived `InputsReady`.** `worker.go` currently clears `InputsReady` whenever `inputsCond == nil && (desired == 0 || inspected)`. Once `6.2`/`6.3` write controller-side `InputsReady=False` (`ReferenceNotFound`, `BindingNameConflict`) before applying the `Deployment`, the reconciler must avoid clearing controller-side failures via `inspectPods` and settle when `InputsReady=True` is emitted (`api-reference.md` §6).
6. **`computeReconciledDigest` covers source and images only.** `rollout.go` must be extended in `6.3` to hash `spec.env.vars`, resolved overlay refs (`configMapRefs`, `secretRefs`, `secretsStoreRefs`), and `otlpHeadersSecretRef` using object `UID` + `resourceVersion` (no values, D3).
7. **`prefix` concatenation semantics are unspecified.** `docs/api-reference.md` §3.3 says `prefix` is prepended; the CRD patterns (`^[A-Za-z_][A-Za-z0-9_]*$` for `configMapRefs`/`secretRefs`, `^[A-Za-z0-9_-]+$` for `secretsStoreRefs`) permit a trailing `_` or `-`, so literal concatenation (`prefix + keyName`, matching Kubernetes `envFrom.prefix`) needs to be recorded explicitly.

### Entry decisions (decided for production OSS quality)

The user delegated all four entry decisions with the criterion: pick the production-ready OSS design, and postpone anything that would be a temporary workaround.

| # | Question | Decision | Rationale |
| :--- | :--- | :--- | :--- |
| 1 | Cluster-wide `Secret` read RBAC (+ `serviceaccounts` `get`) for `6.2`/`6.3` | **Grant in Block 6.3 (amended at Step 6.2):** cluster-wide `get` on `""/secrets` moves forward into Step 6.2 (required for `secretsStoreRefs` resolution & type/ownership checks); `list;watch` on `""/secrets` and read-only `get` on `""/serviceaccounts` stay in Block 6.3 (keeping `r.client` `DisableFor: [&corev1.Secret{}]` and watching through a dedicated value-stripping cache that drops `Data`, `StringData`, and `Annotations` per D3) | Permanent design required by D2/D3, `architecture.md:137`, `development.md:83`, and `api-reference.md:210`; enables `secretsStoreRefs`, `ReferenceNotFound`, and rotation watches with zero Secret values cached. |
| 2 | `secrets_store_secrets` bare `<NAME>` & reserved env-var guard | **Switch in Block 6.2:** bare `<NAME>` (1:1 upper-cased, non-alphanumeric → `_`, matching `probe-6-entry-secrets.log`), sync CRD comments/docs/examples, and reject reserved operator/runtime env-var names/prefixes and non-`C_IDENTIFIER` names (e.g. leading digits) with `BindingNameConflict` | Permanent fix matching upstream `workerd 2026-12-17` and preventing tenant `secretsStoreRefs` from shadowing `WORKERD_*`, `AWS_*`, `GOOGLE_*`, `OTEL_*`, `SSL_*`, `POD_IP`, `LD_*`, proxy, or loader env vars. |
| 3 | `stagerImage` visibility in `status.reconciledRevision` | **Keep unchanged** (3 fields: `sourceDigest`, `workerdImage`, `updatedAt`; zero CRD change) | `--stager-image` is already covered by `sourceDigest` and visible in `Deployment` init-container spec and manager startup logs; avoids unnecessary CRD expansion. |
| 4 | `prefix` concatenation & `index.docker.io` cleanup | **Literal concatenation** (`prefix + name`, no implicit separator) and **fold `index.docker.io` host normalization into Step 6.1** | Matches Kubernetes `envFrom.prefix` and CRD patterns (`^[A-Za-z_][A-Za-z0-9_]*$`, `^[A-Za-z0-9_-]+$`); fixes a real Docker Hub pull bug in `oci.go` with minimal scoped diff. |

### Proposed steps

| Step | Roadmap row | Notes |
| :--- | :--- | :--- |
| 6.1 | `6.1` | `vars` overlay inside `cmd/stager` (`configMapRefs`, `spec.env.vars`, `secretRefs`), `prefix`/`keys[].as`, within-level duplicate `BindingNameConflict`, `BuildDeployment` read-only `stage` mounts, `ContractVersion = 3`, and Docker Hub host normalization (`docker.io`, `index.docker.io`, `:443`) |
| 6.2 | `6.2` | `secretsStoreRefs` bare `<NAME>` injection, key enumeration via `Direct()`, reserved env-var guard, normalized-name collision `BindingNameConflict`, doc/CRD/example sync |
| 6.3 | `6.3` | Cluster-wide `Secret` read RBAC (+ `serviceaccounts` `get`), value-stripping `Secret` watch cache + `ConfigMap` watch cache, `ReferenceNotFound` `InputsReady`, `sourceDigest` HMAC over overlay refs (`UID` + `resourceVersion`), canary Secret test, HMAC-key-loss one-rollout-per-`Worker` test |
| 6.4 | — | k3d verification run for Block 6: live `vars` overlay precedence & `secretRefs`, live `secretsStoreRefs` on `workerd`, `ReferenceNotFound`, canary Secret scan (logs/status/metrics), Secret rotation rollout, HMAC key loss single rollout, RBAC `can-i`, PSS, GC, kubeconfig integrity |

### Probes the plans need (Working Loop rule 1)

- Step 6.1: `workerd 2026-12-17` handling of `vars` types/empty strings and `stage` manifest passing; Kubernetes `1.28.3`/`1.35.0` `VolumeSource` `Optional` behavior and volume-count/name-length limits for 50-char `Worker` names.
- Step 6.2: Kubernetes `EnvVar.Name` validation on `1.28.3`/`1.35.0` (e.g. `123NUM` / leading `_`), and `workerd 2026-12-17` behavior when a `Secret` key is empty string `""`.
- Step 6.3: `controller-runtime` dedicated value-stripping `Secret` watch cache (`cache.New` with `DefaultTransform` + `WatchesRawSource`) alongside `Client.Cache.DisableFor: [&corev1.Secret{}]`, and `SubjectAccessReview` on `secrets` + `serviceaccounts` with `OwnerReferencesPermissionEnforcement` note.

### Block 6 process reminders (from Block 5 close-out & [README.md](README.md))

- Put `Reviewed commit: <sha>` body trailer on **all** review-response commits (including plan revisions and k3d results corrections).
- Echo every silent k3d runner assertion to its step transcript, isolate-probe `curl`/port-forward helpers before Run 1, and rebuild ephemeral test images unconditionally in Step 02 when absent.
- Close each step with the 3-line checklist (`Step X.Y commits:`, full scratch paths for fix-mutation logs, and `docs/api-reference.md` §7 check for any new controller validation guard).
- Always rerun the full `1.28.3` + `1.35.0` `./hack/test.sh` matrix on the exact tree of an implementation commit after any post-mutation test tightening.

## Step 6.1 — `vars` overlay (`configMapRefs`, `spec.env.vars`, `secretRefs`), `prefix`/`keys[].as`, within-level duplicate `BindingNameConflict`, and `index.docker.io` host normalization (roadmap 6.1)

### Plan (revised after three plan reviews)

#### 1. Pre-plan probes

- **`<scratch>/probe-6-1.log`** (`workerd 2026-12-17`, `4e066acbb49c`; image ID/command recorded here, not echoed inside the log text):
  - String values in `wrangler.json` `vars` survive verbatim, including `""`, `"42"`, `"overwritten"` (replacing a number/object), leading-underscore key `_UND`, and special characters `a"b\c\nd$e</script>✓`, while untouched `KEEP_NUM: 123` stays JSON `number`.
  - The final case (`leading underscore & non-ascii var key (expect fail)` in `probe-6-1.log:14`) was cancelled before exiting (no `timeout` wrapper); not claimed as a result.
- **`<scratch>/probe-6-1-k8s.log`** (`envtest 1.28.3` and `1.35.0`, isolated temp copy):
  - `ConfigMap` keys `..foo`, `.`, `..`, and `a/b` are rejected on both `1.28.3` and `1.35.0`; `api-token`, `db.url`, `_ok`, and `123` are accepted; `KeyToPath.Path` rejects `..foo` and accepts `.hidden`. (`""` and `len > 253` follow Kubernetes `IsConfigMapKey` validation rather than the probe.)
  - `64` optional item-mapped volumes (`32` `ConfigMap` + `32` `Secret`, `defaultMode: 0o400`, `optional: true`, `items: [{key, path}]`) are accepted on both `1.28.3` and `1.35.0`.
  - `Secret` with non-UTF-8 bytes (`0xff, 0xfe`) is accepted by the API server on both versions.
  - `EnvVar.Name` `"123NUM"` (recorded here for Step 6.2) is **rejected on `1.28.3`** and **accepted on `1.35.0`** (`API_TOKEN`, `_LEAD_TRAIL_`, `MY__DOT__KEY` accepted on both).
- **`<scratch>/probe-6-1-k8s-vols.log`** (`envtest 1.28.3` and `1.35.0`, isolated temp copy):
  - Worst-case combined pod (`total volumes=103`, `stageMounts=99`: 7 base + 32 `pullSecretRefs` + 32 `configMapRefs` + 32 `secretRefs`, `defaultMode: 0o400`, `optional: true`, `items`) is accepted on both `1.28.3` and `1.35.0` (`err=<nil>`).
- **Unprobed assumptions (verified live in Step 6.4 k3d on real kubelet):** `optional: true` vs `false` (with and without `items:`) when an object is missing or lacks one named key (noting required missing refs/keys are stopped by kubelet before `stage` runs until Step 6.3 adds `ReferenceNotFound`), real kubelet `..data/` layout for nested `env-refs/cm/0000` and `env-refs/sec/0000`, `defaultMode: 0o400` reads with `FSGroup: 65532` under `restricted` PSS, and live combined volume count.

#### 2. Scope, design & earlier-block files touched

**Zero CRD changes (`api/kworkerd.io/v1alpha1/` untouched) and zero RBAC changes (`config/rbac/role.yaml` untouched; `configmaps` already grants `get;list;watch;create;patch;delete`, and `stage` reads mounted `Secret`s via kubelet).**
**Scope boundary note:** Step 6.1 hashes the non-secret `overlay.json` (spec-level refs, `vars`, `prefix`, `keys`, `optional`, ordering) into `reconciledRevision`; rotating a referenced ConfigMap/Secret's *content* rolls pods starting in Step 6.3 (`UID` + `resourceVersion`). Bumping `ContractVersion` `2 -> 3` rolls every fleet once even without overlay (stager image must be upgraded with or before the controller).

**Earlier-block files touched** (named per Working Loop rule for the work-plan reviewer):
- Block 2/4: `internal/controller/conditions.go`, `internal/controller/deployment.go`, `internal/controller/rollout.go`, `internal/controller/worker.go` (plus `deployment_test.go`, `rollout_test.go`, `deployment_envtest_test.go`).
- Block 5: `internal/stagercontract/contract.go` (plus `contract_test.go`), `cmd/stager/main.go` (plus `main_test.go`), `internal/stager/inline.go`, `internal/stager/oci.go` (plus `oci_test.go`).

**Design:**

1. **Shared contract (`internal/stagercontract/contract.go`):**
   - Bump `ContractVersion` from `2` to **`3`** (adding overlay flags; older stagers exit `20` `StagerContractMismatch` while old `ReplicaSet` keeps serving under `maxUnavailable: 0`).
   - Add flag constants: `FlagEnvOverlayDir = "env-overlay-dir"` and `FlagEnvRefsDir = "env-refs-dir"`.
   - Add shared caps (enforced by controller `resolveResources` as `InvalidResources` and by `internal/stager` as defense-in-depth):
     - `MaxConfigMapRefs = 32`
     - `MaxSecretRefs = 32`
     - `MaxEnvRefKeys = 256` (max keys per ref in `ref.Keys` and max directory entries read per mounted ref)
     - `MaxEnvOverlayEntries = 1024` (max total imported entries across `configMapRefs` + `secretRefs` + `spec.env.vars`)
     - `MaxBindingNameLen = 256` (bytes; enforced on `prefix`, `keys[].as`, `vars` keys, and resulting `prefix + baseName`)
     - `MaxEnvOverlayBytes = 512 << 10` (512 KiB for serialized `overlay.json`, safely under Kubernetes' 1 MiB `ConfigMap` limit)
     - `MaxEnvOverlayTotalBytes = 2 << 20` (2 MiB raw bytes across `configMapRefs` + `secretRefs`; worst-case 6× JSON escaping stays ~12 MiB, well inside `StageMemoryMargin = 32 MiB`)
   - Add shared `overlay.json` wire types (pure stdlib JSON, zero k8s imports):
     - `EnvOverlay{Vars map[string]string, ConfigMapRefs []EnvRefSpec, SecretRefs []EnvRefSpec}`
     - `EnvRefSpec{Subdir string, Optional bool, Prefix string, Keys []EnvKeyMapping}` (`Subdir` is relative `"cm/0000"`..`"cm/0031"` or `"sec/0000"`..`"sec/0031"`, never an absolute path)
     - `EnvKeyMapping{Key string, As string}`
   - Add `ValidConfigKey(key string) bool`: matches `^[-._a-zA-Z0-9]+$`, non-empty, `len <= 253`, not `"."`, not `".."`, and `!strings.HasPrefix(key, "..")`.

2. **Controller overlay ConfigMap & pod template (`internal/controller/{conditions,deployment,worker,rollout}.go`):**
   - Add `ComponentEnv = "env"` (`conditions.go`), `EnvOverlayMountPath = "/var/run/kworkerd/env"`, `EnvRefsMountPath = "/var/run/kworkerd/env-refs"`, `EnvOverlayFileName = "overlay.json"`, and `EnvOverlayConfigMapName(worker) = worker.GetName() + "-" + ComponentEnv` (max 54 chars `<= 63`).
   - `hasVarsOverlay(worker *v1alpha1.Worker) bool`: true iff `worker.Spec.Env != nil && (len(Vars) > 0 || len(ConfigMapRefs) > 0 || len(SecretRefs) > 0)`. (All `Env`, `Optional`, `Prefix`, and `As` accesses nil-check pointers; `ref.Optional == nil` maps to `false`.)
   - `encodeEnvOverlay(worker *v1alpha1.Worker) (string, error)`: builds and deterministically marshals `stagercontract.EnvOverlay` (`json.Marshal` sorts map keys and preserves slice order; zero `Secret` values ever touch it). Called once inside `resolveResources` and stored as `envOverlayJSON string` on `resolvedResources` (so `BuildEnvOverlayConfigMap`, `computeReconciledDigest`, and `BuildDeployment` never re-marshal).
   - `BuildEnvOverlayConfigMap(worker *v1alpha1.Worker, overlayJSON string, scheme *runtime.Scheme) (*corev1.ConfigMap, error)`: builds fresh `ConfigMap/<name>-env` (`data["overlay.json"] = overlayJSON`, `own(..., ComponentEnv, scheme)`).
   - `resolveResources(worker *v1alpha1.Worker) (resolvedResources, error)` (returns `FleetAvailable=False/InvalidResources`, synced to `docs/api-reference.md` §7 in the same commit):
     - `len(configMapRefs) <= stagercontract.MaxConfigMapRefs`
     - `len(secretRefs) <= stagercontract.MaxSecretRefs`
     - every `ref.Keys` length `<= stagercontract.MaxEnvRefKeys`
     - every `keys[].key` satisfies `stagercontract.ValidConfigKey`
     - `prefix`, `keys[].as`, `spec.env.vars` keys, and statically known `prefix + baseName` lengths `<= stagercontract.MaxBindingNameLen`
     - `len(spec.env.vars) <= stagercontract.MaxEnvOverlayEntries`
     - encoded `overlay.json` length `<= stagercontract.MaxEnvOverlayBytes`
   - Extract `func (r *WorkerReconciler) applyConfigMap(ctx context.Context, worker *v1alpha1.Worker, cm *corev1.ConfigMap) (*v1alpha1.Condition, error)` from `worker.go:349-371` (encapsulating `applyFresh`, `binaryData` retry, and `foreignSourcePaths` cleanup) and reuse for both `<name>-source` and `<name>-env`.
   - `reconcileFleet` (`worker.go`): right after `<name>-source`, if `hasVarsOverlay(worker)` build and `applyConfigMap` `<name>-env`; else `deleteManaged` `<name>-env` (`deleteManaged` returns `nil` without error for both absent and `Foreign` objects; enabling `spec.env` against a `Foreign` `<name>-env` reports `FleetAvailable=False/ForeignObject`).
   - `computeReconciledDigest(holder *hmackey.Holder, worker *v1alpha1.Worker, opts RuntimeOptions, envOverlayJSON string) (string, error)` (`rollout.go`): when `envOverlayJSON != ""`, appends `"env", envOverlayJSON` to `parts` so editing `spec.env.vars`, `prefix`, `keys`, `optional`, or ref ordering rolls the `Deployment` immediately (empty string leaves existing non-overlay digests unchanged).
   - `BuildDeployment` (`deployment.go`):
     - When `hasVarsOverlay(worker)`: mount `<name>-env` (`ConfigMapVolumeSource`, `ReadOnly: true`) on **`stage` only** at `/var/run/kworkerd/env` and append `--env-overlay-dir=/var/run/kworkerd/env`.
     - When `len(configMapRefs) > 0 || len(secretRefs) > 0`: mount each `ConfigMap` (`env-cm-%d`, `Optional`, `Items: [{Key, Path: Key}]` when `len(Keys) > 0`) at `/var/run/kworkerd/env-refs/cm/%04d` and each `Secret` (`env-sec-%d`, `DefaultMode: 0o400`, `Optional`, `Items` when `len(Keys) > 0`) at `/var/run/kworkerd/env-refs/sec/%04d`, **read-only on `stage` only** (never on `workerd`), and append `--env-refs-dir=/var/run/kworkerd/env-refs`.
   - `register.go`: owned `<name>-env` `ConfigMap` is already covered by `Owns(&corev1.ConfigMap{}, builder.OnlyMetadata)`.

3. **Stager CLI & `vars` overlay engine (`cmd/stager/main.go`, `internal/stager/{overlay,inline,oci}.go`):**
   - `cmd/stager/main.go`:
     - Add `FlagEnvOverlayDir` and `FlagEnvRefsDir` to `stageValueFlags` using `onceStringFlag` (forbids duplicates). Valid in **both** inline and OCI modes (update inline allowed-flag check).
     - Reject `envOverlayDir.set && envOverlayDir.val == ""`, `envRefsDir.set && envRefsDir.val == ""`, and `envRefsDir.set && !envOverlayDir.set` with `ExitUsage (2)`.
     - Forward `EnvOverlayDir: envOverlayDir.val` and `EnvRefsDir: envRefsDir.val` into both `stager.InlineOptions` and `stager.OCIOptions` (adding both fields to each struct).
     - Update `--help` usage line.
   - `internal/stager/inline.go`:
     - Add `openPinnedNonSymlinkRoot(dir, label string) (*os.Root, error)`: calls `openNonSymlinkDirRoot` (rejecting symlink/non-dir overlay root via `os.Lstat`!) then `pinOptionalDataRoot` (preserving only kubelet's explicit `..data` pin).
     - Enforce `opts.AppDirSizeLimit <= stagercontract.MaxAppDirSizeLimit` in `StageInline` (matching `oci.go:115`).
   - `internal/stager/overlay.go` (pure stdlib + `internal/stagercontract`; **every error is a `*stagercontract.StagerError` with a fixed constant message — zero key names, paths, or values ever echoed**):
     - `loadEnvOverlay(overlayDir string) (stagercontract.EnvOverlay, error)`:
       - Open `overlayDir` via `openPinnedNonSymlinkRoot(overlayDir, "env-overlay-dir")` (rejects symlink root and pins kubelet's optional `..data` symlink).
       - `ovRoot.Lstat("overlay.json")` rejecting symlink/non-regular file (`ExitFailed = 1`).
       - `readRegularBounded(ovRoot, "overlay.json", stagercontract.MaxEnvOverlayBytes, "overlay.json")`, **remapping any error (including oversize `ExitBundleTooLarge`) to `ExitFailed (1)`** with fixed message `"overlay.json exceeds size limit or cannot be read"` (mirroring `auth.go:115-118`).
       - Require `utf8.Valid(raw)` before JSON parsing (`ExitFailed = 1`).
       - `checkStrictJSON(raw, "overlay.json")` (rejects duplicate keys, depth `> 100`, trailing data; `ExitFailed = 1`).
       - Decode with `dec.DisallowUnknownFields()` into `stagercontract.EnvOverlay` (`ExitFailed = 1`).
       - Enforce `len(ConfigMapRefs) <= MaxConfigMapRefs`, `len(SecretRefs) <= MaxSecretRefs`, `len(Vars) <= MaxEnvOverlayEntries`.
     - `applyEnvOverlay(cfg map[string]any, overlay stagercontract.EnvOverlay, envRefsDir string, sizeLimit int64) (bool, error)`:
       - Precedence: `wrangler.json` `vars` < `configMapRefs` < `spec.env.vars` < `secretRefs`.
       - Raw-byte budget: `maxOverlayTotalBytes := min(sizeLimit, stagercontract.MaxEnvOverlayTotalBytes)` (no multiplication, zero overflow, zero OOM). Track cumulative raw bytes via `addChecked` (`extract.go:32`); overflow returns `ExitBundleTooLarge (12)`. Track total imported entries across all three sources against `MaxEnvOverlayEntries` (`ExitFailed = 1`).
       - Require `envRefsDir != ""` when `len(ConfigMapRefs) > 0 || len(SecretRefs) > 0` (`ExitUsage = 2`). Open `envRefsDir` once via `openNonSymlinkDirRoot`.
       - Helper `readRefGroup(envRefsRoot, kind, refs, sizeLimit, &totalBytes, &totalEntries)`:
         - Skip opening `kind` (`"cm"` / `"sec"`) directory if `len(refs) == 0`.
         - Open `kind` subdir checking `Lstat` non-symlink dir; close after group finishes.
         - Maintain one `seen := map[string]struct{}{}` and `seenSubdirs := map[string]struct{}{}` for the entire group (one precedence level).
         - For each `ref`:
           - Validate `ref.Subdir` matches `^<kind>/[0-9]{4}$` and is not duplicated (`ExitFailed = 1`).
           - Validate `ref.Prefix` (if non-empty) satisfies `len <= MaxBindingNameLen` and `bindingNamePattern.MatchString` (`ExitBindingNameConflict = 11`).
           - Validate `len(ref.Keys) <= MaxEnvRefKeys` (`ExitFailed = 1`).
           - Open ref subdir via `openPinnedSubRoot(kindRoot, idxStr, "env ref directory")`; close `subRoot` at the end of the loop iteration (never `defer` inside loops). Missing ref subdir returns `ExitFailed (1)` (kubelet mounts an empty directory for missing `optional: true` objects).
           - Determine key list:
             - If `len(ref.Keys) > 0`: reject duplicate `km.Key` (`ExitFailed = 1`), validate `ValidConfigKey(km.Key)` (`ExitFailed = 1`). Call **`subRoot.Lstat(km.Key)` before `readRegularBounded`**: on `errors.Is(err, os.ErrNotExist)`, skip if `ref.Optional` else return `ExitFailed (1)`; on any other error, symlink (`ModeSymlink`), or non-regular file (`!IsRegular()`), return `ExitFailed (1)`. Base name is `km.As` if non-empty else `km.Key`.
             - If `len(ref.Keys) == 0`: open `"."` and call `f.ReadDir(MaxEnvRefKeys + 1)` (bounded listing!); if `len(entries) > MaxEnvRefKeys`, return `ExitFailed (1)`. Sort explicitly with `sort.Slice` (`auth.go:67`). For each entry, call `subRoot.Lstat(name)` rejecting symlinks/directories/non-regular files (`ExitFailed = 1`). Base name is `name`.
           - Target binding name = `ref.Prefix + baseName` (**literal concatenation**, no implicit separator, Decision #4).
           - Validate `len(target) <= MaxBindingNameLen` and `bindingNamePattern.MatchString(target)` (`ExitBindingNameConflict = 11`).
           - Reject duplicate `target` within the same precedence level (`ExitBindingNameConflict = 11`).
           - Check `totalEntries < MaxEnvOverlayEntries` and increment (`ExitFailed = 1`).
           - Read bytes via `readRegularBounded(subRoot, key, maxOverlayTotalBytes, "env overlay entry")`; add `int64(len(rawBytes))` to `totalBytes` via `addChecked(..., maxOverlayTotalBytes)` (`ExitBundleTooLarge = 12`).
           - Reject invalid UTF-8 (`!utf8.Valid(rawBytes)`) with `ExitFailed (1)`.
           - Preserve exact string bytes (including `""` and trailing `\n`; no trimming).
       - For `overlay.Vars`: validate every key satisfies `len <= MaxBindingNameLen` and `bindingNamePattern.MatchString` (`ExitBindingNameConflict = 11`), counting against `MaxEnvOverlayEntries`.
       - If no overlay entries were produced across all three sources, return `(false, nil)` (leaving `cfg["vars"]` untouched).
       - Otherwise copy/create `vars` map in `cfg` and write `configMapRefs`, then `overlay.Vars`, then `secretRefs` in order (higher level overrides lower level, including replacing non-string `wrangler.json` `vars`).
   - `StageInline` (`inline.go`): validate `EnvOverlayDir`/`EnvRefsDir` flags (`EnvRefsDir != "" && EnvOverlayDir == ""` -> `ExitUsage`); call `loadEnvOverlay` before writing; after `ValidateAndNormalizeConfig`, if `changed` re-encode via `encodeCanonicalJSON(cfg)` (`SetEscapeHTML(false)`); check `wranglerLen > opts.AppDirSizeLimit - indexLen` (`12`) before `writePairAtomic`.
   - `StageOCI` (`oci.go`): validate `EnvOverlayDir`/`EnvRefsDir` flags **and call `loadEnvOverlay` before pulling from the registry** (alongside `loadPullSecrets` at `oci.go:153`); after `ValidateAndNormalizeConfig`, `validateMainExists`, and `ValidateAssetsDir`, apply overlay; if `changed` re-encode via `encodeCanonicalJSON(cfg)`; **check `int64(len(wranglerBytes)) > opts.AppDirSizeLimit` before `writeCanonicalWrangler`** (`12`), then run `measureBundleSize` and install.
   - **Docker Hub host normalization (`oci.go:280-318`, Decision #4):** in `newOCIRepository`, reuse `normalizeLookupHost(ref.Host(), false)` when `!allowHTTP`: if it returns `"registry-1.docker.io"` (covering case-insensitive `docker.io`, `index.docker.io`, `registry-1.docker.io`, and default `:443` forms while leaving non-default ports like `:5000` unmapped), set `host = "registry-1.docker.io"` and use that `host` consistently for `remote.NewRepository(host + "/" + ref.Repository)`, `originURL`, and `lookupKey`.

#### 3. Documentation updates (same implementation commit)

- `docs/architecture.md` §2 (add `<name>-env` ConfigMap row to managed resources table) and §3 (note `--env-overlay-dir`/`--env-refs-dir` relative `os.OpenRoot` confinement, `MaxEnvOverlayTotalBytes = 2 MiB`, and `ContractVersion = 3`).
- `docs/api-reference.md` §3.3 (literal `prefix + name` concatenation), §6 (line 176 `InputsReady` wording), §7 (`InvalidResources` adds `len(configMapRefs) <= 32`, `len(secretRefs) <= 32`, `len(keys) <= 256`, `len(vars) <= 1024`, binding name `<= 256` bytes, `overlay.json <= 512KiB`, valid `keys[].key`; update all `contract 2` / `--contract=2` occurrences at line 231 to `contract 3` / `--contract=3`).
- `docs/development.md` (document `<name>-env`, `ContractVersion = 3` and upgrade order — stager image with/before controller — referenced-object content rotation landing in Step 6.3, overlay bounds, and Docker Hub host normalization).

#### 4. Tests, mutations & verification plan

- **Unit tests (`internal/stager/overlay_test.go`, `oci_test.go`, `internal/stagercontract/contract_test.go`, `cmd/stager/main_test.go`):**
  - Precedence across all adjacent tiers (`wrangler.json` + `cm`, `cm` + `vars`, `vars` + `sec`, incl. replacing number/object with string, leaving untouched keys intact).
  - `prefix` literal concatenation (`"APP_"` + `"FOO"` = `"APP_FOO"`, `"APP"` + `"FOO"` = `"APPFOO"`), `keys[].as` rename, `keys[]` allowlist ignoring unselected invalid keys.
  - Within-level duplicate detection (`11`): two `configMapRefs`, two `secretRefs`, `prefix`+`key` colliding with `keys[].as`; cross-level override allowed.
  - Invalid binding names (`api-token` without rename -> `11`), invalid `prefix` with empty `optional: true` dir (`11`), invalid `overlay.json` `vars` key (`11`), binding name `> MaxBindingNameLen` (`11`).
  - `optional: true` (empty dir and missing named key skipped); `optional: false` missing named key fails (`ExitFailed = 1`); dangling symlink under `optional: true` fails (`ExitFailed = 1`, never skipped!); direct symlink keyed file fails (`ExitFailed = 1`); symlink `--env-overlay-dir` fails (`ExitFailed = 1`).
  - Exact byte preservation (`""`, trailing `\n`, quotes/newlines/unicode/`</script>`/`$`), invalid UTF-8 in entry (`1`), invalid UTF-8 in `overlay.json` (`1`).
  - Bounds & sanitization: `Subdir` traversal (`../cluster`), wrong kind (`sec/0000` created on disk in `configMapRefs`), duplicate `Subdir`, unknown field in `overlay.json` (`1`), duplicate key in `overlay.json` (`1`), `overlay.json > 512KiB` (`1`, NOT `12`!), `> 256` entries in directory (`1`), `> 1024` total entries (`1`), cumulative raw bytes exceeding `min(sizeLimit, 2 MiB)` via 3 entries each `<= sizeLimit` (`12`), `StageInline` `AppDirSizeLimit > 1 GiB` (`2`), `StageOCI` rendered `wrangler.json > AppDirSizeLimit` before tmpfs write (`12`), JSON-metacharacter (`\x00` 6× expansion) overflow (`12`), canary Secret value & key name absent from all stderr/error strings.
  - Both `StageInline` and `StageOCI` with overlay, untouched `wrangler.json` when overlay produces zero entries, and `StageOCI` failing on invalid `overlay.json` without contacting registry.
  - Docker Hub pull test (`oci_test.go`): stub `newTransportFn` with offline fake `http.RoundTripper`; verify `docker.io`, `index.docker.io`, `index.docker.io:443`, and `INDEX.DOCKER.IO` normalize to `registry-1.docker.io`, accept `https://auth.docker.io/token`, match `auths["index.docker.io"]` / `auths["https://index.docker.io/v1/"]`, isolate `evil.example`, and leave non-default `index.docker.io:5000` unmapped.
  - Linux offline symlink tests (`golang:1.26` `8b1e44c59c8a`, `--network=none -mod=vendor`): `..data` pinning on `env-overlay-dir` and `env-refs-dir/cm/0000` + `sec/0000`, escaping `..data`, symlink overlay root, and direct/dangling keyed symlink rejected.
  - `cmd/stager/main_test.go`: update `--contract=2`/`-contract 2`/mismatch `3` sites to `3`/`2`/`4`; test `--env-refs-dir` without `--env-overlay-dir` (`2`), empty `--env-overlay-dir=""` / `--env-refs-dir=""` (`2`), duplicate flags (`2`), `checkContractFlag` skipping `--env-overlay-dir`/`--env-refs-dir` values, inline+overlay and OCI+overlay dispatch.
- **Controller unit & envtest (`internal/controller/{deployment,rollout,deployment_envtest}_test.go`):**
  - Update 9 three-arg `computeReconciledDigest` calls (`rollout_test.go:84-130`), `contract_test.go:10`, and `deployment_test.go:206,384`.
  - `encodeEnvOverlay` / `BuildEnvOverlayConfigMap`: deterministic encoding, zero `Secret` values, `ref.Optional == nil` -> `false`, `resolveResources` rejections (`>32` refs, `>256` keys, `>1024` vars, `>256`B name, `>512KiB` `overlay.json`, invalid `keys[].key` -> `InvalidResources`).
  - `BuildDeployment`: `--contract=3`, `<name>-env` and `env-cm-%d` / `env-sec-%d` mounted read-only **only on `stage`** (assert `workerd` mounts NONE of them), `DefaultMode: 0o400` on Secrets, `Optional`, `Items`, omitted when `Spec.Env == nil` or empty; `computeReconciledDigest` changes on `vars`/`configMapRefs`/`secretRefs` edit and stays unchanged when empty.
  - Envtest (`1.28.3` & `1.35.0`): create `Worker` with `vars` + `configMapRefs` + `secretRefs` -> `<name>-env` created and mounted, `Deployment` has zero Secret values; edit `spec.env.vars` (using a ready `*hmackey.Holder`, not `newDepReconciler`'s `holder = nil`) -> `<name>-env` and `reconciled-revision` update; (a) removing `spec.env` deletes `Managed` `<name>-env` and spares `Foreign` `<name>-env` without error (no `ForeignObject`); (b) enabling `spec.env` with a `Foreign` `<name>-env` spares it and sets `FleetAvailable=False/ForeignObject`; `binaryData` key in `<name>-env` removed cleanly.
- **Mutations (isolated temp copies outside worktree, one at a time, `cygpath -w`, no bash `TMP` var):**
  - Precedence swap (`configMapRefs` vs `vars`, `vars` vs `secretRefs`), skip within-level dup check, skip `prefix` concatenation, skip `optional` `Lstat` missing-key check (dangling symlink + absent key), skip UTF-8 check (`overlay.json` + entry), skip `Subdir` regex check (with real `sec/0000`), skip `MaxEnvOverlayTotalBytes` check (3 entries summing over), skip `EnvOverlayJSON` in `computeReconciledDigest`, skip `deleteManaged` on overlay removal, skip `index.docker.io` normalization, skip `DefaultMode: 0o400` on `env-sec-*`, mount `env-sec-*` onto `workerd`, skip `overlay.json` exit-`1` remap.
- **Full verification matrix & closing checklist:** `./hack/build.sh`, `./hack/lint.sh`, `./hack/verify-crds.sh` (`1.28.3`), `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh`, `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh` (rerun in full on the final implementation tree after any post-mutation test tightening), Linux offline symlink tests/mutations, and close with the 3-line checklist (`Step 6.1 commits:`, full scratch paths for fix-mutation logs, and `docs/api-reference.md` §7 check).

### Plan review

Pinned to `90c69c6`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Kubernetes API design (Mistral 5 Flash) | `sound with changes` (0 blockers, 0 majors, 1 medium, 3 lows, 1 info) | Step 6.1 API design review (Mistral 5 Flash) |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (2 blockers, 3 majors, 3 mediums, 1 minor — triggers focused second review) | Step 6.1 cloud-native review (Mistral 5 Nano) |
| Work plan (Gemini Helium Extra) | `sound with changes` (0 blockers, 4 majors, 4 minors, 1 nit) | Step 6.1 work-plan review (Gemini Helium Extra) |

All findings resolved in the revised plan above (plus `probe-6-1-k8s-vols.log` verifying 103 combined volumes / 99 stage mounts including `env-overlay` on `1.28.3` and `1.35.0`).

Focused second plan review (pinned to `9e967c2`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Cloud-native & security, 2nd pass (Mistral 5 Nano) | `sound` (9/9 prior findings resolved; 0 blockers, 0 majors, 2 low nits) | Step 6.1 plan focused 2nd review (Mistral 5 Nano) |

Note on Nano 2nd-review Nit 1: `probe-6-1-k8s-vols.log` already included `env-overlay` as one of the 7 base volumes (OCI worst case = 7 base + 32 pull + 32 cm + 32 sec = 103 volumes / 99 stage mounts). Note on Nit 2: entry-count overflows and invalid `keys[].key` remain `ExitFailed (1)` defense-in-depth (controller pre-validates statically known limits as `InvalidResources`).

### Implementation & verification

Matches the revised plan point-by-point (zero CRD changes in `api/kworkerd.io/v1alpha1/`, zero RBAC changes in `config/rbac/role.yaml`; no planned items dropped or altered):
- `internal/stagercontract/contract.go`, `contract_test.go` — `ContractVersion = 3`, `FlagEnvOverlayDir`, `FlagEnvRefsDir`, caps (`MaxConfigMapRefs = 32`, `MaxSecretRefs = 32`, `MaxEnvRefKeys = 256`, `MaxEnvOverlayEntries = 1024`, `MaxBindingNameLen = 256`, `MaxEnvOverlayBytes = 512 << 10`, `MaxEnvOverlayTotalBytes = 2 << 20`), `EnvOverlay`/`EnvRefSpec`/`EnvKeyMapping`, `ValidConfigKey`.
- `internal/stager/overlay.go`, `overlay_test.go` — `validateOverlayFlags`, `loadEnvOverlay` (rejects symlink root, pins `..data`, checks `utf8.Valid` + `checkStrictJSON` + `DisallowUnknownFields`, remaps oversize/read failures to `ExitFailed = 1`), `applyEnvOverlay` (`configMapRefs` < `vars` < `secretRefs`, relative `cm/%04d`/`sec/%04d` under `os.OpenRoot`, `subRoot.Lstat` before reads for `optional: true` and symlink rejection, bounded `ReadDir(MaxEnvRefKeys+1)` with `io.EOF` handling + `sort.Slice`, literal `prefix + name`, within-level dup `11`, `addChecked` raw cap `min(sizeLimit, 2 MiB)` -> `12`, UTF-8 check, exact byte preservation, fixed constant errors).
- `internal/stager/inline.go` — `EnvOverlayDir`/`EnvRefsDir` on `InlineOptions`, `MaxAppDirSizeLimit` cap in `StageInline`, `openPinnedNonSymlinkRoot`, overlay load/apply + `encodeCanonicalJSON` before size check and atomic write.
- `internal/stager/oci.go`, `oci_test.go` — `EnvOverlayDir`/`EnvRefsDir` on `OCIOptions`, pre-pull `validateOverlayFlags` + `loadEnvOverlay`, overlay apply + pre-write `len(wranglerBytes) > AppDirSizeLimit` check before `writeCanonicalWrangler`, and `newOCIRepository` Docker Hub normalization (`docker.io`, `index.docker.io`, `:443`, case-insensitive -> `registry-1.docker.io` via `normalizeLookupHost`, non-default ports unmapped) with offline fake `http.RoundTripper` test.
- `cmd/stager/main.go`, `main_test.go` — `FlagEnvOverlayDir`/`FlagEnvRefsDir` in `stageValueFlags`, `.set` + empty + dependency checks (`ExitUsage = 2`), forwarding to `InlineOptions`/`OCIOptions`, updated `--contract=3` and mismatch `2`/`4` tests + `checkContractFlag` value-skip cases.
- `internal/controller/{conditions,deployment,rollout,worker}.go` + `{deployment,rollout,deployment_envtest}_test.go` — `ComponentEnv = "env"`, `EnvOverlayConfigMapName`, `hasVarsOverlay`, `encodeEnvOverlay`, `BuildEnvOverlayConfigMap`, `envOverlayJSON` on `resolvedResources`, `applyConfigMap` extracted and reused for `<name>-source` & `<name>-env`, `deleteManaged` on overlay removal, `computeReconciledDigest` hashing non-empty `envOverlayJSON`, stage-only read-only mounts (`DefaultMode: 0o400` on `env-sec-*`, `Optional`, `Items`), and `TestDeploymentEnvOverlayLifecycle` (using a ready `*hmackey.Holder`).
- `docs/{architecture,api-reference,development}.md` — updated `<name>-env`, `ContractVersion = 3` (including `api-reference.md` §7 line 231), literal `prefix + name`, `InvalidResources` caps, upgrade order, content-rotation-in-6.3 note, and Docker Hub normalization.

Verification & mutations (all run outside the worktree, one at a time):
- **Initial Windows mutations (`<scratch>/mutations-6-1.log`):** 15/20 killed (`M1`–`M5`, `M10`–`M11`, `M13`–`M20`); `M6` had a non-unique target string, `M7` was masked by `checkStrictJSON`, `M8` was masked by `cm/0000` missing on disk, `M9` was masked by final bundle size, and `M12` (`StageOCI` pre-write cap) is defense-in-depth with `measureBundleSize` (both exit `12` on uncapped test dirs; on a size-limited tmpfs `/app`, skipping the pre-write check can hit `ENOSPC`/exit `1` instead of `12`).
- **Mutation recheck after tightening `overlay_test.go` (`<scratch>/mutations-6-1-recheck.log`):** `RECHECK KILLED=4 SURVIVED=0` (`M6`, `M7`, `M8`, `M9` killed; total **19/19 non-equivalent Windows mutations killed** + `M12` defense-in-depth).
- **Linux offline symlink tests & mutations (`<scratch>/mutations-6-1-linux.log`, `golang:1.26` `8b1e44c59c8a`, `--network=none -mod=vendor`):** `TestEnvOverlaySymlinksLinux` 3/3 PASS; `ALL_LINUX_MUTATIONS_KILLED=3` (`L1_overlay_root_symlink`, `L2_keyed_lstat_to_stat`, `L3_skip_data_pin`).
- **Full post-tightening matrix on final tree:** `./hack/build.sh` (0), `./hack/lint.sh` (`0 issues.`, 0), `./hack/verify-crds.sh` (0), `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh` (0), `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh` (0).

### Implementation review

Pinned to `dfd15f8`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Implementation (Gemini Helium) | `sound with changes` (0 blockers, 0 majors, 1 medium, 5 lows) | Step 6.1 implementation review (Gemini Helium) |

All findings closed in the review-fix commit following `dfd15f8`: deferred `deleteManaged` for `<name>-env` and `<name>-source` until after `applyFresh(dep)` succeeds (with failing-patch retention envtest); omitted raw `km.Key` from `InvalidResources`; strengthened `binaryData` envtest (`ConflictWait` + colliding `overlay.json`); added `validateOverlayJSONShape` (case-sensitive JSON keys + no `null` in `vars`); passed remaining budget `maxTotalBytes - *totalBytes` to `readRegularBounded`; added bare `auths["index.docker.io"]` full `auth.Client` Bearer-flow test in `oci_test.go`; asserted CLI stderr wording for `--env-refs-dir` without `--env-overlay-dir`; refined `M12` rationale; and trimmed stale `"in Step 5.1/5.2"` in `docs/api-reference.md` §6.

**Step 6.1 closing checklist:**
- `Step 6.1 commits:` `90c69c6` (plan), `9e967c2` (revised plan), `dfd15f8` (impl), `96a3c69` (review fixes).
- Fix-mutation logs: `<scratch>/mutations-6-1-fix.log` (`FIX_MUTATIONS_KILLED=5 SURVIVED=1`: `F1`, `F2`, `F3`, `F5`, `F6` killed; `F4_skip_remaining_budget` is defense-in-depth with `addChecked`, both exit `12`).
- `docs/api-reference.md` §7 check: updated (`InvalidResources` caps + `StagerContractMismatch` contract `3`).

## Step 6.2 — Secrets Store (`secretsStoreRefs` bare `<NAME>`, reserved env-var guard, collision detection, and doc/CRD sync) (roadmap 6.2)

### Plan (revised after three plan reviews)

#### 1. Pre-plan probes

- **`<scratch>/probe-6-entry-secrets.log`** (`workerd 2026-12-17`, `4e066acbb49c`):
  - `WORKERD_SECRET_` prefix was removed upstream; bare `<NAME>` works and wins over `WORKERD_SECRET_<NAME>`.
  - Normalization is 1:1 non-alphanumeric → `_` (no collapsing, no leading/trailing trimming): `"api-token"` → `API_TOKEN`, `"my..dot--key"` → `MY__DOT__KEY`, `"-lead_trail-"` → `_LEAD_TRAIL_`. Missing env vars do not crash startup (`env.API_TOKEN.get()` rejects with `not found`).
- **`<scratch>/probe-6-1-k8s.log`** (`envtest 1.28.3` and `1.35.0`):
  - `EnvVar.Name` `"123NUM"` is **rejected on `1.28.3`** (D11 minimum) and **accepted on `1.35.0`**. `"API_TOKEN"`, `"_LEAD_TRAIL_"`, and `"MY__DOT__KEY"` are accepted on both.
- **`<scratch>/probe-6-2-workerd.log`** (`docker.io/cloudflare/workerd@sha256:21173d88ca2c990bfc90e8fa5e3d12ce9d782d6af1811f0a4e5f262adf6d622d`, `--user 65532:65532 --read-only --tmpfs /data:rw,mode=1777 --data-dir /data --network=host`):
  - Empty string (`EMPTY_SEC=""`): `{"ok":true,"k":"EMPTY","val":"","len":0}` (works verbatim; not treated as missing).
  - Leading/trailing hyphen + dot + digit (`"-lead_1.a-"` → `_LEAD_1_A_`, `"my.secret_1-a"` → `MY_SECRET_1_A`): both return their exact values.
  - `compatibility_date: "2024-04-03"`: works (`"okval"`). `compatibility_date: "2024-04-02"`: starts and returns `TypeError: env[k].get is not a function`. `compatibility_date: "2024-04-02"` with `"compatibility_flags": ["rpc"]`: works (`"rpcval"`). (The stager keeps `MinCompatibilityDate = "2024-04-03"` strictly with no `rpc`-flag exception; docs are synced to match.)
  - `workerd serve --help` env var surface: `WORKERD_*`, `AWS_*` (incl. `AWS_ENDPOINT_URL_S3`, `AWS_ENDPOINT_URL`, `AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_CREDENTIALS_FILE`, `AWS_VIRTUAL_HOSTED_STYLE_REQUEST`, EKS Pod Identity), `GOOGLE_APPLICATION_CREDENTIALS`, `AZURE_*`, `ECS_*` (credentials endpoint).
- **`<scratch>/probe-6-2-env.log`** (`podman image inspect --format '{{json .Config.Env}}'` on pinned `workerd`):
  - `["PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin","SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"]` (both already blocked by `PATH` and `SSL_`).
- **Unprobed assumptions (verified live in Step 6.4 k3d):** live Kubernetes `Secret` injection via `EnvVar.ValueFrom.SecretKeyRef` into `workerd` `secrets_store_secrets` (keyed and keyless, `optional: true` when Secret/key missing, empty string value, `$(...)` non-expansion), optional-race behavior, and `can-i` check for cluster-wide `get` on `secrets` (`list`/`watch` still denied until Step 6.3).

#### 2. Scope, RBAC & earlier-block files touched

- **Zero CRD schema/CEL/pattern changes** (`api/v1alpha1/worker_types.go` updates Go doc comments only, regenerated into `api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml` descriptions via `./hack/manifests.sh`). Leading-digit rejection on `Prefix`/`As` is controller-side only (explicitly documented in CRD comments and `docs/api-reference.md` §5).
- **Zero stager/contract changes** (`internal/stagercontract/`, `internal/stager/`, `cmd/stager/` untouched; `ContractVersion` stays `3`; `MinCompatibilityDate` stays `"2024-04-03"` strictly with no `rpc`-flag exception).
- **Zero new condition reason constants** (`internal/controller/conditions.go` untouched; reuses `InvalidResources`, `BindingNameConflict`, `ReferenceNotFound`).
- **RBAC delta (Entry Decision #1 amended):** grant cluster-wide **`get`** only on `""/secrets` by adding a **separate** marker `+kubebuilder:rbac:groups="",resources=secrets,verbs=get` in `internal/controller/rbac.go` — leaving the existing combined `+kubebuilder:rbac:groups="",resources=secrets;configmaps,verbs=create;patch;delete` marker untouched (`controller-gen` merges rules into `config/rbac/role.yaml`). Keep `Client.Cache.DisableFor: [&corev1.Secret{}]` on `r.client` (zero Secret values enter the cache, D3; `direct.Get` transiently holds Secret values in controller process memory, matching Block 3.2 credential reads). Keep `list;watch` on `""/secrets` and `get` on `""/serviceaccounts` refused in `test/manifests/rbac_test.go` until Step 6.3. Because Kubernetes `ClusterRole` cannot exclude `kworkerd-controller` or `cluster-key`, `rbac_test.go` adds `"get"` to `clusterRules["/secrets"]` and removes `{"", "secrets", "get", "default"}` and `{"", "secrets", "get", controllerNamespace}` from `refused` (noting `roleRules[controllerNamespace]["/secrets/kworkerd-hmac-key"]` `get` becomes redundant with the `ClusterRole` grant), and `role_test.go` replaces the two `Get` `Forbidden` checks with `List` `Forbidden` checks. Note that `kworkerd-controller` and `kworkerd-system` are privileged non-tenant namespaces where untrusted `Worker`s must not be placed.
- **Dispositions of declined Step 6.2 plan-review items:**
  - *Nano Blocker 1 (defer `get` / namespace-scoped read identities):* declined — Entry Decision #1 chose cluster-wide `Secret` read as the permanent `v1alpha1` design, and Kubernetes has no metadata-only `Secret` `GET` API (`.data` is returned even when decoded into `PartialObjectMetadata`). Decision #1 is explicitly amended above; operator-Secret refusal is tightened to check `managed-by: kworkerd` and `kubernetes.io/service-account-token` on **every** `secretsStoreRefs` `direct.Get` (both keyed and keyless), plus static name checks across all 5 `Worker` Secret-ref fields.
  - *Nano Blocker 2 (`direct.Get` type/managed-by checks on `secretRefs`/`pullSecretRefs`/`imagePullSecrets`/`otlpHeadersSecretRef`):* static DNS-1123 + `kworkerd-hmac-key` + `<name>-cluster-key` + `<name>-store-creds` checks land in Step 6.2 across **all 5** Secret-ref fields; `direct.Get` `ServiceAccountToken`/`managed-by: kworkerd`/`ReferenceNotFound` checks on those other 4 paths land in Step 6.3 alongside full `ReferenceNotFound` (avoiding duplicating `direct.Get` plumbing across 6.2 and 6.3).
  - *Nano Major 1 (avoid `direct.Get` for keyless refs):* declined — Kubernetes has no metadata-only `Secret` `GET` API, and `DisableFor` preserves D3's zero-Secret-values-in-cache invariant (documented explicitly in `docs/development.md` matching Block 3.2).
  - *Nano Medium 4 (allow `2024-04-02` + `rpc` in stager):* declined — keeping the stager floor at `2024-04-03` avoids parsing `compatibility_flags` for a pre-2024-04 edge case; `docs/api-reference.md` §3.3 and `docs/architecture.md` §3 drop the `rpc`-flag claim to match the stager.
  - *Historical diagram `docs/walkthrough/block-03-diagram.html:832,851`:* left untouched as a historical Block 3 snapshot.

**Earlier-block files touched** (named per Working Loop rule for the work-plan reviewer):
- Block 1: `api/v1alpha1/worker_types.go` (comments only) + `api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml` (regenerated descriptions).
- Block 2: `internal/controller/rbac.go` (lines 34–39, 67–71 + separate `get` marker) + `config/rbac/role.yaml`, `cmd/manager/main.go`, `internal/manager/binding_test.go:128-133`, `test/manifests/rbac_test.go:35-42,51,99-105,136,141`, `test/manifests/role_test.go`.
- Block 3: `internal/controller/worker.go` (lines 34–37 comment, `resolveResources` `systemNamespace`, `reconcileFleet`). (`internal/controller/register.go` untouched — it forwards `runtimeOpts` straight through.)
- Block 4: `internal/controller/clusterkey.go:65-67` (comment), `internal/controller/deployment.go` (`validateWorkerSecretRefName`, `resolveResources`, `resolvedResources.secretsStoreEnv`, `BuildDeployment` `workerdEnv` append + final-list duplicate check), `internal/controller/deployment_test.go`, `internal/controller/deployment_envtest_test.go`.
- Docs & examples: `docs/architecture.md` (§2, §3), `docs/api-reference.md` (§3.3, §5, §6, §7), `docs/development.md` (lines 83–89, 112, 120), `docs/roadmap.md` (lines 10, 55, 118), `README.md` (lines 7, 87, 99, 123 — fixing `--contract=3` + bare `<NAME>`), `examples/worker-inline-do.yaml`, `examples/worker-oci-bundle.yaml`.

#### 3. Design (`internal/controller/secretsstore.go`)

1. **Constants & helpers:**
   - `MaxSecretsStoreRefs = 32` (reuses `stagercontract.MaxEnvRefKeys = 256` per ref, `stagercontract.MaxEnvOverlayEntries = 1024` total across all `secretsStoreRefs`, `stagercontract.MaxBindingNameLen = 256` for `prefix`, `as`, and `prefix + base`).
   - `NormalizeSecretsStoreName(raw string) string`: byte-wise 1:1 ASCII mapping (`a-z` → `A-Z`, keep `A-Z`/`0-9`, every other byte → `_`), matching `workerd 2026-12-17` (`probe-6-entry-secrets.log`, `probe-6-2-workerd.log`).
   - `secretsStoreEnvNamePattern = regexp.MustCompile("^[A-Z_][A-Z0-9_]*$")` (rejects leading digits such as `123NUM` that fail on Kubernetes `1.28.3`, and guarantees valid `C_IDENTIFIER` on both `1.28.3` and `1.35.0`).
   - `isReservedWorkerdEnvName(name string) bool` (comment ties list to pinned `workerd` `probe-6-2-workerd.log` `serve --help` + `probe-6-2-env.log` `Config.Env`; review on every `--workerd-image` bump):
     - Reserved prefixes: `WORKERD_`, `AWS_`, `GOOGLE_`, `AZURE_`, `OTEL_`, `SSL_`, `POD_` (defensive reservation covering `POD_IP`), `ECS_`, `LD_`, `KUBERNETES_`, `GLIBC_`, `MALLOC_`, `RUST_`, `V8_`.
     - Reserved exact names: `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `ALL_PROXY`, `PATH`, `HOME`, `TMPDIR`, `TMP`, `TEMP`, `USER`, `LOGNAME`, `SHELL`, `IFS`, `ENV`, `BASH_ENV`, `NODE_OPTIONS`, `GODEBUG`, `HOSTALIASES`, `RES_OPTIONS`, `LOCALDOMAIN`, `TZDIR`, `NLSPATH`, `LOCPATH`, `GCONV_PATH`, `GETCONF_DIR`, `HOSTNAME`.
   - **`RuntimeOptions.SystemNamespace string`:** single wiring path from `cmd/manager/main.go` (`opts.SystemNamespace`), `internal/manager/binding_test.go:128-133`, and `test/manifests/role_test.go` into `controller.Register` → `RegisterWorker` → `NewWorkerReconciler` (`register.go` needs no change).
   - **`validateWorkerSecretRefName(worker *v1alpha1.Worker, refName, field, systemNamespace string) error`:**
     - Requires `len(validation.IsDNS1123Subdomain(refName)) == 0` (catches invalid names before any `Get` or `Deployment` SSA, returning `InvalidResources` with fixed message naming `field`).
     - Refuses `systemNamespace != "" && worker.GetNamespace() == systemNamespace && refName == hmackey.SecretName`.
     - Refuses `refName == ClusterKeyName(worker)` and `refName == StoreCredsName(worker)`.
     - Called inside `resolveResources(worker, systemNamespace)` (or a `resolveResourcesWithSystemNS`? Update `resolveResources(worker, systemNamespace)` directly; only a few call sites in `deployment_test.go`!) for **all 5** Secret-ref fields: `spec.env.secretsStoreRefs`, `spec.env.secretRefs`, `spec.source.oci.pullSecretRefs`, `spec.runtime.imagePullSecrets`, and `spec.runtime.telemetry.otlpHeadersSecretRef`.

2. **`resolveSecretsStoreEnv(ctx context.Context, direct ctrlclient.Reader, worker *v1alpha1.Worker, systemNamespace string) (envVars []corev1.EnvVar, inputsCond *v1alpha1.Condition, invalidErr error, err error)`:**
   - Returns `(nil, nil, nil, nil)` immediately when `worker.Spec.Env == nil || len(worker.Spec.Env.SecretsStoreRefs) == 0`.
   - Pre-flight bounds & security checks (run **before** any `direct.Get`; failures return `invalidErr` → `FleetAvailable=False/InvalidResources`, fixed sanitized messages without raw Secret key names or values):
     - `len(refs) <= MaxSecretsStoreRefs`.
     - For each `ref` at index `i`:
       - `validateWorkerSecretRefName(worker, ref.Name, fmt.Sprintf("spec.env.secretsStoreRefs[%d].name", i), systemNamespace)`.
       - `len(ref.Keys) <= stagercontract.MaxEnvRefKeys`.
       - `len(prefix) <= stagercontract.MaxBindingNameLen`.
       - If `prefix != ""`, normalize `normPrefix := NormalizeSecretsStoreName(prefix)` and reject a leading digit (`normPrefix[0] >= '0' && normPrefix[0] <= '9'`) with `InputsReady=False/BindingNameConflict` **even if `ref` is `optional: true` and missing/empty** (matches Step 6.1 invalid-`prefix` rule).
       - For each `km` in `ref.Keys`: check `stagercontract.ValidConfigKey(km.Key)`, `len(as) <= stagercontract.MaxBindingNameLen`, `len(prefix)+len(base) <= stagercontract.MaxBindingNameLen`.
   - Resolution pass (maintains `seen := map[string]struct{}{}` across **all** `secretsStoreRefs` and `total := 0`):
     - For **every** `ref` (both **keyed** and **keyless**, eliminating keyed/keyless asymmetry and enforcing `ServiceAccountToken` + `managed-by: kworkerd` refusal uniformly!):
       - Call `direct.Get(ctx, {Namespace: worker.Namespace, Name: ref.Name}, &secret)` (uncached; **never log/copy/store `secret.Data[k]` values**).
       - `apierrors.IsNotFound(err)`: if `ref.Optional != nil && *ref.Optional`, skip this ref; else return `InputsReady=False/ReferenceNotFound` (`fmt.Sprintf("Secret %s/%s referenced by spec.env.secretsStoreRefs[%d] does not exist", ns, ref.Name, i)`).
       - Any other API error: return `err` (transient → `ReconcileError` backoff).
       - Reject `secret.Type == corev1.SecretTypeServiceAccountToken` with `invalidErr` (`InvalidResources`, fixed message naming `spec.env.secretsStoreRefs[i]`, zero key names).
       - Reject `secret.Labels[ManagedByLabel] == ManagedByValue` with `invalidErr` (`InvalidResources`, fixed message naming `spec.env.secretsStoreRefs[i]`, blocking cross-Worker same-namespace `<victim>-cluster-key`/`<victim>-store-creds` too).
       - **Keyed ref (`len(ref.Keys) > 0`):** for each `km`, check `_, exists := secret.Data[km.Key]`: if `!exists`, skip if `ref.Optional != nil && *ref.Optional`, else return `InputsReady=False/ReferenceNotFound` (`fmt.Sprintf("Secret %s/%s referenced by spec.env.secretsStoreRefs[%d] is missing a required key", ns, ref.Name, i)` — zero raw key name!). Otherwise emit `EnvVar` with `SecretKeyRef{Name: ref.Name, Key: km.Key, Optional: opt}` (`ptr.To(true)` when `ref.Optional != nil && *ref.Optional`, else `nil`).
       - **Keyless ref (`len(ref.Keys) == 0`):** if `len(secret.Data) > stagercontract.MaxEnvRefKeys`, return `invalidErr` (`InvalidResources`). Iterate `slices.Sorted(maps.Keys(secret.Data))`; for each key `k`, check `len(prefix)+len(k) <= stagercontract.MaxBindingNameLen` (`InvalidResources`), emit `SecretKeyRef{Name: ref.Name, Key: k, Optional: opt}`.
     - For every resolved `(i, envName)` (keyed or keyless):
       - Check `total < stagercontract.MaxEnvOverlayEntries` (`InvalidResources`), increment `total`.
       - Check `secretsStoreEnvNamePattern.MatchString(envName)` → else `InputsReady=False/BindingNameConflict` (fixed message naming `spec.env.secretsStoreRefs[i]`, zero raw key name).
       - Check `!isReservedWorkerdEnvName(envName)` → else `InputsReady=False/BindingNameConflict` (fixed message naming `spec.env.secretsStoreRefs[i]`, stating it shadows a reserved runtime/operator environment variable).
       - Check `envName` not in `seen` → else `InputsReady=False/BindingNameConflict` (fixed message naming `spec.env.secretsStoreRefs[i]`, zero raw key name).
       - Record `seen[envName] = struct{}{}` and append `corev1.EnvVar{Name: envName, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name}, Key: key, Optional: opt}}}`.
   - Sort returned `envVars` by `Name` (`sort.Slice`) so `Deployment` SSA is completely deterministic.

3. **Wiring in `worker.go` & `deployment.go`:**
   - Add `secretsStoreEnv []corev1.EnvVar` to `resolvedResources`.
   - `resolveResources(worker, systemNamespace)` runs `validateWorkerSecretRefName` across all 5 Secret-ref fields.
   - In `reconcileFleet` (right after `resolveResources(worker, r.runtime.SystemNamespace)` and before applying `<name>-source`/`<name>-env`/`NetworkPolicy`/`Service`/`PDB`/`Deployment`):
     - Call `secretsStoreEnv, inputsCond, invalidErr, err := resolveSecretsStoreEnv(ctx, r.direct, worker, r.runtime.SystemNamespace)`.
     - On `err != nil`: return error (backoff).
     - On `invalidErr != nil`: `return fleetFail(ReasonInvalidResources, invalidErr.Error()), nil, nil`.
     - On `inputsCond != nil`: set `conditions = replaceCondition(conditions, *inputsCond)` and `conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, inputsCond, nil))`; return `conditions, nil, nil` (leaving `Deployment`, `Service`, `NetworkPolicy`, `PDB`, and `FleetAvailable` untouched, including at `replicas: 0` — note that at `replicas: 0`, `PhaseFromReady(Ready=False)` intentionally transitions `status.phase` from `Suspended` to `Degraded` so a broken input is visible).
     - Otherwise assign `res.secretsStoreEnv = secretsStoreEnv`.
   - In `BuildDeployment`: append `res.secretsStoreEnv...` **after** all literal operator env vars and `telemetryEnv(worker)` (never to `stage`!). Defense-in-depth: also verify inside `BuildDeployment` that no `res.secretsStoreEnv[i].Name` duplicates any already-emitted `workerdEnv[j].Name` (returning an error if it ever did).
   - Note on clearing `InputsReady` & rotation: once a later reconcile passes `resolveSecretsStoreEnv`, existing `clearInputs := inputsCond == nil && (desired == 0 || inspected)` clears the persisted `InputsReady=False` once `ObservedGeneration >= Generation` (or `replicas: 0`), while `Ready` moves to `Unknown/Reconciling` during the rollout window. Rotating a referenced `Secret`'s *value* does not roll pods until Step 6.3 adds `UID` + `resourceVersion` hashing into `computeReconciledDigest` and `Secret` watches.

#### 4. Documentation, CRD comments & example sync (same implementation commit)

- `api/v1alpha1/worker_types.go` comments on `WorkerEnv.SecretsStoreRefs`, `SecretsStoreKeyRef.Prefix`, `SecretsStoreKeyMapping.As`, `WorkerSourceInline.WranglerJSON` (`WORKERD_SECRET_<NAME>` → bare `<NAME>` 1:1 upper-cased, non-alphanumeric → `_`, reserved & leading-digit guard, leading-digit check is controller-side only) + `./hack/manifests.sh`.
- `docs/architecture.md` (§2, §3: bare `<NAME>`, drop `rpc`-flag exception), `docs/api-reference.md` (§3.3: bare `<NAME>`, `POD_` defensive reservation, `2024-04-03` stager floor with no `rpc` exception, same-namespace trust boundary, rotation caveat until 6.3; §5: leading-digit rejection controller-side only; §6: `InputsReady` distinguishes pod-derived scale-to-0 clearing vs controller-side persistence at `replicas: 0`, `Suspended -> Degraded`, `ObservedGeneration < Generation` window after fix; §7: sanitization policy — object names allowed, key names and values never — plus keyed+keyless `secretsStoreRefs` `ReferenceNotFound`, `ServiceAccountToken` + `managed-by: kworkerd` refusal, `InvalidResources` caps & DNS-1123 check across all 5 Secret-ref fields), `docs/development.md` (lines 83–89, 112, 120: cluster-wide `get` on `secrets`, `list;watch` still refused until 6.3, transient in-memory values under D3, `kworkerd-controller`/`kworkerd-system` non-tenant namespaces), `docs/roadmap.md` (lines 10, 55, 118), `README.md` (lines 7, 87, 99, 123: bare `<NAME>` + `--contract=3`), `examples/worker-inline-do.yaml`, `examples/worker-oci-bundle.yaml`.

#### 5. Tests, mutations & verification plan

- **Unit tests (`internal/controller/secretsstore_test.go`):**
  - `NormalizeSecretsStoreName`: `"api-token"` → `API_TOKEN`, `"my..dot--key"` → `MY__DOT__KEY`, `"-lead_1.a-"` → `_LEAD_1_A_`, `"foo.bar"` → `FOO_BAR`.
  - `isReservedWorkerdEnvName`: every reserved prefix (`WORKERD_CLUSTER_BUCKET`, `AWS_ACCESS_KEY_ID`, `GOOGLE_APPLICATION_CREDENTIALS`, `AZURE_CLIENT_ID`, `OTEL_EXPORTER_OTLP_HEADERS`, `SSL_CERT_FILE`, `POD_IP`, `ECS_CONTAINER_METADATA_URI`, `LD_PRELOAD`, `KUBERNETES_SERVICE_HOST`, `GLIBC_TUNABLES`, `MALLOC_ARENA_MAX`, `RUST_BACKTRACE`, `V8_FLAGS`) and exact names (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `ALL_PROXY`, `PATH`, `HOME`, `TMPDIR`, `NODE_OPTIONS`, `BASH_ENV`, `RES_OPTIONS`, `LOCPATH`, `GCONV_PATH`, `GETCONF_DIR`, `HOSTNAME`), plus valid names (`API_TOKEN`, `DB_PASS`, `WORKFLOW_TOKEN`, `MY_AWS_HINT`).
  - `resolveSecretsStoreEnv` & `validateWorkerSecretRefName`:
    - Keyed & keyless (using fake client with a `Get`-counting wrapper), two refs producing out-of-order names (`Z_KEY` in ref[0], `A_KEY` in ref[1]) verifying deterministic sorted `EnvVar` order.
    - `prefix` literal concat + `as` rename, empty Secret skipped, empty string `""` value preserved as `SecretKeyRef`, `optional: true` missing Secret & missing keyed entry skipped, `optional: false` missing Secret (keyed & keyless) & missing keyed entry → `ReferenceNotFound`.
    - Leading digit: `"123num"` (no prefix, tests `secretsStoreEnvNamePattern`) and `prefix: "1-"` on missing `optional: true` ref (tests `normPrefix[0]`) → `BindingNameConflict`.
    - Reserved names (`workerd-cluster-bucket`, `aws-endpoint-url`, `pod-ip`, `ld-preload`, `http-proxy`, `otel-exporter-otlp-headers`, `res-options`) → `BindingNameConflict`.
    - Same-ref & cross-ref collision (`api-token` vs `api_token`) → `BindingNameConflict`.
    - Bounds: `>32` refs, `>256` keys explicit & in `secret.Data`, `>1024` total across 5 refs of 256 keys, `>256`B name, invalid `km.Key` → `InvalidResources`.
    - Invalid DNS-1123 name (`BAD_NAME`, `a/b`, `$(FOO)`) across **all 5** Secret-ref fields → `InvalidResources`.
    - Security guards: seeded dummy `kworkerd-hmac-key` in `systemNamespace` (assert **0** `Get` calls!), `ClusterKeyName(worker)` / `StoreCredsName(worker)` across all 5 fields, sibling `victim-cluster-key` labeled `app.kubernetes.io/managed-by: kworkerd` (both keyed & keyless!), `kubernetes.io/service-account-token` Secret (both keyed & keyless!), empty `systemNamespace` behavior, and canary Secret value & raw key name absent from all returned condition/error messages.
- **`BuildDeployment` test (`deployment_test.go`):** `secretsStoreEnv` appended after all literal operator env vars & `telemetryEnv` on `workerd` container only (absent from `stage`), `Optional: true` preserved when set and `nil` when unset, duplicate name against `workerdEnv` rejected.
- **Envtest (`deployment_envtest_test.go`, `1.28.3` & `1.35.0`):** valid keyed + keyless `secretsStoreRefs` produce bare `<NAME>` `SecretKeyRef`s on `workerd` container with zero values in `Deployment`/status/events; colliding `secretsStoreRefs` sets `InputsReady=False/BindingNameConflict` and `Ready=False/BindingNameConflict` (leaving `Deployment` untouched, including at `replicas: 0`, asserting `status.phase == Degraded`); missing keyless & keyed `optional: false` Secret sets `InputsReady=False/ReferenceNotFound`; fixing the ref clears `InputsReady` after `ObservedGeneration >= Generation`.
- **RBAC & real-manager test (`test/manifests/rbac_test.go`, `role_test.go`, `internal/manager/binding_test.go`):** `get` on `""/secrets` allowed, `list`/`watch` on `""/secrets` still `Forbidden`; real manager creates keyless `Secret` **before** creating `Worker` (avoiding `DefaultProjectionInterval = 60s` > 30s timeout under `StoreProbeInterval = 0`), resolves bare `<NAME>` `EnvVar`s on `Deployment` under the generated role alone, and asserts zero errors and zero canary values in `logs.String()`.
- **Mutations (isolated temp copy outside worktree, one at a time, `cygpath -w`, no bash `TMP` var — 16 targeted mutations):**
  1. Collapse consecutive `_` in `NormalizeSecretsStoreName` (`"my..dot--key"`).
  2. Skip `secretsStoreEnvNamePattern.MatchString` check (no-prefix `"123num"`).
  3. Skip `normPrefix[0]` pre-flight check (missing `optional: true` ref with `prefix: "1-"`).
  4. Skip `isReservedWorkerdEnvName` check (`WORKERD_CLUSTER_BUCKET` / `LD_PRELOAD`).
  5. Skip duplicate `seen[envName]` check (cross-ref collision).
  6. Skip `hmackey.SecretName` refusal (with present dummy Secret + `Get`-counting wrapper).
  7. Skip `ClusterKeyName`/`StoreCredsName` refusal.
  8. Skip `secret.Type == SecretTypeServiceAccountToken` refusal.
  9. Skip `secret.Labels[ManagedByLabel] == ManagedByValue` refusal.
  10. Skip `optional: true` skip on missing keyless Secret.
  11. Skip `optional: false` `ReferenceNotFound` on missing keyless Secret.
  12. Skip sorting `envVars` (two out-of-order refs: `Z_KEY`, `A_KEY`).
  13. Drop `Optional: ptr.To(true)` propagation on `SecretKeySelector`.
  14. Append `secretsStoreEnv` on `stage` container too.
  15. Skip `len(secret.Data) > MaxEnvRefKeys` check (and separate or sub-check `total >= MaxEnvOverlayEntries` across 5 refs).
  16. Skip `inputsCond != nil` early return in `reconcileFleet` (assert `Deployment` is not applied on `BindingNameConflict`/`ReferenceNotFound`), plus `BuildDeployment` duplicate-env check & `IsDNS1123Subdomain` check.
- **Full verification matrix & closing checklist:** `./hack/manifests.sh` (only descriptions + `role.yaml` `get` changed), `./hack/build.sh`, `./hack/lint.sh`, `./hack/verify-crds.sh` (`1.28.3`), `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh`, `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh` (rerun in full on exact final tree), plus 3-line closing checklist.

### Plan review

Pinned to `db4b04c`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Kubernetes API design (Mistral 5 Flash) | `sound with changes` (0 blockers, 3 mediums, 5 lows, 3 infos) | Step 6.2 API design review (Mistral 5 Flash) |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (2 blockers, 2 majors, 5 mediums — triggers focused second review) | Step 6.2 cloud-native review (Mistral 5 Nano) |
| Work plan (Gemini Helium Extra) | `sound with changes` (0 blockers, 3 majors, 7 minors, 3 nits) | Step 6.2 work-plan review (Gemini Helium Extra) |

All accepted findings folded into the revised plan above (plus `probe-6-2-env.log` verifying `Config.Env`). Declined items recorded in §2 with reasons.

Focused second plan review (pinned to `391dd97`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Cloud-native & security, 2nd pass (Mistral 5 Nano) | `sound with changes` (0 blockers, 0 majors, 2 editorial minors N1–N2, 1 info N3) | Step 6.2 plan focused 2nd review (Mistral 5 Nano) |

Note on N1–N3 (resolved directly in implementation): `resolveResources(worker, systemNamespace)` was updated across all 12 `deployment_test.go` sites and `worker.go:324`; mutations M15/M16/M17/M18/M19 were each isolated into single checks (`19/19` killed); `TestIsReservedWorkerdEnvName` covers every prefix and all 26 exact names in `reservedWorkerdEnvNames`.

### Implementation & verification

Matches the revised plan point-by-point (zero CRD schema/CEL/pattern changes — description-only diff in `api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml`; zero stager/contract changes; `ContractVersion` stays `3`; single `get` line added to `config/rbac/role.yaml`):
- `internal/controller/secretsstore.go` (new), `secretsstore_test.go` (new) — `MaxSecretsStoreRefs = 32`, `NormalizeSecretsStoreName` (1:1 ASCII mapping), `secretsStoreEnvNamePattern` (`^[A-Z_][A-Z0-9_]*$`), `isReservedWorkerdEnvName` (14 prefixes + 26 exact names tied to `probe-6-2-workerd.log` and `probe-6-2-env.log`), `validateWorkerSecretRefName` (`IsDNS1123Subdomain`, `kworkerd-hmac-key` in `systemNamespace`, `ClusterKeyName`, `StoreCredsName`), and `resolveSecretsStoreEnv` (4-value return, pre-flight bounds + `normPrefix[0]`, uniform `direct.Get` for both keyed and keyless refs refusing `SecretTypeServiceAccountToken` and `app.kubernetes.io/managed-by: kworkerd`, `ReferenceNotFound` on missing optional-false Secrets/keys, `BindingNameConflict` on leading digits/reserved/collisions, sorted deterministic `EnvVar` slice, fixed sanitized messages).
- `internal/controller/deployment.go`, `deployment_test.go`, `deployment_envtest_test.go` — `RuntimeOptions.SystemNamespace`, `resolvedResources.secretsStoreEnv`, `resolveResources(worker, systemNamespace)` invoking `validateWorkerSecretRefName` on all 5 Worker Secret-ref paths, `BuildDeployment` appending `secretsStoreEnv` after all literal operator env vars & `telemetryEnv` with duplicate-name defense-in-depth, and `TestSecretsStoreEnvLifecycle`.
- `internal/controller/worker.go`, `clusterkey.go`, `rbac.go`, `cmd/manager/main.go`, `internal/manager/binding_test.go` — `RuntimeOptions.SystemNamespace` wired everywhere, `reconcileFleet` calling `resolveSecretsStoreEnv` with `ssInputsCond != nil` early return preserving `Deployment` (and transitioning `replicas: 0` `status.phase` to `Degraded`), separate `+kubebuilder:rbac:groups="",resources=secrets,verbs=get` marker (leaving combined `secrets;configmaps create;patch;delete` intact), and stale comments updated.
- `api/v1alpha1/worker_types.go`, regenerated `api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml`, regenerated `config/rbac/role.yaml`, `test/manifests/{rbac_test,role_test}.go` (`clusterRules["/secrets"]` adds `get`, `list`/`watch` remain `Forbidden`, real manager resolves keyless `secretsStoreRefs` created before `Worker` under the generated role with canary log scan).
- `docs/{architecture,api-reference,development,roadmap}.md`, `README.md`, `examples/worker-inline-do.yaml`, `examples/worker-oci-bundle.yaml` synced (bare `<NAME>`, `2024-04-03` stager floor, `POD_` defensive reservation, `InputsReady` §6 semantics, §7 sanitization policy & caps, `README.md` `--contract=3`, R1 closed).

Verification & mutations:
- **Full matrix (exit `0`):** `./hack/build.sh` (0), `./hack/lint.sh` (`0 issues.`, 0), `ENVTEST_K8S_VERSION=1.28.3 ./hack/verify-crds.sh` (0), `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh` (0), `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh` (0).
- **Isolated mutations (`<scratch>/mutations-6-2.log`):** `MUTATIONS_6_2 KILLED=19 SURVIVED=0` (`M01`–`M19`).

### Implementation review

Pinned to `09ec283`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Implementation (Gemini Helium) | `sound with changes` (0 blockers, 0 majors, 1 medium, 6 lows) | Step 6.2 implementation review (Gemini Helium) |

All findings closed in the review-fix commit following `09ec283` (zero production-code defects): added `systemNamespace_forwards_hmac_guard` envtest (both `secretRefs` and `secretsStoreRefs`, asserting `InvalidResources` and `0` Secret `Get` calls); added keyless oversize `Prefix` & `prefix+key` bounds, `Optional: true` on `sa-tok`/`victim-cluster-key`/missing-keyed/existing-keyless, exact-limit acceptance (`32` refs, `256` explicit & keyless keys, `1024` total across `4x256` refs), and non-system `kworkerd-hmac-key` test in `secretsstore_test.go`; extended `BuildDeployment` test with OTLP ordering & duplicate-slice checks; added canary-absence, `dep.ResourceVersion` retention on `ReferenceNotFound`, and `ObservedGeneration < Generation` persistence assertions in `TestSecretsStoreEnvLifecycle`; and updated the 5 stale doc lines in `docs/development.md:107`, `docs/roadmap.md:23`, and `docs/api-reference.md:177,216,235`.

**Step 6.2 closing checklist:**
- `Step 6.2 commits:` `db4b04c` (plan), `391dd97` (revised plan), `09ec283` (impl), `94e6338` (review fixes).
- Fix-mutation logs: `<scratch>/mutations-6-2-fix.log` (`FIX_MUTATIONS_6_2 KILLED=9 SURVIVED=2`; `F01`, `F04`–`F11` killed; `F02_worker_resolveSS_empty_sysns` is defense-in-depth behind `resolveResources` `F01`, and `F03_keyless_prefix_cap` is defense-in-depth behind `F04` for non-empty Secrets).
- `docs/api-reference.md` §7 check: updated (`ReferenceNotFound`, `InvalidResources`, `BindingNameConflict`, sanitization policy, and `Suspended -> Degraded` exception).

## Step 6.3 — Change detection, value-stripping `RefCache`, full `ReferenceNotFound`, `InputsReady=True`, RBAC completion, canary Secret & HMAC-key-loss tests (roadmap 6.3)

### Plan (revised after three plan reviews)

#### 1. Pre-plan probe

- **`<scratch>/probe-6-3-refcache.log`** (isolated temp copy, deleted after run):
  - `controller-runtime` v0.25.3 cluster-wide `cache.New(cfg, cache.Options{Scheme: scheme, DefaultTransform: stripValues})` (no `DefaultNamespaces`) added via `mgr.Add(refCache)` alongside `Client.Cache.DisableFor: [&corev1.Secret{}]` **passed on both `envtest 1.28.3` (`s.rv=194 cm.rv=195`) and `envtest 1.35.0` (`s.rv=203 cm.rv=204`)**.
  - Verified `stripValues` drops `Data`, `StringData`, `BinaryData`, and `Annotations` on both `Secret` and `ConfigMap` while preserving `UID` and `ResourceVersion`, and `mgr.GetClient().Get` still reads live `Secret` values directly from the API server.
- **Unprobed assumptions (verified live in Step 6.4 k3d):** live `can-i` for cluster-wide `secrets` `get;list;watch` + `serviceaccounts` `get` (with `OwnerReferencesPermissionEnforcement`), real-cluster Secret/ConfigMap rotation triggering a single `Deployment` rollout, and HMAC-key-loss single rollout against real pods/kube-controller-manager.

#### 2. Scope, RBAC & earlier-block files touched

- **Zero CRD changes (`api/` untouched), zero stager/contract changes (`ContractVersion` stays `3`), zero new condition reason constants (`conditions.go` untouched).**
- **RBAC delta (completes Entry Decision #1 as amended in Step 6.2):**
  - Keep existing `+kubebuilder:rbac:groups="",resources=secrets,verbs=get` and combined `secrets;configmaps create;patch;delete` markers untouched.
  - Add two separate markers in `internal/controller/rbac.go`:
    - `+kubebuilder:rbac:groups="",resources=secrets,verbs=list;watch`
    - `+kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get`
  - Regenerate `config/rbac/role.yaml` via `bash ./hack/manifests.sh` (merges `secrets` to `create;delete;get;list;patch;watch` and adds `serviceaccounts` `get`).
  - Update `test/manifests/rbac_test.go`: `clusterRules["/secrets"]` adds `"list", "watch"`, add `clusterRules["/serviceaccounts"] = {verbs: []string{"get"}}`, remove the 4 `secrets` `list`/`watch` entries from `refused` (`default`, `controllerNamespace`), and add `serviceaccounts` `list`/`watch`/`patch`/`delete` refusals in **both** `default` and `controllerNamespace` (mirroring existing `create`). Note `roleRules[credentialsNamespace]["/secrets"]` and `roleRules[controllerNamespace]["/secrets/kworkerd-hmac-key"]` `get` are now redundant with the `ClusterRole` grant (kept in `Role`s for explicitness).
- **D3 & threat-model clarification (explicitly accepted):** Kubernetes list/watch and `direct.Get` carry full `Secret` objects on the wire into the controller process before `stripValues` runs (there is no metadata-only `Secret` API). D3 guarantees **zero `Secret` values stored in any cache** (`stripValues` drops `Data`, `StringData`, `BinaryData`, `Annotations`, and `ManagedFields` before cache storage, and `Client.Cache.DisableFor` keeps `r.client` uncached). Because the manager `Deployment` runs `replicas: 1` with `strategy: Recreate` (Block 2.1), standby non-leader informers do not run in normal operation; `RefCache` leader-only gating is noted as a future option if multi-replica standby managers are ever introduced. `Loader.Start` reads `kworkerd-hmac-key` once per election (`Recreate` / next election rolls fleets on key loss; live reload during an active lease is out of scope for `v1alpha1`).

**Earlier-block files touched** (named per Working Loop rule for the work-plan reviewer):
- Block 2: `internal/controller/rbac.go` + `config/rbac/role.yaml`, `internal/controller/indexes.go`, `internal/controller/binding_fake_test.go:29` (`indexedBuilder`), `test/manifests/rbac_test.go`, `test/manifests/role_test.go` (both `List` `Forbidden` checks at `:230` and `:435` + comments), `internal/manager/binding_test.go`, `internal/manager/controllers_test.go` (`requestCounter` records `secretGetNames`).
- Block 3: `internal/controller/sources.go`, `internal/controller/sources_test.go`, `internal/controller/register.go`, `internal/controller/worker.go`, `internal/manager/projection_test.go`, `internal/manager/storestatus_test.go` (unchanged `refCache` → `sourceToStores` coverage).
- Block 4: `internal/controller/deployment.go` (`resolveResources` + `telemetryEnv` comment `:560-561`), `internal/controller/rollout.go`, `internal/controller/deployment_test.go`, `internal/controller/deployment_envtest_test.go` (`:306`, `:838`, `:958`, `:1207`), `internal/controller/rollout_test.go` (12 `computeReconciledDigest` calls across 11 lines), `internal/controller/rollout_envtest_test.go` (`:380`, `:740`, `:762`), `internal/manager/clusterkey_test.go`, `internal/manager/rollout_test.go`.
- Block 6 (Step 6.2): `internal/controller/secretsstore.go` (uses `cachedSecretMeta` memo + `isKworkerdManagedObject` + returns `[]refDigestEntry`), `internal/controller/secretsstore_test.go`.
- Docs: `docs/architecture.md` (§2, §3, `:148`), `docs/api-reference.md` (§3.3, §6, §7), `docs/development.md` (RBAC, caches, projections, telemetry, `reconciledRevision`, cost per interval, D3 wire-decode note), `docs/roadmap.md` (`:23` D4, row `6.3`).

#### 3. Design

1. **Single cluster-wide value-stripping `RefCache` (`internal/controller/sources.go`, `internal/controller/register.go`):**
   - Replace `NewSourceCache` with `NewRefCache(config *rest.Config, scheme *runtime.Scheme) (SourceCache, error)` (deleting `NewSourceCache` cleanly — zero dead code, zero test/prod divergence). `NewRefCache` calls `cache.New(config, cache.Options{Scheme: scheme, DefaultTransform: stripValues})` (no `DefaultNamespaces`).
   - `stripValues` retains only allowlisted metadata (`Namespace`, `Name`, `UID`, `ResourceVersion`, `Labels`, `OwnerReferences`, `DeletionTimestamp`) and drops `Data`, `StringData`, `BinaryData`, `Annotations`, and `ManagedFields` on `*corev1.Secret`, `*corev1.ConfigMap`, and defensively `*metav1.PartialObjectMetadata`.
   - **Remove `Owns(&corev1.ConfigMap{}, builder.OnlyMetadata)`** from `RegisterWorker` (eliminating the duplicate unsanitized `PartialObjectMetadata` `ConfigMap` informer in the main cache!). Owned `<name>-source`, `<name>-env`, and `<name>-store-ca` `ConfigMap` changes are instead delivered through `RefCache` via `ownedConfigMapToWorker` (checking `metav1.GetControllerOf` for `Kind == "Worker"` and `APIVersion == v1alpha1.GroupVersion.String()`).
   - Keep `Client.Cache.DisableFor: [&corev1.Secret{}]` on `r.client` untouched (D3).
   - Add variadic `predicates ...predicate.TypedPredicate[ctrlclient.Object]` parameter to `watchSources`, passing them into `source.Kind(sources, obj, handler, predicates...)`. Attach `refChangedPredicate()` (with nil guards on `ObjectOld`/`ObjectNew`; fires on Create/Delete/Generic and on Update when `old.GetResourceVersion() != new.GetResourceVersion() || old.GetUID() != new.GetUID()`) to **both** `Worker` and `ClusterStore` watches (skips resync no-ops for stores too).

2. **Field indexes & watch mapping (`internal/controller/indexes.go`, `internal/controller/sources.go`, `internal/controller/binding_fake_test.go`):**
   - Export extractor functions from `indexes.go` and register them in both `RegisterIndexes` and `binding_fake_test.go`'s `indexedBuilder`:
     - `SecretRefIndex = "spec.secretRefs"` (values `"<namespace>/<name>"`, deduplicated): `spec.env.secretRefs`, `spec.env.secretsStoreRefs`, `spec.source.oci.pullSecretRefs`, `spec.runtime.imagePullSecrets`, `spec.runtime.telemetry.otlpHeadersSecretRef`.
     - `ConfigMapRefIndex = "spec.configMapRefs"` (values `"<namespace>/<name>"`, deduplicated): `spec.env.configMapRefs`.
   - `refOrSourceToWorkers(reader)` combines `sourceToWorkers(reader)` (for `ClusterStore` sources), `ownedConfigMapToWorker` (for controller-owned `Worker` `ConfigMap`s), and `refToWorkers(reader)` (querying `SecretRefIndex` or `ConfigMapRefIndex` on `obj.GetNamespace() + "/" + obj.GetName()`), deduplicated by `types.NamespacedName`.
   - `ServiceAccount` has no watch (checked via `direct.Get` + `--store-probe-interval` requeue, keeping `serviceaccounts` RBAC at `get` only; SA creation after `ReferenceNotFound` clears within one interval, ≤60s default).

3. **Unified reference validation, immutable memo & digest entries (`internal/controller/refs.go`):**
   - `type cachedSecretMeta struct { found bool; isSAToken bool; isManaged bool; uid types.UID; rv string; keys map[string]struct{} }`: immutable per-reconcile memo (never retains `Data`/values, memoizes `NotFound` with `found: false`, shared across `resolveWorkerRefs` and `resolveSecretsStoreEnv`, discarded on return).
   - `isKworkerdManagedObject(obj metav1.Object) bool`: returns `true` if `obj.GetLabels()[ManagedByLabel] == ManagedByValue` **OR** any `OwnerReference` has `APIVersion == v1alpha1.GroupVersion.String() && Kind == "Worker"` (defends against label removal while `OwnerReference` remains). Used across all 5 Secret-ref fields and `configMapRefs`.
   - `type refDigestEntry struct { kind, name, uid, resourceVersion string }`.
   - Static checks in `resolveResources(worker, systemNamespace)` (returning `InvalidResources`, fixed field-path messages only):
     - `spec.env.configMapRefs[i].name`: `IsDNS1123Subdomain`, refuses `SourceConfigMapName(worker)`, `EnvOverlayConfigMapName(worker)`, and `StoreCAName(worker)`.
     - `spec.runtime.serviceAccountName` (when non-nil): `IsDNS1123Subdomain`.
   - `resolveWorkerRefs(ctx, direct, worker, systemNamespace)` (fixed order: static `InvalidResources` first, then dynamic checks; per-reconcile `secretMemo`):
     - `spec.env.configMapRefs`: `direct.Get` → `NotFound` skipped if `optional: true` else `InputsReady=False/ReferenceNotFound`; refuses `isKworkerdManagedObject(cm)` (`InvalidResources`); explicit `keys[]` checked in `cm.Data` then `cm.BinaryData` (if missing from both: skip if `optional: true` else `ReferenceNotFound`, zero raw key name; if served from `BinaryData`, require `utf8.Valid(raw)` else `InvalidResources`, preventing predictable stager exit `1`); appends `refDigestEntry{kind: "cm", name, uid, rv}` (empty `uid`/`rv` if absent optional).
     - `spec.env.secretRefs`: `fetchSecretMeta` → `NotFound` skipped if `optional: true` else `ReferenceNotFound`; refuses `isSAToken` and `isManaged` (`InvalidResources`); explicit `keys[]` missing from `keys` skipped if `optional: true` else `ReferenceNotFound` (zero raw key name); appends `refDigestEntry{kind: "secret", name, uid, rv}` (empty `uid`/`rv` if absent optional).
     - `spec.env.secretsStoreRefs`: calls `resolveSecretsStoreEnv` passing `secretMemo` (zero duplicate `Get`s) and appends `refDigestEntry{kind: "secrets-store", name, uid, rv}` (empty `uid`/`rv` if absent optional).
     - `spec.source.oci.pullSecretRefs`: `fetchSecretMeta` → `NotFound` → `ReferenceNotFound`; refuses `isSAToken` and `isManaged` (`InvalidResources`); requires `corev1.DockerConfigJsonKey` → else `ReferenceNotFound`. **Excluded** from `refDigestEntry` (pull-time only).
     - `spec.runtime.imagePullSecrets`: `fetchSecretMeta` → `NotFound` → `ReferenceNotFound`; refuses `isSAToken` and `isManaged` (`InvalidResources`); requires `corev1.DockerConfigJsonKey` (or `corev1.DockerConfigKey` when `secret.Type == corev1.SecretTypeDockercfg`) → else `ReferenceNotFound`. **Excluded** from `refDigestEntry`.
     - `spec.runtime.telemetry.otlpHeadersSecretRef`: `fetchSecretMeta` → `NotFound` → `ReferenceNotFound`; refuses `isSAToken` and `isManaged` (`InvalidResources`); requires `ref.Key` (default `"headers"`) → else `ReferenceNotFound` (zero raw key name). **Included** in `refDigestEntry{kind: "otlp-secret", name, uid, rv}`.
     - `spec.runtime.serviceAccountName`: `direct.Get` on `corev1.ServiceAccount` → `NotFound` → `ReferenceNotFound`. **Included** in `refDigestEntry{kind: "sa", name, uid: string(sa.UID), resourceVersion: ""}` (UID only so same-name SA replacement rolls pods while harmless metadata edits do not). Namespace remains the trust boundary for which SAs a `Worker` may bind.
   - `computeReconciledDigest(holder, worker, opts, envOverlayJSON, refVersions)` (`internal/controller/rollout.go`): copies and sorts `refVersions` by **all** fields (`kind`, `name`, `uid`, `resourceVersion`), and when `len(refVersions) > 0` appends `"refs", kind, name, uid, rv` for each entry **before** `"workerd"`. Called in `reconcileFleet` **after** `resolveWorkerRefs` (before applying children/`Deployment`). `ClusterStore` sources stay in their existing `kworkerd.io/store-creds-revision` and `kworkerd.io/store-ca-revision` annotations (`s3://` auto-reloads; `sourceDigest` covers Worker-level inputs). Metadata-only `resourceVersion` bumps on `Secret`/`ConfigMap` roll pods (accepted and documented because Kubernetes provides no content-only version).

4. **`InputsReady=True` with real pod inspection evidence (`internal/controller/rollout.go`, `internal/controller/worker.go`):**
   - `inspectPods` returns `(pf podFailure, inspectedPod bool, err error)` where `inspectedPod` is `true` **only** when `rsUID != ""` and at least one non-terminating pod owned by `rsUID` was inspected.
   - On controller-side failure (`refInputsCond != nil`), return early with `deriveReady(storeReady, clusterKey, refInputsCond, nil)` leaving `Deployment` untouched (`replicas: 0` moves `status.phase` to `Degraded`).
   - After `Deployment` apply and `inspectPods`:
     - If `pf.inputsReason != ""`: emit `InputsReady=False/<pf.inputsReason>`.
     - Else if `desired == 0`: emit `InputsReady=True` (`"all referenced objects exist"`).
     - Else if `pf.fleetReason != ""` (exits `20`, `21`, unmapped `StagingFailed` exit `2`, `ImagePullBackOff`): **remove** `InputsReady` (never set `InputsReady=True` on a failed pod; preserves `rollout_envtest_test.go:491,692,714` and `docs/api-reference.md` §6/§7!).
     - Else if `inspectedPod`: emit `InputsReady=True` (`"all referenced objects exist and no staging failure observed"`).
     - Else (`desired > 0 && !inspectedPod`): leave prior `InputsReady` untouched until a pod of the current `ReplicaSet` is inspected (or `replicas: 0`).

5. **Existing test updates (exact sites):**
   - `internal/controller/deployment_envtest_test.go`: create `ServiceAccount/wk-sa` (`:306`), `Secret/regcred` with `.dockerconfigjson` (`:838`), `ConfigMap/app-cm` (`:958`), and update `TestSecretsStoreEnvLifecycle` (`:1207`) to expect `InputsReady=True`.
   - `internal/controller/rollout_envtest_test.go`: create `Secret/otel-sec` with `headers` (`:380`), keep `:491`/`:692`/`:714` `InputsReady == nil` (exits `2`/`20`/`21`), and update `:740` (recovered pod) and `:762` (`replicas: 0`) to expect `InputsReady=True`.
   - `internal/controller/rollout_test.go`: pass `nil` for `refVersions` on all 12 existing `computeReconciledDigest` calls (across 11 lines) + add sort/rotation/absent-optional/empty unit tests.
   - `internal/controller/sources_test.go`: cover `stripValues` (incl. `ManagedFields` + `PartialObjectMetadata`), `refChangedPredicate` (incl. nil guards and resync no-op), and `refOrSourceToWorkers` (incl. `ownedConfigMapToWorker` + dedup).
   - `internal/manager/controllers_test.go`: extend `requestCounter` with `secretGetNames` (`namespace/name`).
   - `internal/manager/binding_test.go`: migrate to `NewRefCache` and store on `controllersInst.sources`.
   - `internal/manager/projection_test.go`: assert `ns/projected-a` IS in `refCache` with empty values/annotations/`ManagedFields`, and switch `secretReads()` checks to per-test deltas/namespace filters verifying zero `Get`s of `cluster-key` or `store-creds`.
   - `internal/manager/clusterkey_test.go`: update `secretRequests()` check for cluster-wide `RefCache` and assert `0` `Get`s of `<name>-cluster-key` via `secretGetNames`.
   - `internal/manager/rollout_test.go`: **add** `corev1.DockerConfigJsonKey` alongside existing `"headers"` on `Secret/otel-headers` (do not overwrite `"headers"`), and update lines `:187-197` to assert `refCache` strips values and `0` `Get`s of `cluster-key`/`store-creds`.
   - `test/manifests/rbac_test.go`: `clusterRules` adds `secrets` `list;watch` and `serviceaccounts` `get`; removes 4 `secrets` `list`/`watch` refusals; adds `serviceaccounts` `list`/`watch`/`patch`/`delete` in both `default` and `controllerNamespace`.
   - `test/manifests/role_test.go`: replace **both** `secrets` `List` `Forbidden` checks (`:230`, `:435`) with `secrets` `Update` `Forbidden` and `serviceaccounts` `List` `Forbidden`; update comments; test missing `serviceAccountName` → `ReferenceNotFound` and canary `Secret` rotation under the generated role.

#### 4. Documentation updates (same implementation commit)

- `docs/architecture.md` (§2, §3, `:148`: `RefCache` + D3 wire-decode note, `serviceaccounts` `get`, `refVersions` incl. SA UID, `pullSecretRefs`/`imagePullSecrets` excluded, `s3://` auto-reload, `Loader` once-per-election).
- `docs/api-reference.md` (§3.3: remove "until Step 6.3" rotation caveat, SA trust boundary; §6: `InputsReady=True` gated on real pod inspection or `desired == 0`, clarify *the managed Deployment's* `status.observedGeneration >= generation`; §7: all 7 `ReferenceNotFound` paths, `isKworkerdManagedObject` label+`ownerReferences` refusal, `BinaryData` UTF-8 check, `serviceAccountName` DNS-1123 check).
- `docs/development.md` (RBAC, caches, projections, telemetry, `reconciledRevision`, cost per interval, D3 wire-decode note, `Recreate` / once-per-election HMAC loader).
- `docs/roadmap.md` (`:23` D4 + row `6.3`).

*Editorial notes from focused 2nd plan review (`97ba99c`):* swapped `:740`/`:762` descriptions corrected above; remaining present-tense sentences describing Step 6.3 changes reflect the revised plan implemented below.

#### 5. Tests, mutations & verification plan

- **Unit tests (`internal/controller/refs_test.go`):** all 7 ref types (`ReferenceNotFound` on missing object & missing key, `ConfigMap` valid vs non-UTF-8 `BinaryData`, `optional: true` skipped), `ServiceAccountToken` & `isKworkerdManagedObject` (both label AND label-removed-with-`ownerReference`!) refusal on all 5 Secret-ref paths and `configMapRefs`, `corev1.DockerConfigKey` accepted for `SecretTypeDockercfg`, `serviceAccountName` DNS-1123 validation, `cachedSecretMeta` dedup (same Secret in two fields + absent optional fetched once), `refDigestEntry` full-field sort + `digest([absent]) != digest(nil)` + rotation moves digest + SA UID replacement moves digest + `pullSecretRefs`/`imagePullSecrets` excluded, `SecretRefIndex` & `ConfigMapRefIndex` dedup and `"ns/name"` format, zero canary values/raw key names in messages.
- **Envtest (`deployment_envtest_test.go`, `rollout_envtest_test.go`, `1.28.3` & `1.35.0`):** `ReferenceNotFound` for each ref type (`Deployment` untouched), `InvalidResources` for SA token / managed Secret / managed ConfigMap, `InputsReady` omitted on `rsUID == ""` / no-pod / exits `2`/`20`/`21` and set to `True` on `inspectedPod && pf.fleetReason == ""` and `desired == 0`.
- **Real-manager tests (`internal/manager/refs_test.go`, `hmackey_rollout_test.go`):**
  - **Canary Secret & ConfigMap rotation test:** separate `Secret`s per indexed field (including a dedicated `otlpHeadersSecretRef`-only `Worker`!) + a `ConfigMap` with `BinaryData` and `last-applied-configuration` annotation on canary `Secret`/`ConfigMap`; assert `refCache` holds empty `Data`/`StringData`/`BinaryData`/`Annotations`/`ManagedFields` + non-empty `UID`/`ResourceVersion`; assert canary appears in **0** manager logs, **0** `Worker` status/conditions/annotations, **0** `<name>-env`/`Deployment` JSON, and **0** serialized `metrics.Registry.Gather()` lines; rotate each `Secret` and `ConfigMap` (zero `Worker` edits) and assert `sourceDigest` and `Deployment` annotation change **once** within `< storeProbeInterval/2`.
  - **HMAC-key-loss one-rollout-per-`Worker` test (isolated subprocesses via `os.Executable()` helper pattern, avoiding duplicate process-global controller names!):** subprocess 1 runs with `LeaderElect: true` + `shortLease`, unique `SystemNamespace`, `MetricsBindAddress: "0"`, `HealthProbeBindAddress: "127.0.0.1:0"`, reconciles `wa` & `wb`, exits cleanly; parent records `rev1`/`dep.Generation` and deletes `kworkerd-hmac-key`; subprocess 2 starts with `LeaderElect: true` + `shortLease` (creates new key on next election), reconciles `wa` & `wb` -> assert `rev2 != rev1`, `dep.Generation` increments by **exactly 1** per `Worker`, and an idle second reconcile leaves both unchanged.
- **Mutations (isolated temp copy outside worktree, one at a time, `cygpath -w`, no bash `TMP` var — 18 isolated mutations):**
  1. Remove `stripValues` from `NewRefCache`.
  2. Omit `Annotations = nil` in `stripValues` (canary `last-applied-configuration`).
  3. Omit `BinaryData = nil` in `stripValues` (canary `BinaryData`).
  4. Omit `ManagedFields = nil` in `stripValues`.
  5. Drop `otlpHeadersSecretRef` from `SecretRefIndex` (unmasked by dedicated `otlp`-only `Worker` + `< storeProbeInterval/2`).
  6. Drop `ConfigMapRefIndex` extraction (unmasked by `< storeProbeInterval/2`).
  7. Skip `refVersions` in `computeReconciledDigest`.
  8. Skip sorting `refVersions`.
  9. Drop absent optional `""`/`""` entry from `refVersions` (killed by explicit `digest([absent]) != digest(nil)` unit test).
  10. Include `pullSecretRefs` in `refVersions`.
  11. Skip `ServiceAccountToken` check in `secretRefs`/`otlpHeadersSecretRef`.
  12. Skip `ownerReferences` branch in `isKworkerdManagedObject` (killed by label-removed test).
  13. Skip `BinaryData` UTF-8 check on `configMapRefs`.
  14. Skip `serviceAccountName` `direct.Get` check / UID entry.
  15. Emit `InputsReady=True` when `pf.fleetReason != ""` (killed by exit `2`/`20`/`21` test).
  16. Emit `InputsReady=True` when `!inspectedPod` (killed by `rsUID == ""` / no-pod test).
  17. Skip `refInputsCond != nil` early return in `reconcileFleet`.
  18. Skip `secretMemo` dedup / `NotFound` memoization.
- **Full verification matrix & closing checklist:** `bash ./hack/manifests.sh`, `bash ./hack/build.sh`, `bash ./hack/lint.sh`, `ENVTEST_K8S_VERSION=1.28.3 bash ./hack/verify-crds.sh`, `ENVTEST_K8S_VERSION=1.28.3 bash ./hack/test.sh`, `ENVTEST_K8S_VERSION=1.35.0 bash ./hack/test.sh`, plus 3-line closing checklist.

### Plan review

Pinned to `d1289ea`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Kubernetes API design (Mistral 5 Flash) | `sound with changes` (0 blockers, 3 mediums, 5 lows, 3 infos) | Step 6.3 API design review (Mistral 5 Flash) |
| Cloud-native & security (Mistral 5 Nano) | `not sound` (1 blocker, 5 majors, 3 mediums, 1 low — triggers focused second review) | Step 6.3 cloud-native review (Mistral 5 Nano) |
| Work plan (Gemini Helium Extra) | `sound with changes` (0 blockers, 5 majors, 4 minors, 1 nit) | Step 6.3 work-plan review (Gemini Helium Extra) |

All accepted findings folded into the revised plan above; declined scope boundaries (cluster-wide `Secret` reads under Entry Decision #1, `Recreate` / once-per-election HMAC loader instead of live key reload, accepted `resourceVersion` churn on metadata-only writes, and `Worker`-only `sourceDigest` leaving `ClusterStore` sources on their own annotations) are recorded explicitly in §2 and §3.

**Focused second review** (triggered by Mistral 5 Nano `not sound` verdict; pinned to `97ba99c`):

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Cloud-native & security (Mistral 5 Nano) | `sound with changes` (0 blockers, 0 majors, 2 editorial lows, 1 info — both lows resolved above) | Step 6.3 plan focused 2nd review (Mistral 5 Nano) |

### Implementation & Independent Code Reviews (`ecdbb39`)

Step 6.3 implementation committed at `ecdbb39` (`97ba99c..ecdbb39`). Initial mutation logs:
- `<scratch>/mutations-6-3.log` (`MUTATIONS_6_3 KILLED=17 SURVIVED=1`; note `M05`, `M14`, and `M16` were `[build failed]` kills, later re-verified as compilable behavioral mutations `F13_m05_otlp_idx`, `F14_m14_sa_uid`, and `F15_m16_stage_true`).
- `<scratch>/mutations-6-3-m06.log` (`RESULT M06: KILLED` after splitting dedicated `w-cm-only` Worker).

Two reviews ran against pinned commit `ecdbb3904e84027e1339f8a46a3db4061e201352`:

| Reviewer | Scope | Verdict | Thread |
| :--- | :--- | :--- | :--- |
| Implementation review (Gemini Helium, `high`) | Step 6.3 (`97ba99c..ecdbb39`) | `sound with changes` (0 blockers, 0 majors, 7 lows, 1 info) | Step 6.3 implementation review (Gemini Helium) *(prior attempt `step-6-3-impl-review-helium` hit provider quota before returning a review)* |
| Independent code review (Gemini 4 Neon, `xhigh`) | Blocks 1–6 (`ecdbb39`) | `sound with changes` (2 blockers, 3 majors, 1 medium, 6 minors, 2 nits — triggers focused 2nd review on `gemini-4-neon`) | Independent code review Blocks 1-6 (Gemini 4 Neon) |

#### Disposition of Helium Step 6.3 implementation review findings

| # | Severity | Finding | Disposition |
| :--- | :--- | :--- | :--- |
| 1 | Low | P1: `refDigestEntry` `name` tie-breaker untested | Fixed in `internal/controller/refs_test.go` (same `kind`, distinct `name` `"a"`/`"b"` in reverse order; killed by `F08_sort_name`). |
| 2 | Low | P2: `isKworkerdManagedObject` `APIVersion` check untested | Fixed in `internal/controller/refs_test.go` (`other.example.com/v1` + `Kind: "Worker"`; killed by `F09_managed_gv`). |
| 3 | Low | P8/P9: `resolveResources` static wiring for `serviceAccountName`/`configMapRefs` untested | Fixed in `internal/controller/refs_test.go` (`TestValidateStaticRefNames` calls `resolveResources` directly; killed by `F10_val_sa_name`, `F11_val_cm_name`). |
| 4 | Low | Owned-only `ConfigMap` mapping masked by `ConfigMapRefIndex` | Fixed in `internal/controller/sources_test.go` (owned-only `ConfigMap` not in `configMapRefs`; killed by `F12_owned_cm_map`). |
| 5 | Low | Typed-nil defensive gap in `typedPredicates` | Fixed in `internal/controller/sources.go` (`asClientObject` using `reflect.Pointer` nil check) + test in `sources_test.go`. |
| 6 | Low | Doc/comment drift (`ownedConfigMapToWorker`, `register.go`, `development.md:89`) | Fixed in `internal/controller/register.go` and `docs/development.md` (alongside `r.remove` `direct.Get` cost note). |
| 7 | Low | `M05`/`M14`/`M16` were `[build failed]` kills in `mutations-6-3.log` | Re-verified compilably as `F13_m05_otlp_idx`, `F14_m14_sa_uid`, and `F15_m16_stage_true` (all killed). |
| 8 | Info | `os.Args[0]` in `hmackey_rollout_test.go` | Switched to `os.Executable()`. |

#### Disposition of Neon Blocks 1–6 independent review findings

| # | Severity | Finding | Disposition |
| :--- | :--- | :--- | :--- |
| 1 | **Blocker** | `r.remove` unconditionally deletes `<w>-store-creds`/`<w>-store-ca` without checking ownership | Fixed: added `deleteManagedResult` in `internal/controller/network.go`; `r.remove` (`worker.go`) deletes only `Managed` objects with `UID`/`resourceVersion` preconditions and caches `r.known` only when `Missing` or deleted `Managed` (`deployment_envtest_test.go`, `F01_remove_unconditional`; updated `secretGetCountingClient` / `internal/manager/rollout_test.go` and documented one-time `direct.Get` cost in `docs/development.md`). |
| 2 | **Blocker** | `BuildDeployment` mounts absent `optional: true` `secretRefs`/`configMapRefs` | Fixed: `resolveWorkerRefs` returns `absentOptionalCMs`/`absentOptionalSecs`; `encodeEnvOverlay` preserves original slice indices and returns `""` when empty; `BuildDeployment` skips absent optional refs and only passes `--env-refs-dir` when a ref is mounted (`deployment_envtest_test.go` covers both empty-overlay and non-empty-overlay `wk-attacker-vars`, `F02_mount_absent_opt`). Documented boundary in `docs/architecture.md` and `docs/api-reference.md` §3.3: if a previously valid mounted ref is later deleted and recreated as an SA token or managed object, `InvalidResources` freezes the existing `Deployment` until fixed. |
| 3 | **Major** | `<w>-store-ca` wipes foreign `binaryData` when SSA returns `ownerReferences`+`binaryData` `Invalid` | Fixed in `internal/controller/worker.go` (checks `r.refused(err, desired)` before `/binaryData` removal; `deployment_envtest_test.go`, `F03_foreign_ca_binary`). |
| 4 | **Major** | `StageOCI` cleanup leaves stale non-empty dirs after mid-install crash (`ENOTEMPTY` wedge) | Fixed in `internal/stager/oci.go` (`clearDirEntries(appRoot)` replaces `cleanupPrefixed(appRoot, stagePrefix)`); `TestClearDirEntriesAndMainDotPrefix` tests `StageOCI` startup clearing on Windows+Linux (`F04_clear_dir_entries`) and directory rename on Linux (`golang:1.26` `8b1e44c59c8a`, `--network=none`, `0.03s`). |
| 5 | **Major** | `storeprobe.Targets()` drops `u.Path` prefix and accepts `RawQuery`/`Fragment` | Fixed in `internal/controller/storeprobe.go` (`EndpointPath` prepended in `BucketTarget.do`, rejects `RawQuery`/`Fragment`; `TestTargetsEndpointPathAndValidation`, `F05_endpoint_path`). |
| 6 | **Medium** | `inspectPods` sets `inspectedPod = true` on `Pending`/running `stage` pods | Fixed: `inspectPods` (`rollout.go`) returns `stageSucceeded` only when a non-terminating current-RS pod has `stage` `State.Terminated.ExitCode == 0`; `docs/api-reference.md` §6 updated (`rollout_test.go` incl. `runningStagePod`, `rollout_envtest_test.go`, `F06_stage_succeeded`, `F15_m16_stage_true`). |
| 7 | Minor | Stale `fleetPendingMessage` leaks into live `Ready=Unknown/Reconciling` | Fixed in `internal/controller/binding.go` and `worker.go`. |
| 8 | Minor | `ProbeGCS` stale gen `"1"`, `SignAssertion` `%q`, `TokenCache` pruning & lock across HTTP | Fixed in `internal/controller/storeprobe.go` (`staleGen = "2"` if `"1"`, `json.Marshal`, expired entry pruning + unlock during HTTP; `TestProbeGCSGenerationOneAndSignAssertionJSON`, `F07_gcs_gen1`). |
| 9 | Minor | `DisableFor` omits `&corev1.ConfigMap{}` | Fixed in `internal/manager/manager.go`. |
| 10 | Minor | `NamespaceSelectorRequirement.Key` missing `MinLength=1` | Fixed in `api/v1alpha1/clusterstore_types.go`, regenerated `api/kworkerd.io/v1alpha1/kworkerd.io_clusterstores.yaml`, added `clusterstore-empty-selector-expression-key` to `test/api/table/clusterstore.yaml`. |
| 11 | Minor | `main` rejects `./index.js` and missing `main` returns exit `1` | Fixed in `internal/stager/wrangler.go` and `oci.go` (`allowDotPrefix=true`, `invalidWranglerErr` exit `10`; `oci_test.go`). |
| 12 | Minor | `WriteStatus` doc, `r.probed` mutex + source `UID`, `claimPatch` `json.Marshal` | Fixed in `internal/controller/status.go`, `clusterstore.go`, `storestatus.go`, and `storeclaim.go`. |
| 13 | Nit | `openSourceRoot` symlink check; duplicate CLI flags in `cmd/stager` | Fixed in `internal/stager/inline.go` (`openPinnedNonSymlinkRoot`) and `cmd/stager/main.go` (`onceStringFlag`/`onceInt64Flag` + `cmd/stager/main_test.go`). |
| 14 | Nit | Stale docs/scripts (`development.md`, `register.go`, `api-reference.md:97`, `demo.sh`, `README.md`) | Fixed across all five files (dropped `-n default` from `clusterstore/prod-r2` in `demo.sh`). |

#### Fix-mutation logs (15/15 behavioral kills, 0 surviving, 0 build failures after recheck)

- `<scratch>/mutations-6-3-fix.log` (`F03`, `F04`, `F05`, `F07`, `F08`, `F09`, `F10`, `F11`, `F12`, `F13`, `F14` killed; `F02`/`F06` tightened and `F01`/`F15` syntax fixed).
- `<scratch>/mutations-6-3-fix-recheck.log` (`F01`, `F02`, `F15` killed).
- `<scratch>/mutations-6-3-fix-f06.log` (`F06` killed against `TestInspectPodsTierPrecedence`).

#### Focused second review (triggered by Neon's 2 Blockers on `ecdbb39`; pinned to `7fc7a56`)

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| Independent code review focused 2nd pass (Gemini 4 Neon, `xhigh`) | **`sound`** (0 blockers, 0 majors, 0 mediums, 0 minors; 2 non-blocking nits: `DisableFor` doc wording and `gofmt -l`, both fixed in Step 6.3 close-out below) | Step 6.3 / Blocks 1-6 focused 2nd review (Gemini 4 Neon) |

*(Neon independently verified `build`, `lint: 0 issues.`, `verify-crds 1.28.3`, and all 13 packages on `1.28.3` and `1.35.0` in an isolated `git archive` temp copy, plus all 3 mutation logs confirming 15/15 behavioral kills.)*

**Step 6.3 closing checklist:**
- `Step 6.3 commits:` `d1289ea` (plan), `97ba99c` (revised plan), `ecdbb39` (impl), `7fc7a56` (Helium impl + Neon Blocks 1–6 review fixes), `3611391` (Neon 2nd review & 2 nits).
- Fix-mutation logs: `<scratch>/mutations-6-3.log` (`KILLED=17 SURVIVED=1`, `M05`/`M14`/`M16` build-failed), `<scratch>/mutations-6-3-m06.log` (`M06` killed), `<scratch>/mutations-6-3-fix.log` (11/15 killed), `<scratch>/mutations-6-3-fix-recheck.log` (`F01`/`F02`/`F15` killed), and `<scratch>/mutations-6-3-fix-f06.log` (`F06` killed — 15/15 behavioral kills, 0 surviving, 0 build failures).
- `docs/api-reference.md` §7 check: updated (`ReferenceNotFound` across all 7 paths, `isKworkerdManagedObject` label+`ownerReferences` refusal, `BinaryData` UTF-8 check, `serviceAccountName` DNS-1123 check, §3.3 `keys[].as` and frozen-Deployment boundary, §6 `stage` exit `0` gate).

## Step 6.4 — k3d live verification run (Block 6)

### Plan (revised after Mistral 5 Flash review)

#### 1. Pre-plan checks and environment

- **WSL `FedoraLinux-43` (read-only check):** zero leftover k3d clusters; `14877 MiB` free RAM (pre-plan measurement); `852G` free disk; root podman caches `docker.io/cloudflare/workerd:latest` (`4e066acbb49c`), `rustfs` (`4e6d414b92e6`), `k3s:v1.35.5-k3s1` (`e4a3cb95dae8`), `golang:1.26` (`8b1e44c59c8a`), and `distroless/static-debian12` (`12aa113e298c`).
- **Template reused:** `<scratch>/k3d-5-5-run4\run-k3d-5-5.sh` and `s3tool.py` (RustFS emulator, `--no-lb` + server-0 IP rewrite, containerd digest pinning, `NETAVARK_FW=iptables` if socket started).
- **Pre-plan probes already recorded:**
  - `<scratch>/probe-6-entry-secrets.log` (bare `<NAME>`, 1:1 normalization, `WORKERD_SECRET_` removal)
  - `<scratch>/probe-6-1.log` (`vars` string/number/empty/special-char preservation)
  - `<scratch>/probe-6-1-k8s.log` & `<scratch>/probe-6-1-k8s-vols.log` (volume counts, `0o400`, `123NUM` rejected on `1.28.3`)
  - `<scratch>/probe-6-2-workerd.log` (`EMPTY` `""` returns `{"ok":true,"k":"EMPTY","val":"","len":0}`, compat date `2024-04-03`)
  - `<scratch>/probe-6-3-refcache.log` (`RefCache` `DefaultTransform` alongside `DisableFor`)
  - Step 4.5 Run 4 verified `kubectl port-forward` reaches loopback-bound endpoints (`127.0.0.1:6060`) in the manager pod netns on k3s `v1.35.5+k3s1`; Step 10 uses the same mechanism for `--metrics-bind-address=127.0.0.1:8080`.
- **Unprobed live-kubelet assumptions verified in this run:**
  - Bare `optional: true` (absent `configMapRefs`/`secretRefs`, no `items:`) vs `cm-base` present with `keys:` (`items:`), and bare `optional: false` (absent, blocked controller-side by `ReferenceNotFound`); absent `optional: true` with `items:` is omitted by the same `BuildDeployment` branch and was not separately probed live
  - End-to-end kubelet mount layout under `/var/run/kworkerd/env-refs/{cm,sec}/0000` (exercised by `stage` exit `0` + HTTP response in Step 06; `..data/` itself was not directly inspected via `exec`)
  - Non-root `stage` (`65532:65532`, `fsGroup: 65532`) reading `defaultMode: 0o400` `env-sec-*` volumes under `restricted` PSS
  - Live `$(NOT_EXPANDED)` literal preservation via `secretsStoreRefs` (`ValueFrom.SecretKeyRef`)
  - Live `can-i` for cluster-wide `secrets` `get;list;watch` + `serviceaccounts` `get` (plus refusals)
  - Live `RefCache` rotation latency (`< storeProbeInterval/2`, i.e., `< 5s` at `--store-probe-interval=10s`)
  - Live `kworkerd-hmac-key` deletion + manager pod restart rolling every ready `Worker` exactly once (`gen2 == gen1 + 1`, idle stability)
  - Live `/metrics` canary scan via `kubectl port-forward 127.0.0.1:18080:8080`
- **Isolation & safety rules:** never touch Windows `podman-machine-default`, `kworkerd-demo`, `multi-region-poc`, `avelier-k3s`, `:dev` images, or host kubeconfigs (`<local>\.kube\config` SHA-256 = `934DDDADA9BB9F37C31BC68CA667ABA8056DEBC469369BB3539AB305FB9C6A34`). Transcript dir: `<scratch>/k3d-6-4-run1\` (numbered per run; failed runs never overwritten). Every silent assertion in `run-k3d-6-4.sh` echoes an explicit pass/fail line to its step transcript (Block 5 close-out rule).

#### 2. Open-item disposition (Blocks 1–5)

| Open item | Disposition in Step 6.4 |
| :--- | :--- |
| `vars` overlay merge (`configMapRefs`, `vars`, `secretRefs`), `prefix`/`keys[].as`, exit `11` dup (Step 6.1) | **Verified live in Step 06** |
| `secrets_store_secrets` bare `<NAME>`, empty `""`, reserved guard `BindingNameConflict` (Step 6.2) | **Verified live in Step 07** |
| `ReferenceNotFound` across all remaining ref paths, `RefCache` rotation, `InputsReady=True` after `stage` exit `0`, `r.remove` foreign protection (Step 6.3 + `7fc7a56`) | **Verified live in Steps 06–08** |
| One rollout of every `Worker` after loss of `kworkerd-hmac-key` (Block 2 / Step 6.3) | **Verified live in Step 09** (runbook stays in `9.3`) |
| `index.docker.io` normalization (Step 5.4 / 6.1) | Covered by Step 6.1 unit tests (no live Docker Hub pull in offline k3d) |
| `stagerImage` in `status.reconciledRevision` (Block 5 Step 5.4) | Resolved at Block 6 entry: kept unchanged per Entry Decision #3 |
| `purge` subcommand reusing `checkContractFlag` (D6) | Deferred to `7.2` (unchanged) |
| `NetworkPolicy` enforcement, `:7000` negative tests, kubelet `:7000/ready`, manager API-server `NetworkPolicy` traffic, `OwnerReferencesPermissionEnforcement`, kind CI inline | Deferred to `8.1` (unchanged; note k3s Flannel does not enforce `NetworkPolicy`) |
| Full `ImagePullBackOff` backoff, GHCR release workflow, 20s silent-store bound, `gs://`/custom CA/OTEL on live `workerd` | Deferred to `8.2` (unchanged) |
| `spec.source.oci.reference` uppercase regex (`^[a-zA-Z0-9]`) | Future API cleanup (`8`/`9`, unchanged) |
| Remote CI, `go test -race`, Linux `make` / `hack/*.sh` `+x` | The user (with remote CI, unchanged) |
| `status.lastProbedAt` unwritten in `v1alpha1` | Design decision (none) |
| `README.md` `## Demo` (Block 2 text) | Deferred to `9.3` (unchanged; note `7fc7a56` refreshed `demo.sh` & `README.md:119`) |
| Windows `podman-machine-default` 2 GiB note | Historical / untouched (WSL `FedoraLinux-43` has `14877 MiB` free) |

#### 3. Step-by-step execution plan (`run-k3d-6-4.sh`)

Manager overlay (`config/manager/deployment.yaml`): replace `env[1].value` (`WORKERD_IMAGE`) and `env[2].value` (`STAGER_IMAGE`) with containerd digests; append `--allow-http-bucket-endpoints` and `--store-probe-interval=10s` to `args`; patch manager `NetworkPolicy` with `10.43.0.0/16` (API server) and node `.spec.podCIDR` TCP `9000` (RustFS). Throwaway random credentials (`S3_ACCESS`/`S3_SECRET` and all canary values generated per run in `python3 secrets.token_hex(12)`, never echoed into logs or transcripts).

Note on `stage` helper assertions: `check_stage_exit` checks current non-terminating ReplicaSet pod `stage` `state.terminated.exitCode` (or `lastState.terminated.exitCode`). `curl_svc` retries `kubectl port-forward` loopback connect for up to 10s, reads HTTP code and body, kills and reaps the port-forward PID. `run-k3d-6-4.sh` is syntax-checked with `bash -n` and the `k3d-5-5-run4` `curl_svc`/port-forward helper is reused unmodified (with explicit echo lines per assertion).

| Step | Action | Pass criteria (every line echoed to step transcript) |
| :--- | :--- | :--- |
| 01 Gate | `bash -n`, record `WIN_HEAD`, `WIN_STATUS_LINES == 0`, `free -m >= 2048`, verify ports `19000`, `18080`–`18090` free, hash WSL root/user kubeconfigs, record `WIN_KC_SHA`/`WIN_CTX` (`avelier-k3s`), start `NETAVARK_FW=iptables podman system service` only if `/run/podman/podman.sock` absent, confirm `k3d cluster list` has 0 clusters named `kcelld-block6` | `gate: ok`; all checks printed |
| 02 Images | Unconditionally `podman build --network=host -f Containerfile --target manager -t ghcr.io/av-elier/kworkerd-manager:block6 .` and `--target stager -t ghcr.io/av-elier/kworkerd-stager:block6 .`; `podman tag 4e6d414b92e6 localhost/kcelld-local/rustfs:block6` | All 3 tags + `workerd:latest` listed in `podman image ls` |
| 03 Cluster, CRDs, load | `k3d cluster create kcelld-block6 --kubeconfig-update-default=false --kubeconfig-switch-context=false --no-lb --wait --timeout 120s`; write `$TR/kubeconfig` rewriting `https://0.0.0.0:<port>` to `https://<server-0-ip>:6443`; wait for node `Ready` via `$KC`; validate YAML & SSA `kubectl kustomize config/crd` (`Established`); `k3d image load` manager/stager/rustfs/workerd; pin all 4 containerd digests in `ctr -n k8s.io` | Node `Ready`; CRDs `Established`; 4 pinned digests in `digests.txt` |
| 04 Emulator, manager, store, namespace | Deploy RustFS in `kcelld-emulator`, create bucket `kcelld-block6` via `s3tool.py` (`putbucket` + `ls`), deploy manager with digest-pinned images + `--allow-http-bucket-endpoints` + `--store-probe-interval=10s`, wait for `Available` + `Lease` acquired, save `kworkerd-hmac-key` (`immutable: true`, 32 bytes) to `0600` `.hmac` (never printed). Create `Secret/kcelld-rustfs` in `kworkerd-system`, default `ClusterStore/rustfs` (`allowedNamespaces` selector `kworkerd.io/enabled=true`), wait `Ready=True`. Create `Namespace/tenants` with `kworkerd.io/enabled=true` and `pod-security.kubernetes.io/{enforce,audit,warn}=restricted`. Also create `ClusterStore/wi-store` (`bucket: s3://kcelld-block6/wi`, no `credentialsSecretRef`, selector `kworkerd.io/enabled=true`), wait `Ready=True` (`ProbedByWorkloadPods`). | Bucket `objects: 0`; manager `Available` + `Lease`; `hmac_immutable=True bytes=32`; `rustfs` and `wi-store` `Ready=True` |
| 05 RBAC `can-i` | Run `kubectl auth can-i --as=system:serviceaccount:kworkerd-controller:kworkerd-controller` in `tenants` (and `kworkerd-controller` where relevant) | `yes`: `get/list/watch secrets`, `get serviceaccounts`, `create/patch deployments`, `get pods`, `get replicasets`. `no`: `update secrets`, `list/watch/patch/delete serviceaccounts`, `delete deployments`, `delete services`, `delete pods` (every answer echoed) |
| 06 `vars` overlay live (Step 6.1) | Create `ConfigMap/cm-base` (`BASE_KEY=from-cm`, `SHARED_KEY=cm-val`, `api-token=cm-tok`, annotation `kubectl.kubernetes.io/last-applied-configuration` containing `CANARY_LAST_APPLIED`, plus UTF-8 `binaryData` key `BIN_KEY` containing `CANARY_CM_BINDATA`), separate `ConfigMap/cm-pre` (`PRE_KEY=cm-pre`), `ConfigMap/cm-dup-a` (`VAL=a`), `ConfigMap/cm-dup-b` (`VAL=b`), and `Secret/sec-ov` (`SHARED_KEY=sec-val`, `CANARY_SEC=<random>`). Apply: (a) `Worker/w-overlay` (`replicas: 1`, `wranglerJson` `vars: {SHARED_KEY: "wr-val", WR_ONLY: "from-wr"}`, `configMapRefs`: `cm-base` with `keys: [{key: BASE_KEY}, {key: SHARED_KEY}, {key: api-token, as: CM_API_TOKEN}, {key: BIN_KEY}]` + `cm-pre` with `prefix: "P_"`, `env.vars: {SHARED_KEY: "var-val", VAR_ONLY: "from-var"}`, `secretRefs`: `sec-ov`). Verify pod `stage` mounts (`env-overlay`, `env-cm-*`, `env-sec-*` with `defaultMode: 0o400`, `fsGroup: 65532`, NOT mounted on `workerd`), `stage` exit `0`, `InputsReady=True`, `Ready=True`, HTTP JSON returns `WR_ONLY=from-wr`, `BASE_KEY=from-cm`, `CM_API_TOKEN=cm-tok`, `P_PRE_KEY=cm-pre`, `VAR_ONLY=from-var`, `SHARED_KEY=sec-val`, `BIN_KEY` matches `CANARY_CM_BINDATA`, `CANARY_SEC` matches (checked in Python without printing canary value!). (b) `Worker/w-opt-empty` (only `secretRefs: [{name: "absent-victim-sec", optional: true}]`) -> no `<name>-env` ConfigMap, no `env-overlay`/`env-sec-*` volume. (c) `Worker/w-opt-vars` (`vars: {INLINE_OK: "1"}` + absent optional `configMapRef` & `secretRef`) -> `<name>-env` mounted, no `env-cm-*`/`env-sec-*` volume and no `--env-refs-dir` arg. (d) `Worker/w-dup` (`cm-dup-a` & `cm-dup-b` both emitting `DUP_VAL` via `prefix: "DUP_"`) -> `stage` exit `11`, `InputsReady=False/BindingNameConflict`, `Ready=False/BindingNameConflict`; delete `w-dup`, `w-opt-empty`, `w-opt-vars`. | `overlay_precedence=ok`, `canary_sec_match=yes`, `canary_bindata_match=yes`, `opt_empty_omitted=yes`, `opt_vars_omitted=yes`, `dup_exit_11=yes` |
| 07 `secretsStoreRefs` live (Step 6.2) | Create `Secret/ss-sec` (`api-token=<CANARY_SS_VAL>`, `empty-key=""`, `lit-dollar="$(NOT_EXPANDED)"`) and dedicated `Secret/ss-reserved-sec` containing key `workerd-cluster-bucket: "x"`. Apply `Worker/w-ss` (`replicas: 1`, `wranglerJson` `compatibility_date: "2026-12-17"` with `"secrets_store_secrets":[{"binding":"API_TOKEN","store_id":"default","secret_name":"api-token"},{"binding":"EMPTY_KEY","store_id":"default","secret_name":"empty-key"},{"binding":"LIT_DOLLAR","store_id":"default","secret_name":"lit-dollar"}]`, `secretsStoreRefs`: `ss-sec` + absent `optional: true` `ss-absent`). Wait `InputsReady=True` + `Ready=True` (`stage` exit `0`). Verify `workerd` container env has `API_TOKEN`, `EMPTY_KEY`, `LIT_DOLLAR` via `valueFrom.secretKeyRef` (zero raw values in Pod spec/Deployment/ConfigMap!). HTTP JSON calls `.get()` on all three and verifies in Python: `api_token_match=yes`, `empty_key_len=0`, `lit_dollar_exact=yes`. Apply `Worker/w-ss-reserved` (`replicas: 0`, `secretsStoreRefs`: `ss-reserved-sec` with existing key `workerd-cluster-bucket`) -> `InputsReady=False/BindingNameConflict`, `Phase=Degraded` (persists at `replicas: 0`!). Delete `w-ss-reserved`. | `ss_bare_name=yes`, `empty_key_len=0`, `lit_dollar_exact=yes`, `reserved_degraded_at_0=yes` |
| 08 `ReferenceNotFound`, `RefCache` rotation, `r.remove` foreign protection (Step 6.3 + `7fc7a56`) | (a) Apply 5 single-failure Workers (`replicas: 1`) for missing `serviceAccountName` (`missing-sa`), `otlpHeadersSecretRef` (`missing-otel`, with `mode: otlp`, `otlpEndpoint: https://otel.invalid:4318`), `pullSecretRefs` (`missing-pull`, dummy OCI ref `@sha256:0000...`), `configMapRefs` (`missing-cm`, `optional: false`), and `secretRefs` (`missing-sec`, `optional: false`): verify each gets `InputsReady=False/ReferenceNotFound` and **no `Deployment` created**; create `ServiceAccount/missing-sa` and verify `w-ref-sa` clears `ReferenceNotFound` within `<= 25s` (`--store-probe-interval=10s`). Delete those 5 test Workers. (b) Create `Secret/otel-sec` (`headers=<CANARY_OTLP_VAL>`) and apply dedicated `Worker/w-otel-only` (`replicas: 1`, `telemetry.mode=otlp`, `otlpEndpoint=https://otel.invalid:4318`, `otlpHeadersSecretRef=otel-sec`) — wait for initial `Deployment` and record `sourceDigest`/`reconciled-revision` before rotating `Secret/otel-sec` (`headers=<CANARY_OTLP_ROT>`), assert change within **`< 5s`** (`< storeProbeInterval/2`). (c) Rotate `Secret/sec-ov` (`CANARY_SEC_ROT`), `Secret/ss-sec` (`CANARY_SS_ROT`), and `ConfigMap/cm-base` (`BASE_KEY=from-cm-rot`, annotation `CANARY_LAST_APPLIED_ROT`) with zero `Worker` edits: assert `sourceDigest` and `Deployment` `kworkerd.io/reconciled-revision` change within **`< 5s`** for `w-overlay` and `w-ss`, wait `Ready=True`, verify HTTP returns rotated values (`sec_rot_match=yes`, `cm_rot_match=yes`, `ss_rot_match=yes`). (d) Create unrelated `ConfigMap/foreign-owner` and pre-create `Secret/w-wi-foreign-store-creds` and `ConfigMap/w-wi-foreign-store-ca` (with `BinaryData`) owned by `foreign-owner` (**not** `w-wi-foreign`, and with **no** `kworkerd` labels); apply `Worker/w-wi-foreign` pinned explicitly to `ClusterStore/wi-store`, wait `ClusterKeyReady=True` (proving `r.remove` ran!), assert BOTH foreign objects still exist with intact bytes; delete `w-wi-foreign` and assert both foreign objects remain intact. | All 5 `ReferenceNotFound` verified + SA recovery; rotation latency `< 5s` printed for all 3 (`otel`, `overlay`, `ss`); rotated HTTP values match; `wi_foreign_spared=yes` |
| 09 Live HMAC-key-loss single rollout (Block 2 / Step 6.3) | Record `rev1` and `dep.metadata.generation` (`gen1`) for both `w-overlay` and `w-ss`, sleep `12s` (`> storeProbeInterval`), verify `rev` and `gen` unchanged (`idle_pre=ok`). Delete `Secret/kworkerd-hmac-key` in `kworkerd-controller` AND delete the manager pod (`k delete pod -n kworkerd-controller -l app.kubernetes.io/component=manager`). Wait for new manager pod `Ready`, `Lease` acquired, and new `Secret/kworkerd-hmac-key` (`immutable=True`, `bytes=32`, saved to `.hmac2` for Step 10 scanning). Wait for both `w-overlay` and `w-ss` to roll (`rev2 != rev1`), assert **`gen2 == gen1 + 1`** on both, wait `Ready=True` on both, sleep `12s` (`> storeProbeInterval`), assert `rev == rev2` and `gen == gen2` (`idle_post=ok`). | `hmac_recreated=yes`, `gen_delta_w_overlay=1`, `gen_delta_w_ss=1`, `idle_pre=ok`, `idle_post=ok` |
| 10 PSS, logs, `/metrics` canary scan, GC | Save final manager pod logs (`pre-restart` saved in Step 09 before pod deletion + `post-restart` here). Verify `0` `violates PodSecurity` events in `tenants`. Port-forward manager pod `127.0.0.1:18080:8080`, `curl` `/metrics` to `$TR/metrics.txt`. Scan ALL manager logs, `metrics.txt`, ALL `Worker` JSON, ALL `<name>-env` `ConfigMap` JSON, and ALL `Deployment` JSON for every canary needle (`S3_SECRET`, `.hmac` b64+hex, `.hmac2` b64+hex, `cluster-key` values, `CANARY_SEC`, `CANARY_SEC_ROT`, `CANARY_SS_VAL`, `CANARY_SS_ROT`, `CANARY_OTLP_VAL`, `CANARY_OTLP_ROT`, `CANARY_LAST_APPLIED`, `CANARY_LAST_APPLIED_ROT`, `CANARY_CM_BINDATA`), plus `error_lines=0` and `forbidden_lines=0` in manager logs (excluding expected `w-wi-foreign` `workerd` pod log, not manager log!). Delete all remaining `Worker`s, `ClusterStore/rustfs`, and `ClusterStore/wi-store`, confirm GC removes all managed objects including `<name>-env`. | `pss_violations=0`, `error_lines=0`, `forbidden_lines=0`, `secret_leaks=0` across logs/metrics/objects, `gc=ok` |
| 11 Cleanup | Delete `kcelld-block6`, `podman rmi -f` `:block6` tags, delete `$KC` and secret temp files (`.hmac`, `.hmac2`, `.ck`, canary needle file), stop podman socket only if started by Step 01, verify WSL root/user kubeconfig SHA-256 unchanged; Windows wrapper separately verifies `<local>\.kube\config` SHA-256 and `avelier-k3s` current context + clean `git status`. | `wsl_root_kubeconfig: unchanged`, `wsl_user_kubeconfig: unchanged`, clean exit |

*(Port-forward discipline: `curl_svc` and Step 10 `/metrics` run sequentially, never concurrently on the same local port.)*

### Plan review

Pinned to `8ce4b55`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| k3d verification plan review (Mistral 5 Flash) | `sound with changes` (0 blockers, 3 majors, 2 minors, 2 infos — all 7 items resolved above) | Step 6.4 k3d plan review (Mistral 5 Flash) |

### Execution and results (committed tree `48a0d1c`)

All runs executed against clean `HEAD` `48a0d1cfdb5b0ba8c8f8b8b3062b2333b06eacd5`. Failed runs were preserved without overwriting:
- **Run 1** (`<scratch>/k3d-6-4-run1\`): failed in Step 04 (`FATAL: invalid hmac1` — missing `wait_for "kworkerd-hmac-key created"` after Lease acquisition).
- **Run 2** (`<scratch>/k3d-6-4-run2\`): failed in Step 04 (`FATAL: invalid hmac1` — bash piped-heredoc `| python3 - <<'PY'` overrides stdin so `json.load(sys.stdin)` read empty input; fixed all 5 sites via `<scratch>/patch-run3.py`).
- **Run 3** (`<scratch>/k3d-6-4-run3\`): passed 10/11 steps; failed only in Step 08(b) (`WAIT-FAILED: w-otel-only Ready=True` — test Secret held bare `cotlp-<hex>` instead of `name=value`). Isolate-probed `workerd 2026-12-17` (`4e066acbb49c`, `--network=none`; saved to `<scratch>/probe-6-4-otel-headers.log`): `cotlp-123` failed `expected name=value` (`rc=1`), `x-canary=cotlp-123` started (`Listening on http://127.0.0.1:18799`, `rc=124`).
- **Run 4** (`<scratch>/k3d-6-4-run4\`): passed Steps 01–08(c) and 09–11 (incl. sub-second rotations `0.54s`/`0.57s`/`0.59s`/`0.57s` and `secret_leaks=0`); failed only in Step 08(d) (`strict decoding error: unknown field "spec.storeRef"` instead of `spec.storage.storeRef`).
- **Run 5** (`<scratch>/k3d-6-4-run5\`): **passed all 11/11 steps** (`exit=0`; `summary.txt`: `no failed wait, no unexpected count, no failed gate, nothing CHANGED`).
- *(2-run cap disclosure: Step 6.4 exceeded the 2-run cap on `48a0d1c` due to three script/probe iterations above; all five numbered run directories were preserved intact, and the Block 7 pre-Run-1 script/dry-run gate addresses this.)*

| Step | Run 5 transcript result |
| :--- | :--- |
| 01 Gate | `gate: ok` (`k3d v5.9.0`, `k3s v1.35.5-k3s1`, `bash_n=ok`, `head=48a0d1cfdb5b0ba8c8f8b8b3062b2333b06eacd5`, `git_status_lines=0`, `wsl_free_mib=14847`, ports `19000` and `18080`–`18090` free, `started_podman_sock=1`, `existing_clusters_named_kcelld-block6=0`) |
| 02 Images | Rebuilt `ghcr.io/av-elier/kworkerd-manager:block6` (`1b40722aa8e9`) and `ghcr.io/av-elier/kworkerd-stager:block6` (`37c4a0a3bee5`); tagged `localhost/kcelld-local/rustfs:block6` (`4e6d414b92e6`); `workerd:latest` (`4e066acbb49c`) |
| 03 Cluster, CRDs, load | `kcelld-block6` created (`--no-lb`, `--kubeconfig-update-default=false`, `--kubeconfig-switch-context=false`), rewritten to `https://10.89.2.3:6443`, node `Ready` (`v1.35.5+k3s1`, `containerd://2.2.3-k3s1`), `crd_docs= 2`, `crds_established=yes`, 4 digests pinned: manager `sha256:c2232ec9512e...`, stager `sha256:c12a7395b170...`, rustfs `sha256:9075812fb738...`, workerd `sha256:8a615d135873...` |
| 04 Emulator, manager, stores | RustFS `Available`, `putbucket_ok=yes attempt=1`, `objects: 0`; `pod_cidr=10.42.0.0/24`, `rendered_docs= 11`; manager `Available` + `Lease` held by `kworkerd-controller-d5f6cdbb8-br6zp`; `starting the manager` logs digest-pinned `workerdImage` and `stagerImage` (`allowHTTPBucketEndpoints: true`, `allowHTTPRegistry: false`); `hmac1_immutable=True bytes=32 rv=823`; `rustfs` and `wi-store` `Ready=True`; `stores_and_namespace=ok` |
| 05 RBAC `can-i` | All 17 checks matched: `yes` (`get/list/watch secrets`, `get serviceaccounts`, `create/patch deployments`, `get pods`, `get replicasets` in `tenants`); `no` (`update secrets` in `tenants` & `kworkerd-controller`, `list/watch/patch/delete serviceaccounts`, `delete deployments/services/pods` in `tenants`); `rbac_cani=ok` |
| 06 `vars` overlay | `w-overlay` `Ready=True`, `w_overlay_stage_exit=0`, `saved_ck=w-overlay len=64 immutable=True`, `overlay_pod_mounts_ok fsGroup=65532 sec_mode=0400 stage_env_mounts=['env-cm-0', 'env-cm-1', 'env-overlay', 'env-sec-0']`, `w_overlay_http=200`, `overlay_precedence=ok`, `canary_sec_match=yes`, `canary_bindata_match=yes`; `opt_empty_omitted=yes`; `opt_vars_omitted=yes`; `w-dup` `BindingNameConflict (exit 11)` (`dup_exit_11=yes`); temp workers deleted |
| 07 `secretsStoreRefs` | `w-ss` `Ready=True`, `w_ss_stage_exit=0`, `saved_ck=w-ss len=64 immutable=True`, `ss_bare_name=yes`, `w_ss_http=200`, `api_token_match=yes`, `empty_key_len=0`, `lit_dollar_exact=yes`; `w-ss-reserved` `Degraded/BindingNameConflict at replicas=0` (`reserved_degraded_at_0=yes`); deleted |
| 08 `ReferenceNotFound`, rotation, foreign `r.remove` | (a) All 5 `ReferenceNotFound` (`w-ref-sa`, `w-ref-otel`, `w-ref-pull`, `w-ref-cm`, `w-ref-sec`) with `dep_absent=yes`, `sa_recovery=yes`. (b) `w-otel-only` `Ready=True`, `saved_ck=w-otel-only len=64 immutable=True`, `rotated_otel=yes elapsed_s=0.56`. (c) `rotated_overlay_secret=yes elapsed_s=0.59`, `rotated_overlay_cm=yes elapsed_s=0.59`, `rotated_ss_secret=yes elapsed_s=0.60`, `sec_rot_match=yes`, `cm_rot_match=yes`, `ss_rot_match=yes`. (d) `w-wi-foreign` `ClusterKeyReady=True`, `saved_ck=w-wi-foreign len=64 immutable=True`, `wi_foreign_spared_during_reconcile=yes`, `wi_foreign_spared=yes` after Worker deletion |
| 09 HMAC-key-loss rollout | `idle_pre=ok` (`w_overlay` `gen=3`, `w_ss` `gen=2`); `manager-1-pre-hmac-loss.log` saved; deleted `kworkerd-hmac-key` + manager pod; new pod `kworkerd-controller-d5f6cdbb8-bzszs` `Ready` + `Lease` held; `hmac2_immutable=True bytes=32 rv=1729`, `hmac_recreated=yes`; `gen_delta_w_overlay=1 (3->4)`, `gen_delta_w_ss=1 (2->3)`, `idle_post=ok` |
| 10 PSS, logs, `/metrics` scan, GC | `manager-2-post-restart.log` saved; `pss_violations=0`; `metrics_http=200 metrics_bytes=74927`; `canary_needles_count=18`; `error_lines=0`, `forbidden_lines=0`, `secret_leaks=0` across `manager-1-pre-hmac-loss.log`, `manager-2-post-restart.log`, `metrics.txt`, `scan-workers.json` (`18792` B), `scan-deploys.json` (`52761` B), `scan-cms.json` (`6066` B); `gc=ok` |
| 11 Cleanup | `kcelld-block6` deleted, `:block6` tags removed, temp secrets/kubeconfig deleted, `wsl_root_kubeconfig: unchanged`, `wsl_user_kubeconfig: unchanged`, `git_status_lines=0`. Windows post-check saved to `<scratch>/k3d-6-4-run5\win-post-check.txt` (re-verified post-run at `2026-12-25T23:23:32+01:00`): `kc_win_sha=934DDDADA9BB9F37C31BC68CA667ABA8056DEBC469369BB3539AB305FB9C6A34`, `win_ctx=avelier-k3s`, `unchanged=True`. |

### Review of the results

Pinned to `3503775`:

| Reviewer | Verdict | Thread |
| :--- | :--- | :--- |
| k3d results review (Mistral 5 Flash) | `confirmed with corrections` (0 blockers, 3 wording/evidence majors, 1 minor, 1 info — all 5 resolved above) | Step 6.4 k3d results review (Mistral 5 Flash) |

*(Note: all Run 5 numbers, digests, latencies, RBAC `can-i` results, manager logs, and canary counts matched the transcripts verbatim. Corrections applied: narrowed `..data/` and `optional`+`items:` wording to match what `run-k3d-6-4.sh` directly asserted; saved `probe-6-4-otel-headers.log` and `k3d-6-4-run5/win-post-check.txt` on disk; tagged `14877 MiB` as pre-plan measurement.)*

**Step 6.4 closing checklist:**
- `Step 6.4 commits:` `8ce4b55` (plan), `48a0d1c` (revised plan), `3503775` (Run 5 results), `23f386d` (results-review corrections).
- Transcripts: `<scratch>/k3d-6-4-run1`..`run5`, `<scratch>/probe-6-4-otel-headers.log`, `<scratch>/k3d-6-4-run5\win-post-check.txt`.
- `docs/api-reference.md` §7 check: no code/API changes in Step 6.4.

---

## Block 6 close-out

### Project-manager review

| Reviewer | Verdict | Pinned commit | Thread |
| :--- | :--- | :--- | :--- |
| Project manager (Gemini 4 Neon, `xhigh`) | **`closed with conditions`** (0 blockers, 5 doc/record majors, 3 minors, 1 nit — all applied in this closing commit) | `23f386d` | Block 6 PM review (Gemini 4 Neon) |

### Acceptance

All roadmap rows `6.1`–`6.3`, all four Entry Decisions (`853e2bf`), and all five Block 6-owned open items from Blocks 1–5 are closed and verified across unit, Linux (`golang:1.26` `8b1e44c59c8a`), `envtest` (`1.28.3` and `1.35.0`), RBAC (`rbac_test.go`, `role_test.go`), mutation suites, independent Blocks 1–6 review + focused 2nd review (`7fc7a56` / `3611391`, `sound`), and k3d Run 5 (`48a0d1c`, `11/11` passed, `0` errors/forbidden/leaks, host kubeconfigs unchanged). **Milestone M3 is closed locally and on k3d with RustFS** (kind e2e in `8.2`).

### Commits of Block 6 (after `1dfa83b`, in order)

- `e1c5460` — Block 6 entry audit: carry open items of Blocks 1–5, probe `secrets_store_secrets`
- `853e2bf` — Block 6: record entry decisions (RBAC, bare secret names, `stagerImage`, prefix)
- `90c69c6` — Plan Step 6.1: `vars` overlay, `env-overlay` ConfigMap, `ContractVersion` 3, `index.docker.io`
- `9e967c2` — Step 6.1: revise plan after three plan reviews
- `dfd15f8` — Step 6.1: `vars` overlay, `<name>-env` ConfigMap, `ContractVersion` 3, Docker Hub host norm
- `96a3c69` — Step 6.1: close Helium implementation review findings
- `db4b04c` — Plan Step 6.2: `secretsStoreRefs` bare `<NAME>`, reserved guard, and secret `get` RBAC
- `391dd97` — Step 6.2: revise plan after three plan reviews
- `09ec283` — Step 6.2: `secretsStoreRefs` bare `<NAME>`, reserved guard, and secret `get` RBAC
- `94e6338` — Step 6.2: close Helium implementation review findings
- `d1289ea` — Plan Step 6.3: `RefCache`, `ReferenceNotFound`, `InputsReady=True`, canary and HMAC loss tests
- `97ba99c` — Step 6.3: revise plan after three plan reviews
- `ecdbb39` — Step 6.3: `RefCache`, `ReferenceNotFound`, `InputsReady=True`, canary and HMAC loss tests
- `7fc7a56` — Step 6.3: close Helium impl review and Neon Blocks 1–6 review findings
- `3611391` — Step 6.3 close-out: record Neon 2nd review (`sound`), fix 2 nits
- `8ce4b55` — Plan Step 6.4: k3d live verification run for Block 6
- `48a0d1c` — Step 6.4: revise k3d verification plan after Mistral 5 Flash review
- `3503775` — Step 6.4: record k3d Run 5 live verification results (11/11 passed)
- `23f386d` — Step 6.4: apply Mistral 5 Flash results-review corrections (`3503775`)
- `fe041ca` — Close Block 6: apply PM review conditions, sync docs, adopt Block 7 rules

### Closed in Block 6

1. `vars` overlay merge (`configMapRefs`, `spec.env.vars`, `secretRefs`), literal `prefix`/`keys[].as`, within-level duplicates (`BindingNameConflict`) — Steps `6.1`, `6.4`.
2. R1 `secrets_store_secrets` bare `<NAME>` mismatch + reserved/leading-digit guards — Steps `6.2`, `6.4` (R1 closed).
3. Missing-object `ReferenceNotFound` across all 7 ref paths + `stagerImage` visibility decision (kept unchanged, Entry Decision #3) — Steps `6.3`, `6.4`.
4. One rollout of every `Worker` after loss of `kworkerd-hmac-key` **(test)** — Steps `6.3`, `6.4` (runbook stays open below).
5. `index.docker.io` (and `docker.io`/`:443`) reference host normalization — Step `6.1` (Entry Decision #4).

### Open items carried into Block 7

| Item | Origin | Owner | Notes |
| :--- | :--- | :--- | :--- |
| Operations runbook for `kworkerd-hmac-key` loss (rollout test closed in Block 6) | Block 2 (Step 2.1) | `9.3` | Mechanism + test closed |
| `purge` subcommand reusing `checkContractFlag` (D6) and `purge` contract tests | Block 5 (Step 5.3) | `7.2` | Touches Block 7 |
| `NetworkPolicy` enforcement (k3d flannel is non-enforcing; managed policy is ingress-only), `:7000` negative tests, kubelet `:7000/ready` probe, manager API-server `NetworkPolicy` traffic, `OwnerReferencesPermissionEnforcement`, and kind CI inline happy path | Blocks 2–4, Step 5.5 | `8.1` (or user earlier on enforcing cluster) | — |
| Full kubelet `ImagePullBackOff` backoff, real GitHub Actions `release-oci-bundle.yml` GHCR image, 20s silent-store latency bound, and `gs://`/custom CA/OTEL on live `workerd` | Blocks 3–5 | `8.2` (real GCS needs cloud account) | — |
| Pre-existing CRD `spec.source.oci.reference` uppercase regex (`^[a-zA-Z0-9]`) | Block 5 (Step 5.4, Flash note) | Future API cleanup (`8`/`9`, before `9.4`) | — |
| Remote CI run, `go test -race` (no C compiler on host), and Linux `make` targets + `+x` mode of `hack/*.sh` | Blocks 1–4 | the user (with remote CI) | — |
| `status.lastProbedAt` remains unwritten in `v1alpha1` | Block 3 (Step 3.2) | none (design decision) | Documented in `api-reference.md` §2 |
| `README.md` `## Demo` still describes placeholder-R2 demo flow (`7fc7a56` synced `demo.sh`/`README.md:119` to `Degraded/CredentialsInvalid`) | Block 5 close-out | `9.3` (with `hack/demo.sh`) | — |
| Windows `podman-machine-default` 2 GiB memory note | Blocks 1–2 | the user (historical; k3d runs in WSL `FedoraLinux-43`, `14847 MiB` free) | — |
| *New (Block 6.3):* Frozen-`Deployment` boundary when a previously valid mounted `configMapRefs`/`secretRefs` object is deleted and recreated as an SA token or kworkerd-managed object (`InvalidResources` freezes existing `Deployment` until operator fixes the ref) | Block 6 (Step 6.3, `7fc7a56` Neon Blocker 2) | `9.3` / `9.4` (design boundary documented in `architecture.md` & `api-reference.md` §3.3) | Revisit only if spec adds active eviction |
| *New (Block 6.4):* Absent `optional: true` `configMapRefs`/`secretRefs` with `keys:` (`items:`) not separately probed on live kubelet (hits same `BuildDeployment` omission branch; covered in unit/envtest) | Block 6 (Step 6.4, Flash results review) | `8.2` | Optional live scenario matrix check |
| *New (Block 6.4):* Direct `..data/` symlink layout under `/var/run/kworkerd/env-refs/` not inspected via `kubectl exec` on live kubelet (end-to-end staging verified in Run 5; `..data` pinning verified on Linux in `TestEnvOverlaySymlinksLinux`) | Block 6 (Step 6.4, Flash results review) | `8.2` | Optional live check |
| *New (Block 6.3):* `RefCache` leader-only gating (`NeedLeaderElection`) if multi-replica standby managers are ever introduced (`Deployment` currently runs `replicas: 1`, `Recreate`) | Block 6 (Step 6.3 plan review) | `9.4` / post-`v1alpha1` | Required before enabling HA standby replicas |
| *New (Block 6.2–6.3):* Redundant `Role` rules (`kworkerd-controller` `secrets/kworkerd-hmac-key` `get`; `kworkerd-system` `secrets;configmaps` `get;list;watch`) overlapping cluster-wide `ClusterRole` grants | Block 6 (Steps 6.2–6.3) | `9.1` / `9.4` (RBAC cleanup & security sign-off) | Documented in `development.md:83,85` |

### Historical process notes (git history untouched)

- **Process wins:** `10/10` review-response commits in `1dfa83b..23f386d` carried `Reviewed commit: <sha>` trailers; all code/manifest commits carried `Verified:` blocks; Step 02 rebuilt `:block6` images unconditionally; failed k3d Runs 1–4 were preserved without overwriting; every Run 5 assertion echoed explicit pass/fail lines.
- **Process deviations:** (1) `3611391` formatted 5 Go files (`gofmt -w`, formatting-only) with `build.sh` + `lint.sh` only, omitting `1.28.3`/`1.35.0` `test.sh` (previously passed on `7fc7a56`; tested live in Run 5 on `48a0d1c`) and missing `internal/stager/overlay_test.go` (formatted in close-out commit); (2) `ecdbb39`'s `mutations-6-3.log` initially counted 3 compile-failed mutations (`M05`/`M14`/`M16`) as killed (re-verified compilably as `F13`–`F15` in `7fc7a56`); (3) Step 6.4 took 5 runs on `48a0d1c` (2-run cap): Runs 1–2 hit a `| python3 - <<'PY'` stdin bug in Step 04, Run 3 hit un-probed `OTEL_EXPORTER_OTLP_HEADERS` `name=value` format in Step 08(b) (probed in `probe-6-4-otel-headers.log`), Run 4 hit a `spec.storeRef` typo in Step 08(d), and Run 5 passed `11/11`; (4) Step 6.3's first Helium review hit quota before returning and was retried cleanly.

### Process corrections adopted for Block 7

Recorded in [README.md](README.md):
1. Check `test -z "$(gofmt -l .)"` before every Go commit and close-out, and run the full `1.28.3` + `1.35.0` `./hack/test.sh` matrix whenever any `.go` file changes (even formatting-only commits).
2. Treat mutation compile failures (`BUILD_FAILED`) as harness bugs, never kills.
3. Never use `| python3 - <<'PY'` in k3d scripts (use `python3 -c '...'`), dry-run embedded CR YAML against live CRDs right after Step 03, and pre-plan probe every new runtime flag/format (e.g., `purge` flags/pagination in Step 7.2) before Run 1.
4. Always write full scratch paths on first write (never `...\scratch\...` shorthand).

