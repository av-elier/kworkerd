# Production Readiness & Support Policy (`v1alpha1` / `v0.1.0`)

## 1. Local Sign-Off Checklist (Completed on `block-9`)

| Gate | Status | Evidence |
| :--- | :---: | :--- |
| Go & module vulnerability scan (`#19`, `govulncheck@v1.1.4 -show verbose ./...`) | **PASS** | `No vulnerabilities found.` (`GOVULNCHECK_RC=0`; `go1.26.12`, `golang.org/x/net@v0.65.0`, `x/text@v0.45.0`, `x/sys@v0.51.0`, `x/term@v0.49.0`; `tools/go.mod` `go 1.26.12`) — `step-9-1-bump2.log` |
| Static analysis & lint (`golangci-lint` + `gosec`, `go vet`, `actionlint@v1.7.9`) | **PASS** | `0 issues` ×2, `actionlint=ok`, `uses_pinned=42`, `run_blocks_bash_n=19`, `bang_typo_check=ok` — `verify-9-2-fix.log` *(note: `shellcheck` absent in WSL; run by `actionlint` in CI)* |
| Unit, API contract, manifest & envtest suites (`1.28.3` & `1.35.0`) | **PASS** | `verify-crds 1.28.3=ok`, `test 1.28.3=ok`, `test 1.35.0=ok`, `coverage_total=80.8% >= 75.0%` (`cmd/manager` `0.0%`) — `verify-9-1-fix.log`, `verify-9-2-fix.log` |
| Multi-arch `Containerfile` build (`linux/amd64` & `linux/arm64`) | **PASS** | ELF `EM_X86_64` and `EM_AARCH64` verified (`CROSS_ARCH_ELF=OK`) — `probe-9-1-multiarch.log` |
| Unmodified `install.yaml` `--server-side` + `#13` live RBAC | **PASS** | `T_INSTALL=3.05s` (Run 2; `3.54s` Run 1), `rbac_13_live_ok=yes`, `kworkerd_system_role_absent=yes` — `e2e-9-3-run2/bench.log` |
| Live `kind` + `Calico v3.33.1` e2e suite (`15` tests, `#22` pre-teardown logs) | **PASS (local)** | Run 2 (`05f7b89`): Part A + `13 PASS / 1 SKIP (gs://) / 1 setup-mismatch FAIL (egress=3 vs 4)`, `pass2_rc=0` (7/7), `#22` `12/12` non-empty logs, `metrics_http=200` (`74899` B), `secret_leaks=0`, `pss_violations=0`, 1 benign `ssa-w` teardown error; Run 4 (`69b246d`, `hack/e2e-kind.sh` only): `TestE2EClusterNetworkPolicyAndAdmission` `PASS` (`143.01s`, `orpe_live_enforced=yes`, `manager_error_lines=0`, `secret_leaks=0`, `pss_violations=0`) |
| Supply-chain workflows (`release.yml`, `pages.yml`, `ci.yml`, `release-oci-bundle.yml`) | **PASS (static)** | All 42 `uses:` SHA-pinned; `tag_regex_probe=ok`, `e2e_log_disjoint_probe=ok`, `sha256sums_validator_probe=ok`, `pages_tar_dotfile_exclude=ok` |
| RBAC, Secret handling, PSS `restricted`, `NetworkPolicy` review | **PASS** | Documented in [security.md](security.md); residual accepted `v1alpha1` risks disclosed explicitly |

## 2. `workerd` Compatibility Matrix

| `workerd` Release | Multi-Arch Index Pin (`config/release/workerd-image.txt`) | V8 Version | Stager `compatibility_date` Bounds | Tested Scope |
| :--- | :--- | :--- | :--- | :--- |
| **`2026-12-23`** *(current `v0.1.0` pin)* | `docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112` | `16.1.169.4` | Stager: `>= 2024-04-03` (default `2026-12-17`); runtime enforces today UTC / ceiling `2027-01-06` | Local `kind` + `Calico v3.33.1` (`linux/amd64` resolution `sha256:bcb59271...` in Step 9.3 Run 2): inline, OCI/ORAS, bare-`<NAME>` Secrets Store, DO SQLite continuity across `workerd -> workerd-v2` label bump, `Purge`, HA failover, custom CA + OTLP |
| Upstream `2026-12-17` *(Block 6–8 baseline)* | Prior Block 6–8 pin | — | Historical: `2024-04-03..2026-12-31` | Confirmed bare-`<NAME>` Secrets Store (`WORKERD_SECRET_` removed) |

**Qualifying a new `workerd` release (`#16`):**
1. Inspect upstream release notes for cluster RPC, DO SQLite, and `compatibility_date` changes.
2. Update `config/release/workerd-image.txt` (single-line `@sha256:` index digest) and `internal/stagercontract/contract.go` `compatibility_date` bounds if needed.
3. Run `podman run --rm --network none <ref> --version` plus `hack/e2e.sh` (including `TestE2EWorkerdUpgradeAndDOContinuity`).
4. Multi-release upstream mixed-version DO/SQLite/WebSocket upgrade matrix remains pending (`#16`).

## 3. Rollback Procedure

- **Controller rollback:** Re-apply the prior release's `install.yaml` (or revert `--workerd-image`/`--stager-image` digests). Keep CRDs at the newer version unless a breaking change occurred (all `v1alpha1` schema changes are additive).
- **`workerd` rollback:** Follow [operations.md §4](operations.md#4-workerd-upgrade--rollback-runbook-18-17-caveat).

## 4. Support & Versioning Policy (`v1alpha1`)

- API group `kworkerd.io/v1alpha1` follows Kubernetes `v1alpha1` conventions: best-effort backward compatibility across `v0.x` patch/minor releases; breaking schema changes wait for `v1beta1`/`v1`.
- Minimum Kubernetes version: **`1.28`** (D11; `1.28.3` and `1.35.0` tested in envtest).
- Minimum Go toolchain: **`1.26.12`** (pinned in `go.mod`, `tools/go.mod`, and `Containerfile`).
- `status.lastProbedAt` (`#6`) is intentionally unwritten in `v1alpha1` to avoid periodic status-write watch storms (design decision, `api-reference.md` §2).

## 5. Deferred (`roadmap 9.5`)

Explicitly deferred beyond `v0.1.0`:
- **Helm chart** (D9: kustomize `install.yaml` handles CRDs-first cleanly).
- **Release channels** for staged `workerd` rollouts (D8).
- **Kubelet OCI Image Volumes** (D5: stager handles both OCI images and ORAS artifacts uniformly).
- **Validating admission webhook** (D10: CEL + status conditions avoid webhook cert management).

## 6. Pending External / Cloud Gates & Post-`v1alpha1` Backlog

These items **cannot** be closed locally without a Git remote, cloud account, or `v1beta1` API change:

| # | Item | Gate / Owner |
| :--- | :--- | :--- |
| **#3** | Real caller-repo GHCR push via `release-oci-bundle.yml` and real `gs://` GCS probe/e2e test (`TestE2EGCSRequiresCloudAccount` skipped per R2) | User (app repo + GCP account) |
| **#5** | **Closed in `v0.1.0` (`73f193f`):** GitHub Actions CI `52094482553` passed `10/10` (`lint`, `security` incl. `gitleaks`/`govulncheck`/`actionlint`/`trivy`, `coverage`, `race`, `verify`, `build`, `image`, `test 1.28.3 & 1.35.0`, `kind-e2e`), `release.yml` `52094885635` published signed public multi-arch GHCR images + 9 release assets, `pages.yml` `52029688258` deployed `https://av-elier.github.io/kworkerd/`, and `@main` pinned to `73f193ffd9fe779693cdd3bf73b76f3ce9e0b52c` | Closed |
| **R7** | Manual **EKS Pod Identity** and **GKE Workload Identity** verification (live bucket read/write + `Purge` `Job` under Worker `serviceAccountName`) | User (AWS/GCP cluster) |
| **#21** | Published release-to-release manager upgrade matrix (note: `fe041ca -> HEAD` passed live in Step 8.4 Run 4 and Step 9.3 Run 2; `PREV_COMMIT` now optional on initial root commit) | After `v0.2.0` ships |
| **#23** | **Closed in `v0.1.0` (`8c482ee` / `73f193f`):** Docker Engine `ubuntu-24.04` execution of `hack/e2e-kind.sh` passed in CI run `52094482553` (host-platform `ctr import` fix; `13 PASS / 2 SKIP / 0 FAIL` verified on `00c033d` run `52034668833` / `8c482ee` run `52031161234`) | Closed |
| **#16** | Multi-release upstream `workerd` DO/SQLite/WebSocket matrix & metric-driven HPA with `metrics-server` | Post-`v0.1.0` |
| **#4** | `spec.source.oci.reference` CRD regex allows uppercase (`^[a-zA-Z0-9]`); `oras-go/v2` `registry.ParseReference` rejects uppercase repo path segments at staging time (`ExitUsage = 2` → `StagingFailed`). Tightening the regex breaks `v1alpha1` schema compatibility | Post-`v1alpha1` |
| **#8** | Historical Windows `podman-machine-default` 2 GiB note (WSL `FedoraLinux-43` has `14852 MiB`) | Archived / user host note |
| **#12** | **Closed in `11.6`:** `RefCache` wrapped in `leaderOnlyCache` (`NeedLeaderElection() == true`), `ReaderFailOnMissingInformer: true`, migrated to `PartialObjectMetadata` (`as=PartialObjectMetadata` verified on wire), owned-`Secret` watch, `RequeueAfter == 0` on healthy Workers, SHA-256 `appliedMemo`, and `--worker-concurrency`/`--store-concurrency` (default `4`) | Closed |
| **#14** | `workers: patch` also authorizes `spec` patches (`ValidatingAdmissionPolicy` documented in [security.md §3](security.md#3-rbac-posture--accepted-v1alpha1-risks)) | Post-`v0.1.0` / operator policy |
| **#15** | Same-bucket `ClusterStore` recreation `storeUID` boundary during `Purge` | Post-`v1alpha1` |
| **#17** | **Closed in `11.2`:** `scaleDownIfSuspended` scales managed, Worker-controlled `Deployment`s to `replicas: 0` (`paused: false`) across `Degraded` store/key/input/apply exits when `spec.runtime.replicas: 0`, preserving the `Degraded` condition and leaving foreign/unowned `Deployment`s untouched | Closed |
| **#20** | **Closed in `11.2`:** First-bind `status.storeName` and `status.bucketPrefix` persist with `observedGeneration` unadvanced before creating projections or children, followed by a direct store re-read (note: pre-existing default-store deletion interleaving in `binding_envtest_test.go:600-655` remains outside `#20` until a `ClusterStore`/claim protocol change) | Closed (`default-store` interleaving remains open) |
