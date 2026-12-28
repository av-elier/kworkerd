# Operations Guide & Runbooks

This guide covers day-2 operations, recovery procedures, and the five Prometheus alert runbooks referenced by [`config/monitoring/prometheusrule.yaml`](../config/monitoring/prometheusrule.yaml).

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
- **`Purge`:** Controller sets `status.phase: Purging`, scales the managed `Deployment` to `0`, waits for all `workerd` pods to terminate, re-validates the `ClusterStore`, and launches deterministic `Job` `<name>-purge` (`backoffLimit: 3`, `activeDeadlineSeconds: ceil(purge-deadline)+30` [default `300`, configurable via `--purge-deadline` `15s..1h` default `4m30s`], `ContractVersion = 5`, no `TTLSecondsAfterFinished`). S3 uses batched `DeleteObjects` (up to 1,000 keys / 4 MiB); GCS uses a 16-worker concurrent pool with per-page and singleflight `401` token refresh.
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
2. Confirm `--stager-image` compatibility (`internal/stagercontract/contract.go` enforces `compatibility_date >= 2024-04-03` syntax only with no upper bound; `--workerd-image` enforces today UTC and its binary ceiling — `2027-01-06` on `workerd 2026-12-23`, `v8 16.1.169.4` — surfacing rejected dates as `WorkerdCrashLoop`). Upgrade `--stager-image` **with or before** the controller if the contract version advances.
3. Update `--workerd-image` on `Deployment/kworkerd-controller` (via Git if GitOps-managed; strategy is `Recreate`).
4. Healthy active Workers roll with `maxSurge: 1, maxUnavailable: 0`, `minReadySeconds: ceil(clusterStopTimeoutMs/1000) + 2`, `progressDeadlineSeconds: max(600, minReadySeconds + 120)`. Active WebSockets on stopping pods close and clients reconnect.
5. Healthy `Suspended` (`replicas: 0`) Workers update their `Deployment` image and `reconciledRevision` while staying `Suspended`.
6. Already-`Degraded` Workers (`StoreReady=False`, `ClusterKeyMissing`, controller-side `InputsReady=False`) return early without updating their `Deployment` until remediated.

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

## 5. Frozen-`Deployment` Boundary (`#9`) & `v0.2.0` Runtime Flags

If a previously valid `optional: true` `configMapRef`/`secretRef` (or any ref) is deleted and recreated as a `kubernetes.io/service-account-token` Secret or a `kworkerd`-managed object, the controller fails closed with `InvalidResources` and **freezes** the existing `Deployment` rather than mutating a running fleet. Remediation: delete or rename the conflicting object (never place tenant refs in `kworkerd-controller`/`kworkerd-system`), then confirm the Worker clears `InvalidResources`.

**Cross-origin OCI Bearer realms (`--allowed-bearer-realms`):** Built-in HTTPS rules permit Docker Hub (`auth.docker.io`) and GitLab (`gitlab.com/jwt/auth`). For Harbor or self-hosted registries behind an external token service, pass up to 32 comma-separated `scheme://host[:port][/path]` entries (exact origin + wire-path match; no wildcards, userinfo, query strings, `ForceQuery`, `RawPath`, or fragments). Changes require a manager restart and apply to subsequent `stage` runs.

**Controller concurrency (`--worker-concurrency` / `--store-concurrency`):** Both default to **`4`** in `v0.2.0` (up from `1` in `v0.1.0`, valid range `1..64`), eliminating head-of-line blocking behind slow bucket probes at the cost of up to ~4× worst-case parallel direct API-server requests during bursts. Pass `--worker-concurrency=1 --store-concurrency=1` on tightly constrained control planes. See [docs/api-reference.md §8](api-reference.md#8-manager-cli-flags) for all flags.

## 6. Bucket Backup, Restore & Telemetry Lifecycle

- Disable bucket object versioning and soft delete (`workerd` renews leases every few seconds).
- Attach a bucket lifecycle rule scoped strictly to **`*/v1/services/telemetry/*`** (never `*/v1/nodes/*` or `*/v1/do/*`) when using `WORKERD_OTEL=1`, plus an abort-incomplete-multipart-uploads rule for `r2_buckets`.
- Back up only while all Writers for a `status.bucketPrefix` are scaled to `0` and leases have expired. Restore into the exact same `<bucket>/<namespace>/<name>/` prefix with `Worker` scaled to `0`, then scale back up.

## 7. Optional `kube-state-metrics` `customResourceState` Snippet

Custom `kworkerd_*` CRD-condition gauges are deferred post-`v0.1.0`. If you want Prometheus metrics for `Worker` `Degraded` or `ClusterStore` `BucketReachable=False` today, configure `kube-state-metrics` `customResourceState`:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: ksm-kworkerd-crs
  namespace: monitoring
data:
  config.yaml: |
    spec:
      resources:
        - groupVersionKind: { group: kworkerd.io, version: v1alpha1, kind: Worker }
          labelsFromPath:
            namespace: [metadata, namespace]
            worker: [metadata, name]
          metrics:
            - name: kworkerd_worker_condition
              help: "Worker status condition state"
              each:
                type: Gauge
                gauge:
                  path: [status, conditions]
                  labelFromKey: status
                  labelsFromPath:
                    type: [type]
                    reason: [reason]
                  valueFrom: [status]
```

*(Adjust `valueFrom`/condition mapping to match your `kube-state-metrics` version's `customResourceState` schema.)*

---

## Alert Runbooks

These five anchors match `runbook_url` in [`config/monitoring/prometheusrule.yaml`](../config/monitoring/prometheusrule.yaml).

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

- **Expression:** `(kube_job_status_failed > 0) * on (namespace, job_name) group_left () kube_job_labels{label_app_kubernetes_io_managed_by="kworkerd",label_app_kubernetes_io_component="purge"}` (`for: 5m`, `warning`; requires `kube-state-metrics` with `--metric-labels-allowlist=jobs=[app.kubernetes.io/managed-by,app.kubernetes.io/component]`).
- **Note:** `for: 5m` matches `activeDeadlineSeconds=300`. Inspect pod logs to distinguish retrying `backoffLimit` attempts from a terminal `Failed` `Job`.
- **Triage:** Follow §3 (`describe job <name>-purge`, `logs job/<name>-purge`, check `Worker` conditions for `foregroundDeletion` or `CredentialsInvalid`).
- **Mitigation:** Fix store reachability/credentials/IAM and delete the failed `Job` (`kubectl -n <ns> delete job <name>-purge --cascade=foreground`) to trigger retry, or apply `kworkerd.io/skip-purge-on-delete="true"` only if manual bucket cleanup is planned.
