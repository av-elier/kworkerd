# Cloudflare Workers → `kworkerd` Migration & Backup/Restore Guide

Scope: `kworkerd` `v0.3.0` with the pinned upstream runtime `workerd 2026-12-23`
(`docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112`,
see [`config/release/workerd-image.txt`](../config/release/workerd-image.txt)) and stager
`ContractVersion = 6` ([`internal/stagercontract/contract.go`](../internal/stagercontract/contract.go)).
All `workerd` behavior claims below were probed live against that exact binary.

Related guides: [Installation](install.md) · [Operations & upgrade runbooks](operations.md) ·
[Homelab / small-cluster deployment](homelab.md) · [API reference](api-reference.md) ·
[`R9` private-egress spike](r9-private-egress-spike.md) · [Architecture](architecture.md).

---

## 1. Pre-Flight Checklist

`kworkerd` runs native `wrangler.json` / `wrangler.jsonc` with `"no_bundle": true` — there is
**no in-cluster `esbuild`, no TypeScript transpilation, and no `wrangler.toml` parsing**. Everything
Wrangler-CLI-specific must be resolved in **your CI**, before the bundle is pushed:

- [ ] **Convert `wrangler.toml` → `wrangler.json` in CI (or via `kworkerd`).** `kworkerd-stager` only accepts JSON/JSONC (`D20`), never TOML. On the `v0.5.0` track, the developer-loop CLI (`kworkerd check --env <name>` / `kworkerd deploy --env <name>`) parses `wrangler.toml`, `wrangler.json`, and `wrangler.jsonc`, resolves `[env.*]` inheritance rules, strips the closed 20-key build/CLI-only allowlist (never `secrets`, `jurisdiction`, `compatibility_flag`, `node_compat`, `main_module`, or runtime bindings), and outputs canonical `wrangler.json` before pushing.
- [ ] **Resolve `[env.*]` / multi-environment blocks in CI (or via `kworkerd --env <name>`).** Top-level `env` is a
      Wrangler-CLI-only key and is rejected by the stager (`WranglerJsonInvalid`). Produce one
      fully-resolved `wrangler.json` per target environment; promote the same immutable OCI digest
      across dev/staging/prod and override per-environment values with `spec.env.vars`,
      `spec.env.configMapRefs`, `spec.env.secretRefs`, and `spec.env.secretsStoreRefs` on the
      `Worker` CR (see [api-reference.md §3.3](api-reference.md)).
- [ ] **Bundle with `"no_bundle": true`.** OCI mode *requires* `no_bundle: true` and a present,
      valid `compatibility_date`; inline mode enforces `name = metadata.name`, `main = "index.js"`,
      `no_bundle = true` and injects `DefaultCompatibilityDate = "2026-12-17"` when the date is
      omitted. Pre-compile TS/JSX/Wasm in CI; ship compiled ESM (+ optional static assets) in a
      `FROM scratch` OCI artifact pinned by `@sha256:` digest.
- [ ] **Strip the 8 build/CLI-only keys that `workerd` itself rejects.** A live probe on
      `workerd 2026-12-23` confirmed all of these fail with `rc=1 unknown field` when present in
      `wrangler.json`: `rules`, `limits`, `dev`, `placement`, `build`, `find_additional_modules`,
      `tsconfig`, `minify`. Remove them in CI (they are Wrangler build settings, not runtime
      config). The stager also rejects them up front with a named `WranglerJsonInvalid` error.
- [ ] **Map `secrets` → Kubernetes Secret refs.** `workerd` accepts a top-level `secrets` key, but
      `kworkerd` deliberately excludes it (architecture invariant: no secrets in `wrangler.json`,
      Git, OCI artifacts, node disk, or the bucket). Use:
  - `spec.env.secretsStoreRefs` — native workerd Secrets Store (`await env.MY_SECRET.get()`);
    injected as bare `<NAME>` env vars into the workerd container, never written to `wrangler.json`.
    Requires `compatibility_date >= 2024-04-03` when `secrets_store_secrets` is non-empty.
  - `spec.env.secretRefs` — synchronous `env.MY_SECRET` strings merged into `vars` inside the
    pod-local RAM-backed `/app` volume (`medium: Memory`).
- [ ] **Check `compatibility_date` floors.** General floor: `MinCompatibilityDate = "2021-11-03"`.
      With a non-empty `secrets_store_secrets` array: `MinSecretsStoreCompatibilityDate = "2024-04-03"`
      (enforced by the stager, no RPC-flag exception). There is **no** `MaxCompatibilityDate` in
      `kworkerd` — the pinned `workerd` binary enforces its own ceiling (today UTC and its
      built-in maximum, `2027-01-06` on `workerd 2026-12-23`), surfacing rejections as
      `WorkerdCrashLoop`.
- [ ] **Know the exact allowed key set (27 keys).** 19 cluster-supported keys (`$schema`, `name`,
      `main`, `compatibility_date`, `compatibility_flags`, `vars`, `durable_objects`, `exports`,
      `migrations`, `kv_namespaces`, `r2_buckets`, `triggers` (only `crons`, 5-field strings),
      `queues`, `workflows`, `d1_databases`, `secrets_store_secrets`, `ratelimits`, `assets`,
      `no_bundle`) plus 8 deploy-only keys `workerd` ignores with a warning (`observability`,
      `account_id`, `workers_dev`, `preview_urls`, `routes`, `route`, `upload_source_maps`,
      `logpush`). Anything else fails staging; known Cloudflare-only keys are named in stderr,
      unknown keys are never echoed (closed allowlist, secrets hygiene).
- [ ] **`assets.directory` trailing `/` is normalized.** `12.2` cleanly strips a single trailing
      slash (`"public/"`, `"./public/"` → `public`) in the staged canonical config. Note: `assets`
      is **not supported for inline Workers** — use OCI mode for static assets.
- [ ] **Read the `R9` egress boundary before designing service-to-service calls.** In
      `wrangler.json` mode, upstream `workerd` blocks outbound `fetch()`/`connect()` to loopback
      and RFC 1918 destinations and rejects `services` (Service Bindings). See
      [r9-private-egress-spike.md](r9-private-egress-spike.md) for workarounds.

---

## 2. Feature Parity & Gap Matrix

Verified against the stager allowlist ([`internal/stager/wrangler.go`](../internal/stager/wrangler.go))
and live probes on `workerd 2026-12-23`.

| `wrangler.json` key | `kworkerd` `v0.3.0` status | Notes / mapping |
| :--- | :--- | :--- |
| `vars` | Supported | Overlay per environment via `spec.env.vars` / `configMapRefs` / `secretRefs` |
| `durable_objects` | Supported | SQLite classes; state under `<prefix>/v1/do/`; graceful handoff on rollout (`clusterStopTimeoutMs`) |
| `migrations` | Supported | `new_sqlite_classes` / `new_classes` tags applied by `workerd` itself |
| `kv_namespaces` | Supported, with caveat | Reads can be up to `cacheTtl` (60 s default) stale in cluster mode |
| `d1_databases` | Supported | SQLite-backed; state persists under the Worker's bucket prefix |
| `r2_buckets` | Supported | Objects persist under the Worker's bucket prefix; attach an abort-incomplete-multipart lifecycle rule |
| `queues` | Supported | Producer/consumer bindings inside the same cluster |
| `workflows` | Supported | State under the Worker's bucket prefix |
| `triggers.crons` | Supported | Only `crons`; each entry must be a 5-field cron string; other `triggers` fields rejected |
| `ratelimits` | Supported, with caveat | Limits count **per pod**, not per cluster — size limits accordingly |
| `secrets_store_secrets` | Supported | Needs `compatibility_date >= 2024-04-03` (non-empty array); pair with `spec.env.secretsStoreRefs` |
| `assets` | Supported (OCI mode only) | `assets.directory` trailing `/` normalized; rejected for inline Workers |
| `compatibility_date` / `compatibility_flags` | Supported | Floor `2021-11-03` (`2024-04-03` with Secrets Store); no `kworkerd` upper bound — the `workerd` binary enforces its own ceiling |
| `main`, `name`, `no_bundle`, `exports`, `$schema` | Supported / enforced | `name` is forced to `metadata.name`; OCI mode requires `no_bundle: true` + `compatibility_date` |
| `observability`, `account_id`, `workers_dev`, `preview_urls`, `routes`, `route`, `upload_source_maps`, `logpush` | Accepted, ignored by `workerd` with a warning | Deploy-only keys; harmless to leave in CI-generated configs |
| `secrets` | **Excluded by `kworkerd`** (accepted by `workerd`) | Map to `spec.env.secretsStoreRefs` (Secrets Store) or `spec.env.secretRefs` (sync strings) |
| `rules`, `limits`, `dev`, `placement`, `build`, `find_additional_modules`, `tsconfig`, `minify` | **Rejected by `workerd` itself** (`rc=1 unknown field`, probed on 2026-12-23) | Strip in CI; Wrangler build/CLI settings, not runtime config |
| `services` (Service Bindings) | **Not supported** (`R9`) | Rejected (`rc=1 unknown field` on 2026-12-23); see [r9-private-egress-spike.md](r9-private-egress-spike.md) |
| `hyperdrive`, `ai`, `vectorize`, `browser`, `send_email`, `pipelines`, `vpc_services` | Not supported | Cloudflare-platform-only bindings; no `workerd` cluster-mode equivalent; rejected by the stager |
| `tail_consumers`, `site`, `wasm_modules`, `text_blobs`, `data_blobs` | Not supported as keys | Rejected by the stager; ship Wasm/assets inside the OCI bundle per upstream module resolution (verify against the pinned `workerd`) |
| `analytics_engine_datasets`, `mtls_certificates`, `containers`, `worker_loaders`, `dispatch_namespaces`, `images` | Not supported | Cloudflare-platform-only; rejected by the stager |
| `env`, `define`, `zone_id`, `custom_domains`, `workers_dev_domain`, `alias`, `base_dir`, `keep_vars`, `jsx_*`, `legacy_env`, `node_compat`, `preserve_file_names`, `unsafe`, `version_metadata`, `cloudchamber`, `jurisdiction`, `compatibility_flag`, `main_module` | Not supported | Wrangler-CLI/deploy keys; resolve or strip in CI; rejected by the stager |
| Outbound `fetch()`/`connect()` to loopback / RFC 1918 | **Blocked by upstream `workerd`** in `wrangler.json` mode (`R9`/`D18`) | Public-IP-only egress; `HTTP_PROXY`/`HTTPS_PROXY` exist but the proxy must block non-public IPs — see the [spike note](r9-private-egress-spike.md) |
| In-cluster `ClusterIP` calls between Workers | Not possible directly | Use a public/TLS edge hairpin with auth, or merge tightly coupled routes into one Worker bundle (workarounds in the spike note) |

---

## 3. Data Migration Notes (Honest Boundaries)

There is **no magic online live-sync from the Cloudflare cloud** into a `kworkerd` cluster.
`workerd` cluster state lives exclusively in your object-storage bucket under
`<ClusterStore.spec.bucket>/<namespace>/<worker>/v1/` (leases under `v1/nodes/`, Durable Objects
under `v1/do/`, telemetry under `v1/services/telemetry/`). Plan every migration as an
**export → transform → import → cutover** project with a maintenance window:

- **KV (`kv_namespaces`):** export keys/values from Cloudflare with the Wrangler CLI KV bulk
  operations or the REST API in CI, then import by writing
  through a temporary migration Worker holding the same `kv_namespaces` binding (or your own
  S3-side tooling if you manage the underlying store). Remember cluster-mode reads can be up to
  `cacheTtl` (60 s default) stale — quiesce writes before cutover and re-verify after.
- **D1 (`d1_databases`):** export a SQL dump (`npx wrangler d1 export`) and restore it through a
  one-off migration Worker bound to the target `d1_databases` database. D1 state in cluster mode
  persists under the Worker's bucket prefix, so the stop-all backup/restore runbook in §4 also
  covers it.
- **R2 (`r2_buckets`):** copy objects with `aws s3 sync` / `rclone` between the Cloudflare R2
  bucket and your self-hosted S3 (or re-write them through a migration Worker bound to
  `r2_buckets`). Object metadata (custom headers, storage class) needs explicit mapping — verify
  a sample before the full copy.
- **Durable Objects:** DO state (SQLite + logs/snapshots under `v1/do/`) is **not** portable from
  Cloudflare's cloud — there is no export API for DO storage. Re-create DO state by replaying
  events through your application, or accept a fresh start and migrate lazily on first access.
  Within `kworkerd`, DO state *is* covered by the §4 bucket backup/restore (same prefix, same
  cluster key material — keep `kworkerd-hmac-key` and the Worker name/namespace stable).
- **Secrets:** never migrate secrets through `wrangler.json` or the bucket. Re-create them as
  Kubernetes Secrets and reference them via `spec.env.secretsStoreRefs` / `spec.env.secretRefs`.

---

## 4. Stop-All `<prefix>/v1/` Backup & Restore Runbook

> **Validation status:** this procedure is compiled from the verified controller semantics
> (`/scale` subresource, `status.bucketPrefix`, `deletionPolicy`) and the operations runbook in
> [operations.md §4/§6](operations.md). The S3 `<prefix>/v1/` list/backup/delete/restore round-trip
> was verified against live RustFS (`probe-12-rustfs-backup-v2.log`,
> `rustfs_backup_restore_ok=yes objects=2 prefix=bkp-ns/bkp-wk/v1/`); treat the exact wait timings
> below as conservative starting points and confirm them on your storage backend before relying on
> this in production.

**Prerequisites**

- `spec.storage.deletionPolicy: Retain` (the default) on every Worker — `Purge` deletes bucket
  objects under `status.bucketPrefix` on Worker deletion; you do not want that during backup.
- Bucket object versioning and soft delete **disabled** (workerd renews pod leases every few
  seconds; versioning would explode object counts and break conditional-write semantics).
- `kubectl` with permission to `scale` Workers and read their status; S3/GCS CLI credentials with
  read (backup) or write (restore) access to the bucket.

**Backup (stop-all, consistent)**

```bash
# 0. Pause HPA and GitOps auto-sync for the target Workers; record desired replicas.
kubectl -n <ns> get worker <name> -o jsonpath='{.spec.runtime.replicas}'; echo
kubectl -n <ns> get worker <name> -o jsonpath='{.status.bucketPrefix}'; echo
#    → e.g. s3://my-bucket/cluster-home/<ns>/<name>/   (workerd writes under .../v1/)

# 1. Scale every target Worker to 0 via the /scale subresource (sets spec.runtime.replicas: 0).
#    GitOps alternative: set spec.runtime.replicas: 0 in the manifest and sync.
kubectl -n <ns> scale worker <name> --replicas=0

# 2. Wait until the managed Deployment reports 0 replicas and no workerd pods remain.
kubectl -n <ns> get deployment <name> -o jsonpath='{.status.replicas}'; echo   # → 0
kubectl -n <ns> get pods -l app.kubernetes.io/managed-by=kworkerd,app.kubernetes.io/component=workerd
#    → "No resources found" (do not rely on status.phase == Suspended alone)

# 3. Wait for bucket leases to expire: with all writers gone, no new objects may appear
#    under <prefix>/v1/nodes/. List twice ~60 s apart and confirm the object set is stable
#    (workerd renews leases every few seconds while a pod lives; after the last pod exits,
#    leases simply age out). Also re-confirm versioning/soft-delete are disabled.

# 4. Sync the whole <prefix>/v1/ tree to your backup target.
#    S3 (path-style against a custom endpoint, e.g. RustFS/MinIO):
aws s3 sync \
  --endpoint-url https://s3.home.arpa:9000 \
  s3://my-bucket/cluster-home/<ns>/<name>/v1/ \
  ./backup/<ns>/<name>/v1/
#    AWS proper (virtual-hosted) omit --endpoint-url; add --no-verify-ssl only in dev.
#    GCS (gs:// stores):
gcloud storage rsync --recursive \
  gs://my-bucket/cluster-home/<ns>/<name>/v1/ \
  ./backup/<ns>/<name>/v1/
```

**Restore (to the exact same prefix, Worker still at 0)**

```bash
# 1. Confirm the Worker is still scaled to 0 (step 2 checks above still pass) and that
#    spec.storage.deletionPolicy is Retain.
# 2. Sync the backup back into the SAME <bucket>/<namespace>/<worker>/v1/ prefix
#    (status.bucketPrefix is pinned — never restore into a different prefix or a renamed Worker).
aws s3 sync \
  --endpoint-url https://s3.home.arpa:9000 \
  ./backup/<ns>/<name>/v1/ \
  s3://my-bucket/cluster-home/<ns>/<name>/v1/
#    GCS: gcloud storage rsync --recursive ./backup/<ns>/<name>/v1/ gs://my-bucket/.../v1/

# 3. Scale back up to the recorded replica count.
kubectl -n <ns> scale worker <name> --replicas=<recorded>

# 4. Verify fleet health and DO state:
kubectl -n <ns> get worker <name>   # Ready=True, readyReplicas == desiredReplicas
kubectl -n <ns> get worker <name> -o jsonpath='{.status.conditions[?(@.type=="Ready")]}'
#    Then exercise the application: hit the Worker's HTTP endpoint (:80 → :8787 via the
#    managed Service <name>) and confirm DO-backed state (counters, stored keys) survived —
#    e.g. a DO counter must return the pre-backup value, not 0.
```

**Rules that keep this safe**

- Restore **only** into the exact pinned `status.bucketPrefix` of the same Worker
  (same namespace + name). A renamed/recreated Worker gets a different prefix and will not see
  the restored state.
- Keep `kworkerd-hmac-key` (in `--system-namespace`, default `kworkerd-controller`) intact across
  backup/restore — it keys `sourceDigest` and cluster material; losing it rolls every fleet once
  (see [operations.md §2](operations.md)).
- Never run a backup while any replica is serving: leases renew every few seconds and the copy
  would be inconsistent.
- Telemetry files under `v1/services/telemetry/` are append-only and never deleted by workerd —
  exclude them from restores if you only care about state, and attach a bucket lifecycle rule
  scoped strictly to `*/v1/services/telemetry/*` (never `*/v1/nodes/*` or `*/v1/do/`).

---

## 5. OTel `service.name` Note

`workerd 2026-12-23` **ignores** `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES`: the exported
`service.name` is always the **`Worker.metadata.name`**. To get meaningful per-namespace /
per-environment service identity in your collector:

- Run an OpenTelemetry Collector with the **`k8sattributes` processor** in front of your backend
  and let it enrich spans with `k8s.namespace.name`, `k8s.pod.name`, etc. (recommended), or
- give each environment a **distinct Worker name**, or
- attach **per-namespace headers** via `spec.runtime.telemetry.otlpHeadersSecretRef` (a
  same-namespace Secret injected as `OTEL_EXPORTER_OTLP_HEADERS`) so your collector can route or
  tag by header.

Configure the sink with `spec.runtime.telemetry`: `mode: off | bucket | otlp` (choose at most
one — setting both bucket and OTLP makes `workerd` refuse startup), `otlpEndpoint`,
`otlpProtocol` (`http/protobuf` default, or `http/json`), and `tracesSampleRatio` (e.g. `"0.05"`;
100 % sampling adds measurable event-loop CPU overhead). Bucket mode writes gzipped NDJSON under
`<prefix>/v1/services/telemetry/{traces,logs}/`.
