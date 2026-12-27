# Block 9 — Packaging, release, production readiness, and project landing

This file records Block 9 of [roadmap.md](../roadmap.md) (rows 9.1 to 9.5; Milestone **M6** / `v0.1.0`), the pre-`v0.1.0` security bump carried from Block 8 (**#19**), and the architecture/business-value landing showcase requested from the project landing page task, under the Working Loop and all Block 1–8 process corrections in [README.md](README.md). Branch `block-9` starts from `698bfcf` (Block 8 close-out).

Note on git remote & cloud accounts: no git remote is configured yet (user will add the remote when publishing open source). All workflows, manifests, docs, and the GitHub-Pages-ready landing page are authored, SHA/SHA-256 pinned, and validated locally as far as possible; live tag release execution, remote CI (`race`, `gitleaks`, `trivy`, `govulncheck`, `kind-e2e` on Docker Engine), real GHCR pushes, real `gs://` GCS tests, EKS Pod Identity / GKE Workload Identity verification (R7), and replacing `@main` with the `v0.1.0` commit SHA stay explicitly recorded as pending user/cloud setup.

## Entry audit (at `698bfcf`)

Record defect fixed by the plan commit `5ff6ff3`: replaced `(close-out commit)` placeholder at [block-08-e2e.md](block-08-e2e.md#L531) with `698bfcf`, and linked this file from [README.md](README.md#L36).

### Pre-plan probes

- `<scratch>/probe-9-entry.log` (`rc=0`):
  - Latest Go `1.26.x`: **`go1.26.12`**
  - Latest `golang.org/x/net`: **`v0.65.0`** (above `v0.64.0` fix floor)
  - `cosign v3.1.7`: `cosign-linux-amd64` SHA-256 `51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe` (`cosign_checksums.txt` `a993a0ba9c9b2a0dbf20eef97d5a1cd29b969e606c9ba6488ba568025b553a61`)
  - `syft v1.58.0`: `syft_1.58.0_linux_amd64.tar.gz` SHA-256 `8bf6b1b9f1cd0b9eaca595f8f4b45f5d2815850a5b0f78d31fac0023772d24e8`
- `<scratch>/probe-9-digests.log` (`rc=0`):
  - `docker.io/library/golang:1.26.12`: `sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3` (`application/vnd.oci.image.index.v1+json`)
  - `gcr.io/distroless/static-debian12:nonroot`: `sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab` (unchanged, already pinned in `Containerfile`)
  - `docker.io/cloudflare/workerd:latest` (2026-12-26 lookup; qualified live in Step 9.3 before finalizing release pin): `sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112` (`application/vnd.oci.image.index.v1+json`)
  - `kustomize v5.8.3`: `kustomize_v5.8.3_linux_amd64.tar.gz` SHA-256 `cb9e31198d3f63b44848bd0afc4c8efc56e6cfef9c93a4a39a211940e6decd61`
  - Peeled GitHub Action SHAs (`git ls-remote`):
    - `docker/setup-buildx-action@8d2750c68a42422c14e847fe6c8ac0403b4cbd6f # v3`
    - `docker/login-action@c94ce9fb468520275223c153574b00df6fe4bcc9 # v3`
    - `docker/build-push-action@10e90e3645eae34f1e60eeb005ba3a3d33f178e8 # v6`
    - `actions/attest-build-provenance@977bb373ede98d70efdf65b84cb5f73e068dcc2a # v3` (`^{}` commit)
    - `softprops/action-gh-release@4b16ca36ffa01f3b44351ceb81325d21f48602d5 # v3` (`^{}` commit)
    - `actions/deploy-pages@d6db90164ac5ed86f2b6aed7e0febac5b3c0c03e # v4`
- `<scratch>/probe-9-govulncheck-full.log`: baseline reports **46 Go stdlib CVEs** (`go1.26` -> fixed in `go1.26.12`, plus `golang.org/x/net@v0.57.0` -> fixed in `v0.64.0`), 3 imported-package advisories, and 7 required-module advisories (`exit status 3`).
- `<scratch>/probe-9-round2.log` (`rc=0`):
  - **Full inventory of the 3 imported-package + 7 required-module advisories:**
    - Package `GO-2026-6609` (`net/http@go1.26`, fixed `go1.26.9`)
    - Package `GO-2026-5942` (`net@go1.26`, fixed `go1.26.6`)
    - Package `GO-2026-4981` (`net@go1.26`, fixed `go1.26.3`)
    - Module `GO-2026-6866` (`golang.org/x/net@v0.57.0`, fixed `v0.62.0`)
    - Module `GO-2026-6860` (`golang.org/x/net@v0.57.0`, fixed `v0.62.0`)
    - Module `GO-2026-6629` (`golang.org/x/text@v0.40.0`, fixed `v0.41.0`)
    - Module `GO-2026-4986` (`stdlib@go1.26`, fixed `go1.26.3`)
    - Module `GO-2026-4977` (`stdlib@go1.26`, fixed `go1.26.3`)
    - Module `GO-2026-4976` (`stdlib@go1.26`, fixed `go1.26.3`)
    - Module `GO-2026-4864` (`stdlib@go1.26`, fixed `go1.26.2`)
  - **Every single one of the 56 advisories (`46 + 3 + 7`)** is covered by bumping `go 1.26.12`, `golang.org/x/net@v0.65.0` (Symbol Results `GO-2026-7051`/`7052` require `>= v0.64.0`; Module Results `GO-2026-6866`/`6860` require `>= v0.62.0`), and `golang.org/x/text@v0.41.0` (`GO-2026-6629`). Baseline scan remains `exit status 3` until Step 9.1 runs the post-bump `govulncheck -show verbose ./...` transcript (must exit `0`, or explicitly document/waive any residual advisory).
  - Additional GitHub Action commit SHAs (lightweight `v4` tags have no `^{}` peeled ref): `actions/download-artifact@d3f86a106a0bac45b974a628896c90dbdf5c8093 # v4` and `actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02 # v4`.
  - Confirmed `cosign v3.1.7` supports `-y/--yes` on `cosign sign` (uploads v3 bundle to GHCR by default; `--bundle <FILE>` takes a file path, never bare boolean) and `-y/--yes --bundle <FILE>` on `cosign sign-blob` / `cosign verify-blob`.
  - Confirmed `actions/upload-pages-artifact@v3` delegates to mutable `actions/upload-artifact@v4` and runs `tar` with hard-dereference -> replaced in `pages.yml` with the exact `actions/deploy-pages@d6db9016... # v4` wire format (uncompressed `$RUNNER_TEMP/artifact.tar`, archive root `./index.html`, artifact name `github-pages`, `retention-days: 1`, `if-no-files-found: error`) + symlink/hardlink rejection + SHA-pinned `actions/upload-artifact@ea165f8d... # v4` (zero nested mutable refs!).
  - Confirmed **emitted metrics** in `<scratch>/e2e-8-4-run4\metrics.txt`: zero `kworkerd_*` custom metrics exist; real emitted metrics are `controller_runtime_reconcile_errors_total`, `controller_runtime_reconcile_panics_total`, `controller_runtime_reconcile_total{controller,result}`, `controller_runtime_reconcile_time_seconds`, `leader_election_master_status{name="kworkerd-controller"}`, and `workqueue_*`.
- Direct WSL check (outside `probe-9-round2.log`): confirmed `shellcheck=MISSING` inside WSL `FedoraLinux-43` (documented honestly; `bash -n` runs locally on all scripts + extracted workflow `run:` blocks, while `actionlint@v1.7.9` runs `shellcheck` in CI `security`).

### Open items carried from Block 8 (20 items)

| # | Item | Origin | Disposition in Block 9 | Owner |
| :--- | :--- | :--- | :--- | :--- |
| 1 | Operations runbook for `kworkerd-hmac-key` loss | Block 2 (Step 2.1) | **Close in Step 9.4** (`docs/operations.md`, roadmap `9.3`) | Step 9.4 / `9.3` |
| 3 | Real GHCR `release-oci-bundle.yml` image & real `gs://` GCS test | Blocks 3–5, 8 | Carry (requires remote / cloud account; documented in `docs/production-readiness.md`) | user / `9.4` |
| 4 | Pre-existing CRD `spec.source.oci.reference` uppercase regex (`^[a-zA-Z0-9]`) | Block 5 (Step 5.4) | Document as accepted `v1alpha1` limitation in `docs/production-readiness.md` (tightening breaks `v1alpha1` schema compatibility; pull behavior noted accurately after checking `oci.go`) | post-`v1alpha1` |
| 5 | Remote CI runs (`race`, `coverage`, `security`, `kind-e2e`), `go test -race`, Linux `make` targets, replacing `@main` with `v0.1.0` commit SHA | Blocks 1–4, 8 | Carry (requires git remote & first `v0.1.0` tag; exact checklist in `docs/production-readiness.md`) | user |
| 6 | `status.lastProbedAt` unwritten in `v1alpha1` | Block 3 (Step 3.2) | Design decision (`api-reference.md` §2; no action) | none |
| 7 | `README.md` `## Demo` placeholder-R2 wording | Block 5 close-out | **Close in Step 9.4** (sync `README.md` `## Demo` with `hack/demo.sh` + add `install.yaml` quickstart, roadmap `9.3`) | Step 9.4 / `9.3` |
| 8 | Windows `podman-machine-default` 2 GiB memory note | Blocks 1–2 | Historical (WSL `FedoraLinux-43` has `14852 MiB`); archive in `docs/production-readiness.md` | user |
| 9 | Frozen-`Deployment` boundary on recreated SA token / kworkerd-managed object | Block 6 (Step 6.3) | **Document in Step 9.4** (`docs/security.md` & `docs/operations.md`) | `9.3` / `9.4` |
| 12 | `RefCache` leader-only gating (`NeedLeaderElection`) | Block 6 (Step 6.3) | Document as post-`v1alpha1` hardening item in `docs/production-readiness.md` | post-`v1alpha1` |
| 13 | Redundant `Role` rules (`kworkerd-controller` `secrets/kworkerd-hmac-key` `get` & `secrets: create`; `kworkerd-system` `secrets;configmaps` `get;list;watch`) | Block 6 (Steps 6.2–6.3) | **Close in Step 9.1 as manifest cleanup (NOT a permission reduction):** remove `kworkerd-system` `Role` + `RoleBinding`, and remove `secrets/kworkerd-hmac-key` `get` + `secrets: create` from `kworkerd-controller` `Role` (so `kworkerd-controller` `Role` holds strictly `leases` + `events`). Cluster-wide `ClusterRole` `secrets`/`configmaps` grants (`create;delete;get;list;patch;watch`) stay unchanged as documented accepted `v1alpha1` risk (`docs/security.md`). | `9.1` |
| 14 | `workers: patch` also authorizes `spec` patches | Block 7 (Step 7.2) | Document accepted `v1alpha1` risk + `ValidatingAdmissionPolicy` (`v1` for `1.30+` and `v1beta1` note for `1.28`/`1.29`, `object.spec == oldObject.spec` on `workers` `UPDATE` only, with `ValidatingAdmissionPolicyBinding` and `failurePolicy: Fail`) in `docs/security.md` | post-`v1alpha1` |
| 15 | Same-bucket `ClusterStore` recreation `storeUID` boundary during `Purge` | Block 7 (Step 7.2) | Document in `docs/security.md` & `docs/production-readiness.md` | post-`v1alpha1` |
| 16 | Multi-release upstream `workerd` DO/SQLite/WebSocket matrix & metric-driven HPA (`metrics-server`) | Block 7–8 | Document exact tested baseline + qualification procedure in `docs/production-readiness.md`; carry matrix | `9.4` (cloud/multi-release) |
| 17 | Scale-to-zero fast path ahead of `ClusterKeyMissing`/`StoreReady=False`/`InputsReady=False` | Block 7 (Step 7.3) | Document in `docs/operations.md` & `docs/production-readiness.md` (no state-machine change in release block) | post-`v1alpha1` |
| 18 | Full `workerd` upgrade & `Purge` operator runbook | Block 7 (Step 7.3, R5) | **Close in Step 9.4** (`docs/operations.md`, roadmap `9.3`; `config/monitoring/prometheusrule.yaml` lands in Step 9.1) | Step 9.4 / `9.3` |
| 19 | **Pre-`v0.1.0` blocker:** `govulncheck` `go1.26.0` (46 stdlib + 3 pkg + 7 mod CVEs) | Block 8 (Step 8.3) | **Close in Step 9.1** (`go.mod` & `tools/go.mod` `go 1.26.12`, `golang.org/x/net@v0.65.0`, `golang.org/x/text@v0.41.0`, `Containerfile` `golang:1.26.12@sha256:32e41162...`, verify `govulncheck -show verbose ./...` exits `0` — or explicitly document/waive any residual uncalled advisory if one appears) | `9.1` |
| 20 | Transient first-bind race (`worker.go:312` creates `Deployment` before `WriteStatus` persists pin/prefix) | Block 8 (Step 8.1) | Document in `docs/production-readiness.md` (no state-machine change in release block) | post-`v1alpha1` |
| 21 | Published release-to-release manager upgrade matrix | Block 8 (Step 8.2) | Carry until `v0.1.0` ships (note `fe041ca -> HEAD` passed live in Step 8.4 Run 4) | `9.2` / user |
| 22 | Pre-teardown per-pod / `--previous` manager log capture, per-test Pass 2 in `hack/e2e.sh` & `ci.yml`, `tee` `run.out` | Block 8 (Step 8.4) | **Close in Step 9.2** (`hack/e2e.sh`, `ci.yml` `kind-e2e`, `test/e2e/matrix_test.go` pre-teardown capture before mid-test deletes/image swaps AND in cleanup, `run.out` written to `E2E_LOG_DIR` **outside** `${WORK_DIR}`) | `9.2` |
| 23 | `Docker Engine` execution of `hack/e2e-kind.sh` on GitHub Actions `ubuntu-24.04` | Block 8 (Step 8.1) | Carry (requires remote CI) | user |

### Entry decisions (Block 9, revised after `5ff6ff3` reviews)

| # | Question | Decision | Rationale |
| :--- | :--- | :--- | :--- |
| 1 | Image names in `release.yml` (`9.2`) | **`ghcr.io/<owner>/kworkerd-manager`** and **`ghcr.io/<owner>/kworkerd-stager`** (lowercased `github.repository_owner`), syncing `docs/roadmap.md:142` | Matches every existing manifest, script, and doc (`config/manager/{deployment,kustomization}.yaml`, `hack/demo.sh`, `hack/e2e-kind.sh`, `hack/image.sh`). |
| 2 | `install.yaml` rendering, patch mechanics & strict validation (`9.1`) | **`hack/render-install.sh`** (`100755`) emits `crds.yaml` + CRDs-first `install.yaml` (`config/crd` first, `---`, then `config/`). Uses **JSON 6902 patches** (never strategic merge on unkeyed lists!): replaces `/spec/template/spec/containers/0/image` (no `:dev` leak), replaces `/spec/egress/0/to/0/ipBlock/cidr` for `--api-cidr` (preserving DNS `:53` and public `:443`), appends `--credentials-secret-namespace=<ns>` to `/spec/template/spec/containers/0/args/-` (rejecting `kworkerd-controller`!). Validates full image refs (no CR/LF, `@sha256:[a-f0-9]{64}$`), single-line `config/release/workerd-image.txt`, DNS-1123 `--credentials-secret-namespace` (`<= 63` chars), and valid IPv4 CIDR rejecting `0.0.0.0/0` (IPv6 rejected until NP supports IPv6). Uses `mktemp`/`trap EXIT INT TERM`; copies `config/` into temp dir so kustomize load-restrictor never trips. Enforces pinned `kustomize` `v5.8.3` when `REQUIRE_PINNED_KUSTOMIZE=1` (always set in `release.yml`, which also unsets `ALLOW_AMBIENT_KUSTOMIZE` and `KUSTOMIZE_CMD` so fallback cannot occur); local dev/tests may opt into `kubectl kustomize` only with explicit `ALLOW_AMBIENT_KUSTOMIZE=1`. | Proves `kubectl apply --server-side -f install.yaml` cleanly without `:dev` leaks, dropped egress rules, or ambient-tool bypass in releases. |
| 3 | Redundant RBAC cleanup (`#13`) | **Manifest cleanup only (not a permission reduction):** remove `Role/kworkerd-controller` in `kworkerd-system` (+ its `RoleBinding`) and remove both `secrets/kworkerd-hmac-key` `get` and `secrets: create` from `Role/kworkerd-controller` (`kworkerd-controller` `Role` keeps strictly `leases` + `events`). Cluster-wide `ClusterRole` `secrets`/`configmaps` grants stay unchanged and are documented honestly as accepted `v1alpha1` risk in `docs/security.md`. | Eliminates redundant Roles so operators overriding `--credentials-secret-namespace` need no `Role`/`RoleBinding` patch. Full edit list verified across `rbac.go`, `role.yaml`, `role_bindings.yaml`, `config/rbac/kustomization.yaml`, `rbac_test.go`, `role_test.go`, `manager_test.go`, `docs/development.md`, and `docs/roadmap.md:23` (D4). |
| 4 | Multi-arch `Containerfile` & authenticated 2-job `release.yml` (`9.2`) | **`Containerfile`:** `FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:32e41162... AS build` with **naked** `ARG TARGETOS` and `ARG TARGETARCH` (no defaults that shadow BuildKit!) and `CGO_ENABLED=0 GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" go build ...` (native cross-compile, zero QEMU needed; Step 9.1 verifies ELF `e_machine` `x86-64` vs `AArch64` via `podman build`!). **`release.yml`:** tag-only (`v*`), validates `github.ref_type == tag` and exact semver tag regex, `persist-credentials: false` on every checkout, **2 least-privilege jobs**: (1) **`build`** (`contents: read, packages: write, id-token: write, attestations: write`) builds & pushes `linux/amd64,linux/arm64` manager + stager, signs both exact `@sha256:` digests via keyless **`cosign sign --yes <image@digest>`** (uploads v3 bundle to GHCR by default; no bare `--bundle`), runs **`syft v1.58.0` per-arch** (`--platform linux/amd64` and `linux/arm64` SPDX JSON), runs `actions/attest-build-provenance@977bb373... # v3`, renders `crds.yaml`/`install.yaml` via SHA-256 verified **`kustomize v5.8.3`** (`REQUIRE_PINNED_KUSTOMIZE=1`, unsetting `ALLOW_AMBIENT_KUSTOMIZE`/`KUSTOMIZE_CMD`) from validated single-line `config/release/workerd-image.txt`, copies `prometheusrule.yaml`, builds relative-path `SHA256SUMS.txt`, signs `SHA256SUMS.txt` via **`cosign sign-blob --yes --bundle SHA256SUMS.sigstore.json SHA256SUMS.txt`**, and uploads the bundle; (2) **`publish`** (`needs: build`, `contents: write`) installs SHA-256 verified `cosign v3.1.7`, downloads bundle via SHA-pinned `actions/download-artifact@d3f86a10... # v4`, verifies `SHA256SUMS.txt` authenticity via explicit **`cosign verify-blob --bundle SHA256SUMS.sigstore.json --certificate-identity "https://github.com/${GITHUB_REPOSITORY}/.github/workflows/release.yml@${GITHUB_REF}" --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS.txt`** (original-case `GITHUB_REPOSITORY`), rejects CR/LF, `..` traversal, leading `/`, duplicates, symlinks, hardlinks (`! -type d -links +1`), non-regular files, and extra files (explicitly exempting only `SHA256SUMS.txt` and `SHA256SUMS.sigstore.json`), runs `sha256sum -c SHA256SUMS.txt`, and publishes all assets including `SHA256SUMS.sigstore.json` via `softprops/action-gh-release@4b16ca36... # v3`. | Eliminates `exec format error` on `arm64`, matches exact `cosign v3.1.7` CLI syntax, prevents ambient-kustomize bypass, and cryptographically authenticates `build -> publish` while isolating `contents: write`. |
| 5 | Alerting rules & real emitted metrics (`9.1`) | **`config/monitoring/prometheusrule.yaml`** (opt-in, NOT in core `install.yaml`) uses **ONLY real emitted metrics** verified in `e2e-8-4-run4/metrics.txt` (`controller_runtime_reconcile_errors_total`, `controller_runtime_reconcile_panics_total`, `max(leader_election_master_status{name="kworkerd-controller"}) == 0` — aggregated so HA standbys never false-fire!) plus standard `kube-state-metrics` alerts (`KworkerdManagerDown` via `kube_deployment_status_replicas_available`, `KworkerdPurgeFailed` joined with `kube_job_labels`: `(kube_job_status_failed > 0) * on(namespace, job_name) group_left() kube_job_labels{label_app_kubernetes_io_managed_by="kworkerd",label_app_kubernetes_io_component="purge"}`, documenting KSM `--metric-labels-allowlist=jobs=[app.kubernetes.io/managed-by,app.kubernetes.io/component]`), clearly noting the `kube-state-metrics` dependency and the loopback-only default (`127.0.0.1:8080`, `ingress: []`). Companion opt-in doc/overlay snippet in `docs/install.md` & `docs/operations.md` shows exposing `--metrics-bind-address=:8080`, `Service`/`ServiceMonitor`, and `NetworkPolicy` ingress from Prometheus. Custom `kworkerd_*` CRD-condition gauges (`KworkerdWorkerDegraded`, `KworkerdStoreUnreachable`) are **explicitly deferred post-`v0.1.0`** (with an optional `kube-state-metrics` `customResourceState` snippet documented in `docs/operations.md`). | Zero dead alerts, zero HA false positives, zero unrequested controller-metrics surface expansion in the release block. Verified by in-repo allowlist in `test/manifests/monitoring_test.go`. |
| 6 | GitHub Pages security & zero nested mutable refs (`9.2`, `9.4`) | **`.github/workflows/pages.yml`:** 2-job split (`build`: `contents: read`, rejects symlinks (`find docs/site -type l`) & non-dir hardlinks (`find docs/site ! -type d -links +1`), writes **exact `actions/deploy-pages@d6db9016... # v4` wire format** — uncompressed `tar --directory docs/site -cf "$RUNNER_TEMP/artifact.tar" --exclude=.git --exclude=.github .` with `./index.html` at archive root — uploaded via SHA-pinned `actions/upload-artifact@ea165f8d... # v4` with `name: github-pages`, `path: ${{ runner.temp }}/artifact.tar`, `retention-days: 1`, `if-no-files-found: error`; `deploy`: `pages: write, id-token: write`, `environment: { name: github-pages, url: ${{ steps.deployment.outputs.page_url }} }`, `concurrency: { group: pages, cancel-in-progress: false }`, `if: github.ref == 'refs/heads/master'`, `actions/deploy-pages@d6db9016... # v4`). **`docs/site/index.html`:** zero CDN, local CSS/JS/SVG only, strict meta CSP (`default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'`), and **full GitHub blob URLs** (`https://github.com/av-elier/kworkerd/blob/master/docs/<file>.md`) for all Markdown doc links (only `./icon.svg`, `./style.css`, `./app.js` relative!). | End-to-end SHA pinning even through composite actions, exact Pages artifact contract (verified locally via `tar -tf`), strict CSP, zero 404 links on GitHub Pages. |
| 7 | Step sequencing (swap `9.3` ↔ `9.4`) & deferrals (`#4`, `#17`, `#20`) | Run **live `install.yaml` + time-to-deploy benchmark + full `test/e2e` regression BEFORE writing docs/landing** (new Step 9.3), then author the complete docs suite + `docs/site/` **once** with real reviewed numbers and zero placeholders (new Step 9.4). Keep `#4`, `#17`, `#20` deferred (document honestly; verify `#4` pull behavior in `oci.go` before wording). | Eliminates double-drafting/`TBD` placeholders and guarantees every number on the landing page is transcript-verified. |

## Block 9 Implementation Plan (revised step order)

### Step 9.1 — Security bump (`#19`), `Containerfile` cross-arch, RBAC cleanup (`#13`), real-metrics `PrometheusRule`, and `hack/render-install.sh` (`roadmap 9.1`)

- **Files touched / created:**
  - `go.mod`, `go.sum`, **`tools/go.mod`**: bump `go 1.26.0` -> **`go 1.26.12`** in **both** modules (so `go -C tools tool -n golangci-lint` uses the same toolchain!); bump `golang.org/x/net v0.57.0` -> **`v0.65.0`** and `golang.org/x/text v0.40.0` -> **`v0.41.0`** (`GOTOOLCHAIN=go1.26.12 go get ... && go mod tidy`, inspecting `go.mod` diff for any unintended cascades!). Verify `govulncheck@v1.1.4 -show verbose ./...` exits `0` (zero called, zero imported, zero required advisories; distinguish `govulncheck` exit `0` vs `trivy` HIGH/CRITICAL image scan).
  - `Containerfile`: `FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3 AS build`, naked `ARG TARGETOS` / `ARG TARGETARCH`, and `CGO_ENABLED=0 GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" go build ...`. Probe both `linux/amd64` and `linux/arm64` builds via `podman build`, verifying `/manager` and `/stager` ELF `e_machine` (`x86-64` vs `AArch64`)!
  - `config/release/workerd-image.txt`: single line `docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112`.
  - `hack/e2e-kind.sh`: update `GO_BUILDER_IMAGE` to `golang:1.26.12@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3`, and default `WORKERD_IMAGE` by reading `config/release/workerd-image.txt` (so Step 9.3 qualifies the exact release `workerd` digest!). Probe `podman run --rm --network none docker.io/cloudflare/workerd@sha256:157a3e0a... --version` to verify alignment with `internal/stagercontract/contract.go:154` `compatibility_date` bounds!
  - **RBAC cleanup (`#13`) — complete edit list:**
    - `internal/controller/rbac.go`: remove `namespace=kworkerd-system` marker, `secrets/kworkerd-hmac-key` `get` marker, and `secrets: create` marker; update comment explicitly noting manifest cleanup only (ClusterRole retains cluster-wide `secrets`/`configmaps` grants). Run `hack/manifests.sh` to regenerate `config/rbac/role.yaml` (`hack/verify-crds.sh` needs no change!).
    - `config/rbac/role_bindings.yaml`: remove `kworkerd-system` `RoleBinding` (2 bindings remain: `ClusterRoleBinding` + `kworkerd-controller` `RoleBinding`) and update comments.
    - `config/rbac/kustomization.yaml`: update comment (no `kworkerd-system` Role/Binding).
    - `test/manifests/rbac_test.go`: doc count `3 -> 2` (`:229`), `RoleBinding` count `2 -> 1` (`:358`), remove `"/secrets/kworkerd-hmac-key"` and `"/secrets"` from `roleRules` (`:80`, `:85-88`), tighten `:242` and `:343` to `!= controllerNamespace`, add explicit SAR allowed-assertions verifying `ClusterRole` grants `kworkerd-system` `secrets`/`configmaps` `get;list;watch`, `kworkerd-controller` `kworkerd-hmac-key` `get` + `secrets: create`, and `secrets` `create` in default/custom/`kworkerd-system` namespaces while `update` stays refused; update stale comments (`:69-73`, `:113`).
    - `test/manifests/role_test.go`: update comment `:316-317` ("through the Role of that namespace" -> `ClusterRole`).
    - `test/manifests/manager_test.go`: update `:254` (`"Role": 2 -> 1`, `"RoleBinding": 2 -> 1`).
    - `docs/development.md` RBAC paragraph & `docs/roadmap.md:23` (D4): sync with removed `kworkerd-system` Role and `kworkerd-controller` `secrets` rules.
  - `config/monitoring/prometheusrule.yaml` (opt-in, outside `install.yaml`): 5 real alerts with locked `runbook_url` anchors matching Step 9.4 `docs/operations.md`:
    1. `KworkerdReconcileErrors` (`controller_runtime_reconcile_errors_total`) -> `#alert-reconcile-errors`
    2. `KworkerdReconcilePanics` (`controller_runtime_reconcile_panics_total`) -> `#alert-reconcile-panics`
    3. `KworkerdLeaderLost` (`max(leader_election_master_status{name="kworkerd-controller"}) == 0`) -> `#alert-leader-lost`
    4. `KworkerdManagerDown` (`kube_deployment_status_replicas_available`, requires `kube-state-metrics`) -> `#alert-manager-down`
    5. `KworkerdPurgeFailed` (`(kube_job_status_failed > 0) * on(namespace, job_name) group_left() kube_job_labels{label_app_kubernetes_io_managed_by="kworkerd",label_app_kubernetes_io_component="purge"}`, requires `kube-state-metrics` `--metric-labels-allowlist=jobs=[app.kubernetes.io/managed-by,app.kubernetes.io/component]`) -> `#alert-purge-failed`
  - `hack/render-install.sh` (`100755`) + `Makefile` `install-yaml` target: per Entry Decision #2 (JSON 6902 patches, full image/CIDR/DNS-1123/single-line `workerd-image.txt` validation, `mktemp`/`trap`, `kustomize v5.8.3` version check with `REQUIRE_PINNED_KUSTOMIZE=1` blocking `ALLOW_AMBIENT_KUSTOMIZE`/`KUSTOMIZE_CMD`).
  - `test/manifests/install_test.go` (explicitly locating Git Bash on Windows, never `WindowsApps\bash.exe`!; also tests `REQUIRE_PINNED_KUSTOMIZE=1` rejects ambient fallback!) + `test/manifests/monitoring_test.go` (uses an **in-repo allowlist** matching real emitted metrics + KSM metrics, explicitly disallows `label_*` selectors on `kube_job_status_failed`, and verifies every `runbook_url` anchor matches the locked table!).
- **Verification & mutations (out-of-worktree copy, `cygpath -w`, no `TMP` var):**
  - `gofmt -l .`, `bash -n hack/render-install.sh` (note WSL `shellcheck=MISSING`), `govulncheck@v1.1.4 -show verbose ./...` (`exit 0`), `podman build --platform linux/amd64` and `linux/arm64` smoke, `hack/build.sh`, `hack/lint.sh`, `ENVTEST_K8S_VERSION=1.28.3 hack/verify-crds.sh`, `ENVTEST_K8S_VERSION=1.28.3 hack/test.sh`, `ENVTEST_K8S_VERSION=1.35.0 hack/test.sh`, `ENVTEST_K8S_VERSION=1.28.3 hack/coverage.sh`.
  - **Mutations (must all be `KILLED`):** (M1) `render-install.sh` drops DNS rule or skips `:latest` rejection -> `install_test.go` fails; (M2) `render-install.sh` emits Deployment before CRD -> `install_test.go` fails; (M3) `prometheusrule.yaml` uses fake `kworkerd_foo` metric -> `monitoring_test.go` fails; (M4) `rbac_test.go` expects `Role: 2` / re-adds `kworkerd-system` Role -> fails.
  - **Review checkpoint:** **Gemini Helium** implementation review on Step 9.1 (plus focused 2nd review if `not sound`/blocker/`>=5` majors!).

### Step 9.2 — Release workflow (`roadmap 9.2`), Pages workflow, and CI log polish (`#22`)

- **New files:**
  - `.github/workflows/release.yml` (LF): per Entry Decision #4 (2-job `build` -> `publish`, tag-only `v*`, `github.ref_type == 'tag'`, `persist-credentials: false`, `cosign sign --yes <image@digest>`, `cosign sign-blob`/`verify-blob` with explicit `--certificate-identity` + `--certificate-oidc-issuer` and `cosign v3.1.7` installed in `publish`, `syft v1.58.0` per-arch SPDX JSON, `attest-build-provenance@v3`, `kustomize v5.8.3` with `REQUIRE_PINNED_KUSTOMIZE=1` and unset overrides, strict normalized-path/no-`..`/no-links/no-CR/LF/no-dup/no-extra `SHA256SUMS.txt` check exempting only `SHA256SUMS.txt` + `SHA256SUMS.sigstore.json`, `actions/download-artifact@v4` SHA, `softprops/action-gh-release@v3` SHA).
  - `.github/workflows/pages.yml` (LF): per Entry Decision #6 (2-job `build` -> `deploy`, uncompressed `$RUNNER_TEMP/artifact.tar` with `./index.html` at root, `name: github-pages`, `retention-days: 1`, `if-no-files-found: error`, `actions/upload-artifact@v4` SHA, `find docs/site -type l` + `find docs/site ! -type d -links +1`, `environment: github-pages`, `concurrency`, `master`-only `workflow_dispatch`).
- **Updated files (`#22`):**
  - `test/e2e/matrix_test.go`: `dumpManagerLogs(t, e, label)` writing **all** matching manager pods' current + `--previous` logs (to `E2E_LOG_DIR` when set, else `t.Logf`) called **both** immediately before mid-test pod deletions / `Deployment` image swaps (`TestE2ELeaderFailoverDuringReconcile`, `TestE2EWorkerdUpgradeAndDOContinuity`, `TestE2EStagerMismatchAndImagePullBackOff`, `TestE2EManagerUpgradeFromPrev`) **and** at the start of `snapshotAndRestoreManager` cleanup before scaling/restoring.
  - `hack/e2e.sh` & `.github/workflows/ci.yml` (`kind-e2e`): Pass 2 executed per-test (`-timeout 15m` each), `E2E_LOG_DIR` and `run.out` stored **outside** `${WORK_DIR}` (surviving `hack/e2e-kind.sh --down`!).
- **Verification & mutations:** LF check, extract & `bash -n` every `run:` block across ALL 4 workflows (`ci.yml`, `release-oci-bundle.yml`, `release.yml`, `pages.yml`), `bang_typo_check`, verify every `uses:` is `@[0-9a-f]{40} # `, `actionlint@v1.7.9` exit `0`, functional shell-guard probes (valid/invalid `v*` tag, duplicate/CRLF/absolute/`../`/symlink/hardlink/extra `SHA256SUMS.txt` entries, `artifact.tar` root layout `./index.html` + symlink/hardlink rejection), full Go/envtest matrix for `matrix_test.go` (`1.28.3`, `1.35.0`, `lint`, `gofmt`).
- **Review checkpoint:** **Gemini Helium** implementation review on Step 9.2 (plus focused 2nd review if `not sound`/blocker/`>=5` majors!).

### Step 9.3 — Live `kind` + `Calico v3.33.1` verification of `install.yaml`, time-to-deploy benchmark, and full e2e regression (post-`go1.26.12` + `workerd` digest bump)

- **Pre-run gate:** **Mistral 5 Flash** test-plan review of Step 9.3 live script before Run 1!
- **Strict isolation & cleanup contract (matching Block 8):** explicit `KUBECONFIG_OUT` under `RUN_DIR` (rejecting default/path-list configs), `BEFORE`/`AFTER` SHA-256 + mtime of `/root/.kube/config`, `/home/av_elier/.kube/config`, and Windows `~/.kube/config` (+ current context), `umask 077`, mode `0600`, `set -euo pipefail`, `trap` on `EXIT INT TERM` cleaning cluster/port-forward/temp-clone while preserving `RUN_DIR/run.out` (`tee`), `git bundle create ... HEAD fe041ca` + `/tmp` clone, CSPRNG RustFS creds strictly via Secret/stdin/`secretKeyRef` (never argv/logs/env file), complete 4-rule manager `NetworkPolicy` egress + `ingress: []` assertions.
- **Part A — Clean `install.yaml` acceptance (`9.1`) + real time-to-deploy benchmark:**
  1. Render unmodified `install.yaml` via `hack/render-install.sh --api-cidr="${node_ip}/32"` (locally built `@sha256:` `manager`/`stager` digests + `config/release/workerd-image.txt`).
  2. Start `t0`: apply **unmodified** `install.yaml` via `kubectl apply --server-side -f install.yaml` on the clean cluster -> measure **`T_INSTALL`** until CRDs `Established`, `deploy/kworkerd-controller` `Ready`, and `Secret/kworkerd-hmac-key` exists (`9.1` acceptance!).
  3. Verify `kubectl auth can-i` for `#13` cleanup (`Role/kworkerd-controller` in `kworkerd-system` absent, `kworkerd-system` reads succeed via `ClusterRole`, `update secrets` refused).
  4. Apply documented dev-emulator patches (`--allow-http-bucket-endpoints=true`, `--allow-http-registry=true`, additive RustFS `:9000` NP) and measure:
     - **`T_STORE`**: apply `ClusterStore` -> `Ready=True`.
     - **`T_INLINE_V1`**: apply inline `Worker` (`replicas: 2` default HA) -> `Ready=True` & HTTP `200` (`v1`).
     - **`T_INLINE_V2`**: patch inline code `v1 -> v2` -> HTTP `200` (`v2`).
     - **`T_OCI_V2`**: pre-warm `oci-v1` (serving `v1`), then push `oci-v2` to in-cluster `registry:2` and patch digest `v1 -> v2` -> HTTP `200` (`v2`).
  5. Disclose explicitly in the benchmark record that timings reflect local `kind` + `Calico v3.33.1` with pre-loaded `workerd`/`stager` images and in-cluster RustFS/`registry:2` (excluding CI build & remote registry pull).
- **Part B — Full `test/e2e` matrix** on `go1.26.12` + `x/net@v0.65.0` + `x/text@v0.41.0` + `workerd@sha256:157a3e0a...` + cleaned RBAC (`#13`) + `#22` pre-teardown logs (verifying non-empty standby/previous logs where pods restarted!). Record verbatim in scratch (`e2e-9-3-run1/`), preserve all logs, fix & re-run if anything fails.
- **Review checkpoint:** **Mistral 5 Flash** results review over preserved Run transcripts!

### Step 9.4 — Documentation suite, alerting runbooks, and GitHub-Pages-ready landing page (`roadmap 9.3–9.5`, `#1`, `#7`, `#9`, `#18`, thread `ea3fc6dd`)

- **Written ONCE with real reviewed Step 9.3 numbers (zero `TBD` placeholders!):**
  - `docs/business-value.md`: executive/platform-team pitch — problem/solution, Mermaid architecture diagram, decoupled `FROM scratch` OCI vs raw manifests & lock-in, **exact Step 9.3 measured time-to-deploy table** (with methodology disclosure), TCO/security wins, honest `v1alpha1` limits.
  - `docs/site/index.html`, `docs/site/style.css`, `docs/site/app.js`, `docs/site/icon.svg`: pure static, zero-CDN, responsive dark/light landing page with **strict meta CSP** (`default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'`), inline SVG architecture diagram, copy-paste quickstart tabs, comparison table, live measured time-to-deploy cards, and **full GitHub blob URLs** (`https://github.com/av-elier/kworkerd/blob/master/docs/...`) for every Markdown link. **Mandatory visual QA** at desktop and mobile viewports (via browser preview / headless screenshot)!
  - `docs/install.md`: CRDs-first `kubectl apply --server-side -f crds.yaml` & `install.yaml`, `cosign verify` & `SHA256SUMS.txt` verification, kustomize overlay (API-server CIDR, `--credentials-secret-namespace`, opt-in metrics-exposure overlay), GitOps (Flux/Argo CD) & `spec.runtime.replicas` field ownership (`D7`).
  - `docs/operations.md`: credential rotation, **`#1` `kworkerd-hmac-key` loss runbook**, `Purge`/`Retain`/`foregroundDeletion`/`skip-purge-on-delete`/`JobFailed` retry, **`#18` `workerd` rolling/stop-all/rollback runbook (`#17` caveat)**, `#9` boundary remediation, bucket backup/restore preconditions, opt-in `kube-state-metrics` `customResourceState` snippet, and all 5 alerting runbooks matching Step 9.1's locked anchors (`#alert-reconcile-errors`, `#alert-reconcile-panics`, `#alert-leader-lost`, `#alert-manager-down`, `#alert-purge-failed`).
  - `docs/security.md`: threat model, `ClusterStore` trust boundary, RBAC summary (`#13` manifest cleanup & residual ClusterRole grants documented honestly, `#14` `ValidatingAdmissionPolicy` `v1` `1.30+` + `v1beta1` `1.28-1.29` note with `ValidatingAdmissionPolicyBinding`, `failurePolicy: Fail`, `object.spec == oldObject.spec` on `workers` `UPDATE`), D3 wire-decode caveat, `#9`, `#15`, PSS `restricted`, `NetworkPolicy`, `runtimeClassName`, supply chain.
  - `docs/production-readiness.md` (`9.4` + **`9.5` Deferred**!): signed-off local security & quality checklist, `govulncheck` clean status (`#19`), rollback procedure, `workerd` compatibility matrix (exact tested digest + upgrade qualification steps), `v1alpha1` support & versioning policy, explicit **Deferred (`9.5`)** section (Helm chart, release channels, kubelet image volumes, validating webhook), and explicit **pending user/cloud gates** (`#3`, `#5`, `#16`, `#21`, `#23`, R7 EKS/GKE WI, `#4`, `#12`, `#14`, `#15`, `#17`, `#20`).
  - Updated `README.md` (`#7` `## Demo` synced, `install.yaml` quickstart, `Business Value` summary with real numbers, docs table), `docs/roadmap.md` (`:142` image names, D4, `9.1`–`9.5`, **M6**), `docs/development.md` (`render-install.sh`, `install-yaml`, RBAC `#13`).
- **Verification:** link/anchor checker across all Markdown docs, `prometheusrule.yaml` anchors, and `docs/site/index.html` GitHub blob target paths; HTML zero-CDN & strict CSP check; mandatory desktop + mobile visual QA of `docs/site/index.html`.

### Step 9.5 — Pre-PM walkthrough lint, Neon PM review, and Block 9 close-out

- Pre-PM walkthrough lint (un-backticked `t3-thread://` links, full scratch paths, 3-line closing checklists on Steps 9.1–9.4, zero remaining `TBD` placeholders, `docs/development.md` + `docs/roadmap.md` §3 Risks synced).
- **Gemini 4 Neon** PM review (`providerInstanceId: "antigravity"`, `model: "gemini-4-neon"`, unique `clientRequestId`).
- Fix all accepted findings, verify, commit close-out cleanly!

---

## Review dispositions (`5ff6ff3`)

- Block 9 API design review (Mistral 5 Flash) (`sound with changes`, 2 Major / 4 Minor / 1 Info): **all accepted** — real emitted metrics only (Decision #5), complete `rbac_test.go`/`role_test.go`/`role_bindings.yaml` edit list + `secrets: create` removed (Decision #3), JSON 6902 patches + `--server-side` install docs (Decision #2), `VAP` `1.30+` `v1` / `1.28-1.29` `v1beta1` floor, `govulncheck` verbose inventory (`probe-9-round2.log`), `tools/go.mod` bumped alongside `go.mod`.
- Block 9 work-plan review (Gemini 4 Neon) (`sound with changes`, 2 Blocker / 6 Major / 3 Minor): **all accepted** — F1 real metrics + opt-in exposure note; F2 `Containerfile` `--platform=$BUILDPLATFORM` + `GOOS`/`GOARCH` + probed `actions/download-artifact` SHA + per-arch `syft`; F3 `tools/go.mod` `1.26.12` + `hack/e2e-kind.sh` `GO_BUILDER_IMAGE` & `workerd-image.txt`; F4 `manager_test.go:254`, `kustomization.yaml`, `role_test.go`, `roadmap.md` D4, `secrets: create` removed; F5 JSON 6902 + no `:dev` leak + Git Bash resolution in `install_test.go`; F6 swapped Steps 9.3↔9.4; F7 unmodified `install.yaml` for `T_INSTALL` + `--allow-http-registry=true` after `T_INSTALL` + replica/scope disclosure; F8 `run.out` outside `${WORK_DIR}` + mid-test `dumpManagerLogs`; F9 full GitHub blob URLs + mandatory visual QA; F10 WSL `shellcheck=MISSING` disclosed + mutations + Helium/Flash/Neon review checkpoints; F11 roadmap `9.5` Deferred + `govulncheck` exit-`0` vs `trivy` note.
- Block 9 cloud-native review (Mistral 5 Nano) (`not sound`, 3 High / 4 Medium): **all accepted** — verbose inventory of all 3+7 advisories + `golang.org/x/text@v0.41.0` (`probe-9-round2.log`); authenticated `build -> publish` via `cosign sign-blob`/`verify-blob` on `SHA256SUMS.txt` + exact tag/identity/issuer checks + relative/no-CR/LF/no-dup/no-extra validation; full isolation/cleanup/`trap`/CSPRNG/NP contract in Step 9.3; `#13` honestly labeled manifest cleanup (not security reduction) with full SAR coverage; strict renderer input validation + `kustomize v5.8.3` version enforcement; Pages `environment: github-pages` + `concurrency` + `master`-only dispatch + strict meta CSP; replaced `upload-pages-artifact@v3` with non-dereferencing `tar` + symlink/hardlink rejection + SHA-pinned `actions/upload-artifact@v4`.

### Focused 2nd review dispositions (`6f27235`)

- Block 9 plan focused 2nd review (Mistral 5 Nano) (`not sound`, 1 High / 4 Medium / 2 Low): **all accepted** — exact Pages `artifact.tar` wire format (`name: github-pages`, root `./index.html`, `retention-days: 1`, `if-no-files-found: error`), explicit `--certificate-identity` + `--certificate-oidc-issuer`, `..` traversal + symlink/hardlink rejection before `sha256sum -c`, clarified pre-bump `exit status 3` + `v0.64.0` vs `v0.62.0`, `REQUIRE_PINNED_KUSTOMIZE=1` unsetting `ALLOW_AMBIENT_KUSTOMIZE`/`KUSTOMIZE_CMD` in `release.yml`, Step `9.4` vs roadmap `9.3` wording, lightweight `v4` tag SHA note.
- Block 9 plan focused 2nd review (Gemini 4 Neon) (`sound with changes`, 2 Blocker / 2 Major / 1 Minor): **all accepted** — N1 exact Pages `artifact.tar` + `! -type d -links +1`, N2 naked `ARG TARGETOS` / `ARG TARGETARCH` + ELF `e_machine` check, N3 `kube_job_labels` join + `max(leader_election_master_status)` + in-repo allowlist in `monitoring_test.go`, N4 `cosign sign --yes <image@digest>` + `cosign v3.1.7` installed in `publish` + exempt `SHA256SUMS.txt`/`SHA256SUMS.sigstore.json`, N5 `kworkerd-controller` SAR + `rbac_test.go:242,343` + line-ref fixes + `shellcheck=MISSING` moved outside `probe-9-round2.log`. Resolved and finalized in commit `55b3ad3` (Nano delta check: `sound`, 7/7 resolved).

---

## Execution Records

### Step 9.1 — Security bump (`#19`), cross-arch `Containerfile`, RBAC cleanup (`#13`), `PrometheusRule`, `hack/render-install.sh`

- **Commits:** `03262d6` (implementation), `2b3acf8` (review fixes).
- **Evidence:**
  - `<scratch>/step-9-1-bump2.log` — `govulncheck@v1.1.4 -show verbose ./...`: `No vulnerabilities found.` (`GOVULNCHECK_RC=0`, `go1.26.12`, `golang.org/x/net@v0.65.0`, `golang.org/x/text@v0.45.0`, `golang.org/x/sys@v0.51.0`, `golang.org/x/term@v0.49.0`; `tools/go.mod` `go 1.26.12`).
  - `<scratch>/probe-9-1-multiarch.log` — `workerd 2026-12-23`, `v8 16.1.169.4` (inside `contract.go:154` bounds `2024-04-03..2026-12-31`); `podman build` ELF `EM_X86_64` / `EM_AARCH64` (`CROSS_ARCH_ELF=OK`).
  - `<scratch>/verify-9-1.log` & `<scratch>/mutations-9-1.log` (`M1`–`M4`: `4/4 KILLED`).
  - `<scratch>/verify-9-1-fix.log` (`EXIT_CODE=0`: `gofmt=ok`, `bash_n=ok`, `lf=ok`, `build=ok`, `lint=0 issues`×2, `verify-crds 1.28.3=ok`, `test 1.28.3=ok`, `test 1.35.0=ok`, `coverage_total=80.8% >= 75.0%`).
- **Review:** Step 9.1 implementation review (Gemini Helium) (`sound with changes`, 0B/0H/4M/6L/3i — all applied in `2b3acf8`, including restored middle `---` in `config/rbac/role_bindings.yaml`).
- **Closed:** `#13` (manifest cleanup; ClusterRole retains cluster-wide `secrets`/`configmaps`), `#19` (`govulncheck` exit `0`; `trivy` HIGH/CRITICAL remains pending remote CI `security` job).
- **Still open from 9.1:** live `--server-side` apply of unmodified `install.yaml` (Step 9.3), remote `trivy` image scan (`#5`).
- **Step 9.1 closing checklist:**
  - Step 9.1 commits: `03262d6`, `2b3acf8`
  - Verification & mutation logs: `<scratch>/step-9-1-bump2.log`, `<scratch>/mutations-9-1.log`, `<scratch>/verify-9-1-fix.log`
  - `docs/api-reference.md` §7 checked: no new controller validation guard/reason.

### Step 9.2 — `.github/workflows/release.yml`, `.github/workflows/pages.yml`, and `#22` pre-teardown e2e logs

- **Commits:** `e63eea8` (implementation), `faa8389` (Helium review fixes + Step 9.3 live test plan).
- **Evidence:**
  - `<scratch>/verify-9-2-run3.log` (`EXIT_CODE=0`: `lf=ok`, `scripts_bash_n=ok`, `uses_pinned=42`, `run_blocks_bash_n=19`, `bang_typo_check=ok`, `tag_regex_probe=ok`, `sha256sums_validator_probe=ok` (1 valid + 11 invalid), `pages_tar_probe=ok`, `actionlint@v1.7.9=ok`, `gofmt=ok`, `go vet/compile -tags=e2e=ok`, `lint=0 issues`×2, `test 1.28.3=ok`, `test 1.35.0=ok`; note `shellcheck` absent in WSL, covered by `actionlint` in CI).
  - Helium fix verification: `<scratch>/verify-9-2-fix.log` (`EXIT_CODE=0`).
- **Review:** Step 9.2 implementation review (Gemini Helium) (`sound with changes`, 0B/0H/3M/7L/3i — all 3 Medium, all 7 Low, and 2 Info items applied in `faa8389`: `prerelease: ${{ contains(github.ref_name, '-') }}`, Python `realpath`/`commonpath` disjointness guard in `hack/e2e.sh`, bounded inline fallback in `dumpManagerLogs` + failure cleanup in `loadMatrixEnv`, CR/LF guards + explicit CR rejection on `workerd-image.txt` + strict SemVer prerelease digits + `text[:-1].split("\n")` in `release.yml`, ancestor symlink checks + `--exclude=.[^/]*` in `pages.yml`, `trap - EXIT INT TERM`, `-l ... --prefix=true` + `--previous=true` and `failure() || cancelled()` upload in `ci.yml`).
- **Closed:** `#22` (code complete; live log capture verified in Step 9.3).
- **Still open from 9.2:** remote execution of `release.yml` / `pages.yml` / `ci.yml` (`#3`, `#5`, `#23`; no git remote yet, `docs/site/` created in Step 9.4).
- **Step 9.2 closing checklist:**
  - Step 9.2 commits: `e63eea8`, `faa8389`
  - Verification & probe logs: `<scratch>/verify-9-2-run3.log`, `<scratch>/verify-9-2-fix.log`
  - `docs/api-reference.md` §7 checked: no new controller validation guard/reason.

---

## Step 9.3 — Live `kind` + `Calico v3.33.1` verification plan (`install.yaml`, time-to-deploy benchmark, full `test/e2e`)

Plan review: Step 9.3 live test plan review (Mistral 5 Flash) (`sound with changes`, 0B/2M/2m/2L/1N — all 7 findings incorporated below before Run 1).

### Preconditions & isolation contract

- Runs in WSL `FedoraLinux-43` with rootful Podman (`CONTAINER_TOOL=podman`, `KIND_EXPERIMENTAL_PROVIDER=podman`, `NETAVARK_FW=iptables`).
- Source tree cloned from a fresh `git bundle create` (`HEAD` + `fe041ca` + `block-9`) into `/tmp/kcelld-9-3-src` (`git rev-parse HEAD` recorded to `RUN_DIR/head.txt`).
- Compiled `e2e-9-3.test` binary built with `GOTOOLCHAIN=go1.26.12 GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -tags=e2e -c` from the exact same Go tree (zero `.go`/`go.mod`/`go.sum` delta vs cloned `HEAD`).
- Dedicated `CLUSTER="kcelld-e2e-9-3"`, `WORK_DIR="/tmp/kcelld-e2e-9-3"`, `KUBECONFIG_OUT="${WORK_DIR}/kubeconfig"`, `E2E_ENV_OUT="${WORK_DIR}/e2e.env"`, **`RUN_DIR="${SCRATCH}/e2e-9-3-run1"`**, **`E2E_LOG_DIR="${RUN_DIR}/e2e-logs"`** (outside `WORK_DIR` so all `#22` pre-teardown logs survive `hack/e2e-kind.sh --down`!).
- Refuse default/path-list kubeconfigs; `BEFORE` and `AFTER` SHA-256 + mtime snapshots of `/root/.kube/config`, `/home/av_elier/.kube/config`, and Windows `~/.kube/config` (+ current context).
- `umask 077`, `chmod 600` on `kubeconfig` and `e2e.env`, `set -euo pipefail`, `trap` on `EXIT INT TERM` (with `trap - EXIT INT TERM` inside `cleanup()`) deleting cluster, port-forward, temp clone, and `/tmp` test binary while preserving `RUN_DIR/` and `RUN_DIR/run.out` (`tee`).
- CSPRNG RustFS creds (`openssl rand -hex 12`) created strictly via stdin Secret (`e2e-s3` in `e2e-s3` with `secretKeyRef`, `e2e-s3-creds` in `kworkerd-system`), never passed on argv, never written to `e2e.env`, never logged.
- `Calico v3.33.1` manifest verified against SHA-256 `3368e62807b949438842e31f46c9b6df741731b4c755d0a622dd062b2cb20495`, digest-pinned, pre-apply patched (`CALICO_IPV4POOL_CIDR=10.244.0.0/16`, `FELIX_IGNORELOOSERPF=true`, `FELIX_BPFENABLED=false`). Control-plane `ORPE` + `NodeRestriction` admission plugins asserted.
- Images built/loaded/pinned via `load_and_pin_image`: `manager`, `stager`, `rustfs`, `workerd` (source ref read directly from `config/release/workerd-image.txt` -> index digest `sha256:157a3e0a...`), `busybox`, `registry:2`, `workerd-v2`, `manager-prev` (`fe041ca`), `stager-mismatch` (`fe041ca`), `e2e-stub`. As expected on a single-arch `kind` node, `load_and_pin_image` resolves the **single-arch `linux/amd64` manifest digest** from containerd, which differs from the multi-arch index digest in `config/release/workerd-image.txt`; both digests are recorded verbatim in `cluster-inspect.txt`, `render-install.sh` uses `--workerd-image "${wkd_pinned}"` so the cluster can pull/run locally, and the methodology explicitly discloses that distinction.

### Part A — Unmodified `install.yaml` acceptance (`9.1`) + real time-to-deploy benchmark

1. **Dependencies only (no CRDs, no `kworkerd-controller`, no `kworkerd-system`):** deploy `e2e-s3/rustfs` (+ bucket `kworkerd-e2e` via port-forward Python SigV4) and `e2e-registry/registry` (`hosts.toml` pointed at `ClusterIP:5000`).
2. **Render unmodified `install.yaml`:** run `ALLOW_AMBIENT_KUSTOMIZE=1 bash "${REPO}/hack/render-install.sh" --manager-image "${mgr_pinned}" --stager-image "${stg_pinned}" --workerd-image "${wkd_pinned}" --api-cidr="${node_ip}/32" --output-dir "${RUN_DIR}/rendered"`. Assert zero `:dev` leaks, CRDs before `Deployment`, `ingress: []`, DNS `:53`, public `:443`, and `${node_ip}/32`. (Note: `kubectl kustomize` used locally with explicit `ALLOW_AMBIENT_KUSTOMIZE=1`; pinned `kustomize v5.8.3` is enforced in `release.yml` via `REQUIRE_PINNED_KUSTOMIZE=1`.)
3. **`T_INSTALL` (`t0 -> t1`, `time.monotonic_ns()`):** apply **unmodified** `${RUN_DIR}/rendered/install.yaml` via `kubectl apply --server-side -f ...`. Poll until:
   - `crd/clusterstores.kworkerd.io` and `crd/workers.kworkerd.io` are `Established`,
   - `deploy/kworkerd-controller` is `Available` with `readyReplicas == 1`, and
   - `Secret/kworkerd-hmac-key` exists in `kworkerd-controller`.
   (Methodology note: `T_INSTALL` includes initial leader-election + HMAC-key creation latency, typically ~2–10s on single-node `kind`.)
4. **Live `#13` RBAC verification:**
   - Assert `Role/kworkerd-controller` and `RoleBinding/kworkerd-controller` in `kworkerd-system` return `NotFound`.
   - Assert `kubectl auth can-i --as=system:serviceaccount:kworkerd-controller:kworkerd-controller`:
     - `get secrets -n kworkerd-system` -> `yes`
     - `list configmaps -n kworkerd-system` -> `yes`
     - `get secrets/kworkerd-hmac-key -n kworkerd-controller` -> `yes`
     - `create secrets -n custom-creds` -> `yes`
     - `update secrets -n custom-creds` -> `no`
     - `create pods -n default` -> `no`
5. **Dev-emulator patches (explicitly AFTER `T_INSTALL`):** create `Secret/e2e-s3-creds` in `kworkerd-system` via stdin; JSON-patch `deploy/kworkerd-controller` adding `--allow-http-bucket-endpoints=true`, `--store-probe-interval=5s`, `--allow-http-registry=true`; create **additive** `NetworkPolicy/kworkerd-e2e-rustfs` in `kworkerd-controller` allowing egress to `e2e-s3` `app=rustfs` TCP `9000` (leaving rendered base `NetworkPolicy/kworkerd-controller` intact!). Wait rollout Ready.
6. **Time-to-deploy benchmarks** in namespace `bench` (`pod-security.kubernetes.io/enforce: restricted`), using a **long-lived** `busybox` probe pod (`bench-probe`, started before timers start) and `kubectl exec` HTTP checks (so Job scheduling overhead does not skew deploy latency — explicitly disclosed in `docs/business-value.md` and `docs/site/index.html`!). All bench Workers use **`"compatibility_date": "2026-12-17"`** (the stager contract default, inside `2024-04-03..2026-12-31`):
   - **`T_STORE`**: apply `ClusterStore/bench-store` (`s3://kworkerd-e2e`, `http://rustfs.e2e-s3.svc.cluster.local:9000`, `allowedNamespaces.from: All`) -> `BucketReachable=True` and `Ready=True`.
   - **`T_INLINE_V1`**: apply `Worker/bench-inline` (`replicas: 2`, inline code returning `bench-v1`) -> `Ready=True`, `FleetAvailable=True`, and `bench-probe` receives HTTP `200` body `bench-v1`.
   - **`T_INLINE_V2`**: patch `Worker/bench-inline` inline code `bench-v1 -> bench-v2` -> `dep.observedGeneration >= dep.generation`, `updatedReplicas == 2`, `readyReplicas == 2`, and `bench-probe` receives HTTP `200` body `bench-v2`.
   - **`T_OCI_V2`**: push single-layer `FROM scratch`-style OCI manifest (`no_bundle: true`, `main: index.js`, `compatibility_date: "2026-12-17"`, returning `oci-v1`) to `registry:2` via port-forward Python uploader, apply `Worker/bench-oci` (`replicas: 2`, `oci-v1`), wait until serving `oci-v1` (pre-warmed!), push `oci-v2` (returning `oci-v2`), then start `t0` right as we patch `spec.source.oci.reference` to `oci-v2@sha256:...` -> `updatedReplicas == 2`, `readyReplicas == 2`, and `bench-probe` receives HTTP `200` body `oci-v2`.
7. **Benchmark methodology disclosure:** single local `kind` + `Calico v3.33.1` node, pre-loaded `workerd`/`stager` images (single-arch `linux/amd64` digest resolved from release index `sha256:157a3e0a...`), in-cluster RustFS & `registry:2`, excluding CI build time and remote registry pull; `T_INSTALL` includes leader-election + HMAC-key creation; `T_INLINE_*` / `T_OCI_V2` measured with pre-started `bench-probe` pod (`kubectl exec`), polling every `0.5s`.
8. **Part A → Part B handoff (keep vs revert):**
   - **Deleted before Part B:** `ns/bench` and `ClusterStore/bench-store` (wait `NotFound`).
   - **Intentionally retained (Part B reuses the Part A cluster):** `e2e-s3/rustfs`, `e2e-registry/registry`, `Secret/e2e-s3-creds` in `kworkerd-system`, the 3 dev-emulator args on `deploy/kworkerd-controller`, and additive `NetworkPolicy/kworkerd-e2e-rustfs`. Before Part B starts, assert the live `Deployment/kworkerd-controller` args and env match the exact 10-flag / 3-env contract produced by `hack/e2e-kind.sh` (`--system-namespace=$(SYSTEM_NAMESPACE)`, `--workerd-image=$(WORKERD_IMAGE)`, `--stager-image=$(STAGER_IMAGE)`, `--leader-elect=true`, `--metrics-bind-address=127.0.0.1:8080`, `--health-probe-bind-address=:8081`, `--log-level=info`, `--allow-http-bucket-endpoints=true`, `--store-probe-interval=5s`, `--allow-http-registry=true`).

### Part B — Full `test/e2e` matrix + `#22` pre-teardown log check

- Run compiled `e2e-9-3.test` against the reused Part A cluster: Pass 1 (8 tests, `-test.timeout=25m`) and Pass 2 per-test (7 tests, `-test.timeout=15m` each), with `E2E_LOG_DIR="${RUN_DIR}/e2e-logs"`.
- Collect `manager-pass1.log`, `manager-pass2-final.log`, `manager-pass2-final-previous.log`, `events-pass1.txt`, `events-pass2.txt`, `pods-final.txt`, and `metrics.txt` (`HTTP 200`).
- Verify **`#22`**: assert non-empty pre-teardown `.log` files exist in `${RUN_DIR}/e2e-logs/` matching the 6 literal swap labels (`ha-before-leader-delete`, `workerd-before-v2-swap`, `stager-before-mismatch-swap`, `stager-before-unpullable-swap`, `upgrade-before-prev-swap`, `upgrade-before-head-swap`) AND glob `*cleanup-before-restore*` (from `t.Name()+"-cleanup-before-restore"` across all 4 `snapshotAndRestoreManager` tests).
- Scans: `secret_leaks=0` across `e2e.env`, `up.log`, `run.out`, `bench.log`, `pass1.log`, `pass2.log`, `manager-pass1.log`, `manager-pass2-final*.log`, `metrics.txt`, AND all files under `${RUN_DIR}/e2e-logs/`; `error_lines` (`"level"\s*:\s*"ERROR"|level=ERROR`) and `forbidden_lines` (`\bForbidden\b|\b403\b`) across all manager logs (including pre-teardown logs in `e2e-logs/`), reporting raw `error_lines` plus any matched lines verbatim so known-benign transient conflict/lease-contention lines can be distinguished from unexpected errors (expect `forbidden_lines=0` and `unexpected_error_lines=0`); `pss_violations=0` across both events files.
- Acceptance criteria: `pass1_rc=0`, `pass2_rc=0`, `14 PASS / 1 SKIP (TestE2EGCSRequiresCloudAccount) / 0 FAIL`, `metrics_http=200`, `secret_leaks=0`, `pss_violations=0`, `forbidden_lines=0`, `unexpected_error_lines=0` (raw `error_lines` recorded verbatim), `#13` RBAC checks pass, `#22` pre-teardown logs non-empty, `e2e_down=ok`, all 3 host kubeconfigs unchanged (`BEFORE == AFTER`).

### Step 9.3 Results (Runs 1–4, all preserved under scratch)

Results review: Step 9.3 live results review (Mistral 5 Flash) (`confirmed with corrections`, 0B/0M/1m/1L/3i — citation-hygiene fixes applied below: removed unprinted wrapper tokens `WSL_RC`/`WIN_KC_UNCHANGED`, pointing directly at preserved `BEFORE`/`AFTER` hash files and exit symptoms; fixed `workerd 2026-12-23` / `v8 16.1.169.4` source attribution to `probe-9-1-multiarch.log`; noted `observedGeneration >= generation` in `T_OCI_V2`).

Scratch base: `<scratch>/`

| Run | Commit | Purpose / Outcome | Key Evidence |
| :--- | :--- | :--- | :--- |
| Run 1 | `05f7b89` | Unmodified `install.yaml` `--server-side` + `#13` RBAC + `T_STORE` passed; stopped on script typo `spec.storeRef` (should be `spec.storage.storeRef`) | `e2e-9-3-run1\`: `T_INSTALL=3.54s` (`3542.2 ms`), `rbac_13_live_ok=yes`, `manager_deployment_contract_ok=yes`, `T_STORE=0.68s` (`682.2 ms`), `run.out` ends in `CalledProcessError` (exit 1), `wsl-kc-before.txt == wsl-kc-after.txt`, `win-kc-before.txt == win-kc-after.txt` (hashes equal) |
| Run 2 | `05f7b89` | **Part A PASS** (all 5 timings + `#13` RBAC) + **Part B: 13 `PASS` / 1 `SKIP` / 1 setup-mismatch `FAIL`** (`TestE2EClusterNetworkPolicyAndAdmission:312` expected `egress=4` on single `kworkerd-controller` NP vs Part A's unmodified 3-rule `install.yaml` NP + additive `kworkerd-e2e-rustfs` NP); all 7 Pass 2 tests `PASS`; `#22` verified | `e2e-9-3-run2\`: `T_INSTALL=3.05s`, `T_STORE=1.40s`, `T_INLINE_V1=14.92s`, `T_INLINE_V2=14.10s`, `T_OCI_V2=15.23s`, `pass2_rc=0` (7/7), `e2e_logs_count=12 e2e_logs_non_empty=12`, `missing_22_labels=[]`, `metrics_http=200 metrics_bytes=74899`, `secret_leaks=0`, `manager_error_lines=2` (1 unique benign teardown race, duplicated across `manager-pass1.log` and `ha-before-leader-delete`), `manager_forbidden_lines=0`, `pss_violations=0`, `e2e_down=ok`, `wsl-kc-before.txt == wsl-kc-after.txt`, `win-kc-before.txt == win-kc-after.txt` |
| Run 3 | `05f7b89` | Attempted targeted `TestE2EClusterNetworkPolicyAndAdmission` via `hack/e2e-kind.sh --up` with `E2E_REQUIRE_DIGEST=1` and unset `WORKERD_IMAGE` — **caught real script bug**: `check_digest_ref` ran before the lazy read of `config/release/workerd-image.txt` (would have broken CI `kind-e2e`) | `e2e-9-3-run3\up.log`: `FATAL: WORKERD_IMAGE must be pinned by @sha256:<64 lowercase hex> when E2E_REQUIRE_DIGEST=1`; fixed in `69b246d` |
| Run 4 | `69b246d` | Targeted re-run of `TestE2EClusterNetworkPolicyAndAdmission` via fixed `hack/e2e-kind.sh --up` (`E2E_REQUIRE_DIGEST=1`, `WORKERD_IMAGE` unset, 4-rule NP) — **`PASS`** | `e2e-9-3-run4\`: `up_rc=0`, `np_test_rc=0` (`143.01s`: `netpol_7000_pos_and_neg_ok=yes`, `open_8787_ok=yes`, `kubelet_7000_ready_fresh_pod_ok=yes`, `manager_netpol_ingress_and_egress_ok=yes`, `orpe_live_enforced=yes`), `secret_leaks=0`, `manager_error_lines=0`, `manager_forbidden_lines=0`, `pss_violations=0`, `e2e_down=ok`, `wsl-kc-before.txt == wsl-kc-after.txt`, `win-kc-before.txt == win-kc-after.txt` |

#### Measured benchmark timings (Run 2, `05f7b89`, single local `kind` + `Calico v3.33.1` node)

| Metric | Measured Time | Run 1 Sanity Check | What Was Timed |
| :--- | :--- | :--- | :--- |
| **`T_INSTALL`** | **`3.05s`** (`3047.7 ms`) | `3.54s` (`3542.2 ms`) | `kubectl apply --server-side -f install.yaml` (unmodified) -> CRDs `Established` + `deploy/kworkerd-controller` `readyReplicas==1` + `Secret/kworkerd-hmac-key` present (includes leader election + HMAC key generation) |
| **`T_STORE`** | **`1.40s`** (`1398.6 ms`) | `0.68s` (`682.2 ms`) | Apply `ClusterStore/bench-store` (`s3://` RustFS) -> `BucketReachable=True` & `Ready=True` |
| **`T_INLINE_V1`** | **`14.92s`** (`14916.0 ms`) | — | Apply inline `Worker/bench-inline` (`replicas: 2`, `compatibility_date: 2026-12-17`) -> `Ready=True`, `FleetAvailable=True`, HTTP `200` `bench-v1` |
| **`T_INLINE_V2`** | **`14.10s`** (`14100.7 ms`) | — | Patch inline code `bench-v1 -> bench-v2` -> `observedGeneration >= generation`, `updatedReplicas==2`, `readyReplicas==2`, HTTP `200` `bench-v2` |
| **`T_OCI_V2`** | **`15.23s`** (`15232.9 ms`) | — | Pre-warmed `oci-v1` (`replicas: 2`, `no_bundle: true`, `main: index.js`, `compatibility_date: 2026-12-17`), patch `spec.source.oci.reference` `oci-v1 -> oci-v2` -> `observedGeneration >= generation`, `updatedReplicas==2`, `readyReplicas==2`, HTTP `200` `oci-v2` |

Methodology & digest disclosure (`e2e-9-3-run2\cluster-inspect.txt`; version strings from `probe-9-1-multiarch.log:29-30`):
- Tested `workerd` release index pin: `docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112` (`workerd 2026-12-23`, `v8 16.1.169.4` per `probe-9-1-multiarch.log`).
- Single-arch `linux/amd64` containerd resolution loaded into `kind`: `docker.io/cloudflare/workerd@sha256:bcb5927140e86dccdc8e4d75567fb83488172ad12944adfd7c9f1ac44d776c77` (Run 2; Run 1 recorded `sha256:1d3c03a9...`).
- Pre-loaded images on a single local node (`kindest/node:v1.32.2`, `containerd v2.0.2`), in-cluster RustFS & `registry:2`, pre-started `bench-probe` pod (`kubectl exec`), `0.5s` poll loop; excludes CI build time and remote registry pull.

Verbatim benign error note (Run 2 `manager-pass1.log`, duplicated in `ha-before-leader-delete` because both read the same pod log; `manager_forbidden_lines=0` regex `\bForbidden\b|\b403\b` did not match lowercase `"is forbidden"`):
- `{"time":"2026-12-26T18:46:31.418652015Z","level":"ERROR","msg":"Reconciler error","controller":"worker","controllerGroup":"kworkerd.io","controllerKind":"Worker","Worker":{"name":"ssa-w","namespace":"e2e-scale-1292f832"},"namespace":"e2e-scale-1292f832","name":"ssa-w","reconcileID":"c3857c2f-12ee-473f-963d-f67504b60cfd","err":"applying PodDisruptionBudget e2e-scale-1292f832/ssa-w: poddisruptionbudgets.policy \"ssa-w\" is forbidden: unable to create new content in namespace e2e-scale-1292f832 because it is being terminated\nwriting the status of e2e-scale-1292f832/ssa-w: workers.kworkerd.io \"ssa-w\" not found"}`
- Assessment: transient namespace-teardown race at the end of `TestE2EScaleSuspendHPAAndGitOps` (`ssa-w` reconciled as `e2e-scale-1292f832` entered `Terminating`), zero unexpected runtime errors.

Host kubeconfig integrity (Runs 1–4): `/root/.kube/config` (`3a6e3b6a...`), `/home/av_elier/.kube/config` (`410f4ac2...`), and Windows `<local>\.kube\config` (`934DDD...`) matched byte-for-byte between `wsl-kc-before.txt`/`wsl-kc-after.txt` and `win-kc-before.txt`/`win-kc-after.txt` in all 4 runs.

- **Closed:** `9.1` live `--server-side` `install.yaml` acceptance, `#13` live `can-i` checks, `#22` live pre-teardown log capture (`12/12` non-empty files, `missing_22_labels=[]`). Also fixed `hack/e2e-kind.sh` lazy `workerd-image.txt` ordering bug (`69b246d`).
- **Still open from 9.3:** single-pass full suite against a 4-rule NP is covered by Run 2 (13/14 + 1 SKIP) + Run 4 (remaining 1/14 PASS; zero `.go`/manifest diff between `05f7b89` and `69b246d`); remote CI `kind-e2e` (`#5`, `#23`), real GHCR/`gs://` (`#3`).
- **Step 9.3 closing checklist:**
  - Step 9.3 commits: `05f7b89` (plan review amendments), `69b246d` (`hack/e2e-kind.sh` lazy `workerd-image.txt` fix), `bee2672` (Runs 1–4 results)
  - Transcript dirs: `<scratch>/e2e-9-3-run1\`, `<scratch>/e2e-9-3-run2\`, `<scratch>/e2e-9-3-run3\`, `<scratch>/e2e-9-3-run4\`
  - `docs/api-reference.md` §7 checked: no new controller validation guard/reason.

### Step 9.4 Execution Record — Docs suite & GitHub-Pages-ready landing page (`roadmap 9.3–9.5`, `#1`, `#7`, `#9`, `#18`)

- **Created:** [business-value.md](../business-value.md), [install.md](../install.md), [operations.md](../operations.md) (using HTML `<a id="alert-..."></a>` anchors matching `config/monitoring/prometheusrule.yaml` verbatim), [security.md](../security.md) (`#14` `ValidatingAdmissionPolicy` `v1`/`v1beta1`), [production-readiness.md](../production-readiness.md) (`9.4`, `9.5` Deferred, pending external gates), and zero-CDN strict-CSP `docs/site/{index.html,style.css,app.js,icon.svg}`.
- **Updated:** `README.md` (`#7` `## Demo`, `install.yaml` quickstart, Business Value summary, complete docs table, `Project Stage`), `docs/roadmap.md` (`9.1`–`9.5` image names `kworkerd-manager`/`kworkerd-stager`, **M6**, §3 Risks R5/R6/R7), `docs/development.md` (`install-yaml` / `render-install.sh`).
- **Verification:** `<scratch>/verify-9-4.py` (`lf=ok`, `docs_links_anchors_csp_lint=OK`); headless Chrome visual QA screenshots at `1280px` desktop (`<scratch>/site-desktop-v2.png`, full page through comparison/honesty box) and `520px` narrow mobile (`<scratch>/site-mobile-520.png`, clean wrapping and zero clipping; Chrome on Windows enforces a ~`500px` outer window floor so `--window-size=390` cropped right edge of a ~`500px` layout — `min-width: 0` + `overflow-x: clip` applied across grid children/containers).
- **Closed:** `#1` (`kworkerd-hmac-key` runbook), `#7` (`README.md` `## Demo`), `#9` (frozen-`Deployment` remediation), `#18` (`workerd` upgrade + `Purge` runbook), `#4` wording verified against `internal/stager/oci.go:275-290` (`registry.ParseReference`).
- **Still open (external/cloud/post-`v1alpha1`):** `#3`, `#5`, `#6` (design decision), `#8` (historical host note), `#12`, `#14`, `#15`, `#16`, `#17`, `#20`, `#21`, `#23`, `R7` — all accounted for explicitly in [production-readiness.md §6](../production-readiness.md#6-pending-external--cloud-gates--post-v1alpha1-backlog).
- **Step 9.4 closing checklist:**
  - Step 9.4 commits: `8d76cee` (docs suite & landing page), plus this close-out commit addressing PM review findings `F1`–`F6`
  - Verification & screenshot artifacts: `<scratch>/verify-9-4.py`, `<scratch>/site-desktop-v2.png`, `<scratch>/site-mobile-520.png`
  - `docs/api-reference.md` §7 checked: no new controller validation guard/reason.

---

## Block 9 close-out

### PM Review

- Block 9 PM review (Gemini 4 Neon) (`closed with conditions`, 0 Blocker / 3 Major / 2 Minor / 1 Nit — **all 6 findings `F1`–`F6` resolved in the closing commit**):

| ID | Severity | Resolution |
| :--- | :--- | :--- |
| F1 | Major | Replaced Step 9.2 commit placeholder with `faa8389`, recorded `55b3ad3`, `05f7b89`, `69b246d`, `bee2672`, and `8d76cee`, and added this `## Block 9 close-out` section |
| F2 | Major | Added the 3-line closing checklist to Steps 9.1–9.4 (including `docs/api-reference.md` §7) and expanded `mutations-9-1.log`, `site-desktop-v2.png`, and `site-mobile-520.png` to full scratch paths |
| F3 | Major | Corrected `docs/operations.md` `WORKERD_CLUSTER_KEY` rotation row to match `internal/controller/clusterkey.go:118-130,183-186` (removed `"reconcile"` regeneration claim; documented `Retain` recreate or manual immutable `Secret` recreation) |
| F4 | Minor | Updated `docs/walkthrough/README.md` Block 9 row to done locally and annotated M5 `#19` in `docs/roadmap.md` as closed in Block 9 Step 9.1 |
| F5 | Minor | Updated `docs/development.md` Go requirement to `Go 1.26.12` and `compatibility_date` bounds note to `pinned workerd 2026-12-23 image` |
| F6 | Nit | Updated `docs/roadmap.md` row `8.3` citation from `README.md:45` to `README.md` (`## Quick Examples`, line 56) |

### Ordered Block 9 Commits (`698bfcf..HEAD`)

1. `5ff6ff3` `docs(walkthrough): plan Block 9 (release, security bump #19, docs, landing showcase)`
2. `6f27235` `docs(walkthrough): revise Block 9 plan after Flash, Nano, and Neon reviews`
3. `55b3ad3` `docs(walkthrough): resolve Block 9 2nd review findings (Nano + Neon)`
4. `03262d6` `feat(release): Step 9.1 security bump (#19), cross-arch Containerfile, RBAC #13, real-metrics alerts, install renderer`
5. `2b3acf8` `fix(release): address Step 9.1 Helium review findings`
6. `e63eea8` `ci(release): Step 9.2 release/Pages workflows and pre-teardown e2e logs (#22)`
7. `faa8389` `fix(ci): address Step 9.2 Helium findings and add Step 9.3 live test plan`
8. `05f7b89` `docs(walkthrough): incorporate Step 9.3 Flash plan review findings`
9. `69b246d` `fix(e2e): load workerd-image.txt before digest check in hack/e2e-kind.sh`
10. `bee2672` `docs(walkthrough): record Step 9.3 live kind+Calico verification Runs 1-4`
11. `8d76cee` `docs(release): Step 9.4 release docs suite and GitHub-Pages landing page`
12. *(closing commit)* `docs(release): close Block 9 (address Neon PM review F1-F6)`

### Acceptance Summary (Roadmap `9.1`–`9.5`, Milestone **M6** / `v0.1.0`)

- **`9.1` (Install manifests):** **Done locally and live** (`hack/render-install.sh`, `make install-yaml`, RBAC `#13` cleanup, `config/release/workerd-image.txt`, `config/monitoring/prometheusrule.yaml`, unmodified `kubectl apply --server-side -f install.yaml` `T_INSTALL=3.05s`).
- **`9.2` (Release workflow & Pages):** **Authored & statically verified** (`.github/workflows/release.yml`, `.github/workflows/pages.yml`, cross-arch `Containerfile` ELF `EM_X86_64`/`EM_AARCH64`, `actionlint=ok`, `uses_pinned=42`, `#22` live pre-teardown logs verified); live tag execution awaits Git remote / `v0.1.0` tag.
- **`9.3` (Documentation & landing showcase):** **Done locally** (`docs/business-value.md`, `docs/install.md`, `docs/operations.md`, `docs/security.md`, `README.md`, `docs/site/` zero-CDN strict-CSP landing page with real Step 9.3 timings and visual QA).
- **`9.4` (Production readiness sign-off):** **Done locally** (`#19` `govulncheck` exit `0` on `go1.26.12` + `x/net@v0.65.0`, `docs/production-readiness.md`); remote CI/`trivy`, real GHCR/`gs://`, `Docker Engine` CI, published upgrade matrix, and EKS/GKE WI (`R7`) remain explicitly pending external setup.
- **`9.5` (Deferred):** Recorded in `docs/roadmap.md` and `docs/production-readiness.md §5` (Helm chart, release channels, kubelet image volumes, validating webhook).
- **Closed from Block 8 (7 items):** `#1`, `#7`, `#9`, `#13`, `#18`, `#19`, `#22`.
- **Explicitly carried / documented (13 items + `R7`):** `#3`, `#4`, `#5`, `#6` (design decision), `#8` (historical host note), `#12`, `#14`, `#15`, `#16`, `#17`, `#20`, `#21`, `#23`, `R7`.
- **Key process lessons carried forward:** test `hack/e2e-kind.sh --up` directly with `E2E_REQUIRE_DIGEST=1` and unset `WORKERD_IMAGE` whenever modifying image-loading logic (caught live in Run 3 -> `69b246d`); verify GFM HTML `<a id="...">` anchors rather than `{#id}` syntax; confirm operational runbook claims against controller source (`clusterkey.go` `keyWasCreated` -> F3); and never cite wrapper stdout tokens (`WSL_RC`, `WIN_KC_UNCHANGED`) absent from preserved transcript files.
