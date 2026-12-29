# Security & Trust Model

## 1. Core Security Principles

- **Zero tenant execution in the controller:** `kworkerd` never pulls OCI images, unpacks tarballs, runs `esbuild`, or executes Worker JavaScript/Wasm. Staging happens inside each Worker pod's unprivileged `initContainer` (`cmd/stager`, distroless `nonroot`, zero Kubernetes API access, `automountServiceAccountToken: false`).
- **Zero bucket credentials in CI:** App CI pushes a `FROM scratch` OCI bundle pinned by `@sha256:` digest and commits the pin to Git.
- **Zero Secret values persisted to disk, Git, OCI, or the bucket:** `secretsStoreRefs` wire bare `<NAME>` env vars into `workerd` memory; `secretRefs` merge into RAM-backed `/app` (`emptyDir: { medium: Memory }`).
- **Hardened pod defaults:** `restricted` Pod Security Standard (`runAsNonRoot: true`, `UID/GID/FSGroup 65532`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: ["ALL"]`, `seccompProfile: RuntimeDefault`), `enableServiceLinks: false`, and `automountServiceAccountToken: false` on `workerd`, `stage`, and `Purge` pods.

## 2. `ClusterStore` Trust Boundary & Who May Create Them

**Cluster-admin-only resource:** Anyone permitted to create or modify `ClusterStore` objects controls which bucket/endpoint Workers connect to and which namespaces may bind (`spec.allowedNamespaces`). Treat `ClusterStore` RBAC strictly as platform-admin privilege.

- **Shared `credentialsSecretRef` = one trust domain:** Namespace-jailed prefixes (`<bucket>/<namespace>/<name>/`) prevent accidental collisions and nested `Purge` overlap, **not** a malicious tenant with `Pod`/`Secret` read RBAC sharing a bucket-wide static credential Secret. Use separate `ClusterStore`s per trust domain, or omit `credentialsSecretRef` and use per-namespace **EKS Pod Identity** / **GKE Workload Identity** roles scoped to `<bucket>/<namespace>/*`.
- **Same-bucket `ClusterStore` recreation boundary (`#15`):** During `Purge`, the controller verifies `ClusterStore.spec.bucket` matches `status.bucketPrefix`, preventing deletion against a different bucket name. However, if a cluster admin deletes and recreates a `ClusterStore` with the **same** bucket string pointing at a different endpoint or credentials, `v1alpha1` accepts it as an admin-only trust boundary (`storeUID` pinning is deferred post-`v1alpha1`).
- **Privileged non-tenant namespaces:** `kworkerd-controller` (holds `kworkerd-hmac-key` and leader-election `Lease`) and `kworkerd-system` (default `--credentials-secret-namespace`) must never host untrusted `Worker`s or tenant workloads. `--credentials-secret-namespace` must differ from `--system-namespace`.

## 3. RBAC Posture & Accepted `v1alpha1` Risks

Generated rules live in [`config/rbac/role.yaml`](../config/rbac/role.yaml) (verified by `SubjectAccessReview` in `test/manifests/rbac_test.go`).

- **Namespace-scoped `Role` (`kworkerd-controller`):** Strictly leader election (`leases` `get;update` by name `kworkerd-controller` + `create`, and `events` `create;patch`).
- **Step 9.1 (`#13`) manifest cleanup — NOT a permission reduction:** Removed the redundant `kworkerd-system` `Role`/`RoleBinding` and redundant `kworkerd-controller` `secrets` rules. Effective `ClusterRole` permissions remain unchanged:
  - `secrets` and `configmaps`: cluster-wide `create;delete;get;list;patch;watch` (needed for credential projection in arbitrary Worker namespaces, `secretsStoreRefs` validation, and the leader-only `PartialObjectMetadata` value-stripping `RefCache`).
  - `serviceaccounts`: cluster-wide `get` only (`list`/`watch`/`patch`/`delete` refused).
  - `secrets`: `update` refused everywhere.
  - `workers`: `get;list;watch;patch` (for `PurgeFinalizer`); `workers/finalizers`: `update` (load-bearing for `OwnerReferencesPermissionEnforcement` on controller `OwnerReference`s).
  - `batch/jobs`: `get;list;watch;create` (`update`/`patch`/`delete` refused).
  - `events.k8s.io/events` (Block 12.1): cluster-wide `create;patch` so the `events.k8s.io/v1` `EventRecorder` can emit Events about `Worker`s/`ClusterStore`s in their own namespaces; the core `""/events` rule stays confined to the `kworkerd-controller` `Role` (leader-election compatibility).
  - Zero wildcards, zero RBAC writes, zero pod writes, zero `ReplicaSet` writes, zero `Service` deletes.

### Accepted `v1alpha1` Risks & Hardening Mitigations

1. **Cluster-wide `secrets` `get;list;watch;create;patch;delete`:** Inherent to a single cluster-scoped controller projecting credentials into arbitrary namespaces and watching `secretsStoreRefs` rotations. Controller code explicitly refuses `kworkerd-hmac-key` in `--system-namespace`, each Worker's `<name>-cluster-key`/`<name>-store-creds`, and across all five Secret-ref fields (plus `configMapRefs`) any `kubernetes.io/service-account-token` or `kworkerd`-managed object (`app.kubernetes.io/managed-by: kworkerd` OR `Worker` `ownerReference`, including sibling Workers' objects).
   - *Wire-decode caveat (Block 11.6 / `#12`):* `RefCache` uses leader-only `PartialObjectMetadata` (`NeedLeaderElection() == true`, `ReaderFailOnMissingInformer: true`), so `Secret` `.data` is not transferred over `RefCache` watch streams, and `Client.Cache.DisableFor` keeps `r.client` uncached. `direct.Get` still reads referenced Secrets transiently in controller memory, and `PATCH` responses on `Secret`s carry `.data` on the wire/audit stream. Never place high-privilege `service-account-token` Secrets in `--credentials-secret-namespace`.
2. **`workers: patch` also authorizes `spec` patches (`#14`):** Because the `Worker` CRD exposes only `status` and `scale` subresources, granting `patch` on `workers` for `metadata.finalizers` technically authorizes patching `spec`. Enforce immutability of `spec` for the controller service account with a `ValidatingAdmissionPolicy`:

   - **Kubernetes `1.30+` (`admissionregistration.k8s.io/v1`):**
   ```yaml
   apiVersion: admissionregistration.k8s.io/v1
   kind: ValidatingAdmissionPolicy
   metadata:
     name: kworkerd-controller-no-worker-spec-patch
   spec:
     failurePolicy: Fail
     matchConstraints:
       resourceRules:
         - apiGroups: ["kworkerd.io"]
           apiVersions: ["v1alpha1"]
           operations: ["UPDATE"]
           resources: ["workers"]
     matchConditions:
       - name: is-kworkerd-controller
         expression: "request.userInfo.username == 'system:serviceaccount:kworkerd-controller:kworkerd-controller'"
     validations:
       - expression: "object.spec == oldObject.spec"
         message: "kworkerd-controller may only update Worker metadata (finalizers), never spec"
   ---
   apiVersion: admissionregistration.k8s.io/v1
   kind: ValidatingAdmissionPolicyBinding
   metadata:
     name: kworkerd-controller-no-worker-spec-patch
   spec:
     policyName: kworkerd-controller-no-worker-spec-patch
     validationActions: [Deny]
   ```
   - **Kubernetes `1.28–1.29`:** Use the same manifests with `apiVersion: admissionregistration.k8s.io/v1beta1` (note: `ValidatingAdmissionPolicy` is beta/off-by-default on `1.28–1.29` unless enabled via API server feature gate).
3. **Frozen-`Deployment` boundary (`#9`):** See [operations.md §5](operations.md#5-frozen-deployment-boundary-9--v030-runtime-flags).

## 4. Network Isolation & `runtimeClassName`

- **Worker `:7000` isolation:** `workerd` cluster RPC is HMAC-authenticated (`WORKERD_CLUSTER_KEY`, 32 bytes) but **unencrypted in transit**. Managed `NetworkPolicy/<name>-cluster` restricts `:7000` strictly to pods of the same Worker. For wire confidentiality, use an encrypted CNI (Cilium/Calico WireGuard) or mTLS service mesh.
- **Worker `:8787` ingress:** Open when `spec.runtime.networkPolicy.httpIngressFrom` is omitted; scoped when set; deny-all when `[]`.
- **Worker egress:** Unrestricted by the managed policy (pods reach DNS, object storage, cloud metadata, OTLP, and OCI registries during `stage`). Zero-trust clusters layer an additive default-deny egress policy (verified live in Step 8.4 Run 4 and Step 9.3 Run 2 `TestE2EHTTPIngressFromAndDefaultDenyEgress`).
- **Controller `NetworkPolicy`:** opt-in since `v0.3.0` — [`config/networkpolicy/networkpolicy.yaml`](../config/networkpolicy/networkpolicy.yaml) is kept out of the default `install.yaml` (its API-server egress block is a cluster-specific CIDR, RFC 5737 placeholder in the base) and rendered by `hack/render-install.sh --api-cidr` (dual-stack IPv4/IPv6, 1–4 CIDRs). When applied: `ingress: []`; egress strictly to API server (ports `443`/`6443`), CoreDNS (`53` UDP/TCP), and public TCP `443` (excluding RFC 1918, link-local, and CGNAT `100.64.0.0/10`). Metrics bind to `127.0.0.1:8080` by default.
- **Pod metadata guards (`v0.3.0`, Block 12.4):** `spec.runtime.podAnnotations` (`MaxProperties=64`) and `spec.runtime.podLabels` (`MaxProperties=32`) merge onto the managed workerd pod template **only** — never onto `Deployment`/`Service`/`NetworkPolicy`/`PDB` selectors — and CEL rejects keys under the reserved `kworkerd.io/` prefix (annotations, labels, Service annotations) or `app.kubernetes.io/` prefix (labels), so a tenant cannot spoof operator identity labels or inject operator-keyed annotations; the controller also strips such keys defensively.
- **`runtimeClassName`:** Upstream `workerd` is not a hardened multi-tenant sandbox. Set `spec.runtime.runtimeClassName` (e.g., `gvisor` or `kata`) for untrusted/AI-agent code. (`Purge` `Job`s intentionally omit `runtimeClassName` because they run only the operator's distroless stager binary.)

## 5. Stager Hardening & Supply Chain

- **OCI/ORAS verification (`internal/stager`):** Strict `@sha256:` pinning, verify-before-extract in disk-backed `stage-tmp` (`vr.Verify()`), `originGuardTransport` (strips `Authorization` across origin changes and `A -> B -> A` redirects; explicit HTTPS-only Docker Hub `auth.docker.io:443` and GitLab `gitlab.com:443/jwt/auth` exceptions plus opt-in `--allowed-bearer-realms` with exact origin+wire-path pinning and zero wildcards/query/fragment/`RawPath`), optional operator `--registry-ca-configmap` projected to `<worker>-registry-ca` on `stage` only (never setting `SSL_CERT_FILE`), `zstd` layer decoding routed through `countingStream` (`Lowmem`, `MaxMemory=32MiB`, `MaxWindow=32MiB`), `..data` symlink pinning via `os.OpenRoot` (with `filepath.Clean` on parent dirs), rejects symlinks/hardlinks/devices/FIFOs/sparse/whiteout escapes, caps `MaxAppDirSizeLimit = 1 GiB`, `MaxArchiveEntries = 10000`, `MaxArchiveDepth = 100`, `MaxEnvOverlayTotalBytes = 2 MiB`.
- **Safe projections & `Purge` (`Block 11.3–11.4`):** `<name>-store-creds`, `<name>-store-ca`, and `<name>-registry-ca` are classified via `PartialObjectMetadata` and written with `Create` or UID/RV-preconditioned `JSONPatch` (never adopting or stripping keys from `Foreign` objects; `<name>-registry-ca` is classified and projected before `NetworkPolicy`/`Service`/`PDB`/`Deployment`). `Purge` validates every key in each page against `<bucket>/<ns>/<name>/` before issuing batched S3 `DeleteObjects` (`POST /?delete=`, `Content-MD5`) or bounded concurrent GCS deletes (16 workers).
- **Sanitized errors:** Every `StagerError` carries a fixed constant message; `cmd/stager` never prints Secret values, Secret key names, or raw server bodies.
- **Supply chain:**
  - `Containerfile`: multi-stage native cross-compile (`linux/amd64` + `linux/arm64`) from `golang:1.26.12@sha256:32e41162...` into `gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872...` (`USER 65532:65532`).
  - Workflows (`.github/workflows/{ci,release-oci-bundle,release,pages}.yml`): **42/42** `uses:` pinned to 40-hex commit SHAs, top-level `permissions: {}` on `release.yml`/`pages.yml`, least-privilege `build -> publish` / `build -> deploy` splits, SHA-256 verified tool downloads (`cosign v3.1.7`, `syft v1.58.0`, `kustomize v5.8.3`, `gitleaks v8.24.3`, `trivy v0.69.3`, `kind v0.27.0`, `kubectl v1.32.2`, `yq v4.45.4`).
  - Release provenance: keyless `cosign sign --yes` on image digests, `actions/attest-build-provenance@v3`, per-arch SPDX JSON SBOMs, `cosign sign-blob`/`verify-blob` authenticating `SHA256SUMS.txt` between `build` and `publish`.
  - GitHub Pages landing (`docs/site/`): zero CDN, local assets only, strict meta CSP (`default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'`), symlink/hardlink/dotfile rejection.
