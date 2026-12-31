# Block 14 — Built-in HTTP Routing & Ephemeral Stateful Previews (`v0.5.0`)

> **Status:** Plan drafted (awaiting 3-reviewer plan gate before any code changes). Branched from `v0.4.0` (`86b63b3`) on `feat/routes-and-ephemeral-previews`.
>
> **Coordination with parallel `v0.5.0` branch:** A separate worktree (`feat/kworkerd-cli-dev-loop`, also based on `86b63b3`) implements a `wrangler`-style Dev-Loop CLI (`kworkerd init/check/deploy/tail`). To ship together as `v0.5.0` with minimal merge conflicts:
> - `ContractVersion` stays **`6`** (no stager protocol change).
> - Shared-file edits (`docs/roadmap.md`, `README.md`, `CHANGELOG.md`, `docs/site/`) happen in the final close-out/doc-sync commit.
> - The cross-branch contract is **`Worker.status.url`** (populated when `spec.route` is configured and its `HTTPRoute` is applied) plus the `URL` printcolumn in `kubectl get wk`.
> - `.github/workflows/release.yml` is **not** modified without explicit user approval (required release follow-ups are documented in the close-out).
> - Note on numbering: `docs/roadmap.md` previously numbered `v1beta1` API stabilization & GA as Block 14; at block sync, GA shifts to Block 15 (`v1.0.0`) so Block 14 tracks `v0.5.0` HTTP routing & ephemeral stateful previews.

## Pre-Plan Live Probes

All probes ran outside the worktree under `scratch/probes/` (full paths kept in the session artifact directory, never committed with personal home paths).

1. **Gateway API `v1.7.1` `standard-install.yaml` download & inventory** (`probe-transcript.txt`, `gateway-crd-summary.txt`, SHA-256 `cf9ea2a1d53aec68bacc6cc47985cdd8143b6fb217ef6e6944693555acb67f54`, `1,188,103` bytes):
   - Contains 10 CRDs (`backendtlspolicies`, `gatewayclasses`, `gateways`, `grpcroutes`, `httproutes`, `listenersets`, `referencegrants`, `tcproutes`, `tlsroutes`, `udproutes`) plus `ValidatingAdmissionPolicy`/`Binding` `safe-upgrades.gateway.networking.k8s.io` (`admissionregistration.k8s.io/v1`, K8s 1.30+ only).
   - Extracting the 4 core CRDs (`gatewayclasses`, `gateways`, `httproutes`, `referencegrants`) into `gw-core-v1.7.1.yaml` and applying them against real `envtest` control planes:
     - **`envtest 1.28.3` (`rc_128=0`):** all 4 CRDs created cleanly; `HTTPRoute` served; `unstructured.Unstructured` Server-Side Apply (`ApplyPatchType`, `FieldOwner("kworkerd")`, `ForceOwnership`) succeeded (`rv=211`); `metav1.PartialObjectMetadata` GET with GVK `gateway.networking.k8s.io/v1, Kind=HTTPRoute` succeeded. `ValidatingAdmissionPolicy` `v1` returned `no matches for kind "ValidatingAdmissionPolicy" in version "admissionregistration.k8s.io/v1"` (expected on 1.28).
     - **`envtest 1.35.0` (`rc_135=0`):** all 4 CRDs created cleanly; `HTTPRoute` served; `unstructured.Unstructured` SSA succeeded (`rv=220`); `PartialObjectMetadata` GET succeeded; `ValidatingAdmissionPolicy` `v1` with `operations: ["DELETE"]` and `oldObject.spec.lifecycle` expression returned `VAP_DELETE_OK`.
   - **Design takeaway:** Zero new Go module dependencies are required (`sigs.k8s.io/gateway-api` does not need to enter `go.mod`/`go.sum`), eliminating `k8s.io/* v0.37.0` dependency drift and `govulncheck` surface expansion.
2. **RESTMapper discovery & CEL rule compilation probe** (`probe-cel-transcript.txt`):
   - On both **`envtest 1.28.3` (`rc_128=0`)** and **`envtest 1.35.0` (`rc_135=0`)**:
     - When Gateway API CRDs are absent, `RESTMapper.RESTMapping({gateway.networking.k8s.io, HTTPRoute}, "v1")` returns `no matches for kind "HTTPRoute" in version "gateway.networking.k8s.io/v1"`.
     - Proposed CEL rules compiled and behaved identically on both versions: mutual exclusion `!(has(self.ttlAfterCreated) && has(self.expiresAt))` rejected `t-both`; `pathPrefix` rejected `/api/../admin` and `/api/` while accepting `/` and `/api/v1`; `hostnames` pattern rejected `*.workers.example.com`.
     - **Refinement caught:** `pathPrefix` must use `MinLength=1`, `MaxLength=256`, and `Pattern: ^/[A-Za-z0-9._~:@!$&'()*+,;=-]*$` (single leading slash, rejecting empty string `""`).
3. **Environment inventory:** Host has `go1.26.12`, `envtest` cached for `1.28.3`/`1.31.0`/`1.33.0`/`1.35.0`/`1.38.0`, and WSL `FedoraLinux-43` with `kind v0.27.0`, `kubectl`, `helm v3.19.0`, and `podman`.

### Open / Carried Items Checked at Entry

From `docs/walkthrough/block-13-fleet-safety.md` Close-Out:
- `13.2a` `ImageVolume` (`K8s 1.33+`), `13.2b` in-stager cloud-native registry auth (gated on live `R7` + SA isolation), `#3` (live caller-repo `release-oci-bundle.yml` + real `gs://`), `R7` (EKS Pod Identity & GKE WI), `#4`/`v1beta1` (Block 15), `#16`/`#21` multi-release matrix (Block 15), `14.3` upstream `R9` private egress — all remain explicitly carried forward with their existing owners; none are silently dropped.

---

### Plan

#### 1. Architectural Boundary: Platform Layer vs. PR / CI Layer

Answering the core design question ("how to separate the platform feature from PR-specific wiring"):

- **Platform layer (inside `kworkerd` CRD + controller — 100% PR-agnostic):**
  Zero knowledge of GitHub, pull requests, branches, comments, or webhooks inside the operator. No VCS tokens or webhook endpoints ever enter `kworkerd-controller`. The exact same primitives serve PR previews, CI integration test environments, ephemeral demos, QA sandboxes, and AI agent sandboxes, across any VCS (GitHub, GitLab, Forgejo, Buildkite, CLI, `kubectl`):
  1. **`spec.route` → `status.url`** (declarative Gateway API `HTTPRoute` + cluster defaults + tenant boundaries).
  2. **`spec.lifecycle` → `status.expiresAt`** (declarative TTL / absolute expiration + safe background `Delete` honoring `spec.storage.deletionPolicy`).
- **Application / CI layer (outside the operator — reusable GitHub Actions workflow + `examples/pr-previews/`):**
  Maps VCS events (`pull_request: [opened, synchronize, reopened, closed]`) to those platform primitives: computes a deterministic RFC 1035 Worker name (`<= 50` chars), builds and pushes a `FROM scratch` OCI bundle (`@sha256:`, zero bucket credentials), applies an ephemeral `Worker` (`replicas: 1`, `deletionPolicy: Purge`, `spec.route: {}`, `spec.lifecycle.expiresAt = now + ttl` as a safety net for missed `closed` events), waits for `status.url`, comments/updates the PR with the live URL, and deletes the `Worker` on `closed` (triggering `Purge`).

This separation keeps the operator small, auditable, VCS-agnostic, and free of external secrets, while giving platform teams clear policy knobs (Gateway, wildcard domain, allowed domains/gateways, VAP max/required lifecycle) and app teams full control over PR naming and comments.

#### 2. Strictly Additive `v1alpha1` CRD Changes (`api/v1alpha1/worker_types.go`)

When neither `spec.route` nor `spec.lifecycle` is set, behavior is **100% identical to `v0.4.0`** (no `HTTPRoute` created, `RouteReady` omitted, `status.url` and `status.expiresAt` omitted, `RequeueAfter == 0`).

**2.1 `WorkerSpec.Route *WorkerRoute` (`json:"route,omitempty"`):**
- `Hostnames []string` (`json:"hostnames,omitempty"`, `MaxItems=16`): explicit FQDNs (`MaxLength=253`, lowercase `^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+$`, no wildcards `*`; controller also checks `validation.IsDNS1123Subdomain` and label length `<= 63`). When omitted and `--default-route-domain` is set, the controller generates a single-label collision-free hostname matching a standard RFC 6125 wildcard TLS certificate `*.<default-route-domain>`:
  `<worker.name>-<sha256(namespace + "\x00" + name)[:8]>.<default-route-domain>`
  (since `len(worker.name) <= 50`, the label is at most `50 + 1 + 8 = 59 <= 63` chars, always valid RFC 1035/1123, deterministic, and collision-free across all namespaces).
  When omitted and `--default-route-domain` is empty, fails closed with `RouteReady=False/InvalidResources`.
- `ParentRefs []RouteParentRef` (`json:"parentRefs,omitempty"`, `MaxItems=16`): each `{ Name string (DNS-1123 subdomain, required), Namespace *string (DNS-1123 label), SectionName *string (Gateway API SectionName, max 253) }`. `group` and `kind` are always fixed to `gateway.networking.k8s.io` / `Gateway`. When omitted, uses `--default-gateway` (and optional `--default-gateway-section-name`).
- `PathPrefix *string` (`json:"pathPrefix,omitempty"`, `MinLength=1`, `MaxLength=256`, `Pattern=^/[A-Za-z0-9._~:@!$&'()*+,;=-]*$`, CEL rejecting dot segments, `//`, and trailing `/` except `"/"`; defaults to `"/"`).
- `Scheme *string` (`json:"scheme,omitempty"`, `Enum=http;https`): overrides `status.url` scheme only (defaults to `--default-route-scheme`, default `"https"`). TLS termination always lives at the Gateway.

**2.2 `WorkerSpec.Lifecycle *WorkerLifecycle` (`json:"lifecycle,omitempty"`):**
- CEL rule on `WorkerLifecycle`: `!(has(self.ttlAfterCreated) && has(self.expiresAt))`, message `"lifecycle.ttlAfterCreated and lifecycle.expiresAt are mutually exclusive"`.
- `TTLAfterCreated *string` (`json:"ttlAfterCreated,omitempty"`, `MaxLength=32`, `Pattern=^([0-9]+(s|m|h))+$`): GitOps-friendly duration relative to `metadata.creationTimestamp`. Controller validates parsed duration is within `1m..8760h` (`1` minute to `365` days); invalid durations report `InputsReady=False/InvalidResources` without deleting.
- `ExpiresAt *string` (`json:"expiresAt,omitempty"`, `MaxLength=64`, `Format=date-time`): absolute RFC 3339 timestamp (ideal for CI extending a preview deadline on PR `synchronize` without changing `creationTimestamp`). Controller parses RFC 3339 UTC; invalid values report `InputsReady=False/InvalidResources` without deleting.
- Expiry action is always `Delete` with `DeletePropagationBackground` (never foreground, respecting `Purge`'s `foregroundDeletion` refusal), uniformly triggering the Worker's `spec.storage.deletionPolicy` (`Retain` or `Purge`) and respecting `kworkerd.io/skip-purge-on-delete`.
- Documented GitOps caveat: `spec.lifecycle` is intended for imperatively/CI-created ephemeral Workers (or GitOps flows that delete the manifest on close). If a GitOps tool keeps applying a manifest with a past `expiresAt`, the Worker will be recreated and immediately deleted in a loop; `ttlAfterCreated` resets cleanly from the new `creationTimestamp`.

**2.3 `WorkerStatus` additions & Printcolumns:**
- `URL *string` (`json:"url,omitempty"`, `MaxLength=2048`): primary canonical URL (`<scheme>://<hostnames[0]><pathPrefix-if-not-root>`), written once the `HTTPRoute` is successfully applied (so CLI/CI gets the URL deterministically while DNS/LB propagates) and cleared when `spec.route` is removed.
- `ExpiresAt *string` (`json:"expiresAt,omitempty"`, `Format=date-time`): resolved UTC RFC 3339 expiration timestamp (from `creationTimestamp + ttlAfterCreated` or `spec.lifecycle.expiresAt`), cleared when `spec.lifecycle` is removed.
- Printcolumns: add `URL` (`type=string, JSONPath=".status.url"`) at default priority (`0`) and `Expires` (`type=date, JSONPath=".status.expiresAt", priority=1` for `-o wide`).

#### 3. Manager CLI Flags (`internal/manager/options.go`, `cmd/manager/main.go`)

Six additive flags (25 → 31 total; all empty/default preserve 100% `v0.4.0` behavior):

| Flag | Default | Validation / Semantics |
| :--- | :--- | :--- |
| `--default-gateway` | `""` | Optional `<namespace>/<name>` default Gateway API `Gateway` (`namespace` DNS-1123 label, `name` DNS-1123 subdomain) |
| `--default-gateway-section-name` | `""` | Optional listener `sectionName` on default Gateway (requires `--default-gateway`) |
| `--default-route-domain` | `""` | Optional base wildcard domain (e.g. `workers.example.com`; lowercase DNS domain, no leading `*.`, no trailing `.`, no port/path) |
| `--default-route-scheme` | `"https"` | `http` or `https` (controls `status.url` scheme only) |
| `--allowed-route-domains` | `""` | Optional CSV (max 32) of allowed domain suffixes for explicit `spec.route.hostnames` (label-boundary match: exact domain or `.<domain>`) |
| `--allowed-route-gateways` | `""` | Optional CSV (max 32) of allowed `<namespace>/<name>` Gateways for explicit `spec.route.parentRefs` |

Helm chart (`charts/kworkerd/`), closed `values.schema.json`, `hack/render-install.sh`, `test/manifests/helm_parity_test.go`, and `docs/api-reference.md §8` are updated in lockstep for all 31 flags.

#### 4. Route Controller Logic & Tenant Security Boundaries (`internal/controller/route.go`)

1. **Zero new Go dependencies:** build `gateway.networking.k8s.io/v1` `HTTPRoute` as `unstructured.Unstructured` with `SetManagedLabels` + controller `OwnerReference` (`ComponentHTTPRoute = "httproute"`, name = `worker.Name`, pointing to `Service/<worker.Name>:80`, `PathPrefix`, `Hostnames`, `ParentRefs`).
2. **Gateway API CRD absence (fail-closed, zero crash):**
   - Probe `RESTMapper.RESTMapping({gateway.networking.k8s.io, HTTPRoute}, "v1")` in `controller.Register` before building watches.
   - If present at startup: watch owned `HTTPRoute`s (with a sanitized `ByObject` transform retaining metadata + `spec.parentRefs`, `spec.hostnames`, and `status.parents`).
   - If absent at startup: skip registering the `HTTPRoute` watch so the manager never fails to start. Reconcilers with `spec.route != nil` re-probe discovery (throttled per-reconciler), emit `Warning/GatewayAPINotInstalled`, set `RouteReady=False/GatewayAPINotInstalled`, and requeue on `projectionDelay()`. If CRDs are installed later while running, reconcile applies via `direct` and logs a one-time notice to restart the manager for event-driven status watches.
   - Workers with `spec.route == nil` are never affected.
3. **Tenant boundaries (defense in depth alongside Gateway `allowedRoutes`):**
   - **Domain allowlist:**
     - If `--allowed-route-domains` is set: every explicit hostname must match an allowed domain at a DNS label boundary (exact or `.<domain>`).
     - Else if `--default-route-domain` is set: every explicit hostname must be a subdomain of `--default-route-domain` (blocks hijacking arbitrary corporate domains on the shared Gateway).
     - Else (BYO-Gateway homelab): explicit hostnames allowed (subject to conflict check and Gateway listener policy).
   - **Gateway `parentRefs` allowlist:**
     - If `--allowed-route-gateways` is set: every explicit `parentRef` (`ns` defaulting to `worker.Namespace`) must be in the list.
     - Else: explicit `parentRefs` may target `--default-gateway` (if set) or same-namespace `Gateway`s only (cross-namespace unapproved `Gateway`s rejected with `RouteParentNotAllowed`).
   - **Cross-namespace hostname/path conflict guard:**
     - Register a `Worker` field index (`RouteHostIndex`) indexing effective explicit hostnames (and check default-generated hostnames too, which already include the namespace+name SHA-256 hash).
     - Wait: for cross-Worker conflicts matching `(gatewayKey, hostname, pathPrefix)` (where `/` conflicts with any path prefix on the same gateway+hostname, or identical `pathPrefix`), determine the canonical owner deterministically by oldest `creationTimestamp`, then `namespace/name`. Losing Workers fail closed with `RouteReady=False/RouteHostConflict` without mutating or fighting over the route.
     - Also enqueue sibling Workers sharing a conflicting hostname when a route-owning Worker is deleted/changed.
4. **Ownership & steady-state QPS:**
   - Reuse `applyFreshMemo` (after verifying `classifyLive` returns `Missing` or `Managed`; `Foreign` fails closed with `RouteReady=False/ForeignObject`, never overwriting an existing unmanaged `HTTPRoute`).
   - When `spec.route == nil`: delete managed `HTTPRoute` via `deleteManaged` (only if Gateway API CRDs are installed) and clear `status.url`. Remember absent name in `r.known` (same pattern as `removeByName`) so steady-state Workers issue `0` `HTTPRoute` DELETEs or GETs when CRDs are absent!
5. **Status & Condition (`CondRouteReady = "RouteReady"`):**
   - Absent when `spec.route == nil` (zero impact on existing `v0.4.0` Workers).
   - When `spec.route != nil`, evaluated after `Service` SSA succeeds and `HTTPRoute` is applied:
     - `False/GatewayAPINotInstalled`, `False/RouteDomainNotAllowed`, `False/RouteParentNotAllowed`, `False/RouteHostConflict`, `False/ForeignObject`, `False/InvalidResources`, or `False/RouteRejected` (if any parent in `HTTPRoute.status.parents` reports `Accepted=False` or `ResolvedRefs=False`).
     - `Unknown/Reconciling` while waiting for Gateway controller to populate `Accepted=True` (and `ResolvedRefs=True`, when present) for every configured `parentRef`.
     - `True` once every `parentRef` reports `Accepted=True` (and `ResolvedRefs != False`).
   - `deriveReady` includes `RouteReady` only when non-nil (so `spec.route == nil` behaves identically to `v0.4.0`).
   - `status.url` is set once the `HTTPRoute` apply succeeds (deterministic URL before LB propagation) and cleared if `spec.route` is removed.
6. **`NetworkPolicy` interaction (`httpIngressFrom`):**
   - Never silently widen `spec.runtime.networkPolicy.httpIngressFrom`.
   - If `httpIngressFrom` is explicitly `[]` (deny-all) and `spec.route` is set, emit a once-per-generation `Warning/RouteIngressBlocked` Event and leave `NetworkPolicy` untouched.
7. **`workerd` `:8787` / `Host` / `X-Forwarded-Proto` caveat:**
   - Document prominently in `api-reference.md`, `architecture.md`, `homelab.md`, and `examples/pr-previews/`: `workerd` serves plain HTTP on `:8787` and ignores `X-Forwarded-Proto`; Gateway must terminate TLS and overwrite `Host`.

#### 5. Lifecycle Controller Logic (`internal/controller/lifecycle.go`)

- Evaluated at the start of `WorkerReconciler.Reconcile` after reading the authoritative uncached `worker` (and skipping when `DeletionTimestamp != nil`).
- Parses `spec.lifecycle`:
  - `ttlAfterCreated`: `worker.CreationTimestamp.Time.Add(d)`. Must satisfy `1m <= d <= 8760h`.
  - `expiresAt`: RFC 3339 timestamp (`time.RFC3339` / `RFC3339Nano`), formatted to UTC `RFC3339` for `status.expiresAt`.
  - Invalid/out-of-range: write `InputsReady=False/InvalidResources` and do **not** delete.
- Computes `remaining = expiresAt.Sub(r.currentTime())`:
  - `remaining <= 0`: emit `Normal/WorkerExpired` Event, call `r.direct.Delete` with `PropagationPolicy: DeletePropagationBackground` and `Preconditions: {UID: worker.UID, ResourceVersion: worker.ResourceVersion}` (so a concurrent `expiresAt` extension produces `409 Conflict` → `ErrConflict` instead of deleting the renewed preview!). Increment `kworkerd_worker_expired_total` on `nil` error. Return `Outcome(nil)`.
  - `remaining > 0`: write `status.expiresAt` in the status write of this reconcile, and schedule `RequeueAfter(max(time.Second, min(remaining, 24*time.Hour)))` (combined via `minNonZero` with any existing shorter requeue). Non-ephemeral Workers (`spec.lifecycle == nil`) return `RequeueAfter == 0` unchanged.
- Note on `WriteStatus` write-back: update `WriteStatus` write-back block in `internal/controller/status.go` to copy back `URL` and `ExpiresAt` alongside `StoreName`, `StoreUID`, `BucketPrefix`, and `ReconciledRevision`.

#### 6. RBAC, VAP, Events & Metrics

- **RBAC (`internal/controller/rbac.go`, `config/rbac/role.yaml`, `charts/kworkerd/templates/rbac.yaml`, `test/manifests/rbac_test.go`):**
  - Grant `gateway.networking.k8s.io/httproutes`: `get;list;watch;create;patch;delete` (`update` stays refused).
  - Add `delete` to `kworkerd.io/workers` (moves from `refusedInBlock2` to `clusterRules` with clear justification and honest risk disclosure in `docs/security.md`).
- **ValidatingAdmissionPolicy (`config/security/validatingadmissionpolicy.yaml`, `charts/kworkerd/templates/validatingadmissionpolicy.yaml`):**
  - Add opt-in `kworkerd-controller-lifecycle-delete` (`operations: ["DELETE"]` on `kworkerd.io/v1alpha1 workers`, matching controller SA): allows `DELETE` **only** when `has(oldObject.spec.lifecycle) && (has(oldObject.spec.lifecycle.ttlAfterCreated) || has(oldObject.spec.lifecycle.expiresAt))`.
  - Document honestly in `docs/security.md` that VAP CEL has no wall-clock `now()`, so it enforces that only `spec.lifecycle`-bearing Workers are deletable by the controller SA (defense in depth, not full compromise resistance).
  - Add a separate optional `config/security/tenant-lifecycle-policy.yaml` template example (documented in `docs/security.md`, not auto-enabled) showing how platform admins can require `spec.lifecycle` in preview namespaces or cap `ttlAfterCreated`.
- **Vocabulary (`internal/controller/conditions.go`, `docs/api-reference.md §7`, `TestVocabularyMatchesTheAPIReference`):**
  - Condition: `RouteReady`.
  - Reasons: `GatewayAPINotInstalled`, `RouteDomainNotAllowed`, `RouteParentNotAllowed`, `RouteHostConflict`, `RouteRejected`.
- **Events (`internal/controller/events.go`):** `RouteConfigured`, `RouteIngressBlocked`, `GatewayAPINotInstalled`, `WorkerExpired`.
- **Metrics (`internal/controller/metrics.go`, bounded labels — never hostnames/URLs):**
  - `kworkerd_worker_route_ready{namespace, worker}` (0/1, deleted in `forgetWorkerMetrics`).
  - `kworkerd_worker_expired_total` (counter, no Worker label — mirrors `kworkerd_purge_total`).

#### 7. Reusable PR-Preview Workflow & Examples

- **`.github/workflows/preview-worker.yml`** (`workflow_call`, `permissions: {}` at top level, SHA-pinned actions, zero bucket credentials, zero `pull_request_target`, fork guard `github.event.pull_request.head.repo.full_name == github.repository`):
  1. `build` (no secrets/creds; validates inputs inside `# === VALIDATION BLOCK START/END ===`, runs trusted static `inputs.build`, optional offline `kworkerd-stager check`, uploads SHA-256-manifested artifact).
  2. `push-ghcr` (verifies SHA-256 manifest before login, pushes immutable `@sha256:` image).
  3. `deploy-preview` (applies preview `Worker` with `replicas: 1`, `deletionPolicy: Purge`, `spec.route: {}`, `spec.lifecycle.expiresAt = now + ttl_hours`, waits for `Ready=True` and `status.url`, posts/updates sticky PR comment). Uses caller `secrets.kubeconfig` strictly scoped to one namespace.
  4. `cleanup-preview` (on PR `closed`: deletes preview `Worker` with `--wait=true --ignore-not-found` so `Purge` completes, posts closed comment).
- **`hack/test-preview-workflow.sh`** (wired into `ci.yml` `verify` alongside `hack/test-release-oci-workflow.sh`): hostile/valid input & manifest guard tests, `bash -n`, `shellcheck`.
- **`examples/pr-previews/`**: `README.md`, `preview-rbac.yaml`, `worker-preview.yaml`, `pr-preview.yml`.

#### 8. Landing Page (`docs/site/`) & Documentation Sync

- Update `docs/site/index.html` and `docs/site/style.css` (strictly `SPEC-KMD` tokens, zero CDN, zero inline styles/scripts, strict CSP, WCAG 2.1 AA): add an Ephemeral Stateful Previews + `spec.route` → `status.url` showcase section and Quickstart tab (`05 PR Preview`) illustrating the 2-layer split (Platform vs PR/CI).
- Sync `README.md`, `docs/business-value.md`, `docs/architecture.md`, `docs/api-reference.md` (§3/§4/§5/§6/§7/§8), `docs/install.md`, `docs/operations.md`, `docs/security.md`, `docs/production-readiness.md`, `docs/roadmap.md`, `CHANGELOG.md`, `docs/homelab.md`, and `docs/walkthrough/README.md`.

#### 9. Testing, Mutation & Live `kind` E2E Plan

1. **API & manifests:** `test/api/table/worker.yaml` cases for every `spec.route` and `spec.lifecycle` field/rule; `hack/verify-crds.sh` on `1.28.3` & `1.35.0`; `test/manifests/{rbac,role,helm_parity,manager}_test.go` (`HELM_PARITY_REQUIRED=1` on Helm `v3.19.0`).
2. **Unit & envtest:** `route_test.go`, `route_envtest_test.go` (using checked-in `test/fixtures/gateway-api/gw-core-v1.7.1.yaml` or minimal `httproutes` CRD fixture — verifying absent CRD fail-closed, create/update/remove, `ForeignObject`, domain/parent allowlists, cross-ns hostname conflict tie-break, `Accepted=True/False`, `RouteIngressBlocked`, `0` idle PATCHes), `lifecycle_test.go`, `lifecycle_envtest_test.go` (clock-injected `ttlAfterCreated`/`expiresAt`, invalid values, concurrent `expiresAt` extension racing `Delete` via UID/RV precondition, background delete → `Purge`, `RequeueAfter == 0` when unset), `vap_envtest_test.go` (`DELETE` policy on `1.35.0`), `cmd/manager/main_test.go` + `internal/manager/options_test.go` (31 flags).
3. **Mutation testing (outside worktree, one at a time):** at least 1 mutation per acceptance criterion (including clock shift for TTL expiry, removing UID/RV precondition on `Delete`, bypassing domain/parent allowlist, removing `RouteHostConflict` check, omitting `GatewayAPINotInstalled` guard, dropping `httpIngressFrom: []` warning).
4. **Live `kind` + `Calico v3.33.1` e2e (`test/e2e/v050_test.go`, `PASS1_RE`/`PASS2_TESTS` byte-identical in `ci.yml` and `hack/e2e.sh`):**
   - `TestE2ERouteFailClosedWithoutCRDs` (before Gateway API CRDs are installed — or in a dedicated step).
   - Install SHA-256-verified Gateway API `v1.7.1` core CRDs; test `TestE2ERouteHTTPRouteAndURL` (creates `HTTPRoute` pointing to `Service/<name>:80`, checks `status.url` + `kubectl get wk` `URL` column + `Accepted=True` transition + `RouteHostConflict` + `RouteDomainNotAllowed` + `RouteParentNotAllowed` + cleanup on route removal).
   - `TestE2ELifecycleTTLPurge` (creates Worker with `ttlAfterCreated: "1m"` and `deletionPolicy: Purge`, verifies automatic deletion, `<name>-purge` `Job`, and RustFS prefix emptied; plus `expiresAt` extension prevents early deletion).
   - Static/security gates: `gofmt`, `hack/lint.sh`, `govulncheck`, `actionlint`, `shellcheck`, `hack/test-release-oci-workflow.sh`, `hack/test-preview-workflow.sh`, `coverage >= 75%`, `envtest 1.28.3` & `1.35.0`.
