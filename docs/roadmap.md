# Roadmap (`v0.2.0` → `v1.0.0` / `v1beta1`)

> **Completed `v0.1.0` Roadmap (Blocks 1–9 / Milestones M0–M6):** Archived at [docs/archive/roadmap-v0.1.0.md](archive/roadmap-v0.1.0.md) (walkthrough records in [docs/walkthrough/](walkthrough/README.md)).
>
> **Source Audit:** This roadmap is built directly from the post-Block-9 completeness & architecture audit in [docs/audit-completeness.md](audit-completeness.md) (baseline `7f1f0a6`) and the pending external release gates in [docs/production-readiness.md](production-readiness.md).

`kworkerd` enters `v0.1.0` with a strong architectural, API, and security core (native `wrangler.json`, `FROM scratch` OCI bundles decoupled from `--workerd-image`, RAM-only `/app`, bare-`<NAME>` Secrets Store, graceful DO handoff, `WORKERD_CLUSTER_KEY`, auto-`NetworkPolicy` on `:7000`, `Purge` with `foregroundDeletion` protection, and digest-pinned supply chain). The goal of Blocks **10–14** is to close the remaining **day-2 reliability, scale, registry compatibility, observability, and API-maturity gaps** identified in the audit so that `kworkerd` stands as a complete, idiomatic Kubernetes operator for `cloudflare/workerd` at production scale.

---

## 1. Guiding Principles & Post-`v0.1.0` Decisions (`D13`–`D19`)

Core `v0.1.0` working principles and decisions (`D1`–`D12` in [archive/roadmap-v0.1.0.md](archive/roadmap-v0.1.0.md)) remain in force unless superseded below.

| # | Decision | Why | Updates |
| :--- | :--- | :--- | :--- |
| **D13** | Move `RefCache` from typed `Secret`/`ConfigMap` informers to `PartialObjectMetadata` (`metadata.k8s.io/v1`) + `stripValues` + `NeedLeaderElection` (`#12`), and drive steady-state reconciles from cached reads + diff-before-SSA with bounded concurrency (`MaxConcurrentReconciles`). | Eliminates wire-streaming full Secret `.data` into Go heap on startup and cuts steady-state API-server QPS by 95%+ at 100+ Workers without relaxing D3. | `internal/controller/`, `internal/manager/`, [architecture.md](architecture.md), [security.md](security.md) |
| **D14** | Enforce `Classify` ownership checks before every projection write (`<name>-store-creds`, `<name>-store-ca`), matching `applyFresh` and `purge.go`. | Eliminates destructive takeover and key deletion on pre-existing foreign `Secret`/`ConfigMap` objects (`P0.6`). | `internal/controller/worker.go`, [api-reference.md](api-reference.md) |
| **D15** | Keep secret values 100% redacted everywhere, while printing **non-secret** offending `wrangler.json` key/field names in stager `stderr` and emitting Kubernetes `Event`s on `Worker`/`ClusterStore`. | Developer debugging should take seconds (`kubectl describe` + `kubectl logs -c stage`), without leaking any secret value (`P1.1`, `P1.2`). | `internal/stager/`, `internal/controller/`, [operations.md](operations.md) |
| **D16** | Support operator-controlled runtime channels (`--workerd-image-channels` + `spec.runtime.channel: stable\|canary`) instead of tenant-arbitrary `spec.runtime.image`. | Removes the cluster-wide single blast radius of `--workerd-image` upgrades for `--experimental` `workerd` without opening a credential-exfiltration vector (`P1.5`; supersedes D8 deferral). | `api/v1alpha1/`, `internal/manager/`, `internal/controller/`, [operations.md](operations.md) |
| **D17** | Adopt a dual OCI delivery strategy: keep `cmd/stager` as the universal baseline (and sole path for ORAS artifacts), and add opt-in Kubelet OCI `ImageVolume` on Kubernetes `1.33+` alongside cloud-native ECR/GAR/ACR auth (`P2.2`; supersedes D5 deferral). | Gives standard `FROM scratch` OCI Workers node-level kubelet image caching and native cloud credential providers without breaking Kubernetes `1.28–1.32` or ORAS. | `api/v1alpha1/`, `internal/controller/`, `internal/stager/`, [architecture.md](architecture.md) |
| **D18** | Explicitly disclose upstream `workerd`'s public-IP-only outbound `fetch()`/`connect()` boundary in `wrangler.json` mode (blocking loopback/RFC 1918), and wire opt-in private egress support once upstream exposes a configuration flag (Audit §4.1). | Prevents surprise when teams expect Workers to call in-cluster `ClusterIP` services or RFC 1918 databases. | `README.md`, [business-value.md](business-value.md), [architecture.md](architecture.md) |
| **D19** | Hold breaking CRD schema cleanups (`Worker.status.phase: Failed` removal, `ClusterStore.status.lastProbedAt` removal, `spec.source.oci.reference` lowercase repo-path regex `#4`, and evaluating an optional namespaced `Store` CRD) for `v1beta1` (Block 14). | Keeps `kworkerd.io/v1alpha1` strictly additive across `v0.x` releases ([production-readiness.md §4](production-readiness.md#4-support--versioning-policy-v1alpha1)). | `api/`, [api-reference.md](api-reference.md), [production-readiness.md](production-readiness.md) |

---

## 2. Active Risks

| # | Risk | Mitigation | Target |
| :--- | :--- | :--- | :--- |
| **R5** *(carried)* | Upstream `--experimental` `workerd` cluster protocol or DO SQLite format changes between releases. | Digest-pinned `config/release/workerd-image.txt`, operator runtime channels (`12.5`), and real mixed-version rolling upgrade matrix (`14.2`). | 10.1, 12.5, 14.2 |
| **R7** *(carried)* | EKS Pod Identity and GKE Workload Identity have not yet been verified on live cloud clusters (including `automountServiceAccountToken: false` interaction with EKS Pod Identity mutating webhooks on `Purge` `Job`s). | Run live EKS/GKE test checklist and record findings in [production-readiness.md](production-readiness.md). | 10.2 |
| **R9** | Upstream `workerd` in `wrangler.json` mode blocks outbound `fetch()`/`connect()` to loopback and RFC 1918 destinations, preventing calls to in-cluster `ClusterIP` services or internal databases. | Prominent disclosure in `README.md` (`10.3`); track upstream `workerd` and wire opt-in private egress when available (`14.3`). | 10.3, 14.3 |
| **R10** | `MaxCompatibilityDate = "2026-12-31"` is hardcoded in `internal/stagercontract/contract.go`, coupling runtime upgrades to stager rebuilds and breaking Workers dated `2027-01-01+`. | Decouple `MaxCompatibilityDate` from stager binary (`12.2`) before year-end; gate `MinCompatibilityDate` on `secrets_store_secrets`. | 12.2 |
| **R11** | Steady-state 60s unconditional requeue (~18–25 direct API calls + 6–8 SSA patches per Worker) and `MaxConcurrentReconciles=1` degrade API-server performance and cause head-of-line blocking at 100+ Workers or slow buckets. | `PartialObjectMetadata` `RefCache`, owned-Secret watch, event-driven reconcile, cached diff before SSA, configurable concurrency, and 50–100 Worker scale test (`11.6`). | 11.6 |
| **R12** | Sequential 1-by-1 `Purge` hits its `4m30s`/`300s` deadline around ~5,000 objects (DO + R2 + bucket telemetry) and does not refresh GCS metadata tokens mid-run. | S3 `DeleteObjects` batching (1,000 keys/req), concurrent GCS worker pool with per-page token refresh, and configurable/resumable deadlines (`11.4`). | 11.4 |
| **R13** | Stager rejects cross-origin Bearer auth realms (GitLab Container Registry, Harbor, self-hosted), private registry CAs, `zstd` OCI layers, and unrelated `credsStore` entries in `.dockerconfigjson`. | Trusted realm policy/config, registry CA bundle support, `zstd` layer decoding, and resilient `.dockerconfigjson` parsing (`11.5`). | 11.5 |

---

## 3. Release Track Overview (Blocks 10–14)

| # | Block | Target Release | Delivers | Depends on |
| :---: | :--- | :---: | :--- | :--- |
| **10** | **`v0.1.0` Launch, External CI & Cloud Gates** | `v0.1.0` | Public remote CI, signed `v0.1.0` GHCR/Pages release, live GCS (`gs://`) & EKS/GKE WI verification (`R7`), immediate hygiene fixes | Block 9 (`7f1f0a6`) |
| **11** | **Day-2 Core Reliability, Scale & Real-Registry Compatibility (`P0`)** | `v0.2.0` | `workerd` crash/OOM visibility, atomic first-bind & fail-safe scale-to-zero, safe `r.project`, batched `Purge`, real-registry OCI stager, `PartialObjectMetadata` `RefCache` + steady-state API-server optimization + concurrency | 10 *(code work can start in parallel)* |
| **12** | **Kubernetes & `workerd` Day-2 Ergonomics (`P1`)** | `v0.3.0` | `EventRecorder`, `kworkerd_*` Prometheus metrics + `ServiceMonitor`, `wrangler.json` DX & `compatibility_date` decoupling, `StartupProbe` + OTel attributes + auto `stageResources`, `spec.runtime` scheduling/service fields, `--workerd-image` channels, HA active/standby manager | 11 |
| **13** | **Ecosystem Adoption, Node Caching & Cloud-Native Auth (`P2`)** | `v0.4.0` | Official Helm chart & zero-friction install UX, opt-in Kubelet OCI `ImageVolume` (`K8s 1.33+`) & ECR/GAR/ACR Workload Identity in `stager`, opt-in `ValidatingAdmissionPolicy` & `status.storeUID`, multi-registry `release-oci-bundle.yml` & CLI helper | 12 |
| **14** | **`v1beta1` API Stabilization & `v1.0.0` GA** | `v1.0.0` | `v1beta1` schema cleanup & conversion, multi-release upstream `workerd` mixed-version soak matrix, upstream private-egress integration (when available), 100-Worker soak benchmark & GA sign-off | 10–13 |

---

## 4. Detailed Plan

Sizes: **S** = 1–3 days, **M** = 3–7 days, **L** = 1–2 weeks.

### Block 10 — `v0.1.0` Launch, External CI & Cloud Gates

| Sub-block | Audit / Backlog Ref | Tasks | Acceptance | Size |
| :--- | :--- | :--- | :--- | :---: |
| **10.1** Public remote, CI & `v0.1.0` tag | `#3`, `#5`, `#23` | Configure Git remote; run GitHub Actions `ci.yml` (`race`, `coverage`, `gitleaks`, `trivy` HIGH/CRITICAL, `kind-e2e` on Docker Engine `ubuntu-24.04`); publish `v0.1.0` tag via `release.yml` (Cosign + SPDX SBOM + SLSA provenance + `install.yaml` + `SHA256SUMS.txt`) and `pages.yml` (`docs/site/`); pin `@main` → `v0.1.0` commit SHA in `README.md` and `release-oci-bundle.yml`; exercise real GHCR push via `release-oci-bundle.yml` | All CI jobs green on GitHub Actions; `cosign verify-blob` and `sha256sum -c` pass on published `v0.1.0` assets; Pages live with zero CSP console errors | S |
| **10.2** Real cloud verification (`gs://` & WI) | `#3`, `R7` | Run `TestE2EGCSRequiresCloudAccount` against a real Google Cloud Storage bucket (CAS probe + Worker + `Purge`); verify live **EKS Pod Identity** and **GKE Workload Identity** for both `workerd` pods and `Purge` `Job` (explicitly confirming `automountServiceAccountToken: false` + webhook interaction and `LoadAWSPodIdentity`/`LoadGCPMetadataToken`); record transcripts in [production-readiness.md](production-readiness.md) | Real `gs://` e2e passes; EKS Pod Identity & GKE WI signed off in `production-readiness.md` | M |
| **10.3** Immediate pre-release hygiene | `P1.6`, Audit §4.1 | Remove hardcoded personal Windows Podman path (`/c/Users/<user>/...`) from `hack/demo.sh:32`; add explicit RFC 1918 / loopback outbound `fetch()`/`connect()` caveat (Audit §4.1) to `README.md` and `docs/business-value.md` | Zero personal paths in tracked code/scripts/docs; RFC 1918 caveat documented prominently *(done in pre-publish prep)* | S |

### Block 11 — Day-2 Core Reliability, Scale & Real-Registry Compatibility (`v0.2.0`, All `P0`)

| Sub-block | Audit / Backlog Ref | Tasks | Acceptance | Size |
| :--- | :--- | :--- | :--- | :---: |
| **11.1** `workerd` container crash & OOM visibility | `P0.1` | Extend `classifyPodFailure` (`internal/controller/rollout.go`) to inspect `ContainerStatuses` (`workerd`) for `CrashLoopBackOff`, `OOMKilled` (`ExitCode 137`), and non-zero exit codes; map to typed `FleetAvailable=False` / `Ready=False` reasons (`WorkerdCrashLoop`, `ContainerOOMKilled`); update `docs/api-reference.md §7` and `TestVocabularyMatchesTheAPIReference` | Envtest + kind e2e: broken JS import or bad Workload Identity IAM surfaces `Degraded`/`WorkerdCrashLoop` within seconds (not after 600s `ProgressDeadlineExceeded`) | S |
| **11.2** Atomic first-bind & fail-safe scale-to-zero | `P0.2`, `#17`, `#20` | (a) Persist `status.storeName` and `status.bucketPrefix` via `WriteStatus` **before** creating `Deployment` or projections on first bind (`worker.go`); (b) when `spec.runtime.replicas == 0`, allow scaling an existing managed `Deployment` down to `0` ahead of `StoreReady=False`, `ClusterKeyMissing`, `RuntimeClassNotFound`, `InvalidResources`, and `InputsReady=False` while keeping the `Degraded` condition | Envtest: simulated status-write failure leaves zero child `Deployment` created; `kubectl scale worker --replicas=0` scales a `Degraded` Worker's `Deployment` to `0` across all failure states | S–M |
| **11.3** Safe projection ownership (`ForeignObject`) | `P0.6` | Run `Classify` before `applySecretProjection` and `applyConfigMapProjection` (`worker.go`); on foreign object collision, refuse mutation, emit `ForeignObject` without deleting foreign keys or attaching `OwnerReference` | Envtest: pre-existing unowned `Secret/<name>-store-creds` and `ConfigMap/<name>-store-ca` keep all their data keys untouched and `Worker` reports `ForeignObject` | S |
| **11.4** Batched & concurrent `Purge` | `P0.3` | Switch `PurgeS3` (`internal/objstore/s3.go`) to S3 `DeleteObjects` (batches of up to 1,000 keys, validating every key against `<bucket>/<ns>/<name>/` before adding to batch, with per-key error handling); parallelize `PurgeGCS` (`internal/objstore/gcs.go`) with a bounded worker pool (e.g. 16) and per-page metadata token refresh; expose configurable purge deadline flags / sane higher defaults | Unit + RustFS/fake-GCS benchmarks: purging 10,000 objects completes in `< 15s` with zero prefix escapes; expired GCS token mid-purge refreshes cleanly | M |
| **11.5** Real-registry OCI stager compatibility | `P0.4` | (a) Replace hardcoded `allowedBearerRealm` with a safe trusted-realm policy (known providers incl. GitLab `gitlab.com/jwt/auth`, Harbor/same-eTLD+1 HTTPS, plus operator allowlist flag); (b) add custom registry CA bundle support (operator flag / ConfigMap mounted into `stage`, separated from bucket `SSL_CERT_FILE`); (c) decode `application/vnd.oci.image.layer.v1.tar+zstd` with `countingStream` bomb protection; (d) ignore unrelated empty/helper `credsStore` entries in `.dockerconfigjson` when target registry auth is valid | Unit + Linux container tests: GitLab-style cross-origin Bearer realm, custom-CA HTTPS registry, `zstd` OCI layer, and multi-registry `.dockerconfigjson` with `credsStore` all stage cleanly while untrusted HTTP/IP realms stay rejected | M |
| **11.6** `PartialObjectMetadata` `RefCache`, steady-state QPS & concurrency | `P0.5`, `#12` | (a) Switch `RefCache` (`internal/controller/sources.go`) to `PartialObjectMetadata` for `Secret` and `ConfigMap` + `stripValues` + `NeedLeaderElection`; (b) add `GetControllerOf` mapping for owned `Secret`s (`-cluster-key`, `-store-creds`) in `refOrSourceToWorkers`; (c) remove unconditional 60s requeue on healthy `Ready=True` Workers; (d) diff against cached child state (or wire `ApplyChild`) before issuing SSA `PATCH`; (e) add `--worker-concurrency` / `--store-concurrency` flags (`MaxConcurrentReconciles`, default `4`–`8`) | Scale integration test (50–100 Workers + 1 stalled bucket): steady-state API-server `PATCH` rate drops to ~`0/min` on idle Workers; slow store probe does not block healthy Workers; zero Secret `.data` transferred over `RefCache` watch | M–L |

### Block 12 — Kubernetes & `workerd` Day-2 Ergonomics (`v0.3.0`, All `P1`)

| Sub-block | Audit / Backlog Ref | Tasks | Acceptance | Size |
| :--- | :--- | :--- | :--- | :---: |
| **12.1** Kubernetes `EventRecorder` & custom `kworkerd_*` metrics | `P1.1` | Wire `record.EventRecorder` into `WorkerReconciler` and `ClusterStoreReconciler` (bind, rollout, secret rotation, staging failure, workerd crash, cluster key missing, purge lifecycle, store probe failure — zero secret values in Event messages); export Prometheus metrics (`kworkerd_worker_info`, `kworkerd_worker_ready`, `kworkerd_worker_phase`, `kworkerd_clusterstore_bucket_reachable`, `kworkerd_store_probe_duration_seconds`, `kworkerd_purge_total`); add opt-in `config/monitoring/{service,servicemonitor}.yaml` and update `prometheusrule.yaml` | `kubectl describe worker/cstore` shows lifecycle Events; `/metrics` serves `kworkerd_*` series; updated `PrometheusRule` alerts fire cleanly without `kube-state-metrics` workarounds | M |
| **12.2** `wrangler.json` DX & `compatibility_date` decoupling | `P1.2`, `R10` | Verify against pinned `workerd` and expand `wrangler.json` top-level allowlist (`rules`, `limits`, `dev`, `placement`, `build`, `find_additional_modules`, `tsconfig`, `minify`); normalize trailing `/` on `assets.directory`; log offending **non-secret** top-level key / field name to stager `stderr`; gate `MinCompatibilityDate = 2024-04-03` strictly on presence of `secrets_store_secrets` and pass/decouple `MaxCompatibilityDate` from the stager binary | Real Hono/Astro/Agents `wrangler.jsonc` fixtures stage unmodified; invalid key prints key name in `kubectl logs -c stage` with zero secret leaks; `2027-01-01` date succeeds when supported by `--workerd-image` | S–M |
| **12.3** `StartupProbe`, auto `stageResources` & OTel resource attributes | `P1.3` | Add `StartupProbe` (`TCPSocket :8787`, e.g. `failureThreshold: 30, periodSeconds: 2` = 60s buffer) ahead of `LivenessProbe`; compute default `stageResources.limits.memory = max(256Mi, appDirSizeLimit + 64Mi)` when unset by user; inject `OTEL_SERVICE_NAME` (`<namespace>/<name>` or configurable) and `OTEL_RESOURCE_ATTRIBUTES` (`k8s.namespace.name`, `k8s.pod.name`, `k8s.deployment.name`) when `telemetry.mode != off` | Envtest + kind e2e: large `appDirSizeLimit: 256Mi` works without manual `stageResources`; slow-starting Wasm Worker survives >30s startup; two Workers named `api` in different namespaces emit distinct `OTEL_SERVICE_NAME` traces | S |
| **12.4** Production `Worker.spec.runtime` scheduling & networking fields | `P1.4` | Add additive `v1alpha1` fields: `podLabels`, `affinity`, optional `topologySpreadConstraints` override, `priorityClassName`, `service` (`annotations`, `trafficDistribution`, `sessionAffinity`), `pdb` (`maxUnavailable`/`minAvailable` override), `rollout.maxSurge`; add CEL rule rejecting `kworkerd.io/*` in `podAnnotations` (replacing silent drop) | API behavior table (`1.28.3` & `1.35.0`) + envtest verify every field and CEL rejection without breaking existing `v1alpha1` manifests | M |
| **12.5** Staged `--workerd-image` rollout channels | `P1.5`, `D16` | Add operator flag `--workerd-image-channels` (map of channel name → digest-pinned image, e.g. `stable`, `canary`) and additive `Worker.spec.runtime.channel` (defaults to `stable`); unknown channel sets `InputsReady=False/RuntimeChannelNotFound`; update [operations.md](operations.md) with canary-then-stable promotion runbook | Envtest + kind e2e: canary Workers roll to `workerd-v2` while `stable` Workers stay on `workerd-v1`; tenant cannot specify arbitrary image refs | M |
| **12.6** API polish, S3 `pathStyle`, HA manager & `cmd/manager` tests | `P1.6` | Align `ClusterStore.status.lastProbedAt` and `PhaseFailed` docstrings/docs until `v1beta1`; add optional `ClusterStore.spec.s3.pathStyle` for custom S3 endpoints; update `config/manager/deployment.yaml` to support active/standby multi-replica manager (`RollingUpdate` + leader-aware readiness); add unit tests for `cmd/manager` (raising `cmd/manager` coverage from `0.0%`) | `hack/test.sh` & `hack/coverage.sh` pass with `cmd/manager > 50%`; manager rolling update causes zero leader-election blackout beyond lease failover; custom path-style S3 store connects cleanly | S |

### Block 13 — Ecosystem Adoption, Node Caching & Cloud-Native Auth (`v0.4.0`, All `P2`)

| Sub-block | Audit / Backlog Ref | Tasks | Acceptance | Size |
| :--- | :--- | :--- | :--- | :---: |
| **13.1** Official Helm chart & zero-friction install UX | `P2.1` | Publish a Helm chart (`charts/kworkerd/`, packaged & signed in `release.yml`) templating `apiCidr` (IPv4 + IPv6/dual-stack), manager replicas, `--workerd-image-channels`, metrics `Service`/`ServiceMonitor`, and opt-in `ValidatingAdmissionPolicy`; separate manager `NetworkPolicy` or document zero-surprise default in `install.yaml` so `kubectl apply` does not silently fail on `192.0.2.0/24` | `helm template` + `helm install` + `helm upgrade` tested on `kind` + `Calico v3.33.1`; dual-stack/IPv6 `API_CIDR` accepted by `render-install.sh` | M |
| **13.2** Kubelet OCI `ImageVolume` (`K8s 1.33+`) & cloud-native registry auth | `P2.2`, `D17` | (a) Add opt-in Kubelet OCI `ImageVolume` staging mode on Kubernetes `1.33+` (kubelet pulls & node-caches `FROM scratch` OCI bundles via native `imagePullSecrets`/credential providers; stager only validates/overlays `wrangler.json` into `tmpfs /app`); (b) add ECR/GAR/ACR Workload Identity token exchange in `cmd/stager` for Kubernetes `< 1.33` and ORAS artifacts | Tested on `kind` `1.33+` (`ImageVolume` feature enabled): scale-up `2 -> 6` triggers zero repeated registry downloads; ORAS & `1.28–1.32` fallback unchanged | L |
| **13.3** Opt-in `ValidatingAdmissionPolicy` & `status.storeUID` pinning | `P2.3`, `#14`, `#15` | Ship tested `config/security/validatingadmissionpolicy.yaml` restricting manager `workers: patch` to metadata/finalizers (`#14`); persist `Worker.status.storeUID` on bind and verify UID continuity in `Purge` (`#15`) | Live `kind` test proves `ValidatingAdmissionPolicy` blocks controller spec patches while permitting finalizer patches; recreated same-bucket `ClusterStore` triggers safe UID mismatch guard | S |
| **13.4** Multi-registry `release-oci-bundle.yml` & DX tooling | `P2.4` | Generalize `.github/workflows/release-oci-bundle.yml` beyond `ghcr.io` (explicit allowlisted ECR/GAR/ACR/GitLab registry login modes with strict host/auth validation, optional `oras push`, multi-env PR pinning); optionally add a thin `kubectl kworkerd` plugin (`status`, `logs`, `debug-stage`, `purge-retry`) | `actionlint` clean; workflow tests cover GHCR + external registry templates without relaxing input-injection guards | S–M |

### Block 14 — `v1beta1` API Stabilization & `v1.0.0` GA

| Sub-block | Audit / Backlog Ref | Tasks | Acceptance | Size |
| :--- | :--- | :--- | :--- | :---: |
| **14.1** `v1beta1` CRD schema & conversion | `D19`, `#4`, Audit §4.3 | Introduce `kworkerd.io/v1beta1` (keeping `v1alpha1` served during deprecation window): remove unused `Worker.status.phase: Failed` and unwritten `ClusterStore.status.lastProbedAt`, tighten `spec.source.oci.reference` lowercase repository-path regex (`#4`), and finalize architectural decision on optional namespaced `Store` CRD | Conversion & API behavior table pass on `1.28.3` and latest supported Kubernetes version with zero data loss | M |
| **14.2** Multi-release `workerd` compatibility & HPA soak matrix | `#16`, `#21`, `R5` | Execute live rolling and stop-all upgrades between two distinct upstream `cloudflare/workerd` releases with active Durable Objects (SQLite), WebSockets, and `metrics-server`-driven HPA; execute published release-to-release manager upgrade tests (`v0.1.0 -> v0.2.0 -> ... -> v1.0.0`) | Compatibility matrix in `production-readiness.md` backed by live transcripts across >=2 distinct upstream `workerd` builds | M |
| **14.3** Upstream private egress integration (conditional on `workerd`) | `D18`, `R9`, Audit §4.1 | Track upstream `cloudflare/workerd` support for private/RFC 1918 outbound `fetch()`/`connect()` in `wrangler.json` mode; expose safe opt-in configuration paired with explicit `NetworkPolicy` egress rules when available | Verified against upstream `workerd` release supporting private egress (or recorded as upstream-blocked in GA release notes) | S–M |
| **14.4** `v1.0.0` GA sign-off | Audit §4.3 | 100-Worker soak & API-server QPS benchmark, full `govulncheck`/`gosec`/`trivy`/`gitleaks` pass, security re-audit of RBAC/VAP/stager, and documented `v1beta1`/`v1` deprecation and LTS policy | GA checklist signed off in [production-readiness.md](production-readiness.md) | M |

---

## 5. Milestones (`M7`–`M11`)

*(Prior Milestones `M0`–`M6` are recorded in [archive/roadmap-v0.1.0.md](archive/roadmap-v0.1.0.md#6-milestones).)*

| Milestone | Scope | Exit Signal |
| :--- | :--- | :--- |
| **M7** — `v0.1.0` Public Launch & Cloud Proof | Block 10 | Remote GitHub Actions CI + signed `v0.1.0` GHCR/Pages release live; real `gs://` GCS and EKS/GKE Workload Identity (`R7`) verified; personal path removed & RFC 1918 boundary disclosed |
| **M8** — `v0.2.0` Day-2 Core Reliability & Scale | Block 11 (`P0.1`–`P0.6`) | `workerd` crashes/OOM visible immediately; zero first-bind race & reliable scale-to-zero when `Degraded`; zero destructive `r.project` takeover; 10k-object `Purge` in `< 15s`; GitLab/Harbor/custom-CA/`zstd` OCI staging works; `PartialObjectMetadata` `RefCache` + ~`0/min` idle SSA patches + concurrent reconcile proven at 50–100 Workers |
| **M9** — `v0.3.0` Day-2 Ergonomics & Channels | Block 12 (`P1.1`–`P1.6`) | `kubectl describe` Events + `kworkerd_*` Prometheus metrics & `ServiceMonitor`; real Wrangler projects stage unmodified with clear non-secret `stderr` and decoupled `MaxCompatibilityDate`; `StartupProbe` + OTel namespace isolation + auto `stageResources`; `podLabels`/`affinity`/`priorityClassName`/`service`/`pdb`; staged `--workerd-image` channels; active/standby HA manager |
| **M10** — `v0.4.0` Ecosystem & Cloud-Native Auth | Block 13 (`P2.1`–`P2.4`) | Signed Helm chart & frictionless install; opt-in Kubelet OCI `ImageVolume` (`1.33+`) & ECR/GAR/ACR Workload Identity; opt-in `ValidatingAdmissionPolicy` + `storeUID`; multi-registry `release-oci-bundle.yml` |
| **M11** — `v1.0.0` / `v1beta1` GA | Block 14 | Clean `v1beta1` schema, verified multi-release `workerd` & manager upgrade matrix, 100-Worker soak benchmark, GA security sign-off |

---

## 6. Traceability Matrix (Audit & Backlog → Roadmap)

Every finding in [docs/audit-completeness.md](audit-completeness.md) and every open item in [docs/production-readiness.md](production-readiness.md) maps to a concrete owner:

| Source Item | Summary | Roadmap Sub-block |
| :--- | :--- | :---: |
| `P0.1` | `workerd` `CrashLoopBackOff` / `OOMKilled` detection | **11.1** |
| `P0.2` (`#17`, `#20`) | First-bind pin ordering + scale-to-zero in `Degraded` states | **11.2** |
| `P0.3` | Batched S3 `DeleteObjects` + concurrent GCS `Purge` + token refresh | **11.4** |
| `P0.4` | Cross-origin Bearer realms, custom registry CA, `zstd`, resilient `.dockerconfigjson` | **11.5** |
| `P0.5` (`#12`) | `PartialObjectMetadata` `RefCache` + owned-Secret watch + idle QPS + concurrency | **11.6** |
| `P0.6` | `Classify` guard in `r.project` (no destructive foreign takeover) | **11.3** |
| `P1.1` | Kubernetes `EventRecorder` + `kworkerd_*` metrics + `ServiceMonitor` | **12.1** |
| `P1.2` | `wrangler.json` allowlist, trailing `/`, non-secret `stderr`, `compatibility_date` decoupling | **12.2** |
| `P1.3` | `StartupProbe`, auto `stageResources`, `OTEL_SERVICE_NAME`/`OTEL_RESOURCE_ATTRIBUTES` | **12.3** |
| `P1.4` | `podLabels`, `affinity`, `priorityClassName`, `service`, `pdb`, `rollout.maxSurge`, CEL `kworkerd.io/*` | **12.4** |
| `P1.5` | Staged `--workerd-image` rollout channels (`stable`/`canary`) | **12.5** |
| `P1.6` | `hack/demo.sh:32` path cleanup; `lastProbedAt`/`PhaseFailed` alignment; S3 `pathStyle`; HA manager; `cmd/manager` tests | **10.3**, **12.6** |
| `P2.1` | Official Helm chart & zero-friction `install.yaml` / dual-stack `API_CIDR` | **13.1** |
| `P2.2` | Opt-in Kubelet OCI `ImageVolume` (`1.33+`) & ECR/GAR/ACR Workload Identity | **13.2** |
| `P2.3` (`#14`, `#15`) | Opt-in `ValidatingAdmissionPolicy` & `status.storeUID` pinning | **13.3** |
| `P2.4` | Multi-registry `release-oci-bundle.yml` & optional `kubectl kworkerd` helper | **13.4** |
| External (`#3`, `#5`, `#23`, `R7`) | Public remote CI, signed `v0.1.0` GHCR/Pages, real `gs://`, EKS/GKE Workload Identity | **10.1**, **10.2** |
| Audit §4.1 (`R9`) | Upstream `workerd` public-IP-only `fetch()`/`connect()` disclosure & tracking | **10.3**, **14.3** |
| Audit §4.3 (`#4`, `#16`, `#21`) | `v1beta1` schema cleanup, multi-release `workerd` & manager upgrade matrix, 100-Worker soak | **14.1**, **14.2**, **14.4** |
