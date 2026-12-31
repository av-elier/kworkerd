# Block 14 — Built-in HTTP Routing & Ephemeral Stateful Previews (`v0.5.0`)

> **Status:** Plan v2 (revised after 3-reviewer gate on `438d730`; awaiting focused 2nd plan review on `gemini-4-neon` before any code changes). Branched from `v0.4.0` (`86b63b3`) on `feat/routes-and-ephemeral-previews`.
>
> **Coordination with parallel `v0.5.0` branch (`feat/kworkerd-cli-dev-loop`, also based on `86b63b3`):**
> - **Block numbering (collision-free):** Block **`14A`** = Built-in HTTP Routing & Ephemeral Stateful Previews (this branch, `docs/walkthrough/block-14-routes-and-previews.md`); Block **`14B`** = `wrangler`-style Dev-Loop CLI (parallel branch); Block **`15`** = `v1beta1` API stabilization & `v1.0.0` GA (shifted from former Block 14 at close-out).
> - **`ContractVersion` stays `6`** (zero stager protocol change).
> - **Shared-file discipline:** `docs/roadmap.md`, `README.md`, `CHANGELOG.md`, `docs/site/`, `docs/api-reference.md`, `docs/install.md`, `docs/development.md`, `docs/walkthrough/README.md`, and `charts/kworkerd/Chart.yaml` version bump (`0.4.0 -> 0.5.0`) are updated in the **final close-out/doc-sync commit (Batch 5)** — except `docs/api-reference.md §7`, which updates atomically with `internal/controller/conditions.go` in Batch 2 so `TestVocabularyMatchesTheAPIReference` stays green on every commit.
> - **Cross-branch `Worker.status.url` contract (for CLI `deploy`):**
>   - Format: canonical `<scheme>://<hostnames[0]>` (when `pathPrefix == "/"`) or `<scheme>://<hostnames[0]><pathPrefix>` (no trailing `/`).
>   - Written on `HTTPRoute` SSA apply success, **even while `RouteReady=Unknown`** (Gateway controller still attaching). Presence of `status.url` alone does **not** mean traffic is routable yet — **CLI/CI must wait for `Ready=True` (or `RouteReady=True` + `FleetAvailable=True`)** to confirm Gateway acceptance and serving pods.
>   - Cleared (`nil`) when `spec.route` is removed (`nil`).
>   - Retained at the last-applied canonical URL if `spec.route` remains set while a later reconcile hits a transient/validation failure (`RouteReady=False`), so operators can still inspect the previously assigned route URL alongside the failure condition.
> - **Protected files:** `.github/workflows/release.yml` is **not** modified without explicit user approval (required release follow-ups are documented in the close-out). Never commit `t3-thread://` links or local home paths.

## Pre-Plan Live Probes

All probes ran outside the worktree under `scratch/probes/` (kept in the session artifact directory; no personal home paths committed).

1. **Gateway API `v1.7.1` `standard-install.yaml` & `envtest` compatibility** (`probe-transcript.txt`, `gateway-crd-summary.txt`, SHA-256 `cf9ea2a1d53aec68bacc6cc47985cdd8143b6fb217ef6e6944693555acb67f54`, `1,188,103` bytes):
   - Contains 10 CRDs (`backendtlspolicies`, `gatewayclasses`, `gateways`, `grpcroutes`, `httproutes`, `listenersets`, `referencegrants`, `tcproutes`, `tlsroutes`, `udproutes`) plus `ValidatingAdmissionPolicy`/`Binding` `safe-upgrades.gateway.networking.k8s.io` (`admissionregistration.k8s.io/v1`, K8s `1.30+` only).
   - Extracting the 4 core CRDs (`gatewayclasses`, `gateways`, `httproutes`, `referencegrants`) into `gw-core-v1.7.1.yaml`:
     - **`envtest 1.28.3` (`rc_128=0`):** all 4 CRDs created cleanly; `HTTPRoute` served; `unstructured.Unstructured` SSA (`ApplyPatchType`, `FieldOwner("kworkerd")`, `ForceOwnership`) succeeded (`rv=211`); `PartialObjectMetadata` GET with GVK `gateway.networking.k8s.io/v1, Kind=HTTPRoute` succeeded. `ValidatingAdmissionPolicy` `v1` returned `no matches for kind` (expected on `1.28`).
     - **`envtest 1.35.0` (`rc_135=0`):** all 4 CRDs created cleanly; `HTTPRoute` served; `unstructured.Unstructured` SSA succeeded (`rv=220`); `PartialObjectMetadata` GET succeeded; `ValidatingAdmissionPolicy` `v1` with `operations: ["DELETE"]` and `oldObject.spec.lifecycle` expression returned `VAP_DELETE_OK`.
   - **Takeaway:** Zero new Go module dependencies (`sigs.k8s.io/gateway-api` stays out of `go.mod`/`go.sum`).
2. **RESTMapper discovery & CEL compilation probe** (`probe-cel-transcript.txt`):
   - On both **`envtest 1.28.3` (`rc_128=0`)** and **`envtest 1.35.0` (`rc_135=0`)**:
     - Absent Gateway API CRDs return `no matches for kind "HTTPRoute" in version "gateway.networking.k8s.io/v1"`.
     - Mutual exclusion `!(has(self.ttlAfterCreated) && has(self.expiresAt))` rejected `t-both`; `pathPrefix` CEL rejected `/api/../admin` and `/api/` while accepting `/` and `/api/v1`; `hostnames` pattern rejected `*.workers.example.com`.
     - **Note:** Plan v1 accidentally dropped `/` from the `pathPrefix` character class when adding `MinLength=1`; fixed in Plan v2 (`^/[A-Za-z0-9._~:@!$&'()*+,;=/-]*$`) and verified in Batch 1 `test/api/table/worker.yaml` on both `1.28.3` and `1.35.0`.
3. **Environment inventory:** `go1.26.12`, cached `envtest` (`1.28.3`, `1.31.0`, `1.33.0`, `1.35.0`, `1.38.0`), WSL `FedoraLinux-43` with `kind v0.27.0`, `kubectl`, `helm v3.19.0`, and `podman`.

### Open / Carried Items Checked at Entry

From `docs/walkthrough/block-13-fleet-safety.md`:
- `13.2a` `ImageVolume` (`K8s 1.33+`), `13.2b` in-stager cloud-native registry auth (gated on live `R7` + SA isolation), `#3` (live caller-repo `release-oci-bundle.yml` + real `gs://`), `R7` (EKS Pod Identity & GKE WI), `#4`/`v1beta1` (Block 15), `#16`/`#21` multi-release matrix (Block 15), and `14.3` upstream `R9` private egress remain explicitly carried forward with their existing owners.

---

### Plan Review Findings (Reviewed commit: `438d730`)

#### 1. Kubernetes API Design (`mistral-5-0-flash` — Verdict: `sound with changes`)

| # | Severity | Finding | Decision |
| :---: | :--- | :--- | :--- |
| 1 | major | `pathPrefix` regex omitted `/` from character class | **Accepted** — fixed to `^/[A-Za-z0-9._~:@!$&'()*+,;=/-]*$`; Batch 1 probes `/api/v1`, `/api/../admin`, `/api/`, `//`, `/`. |
| 2 | major | `deriveReady` priority order for `RouteReady` unspecified | **Accepted** — order fixed: `StoreReady -> ClusterKeyReady -> InputsReady -> FleetAvailable -> RouteReady -> Unknown/Reconciling` (implemented via `deriveReadyWithRoute`). |
| 3 | major | VAP `apiVersion` strategy (`1.28–1.29` vs `1.30+`) & `vap_envtest_test.go` scope | **Accepted** — keep existing `v1` default / `v1beta1` doc for `1.28–1.29` (matching Block 13.1); `vap_envtest_test.go` runs on `1.35.0` and skips cleanly on `1.28.3`. |
| 4 | minor | Patch-then-delete bypass if `immutable-spec` VAP is not also enabled | **Accepted** — explicitly documented in §6 and `docs/security.md`. |
| 5 | minor | Empty `spec.lifecycle: {}` passes mutual-exclusion CEL | **Accepted** — add `+kubebuilder:validation:MinProperties=1` on `WorkerLifecycle` + table test. |
| 6 | minor | Omitted `parentRefs` with empty `--default-gateway` not stated | **Accepted** — explicitly fails closed with `RouteReady=False/InvalidResources`. |
| 7 | minor | `expiresAt` RFC 3339 offset handling unspecified | **Accepted** — offsets (`+05:00`, `-08:00`, fractional seconds, `z`/`Z`) accepted and normalized to UTC `time.RFC3339` in `status.expiresAt`. |
| 8 | minor | `status.url` retention on later `RouteReady=False` + CLI readiness rule | **Accepted** — retained while `spec.route` is set, cleared when `spec.route == nil`; CLI/CI must wait for `Ready=True` (or `RouteReady=True` + `FleetAvailable=True`). |
| 9 | minor | Multi-label explicit hostnames under `--default-route-domain` vs RFC 6125 wildcard cert | **Accepted** — document clearly that `*.<domain>` covers only single-label generated/explicit names; multi-label explicit hostnames require operator-provided cert coverage. |
| 10 | minor | `sha256[:8]` is collision-resistant (32-bit), not collision-free | **Accepted** — use 12 hex chars (`48` bits; `50 + 1 + 12 = 63` exact RFC 1123 label limit) and reword to "collision-resistant; conflicts fail closed via `RouteHostConflict`". |
| 11 | info | Printcolumn shift & CRD downgrade pruning | **Accepted** — document in `CHANGELOG.md`, `docs/operations.md`, and `docs/migration.md` ("do not downgrade CRD"). |
| 12 | info | `ttlAfterCreated` rejects fractional/`ms`/`d`; `1m..8760h` checked controller-side | **Accepted** — document in `docs/api-reference.md §5`. |
| 13 | info | Cluster-wide `httproutes: list;watch` + unconditional `workers: delete` disclosure | **Accepted** — document in `docs/security.md`. |
| 14 | info | Cross-namespace `parentRefs` permission + `httpIngressFrom: []` reachability | **Accepted** — **correction to reviewer wording:** in Gateway API `v1`, cross-namespace `parentRefs` attachment is governed by `Gateway.spec.listeners[].allowedRoutes` (`NotAllowedByListeners`), **not** `ReferenceGrant` (`ReferenceGrant` applies to cross-namespace `backendRefs`, whereas kworkerd's `backendRef` is always same-namespace `Service/<name>:80`). Documented accurately in `api-reference.md §7` and `homelab.md`. |
| 15 | info | Gateway API `v1.7.1` support matrix vs `1.28–1.35` | **Accepted** — verified empirically in pre-plan probe against `envtest 1.28.3` and `1.35.0`; noted that `v1.7.1` `safe-upgrades` VAP requires `1.30+` and we install only the 4 core CRDs on `<1.30`. |

#### 2. Cloud-Native & Security (`mistral-5-0-nano` — Verdict: `sound with changes`)

| # | Severity | Finding | Decision |
| :---: | :--- | :--- | :--- |
| 1 | major | Route conflict model contradicted Gateway API longest-prefix precedence; multi-`parentRef` overlap unspecified | **Accepted** — match exact `(gatewayKey, listenerOverlap, hostname, pathPrefix)` (different prefixes like `/` and `/api` coexist per Gateway API longest-prefix precedence); tie-break Worker-vs-Worker by oldest `creationTimestamp`, then `namespace/name`; fail whole route (never partial `HTTPRoute`) on conflict. Add envtest for `/` vs `/api` and multi-`parentRef`. |
| 2 | major | Tenant could squat hostname on shared same-ns `Gateway` against pre-existing foreign `HTTPRoute` | **Accepted** — conflict scan reads **all** live `HTTPRoute`s from the leader-only `routeCache` (or `direct.List` fallback if CRDs installed post-startup); any **foreign** `HTTPRoute` sharing the same `(gatewayKey, listenerOverlap, hostname, pathPrefix)` causes fail-closed `RouteHostConflict` unconditionally. Also document requiring `--allowed-route-gateways` / `--default-gateway` in multi-tenant clusters. |
| 3 | minor | Cross-namespace `ReferenceGrant` wording | **Declined in part / corrected** — Gateway API `v1` uses `Gateway.spec.listeners[].allowedRoutes` (not `ReferenceGrant`) for cross-namespace `HTTPRoute -> Gateway` attachment; `backendRef` is always same-namespace `Service/<name>:80`. Documented accurately (`NotAllowedByListeners` → `RouteRejected`). |
| 4 | major | Default `workers: delete` RBAC vs opt-in VAP | **Accepted as explicit documented risk** — **declined enabling VAP by default** because `admissionregistration.k8s.io/v1` requires K8s `1.30+` and breaks `1.28–1.29` default installs; documented honestly in `docs/security.md` alongside existing `workers: patch` risk, and verified SAR grants (`workers: delete` granted; `clusterstores: delete`, `httproutes: update` refused). |
| 5 | minor | `ByObject` is per-GVK on cache, transform must keep `ownerReferences` | **Accepted** — dedicated leader-only `HTTPRouteCache` retains `ObjectMeta` (incl. `ownerReferences`, `creationTimestamp`, `uid`, `rv`), `spec.parentRefs`, `spec.hostnames`, `spec.rules[].matches[].path`, and `status.parents`. `HTTPRoute` lives in Worker namespace with controller `OwnerReference` to Worker. |
| 6 | minor | `RESTMapper` negative caching hides CRDs installed after manager start | **Accepted** — re-probe calls `discovery.NewDiscoveryClientForConfig(cfg).ServerResourcesForGroupVersion("gateway.networking.k8s.io/v1")` directly (throttled 15s TTL), bypassing `RESTMapper` negative caching; add envtest installing CRDs after manager start. |
| 7 | minor | `--allowed-route-domains` apex vs `*.<domain>` cert coverage | **Accepted** — apex match allowed only when explicitly listed in `--allowed-route-domains` (never via `--default-route-domain` fallback, which permits subdomains only); wildcard cert coverage caveat documented. |
| 8 | minor | `RouteIngressBlocked` fires only on `[]`, not scoped `httpIngressFrom` omitting Gateway | **Accepted** — emit `Warning/RouteIngressBlocked` when `httpIngressFrom` is `[]` (definitive block) and emit a softer `Normal`/`Warning` doc note + event message when `httpIngressFrom` is non-empty (cannot reliably know Gateway data-plane pod labels without hardcoding a controller). Document requirement clearly. |
| 9 | minor | Past-`expiresAt` + GitOps auto-sync churn | **Accepted** — explicitly recommend `ttlAfterCreated` for GitOps-managed Workers (or manifest removal on close / auto-sync disabled); document post-expiry `PurgeFailed` backoff behavior. |
| 10 | minor | Fork handling in `preview-worker.yml` | **Accepted** — explicit fork check skips `push`/`deploy`/`cleanup` jobs cleanly on forks, never requests secrets or `pull_request_target`, optionally notes skip without privileged writes. |
| 11 | minor | `secrets.kubeconfig`, sticky comment escaping, concurrency `cancel-in-progress: false` | **Accepted** — `preview-rbac.yaml` grants strictly `workers` (`create;get;list;watch;patch;delete`) in one preview namespace (no secrets/pods/exec); prefer short-lived OIDC tokens; escape untrusted PR titles/refs via env vars + fixed sticky HTML comment marker; set `cancel-in-progress: false` on deploy/cleanup concurrency group. |
| 12–14 | info | `:8787`/`X-Forwarded-Proto`, leader clock/NTP, `unstructured` trade-off + 31-flag Helm parity | **Accepted** — kept prominent in docs and tests. |

#### 3. Work Plan & Release Coordination (`gemini-4-neon` — Verdict: `not sound`)

| # | Severity | Finding | Decision |
| :---: | :--- | :--- | :--- |
| 1 | **blocker** | `freshObject` calls `scheme.New(gvk)` (fails on `unstructured`); `kindOf` defaults non-`Secret` to `"ConfigMap"`; `forget` skips `HTTPRoute` | **Accepted** — update `freshObject` (`ownership.go`) to return empty `&unstructured.Unstructured{}` with `SetGroupVersionKind(gvk)` for `*unstructured.Unstructured`; resolve kind from `gvk.Kind` (falling back to `kindOf`) in `removeByName`/`projectionKey`; evict `HTTPRoute` `r.known` + `r.memo` entries in `forget(worker)`. |
| 2 | **blocker** | `mgr.GetCache()` built before `controller.Register` runs; `RefCache` strips `spec`/`status` | **Accepted** — add dedicated leader-only `HTTPRouteCache` (`internal/controller/route_cache.go`, `NeedLeaderElection() == true`, matching `RefCache` pattern) created inside `controller.Register` only when Gateway API CRDs are discovered via fresh `discovery` client, wired via `WatchesRawSource(source.Kind(...))`. List `internal/manager/manager.go` (`logOptions`) and `internal/controller/deployment.go` (`RuntimeOptions`) explicitly as modified files. |
| 3 | **blocker** | Live `kind` e2e ordering, `Accepted=True` mechanism & CI runtime budget | **Accepted** — `TestE2ERouteFailClosedWithoutCRDs` goes in **`PASS1_RE`** (Gateway CRDs absent). `TestE2ERouteHTTPRouteAndURL` (installs SHA-256-verified `gw-core-v1.7.1.yaml`, patches route flags via `snapshotAndRestoreManager`, restarts manager, uses stub `HTTPRoute/status` patch for `Accepted=True`/`False`/`ResolvedRefs=False` — real Gateway data-plane proxy explicitly out of `kind` CI scope to keep runtime `< 5m` added vs `60m` timeout — cleans up CRDs in `t.Cleanup`) and `TestE2ELifecycleTTLPurge` go in **`PASS2_TESTS`**. Both lists kept byte-identical in `.github/workflows/ci.yml` and `hack/e2e.sh`. |
| 4 | **blocker** | New `kworkerd-controller-lifecycle-delete` VAP breaks `TestHelmParityHA`, `dropSecurityPolicies`, and `vap_envtest_test.go:177` | **Accepted** — update `TestHelmParityHA` (assert 2 VAPs + 2 Bindings under `security.validatingAdmissionPolicy.enabled=true`), add `kworkerd-controller-lifecycle-delete` to `dropSecurityPolicies` in both `internal/controller/vap_envtest_test.go` and `test/e2e/v040_test.go`, and update `vap_envtest_test.go` + `TestE2EValidatingAdmissionPolicy` to verify controller SA `DELETE` denied without `spec.lifecycle` and allowed with `spec.lifecycle`. |
| 5 | major | `PREV_COMMIT` conflict with `TestE2EStoreUIDPinningAndUpgrade` | **Accepted** — keep `PREV_COMMIT=b022f81` (`v0.3.0`, `ContractVersion=6`) untouched so `TestE2EStoreUIDPinningAndUpgrade` stays intact; additive `v0.4.0 -> v0.5.0` schema compatibility is verified via CRD/Helm tests and recorded in close-out. |
| 6 | major | `bind()` early exits / `RolloutGate` holds could skip `status.expiresAt` & `lifecycleRequeue`; invalid lifecycle & `replicas: 0` edge cases unspecified | **Accepted** — centralize `status.expiresAt` + `minNonZero(requeue, lifecycleRequeue)` on every non-error exit of `bind()` (via a wrapper in `Reconcile`/`bind`, including degraded/unbound/held); invalid `spec.lifecycle` writes `InputsReady=False/InvalidResources`, clears `status.expiresAt`, skips child writes, and calls `scaleDownIfSuspended`; `deriveReadyWithRoute` priority defined; `RemoveCondition(..., CondRouteReady)` + `kworkerd_worker_route_ready` deleted when `spec.route == nil`; route stays reconciled at `replicas: 0` (no flap) and untouched during `RolloutGate` hold. |
| 7 | major | Missed touchpoints: `bases.yaml`, `TestTableSensitivity`, `RegisterIndexes`, `role_test.go`, `render-install.sh`, `examples/pr-previews/` in `ci.yml` | **Accepted** — added all 5 explicitly across §3, §4, §6, §7, §9, and Batch table below. |
| 8 | major | Parallel `v0.5.0` coordination: block numbering, `status.url` contract, shared files | **Accepted** — assigned `14A` (Routes & Previews), `14B` (CLI Dev-Loop), `15` (`v1beta1`/GA); locked `status.url` semantics in header; deferred `Chart.yaml` bump and cross-branch docs to Batch 5 close-out. |
| 9 | major | Missing execution batching, acceptance criteria table & full mutation coverage | **Accepted** — added **Execution Batches & Acceptance Criteria** and expanded mutation list + Working Loop rules. |
| 10 | minor | Missing `docs/development.md` & contradiction sweep (`api-reference.md §4`, `security.md`, Honesty Plaque) | **Accepted** — added `docs/development.md` and explicit whole-doc contradiction sweep in Batch 5. |
| 11 | info | Confirmed 25→31 flags, `ContractVersion=6`, `release.yml` untouched, `app.js` 5th tab dynamic | **Noted** — preserved. |

---

### Plan v2

#### 1. Architectural Boundary: Platform Layer vs. PR / CI Layer

- **Platform layer (inside `kworkerd` CRD + controller — 100% PR-agnostic):** zero knowledge of GitHub, PRs, branches, comments, or webhooks; no VCS tokens enter `kworkerd-controller`. Serves PR previews, CI integration tests, ephemeral demos, QA sandboxes, and AI agent sandboxes identically via two orthogonal, strictly additive `v1alpha1` primitives:
  1. `spec.route` → `status.url` (Gateway API `HTTPRoute` + cluster defaults + tenant boundaries).
  2. `spec.lifecycle` → `status.expiresAt` (TTL / absolute expiration + UID/RV-preconditioned background `Delete` honoring `spec.storage.deletionPolicy`).
- **Application / CI layer (outside the operator — `.github/workflows/preview-worker.yml` + `examples/pr-previews/`):** maps VCS events (`pull_request: [opened, synchronize, reopened, closed]`) to those primitives (deterministic RFC 1035 name `<= 50` chars, `FROM scratch` `@sha256:` bundle with zero bucket creds, `replicas: 1`, `deletionPolicy: Purge`, `spec.route: {}`, `spec.lifecycle.expiresAt = now + ttl_hours` safety net, waits for `Ready=True` + `status.url`, posts/updates sticky PR comment, deletes on `closed`).

#### 2. Strictly Additive `v1alpha1` CRD (`api/v1alpha1/worker_types.go`)

When `spec.route == nil && spec.lifecycle == nil`, behavior is **100% identical to `v0.4.0`** (no `HTTPRoute`, no `RouteReady`, no `status.url`/`status.expiresAt`, `RequeueAfter == 0`).

**2.1 `WorkerSpec.Route *WorkerRoute` (`json:"route,omitempty"`):**
- `Hostnames []string` (`MaxItems=16`, each `MaxLength=253`, lowercase `^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+$`, no wildcards `*`; controller validates `validation.IsDNS1123Subdomain` and each label `<= 63` chars). When omitted:
  - If `--default-route-domain` is set: generates `<worker.name>-<sha256(namespace + "\x00" + name)[:12]>.<default-route-domain>` (48-bit hash; `<= 50 + 1 + 12 = 63` chars, exact RFC 1123 label, matches single-level wildcard TLS `*.<default-route-domain>`, collision-resistant; any collision fails closed via `RouteHostConflict`).
  - If `--default-route-domain` is empty: fails closed with `RouteReady=False/InvalidResources`.
- `ParentRefs []RouteParentRef` (`MaxItems=16`, each `{ Name string (DNS-1123 subdomain, required), Namespace *string (DNS-1123 label), SectionName *string (Gateway API SectionName, max 253) }`; `group`/`kind` fixed to `gateway.networking.k8s.io`/`Gateway`). When omitted:
  - If `--default-gateway` is set: uses `--default-gateway` (and optional `--default-gateway-section-name`).
  - If `--default-gateway` is empty: fails closed with `RouteReady=False/InvalidResources`.
- `PathPrefix *string` (`MinLength=1`, `MaxLength=256`, `Pattern=^/[A-Za-z0-9._~:@!$&'()*+,;=/-]*$`, CEL: `self == "/" || (!self.endsWith("/") && !self.matches("(^|/)[.][.]?($|/)") && !self.contains("//"))`; defaults to `"/"`).
- `Scheme *string` (`Enum=http;https`; defaults to `--default-route-scheme`, default `"https"`). Affects `status.url` scheme only.

**2.2 `WorkerSpec.Lifecycle *WorkerLifecycle` (`json:"lifecycle,omitempty"`):**
- `+kubebuilder:validation:MinProperties=1` (rejects empty `{}`).
- CEL rule: `!(has(self.ttlAfterCreated) && has(self.expiresAt))`.
- `TTLAfterCreated *string` (`MaxLength=32`, `Pattern=^([0-9]+(s|m|h))+$`): relative to `metadata.creationTimestamp`. Controller validates `1m <= d <= 8760h` (rejects fractional/`ms`/`d` at admission; out-of-range valid patterns report `InputsReady=False/InvalidResources`). Recommended for GitOps Workers.
- `ExpiresAt *string` (`MaxLength=64`, `Format=date-time`): RFC 3339 timestamp; offsets (`+05:00`, `-08:00`), fractional seconds, and `z`/`Z` accepted and normalized to UTC `time.RFC3339` in `status.expiresAt`. Recommended for CI `pull_request` `synchronize` extensions; document GitOps recreate-loop risk when left in the past.
- Expiry action: background `Delete` (`DeletePropagationBackground`, never foreground) with `Preconditions{UID, ResourceVersion}`, respecting `spec.storage.deletionPolicy` (`Retain`/`Purge`) and `kworkerd.io/skip-purge-on-delete`.

**2.3 `WorkerStatus` & Printcolumns:**
- `URL *string` (`json:"url,omitempty"`, `MaxLength=2048`): exact contract in header.
- `ExpiresAt *string` (`json:"expiresAt,omitempty"`, `Format=date-time`): UTC `time.RFC3339`; cleared when `spec.lifecycle == nil`.
- Printcolumns: `URL` (`type=string, JSONPath=".status.url"`, default priority `0`) and `Expires` (`type=date, JSONPath=".status.expiresAt"`, `priority=1` for `-o wide`).
- `WriteStatus` (`internal/controller/status.go`) writes back `URL` and `ExpiresAt` alongside `StoreName`, `StoreUID`, `BucketPrefix`, `ReconciledRevision`.

#### 3. Manager CLI Flags (`internal/manager/options.go`, `cmd/manager/main.go`, `internal/manager/manager.go`, `internal/controller/deployment.go`)

Six additive flags (`25 -> 31` total; all default empty/`https` for 100% `v0.4.0` parity): `--default-gateway`, `--default-gateway-section-name` (requires `--default-gateway`), `--default-route-domain` (no leading `*.`, no trailing `.`), `--default-route-scheme` (`http|https`, default `https`), `--allowed-route-domains` (CSV max 32; label-boundary match, exact apex allowed only when explicitly listed here), `--allowed-route-gateways` (CSV max 32 of `<ns>/<name>`).
Synced across `options.go`, `manager.go` (`logOptions`), `main.go`, `deployment.go` (`RuntimeOptions`), `charts/kworkerd/` (+ closed `values.schema.json`, `values-ha.yaml`, `values-small-cluster.yaml`), `hack/render-install.sh` (adding these 6 route flags to its curated subset; verified by `test/manifests/install_test.go`), `test/manifests/helm_parity_test.go`, and `docs/api-reference.md §8`.

#### 4. Route Controller, Dedicated Cache & Conflict Guard (`internal/controller/route.go`, `route_cache.go`, `ownership.go`, `indexes.go`, `register.go`, `worker.go`)

1. **`ownership.go` & `worker.go` unstructured support:**
   - `freshObject`: when `probe` is `*unstructured.Unstructured`, return empty `&unstructured.Unstructured{}` with `SetGroupVersionKind(gvk)` (never calling `scheme.New(gvk)`).
   - `projectionKey` / `removeByName` / `kindOf`: derive kind from `gvk.Kind` via `apiutil.GVKForObject` or `GetObjectKind().GroupVersionKind().Kind` (never defaulting unknown objects to `"ConfigMap"`).
   - `forget(worker)`: evict `HTTPRoute/<ns>/<name>` from `r.known` and `r.memo`.
2. **Dedicated leader-only `HTTPRouteCache` (`internal/controller/route_cache.go`):**
   - Mirrors `RefCache` (`NeedLeaderElection() == true`, zero watches on standby).
   - At `controller.Register`, probe `discovery.NewDiscoveryClientForConfig(cfg).ServerResourcesForGroupVersion("gateway.networking.k8s.io/v1")` directly (zero `RESTMapper` negative caching).
   - If `httproutes` exists at startup: construct `cache.New` with a sanitizing `Transform` retaining `ObjectMeta` (incl. `ownerReferences`, `creationTimestamp`, `uid`, `resourceVersion`), `spec.parentRefs`, `spec.hostnames`, `spec.rules[].matches[].path`, and `status.parents`; add via `mgr.Add(routeCache)`; watch via `WatchesRawSource(source.Kind(...))` mapping owned `HTTPRoute`s via `metav1.GetControllerOf` and sibling conflicting `HTTPRoute`s/Workers via `RouteHostIndex`.
   - If absent at startup: do not register `routeCache` (zero crash). Reconcile re-probes via direct `discovery` (15s TTL cache). If CRDs appear later, reconcile applies via `direct` (falling back to `direct.List` for conflicts), logs a one-time notice to restart the manager for event-driven status watches, and requeues on `projectionDelay()`.
3. **Tenant boundaries & exact conflict rules:**
   - **Domain allowlist:** `--allowed-route-domains` set → label-boundary match (exact or `.<domain>`); else `--default-route-domain` set → strict subdomain only (multi-label explicit names note RFC 6125 cert responsibility); else BYO-Gateway allowed.
   - **Parent allowlist:** `--allowed-route-gateways` set → exact `<ns>/<name>` match; else `--default-gateway` (if set) or same-namespace `Gateway`s only. Cross-namespace attachment also requires `Gateway.spec.listeners[].allowedRoutes` (Gateway reports `Accepted=False/NotAllowedByListeners` → `RouteRejected`).
   - **Conflict guard:** exact `(gatewayKey, listenerOverlap, hostname, pathPrefix)` match (different prefixes such as `/` and `/api` coexist per Gateway API longest-prefix precedence). Scans both `Worker`s (`RouteHostIndex` passed `defaultRouteDomain` in `RegisterIndexes`) and live `HTTPRoute`s from `routeCache` (or `direct.List` fallback). Pre-existing **foreign** `HTTPRoute` collision always fails closed (`RouteHostConflict`). Between two `Worker`s, oldest `creationTimestamp` then `namespace/name` wins; loser fails closed with `RouteReady=False/RouteHostConflict` (whole-route fail, never partial `HTTPRoute`).
   - **Steady-state & removal:** `applyFreshMemo` (zero idle PATCHes; `Foreign` fails closed with `RouteReady=False/ForeignObject`). Route stays reconciled at `replicas: 0` (no flap) and untouched during `RolloutGate` holds. When `spec.route == nil`: delete managed `HTTPRoute` via `deleteManaged` (if CRDs present), remember absent in `r.known`, clear `status.url`, `RemoveCondition(..., CondRouteReady)`, delete `kworkerd_worker_route_ready` gauge.
4. **`deriveReadyWithRoute` (`clusterkey.go`):** `StoreReady -> ClusterKeyReady -> InputsReady -> FleetAvailable -> RouteReady -> Unknown/Reconciling` (`RouteReady` evaluated only when `spec.route != nil`).
5. **`NetworkPolicy` & `workerd` caveats:** Never silently widen `httpIngressFrom`. Emit once-per-generation `Warning/RouteIngressBlocked` when `spec.route != nil && httpIngressFrom` is explicit `[]`; document that scoped non-empty lists must include the Gateway data-plane peer and that `workerd` ignores `X-Forwarded-Proto` (plain HTTP `:8787`, Gateway terminates TLS & overwrites `Host`).

#### 5. Lifecycle Evaluation (`internal/controller/lifecycle.go`, `worker.go`)

- Evaluated at the start of `Reconcile` after uncached `direct.Get` (skipped when `DeletionTimestamp != nil`).
- Invalid `spec.lifecycle`: call `scaleDownIfSuspended`, clear `status.expiresAt`, write `InputsReady=False/InvalidResources` (skipping child writes), return `Outcome(nil)`.
- `remaining <= 0`: emit `Normal/WorkerExpired`, call `r.direct.Delete` with `DeletePropagationBackground` + `Preconditions{UID, ResourceVersion}` (concurrent `expiresAt` bump → `409` → `ErrConflict`), increment `kworkerd_worker_expired_total` on `nil` error, return `Outcome(nil)`.
- `remaining > 0`: compute `status.expiresAt` and `lifecycleRequeue = max(time.Second, min(remaining, 24*time.Hour))`. Apply `status.expiresAt` and `minNonZero(requeue, lifecycleRequeue)` centrally in `bind()` / `writeStatusAndEmit` on **every** non-error exit (including degraded, unbound, refused projection, and `RolloutGate` holds), so degraded ephemeral previews always expire on time. When `spec.lifecycle == nil`: clear `status.expiresAt`, return `expiryRequeue = 0`. Document NTP requirement on leader clock.

#### 6. RBAC, VAP, Events & Metrics

- **RBAC (`rbac.go`, `config/rbac/role.yaml`, `charts/kworkerd/templates/rbac.yaml`, `test/manifests/rbac_test.go`, `role_test.go`):**
  - `gateway.networking.k8s.io/httproutes`: `get;list;watch;create;patch;delete` (`update` added to `refused`).
  - `kworkerd.io/workers`: add `delete` (moved from `refusedInBlock2` to `clusterRules`; `clusterstores: delete` remains refused). `TestManagerRunsUnderItsRole` exercises `workers: delete` and `httproutes` CRUD under the generated role.
- **VAP (`config/security/validatingadmissionpolicy.yaml`, `charts/kworkerd/templates/validatingadmissionpolicy.yaml`, optional `config/security/tenant-lifecycle-policy.yaml`):**
  - Add `kworkerd-controller-lifecycle-delete` (`operations: ["DELETE"]` on `workers`, matching controller SA, requiring `has(oldObject.spec.lifecycle) && (has(oldObject.spec.lifecycle.ttlAfterCreated) || has(oldObject.spec.lifecycle.expiresAt))`) under the same opt-in `security.validatingAdmissionPolicy.enabled` toggle (`v1` default for K8s `1.30+`; `v1beta1` documented for `1.28–1.29`; default remains `false` so `1.28–1.29` default installs never break).
  - Honestly document in `docs/security.md`: unconditional `workers: delete` risk, no wall-clock `now()` in CEL, and the patch-then-delete bypass if `kworkerd-controller-immutable-spec` is not also enabled.
  - Update `TestHelmParityHA` (expect 2 VAPs + 2 Bindings), `dropSecurityPolicies` in `vap_envtest_test.go` and `test/e2e/v040_test.go`, and `vap_envtest_test.go` + `TestE2EValidatingAdmissionPolicy` (`DELETE` denied without `spec.lifecycle`, allowed with `spec.lifecycle`).
- **Vocabulary (`conditions.go`, `docs/api-reference.md §7`):** `CondRouteReady = "RouteReady"`; reasons `GatewayAPINotInstalled`, `RouteDomainNotAllowed`, `RouteParentNotAllowed`, `RouteHostConflict`, `RouteRejected`.
- **Events (`events.go`):** `RouteConfigured`, `RouteIngressBlocked`, `GatewayAPINotInstalled`, `WorkerExpired`.
- **Metrics (`metrics.go`, bounded labels — no hostnames/URLs):** `kworkerd_worker_route_ready{namespace, worker}` (deleted in `forgetWorkerMetrics` and when `spec.route == nil`), `kworkerd_worker_expired_total` (counter, no Worker label).

#### 7. Reusable PR-Preview Workflow & Examples

- **`.github/workflows/preview-worker.yml`** (`workflow_call`, `permissions: {}`, SHA-pinned actions, zero bucket creds, zero `pull_request_target`):
  - Fork guard: `github.event.pull_request.head.repo.full_name == github.repository` skips credented jobs (`push-ghcr`, `deploy-preview`, `cleanup-preview`) safely on forks.
  - Concurrency group per PR with `cancel-in-progress: false` for `deploy-preview`/`cleanup-preview` (never interrupt `Purge`).
  - Jobs: `build` (zero creds/secrets, `# === VALIDATION BLOCK START/END ===`, static `inputs.build`, optional `kworkerd-stager check`, SHA-256 artifact manifest) → `push-ghcr` (verifies SHA-256 manifest before login, pushes `@sha256:`) → `deploy-preview` (applies `Worker` with `replicas: 1`, `deletionPolicy: Purge`, `spec.route: {}`, `spec.lifecycle.expiresAt = now + ttl_hours`, bounded wait for `Ready=True` + `status.url`, posts/updates sticky PR comment via env vars with fixed HTML marker and untrusted fields escaped) / `cleanup-preview` (on `closed`: `kubectl delete --wait=true --ignore-not-found` + updates comment).
- **`hack/test-preview-workflow.sh`** (wired into `ci.yml` `verify` alongside `hack/test-release-oci-workflow.sh`): hostile/valid input, fork, and manifest guard tests; `bash -n`; `shellcheck`.
- **`examples/pr-previews/`**: `README.md`, `preview-rbac.yaml` (namespaced `Role`: `workers` `create;get;list;watch;patch;delete` in one namespace only; zero secrets/pods/exec; prefer short-lived OIDC), `worker-preview.yaml`, `pr-preview.yml`. Wire `examples/pr-previews/` into `ci.yml` `trivy fs` and YAML/CRD validation.

#### 8. Execution Batches & Acceptance Criteria

| Batch | Scope | Acceptance Criteria |
| :---: | :--- | :--- |
| **1** | API/CRD (`worker_types.go`, `make generate manifests`), `test/api/table/{bases,worker}.yaml` (incl. `TestTableSensitivity`), 6 manager flags (`options.go`, `manager.go`, `main.go`, `deployment.go`), `cmd/manager/main_test.go`, `internal/manager/options_test.go` | `verify-crds` passes on `1.28.3` & `1.35.0`; `TestTableSensitivity` & `TestTypedRoundTrip` pass; 31 flags validated; `gofmt` clean. |
| **2** | `ownership.go`, `status.go`, `clusterkey.go`, `conditions.go` + `api-reference.md §7`, `events.go`, `metrics.go`, `indexes.go`, `route_cache.go`, `route.go`, `lifecycle.go`, `worker.go`, `register.go`, `rbac.go` + `config/rbac/role.yaml`, `config/security/{validatingadmissionpolicy,tenant-lifecycle-policy}.yaml`, unit/envtest (`route_*`, `lifecycle_*`, `vap_envtest_test.go`, `rbac_test.go`, `role_test.go`) | All unit + envtest suites pass on `1.28.3` & `1.35.0`: `HTTPRoute` SSA/removal/`ForeignObject`, `/` vs `/api` coexistence, foreign+Worker conflict guard, CRD absent→installed-later discovery bypass, `deriveReadyWithRoute` matrix, clock-injected expiry across early exits + UID/RV race + `RequeueAfter == 0` when unset, `VAP DELETE` allow/deny (`1.35.0`), `TestManagerRunsUnderItsRole` green, `TestVocabularyMatchesTheAPIReference` green. |
| **3** | `charts/kworkerd/` (31 flags, closed schema, RBAC, 2 VAPs), `hack/render-install.sh` (+ 6 route flags), `test/manifests/{helm_parity,install}_test.go`, `.github/workflows/preview-worker.yml`, `hack/test-preview-workflow.sh`, `examples/pr-previews/`, `ci.yml` (`verify`, `trivy fs`, `PASS1_RE`/`PASS2_TESTS` byte-exact) | `TestHelmParity` (`HELM_PARITY_REQUIRED=1`, Helm `v3.19.0`) green; `test-preview-workflow.sh` + `test-release-oci-workflow.sh` + `actionlint` + `shellcheck` green; `trivy fs` on `examples/migrations` & `examples/pr-previews` green (note: live GitHub caller execution of `preview-worker.yml` disclosed as untested externally). |
| **4** | Live `kind` + `Calico v3.33.1` e2e (`test/e2e/v050_test.go`, `v040_test.go` VAP update, `test/fixtures/gateway-api/gw-core-v1.7.1.yaml`, `PASS1_RE`/`PASS2_TESTS` synced in `hack/e2e.sh` & `ci.yml`; `PREV_COMMIT` stays `b022f81`), plus mutation testing in copy outside worktree | `PASS1`: `TestE2ERouteFailClosedWithoutCRDs` + updated `TestE2EValidatingAdmissionPolicy` green. `PASS2`: `TestE2ERouteHTTPRouteAndURL` (`status.url`, `kubectl get wk` `URL` column, stub `Accepted=True/False`, conflict/domain/parent rejections, removal cleanup; `< 3m`) + `TestE2ELifecycleTTLPurge` (`ttlAfterCreated: "1m"` + `Purge` empties RustFS + `expiresAt` extension prevents early delete; `< 3m`). Mutations (one at a time, output in `scratch/mutations/`, `BUILD_FAILED` != kill): clock shift expiry, drop UID/RV delete precondition, bypass domain allowlist, bypass parent allowlist, drop `RouteHostConflict`, drop `ForeignObject` check, drop `GatewayAPINotInstalled` guard, drop `status.url`/`RouteReady` removal cleanup, drop `httpIngressFrom: []` warning, weaken `lifecycle-delete` VAP, break `RequeueAfter == 0` when unset, break `preview-worker.yml` fork/manifest guards — all killed; full `1.28.3` + `1.35.0` suite + `coverage >= 75%` + `lint` + `govulncheck` re-run green on exact final tree. |
| **5** | Close-out & shared doc/site sync: `docs/site/{index.html,style.css}` (SPEC-KMD, zero CDN, zero inline `style=""`/scripts, strict CSP, ARIA 5th Quickstart tab `05 PR Preview`, dedicated Ephemeral Stateful Previews + `spec.route` band), `README.md`, `docs/{business-value,architecture,api-reference,install,operations,security,production-readiness,development,homelab,roadmap}.md`, `CHANGELOG.md`, `docs/walkthrough/README.md`, `charts/kworkerd/Chart.yaml` (`0.5.0`?), whole-doc contradiction sweep (`api-reference.md §4` removing built-in routing from Excluded, `security.md` RBAC/VAP, Honesty Plaque), walkthrough lint, Helium `xhigh` impl review, `mistral-5-0-flash` kind results review, Neon PM review | Zero contradictions, zero `t3-thread://` or local home paths, `docs/site/` passes strict CSP/no-inline audit, all reviews closed with `Verified:` blocks and full scratch paths. *(Note: `Chart.yaml` stays `0.4.0` or bumps to `0.5.0` only in close-out coordination with `14B` — record exact choice at Batch 5.)* |
