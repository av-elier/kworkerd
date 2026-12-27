# Block 4 — Worker child resources and pod runtime

Block 4 builds the Kubernetes resources that turn a bound `Worker` into a running `workerd` cluster: the cluster key, the `Deployment` and pod template, the `Service`, `NetworkPolicy`, and `PodDisruptionBudget`, the status counts and `/scale` contract, telemetry wiring, and rollout tracking. It covers roadmap sub-blocks 4.1 to 4.5, the R1 spike on `cloudflare/workerd`, the two criteria handed off from Block 3 (revocation and rotation leave the fleet unscaled, and rotation changes the pod template annotation), and the open follow-ups assigned to Block 4's k3d run.

| Step | Roadmap sub-blocks | Scope |
| :--- | :--- | :--- |
| 4.1 | 4.3 | Cluster key (`<name>-cluster-key`), `ClusterKeyReady` condition, missing-key detection without `get` on `Secret`s |
| 4.2 | 4.1 (plus R1 spike, plus Block 3 hand-off) | `Deployment` and pod template, inline `<name>-source` `ConfigMap`, credential/CA mounts and revision annotation, memory check, `RuntimeClass` existence check, `Deployment` write RBAC + `RuntimeClass` read RBAC |
| 4.3 | 4.2 | `Service`, `NetworkPolicy` (with opt-out flag), `PodDisruptionBudget`, `Service`/`NetworkPolicy`/`PDB` write RBAC |
| 4.4 | 4.4, 4.5 | Status counts, selector, `serviceName`, `reconciledRevision`, telemetry wiring, `/scale`, `progressDeadlineSeconds`, rollout and init-container failure tracking, `Pod` read RBAC |
| 4.5 | the run of the block on k3d | Test plan, gate, execution (including Block 2 and Block 3 follow-ups), results review, cleanup |

## R1 spike — `cloudflare/workerd` under the `restricted` profile

Roadmap risk R1 requires smoke-testing the pinned `cloudflare/workerd` image as UID 65532 on a read-only root filesystem before any pod template work. The probe ran in WSL Podman (`FedoraLinux-43`) against RustFS (`docker.io/rustfs/rustfs@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c`) on an internal bridge network (`--internal`), with all temporary containers and the network removed afterwards. Transcript: `<scratch>/r1-probe.log`.

- **Image inspected:** `docker.io/cloudflare/workerd@sha256:21173d88ca2c990bfc90e8fa5e3d12ce9d782d6af1811f0a4e5f262adf6d622d` (`workerd 2026-12-17`, `v8 16.0.141.12`). `USER=65532:65532`, `ENTRYPOINT=["/usr/local/bin/workerd","serve","/app","--socket-addr=http=*:8787"]`, `CMD=null`, `ENV=["PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin","SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"]`.
- **Flags and variables confirmed in `workerd serve --help`:** `--experimental`, `--cluster-addr <addr>`, `--cluster-advertise <addr>`, `--data-dir <dir>`, `--verbose`, `WORKERD_CLUSTER_KEY`, `WORKERD_CLUSTER_KEY_FILE`, `WORKERD_CLUSTER_BUCKET`, `AWS_ENDPOINT_URL_S3`, `AWS_ENDPOINT_URL`, `AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_CREDENTIALS_FILE`, `AWS_VIRTUAL_HOSTED_STYLE_REQUEST`, `GOOGLE_APPLICATION_CREDENTIALS`, `WORKERD_SHUTDOWN_DELAY_MS`, `WORKERD_CLUSTER_STOP_TIMEOUT_MS`, `WORKERD_ISOLATE_MEMORY_MB`, and `GET /ready` on the cluster address (`200` once serving, `503` from the first `SIGTERM`).
- **Without `"no_bundle": true` on read-only `/app`:** exits `1` with `/app/wrangler.json: /app/.wrangler/tmp/bundle-1-0: Read-only file system (os error 30). esbuild bundles main there. Set "no_bundle": true in the wrangler config to serve the modules as they are.`
- **With a trailing slash in `WORKERD_CLUSTER_BUCKET` (`s3://r1probe/ns/wk/`):** exits `1` with `cluster: could not load deployments from s3://r1probe/ns/wk/: bucket: GET ns/wk//v1/deploy/catalog.json: 400 InvalidArgument`. In Step 4.2, trim the trailing `/` from `status.bucketPrefix` **only** when constructing `WORKERD_CLUSTER_BUCKET`; `status.bucketPrefix` itself keeps the trailing `/` for `Purge` safety.
- **Restricted PSS run (`--user 65532:65532 --read-only --cap-drop ALL --security-opt no-new-privileges`, read-only `/app`, writable `/data` tmpfs, `"no_bundle": true`, `WORKERD_CLUSTER_BUCKET=s3://r1probe/ns/wk`):** `GET :7000/ready` returned `200` on attempt 1; two HTTP requests exercising a SQLite Durable Object returned `count=1` (`200`) and `count=2` (`200`); on `SIGTERM`, `GET :7000/ready` returned `503`, stderr logged `drain signal received: serving for 2.0 s more (shutdownDelayMs), then draining`, and the container exited `0`.
- **Note saved for Block 6:** `workerd serve --help` says `secrets_store_secrets read <NAME> from the environment at startup (upper-cased, non-alphanumerics as _, e.g. api-key -> API_KEY)`. The current docs say `WORKERD_SECRET_<NAME>`. Block 6 must probe and reconcile this before wiring `secretsStoreRefs`.
- **Not probed in R1:** `gs://` with `GOOGLE_APPLICATION_CREDENTIALS`, `SSL_CERT_FILE` custom CA override, `OTEL_EXPORTER_OTLP_*`, and `WORKERD_OTEL=1`.

---

## Step 4.1 — Cluster key (`<name>-cluster-key`)

### Plan (revised after three plan reviews)

**Goal.** Roadmap sub-block 4.3: every bound `Worker` whose store is ready receives a cluster key `Secret` named `<name>-cluster-key` in its namespace, created once if absent, immutable, carrying 32 cryptographically random bytes hex-encoded (64 lowercase hex characters) under key `key`, with managed labels and a controller `OwnerReference` pointing to the `Worker` (`blockOwnerDeletion: true`). If `<name>-cluster-key` disappears after it has been created (while the fleet runs), the controller sets `ClusterKeyReady=False` (`ClusterKeyMissing`) and **never** regenerates a new key — even across a transient foreign `Secret` under that name — because `workerd` has no gradual key rollout and a second key would split the cluster.

**Probes made before this plan** (in a temporary copy of `HEAD` outside the worktree against envtest `1.25.0`, `1.28.3`, and `1.35.0`; transcript: `<scratch>/probe-4-1.log`):

- A `JSONPatch` `[{"op":"test","path":"/metadata/name","value":"<name>-cluster-key"}]` decoded into `*metav1.PartialObjectMetadata` (`v1/Secret`) returns `404 NotFound` when the `Secret` is absent, returns `200 OK` with `resourceVersion` unchanged when it exists, and exposes `metadata.labels` and `metadata.ownerReferences` so ownership can be checked without decoding `.data`.
- A `JSONPatch` `test` on `/metadata/labels/app.kubernetes.io~1managed-by` returns `422 Invalid` on a foreign `Secret` and leaves its `resourceVersion` unchanged.
- After deleting the `Secret`, the same `JSONPatch` `test` returns `404 NotFound`.
- Note on wire visibility and metadata limits: `docs/development.md` (RBAC section) notes that the answer of any `PATCH` on a `Secret` carries the full object on the wire, including `.data`, which also enters API server audit logs of `PATCH` requests. Passing `*metav1.PartialObjectMetadata` discards `.data` during JSON decoding; no controller code ever reads or logs the key after creation. Because `PartialObjectMetadata` carries only `ObjectMeta`, it cannot verify `Secret.immutable` or `Secret.type` after creation; that guarantee rests on create-once plus RBAC on `create`/`patch` `secrets`.

**1. API vocabulary (`internal/controller/conditions.go`, `docs/api-reference.md`).**

- Add `ReasonClusterKeyMissing = "ClusterKeyMissing"` to `conditions.go` (and `reasons`) and add its row to `docs/api-reference.md` §7: `ClusterKeyReady` (`False`) / `Ready` (`False`) with reason `ClusterKeyMissing` when the managed `<name>-cluster-key` `Secret` disappeared after creation.
- Update `docs/api-reference.md` §6:
  - `ClusterKeyReady`: state "Managed `<name>-cluster-key` `Secret` exists" (note that mount verification joins in Step 4.2 when the `Deployment` is built).
  - `Ready`: state "Until the fleet exists, `Ready` repeats `StoreReady` while that condition is not `True`, then repeats `ClusterKeyReady` while that condition is not `True`, with the same reason and message, and is `Unknown` with `Reconciling` when both are `True`."
- Update `docs/api-reference.md` §7 `ForeignObject` row: `Condition` column includes `ClusterKeyReady` (`False`), and generalize "a projection of the credentials, which no watch reaches" to "a child object which no watch reaches".
- Update `WorkerConditions` doc comment in `internal/controller/binding.go` (keep `WorkerConditions(store)` behaviour unchanged so `binding_test.go` stays intact), plus stale comments on `ProjectionOptions.Interval` (`worker.go`) and `DefaultProjectionInterval` (`register.go`).
- `ComponentClusterKey = "cluster-key"` and `CondClusterKeyReady = "ClusterKeyReady"` already exist in `conditions.go`.

**2. Key builder and existence probe (`internal/controller/clusterkey.go`).**

- `ClusterKeyName(worker *v1alpha1.Worker) string` returns `worker.GetName() + "-" + ComponentClusterKey` (`<name>-cluster-key`).
- `ClusterKeyEntry = "key"` and `ClusterKeyBytes = 32` (64 lowercase hex chars generated directly with `crypto/rand` in `newClusterKey()`, independent from `hmackey`'s revision-digest key).
- `NewClusterKeySecret(worker *v1alpha1.Worker, hexKey string, scheme *runtime.Scheme) (*corev1.Secret, error)` constructs a fresh `corev1.Secret` (`Type: corev1.SecretTypeOpaque`, `Immutable: ptr.To(true)`, `Data: map[string][]byte{ClusterKeyEntry: []byte(hexKey)}`), labels via `own(secret, worker, ComponentClusterKey, scheme)` (`app.kubernetes.io/managed-by: kworkerd`, `app.kubernetes.io/name: <worker>`, `app.kubernetes.io/component: cluster-key`, and controller `OwnerReference` with `blockOwnerDeletion: true`).
- `checkClusterKey(ctx, direct, worker, scheme)` marshals `[]jsonPatchOperation{{Op: "test", Path: "/metadata/name", Value: name}}` (reusing `jsonPatchOperation` from `storeclaim.go`), patches into `*metav1.PartialObjectMetadata` with `GVK = corev1.SchemeGroupVersion.WithKind("Secret")`, and re-sets `meta.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))` before calling `foreignError` so `Kind` is reliably `"Secret"`. It returns:
  - `Missing` on `404 NotFound`.
  - Any non-`NotFound` error wrapped and returned to `r.fail` (`ReconcileError` + backoff).
  - `Managed` when `IsManaged(meta, worker)` holds **and** `metav1.GetControllerOf(meta)` is non-nil with `UID == worker.GetUID()` (stricter than projections: a cluster-key `Secret` without a matching controller `OwnerReference` is refused as `Foreign`).
  - `Foreign` (with `*ErrForeignObject` from `foreignError`, using `"it has no controller owner reference to this Worker"` when `IsManaged` passed only because no controller owner was set) otherwise.
- `keyWasCreated(worker *v1alpha1.Worker) bool` returns `true` iff `FindCondition(worker.Status.Conditions, CondClusterKeyReady)` is non-nil and has `Status == True || Reason == ReasonClusterKeyMissing`. If `ClusterKeyReady` is absent, `Unknown`, or `False` with any reason other than `ClusterKeyMissing`, `keyWasCreated` is `false`; the subsequent `Create` returns `AlreadyExists` if a key already existed, and the next reconcile re-runs `checkClusterKey`.
- `workerReady(storeReady, clusterKeyReady v1alpha1.Condition) v1alpha1.Condition`: repeats `storeReady` when `storeReady.Status != True`, repeats `clusterKeyReady` when `clusterKeyReady.Status != True`, and returns `Unknown/Reconciling` (`fleetPendingMessage`) when both are `True`.

**3. State machine in `WorkerReconciler` (`internal/controller/worker.go`).**

- Cluster-key reconciliation runs in step 7 of `bind` (including the first reconcile that pins, matching `r.project`, using the resolved `storeName`, not `pinned(worker)`), **if and only if** `StoreCondition(store).Status == True && refused == nil`.
- On all earlier returns (`unbound`, `StoreCondition(store).Status != True`, or `refused != nil`), `<name>-cluster-key` is untouched and `ClusterKeyReady` is **left untouched** (preserved by `WriteStatus`); only `Ready` follows `StoreReady` (or `refused`).
- When `StoreCondition(store).Status == True && refused == nil`:
  1. Set `requeue = r.projectionDelay()` unconditionally for all non-error outcomes (including Workload Identity stores with no projections, because no watch reaches `<name>-cluster-key`).
  2. Call `checkClusterKey(ctx, r.direct, worker, r.client.Scheme())`.
  3. On non-`NotFound` error: return error to `r.fail` (`ReconcileError` + backoff).
  4. `Managed`: set `ClusterKeyReady=True` (`""`, `"Secret <ns>/<name>-cluster-key exists"`).
  5. `Foreign`: do **not** write or delete the object. Check `keyWasCreated(worker)` **first**:
     - If `true`: set `ClusterKeyReady=False/ClusterKeyMissing` with a fixed message naming `<ns>/<name>-cluster-key`, `foreignErr.Why`, and stating that `workerd` cluster keys are never auto-regenerated. (Prevents a transient foreign `Secret` from erasing `keyWasCreated` and triggering silent key regeneration once deleted.)
     - If `false`: set `ClusterKeyReady=False/ForeignObject` with `foreignErr.Error()`.
  6. `Missing`:
     - If `keyWasCreated(worker)` is `true`: **do not regenerate**. Set `ClusterKeyReady=False/ClusterKeyMissing` with a fixed message naming `<ns>/<name>-cluster-key` and stating that `workerd` cluster keys are never auto-regenerated.
     - If `keyWasCreated(worker)` is `false`: generate 32 random bytes, build `NewClusterKeySecret`, call `r.direct.Create(ctx, secret)`.
       - On `AlreadyExists`: return `ErrConflict` so the next reconcile re-runs `checkClusterKey`.
       - On success: set `ClusterKeyReady=True` (`""`, `"Secret <ns>/<name>-cluster-key exists"`).
  7. Set `Ready` via `workerReady(storeReady, clusterKeyReady)` and append/replace `ClusterKeyReady` in `conditions`.
- **Edge case — `Create` succeeded, then `WriteStatus` failed with conflict:** on the next reconcile `checkClusterKey` finds `Managed` (`200 OK`) and sets `ClusterKeyReady=True` without creating a second key.
- **Edge case — `Worker` deleted and re-created with the same name:** GC deletes the old key via `OwnerReference`; the new `Worker` has empty `status.conditions`, so `keyWasCreated` is `false` and creates a fresh key. While GC has not yet removed the old key, the UID mismatch classifies it `Foreign`.
- **RBAC:** **No changes** to `internal/controller/rbac.go`, `config/rbac/role.yaml`, or `test/manifests/rbac_test.go`. `OwnerReferencesPermissionEnforcement` is satisfied by the existing `update` on `workers/finalizers`.
- **Secret safety:** never log the generated key, never include it in errors, conditions, or annotations.

**4. Tests.**

- `internal/controller/clusterkey_test.go` (unit): `ClusterKeyName`, `newClusterKey` (64 lowercase hex chars, two calls distinct), `NewClusterKeySecret` (`Opaque`, `Immutable: true`, 64 lowercase hex chars under `key`, labels, controller `OwnerReference` with `blockOwnerDeletion: true`), `keyWasCreated` table (`nil`, `True`, `False/ClusterKeyMissing`, `False/ForeignObject`, `Unknown/Reconciling`, `False/ReconcileError`), `workerReady` combination table.
- `internal/controller/clusterkey_envtest_test.go` (envtest):
  - Created on first bind when `StoreReady=True` (both static and Workload Identity stores), two `Worker`s receive distinct 64-hex keys, `Immutable: true`, controller `OwnerReference` (`blockOwnerDeletion: true`), `ClusterKeyReady=True`; repeated reconcile writes nothing (both `Secret` and `Worker` `resourceVersion` unchanged).
  - Not created while `StoreReady != True` (`NoDefaultStore`, `NamespaceNotAllowed`, `StoreTerminating`) or when projection is refused (`refused != nil`).
  - Deleted while bound: next reconcile detects `Missing`, sets `ClusterKeyReady=False/ClusterKeyMissing` and `Ready=False/ClusterKeyMissing`, and creates **no** new `Secret`.
  - Transient foreign `Secret` after key loss (`True -> delete -> foreign -> delete foreign`): stays `ClusterKeyMissing` and creates **no** new `Secret`.
  - Manually restored managed `Secret`: next reconcile sets `ClusterKeyReady=True`.
  - Foreign `Secret` before creation (unlabelled, wrong owner, and labelled-without-controller-ownerRef): left untouched (same `resourceVersion` and data), `Kind == "Secret"` in message, `ClusterKeyReady=False/ForeignObject` and `Ready=False/ForeignObject`; after removing it, next reconcile creates the managed key.
  - `AlreadyExists` race (hooked client creates a managed or foreign `Secret` right before `Create`): returns `ErrConflict`, next reconcile classifies accurately.
  - Revocation (`NamespaceNotAllowed`) leaves `<name>-cluster-key` intact and `ClusterKeyReady` preserved as `True`; re-admission reuses the same key (same `resourceVersion` and value).
- `internal/manager/clusterkey_test.go` (real manager sharing `shared` controllers):
  - Workload Identity `ClusterStore` + `Worker`: waits for `<name>-cluster-key` and `ClusterKeyReady=True`; deletes `<name>-cluster-key`; asserts `ClusterKeyReady=False/ClusterKeyMissing` arrives automatically within `2 * storeProbeInterval` with **no** external event and **no** `Secret` recreated; asserts the 64-hex key never appears in `controllersInst.logs` and no `get`/`list`/`watch` of `Secret`s reaches the `Worker`'s namespace.
- `test/manifests/role_test.go`: wait for `under-the-role-cluster-key` (`Immutable: true`, 64 lowercase hex chars, controller `OwnerReference` with `blockOwnerDeletion: true`) and `ClusterKeyReady=True` on `under-the-role`; assert `asManager.Get` on `under-the-role-cluster-key` returns `Forbidden`; delete `under-the-role-cluster-key`, bump a label on `under-the-role` (since `StoreProbeInterval=0`), and wait for `ClusterKeyReady=False/ClusterKeyMissing` with no `Secret` recreated; assert the key value never appears in `logs`.

**5. Documentation.**

- `docs/api-reference.md` §6 (`ClusterKeyReady`, `Ready`) and §7 (`ClusterKeyMissing`, `ForeignObject`).
- `docs/development.md`: `<name>-cluster-key` (`Create` once, `PartialObjectMetadata` `JSONPatch` existence check without `get` on `secrets`, audit-log/wire-level visibility note, `immutable`/`type` limit, `blockOwnerDeletion: true` GC note, and updated requeue note on line 109 covering all `StoreReady=True` `Worker`s).

**Commits.** Three: (1) `conditions.go`, `clusterkey.go`, `worker.go`, `binding.go` & `register.go` comments, `clusterkey_test.go`, `docs/api-reference.md`; (2) `clusterkey_envtest_test.go`, `internal/manager/clusterkey_test.go`, `test/manifests/role_test.go`, `docs/development.md`; (3) step record naming commits 1–2 and mutation results.

**Acceptance.**

1. Bound `Worker` with `StoreReady=True` gets `<name>-cluster-key` (`Opaque`, `Immutable: true`, 64 lowercase hex chars under `key`, distinct across `Worker`s, managed labels, controller `OwnerReference` with `blockOwnerDeletion: true`), and `ClusterKeyReady=True`. No key is created while `StoreReady != True` or when a projection is refused.
2. Repeated reconcile writes nothing: neither the `Secret` nor the `Worker` `resourceVersion` moves.
3. Deleting `<name>-cluster-key` after creation is detected within one requeue interval on a Workload Identity `Worker` with no external event, sets `ClusterKeyReady=False/ClusterKeyMissing` and `Ready=False/ClusterKeyMissing`, creates no new `Secret` (even across a transient foreign `Secret`), and recovers on manual managed restoration.
4. A foreign `Secret` (including one without a controller `OwnerReference`) before creation is never modified or deleted, reports `ClusterKeyReady=False/ForeignObject` and `Ready=False/ForeignObject` with `Secret` in the message, and removing it lets the controller create the key.
5. Revoking namespace admission leaves `<name>-cluster-key` intact and `ClusterKeyReady` preserved; re-admitting reuses it.
6. No RBAC change: `get` on `secrets` outside the two `Role`s stays refused; `TestManagerRunsUnderItsRole` creates, checks, detects deletion of, and refuses `get` on `<name>-cluster-key`; the key value never appears in `status`, condition messages, or manager logs.
7. `TestVocabularyMatchesTheAPIReference`, `hack/verify-crds.sh`, `hack/lint.sh`, `hack/build.sh`, `go vet ./...`, and `hack/test.sh` pass on `1.25.0`, `1.28.3`, and `1.35.0`.

**Out of scope for this step.** `Deployment` and pod template (4.2), `Service`/`NetworkPolicy`/`PDB` (4.3), status counts/telemetry/rollout (4.4), `k3d` run (4.5).

### Plan review

Three independent reviewers read the first version of the plan at `6f2da55`: Kubernetes API design (`mistral-5-0-flash`), cloud-native (`mistral-5-0-nano`), and work plan (`gemini-4-neon`). All three returned `sound with changes`; the work-plan review reported six major findings, which triggers a focused second review on `gemini-4-neon` after the implementation commits land.

| Reviewer | Severity | Finding | Handling |
| :--- | :--- | :--- | :--- |
| Mistral 5 Flash (API design) | major | `docs/api-reference.md` §6 `Ready` row omits `ClusterKeyReady` from the chain | Accepted: added §6 update to Commit 1. |
| Mistral 5 Flash (API design) | major | §6 `ClusterKeyReady` says "exists and is mounted" before the `Deployment` exists | Accepted: narrowed to "exists" in 4.1; mount check joins in 4.2. |
| Mistral 5 Flash (API design) | major | `PartialObjectMetadata` cannot see `immutable`/`type`, and `IsManaged` accepts no controller `OwnerReference` | Accepted: tightened `checkClusterKey` to require a controller `OwnerReference` matching `worker.UID`, and documented the `immutable`/`type` limit in `docs/development.md`. |
| Mistral 5 Flash (API design) | minor | §7 `ForeignObject` row lists `Ready` only and names projections only | Accepted: added `ClusterKeyReady` and generalized to child objects without a watch. |
| Mistral 5 Flash (API design) | minor | Ambiguous what happens to `ClusterKeyReady` when `StoreReady != True` | Accepted: `ClusterKeyReady` is left untouched; only `Ready` follows `StoreReady`. |
| Mistral 5 Flash (API design) | minor | `hmackey.NewKey()` doc describes revision-digest key | Accepted: generate 32 bytes directly with `crypto/rand` in `clusterkey.go`. |
| Mistral 5 Flash (API design) | minor | `WorkerConditions` doc comment becomes stale | Accepted: updated in Commit 1 alongside `worker.go`. |
| Mistral 5 Nano (cloud-native) | high | Requeue gap for Workload Identity mode (`requeue = 0` when no credentials exist) | Accepted: set `requeue = r.projectionDelay()` unconditionally when `StoreReady=True && refused == nil`; added WI test in `internal/manager`. |
| Mistral 5 Nano (cloud-native) | medium | `.data` traverses wire and audit logs on `PATCH` | Accepted: documented audit-log visibility in `docs/development.md`. |
| Mistral 5 Nano (cloud-native) | medium | `keyWasCreated` handling of `Unknown` / other `False` reasons unstated | Accepted: stated explicitly in §2 (treated as `false`, relying on `AlreadyExists`). |
| Mistral 5 Nano (cloud-native) | low | Clarify trailing `/` is trimmed only for `WORKERD_CLUSTER_BUCKET`, not `status.bucketPrefix` | Accepted: clarified in R1 spike section. |
| Mistral 5 Nano (cloud-native) | low | Document `blockOwnerDeletion: true` GC interaction | Accepted: added to `docs/development.md` scope. |
| Gemini 4 Neon (work plan) | major | `ForeignObject` after key creation erases `keyWasCreated` and enables silent regeneration | Accepted: check `keyWasCreated(worker)` first in the `Foreign` branch; keep `ClusterKeyMissing`; added unit + envtest cases. |
| Gemini 4 Neon (work plan) | major | `bind` gate conflated `pin` with resolved `storeName`, and omitted requeue/error/preservation details | Accepted: gated on `StoreCondition(store).Status == True && refused == nil` in step 7 (first reconcile included); documented `Patch` error and `WriteStatus` preservation. |
| Gemini 4 Neon (work plan) | major | Missing `internal/manager/clusterkey_test.go` for real requeue and log-leak check | Accepted: added to §4 and Commit 2. |
| Gemini 4 Neon (work plan) | major | `TestManagerRunsUnderItsRole` check underspecified and raced with store evaluation | Accepted: wait for `under-the-role-cluster-key` + `ClusterKeyReady=True`, check `OwnerReference`, `Forbidden` on `Get`, delete detection via label bump, and no key in logs. |
| Gemini 4 Neon (work plan) | major | Acceptance criteria lacked requeue falsifiability, pre-ready negative case, and no-leak guarantee | Accepted: tightened Acceptance 1–7. |
| Gemini 4 Neon (work plan) | major | Block 4 summary table misassigned child RBAC across Steps 4.2–4.4 | Accepted: split RBAC accurately across 4.2 (`Deployment` + `RuntimeClass`), 4.3 (`Service`/`NetworkPolicy`/`PDB`), and 4.4 (`Pod`). |
| Gemini 4 Neon (work plan) | minor | Stale docs and comments in `api-reference.md`, `development.md`, `worker.go`, `register.go` | Accepted: listed all in Commits 1 and 2. |
| Gemini 4 Neon (work plan) | minor | Commit 2 bundled step record; missing `scheme` arg, `Ready` helper name, `AlreadyExists` test | Accepted: split into 3 commits, added `scheme` arg + GVK re-set, named `workerReady`, added `AlreadyExists` test. |
| Gemini 4 Neon (work plan) | nit | Reuse `jsonPatchOperation` and assert distinct keys across two `Worker`s | Accepted. |

### Implementation and verification

Step 4.1 landed in three commits (plus this record commit) after the revised plan `689cfef`:

| Commit | Subject |
| :--- | :--- |
| `8139e11` | Step 4.1 (1/3): `conditions.go`, `clusterkey.go`, `worker.go`, `binding.go` & `register.go` comments, `clusterkey_test.go`, `docs/api-reference.md` |
| `2cb25ba` | Step 4.1 (2/3): `clusterkey_envtest_test.go`, `internal/manager/clusterkey_test.go`, `test/manifests/role_test.go`, `docs/development.md` |
| `a1b262c` | Step 4.1: start `realControllers` in `TestManagerClusterKeyRequeueAndNoLeak` (caught by Mutation 3) |

**Plan-vs-implementation check.** Every item in the revised plan landed unchanged. Two test-harness details adapted during execution: `clusterkey_envtest_test.go` uses the package's `direct`/`harness` globals and names its helper `getClusterKeyWorker` to avoid colliding with `readWorker` in `reconciler_test.go`.

**Verification at `2cb25ba` / `a1b262c` / `5e6b696` / `6289d9d`:**
- `./hack/build.sh` — exit `0`
- `./hack/lint.sh` — exit `0`, `0 issues.`
- `./hack/verify-crds.sh` — exit `0`
- `go vet ./...` — exit `0` (via `hack/lint.sh` and reviewed at `9219f7c`)
- `ENVTEST_K8S_VERSION=1.25.0 ./hack/test.sh` — exit `0` (`2cb25ba`, `5e6b696`, `6289d9d`)
- `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh` — exit `0` (`2cb25ba`, `5e6b696`, `6289d9d`)
- `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh` — exit `0` (`2cb25ba`, `5e6b696`, `6289d9d`)
- `TestManagerClusterKeyRequeueAndNoLeak` standalone on `1.25.0`, `1.28.3`, `1.35.0` — exit `0` (`a1b262c`)

**Mutation checks** (outside the worktree, one at a time, transcript: `<scratch>/mutations-4-1.log`):

| Mutation | Test that caught it | Result |
| :--- | :--- | :--- |
| `keyWasCreated` always `false` | `TestClusterKeyLifecycle` (`deleted cluster key was regenerated`) | killed |
| `Foreign` branch skips `keyWasCreated(worker)` | `TestClusterKeyLifecycle` (`want False/ClusterKeyMissing`, got `ForeignObject`) | killed |
| Drop WI `requeue = r.projectionDelay()` | `TestManagerClusterKeyRequeueAndNoLeak` (`ClusterKeyMissing via requeue did not happen within 15 seconds`, re-checked at `a1b262c`) | killed |
| Drop controller `OwnerReference` check in `checkClusterKey` | `TestClusterKeyForeignBeforeCreationAndMissingOwnerRef/labelled_without_controller_ownerRef` | killed |
| Set `Immutable: ptr.To(false)` | `TestClusterKeyLifecycle` (`Secret.Immutable must be true`) | killed |

### Implementation review

One reviewer (`gemini-helium`) read Step 4.1 at `175823f` in a temporary copy outside the worktree, ran `go build`, `go vet`, envtest `1.28.3`, and three mutations (A and B killed, C survived because `controller-runtime` retains GVK on `PartialObjectMetadata`). Verdict: `sound with changes` (0 blockers, 0 majors, 4 minors, 6 nits). All actionable findings were fixed in `5e6b696`:

| Severity | Finding | Handling |
| :--- | :--- | :--- |
| minor | `internal/manager/clusterkey_test.go` checked `secretReads()` only, omitting `secretRequests()` | Fixed in `5e6b696`. |
| minor | `clusterkey_envtest_test.go` omitted static-store, `NoDefaultStore`, `StoreTerminating`, `refused != nil`, wrong `NameLabel`/ownerRef, and managed `AlreadyExists` race subcases | Fixed in `5e6b696`. |
| minor | Step record line overstated that every item in the revised plan landed unchanged | Fixed here (`5e6b696` closes the gap). |
| minor | `TestClusterKeyAlreadyExistsRace` accepted `ErrConflict` on the second reconcile | Fixed in `5e6b696` (`err != nil`). |
| nit | `docs/development.md` said "three" instead of "four" requests for projections with both refs | Fixed in `5e6b696`. |
| nit | `TestWorkerReady` did not assert `Message` equality | Fixed in `5e6b696`. |
| nit | `register.go` `DefaultProjectionInterval` fallback comment still named static credentials only | Fixed in `5e6b696`. |
| nit | `role_test.go` omitted `Ready=False/ClusterKeyMissing` and static-store key presence | Fixed in `5e6b696`. |
| nit | `clusterKeyMissing` wording for post-creation foreign replacement | Fixed in `5e6b696` ("is missing or replaced"). |
| nit | Defensive `meta.SetGroupVersionKind(gvk)` survived mutation C | Kept as defense against future client changes. |

**Focused second review (`gemini-4-neon`, at `9219f7c`).** Checked the fixes for its six prior major findings in a temporary copy outside the worktree against `1.28.3`. Verdict: `sound with changes` (0 blockers, 0 majors, 2 minors, 3 nits); all six prior majors resolved. Remaining findings closed in `6289d9d`:

| Severity | Finding | Handling |
| :--- | :--- | :--- |
| minor | Non-`NotFound` `Patch` error in `checkClusterKey` survived mutation | Added `TestClusterKeyPatchErrorRoutesToFail` in `6289d9d`. |
| minor | Step 7 `StoreCondition(store).Status == True` gate had no direct `TestClusterKey*` test | Added `BucketUnreachable` subcase in `6289d9d`. |
| nit | `TestManagerClusterKeyRequeueAndNoLeak` omitted `Ready=False/ClusterKeyMissing` assertion | Added in `6289d9d`. |
| nit | `role_test.go` built two dynamic clients and skipped static-store key log check | Fixed in `6289d9d`. |
| nit | Verification list omitted `go vet ./...` and post-`5e6b696` runs | Updated above. |

**Step 4.1 closed.** All seven acceptance criteria are met on envtest `1.25.0`, `1.28.3`, and `1.35.0`. Commits of Step 4.1: `6f2da55`, `689cfef`, `8139e11`, `2cb25ba`, `a1b262c`, `175823f`, `5e6b696`, `9219f7c`, `6289d9d`, and this closing commit.

---

## Step 4.2 — `Deployment`, pod template, and inline source `ConfigMap`

### Plan (revised after three plan reviews)

**Goal.** Roadmap sub-block 4.1 (building on the R1 spike above) plus the two criteria handed off from Block 3: reconcile the Worker's `Deployment` (`<ns>/<name>`) and, for `source.inline`, its `<name>-source` `ConfigMap` (`index.js` and optional `wrangler.json`). Match every field in `docs/architecture.md §2` and `docs/api-reference.md §3.4`, run under the `restricted` Pod Security Standard, keep `spec.replicas` decoupled from revocations and rotations, and decide which source revisions annotate the pod template.

**Probes made before this plan** (temporary copy of `HEAD` outside the worktree against envtest `1.25.0`, `1.28.3`, and `1.35.0`; transcripts: `<scratch>/probe-4-2.log` and `scratch\probe-4-2-ssa-rm.log`):

- **`ApplyChild` pitfall found:** copying `desired.Spec` onto `existing.Spec` overwrote server-defaulted fields (`revisionHistoryLimit`, `dnsPolicy`, `imagePullPolicy`, etc.), causing a no-op reapply to report `changed=true` on every reconcile.
- **Fresh-object Server-Side Apply verified on `1.25.0`, `1.28.3`, and `1.35.0`:**
  - Applying a fresh `*appsv1.Deployment` (only owned fields set, `ManagedFields` nil, `FieldOwner("kworkerd")`, `ForceOwnership`) leaves `resourceVersion` and `generation` unchanged on a no-op second apply.
  - `*int32` `Replicas` encodes `0` cleanly (scales `2 -> 0`).
  - Omitting a previously applied annotation from `spec.template.annotations` removes it cleanly.
  - A `Pod` built from the template is accepted in a namespace enforcing `pod-security.kubernetes.io/enforce: restricted`.
  - Changing `spec.selector` fails with `IsImmutableFieldError == true`.
  - Applying a fresh `*corev1.ConfigMap` without `wrangler.json` removes `wrangler.json` cleanly.
  - `nodev1.RuntimeClass` `Get` returns `NotFound` cleanly on all three versions.
  - Follow-up removal probe (`probe-4-2-ssa-rm.log` on `1.25.0`): fresh SSA clears `runtimeClassName`, `tolerations`, and `topologySpreadConstraints` cleanly, while `serviceAccountName` stays set because Go's `omitempty` drops `""`. Setting `serviceAccountName: null` in the marshaled SSA JSON (when cleared) handles removal cleanly; covered by envtest in Step 4.2.

**1. Per-source revision annotations (Block 3.3 hand-off, `internal/controller/projection.go`).**

- `ProjectionRevision` stays unchanged on the projections themselves (so Block 3 tests stay intact). Extract its `%d:%s|` length-prefixed framing into a shared helper and add:
  - `CredentialsRevision(store *v1alpha1.ClusterStore, secret sourceVersion) string` — returns `""` if `store.Spec.CredentialsSecretRef == nil`, else `sha256:<hex>` of provider, bucket, and `CredentialsSecretRef` (`namespace`, `name`, `uid`, `resourceVersion`); no Secret value enters it (D3).
  - `CABundleRevision(store *v1alpha1.ClusterStore, bundle sourceVersion) string` — returns `""` if `store.Spec.CABundleConfigMapRef == nil`, else `sha256:<hex>` of provider, bucket, and `CABundleConfigMapRef` (`namespace`, `name`, `key`, `uid`, `resourceVersion`); no ConfigMap value enters it.
- **Rollout decision:**
  - **`s3://` credentials (`AWS_CREDENTIALS_FILE`):** `workerd` auto-reloads the file on atomic rename (verified in Block 3.3). Do **NOT** annotate `s3://` credential revision onto the pod template — rotating an `s3://` Secret updates `<name>-store-creds` with zero pod rollout.
  - **`gs://` credentials (`GOOGLE_APPLICATION_CREDENTIALS`):** `workerd` does not auto-reload the JSON key. Annotate `kworkerd.io/store-creds-revision` with `CredentialsRevision(store, secret)` so key rotation rolls the pods cleanly without changing `spec.replicas`.
  - **`caBundleConfigMapRef` (`SSL_CERT_FILE`):** `rustls` reads the CA bundle at startup. Annotate `kworkerd.io/store-ca-revision` with `CABundleRevision(store, bundle)` so CA rotation rolls the pods cleanly — and because it is hashed separately from the credentials Secret, rotating an `s3://` Secret on a store that also sets `caBundleConfigMapRef` does **NOT** change `kworkerd.io/store-ca-revision` or trigger a rollout.
- **Inline source rollout note:** inline `code` / `wranglerJson` changes are not annotated onto the pod template in Step 4.2; source-change rollouts join with the stager and HMAC `sourceDigest` in Block 5/6. Documented in `docs/api-reference.md §3.1`.
- **`r.project` return signature (`internal/controller/worker.go`):** returns `(projectedSources, *v1alpha1.Condition, error)` where `projectedSources{secret, bundle sourceVersion, valid bool}`. `valid` is `false` whenever `storeRefusedCredentials(store)` or `isInvalid(err)` holds, and `true` for Workload Identity stores (without an invalid CA bundle) or clean projections. Step 4.2 gates `Deployment` apply on `sources.valid` so a race between `sourceToWorkers` and `ClusterStoreReconciler` never hashes zero `sourceVersion{}` into `kworkerd.io/store-*-revision` or references missing projections.

**2. `RuntimeOptions`, resource validation, and builders (`internal/controller/deployment.go`).**

- Add `RuntimeOptions{WorkerdImage, StagerImage string}` passed to `NewWorkerReconciler`, `RegisterWorker`, and `Register`. Update **all** callers in Commit 2 (`cmd/manager/main.go`, `internal/manager/binding_test.go`, `test/manifests/role_test.go`, `internal/controller/binding_envtest_test.go`, `binding_fake_test.go`, `clusterkey_envtest_test.go`, `projection_envtest_test.go`, `storestatus_envtest_test.go`) with valid non-empty digest-pinned test images so every commit compiles and passes tests.
- Add `ComponentWorkerd = "workerd"` to `internal/controller/conditions.go`.
- Add `ReasonInvalidResources = "InvalidResources"` to `internal/controller/conditions.go` (and `reasons`) and `docs/api-reference.md §7`.
- **Resource defaulting and validation (`resolveResources`):**
  - Default `workerd` resources: requests `cpu: 100m, memory: 256Mi`; limits `cpu: 1, memory: 512Mi`.
  - Default `stage` initContainer resources: requests `cpu: 50m, memory: 64Mi`; limits `cpu: 500m, memory: 256Mi`.
  - When `spec.runtime.resources` (or `stageResources`) is nil/empty, apply the full default `ResourceRequirements`. When the user supplies any field, parse every `IntOrString` quantity with `resource.ParseQuantity` (rejecting unparseable strings or negative values), apply default `requests`/`limits` only where omitted **and** not exceeded by the user's corresponding request/limit (so a valid Burstable `requests: {memory: 1Gi}` without a limit is never broken by a `512Mi` default limit).
  - Parse `appDirSizeLimit` (default `128Mi`) and `workDirSizeLimit` (default `1Gi`); require both `> 0`.
  - Require `requests[name] <= limits[name]` whenever both are set.
  - Whenever effective `workerd` `limits.memory` is set (including the default `512Mi`), require `limits.memory >= appDirSizeLimit + 64Mi` (`AppDirMemoryMargin = 64Mi`).
  - Whenever effective `stage` `limits.memory` is set (including the default `256Mi`), require `limits.memory >= appDirSizeLimit + 32Mi` (`StageMemoryMargin = 32Mi`).
  - Any parse, range, or margin failure returns terminal `FleetAvailable=False/InvalidResources` and `Ready=False/InvalidResources` without modifying any existing `Deployment`.
- **Pod template & `Deployment` fields:**
  - Pod selector & template labels: `app.kubernetes.io/managed-by: kworkerd`, `app.kubernetes.io/name: <name>`, `app.kubernetes.io/component: workerd` (distinct from `Deployment` label `component: deployment`).
  - `MinReadySeconds`: `ceil(clusterStopTimeoutMs / 1000) + 2` (default `10`).
  - `ProgressDeadlineSeconds`: `600` (Kubernetes default; covers a `maxUnavailable: 0` rollout with 28s default shutdown).
  - `TerminationGracePeriodSeconds`: `spec.runtime.terminationGracePeriodSeconds` (default `45`).
  - `Strategy`: `RollingUpdate`, `MaxSurge: 1`, `MaxUnavailable: 0`.
  - `Replicas`: pointer copy of `spec.runtime.replicas` (default `2`). Controller never writes `spec.runtime.replicas` (D7).
  - `PodSecurityContext`: `RunAsNonRoot: true`, `RunAsUser: 65532`, `RunAsGroup: 65532`, `FSGroup: 65532` (required so UID `65532` can read `defaultMode: 0400` Secret volumes), `SeccompProfile: RuntimeDefault`. `AutomountServiceAccountToken: false`.
  - Container `SecurityContext` (`stage` and `workerd`): `AllowPrivilegeEscalation: false`, `ReadOnlyRootFilesystem: true`, `Capabilities: {Drop: ["ALL"]}`.
  - `TopologySpreadConstraints` (when `replicas >= 2`): two soft (`ScheduleAnyway`, `MaxSkew: 1`) constraints matching `podLabels`, for `kubernetes.io/hostname` and `topology.kubernetes.io/zone`.
  - Volumes:
    - `app`: `emptyDir` (`Medium: Memory`, `SizeLimit: appDirSizeLimit`).
    - `data`: `emptyDir` (`SizeLimit: workDirSizeLimit`).
    - `cluster-key`: `secret` (`<name>-cluster-key`, `DefaultMode: 0400`, item `key -> key`).
    - `source` (when `source.inline != nil`): `configMap` (`<name>-source`).
    - `store-creds` (when `store.Spec.CredentialsSecretRef != nil`): `secret` (`<name>-store-creds`, `DefaultMode: 0400`, item `Key: "credentials" -> Path: "credentials.json"` for `gs://`, `Path: "credentials"` for `s3://`).
    - `store-ca` (when `store.Spec.CABundleConfigMapRef != nil`): `configMap` (`<name>-store-ca`, item `ca.crt -> ca.crt`).
  - InitContainer `stage`:
    - Image: `RuntimeOptions.StagerImage`; Args: `["stage", "--worker-name=" + name, "--app-dir=/app"]`, plus `"--source-dir=/var/run/kworkerd/source"` when `source.inline != nil` (Block 5 replaces the placeholder binary).
    - Mounts: `/app` (rw), `/var/run/kworkerd/source` (ro, when inline).
    - Resources: effective `stageResources`.
  - Container `workerd`:
    - Image: `RuntimeOptions.WorkerdImage`.
    - Args: `["--experimental", "--cluster-addr=$(POD_IP):7000", "--data-dir=/data"]`, plus `"--verbose"` when `spec.runtime.workerd.verbose == true`.
    - Ports: `http` (`8787`/TCP), `cluster` (`7000`/TCP).
    - Env: `POD_IP` (Downward API `status.podIP`), `WORKERD_CLUSTER_BUCKET` = **`strings.TrimSuffix(prefix, "/")`** (R1 finding — NO trailing slash; `status.bucketPrefix` keeps its trailing `/` for `Purge`), `WORKERD_CLUSTER_KEY_FILE=/var/run/kworkerd/cluster/key`, `WORKERD_SHUTDOWN_DELAY_MS` (default `"20000"`), `WORKERD_CLUSTER_STOP_TIMEOUT_MS` (default `"8000"`), plus provider env:
      - `s3://`: `AWS_ENDPOINT_URL` (if `store.Spec.Endpoint != nil`), `AWS_REGION` (if `store.Spec.Region != nil`), `AWS_CREDENTIALS_FILE=/var/run/kworkerd/s3/credentials` (if `CredentialsSecretRef != nil`), `SSL_CERT_FILE=/var/run/kworkerd/ca/ca.crt` (if `CABundleConfigMapRef != nil`).
      - `gs://`: `GOOGLE_APPLICATION_CREDENTIALS=/var/run/kworkerd/gcp/credentials.json` (if `CredentialsSecretRef != nil`).
    - ReadinessProbe: HTTP `GET /ready` on port `cluster` (`7000`), `PeriodSeconds: 2`.
    - LivenessProbe: TCP socket on port `http` (`8787`).
    - Mounts: `/app` (ro), `/data` (rw), `/var/run/kworkerd/cluster` (ro), `/var/run/kworkerd/s3` or `/var/run/kworkerd/gcp` (ro, if static creds), `/var/run/kworkerd/ca` (ro, if CA bundle).
    - Resources: effective `workerd` resources.
  - Scheduling & metadata: `RuntimeClassName`, `ServiceAccountName`, `ImagePullSecrets`, `NodeSelector`, `Tolerations`, and `PodAnnotations` (filter out any user key with prefix `kworkerd.io/` so users cannot spoof managed annotations, then overlay `kworkerd.io/store-creds-revision` for `gs://` and `kworkerd.io/store-ca-revision` when CA bundle is set).
- `BuildSourceConfigMap(worker, scheme)`: fresh `ConfigMap` `<ns>/<name>-source` (`ComponentSource`, owned by `Worker`) holding `index.js` = `inline.Code` and `wrangler.json` = `*inline.WranglerJSON` (when non-nil).
- `applyFresh(ctx, direct, scheme, owner, component, desired)`: reads via `r.direct` (`Classify`) so a foreign object created after the last cache sync is never touched (`ForeignObject`), marshals the fresh object (with `TypeMeta` set, `ManagedFields` nil, and `serviceAccountName: null` when cleared on `Deployment`), and patches with `ApplyPatchType`, `FieldOwner(FieldManager)`, `ForceOwnership`. Handles a concurrent `422 Invalid` (`ownerReferences`) race between `Classify` and SSA as `ForeignObject`, and `IsImmutableFieldError` as `ImmutableFieldMismatch`.

**3. `WorkerReconciler` integration (`internal/controller/worker.go`, `clusterkey.go`, `register.go`).**

- Update `keyWasCreated(worker *v1alpha1.Worker, deploymentExists bool)` (promised in Step 4.1) where `deploymentExists := depState == Managed` (a pre-existing foreign `Deployment` must **not** suppress initial key creation).
- In step 7 of `bind`, when `StoreReady == True && refused == nil`:
  1. Set `requeue = r.projectionDelay()` unconditionally at entry so `RuntimeClassNotFound`, `InvalidResources`, `ForeignObject`, `ImmutableFieldMismatch`, and `!sources.valid` all requeue.
  2. Classify `<ns>/<name>` `Deployment` via `r.direct` (`depState, depForeignErr, err`). On `err != nil`, return to `r.fail`.
  3. Reconcile `<name>-cluster-key` with `deploymentExists := depState == Managed`. If `ClusterKeyReady != True`, leave any existing `Deployment` unscaled and untouched, set `Ready` from `workerReady`, write status (`completed=true`), and return with `requeue`.
  4. If `!sources.valid`, leave any existing `Deployment` untouched (do not hash zero `sourceVersion{}`), write status (`completed=true`), and return with `requeue`.
  5. If `depState == Foreign`, write `FleetAvailable=False/ForeignObject` and `Ready=False/ForeignObject` (`completed=true`), return with `requeue`.
  6. If `spec.runtime.runtimeClassName != nil`, `r.direct.Get` `nodev1.RuntimeClass`; `NotFound` -> `FleetAvailable=False/RuntimeClassNotFound`, `Ready=False/RuntimeClassNotFound` (`completed=true`), leave any existing `Deployment` untouched.
  7. Run `resolveResources(worker)`; on failure -> `FleetAvailable=False/InvalidResources`, `Ready=False/InvalidResources` (`completed=true`), leave any existing `Deployment` untouched.
  8. Source `ConfigMap` (`<name>-source`): if `source.inline != nil`, reconcile via `applyFresh` (and remove any foreign keys via `foreignPaths`/`removePaths`, mirroring Step 3.3); on `ForeignObject` write `FleetAvailable=False/ForeignObject`, `Ready=False/ForeignObject` (`completed=true`) without touching the `Deployment`. If `source.inline == nil`, delete a `Managed` `<name>-source` (ignore `NotFound`; never delete a `Foreign` one).
  9. Reconcile `<name>` `Deployment` via `applyFresh`; on `ForeignObject` or `ImmutableFieldMismatch` write `FleetAvailable=False/<reason>`, `Ready=False/<reason>` (`completed=true`).
  10. On clean apply, set `FleetAvailable=Unknown/Reconciling` (fixed message: `"Deployment <ns>/<name> is applied; replica counts are tracked in Step 4.4"`, clearing any stale `False` reason) and `Ready=Unknown/Reconciling`.
- On revocation (`NamespaceNotAllowed`), `StoreTerminating`, `StoreNotFound`, `StoreMismatch`, or `refused != nil`: projections are removed as before; `<name>-cluster-key`, `<name>-source`, `FleetAvailable`, and the `Deployment` (including `spec.replicas`) are left untouched.
- `RegisterWorker`: add `Owns(&appsv1.Deployment{})` and `Owns(&corev1.ConfigMap{}, builder.OnlyMetadata)` (keeps ConfigMap values out of the main manager cache per D3). Note that `Owns` watches owned objects only; recovery after deleting a foreign `Deployment`/`<name>-source` happens via `projectionDelay()` requeue.

**4. RBAC (`internal/controller/rbac.go`, `config/rbac/role.yaml`, `test/manifests/rbac_test.go`).**

- `apps/deployments`: add `create;patch` (move `create` and `patch` from `refusedInBlock2` to `clusterRules`; keep `delete` in `refusedInBlock2` since Step 4.2 never deletes a `Deployment`; move `update` to permanent `refused` since SSA never uses `PUT`).
- `node.k8s.io/runtimeclasses`: add `get` to `rbac.go`, regenerate `config/rbac/role.yaml`, add to `clusterRules`, add `"runtimeclasses": true` to `clusterScoped`, and add `create`, `patch`, `update`, `delete` on `node.k8s.io/runtimeclasses` to `refused`.

**5. Tests.**

- `internal/controller/deployment_test.go` (unit, table-driven field-by-field contract comparison):
  - Default inline Worker (restricted security context, `fsGroup: 65532`, `/app` memory `emptyDir` + `/data` `emptyDir`, `WORKERD_CLUSTER_BUCKET` with **no trailing slash**, `POD_IP`, `WORKERD_CLUSTER_KEY_FILE`, shutdown/stop env, probes (`:7000/ready` readiness, `:8787` TCP liveness), `maxSurge: 1` / `maxUnavailable: 0`, `minReadySeconds: 10`, `progressDeadlineSeconds: 600`, soft topology spread by hostname and zone, default `workerd` and `stage` resources, `automountServiceAccountToken: false`, `--source-dir=/var/run/kworkerd/source`).
  - `replicas: 1` omits `topologySpreadConstraints`; `replicas: 0` encodes `0`.
  - `source.oci` omits `<name>-source` volume/mount and `--source-dir`.
  - Custom `resources` (including Burstable `requests: {memory: 1Gi}` without a limit), `stageResources`, `appDirSizeLimit`, `workDirSizeLimit`, `terminationGracePeriodSeconds`, `runtimeClassName`, `serviceAccountName`, `imagePullSecrets`, `nodeSelector`, `tolerations`, `podAnnotations` (user `kworkerd.io/*` keys filtered out), `verbose: true`.
  - `s3://` static creds (`AWS_CREDENTIALS_FILE == mountPath + "/" + item.Path`, no `store-creds-revision` annotation) + `endpoint` + `region` + `caBundleConfigMapRef` (`store-ca-revision` annotation set, unchanged when `s3://` Secret version changes).
  - `gs://` static creds (`GOOGLE_APPLICATION_CREDENTIALS == mountPath + "/" + item.Path` ending in `/credentials.json`, `store-creds-revision` annotation set).
  - `resolveResources`: unparseable quantity, negative quantity, `appDirSizeLimit == 0`, `requests > limits`, `workerd` memory limit `< appDirSizeLimit + 64Mi`, `stage` memory limit `< appDirSizeLimit + 32Mi`, exact boundary accepted.
  - `BuildSourceConfigMap` (with and without `wranglerJson`).
- `internal/controller/deployment_envtest_test.go` (envtest):
  - Creates `<name>-source` and `Deployment` on bind; repeated reconcile writes nothing (`Deployment` and `ConfigMap` `resourceVersion` unchanged).
  - `Pod` created from `Deployment.Spec.Template` accepted under `pod-security.kubernetes.io/enforce: restricted`.
  - Removing `wranglerJson` removes `wrangler.json` key from `<name>-source`; switching `inline -> oci` deletes `<name>-source`; foreign keys on managed `<name>-source` are removed.
  - Removing `serviceAccountName`, `runtimeClassName`, `tolerations`, and `topologySpreadConstraints` (`2 -> 1`) clears them on the `Deployment`.
  - `RuntimeClass` missing -> `FleetAvailable=False/RuntimeClassNotFound`; created -> `Deployment` applied and `FleetAvailable` clears to `Unknown/Reconciling`.
  - Invalid/small memory limit -> `FleetAvailable=False/InvalidResources`, existing `Deployment` untouched; fixed -> clears to `Unknown/Reconciling`.
  - Foreign `Deployment` / foreign `<name>-source` -> untouched, `ForeignObject`; `deploymentExists` is `false` for a foreign `Deployment` so initial key creation is not suppressed.
  - Immutable selector conflict -> `ImmutableFieldMismatch`.
  - **Block 3 hand-off criteria:**
    - Revocation (`NamespaceNotAllowed`) leaves `Deployment` `spec.replicas` unchanged.
    - Rotating `s3://` credentials updates `<name>-store-creds` and leaves `Deployment` `resourceVersion`, `generation`, `spec.replicas`, and template annotations unchanged (even with `caBundleConfigMapRef` set).
    - Rotating `gs://` credentials updates `kworkerd.io/store-creds-revision` on the pod template while leaving `spec.replicas` unchanged.
    - Rotating `caBundleConfigMapRef` updates `kworkerd.io/store-ca-revision` on the pod template while leaving `spec.replicas` unchanged.
  - `keyWasCreated` with `deploymentExists=true` (`Managed`) and absent `ClusterKeyReady` -> does NOT regenerate deleted `<name>-cluster-key`.
- `internal/manager/deployment_test.go` (real manager):
  - `Owns` self-healing: deleting the managed `Deployment` or `<name>-source` triggers immediate recreation.
  - Watch-driven `s3://` rotation leaves `Deployment` RV unchanged; `gs://` and CA rotation update pod template revision annotations automatically.
- `test/manifests/rbac_test.go` & `role_test.go`: updated `clusterRules`, `clusterScoped`, `refused`, and `refusedInBlock2`; `TestManagerRunsUnderItsRole` waits for `under-the-role` `Deployment` and `under-the-role-source` before deleting the cluster key (and checks `Deployment` stays untouched), plus exercises a `Worker` with `runtimeClassName` to verify `RuntimeClass` `get` works with zero `Forbidden` logs.

**6. Documentation.**

- `docs/api-reference.md`: §2 ("What is projected" — per-source annotations, `s3://` auto-reload rationale), §3.1 (inline source rollout note for Block 5/6), §3.4 (HPA targets `/scale`, never `Deployment` directly; resource defaulting/validation), §6 (`ClusterKeyReady` mounted by managed `Deployment` template, `FleetAvailable` 4.2 lifecycle, `Ready` chain), §7 (`InvalidResources` row and updated `RuntimeClassNotFound` row).
- `docs/architecture.md` §2: update `<name>-store-creds` / `<name>-store-ca` notes for per-source annotations (`s3://` omitted vs `gs://` and CA annotated).
- `docs/development.md`: fresh-object SSA for `Deployment` and `<name>-source` (including `serviceAccountName: null`), `fsGroup: 65532` + `defaultMode: 0400` coupling, per-source rotation annotations, HPA targets `/scale`, `apps/deployments` + `node.k8s.io/runtimeclasses` RBAC grants, and `builder.OnlyMetadata` on `ConfigMap` watch.

**Planned mutations (outside worktree, one at a time):**
1. Keep trailing `/` on `WORKERD_CLUSTER_BUCKET` -> `deployment_test.go` fails.
2. Set `gs://` item path to `"credentials"` instead of `"credentials.json"` -> `deployment_test.go` fails.
3. Annotate `s3://` credential revision onto pod template -> `deployment_envtest_test.go` fails.
4. Combine `s3://` Secret into `CABundleRevision` -> `deployment_envtest_test.go` fails.
5. Drop `gs://` or CA annotation -> `deployment_envtest_test.go` fails.
6. Skip `RuntimeClass` check or `AppDirMemoryMargin` check -> `deployment_envtest_test.go` / `deployment_test.go` fails.
7. Ignore `deploymentExists` in `keyWasCreated` -> `deployment_envtest_test.go` fails.
8. Change `spec.replicas` on revocation -> `deployment_envtest_test.go` fails.
9. Drop `RunAsNonRoot` or `ReadOnlyRootFilesystem` -> `deployment_envtest_test.go` (restricted PSS) fails.

**Commits.** Four: (1) `conditions.go`, `rbac.go`, `config/rbac/role.yaml`, `test/manifests/rbac_test.go`, `docs/api-reference.md`, `docs/architecture.md`; (2) `projection.go`, `deployment.go`, `clusterkey.go`, `worker.go`, `register.go`, `cmd/manager/main.go`, all caller updates (`clusterkey_test.go`, 5 `internal/controller/*_test.go`, `internal/manager/binding_test.go`, `test/manifests/role_test.go`), `deployment_test.go`; (3) `deployment_envtest_test.go`, `internal/manager/deployment_test.go`, `docs/development.md`; (4) step record and mutations.

**Acceptance.**

1. Unit tests verify the `Deployment` and pod template fields against `docs/architecture.md §2` and `docs/api-reference.md §3.4`, including `WORKERD_CLUSTER_BUCKET` without trailing slash, `gs://` `credentials.json` item path, restricted security context, `fsGroup: 65532`, ports, probes, strategy, `minReadySeconds`, topology spread (hostname + zone with `LabelSelector`), defaults, and user overrides (including filtered `kworkerd.io/*` `podAnnotations`).
2. `resolveResources` catches invalid/negative quantities, `requests > limits`, `workerd` memory limit `< appDirSizeLimit + 64Mi`, and `stage` memory limit `< appDirSizeLimit + 32Mi` with `FleetAvailable=False/InvalidResources` without modifying any existing `Deployment`.
3. Missing `RuntimeClass` reports `FleetAvailable=False/RuntimeClassNotFound` without modifying any existing `Deployment`, and recovers via requeue when created.
4. A `Pod` derived from `Deployment.Spec.Template` is accepted under `restricted` PSS; `Deployment` and `<name>-source` are idempotent on repeated reconcile (RV unchanged), remove `wrangler.json` / delete `<name>-source` on `inline -> oci`, clear optional list/scalar fields (including `serviceAccountName` and deprecated `serviceAccount`), remove foreign keys (and handle colliding `binaryData` keys) on managed `<name>-source`, and refuse foreign objects (`ForeignObject`, including `422 ownerReferences` races) and immutable selector changes (`ImmutableFieldMismatch`).
5. **Block 3 hand-off:** revocation leaves `Deployment` `spec.replicas` unchanged; `s3://` credential rotation leaves the pod template and `spec.replicas` unchanged (even with `caBundleConfigMapRef` set); `gs://` credential rotation and CA bundle rotation change their pod template revision annotations while leaving `spec.replicas` unchanged.
6. Deleting `<name>-cluster-key` when a `Managed` `Deployment` exists and `ClusterKeyReady` is absent does not regenerate the key; a `Foreign` `Deployment` does not suppress initial key creation.
7. `TestVocabularyMatchesTheAPIReference`, `hack/verify-crds.sh`, `hack/lint.sh`, `go vet ./...`, `hack/build.sh`, and `hack/test.sh` pass on `1.25.0`, `1.28.3`, and `1.35.0`, including `TestManagerRunsUnderItsRole` creating `Deployment` + `<name>-source` and reading `RuntimeClass` under the generated role alone.

**Out of scope for this step.** `Service`, `NetworkPolicy`, `PDB` (4.3); status replica counts, `selector`, `serviceName`, `reconciledRevision`, `ScaledToZero`, telemetry wiring, and rollout/init-container failure tracking (4.4); inline source change rollout (Block 5/6); `k3d` run (4.5).

### Plan review

Three independent reviewers read the first version of the plan at `0c3539c`: Kubernetes API design (`mistral-5-0-flash`), cloud-native (`mistral-5-0-nano`), and work plan (`gemini-4-neon`). All three returned `sound with changes`; the work-plan review reported one blocker and seven major findings, which triggers a focused second review on `gemini-4-neon` after implementation.

| Reviewer | Severity | Finding | Handling |
| :--- | :--- | :--- | :--- |
| Gemini 4 Neon (work plan) | blocker | `gs://` credential mount mapped `credentials -> credentials`, missing `credentials.json` | Accepted: map `Key: "credentials" -> Path: "credentials.json"` for `gs://`; added unit assertion. |
| Mistral 5 Nano (cloud-native) | major | Unresolved memory-limit defaulting ambiguity | Accepted: resolved explicitly (default struct if nil/empty; per-field only if not exceeded by user request; always validate effective limits). |
| Mistral 5 Nano / Flash / Neon | major | Unused `delete` on `apps/deployments` | Accepted: grant `create;patch` only; keep `delete` in `refusedInBlock2`; move `update` to `refused`. |
| Mistral 5 Nano (cloud-native) | major | `<name>-source` orphaned when switching `inline -> oci` | Accepted: delete `Managed` `<name>-source` when `source.inline == nil`. |
| Mistral 5 Flash (API design) | major | `FleetAvailable` lifecycle unspecified in 4.2 | Accepted: `Unknown/Reconciling` on clean apply (clears stale `False`), `False/<reason>` on failures, preserved when `StoreReady!=True`/`refused!=nil`. |
| Mistral 5 Flash / Neon | major | Unvalidated `IntOrString` -> `resource.Quantity` conversions | Accepted: parse and validate in `resolveResources`, reporting terminal `InvalidResources`. |
| Mistral 5 Flash (API design) | major | Inline source edits do not roll pods in 4.2 | Accepted: explicitly documented as deferred to Block 5/6 (`sourceDigest`). |
| Gemini 4 Neon (work plan) | major | Commit 2 omitted caller updates and zero `RuntimeOptions{}` breaks envtest | Accepted: moved all caller updates into Commit 2 with valid test images. |
| Gemini 4 Neon (work plan) | major | `r.project` discarded `sourceVersion`s and `isInvalid` could hash zeros | Accepted: `r.project` returns `(projectedSources, *v1alpha1.Condition, error)` and gates `Deployment` apply on `sources.valid`. |
| Gemini 4 Neon (work plan) | major | Stale `FleetAvailable=False` on recovery and `RuntimeClassNotFound` requeue gap | Accepted: set `requeue = r.projectionDelay()` at step 7 entry and write `FleetAvailable=Unknown/Reconciling` on clean apply. |
| Gemini 4 Neon (work plan) | major | Missing `runtimeclasses` in `clusterScoped` and `role_test.go` exercise | Accepted: added to `clusterScoped`, write refusals in `refused`, and exercised in `role_test.go`. |
| Gemini 4 Neon (work plan) | major | `Owns(&corev1.ConfigMap{})` caches full data cluster-wide; `deploymentExists` and SSA `ownerReferences` race underspecified | Accepted: `builder.OnlyMetadata`, `depState == Managed`, `422 ownerReferences` -> `ForeignObject`. |
| Gemini 4 Neon (work plan) | major | Missing named mutations, `internal/manager/deployment_test.go`, and verification commands | Accepted: added all 9 planned mutations, `internal/manager/deployment_test.go`, and Acceptance 7 gates. |
| Mistral 5 Nano / Flash / Neon | minor | `Classify` via `r.direct`, `fsGroup`+`0400` comment, `stage` memory limit margin, `--source-dir`, stale docs (`api-reference.md §2`, `architecture.md §2`, §6/§7), HPA target `/scale`, `ComponentWorkerd`, `podAnnotations` `kworkerd.io/` filtering, SSA list/scalar removal probe | Accepted (all folded into plan; SSA removal probed in `probe-4-2-ssa-rm.log`). |
| Mistral 5 Flash / Nano | nit | `ProgressDeadlineSeconds` rationale, `ClusterKeyReady` wording, `%d:%s|` encoding helper | Accepted. |

### Implementation & verification

- `afa97b0` — Step 4.2 (1/4): `conditions.go` (`ComponentWorkerd`, `ReasonInvalidResources`), `rbac.go` (`apps/deployments` `create;patch`, `node.k8s.io/runtimeclasses` `get`), regenerated `config/rbac/role.yaml`, `test/manifests/rbac_test.go` (`clusterRules`, `clusterScoped["runtimeclasses"]=true`, `refused`, `refusedInBlock2`), `docs/api-reference.md` (§2, §3.1, §3.4, §6, §7), `docs/architecture.md` (§2).
- `ff75046` — Step 4.2 (2/4): `deployment.go` (`BuildDeployment`, `BuildSourceConfigMap`, `resolveResources`, `applyFresh`, `setNullServiceAccount`), `projection.go` (`CredentialsRevision`, `CABundleRevision`, shared `hashFields`), `clusterkey.go` (`keyWasCreated(worker, deploymentExists)`), `worker.go` (step 7 `reconcileFleet`, `foreignSourcePaths`, `r.project` returning `projectedSources`), `register.go` (`Owns(&appsv1.Deployment{})`, `Owns(&corev1.ConfigMap{}, builder.OnlyMetadata)`), `cmd/manager/main.go`, all caller updates (`clusterkey_test.go`, `binding_fake_test.go`, `binding_envtest_test.go`, `clusterkey_envtest_test.go`, `projection_envtest_test.go`, `storestatus_envtest_test.go`, `internal/manager/binding_test.go`, `test/manifests/role_test.go`), and `deployment_test.go`.
- `617bbd1` — Step 4.2 (3/4): `internal/controller/deployment_envtest_test.go`, `internal/manager/deployment_test.go`, `test/manifests/role_test.go` (`Deployment`, `under-the-role-source`, `RuntimeClass` exercise under generated role), `docs/development.md`, and `setNullServiceAccount` fix (also nulling deprecated `serviceAccount`).

**Deviations / findings during implementation:**
- **Deprecated `serviceAccount` field:** `envtest` (`TestDeploymentClearsOptionalFields`) caught that setting only `"serviceAccountName": null` in fresh-object SSA did not clear `serviceAccountName` because the API server mirrors it into the deprecated `serviceAccount` field. `setNullServiceAccount` now sets both `"serviceAccountName": null` and `"serviceAccount": null`, documented in `docs/development.md`.
- **Unused `component` parameter in `applyFresh`:** removed from `applyFresh` and its two call sites in `worker.go`.
- **`ErrConflict` assertion in `deployment_envtest_test.go`:** `WorkerReconciler.Reconcile` converts `ErrConflict` via `OutcomeOf` to `Result{RequeueAfter: ConflictWait}, nil`, so the foreign-source-key test asserts `err == nil && res.RequeueAfter == controller.ConflictWait`.
- **`gs://` rotation in `internal/manager/deployment_test.go`:** `realControllers(t)` wires `ClusterStoreReconciler` to an S3 fake only, so `internal/manager/deployment_test.go` exercises `Owns` self-healing and watch-driven `s3://` + CA rotations while `gs://` rotation is verified against envtest in `internal/controller/deployment_envtest_test.go`.

**Verification (on `617bbd1`):**
- `./hack/build.sh` — exit `0`
- `./hack/lint.sh` — exit `0` (`0 issues`)
- `./hack/verify-crds.sh` — exit `0`
- `ENVTEST_K8S_VERSION=1.25.0 ./hack/test.sh` — exit `0`
- `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh` — exit `0`
- `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh` — exit `0`

**Mutations (against `617bbd1`, envtest `1.28.3`, isolated temp copy, baseline pass `ok 3.118s`, transcript: `<scratch>/mutations-4-2.log`):**

| # | Mutation | Result | Caught by |
| :--- | :--- | :--- | :--- |
| 1 | Keep trailing `/` on `WORKERD_CLUSTER_BUCKET` | killed | `TestBuildDeploymentDefaultInline` (`deployment_test.go:237`) |
| 2 | Set `gs://` item path to `credentials` instead of `credentials.json` | killed | `TestBuildDeploymentProviderCredentialsAndAnnotations` (`deployment_test.go:519`) |
| 3 | Annotate `s3://` credential revision onto pod template | killed | `TestDeploymentBlock3HandoffRevocationAndRotations` (`deployment_envtest_test.go:666`) |
| 4 | Combine `s3://` Secret into `StoreCARevisionAnnotation` | killed | `TestDeploymentBlock3HandoffRevocationAndRotations` (`deployment_envtest_test.go:691`) |
| 5 | Drop `gs://` `store-creds-revision` annotation | killed | `TestDeploymentBlock3HandoffRevocationAndRotations` (`deployment_envtest_test.go:731`) |
| 5b | Drop CA `store-ca-revision` annotation | killed | `TestDeploymentBlock3HandoffRevocationAndRotations` (`deployment_envtest_test.go:669`) |
| 6 | Skip `RuntimeClass` existence check | killed | `TestDeploymentRuntimeClassAndInvalidResourcesRecovery` (`deployment_envtest_test.go:347`) |
| 6b | Skip `AppDirMemoryMargin` check | killed | `TestResolveResourcesValidation` (`deployment_test.go:578`) |
| 7 | Ignore `deploymentExists` in `keyWasCreated` | killed | `TestDeploymentForeignAndImmutableAndKeyWasCreated` (`deployment_envtest_test.go:536`) |
| 8 | Change `spec.replicas` on revocation | killed | `TestDeploymentBlock3HandoffRevocationAndRotations` (`deployment_envtest_test.go:622`) |
| 9 | Drop `RunAsNonRoot` from `PodSecurityContext` | killed | `TestDeploymentCreateIdempotentAndRestrictedPSS` (`deployment_envtest_test.go:171`) |
| 9b | Drop `ReadOnlyRootFilesystem` from container `SecurityContext` | killed | `TestBuildDeploymentDefaultInline` (`deployment_test.go:201`) |

### Implementation review and fixes

Both independent reviews of `044ecf9` returned `sound with changes` with **0 blockers and 0 majors**:
- **Gemini Helium (implementation review):** 4 minors, 4 nits — `<name>-source` `binaryData` collision handling, 5 missing unit assertions (`w.Ports`, `stage` `Capabilities.Drop`, `cluster-key` `Items`, `TopologySpreadConstraints.LabelSelector`, `store-ca` `Items`), surviving mutations on `!sources.valid` and `422 ownerReferences` race, §7 doc drift (`InvalidResources`, `ForeignObject`, `ImmutableFieldMismatch`), `architecture.md:61` zone key, 3 test assertions (`wranglerJson`, `DeprecatedServiceAccount`, `gs://` projected payload), and Acceptance 1/4 + plan line 306 wording.
- **Gemini 4 Neon (focused second review):** confirmed all 1 blocker + 7 majors from `0c3539c` and the `setNullServiceAccount` fix (`1.25.0`/`1.28.3`/`1.35.0`) are resolved; reported 3 minors and 2 nits overlapping the Helium items above (`!sources.valid`, `422 ownerReferences` race, §7 doc drift, `wranglerJson` assertion, `InvalidResources` wording).

All minor and nit findings were fixed immediately after `044ecf9` in `0b6a7a9` and verified on `1.25.0`, `1.28.3`, and `1.35.0` (Step 4.2 closed).

---

## Step 4.3 — `Service`, `NetworkPolicy`, and `PodDisruptionBudget` (roadmap 4.2)

### Plan (initial; accepted revisions in Plan review below)

**Pre-plan probes (logged in `<scratch>/probe-4-3.log`, envtest `1.25.0`, `1.28.3`, and `1.35.0`):**
- Fresh-object SSA on `Service` (`ClusterIP`, port `80 -> targetPort: http`), `NetworkPolicy` (`networking.k8s.io/v1`, ingress-only), and `PodDisruptionBudget` (`policy/v1`, `maxUnavailable: 1`) all pass with `sameRV=true` on reapply across all three versions.
- `Service.Spec.ClusterIP` is preserved across reapplies (`sameIP=true`).
- Clearing `NetworkPolicy.Spec.Ingress[1].From` (`restricted -> nil`) via fresh-object SSA produces `clearedFromLen=0` (open `:8787`) on all three versions.

**1. Flag wiring (`internal/controller/deployment.go`, `cmd/manager/main.go`, `internal/manager/binding_test.go`, `test/manifests/role_test.go`).**
- Add `DisableManagedNetworkPolicy bool` to `controller.RuntimeOptions` (zero value `false` preserves existing defaults across all test callers).
- Pass `opts.DisableManagedNetworkPolicy` from `cmd/manager/main.go`, `internal/manager/binding_test.go`, and `test/manifests/role_test.go`.

**2. Builders (`internal/controller/network.go`).**
- `NetworkPolicyName(worker)`: `worker.GetName() + "-cluster"` (at most 58 chars, within 63).
- `BuildService(worker, scheme)`: `corev1.Service` `<ns>/<name>` (`ComponentService`, owned by `Worker`), `Type: ClusterIP`, `Selector: podLabels(worker)`, single port `{Name: "http", Port: 80, TargetPort: intstr.FromString("http"), Protocol: TCP}`.
- `BuildNetworkPolicy(worker, scheme)`: `netv1.NetworkPolicy` `<ns>/<name>-cluster` (`ComponentNetworkPolicy`, owned by `Worker`), `PodSelector: {MatchLabels: podLabels(worker)}`, `PolicyTypes: [Ingress]`, two ingress rules:
  1. Port `7000`/TCP (`ClusterPort`), `From: [{PodSelector: {MatchLabels: podLabels(worker)}}]` (unencrypted cluster RPC isolated strictly to pods of this `Worker`; kubelet `:7000/ready` probes bypass `NetworkPolicy` natively).
  2. Port `8787`/TCP (`HTTPPort`), `From: convertIngressPeers(httpIngressFrom)` (`nil` when omitted -> allows all sources to `:8787`).
  - `convertIngressPeers` converts `NamespaceSelector`, `PodSelector` (with `MatchLabels` and `MatchExpressions`), and `IPBlock` (`CIDR`, `Except`).
  - Egress is deliberately left unrestricted by the managed policy so pods can reach DNS, OCI/ORAS registries, object-storage endpoints, cloud metadata servers (Workload Identity), and OTLP collectors; operators enforcing zero-trust egress layer their own egress `NetworkPolicy`.
- `BuildPodDisruptionBudget(worker, scheme)`: `policyv1.PodDisruptionBudget` `<ns>/<name>` (`ComponentPDB`, owned by `Worker`), `MaxUnavailable: ptr.To(intstr.FromInt32(1))`, `Selector: {MatchLabels: podLabels(worker)}`.
- `deleteManaged(ctx, direct, scheme, owner, probe)`: classifies via `direct`; deletes only when `state == Managed` (ignoring `NotFound`), never deleting a `Foreign` object.

**3. `WorkerReconciler` integration & watches (`internal/controller/worker.go`, `register.go`).**
- Inside `reconcileFleet`, immediately after `Deployment` applies cleanly:
  1. Reconcile `Service` `<name>` via `applyFresh`. On `ForeignObject` or `ImmutableFieldMismatch`, set `FleetAvailable=False/<reason>` + `Ready=False/<reason>` and return.
  2. If `!r.runtime.DisableManagedNetworkPolicy`, reconcile `NetworkPolicy` `<name>-cluster` via `applyFresh` (same failure handling). Otherwise, call `deleteManaged` on `<name>-cluster`.
  3. If `effectiveReplicas(worker) >= 2`, reconcile `PodDisruptionBudget` `<name>` via `applyFresh` (same failure handling). Otherwise, call `deleteManaged` on `<name>`.
  4. On clean apply, set `FleetAvailable=Unknown/Reconciling` and `Ready=Unknown/Reconciling`.
- Revocation (`NamespaceNotAllowed`), `StoreTerminating`, `StoreNotFound`, `StoreMismatch`, and `refused != nil` leave `Service`, `NetworkPolicy`, and `PDB` untouched (matching `Deployment`).
- `RegisterWorker`: add `Owns(&corev1.Service{})`, `Owns(&netv1.NetworkPolicy{})`, and `Owns(&policyv1.PodDisruptionBudget{})`.

**4. RBAC (`internal/controller/rbac.go`, `config/rbac/role.yaml`, `test/manifests/rbac_test.go`).**
- `""/services`: `get;list;watch;create;patch` (move `create` from `refusedInBlock2` to `clusterRules`; add `update` to permanent `refused`; do not grant `delete` since Step 4.3 never deletes a `Service`).
- `networking.k8s.io/networkpolicies`: `get;list;watch;create;patch;delete` (`delete` used when `--disable-managed-network-policy` is true; add `update` to permanent `refused`).
- `policy/poddisruptionbudgets`: `get;list;watch;create;patch;delete` (`delete` used when `replicas < 2`; add `update` to permanent `refused`).

**5. Tests.**
- `internal/controller/network_test.go` (unit): `NetworkPolicyName`, `BuildService`, `BuildNetworkPolicy` (default open `:8787`, restricted `httpIngressFrom` covering `namespaceSelector`, `podSelector`, `matchExpressions`, `ipBlock`, `except`), `BuildPodDisruptionBudget`.
- `internal/controller/network_envtest_test.go` (envtest): creates and stays RV-idempotent for all three; clears `httpIngressFrom` back to open `:8787`; `DisableManagedNetworkPolicy=true` deletes `Managed` `<name>-cluster` and spares `Foreign`; `replicas` `2 -> 1` deletes `Managed` PDB and spares `Foreign`; `Foreign` `Service`/`NetworkPolicy`/`PDB` report `ForeignObject` and stay untouched; revocation leaves all three untouched.
- `internal/manager/network_test.go` (real manager): `Owns` self-healing recreates deleted `Service`, `NetworkPolicy`, and `PDB`.
- `test/manifests/rbac_test.go` & `role_test.go`: updated RBAC tables; `TestManagerRunsUnderItsRole` waits for `under-the-role`'s `Service`, `NetworkPolicy`, and `PDB` under the generated role alone.

**6. Documentation.**
- `docs/architecture.md` §2: document the five egress needs of `workerd`/stager pods (DNS, OCI/ORAS registry, bucket endpoint, metadata server for Workload Identity, OTLP) and clarify `<name>-cluster` is ingress-only.
- `docs/development.md`: note `Service`/`NetworkPolicy`/`PDB` fresh-object SSA, `--disable-managed-network-policy` cleanup of managed `<name>-cluster`, `PDB` `replicas >= 2` threshold, and RBAC grants.

**Planned mutations (outside worktree, one at a time):**
1. Change `Service` port `80` or `targetPort` -> `network_test.go` fails.
2. Set `:7000` rule `From: nil` in `NetworkPolicy` -> `network_test.go` fails.
3. Drop `httpIngressFrom` conversion -> `network_test.go` fails.
4. Skip `deleteManaged` when `DisableManagedNetworkPolicy=true` -> `network_envtest_test.go` fails.
5. Create `PDB` when `replicas < 2` or skip `deleteManaged` on `2 -> 1` -> `network_envtest_test.go` fails.
6. Delete a `Foreign` `NetworkPolicy` or `PDB` -> `network_envtest_test.go` fails.
7. Skip `applyFresh` `ForeignObject` check -> `network_envtest_test.go` fails.

**Commits.** Three: (1) `rbac.go`, `config/rbac/role.yaml`, `test/manifests/rbac_test.go`, `docs/architecture.md`, `docs/development.md`; (2) `deployment.go`, `network.go`, `worker.go`, `register.go`, `cmd/manager/main.go`, `internal/manager/binding_test.go`, `test/manifests/role_test.go`, `network_test.go`; (3) `network_envtest_test.go`, `internal/manager/network_test.go`, `role_test.go`, step record and mutations.

**Acceptance.**
1. Unit tests verify `Service` (`:80 -> http:8787`), `NetworkPolicy` (`:7000` isolated to `podLabels`, `:8787` open by default or scoped by `httpIngressFrom` including `namespaceSelector`, `podSelector`, `matchExpressions`, `ipBlock`/`except`), and `PDB` (`maxUnavailable: 1`, `selector` = `podLabels`).
2. Envtest verifies create, RV idempotency on repeated reconcile, clearing `httpIngressFrom`, `--disable-managed-network-policy` deleting only `Managed` `<name>-cluster`, `replicas` `2 -> 1` deleting only `Managed` PDB, `ForeignObject` refusal on all three without modification, and revocation leaving all three untouched.
3. Real-manager test verifies `Owns` self-healing on deleted `Service`, `NetworkPolicy`, and `PDB`.
4. `TestManagerRunsUnderItsRole` creates `Service`, `NetworkPolicy`, and `PDB` under the generated role alone with zero `Forbidden` logs; RBAC tables enforce `create;patch` on `services` (no `delete`/`update`), `create;patch;delete` on `networkpolicies` and `poddisruptionbudgets` (no `update`).
5. Egress needs (DNS, registry, bucket endpoint, metadata server, OTLP) are documented in `docs/architecture.md` and `docs/development.md`.
6. `build.sh`, `lint.sh`, `verify-crds.sh`, and `hack/test.sh` pass on `1.25.0`, `1.28.3`, and `1.35.0`.

**Out of scope for this step.** Status counts, `selector`, `serviceName`, `reconciledRevision`, `ScaledToZero`, telemetry wiring, `/scale`, and rollout/init-container tracking (4.4); k3d run (4.5).

### Plan review

Three independent reviewers read the plan at `e716de1` (all returned `sound with changes`, 0 blockers, <5 majors each):

| Reviewer | Severity | Finding | Handling |
| :--- | :--- | :--- | :--- |
| Mistral 5 Flash (API design) | major | `ipBlock` combined with `namespaceSelector`/`podSelector` admitted by CRD | Accepted: added CEL rule on `IngressPeer` + `test/api/table/worker.yaml` case. |
| Mistral 5 Flash (API design) | major | `docs/api-reference.md` §6 `FleetAvailable` / §3.4 PDB threshold missing | Accepted: updated §3.4, §5, and §6 in Commit 1. |
| Mistral 5 Nano (cloud-native) | major | `Deployment`-first ordering exposes `:7000` before `NetworkPolicy` | Accepted: fail-closed ordering (`NetworkPolicy` -> `Service` -> `PDB` -> `Deployment`) in `reconcileFleet`. |
| Mistral 5 Nano (cloud-native) | major | Keep PDB at `replicas == 1` (`maxUnavailable: 0`) | Declined per repo contract (`architecture.md:65`, `api-reference.md:122`): `maxUnavailable: 0` on 1 replica blocks node drains forever; documented rationale explicitly. |
| Mistral 5 Nano (cloud-native) | major | `deleteManaged` TOCTOU window | Accepted: added `classifyLive` and `UID`+`resourceVersion` delete preconditions (`Conflict` -> `ErrConflict`). |
| Mistral 5 Nano (cloud-native) | major | `httpIngressFrom` empty list / empty selector semantics | Accepted: omitted = open `:8787`, explicit `[]` = deny-all (omit `:8787` rule), non-nil empty `{}` selectors preserved per K8s semantics; CIDR validated via `netip.ParsePrefix`. |
| Gemini 4 Neon (work plan) | major | `Deployment`-first ordering exposes `:7000` | Accepted (same as Nano above; envtest verifies foreign children block initial `Deployment`). |
| Gemini 4 Neon (work plan) | major | `Owns` self-healing masked by 5s requeue; missing Mutation 8 | Accepted: dedicated settled `Worker` per child, timed `< storeProbeInterval/2` (2.5s); Mutation 8 killed. |
| Gemini 4 Neon (work plan) | major | Missing `services` `delete` refusal, `role_test.go` deletion races, untested `PDB` `delete` under role | Accepted: added `services` `delete` to `refused`, waited for all children before deleting, scaled `rcWorker` `2 -> 1` in `role_test.go`. |
| Gemini 4 Neon (work plan) | major | Commit split bundled tests with step record; omitted `roadmap.md` sync | Accepted: split into 4 commits matching Step 4.2 and synced `docs/roadmap.md` row 4.2. |
| Flash / Nano / Neon | minor/nit | `PeerSelectorRequirement.key` `MinLength=1`, startup warning on `--disable-managed-network-policy`, foreign recovery via requeue, kubelet probe CNI note, egress in both docs, `deleteManaged` reuse for `<name>-source`, `go vet`, full `probe-4-3.log` path | Accepted (all applied). |

### Implementation & verification

- `f103d5b` — Step 4.3 (1/4): `IngressPeer` CEL (`ipBlock` exclusivity) + `PeerSelectorRequirement.key` `MinLength=1`, regenerated CRDs & table tests, `rbac.go` + `config/rbac/role.yaml` + `test/manifests/rbac_test.go`, `docs/architecture.md`, `docs/api-reference.md`.
- `1d273f1` — Step 4.3 (2/4): `internal/controller/network.go` (`BuildService`, `BuildNetworkPolicy`, `BuildPodDisruptionBudget`, `deleteManaged`), `classifyLive` in `ownership.go`, `DisableManagedNetworkPolicy` in `RuntimeOptions` + startup warning in `manager.go`, fail-closed ordering in `worker.go`, `Owns` watches in `register.go`, caller wiring, and `network_test.go`.
- `058fe46` — Step 4.3 (3/4): `network_envtest_test.go`, `internal/manager/network_test.go`, `test/manifests/role_test.go` (children waits + `rcWorker` `2 -> 1` PDB delete under the role), `docs/development.md`.
- `2ad1cd5` — Step 4.3 (4/4): hardened `TestManagerNetworkOwnsSelfHealing` (dedicated settled `Worker` per child after Mutation 8 exposed initial `Owns(Deployment)` masking the `PDB` delete), recorded review disposition, verification, and 8 killed mutations, and synced `docs/roadmap.md` row 4.2.

**Verification:**
- On `058fe46`: `./hack/build.sh` (exit `0`), `./hack/lint.sh` (`0 issues`), `./hack/verify-crds.sh` (exit `0`), `ENVTEST_K8S_VERSION=1.25.0|1.28.3|1.35.0 ./hack/test.sh` (all exit `0`).
- After `internal/manager/network_test.go` hardening: `TestManagerNetworkOwnsSelfHealing` verified across `1.25.0`, `1.28.3`, and `1.35.0` (exit `0`).

**Mutations (against `058fe46` + hardened `network_test.go` for Mutation 8, envtest `1.28.3`, isolated temp copy, baseline pass `ok 3.887s`, transcript: `<scratch>/mutations-4-3.log`):**

| # | Mutation | Result | Caught by |
| :--- | :--- | :--- | :--- |
| 1 | Change `Service` port `80 -> 8080` | killed | `TestBuildService` (`network_test.go:81`) |
| 2 | Open `:7000` rule in `NetworkPolicy` (`From: nil`) | killed | `TestBuildNetworkPolicy` (`network_test.go:123`) |
| 3 | Drop `httpIngressFrom` conversion | killed | `TestBuildNetworkPolicy` (`network_test.go:178`) |
| 4 | Skip `deleteManaged` when `DisableManagedNetworkPolicy=true` | killed | `TestNetworkDisableFlagAndPDBLifecycle` (`network_envtest_test.go:148`) |
| 5 | Create `PDB` at `replicas >= 1` instead of `>= 2` | killed | `TestNetworkDisableFlagAndPDBLifecycle` (`network_envtest_test.go:190`) |
| 6 | Allow `deleteManaged` to delete `Foreign` object | killed | `TestNetworkDisableFlagAndPDBLifecycle` (`network_envtest_test.go:161,219`) |
| 7 | Skip `applyFresh` `ForeignObject` check | killed | `TestNetworkForeignBlocksDeploymentAndImmutableAndDeleteRace` (`network_envtest_test.go:240,263`) |
| 8 | Drop `Owns(&policyv1.PodDisruptionBudget{})` in `register.go` | killed | `TestManagerNetworkOwnsSelfHealing` (`network_test.go:96`) |

### Implementation review and fixes

Gemini Helium reviewed `2ad1cd5` and returned `sound with changes` (**0 blockers, 1 major, 3 minors, 2 nits**):
- **Major (fixed):** `httpIngressFrom: []` failed open for typed Go clients because `omitempty` dropped a non-nil empty slice on `MarshalJSON` (raw JSON preserved `[]`, typed `Get -> Update` stripped it). Added value-receiver `(n NetworkPolicy) MarshalJSON()` in `api/v1alpha1/worker_types.go`, updated the field doc comment, and added envtest round-trip tests for both typed Go and raw JSON -> typed `Get -> Update`.
- **Minors (fixed):** added `ImmutableFieldMismatch` envtest subcase on `Service` (hooked `spec.clusterIP: field is immutable` error, avoiding a Kubernetes `1.25.0` dual-stack defaulting error on headless `Service` SSA), appended `ipBlock` `cidr`/`except` validation to `docs/api-reference.md` §7 `InvalidResources`, and added `TestLogOptionsWarnsWhenManagedNetworkPolicyDisabled` in `internal/manager/options_test.go`.
- **Nits (fixed):** added `worker-http-ingress-peer-ipblock-with-podselector` to `test/api/table/worker.yaml`, and noted the two additional mutations killed during Helium's review (`deleteManaged` `Preconditions` dropped -> `network_envtest_test.go:323`; fail-closed ordering moved after `Deployment` -> `network_envtest_test.go:249,272,295`).

Verified in `80981ef` across `build.sh`, `lint.sh`, `verify-crds.sh`, and `hack/test.sh` on `1.25.0`, `1.28.3`, and `1.35.0` (Step 4.3 closed).

---

## Step 4.4 — Status counts, telemetry wiring, `/scale`, and rollout tracking (roadmap 4.4 & 4.5)

### Plan (initial; accepted revisions in Plan review below)

**Pre-plan probes (logged in `<scratch>/probe-4-4.log`, envtest `1.25.0`, `1.28.3`, and `1.35.0`):**
- Fresh-object SSA `Patch` on `Deployment` preserves and returns live `Deployment.Status` (`replicas=2 ready=2 updated=2 obsGen=1 gen=1`).
- Creating a `Pod` and patching `InitContainerStatuses`/`ContainerStatuses` works without kubelet (`initExit=1 contWait=ImagePullBackOff`).
- `GET`/`PUT` `/scale` round-trips `spec`, `status`, and `selector` (`"app.kubernetes.io/component=workerd,app.kubernetes.io/managed-by=kworkerd,app.kubernetes.io/name=wk"`).

**1. RBAC (`internal/controller/rbac.go`, `config/rbac/role.yaml`, `test/manifests/rbac_test.go`).**
- Add `""/pods` `get;list;watch` to `rbac.go`, regenerate `config/rbac/role.yaml`, and add to `clusterRules` in `test/manifests/rbac_test.go`. `""/pods` `create` stays in permanent `refused`.
- Zero `Secret` RBAC expansion: `otlpHeadersSecretRef` uses `EnvVarSource.SecretKeyRef` directly on the `workerd` container; `ReferenceNotFound` checking for `otlpHeadersSecretRef` belongs to Block 6 (cluster-wide `Secret` watch with D3 value stripping).

**2. Telemetry wiring (`internal/controller/deployment.go`).**
- Add `telemetryEnv(worker *v1alpha1.Worker) []corev1.EnvVar` called from `BuildDeployment`:
  - `mode == nil || *mode == "off"`: emit no telemetry env vars.
  - `mode == "bucket"`: `WORKERD_OTEL=1`.
  - `mode == "otlp"`: `OTEL_EXPORTER_OTLP_ENDPOINT` (`*t.OTLPEndpoint`), optional `OTEL_EXPORTER_OTLP_PROTOCOL` (`*t.OTLPProtocol`), optional `OTEL_EXPORTER_OTLP_HEADERS` via `ValueFrom.SecretKeyRef` (`Name: ref.Name`, `Key: *ref.Key` or `"headers"`).
  - Whenever `mode != "off"` and `t.TracesSampleRatio != nil`: `OTEL_TRACES_SAMPLER_ARG` (`*t.TracesSampleRatio`).
- Never read or log the `otlpHeadersSecretRef` Secret in the controller.

**3. `reconciledRevision`, status counts, `/scale`, and rollout tracking (`internal/controller/rollout.go`, `worker.go`, `register.go`, `deployment.go`).**
- Constant `ReconciledRevisionAnnotation = "kworkerd.io/reconciled-revision"`.
- **HMAC revision digest (`computeReconciledDigest`):** when `r.holder != nil && r.holder.Ready()`, compute `r.holder.Digest(...)` over source kind + inline (`code`, `wranglerJson`) or OCI (`reference`, `subPath`) + `WorkerdImage` + `StagerImage` (no Secret values, D3). Annotate `kworkerd.io/reconciled-revision` onto `Deployment.Spec.Template.Annotations` when non-empty (so changing source or runtime image rolls pods cleanly). When `r.holder == nil` (unit/direct tests without HMAC holder), skip the annotation and leave `status.reconciledRevision` untouched.
- **Keep `updatedAt` stable:** update `status.reconciledRevision.UpdatedAt` (RFC3339 UTC) only when `SourceDigest` or `WorkerdImage` differs from the stored `status.reconciledRevision`, so repeated reconciles write nothing.
- **Status fields populated from the live `Deployment` returned by `applyFresh`:**
  - `status.selector`: `metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: podLabels(worker)})`
  - `status.serviceName`: `worker.GetName()`
  - `status.desiredReplicas`: `effectiveReplicas(worker)`
  - `status.replicas`: `dep.Status.Replicas`
  - `status.readyReplicas`: `dep.Status.ReadyReplicas`
  - `status.updatedReplicas`: `dep.Status.UpdatedReplicas`
- **Never write `spec.runtime.replicas`:** `/scale` updates `spec.runtime.replicas` (bumping `metadata.generation`), which the controller copies one-way to `Deployment.spec.replicas`.
- **Pod failure inspection (`inspectPods`):** list `Pod`s in `worker.GetNamespace()` matching `podLabels(worker)` via `r.client.List` (ignoring `DeletionTimestamp != nil`).
  - `ImagePullBackOff`: any `initContainerStatus` or `containerStatus` waiting with `Reason` in `{ImagePullBackOff, ErrImagePull, InvalidImageName}` (fixed message naming pod, container, and waiting reason).
  - `StagingFailed`: any `initContainerStatus` terminated with `ExitCode != 0`, or waiting with `CrashLoopBackOff` whose `LastTerminationState.Terminated.ExitCode != 0` (fixed message naming pod, container, exit code, and reason — no raw log/message text).
- **Rollout condition & phase (`evaluateFleet`):**
  1. `desired == 0`: `FleetAvailable=False/ScaledToZero`, `Ready=False/ScaledToZero`, `Phase=Suspended`.
  2. Deployment `Progressing=False` with `Reason=ProgressDeadlineExceeded`: `FleetAvailable=False/RolloutStalled`, `Ready=False/RolloutStalled` (`Phase=Degraded`).
  3. `StagingFailed` from `inspectPods`: `FleetAvailable=False/StagingFailed`, `Ready=False/StagingFailed` (`Phase=Degraded`).
  4. `ImagePullBackOff` from `inspectPods`: `FleetAvailable=False/ImagePullBackOff`, `Ready=False/ImagePullBackOff` (`Phase=Degraded`).
  5. `dep.Status.ObservedGeneration >= dep.Generation && updated == desired && ready == desired && dep.Status.AvailableReplicas == desired && desired > 0`: `FleetAvailable=True`, `Ready=True` (`Phase=Ready`).
  6. Otherwise: `FleetAvailable=Unknown/Reconciling`, `Ready=Unknown/Reconciling`, and `Phase=RollingOut` when `dep.Status.ObservedGeneration >= dep.Generation && (dep.Status.Replicas > 0 || dep.Status.UnavailableReplicas > 0)`.
- **Watches (`register.go`):** add `Watches(&corev1.Pod{}, handler.TypedEnqueueRequestsFromMapFunc(podToWorker))` matching `ManagedByLabel == ManagedByValue && ComponentLabel == ComponentWorkerd && NameLabel != ""`.
- **Status writer:** extend `r.write` (without breaking existing callers) to accept an optional `func(StatusNext)` hook for populating `Replicas`, `DesiredReplicas`, `ReadyReplicas`, `UpdatedReplicas`, `Selector`, `ServiceName`, `ReconciledRevision`, and explicit `Phase` (`Suspended` / `RollingOut`).

**4. Documentation.**
- `docs/api-reference.md` §6 (`FleetAvailable` and `Ready` now reflect Step 4.4 counts, `ScaledToZero`, `Suspended`, `RollingOut`, `RolloutStalled`, `StagingFailed`, `ImagePullBackOff`, `reconciledRevision`) and §7 (`RolloutStalled`, `StagingFailed`, `ImagePullBackOff` row lists `FleetAvailable` (`False`), `Ready` (`False`)).
- `docs/architecture.md` §2/§3: note `otlpHeadersSecretRef` uses `SecretKeyRef` (no controller Secret read; `ReferenceNotFound` in Block 6).
- `docs/development.md`: document Step 4.4 `Pod` `get;list;watch` RBAC, `Pod` watch mapper, `inspectPods`, `reconciledRevision` stability, and `/scale` one-way flow.

**5. Tests.**
- `internal/controller/rollout_test.go` (unit): `telemetryEnv` (`off`, `bucket`, `otlp` full + defaults + custom key, `tracesSampleRatio`), `evaluateFleet` (all 6 branches + priority order), `classifyPodFailure` (`ImagePullBackOff`, `ErrImagePull`, `InvalidImageName`, `StagingFailed` terminated and `CrashLoopBackOff`, healthy pod, terminating pod ignored).
- `internal/controller/rollout_envtest_test.go` (envtest):
  - Status counts, `selector`, `serviceName`, and `Ready=True` / `Phase=Ready` when `Deployment.Status` is fully available; repeated reconcile writes nothing (`Worker` RV unchanged, `UpdatedAt` unchanged).
  - `/scale` subresource test: scale `2 -> 4 -> 0 -> 2` through `/scale`, confirm `spec.runtime.replicas` matches caller's value (controller never writes it), `Deployment.spec.replicas` follows, and `replicas: 0` sets `FleetAvailable=False/ScaledToZero`, `Ready=False/ScaledToZero`, `Phase=Suspended`.
  - Stalled `Deployment` (`Progressing=False/ProgressDeadlineExceeded`) -> `FleetAvailable=False/RolloutStalled`, `Ready=False/RolloutStalled`, `Phase=Degraded`.
  - `Pod` with failed `stage` initContainer -> `StagingFailed`; `Pod` with `ImagePullBackOff` (init and `workerd`) -> `ImagePullBackOff`.
  - `reconciledRevision`: HMAC digest set with `holder`, annotated on `Deployment.Spec.Template.Annotations`, changes when inline code changes (rolling pods!), unchanged on repeated reconcile (`UpdatedAt` stable).
  - `otlpHeadersSecretRef` wired via `SecretKeyRef` without reading the Secret.
- `internal/manager/rollout_test.go` (real manager): `Pod` watch wakes `Worker` immediately on `ImagePullBackOff` / `StagingFailed` (timed `< storeProbeInterval/2`), and `sourceCounter` confirms zero `Secret` reads in Worker namespace.
- `test/manifests/rbac_test.go` & `role_test.go`: `""/pods` `get;list;watch` in `clusterRules` (`create` stays in `refused`); `TestManagerRunsUnderItsRole` checks `status.selector`, `status.serviceName`, and `status.reconciledRevision` under the generated role with zero `Forbidden` logs.

**Planned mutations (outside worktree, one at a time):**
1. Omit `WORKERD_OTEL=1` or `SecretKeyRef` in `telemetryEnv` -> `rollout_test.go` fails.
2. Treat `replicas == 0` as `Ready=True` instead of `ScaledToZero`/`Suspended` -> `rollout_test.go` / `rollout_envtest_test.go` fails.
3. Drop `ProgressDeadlineExceeded` check -> `rollout_envtest_test.go` fails.
4. Drop `StagingFailed` or `ImagePullBackOff` check -> `rollout_envtest_test.go` fails.
5. Always overwrite `UpdatedAt` on repeated reconcile -> `rollout_envtest_test.go` fails (RV changes).
6. Omit `kworkerd.io/reconciled-revision` annotation on pod template -> `rollout_envtest_test.go` fails.
7. Require `ready == desired` without `updated == desired` -> `rollout_test.go` fails.
8. Drop `Watches(&corev1.Pod{}, ...)` in `register.go` -> `internal/manager/rollout_test.go` fails.

**Commits.** Four: (1) `rbac.go`, `config/rbac/role.yaml`, `test/manifests/rbac_test.go`, `docs/api-reference.md`, `docs/architecture.md`; (2) `deployment.go`, `rollout.go`, `worker.go`, `register.go`, `rollout_test.go`; (3) `rollout_envtest_test.go`, `internal/manager/rollout_test.go`, `test/manifests/role_test.go`, `docs/development.md`; (4) step record, mutations, `docs/roadmap.md` rows 4.4 and 4.5.

**Acceptance.**
1. Unit tests cover `telemetryEnv`, all `evaluateFleet` priority branches (incl. `updated == desired` and `ObservedGeneration`), and `classifyPodFailure`.
2. Envtest verifies status counts, `selector`, `serviceName`, `Ready=True`/`Phase=Ready`, `/scale` one-way flow (`2 -> 4 -> 0 -> 2` with `ScaledToZero`/`Suspended` at `0`), `RolloutStalled`, `StagingFailed`, `ImagePullBackOff`, `reconciledRevision` stability and inline-edit rollout annotation, and zero Secret reads for `otlpHeadersSecretRef`.
3. Real-manager test verifies `Pod` watch reacts in `< storeProbeInterval/2` with zero `Secret` reads in the Worker namespace.
4. `TestRBAC*` and `TestManagerRunsUnderItsRole` pass with `""/pods` `get;list;watch` only (`create` refused) and populate `selector`, `serviceName`, and `reconciledRevision`.
5. `build.sh`, `lint.sh`, `verify-crds.sh`, `go vet ./...`, and `hack/test.sh` pass on `1.25.0`, `1.28.3`, and `1.35.0`.

**Out of scope for this step.** `InputsReady` / `ReferenceNotFound` for `otlpHeadersSecretRef` (Block 6); k3d run (4.5).

### Plan review

Three independent reviewers read the first plan at `f95fe38`: API design (`mistral-5-0-flash`, 5 majors), cloud-native (`mistral-5-0-nano`, 4 majors), and work plan (`gemini-4-neon`, 1 blocker + 5 majors). Because Flash returned 5 majors and Neon returned 1 blocker + 5 majors, both get focused second reviews alongside Gemini Helium's implementation review.

| Reviewer | Severity | Finding | Handling |
| :--- | :--- | :--- | :--- |
| Gemini 4 Neon (work plan) | blocker | `r.holder != nil && !r.holder.Ready()` startup/failover race strips `kworkerd.io/reconciled-revision` | Accepted: split `r.holder == nil` from `r.holder != nil && !Ready()` (returns `ErrConflict` / `ConflictWait` before applying `Deployment`). |
| Mistral 5 Flash / Nano / Neon | major | Unbounded cluster-wide `Pod` informer & cache exposure | Accepted: `ManagedPodCacheOptions` (`ByObject` label selector + sanitizing `Transform` dropping `Spec`, `Annotations`, messages, and non-whitelisted reasons) + `podReachesWorker()` predicate. |
| Mistral 5 Nano (cloud-native) | major | `inspectPods` not scoped to current `ReplicaSet` | Accepted: added read-only `apps/replicasets` `get;list;watch`, scoped `inspectPods` to current `ReplicaSet.UID` sorted by `Name`. |
| Mistral 5 Nano / Neon | major | `Ready=True` missing `Replicas == desired` / `UnavailableReplicas == 0`; `ProgressDeadlineExceeded` missing `ObservedGeneration >= Generation` | Accepted: all guards enforced in `evaluateFleet` and unit-tested. |
| Mistral 5 Flash / Nano | major | Missing `otlpHeadersSecretRef` Secret (`CreateContainerConfigError`), HMAC key loss rollout, `UpdatedAt` / `StagerImage` semantics | Accepted: kept `Optional: false`, documented `CreateContainerConfigError` interim behavior and HMAC key loss rollout, aligned `api-reference.md` §3.1/§6/§7 and `architecture.md`. |
| Gemini 4 Neon (work plan) | major | Pre-plan probes, Commit 2 caller updates (`deployment_test.go`, `binding_envtest_test.go`), `SetClock` for Mutation 5, dedicated settled `Pod`-watch tests, `/scale` `ScalesGetter` realism | Accepted: all applied and verified. |
| Flash / Nano / Neon | minor/nit | Whitelisted failure reasons, `pods` & `replicasets` write refusals in `rbac_test.go`, `ScaledToZero`/`RollingOut` in §7, `roadmap.md` row 7.1, `docs/walkthrough/README.md` | Accepted (all applied). |

### Implementation & verification

- `bd14e28` — Step 4.4 (1/4): `""/pods` and `apps/replicasets` `get;list;watch` RBAC (`pods` `update`/`patch`/`delete` and `replicasets` `create`/`patch`/`update`/`delete` in permanent `refused`), regenerated `config/rbac/role.yaml`, `docs/api-reference.md` (§3.1, §6, §7), `docs/architecture.md`.
- `a2a93ad` — Step 4.4 (2/4): `internal/controller/rollout.go` (`ManagedPodCacheOptions`, `computeReconciledDigest`, `currentReplicaSetUID`, deterministic `inspectPods`, `evaluateFleet`, `podReachesWorker`, `podToWorker`), `telemetryEnv` + `reconciledRevision` annotation in `deployment.go`, `holder != nil && !Ready` guard + optional status hook in `worker.go`, `Pod` watch in `register.go`, cache wiring in `manager.go`, `deployment_test.go` + `binding_envtest_test.go`, and `rollout_test.go`.
- `c49c35a` — Step 4.4 (3/4): `SetClock` on `WorkerReconciler`, `rollout_envtest_test.go`, `internal/manager/rollout_test.go`, `role_test.go` (`selector`/`serviceName`/`reconciledRevision` under the generated role), `docs/development.md`.
- `0a8c28d` — Step 4.4 (4/4): recorded probes, plan reviews, verification, and 8 killed mutations; synced `docs/roadmap.md` rows `4.4`, `4.5`, and `7.1` and `docs/walkthrough/README.md`.

**Verification (on `c49c35a`):**
- `./hack/build.sh` — exit `0`
- `./hack/lint.sh` — exit `0` (`0 issues`)
- `./hack/verify-crds.sh` — exit `0`
- `ENVTEST_K8S_VERSION=1.25.0|1.28.3|1.35.0 ./hack/test.sh` — all exit `0`

**Mutations (against `c49c35a`, envtest `1.28.3`, isolated temp copy, baseline pass `ok 3.944s`, transcript: `<scratch>/mutations-4-4.log`):**

| # | Mutation | Result | Caught by |
| :--- | :--- | :--- | :--- |
| 1 | Omit `WORKERD_OTEL=1` in `telemetryEnv` | killed | `TestTelemetryEnv` (`rollout_test.go:37`) |
| 2 | Skip `desired == 0` `ScaledToZero` branch | killed | `TestEvaluateFleetPriorityAndSurge` (`rollout_test.go:178`) |
| 3 | Drop `ProgressDeadlineExceeded` check | killed | `TestRolloutStalledPodScopingAndHolderGuard` (`rollout_envtest_test.go:348`) |
| 4 | Drop `StagingFailed` check in `classifyPodFailure` | killed | `TestRolloutStalledPodScopingAndHolderGuard` (`rollout_envtest_test.go:446`) |
| 5 | Always overwrite `UpdatedAt` on repeated reconcile | killed | `TestRolloutStatusCountsScaleAndPhaseTransitions` (`rollout_envtest_test.go:140`) |
| 6 | Omit `kworkerd.io/reconciled-revision` annotation | killed | `TestRolloutStalledPodScopingAndHolderGuard` (`rollout_envtest_test.go:294`) |
| 7 | Drop `UpdatedReplicas == desired` check | killed | `TestEvaluateFleetPriorityAndSurge` (`rollout_test.go:178`) |
| 8 | Drop `Pod` watch in `register.go` | killed | `TestManagerPodWatchAndZeroOTLPSecretReads` (`rollout_test.go:134`) |

*(Bonus Mutation 9 dropping `if !r.holder.Ready()` survived because `computeReconciledDigest` also returns `ErrNoKey` mapped to `ErrConflict` immediately below it.)*

### Implementation & second reviews and fixes

Three reviews ran against `0a8c28d`:
- **Mistral 5 Flash (focused second review):** **`sound`** — all 5 prior majors and all minor findings resolved; noted `ReplicaSet` cache scoping and `stagerImage` visibility for Block 6.
- **Gemini Helium (implementation review):** `sound with changes` (**0 blockers, 1 major, 4 minors, 2 nits**) — unscoped `ReplicaSet` cache, `inspectPods` `ObservedGeneration >= Generation` guard, `currentReplicaSetUID` determinism/terminating/`dep.UID` test, 4 surviving unit mutations (`sanitizeCachedPod`, `podReachesWorker`), `0 -> 2` / inline-edit assertions, `ErrNoKey` error mapping.
- **Gemini 4 Neon (focused second review):** `sound with changes` (all **1 prior blocker + 5 prior majors** resolved; **1 new major**: unscoped `ReplicaSet` cache, 2 minors, 2 nits).

All findings were fixed immediately after `0a8c28d` in `bca34eb` (`ManagedReplicaSetCacheOptions` wired in `manager.go`, `inspectPods` gated on `ObservedGeneration >= Generation`, `currentReplicaSetUID` sorts by `Name` and skips terminating RS, `r.fail` uses `r.currentTime()`, `errors.Is(err, hmackey.ErrNoKey)` check, expanded unit/envtest/manager tests, and updated docs). In `internal/manager/rollout_test.go`, patching `deployment.kubernetes.io/revision` bumped `Deployment.Generation` from `1` to `2` on `1.25.0`, so the test now patches the revision annotation before setting `status.ObservedGeneration = dep.Generation` (matching `kube-controller-manager`). Verified across `1.25.0`, `1.28.3`, and `1.35.0` (Step 4.4 closed).

---

## Step 4.5 — Block 4 verification run on k3d

### k3d test plan

**Target commit.** Built from this plan commit (which changes only `docs/walkthrough/block-04-worker-resources.md` relative to closed Step 4.4 commit `bca34eb`).

**Environment & isolation.** Runs inside WSL `FedoraLinux-43` (root) using its local `podman`, `k3d` v5.9.0, `k3s` `v1.35.5-k3s1`, `kubectl`, `python3`, `curl`, `jq`, and `openssl`. The Windows `podman-machine-default` VM (where the user's `kworkerd-demo`, `multi-region-poc`, and `:dev` images live) is stopped and untouched. All cluster work uses a single temporary cluster named `kcelld-block4` created with `--kubeconfig-update-default=false --kubeconfig-switch-context=false`, `KUBECONFIG` unset for `k3d` commands, and an explicit transcript-dir kubeconfig for every `kubectl` command. Because `netavark` in `FedoraLinux-43` fails applying nftables rules on default bridge creation, the runner starts a temporary `NETAVARK_FW=iptables podman system service --time=0 unix:///run/podman/podman.sock` (only if the socket does not already exist) and terminates it + deletes the socket on exit.

**Pre-plan probes (logged in `<scratch>/probe-4-5-env.log`):**
- `podman system service` bound to `/run/podman/podman.sock` satisfies `/var/run/docker.sock -> /run/podman/podman.sock` for `k3d-tools`.
- Default `netavark` backend fails `k3d cluster create` with `nftables error: "nft" did not return successfully while applying ruleset`.
- Scoped `NETAVARK_FW=iptables` lets `k3d cluster create kcelld-probe --no-lb` succeed in 23s and `k3d cluster delete kcelld-probe` succeed in 9s with zero leftover clusters.
- Pre-existing WSL images inspected: `docker.io/cloudflare/workerd:latest` (`4e066acbb49c`), `docker.io/rustfs/rustfs:<none>` (`4e6d414b92e6`, `RepoDigests` includes `sha256:69bd3c4d...`), `ghcr.io/k3d-io/k3d-tools:5.9.0`, `ghcr.io/k3d-io/k3d-proxy:5.9.0`, `docker.io/rancher/k3s:v1.35.5-k3s1`.
- `cmd/stager/main.go` is a Block 5 stub that prints a message and exits `0`, so on k3d the `stage` initContainer completes immediately and `workerd` starts without `/app/wrangler.json` (expected until Block 5).

**Block 3 close-out open-item disposition:**
- Live `/debug/pprof/` endpoint (Block 2): **in this plan (Step 7)**.
- `kworkerd-hmac-key` `immutable` flag and decoded 32-byte length on a cluster (Block 2): **in this plan (Step 6)**.
- `kubectl auth can-i --subresource=status` (Block 2): **in this plan (Step 8)**.
- Read log of **every** manager pod (Step 3.4): **in this plan (Step 14)**.
- `OwnerReferencesPermissionEnforcement` on a cluster that enforces it: **carried forward to 8.1** (k3s does not enforce it).
- Manager API-server `NetworkPolicy` traffic & enforcement: **carried forward to 8.1** (k3s default CNI caveat documented in Blocks 2–3).
- 20s silent-store latency bound: **carried forward to 8.2**.
- CEL 1.25.0 flake (D11) and CI / `go test -race`: **carried forward to user**.
- `status.lastProbedAt`: **no owner** (decision recorded in Step 3.2).

**Transcript & gate rules.** Every script and output lives outside the repository under `scratch/k3d-4-5-<timestamp>/`. Before creating the cluster, Step 1 gates on: `bash -n` on the runner script, `shellcheck` if installed, empty `git status --porcelain` at the recorded `HEAD` commit, `>= 2048 MiB` free RAM in WSL, zero existing `kcelld-block4` clusters, host port `19000` free, and saved SHA-256 checksums of `/root/.kube/config`, `/home/av_elier/.kube/config`, and Windows `%USERPROFILE%\.kube\config` plus Windows `current-context`. Each step writes `step-<NN>-<name>.txt` ending with `exit=<code>`. Any `FATAL` marker stops the run and triggers cleanup. Debugging is capped at 10 minutes per issue and at 2 whole-cluster runs per plan revision.

**Hard constraints.** Never touch Windows `podman-machine-default`, `kworkerd-demo`, `multi-region-poc`, `avelier-k3s`, `:dev` images, or any host kubeconfig. Never print secret values (HMAC key, cluster key hex, or S3 secret key) in transcripts or logs; inspect only byte lengths, regex validity, immutability, and absence from logs. Build temporary tags `ghcr.io/av-elier/kworkerd-manager:block4`, `ghcr.io/av-elier/kworkerd-stager:block4`, and `kcelld-local/rustfs:block4`, and remove all three tags plus `kcelld-block4` during cleanup.

**Steps and expected outcomes:**

| Step | Action | Expected |
| :--- | :--- | :--- |
| 1 Gate | Check `bash -n` (+ `shellcheck` if present), `git status --porcelain`, `git rev-parse HEAD`, WSL free RAM, `k3d cluster list`, port `19000`, kubeconfig SHA-256s (WSL root, WSL user, Windows), Windows `current-context`. Start scoped `NETAVARK_FW=iptables podman system service` if `/run/podman/podman.sock` absent. | `gate: ok`, clean worktree, `>= 2048 MiB` free, 0 `kcelld-block4` clusters, all checksums recorded |
| 2 Build | `podman build --network=host -f Containerfile --target manager -t ghcr.io/av-elier/kworkerd-manager:block4 .` and `--target stager -t ghcr.io/av-elier/kworkerd-stager:block4 .`. Tag existing `4e6d414b92e6` as `kcelld-local/rustfs:block4`. | Exit 0 for both builds and tag |
| 3 Cluster | `k3d cluster create kcelld-block4 --kubeconfig-update-default=false --kubeconfig-switch-context=false -p 19000:9000@loadbalancer --wait --timeout 120s`; write kubeconfig to transcript dir; verify node `Ready`. *(Executed with `--no-lb` and `https://<server-0-ip>:6443` rewrite under `NETAVARK_FW=iptables`.)* | Node `Ready`; host kubeconfig checksums unchanged |
| 4 CRDs & images | Server-side apply `kubectl kustomize config/crd` (both CRDs `Established`). `k3d image load` `manager:block4`, `stager:block4`, `kcelld-local/rustfs:block4`, `docker.io/cloudflare/workerd:latest`; read containerd digests via `ctr -n k8s.io images ls` and pin each with `ctr images tag`. | Both CRDs `Established`; 4 non-empty containerd digests pinned |
| 5 Emulator & install | Deploy RustFS in `kcelld-emulator` pinned by containerd digest with `LoadBalancer` port 9000 *(executed with `ClusterIP` + `kubectl port-forward svc/rustfs 19000:9000`)*; create bucket `kcelld-block4` via `s3tool.py` (pure-Python SigV4 helper written into the transcript dir). Render manager overlay in transcript dir with containerd digests, `--allow-http-bucket-endpoints`, `--pprof-bind-address=127.0.0.1:6060`, `--store-probe-interval=10s`, and `NetworkPolicy` patched with node `.spec.podCIDR` TCP 9000 + service CIDR 443/6443 (the API server CIDR rule is decorative on k3s per Block 3; the pod-CIDR TCP 9000 rule for the emulator is load-bearing). Apply server-side; wait for manager pod `Running` and `Lease` acquired. | Bucket HTTP 200 (or 409) and `objects: 0`; manager `Running`, `starting the manager` logs digest-pinned `workerdImage` and `stagerImage` |
| 6 HMAC key (Block 2 item) | Inspect `Secret/kworkerd-hmac-key` in `kworkerd-controller` via `python3` reading JSON from `kubectl` without printing `.data.key`. | `immutable: true`, decoded `key` length = `32` bytes |
| 7 Live pprof (Block 2 item) | Port-forward manager pod `127.0.0.1:16060:6060` inside WSL (on Linux/k3s, `kubectl port-forward` forwards into the pod netns where `127.0.0.1:6060` listens — not pre-probed on k3s `v1.35.5`, so verified live here with no silent fallback), `curl -sS -o "$TR/pprof.html" -w '%{http_code}' http://127.0.0.1:16060/debug/pprof/`, check response contains `goroutine` and `heap`; kill port-forward. | HTTP `200`, contains `goroutine` and `heap` |
| 8 RBAC (Block 2 & Block 4 items) | Run `kubectl auth can-i` as `system:serviceaccount:kworkerd-controller:kworkerd-controller` covering `--subresource=status` (`patch` `workers`/`clusterstores` = `yes`, `update` = `no`), `--subresource=finalizers` (`update workers` = `yes`), Block 4 grants (`create`/`patch` `deployments`, `get` `runtimeclasses`, `create`/`patch` `services`, `create`/`patch`/`delete` `networkpolicies` & `poddisruptionbudgets`, `get`/`list`/`watch` `pods` & `replicasets`), and refusals (`delete services`, `delete pods`, `patch replicasets`, `get secrets` in `tenants`, `update workers`, `patch workers`). | Every answer matches `test/manifests/rbac_test.go` |
| 9 Store & restricted Worker | Create `Secret/kcelld-rustfs` in `kworkerd-system` and default `ClusterStore/rustfs` (`allowedNamespaces` selector `kworkerd.io/enabled=true`). Create namespace `tenants` with `pod-security.kubernetes.io/{enforce,audit,warn}=restricted` and `kworkerd.io/enabled=true`. Create `Secret/otel-headers` in `tenants` with key `headers` (matching `telemetryEnv`'s default key) and inline `Worker/wa` (default `replicas: 2`, `telemetry.mode=otlp`, `otlpEndpoint=https://otel.invalid:4318`, `otlpHeadersSecretRef={name: otel-headers}`). Wait for all children and status fields. | `ClusterStore` `Ready=True`; zero PSS violations on `wa` pods; `wa-cluster-key` (`immutable: true`, 64 lowercase hex chars, `blockOwnerDeletion: true`), `wa-source`, `wa-store-creds`, `wa-cluster` `NetworkPolicy`, `wa` `Service` (`:80->http`), `wa` `PDB` (`maxUnavailable: 1`), `wa` `Deployment` (`WORKERD_CLUSTER_BUCKET` no trailing `/`, `OTEL_EXPORTER_OTLP_*`, `kworkerd.io/reconciled-revision`, NO `kworkerd.io/store-creds-revision`, `fsGroup: 65532`, `readOnlyRootFilesystem: true`, `automountServiceAccountToken: false`); `status.selector`, `status.serviceName=wa`, `status.desiredReplicas=2`, `status.reconciledRevision.sourceDigest` & `workerdImage` populated; `stage` initContainer exited `0` (Block 5 stub). Expected throughout Steps 9–14: `workerd` container enters `CrashLoopBackOff` (no `/app/wrangler.json` until Block 5), pods never become Ready, and `FleetAvailable=Unknown/Reconciling` with `Phase=RollingOut` (until `ScaledToZero` or `ClusterKeyMissing`). |
| 10 Rotation & revocation | (a) Patch `Secret/kcelld-rustfs` adding a harmless trailing newline to `AWS_SECRET_ACCESS_KEY` (valid value, bumps RV). Wait for `wa-store-creds` `kworkerd.io/revision` to change; verify `Deployment.generation` unchanged and `store-creds-revision` still absent. (b) Remove `kworkerd.io/enabled` from `tenants`; verify `wa-store-creds` removed, `StoreReady=False/NamespaceNotAllowed`, `Deployment.spec.replicas=2` untouched, and `wa-cluster-key` still exists with unchanged `resourceVersion` and `ClusterKeyReady=True` preserved. Restore label; verify `wa-store-creds` recreated and `StoreReady=True`. | Auto-reload `s3://` rotation causes zero `Deployment` change; revocation removes projection without scaling `Deployment` or touching `wa-cluster-key` |
| 11 `/scale` & PDB | `kubectl scale worker wa -n tenants --replicas=1` (auto-detects CRD `scale` subresource; no `--subresource` flag exists on `kubectl scale`) -> verify `Deployment.spec.replicas=1` and `PDB/wa` `NotFound`. Scale to `0` (`kubectl scale worker wa -n tenants --replicas=0`) -> verify `Phase=Suspended`, `FleetAvailable=False/ScaledToZero`, `Ready=False/ScaledToZero`, `Deployment.spec.replicas=0`. Scale back to `2` (`kubectl scale worker wa -n tenants --replicas=2`) -> verify `PDB/wa` recreated and `Deployment.spec.replicas=2`. | All three transitions succeed; controller never writes `spec.runtime.replicas` |
| 12 Inline edit rollout | Patch `wa.spec.source.inline.code`; wait for `wa-source` `data["index.js"]`, `status.reconciledRevision.sourceDigest`, `kworkerd.io/reconciled-revision` annotation on `Deployment` pod template, and `Deployment.generation` to advance. | All four advance once |
| 13 Cluster key loss | Delete `Secret/wa-cluster-key`. Wait for `ClusterKeyReady=False/ClusterKeyMissing` and `Ready=False/ClusterKeyMissing`. Wait `15s` (`> 10s` probe interval) and re-check `wa-cluster-key`. | Stays `NotFound` and `ClusterKeyMissing`; never auto-regenerated |
| 14 Restart & pod logs (Step 3.4 item) | Identify the current manager pod via `kubectl get pods -n kworkerd-controller -l app.kubernetes.io/component=manager -o jsonpath='{.items[0].metadata.name}'` and capture its full log into `manager-pod-1.log` *before* deleting it. Delete that pod; wait for a manager pod with a different name to become `Running` and hold the `Lease`; confirm `wa-cluster-key` still `NotFound` and `ClusterKeyMissing` after `12s`. Capture that replacement pod's full log into `manager-pod-2.log`. Scan **both** logs (without printing secret values) for `"level":"ERROR"`, `Forbidden`, HMAC key hex/base64, cluster key hex, and S3 secret key. | Every manager pod log captured and read; 0 errors, 0 `Forbidden`, 0 leaked secrets |
| 15 Garbage collection | Delete `Worker/wa`; wait for `Deployment`, `Service`, `NetworkPolicy`, `wa-source`, `wa-store-creds`, and `PDB` to disappear (k3s GC). Delete `ClusterStore/rustfs` and confirm it completes cleanly. | All managed children gone within 60s; store deleted cleanly |
| 16 Cleanup | Delete `kcelld-block4` cluster; remove tags `ghcr.io/av-elier/kworkerd-manager:block4`, `ghcr.io/av-elier/kworkerd-stager:block4`, `kcelld-local/rustfs:block4` (leaving original untagged rustfs and workerd intact); stop temporary `podman system service` and remove `/run/podman/podman.sock` if started by Step 1; remove kubeconfig and rendered overlay from transcript dir. Re-check `k3d cluster list`, all 3 kubeconfig SHA-256s, Windows `current-context`, and `git status --porcelain`. | 0 `kcelld-block4` clusters, all checksums & context `unchanged`, clean worktree |

**Explicitly not shown by this run:** `NetworkPolicy` enforcement (k3s default CNI; roadmap 8.1), `OwnerReferencesPermissionEnforcement` (envtest proves it; roadmap 8.1), `workerd` serving HTTP `:80` (stager is a Block 5 stub so `workerd` enters `CrashLoopBackOff`), real kubelet `ImagePullBackOff` on a `Worker` pod (requires mismatched image flag or Block 5 bundle), `gs://` against real GCS (roadmap 8.2), and 20s silent-store latency bound (roadmap 8.2).

### Plan review

**Mistral 5 Flash** reviewed the initial plan at `34e59f5`: **`sound with changes`** (1 blocker, 3 majors, 4 minors). All findings folded into the revised plan above:
- **Blocker (Step 11):** dropped invalid `--subresource=scale` from `kubectl scale worker wa -n tenants --replicas=N` (auto-detects CRD `scale` subresource).
- **Major (Step 7):** documented `kubectl port-forward` to `127.0.0.1:6060` as live-verified in Step 7 with no silent fallback (also using `$TR/pprof.html` instead of `/tmp/pprof.html`).
- **Major (Step 9):** specified `Secret/otel-headers` carries key `headers` (matching `telemetryEnv`'s default).
- **Major (Step 9):** stated explicitly that `workerd` enters `CrashLoopBackOff` (Block 5 stub writes no `/app/wrangler.json`), pods never become Ready, and `FleetAvailable=Unknown/Reconciling` / `Phase=RollingOut` are expected across Steps 9–14.
- **Minor (Step 10b, disposition table, Step 14, Step 5):** added `wa-cluster-key` unchanged-RV & `ClusterKeyReady=True` check on revocation, fixed disposition table to `(Step 14)`, specified label-selector lookup for manager pod-1/pod-2, and noted the API-server CIDR NetworkPolicy rule is decorative on k3s.

**Focused second review (Mistral 5 Flash at `3e986ff`):** **`sound`** — all 8 prior findings resolved, no new issues found, safe to execute.

### k3d results

Executed from commit `3e986ff` (WSL `FedoraLinux-43`, `k3d` v5.9.0, k3s `v1.35.5+k3s1`, `kubectl` client `v1.33.0`, `14902 MiB` free RAM, `NETAVARK_FW=iptables` on scoped `/run/podman/podman.sock`).

**Runs before clean completion (kept outside the repository for transparency):**
- Run 1 (`scratch\k3d-4-5\`, stopped at Step 03 — note: transcripts in `scratch\k3d-4-5\` were subsequently overwritten by Run 2; Run 1's Step 03 failure is recorded in the task output log, not preserved as separate files): `k3d kubeconfig get` emitted `https://0.0.0.0:<port>`, which timed out under `NETAVARK_FW=iptables` (confirmed in single-step probe that `https://<server-0-ip>:6443` passes with full TLS verification). Also noted WSL `git -C` could not resolve Windows `.git` file paths, so `WIN_HEAD` / `WIN_STATUS_LINES` were passed from Windows.
- Run 2 (`scratch\k3d-4-5\`, passed Steps 01–08 & 16, stopped at Step 09): `ClusterStore/rustfs` omitted required `spec.credentialsSecretRef.namespace: kworkerd-system`; also caught that `status.reconciledRevision.sourceDigest` is 64 lowercase hex chars (no `sha256:` prefix).
- Run 3 (`scratch\k3d-4-5-run3\`, passed Steps 01–09, 10(a), 14, 15, 16): Step 10(b) hit a stray escaped quote (`\"ClusterKeyReady\"` outside `eval`), exiting before restoring the namespace label (leaving `tenants` revoked during Steps 11–13).
- **Run 4 (`scratch\k3d-4-5-run4\`, recorded run):** **exit `0`**, all 16 steps passed — `no failed wait, no unexpected count, no failed gate, nothing CHANGED`.

*(Transcript root: `<scratch>/k3d-4-5-run4\` — `step-01-gate.txt` through `step-16-cleanup.txt`, `manager-pod-1.log`, `manager-pod-2.log`, `pprof.html`, `digests.txt`, `summary.txt`.)*

| Step | Outcome (Run 4, `3e986ff`) |
| :--- | :--- |
| 1 Gate | `gate: ok` (`head=3e986ff...`, `git_status_lines=0`, `14902 MiB` free, port `19000` free, 0 `kcelld-block4` clusters, `bash -n` ok, `shellcheck` not installed); saved SHA-256 of WSL root, WSL user, and Windows kubeconfigs + `avelier-k3s` |
| 2 Build | `Containerfile` built `ghcr.io/av-elier/kworkerd-manager:block4` (`3f25cbc1cc05`) and `ghcr.io/av-elier/kworkerd-stager:block4` (`05b9146ff117`); tagged existing `4e6d414b92e6` as `localhost/kcelld-local/rustfs:block4` |
| 3 Cluster | `kcelld-block4` created (`--no-lb`, `--kubeconfig-update-default=false`, `--kubeconfig-switch-context=false`); rewritten to `https://10.89.2.3:6443` (full TLS verify); node `Ready` (`v1.35.5+k3s1`, `containerd://2.2.3-k3s1`) |
| 4 CRDs & images | Both CRDs server-side applied and `Established`; 4 containerd digests pinned: manager `sha256:b8d978db...`, stager `sha256:bfc01277...`, rustfs `sha256:9075812f...`, workerd `sha256:8a615d13...` |
| 5 Emulator & install | RustFS `Available` in `kcelld-emulator`; `putbucket` HTTP `200` (attempt 1) and `ls` HTTP `200`, `objects: 0` via `port-forward`; manager `Available` with `pod_cidr=10.42.0.0/24`, `egress_ports=443 6443 53 53 443 9000`, `Lease` acquired by `kworkerd-controller-86667b6df6-h6zb2`; `starting the manager` logs digest-pinned `workerdImage` and `stagerImage` |
| 6 HMAC key | `immutable=True decoded_bytes=32` (value never printed) |
| 7 Live pprof | `kubectl port-forward 127.0.0.1:16060:6060` -> HTTP `200`, `contains_goroutine=yes`, `contains_heap=yes` |
| 8 RBAC | All 30 `kubectl auth can-i` checks matched expectations (`patch workers/clusterstores --subresource=status = yes`, `update --subresource=status = no`, `update workers --subresource=finalizers = yes`, all Block 4 grants/refusals, `get secrets` `tenants=no`, `kworkerd-system=yes`, `kworkerd-controller=no`) |
| 9 Store & restricted Worker | `ClusterStore/rustfs` `Ready=True`; `wa` in `restricted` PSS namespace `tenants` with `pss_violations=0`; `wa-cluster-key` (`immutable=True`, 64 lowercase hex, `blockOwnerDeletion=True`, `rv=841`); `Deployment` (`dep_gen=1`, `bucket='s3://kcelld-block4/kcelld/tenants/wa'`, `has_rr=True`, `has_scr=False`, `fsGroup=65532`, `roRoot=True`, `automount=False`, `OTEL_EXPORTER_OTLP_HEADERS` -> `otel-headers`/`headers`); `Service` `80->http`; `PDB` `maxUnavailable=1`; `status.selector`, `desiredReplicas=2`, `phase=RollingOut`, `sourceDigest=5dcc04b5...`, `workerdImage` digest-pinned; `stage` initContainer exited `0` (Block 5 stub), `workerd` exited `1` (expected without `/app/wrangler.json`) |
| 10 Rotation & revocation | (a) Trailing-newline rotation updated `wa-store-creds` `kworkerd.io/revision` (`sha256:a1086b71...` -> `sha256:df0c61e9...`) with `dep_gen=1` unchanged and `store-creds-revision` `<absent>`. (b) Removing `kworkerd.io/enabled` deleted `wa-store-creds`, set `StoreReady=False/NamespaceNotAllowed`, kept `dep_replicas=2`, `ck_rv=841` unchanged, `ClusterKeyReady=True`. Restoring label recreated `wa-store-creds` and restored `StoreReady=True` |
| 11 `/scale` & PDB | `replicas=1` scaled `Deployment` to `1` and deleted `PDB/wa`; `replicas=0` scaled to `0` and set `Phase=Suspended`, `FleetAvailable=False/ScaledToZero`, `Ready=False/ScaledToZero`; `replicas=2` scaled back to `2` and recreated `PDB/wa` |
| 12 Inline edit rollout | Inline edit updated `wa-source` (`hello v2`), `status.reconciledRevision.sourceDigest` (`5dcc04b5...` -> `e00225fd...`), pod-template `kworkerd.io/reconciled-revision` (`5dcc04b5...` -> `e00225fd...`), and `Deployment.generation` (`4` -> `5`) |
| 13 Cluster key loss | Deleted `Secret/wa-cluster-key`; reported `ClusterKeyReady=False/ClusterKeyMissing` and `Ready=False/ClusterKeyMissing`; remained absent after `15s` (`> 10s` probe interval) |
| 14 Restart & pod logs | Saved `manager-pod-1.log` (`kworkerd-controller-86667b6df6-h6zb2`, 28 lines), deleted pod, verified `kworkerd-controller-86667b6df6-g8xh9` Running & holding `Lease`, confirmed `wa-cluster-key` still absent after `12s`, saved `manager-pod-2.log` (28 lines). Full scan of both logs: `error_lines=0 forbidden_lines=0 secret_leaks=0` |
| 15 Garbage collection | Deleting `Worker/wa` GC'd `Deployment`, `Service`, `NetworkPolicy`, `wa-source`, `wa-store-creds`, and `PDB`; deleting `ClusterStore/rustfs` completed cleanly |
| 16 Cleanup | `kcelld-block4` deleted, 3 temp image tags removed, temp `podman system service` stopped and `/run/podman/` confirmed empty; `step-16-cleanup.txt` confirms WSL root/user kubeconfig SHA-256s `unchanged` and `git_status_lines=0`. Windows kubeconfig SHA-256 and `avelier-k3s` context were verified `unchanged` by the wrapping PowerShell post-check (not inside `step-16-cleanup.txt`) |

*Note on run-cap rule and credentials:* four invocations ran on plan revision `3e986ff` (Runs 1–3 caught runner script bugs only — `0.0.0.0` kubeconfig IP, missing `credentialsSecretRef.namespace`, and stray `\"` in jsonpath outside `eval`; no cluster/code/manifest change was made). Throwaway local RustFS emulator credentials (`S3_ACCESS`/`S3_SECRET`) were embedded in `run-k3d-4-5.sh` (not production secrets); the HMAC key and cluster key were kept only in `0600` temp files (`.hmac`, `.ck`) deleted in Step 16 and never printed in transcripts or logs.

### Review of the results

**Mistral 5 Flash** reviewed the Run 4 results and transcripts at `f03f24f`: **`confirmed with corrections`** (0 blockers, 0 majors, 3 minors, 1 info). Every number, digest, condition, and claim matched the transcripts verbatim; all four Block 3 close-out open items were backed by concrete evidence; no HMAC key or cluster key leaked. Corrections applied above: Step 16 wording distinguishes `step-16-cleanup.txt` from the wrapping PowerShell post-check; throwaway RustFS emulator credential noted in `run-k3d-4-5.sh`; plan-vs-execution deviation notes added on Steps 3 and 5 (`--no-lb` + `ClusterIP`/`port-forward`); Run 1 transcript overwrite disclosed.

---

## Block 4 close-out

**Review of the block as project manager.** One reviewer (**Gemini 4 Neon**) read the record, roadmap, Working Loop, earlier block records, `docs/api-reference.md`, `docs/architecture.md`, `docs/development.md`, `README.md`, and commits `6f2da55..1b21ac4`. The verdict was **`closed with conditions`**: zero runtime or RBAC bugs; all doc/record inaccuracies found (trailing-slash contradiction on `WORKERD_CLUSTER_BUCKET`, Step 4.3/4.4 plan headings, missing review-fix SHAs and `(this commit)` placeholders, relative mutation transcript paths, D3 "content hash" wording, stale roadmap/development/API-reference/README text, and four stale Go doc comments) are fixed in this closing commit.

**Acceptance.** Roadmap sub-blocks `4.1–4.5`, early `7.1`, risk `R1`, both Block 3 hand-offs (`3.1` revocation and `3.3` rotation leave `Deployment.spec.replicas` unchanged; `s3://` omits `store-creds-revision`; `gs://` and CA annotate independently), and all four Block 2/3 k3d open follow-ups (live `/debug/pprof/`, `kworkerd-hmac-key` `immutable` & 32 bytes, `kubectl auth can-i --subresource=status`, and reading every manager pod log) are met across unit, envtest (`1.25.0`, `1.28.3`, `1.35.0`), RBAC, and k3d Step 4.5 (`3e986ff`, Run 4).

**Commits of the block,** after `9dcf13b`, in order:

| Commit | Subject |
| :--- | :--- |
| `6f2da55` | Plan Step 4.1: cluster key and R1 spike record |
| `689cfef` | Step 4.1 plan revised after three plan reviews |
| `8139e11` | Step 4.1 (1/3): cluster key Secret, ClusterKeyReady, and no-get check |
| `2cb25ba` | Step 4.1 (2/3): envtest, manager requeue, role tests, and docs for cluster key |
| `a1b262c` | Step 4.1: start realControllers in TestManagerClusterKeyRequeueAndNoLeak |
| `175823f` | Step 4.1 (3/3): record implementation, verification, and mutations |
| `5e6b696` | Step 4.1 fixes: address implementation review findings |
| `9219f7c` | Record Step 4.1 implementation review and fixes |
| `6289d9d` | Step 4.1: close focused second review findings |
| `53c797b` | Close Step 4.1 and sync roadmap row 4.3 |
| `0c3539c` | Plan Step 4.2: Deployment, pod template, and inline source ConfigMap |
| `e34c410` | Step 4.2 plan revised after three plan reviews |
| `afa97b0` | Step 4.2 (1/4): Deployment/RuntimeClass RBAC, InvalidResources, and API docs |
| `ff75046` | Step 4.2 (2/4): Deployment builder, source ConfigMap, and controller wiring |
| `617bbd1` | Step 4.2 (3/4): Deployment envtest, manager tests, role test, and docs |
| `044ecf9` | Step 4.2 (4/4): record implementation, verification, and 12 killed mutations |
| `0b6a7a9` | Step 4.2: close Helium and Neon review findings |
| `e716de1` | Plan Step 4.3: Service, NetworkPolicy, and PodDisruptionBudget |
| `f103d5b` | Step 4.3 (1/4): IngressPeer CEL, Service/NetworkPolicy/PDB RBAC, and API docs |
| `1d273f1` | Step 4.3 (2/4): Service, NetworkPolicy, PDB builders, fail-closed wiring, and unit tests |
| `058fe46` | Step 4.3 (3/4): Service/NetworkPolicy/PDB envtest, manager Owns test, role test, and docs |
| `2ad1cd5` | Step 4.3 (4/4): harden Owns test, record reviews and 8 killed mutations, sync roadmap |
| `80981ef` | Step 4.3: close Helium review findings (preserve httpIngressFrom: [] on MarshalJSON) |
| `f95fe38` | Plan Step 4.4: status counts, telemetry wiring, /scale, and rollout tracking |
| `bd14e28` | Step 4.4 (1/4): Pod/ReplicaSet read RBAC and API/architecture docs |
| `a2a93ad` | Step 4.4 (2/4): status counts, telemetry wiring, reconciledRevision, and rollout tracking |
| `c49c35a` | Step 4.4 (3/4): rollout/scale/pod-scoping envtest, manager Pod-watch test, role test, and docs |
| `0a8c28d` | Step 4.4 (4/4): record probes, plan reviews, 8 killed mutations, sync roadmap |
| `bca34eb` | Step 4.4: close review fixes (scoped ReplicaSet cache and test hardening) |
| `34e59f5` | Plan Step 4.5: k3d verification run for Block 4 |
| `3e986ff` | Step 4.5: revise k3d test plan after Mistral 5 Flash review (34e59f5) |
| `f03f24f` | Step 4.5: record k3d verification results (run 4 green at 3e986ff) |
| `1b21ac4` | Step 4.5: apply Mistral 5 Flash results-review corrections (f03f24f) |
| `ad7d3a4` | Close Block 4: apply PM review conditions, sync docs, adopt Block 5 tweaks |

**Open follow-ups:**

| Item | Found in | Owner |
| :--- | :--- | :--- |
| Bundle staging (`cmd/stager`) and real `workerd` serving HTTP `:80` (Block 4 stager stub exits `0`, so `workerd` exits `1` on missing `/app/wrangler.json`) | R1 / Step 4.5 | `5.1` (and `8.1` e2e) |
| R1 `secrets_store_secrets` env-var mismatch (`workerd serve --help` says `<NAME>` vs docs `WORKERD_SECRET_<NAME>`) | R1 spike | `6.2` |
| `otlpHeadersSecretRef` missing-Secret `ReferenceNotFound` check (currently surfaces `CreateContainerConfigError` in pod status) and `stagerImage` visibility in `status.reconciledRevision` | Step 4.4 | `6.3` (and `6` decision on `stagerImage`) |
| `NetworkPolicy` enforcement, `:7000` negative tests, kubelet `:7000/ready` probe reachability, manager API-server `NetworkPolicy` traffic, and `OwnerReferencesPermissionEnforcement` on an enforcing cluster | Blocks 2–4, Step 4.5 | `8.1` (and user if an enforcing cluster is available earlier) |
| Live kubelet `ImagePullBackOff` on a `Worker` pod, 20s silent-store latency bound, and `gs://`/custom CA/OTEL on live `workerd` | R1 / Steps 3.4, 4.5 | `8.2` (real GCS needs a cloud account) |
| 1.25.0 CEL concurrent-create flake (D11), remote CI setup, and `go test -race` (no C compiler on host) | Blocks 1–4 | the user |
| `status.lastProbedAt` remains unwritten in `v1alpha1` | Step 3.2 | none (decision recorded in Step 3.2) |
| *Added by the entry audit of Block 5:* one rollout of every `Worker` after the loss of `kworkerd-hmac-key` (the mechanism exists since 4.4: the key is read once per election and feeds `kworkerd.io/reconciled-revision`) has no test, and its runbook is not written; the item of Block 2 dropped out of the close-outs of Blocks 3 and 4 | Block 2, Step 2.1 | `6.3` (test), `9.3` (runbook) |
| *Added by the entry audit of Block 5:* the `make` targets and the `+x` mode of `hack/*.sh` on Linux (Block 1); the images were built on Linux by `podman build -f Containerfile` in Step 4.5, which closes that part | Block 1, Step 1.1 | the user (with the remote CI) |
| *Added by the entry audit of Block 5:* decision D11 itself (1.25 or 1.28 as the minimum), open since Block 1; the 1.25.0 CEL flake above depends on it | Block 1, Step 1.4 | the user, before the CI matrix of Block 8 |

**Historical process notes (git history left untouched):** review-fix commits `0b6a7a9` and `80981ef` omitted `Reviewed commit: <sha>`; `2ad1cd5` edited `internal/manager/network_test.go` while running only `TestManagerNetworkOwnsSelfHealing` (the full matrix passed in `80981ef`); Step 4.5 took four whole-cluster invocations on `3e986ff` (cap is two) and Run 1's transcripts in `scratch\k3d-4-5\` were overwritten by Run 2 (disclosed in `1b21ac4`).

**Process corrections adopted for Block 5** (recorded in `docs/walkthrough/README.md` and `docs/development.md`): pre-plan k3d probes must run `kubectl get nodes` through the generated kubeconfig; Step 1 gates validate embedded YAML and prefer `python3`/`jq` over nested shell-escaped `jsonpath` quotes; transcript dirs are numbered per run so failed runs are never overwritten, and script-bug reruns isolate-probe the changed step first; walkthrough edits include the parent `## Step X.Y` heading and never retitle `### Plan` as revised unless its body changed; review-fix commits name `Reviewed commit: <sha>` and closing records expand all transcript paths and replace `(this commit)` placeholders with SHAs; native Windows Go mutation scripts convert temp paths with `cygpath -w` and avoid naming bash variables `TMP`; and `docs/development.md` documents the Kubernetes `1.25.0` `Deployment` annotation `Generation` bump.
