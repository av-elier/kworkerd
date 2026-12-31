# Operations Guide & Runbooks

This guide covers day-2 operations, recovery procedures, and the eight Prometheus alert runbooks referenced by [`config/monitoring/prometheusrule.yaml`](../config/monitoring/prometheusrule.yaml).

## 1. Credential Rotation

| Credential | Rotation Mechanism | Pod Restart? | Notes |
| :--- | :--- | :---: | :--- |
| **`s3://` static Secret** (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, optional `AWS_SESSION_TOKEN`) | Value-stripping `RefCache` detects change → controller re-probes store and updates `<worker>-store-creds` (`kworkerd.io/revision`) | **No** | `workerd` auto-reloads `AWS_CREDENTIALS_FILE` on atomic rename; `Deployment.Generation` stays unchanged |
| **`gs://` static Secret** (`GOOGLE_APPLICATION_CREDENTIALS_JSON`) | Controller updates `<worker>-store-creds` and annotates `kworkerd.io/store-creds-revision` | **Yes (rolling)** | `maxSurge: 1, maxUnavailable: 0` |
| **Bucket CA bundle** (`caBundleConfigMapRef`) | Controller updates `<worker>-store-ca` and annotates `kworkerd.io/store-ca-revision` | **Yes (rolling)** | Independent of `s3://` credential rotation |
| **OCI registry CA bundle** (`--registry-ca-configmap` / `--registry-ca-key`) | Controller watches via `RefCache`, updates `<worker>-registry-ca` (mounted on OCI `stage` only, never `SSL_CERT_FILE`), and hashes `UID`+`resourceVersion` into `kworkerd.io/reconciled-revision` | **Yes (OCI Workers only)** | Leaving `--registry-ca-configmap` unset adds zero pod-template diff; concatenate multiple PEM certs (up to `1 MiB`) in one key for multiple private registries |
| **`spec.env.secretRefs` / `secretsStoreRefs` / `configMapRefs` / `otlpHeadersSecretRef`** | Controller recomputes HMAC `sourceDigest` over `UID` + `resourceVersion` and annotates `kworkerd.io/reconciled-revision` | **Yes (rolling)** | Zero Secret values enter controller cache or annotations (D3) |
| **Worker `WORKERD_CLUSTER_KEY`** (`<name>-cluster-key`) | **Not auto-rotated** | **Stop-all only** | Upstream `workerd` has no gradual key rollout. If `<name>-cluster-key` is deleted while running, the controller sets `ClusterKeyReady=False` (`ClusterKeyMissing`) and **never** regenerates it (`keyWasCreated` stays `true` via `deploymentExists` and `ClusterKeyReady` history). To rotate intentionally: scale Worker to `0`, wait for 0 pods, then either (a) under `deletionPolicy: Retain`, delete and recreate the `Worker` (bucket state persists and the controller mints a new `<name>-cluster-key`), or (b) manually recreate the immutable `<name>-cluster-key` `Secret` with a fresh 64-lowercase-hex `key`, the `app.kubernetes.io/{managed-by,name,component}` labels, and the `Worker` controller `ownerReference` (`blockOwnerDeletion: true`), then scale back up |

## 2. `kworkerd-hmac-key` Loss Runbook (`#1`)

`Secret/kworkerd-hmac-key` lives in `--system-namespace` (default `kworkerd-controller`). It is an immutable 32-byte key read **once per leader election** to compute `kworkerd.io/reconciled-revision` HMAC digests without storing Secret values in `status` (roadmap `2.5`, D3).

**Expected behavior when lost or deleted:**
1. While the current leader stays alive, it keeps its in-memory key and no fleet rolls yet.
2. On the next manager restart or leader election, the new leader generates a fresh immutable `kworkerd-hmac-key`.
3. Every eligible (non-`Degraded`, non-`Purging`) `Worker` computes a new `sourceDigest` and triggers **one** rolling update (`maxSurge: 1, maxUnavailable: 0`). Verified live in Block 6 Step 6.4 Run 5 (`gen_delta=1`, zero idle churn before/after).

**Operator procedure:**
1. Confirm the Secret state:
   ```bash
   kubectl -n kworkerd-controller get secret kworkerd-hmac-key -o jsonpath='{.metadata.creationTimestamp}{"\n"}'
   ```
2. Audit who deleted the Secret (Kubernetes API audit logs) before restarting the manager — note `kworkerd-controller` is a privileged non-tenant namespace.
3. During a controlled window, restart the manager if you want to trigger the single rollout immediately rather than waiting for the next election:
   ```bash
   kubectl -n kworkerd-controller rollout restart deployment/kworkerd-controller
   ```
4. Monitor all Workers returning to `FleetAvailable=True` and `updatedReplicas == desiredReplicas`.
5. No Durable Object data or `<name>-cluster-key` is affected by `kworkerd-hmac-key` rotation.

## 3. Deletion, `Purge`, `foregroundDeletion`, and `JobFailed` Retry (`#18`)

- **`Retain` (default):** Deleting a `Worker` removes `kworkerd.io/purge-bucket-prefix` immediately with zero `Job`s. Kubernetes GC deletes managed objects (including `<name>-cluster-key`), while bucket state under `status.bucketPrefix` stays intact.
- **`Purge`:** Controller sets `status.phase: Purging`, scales the managed `Deployment` to `0`, waits for all `workerd` pods to terminate, re-validates the `ClusterStore`, and launches deterministic `Job` `<name>-purge` (`backoffLimit: 3`, `activeDeadlineSeconds: ceil(purge-deadline)+30` [default `300`, configurable via `--purge-deadline` `15s..1h` default `4m30s`], `ContractVersion = 6`, no `TTLSecondsAfterFinished`). S3 uses batched `DeleteObjects` (up to 1,000 keys / 4 MiB, honoring `ClusterStore.spec.s3.addressingStyle`); GCS uses a 16-worker concurrent pool with per-page and singleflight `401` token refresh.
- **Why `--cascade=foreground` fails:** Kubernetes adds `foregroundDeletion` and deletes owned `Job`s/projections before purge finishes, so the controller refuses it with `Ready=False/PurgeFailed`. Use default background deletion (`kubectl delete worker <name>`).
- **Retrying a failed `Purge` `Job`:** `TTLSecondsAfterFinished` is deliberately omitted so failed `Job`s stay intact for inspection instead of looping infinitely:
  ```bash
  # 1. Inspect failure reason and pod logs (no secrets are printed by stager).
  kubectl -n <ns> describe job <name>-purge
  kubectl -n <ns> logs job/<name>-purge

  # 2. Fix underlying cause (store reachability, credentials, IAM, etc.), then delete the failed Job.
  kubectl -n <ns> delete job <name>-purge --cascade=foreground
  # The controller automatically recreates <name>-purge on the next reconcile.
  ```
- **Escape hatch (stuck namespace deletion):** If a `ServiceAccount` or `Secret` is already gone during `kubectl delete ns`, release the finalizer explicitly:
  ```bash
  kubectl -n <ns> annotate worker <name> kworkerd.io/skip-purge-on-delete="true" --overwrite
  ```
  (Residual bucket objects under `status.bucketPrefix` must then be cleaned up manually.)
- **Deleting a referenced `ClusterStore`:** `kworkerd.io/in-use` blocks deletion while any `Worker` references the store via `status.storeName` or `spec.storage.storeRef`. To force release after migrating/deleting Workers: `kubectl patch clusterstore <name> --type=merge -p '{"metadata":{"finalizers":null}}'` (remaining Workers then report `StoreNotFound`).

## 4. `workerd` Upgrade & Rollback Runbook (`#18`, `#17` Caveat)

`--workerd-image` is always pinned by `@sha256:` digest (D8). `status.reconciledRevision.{sourceDigest, workerdImage, updatedAt}` records the **desired** template revision, **not** rollout completion — always wait for `FleetAvailable=True`, `updatedReplicas == desiredReplicas`, and `readyReplicas == desiredReplicas`.

### Rolling Upgrade (Compatible Version Pairs Only)

1. Check upstream `workerd` release notes for cluster-protocol, Durable Object key, and SQLite compatibility.
2. Confirm `--stager-image` compatibility (`internal/stagercontract/contract.go` enforces `compatibility_date >= 2021-11-03` syntax only — `>= 2024-04-03` when `secrets_store_secrets` is non-empty — with no upper bound; `--workerd-image` enforces today UTC and its binary ceiling — `2027-01-06` on `workerd 2026-12-23`, `v8 16.1.169.4` — surfacing rejected dates as `WorkerdCrashLoop`). Upgrade `--stager-image` **with or before** the controller if the contract version advances (`ContractVersion = 6` since `v0.3.0`).
3. Update `--workerd-image` on `Deployment/kworkerd-controller` (via Git if GitOps-managed). Since `v0.3.0` the manager runs HA: `replicas: 2` with `RollingUpdate` + `PDB` (`minAvailable: 1`), and `/readyz` **must stay `healthz.Ping`** — deliberately **not** leader-gated. A leader-gated `/readyz` would keep the standby `0/1 Ready` and permanently deadlock the `RollingUpdate` (`maxUnavailable: 0` waits for the new pod to become Ready, which requires… readiness). Do not "fix" the readiness probe to follow the Lease.
4. Healthy active Workers roll with `maxSurge: 1, maxUnavailable: 0`, `minReadySeconds: ceil(clusterStopTimeoutMs/1000) + 2`, `progressDeadlineSeconds: max(600, minReadySeconds + 120)`. Active WebSockets on stopping pods close and clients reconnect.
5. Healthy `Suspended` (`replicas: 0`) Workers update their `Deployment` image and `reconciledRevision` while staying `Suspended`.
6. Already-`Degraded` Workers (`StoreReady=False`, `ClusterKeyMissing`, controller-side `InputsReady=False`) return early without updating their `Deployment` until remediated.

### Channel Promotion: Canary → Stable (Block 12.5)

`--workerd-image-channels` maps channel names to digest-pinned `workerd` images (max 16 pairs; `stable` defaults to `--workerd-image`), and `spec.runtime.channel` (default `stable`) selects the channel a Worker fleet tracks. Promote a new `workerd` digest progressively:

1. Add a `canary` channel pointing at the new digest: re-render `install.yaml` with `WORKERD_IMAGE_CHANNELS="stable=<current-ref>,canary=<new-ref>"` (or patch the manager `Deployment` args) and roll the manager.
2. Move a **small subset** of Workers to the canary: `kubectl -n <ns> patch worker <name> --type=merge -p '{"spec":{"runtime":{"channel":"canary"}}}'`. Each patched Worker rolls once to the new image (`maxSurge: 1, maxUnavailable: 0`); watch `FleetAvailable=True` and exercise Durable Objects, WebSockets, and SQLite state on the canary pods.
3. An unknown channel fails closed with `InputsReady=False/RuntimeChannelNotFound` and leaves the existing `Deployment` untouched — a typo never rolls a fleet to an unintended image.
4. When the canary is proven, promote: point `stable` at the new digest (update `--workerd-image` and/or the `stable=` entry) and roll the manager; every `stable` Worker rolls once. Move canary Workers back to `stable` (or leave them; identical digests converge).
5. Rollback: repoint the channel at the previous digest — see [Rollback](#rollback) for the `sourceDigest` caveats.

### Stop-All Upgrade (Incompatible Protocol / Storage Jumps)

1. Pause HPA and GitOps auto-sync on both `kworkerd-controller` and affected `Worker`s; record each Worker's `spec.runtime.replicas`.
2. Scale Workers to `0` via `/scale`:
   ```bash
   kubectl -n <ns> scale worker <name> --replicas=0
   ```
   `spec.runtime.replicas: 0` scales any managed, Worker-controlled `Deployment` to `replicas: 0` (`paused: false`) even when the Worker is `Degraded` on `StoreReady=False`, `ClusterKeyMissing`, `RuntimeClassNotFound`, `InvalidResources`, `InputsReady=False`, or child/Deployment apply refusals, while keeping the `Degraded` condition visible. Foreign or unowned `Deployment`s are never touched — verify `Deployment.status.replicas == 0` and zero running pods in step 3.
3. Wait until every target `Deployment` reports `status.replicas == 0` and zero pods match `app.kubernetes.io/managed-by=kworkerd,app.kubernetes.io/component=workerd` (do **not** rely on `status.phase == Suspended` alone).
4. Wait for bucket leases to expire and verify versioning/soft-delete are disabled; take a bucket backup under each `status.bucketPrefix` if desired.
5. Update `--workerd-image` (and `--stager-image` if needed), wait for `kworkerd-controller` Ready, and confirm `status.reconciledRevision.workerdImage` updates on all healthy Workers.
6. Restore original replicas via `/scale` (or Git), re-enable HPA/GitOps, and verify `Ready=True`.

### Rollback

Revert `--workerd-image` to the prior `@sha256:` digest. Rolling back reproduces the prior `sourceDigest` **only** when `kworkerd-hmac-key`, `--stager-image`, source/overlay, and referenced object `UID`/`resourceVersion`s are unchanged. Digest equality does **not** guarantee SQLite/DO backward readability — keep DO schemas backward-readable during upgrade windows.

## 5. Frozen-`Deployment` Boundary (`#9`) & `v0.3.0` Runtime Flags

If a previously valid `optional: true` `configMapRef`/`secretRef` (or any ref) is deleted and recreated as a `kubernetes.io/service-account-token` Secret or a `kworkerd`-managed object, the controller fails closed with `InvalidResources` and **freezes** the existing `Deployment` rather than mutating a running fleet. Remediation: delete or rename the conflicting object (never place tenant refs in `kworkerd-controller`/`kworkerd-system`), then confirm the Worker clears `InvalidResources`.

**Cross-origin OCI Bearer realms (`--allowed-bearer-realms`):** Built-in HTTPS rules permit Docker Hub (`auth.docker.io`) and GitLab (`gitlab.com/jwt/auth`). For Harbor or self-hosted registries behind an external token service, pass up to 32 comma-separated `scheme://host[:port][/path]` entries (exact origin + wire-path match; no wildcards, userinfo, query strings, `ForceQuery`, `RawPath`, or fragments). Changes require a manager restart and apply to subsequent `stage` runs.

**Controller concurrency (`--worker-concurrency` / `--store-concurrency`):** Both default to **`4`** (up from `1` in `v0.1.0`, valid range `1..64`), eliminating head-of-line blocking behind slow bucket probes at the cost of up to ~4× worst-case parallel direct API-server requests during bursts. Pass `--worker-concurrency=1 --store-concurrency=1` on tightly constrained control planes.

**`v0.3.0` runtime flags:** `--workerd-image-channels` (staged `workerd` rollout channels, §4 Channel Promotion), the HA manager default (`replicas: 2` + `RollingUpdate` + `PDB`; opt out with `hack/render-install.sh --replicas 1`), and the opt-in manager `NetworkPolicy` rendered by `--api-cidr` (dual-stack IPv4/IPv6; the default `install.yaml` omits it). `ClusterStore.spec.s3.addressingStyle` (`Auto|Path|VirtualHosted`) and the stager purge flag `--s3-addressing-style` are per-store/per-purge settings, not manager flags. **`14A` (`v0.5.0-prep`)** adds 6 route flags (`--default-gateway`, `--default-gateway-section-name`, `--default-route-domain`, `--default-route-scheme`, `--allowed-route-domains`, `--allowed-route-gateways`). See [docs/api-reference.md §8](api-reference.md#8-manager-cli-flags) for all 31 manager flags.

## 6. Bucket Backup, Restore & Telemetry Lifecycle

- Disable bucket object versioning and soft delete (`workerd` renews leases every few seconds).
- **`spec.s3.addressingStyle` ops note (`v0.3.0`):** `Auto` (default) keeps the historical behavior — path-style when a custom `spec.endpoint` is set, virtual-hosted otherwise. Set `Path` or `VirtualHosted` explicitly when a provider demands one style (the choice is wired to the operator probe, the stager `purge` via `--s3-addressing-style`, and upstream `workerd`'s `AWS_VIRTUAL_HOSTED_STYLE_REQUEST`). Changing it re-probes the store; verify `BucketReachable=True` before rolling Workers, and remember `spec.bucket` itself is immutable — recreate the `ClusterStore` to change buckets.
- Attach a bucket lifecycle rule scoped strictly to **`*/v1/services/telemetry/*`** (never `*/v1/nodes/*` or `*/v1/do/*`) when using `WORKERD_OTEL=1`, plus an abort-incomplete-multipart-uploads rule for `r2_buckets`.
- **OTel Collector `k8sattributes` note (`v0.3.0`):** `workerd 2026-12-23` **ignores** `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` — the exported `service.name` is always the `Worker.metadata.name`, so same-named Workers in different namespaces collapse into one service. Run an OpenTelemetry Collector with the **`k8sattributes` processor** in front of your backend to enrich spans with `k8s.namespace.name` / `k8s.pod.name`, or give each environment a distinct Worker name (see [migration.md](migration.md) §5).
- Back up only while all Writers for a `status.bucketPrefix` are scaled to `0` and leases have expired. Restore into the exact same `<bucket>/<namespace>/<name>/` prefix with `Worker` scaled to `0`, then scale back up.

## 7. Custom `kworkerd_*` Metrics (`v0.3.0` Block 12.1, `v0.4.0` Block 13.2, `v0.5.0-prep` Block 14A)

The controllers emit 10 custom Prometheus metrics on the manager's metrics endpoint (default `127.0.0.1:8080`, fail-closed; expose them with the opt-in `config/monitoring/{metrics-overlay,service,servicemonitor}.yaml`):

| Metric | Type | Labels | Meaning |
| :--- | :--- | :--- | :--- |
| `kworkerd_worker_info` | gauge | `namespace`, `worker`, `store`, `channel`, `source_type` | One series per tracked Worker, always `1` |
| `kworkerd_worker_ready` | gauge | `namespace`, `worker` | `1` when the Worker's `Ready` condition is `True` |
| `kworkerd_worker_phase` | gauge | `namespace`, `worker`, `phase` | The current phase reads `1`, every other phase `0` |
| `kworkerd_worker_route_ready` | gauge | `namespace`, `worker` | `1` when `spec.route` is set and `RouteReady=True`, `0` otherwise; deleted when `spec.route` is unset |
| `kworkerd_worker_expired_total` | counter | *(none)* | Total Workers deleted upon `spec.lifecycle` expiry (pre-initialized to `0`) |
| `kworkerd_clusterstore_bucket_reachable` | gauge | `store`, `provider` | `1` when the bucket probe passed (Workload Identity stores carry no series) |
| `kworkerd_store_probe_duration_seconds` | histogram | `store`, `provider`, `result` | Duration of one bucket probe |
| `kworkerd_purge_total` | counter | `result` (`succeeded`/`failed`/`skipped`) | Purge outcomes; pre-initialized to `0` so the first failure is visible |
| `kworkerd_fleet_rollout_in_flight` | gauge | `channel` | Worker fleet rollouts currently mid-rollout, per runtime channel (`--max-concurrent-fleet-rollouts`) |
| `kworkerd_fleet_rollout_blocked` | gauge | `channel`, `reason` (`paused`/`concurrency_limit`/`circuit_breaker`) | Worker rollouts held by the fleet rollout gate, per channel and hold reason |

## 7b. Routes & Ephemeral Lifecycle Operations (`14A`, `v0.5.0-prep`)

- **Installing Gateway API CRDs later:** if `spec.route` is set before Gateway API CRDs exist, the Worker reports `RouteReady=False/GatewayAPINotInstalled`. Direct discovery re-probes every `15s` and resumes automatically once CRDs appear (applying via `DynamicRESTMapper` cache-miss refresh); **restart the manager** to activate the leader-only event-driven `HTTPRouteCache` watch for instant `status.parents` updates. Conversely, uninstalling Gateway API CRDs while an active `HTTPRouteCache` watch is running causes expected reflector `Failed to watch ... HTTPRoute: the server could not find the requested resource` log lines until the CRDs return or the manager restarts.
- **Scoped `httpIngressFrom` caveat:** `RouteIngressBlocked` fires only for explicit `httpIngressFrom: []`. A non-empty scoped allowlist that omits the Gateway data-plane pods silently blocks HTTP traffic — include the Gateway namespace/pod peer explicitly whenever `spec.route` is set.
- **NTP & leader clock:** `spec.lifecycle` expiry runs exclusively on the leader and compares against the leader's wall clock (requeue capped at `24h`). Keep cluster nodes NTP-synced.
- **GitOps `ttlAfterCreated` vs. CI `expiresAt`:** never leave a past `expiresAt` in a GitOps repo with auto-sync enabled (causes a recreate/delete loop and repeated `Purge` Jobs); use `ttlAfterCreated` for GitOps sandboxes or disable auto-sync / remove manifests on PR close.
- **CRD downgrade warning:** rolling the `Worker` CRD back to `v0.4.0` prunes `spec.route`, `spec.lifecycle`, `status.url`, and `status.expiresAt` from stored objects. Do **not** downgrade the CRD once those fields are used.
- **`kubectl get wk` columns:** `URL` and `Expires` printcolumns now appear for all Workers (blank for `v0.4.0` objects); scripts parsing positional columns should switch to `-o jsonpath` / `-o json`.

No `kube-state-metrics` `customResourceState` workaround is needed anymore: `KworkerdPurgeFailed`, `KworkerdWorkerDegraded`, `KworkerdStoreUnreachable`, and `KworkerdFleetRolloutHalted` read these series directly. No label ever carries a digest, revision, pod label, or Secret value, and a deleted Worker/ClusterStore leaves no series behind.

---

## Alert Runbooks

These eight anchors match `runbook_url` in [`config/monitoring/prometheusrule.yaml`](../config/monitoring/prometheusrule.yaml).

<a id="alert-reconcile-errors"></a>
### KworkerdReconcileErrors

- **Expression:** `sum by (controller) (increase(controller_runtime_reconcile_errors_total{controller=~"worker|clusterstore"}[5m])) > 0` (`for: 5m`, `warning`).
- **Triage:** Check `kubectl -n kworkerd-controller logs -l app.kubernetes.io/component=manager --tail=200`. Look for API-server connectivity, RBAC denials, or sustained optimistic-locking conflicts (isolated namespace-teardown races like `ssa-w` in Step 9.3 Run 2 clear immediately and do not sustain for `5m`).
- **Mitigation:** Fix API-server/egress `NetworkPolicy` or conflicting field managers; escalate if errors persist after 15 minutes.

<a id="alert-reconcile-panics"></a>
### KworkerdReconcilePanics

- **Expression:** `sum by (controller) (increase(controller_runtime_reconcile_panics_total{controller=~"worker|clusterstore"}[5m])) > 0` (`for: 1m`, `critical`).
- **Triage:** Immediately capture manager logs (and `--previous` if restarted) before collecting pod events.
- **Mitigation:** Capture the stack trace and affected `Worker`/`ClusterStore` manifest (scrubbing any sensitive names), pause rollouts if widening, and file an issue or roll back to the previous controller image digest.

<a id="alert-leader-lost"></a>
### KworkerdLeaderLost

- **Expression:** `max(leader_election_master_status{name="kworkerd-controller"}) == 0` (`for: 2m`, `critical`).
- **Note:** This alert catches a running manager unable to hold the Lease; scrape-down / 0 replicas is covered by `KworkerdManagerDown` and Prometheus `up`.
- **Triage:** Check `kubectl -n kworkerd-controller get lease kworkerd-controller -o yaml`, pod logs, and API-server latency/reachability (`--api-cidr` in `NetworkPolicy/kworkerd-controller`).
- **Mitigation:** Restore API-server egress/DNS connectivity or restart the stuck manager pod; note a restart after `kworkerd-hmac-key` deletion triggers one rollout per eligible Worker (§2).

<a id="alert-manager-down"></a>
### KworkerdManagerDown

- **Expression:** `kube_deployment_status_replicas_available{namespace="kworkerd-controller",deployment="kworkerd-controller"} < 1` (`for: 3m`, `critical`; requires `kube-state-metrics`).
- **Impact:** Existing `workerd` pods continue serving traffic, but no new `Worker`s, rotations, `Purge` `Job`s, or status updates reconcile until the manager returns.
- **Triage:** Check `kubectl -n kworkerd-controller describe deploy,pods kworkerd-controller` for `ImagePullBackOff`, `CrashLoopBackOff`, node pressure, or invalid `--workerd-image`/`--stager-image` flags.
- **Mitigation:** Restore image pullability, resources, or valid CLI flags and wait for `Ready`.

<a id="alert-purge-failed"></a>
### KworkerdPurgeFailed

- **Expression:** `increase(kworkerd_purge_total{result="failed"}[15m]) > 0` (`for: 5m`, `warning`; emitted by the manager itself since Block 12.1 — **no `kube-state-metrics` required**).
- **Note:** `for: 5m` matches `activeDeadlineSeconds=300`. The counter is pre-initialized to `0` for all three results, so the very first failure after a manager start is visible. Inspect pod logs to distinguish retrying `backoffLimit` attempts from a terminal `Failed` `Job`.
- **Triage:** Follow §3 (`describe job <name>-purge`, `logs job/<name>-purge`, check `Worker` conditions for `foregroundDeletion` or `CredentialsInvalid`).
- **Mitigation:** Fix store reachability/credentials/IAM and delete the failed `Job` (`kubectl -n <ns> delete job <name>-purge --cascade=foreground`) to trigger retry, or apply `kworkerd.io/skip-purge-on-delete="true"` only if manual bucket cleanup is planned.

<a id="alert-worker-degraded"></a>
### KworkerdWorkerDegraded

- **Expression:** `kworkerd_worker_phase{phase="Degraded"} == 1` (`for: 5m`, `warning`; custom `kworkerd_*` metric, no `kube-state-metrics` required).
- **Meaning:** A Worker has been in the `Degraded` phase for 5 minutes. The series carries `namespace` and `worker` labels.
- **Triage:** Read the Worker's `Ready` condition reason for the cause: `kubectl -n <ns> get worker <name> -o jsonpath='{.status.conditions}'` — common reasons are `StoreNotFound`/`StoreTerminating` (store side), `ClusterKeyMissing`, `ReferenceNotFound`/`BindingNameConflict`/`WranglerJsonInvalid` (inputs), `RuntimeChannelNotFound` (unknown `spec.runtime.channel`), `ForeignObject`/`ImmutableFieldMismatch` (child objects), and `WorkerdCrashLoop`/`ContainerOOMKilled`/`RolloutStalled` (fleet). `kubectl describe worker <name>` also shows the lifecycle Events emitted since Block 12.1.
- **Mitigation:** Fix the named cause (restore the store/Secret/ConfigMap, correct the `wrangler.json`, remove the foreign object, fix the channel name); the condition clears on the next reconcile. A Worker intentionally scaled to `0` reports `Suspended`/`ScaledToZero`, not `Degraded` — except controller-side `InputsReady=False`, which stays `Degraded` even at `replicas: 0` until fixed.

<a id="alert-store-unreachable"></a>
### KworkerdStoreUnreachable

- **Expression:** `kworkerd_clusterstore_bucket_reachable == 0` (`for: 5m`, `critical`; custom `kworkerd_*` metric, no `kube-state-metrics` required). Stores in Workload Identity mode carry no series (their pods probe the bucket on startup).
- **Meaning:** The controller's bucket probe of a `ClusterStore` with static credentials has failed for 5 minutes. The series carries `store` and `provider` labels.
- **Triage:** Check the store's conditions (`kubectl get clusterstore <name> -o jsonpath='{.status.conditions}'`): `BucketReachable=False/BucketUnreachable` names the failed probe step; `CredentialsInvalid` means the bucket refused the credentials. Verify the bucket exists, the endpoint/CIDR egress rules (manager `NetworkPolicy` from `config/networkpolicy/`), DNS, TLS/CA bundle (`caBundleConfigMapRef`), and — for S3-compatible stores — that `spec.s3.addressingStyle` matches what the provider expects.
- **Mitigation:** Restore bucket reachability or fix the credentials/CA; the probe re-runs every `--store-probe-interval` (60s default) and on source changes, and bound Workers recover automatically once `BucketReachable=True`.

<a id="alert-fleet-rollout-halted"></a>
### KworkerdFleetRolloutHalted

- **Expression:** `kworkerd_fleet_rollout_blocked{reason="circuit_breaker"} > 0` (`for: 5m`, `warning`; custom `kworkerd_*` metric, no `kube-state-metrics` required).
- **Meaning:** At least one `Worker` rollout on the labelled `channel` is held with `FleetAvailable=Unknown/RolloutHalted` (`status.phase: RollingOut`) because another `Worker` already running the target `workerd` image reported `WorkerdCrashLoop`, `ContainerOOMKilled`, or `RolloutStalled` while `--halt-rollout-on-degraded` is enabled.
- **Triage:** List `Worker`s on that channel (`kubectl get workers -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,PHASE:.status.phase,REASON:.status.conditions[?(@.type=='FleetAvailable')].reason`), inspect the failing `Worker` pods/events, and either fix the underlying crash, scale the crashing `Worker` to `0` or delete it (both clear the breaker immediately), promote a new channel digest, or temporarily disable `--halt-rollout-on-degraded` for an emergency rollout. Note that pausing the crashing `Worker` with `kworkerd.io/rollout-paused: "true"` does **not** clear the breaker: the pause only holds that Worker's own next rollout, while its live pods keep running the crashing image and keep the breaker tripped.
- **Mitigation:** Clear the breaker at its source — fix the crash and let the Worker recover to `FleetAvailable=True`, scale the crashing Worker to `0`, or delete it; the halted waiters are woken through the gate's wakeup channel and roll automatically once the breaker clears.
