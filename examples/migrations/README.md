# Migration Fixtures (`examples/migrations/`)

Lean, copy-pasteable fixtures demonstrating common Worker migration patterns.
Each fixture is a pre-bundled (`"no_bundle": true`) directory that passes
`kworkerd-stager check` offline validation.

## Fixtures

| Fixture | Pattern | Files |
| :--- | :--- | :--- |
| `hono-do-cron/` | Durable Object (SQLite) + cron triggers | `index.js`, `wrangler.json` |
| `astro-assets/` | Static assets with trailing-slash `assets.directory` normalization | `index.js`, `wrangler.json`, `public/index.html` |
| `otel-collector-k8sattributes.yaml` | OTel Collector `k8sattributes` processor ConfigMap (collector-side only — see the prominent disclaimer in the file) | standalone YAML |

## Validate Offline

Run the offline bundle checker against any fixture directory:

```bash
# OCI-mode bundle (requires wrangler.json with no_bundle: true)
go run ./cmd/stager check --dir examples/migrations/hono-do-cron --worker-name hono-demo
go run ./cmd/stager check --dir examples/migrations/astro-assets --worker-name astro-demo

# Inline-mode bundle (wrangler.json optional, main rewritten to index.js)
go run ./cmd/stager check --dir examples/migrations/hono-do-cron --worker-name hono-demo --inline
```

Expected output on success:

```
ok worker=hono-demo files=2 bytes=<n> compatibility_date=2025-01-01
```

## Build and Deploy

These fixtures are already pre-bundled (no build step needed). To deploy:

1. Copy the fixture directory into your app repo.
2. Create a `Containerfile` with `FROM scratch` and `COPY . /`.
3. Use `.github/workflows/release-oci-bundle.yml` to build, push, and pin.

See `examples/oci-app/` for a complete end-to-end example.

## Zero Secrets

All fixtures are `gitleaks`-clean — no real tokens, keys, or credentials.
