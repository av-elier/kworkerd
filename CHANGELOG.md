# Changelog

All notable changes to `kworkerd` are documented in this file. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [v0.2.0] — Unreleased (ready on `release/v0.2.0`)

Block 11 (`M8`) closes the six `P0` day-2 reliability, scale, and real-registry gaps from [docs/audit-completeness.md](docs/audit-completeness.md), plus the `R10` `compatibility_date` decoupling slice. Implementation commit on `main`: `1585dfa` (zero CRD schema changes, zero RBAC changes).

### Added
- **`workerd` container crash & OOM visibility (`11.1`, `P0.1`):** detects `CrashLoopBackOff`, explicit `Reason: OOMKilled` (`ContainerOOMKilled`), and non-zero exits (`WorkerdCrashLoop`; bare exit `137` without `OOMKilled` reports `WorkerdCrashLoop`) ahead of `progressDeadlineSeconds` (`RolloutStalled`), clearing immediately once `Ready: true` or exit `0`. Live e2e: `TestE2EWorkerdCrashLoop`.
- **Batched S3 & concurrent GCS `Purge` (`11.4`, `P0.3`, `R12`):** S3 `DeleteObjects` (`POST /?delete=`, up to 1,000 keys / 4 MiB with `Content-MD5` and pre-batch full-prefix validation), 16-worker concurrent GCS pool with `TokenCache.Invalidate` and per-page/singleflight `401` refresh, and configurable `--purge-deadline` (`15s..1h`, default `4m30s`; Job `activeDeadlineSeconds = ceil(deadline) + 30`).
- **Real-registry OCI stager compatibility (`11.5`, `P0.4`, `R13`):** built-in GitLab `/jwt/auth` Bearer realm rule plus `--allowed-bearer-realms` (max 32 exact origin+wire-path entries); `--registry-ca-configmap` / `--registry-ca-key` projected to `<worker>-registry-ca` on OCI `stage` init containers only (never touching `workerd` `SSL_CERT_FILE`); `zstd` OCI layer decoding via `github.com/klauspost/compress v1.21.0` through `countingStream` (`32 MiB` memory/window cap); resilient `.dockerconfigjson` handling across multi-secret aggregation.
- **Scale & steady-state API-server optimization (`11.6`, `P0.5`, `#12`, `R11`):** leader-only `PartialObjectMetadata` `RefCache` (`NeedLeaderElection() == true`, `ReaderFailOnMissingInformer: true`), owned-`Secret` watch, event-driven `RequeueAfter == 0` on healthy Workers, SHA-256 `appliedMemo` diff-before-SSA, and `--worker-concurrency` / `--store-concurrency` flags (`1..64`, default `4`).

### Changed
- **Atomic first-bind & fail-safe scale-to-zero (`11.2`, `P0.2`, `#17`, `#20`):** persists `status.storeName` and `status.bucketPrefix` (`completed=false`) before creating projections or child resources, re-reads the store post-pin, and scales managed, Worker-controlled `Deployment`s to `replicas: 0` (`paused: false`) even in `Degraded` states while preserving the `Degraded` condition.
- **Non-destructive projection ownership (`11.3`, `P0.6`):** `<worker>-store-creds`, `<worker>-store-ca`, and `<worker>-registry-ca` preflight via `PartialObjectMetadata` (`Create` or `UID`+`resourceVersion`-preconditioned `JSONPatch`), refusing foreign or unowned objects with `ForeignObject` instead of overwriting them.
- **Decoupled `MaxCompatibilityDate` & closed-allowlist stager stderr (`R10` slice):** removed hardcoded `MaxCompatibilityDate = "2026-12-31"` (`--workerd-image` enforces today UTC and its binary ceiling, `2027-01-06` on `workerd 2026-12-23`); stager stderr now names closed-allowlist unsupported Wrangler keys and invalid relative-path field names without echoing unknown keys or raw values.
- **Stager CLI contract bumped `4 -> 5`.**
- **E2E upgrade default (`hack/e2e-kind.sh`):** `PREV_COMMIT` now defaults to `73f193f` (`v0.1.0`, `ContractVersion = 4`) so public CI exercises the real `v0.1.0 -> v0.2.0` upgrade and `StagerContractMismatch` path.

### Upgrade Notes (`v0.1.0` → `v0.2.0`)
- **Zero CRD or RBAC changes:** `api/` and `config/` are unchanged relative to `v0.1.0`; existing `ClusterStore`, `Worker`, projection, and in-flight `Purge` `Job` objects remain compatible with zero manual migration.
- **`ContractVersion` `4 -> 5` (lockstep upgrade):** upgrade `--stager-image` with or before the manager (bundled in rendered `install.yaml`). Expect **one** rolling update per healthy `Worker` (`maxSurge: 1, maxUnavailable: 0`). A manager-only bump fails closed with `FleetAvailable=False/StagerContractMismatch` (exit `20`) while keeping old pods serving.
- **`--registry-ca-configmap` (optional):** leaving it unset adds zero pod-template diff and triggers no extra rollout; enabling or rotating it rolls OCI `Worker`s once.
- **`--worker-concurrency` / `--store-concurrency` default `1 -> 4`:** increases worst-case parallel direct API-server requests up to ~4× during bursts; pass `--worker-concurrency=1 --store-concurrency=1` if running against a tightly constrained control plane.
- **Existing `v0.1.0` projections:** `<worker>-store-creds` and `<worker>-store-ca` created by `v0.1.0` already carry the managed labels and controller `OwnerReference`, so `v0.2.0` transitions them smoothly to `UID`+`resourceVersion`-preconditioned `JSONPatch`.
- **`zstd` memory headroom:** `maxZstdWindow`/`maxZstdMemory` is `32 MiB`; if a Worker pins `stageResources.limits.memory` right at `appDirSizeLimit + 32Mi`, raise it slightly when staging max-window `zstd` layers.

## [v0.1.0] — Initial Public Release (`73f193f`)

- Slim `ClusterStore` + `Worker` CRDs (`kworkerd.io/v1alpha1`, Kubernetes `1.28+`), native `wrangler.json` / `wrangler.jsonc`, `FROM scratch` digest-pinned OCI/ORAS staging and inline ESM JS source mode, `ContractVersion = 4`.
- Bare-`<NAME>` Secrets Store injection, RAM-only `vars` overlay, auto-generated `WORKERD_CLUSTER_KEY`, managed `NetworkPolicy` (`:7000` + `:8787`), auto-`PDB`, graceful Durable Object handoff, and `Purge` lifecycle cleanup.
- Signed multi-arch GHCR images (Cosign, SPDX SBOMs, SLSA provenance), `crds.yaml`, `install.yaml`, opt-in `prometheusrule.yaml`, reusable `release-oci-bundle.yml`, and GitHub Pages landing site.
