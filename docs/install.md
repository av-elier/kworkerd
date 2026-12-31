# Installation Guide

`kworkerd` supports **Kubernetes `1.28+`** (tested in envtest on `1.28.3` and `1.35.0`, and live on `kind` `v1.32.2` + `Calico v3.33.1`). Cluster CNI **must** enforce `NetworkPolicy` to isolate unencrypted `workerd` cluster RPC port `:7000`.

## Prerequisites

- `kubectl` compatible with your cluster (`--server-side` apply is required so CRDs do not exceed the `256 KiB` client-side `last-applied-configuration` annotation limit).
- An enforcing CNI (Calico, Cilium, etc.).
- NTP-synced nodes (`workerd` exits if clock skew vs the object-storage bucket exceeds `2s`).
- Private IPv4 pod CIDRs (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, or `100.64.0.0/10`) — upstream `workerd` refuses IPv6 pods and public pod CIDRs.
- Object storage supporting conditional writes (`s3://` on Amazon S3, Cloudflare R2, Tigris, or `gs://` on Google Cloud Storage) with **object versioning and soft delete disabled**.

## 1. Verify Release Artifacts (`cosign` + `SHA256SUMS.txt`)

> **Published `v0.5.0` release** *(see [CHANGELOG.md](../CHANGELOG.md) for `v0.4.0 → v0.5.0`, `v0.3.0 → v0.4.0`, `v0.2.0 → v0.3.0`, and `v0.1.0 → v0.2.0` upgrade notes)*: Download assets from [`github.com/av-elier/kworkerd/releases/tag/v0.5.0`](https://github.com/av-elier/kworkerd/releases/tag/v0.5.0) and verify every file before applying:

```bash
VERSION=v0.5.0
REPO=av-elier/kworkerd

# 1. Verify the Sigstore bundle authenticating SHA256SUMS.txt.
cosign verify-blob \
  --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/${REPO}/.github/workflows/release.yml@refs/tags/${VERSION}" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  SHA256SUMS.txt

# 2. Verify every downloaded release file against SHA256SUMS.txt.
sha256sum -c SHA256SUMS.txt

# 3. Verify signed multi-arch container images (cosign v3 uploads bundles to GHCR).
cosign verify \
  --certificate-identity "https://github.com/${REPO}/.github/workflows/release.yml@refs/tags/${VERSION}" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  "ghcr.io/${REPO}-manager@sha256:<MANAGER_DIGEST>"

cosign verify \
  --certificate-identity "https://github.com/${REPO}/.github/workflows/release.yml@refs/tags/${VERSION}" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  "ghcr.io/${REPO}-stager@sha256:<STAGER_DIGEST>"
```

Each release also publishes per-arch SPDX JSON SBOMs (`kworkerd-{manager,stager}-linux-{amd64,arm64}.spdx.json`), `crds.yaml`, `install.yaml`, opt-in `prometheusrule.yaml`, (starting with `v0.4.0`) the packaged Helm chart tarball `kworkerd-<version>.tgz` plus Cosign-signed `oci://ghcr.io/${REPO}/charts/kworkerd`, and (starting with `v0.5.0`) the 6 `CGO_ENABLED=0` developer CLI binaries (`kworkerd-{linux,darwin,windows}-{amd64,arm64}`, `.exe` on Windows) attested in `SHA256SUMS.txt`.

## 1b. Install via OCI Helm Chart (`v0.4.0+`, `charts/kworkerd/`)

Starting with `v0.4.0`, `kworkerd` ships an official Helm chart covering all **31** manager CLI flags (25 in `v0.4.0`, +6 route flags in `v0.5.0`) with a closed `values.schema.json`, two profiles (`values-ha.yaml`, `values-small-cluster.yaml`), templated CRDs (`crds.install: true`, `crds.keep: true` -> `helm.sh/resource-policy: keep`), and opt-in `networkPolicy`, `monitoring`, and `security.validatingAdmissionPolicy` resources:

```bash
# Verify the signed OCI chart digest (starting with v0.4.0 release):
cosign verify \
  --certificate-identity "https://github.com/av-elier/kworkerd/.github/workflows/release.yml@refs/tags/${VERSION}" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  "ghcr.io/av-elier/charts/kworkerd@sha256:<CHART_DIGEST>"

# Install from the local chart (or oci://ghcr.io/av-elier/charts/kworkerd --version <ver>):
helm upgrade --install kworkerd ./charts/kworkerd \
  -n kworkerd-controller --create-namespace \
  -f ./charts/kworkerd/values-ha.yaml \
  --set networkPolicy.enabled=true \
  --set 'networkPolicy.apiCidrs={10.96.0.1/32}' \
  --set security.validatingAdmissionPolicy.enabled=true
```

**Migrating from `install.yaml` to Helm:** pass `--set crds.install=false` on the first Helm install (or keep applying `crds.yaml` via Server-Side Apply ahead of `helm upgrade`). For GitOps SSA tools that manage CRD lifecycle themselves, set `--set crds.keep=false`. Enabling `monitoring.service.enabled=true` **requires** `networkPolicy.enabled=true` + `monitoring.networkPolicy.prometheusNamespace` (restricting TCP `8080` ingress strictly to Prometheus) or explicit `monitoring.allowUnrestrictedPlaintextMetrics=true`. Full values documentation lives in [charts/kworkerd/README.md](../charts/kworkerd/README.md).

## 2. Render `install.yaml` from Source (or Use Release Assets)

Since `v0.3.0` the default `install.yaml` **omits the manager `NetworkPolicy`** (opt-in [`config/networkpolicy/networkpolicy.yaml`](../config/networkpolicy/networkpolicy.yaml), whose API-server egress block held the RFC 5737 placeholder `192.0.2.0/24` that routes nowhere). Pass `--api-cidr` to render the opt-in egress lockdown for your cluster's API-server CIDR (post-DNAT node IP `/32` or Service CIDR depending on CNI evaluation order; dual-stack IPv4/IPv6, 1–4 comma-separated CIDRs):

```bash
# Requires kustomize v5.8.3 (or ALLOW_AMBIENT_KUSTOMIZE=1 to use kubectl kustomize locally).
make install-yaml \
  MANAGER_IMAGE="ghcr.io/av-elier/kworkerd-manager@sha256:<MANAGER_DIGEST>" \
  STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:<STAGER_DIGEST>" \
  API_CIDR="<API_SERVER_CIDR>[,<CIDR>...]" \
  OUTPUT_DIR=./dist
```

Optional overrides supported by [`hack/render-install.sh`](../hack/render-install.sh):
- `WORKERD_IMAGE` — defaults to the single-line digest pin in [`config/release/workerd-image.txt`](../config/release/workerd-image.txt) (`docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112`).
- `WORKERD_IMAGE_CHANNELS` — comma-separated `<channel>=<digest-ref>` pairs (max 16) wiring `--workerd-image-channels` for staged `workerd` rollouts (`stable` defaults to `WORKERD_IMAGE`); pairs with `spec.runtime.channel` on Workers.
- `REPLICAS` — manager replica count (`1..10`, default `2` HA with `RollingUpdate` + `PDB`); pass `REPLICAS=1` on single-replica clusters (the PDB is then omitted).
- `API_CIDR` — optional; when set, renders the opt-in `config/networkpolicy/` overlay (dual-stack IPv4/IPv6). When unset, the default `install.yaml` installs cleanly with no manager `NetworkPolicy`.
- `DEFAULT_GATEWAY`, `DEFAULT_GATEWAY_SECTION_NAME`, `DEFAULT_ROUTE_DOMAIN`, `DEFAULT_ROUTE_SCHEME`, `ALLOWED_ROUTE_DOMAINS`, `ALLOWED_ROUTE_GATEWAYS` *(added in `v0.5.0` / Block `14A`)* — optional Gateway API `HTTPRoute` defaults and allowlists (`DEFAULT_ROUTE_DOMAIN` max 189 chars; Gateway API CRDs are installed separately when `spec.route` is used).
- `CREDENTIALS_SECRET_NAMESPACE` — appends `--credentials-secret-namespace=<ns>` (must differ from `kworkerd-controller`). Because Step 9.1 (#13) removed the redundant `kworkerd-system` `Role`/`RoleBinding`, changing this flag requires **no RBAC patch**.
- `REQUIRE_PINNED_KUSTOMIZE=1` — enforces exact `kustomize v5.8.3` and ignores `ALLOW_AMBIENT_KUSTOMIZE` / `KUSTOMIZE_CMD` (always enabled in `release.yml`).

`hack/render-install.sh` applies JSON 6902 patches (preserving unkeyed `egress` and `args` lists and rejecting `:dev` leaks, invalid digests, non-canonical/`0.0.0.0/0` CIDRs, duplicate flags, and invalid namespaces).

## 3. Install or Upgrade (CRDs First, Server-Side Apply)

Always install or upgrade **CRDs before the controller**. `install.yaml` places CRDs first; for staged upgrades apply `crds.yaml` separately first:

```bash
# Staged upgrade order (recommended):
kubectl apply --server-side -f dist/crds.yaml
kubectl wait --for=condition=Established crd/clusterstores.kworkerd.io crd/workers.kworkerd.io --timeout=120s
kubectl apply --server-side -f dist/install.yaml

# Single-shot clean install (verified live in Step 9.3 Run 2: 3.05s on kind):
kubectl apply --server-side -f dist/install.yaml
kubectl -n kworkerd-controller rollout status deployment/kworkerd-controller --timeout=120s
```

Verify the controller initialized cleanly:

```bash
kubectl -n kworkerd-controller get secret kworkerd-hmac-key
kubectl -n kworkerd-controller get lease kworkerd-controller
```

## 4. Kustomize Overlay Pattern (Private Endpoint, Custom Namespace, or Metrics)

For GitOps clusters, keep a thin Kustomize overlay referencing `install.yaml` (or `crds.yaml` + base) with JSON 6902 patches:

```yaml
# kustomization.yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - install.yaml
patches:
  # NetworkPolicy CIDR patch — ONLY applies when install.yaml was rendered
  # WITH API_CIDR (opt-in config/networkpolicy/); the default install.yaml
  # omits the manager NetworkPolicy, so prefer re-rendering with --api-cidr:
  - target:
      group: networking.k8s.io
      version: v1
      kind: NetworkPolicy
      name: kworkerd-controller
      namespace: kworkerd-controller
    patch: |-
      - op: replace
        path: /spec/egress/0/to/0/ipBlock/cidr
        value: 10.96.0.1/32
  # Optional: override --credentials-secret-namespace (no RBAC patch needed):
  - target:
      group: apps
      version: v1
      kind: Deployment
      name: kworkerd-controller
      namespace: kworkerd-controller
    patch: |-
      - op: add
        path: /spec/template/spec/containers/0/args/-
        value: --credentials-secret-namespace=kworkerd-creds
      # Optional v0.2.0 (Block 11) manager tuning flags — see docs/api-reference.md §8:
      # - op: add
      #   path: /spec/template/spec/containers/0/args/-
      #   value: --purge-deadline=10m
      # - op: add
      #   path: /spec/template/spec/containers/0/args/-
      #   value: --registry-ca-configmap=kworkerd-system/registry-ca
      # - op: add
      #   path: /spec/template/spec/containers/0/args/-
      #   value: --registry-ca-key=ca.crt
      # - op: add
      #   path: /spec/template/spec/containers/0/args/-
      #   value: --allowed-bearer-realms=https://auth.corp.example/jwt/auth
      # - op: add
      #   path: /spec/template/spec/containers/0/args/-
      #   value: --worker-concurrency=4
      # - op: add
      #   path: /spec/template/spec/containers/0/args/-
      #   value: --store-concurrency=4
```

*(Multiple private registry CAs can be concatenated as PEM blocks inside the single `--registry-ca-configmap` key, up to `1 MiB`. Full flag defaults and validation bounds live in [docs/api-reference.md §8](api-reference.md#8-manager-cli-flags).)*

If a `ClusterStore` points at a private HTTPS S3 endpoint (non-public RFC 1918 IP or custom port), add an **additive** `NetworkPolicy` in `kworkerd-controller` allowing egress to that CIDR/port — never remove the DNS (`:53`) or API-server rules. Avoid `--allow-http-bucket-endpoints=true` and `--allow-http-registry=true` outside local development (`--allow-http-registry` forces plain HTTP for **all** OCI pulls).

### Opt-In Prometheus Metrics Exposure & Alerts

By default, manager metrics bind to `127.0.0.1:8080` behind `NetworkPolicy` `ingress: []`. Since `v0.3.0` the controllers emit custom `kworkerd_*` metrics (8 total in `v0.4.0`, adding the two fleet rollout gauges; see [operations.md §7](operations.md#7-custom-kworkerd_-metrics-shipped-in-v030--block-121-fleet-rollout-gauges-added-in-block-132)). To scrape metrics with Prometheus Operator, apply the three shipped opt-in files together (after the manager itself):

1. [`config/monitoring/metrics-overlay.yaml`](../config/monitoring/metrics-overlay.yaml) — strategic-merge patch that binds `--metrics-bind-address=:8080`, declares the `metrics` container port, and opens exactly one ingress hole (TCP `8080` from your Prometheus namespace/pod selector).
2. [`config/monitoring/service.yaml`](../config/monitoring/service.yaml) — the metrics `Service` exposing port `8080` in `kworkerd-controller`.
3. [`config/monitoring/servicemonitor.yaml`](../config/monitoring/servicemonitor.yaml) — the `ServiceMonitor` (requires the `monitoring.coreos.com/v1` CRD of the Prometheus Operator).
4. Apply the opt-in [`config/monitoring/prometheusrule.yaml`](../config/monitoring/prometheusrule.yaml) (kept outside `install.yaml` so clusters without the `PrometheusRule` CRD can apply `install.yaml` directly) — 8 alerts (adding `KworkerdFleetRolloutHalted` in `v0.4.0`); `KworkerdPurgeFailed`, `KworkerdWorkerDegraded`, `KworkerdStoreUnreachable`, and `KworkerdFleetRolloutHalted` read the custom `kworkerd_*` series directly, so **no `kube-state-metrics` label allowlist is needed** anymore (only `KworkerdManagerDown` still requires `kube-state-metrics` itself).

## 5. GitOps Field Ownership (`spec.runtime.replicas`, D7)

The `Worker` `/scale` subresource and any HPA own `spec.runtime.replicas` (default `2`). The controller copies `spec.runtime.replicas` to the managed `Deployment` and never writes `Worker.spec`.

- **Flux:** Omit `spec.runtime.replicas` from Git manifests (or manage it via Server-Side Apply field ownership — verified live in Step 8.4 Run 4 and Step 9.3 Run 2 `TestE2EScaleSuspendHPAAndGitOps`: omitting `replicas` leaves an HPA/operator `/scale` value intact).
- **Argo CD:** Add `ignoreDifferences` for `group: kworkerd.io`, `kind: Worker`, `jsonPointers: ["/spec/runtime/replicas"]` when attaching an HPA.

## 6. Create Your First `ClusterStore` and `Worker`

See [`examples/clusterstore-s3.yaml`](../examples/clusterstore-s3.yaml), [`examples/worker-inline.yaml`](../examples/worker-inline.yaml), [`examples/worker-inline-do.yaml`](../examples/worker-inline-do.yaml), and [`examples/worker-oci-bundle.yaml`](../examples/worker-oci-bundle.yaml).

For app CI, call [`release-oci-bundle.yml`](../.github/workflows/release-oci-bundle.yml) pinned to `@e37897f58c1335778bee7c3b9ea41e1933c2fb88` (`v0.5.0`, no `secrets: inherit`). See [`examples/oci-app/`](../examples/oci-app/) for a complete copy-pasteable template. For ephemeral PR previews with `spec.route` + `spec.lifecycle` + `Purge`, see [`examples/pr-previews/`](../examples/pr-previews/README.md) and optional [`config/security/tenant-lifecycle-policy.yaml`](../config/security/tenant-lifecycle-policy.yaml).

## 7. Developer CLI (`kworkerd` / `kubectl-kworkerd`, `v0.5.0+`)

Download a release binary (`kworkerd-{linux,darwin,windows}-{amd64,arm64}`, `.exe` on Windows) from GitHub Releases and verify it against the Cosign-signed `SHA256SUMS.txt` before installing on `PATH` (or build locally via `make cli` / `make cli-dist`):

```bash
# Verify SHA256SUMS.txt with Cosign and check the downloaded CLI binary:
cosign verify-blob \
  --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/av-elier/kworkerd/.github/workflows/release.yml@refs/tags/${VERSION}" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  SHA256SUMS.txt

sha256sum -c --ignore-missing SHA256SUMS.txt
chmod 0755 kworkerd-linux-amd64 && mv kworkerd-linux-amd64 /usr/local/bin/kworkerd
```

Placing a symlink/copy named `kubectl-kworkerd` on `PATH` enables `kubectl kworkerd <command> ...` (place kubectl global flags such as `-n`, `--kubeconfig`, `--context`, `-s`, `--token` **after** `kworkerd`).

Minimal RBAC required for developers using `kworkerd deploy --apply`, `status`, and `tail` in a namespace:

- `kworkerd.io` `workers`: `get`, `list`, `watch`, `create`, `patch` (`create` is required for Server-Side Apply on a new Worker CR)
- `kworkerd.io` `workers/scale`: `patch` (used when `--replicas` updates an existing Worker)
- core `""` `pods`: `get`, `list`, `watch`; `pods/log`: `get`; `pods/portforward`: `create`
- `""` `events` and `events.k8s.io` `events`: `get`, `list`, `watch` (`kworkerd tail` merges kubelet/scheduler and controller Events)

## 8. Quick Local Demo

```bash
hack/demo.sh            # builds images, boots isolated k3d cluster, installs & runs examples
hack/demo.sh --show     # prints live status, Lease, HMAC Secret, and RBAC rules
hack/demo.sh --cleanup  # deletes only the demo cluster (never touches ~/.kube/config)
```
