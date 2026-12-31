# Business Value & Platform Overview

`kworkerd` turns Kubernetes into a fast, secure, GitOps-native platform for running [`cloudflare/workerd`](https://github.com/cloudflare/workerd) clusters (Workers, Durable Objects, KV, D1, R2, Queues, Workflows, Cron Triggers, Secrets Store, Rate Limits, and Static Assets) with **two focused CRDs** (`ClusterStore` and `Worker`).

## Why Platform Teams Adopt `kworkerd`

| Dimension | Raw `workerd` Manifests (`FROM cloudflare/workerd`) | `kworkerd` (`v1alpha1`) |
| :--- | :--- | :--- |
| **App CI pipeline** | Every app repo rebuilds a full `workerd` runtime image on every V8/runtime CVE | CI builds a slim `FROM scratch` OCI bundle (`"no_bundle": true`) once via [`release-oci-bundle.yml`](../.github/workflows/release-oci-bundle.yml) |
| **Central `workerd` patching** | Coordinate PRs across dozens of app repositories | Update one digest-pinned `--workerd-image` flag on the controller; fleets roll with `maxSurge: 1, maxUnavailable: 0` |
| **CI secret exposure** | Teams risk copying bucket credentials into CI/CD | Zero bucket credentials in CI — registry push + Git commit only |
| **Secret handling** | Manual Secret mounting & env-var naming discipline | Native bare-`<NAME>` Secrets Store injection + RAM-only `emptyDir` (`medium: Memory`) `/app` overlays; zero secrets written to disk or the bucket |
| **Security defaults** | Hand-rolled per-app `NetworkPolicy`, `PDB`, `ClusterKey`, PSS | Auto-generated 32-byte `WORKERD_CLUSTER_KEY`, auto-`NetworkPolicy` isolating unencrypted `:7000`, auto-`PDB` (`replicas >= 2`), `restricted` PSS (`UID 65532`), optional `runtimeClassName` (gVisor/Kata) |
| **Bucket isolation & cleanup** | Manual prefix discipline and manual deletion | Namespace-jailed `<bucket>/<namespace>/<name>/` prefixes + opt-in paginated `Purge` `Job` with `foregroundDeletion` guard |
| **Ephemeral stateful previews** | Hand-rolled `HTTPRoute` + CronJob cleanup scripts | Opt-in `spec.route → status.url` + PR-agnostic `spec.lifecycle` TTL/expiry + `Purge` + fork-safe [`preview-worker.yml`](../.github/workflows/preview-worker.yml) (`v0.5.0-prep`) |
| **Developer ergonomics** | Copy-paste `Deployment`/`Service`/`Secret`/`NetworkPolicy`/`PDB` YAML | Unified `kworkerd` CLI (`init` / `check` / `deploy` / `status` / `tail`, zero Docker daemon), digest-pinned OCI `Worker`, or 12-line inline ESM JS `Worker` (`v0.5.0-prep`) |

## Architecture at a Glance

```mermaid
flowchart LR
  CI["App CI<br/>(no bucket creds)"] -->|"push FROM scratch OCI @sha256"| REG["OCI Registry<br/>(GHCR / ECR / GAR)"]
  CI -->|"pin digest in Git"| GIT["GitOps Repo<br/>(Flux / Argo CD)"]
  GIT -->|"ClusterStore + Worker CRs"| CTRL["kworkerd Controller<br/>(no tenant code, no OCI pull)"]
  CTRL -->|"hardened Deployment, Service,<br/>NetworkPolicy, PDB, ClusterKey"| POD["workerd Cluster Pods<br/>(initContainer stages /app tmpfs)"]
  REG -.->|"pull by @sha256 inside pod"| POD
  POD <-->|"CAS leases & DO state (v1/)"| S3["Object Storage<br/>(S3 / R2 / Tigris / GCS)"]
  GW["Gateway API / Ingress"] --> POD
```

## Measured Time-to-Deploy (Local `kind` + `Calico v3.33.1`)

Every timing below was measured on a live cluster in Block 9 Step 9.3 Run 2 (`05f7b89`, single local `kindest/node:v1.32.2` node, `Calico v3.33.1`, `containerd v2.0.2`, transcript: `e2e-9-3-run2/bench.log`):

| Action | Measured Time | Raw (ms) | What Was Measured |
| :--- | :---: | :---: | :--- |
| **Install operator** (`T_INSTALL`) | **`3.05s`** | `3047.7` | `kubectl apply --server-side -f install.yaml` (unmodified) → CRDs `Established`, `deploy/kworkerd-controller` `readyReplicas==1`, and `Secret/kworkerd-hmac-key` created (includes initial leader election + HMAC key generation; Run 1 sanity check: `3.54s`) |
| **Connect bucket** (`T_STORE`) | **`1.40s`** | `1398.6` | Apply `ClusterStore` (`s3://` RustFS) → `BucketReachable=True` & `Ready=True` (Run 1 sanity check: `0.68s`) |
| **Deploy inline Worker** (`T_INLINE_V1`) | **`14.92s`** | `14916.0` | Apply 2-replica inline `Worker` (`compatibility_date: 2026-12-17`) → `Ready=True`, `FleetAvailable=True`, HTTP `200` `bench-v1` |
| **Roll out inline update** (`T_INLINE_V2`) | **`14.10s`** | `14100.7` | Patch inline code `v1 -> v2` across 2 HA replicas → `observedGeneration >= generation`, `updatedReplicas==2`, `readyReplicas==2`, HTTP `200` `bench-v2` |
| **Roll out OCI digest bump** (`T_OCI_V2`) | **`15.23s`** | `15232.9` | Pre-warmed 2-replica `FROM scratch`-style OCI `Worker` (`no_bundle: true`, `main: index.js`, `compatibility_date: 2026-12-17`); patch digest `v1 -> v2` → `observedGeneration >= generation`, `updatedReplicas==2`, `readyReplicas==2`, HTTP `200` `oci-v2` |

### Methodology Disclosure

- Single local `kind` + `Calico v3.33.1` node with pre-loaded `workerd`/`stager` images and in-cluster RustFS & `registry:2`.
- Tested `workerd` pin: index `docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112` (`workerd 2026-12-23`, `v8 16.1.169.4` per `probe-9-1-multiarch.log`); containerd loaded its single-arch `linux/amd64` resolution `sha256:bcb5927140e86dccdc8e4d75567fb83488172ad12944adfd7c9f1ac44d776c77`.
- HTTP checks ran from a pre-started `busybox` pod (`bench-probe`, `kubectl exec`) on a `0.5s` poll loop to avoid Job-scheduling overhead.
- Timings **exclude** external CI build time and remote registry image pulls; real cloud clusters will add network/registry pull latency.

## When NOT to Use `kworkerd` (`v1alpha1` Honesty)

- **1–10 Workers in a single team:** Cloudflare's raw Kubernetes manifests in [`workerd.dev/docs/kubernetes/`](https://workerd.dev/docs/kubernetes/) are simpler and carry zero operator overhead.
- **Scale-to-zero serverless:** `kworkerd` runs always-on `workerd` clusters (`replicas: 2` default for HA and zero-downtime Durable Object handoff), not cold-start HTTP proxies.
- **Outbound `fetch()` / `connect()` to private in-cluster services:** In `wrangler.json` mode, upstream `workerd` allows outbound `fetch()` / `connect()` only to public IP addresses, blocking loopback and RFC 1918 targets (e.g., `ClusterIP` services or private databases). Tracked as `D18` / `R9` in [roadmap.md](roadmap.md).
- **Multi-tenant untrusted code without sandboxing:** Upstream `workerd` is a single trust domain per cluster. Pair untrusted tenants with `spec.runtime.runtimeClassName` (gVisor/Kata) and separate `ClusterStore`s or Workload Identity.
- **Current release status:** Published **`v0.4.0`** (`8efcbce`) has green GitHub Actions CI `11/11` (`52952777739`, `kind-e2e-core` `42m15s` & `kind-e2e-helm` `5m24s`) and signed multi-arch GHCR images + Cosign-signed OCI Helm chart (`52958826697`, `oci://ghcr.io/av-elier/charts/kworkerd:0.4.0`), delivering dual-resource `ValidatingAdmissionPolicy` + `Binding` & fail-closed `Worker.status.storeUID` purge pinning (`#14`, `#15`), blast-radius-bounded Fleet Rollout Gate (25 flags, 8 metrics, 8 alerts), offline `kworkerd-stager check`, isolated 3-job multi-registry `release-oci-bundle.yml`, lean `examples/migrations/`, and the `ImageVolume` (`1.33+`) spike (see [CHANGELOG.md](../CHANGELOG.md)). **Merged on `main` (Blocks `14A` + `14B` / `v0.5.0-prep`):** adds optional `spec.route → status.url`, PR-agnostic `spec.lifecycle` TTL/expiry + `Purge` (31 flags, 10 metrics), fork-safe reusable `preview-worker.yml`, and the unified `wrangler`-style `kworkerd` CLI (`init`/`check`/`deploy`/`status`/`tail`). Live caller-repo `release-oci-bundle.yml` & `preview-worker.yml`, real `gs://` GCS tests, and EKS/GKE Workload Identity (`R7`) remain pending external cloud verification (see [production-readiness.md](production-readiness.md)).

## Related Docs

- Interactive overview & quickstart: [GitHub Pages Landing Page](site/index.html)
- Installation & supply-chain verification: [install.md](install.md)
- Operations, failover & runbooks: [operations.md](operations.md)
- Threat model & RBAC boundaries: [security.md](security.md)
- Release checklist & `workerd` matrix: [production-readiness.md](production-readiness.md)
- Deep architecture & API contract: [architecture.md](architecture.md), [api-reference.md](api-reference.md)
