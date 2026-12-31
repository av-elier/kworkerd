# Block CLI — Unified `wrangler`-Style Dev-Loop CLI (`kworkerd`: `init` / `check` / `deploy` / `status` / `tail`)

> **Target release:** `v0.5.0` (branched from `v0.4.0` / `86b63b3` on `feat/kworkerd-cli-dev-loop`).
> **Parallel coordination:** Runs alongside `feat/routes-and-ephemeral-previews` (`spec.route` → `status.url` Gateway API `HTTPRoute` + Ephemeral Stateful Previews). To avoid CRD and code merge conflicts, this block makes **zero changes** to `api/v1alpha1/`, `api/kworkerd.io/`, `charts/kworkerd/`, `internal/controller/`, `cmd/manager/`, `cmd/stager/`, `config/`, `docs/api-reference.md`, or `.github/workflows/release.yml`. `status.url` is read forward-compatibly via `unstructured.Unstructured` (`workerStatusURL`).
> **Protected files:** `.github/workflows/release.yml` is NOT edited in this branch; the exact proposed release-asset diff is documented in §6 for explicit user approval before tagging `v0.5.0`.
> **Plan revision:** r2 (addresses all findings from r1 plan reviews of commit `5b0c977` — see review tables below).

## Pre-Plan Probes (Outside Worktree)

All pre-plan probes ran against scratch copies under `/c/Users/<user>/.t3/userdata/providers/antigravity/<account-hash>/antigravity-acp/brain/<conversation-id>/scratch/probes/` (sanitized placeholder prefix; exact logs preserved locally outside the repository):

| Probe | Transcript File (under `<scratch>/probes/`) | Result & Plan Impact |
| :--- | :--- | :--- |
| 1 — Module cache, `oras` creds, `client-go` `portforward`/`spdy`, WSL tools | `probe-01-deps.log` (`exit=0`) | `oras.land/oras-go/v2/registry/remote/credentials` and `go.yaml.in/yaml/v3 v3.0.4` are already present. `k8s.io/client-go/tools/portforward` and `transport/spdy` promote `k8s.io/streaming`, `github.com/gorilla/websocket`, and `github.com/moby/spdystream` into `go.mod`/`go.sum` (not currently in `go.sum` at HEAD). No TOML parser is present. WSL `FedoraLinux-43` has `podman`, `docker`, `kind`, `kubectl`, and `helm`. |
| 2 — `go.yaml.in/yaml/v3` `yaml.Node` re-encode | `probe-02-03-yaml-oci.log` | Re-encoding `examples/oci-app/deploy/worker.yaml` via `yaml.Encoder` dropped 3 of 4 blank lines (`orig_lines=65 new_lines=62`, `orig_blank_lines=4 new_blank_lines=1`). Rejected full re-encoding in favor of byte-surgical span replacement via `yaml.Node` coordinates. |
| 3 — Pure-Go deterministic OCI push + `stager.StageOCI` | `probe-02-03-yaml-oci.log` (Windows) & `probe-03-oci-linux.log` (Linux WSL, `linux_exit=0`) | Sorted PAX tar (`ModTime=0`, `Uid=0`, `Gid=0`, `Mode=0644`/`0755`) + gzip (`BestCompression`, `ModTime=0`, `OS=255`) produced **byte-identical** digests on both Windows and Linux: layer `sha256:b3f6b8a6c4393de4f948f775ae4758665da9c14879fc6cae1279bbd8758ce095`, manifest `sha256:fe067074373ab44c511bba294a08ddf6f31dac7ea62a4d92bbf53f3c86c6c445`. On Linux WSL, `stager.StageOCI` verified and extracted the pushed artifact cleanly (`stage_ok files=3 bytes=202`, `./public` normalized to `public`, `no_bundle:true`). Windows `StageOCI` failed in `os.Root.Rename` on directory move (Linux-only distroless stager; `StageOCI` round-trip test skips on Windows and runs strictly in Linux WSL/CI). |
| 4 — TOML modules, `client-go` APIs, `kubectl` plugin discovery | `probe-04-toml-k8s-api.log` (`exit=0`) | `github.com/BurntSushi/toml v1.6.0` (`go 1.18`, zero transitive deps, MIT) and `github.com/pelletier/go-toml/v2 v2.4.3` (`go 1.21.0`, zero transitive deps) are stdlib-only. `portforward.NewOnAddresses`, `spdy.RoundTripperFor`, `credentials.NewStoreFromDocker`, `credentials.NewStore`, and `clientcmd.NewDefaultClientConfigLoadingRules` signatures confirmed. `kubectl plugin list --name-only` discovered `kubectl-kworkerd.bat` cleanly. |
| 5 — Byte-surgical YAML edit via `yaml.Node` `Line`/`Column` | `probe-05-yaml-bytesurgical.log` (`exit=0`) | `node line=23 col=18 style=0` replaced only the `spec.source.oci.reference` span on line 23 (`orig_lines=65 new_lines=65 orig_blank=4 new_blank=4 bytes_diff_only_ref_line=true`). |
| 6 — `BurntSushi/toml v1.6.0` edge cases | `probe-06-toml.log` (`exit=0`) | `toml.ParseError` fields are `{Message, Usage, Position{Line, Col}, LastKey}` (no `Key` field). Duplicate `[vars]` key reports `LastKey="vars.FOO"`, `Message="Key 'vars.FOO' has already been defined."` (allows exit `11` vs exit `10` elsewhere without ever printing `LastKey` or `ErrorWithPosition`/`ErrorWithUsage`). Unquoted `compatibility_date = 2026-12-17` decodes as `time.Time` (must format midnight dates as `"YYYY-MM-DD"`). `[[secrets_store_secrets]]` decodes as `[]map[string]any` (must JSON-round-trip to `[]any` before `stager.InspectConfig`). `9007199254740993` preserves full `int64` precision. |
| 7a — `oras-go/v2` `credentials.NewStore` missing helper | `probe-07a-oras-creds.log` (`exit=0`) | With `"credsStore":"definitely-missing-helper-xyz"`, `store.Get("127.0.0.1:5000")` failed **even though a static `auths["127.0.0.1:5000"]` entry existed**. Therefore `oci.go` must parse static `auths` first (reusing `stager`'s strict dockerconfig parser) and consult `credentials.NewStore` only when no static entry matches and helpers are enabled. |
| 7b — Live `docker.io/library/registry:2` push (WSL Podman, `--network host`) | `probe-07b-reg2.log` (`exit=0`) | Both digest-only manifest push (`PushReference(..., string(mfDesc.Digest))`) and tagged push (`PushReference(..., "v1")`) succeeded against real `registry:2` with identical digest `sha256:c1d50f8ea6b8ce3db5a8bcba2d5196a8be59d4072e2040b2e2e61d71eea4f9e5`. |
| 8 — `events.k8s.io/v1` vs `core/v1` Event structs | `probe-08-events-api.log` (`exit=0`) | `kworkerd-controller` emits `events.k8s.io/v1` (`Regarding`, `Note`, `EventTime`), while kubelet/scheduler emit `core/v1` (`InvolvedObject`, `Message`, `LastTimestamp`). `tail.go` watches both APIs and deduplicates. |

---

## Step Plan (`cmd/kworkerd/` + `internal/cli/` + `internal/stager` Read-Only Seam)

### 1. Goals, Dependencies & Non-Negotiable Invariants

- Deliver a single `CGO_ENABLED=0` Go CLI binary `kworkerd` (also runnable as a `kubectl-kworkerd` plugin via symlink/binary name detection on `os.Args[0]` base name stripping `.exe`).
- Preserve **every** `kworkerd` security and architectural invariant:
  - Zero bucket credentials required by developers or CI.
  - `@sha256:`-only OCI references in `Worker.spec.source.oci.reference` (never mutable tags).
  - Native `wrangler.json` with `"no_bundle": true`, zero in-cluster `esbuild`, zero `config.capnp` generation.
  - Zero secret values on disk (local secret files excluded from OCI layers), in Git, in OCI artifacts, or in stdout/stderr/JSON error output.
  - Single source of truth for Wrangler config validation via `internal/stager` (zero rule drift; `cmd/stager` contract, `ContractVersion=6`, exit codes, and stderr messages stay byte-for-byte unchanged).
  - `gosec` clean, `govulncheck` clean, total coverage `>= 75.0%`, `envtest 1.28.3` & `1.35.0` green.
- **Exact `go.mod`/`go.sum` delta:**
  - **1 new direct dependency:** `github.com/BurntSushi/toml v1.6.0` (MIT, stdlib-only, zero transitive deps).
  - **3 indirect dependencies promoted from `k8s.io/client-go v0.37.0`** (for native pure-Go `portforward` + `spdy`, avoiding a runtime `kubectl` binary dependency): `k8s.io/streaming`, `github.com/gorilla/websocket`, and `github.com/moby/spdystream`.
  - Verify `make verify-deps` (`sigs.k8s.io/controller-runtime v0.25.3`) and `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...` immediately after `go mod tidy`. Note that `Containerfile`'s `kworkerd-manager` and `kworkerd-stager` binaries do **not** import `internal/cli`, so runtime images stay completely unaffected.

### 2. Execution Order

1. **Pre-plan probes** (done — Probes 1–8 above) & **r2 focused plan re-reviews** (`mistral-5-0-flash`, `mistral-5-0-nano`, `gemini-4-neon`).
2. **`internal/stager` seams + `go.mod`:** add `internal/stager/inspect.go` + `inspect_test.go`, export reusable OCI registry transport/auth helper from `internal/stager/auth.go`/`oci.go` (preserving `cmd/stager` byte-for-byte), add `github.com/BurntSushi/toml v1.6.0`, run `go mod tidy`, `make verify-deps`, and `govulncheck ./...`.
3. **`internal/cli/*` + `cmd/kworkerd` + unit/fake/envtest suites:** implement `app.go`, `wrangler.go`, `init.go`, `build.go`, `oci.go`, `yamlpin.go`, `kube.go`, `tail.go`, `cmd/kworkerd/main.go` with injectable test seams and coverage targets (`internal/cli >= 75%`, `cmd/kworkerd >= 70%`).
4. **Build scripts & CI:** add `hack/build-cli.sh`, update `Makefile` (`cli`, `cli-dist`), update `.github/workflows/ci.yml` `build` job to cross-compile `linux`/`darwin`/`windows` for `cmd/kworkerd` (plus `actionlint` & `shellcheck`).
5. **Live `kind` e2e:** add `test/e2e/cli_test.go` (`TestE2ECLIDevLoop`), update `PASS1_RE` byte-identically in both `.github/workflows/ci.yml` and `hack/e2e.sh`, write/review e2e plan (`mistral-5-0-flash`), run live `kind` + `Calico v3.33.1`, review e2e results (`mistral-5-0-flash`).
6. **Docs, landing page, examples & close-out:** conflict-free edits to `docs/site/`, `README.md`, `CHANGELOG.md`, `docs/roadmap.md`, `docs/business-value.md`, `docs/migration.md`, `docs/development.md`, `docs/install.md` (incl. CLI-user RBAC), `examples/oci-app/README.md`, mutation testing (outside worktree), Helium `xhigh` implementation review (+ focused re-review if triggered), whole-doc contradiction sweep, and Neon PM review.

### 3. Package Layout & Conflict-Free Scope

| Path | Change | Purpose |
| :--- | :--- | :--- |
| `internal/stager/inspect.go` | New | Read-only config inspection seam reusing existing unexported validators (`stripJSONC`, `parseWranglerJSON`, `checkNoDuplicateKeys`, `allowedTopLevelKeys`, `knownUnsupportedWranglerKeys`, `validateTriggers`, `validateMainField`, `validateAssetsField`, `validateVarsField`, `validCompatibilityDate`, `secrets_store_secrets` floor). Exports `InspectConfig`, `ConfigReport`, `ConfigFinding`, `StripJSONC`, `IsAllowedWranglerKey`, and `IsKnownUnsupportedWranglerKey`. **Does NOT export CLI deploy-strip policy** (kept in `internal/cli`). Zero changes to `ValidateAndNormalizeConfig` or `cmd/stager`. |
| `internal/stager/oci_client.go` | New (thin export) | Exports `NewOCIRepositoryWithOptions` (reusing `originGuardTransport`, `validateWWWAuthenticate`, `allowedBearerRealm`, built-in Docker Hub & GitLab `/jwt/auth` rules, `--allowed-bearer-realms`, custom CA TLS >= 1.2, `CheckRedirect` `Authorization` stripping on cross-origin hops) and `ParseDockerConfigStatic` / `NormalizeLookupHost` (reusing `auth.go`'s strict static `.dockerconfigjson` parser without executing helpers). Zero behavior change to `StageOCI`. |
| `internal/stager/inspect_test.go` | New | Parity tests proving `InspectConfig` agrees 100% with `ValidateAndNormalizeConfig`, plus canary-leak tests and `NewOCIRepositoryWithOptions` realm-validation reuse tests. |
| `internal/cli/app.go` | New | Router (`init`, `check`, `deploy`, `status`, `tail`, `version`, `help`), `kubectl-kworkerd` detection (`os.Args[0]` base stripping `.exe`), `fs.SetOutput(io.Discard)` on all flagsets (sensitive flag values never echoed), global `clientcmd` override flag mapping (`--kubeconfig`, `--context`, `-n`/`--namespace`, `-s`/`--server`, `--token`, `--user`, `--cluster`, `--as`, `--certificate-authority`, `--insecure-skip-tls-verify`), usage note that `kubectl` global flags must follow the plugin name, flag mutual-exclusion validator, and exit codes (`0`, `1`, `2`, `10`, `11`, `12`). |
| `internal/cli/wrangler.go` | New | Discovers `wrangler.toml`/`wrangler.json`/`wrangler.jsonc` (rejects ambiguity unless `--config`), parses TOML (`BurntSushi/toml v1.6.0`: maps dup `vars.*` → exit `11`, other dup/parse errors → exit `10`, never prints `LastKey`/`ErrorWithPosition`/`ErrorWithUsage`, converts midnight `time.Time` at `compatibility_date` to `"YYYY-MM-DD"`, JSON-round-trips decoded map so `[[table]]` becomes `[]any` and `int64` stays exact) and JSON/JSONC (`stager.StripJSONC` + `UseNumber()` + duplicate-key check), resolves `--env <name>` (hard error exit `2` if `<name>-<env>` fails `stagercontract.ValidWorkerName` unless `--worker-name` overrides), owns the **20-key CLI build-only strip allowlist** (parity-tested against `stager.IsKnownUnsupportedWranglerKey` and `!stager.IsAllowedWranglerKey`), and validates raw and post-strip configs via `stager.InspectConfig`. |
| `internal/cli/init.go` | New | Project inspector (`wrangler.*`, `package.json` hints for Hono/Astro/TS/JS/assets/`secrets_store_secrets`) + safe confined generator (`os.Root` + `Lstat` + `filepath.Clean`, atomic create, refuses overwrite without `--force`, validates `--namespace`/`--store-ref`/`--registry`, pre-checks parent dirs & all targets) for `deploy/worker.yaml` (unconditionally omits `spec.runtime.replicas` unless `--replicas` explicitly passed), optional `Containerfile`, and optional `.github/workflows/kworkerd-release.yml` (pinned to `v0.4.0` SHA `8efcbcecff199c80741dd3af5d7a4496ab16e07e`). |
| `internal/cli/build.go` | New | Injectable `cmdRunner` interface. Modes: `--dist-dir` (copy into temp dir), `--skip-build` (use existing `no_bundle: true` JS dir), `--build-cmd <cmd>` (explicit user command; `#nosec G204` documented), or `--auto-build` (opt-in local `./node_modules/.bin/esbuild` — passing `tsconfig` if present — or `package.json` `scripts.build` via local package manager without network download; **never runs repo scripts silently without `--auto-build` or `--build-cmd`**). If `no_bundle: true` and `main` is already `.js`/`.mjs`, copies directly with zero shell exec. Notes if `define`/`alias` exist and `--build-cmd`/`--auto-build` was not run. Excludes (case-insensitive basename/segment match, warning by name only, zero content read): `.env`, `.env.*`, `.dev.vars`, `.dev.vars.*`, `.npmrc`, `.netrc`, `.ssh/`, `.aws/`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `credentials.json`, `.git`, `node_modules`. Stages canonical `wrangler.json`, enforces tar-stream overhead margin against `appDirSizeLimit`, and runs `stager.CheckBundle` before push. |
| `internal/cli/oci.go` | New | Pure-Go deterministic `FROM scratch` OCI builder (`PAX` tar sorted lexicographically, zeroed `ModTime`/`Uid`/`Gid`, modes `0644`/`0755`, gzip `BestCompression` `ModTime=0` `OS=255`, `v1.Image` config with `DiffID` — noted as OCI-compliance only, unverified by `StageOCI` — and `v1.Manifest`). Rejects symlinks, non-regular files, and bundles whose **uncompressed tar stream size** exceeds `appDirSizeLimit` (exit `12`). Pushes via `stager.NewOCIRepositoryWithOptions` (inheriting full `originGuardTransport` + `validateWWWAuthenticate` + `allowedBearerRealm` + bounded non-symlink `--ca-file` read (1 MiB cap) with TLS >= 1.2 + scheme-lock/max-10-redirects + `--allowed-bearer-realms` + cross-origin redirect `Authorization` strip!). Refuses sending credentials over `--plain-http` unless target host is loopback (`127.0.0.1`, `localhost`, `[::1]`) or `--allow-insecure-http-creds` is passed. Reads Docker/Podman creds: `$DOCKER_CONFIG/config.json` → `~/.docker/config.json` → `${XDG_RUNTIME_DIR}/containers/auth.json`; static `auths` checked FIRST via `stager.ParseDockerConfigStatic`, falling back to `credentials.NewStore` only when no static entry matches and `--no-credential-helpers` is false (warning cleanly on missing/failing helper). Always pushes by digest (`Manifests().PushReference(..., string(mfDesc.Digest))`); when `--tag <tag>` is set, also pushes tag ref (protects against registries that GC untagged manifests). Supports `--pin-registry <host>` for port-forward push→in-cluster pull workflows. |
| `internal/cli/yamlpin.go` | New | Byte-surgical YAML updater using `go.yaml.in/yaml/v3` `yaml.Node` coordinates to replace only `spec.source.oci.reference` inside the matching `kworkerd.io/...` `Worker` document (handles plain/single/double-quoted styles, multi-doc selection by `--worker-name`, rejects anchors/aliases/block scalars/ambiguous docs, re-parses to verify post-condition, preserves all comments/blank lines/CRLF/LF, atomic temp+rename). |
| `internal/cli/kube.go` | New | Injectable `kubernetes.Interface`, `dynamic.Interface`, and `pfRunner` interfaces. Standard `clientcmd` loader honoring all mapped override flags. Unstructured `Worker` client (`kworkerd.io/v1alpha1`, resource `workers`; **never writes `status`**). Forward-compatible `workerStatusURL(u *unstructured.Unstructured) string`. `deploy --apply` uses **Server-Side Apply with `fieldManager="kworkerd-cli"`** (never `kworkerd`), **never sets `ForceOwnership` unless `--force-conflicts`** (names conflicting managers on conflict), warns on Argo CD (`argocd.argoproj.io/tracking-id`) / Flux (`kustomize.toolkit.fluxcd.io/name`, `helm.toolkit.fluxcd.io/name`) tracking annotations, **omits `spec.runtime.replicas` unless `--replicas` is explicitly passed** (and uses the `/scale` subresource for replica changes on existing Workers!). `deploy --apply --dry-run` uses **server-side dry-run** (`DryRun: ["All"]`) so CRD CEL immutability checks fire. `--inline` embeds single-file ESM JS (`<= 64 KiB` UTF-8) + optional `wranglerJson` (`<= 16 KiB` UTF-8), rejects `assets`. `--wait` prints live status transitions and `status.url` if present. `--port-forward` picks a `Ready` non-terminating pod via `workerd` label selector, targets pod port `8787`, binds strictly `127.0.0.1`, and re-resolves across rollouts/disconnects. |
| `internal/cli/tail.go` | New | Injectable `logOpener` + fake `kubernetes.Interface`/`dynamic.Interface`. Watches pods (`app.kubernetes.io/managed-by=kworkerd,app.kubernetes.io/component=workerd,app.kubernetes.io/name=<worker>`) attaching/detaching `workerd` container logs dynamically across rollouts; emits `initContainer/stage` logs on staging failure/non-zero exit (unless `--stage-logs=false`); watches **both `events.k8s.io/v1` (controller) AND `core/v1` (kubelet/scheduler)** Events for the Worker and its pods (deduped by `UID+reason+message+second`); watches `Worker.status` transitions (`WorkerdCrashLoop`, `ContainerOOMKilled`, `RolloutPaused`/`Queued`/`Halted`, `StoreReady`, `InputsReady`, `status.url`). Human-readable prefixed lines + `--json` NDJSON. |
| `internal/cli/*_test.go` | New | Unit + fake/envtest tests (shared `TestMain` control plane if `envtest` is used). Coverage targets: `internal/cli >= 75%`, `cmd/kworkerd >= 70%`. |
| `cmd/kworkerd/main.go` + `main_test.go` | New | Minimal `main()` calling `cli.Run(os.Args, os.Stdout, os.Stderr)`. |
| `hack/build-cli.sh` + `Makefile` | Modify | `make cli` (local binary) and `make cli-dist` (`CGO_ENABLED=0` 6-target matrix `{linux,darwin,windows}/{amd64,arm64}` + standalone `SHA256SUMS.txt`). |
| `.github/workflows/ci.yml` | Modify | Cross-compile `cmd/kworkerd` for `linux`/`darwin`/`windows` in `build` job; add `TestE2ECLIDevLoop` to `PASS1_RE` in exact byte-for-byte lockstep with `hack/e2e.sh` (`PASS2_TESTS` untouched and byte-identical). |
| `test/e2e/cli_test.go` + `hack/e2e.sh` | New/Modify | Live `kind` + `Calico v3.33.1` `TestE2ECLIDevLoop` (host-push → in-cluster-pull via `--pin-registry`, see §7). |
| `docs/site/index.html` + `docs/site/style.css` | Modify | **Merge-conflict-isolated:** insert ONE self-contained `<section id="cli">` (`§03B // DEVELOPER WORKFLOW CLI`) right after `#quickstart` without renumbering `§01..§05` or editing Hero `STATUS:`/`Honesty Plaque`/`§05` cards; add ONE fenced CSS block at the bottom of `style.css`. Strict `SPEC-KMD` / CSP compliance. |
| `README.md`, `docs/business-value.md`, `docs/migration.md`, `docs/development.md`, `docs/install.md`, `docs/roadmap.md`, `examples/oci-app/README.md`, `CHANGELOG.md`, `docs/walkthrough/README.md` | Modify | **Merge-conflict-isolated:** `CHANGELOG.md` strictly under `### CLI (\`kworkerd\`)` in `## [Unreleased]`; `docs/roadmap.md` updates lines `101` and `159` (`dropped in v0.4.0; delivered in v0.5.0`) without touching Block 14/routes rows; `docs/install.md` documents CLI-user RBAC (`workers` get/list/watch/create/patch, `workers/scale` patch, `pods` get/list/watch, `pods/log` get, `pods/portforward` create, `events` get/list/watch in both `""` and `events.k8s.io`); `docs/api-reference.md` stays untouched. |

### 4. Wrangler `--env` Inheritance & Build-Key Policy (`internal/cli/wrangler.go`)

Matches Cloudflare Wrangler rules (`developers.cloudflare.com/workers/wrangler/environments/`):

- **Inheritable keys** (kept from top level unless overridden inside `env.<name>`): `$schema`, `main`, `compatibility_date`, `compatibility_flags`, `migrations`, `exports`, `triggers`, `assets`, `no_bundle`, `observability`, `account_id`, `workers_dev`, `preview_urls`, `routes`, `route`, `upload_source_maps`, `logpush`.
- **`name`:** if omitted in `env.<name>`, becomes `<top-level-name>-<env>`. Both `check` and `deploy` **hard-fail with exit `2`** if the derived name fails `stagercontract.ValidWorkerName` (unless overridden via `--worker-name`).
- **Non-inheritable keys** (never inherited from top level; read only from `env.<name>` if present): `vars`, `durable_objects`, `kv_namespaces`, `r2_buckets`, `d1_databases`, `queues`, `workflows`, `secrets_store_secrets`, `ratelimits`, plus all runtime/platform/secret/semantic keys (`secrets`, `jurisdiction`, `compatibility_flag`, `node_compat`, `main_module`, `services`, `hyperdrive`, `ai`, `vectorize`, `browser`, `send_email`, `images`, `pipelines`, `vpc_services`, `analytics_engine_datasets`, `dispatch_namespaces`, `mtls_certificates`, `containers`, `worker_loaders`, `tail_consumers`, `site`, `wasm_modules`, `text_blobs`, `data_blobs`, `unsafe`, `version_metadata`, `cloudchamber`).
- **Build/CLI-only keys (20 keys, closed allowlist owned by `internal/cli`):** `rules`, `limits`, `dev`, `placement`, `build`, `find_additional_modules`, `tsconfig`, `minify`, `env`, `alias`, `base_dir`, `keep_vars`, `jsx_factory`, `jsx_fragment`, `legacy_env`, `preserve_file_names`, `zone_id`, `define`, `workers_dev_domain`, `custom_domains`.
  - **`check` (default, non-strict):** emits `[WARN]` naming each key and noting `deploy` strips it (exit `0` if no errors).
  - **`check --strict`:** escalates build/CLI-only key warnings (and deploy-only key warnings when applicable) to `[ERROR]` (exit `10`).
  - **`deploy`:** strips these 20 keys with explicit key-name-only warnings, then runs `stager.InspectConfig` + `stager.CheckBundle` on the stripped output.
- **Refused in both `check` and `deploy` (always exit `10`, never silently stripped):** `secrets`, `jurisdiction`, `compatibility_flag`, `node_compat`, `main_module`, all unsupported runtime bindings (`services`, `hyperdrive`, `ai`, etc.), and any unknown top-level key (name hidden!).
- **Unresolved `env`:** if top-level `env` exists and `--env` is omitted, `check` fails with exit `10` (naming `env` and hinting `--env <name>`), and `deploy` fails with exit `2` (usage: `--env <name>` required when config defines `env`).
- **TOML scalar handling:** unquoted midnight `time.Time` at `compatibility_date` serializes as `"YYYY-MM-DD"`; non-string `compatibility_date` (including timestamps with non-zero time) fails exit `10`. `vars` permits JSON scalars/objects (preserving `int64` precision such as `9007199254740993`, matching `stager`'s `TestStageInlineOverwritesRequiredFieldsAndPreservesNumber`).

### 5. Subcommand Flags, Exclusion Matrix, Exit Codes & `--json` Schemas

| Subcommand | Core Flags | Exit Codes |
| :--- | :--- | :--- |
| `kworkerd init` | `--dir`, `--name`, `--namespace`, `--store-ref`, `--registry`, `--replicas`, `--inline`, `--containerfile`, `--workflow`, `--force` | `0`, `1` (I/O / exists without `--force`), `2` (usage) |
| `kworkerd check` | `--dir`, `--config`, `--env`, `--worker-name`, `--inline`, `--app-dir-size-limit`, `--bundle-dir`, `--strict`, `--json` | `0`, `1`, `2` (usage / invalid `<name>-<env>`), `10` (config / refused key / `secrets` / unresolved `env` / `--strict` warning), `11` (binding conflict / dup `vars`), `12` (bundle too large) |
| `kworkerd deploy` | `--dir`, `--config`, `--env`, `--worker-name`, `--dist-dir`, `--build-cmd`, `--auto-build`, `--skip-build`, `--app-dir-size-limit`, `--registry`, `--pin-registry`, `--tag`, `--ca-file`, `--allowed-bearer-realms`, `--plain-http`, `--allow-insecure-http-creds`, `--docker-config`, `--no-credential-helpers`, `--dry-run`, `--manifest`, `--diff`, `--no-write`, `--apply`, `--force-conflicts`, `--inline`, `--store-ref`, `--replicas`, `--wait`, `--timeout`, `--port-forward`, `--port-forward-port`, `--json`, plus clientcmd flags (`-n/--namespace`, `--kubeconfig`, `--context`, `-s/--server`, `--token`, `--user`, `--cluster`, `--as`, `--certificate-authority`, `--insecure-skip-tls-verify`) | `0`, `1` (I/O / registry / timeout / `Degraded`/`Suspended`/`Purging` on `--wait`), `2` (usage / flag conflict / missing `--env` / invalid `<name>-<env>`), `10`, `11`, `12` (incl. mapped stager failure observed during `--wait`) |
| `kworkerd status` | `[worker-name]`, `-A/--all-namespaces`, `--json`, plus clientcmd flags | `0`, `1`, `2` (incl. `-A` combined with `[worker-name]`) |
| `kworkerd tail` | `<worker-name>`, `-f/--follow`, `--since`, `--tail-lines`, `--events`, `--stage-logs`, `--pod`, `--json`, plus clientcmd flags | `0`, `1`, `2` |

**Flag mutual-exclusion rules (exit `2`):**
- `--inline` conflicts with: `--registry`, `--pin-registry`, `--tag`, `--dist-dir`, `--build-cmd`, `--auto-build`, `--ca-file`, `--allowed-bearer-realms`, `--plain-http`, `--allow-insecure-http-creds`, `--docker-config`, `--no-credential-helpers`.
- `--inline` requires `--apply` (or `--manifest` / `--dry-run` to render YAML).
- `--build-cmd`, `--auto-build`, `--dist-dir`, and `--skip-build` are mutually exclusive.
- `--apply` conflicts with `--no-write`.
- `--diff` requires `--manifest` (or default `deploy/worker.yaml` in GitOps mode; conflicts with `--inline` without `--manifest`).
- `--wait` and `--port-forward` require `--apply` and conflict with `--dry-run`.
- `--apply --dry-run` runs Kubernetes **server-side dry-run** (`DryRun: ["All"]`) against the API server (no mutation).
- `--allow-insecure-http-creds` requires `--plain-http`.
- `status -A` conflicts with a positional `[worker-name]`.

**`--json` schemas:**
- `check --json`: `{"ok":bool,"workerName":string,"env":string,"configFile":string,"compatibilityDate":string,"bundleChecked":bool,"files":int,"bytes":int64,"warnings":[{"code":string,"key":string,"message":string,"hint":string}],"errors":[{"code":string,"key":string,"message":string,"hint":string}]}` (zero unknown keys or values).
- `deploy --json`: `{"mode":"gitops|apply|inline|dry-run","workerName":string,"namespace":string,"digest":string,"reference":string,"pushedReference":string,"manifestPath":string,"strippedKeys":[string],"excludedSecretFiles":[string],"phase":string,"ready":string,"url":string,"portForwardUrl":string}`.
- `status --json`: array (list) or object (single): `{"name":string,"namespace":string,"phase":string,"ready":string,"replicas":int32,"desiredReplicas":int32,"readyReplicas":int32,"channel":string,"source":string,"url":string,"storeName":string,"storeUID":string,"bucketPrefix":string,"serviceName":string,"workerdImage":string,"conditions":[{"type":string,"status":string,"reason":string,"message":string}],"age":string}`.
- `tail --json` (NDJSON, one object per line): `{"ts":string,"source":"workerd|stage|event|status","pod":string,"container":string,"eventApi":string,"type":string,"reason":string,"phase":string,"url":string,"message":string}`.

### 6. Proposed `.github/workflows/release.yml` Spec (NOT Applied — Awaiting User Approval)

When the user approves editing protected `.github/workflows/release.yml` for `v0.5.0`:
1. Add a SHA-pinned `actions/setup-go` step (`go-version-file: go.mod`) to the `build` job (not currently present in `release.yml`).
2. Run `bash hack/build-cli.sh --dist --version "${TAG}" --out "${RUNNER_TEMP}/cli-dist"` (using validated `env.TAG` from `steps.meta.outputs.tag`, matching `release.yml`'s convention) to cross-compile the 6 `CGO_ENABLED=0` binaries (`kworkerd-{linux,darwin,windows}-{amd64,arm64}`, `.exe` on Windows).
3. Copy **only the 6 CLI binaries** (excluding `hack/build-cli.sh`'s standalone `SHA256SUMS.txt`) into `${RUNNER_TEMP}/release-assets/`.
4. Append all 6 binary filenames to the explicit `LC_ALL=C sha256sum ... > SHA256SUMS.txt` invocation (`release.yml:252-261`) **before** `cosign sign-blob` so the `listed == actual` and `sha256sum -c` checks (`release.yml:316-367`) stay green (`softprops/action-gh-release` automatically uploads `${{ runner.temp }}/release-assets/*`).
5. Update `docs/install.md` with CLI download, `cosign verify-blob`, and `sha256sum -c` commands.

### 7. Verification & Acceptance Criteria

1. `internal/stager/inspect_test.go`: `InspectConfig` agrees 100% with `ValidateAndNormalizeConfig` (incl. `secrets_store_secrets` floor, `assets`, `triggers`, `vars`, canary leaks); `NewOCIRepositoryWithOptions` enforces `originGuardTransport` + `validateWWWAuthenticate` + `allowedBearerRealm` parity.
2. `internal/cli/wrangler_test.go`: TOML/JSON/JSONC discovery & ambiguity, `--env` inheritance matrix, `<name>-<env>` invalid/over-50 hard exit `2`, unquoted `compatibility_date` `time.Time`, `[[table]]` JSON round-trip, dup `vars` → `11` vs other dup → `10`, sanitized `ParseError` canary test, 20-key strip-list parity against `stager` + full `strip-then-InspectConfig` pipeline, refusal of `secrets`/`jurisdiction`/`compatibility_flag`/`node_compat`/`main_module`/runtime bindings/unknown keys, `--strict` semantics.
3. `internal/cli/init_test.go`: Hono/Astro/TS/JS/inline detection, no-overwrite without `--force`, symlink refusal, generated `worker.yaml` validated against real CRD schema (`envtest`) + `yamlpin` round-trip.
4. `internal/cli/build_test.go` + `oci_test.go`: `--dist-dir`/`--skip-build`/`--build-cmd`/`--auto-build` (never silently executes repo scripts), extended secret-file denylist (`.env`, `.dev.vars`, `.npmrc`, `.netrc`, `.ssh/`, `.aws/`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `credentials.json`), tar-overhead size-limit exit `12`, identical `@sha256:` across repeated runs & ordering, symlink rejection, static-first Docker/Podman creds (surviving missing `credsStore`!), `--plain-http` cred guard, custom CA TLS >= 1.2, untrusted Bearer realm rejection (reusing `stager`), redirect `Authorization` strip, digest-only + `--tag` push, `--pin-registry`, and `StageOCI` compatibility test (`runtime.GOOS == "windows"` skip, run strictly in Linux WSL!).
5. `internal/cli/yamlpin_test.go`: preserves comments, blank lines, CRLF/LF, quotes; multi-doc selection by `--worker-name`; rejects ambiguous docs, anchors/aliases, block scalars; atomic temp+rename.
6. `internal/cli/kube_test.go` + `tail_test.go`: `kworkerd-cli` SSA without `ForceOwnership`, conflict reporting + `--force-conflicts`, Argo/Flux warning, `spec.runtime.replicas` omitted unless `--replicas` passed + `/scale` subresource update, server-side dry-run, `--inline` (`assets` rejected, UTF-8 byte caps), `--wait` terminal exit codes, `status.url` present/absent, `status -A` + name rejected, `--port-forward` Ready pod selection & re-resolution, `tail` dynamic pod pickup, `stage` failure logs, dual `events.k8s.io/v1` + `core/v1` Event deduplication, `--json` NDJSON.
7. **Live `kind` + `Calico v3.33.1` e2e (`TestE2ECLIDevLoop`):** opens port-forward to `e.cfg.RegistryNamespace/registry:5000` (`127.0.0.1:<port>`), runs `kworkerd check`, runs `kworkerd deploy --plain-http --registry 127.0.0.1:<port>/kcelld/cli-demo --pin-registry <e.cfg.RegistryHost> --manifest <tmp>/worker.yaml`, asserts byte-surgical YAML diff holds `<e.cfg.RegistryHost>/kcelld/cli-demo@sha256:...` (pullable inside the cluster via CoreDNS!), applies `worker.yaml` via `kworkerd deploy` / kube client, waits Ready + HTTP `200`, runs `kworkerd status` (incl. `--json`), runs `kworkerd tail --follow=false` verifying logs and events captured. Reviewed (plan + results) by `mistral-5-0-flash`.
8. **Mutation testing** (outside worktree, one at a time, never using bash variable `TMP` on Windows): ≥ 1 killed mutation per criterion above, including at least one clock/timeout mutation (`deploy --wait --timeout` / `tail --since`).
9. **Static & test matrix:** `gofmt -l .`, `bash -n hack/*.sh`, WSL `shellcheck` on `hack/build-cli.sh` and modified `ci.yml` `run:` blocks, `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.9`, `make verify-deps`, `hack/lint.sh` (incl. `gosec`), `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...`, `hack/coverage.sh` (`>= 75.0%`, `internal/cli >= 75%`, `cmd/kworkerd >= 70%`), `ENVTEST_K8S_VERSION=1.28.3` & `1.35.0` `hack/test.sh`, Linux WSL run of `internal/cli` + `internal/stager`, `hack/build-cli.sh` (all 6 targets), `PASS1_RE` byte-parity diff (`ci.yml` vs `hack/e2e.sh`).
10. **`docs/site/` strict-CSP check & doc hygiene:** verify 0 inline `style=`, `<style>`, inline `<script>`, `on*=`, `element.style.`, external resource loads (`<script src>`, `<link href>`, `<img src>`, `@import`, CSS `url(`), zero internal thread URIs or real local home paths in tracked files, and whole-doc contradiction sweep.

---

## Plan Review History

### r1 — Reviewed commit: `5b0c977`

- **K8s API/UX (`mistral-5-0-flash`, `not sound` — 0 Blocker, 4 Major, 6 Minor, 2 Info):** Accepted all — `kworkerd-cli` SSA without `ForceOwnership` + conflict/GitOps warnings, omit `spec.runtime.replicas` / use `/scale`, dual `events.k8s.io/v1` + `core/v1` Events in `tail`, hard exit `2` on invalid `<name>-<env>`, unified `check`/`deploy` build-key semantics (`--strict`), `clientcmd` override flags, mutual-exclusion matrix + server dry-run, TOML scalar handling, `--port-forward` Ready pod re-resolution, strippable allowlist moved to `internal/cli`, exit codes / `--json` schemas / CLI-user RBAC docs.
- **Cloud-native/OCI/sec (`mistral-5-0-nano`, `not sound` — 1 Blocker, 2 Major, 6 Minor, 3 Info):** Accepted all — reuse `stager`'s `originGuardTransport` + `validateWWWAuthenticate` + `allowedBearerRealm` on push, move `jurisdiction`/`compatibility_flag`/`node_compat` (and `main_module`) to refused list, sanitize real local paths to `/c/Users/<user>/...`, `--plain-http` cred guard, static-first Docker/Podman creds (explicit `XDG_RUNTIME_DIR/containers/auth.json` + missing-helper resilience), tar-stream overhead check, extended secret-file denylist, opt-in `--auto-build` + `#nosec G204`, accurate `go.mod`/`go.sum` delta, Linux-only `StageOCI` test guard, `DiffID` & toolchain-pin notes.
- **Work plan (`gemini-4-neon`, `not sound` — 1 Blocker, 5 Major, 3 Minor, 1 Info):** Accepted all — `--pin-registry` host-push→in-cluster-pull bridge for `TestE2ECLIDevLoop`, completed Probes 6/7a/7b/8 + `--tag` semantics, coverage targets & injectable interfaces, per-file merge-conflict isolation rules (incl. `docs/roadmap.md:101,159` and `docs/api-reference.md` untouched), execution order & `--strict`/`--inline` specs, corrected `go.mod` dependency claim, Windows skip guard, corrected §6 `release.yml` spec (`setup-go`, 6 binaries only, `sha256sum` list, `softprops/action-gh-release`), full sanitized probe paths & scoped CSP check + missing static checks, cross-OS `ci.yml` build + timeout mutation note.

### r2 — Reviewed commit: `ac5912e`

| Lens | Model | Verdict | Findings & Resolution |
| :--- | :--- | :--- | :--- |
| Work plan | `gemini-4-neon` | `sound` | 0 Blocker / 0 Major / 0 Minor / 3 Info (`roadmap.md:101,159`, `release.yml` `--version "${TAG}"`, live `--apply --wait` in `TestE2ECLIDevLoop` — all honored). |
| Cloud-native / OCI / sec | `mistral-5-0-nano` | `sound with minor findings` | 2 Minor wording regressions (`fs.SetOutput(io.Discard)` and bounded 1 MiB non-symlink `--ca-file` read) restored in code & plan; 1 Info (`release.yml:316-367` citation fixed). |
| K8s API / UX | `mistral-5-0-flash` | `sound with minor findings` | 3 Minor (`PASS2_TESTS` lockstep note, restored `fs.SetOutput` + `--ca-file` bounds, unconditional `spec.runtime.replicas` omit in `init.go`) + 2 Info (`--env` exit rationale, `--manifest` + `--apply` composition — all honored in code). |

---

## Implementation & Deviations vs. Plan

- **Primary implementation commit:** `2c0e1c8` (37 files, `+7020/-11`).
- **Packages created:** `internal/stager/{inspect.go,oci_client.go,inspect_test.go}`, `internal/cli/{app.go,wrangler.go,init.go,build.go,oci.go,yamlpin.go,kube.go,tail.go,*_test.go}`, `cmd/kworkerd/{main.go,main_test.go}`, `hack/build-cli.sh`, `test/e2e/cli_test.go`.
- **Exact `go.mod`/`go.sum` delta:** +1 direct (`github.com/BurntSushi/toml v1.6.0`), +3 promoted indirects (`k8s.io/streaming v0.37.0`, `github.com/gorilla/websocket v1.5.4-0.20250319132907-e064f32e3674`, `github.com/moby/spdystream v0.5.1`). `Containerfile` binaries (`manager`/`stager`) do not import `internal/cli`.
- **Deviations / minor additions vs. plan:**
  1. `internal/stager/inspect.go` additionally exports `CheckNoDuplicateKeys` (added in `147d9c5` so `parseJSONCConfig` rejects duplicate JSON/JSONC keys before collapsing into `map[string]any`).
  2. `reorderFlagsBeforeArgs` added in `internal/cli/app.go` so `kworkerd status demo --json` and `kworkerd tail demo --follow=false` work naturally with Go stdlib `flag`.
  3. `docs/site/` `app.js` required **zero** edits (`[data-copy-target]` auto-wires copy buttons).
  4. `shellcheck` is not installed in local WSL `FedoraLinux-43` (recorded honestly; `bash -n hack/*.sh` and `actionlint@v1.7.9` passed).
  5. Protected `.github/workflows/release.yml` remained **untouched**; zero edits to `api/`, `cmd/manager/`, `cmd/stager/`, `internal/controller/`, `charts/`, `config/`, or `docs/api-reference.md`.
- **Minor follow-ups carried (non-blocking):**
  - Helium r2 Info #5: `runAutoBuild` passes full `limit` to `copyAssetsSubdirSafe` and `copyBundleTree` counts `1024B` overhead on regular files only (`BuildDeterministicOCIArtifact` enforces the exact uncompressed tar stream limit pre-push).
  - Helium r2 Info #7b: active TOML `[env.<name>.vars]` duplicate keys return exit `11`, whereas JSON/JSONC `env.<name>.vars` duplicates return exit `10` because `stager.CheckNoDuplicateKeys` is intentionally env-agnostic (keeping `cmd/stager` unchanged).
  - Flash e2e results Minor #1 / Info #2: `TestE2ECLIDevLoop` probes pod port `8787` directly (Service `80 -> 8787` ClusterIP routing is already covered by `TestE2EBaselineInlineHappyPath` and matrix tests); optional per-step `t.Logf` lines can be added later.

---

## Implementation Reviews

### r1 — `gemini-helium` (`thought_level: xhigh`) — Reviewed commit: `2c0e1c8`

- **Verdict:** `not sound` (4 Major, 13 Minor, 1 Info) — triggered mandatory focused r2 review.
- **Closed in `147d9c5`:**
  - `#1` Major (`kube.go`): `-race` data race on `readyURL` + goroutine leaks → `attemptDone`/`readyWG` and `pfDone`/`stopWG`.
  - `#2` Major (`stager/inspect.go`, `cli/wrangler.go`): JSON/JSONC dup keys & trailing garbage → `stager.CheckNoDuplicateKeys` + `dec.Decode(&extra) == io.EOF`.
  - `#3` Major (`build.go`): local `esbuild` main rewrite → decode canonical `normalizedCfg` with `UseNumber()`, set `main="index.js"`, re-encode.
  - `#4` Major (`kube.go`): `baseManifest` `spec.runtime.replicas` leak → strip when `opts.Replicas == nil || exists`.
  - `#5`–`#16`, `#18` Minor/Info: `podStreamHandle` token delete, `runWatchLoop` reconnect + `Previous: true` stage crash + snapshot RVs + `sync.Once` + stderr warnings, `define`/`alias` warning on all non-`--build-cmd` modes, `copyAssetsSubdirSafe` segment `Lstat` + `limit`, exact TOML dup-`vars` depth, fail-fast multi-doc manifest check before OCI push + `--env` mismatch guard, `--inline --manifest` render + `--dry-run --diff`, cred-helper fallback across all config paths + tightened `--tag`/`--pin-registry`, ancestor YAML anchor rejection, `init` input validation (`host:port/repo` allowed) + transactional target pre-check, cumulative per-entry tar overhead, post-open `f.Stat()`, `--port-forward --json` exit `2`, `shasum -a 256` fallback, `docs/site` inline example clarification.
  - `#17` Minor (tests): `build_oci_test.go`, `yamlpin_test.go`, `regression_test.go`.

### r2 (Focused) — `gemini-helium` (`thought_level: xhigh`) — Reviewed commit: `147d9c5`

- **Verdict:** `sound with minor findings` (0 Blocker, 0 Major, 3 Minor, 4 Info). All 4 prior Major findings, Flash e2e plan notes, protected paths, `PASS1_RE`/`PASS2_TESTS` parity, and hygiene confirmed clean.
- **Closed in `3022979`:**
  - Minor `#1` (`tail.go`): guarded `warnErr` writes to `opts.ErrOut` with `errMu`.
  - Minor `#2` (`build_oci_test.go`): non-vacuous `401 WWW-Authenticate: Basic realm="test"` challenge verifying `Authorization` sent to origin and stripped on cross-origin redirect.
  - Minor `#3` (`tail.go`): backoff resets only after event or 30s healthy window, exponential backoff on instant close/`410`, skip `watch.Bookmark`, emit listed events in `relist` callbacks.
  - Info `#4` (`oci.go`): allow leading `[` in `registryHostPattern` for `[::1]:5000`.
  - Info `#6` (`init.go`): pre-check parent dirs (`deploy`, `.github`, `.github/workflows`) for symlink/non-dir before writing any target.
  - Info `#7a` (`app.go`): `filepath.Clean` + `os.Lstat` rejects existing symlink/non-regular `--manifest` under `--inline`.
  - Info `#5` and `#7b` recorded above as non-blocking follow-ups.

---

## Mutation Testing (Outside Worktree)

All mutations ran one at a time in scratch copies outside the worktree (sanitized base `/c/Users/<user>/.t3/userdata/providers/antigravity/<account-hash>/antigravity-acp/brain/<conversation-id>/scratch/`):

| Suite | Log File | Result | Notes |
| :--- | :--- | :--- | :--- |
| Initial (r1–r3, on `2c0e1c8`) | `mutations.log`, `mutations-r2.log`, `mutations-r3.log` | **`14/14` killed** | Covers `env` non-inheritance (`[env.bare]`), `yamlpin` anchor rejection, `flag.SetOutput(io.Discard)` canary (`--replicas=TOK_CANARY_999`), clock/timeout mutation on `--wait --timeout`, and all core criteria. |
| Review fixes (r4–r5, on `147d9c5`) | `mutations-r4.log`, `mutations-r5.log` | **`12/12` killed** | JSONC dup check (`R4_M1`), JSONC trailing data (`R5_M2`), TOML env-vars depth (`R4_M3`), auto-build `main` rewrite (`R4_M4`), `define`/`alias` warning guard (`R4_M5`), existing-Worker `replicas` strip (`R4_M6`), ancestor YAML anchor rejection (`R5_M7`), `init` namespace validation (`R4_M8`), `init` pre-check (`R4_M9`), `tail` `Previous: true` stage log (`R4_M10`), custom `CAFile` wiring (`R5_M11`), cumulative tar overhead (`R4_M12`). |

---

## Verification Matrix

| Check | Commit | Result |
| :--- | :--- | :--- |
| `gofmt -l .` | `147d9c5`, `3022979` | clean (`exit 0`) |
| `bash -n hack/*.sh` | `147d9c5` | ok (`exit 0`) |
| `PASS1_RE` & `PASS2_TESTS` byte parity (`ci.yml` vs `hack/e2e.sh`) | `147d9c5` | identical (`exit 0`) |
| Hygiene scan (personal paths, UUIDs, internal thread URIs) & `docs/site/` strict CSP | `147d9c5` | clean (`exit 0`) |
| `hack/verify-deps.sh v0.25.3` | `2c0e1c8` | ok (`exit 0`) |
| `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.9` | `2c0e1c8` | ok (`exit 0`) |
| `hack/lint.sh` (standard + `--build-tags=e2e`, incl. `gosec`) | `147d9c5`, `3022979` | `0 issues.` × 2 (`exit 0`) |
| `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...` | `3022979` | `No vulnerabilities found.` (`exit 0`) |
| `ENVTEST_K8S_VERSION=1.28.3 hack/coverage.sh` | `3022979` | **`81.7%`** (`min 75.0%`; `cmd/kworkerd` `100.0%`, `internal/cli` `78.1%`, `internal/stager` `82.7%`, `coverage_gate=ok`) |
| `ENVTEST_K8S_VERSION=1.35.0 hack/test.sh` | `147d9c5` / `3022979` | `16/16` ok on `147d9c5`; on `3022979`, `TestValidatingAdmissionPolicy` hit one timing flake (`refreshing policies`) and passed on re-run (`ok 7.238s`, all other 15 packages ok) |
| WSL Linux `go test -race -count=1 ./internal/stager ./internal/cli ./cmd/kworkerd` | `147d9c5`, `3022979` | ok (`exit 0`, zero races, `StageOCI` round-trip & POSIX parent-symlink tests ok) |
| `hack/build-cli.sh --dist --version v0.5.0-dev` | `147d9c5` | all 6 `{linux,darwin,windows}/{amd64,arm64}` binaries + `SHA256SUMS.txt` (`exit 0`) |
| WSL `shellcheck` | — | not installed locally in WSL `FedoraLinux-43` (CI runs `shellcheck` / `actionlint`) |

---

## Live `kind` + `Calico v3.33.1` E2E (`TestE2ECLIDevLoop`)

- **E2E plan review (`mistral-5-0-flash`, reviewed `2c0e1c8`):** `sound with minor findings` — both Low items applied in `147d9c5`: renamed ClusterStore `e2e-s3` → `e2e-cli-s3`, added 10s `wait.PollUntilContextTimeout` around `tail` checking `status`, `workerd`, and `event`.
- **Cluster & pre-gates:** WSL `FedoraLinux-43` rootful Podman, `14 GiB` available RAM, isolated `CLUSTER=kcelld-e2e`, `WORK_DIR=/tmp/kcelld-cli-e2e`, `KUBECONFIG_OUT=/tmp/kcelld-cli-e2e/kubeconfig`, `E2E_ENABLE_MATRIX=1`, `bash -n hack/e2e-kind.sh hack/e2e.sh`, staged via `git bundle create` + `/tmp/kworkerd-cli-e2e-repo`. Logs stored outside `WORK_DIR` (`/tmp/kworkerd-cli-e2e-logs-r2/` and Windows copy under `/c/Users/<user>/.t3/userdata/providers/antigravity/<account-hash>/antigravity-acp/brain/<conversation-id>/scratch/e2e-logs-r2/`).
- **Run 1 (`147d9c5`, `e2e-logs-r1/`, `exit 1`):** `up_rc=0`, `init` → `check` → `deploy` (pure-Go push to `registry:2`, byte-surgical YAML pin, SSA apply, `stage` pull via CoreDNS, `Worker` `Ready`) passed; failed on step 4 (`Get "http://127.0.0.1:44931/ping": EOF`) because `openServicePortForward(t, e, ns, "cli-loop", 80)` targets the backing pod directly where `workerd` listens on `8787`. Fixed in `0368d38` (`80` → `8787`). `down_done=true`.
- **Run 2 (`0368d38`, `e2e-logs-r2/`, `exit 0`):**
  - `up_rc=0`, `E2E_REGISTRY_HOST=registry.e2e-registry.svc.cluster.local:5000`, `E2E_REGISTRY_NAMESPACE=e2e-registry`
  - `test_rc=0`: `cli_deploy_http=200 ns=e2e-cli-81508520`, `cli_dev_loop_e2e=ok`, **`PASS` in `53.98s`**
  - `manager-final.log` clean (only INFO + expected dev-mode WARNs); `manager-final-previous.log` confirms 0 restarts; `down.log` = `e2e_down=ok cluster=kcelld-e2e`.
- **E2E results review (`mistral-5-0-flash`, reviewed `0368d38`):** `sound with minor findings` (confirms Run 1 diagnosis, clean logs/teardown, and `test/e2e/cli_test.go` assertions; optional notes on Service `80->8787` ClusterIP probe and per-step `t.Logf`).

---

## Block CLI Close-Out (`v0.5.0` Track)

- **Commits on `feat/kworkerd-cli-dev-loop` (base `86b63b3`):**
  1. `5b0c977` — `docs(cli): add pre-plan probes and Dev-Loop CLI plan (v0.5.0)`
  2. `ac5912e` — `docs(cli): revise Dev-Loop CLI plan (r2) closing all r1 findings`
  3. `2c0e1c8` — `feat(cli): implement kworkerd Dev-Loop CLI (init/check/deploy/status/tail)`
  4. `147d9c5` — `fix(cli): address Helium r1 impl review (#1-#18) and Flash e2e plan notes`
  5. `3022979` — `fix(cli): close Helium r2 minor/info findings (#1-#4, #6, #7a)`
  6. `0368d38` — `fix(e2e): target workerd pod port 8787 in TestE2ECLIDevLoop port-forward`
  7. `bb20eb5` — walkthrough close-out & `docs/walkthrough/README.md` status sync
  8. *(PM polish commit)* — closes Neon PM review notes (`examples/oci-app/README.md` `--build-cmd`, `docs/migration.md`, `README.md` `cmd/kworkerd/`, PM review record).
- **Project Manager Review (`gemini-4-neon`, `thought_level: high`, reviewed `bb20eb5`):** **`approved with minor notes`** (0 Blocker, 0 Major, 2 Minor, 2 Info — Minor #1 `examples/oci-app/README.md`, Info #3/#4 fixed in PM polish commit; Minor #2 notes `3022979`'s commit message omitted the `1.28.3`/`1.35.0` matrix that ran immediately afterwards).
  - **Process lessons adopted:** (1) verify pod-vs-Service port semantics in e2e helpers and dry-check README CLI snippets against example dir contents before Run 1/close-out; (2) run `go test -race` on concurrent CLI/watch helpers (mutex-guard shared `Out`/`ErrOut` writers) and include `host`/`host:5000`/`127.0.0.1:5000`/`[::1]:5000` vectors on registry regexes; (3) run the full `1.28.3` + `1.35.0` matrix *before* committing `.go` review-fix commits and include `Reviewed commit:` on close-out commits recording review results.
- **Open items & owners:**
  - **User approval required before editing `.github/workflows/release.yml`:** apply §6 spec (`setup-go`, 6 CLI binaries via `hack/build-cli.sh --dist --version "${TAG}"`, append to `sha256sum` before `cosign sign-blob`, update `docs/install.md` with Cosign verification commands).
  - **User approval required before pushing:** branch `feat/kworkerd-cli-dev-loop` is kept strictly local (not pushed to `origin`).
  - **Carried non-blocking follow-ups (`post-v0.5.0 polish` / `accepted as-is`):** Helium r2 Info `#5` (tighter `runAutoBuild` assets limit & dir overhead — `accepted as-is`, exact tar limit enforced pre-push by `BuildDeterministicOCIArtifact`); Helium r2 Info `#7b` (TOML active `[env.<name>.vars]` exit `11` vs JSON/JSONC `10` — `accepted as-is`, preserves `cmd/stager` unchanged); Flash e2e Minor `#1`/Info `#2` (optional Service `80 -> 8787` probe & per-step `t.Logf` — `post-v0.5.0 polish`).
  - **Merge coordination (`v0.5.0`):** zero code/CRD/chart/RBAC file overlap with `feat/routes-and-ephemeral-previews`; `status.url` is already read forward-compatibly via `unstructured.Unstructured` (`workerStatusURL`). Additive conflict-isolated doc edits limited to `CHANGELOG.md`, `docs/roadmap.md:101,159`, `docs/site/index.html` (`§03B`), `docs/site/style.css` (bottom block), `README.md`, `docs/install.md` §7, `docs/migration.md`, `docs/development.md`, `docs/business-value.md`, `examples/oci-app/README.md`.
- **Closing checklist:**
  - Block CLI commits: `5b0c977`, `ac5912e`, `2c0e1c8`, `147d9c5`, `3022979`, `0368d38`, `bb20eb5` (+ PM polish commit)
  - Mutation logs: `/c/Users/<user>/.t3/userdata/providers/antigravity/<account-hash>/antigravity-acp/brain/<conversation-id>/scratch/mutations{,-r2,-r3,-r4,-r5}.log` (`14/14` + `12/12` killed)
  - `docs/api-reference.md` §7 check: not modified (zero controller validation guard changes; `cmd/stager` contract unchanged)
