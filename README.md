<img src="assets/icon.svg" width="64" height="64" alt="">

# kworkerd

> **Project Goal & 100% AI-Agent-Built Disclaimer**
>
> **Goal:** Run [`cloudflare/workerd`](https://github.com/cloudflare/workerd) clusters on Kubernetes naturally through slim Custom Resources (`ClusterStore` + `Worker`) — keeping bindings in native `wrangler.json`, keeping bucket credentials out of CI, separating immutable `FROM scratch` app bundles from centralized `workerd` runtime upgrades, and applying hardened defaults.
>
> **Authorship:** A human defined the goal, high-level direction, and quality bar, kept steering the agent threads, and learned along the way. From there, **every design and architectural decision, all code, tests, reviews, and documentation in this repository were written by AI agents.**
>
> **Current Completeness:** An independent completeness audit ([docs/audit-completeness.md](docs/audit-completeness.md)) rates `v0.1.0` at **~75–80% of the ideal** — strong core architecture, API design, and security engineering, with 6 specific day-2 gaps tracked for `v0.2.0` → `v1.0.0` in [docs/roadmap.md](docs/roadmap.md).

Kubernetes-native operator for running [`cloudflare/workerd`](https://github.com/cloudflare/workerd) clusters (Cloudflare Workers, Durable Objects, Facets, KV, D1, R2, Queues, Workflows, Cron Triggers, Secrets Store, Rate Limits, and Static Assets) as slim Custom Resources.

`kworkerd` pairs **two focused CRDs** (`ClusterStore` and `Worker`) with an object-storage bucket (Amazon S3, Cloudflare R2, Tigris, or Google Cloud Storage) to give platform teams GitOps delivery with **zero bucket credentials in CI**, immutable `FROM scratch` OCI bundle promotion separated from centralized `workerd` runtime upgrades, RAM-only env/secret overlays + native bare-`<NAME>` Secrets Store injection (zero secrets written to disk or the bucket), hardened `workerd` clusters (auto-generated `WORKERD_CLUSTER_KEY`, auto-`NetworkPolicy` for unencrypted `:7000`, auto-`PDB`, soft topology spread, optional `runtimeClassName`), and namespace-jailed bucket prefixes — while leaving all Worker bindings in native `wrangler.json` / `wrangler.jsonc`.

> **Note:** `kworkerd` runs always-on `workerd` clusters (default `2` replicas for HA and zero-downtime Durable Object handoff — not scale-to-zero serverless). In `wrangler.json` mode, upstream `workerd` restricts outbound `fetch()` / `connect()` to public IP addresses, blocking loopback and RFC 1918 targets (such as in-cluster `ClusterIP` services or private databases; tracked as `D18` / `R9` in [docs/roadmap.md](docs/roadmap.md)). For 1–10 Workers in a single team, Cloudflare's raw Kubernetes manifests in [`workerd.dev/docs/kubernetes/`](https://workerd.dev/docs/kubernetes/) are usually enough; `kworkerd` shines for multi-team GitOps platforms that want central `workerd` runtime patching, namespace-isolated bucket prefixes, and hardened security defaults.

## Business Value & Measured Speed

- **Interactive project landing page:** [docs/site/index.html](docs/site/index.html) (GitHub-Pages-ready, zero CDN, strict CSP)
- **Full business-value brief & methodology:** [docs/business-value.md](docs/business-value.md)
- **Measured on local `kindest/node:v1.32.2` + `Calico v3.33.1` (Step 9.3 Run 2, `05f7b89`):** operator install (`--server-side` unmodified `install.yaml` → Ready + HMAC key) **`3.05s`**, `ClusterStore` verified **`1.40s`**, 2-replica inline `Worker` deploy **`14.92s`**, inline rollout `v1 → v2` **`14.10s`**, pre-warmed OCI digest rollout `v1 → v2` **`15.23s`** *(single local node, pre-loaded images, in-cluster RustFS & `registry:2`; excludes CI build and remote registry pull).*

## Install (`install.yaml`, CRDs First)

```bash
# Render install.yaml with your cluster API-server IPv4 CIDR (no :dev leaks):
make install-yaml \
  MANAGER_IMAGE="ghcr.io/av-elier/kworkerd-manager@sha256:<MANAGER_DIGEST>" \
  STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:<STAGER_DIGEST>" \
  API_CIDR="<API_SERVER_IPV4_CIDR>" \
  OUTPUT_DIR=./dist

kubectl apply --server-side -f dist/install.yaml
kubectl -n kworkerd-controller rollout status deployment/kworkerd-controller --timeout=120s
```

See [docs/install.md](docs/install.md) for Cosign/SHA-256 release verification, overlays, opt-in Prometheus alerts, and GitOps `spec.runtime.replicas` field ownership.

## Quick Examples

### Production: Digest-Pinned Pre-Bundled OCI Artifact + Secrets Store & Env Overlay

```yaml
apiVersion: kworkerd.io/v1alpha1
kind: Worker
metadata:
  name: agents-app
spec:
  source:
    oci:
      reference: ghcr.io/acme/agents-app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
  env:
    vars:
      LOG_LEVEL: info
    secretsStoreRefs:
      - name: agents-app-secrets
  runtime:
    replicas: 3
```

#### CI: build, push, and pin the OCI digest

`spec.source.oci.reference` is always pinned by digest — the CRD rejects mutable tags. This repo ships the pipeline as a reusable workflow, so your app repo's CI is a single call (registry token + Git access only, never bucket credentials):

```yaml
# .github/workflows/release.yml — in YOUR app repo
on:
  push: { branches: [main] }
jobs:
  release:
    if: "!contains(github.event.head_commit.message, '[pin]')" # skip the workflow's own pin commit
    permissions: { contents: write, packages: write }
    # Pin to the published v0.1.0 release commit SHA once the public remote/tag exists.
    uses: av-elier/kworkerd/.github/workflows/release-oci-bundle.yml@main
    with:
      image: ghcr.io/acme/agents-app
      build: npm ci && npx esbuild src/index.ts --bundle --format=esm --outfile=dist/index.js && cp wrangler.json dist/
      manifest: deploy/worker.yaml
    secrets: inherit
```

```dockerfile
# Containerfile — in YOUR app repo root: slim content-only bundle, no workerd runtime
FROM scratch
COPY dist/ /
```

The reusable workflow ([.github/workflows/release-oci-bundle.yml](.github/workflows/release-oci-bundle.yml)) runs `build` into `dist/` (keep `"no_bundle": true` + `compatibility_date` in the copied `wrangler.json`), builds/pushes `image:<commit-sha>` from the `Containerfile`, exposes `digest` / `reference` outputs, and commits the `@sha256:...` pin into `manifest` for GitOps (Flux/Argo CD) to apply. For a complete copy-pasteable app-repo template (`src/index.ts`, `wrangler.json`, `Containerfile`, workflow, and `deploy/worker.yaml`), see [examples/oci-app/](examples/oci-app/); for private registries add `spec.source.oci.pullSecretRefs` ([examples/worker-oci-bundle.yaml](examples/worker-oci-bundle.yaml)).

### Dev / Glue: 12-Line Inline ESM JS Worker

Once a cluster default `ClusterStore` exists, small single-file JS Workers need no CI pipeline or `wrangler.json`:

```yaml
apiVersion: kworkerd.io/v1alpha1
kind: Worker
metadata:
  name: hello
spec:
  source:
    inline:
      code: |
        export default {
          fetch(req) {
            return new Response(`hello from kworkerd: ${new URL(req.url).pathname}\n`);
          },
        };
```

`kworkerd` roots each Worker at `<store.bucket>/<namespace>/<name>/` (`WORKERD_CLUSTER_BUCKET`), generates a per-Worker `WORKERD_CLUSTER_KEY` Secret, stages the pre-bundled Worker (`"no_bundle": true`) into a pod-local RAM-backed `/app` volume mounted read-only into the operator-managed `docker.io/cloudflare/workerd` container, protects unencrypted cluster RPC port `:7000` with a managed `NetworkPolicy`, and exposes ClusterIP `Service/<name>:80 -> :8787` for any Gateway API `HTTPRoute` or `Ingress`.

## Design Principles

- **Native `wrangler.json`, zero schema duplication**: Bindings (Durable Objects + migrations, KV, D1, R2, Queues, Workflows, Assets, Crons, Secrets Store, Rate Limits) stay in your app's `wrangler.json` / `wrangler.jsonc`.
- **Decoupled app bundles & centralized `workerd` upgrades**: CI pre-bundles once (`"no_bundle": true`) and pushes a slim `FROM scratch` OCI artifact pinned by `@sha256:...` digest — teams never rebuild `FROM cloudflare/workerd` for every V8/`workerd` security release, and the controller pod never pulls OCI images or executes tenant code.
- **Zero secrets in Git, OCI, node disk, or bucket**: `spec.env.secretsStoreRefs` wires Kubernetes Secrets directly to `workerd`'s native bare-`<NAME>` Secrets Store env vars; `spec.env.vars` / `configMapRefs` / `secretRefs` are merged into a RAM-backed `emptyDir` (`medium: Memory`) `/app` volume only.
- **Hardened by default**: Auto-generated per-Worker `WORKERD_CLUSTER_KEY`, managed `NetworkPolicy` isolating unencrypted `:7000` (with optional `:8787` ingress scoping), `restricted` Pod Security Standard (`UID/GID 65532`, `readOnlyRootFilesystem: true`, `automountServiceAccountToken: false`), managed `PDB` + soft topology spread, optional `runtimeClassName` (gVisor/Kata), and explicit `ClusterStore` trust boundaries (static Secret via `AWS_CREDENTIALS_FILE` vs per-namespace EKS Pod Identity / GKE Workload Identity).
- **Zero-friction Kubernetes composition**: Exposes ClusterIP `Service/<name>:80 -> :8787` and `/scale` so Gateway API, Ingress, HPA/KEDA, and GitOps (Flux/Argo CD) compose cleanly without a custom ingress stack or IDP framework.

## Repository Layout

| Path | Purpose |
| :--- | :--- |
| [api/kworkerd.io/v1alpha1/kworkerd.io_clusterstores.yaml](api/kworkerd.io/v1alpha1/kworkerd.io_clusterstores.yaml) | Cluster-scoped `ClusterStore` (`cstore`) CRD (`s3://`, `gs://`) with OpenAPI v3 + CEL validation |
| [api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml](api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml) | Slim namespaced `Worker` (`wk`) CRD (`source`, `storage`, `env`, `runtime`, `/scale`, `/status`) |
| [api/v1alpha1/](api/v1alpha1/) | Go types of the `v1alpha1` API; their markers generate the two CRDs and their deepcopy code (`make manifests`, `make generate`) |
| [cmd/manager/](cmd/manager/) | The controller manager: flags, `/healthz`, `/readyz`, `/metrics`, JSON logs, and the HMAC key (`internal/manager`, `internal/hmackey`) |
| [cmd/stager/](cmd/stager/) | The distroless bundle stager init container (`stage` and `purge` subcommands, `--contract=4`, inline `wrangler.jsonc` validation, `vars` overlay, digest-pinned OCI/ORAS staging, bounded S3/GCS prefix purge; `internal/stager`, `internal/stagercontract`, `internal/objstore`) |
| [config/manager/](config/manager/) | Kustomize base of the manager: the `kworkerd-system` and `kworkerd-controller` namespaces, the service account, the `Deployment`, and its `NetworkPolicy`; a release overlay pins the images by digest |
| [config/rbac/](config/rbac/) | The RBAC of the manager: `role.yaml` (generated from `internal/controller/rbac.go`: the `ClusterRole`, and the leader-election `Role` in `kworkerd-controller`; redundant `kworkerd-system` Role removed in Step 9.1 `#13`) and the bindings; `config/` composes both bases |
| [config/monitoring/](config/monitoring/) | Opt-in `PrometheusRule` (`config/monitoring/prometheusrule.yaml`) using real emitted controller-runtime, leader-election, and `kube-state-metrics` metrics |
| [docs/site/](docs/site/) | Zero-CDN, strict-CSP static landing page & 6 interactive HTML/SVG diagrams (`docs/site/diagrams/`) published by `.github/workflows/pages.yml` |
| [docs/design-system.md](docs/design-system.md) | `SPEC-KMD` engineering visual identity, WCAG 2.1 AA tokens, and static+step-by-step C4 diagram contract |
| [docs/business-value.md](docs/business-value.md) | Executive & platform pitch, architecture diagram, measured time-to-deploy table, and honest `v1alpha1` limits |
| [docs/install.md](docs/install.md) | CRDs-first `--server-side` installation, Cosign verification, overlays, metrics exposure, and GitOps ownership |
| [docs/operations.md](docs/operations.md) | Credential rotation, `kworkerd-hmac-key` loss (`#1`), `Purge`/retry, `workerd` upgrades (`#18`), and 5 alert runbooks |
| [docs/security.md](docs/security.md) | Threat model, `ClusterStore` trust boundary, RBAC risks, `ValidatingAdmissionPolicy`, PSS, and supply chain |
| [docs/production-readiness.md](docs/production-readiness.md) | Release sign-off checklist, `workerd` compatibility matrix, deferred (`9.5`), and pending external gates |
| [docs/audit-completeness.md](docs/audit-completeness.md) | Post-`v0.1.0` completeness, architecture & day-2 gap audit driving the `v0.2.0` → `v1.0.0` roadmap |
| [docs/walkthrough/](docs/walkthrough/) | Implementation walkthrough: the plan, review, and verification record of each `v0.1.0` roadmap step (Blocks 1–9) |
| [docs/architecture.md](docs/architecture.md) | Top-down system design over `cloudflare/workerd` clusters, OCI staging, graceful DO handoff, security & trust boundaries |
| [docs/api-reference.md](docs/api-reference.md) | Field contract, provider credentials, CEL rules, upstream `workerd` compatibility notes, and status conditions |
| [docs/roadmap.md](docs/roadmap.md) | Active post-`v0.1.0` roadmap (`v0.2.0` → `v1.0.0` / `v1beta1`, Blocks 10–14) built from the completeness audit |
| [docs/archive/roadmap-v0.1.0.md](docs/archive/roadmap-v0.1.0.md) | Archived `v0.1.0` implementation roadmap (completed Blocks 1–9 / Milestones M0–M6) |
| [examples/](examples/) | Copy-pasteable manifests (`ClusterStore`, inline JS hello-world, inline JS Durable Object + Secrets Store + Cron, production OCI bundle) plus a complete app-repo template in [examples/oci-app/](examples/oci-app/) (`src/index.ts`, `wrangler.json`, `Containerfile`, workflow, `deploy/worker.yaml`) |
| [.github/workflows/release-oci-bundle.yml](.github/workflows/release-oci-bundle.yml) | Reusable CI workflow (called from your app repo): build `dist/` → push `FROM scratch` OCI bundle → pin `@sha256:...` into the Worker manifest |
| [.github/workflows/release.yml](.github/workflows/release.yml) | Tag-only (`v*`) operator release workflow: multi-arch build/push, keyless Cosign signing, SPDX SBOMs, attested provenance, rendered `install.yaml`, signed `SHA256SUMS.txt` |
| [.github/workflows/pages.yml](.github/workflows/pages.yml) | GitHub Pages deployment workflow publishing `docs/site/` via uncompressed `artifact.tar` and SHA-pinned actions |

## Demo

One command runs the manager in an isolated k3d cluster, under its own service account and RBAC role, and exercises it on the repository examples. It needs `k3d`, `kubectl`, and Podman (or Docker via `PODMAN=docker`), and never touches `~/.kube/config` or the current context:

```bash
hack/demo.sh            # build images, create cluster, install, apply examples, show result
hack/demo.sh --show     # print the live result again
hack/demo.sh --cleanup  # delete only the demo cluster
```

The demo installs `config/crd` and `config/` with `examples/clusterstore-s3.yaml` (which intentionally ships an example `r2.cloudflarestorage.com` endpoint and no credentials Secret so no real keys enter Git) and the example inline `Worker`, then prints their live status (`Degraded`/`CredentialsInvalid` until real bucket credentials are supplied), the leader-election `Lease` and `kworkerd-hmac-key` `Secret` in `kworkerd-controller`, and the API-server RBAC rules granted to `kworkerd-controller`. For a full working S3-compatible run with live HTTP `200`, Durable Objects, OCI/ORAS staging, `NetworkPolicy` enforcement, and `Purge`, run `make e2e` (`hack/e2e.sh` on `kind` + `Calico v3.33.1` with RustFS).

## Project Stage

`kworkerd` is ready locally for **`v0.1.0` publication** along the archived `v0.1.0` roadmap ([docs/archive/roadmap-v0.1.0.md](docs/archive/roadmap-v0.1.0.md)): Blocks 1–8 and local Block 9 deliverables (`govulncheck` exit `0` on `go1.26.12` + `x/net@v0.65.0`, cross-arch `Containerfile`, RBAC cleanup `#13`, `hack/render-install.sh`, `config/monitoring/prometheusrule.yaml`, `.github/workflows/{release,pages}.yml`, `#22` pre-teardown e2e logs, live Step 9.3 `install.yaml` + benchmark + `kind` + `Calico v3.33.1` verification, full docs suite, and `docs/site/` landing page + interactive visualizations) are complete. Pushing a Git remote, executing remote GitHub Actions CI (`race`, `gitleaks`, `trivy`, `kind-e2e` on Docker Engine), publishing the first `v0.1.0` tag/GHCR images, pinning `@main` → `v0.1.0` SHA, testing real `gs://` GCS, and verifying EKS/GKE Workload Identity (R7) remain tracked as pending external setup in [docs/production-readiness.md](docs/production-readiness.md); post-`v0.1.0` day-2 maturity work (`v0.2.0` → `v1.0.0` / `v1beta1`, Blocks 10–14) is tracked in [docs/roadmap.md](docs/roadmap.md) based on [docs/audit-completeness.md](docs/audit-completeness.md).

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
