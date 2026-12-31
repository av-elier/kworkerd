# Spike `13.5`: Kubelet OCI `ImageVolume` (`K8s 1.33+`) Go/No-Go Analysis

> **Status:** Complete (non-blocking `v0.4.0` design note — **zero** production code, CRD changes, or `ContractVersion` bumps in `v0.4.0`).
> **Baseline:** `kworkerd v0.3.0` (`b022f81`), `k8s.io/api v0.37.0`, local `kind v0.27.0` / CI `kindest/node:v1.32.2`.
> **Decision (`v0.4.0`):** **DEFER code to `v0.5.0`** (re-evaluate once `kind` CI moves to `v1.35.0+` and live `R7` EKS/GKE Workload Identity verification completes).

---

## 1. Upstream Feature Lifecycle (KEP-4639)

Verified against Kubernetes upstream documentation (KEP-4639):

| Kubernetes Version | `ImageVolume` Status | Default Gate | `subPath` / `subPathExpr` | `kworkerd` Relevance |
| :--- | :--- | :---: | :---: | :--- |
| `1.28–1.30` | Absent | — | — | Unsupported (`kworkerd` floor is `1.28`) |
| `1.31–1.32` | Alpha | `false` | Absent | Current `kind-calico.yaml` (`v1.32.2`) cannot run beta `ImageVolume` |
| `1.33–1.34` | Beta | `false` | Added (RO) | Requires explicit `--feature-gates=ImageVolume=true` on apiserver + kubelet |
| `1.35` | Beta | **`true`** | Added (RO) | First version where `ImageVolume` works out-of-the-box (`envtest 1.35.0` exists) |
| `1.36+` | Stable (GA) | `true` | Added (RO) | Target baseline for unconditional adoption |

`k8s.io/api v0.37.0` already exposes `corev1.VolumeSource.Image` (`ImageVolumeSource{Reference, PullPolicy}`).

## 2. Local & CI `kind` Tooling Requirement

| Environment | Current Version | Required for `ImageVolume` Probe |
| :--- | :--- | :--- |
| `hack/e2e/kind-calico.yaml` | `kindest/node:v1.32.2` | `kindest/node:v1.35.0` (note: drops cgroup v1 — requires cgroup v2 host) |
| Local WSL `kind` | `v0.27.0` | `kind v0.28+` for `v1.33+`, **`kind v0.31.0+`** for default `v1.35.0` node image |
| `ci.yml` `kubectl` | `v1.32.2` | Align with target `kindest/node` minor |

No live `ImageVolume` cluster test was executed during `v0.4.0` because local WSL and CI pin `kind v0.27.0` / `v1.32.2` and `v0.4.0` must stay green on Kubernetes `1.28–1.35` without forcing a `kind` toolchain jump mid-release.

## 3. Core Architectural Evaluation for `kworkerd`

### 3.1 `FROM scratch` OCI Bundles vs. ORAS Artifacts
- **Standard `FROM scratch` OCI images** (built by `Containerfile` / `release-oci-bundle.yml` `push_mode: docker`): standard OCI image layers; mounted read-only by kubelet/containerd with node-level layer caching and native node credential providers (ECR/GAR/ACR) — eliminating repeated registry pulls on scale-out (`2 -> 20`) and removing static 12-hour pull-secret rotation CronJobs.
- **ORAS non-image artifacts** (`oras push` with custom media types such as `application/vnd.kworkerd.bundle.v1+tar+gzip`): kubelet `ImageVolume` expects standard OCI image/artifact layouts supported by the node's container runtime (`containerd`/`CRI-O`). `cmd/stager` **must remain** the baseline path for ORAS custom media types and for Kubernetes `< 1.33` (`D17`).

### 3.2 Staging `/image` → RAM-Backed `/app` (Copy vs. Symlinks)
Because `kworkerd` **always** rewrites `wrangler.json` (injecting `name`, normalizing `assets.directory`, applying `spec.env` / `secretRefs` overlays into RAM-backed `/app` so `0 B` of secrets hit disk or bucket):
- **Option A — Bounded copy into `tmpfs /app` (Recommended if shipped in `v0.5.0`):** `stage` mounts the `ImageVolume` read-only at `/image`, opens it through `openNonSymlinkDirRoot` (zero symlink following, preserves `appDirSizeLimit` enforcement, rejects symlinks/path traversal identically to `StageOCI`), copies bundle files into `tmpfs /app`, and overlays `wrangler.json`.
  - *Trade-off:* eliminates **network** pulls (`429`, NAT egress, pull-secret rotation) and OCI layer decompression in `stage` (`zstd` `32 MiB` window headroom unnecessary), while keeping `tmpfs` memory equal to today's bundle size (typical JS/Wasm bundles are small). Zero regression to `openNonSymlinkDirRoot` or RAM-only secret isolation.
- **Option B — Symlinks from `/app` to read-only `/image` (Rejected):** weakens `openNonSymlinkDirRoot` guarantees and risks breaking `workerd` module/`assets` path rules or exposing unvalidated files if a bundle contains unexpected paths/symlinks.

### 3.3 Pod `serviceAccountName` Blast Radius (`13.2b` Comparison)
- In Kubernetes, `serviceAccountName` is **pod-scoped** (`stage` and `workerd` share one SA).
- **In-stager cloud WI (`13.2b`)** therefore forces one IAM identity to hold *both* bucket data access (S3/GCS) and registry pull access (ECR/GAR/ACR), expanding blast radius if either container or registry redirect handling is compromised, and requires pulling or implementing cloud token exchange inside `cmd/stager`.
- **Kubelet `ImageVolume` (`13.2a`)** delegates registry authentication to **node-level kubelet credential providers** — keeping `stage` network-less (`--network=none`-equivalent when no pull is needed) and cleanly separating **node registry identity** from **pod bucket identity**!

### 3.4 `gVisor` / `Kata Containers` Compatibility *(Literature / Upstream-Tracker Check Only)*
> **Not empirically verified.** Neither `gVisor` (`runsc`) nor `Kata Containers` (`/dev/kvm`) is runnable inside nested WSL/Docker `kind` or GitHub-hosted `ubuntu-latest` CI.

From upstream architecture/tracker documentation:
- **`gVisor` (`runsc`):** read-only `ImageVolume` mounts align with `Gofer` 9P semantics in principle, but idmapped lower layers / newer `containerd` snapshotter optimizations require matching `containerd` + `runsc` versions; test on a real `gVisor`-enabled cluster (e.g., GKE Sandbox) before claiming support.
- **`Kata Containers`:** host-side runtime must pass the unpacked read-only image volume into the guest MicroVM (`virtio-fs`/9P/block); compatibility depends on VMM backend (`QEMU`/`Cloud Hypervisor` generally more flexible than `Firecracker`).

## 4. `v0.5.0` Go/No-Go Entry Checklist

**Verdict: Conditional GO for `v0.5.0` (`13.2a` Option A only; keep `13.2b` deferred unless `< 1.33` / ORAS demand justifies pod-SA IAM merging).**

Entry prerequisites before coding `13.2a`:
1. Upgrade CI/local `kind` to `v0.31.0+` and run a `kindest/node:v1.35.0` job (verify cgroup v2 on GitHub `ubuntu-24.04` runners and WSL `FedoraLinux-43`).
2. Verify live scale-up `2 -> 6` produces `0` repeated registry pulls and benchmark `/image -> /app` copy latency at `1 MiB`, `16 MiB`, and `128 MiB` bundles.
3. Verify `oras` custom media-type artifact behavior on `containerd` (document exact fallback to `cmd/stager` if rejected).
4. Verify live `R7` (EKS Pod Identity & GKE WI) first so any `< 1.33` `13.2b` decision rests on verified IAM/webhook behavior.
5. Verify `gVisor` / `Kata` empirically on a real node (or explicitly mark `ImageVolume` unsupported with `runtimeClassName` until tested).
