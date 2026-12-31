<img src="assets/icon.svg" width="64" height="64" alt="">

# kworkerd

> **Project Goal & 100% AI-Agent-Built Disclaimer**
>
> **Goal:** Run [`cloudflare/workerd`](https://github.com/cloudflare/workerd) clusters on Kubernetes naturally through slim Custom Resources (`ClusterStore` + `Worker`) — keeping bindings in native `wrangler.json`, keeping bucket credentials out of CI, separating immutable `FROM scratch` app bundles from centralized `workerd` runtime upgrades, and applying hardened defaults.
>
> **Authorship:** A human defined the goal, high-level direction, and quality bar, kept steering the agent threads, and learned along the way. From there, **every design and architectural decision, all code, tests, reviews, and documentation in this repository were written by AI agents.**
>
> **Current Completeness:** An independent post-`v0.1.0` completeness audit ([docs/audit-completeness.md](docs/audit-completeness.md)) rated `v0.1.0` at **~75–80% of the ideal** and identified 6 `P0` day-2 gaps — all 6 shipped in **`v0.2.0`** (Block 11), Block 12 (**`v0.3.0`**, `b022f81`) added Events, metrics, `StartupProbe`, channels, HA manager & guides, and Block 13 (**`v0.4.0`**, published `8efcbce`: signed OCI Helm chart, dual-resource VAP + `status.storeUID`, Fleet Rollout Gate, offline `kworkerd-stager check`, isolated 3-job multi-registry `release-oci-bundle.yml`) is now live on GHCR (see [CHANGELOG.md](CHANGELOG.md)), with `v1.0.0` / `v1beta1` tracked in [docs/roadmap.md](docs/roadmap.md).

Kubernetes-native operator for running [`cloudflare/workerd`](https://github.com/cloudflare/workerd) clusters (Cloudflare Workers, Durable Objects, Facets, KV, D1, R2, Queues, Workflows, Cron Triggers, Secrets Store, Rate Limits, and Static Assets) as slim Custom Resources.

`kworkerd` pairs **two focused CRDs** (`ClusterStore` and `Worker`) with an object-storage bucket (Amazon S3, Cloudflare R2, Tigris, or Google Cloud Storage) to give platform teams GitOps delivery with **zero bucket credentials in CI**, immutable `FROM scratch` OCI bundle promotion separated from centralized `workerd` runtime upgrades, RAM-only env/secret overlays + native bare-`<NAME>` Secrets Store injection (zero secrets written to disk or the bucket), hardened `workerd` clusters (auto-generated `WORKERD_CLUSTER_KEY`, auto-`NetworkPolicy` for unencrypted `:7000`, auto-`PDB`, soft topology spread, optional `runtimeClassName`), and namespace-jailed bucket prefixes — while leaving all Worker bindings in native `wrangler.json` / `wrangler.jsonc`.

> **Note:** `kworkerd` runs always-on `workerd` clusters (default `2` replicas for HA and zero-downtime Durable Object handoff — not scale-to-zero serverless). In `wrangler.json` mode, upstream `workerd` restricts outbound `fetch()` / `connect()` to public IP addresses, blocking loopback and RFC 1918 targets (such as in-cluster `ClusterIP` services or private databases; tracked as `D18` / `R9` in [docs/roadmap.md](docs/roadmap.md)). For 1–10 Workers in a single team, Cloudflare's raw Kubernetes manifests in [`workerd.dev/docs/kubernetes/`](https://workerd.dev/docs/kubernetes/) are usually enough; `kworkerd` shines for multi-team GitOps platforms that want central `workerd` runtime patching, namespace-isolated bucket prefixes, and hardened security defaults.

## Business Value & Measured Speed

- **Interactive project landing page:** [docs/site/index.html](docs/site/index.html) (GitHub-Pages-ready, zero CDN, strict CSP)
- **Full business-value brief & methodology:** [docs/business-value.md](docs/business-value.md)
- **Measured on local `kindest/node:v1.32.2` + `Calico v3.33.1` (Step 9.3 Run 2, `05f7b89`):** operator install (`--server-side` unmodified `install.yaml` → Ready + HMAC key) **`3.05s`**, `ClusterStore` verified **`1.40s`**, 2-replica inline `Worker` deploy **`14.92s`**, inline rollout `v1 → v2` **`14.10s`**, pre-warmed OCI digest rollout `v1 → v2` **`15.23s`** *(single local node, pre-loaded images, in-cluster RustFS & `registry:2`; excludes CI build and remote registry pull).*

## Install (`install.yaml`, CRDs First)

```bash
# Render install.yaml (published v0.4.0 digests). The default install.yaml OMITS
# the manager NetworkPolicy; pass API_CIDR (dual-stack IPv4/IPv6, 1-4 CIDRs, no :dev
# leaks) to render the opt-in config/networkpolicy/ API-server egress lockdown:
make install-yaml \
  MANAGER_IMAGE="ghcr.io/av-elier/kworkerd-manager@sha256:18e1c6121f4d12a4f11cd4d85a571eabd8216c4bb1e70ce232cb83cb749095df" \
  STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:634f73d85537efffbb9d64feb73d77ab271ba26f6c37f29fba295745a9465d07" \
  API_CIDR="<API_SERVER_CIDR>[,<CIDR>...]" \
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
    uses: av-elier/kworkerd/.github/workflows/release-oci-bundle.yml@8efcbcecff199c80741dd3af5d7a4496ab16e07e # v0.4.0
    with:
      image: ghcr.io/acme/agents-app
      build: npm ci && npx esbuild src/index.ts --bundle --format=esm --outfile=dist/index.js && cp wrangler.json dist/
      manifest: deploy/worker.yaml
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
| [api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml](api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml) | Slim namespaced `Worker` (`wk`) CRD (`source`, `storage`, `env`, `runtime`, optional `route`, `lifecycle`, `/scale`, `/status`) |
| [api/v1alpha1/](api/v1alpha1/) | Go types of the `v1alpha1` API; their markers generate the two CRDs and their deepcopy code (`make manifests`, `make generate`) |
| [cmd/kworkerd/](cmd/kworkerd/) | Unified `wrangler`-style developer-loop CLI (`init`, `check`, `deploy`, `status`, `tail`; `CGO_ENABLED=0`, also runnable as `kubectl-kworkerd`, `v0.5.0` track; `internal/cli`) |
| [cmd/manager/](cmd/manager/) | The controller manager: flags, `/healthz`, `/readyz`, `/metrics`, JSON logs, and the HMAC key (`internal/manager`, `internal/hmackey`) |
| [charts/kworkerd/](charts/kworkerd/) | Official OCI Helm chart (all 31 manager flags — 25 in `v0.4.0`, +6 route flags in `v0.5.0-prep`, closed `values.schema.json`, `values-ha.yaml` / `values-small-cluster.yaml`, templated CRDs with `crds.keep: true`, parity-tested on Helm `v3.19.0`; `release.yml` publishes & Cosign-signs `oci://ghcr.io/<owner>/charts/kworkerd` starting with `v0.4.0`) |
| [cmd/stager/](cmd/stager/) | The distroless bundle stager init container (`stage`, `purge`, and offline `check` subcommands, `--contract=6`, inline `wrangler.jsonc` validation, `vars` overlay, digest-pinned OCI/ORAS staging incl. `zstd`/custom CA/allowlisted Bearer realms, batched S3/concurrent GCS prefix purge with `--s3-addressing-style`; `internal/stager`, `internal/stagercontract`, `internal/objstore`) |
| [config/manager/](config/manager/) | Kustomize base of the manager: the `kworkerd-system` and `kworkerd-controller` namespaces, the service account, the HA `Deployment` (`replicas: 2`, `RollingUpdate`) and its `PDB`; a release overlay pins the images by digest (the manager `NetworkPolicy` lives in opt-in `config/networkpolicy/`) |
| [config/networkpolicy/](config/networkpolicy/) | Opt-in manager `NetworkPolicy`, kept out of the default `install.yaml` because its API-server egress block is a cluster-specific CIDR; rendered by `hack/render-install.sh --api-cidr` (dual-stack IPv4/IPv6, 1–4 CIDRs) |
| [config/rbac/](config/rbac/) | The RBAC of the manager: `role.yaml` (generated from `internal/controller/rbac.go`: the `ClusterRole`, and the leader-election `Role` in `kworkerd-controller`; redundant `kworkerd-system` Role removed in Step 9.1 `#13`) and the bindings; `config/` composes both bases |
| [config/security/](config/security/) | Opt-in `ValidatingAdmissionPolicy` + `ValidatingAdmissionPolicyBinding` manifests (`validatingadmissionpolicy.yaml` protecting `workers` + `clusterstores` main resources from accidental controller-SA mutations plus `kworkerd-controller-lifecycle-delete`, `tenant-annotations-policy.yaml` gating `skip-purge-on-delete`/`rollout-paused`/`pin-store-uid`, and `tenant-lifecycle-policy.yaml` requiring `spec.lifecycle` in ephemeral namespaces) |
| [config/monitoring/](config/monitoring/) | Opt-in metrics exposure (`service.yaml`, `servicemonitor.yaml`, `metrics-overlay.yaml`) and `PrometheusRule` (`prometheusrule.yaml`) with 8 alerts over the custom `kworkerd_*` metrics (8 in `v0.4.0`, 10 in `v0.5.0-prep`) plus controller-runtime, leader-election, and `kube-state-metrics` series |
| [docs/site/](docs/site/) | Zero-CDN, strict-CSP static landing page & 6 interactive HTML/SVG diagrams (`docs/site/diagrams/`) published by `.github/workflows/pages.yml` |
| [docs/design-system.md](docs/design-system.md) | `SPEC-KMD` engineering visual identity, WCAG 2.1 AA tokens, and static+step-by-step C4 diagram contract |
| [docs/business-value.md](docs/business-value.md) | Executive & platform pitch, architecture diagram, measured time-to-deploy table, and honest `v1alpha1` limits |
| [docs/install.md](docs/install.md) | CRDs-first `--server-side` installation, Cosign verification, overlays, metrics exposure, and GitOps ownership |
| [docs/migration.md](docs/migration.md) | Cloudflare Workers → `kworkerd` migration guide: `wrangler.toml` → `wrangler.json`, feature mapping, `<prefix>/v1/` backup/restore, and the OTel `service.name` note |
| [docs/homelab.md](docs/homelab.md) | Small-cluster / homelab deployment guide (k3s/k3d/kind, self-hosted S3, `replicas: 1` trade-offs) pairing with [examples/homelab/](examples/homelab/) |
| [docs/r9-private-egress-spike.md](docs/r9-private-egress-spike.md) | Early upstream `R9` / `services` private-egress research & workaround design note (feeds roadmap `14.3`) |
| [docs/operations.md](docs/operations.md) | Credential rotation, `kworkerd-hmac-key` loss (`#1`), `Purge`/retry, `workerd` upgrades (`#18`), channel promotion, fleet rollout gate, and 8 alert runbooks |
| [docs/security.md](docs/security.md) | Threat model, `ClusterStore` trust boundary, RBAC risks, `ValidatingAdmissionPolicy`, PSS, and supply chain |
| [docs/production-readiness.md](docs/production-readiness.md) | Release sign-off checklist, `workerd` compatibility matrix, deferred (`9.5`), and pending external gates |
| [docs/audit-completeness.md](docs/audit-completeness.md) | Post-`v0.1.0` completeness, architecture & day-2 gap audit driving the `v0.2.0` → `v1.0.0` roadmap |
| [docs/walkthrough/](docs/walkthrough/) | Implementation walkthrough: the plan, review, and verification record of each `v0.1.0` roadmap step (Blocks 1–9) |
| [docs/architecture.md](docs/architecture.md) | Top-down system design over `cloudflare/workerd` clusters, OCI staging, graceful DO handoff, security & trust boundaries |
| [docs/api-reference.md](docs/api-reference.md) | Field contract, provider credentials, CEL rules, upstream `workerd` compatibility notes, and status conditions |
| [docs/roadmap.md](docs/roadmap.md) | Active post-`v0.1.0` roadmap (`v0.2.0` → `v1.0.0` / `v1beta1`, Blocks 10–15) built from the completeness audit |
| [docs/archive/roadmap-v0.1.0.md](docs/archive/roadmap-v0.1.0.md) | Archived `v0.1.0` implementation roadmap (completed Blocks 1–9 / Milestones M0–M6) |
| [examples/](examples/) | Copy-pasteable manifests (`ClusterStore`, inline JS hello-world, inline JS Durable Object + Secrets Store + Cron, production OCI bundle), small-cluster kit in [examples/homelab/](examples/homelab/), ephemeral PR-preview kit in [examples/pr-previews/](examples/pr-previews/README.md), offline-validated migration fixtures in [examples/migrations/](examples/migrations/) (`hono-do-cron`, `astro-assets`, OTel `k8sattributes`), and app-repo template in [examples/oci-app/](examples/oci-app/) |
| [.github/workflows/preview-worker.yml](.github/workflows/preview-worker.yml) | Fork-safe reusable PR-preview workflow (`pull_request` only — zero `pull_request_target`, zero bucket credentials, `cancel-in-progress: false`, SHA-pinned actions) pairing with `spec.route` + `spec.lifecycle` + `deletionPolicy: Purge` (`v0.5.0-prep`) |
| [.github/workflows/release-oci-bundle.yml](.github/workflows/release-oci-bundle.yml) | Isolated 3-job reusable CI workflow (`build` zero-secrets → per-auth `push-*` [`ghcr`/`aws-ecr-oidc`/`gcp-gar-wif`/`basic`, `docker`/`oras`] → least-privilege `pin-commit`/`pin-pr`) |
| [.github/workflows/release.yml](.github/workflows/release.yml) | Tag-only (`v*`) operator release workflow: multi-arch build/push, keyless Cosign signing (images + OCI Helm chart), SPDX SBOMs, attested provenance, rendered `install.yaml`, packaged `.tgz` chart, signed `SHA256SUMS.txt` |
| [.github/workflows/pages.yml](.github/workflows/pages.yml) | GitHub Pages deployment workflow publishing `docs/site/` via uncompressed `artifact.tar` and SHA-pinned actions |

## Developer CLI (`kworkerd`, `v0.5.0` track)

Build the unified `wrangler`-style CLI locally (`CGO_ENABLED=0`, also works as a `kubectl kworkerd` plugin when symlinked/renamed to `kubectl-kworkerd`):

```bash
make cli                                  # -> bin/kworkerd[.exe] (or make cli-dist for 6 targets)
kworkerd init --containerfile --workflow  # scaffold deploy/worker.yaml + optional CI/Containerfile
kworkerd check --env staging --strict     # validate wrangler.toml/.json/.jsonc against stager rules
kworkerd deploy --env staging --registry ghcr.io/acme/app --manifest deploy/worker.yaml --diff
kworkerd deploy --inline --apply --wait --port-forward -n dev
kworkerd status app -n staging            # shows status.url automatically when present
kworkerd tail app -n staging --json       # multiplexed workerd logs, stage logs, Events & status
```

`kworkerd deploy` builds deterministic `FROM scratch` OCI images purely in Go (zero local Docker daemon), reuses `internal/stager`'s registry auth/Bearer realm/CA guards, excludes local secret files (`.env*`, `.dev.vars*`, `.npmrc`, `.netrc`, `.ssh/`, `.aws/`, keys/certs), pins `spec.source.oci.reference` byte-surgically (preserving comments and blank lines), and applies via Server-Side Apply (`fieldManager=kworkerd-cli`, no forced ownership, `/scale` for replica changes).

## Demo

One command runs the manager in an isolated k3d cluster, under its own service account and RBAC role, and exercises it on the repository examples. It needs `k3d`, `kubectl`, and Podman (or Docker via `PODMAN=docker`), and never touches `~/.kube/config` or the current context:

```bash
hack/demo.sh            # build images, create cluster, install, apply examples, show result
hack/demo.sh --show     # print the live result again
hack/demo.sh --cleanup  # delete only the demo cluster
```

The demo installs `config/crd` and `config/` with `examples/clusterstore-s3.yaml` (which intentionally ships an example `r2.cloudflarestorage.com` endpoint and no credentials Secret so no real keys enter Git) and the example inline `Worker`, then prints their live status (`Degraded`/`CredentialsInvalid` until real bucket credentials are supplied), the leader-election `Lease` and `kworkerd-hmac-key` `Secret` in `kworkerd-controller`, and the API-server RBAC rules granted to `kworkerd-controller`. For a full working S3-compatible run with live HTTP `200`, Durable Objects, OCI/ORAS staging, `NetworkPolicy` enforcement, and `Purge`, run `make e2e` (`hack/e2e.sh` on `kind` + `Calico v3.33.1` with RustFS).

## Project Stage

`kworkerd` **`v0.4.0` is published** at [`github.com/av-elier/kworkerd/releases/tag/v0.4.0`](https://github.com/av-elier/kworkerd/releases/tag/v0.4.0) (`8efcbce`): all 11 GitHub Actions CI jobs (`52952777739`: `lint`, `security` incl. `gitleaks`/`govulncheck`/`actionlint`/`trivy`, `coverage`, `race`, `verify` incl. `test-release-oci-workflow.sh` & `kworkerd-stager check`, `build`, `image`, `test 1.28.3 & 1.35.0` w/ `HELM_PARITY_REQUIRED=1`, `kind-e2e-core` `42m15s`, and `kind-e2e-helm` `5m24s`), signed multi-arch public GHCR images & OCI Helm chart (`release.yml` `52958826697`: `oci://ghcr.io/av-elier/charts/kworkerd:0.4.0` `@sha256:28ff06742bcfbbf938390108cc3df7e21d98abaddf9fbce4bb84f4263a56bab9`, Cosign signatures, SLSA provenance, SPDX SBOMs, `crds.yaml`, `install.yaml`, `kworkerd-0.4.0.tgz`, `prometheusrule.yaml`, and `SHA256SUMS.txt`), and GitHub Pages (`https://av-elier.github.io/kworkerd/`, `52952777830`) are live and green. `v0.4.0` adds the Cosign-signed OCI Helm chart (`charts/kworkerd/`), dual-resource `ValidatingAdmissionPolicy` + `Binding` & fail-closed `Worker.status.storeUID` purge pinning (`#14`, `#15`), blast-radius-bounded Fleet Rollout Gate (25 flags, 8 metrics, 8 alerts), offline `kworkerd-stager check`, isolated 3-job multi-registry `release-oci-bundle.yml`, lean `examples/migrations/`, and the `ImageVolume` (`1.33+`) spike — keeping `ContractVersion = 6` and `config/rbac/role.yaml` unchanged. **On `main` (Blocks `14A` + `14B` targeting `v0.5.0`):** strictly additive `spec.route` → `status.url` (Gateway API `HTTPRoute` + 6 route flags = 31 flags total, `URL` printcolumn), PR-agnostic `spec.lifecycle` TTL/expiry + `Purge` (`Expires` printcolumn, 10 metrics total), fork-safe reusable `.github/workflows/preview-worker.yml` + `examples/pr-previews/`, and the unified `wrangler`-style `kworkerd` CLI (`cmd/kworkerd`: `init` / `check` / `deploy` / `status` / `tail`, also runnable as `kubectl-kworkerd`). See [CHANGELOG.md](CHANGELOG.md) for upgrade notes. Testing live caller runs of `release-oci-bundle.yml` & `preview-worker.yml`, real `gs://` GCS, and EKS/GKE Workload Identity (`R7`) remain tracked in [docs/production-readiness.md](docs/production-readiness.md); `v1.0.0` / `v1beta1` work (Block `15`) is tracked in [docs/roadmap.md](docs/roadmap.md).

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
