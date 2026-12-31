# Block 13 — GitOps-Safe Fleet Operations & Hardened Platform Delivery (`v0.4.0` / `M10`)

> **Status:** **Published as `v0.4.0` (`8efcbce`, `release.yml` `52958826697`, `ci.yml` `52952777739` `11/11`, `pages.yml` `52952777830` `2/2`).** Branched from `f05c823` and fast-forward merged to `main`. Protected `.github/workflows/release.yml` edit and single-chart templated CRDs (`crds.install`/`crds.keep`) were explicitly approved by the user prior to implementation.

## Commits on `block-13-v0.4.0`

| Commit | Summary |
| :--- | :--- |
| `1f6f8b5` | **Batch 1:** `13.1` dual-resource `ValidatingAdmissionPolicy` + `Binding` (`config/security/`), tenant-annotations template, and fail-closed `Worker.status.storeUID` pinning (`#14`, `#15`); `13.2` Fleet Rollout Gate (`internal/controller/rollout_gate.go`, 25 flags, 8 metrics, 8 alerts); `13.4` offline `kworkerd-stager check`, isolated 3-job multi-registry `release-oci-bundle.yml`, lean `examples/migrations/`, Block 12 carry-forward tests (`TestTokenCachePanicRecovery`, `TestIsImmutableFieldErrorUppercaseFallback`, `options.go` docstring); `13.5` `docs/spikes/imagevolume-1.33.md` |
| `0daa852` | **Batch 1 Helium r1 fixes:** closed all 3 Blockers, 2 High, and Medium/Low findings in `release-oci-bundle.yml` (output wiring, `id: out`, `oras` tarball/digest, symlink sweep, split `pin-commit`/`pin-pr`, `awk` 1 GiB check, `google-github-actions/auth@v2.1.13` full SHA), `check.go` bounded `ReadDir`, `rollout_gate.go`/`worker.go`/`purge.go` stale-hold cleanup & `Evaluate` ordering, plus `internal/manager/rollout_gate_envtest_test.go` (`TestFleetRolloutGateScaleAndFailover`) |
| `7c9682a` | **Batch 2 (`13.3`):** official Helm chart `charts/kworkerd/` (19 files, 25 flags, closed `values.schema.json`, `values-ha.yaml`, `values-small-cluster.yaml`, templated CRDs with `crds.install`/`crds.keep`), `hack/manifests.sh` `sync_chart_crds`, and `test/manifests/helm_parity_test.go` (8 tests) |
| `1463385` | **Batch 1 r2 polish + Batch 2 Fix 2:** explicit `pin-pr` refspec fetch, per-entry `ctx.Err()` in `check.go`, removed stale `pause/` from `KworkerdFleetRolloutHalted`, truncated `pin-store-uid` message in `worker.go`; closed all 11 Batch 2 Helium Helm review findings (canonical RFC 5952 IPv6 CIDR + prefix-0, `adminGroups` pattern + control chars + `| quote`, `podLabels` collision guard, `allowedBearerRealms` regex + HTTP cross-check, `durationNanos`/`image.repository`/`bindPort`/`metricsBindAddress` checks, closed `resources` schema, exact `normalizeCRD`, +11 parity tests -> `19/19`) |
| `659c43e` | **Batch 3A + 3B:** `release.yml` SHA-256-verified Helm `v3.19.0` (`a7f81ce08007091b86d8bd696eb4d86b8d0f2e1b9f6c714be62f82f96a594496`), OCI chart push + Cosign sign + `.tgz` in `SHA256SUMS.txt`; `ci.yml` Helm `v3.19.0` parity (`HELM_PARITY_REQUIRED=1` on `1.35.0`), `test-release-oci-workflow.sh`, `kworkerd-stager check` on fixtures, `trivy fs` on `examples/migrations/`, split `kind-e2e-core` + `kind-e2e-helm`; `hack/e2e-kind.sh` split `PREV_COMMIT=b022f81` (`v0.3.0`, `CV 6`) / `STAGER_MISMATCH_COMMIT=35b8903` (`v0.2.0`, `CV 5`) + `--skip-manager`; `test/e2e/{v040,helm}_test.go` + `E2E_STAGER_PREV_IMAGE` |

## Contract Invariants Preserved

- **`ContractVersion` stays `6`** (`--contract=4` and `--contract=5` skew tests preserved in `cmd/stager/main_test.go`).
- **`config/rbac/role.yaml` unchanged** (`workers/finalizers: update` stays load-bearing for `OwnerReferencesPermissionEnforcement`).
- **`config/release/workerd-image.txt` untouched.**
- **`PASS1_RE` and `PASS2_TESTS` byte-for-byte identical** between `.github/workflows/ci.yml` and `hack/e2e.sh`.
- **Helm `v3.19.0` Linux amd64 tarball SHA-256 verified directly against bytes:** `a7f81ce08007091b86d8bd696eb4d86b8d0f2e1b9f6c714be62f82f96a594496` (a truncated 60-char hash caught during pre-commit review was fixed before `659c43e`).

## Verification (`659c43e`)

- **Static & supply chain:** `gofmt -l .` (exit `0`), `bash -n hack/*.sh` (exit `0`), `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.9` (exit `0`), `bash hack/verify-crds.sh` (exit `0`), `bash hack/lint.sh` (`0 issues` × 2, exit `0`), `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...` (`No vulnerabilities found`, exit `0`), `kworkerd-stager check` on `hono-demo` and `astro-demo` (both `ok`, exit `0`).
- **Workflow guards & Helm parity:** `bash hack/test-release-oci-workflow.sh` on WSL `FedoraLinux-43` (`57 passed, 0 failed, 0 skipped`, exit `0`); `HELM_CMD="wsl -d FedoraLinux-43 -u root -- helm" HELM_PARITY_REQUIRED=1 go test -v -count=1 -run TestHelmParity ./test/manifests/` (`19/19 PASS`, `216.393s`, exit `0`).
- **Unit, API, manifest & envtest suites:** `ENVTEST_K8S_VERSION=1.35.0 bash hack/test.sh` (`15/15 ok`, exit `0`); `bash hack/coverage.sh` (`coverage_total=82.7% min_coverage=75.0% coverage_gate=ok`, exit `0`); `ENVTEST_K8S_VERSION=1.28.3 bash hack/test.sh` ran all packages green except pre-fix `test/e2e/config_test.go` (`missing_E2E_STAGER_MISMATCH_IMAGE`), fixed and verified in `659c43e` (`go test -v -count=1 ./test/e2e` `ok 0.725s`, exit `0`).
- **Live `kind` + `Calico v3.33.1` (`kind-e2e-core`, WSL `FedoraLinux-43`, rootful `podman`):** **`20 PASS / 1 SKIP (gs://) / 0 FAIL`** (logs in WSL `/tmp/kworkerd-e2e-v040-logs/`):
  - `TestE2EValidatingAdmissionPolicy`: `55.52s` PASS (`vap_controller_sa_denied_ok=yes`, `vap_controller_sa_finalizers_status_scale_ok=yes`, `vap_tenant_annotations_ok=yes`)
  - `TestE2EStoreUIDPinningAndUpgrade`: `122.97s` PASS (`store_uid_no_autobackfill_ok=yes`, `store_uid_legacy_pin_ok=yes`, `store_uid_recreate_mismatch_ok=yes`)
  - `TestE2EFleetRolloutGate`: `161.17s` PASS (`fleet_rollout_gate_pause_ok=yes`, `fleet_rollout_gate_circuit_breaker_ok=yes`)
  - `TestE2EStagerMismatchAndImagePullBackOff`: `78.83s` PASS (`v0.2.0` CV 5 vs HEAD CV 6)
  - `TestE2EManagerUpgradeFromPrev`: `117.98s` PASS (`v0.3.0` `b022f81` -> `659c43e`, CV 6 -> 6)
  - Regression suite: `TestE2EBaselineInlineHappyPath` (`56.74s`), `TestE2EClusterNetworkPolicyAndAdmission` (`152.77s`), `TestE2EOCIAndORASBundles` (`107.56s`), `TestE2ESecretRotationAndEnvInspection` (`159.03s`), `TestE2EHTTPIngressFromAndDefaultDenyEgress` (`207.11s`), `TestE2EScaleSuspendHPAAndGitOps` (`116.21s`), `TestE2EPurgeLifecycleAndErrors` (`155.18s`), `TestE2ECustomCAAndOTEL` (`120.03s`), `TestE2ESilentStoreLatencyBound` (`19.96s`), `TestE2EPurgeJobFailedAndRetry` (`119.15s`), `TestE2ELeaderFailoverDuringReconcile` (`57.94s`), `TestE2EWorkerdUpgradeAndDOContinuity` (`132.79s`), `TestE2EWorkerdCrashLoop` (`12.10s`), `TestE2EV030FeaturesAndObservability` (`80.56s`), `TestE2EV030WorkerdChannels` (`147.62s`), `TestE2EGCSRequiresCloudAccount` (SKIP per R2).
- **Live `kind` + `Calico v3.33.1` (`kind-e2e-helm`, `--skip-manager`, `helm v3.19.0`):** **`1 PASS / 0 FAIL`** (logs in WSL `/tmp/kworkerd-e2e-helm-logs/`):
  - `TestE2EHelmInstallAndUpgrade`: `98.89s` PASS (`helm_install_small_cluster_ok=yes`, `helm_upgrade_ha_vap_ok=yes`, `helm_uninstall_keeps_crds_and_crs_ok=yes`).
- Both temporary clusters (`kworkerd-e2e-v040`, `kworkerd-e2e-helm`) torn down cleanly (`e2e_down=ok`).

- **Remote CI (`734b4e0`):** `ci.yml` **`52937705921`** **`11/11` green** (`lint` `2m18s`, `verify` `53s`, `coverage` `1m54s`, `race` `4m5s`, `test 1.28.3` `1m57s`, `test 1.35.0` `2m4s`, `build` `25s`, `image` `1m30s`, `security` `2m3s`, `kind-e2e-core` `41m37s`, `kind-e2e-helm` `5m31s`); `pages.yml` **`52937705825`** **`2/2` green**.

## Open / Carried Items

- **Release published (`8efcbce`):** `ci.yml` **`52952777739`** **`11/11` green** (`kind-e2e-core` `42m15s`, `kind-e2e-helm` `5m24s`), `pages.yml` **`52952777830`** **`2/2` green**, `release.yml` **`52958826697`** **`5m6s` success** (`MANAGER_IMAGE` `@sha256:18e1c6121f4d12a4f11cd4d85a571eabd8216c4bb1e70ce232cb83cb749095df`, `STAGER_IMAGE` `@sha256:634f73d85537efffbb9d64feb73d77ab271ba26f6c37f29fba295745a9465d07`, Helm chart `oci://ghcr.io/av-elier/charts/kworkerd:0.4.0` `@sha256:28ff06742bcfbbf938390108cc3df7e21d98abaddf9fbce4bb84f4263a56bab9`, 10 release assets incl. `kworkerd-0.4.0.tgz`).
- **Carried to `v0.5.0` / Block 14:** `13.2a` `ImageVolume` (`K8s 1.33+`, conditional GO Option A per `docs/spikes/imagevolume-1.33.md`), `13.2b` in-stager cloud-native registry auth (gated on live `R7` + SA-isolation design), `#3` (live caller-repo `release-oci-bundle.yml` + real `gs://`), `R7` (EKS Pod Identity & GKE WI), `#4`/`v1beta1` (`14.1`), `#16`/`#21` multi-release matrix (`14.2`), and `14.3` upstream `R9` private egress.
