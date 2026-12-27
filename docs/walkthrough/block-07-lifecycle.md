# Block 7 — Lifecycle

This file records Block 7 of [roadmap.md](../roadmap.md) (rows 7.1 to 7.3; Milestone **M4**) under the Working Loop of [README.md](README.md) (including all Block 5, Block 6, and Block 7 process corrections). Branch `block-7` starts from `fe041ca` (Block 6 close-out).

## Entry audit (at `fe041ca`)

Record defect fixed by this audit: the Block 6 close-out commit SHA (`fe041ca`) replaced the placeholder line in [block-06-env-secrets.md](block-06-env-secrets.md).

### Pre-plan probes

- **`<scratch>/probe-7-rustfs-purge.log`** (`rustfs` `4e6d414b92e6`, WSL `FedoraLinux-43`, `NETAVARK_FW=iptables --network=host`, `RUSTFS_ADDRESS=:19011`):
  - `GET /probe-b7?list-type=2&prefix=base/ns/w1/&max-keys=2` paginated cleanly across 3 pages (`trunc=True`, `has_next=True`, then `trunc=False`, `has_next=False`), deleted all 5 keys under `base/ns/w1/` via individual `DELETE` (`200`/`204`), repeat `DELETE` on an already-deleted key returned `204`, and sibling prefixes `base/ns/w10/v1/keep` and `base/ns/w2/v1/keep` stayed untouched (`probe_rustfs_purge=ok`).
- **`<scratch>/probe-7-deleting-owner.log`** (`envtest 1.28.3` and `1.35.0`, isolated temp copy):
  - Both `1.28.3` (`created_job=wp-purge-xx7rd ttl=300`, `PASS 2.05s`) and `1.35.0` (`created_job=wp-purge-z8trx ttl=300`, `PASS 0.02s`) echoed `created_job`, `ttl=300`, `owner_uid`, `deleting_ts`, and `probe7_add_remove_finalizer=ok` (confirming admission of a `batch/v1` `Job` with a controller `OwnerReference` pointing to a deleting `Worker` held by `kworkerd.io/purge-bucket-prefix`, and `PatchFinalizers` add/remove). The log did not echo `WriteStatus (Phase: Purging)`, `backoffLimit: 3`, or `activeDeadlineSeconds: 300`, and admission alone does not prove garbage-collector survival — Step 7.2 / Step 7.4 will verify GC-enabled purge `Job` survival and execution while `PurgeFinalizer` holds a deleting `Worker`.

### Open items carried from Blocks 1 to 6

Every open item from the Block 6 close-out, with its owner:

| Item | Origin | Owner | Touches Block 7 |
| :--- | :--- | :--- | :--- |
| `purge` subcommand reusing `checkContractFlag` (D6) and `purge` contract tests | Block 5 (Step 5.3) | `7.2` | **yes: Step 7.1** |
| Operations runbook for `kworkerd-hmac-key` loss (rollout test closed in Block 6) | Block 2 (Step 2.1) | `9.3` | no |
| `NetworkPolicy` enforcement (k3d flannel is non-enforcing; managed policy is ingress-only), `:7000` negative tests, kubelet `:7000/ready` probe, manager API-server `NetworkPolicy` traffic, `OwnerReferencesPermissionEnforcement`, and kind CI inline happy path | Blocks 2–4, Step 5.5 | `8.1` (or user earlier on enforcing cluster) | no |
| Full kubelet `ImagePullBackOff` backoff, real GitHub Actions `release-oci-bundle.yml` GHCR image, 20s silent-store latency bound, and `gs://`/custom CA/OTEL on live `workerd` | Blocks 3–5 | `8.2` (real GCS needs cloud account) | no |
| Pre-existing CRD `spec.source.oci.reference` uppercase regex (`^[a-zA-Z0-9]`) | Block 5 (Step 5.4, Flash note) | Future API cleanup (`8`/`9`, before `9.4`) | no |
| Remote CI run, `go test -race` (no C compiler on host), and Linux `make` targets + `+x` mode of `hack/*.sh` | Blocks 1–4 | the user (with remote CI) | no |
| `status.lastProbedAt` remains unwritten in `v1alpha1` | Block 3 (Step 3.2) | none (design decision) | no |
| `README.md` `## Demo` still describes placeholder-R2 demo flow (`7fc7a56` synced `demo.sh`/`README.md:119` to `Degraded/CredentialsInvalid`) | Block 5 close-out | `9.3` (with `hack/demo.sh`) | no |
| Windows `podman-machine-default` 2 GiB memory note | Blocks 1–2 | the user (historical; k3d runs in WSL `FedoraLinux-43`) | no |
| Frozen-`Deployment` boundary when a previously valid mounted `configMapRefs`/`secretRefs` object is deleted and recreated as an SA token or kworkerd-managed object | Block 6 (Step 6.3, `7fc7a56`) | `9.3` / `9.4` (documented boundary) | no |
| Absent `optional: true` `configMapRefs`/`secretRefs` with `keys:` (`items:`) not separately probed on live kubelet | Block 6 (Step 6.4) | `8.2` | no |
| Direct `..data/` symlink layout under `/var/run/kworkerd/env-refs/` not inspected via `kubectl exec` on live kubelet | Block 6 (Step 6.4) | `8.2` | no |
| `RefCache` leader-only gating (`NeedLeaderElection`) if multi-replica standby managers are ever introduced | Block 6 (Step 6.3) | `9.4` / post-`v1alpha1` | no |
| Redundant `Role` rules (`kworkerd-controller` `secrets/kworkerd-hmac-key` `get`; `kworkerd-system` `secrets;configmaps` `get;list;watch`) overlapping cluster-wide `ClusterRole` grants | Block 6 (Steps 6.2–6.3) | `9.1` / `9.4` | no |

### Entry decisions (Block 7)

| # | Question | Decision | Rationale |
| :--- | :--- | :--- | :--- |
| 1 | `stagercontract.ContractVersion` when adding `purge` | **Bump `3 -> 4`** (in Step 7.1) | A pre-Block-7 stager checks `args[0] != "stage"` before `checkContractFlag`, so `purge --contract=4` exits `2` (surfacing as `PurgeFailed` in Step 7.2) just like `--contract=3`. The bump is justified by **stage-path skew detection in both directions**: a Block-7 controller invoking `stage --contract=4` on a pre-Block-7 stager exits `20` (`StagerContractMismatch`) immediately at rollout (instead of passing `stage --contract=3` and failing later on `Purge`), and Block-7+ stagers exit `20` on `stage` or `purge` invoked with `--contract=3`/`5`. Same upgrade trade-off accepted in Steps 5.4 and 6.1 (rollout once per `--stager-image` upgrade). |
| 2 | Shared S3/GCS signing & HTTP logic | **Extract pure-stdlib `internal/objstore`** (zero k8s imports) | Moves `BucketTarget`, `GCSTarget`, `signS3`, `encodePath`, `hmacSha256`, `hashHex`, `ServiceAccount`, `ParseServiceAccount`, `TokenCache`, `SignAssertion`, and `ProbeError` out of `internal/controller/storeprobe.go` into `internal/objstore`, keeping `Targets` in `storeprobe.go` (so `internal/objstore` stays pure stdlib), adding a separate sanitized `PurgeError`, paginated `PurgeS3` / `PurgeGCS`, and ambient Workload Identity credential loaders (EKS Pod Identity + GKE metadata server; never IRSA/EC2 IMDS). Both `storeprobe.go` and `cmd/stager` reuse one crypto/signing implementation. |
| 3 | RBAC delta for Step 7.2 (`Purge`) | **`kworkerd.io/workers`: add `patch`; `batch/jobs`: add `create`** (`get;list;watch;create`); **retain `workers/finalizers: update`** | Minimum verbs needed for the current `c.Patch` path: `PatchFinalizers` (`internal/controller/finalizers.go`) patches the main `kworkerd.io/workers` resource, while `workers/finalizers: update` (`config/rbac/role.yaml:97`) remains **load-bearing** under `OwnerReferencesPermissionEnforcement` (`harness.go:86-91`) because `ownership.go:251` sets `blockOwnerDeletion: true` via `SetControllerReference` (Step 7.2 adds an `OwnerReferencesPermissionEnforcement` envtest for purge `Job` creation). Because the CRD exposes only `status` and `scale` subresources, `workers: patch` also authorizes `spec` patches (accepted `v1alpha1` risk, not strict least privilege; admission-policy restriction to `/metadata/finalizers` or a subresource refactor is carried as a hardening follow-up). `Purge` creates one-shot deterministic `Job` `<name>-purge` with **no `TTLSecondsAfterFinished`** (controller `OwnerReference` GC deletes succeeded Jobs immediately after `PurgeFinalizer` is removed; failed Jobs remain intact for log inspection and manual `kubectl delete job` retry — no `batch/jobs` `patch`/`delete` needed; GC survival verified on k3d in Step 7.4). |
| 4 | `PodDisruptionBudget` on `Purge` `Job` | **No `PDB` on ephemeral `Purge` `Job`** (update stale `roadmap.md:81` phrasing at close-out) | A `PDB` on a one-pod batch `Job` either blocks node drains (`minAvailable: 1` / `maxUnavailable: 0`) or does nothing (`maxUnavailable: 1`). |
| 5 | Condition reason when `Purge` fails | **Add `PurgeFailed`** in `conditions.go` and `docs/api-reference.md` §7 (Step 7.2) | When a purge `Job` exhausts `backoffLimit`/`activeDeadlineSeconds`, or the store/credentials are missing/invalid, or `status.storeName != ""` with empty `status.bucketPrefix`, the controller holds `PurgeFinalizer`, keeps `status.phase: Purging`, reports `Ready=False/PurgeFailed`, and avoids endlessly creating new Jobs (operator fixes creds/store, deletes failed Job to retry, or sets `kworkerd.io/skip-purge-on-delete: "true"`). |

### Proposed steps

| Step | Roadmap row | Scope |
| :--- | :--- | :--- |
| 7.1 | `7.2` (part A) | Shared pure-stdlib `internal/objstore` (extracted from `storeprobe.go` + paginated `PurgeS3`/`PurgeGCS` + ambient WI creds), `cmd/stager` `purge` subcommand reusing `checkContractFlag` (D6), `ContractVersion = 4`, unit/Linux/RustFS tests |
| 7.2 | `7.2` (part B) | Controller `PurgeFinalizer` added on every `Worker` before binding/children, `Retain`, `Purge` (scale-to-0, wait pods gone via `direct.List`, `Job` creation, `skip-purge-on-delete: "true"`, empty `bucketPrefix` guard, `PurgeFailed`), RBAC (`workers` `patch`, `batch/jobs` `create`), `Owns(&batchv1.Job{})`, `rbac_test.go`/`role_test.go`, `envtest` (`1.28.3`/`1.35.0`), docs |
| 7.3 | `7.3` (+ `7.1` check) | Dedicated `--workerd-image` upgrade tests (`envtest` `1.28.3`/`1.35.0`: pod template image, `status.reconciledRevision.workerdImage`, `UpdatedAt`, unchanged `cluster-key`/`spec.runtime.replicas`), stop-all upgrade procedure in `docs/architecture.md` §4 |
| 7.4 | M4 k3d | Live k3d verification run (RustFS): `/scale` `2 -> 0 -> 2` (`7.1`), `Retain` keeps bucket objects, `Purge` scales to 0, waits pods gone, runs digest-pinned `stager purge` Job under `restricted` PSS, deletes strictly `<bucket>/<ns>/<w>/` leaving sibling `w10/`/`w2/` intact, releases `ClusterStore`, `skip-purge-on-delete: "true"`, `PurgeFailed` on bad creds, `--workerd-image` upgrade, PSS/logs/`/metrics`/kubeconfig integrity |
| Close-out | — | Neon PM review, sync `roadmap.md` (`7.1`–`7.3`, **M4**), `walkthrough/README.md`, root `README.md`, `block-07-lifecycle.md`, full matrix (`gofmt -l .`, `build`, `lint`, `verify-crds`, `1.28.3`, `1.35.0`) |

---

## Step 7.1 — Shared `internal/objstore`, `cmd/stager purge` subcommand, and `ContractVersion = 4` (roadmap 7.2 part A)

### Plan (revised after `0f83eb0` and `008ea42` reviews)

#### 1. Scope & earlier-block files touched

- **Zero CRD changes (`api/` untouched), zero RBAC changes (`config/rbac/role.yaml` untouched; RBAC lands in Step 7.2 alongside controller code that uses the new verbs).**
- **Earlier-block files touched:**
  - Block 3: `internal/controller/storeprobe.go` (reuses `internal/objstore`; keeps `Targets` taking `*v1alpha1.ClusterStore` and delegating endpoint parsing to `objstore.ParseEndpoint` so userinfo is rejected on probes too; keeps `http.ErrUseLastResponse` in `Targets` and `TokenCache` so existing `307` tests stay intact; keeps type aliases `BucketTarget`, `GCSTarget`, `ProbeError`, `Credentials`, `ProbeResult`, `ServiceAccount`, `TokenCache`, `var errHTTPRefused = objstore.ErrHTTPRefused`, 10-arg `signS3` wrapper, `statusError` wrapper, `ParseServiceAccount`, `SignAssertion`, `ProbeS3`, `ProbeGCS`, and `probeRequestTimeout`/`probeDeadline`; drops the raw `err.Error()` fallback in `probeFailure`), and `internal/controller/storeprobe_test.go:215` (`target.do(...)` -> `target.Do(t.Context(), http.MethodGet, "obj", nil, "ak", "sk", "", nil, nil)` plus endpoint-userinfo probe test).
  - Block 5: `internal/stagercontract/contract.go` (`ContractVersion` `3 -> 4`, updated doc comment, `PurgeSubcommand = "purge"`, purge flag constants, `MaxPurgePageSize`, `DefaultPurgePageSize`, `ValidatePurgePrefix`), `internal/stagercontract/contract_test.go:10` (`ContractVersion != 4`), `cmd/stager/main.go` (dispatch `stage` vs `purge`, reuse `checkContractFlag` with `purgeValueFlags`/`purgeBoolFlags`, update comment), `cmd/stager/main_test.go:36` (remove `"purge"` from bad-subcommand list; check `expected subcommand 'stage' or 'purge'`) and `:54-308` (shift valid `3 -> 4` and mismatch `4 -> 5`), `internal/controller/deployment_test.go:206,384` (literal `--contract=3` -> `--contract=4`). (`rollout_test.go` has no literal `--contract=3`; `deployment.go:694` derives from `ContractVersion`.)
  - **Docs synced in the same commit:** `docs/development.md:156,160` (`ContractVersion = 4`, `--contract=4`, `purge` subcommand + corrected skew wording), `docs/api-reference.md:233` (contract `4` + corrected skew wording), `docs/architecture.md:132` (`ContractVersion = 4`), `README.md:99` (`--contract=4`, `purge` subcommand).
  - **Step 7.2 / Close-out sequencing notes:** `RuntimeOptions` (`internal/controller/deployment.go:94-100`) will need `AllowHTTPBucketEndpoints` in Step 7.2 when building `Purge` Jobs; D8 `README.md` status/demo updates and stale `docs/roadmap.md:81` `PodDisruptionBudget` phrasing land at Close-out.

#### 2. Design

1. **Shared contract (`internal/stagercontract/contract.go`):**
   - Bump `ContractVersion = 4`.
   - Add `PurgeSubcommand = "purge"`.
   - Add purge CLI flag constants:
     - `FlagBucketPrefix = "bucket-prefix"` (required: `s3://...` or `gs://...`, trailing `/`, validated strictly)
     - `FlagWorkerNamespace = "worker-namespace"` (required: valid RFC 1123 DNS label, 1–63 chars)
     - `FlagWorkerName` (reused; required: `ValidWorkerName`)
     - `FlagEndpoint = "endpoint"` (optional: `http://` or `https://` URL, no userinfo/query/fragment; `s3://` only)
     - `FlagRegion = "region"` (optional; defaults to `"us-east-1"` for `s3://`)
     - `FlagCredsFile = "creds-file"` (optional; static `NAME=value` file for `s3://` or JSON key file for `gs://`; when omitted, uses ambient Workload Identity creds)
     - `FlagCAFile = "ca-file"` (optional; PEM CA bundle appended to system roots for `s3://`)
     - `FlagAllowHTTPBucket = "allow-http-bucket-endpoints"` (bool; dev-only plain HTTP for `s3://`, matching manager flag name)
     - `FlagPageSize = "page-size"` (optional int; `DefaultPurgePageSize = 1000`, `MaxPurgePageSize = 1000`, min `1`)
   - Add `ValidatePurgePrefix(bucketPrefix, namespace, workerName string) (scheme, bucket, fullPrefix string, err error)` (pure stdlib, zero percent-decoding, reused by both controller pre-flight in Step 7.2 and `cmd/stager purge`):
     - Rejects empty input, whitespace, control chars, `\`, `?`, `#`, `@`, `:`, `%` (no percent-encoded separators/traversal/userinfo; note the single `:` in the leading `s3://` or `gs://` scheme separator is stripped first), any `..` substring, or `//`.
     - Requires scheme `s3://` or `gs://` and trailing `/`.
     - Validates `bucket` against the CRD regex `^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$` (`api/v1alpha1/clusterstore_types.go:56`).
     - Validates `namespace` against RFC-1123 DNS label `^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$` (1–63 chars) and `workerName` via `ValidWorkerName`.
     - Requires exact **segment-boundary** suffix: `rest == want || strings.HasSuffix(rest, "/"+want)` where `want = namespace + "/" + workerName + "/"` (rejects `s3://mybucket/bad-ns/hello/` and `notns/w1/`!).
     - Validates every optional base-prefix segment before `want` against the CRD segment regex `^[a-zA-Z0-9]([a-zA-Z0-9._-]*[a-zA-Z0-9])?$` (which also rejects `.` segments and single-char punctuation).

2. **Pure-stdlib `internal/objstore` package (zero k8s imports, zero new dependencies):**
   - `internal/objstore/file.go`:
     - `readPinnedRegularFile(path string, maxBytes int64) ([]byte, error)`: splits `(dir, base)` (rejects empty, `.`, or `..` `base`), calls `os.Lstat(dir)` rejecting symlink/non-dir `dir`, opens `baseRoot, err := os.OpenRoot(dir)` (`defer baseRoot.Close()`), checks `baseRoot.Lstat("..data")` — if it is a symlink, pins generation via `dataRoot, err := baseRoot.OpenRoot("..data")` (`defer dataRoot.Close()`, confining kubelet's Secret/ConfigMap/EKS Pod Identity leaf symlinks like `credentials -> ..data/credentials` strictly inside `dir` and rejecting escaping `..data`!) and sets `readRoot = dataRoot`, if `os.ErrNotExist` uses `readRoot = baseRoot`, otherwise fails. Then calls `fi, err := readRoot.Lstat(base)` (rejects direct symlinks when `..data` is absent, symlinks inside `..data`, FIFOs, devices, sockets, dirs), opens `f, err := readRoot.Open(base)` (`defer f.Close()`), immediately checks `st, err := f.Stat()` (`st.Mode().IsRegular() && os.SameFile(fi, st)` — eliminates pre-open leaf `Lstat` TOCTOU swap!), and reads `io.ReadAll(io.LimitReader(f, maxBytes+1))` from the same descriptor (failing explicitly if `int64(len(data)) > maxBytes`). Explicit distinct closes prevent double-closing when `readRoot == baseRoot` and prevent FD/root leaks on every error path (mirroring `internal/stager/inline.go:79-85`). Zero Unix-only syscalls. Reused by `ParseS3CredentialsFile`, `ParseServiceAccountFile`, `LoadCAPool`, and `AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE`.
   - `internal/objstore/errors.go`:
     - `ProbeError` (keeps exact `"the " + e.Step + " of the probe " + e.Status` wording so `storeprobe_test.go` passes unchanged, type-aliased in `storeprobe.go` as `type ProbeError = objstore.ProbeError`).
     - `PurgeError` (separate sanitized error type: fixed step + status, zero raw URLs/keys/tokens/secrets/response bodies/OS paths).
     - `ErrHTTPRefused` (exported sentinel, aliased in `storeprobe.go` as `var errHTTPRefused = objstore.ErrHTTPRefused`).
     - `probeFailure` in `storeprobe.go` removes the raw `err.Error()` fallback — non-`*ProbeError` errors return a fixed sanitized message (`"the probe failed"`).
   - `internal/objstore/s3.go`:
     - `BucketTarget` splits request execution into:
       - `doRaw(ctx, client, method, object, query, accessKey, secretKey, sessionToken, headers, body) (*http.Response, error)` (handles SigV4 signing, `EncodeCanonicalQuery`, `RawPath`, virtual-hosted `"/"` when `object == ""`, path-style `prefix+"/"+t.Bucket` when `object == ""`), returning raw `(*http.Response, error)` without closing/draining `Body`.
       - Exported `(*BucketTarget).Do(ctx, method, object, query, accessKey, secretKey, sessionToken, headers, body) (int, http.Header, error)` for `ProbeS3` (and `storeprobe_test.go:215` with `nil` query): calls `doRaw` with `t.HTTP`, maps transport errors to `*ProbeError`, drains up to 4096 bytes, closes `resp.Body`, and returns `(status, header, nil)`.
     - `EncodeCanonicalQuery(q url.Values) string`: RFC 3986 encoder (`A-Za-z0-9-._~` unescaped, space as `%20`, uppercase `%XX`), sorted by `(encodedKey, encodedValue)`, used for **both** SigV4 CanonicalQueryString **and** wire `req.URL.RawQuery` (`url.Values.Encode()` is never used for SigV4!).
     - `SignS3` (takes `canonicalQuery string`), `encodePath`, `hmacSha256`, `hashHex`, `ParseEndpoint` (`EndpointPath` preserved, `u.User != nil` userinfo rejected, `RawQuery`/`Fragment` rejected, `http` refused unless `allowHTTP`; reused by `storeprobe.go` `Targets`).
     - Virtual-hosted `ListObjectsV2` (`--endpoint` omitted, `object == ""`): builds and signs CanonicalURI `"/"` (never `""`).
     - `DELETE` on keys containing spaces, `+`, `%`, `?`, or `#`: builds URL via `encodePath` with explicit `req.URL.RawPath` so `http.NewRequestWithContext` never corrupts delimiters or re-encodes escapes.
     - Redirect policy: `Targets` (in `storeprobe.go`) and `TokenCache` keep `http.ErrUseLastResponse` and reject `300 <= status < 400` before reading/decoding the body via `statusError` (so `TestProbeS3/"a redirect is not followed"` and `TestTokenCacheRefusesARedirect` keep receiving `answered HTTP 307`). `PurgeS3`, `PurgeGCS`, `LoadAWSPodIdentity`, and `LoadGCPMetadataToken` shallow-clone their client (or build a default client) forcing `CheckRedirect` to return a fixed sanitized redirect error (never following redirects, rejecting 3xx before parsing any body!).
     - `Credentials`, `ParseS3CredentialsFile(path)` (`readPinnedRegularFile(path, 64<<10)`): skips blank/`#` lines, splits with `strings.Cut(line, "=")` (preserving `=` in base64 secrets/tokens!), rejects unknown/duplicate keys (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` only), requires both access key and secret key.
     - `LoadAWSPodIdentity(ctx, client)`:
       - Dedicated `http.Transport` clone with `Proxy: nil` (`HTTP_PROXY`/`HTTPS_PROXY` ignored!), `Timeout: 5s`, `CheckRedirect` returning error.
       - Static env first: if either `AWS_ACCESS_KEY_ID` or `AWS_SECRET_ACCESS_KEY` is set, require both (else fail closed!) and read optional `AWS_SESSION_TOKEN`.
       - Else `AWS_CONTAINER_CREDENTIALS_FULL_URI`: reject userinfo/fragment/non-`http(s)`, validate host is parsed literal IP (`netip.ParseAddr`) in allowlist `{127.0.0.1, ::1, 169.254.170.23, fd00:ec2::23, 169.254.170.2}` (rejects DNS names and EC2 IMDS `169.254.169.254`).
       - Else `AWS_CONTAINER_CREDENTIALS_RELATIVE_URI`: ECS link-local `http://169.254.170.2` (not `.170.23`!), requires single leading `/` (`HasPrefix("/") && !HasPrefix("//")`), rejects `\`, parses final URL `"http://169.254.170.2" + rel`, and **revalidates** `u.User == nil`, `u.Scheme == "http"`, `u.Hostname() == "169.254.170.2"`, `u.Port() == ""`, `u.Fragment == ""` (blocks `@evil.example`, `//evil`, and absolute URI bypasses!).
       - Optional `AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE`: read via `readPinnedRegularFile(path, 64<<10)`, trim trailing `\r\n`, reject empty or embedded `\r\n`, send raw `Authorization: <token>` header (not `Bearer`).
       - Response JSON requires HTTP `200`, capped at `64 KiB + 1` (rejects overflow), non-empty `AccessKeyId`/`SecretAccessKey`.
     - `PurgeS3(ctx, target, creds, fullPrefix, pageSize) (PurgeResult, error)`:
       - `fullPrefix` is the complete path prefix (already includes `target.Base` — must **not** double-prepend `target.Base`).
       - Shallow-clones `target.HTTP` (or builds default client) forcing redirect-refusing `CheckRedirect` and `15s` per-request timeout; calls `doRaw`; checks `resp.StatusCode == http.StatusOK` **before** reading `io.LimitReader(resp.Body, MaxListBodyBytes+1)`; maps all errors to `*PurgeError`.
       - Re-validates `fullPrefix` (non-empty, ends with `/`, `>= 2` non-empty segments, no `.` or `..` **segments**, no `..` substring, no `//` or `\`; dots inside a segment such as `prod.v1/ns/w/` are allowed to match `clusterstore_types.go:56`). Enforces `1 <= pageSize <= 1000`, `MaxPurgePages = 10000`, `MaxEmptyPages = 16`, `MaxContinuationTokenBytes = 4096`, `MaxListBodyBytes = 16<<20` (`16<<20 + 1` overflow check).
       - `LIST` requires HTTP `200` (never treats `404` as empty); separate S3 XML struct (`IsTruncated`, `NextContinuationToken`, `Contents[].Key`); rejects `IsTruncated == true` with empty, oversize, or repeated `NextContinuationToken`; caps consecutive empty pages at `MaxEmptyPages`.
       - **Page-atomic prefix validation:** validates **every** key on the page against `strings.HasPrefix(key, fullPrefix)` **before** issuing any `DELETE` on that page (aborts with sanitized `PurgeError` without deleting any key on the offending page; note explicitly that if a later page fails, earlier valid keys under `fullPrefix` are already deleted while zero out-of-prefix keys are ever deleted).
       - Individual `DELETE` per key using `encodePath`/`URL.RawPath`, accepting `200`, `204`, `404` (idempotent retries).
   - `internal/objstore/gcs.go`:
     - `GCSTarget`, `ServiceAccount`, `ParseServiceAccount`, `ParseServiceAccountFile(path)` (`readPinnedRegularFile(path, 64<<10)`), `TokenCache` (adds `RequestTimeout time.Duration` defaulting `<= 0` to `5 * time.Second` so `&TokenCache{}` in `clusterstore.go:66` is never unbounded; keeps `http.ErrUseLastResponse` and rejects `300 <= status < 400` **before** `io.ReadAll`/JSON decode via `statusError`), `SignAssertion`.
     - `LoadGCPMetadataToken(ctx, client, tokenURL)`: when `tokenURL == ""` defaults to `http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token`; dedicated `http.Transport` clone with `Proxy: nil`, `Timeout: 5s`, `CheckRedirect` returning error; sends `Metadata-Flavor: Google`; requires HTTP `200`, **response header `Metadata-Flavor: Google`**, `64 KiB + 1` overflow check, non-empty `access_token`.
     - `PurgeGCS(ctx, target, fullPrefix, pageSize) (PurgeResult, error)`:
       - Separate GCS JSON struct (`items[].name`, `nextPageToken` — no `IsTruncated` field); same `fullPrefix` rules (ignores `target.Base`, rejects `.`/`..` segments and `..` substring, allows dots inside segments), `1 <= pageSize <= 1000`, `MaxPurgePages`, `MaxEmptyPages`, `MaxContinuationTokenBytes`, `16<<20 + 1` overflow check, shallow-cloned client with redirect-refusing `CheckRedirect` and `15s` timeout, `LIST` requires HTTP `200` checked before reading body.
       - Page-atomic `strings.HasPrefix(name, fullPrefix)` validation before any `DELETE` on that page; `DELETE /storage/v1/b/<bucket>/o/<url.PathEscape(name)>` accepting `200`, `204`, `404`; maps all errors to `*PurgeError`.
   - `internal/objstore/ca.go`:
     - `LoadCAPool(caFile string) (*x509.CertPool, error)`: reads via `readPinnedRegularFile(caFile, 1<<20)`, checks `x509.SystemCertPool()` error (never silently ignores), checks `pool.AppendCertsFromPEM(data)` returns `true` (rejects invalid/empty PEM).

3. **`cmd/stager` `purge` subcommand (`cmd/stager/main.go`, `cmd/stager/purge.go`):**
   - `run(args, stdout, stderr)` dispatches:
     - `stage`: existing path untouched (reusing `checkContractFlag` with `stageValueFlags`/`stageBoolFlags`).
     - `purge`: calls `checkContractFlag(args[1:], purgeValueFlags, purgeBoolFlags)` **before `fs.Parse`** (reusing exact Step 5.3 helper, D6). Uses `onceStringFlag`/`onceInt64Flag`/`onceBoolFlag`, `fs.SetOutput(io.Discard)`, post-`fs.Parse` defense-in-depth `if !skipContract && contract != stagercontract.ContractVersion`, rejects positional args (`fs.NArg() != 0`), rejects `.set && .val == ""` on optional string flags (`--endpoint`, `--region`, `--creds-file`, `--ca-file`), rejects `--endpoint`/`--region`/`--ca-file`/`--allow-http-bucket-endpoints` (checking `.set`, so `=false` is rejected too!) for `gs://`, validates `--page-size` (`1..1000` when set; default `1000`), calls `stagercontract.ValidatePurgePrefix`, loads creds (file or ambient WI) + optional CA pool, runs `objstore.PurgeS3` or `objstore.PurgeGCS` with overall context timeout (`4m30s`, leaving 30s headroom under `activeDeadlineSeconds: 300`), and prints sanitized summary `purged bucket=<bucket> deleted=<N> pages=<P>` (no credentials, no object keys, no raw URLs).
     - Any other/missing subcommand: exits `2` (`kworkerd-stager: expected subcommand 'stage' or 'purge'`).
   - Unexported test-only vars `gcsBaseURL`, `gcsTokenURL`, `gcpMetadataURL` in `cmd/stager/purge.go` (passing `gcpMetadataURL` to `objstore.LoadGCPMetadataToken(ctx, client, gcpMetadataURL)`) let `main_test.go` test GCS happy/error paths against `httptest.Server` with zero SSRF-able flags or env vars.
   - All errors return `*stagercontract.StagerError` with fixed sanitized messages (`ExitUsage = 2`, `ExitContractMismatch = 20`, `ExitFailed = 1`); non-`StagerError` fallback in `purge` returns fixed `"internal purge error"` (never wrapping raw `net/http`/`os` errors). Zero Secret values, tokens, keys, query values, or server response bodies ever reach stdout/stderr.
   - Re-check `cmd/stager` static Linux build size & zero forbidden imports (`go list -deps ./cmd/stager` contains no `k8s.io/`, `sigs.k8s.io/`, `internal/controller`, or `api/v1alpha1`).

#### 3. Tests, mutations & verification plan

- **`internal/objstore/objstore_test.go`:**
  - `EncodeCanonicalQuery` + `SignS3` wire `RawQuery` test (empty, spaces as `%20`, slashes, `+`, `=`, `~`, multiple params sorted by `(encodedKey, encodedValue)`).
  - `PurgeS3`: multi-page pagination (`max-keys=2`, 5 objects + sibling `w10/` + `w2/` untouched), empty prefix (`0` objects), `fullPrefix` not double-prepended with `target.Base`, dotted base segment `prod.v1/ns/w/` accepted, virtual-hosted `ListObjectsV2` (`CanonicalURI == "/"`), `DELETE` keys with spaces/`+`/`%`/`?`/`#`, `404` delete idempotency, `LIST` non-200 (`404`/`500`) fails, `16<<20 + 1` oversize fails, good-before-bad on same page (**0 deletes issued**), later-page good-before-bad (**earlier page deleted, 0 deletes for either key on the offending later page**), `IsTruncated=true` with empty `NextContinuationToken`, oversize/repeated `NextContinuationToken`, empty-page cap, `302` redirect returns sanitized error before body parsing (even with a default `httptest.Server.Client()`), `http://` refused without `allowHTTP`, endpoint userinfo rejected (including in `storeprobe.go` `Targets`), `EndpointPath` preserved, `AWS_SESSION_TOKEN` signed, `ParseS3CredentialsFile` (`=` in base64 value, unknown/duplicate key rejection, half-set env vars rejected).
  - `LoadAWSPodIdentity`: rejects non-allowlisted `FULL_URI` host/DNS/EC2 IMDS `169.254.169.254`/userinfo/fragment, `RELATIVE_URI` uses `169.254.170.2`, rejects `@evil.example`, `//evil`, absolute URI, `\`, sends raw `Authorization: <token>` (not `Bearer`), trims trailing `\r\n` and rejects embedded `\r\n`, ignores `HTTP_PROXY`, rejects `64 KiB + 1` JSON and non-200.
  - `PurgeGCS`: multi-page `nextPageToken` pagination, sibling prefix untouched, `404` delete idempotency, `LIST` non-200, `16<<20 + 1` oversize, good-before-bad same-page (0 deletes), later-page good-before-bad (earlier page deleted, 0 deletes for either key on the offending later page), repeated/oversize `pageToken`, empty-page cap, `302` redirect error, `ParseServiceAccountFile`, `LoadGCPMetadataToken` (`Metadata-Flavor: Google` required on request AND response, non-200, `64 KiB + 1`, `Proxy: nil`, redirect error).
  - `LoadCAPool`: valid PEM, invalid/empty PEM rejected, `SystemCertPool` error handling (via hook), Linux-gated (`runtime.GOOS != "linux"`) `readPinnedRegularFile` tests covering kubelet `..data` + leaf-symlink rotation layout (for creds, SA, CA, and EKS token), escaping `..data`, direct symlink without `..data`, non-regular file (FIFO/dir), and `maxBytes + 1` overflow — run in `golang:1.26` container (`8b1e44c59c8a`, `--network=none`).
  - Canary test asserting keys, tokens, secrets, query values, and response bodies never appear in `ProbeError`, `PurgeError`, or `probeFailure` output (including non-`ProbeError` fallback).
  - Live `objstore.PurgeS3` **and compiled Linux `cmd/stager purge` CLI** end-to-end test against RustFS `4e6d414b92e6` (including idempotent repeat run + sibling prefixes untouched; logged to full scratch path).
- **`internal/stagercontract/contract_test.go`:** `ContractVersion == 4`; `ValidatePurgePrefix` table (valid `s3://` & `gs://` with and without base prefix; rejects empty, missing trailing `/`, `?`/`#`/`@`/`:`/`%`/`%2F`/`\`, `.` segment, `..`, `//`, `bad-ns/hello/`, `notns/w1/`, invalid bucket/namespace/`workerName`, wrong scheme).
- **`cmd/stager/main_test.go`:** `purge` contract tests (missing `--contract` -> `2`, `--contract=3` -> `20`, `--contract=5` -> `20`, duplicate `--contract` -> `2`, `--help` -> `2`, unknown flag + `--contract=3` -> `20`, `purgeValueFlags`/`purgeBoolFlags` cases: `--allow-http-bucket-endpoints --contract=3 -> 20`, `--bucket-prefix x --contract=3 -> 20`, `--bucket-prefix --contract=3 -> 2`, duplicate `--bucket-prefix` -> `2`, empty optional flag `--endpoint=` -> `2`, positional arg -> `2`, `gs://` with `--endpoint` or `--allow-http-bucket-endpoints=false` -> `2`, `--page-size=0`/`1001` -> `2`, invalid prefix -> `2`, happy path S3 & GCS via unexported test URL vars -> `0` with sanitized stdout, canary Secret/key/token/query/body never printed on stdout/stderr, `go list -deps ./cmd/stager` asserts zero forbidden deps).
- **Mutations (isolated temp copy, `cygpath -w`, no bash `TMP` var, gating on `go test -c` / `[build failed]` so compile errors never count as `KILLED`):** `ValidatePurgePrefix` (missing trailing `/`, segment-boundary check `bad-ns/hello/`, `..`, `%`), `EncodeCanonicalQuery` (`%20` vs `+`), `PurgeS3` page-wide out-of-prefix guard, `PurgeS3` `LIST` non-200 refusal, `PurgeS3` repeated continuation token guard, `PurgeS3` redirect error, `LoadAWSPodIdentity` `FULL_URI` allowlist + `RELATIVE_URI` revalidation, `PurgeGCS` page-wide out-of-prefix guard, `probeFailure` raw `err.Error()` fallback, `purge` pre-`fs.Parse` `checkContractFlag`, `ContractVersion == 4`, and Linux `..data`/symlink mutations (`readPinnedRegularFile`).
- **Verification matrix:** `gofmt -l .` empty, `bash ./hack/build.sh`, `bash ./hack/lint.sh`, `ENVTEST_K8S_VERSION=1.28.3 bash ./hack/verify-crds.sh`, `ENVTEST_K8S_VERSION=1.28.3 bash ./hack/test.sh`, `ENVTEST_K8S_VERSION=1.35.0 bash ./hack/test.sh`, plus Linux `golang:1.26` container tests and RustFS live CLI/package run.

#### Review dispositions (`0f83eb0`)

- Step 7.1 API design review (Mistral 5 Flash) (`sound with changes`): **all accepted** — fixed Decision #1 rationale, expanded doc-sync list (`api-reference.md:233`, `architecture.md:132`, `README.md:99`), CRD bucket/base regex in `ValidatePurgePrefix`, exported `(*BucketTarget).Do`, typo `ValidPurgePrefix` -> `ValidatePurgePrefix`, noted `workers/finalizers: update` dead-weight info.
- Step 7.1 work-plan review (Gemini 4 Neon) (`sound with changes`, 6 majors / 3 minors): **all accepted** — segment-boundary `ValidatePurgePrefix`, `readPinnedRegularFile` with `..data` pinning + Linux gating, `169.254.170.2` `RELATIVE_URI` + IP-literal allowlist + `Proxy: nil` + raw `Authorization` + `strings.Cut`, `storeprobe.go`/`storeprobe_test.go` keep/alias/wrapper design + `PurgeError` + `TokenCache.RequestTimeout`, `EncodeCanonicalQuery` + `RawPath` + virtual-hosted `"/"` + `LIST 200` + `16<<20+1` + GCS `nextPageToken`, complete test/doc touch-list, `purge.go` CLI details/test hooks, `probe-7-deleting-owner.log` narrowed, 4 extra mutations + compiled Linux `cmd/stager purge` RustFS test.
- Step 7.1 cloud-native review (Mistral 5 Nano) (`not sound`, 3 High / 7 Medium): **all accepted** (with explicit precision on page-atomic prefix abort: zero out-of-prefix deletes ever; later-page abort leaves earlier valid keys under `fullPrefix` deleted; no unbounded global buffer) — `@`/`:`/`%` rejection, `readPinnedRegularFile` `f.Stat()`/`os.SameFile` + `SystemCertPool`/`AppendCertsFromPEM`, `RELATIVE_URI` final-URL revalidation, half-set AWS env / `64 KiB + 1` / GCP response `Metadata-Flavor`, `MaxPurgePages`/`MaxContinuationTokenBytes`/`16<<20+1`, redirect error before parsing, removed `probeFailure` raw `err.Error()` fallback, GC-survival test deferred to Steps 7.2/7.4, and explicit `workers: patch` scope acknowledgment in Decision #3.

#### Review dispositions (`008ea42` focused 2nd reviews)

- Step 7.1 plan focused 2nd review (Gemini 4 Neon) (`sound with changes`, 0 blockers / 2 new majors / 2 minors; all 9 prior findings resolved): **all accepted** — kept `http.ErrUseLastResponse` + `3xx` reject before body read in `TokenCache`/`Targets` (preserving `307` tests), split `doRaw` vs `BucketTarget.Do` (9 args; `storeprobe_test.go:215` updated; `PurgeS3`/`PurgeGCS` clone client with redirect error + `15s` timeout), `TokenCache.RequestTimeout` defaults `<= 0` to `5s`, `.`/`..` segment wording allowing `prod.v1`, `LoadGCPMetadataToken(ctx, client, tokenURL)`, Decision #1 `PurgeFailed`, `deployment.go:94-100`.
- Step 7.1 plan focused 2nd review (Mistral 5 Nano) (`not sound`, 1 High / 1 Major / 2 Medium / 1 Low): **all accepted** — retained `workers/finalizers: update` as load-bearing for `OwnerReferencesPermissionEnforcement` (`blockOwnerDeletion: true`), `Targets` explicitly delegates endpoint parsing to `objstore.ParseEndpoint` (userinfo test added), `LoadGCPMetadataToken` test seam wired via `tokenURL`, `readPinnedRegularFile` explicit distinct `Close` calls, later-page good-before-bad assertions added for S3 and GCS. (On redirect handling: `Targets`/`TokenCache` keep `http.ErrUseLastResponse` + pre-body `3xx` refusal returning `answered HTTP 307` per existing tests, while `PurgeS3`/`PurgeGCS`/ambient loaders return sanitized redirect errors.)
- Step 7.1 plan delta check (Mistral 5 Nano) (`sound with changes`): **all accepted in implementation** — `BucketTarget.Do`, `TokenCache.Token`, `PurgeS3`, `PurgeGCS`, and ambient loaders check `3xx` before any body read/drain and close every response on all paths.

### Implementation evidence

- **Zero CRD (`api/`) and zero RBAC (`config/`) changes.** `go list -deps ./cmd/stager`: `no_forbidden_deps=ok` (zero `k8s.io/`, `sigs.k8s.io/`, `internal/controller`, `api/v1alpha1`). Static Linux `cmd/stager` binary: `7.0M`.
- **Full matrix (`task-3753`):** `gofmt=ok`, `build=ok`, `lint=ok` (`0 issues.`), `verify_crds=ok` (`1.28.3`), `test_1283=ok` (all 14 packages including `internal/objstore` `0.919s`, `cmd/stager` `1.652s`, `internal/controller` `42.290s`, `internal/manager` `56.792s`), `test_1350=ok` (all 14 packages including `internal/objstore` `0.856s`, `cmd/stager` `1.254s`, `internal/controller` `45.104s`, `internal/manager` `52.695s`).
- **Linux `golang:1.26` (`8b1e44c59c8a`, `--network=none`) + live RustFS (`4e6d414b92e6`):** `<scratch>/verify-7-1-linux-rustfs.log` — `TestReadPinnedRegularFileLinuxSymlinksAndNonRegular` PASS (`0.014s`), `internal/objstore` PASS (`0.417s`), `internal/stagercontract` PASS (`0.004s`), compiled Linux `stager-linux` (`7.0M`) `run1: purged bucket=b7-purge deleted=5 pages=3`, `run2: purged bucket=b7-purge deleted=0 pages=1` (idempotent), `remaining_keys: ['cluster/ns/w10/keep', 'cluster/ns/w2/keep']`, `linux_rustfs_7_1=ok`.
- **Mutations:**
  - `<scratch>/mutations-7-1.log` (`KILLED=14 SURVIVED=1 BUILD_FAILED=0`: `M01`–`M10`, `M12`–`M15` killed; `M11_podid_allow_any_host` survived before tightening the error-message check).
  - `<scratch>/mutations-7-1-m11.log` (`KILLED M11_podid_allow_any_host` after checking `rejected container credentials host`). Total: **15/15 behavioral kills, 0 surviving, 0 build failures**.
  - `<scratch>/mutations-7-1-linux.log` (`SUMMARY KILLED=3 SURVIVED=0 BUILD_FAILED=1`: `L01_skip_pin_data`, `L02_skip_regular_check` [also proved FIFO open blocks without `IsRegular()`], `L04_skip_oversize_check` killed; `L03_skip_samefile_or_stat` was `BUILD_FAILED` due to unused `st` — defense-in-depth TOCTOU check, not counted as killed).
- **Bugs caught during Step 7.1 verification:** `LoadAWSPodIdentity` originally used `os.LookupEnv`, treating explicitly empty `AWS_ACCESS_KEY_ID=""` / `AWS_SECRET_ACCESS_KEY=""` as half-set instead of falling through to Pod Identity (fixed to `ak != "" || sk != ""`). `TestValidatePurgePrefix` lacked `a..b` inside a segment (`M04`), `list 404` used invalid XML (`M08`), `TestEncodeCanonicalQueryAndSignS3` lacked a space in a query key (`M05`), and `TestParseS3CredentialsFileAndAWSPodIdentity` checked only `err != nil` (`M11`). All tightened and re-verified.

#### Implementation review disposition (`46c8086`)

- Step 7.1 implementation review (Gemini Helium) (`sound with changes`, 0 blockers / 0 majors / 3 medium test gaps / 4 lows): **all accepted and closed** — added full `PurgeGCS` guard/boundary table + sibling check + `ParseServiceAccountFile` negatives, well-formed XML oversize (`> MaxListBodyBytes`) + oversize `NextContinuationToken` in `PurgeS3`, `proxyTrapClient` asserting `Proxy: nil` in `LoadAWSPodIdentity` and `LoadGCPMetadataToken`, direct `SignS3` `canonicalQuery` signature-change test, `RELATIVE_URI` `169.254.170.2` happy-path test, `gs://` `--region`/`--ca-file` CLI tests, Linux non-symlink `..data` test, `sanitizePurgeErr` wrapping in `cmd/stager/purge.go`, and fixed double parens in `docs/architecture.md:132`.
- Re-verification:
  - `<scratch>/mutations-7-1-fix.log`: `SUMMARY KILLED=9 SURVIVED=1 BUILD_FAILED=0` (`S1`–`S5`, `S7`–`S10` killed; `S6_PurgeGCS_skip_redirect_check` is equivalent under `httptest.Server` because `purgeHTTPClient.CheckRedirect` already rejects `302` before reading `resp.StatusCode`, and dropping `purgeHTTPClient` is killed by `S10`).
  - `<scratch>/verify-7-1-fix-linux.log`: `TestReadPinnedRegularFileLinuxSymlinksAndNonRegular` PASS (`0.010s`), `internal/objstore` PASS (`0.557s`), `internal/stagercontract` PASS (`0.004s`).
  - Full matrix (`task-3804`): `gofmt=ok`, `build=ok`, `lint=ok` (`0 issues.`), `verify_crds=ok` (`1.28.3`), `test_1283=ok` (14/14 pkgs), `test_1350=ok` (14/14 pkgs).

#### Step 7.1 closing checklist
- **Step 7.1 commits:** `0f83eb0`, `008ea42`, `0c7f9f8`, `46c8086`, `a676a63`.
- **Reviews & docs:** 3 plan reviews (`0f83eb0`: Flash `sound with changes`, Neon `sound with changes`, Nano `not sound`) + 2 focused 2nd reviews (`008ea42`: Neon `sound with changes`, Nano `not sound`) + delta check (`0c7f9f8`: Nano `sound with changes`) + impl review (`46c8086`: Helium `sound with changes`). `docs/api-reference.md` §7 checked: no new condition/reason in Step 7.1 (`ContractVersion = 4` synced in `docs/api-reference.md:233`).
- **Verification & open items:** `gofmt`, `build`, `lint` (`0 issues.`), `verify-crds 1.28.3`, `envtest 1.28.3`/`1.35.0` (14/14 pkgs), Linux `golang:1.26` (`--network=none`), RustFS `4e6d414b92e6` CLI E2E, `15/15` + `9/10` + `3/4` Linux mutations killed (full scratch paths above). No new open items carried from Step 7.1 (`S6` equivalent defense-in-depth and `L03` `SameFile` TOCTOU `BUILD_FAILED` noted above; GC-enabled purge `Job` survival handed to Steps 7.2/7.4).

---

## Step 7.2 — Controller `PurgeFinalizer`, `Retain`/`Purge`, `PurgeFailed`, RBAC, and `Owns(&batchv1.Job{})` (roadmap 7.2 part B)

### Plan (revised after `08e9cd9` reviews)

#### 1. Scope & earlier-block files touched

- **Zero CRD changes (`api/` untouched).**
- **RBAC delta (`internal/controller/rbac.go`, regenerated `config/rbac/role.yaml` via `hack/manifests.sh`, `test/manifests/rbac_test.go`):**
  - `kworkerd.io/workers`: add `patch` (`get;list;watch;patch`; move `{"kworkerd.io", "workers", "patch", "default"}` from `refusedInBlock2` into `clusterRules`). As noted in Entry Decision #3, `workers: patch` also authorizes `spec` patches (accepted `v1alpha1` risk; admission-policy restriction to `/metadata/finalizers` carried as a hardening follow-up).
  - `batch/jobs`: add `create` (`get;list;watch;create`; move `{"batch", "jobs", "create", "default"}` from `refusedInBlock2` into `clusterRules`). Explicitly add `{"batch", "jobs", "update", "default"}`, `{"batch", "jobs", "patch", "default"}`, and `{"batch", "jobs", "delete", "default"}` to `refused` in `test/manifests/rbac_test.go` (no `patch`/`delete`/`update` needed because succeeded Jobs are GC'd via `OwnerReference` and failed Jobs are deleted manually by the operator).
  - Retain `kworkerd.io/workers/finalizers: update` (load-bearing for `OwnerReferencesPermissionEnforcement`, `blockOwnerDeletion: true` on `SetControllerReference`).
  - Update stale comments in `internal/controller/rbac.go:22-35` and `test/manifests/rbac_test.go:41-46` (no longer say no finalizer is set on `Worker`).
  - No `PDB` on ephemeral `Purge` `Job` (Entry Decision #4).
- **Earlier-block files touched:**
  - `internal/controller/conditions.go` (add `ReasonPurgeFailed = "PurgeFailed"` and append to `reasons`).
  - `internal/controller/deployment.go` (add `AllowHTTPBucketEndpoints bool` to `RuntimeOptions` at lines 94–100).
  - `internal/controller/register.go` (add `.Owns(&batchv1.Job{})` in `RegisterWorker`).
  - `internal/manager/manager.go` (wire `&batchv1.Job{}: controller.ManagedJobCacheOptions()` into `Cache.ByObject` so Jobs are never cached cluster-wide!).
  - `internal/controller/worker.go` (read `worker` authoritatively via `r.direct.Get` at `Reconcile` entry; add `PurgeFinalizer` before binding/children in `bind`, ignoring `IsFinalizerForbidden`, re-reading `worker` fresh via `r.direct.Get` when `changed == true` and dispatching to `reconcileDeletion` if `DeletionTimestamp != nil`; preserve `PhasePurging` inside `r.fail()` during active `Purge` deletion; extract projection apply-and-clean helper shared with `purge.go`).
  - New `internal/controller/purge.go` (`ManagedJobCacheOptions`, `sanitizeCachedJob`, `PurgeJobName`, `deletionPolicy`, `reconcileDeletion`, `scaleDeploymentToZero`, `listWorkerPods`, `listManagedPurgeJobs`, `hasManagedChildrenOrPods`, `BuildPurgeJob`).
  - `cmd/manager/main.go:72`, `internal/manager/binding_test.go:127`, `internal/manager/hmackey_rollout_test.go:82`, `test/manifests/role_test.go:75` (wire `AllowHTTPBucketEndpoints`).
  - Existing tests updated for `PurgeFinalizer` and authoritative `r.direct.Get`:
    - `internal/controller/binding_fake_test.go:234-255` (in `TestBindDecidesOnWhatTheAPIServerHolds`: include `worker.DeepCopy()` in `direct`, attach a `SubResourcePatch` interceptor on `cached` delegating status patches to `direct.Status().Patch` — keeping `WriteStatus(ctx, r.client, ...)` intact for `TestControllersWriteOncePerGeneration` — and read back `worker` from `direct.Get` asserting `HasFinalizer(worker, PurgeFinalizer)`).
    - `internal/controller/binding_envtest_test.go` (`528,556,562` reconcile deleting Workers so `PurgeFinalizer` and `InUseFinalizer` release; `discardStore` `:155`).
    - `internal/test/envtest/harness.go:343-350` (`NewNamespace` uses **delete-before-strip**: calls `DeleteCollection` with `Background` propagation first so `DeletionTimestamp` blocks re-adding `PurgeFinalizer`, then lists remaining Workers and sends an unlocked merge patch `{"metadata":{"finalizers":null}}`).
    - Shared `stripAndDeleteWorkers(ctx, client, ns)` helper (same **delete-before-strip** order, always using `context.Background()`, never `t.Context()`) in `discardStore` and standalone-namespace cleanups: `deployment_envtest_test.go:143,584,916,1104`, `network_envtest_test.go:452`, `rollout_envtest_test.go:77`, `projection_envtest_test.go:82`, `storestatus_envtest_test.go:138`, `internal/manager/projection_test.go:61`, and `internal/manager/binding_test.go:244`.
    - `internal/manager/binding_watch_test.go:188` and `test/manifests/role_test.go:309,452,473,494,504` (real controller running, `Retain` default auto-releases).
  - Docs synced in the same commit:
    - `docs/api-reference.md`: §7 add `PurgeFailed` row (`TestVocabularyMatchesTheAPIReference`), distinguish `ClusterStore` `StoreTerminating` vs Worker-path silent `Outcome(nil)` in §7 closing paragraph, note `RuntimeClassName` omitted on purge Jobs, note background-deletion requirement / `--cascade=foreground` refusal.
    - `docs/architecture.md` §4: deletion lifecycle, `Retain` controller-availability trade-off, `--cascade=foreground` refusal, omitted `TTLSecondsAfterFinished` & `RuntimeClassName`, same-bucket `ClusterStore` recreation trust boundary.
    - `docs/development.md`: RBAC delta, `ManagedJobCacheOptions`, deterministic purge `Job` contract.
    - (Stale `docs/roadmap.md:126` `ttlSecondsAfterFinished` and `:81` `PDB` wording updated at Block 7 close-out.)

#### 2. Design

1. **Authoritative read & adding `PurgeFinalizer` (`worker.go`):**
   - `Reconcile` reads `worker` authoritatively via **`r.direct.Get(ctx, request.NamespacedName, worker)`** (never trusting a lagging cache for `DeletionTimestamp`, `Finalizers`, or `ResourceVersion` — prevents `bind` from re-claiming/re-creating children once deletion starts!).
   - In `bind` (when `worker.GetDeletionTimestamp() == nil`, before claiming `ClusterStore` or creating any child): if `!HasFinalizer(worker, PurgeFinalizer)`, call `added, err := PatchFinalizers(ctx, r.direct, r.client.Scheme(), worker, []string{PurgeFinalizer}, nil)`.
     - If `IsFinalizerForbidden(err)`, return `Outcome(nil)` silently (no children exist yet).
     - If `added == true`, re-read `worker` fresh via `r.direct.Get(ctx, ctrlclient.ObjectKeyFromObject(worker), worker)` (prevents stale cached `Spec`/`Generation`/`Status` paired with the new `ResourceVersion` from bypassing `WriteStatus`'s optimistic lock!); if `worker.GetDeletionTimestamp() != nil`, dispatch straight to `reconcileDeletion`.
     - Even when `PurgeFinalizer` was already present, re-check `r.direct.Get` (`deletionStarted(ctx, worker)`) immediately before `r.claim`, before `r.project`, and before `r.reconcileFleet` mutating writes; if `DeletionTimestamp != nil`, dispatch straight to `reconcileDeletion` (closes deletion-after-entry-read race!).
   - `r.fail()` preserves `*status.Phase = PhasePurging` whenever `worker.GetDeletionTimestamp() != nil && HasFinalizer(worker, PurgeFinalizer) && deletionPolicy(worker) == "Purge" && worker.Annotations[SkipPurgeAnnotation] != "true"`.

2. **Scoped & sanitized `Job` cache (`internal/controller/purge.go`, `internal/manager/manager.go`):**
   - `ManagedJobCacheOptions()` sets `Label: labels.SelectorFromSet({ManagedByLabel: ManagedByValue, ComponentLabel: ComponentPurge})` and `Transform: sanitizeCachedJob` (retains `TypeMeta`, `ObjectMeta` Name/Namespace/UID/**ResourceVersion**/Labels/OwnerReferences/DeletionTimestamp/CreationTimestamp, and `Status.Conditions`, stripping `Spec`, `Annotations`, and `ManagedFields`, matching `sanitizeCachedPod`/`sanitizeCachedReplicaSet`). Wired into `Cache.ByObject[&batchv1.Job{}]` in `manager.go` so third-party `Job` specs never enter manager memory and Job status updates wake `Owns(&batchv1.Job{})` promptly.

3. **Deletion state machine (`internal/controller/purge.go` `reconcileDeletion`):**
   - Always calls `r.forget(worker)` first.
   - If `!HasFinalizer(worker, PurgeFinalizer)`: return `Outcome(nil)`.
   - `policy := deletionPolicy(worker)` (`"Retain"` default when `Spec.Storage == nil || Spec.Storage.DeletionPolicy == nil`).
   - `skip := worker.Annotations[SkipPurgeAnnotation] == "true"`.
   - `storeName := pinned(worker)`, `prefix := ""` (from `worker.Status.BucketPrefix`).
   - **Immediate release path** (`PatchFinalizers` removes `PurgeFinalizer`, GC removes owned children):
     - `policy == "Retain"`, OR `skip == true`.
     - If `policy == "Purge" && !skip && storeName == "" && prefix == ""`: check via `r.direct` (`hasManagedChildrenOrPods`) that no managed `Deployment`, `Service`, `NetworkPolicy`, `PDB`, `<name>-source`, `<name>-env`, `<name>-cluster-key` (probed via `PartialObjectMetadata` so cluster-key Secret data is never decoded!), `<name>-store-creds`, `<name>-store-ca`, `<name>-purge` / labeled purge `Job`, or non-terminal `Pod` exists (any `Get`/`List` error returns the error, holding `PurgeFinalizer`); only then remove `PurgeFinalizer` (if any exists, `purgeFailed(..., r.projectionDelay())` — prevents losing bucket data when `status` was wiped!).
     - If `policy == "Purge" && !skip && storeName == "" && prefix != ""`: fail closed via `purgeFailed`.
   - **Purge path (`policy == "Purge" && !skip && storeName != ""`):**
     - `purgeFailed(msg, requeue)` writes `PhasePurging` + `Ready=False/PurgeFailed` with `completed: true` via `WriteStatus`. Unwatched blockers (`Foreign` Deployment, refused/foreign projection, missing WI `ServiceAccount`, terminating ns, `foregroundDeletion`, invalid/empty prefix, store/status mismatch) return `RequeueAfter(r.projectionDelay())` so remediation resumes automatically; `JobFailed == True` returns `Outcome(nil)` (`Owns(&batchv1.Job{})` wakes immediately on `kubectl delete job`).
     - `purgeWait(msg, after)` writes `PhasePurging` + `Ready=Unknown/Reconciling` with `completed: true` and returns `RequeueAfter(after)`. Both Step D (active) and Step F (created) use the exact steady message `"purge Job is running"` (no redundant status patch on the `Owns` `Create` event!).
     - **Step 0 — Foreground deletion guard:** if `HasFinalizer(worker, metav1.FinalizerDeleteDependents)` (`"foregroundDeletion"`), return `purgeFailed("foreground cascading deletion removes owned purge Jobs and projections before purge completes; use default background deletion or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())`. (Background GC survival and foreground refusal are verified live on k3d in Step 7.4; `envtest` tests the guard directly.)
     - **Step A — Validate prefix:** `stagercontract.ValidatePurgePrefix(prefix, worker.Namespace, worker.Name)`. If empty or invalid, return `purgeFailed(..., r.projectionDelay())`.
     - **Step B — Scale `Deployment` to `0` safely (no D7 write to `spec.runtime.replicas`):**
       - Call **`classifyLive`** (returns live `*appsv1.Deployment`).
       - If `Foreign` OR (`Managed` && `!metav1.IsControlledBy(liveDep, worker)`): do **not** touch it; return `purgeFailed("cannot scale foreign or unowned Deployment for purge; remove it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())`.
       - If `Managed` (and `metav1.IsControlledBy(liveDep, worker)`):
         - If `liveDep.Spec.Replicas == nil || *liveDep.Spec.Replicas != 0 || liveDep.Spec.Paused`: merge-patch with **`ctrlclient.MergeFromWithOptions(liveDep, ctrlclient.MergeFromWithOptimisticLock{})`** and `ctrlclient.FieldOwner(FieldManager)` setting `Spec.Replicas = ptr.To[int32](0)` and `Spec.Paused = false`. Map `apierrors.IsNotFound` to fall-through/`ErrConflict` (never leaking child `NotFound` to `Reconcile`!), and re-classify on `Conflict`. Return `purgeWait("scaling Deployment to 0 before purge", 2*time.Second)`.
         - If `liveDep.Status.ObservedGeneration < liveDep.Generation || liveDep.Status.Replicas > 0`: return `purgeWait("scaling Deployment to 0 before purge", 2*time.Second)` (prevents old `ReplicaSet` from spawning a new pod concurrently with the purge `Job`!).
     - **Step C — Wait for non-terminal Worker pods to terminate (uncached `r.direct.List`):**
       - List `Pod`s in `worker.Namespace` matching `podLabels(worker)` via `r.direct.List`, ignoring `corev1.PodSucceeded` and `corev1.PodFailed` (still waits for `Running`/`Pending`/`""`). If any remain, return `purgeWait("waiting for workerd pods to terminate before purge", 2*time.Second)`.
     - **Step D — Inspect deterministic `<name>-purge` `Job` and any labeled managed purge `Job`s (uncached `r.direct.List`):**
       - List `batchv1.Job`s in `worker.Namespace` matching `{ManagedByLabel: kworkerd, NameLabel: worker.Name, ComponentLabel: ComponentPurge}`; also `r.direct.Get` deterministic `PurgeJobName(worker)` (`worker.Name + "-purge"`).
       - If `<name>-purge` exists, require `state == Managed && metav1.IsControlledBy(job, worker)` (via `classifyLive`); any `Foreign` or uncontrolled Job returns `purgeFailed("foreign Job occupies purge Job name; remove it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())`.
       - Collect managed Jobs (`metav1.IsControlledBy(job, worker)`). Evaluate **precedence strictly: active first, failed second, complete last** (only checking `c.Status == corev1.ConditionTrue` on `JobComplete`/`JobFailed`, ignoring `JobFailureTarget`/`JobSuccessCriteriaMet` intermediate conditions!):
         - Any active managed Job -> `purgeWait("purge Job is running", 0)`.
         - Any failed managed Job -> `purgeFailed("purge Job failed; inspect Job logs, fix the store or credentials, and delete the failed Job to retry, or set kworkerd.io/skip-purge-on-delete=true", 0)`.
         - No active, no failed, and at least one `JobComplete == True` -> remove `PurgeFinalizer` via `PatchFinalizers(ctx, r.direct, scheme, worker, nil, []string{PurgeFinalizer})` and return `Outcome(nil)`.
     - **Step E — Check terminating namespace, validate `ClusterStore`, re-project credentials/CA, and validate WI `ServiceAccount` / `ImagePullSecrets`:**
       - Check `Namespace` via `r.direct.Get`: if `NotFound` or `ns.DeletionTimestamp != nil`, return `purgeFailed("namespace is missing or terminating; set kworkerd.io/skip-purge-on-delete=true to release", r.projectionDelay())` (never leak `NotFound` to `Reconcile`).
       - Read `store` via `r.direct.Get(storeName)`: if `NotFound`, return `purgeFailed(..., r.projectionDelay())`.
       - Verify `BucketPrefix(store.Spec.Bucket, worker.Namespace, worker.Name) == prefix` (accepted `v1alpha1` zero-CRD-change trust boundary: prevents purging a different bucket on a recreated store; same-bucket recreation with different endpoint/creds is an admin-only `ClusterStore` action, with `storeUID` pinning carried as a future hardening follow-up).
       - For `s3://` with `store.Spec.Endpoint != nil && *store.Spec.Endpoint != ""`: validate via `objstore.ParseEndpoint(*store.Spec.Endpoint, r.runtime.AllowHTTPBucketEndpoints)`.
       - If `storeRefusedCredentials(store)`: return `purgeFailed("ClusterStore credentials are invalid; fix the store or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())` **before any write**!
       - Read **both** `readCredentials` (if `CredentialsSecretRef != nil`) and `readCABundle` (if `providerOf(store) == "s3" && CABundleConfigMapRef != nil`) so both share the exact `(secret, bundle)` `ProjectionRevision` (never read CA for `gs://`).
       - Before writing either projection, `classifyLive` existing `<name>-store-creds` / `<name>-store-ca` (strictly in Step E — **never** inside normal `r.project`, so `internal/manager/projection_test.go:187-191` stays green!) and require `state == Missing || (state == Managed && metav1.IsControlledBy(live, worker))`; every `Foreign` result returns `purgeFailed` before any `apply`/`ForceOwnership` write! Reuse `r.project`'s `foreignPaths` + colliding-`binaryData` cleanup + `r.refused` -> `purgeFailed` helper (handling terminating-namespace `403 Forbidden (... being terminated)` as `purgeFailed`, never catching generic RBAC `Forbidden`!).
       - Validate `worker.Spec.Runtime.ImagePullSecrets` using `validateWorkerSecretRefName` + `fetchSecretMeta` (`refs.go:79`) so missing or invalid Secrets fail fast as `purgeFailed(..., r.projectionDelay())` (never leaking `NotFound`).
       - In WI mode (`CredentialsSecretRef == nil`) when `worker.Spec.Runtime.ServiceAccountName != nil`: validate name and `r.direct.Get` the `ServiceAccount`; return `purgeFailed` on `NotFound` (never leaking `NotFound` to `Reconcile`!).
     - **Step F — Create deterministic `batch/v1` `Job` (`BuildPurgeJob`):**
       - `Name: PurgeJobName(worker)` (`worker.GetName() + "-purge"`, max `50 + 6 = 56 <= 63`).
       - Labels on **both** Job metadata and **`job.Spec.Template.Labels`**: `{ManagedByLabel: ManagedByValue, NameLabel: worker.Name, ComponentLabel: ComponentPurge}` (assert `!= ComponentWorkerd` so Step C never deadlocks on its own pod!).
       - Controller `OwnerReference` pointing to `worker` via `controllerutil.SetControllerReference` (`blockOwnerDeletion: true` — load-bearing for `workers/finalizers: update`).
       - **No `TTLSecondsAfterFinished`**; `BackoffLimit: ptr.To[int32](3)`; `ActiveDeadlineSeconds: ptr.To[int64](300)`.
       - Pod spec: `RestartPolicy: Never`, `AutomountServiceAccountToken: ptr.To(false)`, `EnableServiceLinks: ptr.To(false)`, `restricted` PSS (`RunAsNonRoot: true`, `RunAsUser: 65532`, `RunAsGroup: 65532`, `FSGroup: 65532`, `SeccompProfile: RuntimeDefault`), `NodeSelector`, `convertTolerations(Tolerations)`, `ImagePullSecrets` copied from `worker.Spec.Runtime`, `ServiceAccountName` copied if WI mode and set. (`RuntimeClassName` is intentionally omitted — operator-owned distroless stager, zero tenant code.)
       - Container `purge`: `Image: r.runtime.StagerImage`, `Resources` (`DefaultStageCPURequest`/`DefaultStageMemoryRequest`/`DefaultStageCPULimit`/`DefaultStageMemoryLimit`), `SecurityContext` (`AllowPrivilegeEscalation: false`, `ReadOnlyRootFilesystem: true`, `Capabilities.Drop: ["ALL"]`), `Args`: `["purge", "--"+stagercontract.FlagContract+"="+strconv.Itoa(stagercontract.ContractVersion), "--bucket-prefix="+prefix, "--worker-namespace="+ns, "--worker-name="+name]`, plus for `s3://` only: `--endpoint`, `--region`, `--allow-http-bucket-endpoints=true` (when `http://` and `r.runtime.AllowHTTPBucketEndpoints`), `--ca-file=/var/run/kworkerd/ca/ca.crt` (when CA bundle); plus `--creds-file=/var/run/kworkerd/s3/credentials` (or `/var/run/kworkerd/gcp/credentials` for `gs://`) when static creds.
       - Volume mounts (`DefaultMode: 0o400`, `Items` pinned, `ReadOnly: true`, no `subPath` so kubelet creates `..data` and `readPinnedRegularFile` pins it).
       - `r.direct.Create(ctx, job)`:
         - `AlreadyExists`: `classifyLive` deterministic `<name>-purge` via `r.direct.Get` -> if `Missing`/`NotFound` return `ErrConflict`; if `err != nil` return `err`; if `Foreign` or `!metav1.IsControlledBy(live, worker)` return `purgeFailed("foreign Job occupies purge Job name; remove it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())`; if `Managed && metav1.IsControlledBy(live, worker)` re-evaluate via Step D immediately (never unconditional `RequeueAfter(0)` when already `Complete`/`Failed`!).
         - Terminating-namespace `403 Forbidden (... being terminated)`: return `purgeFailed(..., r.projectionDelay())`.
         - Any other create error: return the error (so `r.fail()` writes `ReconcileError` keeping `PhasePurging` and backs off).
         - Success: return `purgeWait("purge Job is running", 0)`.

#### 3. Tests, mutations & verification plan

- **`internal/controller/purge_envtest_test.go`:**
  - `PurgeFinalizer` added on first `bind` before `ClusterStore` claim / children; concurrent deletion (`IsFinalizerForbidden`) returns no error and creates nothing; lagging-cache test (`direct` shows `DeletionTimestamp`, `cached` does not -> `reconcileDeletion` runs, `bind` never runs); `PatchFinalizers` concurrent update re-read test (stale cached spec/status not written back).
  - `Retain` (default & explicit): removes `PurgeFinalizer` immediately with zero Jobs and releases `ClusterStore`.
  - `skip-purge-on-delete: "true"`: releases `PurgeFinalizer` even from `PurgeFailed` / `foregroundDeletion` / terminating namespace.
  - `Purge` happy path: `classifyLive` optimistic-lock merge-patch scales `Managed` `Deployment` to `0` (`Paused: false`, `spec.runtime.replicas` untouched), waits while `ObservedGeneration < Generation || Status.Replicas > 0`, ignores `PodSucceeded`/`PodFailed` and `component=purge` pods while waiting on `Running`/`Pending`/`""` `workerd` pods, creates deterministic `<name>-purge` Job (`restricted` PSS **verified by admitting a Pod from `job.Spec.Template.Spec` in a `restricted` namespace**, `No TTL`, `BackoffLimit=3`, `ActiveDeadlineSeconds=int64(300)`, `Resources`, `NodeSelector`, `Tolerations`, `ImagePullSecrets`, `ComponentPurge` pod template labels, `AutomountServiceAccountToken=false`, `EnableServiceLinks=false`, `ContractVersion`, `OwnerReference` pointing to deleting `Worker`), concurrent `AlreadyExists` dedup, foreign `<name>-purge` Job -> `PurgeFailed`, multi-Job precedence (active/failed beats complete; ignores `JobFailureTarget`/`JobSuccessCriteriaMet`), full `Job.Status` fixture (`StartTime`, `CompletionTime`, `Succeeded`/`Failed`, `LastProbeTime`/`LastTransitionTime`) on both `1.28.3` & `1.35.0`, removes `PurgeFinalizer` on `JobComplete=True` and releases `ClusterStore`.
  - `Purge` `gs://` (zero S3-only flags, zero `--ca-file`) and Workload Identity (`ServiceAccountName` propagated, missing WI `ServiceAccount` -> immediate `PurgeFailed` with requeue, no `--creds-file`).
  - `Purge` `s3://` with `http://` endpoint (`AllowHTTPBucketEndpoints: true` emits `--allow-http-bucket-endpoints=true`; `false` -> `PurgeFailed`).
  - `PurgeFailed` cases (all keep `PhasePurging`, including through `r.fail()` transient errors!): `foregroundDeletion`, empty/invalid `bucketPrefix`, empty status with lingering managed children, `Foreign`/unowned `Deployment` untouched, missing `ClusterStore`, bucket mismatch on recreated `ClusterStore`, `storeRefusedCredentials`, foreign `<name>-store-creds`/`-store-ca` (not force-taken!), colliding `binaryData` on `<name>-store-ca` healed, invalid/missing credentials `Secret`, terminating namespace `403`, `JobFailed=True` (no duplicate Job; deleting failed Job retries and creates a new Job!).
- **`internal/manager/`:** `ManagedJobCacheOptions` test (foreign Jobs never enter cache; cached purge Job has `Spec`/`Annotations` stripped) + `Owns(&batchv1.Job{})` watch wakeup test.
- **`test/manifests/rbac_test.go` & `test/manifests/role_test.go`:**
  - Exact RBAC table match (`workers: patch`, `batch/jobs: create`, `workers/finalizers: update` retained; `batch/jobs` `update`/`patch`/`delete` and `workers` `update`/`delete` refused in `refused`).
  - Real manager under generated role reconciles a `Purge` `Worker`, deletes it, verifies deterministic `<name>-purge` Job creation succeeds under `OwnerReferencesPermissionEnforcement`, simulates `Deployment` scale-to-0 status + `Job.Status` `Complete`, verifies `PurgeFinalizer` removal and `ClusterStore` release, zero ERROR/Forbidden logs, zero Secret leaks.
- **Mutations (isolated temp copy, `cygpath -w`, no bash `TMP` var, distinguishing `BUILD_FAILED` from `KILLED`):** skip `PurgeFinalizer` add, ignore `SkipPurgeAnnotation`, skip `foregroundDeletion` guard, skip `ValidatePurgePrefix`, skip empty-status lingering-children guard, skip `scaleDeploymentToZero` (`replicas: 0` patch), skip `ObservedGeneration` wait, skip `listWorkerPods` wait, mislabel purge pod template `component=workerd`, skip `IsControlledBy` filter on Jobs, check `JobComplete` before active/failed, skip `JobFailed` hold, mutate `Foreign` Deployment, skip `BucketPrefix` store-mismatch, skip `storeRefusedCredentials`, skip Step E credential re-projection, drop `ManagedJobCacheOptions` selector/transform in `manager.go`, bypass `AllowHTTPBucketEndpoints`, omit `NodeSelector`/`Tolerations`/`ImagePullSecrets`/`ServiceAccountName`/`FSGroup`/`EnableServiceLinks`/`AutomountServiceAccountToken`, pass S3-only flag on `gs://` or `--creds-file` in WI, flip `PhasePurging` to `Degraded` in `r.fail()`.
- **Verification matrix:** `hack/manifests.sh`, `gofmt -l .` empty, `hack/build.sh`, `hack/lint.sh`, `verify-crds 1.28.3`, `envtest 1.28.3`, `envtest 1.35.0`.

#### Review dispositions (`08e9cd9`)

- Step 7.2 API design review (Mistral 5 Flash) (`sound with changes`, 1 Major / 1 Medium / 3 Minor / 4 Low): **all accepted** — propagated `NodeSelector`/`Tolerations`/`ImagePullSecrets`, added `batch/jobs` `update`/`patch`/`delete` to `refused`, derived `--contract=` from `ContractVersion`, added `hmackey_rollout_test.go:82`, explicit `ComponentPurge` pod-template labels, `completed: true` for `purgeWait`, distinguished `StoreTerminating` vs Worker-path silent `Outcome(nil)` in §7, `classifyLive`, documented `Retain` availability trade-off.
- Step 7.2 work-plan review (Gemini 4 Neon) (`not sound`, 3 Blockers / 7 Majors / 3 Mediums): **all accepted** — omitted `TTLSecondsAfterFinished`, added `ManagedJobCacheOptions()` + `manager.go`, added `NodeSelector`/`Tolerations`/`ImagePullSecrets`/`Resources`/`PodTemplate.Labels`/`*int64` `ActiveDeadlineSeconds`, added `binding_fake_test.go`, `harness.go` `NewNamespace` + `stripAndDeleteWorkers` across all standalone cleanups + `hmackey_rollout_test.go:82`, fresh `r.direct.Get` after `PatchFinalizers` (and at `Reconcile` entry), `classifyLive` + optimistic-lock `scaleDeploymentToZero` + `ObservedGeneration` wait + child `NotFound` handling, `r.fail()` preserves `PhasePurging` + terminating-ns `403`, `purgeFailed` requeues unwatched blockers, Step E shared helpers + WI `ServiceAccount` check, `rbac_test.go` rows + stale comments, terminal pod filter + steady message + `1.35.0` Job status fields + `restricted` PSS Pod test + expanded mutations.
- Step 7.2 cloud-native review (Mistral 5 Nano) (`not sound`, 4 High / 7 Medium): **all accepted** (keeping accepted `v1alpha1` zero-CRD-change trust boundary for `workers: patch` and same-bucket `ClusterStore` recreation explicitly documented) — authoritative `r.direct.Get` at `Reconcile` entry, explicit `foregroundDeletion` fail-closed guard (background GC survival + foreground refusal verified on k3d in Step 7.4), deterministic `<name>-purge` Job + `AlreadyExists` dedup, `storeRefusedCredentials` + `classifyLive` on projections (no force-take onto foreign), `metav1.IsControlledBy` + optimistic-lock `scaleDeploymentToZero`, active/failed-before-complete + no TTL, `ManagedJobCacheOptions`, `Resources`/runtime propagation, empty-status lingering-children check.

#### Review dispositions (`a3b9303` focused 2nd reviews)

- Step 7.2 plan focused 2nd review (Gemini 4 Neon) (`sound with changes`, 0 blockers / 2 majors / 2 mediums / 1 minor; all 3 prior blockers resolved): **all accepted** — `SubResourcePatch` interceptor in `TestBindDecidesOnWhatTheAPIServerHolds`, **delete-before-strip** order in `NewNamespace`/`stripAndDeleteWorkers`, `TypeMeta`+`ResourceVersion` kept in `sanitizeCachedJob`, `NotFound` mapped in Step E `Namespace`/`ImagePullSecrets` (`fetchSecretMeta`) + Step F `AlreadyExists` re-evaluates Step D, `classifyLive` kept strictly in Step E (`projection_test.go:187-191`), `PartialObjectMetadata` for `<name>-cluster-key`, fixed line refs `deployment_envtest_test.go:1104` / `network_envtest_test.go:452`.
- Step 7.2 plan focused 2nd review (Mistral 5 Nano) (`not sound`, 3 High / 2 Major): **all accepted** — `state == Missing || (state == Managed && metav1.IsControlledBy)` on projections and `<name>-purge` Job, `ResourceVersion` kept in `sanitizeCachedJob`, `<name>-source`/`<name>-env`/`Job` added to `hasManagedChildrenOrPods` (errors hold finalizer), explicit `AlreadyExists` & create error branches, `deletionStarted` `r.direct.Get` re-check before `bind` writes.
- Step 7.2 plan delta check (Mistral 5 Nano) (`sound with changes`): N1/N2/N3/N5 resolved; N4 (`err != nil` checked before `state == Missing` on `AlreadyExists`, `evaluatePurgeJobs`, `scaleDeploymentToZero`, and Step E projections) implemented in `internal/controller/purge.go`.

#### Implementation evidence

- **API/RBAC delta:** zero CRD changes (`api/` untouched). `config/rbac/role.yaml` regenerated via `hack/manifests.sh`: `kworkerd.io/workers` adds `patch`, `batch/jobs` adds `create`, `kworkerd.io/workers/finalizers: update` retained; `batch/jobs` `update`/`patch`/`delete` and `workers` `update`/`delete` stay refused in `test/manifests/rbac_test.go`.
- **Kubernetes `1.35.0` discovery:** `Job.Status` validation on `1.35.0` rejects `Complete=True` without `SuccessCriteriaMet=True`, rejects `Failed=True` without `FailureTarget=True`, forbids setting `SuccessCriteriaMet=True` and `FailureTarget=True` simultaneously, and makes `SuccessCriteriaMet=True` sticky. All three test suites (`internal/controller/purge_envtest_test.go`, `internal/manager/purge_test.go`, `test/manifests/role_test.go`) now use paired `Job` status fixtures and test `SuccessCriteriaMet=True` on its own `Job` (`hp-w-purge-scm`).
- **Verification matrix (all green):**
  - `gofmt -l .` empty, `hack/build.sh` ok, `hack/lint.sh` `0 issues.`, `ENVTEST_K8S_VERSION=1.28.3 ./hack/verify-crds.sh` ok.
  - `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh`: **14/14 packages PASS** (including `TestPurge*`, `TestManagerJobCacheAndWatch`, `TestManagerRunsUnderItsRole` with `Purge` Worker under `OwnerReferencesPermissionEnforcement`, and `restricted` PSS Pod admission from `job.Spec.Template.Spec`).
  - `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh`: **14/14 packages PASS**.
- **Mutation testing (`30/30` killed, `0` survived, `0` `BUILD_FAILED` after fixing `M16`/`M23` syntax):**
  - `<scratch>/mutations-7-2.log` (`28/30` killed, `0` survived, `2` `BUILD_FAILED`: `M16` unused locals, `M23` stray comment; two initial survivors `M10` unowned labeled purge `Job` and `M27` `gs://` defense-in-depth `BuildPurgeJob` were closed by new assertions before this run).
  - `<scratch>/mutations-7-2-m16m23.log` (`M16` & `M23` killed cleanly).

#### Implementation review disposition (`699ace3`)

- Step 7.2 implementation review (Gemini Helium) (`sound with changes`, 0 Blockers / 0 Majors / 0 Mediums / 4 Lows / 5 Nits): **all accepted** — case-insensitive `strings.ToLower` `http://` check in `BuildPurgeJob`, read-only Step E validation (`classifyLive` on both projections + `imagePullSecrets` + WI `ServiceAccount`) before writing projections, `PartialObjectMetadata` probe for `<name>-store-creds` and `metav1.IsControlledBy` check even when managed labels are stripped in `hasManagedChildrenOrPods`, targeted coverage additions in `purge_envtest_test.go` and `internal/manager/purge_test.go`, `retry.RetryOnConflict` in `internal/manager/projection_test.go`, `api-reference.md` (`runtimeClassName` + `` `kworkerd.io/purge-bucket-prefix` ``), and walkthrough doc fixes (`ENVTEST_K8S_VERSION`, unlocked merge patch in `harness.go`).

#### Step 7.2 closing checklist

- **Step 7.2 commits:** `08e9cd9`, `a3b9303`, `c9b42df`, `699ace3`, `2b233cb`.
- **Built & verified:** authoritative `r.direct.Get` + `PurgeFinalizer` lifecycle (`internal/controller/{worker,purge,conditions,deployment,rbac,register}.go`, `config/rbac/role.yaml`), `ManagedJobCacheOptions()` (`internal/manager/manager.go`), `AllowHTTPBucketEndpoints` wiring, `docs/{api-reference,architecture,development}.md` (`docs/api-reference.md` §7 updated with `PurgeFailed`, `TestVocabularyMatchesTheAPIReference` PASS), `internal/controller/purge_envtest_test.go`, `internal/manager/purge_test.go`, `test/manifests/{rbac,role}_test.go`. Matrix: `gofmt -l .`, `hack/build.sh`, `hack/lint.sh`, `verify-crds 1.28.3`, `envtest 1.28.3` (14/14), `envtest 1.35.0` (14/14), `30/30` mutations killed (full scratch paths `mutations-7-2.log` and `mutations-7-2-m16m23.log` above), and Helium impl review (0 blockers/majors/mediums; all 4 lows & 5 nits resolved in `2b233cb`).
- **Still open / handed off:** live background GC survival, foreground refusal, RustFS prefix-jailed deletion, and `--cascade=foreground` / `skip-purge-on-delete` on k3d -> **Step 7.4**; `workers: patch` admission restriction to `/metadata/finalizers` and `storeUID` pinning -> **9.4 / post-`v1alpha1`**.

---

## Step 7.3 — `--workerd-image` upgrades, `progressDeadlineSeconds` floor, and row `7.1` check

### Plan (revised after `c270f2f` reviews)

#### 1. Scope

- **Zero CRD changes (`api/` untouched), zero RBAC changes (`config/rbac/` untouched).**
- **One targeted production fix (from Nano review):** `internal/controller/deployment.go` adds `progressDeadlineSeconds(minReady int32) int32` returning `max(DefaultProgressDeadlineSeconds, minReady+120)` so large `clusterStopTimeoutMs` values (up to `3600000` ms → `minReadySeconds: 3602`) never trip a false `RolloutStalled` against the hardcoded `600`s deadline; default `8000` ms (`minReady: 10`) stays `600`.
- Existing row `7.3` wiring verified:
  - `internal/controller/deployment.go:948` (`+10` lines from the helper) sets `workerd` container `Image: opts.WorkerdImage`.
  - `internal/controller/rollout.go:135` includes `"workerd", opts.WorkerdImage, "stager", opts.StagerImage` in `computeReconciledDigest`.
  - `internal/controller/worker.go:591-618` writes `status.reconciledRevision.{sourceDigest, workerdImage, updatedAt}` when applying the fleet, preserving `updatedAt` iff both `sourceDigest` and `workerdImage` match previous `status.reconciledRevision` (and `UpdatedAt != ""`).
  - `internal/controller/rollout.go:377-409` (`evaluateFleet`) keeps `desired == 0` as `FleetAvailable=False/ScaledToZero` + `Phase=Suspended`, and requires `ObservedGeneration >= Generation` plus all replica counts equal to `desired` (`UnavailableReplicas == 0`) before reporting `FleetAvailable=True`.
- **Row `7.1` audit (`Scale and suspend`):**
  - `TestRolloutStatusCountsScaleAndPhaseTransitions` (`internal/controller/rollout_envtest_test.go`) covers `/scale` `2 -> 4 -> 0 -> 2`, `PDB` deleted at `replicas: 0` (and `2 -> 1` in `test/manifests/role_test.go`), `FleetAvailable=False/ScaledToZero`, `Ready=False/ScaledToZero`, `Phase=Suspended`, and recovery on `0 -> 2` on both `1.28.3` and `1.35.0`. Live `/scale` `2 -> 0 -> 2` runs in Step 7.4; live HPA-on-`/scale` and GitOps ownership tests remain in roadmap `8.2`.
- **Files changed:** `internal/controller/deployment.go`, `internal/controller/deployment_test.go`, `internal/controller/rollout_envtest_test.go`, `docs/architecture.md` (`:100` + §4), `docs/api-reference.md` (`:60` `-purge` typo).

#### 2. Review dispositions (`c270f2f`)

- Step 7.3 API design review (Mistral 5 Flash) (`sound with changes`, 0 blockers / 3 lows / 2 nits): **all accepted** — reclassified original `M3` (line `609` alone is equivalent defense-in-depth because `sourceDigest` binds `opts.WorkerdImage`), fixed stop-all wait wording for `InputsReady=False` Workers, explicitly asserted `wk-up-b` `reconciledRevision` and `wk-up-a` intermediate `Pending` → `RollingOut`, fixed row `7.1` `PDB` wording (`0` here, `2 -> 1` in `role_test.go`, HPA in `8.2`), added self-contained rolling/GitOps wording in `docs/architecture.md` §4.
- Step 7.3 cloud-native review (Mistral 5 Nano) (`not sound`, 1 blocker / 3 highs / 2 mediums / 1 low):
  - **Blocker (`Degraded`/`Purging` Workers on `/scale 0`):** documented exact Worker-state table in `docs/architecture.md` §4 (remediate or manually scale `Deployment` to `0`, handle `Purging` separately, wait on `status.replicas == 0` + zero `workerd` pods rather than `status.phase == Suspended` alone). Adding a scale-to-zero fast path ahead of `ClusterKeyMissing`/`InputsReady=False` early returns is carried as an explicit follow-up (keeps existing Step 6.2/4.1 freeze-fleet contract unchanged).
  - **High #1 (rolling compatibility gate):** explicitly scoped rolling upgrades to compatible version pairs only; full live mixed-version DO/SQLite/WebSocket test matrix carried to `8.2`/`9.4` (Step 7.4 verifies live `--workerd-image` restart on k3d).
  - **High #2 (quiescence & backup):** updated stop-all Step 3 to require lease expiry / no remaining writers and versioning/soft-delete disabled before taking a consistent backup.
  - **High #3 (rollback digest determinism):** updated `TestWorkerdImageUpgrade` Phase 5 to use a **fresh** `hmackey.Holder` loaded with the same key bytes plus a different-key negative check; documented all digest inputs (`kworkerd-hmac-key`, `--stager-image` + `compatibility_date`, source/overlay, ref `UID`/`RV`) and `cluster-key` separation in `docs/architecture.md` §4.
  - **Medium #1 (`minReadySeconds` vs `progressDeadlineSeconds: 600`):** **fixed directly** via `progressDeadlineSeconds(minReady)` helper + boundary tests (`8000`/`478000`/`479000`/`597000`/`600000`/`3600000` ms) in `deployment_test.go` + `M6` mutation.
  - **Medium #2 (HPA/GitOps):** updated both rolling and stop-all guidance in `docs/architecture.md` §4; live HPA/GitOps tests explicitly tracked in `8.2`.
  - **Low:** explicitly documented `status.reconciledRevision` as desired-template state and looked up containers by `WorkerdContainerName`/`StageContainerName`.
- Step 7.3 work-plan review (Gemini 4 Neon) (`sound with changes`, 2 majors / 2 mediums / 1 minor / 1 low): **all accepted** — non-equivalent `M3` (drop both `SourceDigest` and `WorkerdImage` checks) + `M5` (drop `updatedAt = *prev.UpdatedAt`), nil-safe `M4`, hardcoded-digest `M2`, `SetClock` on both `r1` and `r2` (and `rRollback`/`rOther`), fixed `docs/architecture.md:111` (and `docs/api-reference.md:60` `-purge-` -> `-purge`), tightened line ranges (`worker.go:591-618`, `rollout.go:377-409`), used `harness.NewNamespace(t)` + `readyStore`, asserted `Pending` → `RollingOut`, unchanged `worker.Generation`, and absent `PDB` on `wk-up-b`.

#### Implementation evidence

- `gofmt -l .` empty, `hack/build.sh` ok, `hack/lint.sh` `0 issues.`, `ENVTEST_K8S_VERSION=1.28.3 ./hack/verify-crds.sh` ok.
- `ENVTEST_K8S_VERSION=1.28.3 ./hack/test.sh`: **14/14 packages PASS** (including `TestWorkerdImageUpgrade` and `progressDeadlineSeconds` boundary checks).
- `ENVTEST_K8S_VERSION=1.35.0 ./hack/test.sh`: **14/14 packages PASS**.
- Mutation testing (`6/6` killed, `0` survived, `0` `BUILD_FAILED`): `<scratch>/mutations-7-3.log` (plus call-site `M6b_callsite: KILLED (TestBuildDeploymentDefaultInline)` in `<scratch>/mutations-7-3-m6b.log`).

#### Implementation review disposition (`11047f8`)

- Step 7.3 implementation review (Gemini Helium) (`sound with changes`, 0 blockers / 0 majors / 0 mediums / 3 lows / 2 nits): **all accepted** — `BuildDeployment(600000ms)` assertion + call-site mutation `M6b`, overflow guard in `progressDeadlineSeconds`, mirrored `wa`/`wb` rollback assertions (`workerdImage`, `updatedAt`, image, `cluster-key`, `Generation`/`Replicas`), `docs/architecture.md:70` (`<name>-purge`), and walkthrough line refs (`deployment.go:948`, `docs/architecture.md:100`).

#### Step 7.3 closing checklist

- **Step 7.3 commits:** `c270f2f`, `11047f8`, `9df62d6`.
- **Built & verified:** `progressDeadlineSeconds(minReady)` floor + overflow guard (`internal/controller/deployment.go`), `BuildDeployment(600000ms)` & boundary tests (`internal/controller/deployment_test.go`), `TestWorkerdImageUpgrade` (`internal/controller/rollout_envtest_test.go`), and upgrade/stop-all/rollback docs (`docs/architecture.md` `:70`/`:100`/§4, `docs/api-reference.md:60`; `docs/api-reference.md` §7 checked: no new condition/reason). Matrix: `gofmt -l .`, `hack/build.sh`, `hack/lint.sh`, `verify-crds 1.28.3`, `envtest 1.28.3` (14/14), `envtest 1.35.0` (14/14), `6/6` + `M6b` call-site mutations killed (full scratch paths above), and Helium impl review (all 3 lows & 2 nits resolved).
- **Still open / handed off:** live `--workerd-image` restart + `/scale 2 -> 0 -> 2` on k3d -> **Step 7.4**; live mixed-version DO/SQLite/WebSocket test matrix & HPA/GitOps ownership tests -> **8.2 / 9.4**; full operator runbook -> **9.3**; scale-to-zero fast path ahead of `ClusterKeyMissing`/`InputsReady=False` -> **9.4 / post-`v1alpha1`**.

---

## Step 7.4 — k3d M4 live verification run (RustFS)

### Plan

#### 1. Cluster, images, and pre-Run-1 gates

- **Cluster:** `kcelld-block7` (`k3d`, `--no-lb`, `--kubeconfig-update-default=false`, `--kubeconfig-switch-context=false`), isolated kubeconfig re-pointed to `server-0` IP. Never touch `kworkerd-demo`, `multi-region-poc`, `avelier-k3s`, `:dev` images, or host kubeconfigs.
- **Images (rebuilt unconditionally in Step 02):**
  - `ghcr.io/av-elier/kworkerd-manager:block7` (`Containerfile --target manager`).
  - `ghcr.io/av-elier/kworkerd-stager:block7` (`Containerfile --target stager`, `ContractVersion = 4`).
  - `localhost/kcelld-local/rustfs:block7` (tagged from local `4e6d414b92e6`).
  - `docker.io/cloudflare/workerd:latest` (loaded and pinned as `@sha256:` `WKD_V1`, recording its exact local image ID `WKD_ID`).
  - `localhost/kcelld-local/workerd-v2:block7` (built with `--pull=never` from a 2-line scratch `Containerfile`: `FROM docker.io/cloudflare/workerd@<WKD_V1_digest>` — or exact local `WKD_ID` when podman stores without manifest digest — plus `LABEL kcelld.block7.rev="2"`, loaded and pinned as distinct `@sha256:` `WKD_V2` — verifies controller `--workerd-image` rollout/status/unchanged-key propagation offline without claiming mixed-version `workerd` RPC/SQLite compatibility, which stays in `8.2`/`9.4`).
- **Pre-Run-1 gates:**
  - `bash -n` on `run-k3d-7-4.sh` and syntax check on `s3tool.py` (extended with `putobj` and `lsprefix`).
  - Zero `| python3 - <<'PY'` pipes anywhere in the script (use temp JSON files or args/env vars).
  - Server-side `--dry-run=server` check on embedded sample `ClusterStore` and `Worker` YAML immediately after Step 03 CRDs are installed.
  - Every assertion prints an explicit `key=value` / `ok` / `yes` line (no silent checks).
  - Clean worktree (`git_status_lines=0`), `free_mb >= 2048`, ports `19000` and `18080`–`18090` free, no existing `kcelld-block7` cluster.
  - Record SHA-256 of `/root/.kube/config`, `/home/av_elier/.kube/config`, and Windows kubeconfig (`934DDDADA9BB9F37C31BC68CA667ABA8056DEBC469369BB3539AB305FB9C6A34` / `avelier-k3s`) before Run 1 and re-verify after cleanup.

#### 2. Steps (`01`–`12`)

| Step | Checks |
| :--- | :--- |
| `01:gate` | `bash -n`, clean worktree, free RAM, ports free, kubeconfig hashes saved, start root podman socket if absent. |
| `02:images` | Unconditionally rebuild `manager:block7`, `stager:block7`, and `workerd-v2:block7` (`--pull=never` from local `WKD_V1` ID/digest); tag `rustfs:block7` from `4e6d414b92e6`. |
| `03:cluster-crds-load` | Create `kcelld-block7`, install CRDs server-side (`Established`), load and pin all 5 images as `@sha256:` in containerd (verifying each digest via `ctr -n k8s.io images ls -q` / `crictl images --digests`), dry-run sample `ClusterStore` and `Worker` YAML with `--dry-run=server`. |
| `04:emulator-manager-store` | Deploy RustFS (`emptyDir: {}`, `us-east-1`, random 24-hex secret), `s3tool.py putbucket` + `ls` for `kcelld-block7`. Deploy manager via `config/manager` kustomize overlay (JSON/strategic-merge patch setting `args` `--allow-http-bucket-endpoints=true`, `--workerd-image=$WKD_V1`, `--stager-image=$STG`, `--store-probe-interval=5s`, plus pod-CIDR egress patch for RustFS), wait Ready + `kworkerd-hmac-key` (`immutable: true`, 32 bytes). Create `restricted` PSS `tenants` ns + `ClusterStore/rustfs` (`Ready=True`). |
| `05:rbac-cani` | `kubectl auth can-i --as=system:serviceaccount:kworkerd-controller:kworkerd-controller`: allow `patch workers.kworkerd.io`, `create/get/list/watch jobs.batch`, `update workers.kworkerd.io/finalizers`; refuse `update/delete workers.kworkerd.io`, `update/patch/delete jobs.batch`, `update secrets`, `list serviceaccounts`. |
| `06:scale-and-suspend` (`7.1`) | Create `w-retain` (`Retain`, `replicas: 2`) → `Ready=True`, `stage` exit `0`, HTTP `200`, `PDB` exists, `kworkerd.io/purge-bucket-prefix` present. `kubectl scale workers.kworkerd.io w-retain -n tenants --replicas=0` → `Phase=Suspended`, `ScaledToZero`, `PDB` absent, `deploy` `status.replicas==0`, `0` `workerd` pods. Scale back `--replicas=2` → `Ready=True`, `PDB` restored, HTTP `200`. |
| `07:retain-deletion` | Seed `tenants/w-retain/marker.txt` in RustFS. Delete `w-retain` (default background deletion) → `Worker` and all managed children gone, `0` purge `Job`s created, `tenants/w-retain/marker.txt` still present in RustFS. |
| `08:purge-happy-and-prefix-jail` | Create `w1` (`Purge`, `replicas: 1`) → `Ready=True`, HTTP `200`. Seed `tenants/w1/a.txt`..`e.txt` plus siblings `tenants/w10/keep.txt` and `tenants/w2/keep.txt` in RustFS. Delete `w1` (default background deletion) and **poll `kubectl get job w1-purge -n tenants -o json` every `0.15s`** until `w1` disappears (saving the first observed Job snapshot) → verify background GC survival (`w1` stays until purge finishes), captured `w1-purge` `Job` spec (digest-pinned `$STG`, `OwnerReference` to `w1` with `blockOwnerDeletion: true`, `ttlSecondsAfterFinished` unset, `component=purge` on pod template, `automountServiceAccountToken: false`, `enableServiceLinks: false`, `restricted` PSS fields — also re-verified statically on `job/w-fail-purge` in Step 09(c)), `w1` disappears, `job/w1-purge` GC'd after finalizer removal, RustFS `lsprefix tenants/w1/` == `0`, while `tenants/w10/keep.txt`, `tenants/w2/keep.txt`, and `tenants/w-retain/marker.txt` remain intact. |
| `09:foreground-skip-badcreds` | **(a) Foreground refusal:** create `w-fg` (`Purge`, `replicas: 1`), delete with `--cascade=foreground --wait=false` → verify `foregroundDeletion` present, `Phase=Purging`, `Ready=False/PurgeFailed`, `0` `w-fg-purge` `Job`s. Annotate `kworkerd.io/skip-purge-on-delete=true` → `w-fg` finishes GC and disappears. **(b) `CredentialsInvalid` + escape hatch:** create `ClusterStore/bad-s3` (valid creds), create `w-bad` (`Purge`, `replicas: 1`, `storeRef: bad-s3`), wait `Ready=True`, corrupt `bad-s3-creds`, wait `BucketReachable=CredentialsInvalid`, delete `w-bad` → `Phase=Purging`, `Ready=False/PurgeFailed`, `0` `w-bad-purge` `Job`s; annotate `skip-purge-on-delete=true` → `w-bad` disappears. **(c) `JobFailed` hold + manual delete retry:** create `w-fail` (`Purge`, `replicas: 1`, `storeRef: rustfs`), wait `Ready=True`; scale `deployment/rustfs` to `0` (wait `0` pods), delete `w-fail` → wait `job/w-fail-purge` reaches `Failed=True` and `w-fail` reports `PurgeFailed` (`Phase=Purging`) while `job/w-fail-purge` remains intact (inspect pod logs + confirm full `Job` spec fields). Scale `rustfs` back to `1` (wait Available, re-create bucket `kcelld-block7` via `s3tool.py putbucket` with the same Step 04 `S3_ACCESS`/`S3_SECRET` because RustFS uses `emptyDir`), `kubectl delete job w-fail-purge -n tenants` → verify new `w-fail-purge` runs, succeeds, releases `w-fail`, and GC's both `w-fail` and `job/w-fail-purge`. |
| `10:workerd-image-upgrade` (`7.3`) | Create `w-upg` (`Retain`, `replicas: 2`), wait `Ready=True`, save `manager-1-pre-upgrade.log`, record `cluster-key` `UID`/`RV`, `sourceDigest`, `workerdImage`, `updatedAt`, `spec.runtime.replicas`. Patch manager `Deployment` `--workerd-image=$WKD_V2` (via JSON patch file, never pipe stdin), wait manager rollout Ready → verify `deploy/w-upg` `workerd` image == `$WKD_V2` (`stage` unchanged), `status.reconciledRevision.workerdImage == $WKD_V2`, `sourceDigest` changed == pod-template annotation, `updatedAt` changed, `cluster-key` `UID`/`RV` unchanged, `spec.runtime.replicas == 2`, `Ready=True`, HTTP `200`. |
| `11:pss-canary-gc` | `pss_violations=0` in `tenants`; `/metrics` HTTP `200` via loopback port-forward; scan all `manager-*.log`, `metrics.txt`, and `workers`/`deploys`/`cms`/`jobs` JSON for `error_lines=0`, `forbidden_lines=0`, `secret_leaks=0` (all needles: `S3_SECRET`, HMAC key, every `cluster-key`). Delete `w-upg`, `ClusterStore/rustfs`, `ClusterStore/bad-s3` and verify clean GC. |
| `12:cleanup` | Delete `kcelld-block7`, remove `:block7` images, delete temp files/kubeconfig, stop podman socket if started, verify WSL root/user kubeconfigs unchanged (Windows kubeconfig + `avelier-k3s` verified from PowerShell after WSL returns). |

#### Review disposition (`7a1a625`)

- Step 7.4 k3d plan review (Mistral 5 Flash) (`sound with changes`, 0 blockers / 2 majors / 2 mediums / 2 lows / 1 nit): **all accepted** — `--pull=never` from local `WKD_V1` ID/digest for `workerd-v2`, tight `0.15s` poll capture of `w1-purge` (plus backup verification on intact `w-fail-purge`), exact kustomize patch flags, `s3tool.py putbucket` with Step 04 creds after RustFS restart, `kubectl scale workers.kworkerd.io`, Step 7.2 doc mount paths fixed (`/var/run/kworkerd/ca/ca.crt`, `/var/run/kworkerd/s3/credentials`), post-import containerd digest check.

#### Run history (`36f2a81`, `k3d v5.9.0`, `k3s v1.35.5-k3s1`, `RustFS`)

- **Run 1** (`<scratch>/k3d-7-4-run1`): failed in Step 05 (`kubectl auth can-i update workers.kworkerd.io/finalizers` syntax — requires `--subresource=finalizers`) and Step 06 (`save_ck`: `local w="$1" out="...${w}"` unbound variable); Steps 01–04 and `w-retain` `Ready`/`HTTP 200`/`PDB` passed; cleanup ran and host kubeconfigs remained unchanged.
- **Run 2** (`<scratch>/k3d-7-4-run2`): passed Steps 01–08 and 09(a)/09(b)/09(c) through `job/w-fail-purge Failed=True` (`kworkerd-stager: purge list request failed`), then failed recreating bucket `kcelld-block7` (`exit=1`: `with_rustfs_pf` lived outside the retry loop so `RemoteDisconnected` killed `port-forward` on attempt 1); cleanup ran and host kubeconfigs remained unchanged.
- **Run 3** (`<scratch>/k3d-7-4-run3`): **12/12 PASS** (`no failed wait, no unexpected count, no failed gate, nothing CHANGED`, `wsl_rc=0`).

#### Run 3 results (`k3d-7-4-run3`, commit `36f2a81b6c67e94873f93c984f0a1ac299bff967`)

- **Pinned containerd digests (`digests.txt`):**
  - `manager`: `ghcr.io/av-elier/kworkerd-manager@sha256:591241bd766083c7ef643706b83b27f1f835adbab2ca91572447c8d3c263ea6f`
  - `stager`: `ghcr.io/av-elier/kworkerd-stager@sha256:d2064fe65115428fd42e632fdf76cc76efaac000d056f12952635395389fce0e`
  - `rustfs`: `localhost/kcelld-local/rustfs@sha256:9075812fb738230da9ed159160fa24381f73df30172bcb84035b7e74c044d67e`
  - `workerd` (`WKD_V1`): `docker.io/cloudflare/workerd@sha256:b4aabd0e21f302dc1b65a8fd5c26e5011eb91532c4855219f3d2aaa26baf3fd5`
  - `workerd-v2` (`WKD_V2`, built `--pull=never` from `4e066acbb49cb1948b33f6f16c162cee8ee2304768f6b4db46a8be0284e31c02` + `LABEL kcelld.block7.rev="2"`): `localhost/kcelld-local/workerd-v2@sha256:2e4c4df51eadd01973bfcd3111181dfeca7c325997bcea03177c653d21336ee5`

| Step | Result | Key evidence |
| :--- | :--- | :--- |
| `01:gate` | PASS | `bash_n=ok py_compile=ok no_piped_python=ok ports_free=ok wsl_free_mib=14857 git_status_lines=0` |
| `02:images` | PASS | Rebuilt `manager:block7`, `stager:block7`, `workerd-v2:block7`; tagged `rustfs:block7` from `4e6d414b92e6` |
| `03:cluster-crds-load` | PASS | `crds_established=yes`, all 5 digests verified in containerd, `wkd_digests_distinct=yes`, `dryrun_cr_yaml=ok` |
| `04:emulator-manager-store` | PASS | `pod_cidr=10.42.0.0/24`, `putbucket_ok=yes attempt=1`, `hmac1_immutable=True bytes=32 rv=821`, `ClusterStore/rustfs` `Ready`, `stores_and_namespace=ok` |
| `05:rbac-cani` | PASS | All 13 `can-i` checks matched (`patch workers.kworkerd.io`, `update --subresource=finalizers`, `create/get/list/watch jobs.batch` allowed; `update/delete workers`, `update/patch/delete jobs`, `update secrets`, `list serviceaccounts` refused) |
| `06:scale-and-suspend` | PASS | `w-retain` `Ready`, `stage` exit `0`, `w_retain_http=200 body=w-retain:/ok`, `pdb_at_2=yes`, `purge_finalizer_on_retain=yes`; `/scale 2->0` `Suspended/ScaledToZero`, `PDB` absent, `0` pods; `/scale 0->2` `Ready`, `PDB` restored, `w_retain_restored_http=200 body=w-retain:/restored` |
| `07:retain-deletion` | PASS | `w-retain` & children gone, `retain_purge_jobs=0`, `kcelld/tenants/w-retain/marker.txt` intact (`count=1`) |
| `08:purge-happy-and-prefix-jail` | PASS | `w1_http=200 body=w1:/hello`; default background deletion observed `w1_phase_purging_observed=yes`, `w1_purge_job_captured=yes`, `w1_job_spec=ok image_pinned=yes owner_block_del=yes ttl_unset=yes component=purge restricted_pss=yes`, `w1_deleted=yes`, `w1_purge_job_gc=yes`; RustFS: `w1_remaining=count=0`, `w10_remaining=count=1`, `w2_remaining=count=1`, `w_retain_remaining=count=3` (`marker.txt` + 2 other objects under `kcelld/tenants/w-retain/`, likely `workerd`-written in Step 06; assertion verifies `marker.txt` survival, not total count) |
| `09:foreground-skip-badcreds` | PASS | **(a)** `fg_refused=yes fg_zero_jobs=yes fg_skip_escape=ok`; **(b)** `badcreds_refused_zero_jobs=yes badcreds_skip_escape=ok`; **(c)** `rustfs` scaled to `0` → `job/w-fail-purge Failed=True` (`w_fail_job_spec=ok`, `Found 4 pods, using pod/w-fail-purge-zpngp`, `kworkerd-stager: purge list request failed`), `rustfs` restored + `recreated_bucket=yes attempt=2`, manual `kubectl delete job w-fail-purge` → `w-fail` released, retry `Job` GC'd, `ClusterStore/rustfs` `Ready` (`jobfailed_retry=ok`) |
| `10:workerd-image-upgrade` | PASS | Patched `WORKERD_IMAGE` (`env[1]`) to `WKD_V2`; `workerd_upgrade=ok stage_unchanged=yes digest_changed=yes updated_at_changed=yes cluster_key_unchanged=yes replicas_unchanged=2`, `w_upg_http=200 body=w-upg:/upgraded` (controller restart/propagation proof; mixed-version `workerd` compatibility remains in `8.2`/`9.4`) |
| `11:pss-canary-gc` | PASS | `pss_violations=0`, `metrics_http=200 metrics_bytes=74895`, `canary_needles_count=10`, `error_lines=0 forbidden_lines=0 secret_leaks=0` across `manager-1-pre-upgrade.log` (27 lines), `manager-2-post-upgrade.log` (27 lines), `metrics.txt`, and `workers`/`deploys`/`cms`/`jobs` JSON (note: `rustfs.yaml` in scratch contains the ephemeral throwaway RustFS emulator creds for the deleted cluster and is outside the canary scan scope); `gc=ok` |
| `12:cleanup` | PASS | `kcelld-block7` & `:block7` images deleted; `wsl_root_kubeconfig: unchanged`, `wsl_user_kubeconfig: unchanged`, `git_status_lines=0`; `win-post-check.txt`: `kc=934DDDADA9BB9F37C31BC68CA667ABA8056DEBC469369BB3539AB305FB9C6A34 ctx=avelier-k3s kc_unchanged=True ctx_unchanged=True` |

#### Results review disposition (`98bf5db`)

- Step 7.4 k3d results review (Mistral 5 Flash) (`confirmed with corrections`, 0 blockers / 0 majors / 1 medium / 1 low): **both accepted** — clarified `rustfs.yaml` ephemeral plaintext creds are outside the Step 11 canary scan scope, and explained `w_retain_remaining=count=3` (`marker.txt` + 2 other objects; assertion verifies `marker.txt` presence).

#### Step 7.4 closing checklist

- **Step 7.4 commits:** `7a1a625`, `36f2a81`, `98bf5db`, `ed8ccac`.
- **Built & verified:** `k3d-7-4-run{1,2,3}` scripts + extended `s3tool.py` (`putobj`/`lsprefix`) in `<scratch>/k3d-7-4-run3` (plus preserved `k3d-7-4-run1` and `k3d-7-4-run2`). Run 3 **12/12 PASS** on `k3s v1.35.5-k3s1` with RustFS (`rbac_cani=ok`, `scale_0_to_2=ok`, `retain_deletion=ok`, `purge_happy_and_prefix_jail=ok`, `fg_skip_escape=ok`, `badcreds_skip_escape=ok`, `jobfailed_retry=ok`, `workerd_upgrade=ok`, `pss_violations=0`, `metrics_http=200`, `secret_leaks=0`, `gc=ok`, host kubeconfigs unchanged), independently confirmed by Flash results review. `docs/api-reference.md` §7 checked: no API/reason changes in Step 7.4.
- **Still open / handed off:** mixed-version `workerd` DO/SQLite/WebSocket compatibility & HPA/GitOps live matrix -> **8.2 / 9.4**; kind with enforcing CNI (`NetworkPolicy`) -> **8.1 / 8.2**; real `gs://` account test -> **8.2 / 9.4**; full operator runbook -> **9.3**.

---

## Block 7 close-out

**Status:** **Done locally and on k3d (closes Milestone M4 locally on k3d with RustFS).** Branch `block-7` (`fe041ca..ed8ccac`, 17 commits + close-out commit). Zero CRD changes (`git diff fe041ca..ed8ccac -- api/` empty). Remote CI remains open (no git remote configured).

### PM review

| Review | Commit | Verdict | Findings & dispositions |
| :--- | :--- | :--- | :--- |
| Block 7 PM review (Gemini 4 Neon) | `ed8ccac` | `closed with conditions` (0 blockers, 5 majors, 3 minors, 2 nits) | **F1** (Major): synced `docs/roadmap.md:81,125-127,155` (**M4** Done locally & on k3d; removed stale `PDB`/`ttlSecondsAfterFinished`). **F2** (Major): synced `README.md:123` (`Blocks 1–7`, `M2, M3, and M4`, `--contract=4`, Block 8 next) and `docs/walkthrough/README.md:22,34`. **F3** (Major): updated `docs/development.md:85,156` and repaired truncated comment in `test/manifests/rbac_test.go:42` (full Go/`1.28.3`/`1.35.0` matrix re-run). **F4** (Major): removed backticks on all 20 review links, replaced shortened `k3d-7-4-run3` scratch path with full path, fixed `:229` `docs/roadmap.md:126`, added full path for `mutations-7-3-m6b.log`, completed 3-line closing checklists on Steps 7.1–7.4, and added this close-out section. **F5** (Major, historical process deviation): recorded below. **F6** (Minor): review links un-backticked; standard PM review table added here. **F7** (Minor): `L03`/`S6` exclusions recorded below. **F8** (Minor): tightened `docs/architecture.md:150` (`on first reconcile before binding`). **F9** (Nit): removed dated Block 2 intro sentence in `internal/controller/rbac.go:12-14`. **F10** (Nit): Step 7.4 `WORKERD_IMAGE` description already accurate. |

### Acceptance summary (`7.1`–`7.3` & Milestone M4)

| Row / Milestone | Status | Evidence & hand-offs |
| :--- | :--- | :--- |
| **7.1 Scale and suspend** | **Met** (HPA/GitOps live -> `8.2`/`9.3`) | Audited in Step 7.3 (`TestRolloutStatusCountsScaleAndPhaseTransitions`, `role_test.go` `2->1` PDB delete) + live k3d Step 7.4 Run 3 Step 06 (`/scale 2->0->2`, `Suspended/ScaledToZero`, `PDB` absent at `0`, `0` pods, restored HTTP `200`). |
| **7.2 Deletion and `Purge`** | **Met** (kind CNI / real GCS -> `8.1`/`8.2`/`9.4`) | Step 7.1 (`internal/objstore`, `cmd/stager purge`, `ContractVersion = 4`, `ValidatePurgePrefix`, Linux `..data`/symlink/FIFO + compiled Linux `stager` vs RustFS), Step 7.2 (`PurgeFinalizer`, `Retain`, `Purge`, `PurgeFailed`, `skip-purge-on-delete`, `ManagedJobCacheOptions`, `Owns(&batchv1.Job{})`, RBAC `workers: patch` & `batch/jobs: create`, `OwnerReferencesPermissionEnforcement` in `role_test.go`, `1.28.3`/`1.35.0`, `30/30` mutations), Step 7.4 Run 3 Steps 07–09 (background GC survival, `w1-purge-job.json`, prefix jail `w1=0`/`w10=1`/`w2=1`, `foregroundDeletion` & `CredentialsInvalid` refusal + skip escape, `JobFailed` hold + manual delete retry + GC). Deliberate refinements: no `PDB` on ephemeral `Purge` `Job` (Decision #4); no `TTLSecondsAfterFinished` (Decision #3). |
| **7.3 `workerd` upgrades** | **Met** (mixed-version matrix -> `8.2`/`9.4`, runbook -> `9.3`) | Step 7.3 (`progressDeadlineSeconds` dynamic floor + overflow guard, `TestWorkerdImageUpgrade` on `1.28.3`/`1.35.0`, rolling/stop-all/rollback docs in `docs/architecture.md` §4, `6/6` + `M6b` mutations) + Step 7.4 Run 3 Step 10 (`WORKERD_IMAGE` patched to digest-pinned `WKD_V2`; pod template, status, digest, `updatedAt` updated; `stage`, `cluster-key`, `replicas` unchanged; HTTP `200`). |
| **Milestone M4** | **Done locally and on k3d** | All M4 exit signals (`/scale`, suspend, `Retain`, `Purge`, escape annotation, upgrade propagation) verified on k3d with RustFS in Run 3 (`12/12` PASS; `pss_violations=0`, `metrics_http=200`, `error_lines=0`, `forbidden_lines=0`, `secret_leaks=0`, host kubeconfigs unchanged); kind e2e with enforcing CNI stays in `8.1`/`8.2`. |

### Ordered Block 7 commits (`fe041ca..HEAD`)

1. `0f83eb0` Plan Step 7.1: Block 7 entry audit, decisions, objstore and stager purge
2. `008ea42` Revise Step 7.1 plan after API, cloud-native, and work-plan reviews
3. `0c7f9f8` Resolve Step 7.1 focused 2nd review findings
4. `46c8086` Implement Step 7.1: `internal/objstore`, `cmd/stager purge`, `ContractVersion = 4`
5. `a676a63` Address Step 7.1 implementation review findings
6. `08e9cd9` Plan Step 7.2: `PurgeFinalizer`, `Retain`/`Purge`, `PurgeFailed`, RBAC
7. `a3b9303` Revise Step 7.2 plan after API, cloud-native, and work-plan reviews
8. `c9b42df` Resolve Step 7.2 focused 2nd review findings
9. `699ace3` `feat(controller): implement Worker Purge/Retain deletion lifecycle (Block 7.2)`
10. `2b233cb` `fix(controller): address Step 7.2 Helium review findings (lows/nits)`
11. `c270f2f` `docs(walkthrough): plan Step 7.3 --workerd-image upgrades and 7.1 audit`
12. `11047f8` `feat(controller): test --workerd-image upgrades and floor progressDeadlineSeconds (Block 7.3)`
13. `9df62d6` `fix(controller): address Step 7.3 Helium review findings (lows/nits)`
14. `7a1a625` `docs(walkthrough): plan Step 7.4 k3d M4 live verification run`
15. `36f2a81` `docs(walkthrough): revise Step 7.4 k3d plan after Flash review`
16. `98bf5db` `docs(walkthrough): record Step 7.4 k3d M4 Run 3 results`
17. `ed8ccac` `docs(walkthrough): apply Step 7.4 Flash results review clarifications`
18. `31d1eff` `docs: close out Block 7 (Milestone M4) after PM review`

### Closed from Block 6

- `purge` subcommand reusing `checkContractFlag` (D6) and `purge` contract tests (Block 5, Step 5.3) — **CLOSED** in Step 7.1 (`46c8086`, `a676a63`).

### Open items carried into Block 8 (18 total: 13 carried + 5 new)

| # | Item | Origin | Status | Owner |
| :--- | :--- | :--- | :--- | :--- |
| 1 | Operations runbook for `kworkerd-hmac-key` loss (rollout test closed in Block 6) | Block 2 (Step 2.1) | Carried | `9.3` |
| 2 | `NetworkPolicy` enforcement (k3d flannel is non-enforcing; managed policy is ingress-only), `:7000` negative tests, kubelet `:7000/ready` probe, manager API-server `NetworkPolicy` traffic, live-cluster `OwnerReferencesPermissionEnforcement` (envtest verified incl. purge Job), and kind CI inline happy path | Blocks 2–4, Step 5.5 | Carried | `8.1` (or user earlier on enforcing cluster) |
| 3 | Full kubelet `ImagePullBackOff` backoff, real GitHub Actions `release-oci-bundle.yml` GHCR image, 20s silent-store latency bound, and `gs://`/custom CA/OTEL on live `workerd` | Blocks 3–5 | Carried | `8.2` (real GCS needs cloud account) |
| 4 | Pre-existing CRD `spec.source.oci.reference` uppercase regex (`^[a-zA-Z0-9]`) | Block 5 (Step 5.4, Flash note) | Carried | Future API cleanup (`8`/`9`, before `9.4`) |
| 5 | Remote CI run, `go test -race` (no C compiler on host), and Linux `make` targets + `+x` mode of `hack/*.sh` | Blocks 1–4 | Carried | the user (with remote CI) |
| 6 | `status.lastProbedAt` remains unwritten in `v1alpha1` | Block 3 (Step 3.2) | Carried | none (design decision; `api-reference.md` §2) |
| 7 | `README.md` `## Demo` still describes placeholder-R2 demo flow (`7fc7a56` synced `demo.sh`/`README.md:119` to `Degraded/CredentialsInvalid`) | Block 5 close-out | Carried | `9.3` (with `hack/demo.sh`) |
| 8 | Windows `podman-machine-default` 2 GiB memory note | Blocks 1–2 | Carried | the user (historical; k3d runs in WSL `FedoraLinux-43`, `14857 MiB` free) |
| 9 | Frozen-`Deployment` boundary when a previously valid mounted `configMapRefs`/`secretRefs` object is deleted and recreated as an SA token or kworkerd-managed object | Block 6 (Step 6.3, `7fc7a56`) | Carried | `9.3` / `9.4` (documented boundary) |
| 10 | Absent `optional: true` `configMapRefs`/`secretRefs` with `keys:` (`items:`) not separately probed on live kubelet | Block 6 (Step 6.4) | Carried | `8.2` |
| 11 | Direct `..data/` symlink layout under `/var/run/kworkerd/env-refs/` not inspected via `kubectl exec` on live kubelet | Block 6 (Step 6.4) | Carried | `8.2` |
| 12 | `RefCache` leader-only gating (`NeedLeaderElection`) if multi-replica standby managers are ever introduced | Block 6 (Step 6.3) | Carried | `9.4` / post-`v1alpha1` |
| 13 | Redundant `Role` rules (`kworkerd-controller` `secrets/kworkerd-hmac-key` `get`; `kworkerd-system` `secrets;configmaps` `get;list;watch`) overlapping cluster-wide `ClusterRole` grants | Block 6 (Steps 6.2–6.3) | Carried | `9.1` / `9.4` |
| 14 | `workers: patch` also authorizes `spec` patches (CRD exposes only `status` and `scale`); admission-policy restriction to `/metadata/finalizers` or subresource hardening | Block 7 (Step 7.2, Entry Decision #3) | Carried | `9.4` / post-`v1alpha1` |
| 15 | Same-bucket `ClusterStore` recreation trust boundary during `Purge` (`storeUID` pinning requires CRD expansion) | Block 7 (Step 7.2) | Carried | `9.4` / post-`v1alpha1` |
| 16 | Live mixed-version `workerd` DO/SQLite/WebSocket rolling-upgrade compatibility matrix (Step 7.4 verified controller rollout/propagation with label-distinct `WKD_V2`) and live HPA-on-`/scale` + GitOps field-ownership tests | Block 7 (Steps 7.3–7.4) | Carried | `8.2` / `9.4` |
| 17 | Scale-to-zero fast path ahead of `ClusterKeyMissing` / `StoreReady=False` / controller-side `InputsReady=False` early returns (stop-all currently documents remediate-or-scale-`Deployment`-directly) | Block 7 (Step 7.3, Nano blocker) | Carried | `9.4` / post-`v1alpha1` |
| 18 | Full `workerd` upgrade & `Purge` operator runbook (alerting, canarying across clusters, backup/restore commands; stop-all procedure landed in `docs/architecture.md` §4) | Block 7 (Step 7.3, R5) | Carried | `9.3` |

### Historical process notes

- **Step 7.3 focused 2nd plan review skipped (F5a):** after Mistral 5 Nano returned `not sound` on `c270f2f`, implementation went directly to `11047f8` without a separate revised-plan commit and focused 2nd review (all Nano items were addressed or carried, and Helium impl review passed with 0 blockers/majors/mediums).
- **Step 7.4 took 3 runs on `36f2a81` (F5b):** exceeded the 2-run cap due to `kubectl auth can-i` `--subresource=finalizers` syntax (Run 1), bash `local a="$1" b="...${a}"` under `set -u` (Run 1), and `with_rustfs_pf` placed outside the retry loop (Run 2); Run 3 passed `12/12` and was independently confirmed by Flash results review.
- **Commit `699ace3` `Verified:` typo (F5c):** wrote `KWORKERD_K8S_VERSION=1.28.3` instead of `ENVTEST_K8S_VERSION=1.28.3` (silently fell back to default `1.28.3`; corrected in `2b233cb` onward; git history left untouched).
- **Excluded mutations (F7):** `L03_skip_samefile_or_stat` (`BUILD_FAILED`, unused `st` on TOCTOU `os.SameFile` check in `internal/objstore/file.go:69`) and `S6_PurgeGCS_skip_redirect_check` (equivalent under `httptest.Server` behind `purgeHTTPClient`, whose removal is killed by `S10`) are excluded from behavioral kill counts. Single-line `prev.WorkerdImage` mutation `M3` in Step 7.3 was likewise reclassified equivalent defense-in-depth because `sourceDigest` binds `opts.WorkerdImage`.

### Process corrections adopted for Block 8

Mirrored in [docs/walkthrough/README.md](README.md):

1. Always pass `ENVTEST_K8S_VERSION` (never `KWORKERD_K8S_VERSION`) to `hack/verify-crds.sh` and `hack/test.sh`.
2. Use `kubectl auth can-i <verb> <resource> --subresource=<subresource>` for subresource RBAC checks (`resource/subresource` returns a false-negative `no`).
3. Place `port-forward` lifecycle helpers (`with_rustfs_pf` / equivalent) *inside* retry loops so transient `RemoteDisconnected` re-establishes the tunnel on retry.
4. Use paired `Job.Status` conditions in `1.35.0` fixtures (`SuccessCriteriaMet=True` with `Complete=True`, `FailureTarget=True` with `Failed=True`, never both on the same `Job`, testing sticky intermediate `SuccessCriteriaMet=True` on its own `Job`).
5. In bash e2e scripts, never reference a newly declared `local` variable in the same `local` statement under `set -u` (`local a="$1"; local b="...${a}"`), and avoid `"` inside inline Python f-strings.
6. Enforce the focused 2nd plan review gate after any `not sound` / blocker plan review (even on small test/doc steps) plus a walkthrough lint before PM review (un-backticked review links, full scratch paths, no shortened scratch paths, and 3-line closing checklists with `Step X.Y commits:` and `docs/api-reference.md §7`).
