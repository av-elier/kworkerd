# Block CLI — Unified `wrangler`-Style Dev-Loop CLI (`kworkerd`: `init` / `check` / `deploy` / `status` / `tail`)

> **Target release:** `v0.5.0` (branched from `v0.4.0` / `86b63b3` on `feat/kworkerd-cli-dev-loop`).
> **Parallel coordination:** Runs alongside `feat/routes-and-ephemeral-previews` (`spec.route` → `status.url` Gateway API `HTTPRoute` + Ephemeral Stateful Previews). To avoid CRD and code merge conflicts, this block makes **zero changes** to `api/v1alpha1/`, `api/kworkerd.io/`, `charts/kworkerd/`, `internal/controller/`, `cmd/manager/`, `cmd/stager/`, `config/`, or `.github/workflows/release.yml`. `status.url` is read forward-compatibly via `unstructured.Unstructured` (`workerStatusURL`).
> **Protected files:** `.github/workflows/release.yml` is NOT edited in this branch; the exact proposed release-asset diff is documented below for explicit user approval before tagging `v0.5.0`.

## Pre-Plan Probes (Outside Worktree)

All pre-plan probes ran against scratch copies under `C:\Users\Adeli\.t3\userdata\providers\antigravity\ac0a3dfd6dddb20962cecff6ee5fe65e19d3923be20e52c5ab52ff877f7e4c32\antigravity-acp\brain\5ce0e54c-bcfc-4d86-b48a-25aef10ccecd\scratch\probes\`:

| Probe | Transcript Path | Result & Plan Impact |
| :--- | :--- | :--- |
| 1 — Go deps, `oras` creds, `client-go` `portforward`/`spdy`, WSL tools | `...\scratch\probes\probe-01-deps.log` (`exit=0`) | `github.com/gorilla/websocket v1.5.4-0.20250319132907-e064f32e3674`, `github.com/moby/spdystream v0.5.1`, `oras.land/oras-go/v2/registry/remote/credentials`, and `go.yaml.in/yaml/v3 v3.0.4` are already present in the module graph. No TOML parser is present yet. WSL `FedoraLinux-43` has `podman`, `docker`, `kind`, `kubectl`, and `helm`. |
| 2 — `go.yaml.in/yaml/v3` `yaml.Node` re-encode | `...\scratch\probes\probe-02-03-yaml-oci.log` | Re-encoding `examples/oci-app/deploy/worker.yaml` via `yaml.Encoder` dropped 3 of 4 blank lines (`orig_lines=65 new_lines=62`, `orig_blank_lines=4 new_blank_lines=1`). Rejected full re-encoding in favor of byte-surgical span replacement using `yaml.Node` coordinates. |
| 3 — Pure-Go deterministic OCI push + `stager.StageOCI` | `...\scratch\probes\probe-02-03-yaml-oci.log` (Windows) & `probe-03-oci-linux.log` (Linux WSL, `linux_exit=0`) | Sorted PAX tar (`ModTime=0`, `Uid=0`, `Gid=0`, `Mode=0644`/`0755`) + gzip (`BestCompression`, `ModTime=0`, `OS=255`) produced **byte-identical** digests on both Windows and Linux: layer `sha256:b3f6b8a6c4393de4f948f775ae4758665da9c14879fc6cae1279bbd8758ce095`, manifest `sha256:fe067074373ab44c511bba294a08ddf6f31dac7ea62a4d92bbf53f3c86c6c445`. On Linux WSL, `stager.StageOCI` verified and extracted the pushed artifact cleanly (`stage_ok files=3 bytes=202`, `./public` normalized to `public`, `no_bundle:true`). Windows `StageOCI` failed in `os.Root.Rename` on directory move (Linux-only distroless stager invariant). |
| 4 — TOML modules, `client-go` APIs, `kubectl` plugin discovery | `...\scratch\probes\probe-04-toml-k8s-api.log` (`exit=0`) | Both `github.com/BurntSushi/toml v1.6.0` (`go 1.18`, zero transitive deps) and `github.com/pelletier/go-toml/v2 v2.4.3` (`go 1.21.0`, zero transitive deps) are stdlib-only. `portforward.NewOnAddresses`, `spdy.RoundTripperFor`, `credentials.NewStoreFromDocker`, `credentials.NewStore`, and `clientcmd.NewDefaultClientConfigLoadingRules` signatures confirmed. `kubectl plugin list --name-only` discovered `kubectl-kworkerd.bat` cleanly. |
| 5 — Byte-surgical YAML edit via `yaml.Node` `Line`/`Column` | `...\scratch\probes\probe-05-yaml-bytesurgical.log` (`exit=0`) | `node line=23 col=18 style=0` replaced only the `spec.source.oci.reference` span on line 23 (`orig_lines=65 new_lines=65 orig_blank=4 new_blank=4 bytes_diff_only_ref_line=true`). |

*(Full path prefix for `...` above: `C:\Users\Adeli\.t3\userdata\providers\antigravity\ac0a3dfd6dddb20962cecff6ee5fe65e19d3923be20e52c5ab52ff877f7e4c32\antigravity-acp\brain\5ce0e54c-bcfc-4d86-b48a-25aef10ccecd`.)*

---

## Step Plan (`cmd/kworkerd/` + `internal/cli/` + `internal/stager` Read-Only Seam)

### 1. Goals & Non-Negotiable Invariants

- Deliver a single `CGO_ENABLED=0` Go CLI binary `kworkerd` (also runnable as a `kubectl-kworkerd` plugin via symlink/binary name detection on `os.Args[0]`).
- Preserve **every** `kworkerd` security and architectural invariant:
  - Zero bucket credentials required by developers or CI.
  - `@sha256:`-only OCI references in `Worker.spec.source.oci.reference` (never mutable tags).
  - Native `wrangler.json` with `"no_bundle": true`, zero in-cluster `esbuild`, zero `config.capnp` generation.
  - Zero secret values on disk (`.env`/`.dev.vars`/`*.pem`/`*.key` blocked/excluded from OCI layers), in Git, in OCI artifacts, or in stdout/stderr/JSON error output.
  - Single source of truth for Wrangler config validation via `internal/stager` (zero rule drift; `cmd/stager` contract, `ContractVersion=6`, exit codes, and stderr messages stay byte-for-byte unchanged).
  - `gosec` clean, `govulncheck` clean, total coverage `>= 75.0%`, `envtest 1.28.3` & `1.35.0` green.
  - Only **one** new direct Go dependency: `github.com/BurntSushi/toml v1.6.0` (MIT, zero transitive deps, stdlib-only). `k8s.io/client-go/tools/portforward` and `transport/spdy` promote packages already present in the module graph (`gorilla/websocket`, `moby/spdystream`) without adding new external ecosystems.

### 2. Package Layout & Conflict-Free Scope

| Path | Change | Purpose |
| :--- | :--- | :--- |
| `internal/stager/inspect.go` | New | Exported read-only inspection seam reusing existing unexported validators (`stripJSONC`, `parseWranglerJSON`, `checkNoDuplicateKeys`, `allowedTopLevelKeys`, `knownUnsupportedWranglerKeys`, `validateTriggers`, `validateMainField`, `validateAssetsField`, `validateVarsField`, `validCompatibilityDate`, `secrets_store_secrets` floor). Also exports `StripJSONC(raw []byte) ([]byte, error)`, `IsBuildCLIOnlyWranglerKey(k string) bool` (closed subset), `IsAllowedWranglerKey(k string) bool`, and `IsKnownUnsupportedWranglerKey(k string) bool`. Zero changes to `ValidateAndNormalizeConfig` or `cmd/stager`. |
| `internal/stager/inspect_test.go` | New | Parity tests confirming `InspectConfig` agrees 100% with `ValidateAndNormalizeConfig` and never leaks unknown keys or raw canary values. |
| `internal/cli/app.go` | New | Command router (`init`, `check`, `deploy`, `status`, `tail`, `version`, `help`), `kubectl-kworkerd` invocation detection (`os.Args[0]` base stripping `.exe`), exit-code mapping (`0`, `1`, `2`, `10`, `11`, `12`). |
| `internal/cli/wrangler.go` | New | Discovers `wrangler.toml`/`wrangler.json`/`wrangler.jsonc` (rejects ambiguity unless `--config`), parses TOML (`BurntSushi/toml v1.6.0`, sanitized syntax errors + unquoted `time.Time`/`LocalDate` handling) and JSON/JSONC (`stager.StripJSONC` + `UseNumber()` + duplicate-key check), resolves `--env <name>` per Cloudflare Wrangler inheritance rules, checks config via `stager.InspectConfig`, and converts/cleans build-CLI-only keys for `deploy` (refusing to silently strip `secrets`, unsupported runtime bindings, or unknown keys). |
| `internal/cli/init.go` | New | Project inspector (`wrangler.*`, `package.json` hints for Hono/Astro/TS/JS/assets/secrets_store_secrets) + safe confined generator (`os.Root` + `Lstat`, atomic create, refuses overwrite without `--force`) for `deploy/worker.yaml`, optional `Containerfile`, and optional `.github/workflows/kworkerd-release.yml` (pinned to `v0.4.0` SHA `8efcbcecff199c80741dd3af5d7a4496ab16e07e`). |
| `internal/cli/build.go` | New | Pre-bundle builder & temp staging copy: `--dist-dir`, `--skip-build`, `--build-cmd`, or auto-detect (`no_bundle: true` JS passthrough, local `./node_modules/.bin/esbuild`, or `package.json` `scripts.build` via local package manager without network downloads). Excludes and warns on local secret files (`.env`, `.env.*`, `.dev.vars`, `.dev.vars.*`, `*.pem`, `*.key`, `.git`, `node_modules`). Stages normalized `wrangler.json` and runs `stager.CheckBundle` before push. |
| `internal/cli/oci.go` | New | Pure-Go deterministic `FROM scratch` OCI image builder (`PAX` tar sorted lexicographically, zeroed `ModTime`/`Uid`/`Gid`, modes `0644`/`0755`, gzip `BestCompression` `ModTime=0` `OS=255`, `v1.Image` config with `DiffID`, `v1.Manifest`) and pusher via `oras-go/v2` `remote.Repository` (`credentials.NewStore` over `--docker-config` / `$DOCKER_CONFIG/config.json` / `~/.docker/config.json` / `${XDG_RUNTIME_DIR}/containers/auth.json`, custom `--ca-file` TLS >= 1.2, explicit `--plain-http` only, redirect `Authorization` stripping on cross-origin hops). Returns canonical `<registry>@sha256:<64-hex>`. |
| `internal/cli/yamlpin.go` | New | Byte-surgical YAML updater using `go.yaml.in/yaml/v3` `yaml.Node` coordinates to replace only `spec.source.oci.reference` inside the matching `kworkerd.io/...` `Worker` document (handles plain/single/double-quoted styles, multi-doc selection by `--worker-name`, rejects anchors/aliases/block scalars/ambiguous docs, re-parses to verify post-condition, preserves all comments/blank lines/CRLF/LF, atomic temp+rename). |
| `internal/cli/kube.go` | New | Kubeconfig loader (`clientcmd.NewDefaultClientConfigLoadingRules`), unstructured `Worker` client (`kworkerd.io/v1alpha1`, resource `workers`, never writes `status`), forward-compatible `workerStatusURL(u *unstructured.Unstructured) string`, `deploy --apply` (OCI or `--inline`) + `--wait` live progress reporter, `status` table/detail/JSON, and loopback-only (`127.0.0.1`) `client-go` SPDY `port-forward`. |
| `internal/cli/tail.go` | New | Multiplexed `wrangler tail`-style streamer: dynamically watches `Worker` pods (`app.kubernetes.io/managed-by=kworkerd,app.kubernetes.io/component=workerd,app.kubernetes.io/name=<worker>`) to attach/detach `workerd` container log streams across rollouts, emits `initContainer/stage` logs when staging fails/exits non-zero (unless `--stage-logs=false`), watches `events.k8s.io/v1` Events (for Worker and its pods) and `Worker.status` transitions (incl. `WorkerdCrashLoop`, `ContainerOOMKilled`, `RolloutPaused`/`Queued`/`Halted`, `StoreReady`, `status.url`), human-readable prefixed stream + `--json` NDJSON mode, `--since`, `--tail-lines`, `--follow`, `--events`, `--pod`. |
| `internal/cli/*_test.go` | New | Comprehensive unit + fake/envtest tests incl. secret-leak canary tests, deterministic OCI digest & `StageOCI` tests, surgical YAML diff tests, `--env` inheritance matrix, `.env`/`.dev.vars` exclusion, `status.url` forward-compatibility, `tail` dynamic pod pickup & `--json` NDJSON. |
| `cmd/kworkerd/main.go` + `main_test.go` | New | Minimal `main()` calling `cli.Run(os.Args, os.Stdout, os.Stderr)`. |
| `hack/build-cli.sh` + `Makefile` | Modify | `make cli` (local binary) and `make cli-dist` (6-target `CGO_ENABLED=0` matrix: `{linux,darwin,windows}/{amd64,arm64}` + `SHA256SUMS.txt`). |
| `.github/workflows/ci.yml` | Modify | Cross-compile `cmd/kworkerd` check in `build` job; update `PASS1_RE`/`PASS2_TESTS` only in lockstep with `hack/e2e.sh` (byte-for-byte identical per `AGENTS.md`). |
| `test/e2e/cli_test.go` + `hack/e2e.sh` | Modify/New | Live `kind` + `Calico v3.33.1` `TestE2ECLIDevLoop`: `kworkerd check` → `kworkerd deploy` to in-cluster `registry:2` (`--plain-http`) + surgical YAML pin → apply Worker → Ready + HTTP `200` → `kworkerd status` → `kworkerd tail --follow=false` captures logs/events. |
| `docs/site/index.html` + `docs/site/style.css` | Modify | Add compact Developer Workflow (`init → check → deploy → tail`) section strictly adhering to `SPEC-KMD` (`docs/design-system.md`, zero CDN, strict CSP, 0 inline styles/scripts, Light+Dark, A4 print). |
| `README.md`, `docs/business-value.md`, `docs/migration.md`, `docs/development.md`, `docs/install.md`, `docs/roadmap.md`, `examples/oci-app/README.md`, `CHANGELOG.md` (`[Unreleased]`), `docs/walkthrough/README.md` | Modify | Minimal, conflict-resistant additive updates documenting `kworkerd` CLI alongside existing docs. |

### 3. Wrangler `--env` Inheritance Rules (`internal/cli/wrangler.go`)

Matches Cloudflare Wrangler documentation (`developers.cloudflare.com/workers/wrangler/environments/`):

- **Inheritable keys** (kept from top level unless overridden inside `env.<name>`):
  `$schema`, `main`, `compatibility_date`, `compatibility_flags`, `migrations`, `exports`, `triggers`, `assets`, `no_bundle`, `observability`, `account_id`, `workers_dev`, `preview_urls`, `routes`, `route`, `upload_source_maps`, `logpush`.
- **`name`:** if omitted in `env.<name>`, becomes `<top-level-name>-<env>` (validated against `stagercontract.ValidWorkerName` or warned if >50 chars / invalid RFC 1035).
- **Non-inheritable keys** (never inherited from top level; read only from `env.<name>` if present):
  `vars`, `durable_objects`, `kv_namespaces`, `r2_buckets`, `d1_databases`, `queues`, `workflows`, `secrets_store_secrets`, `ratelimits`, plus all runtime/platform/secret keys (`secrets`, `services`, `hyperdrive`, `ai`, `vectorize`, `browser`, `send_email`, `images`, `pipelines`, `vpc_services`, `analytics_engine_datasets`, `dispatch_namespaces`, `mtls_certificates`, `containers`, `worker_loaders`, `tail_consumers`, `site`, `wasm_modules`, `text_blobs`, `data_blobs`, `unsafe`, `version_metadata`, `cloudchamber`).
- **Build/CLI-only keys** (closed allowlist stripped ONLY by `deploy` with explicit key-name-only warning; always flagged by `check`):
  `rules`, `limits`, `dev`, `placement`, `build`, `find_additional_modules`, `tsconfig`, `minify`, `env`, `alias`, `base_dir`, `keep_vars`, `jsx_factory`, `jsx_fragment`, `legacy_env`, `node_compat`, `preserve_file_names`, `compatibility_flag`, `main_module`, `zone_id`, `define`, `workers_dev_domain`, `custom_domains`, `jurisdiction`.
- **Refused in `deploy` (never silently stripped):** `secrets`, all unsupported runtime bindings (`services`, `hyperdrive`, `ai`, etc.), and any unknown top-level key.
- **Unresolved `env`:** if `env` is present and `--env` is omitted, `check` and `deploy` report `env` and instruct passing `--env <name>`.

### 4. Subcommand UX, Flags & Exit Codes

| Subcommand | Core Flags | Exit Codes |
| :--- | :--- | :--- |
| `kworkerd init` | `--dir`, `--name`, `--namespace`, `--store-ref`, `--registry`, `--replicas`, `--inline`, `--containerfile`, `--workflow`, `--force` | `0`, `1` (I/O / exists without `--force`), `2` (usage) |
| `kworkerd check` | `--dir`, `--config`, `--env`, `--worker-name`, `--inline`, `--app-dir-size-limit`, `--bundle-dir`, `--strict`, `--json` | `0`, `1`, `2`, `10` (config/unsupported/`secrets`/missing env), `11` (binding conflict/dup `vars`), `12` (bundle too large) |
| `kworkerd deploy` | `--dir`, `--config`, `--env`, `--worker-name`, `--dist-dir`, `--build-cmd`, `--skip-build`, `--app-dir-size-limit`, `--registry`, `--tag`, `--ca-file`, `--plain-http`, `--docker-config`, `--dry-run`, `--manifest`, `--diff`, `--no-write`, `--apply`, `--inline`, `-n/--namespace`, `--kubeconfig`, `--context`, `--store-ref`, `--replicas`, `--wait`, `--timeout`, `--port-forward`, `--port-forward-port`, `--json` | `0`, `1`, `2`, `10`, `11`, `12` |
| `kworkerd status` | `[worker-name]`, `-n/--namespace`, `-A/--all-namespaces`, `--kubeconfig`, `--context`, `--json` | `0`, `1`, `2` |
| `kworkerd tail` | `<worker-name>`, `-n/--namespace`, `--kubeconfig`, `--context`, `-f/--follow`, `--since`, `--tail-lines`, `--events`, `--stage-logs`, `--pod`, `--json` | `0`, `1`, `2` |

### 5. Security & Error-Sanitization Contract

- **Canary hygiene:** TOML decode errors never echo raw source lines or token values (only fixed message + line/column integers if available). JSON/JSONC errors never echo raw content. Unknown Wrangler keys are never echoed. `vars`/`secrets` values are never logged. Auth headers/passwords from Docker config are never logged or sent across cross-origin redirects.
- **Local secret-file exclusion:** `deploy` refuses/skips `.env`, `.env.*`, `.dev.vars`, `.dev.vars.*`, `*.pem`, `*.key`, `.git`, `node_modules` when packaging the bundle directory (explicit notice by filename only, zero content read).
- **Registry transport:** HTTPS-only by default with TLS `>= 1.2`; `--plain-http` requires explicit opt-in; custom `--ca-file` appends to system pool via bounded non-symlink read (1 MiB cap); `CheckRedirect` strips `Authorization` if any hop leaves the registry origin (and enforces scheme lock, max 10 redirects).
- **Docker config safety:** supports `$DOCKER_CONFIG/config.json`, `~/.docker/config.json`, and `${XDG_RUNTIME_DIR}/containers/auth.json` via `oras-go/v2` `credentials.NewStore`, warning cleanly if a helper fails.
- **Filesystem confinement:** `init`, `check`, and `deploy` OCI packaging use `os.Root` + `Lstat` (with `filepath.Clean` on parent dir per `AGENTS.md`).
- **Flag parser hygiene:** discard default `flag` error output (`fs.SetOutput(io.Discard)`) on sensitive flags so invalid flag values are never echoed verbatim.

### 6. Proposed `.github/workflows/release.yml` Spec (NOT Applied — Awaiting User Approval)

When the user approves editing protected `.github/workflows/release.yml` for `v0.5.0`:
1. Add a `build-cli` step (after `setup-go`, pinned `go-version-file: go.mod`) running `bash hack/build-cli.sh --version "${GITHUB_REF_NAME}" --out dist/cli` to produce 6 `CGO_ENABLED=0` binaries (`kworkerd-{linux,darwin,windows}-{amd64,arm64}` with `.exe` on Windows) plus per-binary SPDX/optional checksums.
2. Copy the 6 CLI binaries into the release assets directory alongside `install.yaml`, `crds.yaml`, `prometheusrule.yaml`, `kworkerd-<ver>.tgz`, and SPDX SBOMs **before** generating `SHA256SUMS.txt` and signing `SHA256SUMS.sigstore.json` (`listed == actual` invariant preserved).
3. Include the 6 binaries in the `gh release create` upload list and update `docs/install.md` with CLI download + `cosign verify-blob` + `sha256sum -c` commands.

### 7. Verification & Acceptance Criteria

1. `inspect_test.go`: `InspectConfig` matches `ValidateAndNormalizeConfig` across all supported/deploy-only/unsupported/unknown/secrets_store_secrets/assets/triggers/vars cases with zero canary leaks.
2. `wrangler_test.go`: TOML/JSON/JSONC discovery & ambiguity rejection, `--env` inheritable vs non-inheritable matrix + `name-<env>`, unquoted TOML dates, sanitized syntax errors, canary leak checks, build-CLI stripping vs runtime-binding refusal.
3. `init_test.go`: Hono/Astro/TS/JS/inline detection, no-overwrite-without-`--force`, symlink refusal, generated `worker.yaml` parses and passes CRD regex checks.
4. `build_test.go` + `oci_test.go`: `--dist-dir` / `--skip-build` / `--build-cmd` / auto-detect, `.env`/`.dev.vars` exclusion, identical `@sha256:` across repeated runs & file creation order, symlink rejection, custom CA TLS, `--plain-http`, redirect `Authorization` strip, `StageOCI` compatibility (Linux WSL).
5. `yamlpin_test.go`: preserves comments, blank lines, CRLF/LF, single/double quotes; handles multi-doc selection by `--worker-name`; rejects ambiguous docs, anchors/aliases, and block scalars; atomic write.
6. `kube_test.go` + `tail_test.go`: `status.url` forward-compatibility (present & absent), `deploy --apply` (OCI + `--inline`), `deploy --wait` status transitions, `status` table/detail/JSON, `tail` dynamic pod pickup across rollouts, `stage` failure log dump, Events, status transitions, `--json` NDJSON.
7. Mutation testing (outside worktree, one at a time): at least 1 killed mutation per acceptance criterion above.
8. Static & test matrix: `gofmt -l .`, `hack/lint.sh` (incl. `gosec`), `govulncheck ./...`, `hack/coverage.sh` (`>= 75.0%`), `ENVTEST_K8S_VERSION=1.28.3 hack/test.sh`, `ENVTEST_K8S_VERSION=1.35.0 hack/test.sh`, `hack/build-cli.sh` cross-compile (all 6 targets).
9. Live `kind` + `Calico v3.33.1` e2e (`TestE2ECLIDevLoop`) + `mistral-5-0-flash` review of e2e plan and results.
10. Whole-doc contradiction sweep + `docs/site/` strict-CSP check (0 inline `style=`, `<style>`, inline `<script>`, `on*=`, `element.style.`, external URLs/CDNs).
