# Production Readiness & Support Policy (`v1alpha1` / `v0.5.0` published `e37897f`)

## 1. Local & CI Sign-Off Checklist (Block 11 / `v0.2.0` — published `35b8903`)

| Gate | Status | Evidence |
| :--- | :---: | :--- |
| Go & module vulnerability scan (`#19` + `klauspost/compress v1.21.0`, `govulncheck@v1.1.4 ./...`) | **PASS** | `No vulnerabilities found.` (`go1.26.12`; `v0.2.0` local verification + CI `52174058214`) |
| Static analysis & lint (`golangci-lint` + `gosec`, `go vet`, `actionlint@v1.7.9`) | **PASS** | `0 issues` ×2 locally and in CI `52174058214`; `PASS1_RE` parity verified |
| Unit, API contract, manifest & envtest suites (`1.28.3` & `1.35.0`) | **PASS** | `verify-crds 1.28.3=ok`, `test 1.28.3=ok`, `test 1.35.0=ok`, `coverage_total=81.8% >= 75.0%` (`scale_test.go` proves `0` idle SSA PATCHes on 50 Workers; `ContractVersion = 5`) |
| Multi-arch `Containerfile` build (`linux/amd64` & `linux/arm64`) | **PASS** | ELF `EM_X86_64` and `EM_AARCH64` verified; signed `v0.2.0` multi-arch images published on GHCR (`release.yml` `52481358669`) |
| Unmodified `install.yaml` `--server-side` + `#13` live RBAC | **PASS** | Verified in `v0.1.0` (`T_INSTALL=3.05s`, `rbac_13_live_ok=yes`, zero CRD/RBAC diff in `v0.2.0`) |
| Live `kind` + `Calico v3.33.1` e2e suite | **PASS** | `v0.2.0` CI `52475691935`: `15 PASS / 1 SKIP (gs://) / 0 FAIL` (incl. `TestE2EWorkerdCrashLoop`, batched RustFS `Purge`, `TestE2EStagerMismatchAndImagePullBackOff`, and live `v0.1.0 (73f193f) → 35b8903` `TestE2EManagerUpgradeFromPrev`) |
| Supply-chain workflows (`release.yml`, `pages.yml`, `ci.yml`, `release-oci-bundle.yml`) | **PASS** | All `uses:` SHA-pinned; `v0.2.0` `release.yml` `52481358669` and `pages.yml` `52475692087` green (9 signed assets + `SHA256SUMS.txt`); `release.yml` and `config/release/workerd-image.txt` byte-identical to `v0.1.0` |
| RBAC, Secret handling, PSS `restricted`, `NetworkPolicy` review | **PASS** | Documented in [security.md](security.md); `PartialObjectMetadata` `RefCache`, `ForeignObject` projections, and `v0.2.0` upgrade notes in [CHANGELOG.md](../CHANGELOG.md) |

## 1b. Block 12 / `v0.3.0` Readiness (published `b022f81`)

| Gate | Status | Evidence |
| :--- | :---: | :--- |
| Unit, API contract, manifest & envtest suites (`1.28.3` & `1.35.0`) | **PASS** | `coverage_total=83.0% >= 75.0%`; `cmd/manager` unit tests `92.1%` (added in `12.6`); `ContractVersion = 6`; `TestVocabularyMatchesTheAPIReference` green (§7 reasons 1:1 with `internal/controller/conditions.go`); CI `52709285197` |
| Go & module vulnerability scan (`govulncheck@v1.1.4 ./...`) | **PASS** | `No vulnerabilities found.` (local + CI `52709285197`) |
| Static analysis & lint (`golangci-lint` + `gosec`, `go vet`) | **PASS** | `0 issues` × 2 (`0 SA1019`; local + CI `52709285197`) |
| Live `kind` + `Calico v3.33.1` e2e suite | **PASS** | Local (`WSL FedoraLinux-43`, rootful `podman`): **`17 PASS / 1 SKIP (gs://) / 0 FAIL`** (incl. HA `replicas: 2` + PDB + both pod IPs, `TestE2EV030FeaturesAndObservability` `79.73s`, `TestE2EV030WorkerdChannels` `145.69s`, real `workerd 2026-12-17 -> 2026-12-23` DO SQLite rolling upgrade `132.77s`, `TestE2EStagerMismatchAndImagePullBackOff` CV 5 vs 6 `94.89s`, and live `v0.2.0 (35b8903) -> HEAD` `TestE2EManagerUpgradeFromPrev` `114.99s`); standalone RustFS `<prefix>/v1/` backup/restore probe `rustfs_backup_restore_ok=yes`. Remote CI `52709285197` `kind-e2e`: **PASS** (`10/10` jobs green) |
| `v0.3.0` tag, GHCR images & release assets | **PASS** | Signed multi-arch public GHCR images & 9 release assets published via `release.yml` `52715144452` (`pages.yml` `52709285112` `2/2` green); workflow pins synced to `@b022f81` |

## 1c. Block 13 / `v0.4.0` Readiness (published `8efcbce`)

| Gate | Status | Evidence |
| :--- | :---: | :--- |
| Unit, API contract, manifest & envtest suites (`1.28.3` & `1.35.0`) | **PASS** | `coverage_total=82.7% >= 75.0%` (`cmd/manager` `92.3%`, `internal/manager` `92.9%`, `internal/controller` `86.6%`, `internal/stager` `82.7%`); `ContractVersion = 6`; `verify-crds` OK; `TestHelmParity` **`19/19`** on WSL `helm v3.19.0` (`HELM_PARITY_REQUIRED=1`); `TestFleetRolloutGateScaleAndFailover` (`0` idle PATCHes); `TestVocabularyMatchesTheAPIReference` green (25 flags in `§8`) |
| Go & module vulnerability scan (`govulncheck@v1.1.4 ./...`) | **PASS** | `No vulnerabilities found.` |
| Static analysis, lint & workflow guard tests | **PASS** | `hack/lint.sh` `0 issues` × 2; `actionlint@v1.7.9` exit `0`; `gofmt -l .` & `bash -n hack/*.sh` exit `0`; `PASS1_RE`/`PASS2_TESTS` byte-identical `ci.yml` vs `hack/e2e.sh`; `hack/test-release-oci-workflow.sh` **`57/57`** on WSL (strict symlinks); `kworkerd-stager check` ok on both `examples/migrations/` fixtures |
| Live `kind` + `Calico v3.33.1` **`kind-e2e-core`** (`659c43e`) | **PASS** | WSL `FedoraLinux-43` (rootful `podman`): **`20 PASS / 1 SKIP (gs://) / 0 FAIL`** — incl. `TestE2EValidatingAdmissionPolicy` (`55.52s`), `TestE2EStoreUIDPinningAndUpgrade` (`122.97s`), `TestE2EFleetRolloutGate` (`161.17s`), `TestE2EStagerMismatchAndImagePullBackOff` CV 5 vs 6 (`78.83s`), `TestE2EManagerUpgradeFromPrev` `v0.3.0 (b022f81) -> 659c43e` (`117.98s`), `TestE2EWorkerdUpgradeAndDOContinuity` (`132.79s`), `TestE2EV030FeaturesAndObservability` (`80.56s`), `TestE2EV030WorkerdChannels` (`147.62s`), `TestE2EWorkerdCrashLoop` (`12.10s`) |
| Live `kind` + `Calico v3.33.1` **`kind-e2e-helm`** (`659c43e`) | **PASS** | WSL `FedoraLinux-43` (`--skip-manager`, `helm v3.19.0`): `TestE2EHelmInstallAndUpgrade` **`98.89s` PASS** (`small-cluster` install -> Worker HTTP -> `ha` + `networkPolicy` + `monitoring` + VAP upgrade -> `helm uninstall` preserves CRDs & Worker CR) |
| `v0.4.0` tag, GHCR images & OCI Helm chart release | **PASS** | `main` CI **`52952777739`** (`11/11`: `kind-e2e-core` `42m15s`, `kind-e2e-helm` `5m24s`) and `pages` **`52952777830`** (`2/2`) green on `8efcbce`; signed multi-arch public GHCR images, OCI Helm chart (`oci://ghcr.io/av-elier/charts/kworkerd:0.4.0` `@sha256:28ff06742bcfbbf938390108cc3df7e21d98abaddf9fbce4bb84f4263a56bab9`), and 10 release assets (incl. `kworkerd-0.4.0.tgz`) published via `release.yml` **`52958826697`** (`5m6s`) |

## 1d. Blocks 14A + 14B / `v0.5.0` Readiness (published `e37897f`)

| Gate | Status | Evidence |
| :--- | :---: | :--- |
| Block `14A` unit, API contract, manifest & envtest suites (`1.28.3` & `1.35.0`) | **PASS** | `coverage_total=81.4% >= 75.0%` on merged tree (`cmd/manager` `93.0%`, `internal/manager` `93.6%`, `internal/controller` `85.0%`, `internal/stager` `82.7%`); `ContractVersion = 6`; `verify-crds` OK; `TestHelmParity*` (31 flags) & `TestRenderInstallRouteFlags` on WSL `helm v3.19.0` (`HELM_PARITY_REQUIRED=1`); `TestExamplesApply` (`examples/pr-previews/`); `TestManagerHTTPRouteAndLifecycleDeleteUnderRole`; `TestVocabularyMatchesTheAPIReference` (31 flags in `§8`, 10 metrics) |
| Block `14B` CLI unit, envtest, Linux `-race` & 6-target build (`1.28.3` & `1.35.0`) | **PASS** | Merged `14A+14B` `coverage_total=81.4% >= 75.0%` (`cmd/kworkerd` `100.0%`, `internal/cli` `78.0%`, incl. cross-branch `TestCLIReadsBlock14ATypedRouteAndLifecycleContract`); WSL Linux `go test -race -count=1 ./internal/stager ./internal/cli ./cmd/kworkerd` exit `0` (`StageOCI` round-trip & POSIX symlinks); `hack/build-cli.sh --dist` builds all 6 `{linux,darwin,windows}/{amd64,arm64}` binaries + `SHA256SUMS.txt` |
| Go & module vulnerability scan (`govulncheck@v1.1.4 ./...`) | **PASS** | `No vulnerabilities found.` |
| Static analysis, lint, mutations & workflow guard tests | **PASS** | `hack/lint.sh` `0 issues` × 2; `actionlint@v1.7.9` + Ubuntu CI `shellcheck` exit `0`; `gitleaks` & `trivy` (`image` + `fs` on `examples/migrations` & `examples/pr-previews`) exit `0`; `gofmt -l .` & `bash -n hack/*.sh` exit `0`; `PASS1_RE`/`PASS2_TESTS` byte-identical `ci.yml` vs `hack/e2e.sh`; `hack/test-preview-workflow.sh` PASS; `hack/test-release-oci-workflow.sh` `57/57`; mutations **`12/12` (`14A`) + `26/26` (`14B`) KILLED** |
| Remote CI `kind-e2e-core` + `kind-e2e-helm` (`e37897f`, `53042112636`) | **PASS** | `main` CI **`53042112636`** **`11/11` green**: `kind-e2e-core` **`47m13s`** (all 25 live e2e tests across Pass 1 + Pass 2 incl. `TestE2ERouteFailClosedWithoutCRDs`, `TestE2ECLIDevLoop`, `TestE2ERouteHTTPRouteAndURL`, `TestE2ELifecycleTTLPurge`, `TestE2EValidatingAdmissionPolicy` w/ lifecycle delete), `kind-e2e-helm` **`5m3s`**, `security` **`2m24s`**, `build` **`4m45s`** |
| `v0.5.0` tag, GHCR images, OCI Helm chart & 6 CLI binaries | **PASS** | Signed multi-arch GHCR images (`MANAGER_IMAGE` `@sha256:793d0c48f44b107e92449ee7e2b517fa8841e0321eb1fb8c56422f9449d9cd76`, `STAGER_IMAGE` `@sha256:7a31b728f012ae2e3f59235c6f3f503a12669f13440ba5d6c90dbb9db682e1cf`), OCI Helm chart (`oci://ghcr.io/av-elier/charts/kworkerd:0.5.0` `@sha256:f989d4014bec8d0d559710dd97ff93956c4851120de65a023343be546fb0b9b7`), and **16** release assets (incl. `kworkerd-0.5.0.tgz` and 6 Cosign-attested CLI binaries) published via `release.yml` **`53048296150`** (`10m49s`) |

## 2. `workerd` Compatibility Matrix

| `workerd` Release | Multi-Arch Index Pin (`config/release/workerd-image.txt`) | V8 Version | Stager `compatibility_date` Bounds | Tested Scope |
| :--- | :--- | :--- | :--- | :--- |
| **`2026-12-23`** *(current `v0.2.0` / `v0.3.0` pin)* | `docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112` | `16.1.169.4` | Stager: `>= 2021-11-03` general floor / `>= 2024-04-03` strictly on non-empty `secrets_store_secrets` (default `2026-12-17`); runtime enforces today UTC / ceiling `2027-01-06` | Local `kind` + `Calico v3.33.1` & CI `52174058214`: inline, OCI/ORAS, bare-`<NAME>` Secrets Store, DO SQLite continuity across `workerd -> workerd-v2` label bump, batched `Purge`, `WorkerdCrashLoop`, HA failover, custom CA + OTLP |
| Upstream `2026-12-17` *(Block 6–8 baseline / `12.5` smoke-test source)* | `docker.io/cloudflare/workerd@sha256:21173d88ca2c990bfc90e8fa5e3d12ce9d782d6af1811f0a4e5f262adf6d622d` | `16.0.141.12` | Historical: `2024-04-03..2026-12-31` | Confirmed bare-`<NAME>` Secrets Store (`WORKERD_SECRET_` removed); live `kind` 2-release DO SQLite rolling upgrade **`2026-12-17 -> 2026-12-23`** passed in `TestE2EWorkerdUpgradeAndDOContinuity` (`132.77s`) and `TestE2EV030WorkerdChannels` (`145.69s`) |

**Qualifying a new `workerd` release (`#16`):**
1. Inspect upstream release notes for cluster RPC, DO SQLite, and `compatibility_date` changes.
2. Update `config/release/workerd-image.txt` (single-line `@sha256:` index digest) and `internal/stagercontract/contract.go` `compatibility_date` bounds if needed.
3. Run `podman run --rm --network none <ref> --version` plus `hack/e2e.sh` (including `TestE2EWorkerdUpgradeAndDOContinuity`).
4. Multi-release upstream mixed-version DO/SQLite/WebSocket upgrade matrix remains pending (`#16`).

## 3. Rollback Procedure

- **Controller rollback:** Re-apply the prior release's `install.yaml` (or revert `--workerd-image`/`--stager-image` digests). Keep CRDs at the newer version unless a breaking change occurred (all `v1alpha1` schema changes are additive; rolling the `Worker` CRD back to `v0.4.0` prunes `spec.route`, `spec.lifecycle`, `status.url`, and `status.expiresAt` from stored objects).
- **`workerd` rollback:** Follow [operations.md §4](operations.md#4-workerd-upgrade--rollback-runbook-18-17-caveat).

## 4. Support & Versioning Policy (`v1alpha1`)

- API group `kworkerd.io/v1alpha1` follows Kubernetes `v1alpha1` conventions: best-effort backward compatibility across `v0.x` patch/minor releases; breaking schema changes wait for `v1beta1`/`v1`.
- Minimum Kubernetes version: **`1.28`** (D11; `1.28.3` and `1.35.0` tested in envtest).
- Minimum Go toolchain: **`1.26.12`** (pinned in `go.mod`, `tools/go.mod`, and `Containerfile`).
- `status.lastProbedAt` (`#6`) is intentionally unwritten in `v1alpha1` to avoid periodic status-write watch storms (design decision, `api-reference.md` §2).

## 5. Deferred (`roadmap 9.5`)

Explicitly deferred beyond `v0.4.0`:
- **Kubelet OCI Image Volumes** (D17 / `13.5` spike at [spikes/imagevolume-1.33.md](spikes/imagevolume-1.33.md): conditional GO for `v0.5.0` Option A only; zero `ImageVolume` code in `v0.4.0`).
- **In-stager cloud-native ECR/GAR/ACR Workload Identity auth** (`13.2b`: deferred to `v0.5.0`, gated on live `R7` + SA-isolation design).
- **Validating admission webhook** (D10: CEL + opt-in `ValidatingAdmissionPolicy` avoid webhook cert management).

*(Release channels for staged `workerd` rollouts — formerly deferred per D8 — shipped in `v0.3.0` Block 12.5; the official Cosign-signed OCI Helm chart — formerly deferred per D9 — shipped in `v0.4.0` Block 13.3.)*

## 6. Pending External / Cloud Gates & Post-`v1alpha1` Backlog

These items **cannot** be closed locally without a Git remote, cloud account, or `v1beta1` API change:

| # | Item | Gate / Owner |
| :--- | :--- | :--- |
| **#3** | Real caller-repo GHCR push via `release-oci-bundle.yml` & `preview-worker.yml`, and real `gs://` GCS probe/e2e test (`TestE2EGCSRequiresCloudAccount` skipped per R2) | User (app repo + GCP account) |
| **#5** | **Closed in `v0.1.0` (`73f193f`):** GitHub Actions CI `52094482553` passed `10/10` (`lint`, `security` incl. `gitleaks`/`govulncheck`/`actionlint`/`trivy`, `coverage`, `race`, `verify`, `build`, `image`, `test 1.28.3 & 1.35.0`, `kind-e2e`), `release.yml` `52094885635` published signed public multi-arch GHCR images + 9 release assets, `pages.yml` `52029688258` deployed `https://av-elier.github.io/kworkerd/`, and `@main` pinned to `73f193ffd9fe779693cdd3bf73b76f3ce9e0b52c` | Closed |
| **R7** | Manual **EKS Pod Identity** and **GKE Workload Identity** verification (live bucket read/write + `Purge` `Job` under Worker `serviceAccountName`) | User (AWS/GCP cluster) |
| **#21** | Published release-to-release manager upgrade matrix (`PREV_COMMIT` defaults to `b022f81` / `v0.3.0` [`CV 6`] and `STAGER_MISMATCH_COMMIT` stays pinned to `35b8903` / `v0.2.0` [`CV 5`] in `hack/e2e-kind.sh`; `v0.1.0 → v0.2.0` **PASS** in CI `52475691935` `92.77s`; `v0.2.0 → v0.3.0` **PASS** locally `114.99s` and in CI `52709285197`; `v0.3.0 → HEAD` **PASS** locally `117.98s` on `659c43e`) | `v0.1.0 → v0.2.0`, `v0.2.0 → v0.3.0`, & `v0.3.0 → HEAD` proven; multi-release matrix tracked in `14.2` |
| **#23** | **Closed in `v0.1.0` (`8c482ee` / `73f193f`):** Docker Engine `ubuntu-24.04` execution of `hack/e2e-kind.sh` passed in CI run `52094482553` (host-platform `ctr import` fix; `13 PASS / 2 SKIP / 0 FAIL` verified on `00c033d` run `52034668833` / `8c482ee` run `52031161234`) | Closed |
| **#16** | Multi-release upstream `workerd` DO/SQLite/WebSocket matrix & metric-driven HPA with `metrics-server` | Post-`v0.1.0` |
| **#4** | `spec.source.oci.reference` CRD regex allows uppercase (`^[a-zA-Z0-9]`); `oras-go/v2` `registry.ParseReference` rejects uppercase repo path segments at staging time (`ExitUsage = 2` → `StagingFailed`). Tightening the regex breaks `v1alpha1` schema compatibility | Post-`v1alpha1` |
| **#8** | Historical Windows `podman-machine-default` 2 GiB note (WSL `FedoraLinux-43` has `14852 MiB`) | Archived / user host note |
| **#12** | **Closed in `11.6`:** `RefCache` wrapped in `leaderOnlyCache` (`NeedLeaderElection() == true`), `ReaderFailOnMissingInformer: true`, migrated to `PartialObjectMetadata` (`as=PartialObjectMetadata` verified on wire), owned-`Secret` watch, `RequeueAfter == 0` on healthy Workers, SHA-256 `appliedMemo`, and `--worker-concurrency`/`--store-concurrency` (default `4`) | Closed |
| **#14** | **Closed (opt-in) in `v0.4.0` (`13.1`):** dual-resource `ValidatingAdmissionPolicy` + `Binding` (`workers` + `clusterstores`) and separate tenant-annotation template shipped in `config/security/` (see [security.md §3](security.md#3-rbac-posture--accepted-v1alpha1-risks)); narrowed claim: accidental-patch + audit guardrail, not compromise resistance against separately authorized subresources | Closed (opt-in operator policy) |
| **#15** | **Closed in `v0.4.0` (`13.1`):** fail-closed `Worker.status.storeUID` pinning + `ClaimInUse` `test /metadata/uid` + legacy `nil`-UID `Warning/StoreUIDUnpinned` / explicit `kworkerd.io/pin-store-uid` (contract reversal from `v0.3.0`; verified live on `v0.3.0 -> 659c43e` `122.97s`) | Closed |
| **#17** | **Closed in `11.2`:** `scaleDownIfSuspended` scales managed, Worker-controlled `Deployment`s to `replicas: 0` (`paused: false`) across `Degraded` store/key/input/apply exits when `spec.runtime.replicas: 0`, preserving the `Degraded` condition and leaving foreign/unowned `Deployment`s untouched | Closed |
| **#20** | **Closed in `11.2`:** First-bind `status.storeName` and `status.bucketPrefix` persist with `observedGeneration` unadvanced before creating projections or children, followed by a direct store re-read (note: pre-existing default-store deletion interleaving in `binding_envtest_test.go:600-655` remains outside `#20` until a `ClusterStore`/claim protocol change) | Closed (`default-store` interleaving remains open) |
