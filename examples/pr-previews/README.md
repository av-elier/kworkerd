# Ephemeral Stateful PR Previews

`kworkerd` cleanly separates **platform primitives** (inside the operator, 100% PR/VCS-agnostic) from **CI integration** (outside the operator):

- **Platform layer (CRD + operator):**
  - `spec.route` → `status.url` (managed Gateway API `HTTPRoute` + cluster defaults via `--default-gateway` / `--default-route-domain`, shown in `kubectl get wk`).
  - `spec.lifecycle` (`ttlAfterCreated` or `expiresAt`) → `status.expiresAt` + UID/RV-preconditioned background `Delete` honoring `spec.storage.deletionPolicy: Purge`.
  - Works identically for PR previews, CI integration tests, demos, QA, and agent sandboxes.
- **CI / application layer (this directory + `.github/workflows/preview-worker.yml`):**
  - Maps `pull_request` (`opened`, `synchronize`, `reopened`, `closed`) to creating/updating a `Worker` with `deletionPolicy: Purge`, `replicas: 1`, `spec.route: {}`, and a refreshed `spec.lifecycle.expiresAt` safety net.
  - Waits for `Ready=True` and `status.url` (never `status.url` alone, which appears as soon as `HTTPRoute` is applied).
  - Posts/updates a sticky PR comment and deletes the `Worker` on `closed` (with `cancel-in-progress: false` so `Purge` is never interrupted).

## Files

- [`preview-rbac.yaml`](preview-rbac.yaml) — dedicated `pr-previews` namespace + `Role` scoped strictly to `kworkerd.io/workers` (`create`, `get`, `list`, `watch`, `patch`, `delete`). Zero Secrets, Pods, exec, or cluster-wide scope.
- [`worker-preview.yaml`](worker-preview.yaml) — standalone PR-agnostic `Worker` using `spec.route: {}` and `spec.lifecycle.ttlAfterCreated: 48h`.
- [`pr-preview.yml`](pr-preview.yml) — caller GitHub Actions workflow referencing `.github/workflows/preview-worker.yml` pinned by 40-hex commit SHA.

## Security & GitOps Notes

- **Zero bucket credentials in CI:** CI only needs GHCR push and namespaced `workers` RBAC.
- **Forks:** `preview-worker.yml` never uses `pull_request_target` and skips `push-ghcr`, `deploy-preview`, and `cleanup-preview` when `head.repo.full_name != github.repository`.
- **OIDC preferred:** where your cluster supports GitHub Actions OIDC (EKS/GKE/etc.), prefer short-lived federated tokens over a long-lived `PREVIEW_KUBECONFIG_B64` secret.
- **GitOps vs. CI:** use `ttlAfterCreated` for GitOps-managed ephemeral Workers; `expiresAt` suits CI pushes that refresh expiry on `synchronize`. Leaving a past `expiresAt` in a GitOps repo with auto-sync enabled causes a recreate/delete loop.
- **Optional namespace guardrail:** apply `config/security/tenant-lifecycle-policy.yaml` to require `spec.lifecycle` on every `Worker` created in namespaces labeled `kworkerd.io/ephemeral: "true"`.
