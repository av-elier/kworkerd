# Block 12 — Day-2 Ergonomics, Migration & Install UX (`v0.3.0` / `M9`)

> **Status:** **Published as `v0.3.0` (`b022f81`, `release.yml` `52715144452`, `ci.yml` `52709285197` 10/10, `pages.yml` `52709285112` 2/2).** Built on `block-12-v0.3.0` (from `bdd44bf`, `v0.2.0` `35b8903`) and fast-forward merged to `main`.
> **Contract:** `ContractVersion = 6` (single bump covering `12.6` `--s3-addressing-style`; prior `--contract=4` and `--contract=5` skew tests kept per `AGENTS.md`).

## Commits

| Commit | Scope |
| :--- | :--- |
| `5a27cdc` | **Batch 1:** `12.2` wrangler DX (`MinCompatibilityDate = "2021-11-03"`, `MinSecretsStoreCompatibilityDate = "2024-04-03"`, `assets.directory` trailing `/` normalization), deferred Block 11 items (`gcs.go` `ExpiresIn` clamp + pure-stdlib singleflight, `sources.go` `!IsInInitialList`, `ownership.go` `Details.Causes`, `role_test.go` filter, extra tests), `12.6` `cmd/manager` refactor (`91.8%` -> `92.1%`), `12.6` HA manager (`replicas: 2`, `RollingUpdate`, PDB), `12.7` opt-in `config/networkpolicy/` + dual-stack `--api-cidr` |
| `da634e5` | **Batch 1 Helium review fixes** (`Reviewed commit: 5a27cdc`): updated 5 `waitManagerRolloutReady` calls to `2`, deferred premature `--workerd-image-channels`, fixed bash int64 overflow in `--replicas`, tightened `render-install.sh` validators, `binaryData[key]` bracket path, lowercase fallback, `preStopLen` slice, panic-safe `defer` + `completed` flag in `TokenCache.Token` |
| `0cc013a` | **Batch 2A:** consolidated `api/v1alpha1/` + regenerated CRDs/deepcopy, single `ContractVersion 5 -> 6` bump (`--s3-addressing-style`), `12.3` `StartupProbe` + auto `stageResources` (`max(256Mi, appDirSizeLimit + 64Mi)`), `12.4` scheduling/Service/PDB/rollout + `podAnnotations`/`podLabels` CEL, `12.6` `ClusterStore.spec.s3.addressingStyle` + `AWS_VIRTUAL_HOSTED_STYLE_REQUEST` |
| `3f61e88` | **Batch 2B:** `12.5` `--workerd-image-channels` + `spec.runtime.channel` + `RuntimeChannelNotFound`, `12.1` `events.k8s.io/v1` Events (`GetEventRecorder`, ClusterRole RBAC) + 6 `kworkerd_*` Prometheus metrics + `config/monitoring/{service,servicemonitor,metrics-overlay}.yaml` + updated `prometheusrule.yaml` (7 alerts), `render-install.sh` `--workerd-image-channels` + Helium r2 Low parity nits |
| `e9444df` | **Batch 3A:** new `docs/migration.md`, `docs/homelab.md`, `docs/r9-private-egress-spike.md`, and `examples/homelab/` |
| `6988018` | **Batch 2 Helium review fixes** (`Reviewed commit: 3f61e88`): write back `Status.ReconciledRevision` in `WriteStatus` (fixing `RolloutStarted` emission + `TestWriteStatusAndEmitFiresRolloutStarted`), hold `storeMetricState.mu` across `Observe`, pre-initialize `kworkerd_purge_total` at `0`, `render-install.sh` `stable=` conflict & `Cc` checks, `CredentialsRotated` scoped to `Secret` patches, `LabelSelector.DeepCopy()`, stale comment/ref sync |
| `4faf92c` | **Batch 3B:** HA `replicas: 2` in `baseline_test.go`, `PREV_COMMIT` default -> `35b8903` (`v0.2.0`), optional `WORKERD_V2_IMAGE` override in `hack/e2e-kind.sh`, new `test/e2e/v030_test.go` (`TestE2EV030FeaturesAndObservability`, `TestE2EV030WorkerdChannels`), `PASS1_RE`/`PASS2_TESTS` parity |
| `6cb45e1` | **Batch 3C:** whole-doc contradiction sweep across `CHANGELOG.md`, `README.md`, `AGENTS.md`, `docs/*.md`, `docs/site/index.html`, and diagrams `02`/`03`/`06` |

## Pre-Plan Empirical Probes (`workerd 2026-12-23`, `@sha256:157a3e0a...`)

Three live binary probes shaped `v0.3.0` scope before coding:
1. **`12.2` Wrangler top-level keys:** All 8 roadmap candidates (`rules`, `limits`, `dev`, `placement`, `build`, `find_additional_modules`, `tsconfig`, `minify`) fail `workerd 2026-12-23` startup with `rc=1` (`unknown field`). `allowedTopLevelKeys` stayed closed (27 keys; `secrets` excluded). `assets.directory` trailing `/` (`"public/"`, `"./public/"`) and `compatibility_date` `2020-01-01`/`2021-11-03`/`2023-01-01` all serve cleanly (`rc=124`).
2. **`12.3` OTel env vars:** Binary string scan confirmed `OTEL_SERVICE_NAME` (`count=0`) and `OTEL_RESOURCE_ATTRIBUTES` (`count=0`) are unread by `workerd 2026-12-23`; `service.name` is fixed to `Worker.metadata.name`. Dropped `spec.runtime.telemetry.serviceName` and dead env vars; documented OTel Collector `k8sattributes` processor workaround.
3. **`12.6` S3 addressing:** `workerd serve --help` confirmed `AWS_VIRTUAL_HOSTED_STYLE_REQUEST=true|false` is live (`path` style remains default for configured endpoints), matching upstream `cloudflare/workerd#9044`.

## Review Dispositions

- **Scope & Architecture Decision Memo (Gemini 4 Neon, `high`):** Approved all of `12.1`–`12.7` + all 6 deferred Block 11 items in 4 batches with single CRD regen and single `ContractVersion 5 -> 6` bump.
- **Probe Delta Ruling (Gemini 4 Neon, `high`):** Dropped `spec.runtime.telemetry.serviceName` and unread `OTEL_*` env vars; kept 8 rejected Wrangler keys closed; preserved `secrets` exclusion.
- **Batch 1 Implementation Review (Gemini Helium, `xhigh`, `5a27cdc`):** `not sound` (1 Blocker, 2 High, 2 Medium, 4 Low, 3 Info) -> all code/test findings fixed in `da634e5` (doc refs closed in `6cb45e1`).
- **Batch 1 Focused Re-Review r2 (Gemini Helium, `xhigh`, `da634e5`):** `sound with changes` (8/8 closed; 2 Low `render-install.sh` parity nits closed in `3f61e88`).
- **Batch 2 Implementation Review (Gemini Helium, `xhigh`, `0cc013a..3f61e88`):** `sound with changes` (3 Medium, 3 Low, 2 Info) -> all closed in `6988018`.

## Verification Results

### Local Static, Unit, API, Envtest & Security Checks
- `gofmt -l .`: exit `0`
- `bash -n hack/render-install.sh hack/e2e-kind.sh hack/e2e.sh hack/demo.sh`: exit `0`
- `./hack/build.sh`: exit `0`
- `./hack/lint.sh`: exit `0` (`0 issues` × 2, `0 SA1019`)
- `ENVTEST_K8S_VERSION=1.28.3 ./hack/verify-crds.sh`: exit `0`
- `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh`: exit `0` (`14/14` packages, incl. `TestVocabularyMatchesTheAPIReference`)
- `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh`: exit `0` (`14/14` packages)
- `ENVTEST_K8S_VERSION=1.28.3 ./hack/coverage.sh`: **`83.0%`** total (gate `75.0%`), **`cmd/manager` `92.1%`** (gate `50%`), `internal/controller` `87.9%`, `internal/manager` `92.9%`
- `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...`: `No vulnerabilities found.`
- `api-reference.md §8`: `23/23` flags exact match; `PASS1_RE`/`PASS2_TESTS` byte-for-byte parity verified between `.github/workflows/ci.yml` and `hack/e2e.sh`

### Live `kind` + `Calico v3.33.1` e2e (`WSL FedoraLinux-43`, rootful `podman`)
- **Configuration:** `E2E_ENABLE_MATRIX=1`, `E2E_REQUIRE_DIGEST=1`, `PREV_COMMIT=35b8903` (`v0.2.0`, `CV 5`), `WORKERD_IMAGE=docker.io/cloudflare/workerd@sha256:21173d88ca2c990bfc90e8fa5e3d12ce9d782d6af1811f0a4e5f262adf6d622d` (**`2026-12-17`**), `WORKERD_V2_IMAGE=docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112` (**`2026-12-23`**).
- **Scoreboard (across `e2e-v030-run3.log` + `e2e-v030-run4.log`):** **`17 PASS / 1 SKIP / 0 FAIL`**:
  - `TestE2EBaselineInlineHappyPath`: PASS (`64.67s`)
  - `TestE2EClusterNetworkPolicyAndAdmission` (HA `replicas: 2` + PDB + both pod IPs): PASS (`161.64s`)
  - `TestE2EOCIAndORASBundles`: PASS (`105.76s`)
  - `TestE2ESecretRotationAndEnvInspection`: PASS (`158.86s`)
  - `TestE2EHTTPIngressFromAndDefaultDenyEgress`: PASS (`217.30s`)
  - `TestE2EScaleSuspendHPAAndGitOps`: PASS (`99.25s`)
  - `TestE2EPurgeLifecycleAndErrors`: PASS (`155.16s`)
  - `TestE2EWorkerdCrashLoop`: PASS (`11.08s`)
  - `TestE2EV030FeaturesAndObservability`: PASS (`79.73s` — `events.k8s.io/v1` Events, all 6 `kworkerd_*` metrics, `2021-11-03` floor, OCI `assets.directory: "./dist/"`, `StartupProbe`, auto `stageResources: 320Mi`, `12.4` fields, `addressingStyle: Path`, HA `replicas: 2` + PDB)
  - `TestE2EGCSRequiresCloudAccount`: SKIP (`0.00s`, requires live cloud GCS)
  - `TestE2ECustomCAAndOTEL`: PASS (`113.75s`)
  - `TestE2ESilentStoreLatencyBound`: PASS (`17.98s`)
  - `TestE2EPurgeJobFailedAndRetry`: PASS (`119.24s`)
  - `TestE2ELeaderFailoverDuringReconcile`: PASS (`56.82s`)
  - `TestE2EWorkerdUpgradeAndDOContinuity` (real `2026-12-17 -> 2026-12-23`): PASS (`132.77s`)
  - `TestE2EStagerMismatchAndImagePullBackOff` (`v0.2.0` CV 5 vs HEAD CV 6): PASS (`94.89s`)
  - `TestE2EManagerUpgradeFromPrev` (`v0.2.0` `35b8903` -> HEAD): PASS (`114.99s`)
  - `TestE2EV030WorkerdChannels` (real `2026-12-17` stable vs `2026-12-23` canary DO SQLite): PASS (`145.69s`)
- **Standalone RustFS `<prefix>/v1/` backup/restore probe** (`probe-12-rustfs-backup-v2.log`): `rustfs_backup_restore_ok=yes objects=2 prefix=bkp-ns/bkp-wk/v1/`.

*(Note: `run3` hit its `15m` test timeout only because an empty `sed` extraction ran Pass 1 + Pass 2 inside one bucket after 8/8 PASS; `run4` ran the remaining 4 Pass 1 + all 8 Pass 2 tests explicitly with `0 FAIL`.)*

## Open Items Carried Forward

- Pre-existing default-store deletion interleaving (`binding_envtest_test.go:600-655`, accepted `v1alpha1` limit) — owned by `14.1`.
- Block 13 (`v0.4.0`): `13.1` signed Helm chart, `13.2` Kubelet OCI `ImageVolume` (`K8s 1.33+`) & cloud-native registry auth, `13.3` opt-in `ValidatingAdmissionPolicy` (`#14`) & `status.storeUID` (`#15`), `13.4` multi-registry `release-oci-bundle.yml` & optional preview images.
- External/cloud gates: `#3` (live caller-repo `release-oci-bundle.yml` + real `gs://` GCS), `R7` (EKS Pod Identity & GKE WI incl. `Purge` Job), `#4` (`v1beta1` `spec.source.oci.reference` lowercase regex), `#16` (expanded multi-release upstream `workerd` + `metrics-server` HPA soak matrix; 2-release `2026-12-17 -> 2026-12-23` smoke test now recorded), `#21` (published release-to-release manager upgrade matrix; `v0.1.0 -> v0.2.0` and `v0.2.0 -> HEAD` now proven live), `14.3` (upstream `R9` private egress / `services` integration when upstream ships it).
- Minor non-blocking items from Helium reviews: `TokenCache.Token` panic-recovery unit test, uppercase `IsImmutableFieldError` fallback test, `16` non-`stable` + defaulted `stable` = `17` map entries docstring clarification (`options.go`).
