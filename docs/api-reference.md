# API Reference (`kworkerd.io/v1alpha1`)

This document defines the top-down API contract for `kworkerd.io/v1alpha1` against [`cloudflare/workerd`](https://github.com/cloudflare/workerd) cluster mode (`--experimental --cluster-addr`).

Authoritative OpenAPI v3 schemas live in:
- [api/kworkerd.io/v1alpha1/kworkerd.io_clusterstores.yaml](../api/kworkerd.io/v1alpha1/kworkerd.io_clusterstores.yaml), generated from the Go types under `api/v1alpha1/`
- [api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml](../api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml), generated from the same types

---

## 1. Resource Summary

| Kind | Scope | Plural / Short | Subresources | Purpose |
| :--- | :--- | :--- | :--- | :--- |
| `ClusterStore` | Cluster | `clusterstores` / `cstore` | `status` | Reusable object-storage backend (`s3://` with conditional writes or `gs://`) + auth mode + namespace policy |
| `Worker` | Namespaced | `workers` / `wk` | `status`, `scale` | Single `workerd` cluster rooted at `<bucket>/<ns>/<name>/`, auto-generated `WORKERD_CLUSTER_KEY`, RAM-staged `/app`, ClusterIP `Service` (`:80 -> :8787`), managed `NetworkPolicy` (`:7000` + `:8787`), and `PDB` |

---

## 2. `ClusterStore` Spec & Status

| Field | Required | Default | Semantics |
| :--- | :--- | :--- | :--- |
| `spec.bucket` | Yes | — | **Immutable** base URI (`s3://` or `gs://`, 3–63 char lowercase bucket name, optional per-cluster base prefix, no `..`, no trailing `/`). Upstream `workerd` requires conditional writes (`If-None-Match: *` + `If-Match` for `s3://`, native generation preconditions for `gs://` — never GCS's S3-compatible API). Disable object versioning and soft delete on the bucket. |
| `spec.endpoint` | No | — | Custom S3-compatible endpoint URL passed as `AWS_ENDPOINT_URL` (`s3://` only; userinfo `user:pass@` forbidden) |
| `spec.region` | No | — | S3 storage region passed as `AWS_REGION` (`s3://` only; e.g. `us-east-1`, `auto` for R2; `workerd` defaults to `us-east-1`) |
| `spec.caBundleConfigMapRef` | No | — | `{ name, namespace, key? (default ca.crt) }` custom CA PEM bundle for private `s3://` TLS endpoints (projected into `<worker>-store-ca` for each bound `Worker` and wired via `SSL_CERT_FILE`, honored by `workerd`'s `rustls-platform-verifier`). Must reside in `--credentials-secret-namespace`. |
| `spec.credentialsSecretRef` | No | — | `{ name, namespace }` static credentials Secret (must reside in `--credentials-secret-namespace`, default `kworkerd-system`). **One `ClusterStore` using a shared Secret = one trust domain.** Omit for per-namespace **EKS Pod Identity** or **Workload Identity Federation for GKE** on `Worker.spec.runtime.serviceAccountName` (`workerd` does **not** support AWS IRSA or EC2 instance profiles). |
| `spec.isDefault` | No | `false` | Default store for newly created `Worker`s omitting `storeRef` (pinned in `Worker.status.storeName` at bind time) |
| `spec.allowedNamespaces` | No | `from: All` | `All` or `Selector` (non-empty `matchLabels` / `matchExpressions` required, at most 64 entries in each, and at most 64 values per expression; fails closed if misconfigured) |

### Provider Credential Secret Keys (`credentialsSecretRef`)

| Bucket Scheme | Required / Optional Keys | Pod Injection |
| :--- | :--- | :--- |
| `s3://` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, optional `AWS_SESSION_TOKEN` | Projected into the key `credentials` of the `Secret` `<worker>-store-creds` of each bound `Worker`, as `NAME=value` lines, and mounted as `AWS_CREDENTIALS_FILE` (`workerd` auto-reloads on Kubernetes Secret swap without pod restarts) |
| `gs://` | `GOOGLE_APPLICATION_CREDENTIALS_JSON` (`"type": "service_account"` JSON key) | Projected into the key `credentials` of the `Secret` `<worker>-store-creds` of each bound `Worker`, mounted read-only at `/var/run/kworkerd/gcp/credentials.json` + `GOOGLE_APPLICATION_CREDENTIALS` env var (rolling restart on key rotation) |

**What is projected.** The controller projects the documented keys of the source and no other: a source `Secret` that holds any other key cannot be used, and the store reports `CredentialsInvalid` (section 2). For `s3://` one line break at the end of a value is removed and a line break inside one is refused; an empty `AWS_SESSION_TOKEN` is left out. The projections are the `Secret` `<worker>-store-creds` and the `ConfigMap` `<worker>-store-ca`, in the namespace of the `Worker`, which owns them and whose deletion removes them. Both carry the annotation `kworkerd.io/revision`, a digest of the references of the sources and of their `UID` and `resourceVersion` and of no value. On the `Deployment` pod template, `s3://` credential rotations are deliberately **not** annotated because `workerd` auto-reloads `AWS_CREDENTIALS_FILE` on atomic rename without restarting; `gs://` credential rotations are annotated as `kworkerd.io/store-creds-revision`, and CA bundle rotations are annotated as `kworkerd.io/store-ca-revision` (hashed independently from `s3://` credentials so rotating an S3 key does not roll pods that also mount a CA bundle). A projection is written in the reconcile that binds the `Worker`, refreshed on Watch events from the leader-only `PartialObjectMetadata` `RefCache` (requeued on `--store-probe-interval` only while refused or foreign), and removed when the store holds no credentials or no CA bundle, when the namespace of the `Worker` is no longer admitted by the store, and when the store is terminating or gone.

**Objects under a reserved name.** The names of the projections (`<worker>-store-creds` and `<worker>-store-ca`) are reserved, and the controller never modifies or adopts a foreign or unowned object under those names. Before writing either projection, the controller probes both names via `PartialObjectMetadata` (zero Secret `.data` decoded into controller memory) and creates missing objects with `Create` (`AlreadyExists` retries) or updates managed, Worker-controlled objects via an atomic `UID`+`resourceVersion`-preconditioned `JSONPatch` (preserving non-`kworkerd` user labels and annotations while replacing `/data`). Any foreign or unowned `Secret` or `ConfigMap` — including a labeled-but-unowned object, an immutable `Secret`, a `Secret` of another type, or a `ConfigMap` with `binaryData` — is left untouched and reported as `Ready=False/ForeignObject`; the projection is written once an operator removes the object. A managed, Worker-controlled `Secret` that is `immutable` or of another type reports `Ready=False/ImmutableFieldMismatch`.

### `ClusterStore` Status & Conditions

- `status.phase`: `Pending` | `Ready` | `Degraded`
- `status.workerCount`: the number of `Worker`s that reference the store, by a pinned `status.storeName` or by `spec.storage.storeRef`, each counted once. It is the count that holds the finalizer below.
- `status.lastProbedAt` is not written in `v1alpha1` (decision recorded in Block 3 Step 3.2): a field that changes on every probe would write the status once per interval and wake every `Worker` of the store. It stays empty.
- `BucketReachable`: `True` when the probe of the controller confirmed that `<spec.bucket>` honours the conditional writes `workerd` needs. The probe runs only in static `credentialsSecretRef` mode; in Workload Identity mode the condition is `Unknown` with `Reason: ProbedByWorkloadPods`, since every `workerd` pod runs its built-in conditional-write storage test on startup. The probe makes six requests on one object under `<spec.bucket>/_kworkerd-probe/`, four that must succeed and two that a server that ignores the conditional headers would answer as the first: a read, a create-or-compare-and-swap write, a create-only write on the object that now exists (which must be refused), a write on an ETag or a generation that is not the current one (which must be refused), a write that replaces the object under its ETag or generation, and a delete under the final one. It leaves nothing behind. A `401` or `403` at any step is `Unknown` with `CredentialsInvalid`: the bucket refused the credentials. Any other answer, a server that does not answer, or a refused precondition is `False` with `BucketUnreachable`, and the message names the step that failed. The probe runs again every `--store-probe-interval` (60 seconds by default) and whenever the spec, the Secret, or the CA bundle of the store changes.
- `Ready`: `True` when the store is the only default (or not a default) and, in static `credentialsSecretRef` mode, `BucketReachable=True`; in Workload Identity mode it is `True` as soon as the store is the only default or not a default. `False` with `AmbiguousDefaultStore` when two or more stores are the default (a store under deletion counts), `False` with the reason of `BucketReachable` otherwise. Before any request to the bucket, the controller reads the Secret and the ConfigMap the store name: a reference outside `--credentials-secret-namespace`, a missing object, a `Secret` of the type `kubernetes.io/service-account-token`, an empty value, a key the provider needs and the `Secret` lacks, a service-account key that does not parse, or a key of the CA bundle that holds no PEM certificate is `False` with `CredentialsInvalid` (`BucketReachable` is then `Unknown` with the same reason) and makes no request. An `http` endpoint without `--allow-http-bucket-endpoints` is `BucketUnreachable` and makes no request either. No value of the `Secret` reaches a condition or a log line.
- The author of a `ClusterStore` chooses the `Secret` and the `ConfigMap` it names, and the controller reads them wherever they live in the namespace of the credentials: the right to create a `ClusterStore` is the right to read that namespace, and only those who may read it may create one.
- Protected by the finalizer `kworkerd.io/in-use` while any `Worker` references the store, by `spec.storage.storeRef` or by a pinned `status.storeName`. The finalizer is claimed in one request that also proves that the store is not being deleted, so a `Worker` never binds to a store under deletion: such a `Worker` reports `StoreReady=False` with `StoreTerminating` and stays unbound. A store under deletion stays until no `Worker` references it; a `Worker` whose `storeRef` names it holds it until that `Worker` is deleted. A store named only by the `storeRef` of `Worker`s that never bound carries no finalizer, so its deletion is not blocked, and those `Worker`s then report `StoreNotFound`. While the controller is down a store keeps its finalizer; an operator who decides that the references are stale removes the finalizer by hand, and the `Worker`s then report `StoreNotFound`.
- A bound `Worker` is never re-pinned: `status.storeName` and `status.bucketPrefix` stay as they were pinned. A pinned store that was created again must have the bucket of the pinned prefix; one with another bucket is `StoreMismatch` on the `Worker`. One interleaving is not closed: a `Worker` without `storeRef` that claimed a default store just before its deletion began, and was pinned just after the store controller decided that nothing references the store, ends pinned to a store that is gone. It reports `StoreNotFound` and keeps its `status.bucketPrefix`; a `ClusterStore` created again with that name and bucket restores it.

`ClusterStore.metadata.name` follows the rule of `Worker.metadata.name` in §3: a lowercase RFC 1035 label of at most 50 characters, because the name is written as a label value and into `status.storeName`.

---

## 3. `Worker` Spec

`Worker.metadata.name` must be a lowercase RFC 1035 label of **at most 50 characters** (`^[a-z]([a-z0-9-]{0,48}[a-z0-9])?$`) so all managed resource names (`Service`, `Deployment`, `PDB`, `NetworkPolicy` `-cluster`, `Secret` `-cluster-key` / `-store-creds`, `ConfigMap` `-source` / `-env` / `-store-ca`, deterministic `-purge` Job, and `wrangler.json` `name`) fit cleanly within Kubernetes' 63-character label/name limits without truncation.

Worker bindings (`durable_objects`, `exports`, `migrations`, `kv_namespaces`, `d1_databases`, `r2_buckets`, `queues`, `workflows`, `triggers`, `secrets_store_secrets`, `ratelimits`, `assets`, `compatibility_date`, `compatibility_flags`) stay in native `wrangler.json` / `wrangler.jsonc`.

> **Upstream `workerd` cluster compatibility note:** With `--experimental` (always passed by the operator), a `wrangler.json` joined with `--cluster-addr` supports Durable Objects, Facets, KV, D1, R2, Queues, Workflows, Cron Triggers, Static Assets, Cache API, Secrets Store, and Rate Limits (`kv_namespaces` and `queues` cluster support requires recent `workerd` builds / `main`). Cluster caveats: a KV read can be up to `cacheTtl` (60s by default) stale on a pod that read the key before, KV values over 64 KiB live in the cluster's bucket, `ratelimits` count in memory per pod and reset on restart, and `queues` producers on each pod send to shards of their own. Any other Wrangler field (`env`, `define`, `rules`, `ai`, `containers`, `services`, `worker_loaders`, `zone_id`, `secrets`) is rejected by the stager with `WranglerJsonInvalid`, and `wrangler.toml` is not supported. The 8 deploy-only Cloudflare keys (`observability`, `account_id`, `workers_dev`, `preview_urls`, `routes`, `route`, `upload_source_maps`, `logpush`) are left in place and ignored by `workerd` with a warning.

### 3.1 `spec.source` (Required; exactly one variant; zero in-cluster `esbuild`)

Both variants require `"no_bundle": true` and are staged by a locked-down `initContainer` into a pod-local RAM-backed `emptyDir` (`medium: Memory`) mounted read-only at `/app` inside the operator-managed `docker.io/cloudflare/workerd` container. Updates roll out via Kubernetes `Deployment` rolling updates (`maxSurge: 1, maxUnavailable: 0`).

| Variant | Fields | Semantics |
| :--- | :--- | :--- |
| `spec.source.oci` *(recommended)* | `reference` (req, `@sha256:...`), `subPath`, `pullSecretRefs[]` | Digest-pinned OCI image (`FROM scratch`) or ORAS artifact containing pre-bundled ESM JS/Wasm, optional assets, and `wrangler.json` / `wrangler.jsonc` with `"no_bundle": true` and `compatibility_date` (stager enforces `name=<metadata.name>` in both inline and OCI modes). `subPath` allows hidden/underscore dirs (e.g. `.open-next`, `_worker`) while forbidding `.` / `..` segments. |
| `spec.source.inline` | `code` (req, `1..65536` bytes), `wranglerJson` (opt, `2..16384` bytes); the API server counts the size in UTF-8 bytes | Single-file ESM JavaScript materialized into `<name>-source` and staged offline to `/app/index.js` + optional native `wrangler.json` string (enforced `name=<metadata.name>`, `main="index.js"`, `no_bundle=true`, deterministic operator-pinned `compatibility_date` if omitted). No TypeScript transpilation or `esbuild`. Inline source edits update `<name>-source` and roll pods via the `kworkerd.io/reconciled-revision` pod-template annotation (controller-keyed HMAC over source and image refs). |

### 3.2 `spec.storage` (Optional; `default: {}`)

Every Worker is rooted strictly at `<ClusterStore.spec.bucket>/<metadata.namespace>/<metadata.name>/` (`status.bucketPrefix` keeps the trailing `/` for `Purge`; `WORKERD_CLUSTER_BUCKET` trims the trailing `/` because `workerd` appends `/v1/deploy/catalog.json` directly and S3 rejects `//` with `400 InvalidArgument`; `workerd` stores all cluster data under `v1/` within this prefix).

| Field | Default | Semantics |
| :--- | :--- | :--- |
| `spec.storage.storeRef` | Cluster default | The name of a `ClusterStore`. The field keeps the syntax of a DNS subdomain (lower-case letters, digits, `-`, and `.`, at most 253 characters), while a `ClusterStore` name is itself held to the 50-character label rule of §2, which the API server does not repeat on `storeRef`: a `storeRef` that cannot be the name of a `ClusterStore` is reported as `StoreNotFound`. Two ways to set it, in this order: at creation; or later, while `status.storeName` is still unset. Once the controller pins `status.storeName`, the field cannot be set any more; once it is set, it cannot be changed or removed. When it is omitted at creation, the controller resolves the cluster default and pins it in `status.storeName`. |
| `spec.storage.deletionPolicy` | `Retain` | `Retain` preserves bucket objects; `Purge` scales the fleet to `0`, waits for pods to terminate, and deletes objects strictly under `status.bucketPrefix` via an isolated purge `Job` (escape annotation: `kworkerd.io/skip-purge-on-delete: "true"`). |

### 3.3 `spec.env` (Optional — Worker `vars` & Native Secrets Store Overlay)

| Field | Semantics |
| :--- | :--- |
| `spec.env.vars` | Non-secret `map<string, string>` merged into `/app/wrangler.json` `vars` (RAM-backed `tmpfs`); every key must be a valid binding name |
| `spec.env.configMapRefs[]` | Same-namespace `ConfigMap`s (`{ name, optional?, prefix?, keys?: [{ key, as? }] }`) merged into `/app/wrangler.json` `vars` (RAM-backed `tmpfs`) |
| `spec.env.secretRefs[]` | Same-namespace `Secret`s (`{ name, optional?, prefix?, keys?: [{ key, as? }] }`) merged into `/app/wrangler.json` `vars` inside the pod's RAM-backed `tmpfs` (for Workers reading synchronous `env.MY_SECRET` strings; values never touch node disk or the bucket) |
| `spec.env.secretsStoreRefs[]` | *(Recommended for secrets)* Same-namespace `Secret`s (`{ name, optional?, prefix?, keys?: [{ key, as? }] }`) injected directly into the `workerd` container as **bare `<NAME>`** env vars (1:1 upper-cased, non-alphanumerics replaced by `_`, no collapsing or trimming; upstream `workerd 2026-12-17` removed the `WORKERD_SECRET_` prefix) for native `wrangler.json` `secrets_store_secrets` bindings (`await env.MY_SECRET.get()`). Never written to `wrangler.json`, disk, or the bucket. The controller rejects colliding normalized names (e.g. `api-token` and `api_token` both map to `API_TOKEN`), leading-digit names (rejected by Kubernetes `1.28.3`), and reserved operator/runtime names (`WORKERD_*`, `AWS_*`, `GOOGLE_*`, `AZURE_*`, `OTEL_*`, `SSL_*`, `POD_*` [defensive reservation for `POD_IP`], `ECS_*`, `LD_*`, `KUBERNETES_*`, `GLIBC_*`, `MALLOC_*`, `RUST_*`, `V8_`, proxy/loader/glibc vars) with `BindingNameConflict`. Bindings need `compatibility_date >= 2024-04-03` (enforced strictly by the stager with no `rpc`-flag exception). The namespace is the trust boundary: static guards block `kworkerd-hmac-key` (in `--system-namespace`) and the referencing Worker's own `<name>-cluster-key`/`<name>-store-creds`, and `direct.Get` blocks any `kubernetes.io/service-account-token` or kworkerd-managed Secret (matching `app.kubernetes.io/managed-by: kworkerd` OR a `Worker` `ownerReference`, including sibling Workers' Secrets). Rotating a referenced `Secret`'s value rolls pods via `UID`+`resourceVersion` digests and the cluster-wide value-stripping `RefCache`. |

`vars` overlay precedence: `wrangler.json` `vars` < `configMapRefs` < `vars` < `secretRefs`.

Each reference list is a list keyed by `name`, and each `keys` list is a list keyed by `key`: the API server rejects a second entry with the same key. The same holds for `spec.source.oci.pullSecretRefs` and `spec.runtime.imagePullSecrets`.

Import rules: every key of `vars` and every resulting `vars` key must be a valid Worker binding name (`^[A-Za-z_][A-Za-z0-9_]*$`); the API server checks the former, the stager checks the latter. `prefix` uses literal concatenation (`prefix + name`, no implicit separator, matching Kubernetes `envFrom.prefix`). Keys containing characters disallowed in binding names (such as `api-token` or `db.url`) must be renamed with `keys[].as` (`prefix` alone preserves those characters), otherwise staging fails. Absent `optional: true` `configMapRefs`/`secretRefs` are omitted from `<name>-env` and `Deployment` volumes until created and validated by `resolveWorkerRefs`; if a previously valid mounted ref is later deleted and recreated as a service-account token or kworkerd-managed object, the controller reports `InvalidResources` and leaves the existing `Deployment` frozen until an operator removes or fixes the reference. A binding name produced twice within one precedence level fails staging as well; a higher level overrides a lower one.

### 3.4 `spec.runtime` (Optional; `default: {}`)

| `Worker` Field | Default | Maps To (`workerd` / Kubernetes) |
| :--- | :--- | :--- |
| `spec.runtime.replicas` | `2` | `Deployment` replicas via `/scale` (HA + zero-downtime Durable Object handoff; set `1` for dev or `0` to suspend; always attach HPA to the `Worker` `/scale` subresource — never the `Deployment` directly — and configure GitOps `ignoreDifferences` / field-manager ownership on `.spec.runtime.replicas`) |
| `spec.runtime.serviceAccountName` | — | Zero-RBAC `ServiceAccount` in the `Worker`'s namespace for `workerd` pods and purge Jobs (`automountServiceAccountToken: false`; EKS Pod Identity or GKE Workload Identity). The namespace is the trust boundary for which `ServiceAccount`s a `Worker` may bind; `serviceAccountName` is checked via `direct.Get` (`ReferenceNotFound` if absent, retried on `--store-probe-interval` without a watch) and only its `UID` enters `sourceDigest` so same-name replacement rolls pods while harmless metadata edits do not |
| `spec.runtime.imagePullSecrets` | — | Pull secrets for private operator `workerd` / staging images |
| `spec.runtime.runtimeClassName` | — | Optional Kubernetes `RuntimeClass` (e.g. `gvisor`, `kata`) for untrusted code or high-isolation workloads (`workerd` is not a hardened sandbox; intentionally omitted on purge `Job`s, which run only the operator-owned distroless stager) |
| `spec.runtime.resources` | `req: 100m/256Mi, lim: 1/512Mi` | Compute `requests` / `limits` on `workerd` containers (each instance executes JS on 1 CPU core; scale replicas for more cores; default limits apply only when omitted and not exceeded by user requests; memory limit must be `>= appDirSizeLimit + 64Mi`) |
| `spec.runtime.stageResources` | `req: 50m/64Mi, lim: 500m/256Mi` | Optional compute `requests` / `limits` on the bundle staging `initContainer` (memory limit must be `>= appDirSizeLimit + 32Mi`) |
| `spec.runtime.workDirSizeLimit` | `1Gi` | `emptyDir.sizeLimit` for `--data-dir=/data` (local DO/D1/Workflows SQLite + Cache API state) |
| `spec.runtime.appDirSizeLimit` | `128Mi` | RAM-backed `emptyDir` (`medium: Memory`) `sizeLimit` for staged `/app` bundle (tmpfs contents occupy memory for the pod's lifetime) |
| `spec.runtime.terminationGracePeriodSeconds` | `45` (`min: 15`) | Pod drain timeout; CEL enforces `>= (shutdownDelayMs + clusterStopTimeoutMs) + 5s` |
| `spec.runtime.podAnnotations` / `nodeSelector` / `tolerations` | — | Standard pod metadata & scheduling controls (`nodeSelector` and `tolerations` also apply to `Purge` Jobs) |
| `spec.runtime.networkPolicy.httpIngressFrom[]` | *(unrestricted `:8787`)* | Optional `NetworkPolicyPeer` allowlist scoping HTTP port `:8787` in managed `NetworkPolicy/<name>-cluster` (cluster RPC `:7000` is always restricted strictly to fleet pods). Omitted (`nil`) allows all sources to `:8787`; explicit `[]` denies all HTTP ingress by omitting the `:8787` rule; opt out of the managed policy entirely with `--disable-managed-network-policy` (transfers `:7000` isolation to the operator). At most 64 peers, each selector with at most 64 `matchExpressions` and at most 64 `values` per expression |
| `spec.runtime.workerd.shutdownDelayMs` | `20000` (`0..300000`) | `WORKERD_SHUTDOWN_DELAY_MS` — time after `SIGTERM` serving HTTP while `GET :7000/ready` returns `503` for LB deregistration |
| `spec.runtime.workerd.clusterStopTimeoutMs` | `8000` (`1000..3600000`) | `WORKERD_CLUSTER_STOP_TIMEOUT_MS` — DO handoff budget after `shutdownDelayMs`; also sets `Deployment.minReadySeconds = ceil(clusterStopTimeoutMs/1000) + 2` |
| `spec.runtime.workerd.verbose` | `false` | Passes `--verbose` to `workerd` |
| `spec.runtime.telemetry.mode` | `"off"` | `"off"` -> unset; `"bucket"` -> `WORKERD_OTEL=1` (gzipped NDJSON under `<prefix>/v1/services/telemetry/`); `"otlp"` -> `OTEL_EXPORTER_OTLP_ENDPOINT` |
| `spec.runtime.telemetry.otlpEndpoint` | — | `OTEL_EXPORTER_OTLP_ENDPOINT` (required iff `mode == "otlp"`; no userinfo) |
| `spec.runtime.telemetry.otlpProtocol` | `http/protobuf` | `OTEL_EXPORTER_OTLP_PROTOCOL` (`http/protobuf` \| `http/json`; `otlp` mode only) |
| `spec.runtime.telemetry.otlpHeadersSecretRef` | — | Same-namespace Secret (`{ name, key? (default headers) }`) wired to `OTEL_EXPORTER_OTLP_HEADERS` as comma-separated `name=value` pairs with percent-encoded values (`otlp` mode only) |
| `spec.runtime.telemetry.tracesSampleRatio` | `"1"` | `OTEL_TRACES_SAMPLER_ARG` (`0..1`; reduces trace CPU overhead while still exporting logs) |
| *(managed automatically)* | — | Operator-managed `docker.io/cloudflare/workerd` (`nonroot` 65532, read-only rootfs), `--experimental --cluster-addr=$(POD_IP):7000 --data-dir=/data`, `Secret/<name>-cluster-key` (`WORKERD_CLUSTER_KEY_FILE`), `Service/<name>` (`:80 -> :8787`), `NetworkPolicy/<name>-cluster` (deleted when `--disable-managed-network-policy` is set), `PDB` (`maxUnavailable: 1` when `replicas >= 2`, deleted when `replicas < 2` so single-replica pods never block node drains indefinitely) & soft topology spread (`replicas >= 2`), `Deployment` (`maxSurge: 1, maxUnavailable: 0`) |

---

## 4. Explicitly Excluded (`v1alpha1`)

- **In-cluster `esbuild` / source builds & TypeScript transpilation**: Build in CI and ship pre-bundled OCI artifacts (`"no_bundle": true`).
- **Duplicated `wrangler.json` schema & raw `config.capnp` generation**: Bindings stay in native `wrangler.json` / `wrangler.jsonc`.
- **Per-Worker `workerd` image override (`runtime.image`) & configurable `storage.prefix`**: Omitted to eliminate RBAC bypass, prevent cluster protocol skew, enable centralized V8/`workerd` CVE patching, and guarantee collision-free namespace prefixes.
- **Unrestricted `extraEnv` passthrough**: All supported `workerd` runtime knobs are first-class typed fields, avoiding denylist bypass vulnerabilities.
- **Azure Blob (`az://`), AWS IRSA, `containers`, and `X-Forwarded-Proto` env toggle**: Not supported in upstream `workerd` cluster mode with `wrangler.json`.
- **Built-in TLS/Ingress & scale-to-zero activator**: Compose with Gateway API (`HTTPRoute` → `Service/<name>:80`) or `Ingress` and HPA/KEDA.

---

## 5. Admission Validations (CEL & Pattern Guards)

| Resource / Path | Rule |
| :--- | :--- |
| `ClusterStore.spec.bucket` | Immutable (`self == oldSelf`), `s3://` or `gs://`, 3–63 char lowercase bucket name, no `..`, no trailing `/`. |
| `ClusterStore.spec` | `endpoint`, `region`, and `caBundleConfigMapRef` only for `s3://`. |
| `ClusterStore.spec.endpoint` | No userinfo (`user:pass@`). |
| `ClusterStore.spec.allowedNamespaces` | `selector` required **if and only if** `from == "Selector"`, and `selector` must be non-empty. In `matchExpressions`, `values` must be given and non-empty for `In` and `NotIn`, and must be absent or empty for `Exists` and `DoesNotExist`, as the API server of Kubernetes requires of its own label selectors. |
| `Worker.metadata.name` | Lowercase RFC 1035 label, max 50 chars (`^[a-z]([a-z0-9-]{0,48}[a-z0-9])?$`). |
| `ClusterStore.metadata.name` | The rule of `Worker.metadata.name` (the name is a label value and `status.storeName`); `spec.storage.storeRef` keeps its wider syntax, and a `storeRef` that cannot be a `ClusterStore` name is `StoreNotFound`. |
| `Worker.spec.source` | Exactly one of `oci` or `inline`. |
| `Worker.spec.source.oci.reference` | Starts with a letter or digit (no leading `-`), limited to registry/path characters (`[a-zA-Z0-9._:/-]`, max 512 chars), pinned to an `@sha256:[a-f0-9]{64}` digest, so the content it resolves to cannot change. The field itself is not immutable: an update may move it to another digest. |
| `Worker.spec.source.oci.subPath` | Relative path (max 512 chars); no leading/trailing `/`; no `.` or `..` segments (hidden/underscore segments like `.open-next` allowed). |
| `Worker.spec.source.inline` | `code` 1..65536 bytes; optional `wranglerJson` 2..16384 bytes; both counted in UTF-8 bytes by a CEL rule, since the schema itself counts characters. |
| `Worker.spec.storage.storeRef` | A name of a `ClusterStore` (DNS subdomain, at most 253 characters; a `ClusterStore` name is itself a label of at most 50 characters, §2). Immutable once set (`oldSelf`): it may be set after creation only while `status.storeName` is unset. |
| `Worker` (root) | `spec.storage.storeRef` cannot be set once the stored object has `status.storeName`. The rule reads the stored status (`oldSelf`), so it holds for an update of the main resource whatever the request carries. An empty `status.storeName` is not a pin. |
| `Worker.spec.runtime` | `terminationGracePeriodSeconds * 1000 >= shutdownDelayMs + clusterStopTimeoutMs + 5000`. |
| `Worker.spec.runtime.networkPolicy.httpIngressFrom[]` | At most 64 peers. Each peer must set at least one of `namespaceSelector`, `podSelector`, or `ipBlock`, and must not combine `ipBlock` with `namespaceSelector` or `podSelector` (combining both selectors in one peer applies AND semantics). Empty `{}` `namespaceSelector` / `podSelector` follow Kubernetes semantics (match all namespaces / all pods in the namespace). In `matchExpressions`, `key` is non-empty, `values` must be given for `In` and `NotIn` and must be empty for `Exists` and `DoesNotExist`; at most 64 expressions per selector and 64 `values` per expression. |
| `Worker.spec.env.vars` | Every key is a valid binding name (`^[A-Za-z_][A-Za-z0-9_]*$`). For `secretsStoreRefs`, `prefix` (`^[A-Za-z0-9_-]+$`) and `keys[].as` (`^[A-Za-z0-9._-]+$`) admit leading digits at admission; leading-digit normalized names are rejected controller-side as `BindingNameConflict` (Step 6.2). |
| `Worker.spec.env` and the pull-secret lists | `configMapRefs`, `secretRefs`, `secretsStoreRefs`, `pullSecretRefs`, and `imagePullSecrets` are lists keyed by `name`; each `keys` list is keyed by `key`. A second entry with the same key is rejected. |
| `Worker.spec.runtime.telemetry` | `otlpEndpoint` (no userinfo) set **if and only if** `mode == "otlp"`; `otlpProtocol` and `otlpHeadersSecretRef` only when `mode == "otlp"`; `tracesSampleRatio` (`0..1`) only when `mode != "off"`. |

---

## 6. `Worker` Status & Conditions

| Field | Meaning |
| :--- | :--- |
| `status.phase` | `Pending`, `RollingOut`, `Ready`, `Degraded`, `Suspended` (`replicas: 0`), `Purging`, or `Failed` |
| `status.storeName` / `status.bucketPrefix` | Pinned `ClusterStore` name and resolved `<store.bucket>/<namespace>/<name>/` (keeps trailing `/` for `Purge`; `WORKERD_CLUSTER_BUCKET` trims the trailing `/`) |
| `status.replicas` / `desiredReplicas` / `readyReplicas` / `updatedReplicas` / `selector` | Backing `Deployment` counts and `/scale` selector |
| `status.serviceName` | Managed ClusterIP `Service` (`<name>:80 -> :8787`) |
| `status.reconciledRevision` | `{ sourceDigest (controller-keyed HMAC), workerdImage, updatedAt }` currently reconciled to the `Deployment` |

### Standard `Worker` Conditions

| Condition | Meaning |
| :--- | :--- |
| `StoreReady` | Pinned `ClusterStore` exists, permits this namespace, is not being deleted, has the bucket of the pinned prefix, and is `Ready`; `False` with a reason from §7, `Unknown` with `Reconciling` while the store is not evaluated yet |
| `InputsReady` | Every referenced object exists and every input of the bundle is valid (references, binding names, `wranglerJson`, the size of the staged bundle); `False` with a reason from §7; `True` once all referenced objects exist and either `replicas == 0` or at least one non-terminating pod of the current `ReplicaSet` (when the managed `Deployment`'s `status.observedGeneration >= generation`) completed `stage` with exit `0` and no staging failure is active. Pod-derived `InputsReady=False` (`stage` exits `10`/`11`/`12`: `WranglerJsonInvalid`, `BindingNameConflict`, `BundleTooLarge`) transitions to `True` once recovered (with `stage` exit `0`) or scaled to `0`; controller-side `InputsReady=False` (`secretsStoreRefs` `BindingNameConflict` and `ReferenceNotFound` across all seven ref fields) persists even at `replicas: 0` (moving `status.phase` from `Suspended` to `Degraded`) until the spec or referenced object is fixed, and transitions to `True` once the managed `Deployment`'s `status.observedGeneration >= generation` with a pod completing `stage` with exit `0` (or `replicas: 0` after the fix). Main-container `workerd` failures (`WorkerdCrashLoop`, `ContainerOOMKilled`) set `InputsReady=True` when `stage` exited `0` (otherwise clear stale `InputsReady`) because they are unambiguously post-staging; `deriveReady` still reports `Ready=False` with the `FleetAvailable` reason. Exits `20` (contract mismatch), `21` (digest mismatch), unmapped `StagingFailed`, and `ImagePullBackOff` (which may occur on `stage` itself or mask an unrun `stage`) never set `InputsReady=True` (and clear any stale `InputsReady=False`) |
| `ClusterKeyReady` | Managed `<name>-cluster-key` Secret exists and is mounted by the managed `Deployment` template at `/var/run/kworkerd/cluster/key` (`DefaultMode: 0400`) |
| `Ready` | `True` when `StoreReady`, `ClusterKeyReady`, `InputsReady`, and `FleetAvailable` are `True` (with `InputsReady` allowed absent only before the first pod inspection). Repeats the first evaluated condition not `True` in order `StoreReady`, `ClusterKeyReady`, `InputsReady`, `FleetAvailable` (early returns that do not inspect pods pass `InputsReady` as unevaluated so active higher-priority or `FleetAvailable` failures are not masked by a stale `InputsReady`) |
| `FleetAvailable` | Managed `Deployment` has `ObservedGeneration >= Generation`, `replicas == updated == ready == available == desired`, and `unavailable == 0` (`False/ScaledToZero` and `Phase: Suspended` when `replicas: 0`; `False/StagerContractMismatch`, `False/DigestMismatch`, `False/ContainerOOMKilled`, `False/WorkerdCrashLoop`, `False/RolloutStalled`, `False/StagingFailed`, `False/ImagePullBackOff`, `False/RuntimeClassNotFound`, `False/InvalidResources`, `False/ForeignObject`, or `False/ImmutableFieldMismatch` on failure; `Unknown/Reconciling` while rolling out or pending). When `spec.runtime.replicas: 0` (suspended intent), the controller still scales a managed, Worker-controlled `Deployment` to `replicas: 0` (`paused: false`) on `Degraded` store/key/input/apply exits while keeping the primary `Degraded` condition; foreign or unowned `Deployment`s are left untouched |

---

## 7. Minimum Kubernetes Version and Controller-Side Checks

### Minimum version

The minimum Kubernetes version is **1.28** (roadmap D11: raised from 1.25 at the entry of Block 5). Two facts define it:

- The rules in §5 that use `oldSelf` are transition rules, which the API server evaluates with the stored object (available from 1.25).
- 1.28 avoids the Kubernetes 1.25.0 CEL validator concurrency flake and enforces duplicate-key checks on map-typed lists in the status subresource (added in 1.26). The existing CRDs remain compatible with the stricter 1.25 cost estimator, and the controller continues to write `status.conditions` as a map keyed by `type`.

### Checks outside the API server

There is no validating webhook (roadmap D10). The checks below are made by the controller when it reconciles, or by the stager before a bundle starts, and each failure is reported as a condition with a reason. The controller also never clears `status.storeName` and pins it with the resource version at which it resolved the store, because a writer of `status` could otherwise unlock `spec.storage.storeRef`.

Sanitization policy for condition messages: object namespaces/names and spec field paths (e.g. `spec.env.secretsStoreRefs[0]`) may appear; Secret key names and Secret values never appear.

| Check | Made by | Condition | Reason |
| :--- | :--- | :--- | :--- |
| The `ClusterStore` named by `storeRef` exists | controller | `StoreReady` | `StoreNotFound` |
| With `storeRef` unset and `status.storeName` unset, exactly one `ClusterStore` has `isDefault: true` | controller | `StoreReady` | `NoDefaultStore`, `AmbiguousDefaultStore` |
| The store allows the namespace of the `Worker` (`spec.allowedNamespaces`) | controller | `StoreReady` | `NamespaceNotAllowed` |
| The store is not being deleted | controller | `StoreReady` | `StoreTerminating` |
| `spec.storage.storeRef` names another store than the pinned `status.storeName`; or the bucket of the pinned store, on a store created again, gives another prefix than `status.bucketPrefix` | controller | `StoreReady` | `StoreMismatch` |
| Exactly one `ClusterStore` has `isDefault: true` when this store is a default | controller | `Ready` (of the `ClusterStore`) | `AmbiguousDefaultStore` |
| The `Secret` of the credentials is in the namespace of the credentials, is not a service-account token, and holds the keys of its provider; the `ConfigMap` of the CA bundle, when one is named, exists and holds a PEM certificate | controller | `Ready`, `BucketReachable` (of the `ClusterStore`) | `CredentialsInvalid` |
| The bucket accepts the credentials | controller | `Ready`, `BucketReachable` (of the `ClusterStore`) | `CredentialsInvalid` |
| The bucket is reachable, answers in time, and refuses the two writes a precondition forbids | controller | `Ready`, `BucketReachable` (of the `ClusterStore`) | `BucketUnreachable` |
| The pinned or resolved store has a Ready condition with status `False` | controller | `StoreReady` (`False`) | the reason that the Ready condition of the store carries |
| The pinned or resolved store is `Ready=Unknown`, or has no `Ready` condition yet | controller | `StoreReady` (`Unknown`) | `Reconciling` |
| The store is under deletion and `Worker`s still reference it | controller | `Ready` of the `ClusterStore` (`False`) | `StoreTerminating` |
| Every referenced object exists in the namespace of the `Worker` (`secretsStoreRefs`, `secretRefs`, `configMapRefs`, `pullSecretRefs` requiring `.dockerconfigjson`, `imagePullSecrets` requiring `.dockerconfigjson` or `.dockercfg` when `type: kubernetes.io/dockercfg`, `otlpHeadersSecretRef` requiring `key` or default `"headers"`, and `serviceAccountName`), plus every required key (unless `optional: true` on `configMapRefs`, `secretRefs`, or `secretsStoreRefs`). `serviceAccountName` has no watch and re-checks on `--store-probe-interval` | controller | `InputsReady` | `ReferenceNotFound` |
| The `RuntimeClass` named by `runtimeClassName` exists in the cluster (checked by `get` and retried via `--store-probe-interval` requeue; no watch) | controller | `FleetAvailable` (`False`), `Ready` (`False`) | `RuntimeClassNotFound` |
| The `spec.runtime.channel` of the `Worker` names a channel that `--workerd-image-channels` does not define. The reconcile fails closed: any existing `Deployment` is left untouched, a suspended Worker still scales down, and the Worker comes back on a watch (a spec fix, or a manager restart whose flags define the channel), never on a timer | controller | `InputsReady` (`False`), `Ready` (`False`) | `RuntimeChannelNotFound` |
| Effective `resources` and `stageResources` parse as non-negative quantities, `appDirSizeLimit` and `workDirSizeLimit` parse as strictly positive quantities, `requests <= limits`, `workerd` memory limit `>= appDirSizeLimit + 64Mi`, `stage` memory limit `>= appDirSizeLimit + 32Mi`, `spec.runtime.networkPolicy.httpIngressFrom[].ipBlock` `cidr`/`except` parse as valid CIDRs, `appDirSizeLimit <= 1Gi`, `len(spec.source.oci.pullSecretRefs) <= 32`, `len(spec.env.configMapRefs) <= 32`, `len(spec.env.secretRefs) <= 32`, `len(spec.env.secretsStoreRefs) <= 32`, `len(keys) <= 256` per ref (and `len(secret.Data) <= 256` for keyless `secretsStoreRefs`), `len(spec.env.vars) <= 1024`, total `secretsStoreRefs` entries `<= 1024`, binding/env names (`vars` keys, `prefix`, `keys[].as`, and `prefix + baseName`) `<= 256` bytes, `keys[].key` is a valid Kubernetes ConfigMap/Secret key, serialized `overlay.json <= 512KiB`, all five Worker Secret-ref name fields (`secretsStoreRefs`, `secretRefs`, `pullSecretRefs`, `imagePullSecrets`, `otlpHeadersSecretRef`) are valid DNS-1123 subdomains and refuse `kworkerd-hmac-key` (in `--system-namespace`) plus the Worker's own `<name>-cluster-key`/`<name>-store-creds`, `configMapRefs` names are valid DNS-1123 subdomains and refuse `<name>-source`/`<name>-env`/`<name>-store-ca`/`<name>-registry-ca`, `serviceAccountName` is a valid DNS-1123 subdomain, all five Secret-ref paths refuse `kubernetes.io/service-account-token` and kworkerd-managed Secrets (`app.kubernetes.io/managed-by: kworkerd` OR `Worker` `ownerReference`, including sibling Workers' Secrets), `configMapRefs` refuses kworkerd-managed ConfigMaps (`app.kubernetes.io/managed-by: kworkerd` OR `Worker` `ownerReference`), explicit `configMapRefs[].keys[]` served from `binaryData` must be valid UTF-8, and when `--registry-ca-configmap` is set its source ConfigMap must exist and contain a valid PEM certificate (projected into `<name>-registry-ca` on OCI `stage` only) | controller | `FleetAvailable` (`False`), `Ready` (`False`) | `InvalidResources` |
| Every binding name in `wrangler.json` `vars` and every name produced from `keys[].as`, `prefix`, and `spec.env.vars` is valid, and no two bindings of one precedence level share a name (direct duplicate keys in top-level `vars` included). Signalled to the controller via `stage` exit code `11`. | stager | `InputsReady` (`False`), `Ready` (`False`) | `BindingNameConflict` |
| Every normalized `secretsStoreRefs` bare `<NAME>` variable is a valid `^[A-Z_][A-Z0-9_]*$` env-var name (rejecting leading digits on Kubernetes `1.28.3`, including invalid `prefix` on missing `optional: true` refs), is not a reserved operator/runtime/proxy/loader variable, and does not collide with another `secretsStoreRefs` entry or any `workerd` operator env var | controller | `InputsReady` (`False`), `Ready` (`False`) | `BindingNameConflict` |
| `wrangler.json` / `wrangler.jsonc` (never both) strips JSONC comments/trailing commas, parses cleanly with no duplicate keys or unsupported fields (19 cluster + 8 deploy-only keys; `secrets` rejected; stager stderr names only closed-allowlist unsupported keys and invalid relative-path field names, never unknown keys or raw values), checks lexical path safety for `main` and `assets.directory` (inline `assets` and `.`/`./` rejected), and after the stager's required fields are applied it is a valid `wrangler.json` (`name`, `main`, `no_bundle`, valid `YYYY-MM-DD` `compatibility_date >= 2024-04-03`; the stager has no hardcoded upper bound — `--workerd-image` enforces today UTC and its binary ceiling, `2027-01-06` on `workerd 2026-12-23`, surfacing rejected dates as `WorkerdCrashLoop`). Signalled to the controller via `stage` exit code `10`. | stager | `InputsReady` (`False`), `Ready` (`False`) | `WranglerJsonInvalid` |
| The staged bundle fits `spec.runtime.appDirSizeLimit`. Signalled to the controller via `stage` exit code `12`. | stager | `InputsReady` (`False`), `Ready` (`False`) | `BundleTooLarge` |

The checks above report a missing or invalid input. The rows below report the state of the reconcile itself and the conditions of the fleet; the `Condition` column names the condition each reason is written to:

| Check | Made by | Condition | Reason |
| :--- | :--- | :--- | :--- |
| An object that holds a managed name is not managed by this owner: it is not labelled `app.kubernetes.io/managed-by: kworkerd`, or its name label names another owner, or another controller owns it (for `<name>-cluster-key`, a controller owner reference to this `Worker` is also required). Nothing is written to the object; the reconcile ends there with `observedGeneration` advanced, because the outcome for this generation is known and only an operator or another object changes it, and runs again when a watch reports that the object changed, or, for a child object which no watch reaches, after `--store-probe-interval`. | controller | `Ready` (`False`), `ClusterKeyReady` (`False`), `FleetAvailable` (`False`) | `ForeignObject` |
| The managed `<name>-cluster-key` `Secret` disappeared after creation (or was replaced by a foreign `Secret` after creation). No new key is generated automatically because `workerd` has no gradual key rollout; restore the original `Secret` or recreate the `Worker`. | controller | `ClusterKeyReady` (`False`), `Ready` (`False`) | `ClusterKeyMissing` |
| A reconcile returned an error; it is retried with a backoff of one second that doubles up to five minutes. The message is the error's and never holds a value that changes between attempts. | controller | `Ready` (`False`) | `ReconcileError` |
| The controller has not yet produced a result for this generation. | controller | `Ready` (`Unknown`) | `Reconciling` |
| The status is behind `metadata.generation`: a `Ready=True` written for an earlier generation is shown as `Unknown` until the new generation is reconciled. A consumer compares `status.observedGeneration` with `metadata.generation` instead of reading the `Ready` printer column alone. | controller | `Ready` (`Unknown`) | `GenerationStale` |
| An object managed by this owner differs in a field the API server does not let change (the selector of a `Deployment`, the type or the `immutable` flag of a `Secret`, `clusterIP`). The object is not modified; an operator removes it or changes the spec. A managed, Worker-controlled projection `Secret` answers the same when it is of another type or `immutable`, with a message that names the object and the cause alone, and the `Worker` is looked at again after `--store-probe-interval` (foreign or unowned objects under a projection name report `ForeignObject` without modification). | controller | `Ready` (`False`), `FleetAvailable` (`False`) | `ImmutableFieldMismatch` |
| A `ClusterStore` in Workload Identity mode has no static credentials to probe with; every `workerd` pod runs its own conditional-write test on startup. A CA bundle the store names is read all the same, and one that cannot be used is `CredentialsInvalid`. | controller | `BucketReachable` (`Unknown`) | `ProbedByWorkloadPods` |
| A `Worker` with `spec.runtime.replicas: 0` has no fleet to be available. | controller | `FleetAvailable` (`False`), `Ready` (`False`) | `ScaledToZero` |
| The `workerd` main container was terminated with explicit `Reason: OOMKilled` (`ContainerOOMKilled`) or entered `CrashLoopBackOff` / exited non-zero (`WorkerdCrashLoop`; bare exit `137` without `Reason: OOMKilled` reports `WorkerdCrashLoop` so manual/node `SIGKILL`s do not false-positive). Both beat `RolloutStalled` so crashing/OOMing pods never collapse to generic timeout after `progressDeadlineSeconds`, and clear immediately once the container reports `Ready: true` (ignoring stale `LastTerminationState`) or terminates with exit `0`. | controller | `FleetAvailable` (`False`), `Ready` (`False`) | `ContainerOOMKilled`, `WorkerdCrashLoop` |
| The `Deployment` of a `Worker` stopped progressing within `progressDeadlineSeconds`, the staging init container failed (unmapped exit codes such as `1`, `2`, `137`, `143` stay generic `StagingFailed`), or the stager or `workerd` image cannot be pulled. When `stage` exits `10`, `11`, or `12`, `InputsReady` and `Ready` report `WranglerJsonInvalid`, `BindingNameConflict`, or `BundleTooLarge` ahead of `RolloutStalled`/`StagingFailed`. Exits `20` and `21` stay surfaced as `StagerContractMismatch` and `DigestMismatch` ahead of `RolloutStalled` (see next rows). | controller | `FleetAvailable` (`False`), `Ready` (`False`) | `RolloutStalled`, `StagingFailed`, `ImagePullBackOff` |
| The configured `--stager-image` does not speak the controller's `--contract=<n>` version (contract `5` from Block 11.4/11.5; checked before flag parsing so a newer stager with changed flags still exits `20`; `maxUnavailable: 0` keeps the old `ReplicaSet` serving; never sets `InputsReady`). On `stage`, a pre-Block-7 stager exits `20` immediately at rollout; on `purge`, a pre-Block-7 stager rejects the unknown subcommand with exit `2` before checking `--contract`. Version skew in either direction with a pre-Step-5.3 image or controller exits `2` and reports generic `StagingFailed`. | stager | `FleetAvailable` (`False`), `Ready` (`False`) | `StagerContractMismatch` |
| A pulled OCI manifest, selected image-index child manifest, or layer blob failed SHA-256 or size verification against the pinned `@sha256:` reference before any tar entry was extracted (exit `21`; never sets `InputsReady`; leaves `/app` and `stage-tmp` empty). | stager | `FleetAvailable` (`False`), `Ready` (`False`) | `DigestMismatch` |
| Bucket-prefix cleanup during `deletionPolicy: Purge` could not proceed or the purge `Job` failed (missing/invalid `status.bucketPrefix`, empty status with managed children present, `foregroundDeletion`, foreign/unowned `Deployment`, foreign `<name>-purge` `Job`, missing/mismatched `ClusterStore`, refused/invalid credentials or CA bundle, foreign projection, missing WI `ServiceAccount` or `imagePullSecrets`, terminating namespace, or `JobFailed`). `kworkerd.io/purge-bucket-prefix` is held and `status.phase` stays `Purging` until fixed (delete the failed `<name>-purge` `Job` to retry) or `kworkerd.io/skip-purge-on-delete: "true"` is set. | controller | `Ready` (`False`) | `PurgeFailed` |

The phase follows `Ready`: `Unknown` is `Pending`, `False` is `Degraded`, and `True` is `Ready`. `Suspended` (replicas `0`, except when a controller-side `InputsReady=False` sets `Degraded`), `RollingOut`, and `Purging` take precedence and are set by the controllers that own them. `Failed` is not used in `v1alpha1`.

A finalizer is added before any child is created and removed last, when nothing is left to clean up, and the API server refuses a new finalizer on an object that is being deleted: on a `ClusterStore` claim that is reported as `StoreTerminating` on the `Worker`, while on the `Worker` itself `IsFinalizerForbidden` returns silently with no retry (no children exist yet). Purge `Job`s require background deletion (the default); `--cascade=foreground` holds `kworkerd.io/purge-bucket-prefix` with `PurgeFailed`.

---

## 8. Manager CLI Flags

Flags accepted by `cmd/manager` (`kworkerd-manager`):

| Flag | Default | Validation / Semantics |
| :--- | :--- | :--- |
| `--workerd-image` | *(required)* | Digest-pinned `cloudflare/workerd` runtime image (`repository[:tag]@sha256:<64-hex>`) |
| `--workerd-image-channels` | `""` | Optional comma-separated `<channel>=<digest-ref>` pairs (max `16`; channel names `^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`; each ref digest-pinned like `--workerd-image`) mapping `spec.runtime.channel` to the workerd image its fleet tracks; `stable` defaults to `--workerd-image`, and a `stable=` entry that conflicts with it is refused |
| `--stager-image` | *(required)* | Digest-pinned `kworkerd-stager` init/purge image (`ContractVersion = 6`; upgrade with or before manager) |
| `--system-namespace` | *(required)* | Controller namespace holding `kworkerd-hmac-key` and leader-election `Lease` (must differ from `--credentials-secret-namespace`) |
| `--credentials-secret-namespace` | `kworkerd-system` | Single permitted namespace for `ClusterStore` `credentialsSecretRef` and `caBundleConfigMapRef` |
| `--store-probe-interval` | `60s` | Periodic static-credential `ClusterStore` probe interval and fallback requeue for unwatched `Worker` states (`0` disables periodic probe, or `>= 5s`) |
| `--purge-deadline` | `4m30s` | Timeout passed to `kworkerd-stager purge` (`15s..1h`); `Purge` `Job` `activeDeadlineSeconds` adds `30s` headroom (`ceil(deadline) + 30`) |
| `--registry-ca-configmap` | `""` | Optional `<namespace>/<name>` of a ConfigMap holding PEM CA cert(s) (concatenated PEMs supported up to `1 MiB`) projected into `<worker>-registry-ca` on OCI `stage` init containers only (never sets `SSL_CERT_FILE` on `workerd`). Unset adds zero pod-template diff; enabling/rotating rolls OCI `Worker`s once |
| `--registry-ca-key` | `ca.crt` | ConfigMap data key read from `--registry-ca-configmap` (must be a valid ConfigMap key) |
| `--allowed-bearer-realms` | `""` | Optional comma-separated list (max `32`) of cross-origin OCI Bearer token realms (`scheme://host[:port][/path]`; exact origin + wire-path match; wildcards, userinfo, query, `ForceQuery`, `RawPath`, and fragments rejected; built-in rules allow Docker Hub `auth.docker.io` and GitLab `gitlab.com/jwt/auth`) |
| `--worker-concurrency` | `4` | `MaxConcurrentReconciles` for `Worker` controller (`1..64`; `v0.1.0` defaulted to `1`) |
| `--store-concurrency` | `4` | `MaxConcurrentReconciles` for `ClusterStore` controller (`1..64`; `v0.1.0` defaulted to `1`) |
| `--disable-managed-network-policy` | `false` | Opt out of managed `NetworkPolicy/<name>-cluster` (deletes managed policies; operator owns `:7000` isolation) |
| `--allow-http-bucket-endpoints` | `false` | Dev only: allow plain `http://` `ClusterStore.spec.endpoint` URLs |
| `--allow-http-registry` | `false` | Dev only: force plain `http://` for **all** OCI registry pulls (HTTPS registries are not contacted while set) |
| `--leader-elect` | `true` | Elect a leader via `Lease/kworkerd-controller` in `--system-namespace` |
| `--leader-lease-duration` | `15s` | Duration a non-leader waits before acquiring the `Lease` |
| `--leader-renew-deadline` | `10s` | Retry deadline before the leader steps down (`< --leader-lease-duration`) |
| `--leader-retry-period` | `2s` | Interval between lease renewal attempts (`< --leader-renew-deadline`) |
| `--metrics-bind-address` | `:8080` | Prometheus metrics bind address (`0` disables; `config/manager/deployment.yaml` overrides to `127.0.0.1:8080`) |
| `--health-probe-bind-address` | `:8081` | `/healthz` and `/readyz` bind address (`0` disables) |
| `--pprof-bind-address` | `""` | Loopback-only pprof bind address (`localhost:<port>` or loopback IP; empty disables) |
| `--log-level` | `info` | JSON logger verbosity (`debug`, `info`, or `error`) |
