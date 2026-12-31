# OCI Worker App Example (`examples/oci-app/`)

Minimal, copy-pasteable layout for deploying a production `kworkerd` Worker as a digest-pinned `FROM scratch` OCI artifact. Copy this directory into its own application repository and replace `acme/agents-app`, `prod`, and the placeholder digest.

## What Lives in Your App Repo

Only application code, bundle config, and a single `Worker` manifest live in your repo — no `cloudflare/workerd` base image, no duplicate CRD binding schema, and no `ClusterStore` bucket credentials:

| File | Purpose |
| :--- | :--- |
| `src/index.ts` | ESM TypeScript Worker reading `env.LOG_LEVEL` and optional `env.API_TOKEN.get()` (zero runtime deps) |
| `wrangler.json` | Native Wrangler config with `"no_bundle": true`, `compatibility_date`, default `vars`, and `secrets_store_secrets` |
| `Containerfile` | `FROM scratch` artifact copying `dist/` to `/` (no `workerd` runtime inside) |
| `.github/workflows/release.yml` | Calls `av-elier/kworkerd/.github/workflows/release-oci-bundle.yml@8efcbcecff199c80741dd3af5d7a4496ab16e07e` (`v0.4.0`) |
| `deploy/worker.yaml` | `kworkerd.io/v1alpha1` `Worker` manifest with env overlay, `secretsStoreRefs`, and digest-pinned `oci.reference` |

## What `dist/` Must Contain

The staging init container copies the OCI root into a RAM-backed `/app` volume and validates `wrangler.json` (or `wrangler.jsonc`, never both) strictly:

- `dist/index.js` — pre-bundled ESM entrypoint matching `"main"` in `wrangler.json`
- `dist/wrangler.json` — valid JSON/JSONC with:
  - `"no_bundle": true`
  - `"compatibility_date"` as a valid `YYYY-MM-DD` date `>= "2021-11-03"` (`>= "2024-04-03"` when `secrets_store_secrets` is non-empty; default `"2026-12-17"`; runtime enforces today UTC and its binary ceiling, `"2027-01-06"` on `workerd 2026-12-23`)
  - `"main"` pointing at a clean relative file inside the bundle (no `..`, leading `/`, or symlinks)
  - `"name"` matching `deploy/worker.yaml`'s `metadata.name` (the stager enforces `name=<metadata.name>` in `/app/wrangler.json` so one digest promotes cleanly across Workers/namespaces)
  - only supported top-level keys (19 cluster keys plus 8 deploy-only keys; `secrets` is rejected)
- Optional static assets directory matching `assets.directory` (no `.`/`./`, no symlinks; a single trailing `/` is normalized)

## Test Locally

With the `kworkerd` CLI (`make cli` from the repo root):

```bash
kworkerd check --dir . --strict
kworkerd deploy --dir . --build-cmd "mkdir -p dist && npx --yes esbuild src/index.ts --bundle --format=esm --outfile=dist/index.js" --registry ghcr.io/acme/agents-app --manifest deploy/worker.yaml --diff
```

Or manually:

1. Bundle `src/index.ts` and copy `wrangler.json` into `dist/`:

   ```bash
   rm -rf dist && npx --yes esbuild src/index.ts --bundle --format=esm --outfile=dist/index.js && cp wrangler.json dist/wrangler.json
   ```

   For reproducible CI builds in a real repo, commit `package.json` and `package-lock.json` with a pinned `esbuild` version and change `build:` in `.github/workflows/release.yml` to `npm ci && npm run build`.

2. Verify the bundle contains `dist/index.js` and `dist/wrangler.json` with valid JSON, then build the `FROM scratch` artifact locally:

   ```bash
   podman build -f Containerfile -t ghcr.io/acme/agents-app:local .
   ```

   (Or substitute `docker build`.)

3. Create the Secrets Store Secret separately (never commit real secrets to Git):

   ```bash
   kubectl -n prod create secret generic agents-app-secrets \
     --from-literal=api-token=<VALUE>
   ```

   For private registries, also create a `docker-registry` pull Secret and uncomment `spec.source.oci.pullSecretRefs` in `deploy/worker.yaml`.

4. Apply `deploy/worker.yaml` after CI replaces the placeholder `@sha256:...` digest (or point at your own pushed digest):

   ```bash
   kubectl apply -f deploy/worker.yaml
   ```

## How CI Pins the Digest (Zero Bucket Credentials)

On every push to `main` (skipping commits whose message contains `[pin]`):

1. `.github/workflows/release.yml` calls `av-elier/kworkerd/.github/workflows/release-oci-bundle.yml@8efcbcecff199c80741dd3af5d7a4496ab16e07e` (`v0.4.0`).
2. The `release` job runs `build` to populate `dist/`, builds `Containerfile`, and pushes `ghcr.io/<org>/<repo>:<commit-sha>` using only `GITHUB_TOKEN` (`packages: write`; only `ghcr.io` is permitted with `GITHUB_TOKEN`).
3. The `pin` job updates `spec.source.oci.reference` in `deploy/worker.yaml` to the pushed `@sha256:...` digest and commits `[pin] <image>@sha256:...` back to the branch (`contents: write`).
4. GitOps (Flux or Argo CD) reconciles `deploy/worker.yaml` and rolls out the new digest (`maxSurge: 1, maxUnavailable: 0`). CI never receives `ClusterStore` bucket credentials or Kubernetes cluster credentials.

Note: `inputs.build` executes as a shell command — keep it a trusted static string in your workflow YAML, never untrusted PR input.

## `workerd` Outbound Networking Caveat

In `wrangler.json` mode, upstream `cloudflare/workerd` serves plain HTTP on `:8787`, ignores `X-Forwarded-Proto`, and restricts outbound `fetch()` / `connect()` to **public IP addresses only**. Connections to loopback (`127.0.0.1` / `::1`) and RFC 1918 private destinations (including in-cluster `ClusterIP` services and internal databases) are blocked by `workerd`. Terminate TLS at a Gateway API `Gateway` or `Ingress` that overwrites `Host`.
