# kworkerd — Agent Notes

For layout, commands, API contract, and process rules, see `README.md`, `docs/development.md`, and `docs/walkthrough/README.md`. This file records only non-obvious invariants and traps that are not obvious from those files or a single command.

## Code & Contract Invariants

- **`ContractVersion` skew tests:** when bumping `stagercontract.ContractVersion`, keep prior version mismatch cases (currently keeping `--contract=4` **and** `--contract=5` against `ContractVersion=6`) in `cmd/stager/*_test.go` as old-controller skew tests.
- **`PASS1_RE` parity:** keep `PASS1_RE` byte-for-byte identical between `.github/workflows/ci.yml` and `hack/e2e.sh`.
- **`<worker>-registry-ca` ordering (`internal/controller/worker.go`):** classify and project **before** `NetworkPolicy`/`Service`/`PDB`/`Deployment` (fail-closed so a foreign ConfigMap is never mounted into `stage`), but keep its `removeByName` cleanup on `OCI -> inline` deferred until **after** `Deployment` SSA succeeds (so live pods never lose their CA mount mid-rollout).
- **`BearerRealmRule.Matches` (`internal/stagercontract/contract.go`):** never reject `RawQuery` inside `Matches` — `originGuardTransport.RoundTrip` calls it on outgoing `/jwt/auth?service=...&scope=...` token requests. Reject `RawQuery` and `ForceQuery` only in `ParseAllowedBearerRealms` and `allowedBearerRealm`.
- **`zstd` memory headroom (`internal/stager/extract.go`):** `maxZstdWindow`/`maxZstdMemory` (`32 MiB`) means a user pinning the bare minimum `stageResources.limits.memory = appDirSizeLimit + 32Mi` can hit `ContainerOOMKilled` on a max-window zstd layer (account for this when auto-sizing `stageResources`).
- **Parent-dir symlink check (`internal/stager/inline.go`):** keep `filepath.Clean(dir)` before `os.Lstat(dir)` in `openNonSymlinkDirRoot`. On POSIX/Linux, `lstat("/symdir/")` with a trailing slash dereferences a symlink directory; Windows tests cannot reproduce this, so verify on Linux CI.

## Testing & Static Analysis Traps

- **`internal/manager/scale_test.go`:** must start its own `envtest.Start(t)` rather than sharing `controlPlane(t)`, or background `realControllers(t)` from earlier package tests compete over `w-00..w-49` (45s timeout on `1.35.0`).
- **Standby leader election detection:** `client-go` `leaderelection` logs via `klog` to stderr, not the manager logger buffer; verify standby startup by intercepting HTTP `GET .../leases/`.
- **Live `appliedMemo` behavior:** `envtest` has no `kube-controller-manager`, so Deployment `.status` stays static; on a real cluster, `.status` updates bump `resourceVersion` and trigger one expected SSA no-op per status update before settling to `0` idle PATCHes.
- **`gosec` MD5 rules:** `G501` fires on `import "crypto/md5"` separately from `G401` on `md5.Sum(...)`, in both production and `_test.go` files (both need `#nosec`).
- **`oras-go/v2@v2.7.1` loopback quirk:** `validateRealm` rejects loopback when `realm.Hostname() != registry.Hostname()`; build cross-origin TLS unit tests using same-host different-port (`127.0.0.1:P1` -> `127.0.0.1:P2`).
- **Hygiene check false positives:** `/c/Users/<user>/...` in `docs/` (`audit-completeness.md`, `roadmap.md`, `walkthrough/block-01-foundation.md`, `walkthrough/block-02-controller-core.md`) is an intentional sanitized placeholder; never commit real local home paths or internal thread URLs.
