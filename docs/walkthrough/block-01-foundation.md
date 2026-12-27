# Block 1 — Foundation: scaffolding, CI, envtest, API

Block 1 delivers the Go module, CI, the envtest harness, the API behaviour table that protects the `v1alpha1` contract, generated CRDs, the API hardening from the roadmap, and the scheme and clients. It covers roadmap sub-blocks 1.1 to 1.6 in five steps:

| Step | Roadmap sub-blocks | Scope |
| :--- | :--- | :--- |
| 1.1 | 1.1, 1.2 | Scaffolding, CI, envtest harness |
| 1.2 | 1.3 | API behaviour table |
| 1.3 | 1.4 | Generated CRDs |
| 1.4 | 1.5 | API hardening |
| 1.5 | 1.6 | Scheme and clients |

---

## Step 1.1 — Scaffolding, CI, envtest harness

### Plan

The plan below already includes the findings of the plan review that were accepted; the review itself is recorded in the next section.

**Goal.** A repository where build, lint, envtest, CRD verification, and image builds run from one set of pinned tools, and where a test applies every example manifest against the real CRDs. The step lands as two commits: 1.1a (scaffold, CI, Containerfile, structural CRD check) and 1.1b (envtest harness, example test, envtest in CI).

**Layout.** Hand-rolled, following the kubebuilder layout conventions. No `PROJECT` file: nothing in this roadmap needs the kubebuilder CLI, and `controller-gen` runs without it.

```text
cmd/manager/main.go             entry point; a minimal program until Block 2 replaces it
cmd/stager/main.go              entry point; a minimal program until Block 5 replaces it
api/v1alpha1/                   added in Step 1.3
internal/crdcheck/              structural CRD check used by `verify-crds`
internal/test/envtest/          reusable control-plane setup
test/api/                       API tests; the example test first, the behaviour table in Step 1.2
tools/                          separate Go module that pins the development tools
config/                         install manifests (added with Step 1.3, extended later)
hack/                           small scripts for machines without `make`
Makefile                        single entry point for every command
Containerfile                   multi-stage build with `manager` and `stager` targets
.containerignore                keeps `.git`, `docs/`, and `assets/` out of the build context
.gitattributes                  `eol=lf` for every text file
.github/workflows/ci.yml        PR and push pipeline
.golangci.yml                   lint configuration
go.mod                          dependencies and pinned tools
docs/development.md             how to run the commands without `make`
```

**Versions.**

| Component | Version | Note |
| :--- | :--- | :--- |
| Go | 1.26 | controller-runtime 0.25 and controller-tools 0.23 require Go 1.26; the `toolchain` line in `go.mod` makes Go 1.25 download it automatically |
| controller-runtime | v0.25.3 | latest stable at the time of implementation |
| controller-tools | v0.23.0 | provides `controller-gen` |
| setup-envtest | controller-runtime v0.25.3 | `sigs.k8s.io/controller-runtime/tools/setup-envtest`; it moved out of controller-tools |
| envtest Kubernetes | 1.28.3 primary, 1.35.0 in the CI matrix | When this step ran, Kubernetes 1.25 rejected the `Worker` CRD (roadmap R8 and the Implementation section below), so 1.28.3 was the oldest version that accepted the CRDs. Step 1.4 rewrote the rules; the primary version is 1.25.0 again, the minimum supported version (D11), and the CI matrix holds 1.25.0, 1.28.3, and 1.35.0. |

CI asserts that `go list -m sigs.k8s.io/controller-runtime` prints the pinned version, because the tools carry their own requirement on it.

**Tools.** `controller-gen`, `setup-envtest`, and `golangci-lint` are pinned with the `tool` directive of a separate module, `tools/go.mod`, and run with `go -C tools tool <name>`. They are kept out of the main `go.mod` because `go mod tidy` there would otherwise resolve the tests of the tools' dependencies and fail on a conflict between two `genproto` modules. The linter is built from `tools/` and run from the repository root, because a run started inside `tools/` analyses the tools module instead of the main one.

**Makefile.** `build`, `lint`, `test`, `verify-crds`, `generate`, `manifests`, `image`. Every target wraps `go` or `go tool` commands, and `hack/` contains the equivalent scripts for machines without `make`.

| Target | Until Step 1.3 | From Step 1.3 |
| :--- | :--- | :--- |
| `build` | `go build ./...` | unchanged |
| `lint` | `golangci-lint run` and `go vet ./...` | unchanged |
| `test` | sets `KUBEBUILDER_ASSETS` from `setup-envtest use <version> -p path`, then `go test ./...` | unchanged |
| `verify-crds` | structural check of the handwritten CRDs, and their installation into envtest | regenerate, stage everything, and fail on any difference |
| `generate`, `manifests` | fail with the message "no API types yet" | deepcopy and CRD generation |

The structural check parses every file in `api/kworkerd.io/v1alpha1/`, and asserts that each file holds exactly one CRD, that `metadata.name` is `<plural>.kworkerd.io`, and that exactly one version is served and used for storage.

**CI workflow** (`.github/workflows/ci.yml`, on pull requests and on pushes to `master`). Actions are pinned by commit SHA. The workflow sets `permissions: contents: read`, `persist-credentials: false`, a job timeout, and a concurrency group that cancels superseded runs.

| Job | Runs |
| :--- | :--- |
| `lint` | `make lint` |
| `build` | `make build`, and `go build ./...` with `GOOS=linux` to catch build-tag problems before the image job |
| `test` | matrix of envtest Kubernetes 1.28.3 and 1.35.0; binaries cached by version; `make test` with control-plane output attached to the test output; the job log is uploaded on failure |
| `verify` | `make verify-crds`, and the controller-runtime version check |
| `image` | builds the `manager` and `stager` images from the `Containerfile` |

The workflow does not reuse `release-oci-bundle.yml`, which is a workflow for application repositories.

**Containerfile.** One build stage on `golang:1.26` (`CGO_ENABLED=0`, `-trimpath`, `-ldflags "-s -w"`) and two runtime targets, `manager` and `stager`, both on `gcr.io/distroless/static-debian12:nonroot`. Both base images are pinned by digest.

**envtest harness** (`internal/test/envtest`):

- Starts a control plane with control-plane output attached, and installs the CRDs by glob from `api/kworkerd.io/v1alpha1/`. If a CRD is rejected, the failure names that CRD and the API server's reason.
- Loads CRDs by glob rather than by file name, so Step 1.3 can change the file names.
- Exposes the REST configuration and a dynamic client.
- Provides an apply helper for multi-document YAML that decodes into unstructured objects, skips empty documents, creates every namespace named in the documents before applying them, and applies documents in file order. An error reports the file, the document index, and the kind and name of the object.
- Provides a per-test namespace and unique object names for cluster-scoped objects.

**Example test.** A test loads every file in `examples/` and applies each document through the harness. It asserts that at least one file was found, that the number of applied documents equals the number of parsed documents, and that the API server accepted each one. No controller runs in this test: it checks that the published examples are valid against the published CRDs.

**Acceptance.**

1. The `build`, `lint`, and `test` targets pass, run either through `make` or through the commands they wrap on a machine without `make`.
2. The example test applies every document in `examples/`, and its document counts match.
3. `podman build --target manager .` and `podman build --target stager .` produce images, and both run as a non-root user.
4. The CI workflow references only targets, tools, and files that exist in the repository. The first real run is recorded when the branch is pushed (see Deviations).

**Out of scope for this step.** Go API types, CRD generation, the behaviour table, and any controller logic.

### Plan review

Four independent reviewers read the first version of this plan. Their findings and how they were handled:

| Finding | Reviewers | Handling |
| :--- | :--- | :--- |
| `verify-crds`, `generate`, and `manifests` were undefined before Go API types exist, so the CI `verify` job would have checked nothing or rewritten the handwritten CRDs | all four | Accepted. The table above defines each target for both phases; `generate` and `manifests` fail with a clear message. |
| The CI job list had no `build` job, and the acceptance used `go` commands where the roadmap names `make` targets | two | Accepted. A `build` job is added, and the roadmap wording allows the wrapped commands on machines without `make`. |
| `examples/worker-oci-bundle.yaml` targets namespace `prod`, which envtest does not create; the labelled-namespace condition cannot be checked at the API level | all four | Accepted. The harness creates every namespace named in a document. The labelled-namespace helper is dropped until a test needs it. |
| The Containerfile description had no build stage and used a root image | two | Accepted. A `golang` build stage and the `nonroot` runtime images are now specified. |
| The example test would pass on an empty file list or on skipped documents | one | Accepted. The test asserts the file count and compares applied and parsed documents. |
| The plan did not name the Go, controller-runtime, or envtest Kubernetes versions | three | Accepted. The versions table pins all three. The review's concern about Go 1.26 was confirmed against the module registry. |
| The harness is loaded by file name, which Step 1.3 changes | two | Accepted. CRDs are loaded by glob. |
| The example test needs richer errors: file, document index, and object | two | Accepted. The apply helper reports all three. |
| The behaviour table needs create-then-update helpers, CEL message assertions, and status writes | two | Partly accepted. These helpers land in Step 1.2 together with the first tests that exercise them, so that no helper ships untested. The harness is unstructured-based from the start so the table does not need a rewrite. |
| `setup-envtest` prints a path and does not export `KUBEBUILDER_ASSETS`; the plan promised commands without `make` but did not name them | three | Accepted. The `test` target and the `hack/` scripts set the variable, and `docs/development.md` lists the commands. |
| Tools pinned in `go.mod` can change the resolved controller-runtime version | one | Accepted. CI checks the resolved version against the pin. |
| Pin actions by commit SHA, add workflow permissions, timeouts, and concurrency, and attach control-plane output | two | Accepted. |
| Pin base images by digest, add `.containerignore`, and add `.gitattributes` with `eol=lf` | one | Accepted. |
| The roadmap says "kubebuilder scaffold" and the plan is hand-rolled | one | Accepted. The layout choice is stated above and the roadmap text is updated. |
| The first real CI run should be the exit criterion of this step | two | Not closable now. The repository has no remote. Recorded as a deviation. |

**Deviations from the roadmap.**

- The roadmap acceptance asks for `make build lint test` locally. `make` is not installed on the development machine, so the same commands run through `go` and `go tool`; the roadmap text is updated to allow this.
- The roadmap acceptance asks for the first PR to run the workflow. The repository has no remote, so the first CI run is a follow-up that is recorded here once the branch is pushed.
- Roadmap sub-block 1.2 names a fixture namespace with a label where an example requires it. No example needs one at the level of the API, and the plan review dropped it; a test that needs a labelled namespace adds it.

### Implementation

The step landed as two commits, `f1efe33` and `e3a476d`, and the fixes from its implementation review in a third, `ff9415c`.

**1.1a — scaffold, CI, images, structural CRD check.**

- `go.mod` requires Go 1.26 and pins controller-runtime v0.25.3. `cmd/manager` and `cmd/stager` are placeholders that print a message and exit.
- `Makefile` targets delegate to scripts under `hack/`, so a machine without `make` runs the same scripts.
- `tools/go.mod` is a separate module that pins `controller-gen`, `setup-envtest`, and `golangci-lint` with the `tool` directive. They were first pinned in the main `go.mod`, which made `go mod tidy` fail: it resolves the tests of the tools' dependencies and hit a conflict between two `genproto` modules. `hack/lint.sh` builds the linter from `tools/` and runs it from the repository root, because a run started inside `tools/` analyses the tools module.
- `setup-envtest` lives in `controller-runtime/tools`, not in controller-tools.
- `.github/workflows/ci.yml` runs the `lint`, `build`, `test`, `verify`, and `image` jobs. Actions are pinned by commit SHA. The `test` job runs on a matrix of Kubernetes versions and uploads the test output on failure.
- `Containerfile` builds both binaries in one `golang` stage and ships them in `distroless/static-debian12:nonroot`, with both base images pinned by digest.
- `internal/crdcheck` holds the structural check that `verify-crds` runs.

**1.1b — envtest harness, example test, CRD installation check.**

- `internal/test/envtest` starts a control plane with its output attached, creates every CRD under `api/` through the apiextensions client, and waits for each to become established. A rejected CRD is reported with its file and the API server's reason; a CRD that does not become established is reported with its conditions.
- `ApplyFile` decodes multi-document YAML into unstructured objects, skips empty documents, creates the namespaces the documents name, and creates the objects in file order. An error names the file, the document index, and the object.
- `test/api` holds `TestCRDsInstall` and `TestExamplesApply`. `verify-crds` runs the structural check and `TestCRDsInstall`; `verify-deps` fails when `go.mod` does not resolve controller-runtime to the pinned version.

**Defects in the specification found by the harness.** The handwritten CRDs had never been installed into an API server. The first installation found three problems:

| Problem | Versions | Fix |
| :--- | :--- | :--- |
| `ClusterStore`: the rule "selector must not be empty" calls `size()` on a map and a list without an upper bound, so the server cannot estimate its cost | every version tested | `matchLabels` is limited to 64 entries and `matchExpressions` to 64 entries |
| `ClusterStore`: the rule "selector if and only if `from` is `Selector`" compares two boolean results with `==`, which the cost estimator of Kubernetes 1.25 refuses | 1.25.0 only | Rewritten as two rules, one per direction, each with its own message |
| `Worker`: several rules (telemetry, `subPath`, `storage`, and others) are refused by the same estimator | 1.25.0 only | Not fixed in this step. Rewriting them needs the behaviour table of Step 1.2 as a safety net, so the work is scheduled in Step 1.5 and recorded as roadmap risk R8. Until then envtest runs on 1.28.3. |

### Verification

| Check | Result |
| :--- | :--- |
| `hack/build.sh`, also with `GOOS=linux` | pass |
| `hack/lint.sh` | 0 issues |
| `hack/test.sh` on Kubernetes 1.28.3 and on 1.35.0 | pass |
| `TestCRDsInstall` | both CRDs accepted and established on 1.28.3, 1.31.0, 1.33.0, and 1.35.0; `Worker` rejected on 1.25.0 |
| `TestExamplesApply` | 4 files, 5 documents applied: `clusterstore-s3.yaml` 1, `worker-inline-do.yaml` 2, `worker-inline.yaml` 1, `worker-oci-bundle.yaml` 1 |
| `hack/verify-crds.sh`, `hack/verify-deps.sh v0.25.3` | pass |
| `hack/image.sh` with Podman | both images build in about 30 seconds, run as user `65532:65532`, and print their placeholder message; the manager image is 4.8 MB |
| CI workflow | not run: the repository has no remote |

### Implementation review

One reviewer checked the two commits and ran the scripts. All findings were accepted and fixed in a third commit.

| Severity | Finding | Fix |
| :--- | :--- | :--- |
| blocker | The scripts under `hack/` were committed without the executable bit. Git Bash runs them anyway, so this went unnoticed locally, but every `make` target would have failed on Linux with "Permission denied". | `git update-index --chmod=+x hack/*.sh` |
| major | `hack/image.sh` did not pass `-f Containerfile`, which breaks the build with Docker; Docker also ignores `.containerignore`. | The script passes `-f Containerfile`, and `Containerfile.dockerignore` holds the same exclusions for Docker. |
| major | The CI `test` job passed `~/.cache/...` as `ENVTEST_BIN_DIR`. GitHub Actions does not expand `~` there, so the cache would have missed on every run. | The job uses `${{ runner.temp }}/kworkerd-envtest` for the cache path and the variable. |
| major | A YAML document without content (a trailing `---`) decodes to a null scalar, not to an empty node, so both YAML readers counted it as a document. | Both readers skip a null scalar; tests cover a trailing separator and an empty document between two others. |
| major | A test named `worker.crd.yaml` directly, which would break when the file names change. | The test takes the files from the glob and checks each one. |
| minor | `ApplyFile` created every namespace before any object, which fails when a file defines that namespace itself; an object without a namespace was sent as cluster-scoped. | The namespace is created right before the object that needs it, and an object without a namespace goes to `default`. |
| minor | The example test compared applied and parsed documents, which is always equal when no error is returned, and did not notice an empty file. | The test fails on a file that holds no document. |
| minor | A previous edit had removed `ENVTEST_K8S_VERSION` from the `Makefile`, and `hack/verify-crds.sh` ignored `ENVTEST_BIN_DIR`. | Both restored; the `Makefile` exports the version to the scripts. |
| minor | The harness kept an unused field, had no unit tests, and `UniqueName` produced names too long for a 32-character prefix. | The field is removed, `harness_test.go` covers the YAML reader and `UniqueName`, and the name suffix has at most 17 characters. |
| nit | Step numbers in comments referred to the roadmap sub-blocks and the walkthrough steps by the same word; two lines of this file still named Kubernetes 1.25.0; the `image` job installed Go without using it; `docs/api-reference.md` omitted the limit on selector values. | All corrected. |

The reviewer ran the scripts and confirmed that the acceptance criteria are met for the scripts, the example test, and the images built with Podman. The CI workflow still waits for the first push.

---

## Step 1.2 — API behaviour table

### Plan

The plan below already includes the findings of the plan review that were accepted; the review itself is recorded in the next section.

**Goal.** The behaviour of the `v1alpha1` API is pinned by tests that run against a real API server, so that Step 1.3 (generated CRDs) can prove that nothing changed and Step 1.4 (rule rewrites) can show exactly what did.

**Layout.**

```text
test/api/table/bases.yaml          base objects, one minimal and one full per kind
test/api/table/<group>.yaml        cases, one document per case
test/api/table_main_test.go        one control plane for the package, the runner
test/api/table_inventory_test.go   coverage derived from the CRDs, and the sensitivity test
test/api/subresource_test.go       /scale and generation semantics
internal/test/envtest/harness.go   helpers, each added with the first test that uses it
```

**Case format.** Every case is built from a base object so that the files do not repeat it:

```yaml
name: oci-reference-without-digest
kind: Worker
base: worker-minimal
set:
  spec.source.oci.reference: ghcr.io/acme/app@v1
expect: reject
rule: schema:Worker:spec.source.oci.reference:pattern
field: spec.source.oci.reference
reason: Invalid
```

| Field | Meaning |
| :--- | :--- |
| `kind`, `base` | The base object the case starts from. |
| `set` | Values written over the base, keyed by JSON path; a list index is a number. |
| `unset` | Paths removed from the base. |
| `repeat` | Long values: a path, a character, and a count, expanded by the runner. |
| `expect` | `accept` or `reject`. |
| `rule` | The identifier of the constraint the case belongs to (see Coverage). |
| `field`, `reason`, `message` | For a rejected case: the API error must carry a cause with this field and reason. For a CEL rule the case also gives `message`, which must be contained in the cause message. Schema messages differ between Kubernetes versions, so schema cases do not match on message. |
| `update` | A second phase: after the object is created, the runner applies these `set` or `unset` changes and updates the object. The phase has its own `expect`, `rule`, `field`, `reason`, and `message`. |
| `via` | `create` (default) or `status`: the runner writes the object to the `status` subresource after creating it from the base without status. |
| `keepName` | The runner must not replace `metadata.name`. The default gives every case a unique name. |
| `flips` | The step in which this case is expected to change its outcome on purpose. Step 1.3 must leave every case unchanged; Step 1.4 may only change cases that carry this marker. |

A rejected case must break exactly one constraint. After a rejected update the runner reads the object back and checks that it did not change.

**Coverage.** The inventory is derived from the CRDs under `api/` at test time, not from a list written by hand:

| Inventory entry | Identifier | Covered when |
| :--- | :--- | :--- |
| every CEL rule, in document order | `cel:<kind>:<n>` | at least one rejected case matches the rule's full message, and the sensitivity test (below) shows that the case stops failing when the rule is removed |
| every `default` in the schemas | `default:<kind>:<path>` | the value read back at that path equals the default, in the full-width case or in the minimal case |
| every `pattern`, `enum`, `required` list, numeric bound, length limit, and item or property limit | `schema:<kind>:<path>:<keyword>` | at least one rejected case names the field and the reason |

A case whose `rule` names no inventory entry fails the test. A case file that holds no document fails the test.

**Base objects.** Each kind has a minimal base, which holds only what is required, and a full base, which sets every field of the schema to a value other than its default. The full base is the field-preservation check: after creation the stored object must equal the object that was sent plus the defaults. A case sends a field outside the schema and checks that it is dropped.

**Rule cases that matter for later steps.**

- `storeRef` keeps its current contract: set to the same value is accepted; set to another value, set to unset, and unset to set are rejected. The unset-to-set case carries `flips: step-1.4`.
- The limits on `inline.code` and `inline.wranglerJson` are tested at the boundary and one past it, and with a multi-byte character, because the schema counts characters while the documentation speaks of bytes. The byte cases carry `flips: step-1.4`.
- Names of 1, 50, and 51 characters, and names that only the CEL rule rejects: a leading digit, a dot.
- Grace period of 33 seconds accepted and 32 rejected, also with the default timeouts.
- Selector with 64 entries accepted and 65 rejected; `matchLabels` set together with an empty `matchExpressions` accepted.
- Telemetry rules also fired through the default `mode: "off"`.
- A `ClusterStore` update that changes another field and keeps `bucket` is accepted.

**Status and scale.**

- Status schema, through `via: status`: a full status document accepted for both kinds; an unknown phase, two conditions with one type, and a condition without a reason rejected.
- Generation semantics: a write to `status` leaves `metadata.generation` and the stored spec unchanged; an update of the main resource cannot change `status`; a spec update raises the generation by one and a no-op update does not.
- `/scale`: a read returns `status.replicas` and `status.selector`; a write changes `spec.runtime.replicas` and keeps every other field; a negative replica count is rejected; a stale `resourceVersion` returns a conflict; `ClusterStore` has no `/scale`.

**Sensitivity test.** For each CEL rule, the test reads the installed CRD, replaces that one rule with `true`, updates the CRD, and runs the rejected cases that belong to the rule. At least one of them must then be accepted. The CRD is restored afterwards. This replaces a manual check and shows that every rule is pinned by a case.

**Runner.** `TestMain` starts one control plane for the package. Cases run as subtests, each in its own namespace, and every failed case is reported instead of stopping at the first.

**Commits.** The step lands as three commits: the runner, the bases, the inventory, and the `ClusterStore` cases; the `Worker` cases; the status, scale, and sensitivity tests.

**Acceptance.**

1. The inventory test passes: every inventory entry is covered as described above.
2. The sensitivity test passes for every CEL rule.
3. The table passes locally with `ENVTEST_K8S_VERSION` set to 1.28.3 and to 1.35.0, the two versions of the CI matrix.
4. The full-width and the minimal case of each kind read back with every default in place, and a field outside the schema is dropped.

**Out of scope for this step.** Changing any rule, including the rules that Kubernetes 1.25 rejects (Step 1.4); behaviour of a controller or an HPA; checking every field's type. The table does not replace the field-by-field schema comparison of the Step 1.3 spike.

### Plan review

Four independent reviewers read the first version of this plan. Their findings and how they were handled:

| Finding | Reviewers | Handling |
| :--- | :--- | :--- |
| Rejections were matched on a CEL message, but many constraints come from the schema and carry no CEL message | all four | Accepted. A rejected case names the field and the reason; only CEL cases also match a message. |
| Coverage was keyed on the rows of the API reference, which bundle several rules and cannot show that every rule is covered | all four | Accepted. The inventory is derived from the CRDs. |
| The case format could not express an update or a status write | three | Accepted. `update` and `via: status` were added. |
| The `storeRef` row described the behaviour of Step 1.4 instead of the current one | four | Accepted. All four transitions are pinned, and the case that will change carries `flips`. |
| A rejected case that breaks two constraints would still pass if one rule were removed | one | Accepted. Each rejected case breaks exactly one constraint. |
| The sensitivity check in the acceptance criteria was manual and left no evidence | three | Accepted. It is now an automated test per rule. |
| One control plane per rule group would start nine control planes per version; the runner stopped at the first failure | two | Accepted. One control plane per package, and every failure is reported. |
| The table would not notice a generated CRD that drops a field without a default | two | Accepted. The full base sets every field and the stored object must equal what was sent. |
| Defaults that only apply when their parent is set, and defaults reached through an empty object, were not covered | two | Accepted. The minimal and the full base cover both. |
| Boundary cases and a multi-byte case were missing; a case must use a name that only the CEL rule rejects | two | Accepted. Listed under "Rule cases that matter for later steps". |
| Status and `/scale` coverage was too thin to protect the decisions of Block 2 | two | Accepted. Listed under "Status and scale". |
| Long strings cannot be written in YAML | one | Accepted. `repeat` expands them in the runner. |
| The acceptance criteria named no versions and could not be observed | two | Accepted. They name 1.28.3 and 1.35.0. |
| Wording in the API reference uses "immutable" for two different things | one | Accepted. The wording is corrected in this step. |
| Cover every one of the roughly 60 schema constraints exhaustively | two, in opposite directions | Not accepted. The inventory covers each constraint keyword once, at its boundary. Checking every field's type stays with the schema comparison of Step 1.3. |

The accepted findings make the step larger than the roadmap estimated. Its size is corrected from M to L in the roadmap.

### Implementation

The step landed as two commits instead of the three the plan named. The cases of both kinds turned out to depend on the same helpers, so they were written together with the runner.

**`072ecd1` — runner, bases, cases, inventory, sensitivity test.**

- `test/api/table_runner_test.go` loads the table, builds each case from its base, sends it, and checks the answer. One control plane serves the package (`TestMain` in `table_main_test.go`); each case runs in its own namespace as a subtest, and a failure does not stop the others.
- `test/api/table/bases.yaml` holds a minimal and a full base for each kind. `clusterstore.yaml` holds 42 cases and `worker.yaml` 105.
- `test/api/table_inventory_test.go` derives the inventory from the CRDs under `api/`: 18 CEL rules, 91 schema constraints, 22 defaults, and the two lists declared as maps. `checkCoverage` fails on any entry without a case. `TestInstalledCRDShape` checks the parts that a validation case cannot reach: the spec-version annotation, the short names, the list types of the conditions, and the scale paths of the installed CRDs.
- `TestTableSensitivity` replaces each CEL rule in the installed CRD with `true`. With the rule in place, every case bound to the rule must be rejected; without it, every one of them must be accepted. The rule is then restored, with a retry on conflict, and the test waits until it rejects again.
- The harness gained `StartMain` and `Close` for the shared control plane, `CRDFiles`, `Documents`, and `ResourceFor`.

**What the runner had to learn about the API server.** These points are not documented in one place and shaped the assertions:

- A CEL error names the scope of its rule as its field, for example `spec` for a rule attached to `spec`, and prefixes the message with the type of the invalid value. A case that names only a message therefore expects the field of the rule's scope and matches the end of the message. A rule at the root of the schema has no field, and the server reports the field as the string `<nil>`.
- The type of a cause depends on the keyword: `FieldValueRequired` for a missing required field, `FieldValueNotSupported` for an enum, `FieldValueTooLong` for `maxLength`, `FieldValueTooMany` for `maxItems` and `maxProperties`, `FieldValueDuplicate` for a repeated key of a list declared as a map, and `FieldValueInvalid` for everything else, including `minLength`, `minimum`, and `maximum`.
- When the schema is violated, the server skips the CEL rules and adds a cause saying so. The runner ignores that cause.
- An error of the `status` subresource names its fields relative to `status` (`phase`, `conditions[0].reason`), except the duplicate-list-key error, which is absolute (`status.conditions[1]`). The runner accepts both forms.
- Some requests break two constraints at once, although the case intends one: a negative replica count also violates the scale path that Kubernetes validates itself, and a grace period below 15 seconds violates the schema minimum as well as the CEL rule. Such cases list the second message under `also`, so the runner still checks that exactly these constraints fired.
- A `required` list on array items belongs to the path ending in `[]`; the identifier of such a constraint is `schema:<Kind>:<path>[]:required`.
- One schema constraint cannot be violated by any object: the length limit on `allowedNamespaces.from`, whose enum only allows shorter values. It exists to bound the cost of a CEL rule and is listed in `unreachableSchema` with that reason.
- The full base of the `Worker` sets `replicas` to a value other than the default. The tests of `/scale` remove the field before creating the object, so that the default is what the scale reads.

**`dfc58a0` — status and scale semantics, wording.**

- `test/api/subresource_test.go` pins, for both kinds, that a status write leaves the spec and `metadata.generation` unchanged even when the request carries a changed spec, and that an update of the main resource cannot change a status that was written before. A spec update raises the generation by one; a request that changes nothing does not.
- For the `Worker`, the test uses the scale client of `client-go`, as an HPA does, because the dynamic client has no methods for the `/scale` subresource. A read returns `spec.runtime.replicas` as the desired count, `status.replicas`, and `status.selector`. A write changes `spec.runtime.replicas` and no other field, and raises the generation by one. A negative count is invalid, a stale resource version is a conflict, and the `ClusterStore` has no `/scale` endpoint.
- `docs/api-reference.md` called the OCI reference immutable. Only the content behind the digest is: the field can be updated to another digest. The wording now says so.

### Verification

| Check | Result |
| :--- | :--- |
| `TestTable` | 147 cases pass on Kubernetes 1.28.3 and on 1.35.0 |
| `checkCoverage` | every one of the 18 CEL rules, 90 reachable schema constraints, and 22 defaults has a case or a read-back |
| `TestInstalledCRDShape` | pass on both versions |
| `TestTableSensitivity` | all 18 rules: with the rule in place every bound case is rejected, without it every bound case is accepted; the package takes about 7 seconds |
| Status and scale tests | pass on both versions |
| `go test ./...` on 1.28.3 and on 1.35.0 | pass |
| `hack/lint.sh`, `hack/build.sh`, `hack/verify-crds.sh` | pass, 0 lint issues |
| Kubernetes 1.25.0 | not run: the API server rejects the `Worker` CRD there (risk R8, Step 1.4) |
| CI workflow | not run: the repository has no remote |

The acceptance criteria are met, with the same two gaps as Step 1.1: no CI run yet, and no run on 1.25.0 before Step 1.4.

### Implementation review

One reviewer read the three commits (`072ecd1`, `dfc58a0`, and the record `1b7cc04`) and ran the tests on both Kubernetes versions. All findings were accepted and fixed in a fourth commit, `ff4e233`; after it, `go test ./...` passed on 1.28.3 and 1.35.0.

| Severity | Finding | Fix |
| :--- | :--- | :--- |
| blocker | The sensitivity test passed without proving anything for three of the 18 rules. It gave every case a fresh short name, so the three cases of the rule on `metadata.name` never reached that rule, and it built update cases already holding the target value, so the update changed nothing. | The attempt keeps the name of a case with `keepName`, builds the create phase first and applies the update phase to the created object, and checks every case bound to a rule, not only the first. |
| major | With the rule in place, a bound case could be accepted for another reason, and the test would not notice. | The test now requires every bound case to be rejected before the rule is removed and accepted after it. |
| major | A `via: status` case with a read-back compared the sent status with itself, because the answer of the server was discarded. | The read-back compares the object returned by the status write. |
| major | The multi-byte case for `inline.code` was 65,536 bytes, which is within the limit whether the schema counts bytes or characters, so it would not change in Step 1.4; `wranglerJson` had no multi-byte case. | Both cases are one past the limit in bytes and within it in characters, and carry `flips: step-1.4`. |
| major | The too-long bucket had no scheme, so the pattern would still reject it if the length limit were dropped. | The value is one character past the limit and otherwise valid. |
| major | The status test sent an unknown field of the spec, which every endpoint prunes. | The request changes a field of the schema instead. The test of the main update now also writes a status first and checks that the update cannot overwrite it. |
| major | A rejection could pass for the wrong reason: the type of the cause was not checked, the fragments under `also` could be satisfied by the primary cause, and the field of a root rule was not checked. | The cause of the case must match its field, its type, and its message, and is taken out of the list before the fragments are matched. The type is derived from the keyword of the rule. |
| minor | Restoring a rule after the sensitivity test had no retry on conflict and did not wait for the rule to take effect; a rule was found by its message alone. | The restore retries on conflict and waits until a bound case is rejected again; rules are found by kind and message, and the test knows the name of its CRD from the inventory. |
| minor | The full base of the `Worker` left out `secretRefs[].optional` and `prefix`, `keys[].as`, and parts of the two selectors of an ingress peer; `wranglerJson` was never read back. | The base sets these fields, the case for defaults behind opt-in parents sets `secretRefs`, and a new case reads back a full object with an inline source. |
| minor | The shape test read the list types from the files on disk, not from the installed CRDs, and did not check the key of the list; the `ClusterStore` had no case for two conditions of one type. | The test reads the installed CRD and checks the list type and its key; the case was added. |
| minor | The scale test used the same number for `spec.runtime.replicas` and `status.replicas`. | `status.replicas` is 4 and the desired count is the default 2. |
| minor | The update phase of a case could name an unknown rule; the record of the read-back defaults was not reset between runs; objects created before a rejected status write were not deleted. | All three fixed. |
| nit | A left-over switch for the coverage check, a YAML reader that did not skip empty documents, a namespace created for a cluster-scoped object, and numbers in this record. | All removed or corrected. |

The reviewer confirmed that the acceptance criteria are met on Kubernetes 1.28.3 and 1.35.0, with the same two gaps as before: no CI run yet, and no run on 1.25.0 before Step 1.4.

---

## Step 1.3 — Generated CRDs

### Plan

**Goal.** The Go types under `api/v1alpha1/` become the source of the two CRDs (decision D1), after a spike proves that the generated schema matches the handwritten one. From this step on, `make manifests` writes the CRDs, `make generate` writes the deepcopy code, and `make verify-crds` fails when a committed file differs from what the types would generate. The behaviour table of Step 1.2 is the safety net: its case files must pass unchanged.

**Why a spike first.** Risk R3 expects constructs that markers cannot express. A first reading of `controller-gen` v0.23.0 says that all three have a marker: `+kubebuilder:validation:XValidation` on the root type emits the rule on `metadata.name`, `+kubebuilder:metadata:annotations` sets the spec-version annotation, and `+kubebuilder:default={}` emits `default: {}`. The spike decides whether this holds for the whole schema. It generates into a scratch directory and leaves `api/kworkerd.io/` unchanged.

**Types (`api/v1alpha1/`, commit 1).**

- `groupversion_info.go` carries `+groupName=kworkerd.io` and `+kubebuilder:object:generate=true` and defines the group version `v1alpha1`.
- For each kind, a root type that embeds both `metav1.TypeMeta` and `metav1.ObjectMeta`, with `+kubebuilder:object:root=true`, `+kubebuilder:resource:path=<plural>,scope=<Namespaced|Cluster>,shortName=<name>`, one `+kubebuilder:printcolumn` per column of the handwritten CRD, `+kubebuilder:subresource:status`, and for the `Worker` `+kubebuilder:subresource:scale:specpath=.spec.runtime.replicas,statuspath=.status.replicas,selectorpath=.status.selector`. The annotation marker `+kubebuilder:metadata:annotations="kworkerd.io/spec-version=v1alpha1"` goes on the root type of each kind. A `WorkerList` and a `ClusterStoreList` with `+kubebuilder:object:root=true` complete each kind.
- The spec and status types and their nested types. Every field carries a marker for what the handwritten node declares: type and format, enum, pattern, minimum, maximum, the length and item limits, defaults, `+kubebuilder:validation:XValidation` for every CEL rule with its exact message, `listType: map` with `listMapKey: type` on `status.conditions`, `maxProperties` on the label maps, and `intstr.IntOrString` for the six int-or-string nodes and the quantity-like fields.
- Types whose upstream form differs from the handwritten schema are declared in the package: the condition, the label selector with its enum on `operator` and its limits, and the resource requirements without `claims`. `metav1.Condition`, `metav1.LabelSelector`, and `resource.Quantity` are not used, because they add constraints that the handwritten schema does not have or drop some that it has.
- A field is required when the handwritten node lists it under `required`: it has no `omitempty` or `omitzero` tag. Every other field is a pointer or carries `omitempty`.
- Patterns and CEL rules are written in backticks, because single quotes and escaped double quotes do not survive the marker parser.
- Descriptions are the text of the handwritten node. The Go comment of a field carries that text, so that the generated schema documents the same thing.

**Spike — generation and comparison (commit 1).**

- Generation runs from the repository root, with the binary path that `go -C tools tool -n controller-gen` prints, because `go -C tools tool controller-gen` would run inside `tools/` and fail to find `./api/...`:
  `"$controller_gen" crd paths=./api/v1alpha1 "output:crd:dir=<absolute scratch directory>"`.
- `internal/crdcheck` gains a `diff` function and a `crdcheck diff <dir a> <dir b>` command. It decodes both files with `go.yaml.in/yaml/v3` and compares nodes by value and tag, so that an absent key, a `null`, and an empty map stay apart. It walks every key of both documents and reports every difference that is not on the ignore list. The ignore list holds the annotation `controller-gen.kubebuilder.io/version`, which the generator adds and the generated CRDs keep, and the upstream descriptions of `apiVersion` and `kind`.
- `required` entries and the entries of `x-kubernetes-validations` are compared as sets; printer columns are compared in order. Descriptions are compared after whitespace is collapsed and are reported in a section of their own.
- Unit tests change one keyword at a time on a small synthetic CRD and require a report for each, as the sensitivity test does for the CEL rules.
- The spike report is produced by one `go run` of the command, and its output is pasted into this file under "Spike report". The scratch CRDs are not committed.
- The report has one row per difference: the path, the keyword, both values, the cause, and the resolution.

**Spike exit.** The switch goes ahead when every difference is resolved by a marker or falls into one of three classes:

- *Tool annotations* on the ignore list.
- *Upstream descriptions* of `apiVersion` and `kind`, which the generator takes from the Go types of Kubernetes and the handwritten schema does not have.
- *Descriptions* whose text differs only in whitespace.

A difference in any schema keyword, after the markers were corrected, means that one of three things applies: a patch at the level of the CRD, a patch below the root schema, or the fallback of D1. A patch is written only for what the report lists, as an RFC 7386 JSON merge patch in `api/patches/`, kept outside the directory that every loader reads as CRDs, and applied by a small command `internal/crdcheck/cmd/patch-crds`. A patch below the root schema is not attempted: the handwritten YAML stays the source, and the types of commit 1 are removed. The spike table is reviewed by one reviewer before the switch starts.

**Switch (commit 2).**

- *Pipeline.* `make manifests` and `hack/manifests.sh` run `controller-gen crd` into `api/kworkerd.io/v1alpha1/` and then the patch command, when a patch exists. The generated names are `kworkerd.io_clusterstores.yaml` and `kworkerd.io_workers.yaml`; the handwritten files are deleted in the same commit. `make generate` and `hack/generate.sh` run `controller-gen object` for `api/...`. The new scripts are committed with the executable bit. The `Makefile` targets `generate` and `manifests` no longer fail with "no API types yet".
- *Verification.* `make verify-crds` and `hack/verify-crds.sh` regenerate the CRDs and the deepcopy code into a temporary directory, require the same file list as `api/kworkerd.io/v1alpha1/` and `api/v1alpha1/`, and fail on any byte difference after line endings are normalised to LF. They then run every test of `internal/crdcheck` and the installation test as before. The script stages nothing. The CI `verify` job runs `make generate manifests` and then `git add -A && git diff --cached --exit-code`, which also catches stale deepcopy code and untracked files.
- *Install manifests.* `config/crd/kustomization.yaml` references `../../api/kworkerd.io/v1alpha1` and copies nothing, as the roadmap and the layout of Step 1.1 ask. `kubectl kustomize config/crd` must print the two CRDs.
- *Links and docs.* `README.md` and `docs/api-reference.md` point at the new file names. `docs/development.md` lists `generate` and `manifests` and describes the new `verify-crds`. The table in the Step 1.1 plan that says what `verify-crds` does from this step on stays as written.
- *Unchanged table.* `git diff --exit-code ff4e233 HEAD -- test/api/` must be empty. A change to the runner or the inventory is allowed only when it is recorded here with its reason; a change to a case file is not allowed.
- *Inventory.* The coverage check must pass with the same entries: an added or dropped rule, constraint, or default fails it.

**Minimum Kubernetes version.** Decision D11 names 1.25 and risk R8 is resolved in Step 1.4. This step neither needs nor changes the minimum. Nothing written in this step states one. `TestCRDsInstall` is run on 1.25.0 once before and once after the switch; the list of rejected rules must be the same, and it is the baseline of Step 1.4.

**k3d smoke test.** After the switch, the CRDs are installed into a k3d cluster, which covers the path through `kubectl` that envtest does not. Mistral Large 4 writes the test plan and reviews the results; the plan is recorded under "k3d test plan" before the cluster is created. The plan names at least:

- the image `rancher/k3s:v1.35.5-k3s1`, the version that `k3d` v5.9.0 uses by default and that the CI matrix covers;
- the cluster `kcelld-block1`, created with `--kubeconfig-update-default=false --kubeconfig-switch-context=false` and used through a `KUBECONFIG` file of its own; the current context of the user and the kubeconfig file are compared before and after;
- only `k3d cluster create` and `k3d cluster delete` for that name; no `podman` prune, because the user's cluster `multi-region-poc` is stopped and a prune would remove its containers;
- the checks: `kubectl apply --server-side` of the directory, both CRDs `Established`, the short names in `kubectl api-resources`, the printer columns in `kubectl get`, the examples applied, one CEL rejection through `--dry-run=server`, and `kubectl explain worker.spec.runtime.replicas`.

**Deviations from the roadmap.**

- The roadmap names a kustomize patch for what markers cannot express. The patch is written only if the spike needs one, and then as a JSON merge patch applied by a command of this repository, because `kustomize` is not installed on every machine that runs the scripts.
- The roadmap lists the deepcopy code under sub-block 1.6 as well. It is generated here, together with the CRDs, because one generator writes both.
- The fallback of D1 is kept open: if a marker cannot express a construct below the root schema, the handwritten YAML stays the source.

**Commits.** Two: the spike (types, `diff` with its tests, report in this file), then the switch (pipeline, verification, install manifests, links, deleted handwritten files). The k3d records are a third commit.

**Acceptance.**

1. The spike report, produced by `go run ./internal/crdcheck/cmd/crdcheck diff api/kworkerd.io/v1alpha1 <scratch>`, lists every difference with its resolution, and one reviewer has read it.
2. `hack/manifests.sh` writes `kworkerd.io_clusterstores.yaml` and `kworkerd.io_workers.yaml` from the types, and no handwritten CRD remains.
3. `hack/verify-crds.sh` passes; after a marker of one field is changed, it fails and names the file; the change is reverted.
4. `git diff --exit-code ff4e233 HEAD -- test/api/` is empty, and `go test ./...` passes on Kubernetes 1.28.3 and 1.35.0.
5. `hack/lint.sh` and `hack/build.sh` pass, and the images still build.
6. `kubectl kustomize config/crd` prints the two CRDs.
7. The k3d test plan is written, executed, and its results reviewed.

**Out of scope for this step.** Changing any rule or its message (Step 1.4); registering the types in a scheme and generating clients (Step 1.5, roadmap sub-block 1.6); `config/` directories other than `config/crd`; a `PROJECT` file, which `controller-gen` does not need when it is given `paths` on the command line.

### Plan review

Four independent reviewers read the first version of this plan. Two of them ran `controller-gen` v0.23.0 on sample types outside the repository.

| Finding | Reviewers | Handling |
| :--- | :--- | :--- |
| `go -C tools tool controller-gen paths=./api/...` cannot work: the tool runs inside `tools/` and does not find `./api/...` | four | Accepted. The generator is called by the path that `go -C tools tool -n` prints, from the repository root. |
| The generated file names are `<group>_<plural>.yaml`, not `<group>_<version>_<kind>.yaml` | four | Accepted. |
| A patch file in `api/kworkerd.io/v1alpha1/` would be loaded as a CRD by the harness, the structural check, and the inventory | four | Accepted. A patch lives in `api/patches/`. |
| The three constructs of risk R3 have markers in v0.23.0; the patch step should not be planned unconditionally | four | Accepted. The patch is conditional on the spike report. |
| Acceptance 4 compared the table with a commit that predates the table | three | Accepted. The base is the last commit of Step 1.2, and the runner and the inventory are part of the comparison. |
| The printer columns were in neither the types nor the comparison | four | Accepted. They are markers and are compared in order. |
| The comparison listed what to compare and would miss a keyword nobody thought of | two | Accepted. It walks every key and reports anything not on the ignore list. |
| Descriptions are rebuilt from Go comments and would flood the report | three | Accepted. They are compared after whitespace is collapsed and reported separately; the types carry the handwritten text. |
| Standard upstream types add or drop constraints against the handwritten schema | one | Accepted. The condition, the selector, the resource requirements, and the quantities are package-local types. |
| The types lack list kinds, package markers, the root-type embedding, a quoting rule, and the rule for required fields | three | Accepted. Listed under "Types". |
| Deepcopy code was generated but never verified; `git add -A` in the local script is a side effect | two | Accepted. The local check compares files in a temporary directory; CI runs `make generate manifests` and then the staged diff. |
| The spike test never failed and would run the generator on every test run | two | Accepted. The comparison is a library function with unit tests; the report comes from one `go run`. |
| The spike exit rule had no measure and no review before the switch | two | Accepted. The rule names the two classes of accepted differences, and one reviewer reads the report. |
| `config/` was out of scope although the roadmap and Step 1.1 ask for a reference | three | Accepted. `config/crd/kustomization.yaml` references the directory. |
| The departures from the roadmap were not recorded | two | Accepted. Listed under "Deviations from the roadmap". |
| The k3d test had no version and no checks, and would switch the kubeconfig of the user; a container prune would destroy the stopped cluster `multi-region-poc` | two | Accepted. Listed under "k3d smoke test". |
| The minimum Kubernetes version was not addressed | one | Accepted. The step does not change it and records the baseline for Step 1.4. |
| `docs/development.md` was missing from the documentation updates | two | Accepted. |
| `nullable` was named although no handwritten node uses it; the wording "without touching `api/`" was inaccurate | two | Accepted. Both corrected. |

### Spike report

**Command.** From the repository root:

```bash
controller_gen="$(go -C tools tool -n controller-gen)"
"$controller_gen" crd paths=./api/v1alpha1 "output:crd:dir=<scratch>"
go run ./internal/crdcheck/cmd/crdcheck diff api/kworkerd.io/v1alpha1 <scratch>
```

`paths=./api/...` did not resolve to a package on this machine (the generator reported "no Go files in api"), so the pipeline names the package.

**Result.** After the corrections below, the command reports `Schema differences: 0` and `Description differences: 0` for both CRDs. Every construct of the handwritten schema has a marker in `controller-gen` v0.23.0. Risk R3 does not materialise: there is no patch step, and decision D1 takes its first exit.

**How the types were written.** The types were produced from the handwritten schema by a one-off conversion script that was not committed, then read field by field. The comparison and the test runs below, not the script, are the evidence.

| # | Difference in the first generation | Cause | Resolution |
| :--- | :--- | :--- | :--- |
| 1 | The annotation `kworkerd.io/spec-version` was absent. | The marker `+kubebuilder:metadata:annotations` belongs to the root type of a kind, not to the package. | The marker is on the root type. |
| 2 | The rule on `metadata.name` was absent. | The rule was not written as a marker on the root type. | `+kubebuilder:validation:XValidation` on the root type of the `Worker`. |
| 3 | The rule on each item of `httpIngressFrom` was absent. | A rule on the items of a list belongs to the type of the items, not to the field. | The marker is on the item type. |
| 4 | The values of the resource requests and limits were strings. | The handwritten schema declares them int-or-string. | `map[string]intstr.IntOrString`. |
| 5 | Every rule on an object type appeared twice. | The rule was written both on the field and on the type. | Each rule is written once, on the field, except for the rules of list items. |
| 6 | `apiVersion` and `kind` carried the description of the upstream Go types. | The generator takes these from `metav1.TypeMeta`. | Not part of the contract; the comparison ignores them. |
| 7 | Types had descriptions that the handwritten schema does not have. | The first draft documented every type in its doc comment, and the generator turns a doc comment into the description. | A type without a description in the handwritten schema has a comment that is separated from the declaration by a blank line. |
| 8 | Two fields that share one schema had different descriptions (`resources` and `stageResources`). | One Go type has one description. | The descriptions moved to the two fields; the type is shared. |
| 9 | The generated files carry `controller-gen.kubebuilder.io/version`. | The generator adds it. | Kept: it records what generated the file. The comparison ignores it. |

**Findings of the review of this report.** One reviewer read the report, reproduced the comparison with an independent script, and gave the go-ahead for the switch. The findings were folded in before the switch:

| # | Finding | Resolution |
| :--- | :--- | :--- |
| 10 | The condition was declared three times: once by hand and once per kind under a generated name. | One `Condition` type, used by both kinds. Its comment is not a doc comment, so that it adds no description. |
| 11 | The annotation marker was also on the package, where the generator ignores it. | Removed from the package. |
| 12 | Fields with `format: int32` were `*int`. | `*int32`. |
| 13 | Identical types were declared twice under different names (`PeerSelector`, `LocalObjectRef`, `KeyMapping`, `ResourceRequirements`), and four names broke the initialisms of Go (`CaBundle`, `IpBlock`, `HttpIngress`, `Oci`). | One type per schema, and the Go initialisms. |
| 14 | The comparison ignored the description of `metadata`, matched the two ignore rules by suffix anywhere in the tree, and treated an absent, a null, and an empty description alike. A file with two documents was read as one, and a key set twice was read once. | The rules are anchored to the root of the schema and to the annotations of the CRD; a description that is not a plain string is a schema difference; a file must hold one document; a repeated key is an error. |
| 15 | The exit rule did not name the upstream descriptions that the comparison ignores, and row 8 named paths whose descriptions are in fact the same. | Both corrected above. |

**Correction to the comparison.** The first form of the comparison treated `required` entries and rules as sets, so a rule that appeared twice compared equal to one that appeared once. Difference 5 was found only after the comparison began to count entries. A test now pins that a repeated entry is reported.

**Evidence beyond the comparison.** The generated CRDs were put in place of the handwritten ones for one run, without a change to any test or case file, and the handwritten files were restored afterwards:

| Check | Result |
| :--- | :--- |
| `go test ./test/api/` with the generated CRDs, Kubernetes 1.28.3 and 1.35.0 | pass: 147 table cases, the coverage and shape checks, the sensitivity test for all 18 rules, and the status and scale tests |
| `TestCRDsInstall` on Kubernetes 1.25.0, handwritten and generated | rejected in both cases with the same rules: three rules over the cost budget and four that contribute to it. This is the baseline for Step 1.4. |
| `internal/crdcheck` tests | 24 keywords changed one at a time are each reported once, at the path of the keyword; the order of a set, the folding of a description, a comment, the tool version, and the upstream descriptions are not reported |
| `hack/lint.sh`, `hack/build.sh` | pass, 0 lint issues |

**Exit.** The switch goes ahead, with no patch step.

### Implementation

**Commit 1, `7fe6b92`: the spike.** The types under `api/v1alpha1/`, the comparison in `internal/crdcheck` with its tests and its command, and the report above. The handwritten CRDs stayed installed.

**Commit 2, `f2070d2`: the switch.**

- `hack/manifests.sh` writes the CRDs from the types into `api/kworkerd.io/v1alpha1/`, and `hack/generate.sh` writes `api/v1alpha1/zz_generated.deepcopy.go`. Both call the generator by the path that `go -C tools tool -n controller-gen` prints, from the repository root. The `Makefile` targets `generate` and `manifests` call the scripts, and both scripts carry the executable bit.
- `hack/verify-crds.sh` regenerates both into a temporary directory and compares the files with the committed ones after line endings are normalised. It reports a missing, a stale, and an extra file, and a kustomize base that does not list exactly the generated CRDs, then runs every test of `internal/crdcheck` and the installation test. The script stages nothing. The CI `verify` job runs `make generate manifests` and then `git add -A && git diff --cached --exit-code`, which also catches stale deepcopy code and files that were never added.
- `api/kworkerd.io/v1alpha1/kustomization.yaml` makes the directory a kustomize base, and `config/crd/kustomization.yaml` references it. `kubectl kustomize config/crd` prints the two CRDs; nothing is copied. The loaders that read the directory by glob skip the kustomization file.
- The handwritten files `clusterstore.crd.yaml` and `worker.crd.yaml` are deleted; the generated ones are `kworkerd.io_clusterstores.yaml` and `kworkerd.io_workers.yaml`.
- `README.md`, `docs/api-reference.md`, and `docs/development.md` point at the new names and describe how to change the API. `docs/roadmap.md` records that risk R3 did not materialise.

**Commit 3, `1b1ecae`: the k3d test plan and its results.** Written and reviewed by Mistral Large 4; see below.

**Commit 4, `b97b26c`: fixes from the two reviews of this step.** The reviews are recorded below. They changed the Go types (one type per schema, also for `KeyMapping` and `ResourceRequirements`; the types in the order of the schema; `status` as a value with an optional marker), the verification script (an extra file beside the CRDs, and a kustomize base that lists another file than the generator writes, are reported), the comparison (a test that sets a key twice goes through the directory comparison and reaches the check), and the documentation (the command that installs the CRDs).

No case file, and no line of the runner or the inventory, changed in this step.

### k3d test plan

Written before the cluster is created. It runs in Git Bash on Windows from the repository root, with `k3d` v5.9.0 and `kubectl` v1.36.1 on `PATH` and the Podman machine `podman-machine-default` running; `k3d` creates clusters through it. The behaviour table of Step 1.2 already runs the schema and all 18 CEL rules against the real kube-apiserver of envtest on Kubernetes 1.28.3 and 1.35.0; this test covers only what envtest does not, the path through `kubectl` into a complete cluster (k3s `v1.35.5-k3s1`, k3d v5.9.0 on Podman). No controller runs in the test cluster, so nothing is staged and no S3 endpoint is needed: objects are only created through the API server, and the Secrets that the examples reference are never created.

**Hard constraints.** The user's cluster `multi-region-poc` is stopped (0/1 servers, 0/3 agents) and is not touched: no `k3d` command names it, no `k3d` command carries `--all`, no `kubectl config use-context` or `delete-context`, and no `podman container prune` or `podman system prune`, because a prune would delete its containers. The current context `avelier-k3s` stays current: `k3d cluster create` switches the kubeconfig unless told otherwise, so the cluster is created with `--kubeconfig-update-default=false --kubeconfig-switch-context=false` and is used only through a `KUBECONFIG` file of its own. Every `k3d` command below runs with `KUBECONFIG` unset; every `kubectl` command of the test runs with `KUBECONFIG` exported to that file. The machine reports 2 GiB of memory and whether that fits a second cluster is not verified, so this test creates exactly one single-server cluster. The cluster is named `kcelld-block1` and is deleted at the end.

**Step 1 — Preflight: versions, the stopped user cluster, the current context, the kubeconfig checksum.** (with `KUBECONFIG` unset)

```bash
k3d version
kubectl version --client
podman machine list
k3d cluster list
kubectl config current-context
sha256sum "$HOME/.kube/config" | cut -d' ' -f1 | tee "$HOME/kcelld-block1.sha256"
```

Expected: `k3d` v5.9.0 whose default k3s image is `rancher/k3s:v1.35.5-k3s1`; `kubectl` client v1.36.1; `podman-machine-default` running; `k3d cluster list` shows `multi-region-poc` present and stopped (0/1 servers, 0/3 agents); `kubectl config current-context` prints `avelier-k3s`; the SHA-256 of `~/.kube/config` is recorded in `$HOME/kcelld-block1.sha256`. Fails when: any version differs, the current context is not `avelier-k3s`, or `multi-region-poc` is not listed as stopped — stop and report, create nothing.

**Step 2 — Create the cluster with the pinned image and the kubeconfig safeguards; wait until the node is Ready.** (`k3d` commands with `KUBECONFIG` unset, then export the test kubeconfig)

```bash
KCFG="$HOME/kcelld-block1.kubeconfig"
k3d cluster create kcelld-block1 \
  --image rancher/k3s:v1.35.5-k3s1 \
  --kubeconfig-update-default=false \
  --kubeconfig-switch-context=false
k3d kubeconfig get kcelld-block1 > "$KCFG"
export KUBECONFIG="$KCFG"
kubectl version
kubectl config current-context
kubectl get nodes
kubectl wait --for=condition=Ready node/k3d-kcelld-block1-server-0 --timeout=300s
```

Expected: the image is pulled through Podman, the container `k3d-kcelld-block1-server-0` starts, and `k3d cluster create` reports success without writing to `~/.kube/config` or switching the context; `k3d kubeconfig get kcelld-block1` writes a standalone kubeconfig to `$KCFG`; with `KUBECONFIG="$KCFG"`, `kubectl version` shows server v1.35.5+k3s1, `kubectl config current-context` prints `k3d-kcelld-block1`, `kubectl get nodes` shows exactly the one node `k3d-kcelld-block1-server-0` (control-plane), and `kubectl wait` exits 0 with `node/k3d-kcelld-block1-server-0 condition met`. Fails when: create fails — for example on insufficient memory of the 2 GiB machine, in which case the error is reported and the test stops, with no second cluster and no prune — or the node is not Ready within 300 s.

**Step 3 — Install the CRDs from `config/crd` with `kubectl apply --server-side`; check that both are Established.**

```bash
kubectl kustomize config/crd | kubectl apply --server-side -f -
kubectl wait --for=condition=Established crd/clusterstores.kworkerd.io crd/workers.kworkerd.io --timeout=120s
kubectl get crd clusterstores.kworkerd.io workers.kworkerd.io \
  -o jsonpath='{range .items[*]}{.metadata.name}{"  Established="}{.status.conditions[?(@.type=="Established")].status}{"\n"}{end}'
```

Expected: `customresourcedefinition.apiextensions.k8s.io/clusterstores.kworkerd.io serverside-applied` and `.../workers.kworkerd.io serverside-applied`. *Corrected after the first run:* `kubectl apply -k config/crd --server-side` is the one-line form of the corrected command. `kubectl apply -f config/crd/` reads the kustomization file itself as an object and fails with "no matches for kind Kustomization"; the output of `kubectl kustomize` is applied instead. `config/crd` is a kustomization referencing `api/kworkerd.io/v1alpha1`, so the two generated files are applied; the wait exits 0; the jsonpath prints `Established=True` for both CRDs. Fails when: apply reports anything but `serverside-applied`, or either CRD is not Established within 120 s (then inspect `kubectl describe crd <name>`).

**Step 4 — Checks that only kubectl shows.**

4.1 Short names in `kubectl api-resources`:

```bash
kubectl api-resources --api-group=kworkerd.io
```

Expected: two rows, `clusterstores` with short name `cstore`, `NAMESPACED` false, kind `ClusterStore`, and `workers` with short name `wk`, `NAMESPACED` true, kind `Worker`, both in api version `kworkerd.io/v1alpha1`. Fails when a short name or a scope is missing.

4.2 Printer columns of `kubectl get`, names and order:

```bash
kubectl get cstore
kubectl get wk -A
```

Expected: `kubectl get cstore` prints the header `NAME BUCKET PHASE DEFAULT READY AGE`; `kubectl get wk -A` prints `NAME NAMESPACE PHASE READY AVAILABLE DESIRED SERVICE AGE` (no objects yet, so headers only). Fails when a column name or its position differs — the spike compares the `+kubebuilder:printcolumn` markers in order, so a difference means the generated CRD drifted.

4.3 `kubectl explain` for one field of each kind:

```bash
kubectl explain cstore.spec.bucket
kubectl explain worker.spec.runtime.replicas
```

Expected: both print group `kworkerd.io`, the kind, version `v1alpha1`, and the description carried in the CRD — for `cstore.spec.bucket` the immutable `s3://`/`gs://` bucket text, for `worker.spec.runtime.replicas` the "Desired number of workerd pods ..." text that names the default of 2. Fails when a field is unknown or the description is empty.

4.4 Server-side dry run of one valid and one invalid object. Valid:

```bash
kubectl apply --server-side --dry-run=server -f examples/worker-inline.yaml
kubectl get wk hello -n default
```

Expected: exit 0 with `worker.kworkerd.io/hello serverside-applied (server dry run)`, and the follow-up `kubectl get` reports `NotFound`, proving nothing was persisted. Invalid:

```bash
kubectl apply --server-side --dry-run=server -f - <<'EOF'
apiVersion: kworkerd.io/v1alpha1
kind: Worker
metadata:
  name: tgps-too-low
  namespace: default
spec:
  source:
    inline:
      code: "export default { fetch() { return new Response('ok'); } };"
  runtime:
    terminationGracePeriodSeconds: 15
EOF
```

Expected: exit non-zero with `Error from server (Invalid)`, naming the CEL rule on `spec.runtime` of `Worker` (`docs/api-reference.md` §5, row `Worker.spec.runtime`) — rule `(!has(self.terminationGracePeriodSeconds) ? 45 : self.terminationGracePeriodSeconds) * 1000 >= ((has(self.workerd) && has(self.workerd.shutdownDelayMs)) ? self.workerd.shutdownDelayMs : 20000) + ((has(self.workerd) && has(self.workerd.clusterStopTimeoutMs)) ? self.workerd.clusterStopTimeoutMs : 8000) + 5000`, message `terminationGracePeriodSeconds must exceed (workerd.shutdownDelayMs + workerd.clusterStopTimeoutMs) by at least 5 seconds so SIGKILL never interrupts Durable Object handoff`. With `terminationGracePeriodSeconds: 15` and the defaulted workerd values (20000 + 8000), `15000 >= 33000` is false, so the API server rejects the object with HTTP 422 and persists nothing. Fails when: the invalid object is accepted, or it is rejected by a different rule or with a different message.

**Step 5 — Apply every file of `examples/`, list the objects, read one back for the defaults.**

```bash
kubectl create namespace prod
kubectl apply --server-side -f examples/
kubectl get cstore
kubectl get wk -A
kubectl get wk hello -n default -o yaml
```

Expected: `namespace/prod created` (`default` already exists; the namespaces are all the examples need — the Secret `kworkerd-r2-credentials` in `kworkerd-system` and the pull and overlay Secrets of `worker-oci-bundle.yaml` are only referenced, never created, and no controller runs, so nothing needs them); apply prints five `serverside-applied` lines — `clusterstore.kworkerd.io/prod-r2`, `secret/counter-secrets` (the second document of `worker-inline-do.yaml`), `worker.kworkerd.io/counter`, `worker.kworkerd.io/hello`, `worker.kworkerd.io/agents-app`; `kubectl get cstore` lists `prod-r2` with `BUCKET` `s3://kworkerd-cluster-state/cluster-eu1`, `DEFAULT` `true`, and empty `PHASE`/`READY`; `kubectl get wk -A` lists `counter` and `hello` in `default` and `agents-app` in `prod`, status columns empty; `kubectl get wk hello -n default -o yaml` shows the API-server defaults on the object that set only `spec.source`: `spec.storage: {deletionPolicy: Retain}` and `spec.runtime` with `replicas: 2`, `terminationGracePeriodSeconds: 45`, `networkPolicy: {}`, `telemetry: {mode: "off"}`, `workerd: {shutdownDelayMs: 20000, clusterStopTimeoutMs: 8000, verbose: false}`, `workDirSizeLimit: 1Gi`, `appDirSizeLimit: 128Mi`. Fails when: any apply is rejected (the examples are the acceptance input), an object is missing from the listing, or the defaults are absent from the read-back.

**Step 6 — Show that `/scale` is wired.**

```bash
MSYS_NO_PATHCONV=1 kubectl get --raw /apis/kworkerd.io/v1alpha1/namespaces/default/workers/hello/scale
```

*Corrected after the first run:* Git Bash rewrites an argument that starts with `/apis/` into a Windows path, and the server then answers `NotFound`. `MSYS_NO_PATHCONV=1` stops that; with it, `KUBECONFIG` must hold a Windows path (`C:/Users/<user>/kcelld-block1.kubeconfig`), because the conversion of the other arguments is switched off too. `kubectl get --subresource=scale wk hello -n default` is the way without a raw path.

Expected: a JSON `Scale` object (`apiVersion: autoscaling/v1`, `kind: Scale`) with `metadata.name: hello`, `spec.replicas: 2` — read through `specReplicasPath` `.spec.runtime.replicas` — and `status.replicas: 0` with `status.selector: ""` from the still-empty status. Fails when the path returns 404 or `spec.replicas` is not 2.

**Step 7 — Cleanup: delete the cluster, then check that the kubeconfig and the user's cluster are unchanged.** (`k3d` commands and the final checks with `KUBECONFIG` unset)

```bash
k3d cluster delete kcelld-block1
k3d cluster list
kubectl config current-context
test "$(sha256sum "$HOME/.kube/config" | cut -d' ' -f1)" = "$(cat "$HOME/kcelld-block1.sha256")" && echo KUBECONFIG-UNCHANGED
rm -f "$KCFG" "$HOME/kcelld-block1.sha256"
```

Expected: `k3d cluster delete kcelld-block1` deletes only that cluster's container and reports the cluster deleted; `k3d cluster list` no longer shows `kcelld-block1` and still shows `multi-region-poc` stopped; `kubectl config current-context` still prints `avelier-k3s`; the checksum comparison prints `KUBECONFIG-UNCHANGED`, so `~/.kube/config` is byte-identical to the Step 1 recording; the two temporary files are removed. Fails when: the cluster is still listed, the context changed, or the checksum differs — report exactly what changed before doing anything else.

**Results of the run.** The cluster was created twice: the first run completed every step but the read of `/scale`, whose output was lost, and the cleanup had already run. The second run installed the CRDs again and repeated that step. Both clusters are deleted.

| Step | Result |
| :--- | :--- |
| 1 Preflight | pass: k3d v5.9.0, kubectl v1.36.1, `podman-machine-default` running with 2 GiB, `multi-region-poc` listed as stopped, current context `avelier-k3s`, checksum recorded |
| 2 Create | pass: the cluster came up in about 25 seconds with k3s `v1.35.5+k3s1`; the node became `Ready`; `~/.kube/config` was unchanged after the creation; the test context was used through its own file |
| 3 Install | pass with the corrected command: both CRDs `serverside-applied` and `Established=True`; both carry the annotations `kworkerd.io/spec-version: v1alpha1` and `controller-gen.kubebuilder.io/version: v0.23.0` |
| 4.1 Short names | pass: `clusterstores` (`cstore`, cluster-scoped) and `workers` (`wk`, namespaced) in `kworkerd.io/v1alpha1` |
| 4.2 Printer columns | pass with the objects of step 5 in place: `NAME BUCKET PHASE DEFAULT READY AGE` and `NAME NAMESPACE PHASE READY AVAILABLE DESIRED SERVICE AGE`. The plan expected the headers from an empty list; kubectl prints `No resources found` instead, so the check moved after step 5 |
| 4.3 `kubectl explain` | pass: `cstore.spec.bucket` and `worker.spec.runtime.replicas` print the group, the kind, the version, and the description of the generated schema |
| 4.4 Dry run | pass: the valid `Worker` is accepted and not stored (`NotFound` afterwards); the `Worker` with a grace period of 15 seconds is rejected with `Invalid` and the message of the rule on `spec.runtime`, "terminationGracePeriodSeconds must exceed (workerd.shutdownDelayMs + workerd.clusterStopTimeoutMs) by at least 5 seconds so SIGKILL never interrupts Durable Object handoff" |
| 5 Examples | pass: namespace `prod` created; `prod-r2`, `counter-secrets`, `counter`, `hello`, and `agents-app` applied with server-side apply; the read of `hello` shows the defaults, among them `terminationGracePeriodSeconds: 45`, `workDirSizeLimit: 1Gi`, `appDirSizeLimit: 128Mi`, `deletionPolicy: Retain`, and the `workerd` timeouts |
| 6 `/scale` | pass with the corrected command: `{"kind":"Scale","apiVersion":"autoscaling/v1",...,"spec":{"replicas":2},"status":{"replicas":0}}`; discovery lists `workers/scale` with `get`, `patch`, and `update`; `status.selector` is absent because no controller has written a status |
| 7 Cleanup | pass: only `kcelld-block1` was deleted; `multi-region-poc` is still listed as stopped and its containers still exist; the current context is `avelier-k3s`; the checksum of `~/.kube/config` is the same before and after both runs; no container of the test cluster remains |

The test passes. Four statements of the plan were corrected by the run and are marked above: the command of step 3, the expectation of step 4.2, the command of step 6, and the expectation of `status.selector` in step 6.

**Limits of this record.** The results are a summary written after the run; the output of the commands was not kept as a transcript. The lines quoted in the table are the lines the run printed, among them the full rejection of step 4.4: `The Worker "tgps-too-low" is invalid: spec.runtime: Invalid value: terminationGracePeriodSeconds must exceed (workerd.shutdownDelayMs + workerd.clusterStopTimeoutMs) by at least 5 seconds so SIGKILL never interrupts Durable Object handoff`. The checksum of `~/.kube/config` was compared after the creation of the first cluster as well as at the end of each run. The second cluster ran the steps from the creation to the installation of the CRDs, applied `examples/worker-inline.yaml`, read `/scale`, and was then deleted; the others steps ran on the first cluster only. Never more than one cluster existed at a time. The commands of a run must share one shell, or export `KCFG` and `KUBECONFIG` again in every block, because the cleanup needs them. The existence of the containers of `multi-region-poc` was checked with `podman ps -a`, which lists the five containers of that cluster in the state `Exited`. A later test writes its output to a file per step.

**Review of the results.** Mistral Large 4 read the plan and the results against the repository and judged the test passed and the record trustworthy, with the limits above and the corrections to the plan that are marked in place. The reviewer proposes that a later run keep a transcript per step, run in independently repeatable steps, and, from Block 2 on, deploy the manager image and exercise a status write and a scale write.

**What the test does not prove.**

- Nothing about the controller: no manager runs in the k3d cluster, so no Deployment, Service, NetworkPolicy, PDB, or cluster-key Secret is created, nothing is staged, `status` stays empty, and no bucket is contacted; the missing Secrets and the absent S3 endpoint are never exercised.
- Only one of the 18 CEL rules is triggered through `kubectl`; the rest stay with the envtest behaviour table. The `oldSelf` immutability rules (`ClusterStore.spec.bucket`, `Worker.spec.storage.storeRef`) do not fire on a create dry-run and are not exercised here.
- No update, patch, delete, or status-write path of the custom resources; `/scale` is only read, not written (no `kubectl scale`, no HPA).
- Only Kubernetes 1.35.5 (k3s) on a single server through Podman: the 1.28.3 leg, the 1.25.0 install baseline of `TestCRDsInstall`, and multi-node behaviour stay with envtest. The client is kubectl v1.36.1 against server 1.35.5, a skew within ±1.
- That the committed CRDs are what the types generate (`make verify-crds`) and that `kubectl kustomize config/crd` prints them (acceptance 6) — both are checked outside this test.
- That 2 GiB of memory is enough for anything beyond this one cluster.

**Pass/fail criteria.** The test passes when every step exits 0 — or, for the invalid dry-run of Step 4.4, fails with exactly the named rule and message — and Step 7 shows the user's context, kubeconfig, and stopped cluster untouched. Any other outcome fails the step that produced it; the run stops at the first failure, deletes the cluster with `k3d cluster delete kcelld-block1` if it still exists, and reports the command output.

### Verification

| Criterion of the plan | Result |
| :--- | :--- |
| 1. The spike report, produced by `go run ./internal/crdcheck/cmd/crdcheck diff`, lists every difference and was read by one reviewer | met: 0 schema and 0 description differences after 15 corrections; the reviewer reproduced the comparison with an independent script and gave the go-ahead |
| 2. `hack/manifests.sh` writes the two CRDs, and no handwritten CRD remains | met: `kworkerd.io_clusterstores.yaml` and `kworkerd.io_workers.yaml` are the only CRD files |
| 3. `hack/verify-crds.sh` passes and fails on a changed marker | met: a changed `MinLength` reports `STALE` and names the file; an extra file reports `EXTRA`; a kustomize base that lists another file reports `KUSTOMIZATION` |
| 4. `git diff --exit-code ff4e233 HEAD -- test/api/` is empty; `go test ./...` passes on 1.28.3 and 1.35.0 | met |
| 5. `hack/lint.sh` and `hack/build.sh` pass; the images build | met: 0 lint issues; both images build with Podman |
| 6. `kubectl kustomize config/crd` prints the two CRDs | met |
| 7. The k3d test plan is written, executed, and reviewed | met, with the limits recorded under the results |

Not run: the CI workflow, because the repository has no remote.

### Implementation review

One reviewer checked the spike, the switch, and the record, and ran the scripts in a copy of the repository. The findings and their handling:

| Severity | Finding | Handling |
| :--- | :--- | :--- |
| major | The verification script ignored an extra file in the CRD directory whose name did not start with `kworkerd.io_`, would print a confusing message if the generator wrote nothing, and did not check that the kustomize base lists the generated CRDs. | Accepted: each check is in the script, and a test run shows each message. |
| major | The test for a key set twice did not reach the check, and the check did not descend into every sequence. | Accepted: the test goes through the directory comparison with the repeated value last, and the check recurses by node kind. |
| minor | `KeyMapping` and `ResourceRequirements` were still declared twice. | Accepted: one type each; the two descriptions of the resource fields moved to the fields. |
| minor | The record lacked the commit names, the verification table, and the review of the k3d results. | Accepted: all three are recorded. |
| minor | `docs/development.md` described the tools as they ran before this step and gave no command to install the CRDs. | Accepted. |
| minor | The Go types were ordered from the leaves up, carried a comment on every type that was wrong for the shared ones, held `status` as a pointer, and used strings for dates. | Partly accepted: the types follow the schema, the comment is neutral, and `status` is a value. The strings stay: `metav1.Time` would add a description to the schema, which the comparison would report. |
| minor | The harness repeated the glob of the structural check without a test of its own. | Accepted: the harness calls the one implementation. |
| nit | A test in the wrong group, a null check written twice, a command in the acceptance criteria that `go run` cannot run, a sentence in the README that spoke of language-agnostic schemas, and `*int` for two fields without a format. | Accepted, except the last: `int32` would add `format: int32` to the schema, which the handwritten schema does not have. |

## Step 1.4 — API hardening

### Plan

**Goal.** Roadmap sub-block 1.5: the rules that the roadmap review found missing, the decision D12 on `spec.storage.storeRef`, and risk R8, so that the CRDs are accepted by Kubernetes 1.25.0 again and envtest returns to it. Every change is proven by the behaviour table: an old case still passes, each new rule or limit gets cases that the coverage check lists, and each new CEL rule gets a rejected case that the sensitivity test flips.

**Assumption.** Decision D11 keeps the minimum at Kubernetes 1.25. The user has not answered the open question whether to raise it to 1.28. The reviews of this plan found a second reason to revisit that decision, recorded under "Known gap on 1.25" below. If the minimum is raised, part 1 stays as written (the rewrites are also accepted by newer versions), the version gate of part 6 is removed, and the CI matrix loses its first leg.

**Baseline (measured on 1.25.0).** The API server refuses the `Worker` CRD. Three rules exceed the per-rule budget of 10,000,000, and the three of them together push the schema over its budget of 100,000,000. The root rule on `metadata.name` is listed only as a contributor: it costs about 2.8 million, under the per-rule budget, and needs no change.

**1. Risk R8: three rules rewritten, messages unchanged.** Each rewrite is one rule with the message it has today, because the cases of the table are bound to the messages and the sensitivity test finds a rule by its message. A rule is therefore never split.

| Rule | Why 1.25.0 refuses it | Rewrite | Estimated cost after |
| :--- | :--- | :--- | :--- |
| `spec.source.oci.subPath` | the elements of `split()` are priced as strings without a bound, although the field is limited to 512 characters | `!self.matches("(^\|/)[.][.]?($\|/)")` | about 1,000 |
| `spec.storage` | `has(...) == has(...)`, a comparison of two boolean results | `(!(has(self.storeRef) ? !has(oldSelf.storeRef) : has(oldSelf.storeRef)) && (!has(self.storeRef) \|\| self.storeRef == oldSelf.storeRef))` | about 314,000 |
| `spec.runtime.telemetry`, first rule | the same comparison of two boolean results | `(!(has(self.mode) && self.mode == "otlp") \|\| (has(self.otlpEndpoint) && size(self.otlpEndpoint) > 0)) && (!(has(self.otlpEndpoint) && size(self.otlpEndpoint) > 0) \|\| (has(self.mode) && self.mode == "otlp"))` | 16 |

The `subPath` pattern is written with `[.]` so that the marker needs no backslash: a single backslash inside a backtick rule reaches CEL unescaped and the rule fails to compile. Before the `subPath` rule is rewritten, cases are added that distinguish the old from the new form: `./x`, `x/..`, `x/../y`, and `x/.` are rejected, and `...`, `.open-next`, and `x/.../y` are accepted. Today only `dist/./x` covers the rule.

The order of work: rewrite one rule and run the table and the sensitivity test on 1.28.3; rewrite the next; then run everything on 1.25.0. When both CRDs are accepted there, `ENVTEST_K8S_VERSION` returns to `1.25.0` in the `Makefile`, `hack/test.sh`, and `hack/verify-crds.sh`, `docs/development.md` names the new default, and the CI matrix runs 1.25.0, 1.28.3, and 1.35.0. 1.28.3 stays because the API server behaves differently from 1.25.0 in one place (part 6).

**2. Decision D12: `storeRef` after creation (risk R4).** The spike ran during the plan review on 1.25.0, 1.28.3, and 1.35.0, and answered its three questions with yes: the API server accepts a transition rule at the root of the schema, the estimator of 1.25.0 accepts its cost (2), and the rule reads the stored `status.storeName` during an update of the main resource. The rule is implemented in two parts:

- The rule on `spec.storage` is relaxed to `!has(oldSelf.storeRef) || (has(self.storeRef) && self.storeRef == oldSelf.storeRef)`, with the message it has today. A `storeRef` that is set cannot be changed or removed; a `Worker` without one may get one.
- A new rule on the root of the `Worker` type locks the field once the object is pinned: `!(has(oldSelf.status) && has(oldSelf.status.storeName)) || has(oldSelf.spec.storage.storeRef) || !has(self.spec.storage.storeRef)`, with the message `spec.storage.storeRef cannot be set after status.storeName is pinned`. The guard on `oldSelf.status` is required: without it, every update of a `Worker` that has no status fails with `no such key: status`.

Cases: `worker-storeref-cannot-be-set-later`, marked `flips: step-1.4`, is now accepted and the marker is removed; a new case writes `status.storeName` and is then rejected when it sets `storeRef`, with the message of the root rule; a new case shows that an update which leaves `storeRef` unset is accepted on a pinned `Worker`. The two existing cases of the rule on `spec.storage` keep their field and message. The sensitivity test learns to write the status phase of a case before it removes a rule, so that the case of the root rule can be flipped.

Two things follow for the controller and are recorded in the table of controller-side checks: a writer of `status` can clear `status.storeName` and so unlock `storeRef` on a `Worker` that has none, so the controller never clears it; and the controller pins `status.storeName` with the resource version at which it resolved the store.

**3. New rules and limits.** Each new rule has a message of its own that names its path, because the sensitivity test identifies a rule by its kind and its message. The inventory checks that no two rules of one kind share a message.

| Constraint | Where | Form | Cost on 1.25.0 |
| :--- | :--- | :--- | :--- |
| No two entries share a `name` | `configMapRefs`, `secretRefs`, `secretsStoreRefs`, `pullSecretRefs`, `imagePullSecrets` | `+listType=map` with `+listMapKey=name` | none |
| No two entries share a `key` | the three `keys` lists | `+listType=map` with `+listMapKey=key` | none |
| `In` and `NotIn` need at least one value; `Exists` and `DoesNotExist` need none | `ClusterStore` `allowedNamespaces.selector.matchExpressions[]`; `Worker` ingress peer `matchExpressions[]` | one CEL rule per kind | about 1.2 million for the peer |
| Every key of `spec.env.vars` is a valid binding name | `vars` | `self.all(key, key.matches("^[A-Za-z_][A-Za-z0-9_]*$"))` on the `vars` field | about 2,600 |
| `storeRef` is a valid name of a `ClusterStore` | `spec.storage.storeRef` | `maxLength: 253` and `pattern: ^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$` | none |
| `inline.code` and `wranglerJson` are limited in bytes | the two fields | CEL `size(bytes(self)) <= 65536` and `<= 16384`, with messages of their own | under 30,000 each |
| Limits for the cost estimator of the peer rule | ingress peer `matchExpressions[]`, its `values[]`, and `httpIngressFrom[]` | `maxItems: 64` on each | |

- Duplicate entries are declared in the schema, not in CEL. A CEL rule that compares every pair of a list is refused by the cost estimator of 1.25.0 for the `keys` lists at any practical limit, and the lists declared as maps reject a duplicate on create and on update on all three versions. The limit of 256 entries that the first version of this plan named is therefore dropped: no limit is added.
- The rule on `matchExpressions` follows the API server of Kubernetes, which refuses values for `Exists` and `DoesNotExist`.
- The `storeRef` pattern does not accept the empty string. The case `worker-storeref-empty` is then rejected by two constraints, `minLength` and the pattern, and is changed to say so.
- The byte limits use `bytes`, which the CEL library of 1.25.0 provides. If the API server of 1.25.0 refuses the rule, the fields stay limited in characters, the reason is recorded here, and the two multi-byte cases keep their expectation. The comments of the two fields in the Go types say "64 KiB" and "16 KiB" and stay correct.

**4. Cases.** Every new rule and every new limit gets a rejected case and an accepted case; every limit gets a case at the limit and one past it. The cases of the rules of 1.25.0 use values that only the rule rejects. Cases that change their expectation are listed here with the reason: the three marked `flips: step-1.4` (`worker-inline-code-multibyte-past-limit-in-bytes`, `worker-wrangler-json-multibyte-past-limit-in-bytes`, and `worker-storeref-cannot-be-set-later`) and `worker-storeref-empty`. At the end, `grep -c "flips:" test/api/table/*.yaml` prints nothing, and a comparison of the case files with the commit before this step shows only new cases and these four.

**5. Runner and inventory.** Four changes, each made in the commit of the case that needs it:

- A case may name `minServerVersion`. The runner skips the case on an older server and reports the skip with the reason.
- The sensitivity test writes the status phase of a case before it updates the object.
- `repeat` builds a list from a template object, for the list of ingress peers.
- The inventory lists each field declared as a map, and refuses two rules of one kind with one message.

**6. Known gap on 1.25.** Two cases of Step 1.2, `clusterstore-status-conditions-with-one-type` and `worker-status-conditions-with-one-type`, are rejected by 1.28.3 and 1.35.0 and accepted by 1.25.0: the API server of 1.25 checks duplicate keys of a list declared as a map on the main resource only, not on the status subresource. The check was added to the status path in 1.26. The two cases name `minServerVersion: 1.26.0` and the runner skips them on 1.25.0. The table of controller-side checks records that the controller must write conditions as a map keyed by type, so that it never produces a duplicate on a server that would accept one.

**7. Documentation.** `docs/api-reference.md` states the minimum version, 1.25, with the two reasons: the rules use transition rules with `oldSelf`, and the CRDs are written for the cost estimator of 1.25. It describes the byte limits, the list limits, the maps that reject duplicates, the rule on `matchExpressions`, and the new order of operations for `storeRef`: set it at creation, or later while `status.storeName` is unset. It holds a table of what the API server does not check: each row names the check, who checks it (the controller or the stager), the condition type, and the reason. The reasons follow the names the architecture document already uses (`NoDefaultStore`, `AmbiguousDefaultStore`, `StoreTerminating`) and cover the references to objects that must exist, the collisions of `keys[].as` and of the names derived for `WORKERD_SECRET_*`, the content of `wranglerJson`, and the two invariants of part 2. `docs/roadmap.md` marks R4 and R8 as resolved and names the step that resolved them.

**Commits.** Three: (1) the three rewrites, the cases that distinguish them, the version gate for the two status cases, and the return of envtest to 1.25.0; (2) the new rules and limits with their cases, the changes of the runner and the inventory that they need, and the API reference; (3) the decision D12 with its cases, the status phase of the sensitivity test, the table of controller-side checks, and the roadmap.

**k3d test.** A short plan, written and reviewed by Mistral Large 4, runs on `kcelld-block1` with the final CRDs: an update of the CRDs in place while a stored `Worker` violates a new rule, and what happens to that `Worker` on its next update; a status write that pins `status.storeName`, followed by a rejected update of `spec`; one rejection through `--dry-run=server`; one rejection of a duplicate entry in a list declared as a map.

**Acceptance.**

1. `TestCRDsInstall` passes on Kubernetes 1.25.0, and `go test ./...` passes with `ENVTEST_K8S_VERSION` set to 1.25.0 and to 1.35.0. The runner reports the two skipped cases on 1.25.0.
2. `TestTable`, `TestTableCoverage`, and `TestTableSensitivity` pass with every rule and every limit of the inventory covered. The number of CEL rules and of rejected cases bound to them is recorded here.
3. The case `worker-storeref-cannot-be-set-later` is accepted, and a new case is rejected with the message of the root rule after `status.storeName` is written.
4. The API reference states the minimum version with its reasons, states the limits in bytes, and holds the table of controller-side checks with a reason per row.
5. `hack/lint.sh`, `hack/build.sh`, and `hack/verify-crds.sh` pass.
6. The k3d plan is executed and its results are reviewed.

**Out of scope for this step.** Any behaviour of the controller; the scheme and the clients (Step 1.5); a change to the message of an existing rule.

**Deviations from the roadmap.** Roadmap sub-block 1.5 asks for CEL rules against duplicate entries; the schema declares the lists as maps instead, which rejects the duplicates without a cost. Roadmap sub-block 1.6 (scheme and clients) is Step 1.5, not part of this step.

### Plan review

Four reviewers read the first version of this plan; three ran probes against the real control planes of 1.25.0, 1.28.3, and 1.35.0, in copies of the repository outside the worktree. Their findings and the handling:

| Severity | Finding | Handling |
| :--- | :--- | :--- |
| blocker | Three reviewers: the limit of 256 entries does not keep the cost of the duplicate rules inside the budget. A comparison of every pair of `keys` inside every reference is refused at any practical limit, and the ingress peer selectors are lists without a bound. | Accepted. The lists are declared as maps, which costs nothing, and the limit is dropped. |
| blocker | Two reviewers: the runner cannot write `status` before an update in the sensitivity test, and `repeat` cannot build a list of named entries or of peers. | Accepted: the status phase and a template for `repeat`. The named entries are no longer needed. |
| blocker | Three reviewers: two cases of Step 1.2 fail on 1.25.0, because its API server does not check duplicate keys of a list declared as a map on the status subresource. | Accepted: `minServerVersion` on the two cases, the reason recorded in the plan, and the gap added to the open question on the minimum version. |
| major | Three reviewers: part 1 named no rule and two of its three recipes matched none of the rejected rules. The spike report of Step 1.3 gives counts only. | Accepted: the baseline is measured and the three rules are named with their rewrites. |
| major | Three reviewers: the root rule of D12 fails every update of a `Worker` without status unless it guards `oldSelf.status`; the rule on `spec.storage` must be relaxed as well; moving the one rule to the root changes the field of two cases that carry no marker. | Accepted: the guard, the relaxed rule with its message, and the root rule as a second rule with a message of its own. |
| major | The new `storeRef` pattern makes `worker-storeref-empty` fail two constraints. | Accepted: the case is listed as changed. |
| major | One reviewer: the schema can count bytes, through the CEL function `bytes`, which 1.25.0 provides. | Accepted: the limits are in bytes, as the roadmap asks; the fallback is recorded. |
| major | One reviewer: the block overview assigned sub-block 1.6 to this step. | Accepted: the overview has five steps. |
| major | One reviewer: the table of controller-side checks has no reason per row. | Accepted: each row names the condition type and the reason. |
| minor | The markers on shared Go types give one message to several rules; `matchExpressions` is ambiguous for `Exists`; the `vars` rule needs the `vars` field as its scope; `storeRef` needs a grammar. | Accepted. |
| minor | The files that name the default envtest version; the comments of the Go types; the step sizes and the commit split. | Accepted. |
| declined | One reviewer proposed a rewrite of the rule on `metadata.name` with a bound on the name. | Declined: the rule is under the per-rule budget, and the bound cannot be added to `metadata.name` through the generator. |

The plan was rewritten after the review; the sections above are the result.

### k3d test plan

Written before the cluster is created, for the final CRDs of this step. It runs in Git Bash on Windows from the repository root, in the same environment as the Step 1.3 plan, unchanged: `k3d` v5.9.0 and `kubectl` v1.36.1 on `PATH`, the Podman binary at `/c/Users/<user>/AppData/Local/Programs/Podman/podman.exe` with the machine `podman-machine-default` running, the cluster `kcelld-block1` on the image `rancher/k3s:v1.35.5-k3s1` (the image `k3d` v5.9.0 uses by default), created with `--kubeconfig-update-default=false --kubeconfig-switch-context=false` and used only through a `KUBECONFIG` file of its own, and `MSYS_NO_PATHCONV=1` in front of every raw API path. The behaviour table of Step 1.2 already runs every rule against the kube-apiserver of envtest on Kubernetes 1.25.0, 1.28.3, and 1.35.0; this plan covers what envtest does not, the path through `kubectl` into a complete cluster (k3s `v1.35.5-k3s1`): the in-place upgrade of the CRDs while a stored `Worker` violates a new rule, the pin of `status.storeName` through the status subresource, one rejection through `--dry-run=server`, and one `FieldValueDuplicate` rejection. No controller runs in the test cluster, so nothing is staged and no S3 endpoint is needed: objects are only created, updated, and read through the API server.

**Hard constraints.** The user's cluster `multi-region-poc` is stopped (0/1 servers, 0/3 agents) and is not touched: no `k3d` command names it, no `k3d` command carries `--all`, no `kubectl config use-context` or `delete-context`, and no `podman container prune` or `podman system prune`, because a prune would delete its containers. The current context `avelier-k3s` stays current: every `k3d` command below runs with `KUBECONFIG` unset, and every `kubectl` command of the test runs with `KUBECONFIG` exported to the test file. The machine reports 2 GiB of memory, so this test creates exactly one single-server cluster, `kcelld-block1`, and deletes it at the end.

**Transcripts.** Unlike the Step 1.3 run, whose output was not kept, this run writes the output of every step to a file under a temporary directory outside the repository: Step 1 creates `TR` with `mktemp -d`, and each step redirects its command group to `$TR/step-NN-<name>.txt` and prints the file with `cat`. The run does not use `set -e`, because several steps expect a rejection. The commands of a run share one shell, because `TR`, `PODMAN`, `KCFG`, and `KUBECONFIG` are shell variables; a step that is run on its own re-defines them first. Corrections found by the run are marked in place, as in the Step 1.3 plan. **Corrected by the run:** kubectl v1.36.1 prints a map read with `-o jsonpath` as JSON (`{"LOG_LEVEL":"info","log-level":"debug"}`), not as `map[LOG_LEVEL:info log-level:debug]`; the Expected lines of steps 4, 5, 7, 8, 9, 11, and 12 show the old rendering, and the outcome is the same.

**Step 1 — Preflight: versions, Podman, the stopped user cluster, the current context, the kubeconfig checksum, and the transcript directory.** (with `KUBECONFIG` unset)

```bash
TR="$(mktemp -d /tmp/kcelld-block1-step14.XXXXXX)"
PODMAN="/c/Users/<user>/AppData/Local/Programs/Podman/podman.exe"
{
  echo "transcripts: $TR"
  k3d version
  kubectl version --client
  "$PODMAN" machine list
  "$PODMAN" ps -a --format '{{.Names}} {{.Status}}' | grep multi-region-poc
  k3d cluster list
  kubectl config current-context
  sha256sum "$HOME/.kube/config" | cut -d' ' -f1
} > "$TR/step-01-preflight.txt" 2>&1
cat "$TR/step-01-preflight.txt"
sha256sum "$HOME/.kube/config" | cut -d' ' -f1 > "$HOME/kcelld-block1-step14.sha256"
```

Expected: `k3d` v5.9.0 whose default k3s image is `rancher/k3s:v1.35.5-k3s1`; `kubectl` client v1.36.1; `podman-machine-default` running; the five containers of `multi-region-poc` listed in the state `Exited`; `k3d cluster list` shows `multi-region-poc` present and stopped (0/1 servers, 0/3 agents) and no `kcelld-block1`; `kubectl config current-context` prints `avelier-k3s`; the SHA-256 of `~/.kube/config` is printed and saved to `$HOME/kcelld-block1-step14.sha256`. Fails when: any version differs, the current context is not `avelier-k3s`, `multi-region-poc` is not listed as stopped, or a `kcelld-block1` already exists — stop and report, create nothing.

**Step 2 — Create the cluster with the pinned image and the kubeconfig safeguards; wait until the node is Ready; prove `~/.kube/config` untouched.** (`k3d` commands with `KUBECONFIG` unset, then export the test kubeconfig in the shared shell)

```bash
KCFG="$HOME/kcelld-block1.kubeconfig"
{
  k3d cluster create kcelld-block1 \
    --image rancher/k3s:v1.35.5-k3s1 \
    --kubeconfig-update-default=false \
    --kubeconfig-switch-context=false
  echo "exit=$?"
} > "$TR/step-02-create.txt" 2>&1
cat "$TR/step-02-create.txt"
k3d kubeconfig get kcelld-block1 > "$KCFG"
export KUBECONFIG="$KCFG"
{
  kubectl version
  kubectl config current-context
  kubectl get nodes
  kubectl wait --for=condition=Ready node/k3d-kcelld-block1-server-0 --timeout=300s
  echo "exit=$?"
  env -u KUBECONFIG kubectl config current-context
  test "$(sha256sum "$HOME/.kube/config" | cut -d' ' -f1)" = "$(cat "$HOME/kcelld-block1-step14.sha256")" \
    && echo KUBECONFIG-UNCHANGED || echo KUBECONFIG-CHANGED
} >> "$TR/step-02-create.txt" 2>&1
cat "$TR/step-02-create.txt"
```

Expected: `k3d cluster create` reports success (exit=0) without writing to `~/.kube/config` or switching the context; `k3d kubeconfig get` writes a standalone kubeconfig to `$KCFG`; with `KUBECONFIG="$KCFG"`, `kubectl version` shows server v1.35.5+k3s1, the context is `k3d-kcelld-block1`, `kubectl get nodes` shows exactly the one node `k3d-kcelld-block1-server-0`, and `kubectl wait` exits 0; with `KUBECONFIG` unset, the current context is still `avelier-k3s` and the checksum comparison prints `KUBECONFIG-UNCHANGED`. Fails when: create fails — for example on insufficient memory of the 2 GiB machine, in which case the error is reported and the test stops, with no second cluster and no prune — the node is not Ready within 300 s, or the checksum differs.

**Step 3 — Install the previous CRDs of commit `b97b26c` with `kubectl apply --server-side`; confirm the old rules are the ones installed.**

```bash
mkdir -p "$TR/old-crds"
git show b97b26c:api/kworkerd.io/v1alpha1/kworkerd.io_clusterstores.yaml > "$TR/old-crds/kworkerd.io_clusterstores.yaml"
git show b97b26c:api/kworkerd.io/v1alpha1/kworkerd.io_workers.yaml > "$TR/old-crds/kworkerd.io_workers.yaml"
{
  kubectl apply --server-side -f "$TR/old-crds/"
  echo "exit=$?"
  kubectl wait --for=condition=Established crd/clusterstores.kworkerd.io crd/workers.kworkerd.io --timeout=120s
  echo "exit=$?"
  kubectl get crd workers.kworkerd.io -o json > "$TR/step-03-workers-crd-old.json"
  for f in '!self.split(\"/\").exists(s, s == \".\" || s == \"..\")' \
           'has(self.storeRef) == has(oldSelf.storeRef)' \
           'size(bytes(self))' \
           'spec.storage.storeRef cannot be set after status.storeName is pinned'; do
    printf '%s => %s\n' "$f" "$(grep -c -F -- "$f" "$TR/step-03-workers-crd-old.json")"
  done
} > "$TR/step-03-old-crds.txt" 2>&1
cat "$TR/step-03-old-crds.txt"
```

Expected: both CRDs `serverside-applied` and `Established` (exit=0 for the apply and for the wait); the greps prove the previous rules are installed: the old `subPath` rule `!self.split(...)` counts 1, the old `spec.storage` rule `has(self.storeRef) == has(oldSelf.storeRef)` counts 1, while the new byte rules `size(bytes(self))` and the new root pin rule count 0. The greps run on the `-o json` output, where every rule is one unbroken string with `\"` for quotes. **Corrected by the run:** `kubectl -o json` also writes `&`, `<`, and `>` as `\u0026`, `\u003c`, and `\u003e`, so a fragment that contains one of them, or a quote, counts 0. Decode a copy of the JSON (`json.dumps(..., ensure_ascii=False)`), which turns `\u0026`, `\u003c`, and `\u003e` back into the characters; a quote stays `\"` there, so grep fragments that contain no quote, a quote-free prefix of the rule, or `!self.matches`. The run used `self.split` and `has(self.storeRef) == has(oldSelf.storeRef)` for the previous rules, on the raw file, which suffices when the fragment holds none of these characters. Fails when: the apply or the wait fails, or any count differs — then the wrong CRDs are installed and the upgrade test below proves nothing.

**Step 4 — Create a stored `Worker` that violates a new rule of this step (a `vars` key that is no binding name), valid under the previous CRDs.**

```bash
cat > "$TR/legacy-vars.yaml" <<'EOF'
apiVersion: kworkerd.io/v1alpha1
kind: Worker
metadata:
  name: legacy-vars
  namespace: default
spec:
  source:
    inline:
      code: export default { fetch() { return new Response("ok"); } };
  env:
    vars:
      LOG_LEVEL: info
      log-level: debug
EOF
{
  kubectl apply --server-side -f "$TR/legacy-vars.yaml"
  echo "exit=$?"
  kubectl get wk legacy-vars -n default -o jsonpath='{.spec.env.vars}'
  echo
} > "$TR/step-04-legacy-worker.txt" 2>&1
cat "$TR/step-04-legacy-worker.txt"
```

Expected: `worker.kworkerd.io/legacy-vars serverside-applied`, exit=0 — the previous CRDs accept the object although `log-level` is not a valid binding name, because the `vars` rule does not exist yet; the read-back prints both keys, `map[LOG_LEVEL:info log-level:debug]`. Fails when: the create is rejected (then Step 3 did not install the previous CRDs) or the read-back differs.

**Step 5 — The in-place upgrade: install the CRDs of `config/crd` over the previous ones, server-side; record what happens to the stored `Worker`.**

```bash
kubectl kustomize config/crd > "$TR/new-crds.yaml"
{
  kubectl apply --server-side -f "$TR/new-crds.yaml"
  echo "exit=$?"
  kubectl wait --for=condition=Established crd/clusterstores.kworkerd.io crd/workers.kworkerd.io --timeout=120s
  echo "exit=$?"
  kubectl get wk legacy-vars -n default -o jsonpath='{.spec.env.vars}'
  echo
} > "$TR/step-05-inplace-upgrade.txt" 2>&1
cat "$TR/step-05-inplace-upgrade.txt"
```

Expected: the CRD update is accepted — both CRDs `serverside-applied`, exit=0, both `Established` — although the stored `legacy-vars` violates the new `vars` rule: the API server does not re-validate stored objects when a CRD is updated. The read-back still prints `map[LOG_LEVEL:info log-level:debug]`: the stored object is untouched. This step is both the install of the CRDs from `config/crd` and the in-place upgrade of the test; `kubectl apply -f config/crd/` is not used, because it reads the kustomization file itself as an object (the correction recorded in Step 1.3), so the output of `kubectl kustomize config/crd` is applied instead. Fails when: the apply or the wait fails — record the server's reason and stop.

**Step 6 — Confirm that the three rewritten rules and the new rules are the ones installed, by reading the CRDs back and grepping the rule text.**

```bash
kubectl get crd workers.kworkerd.io -o json > "$TR/step-06-workers-crd.json"
kubectl get crd clusterstores.kworkerd.io -o json > "$TR/step-06-clusterstores-crd.json"
tr -d ' \n' < "$TR/step-06-workers-crd.json" > "$TR/step-06-workers-compact.json"
tr -d ' \n' < "$TR/step-06-clusterstores-crd.json" > "$TR/step-06-clusterstores-compact.json"
{
  echo '--- workers.kworkerd.io, must be present ---'
  for f in \
    '!self.matches(\"(^|/)[.][.]?($|/)\")' \
    '!has(oldSelf.storeRef) || (has(self.storeRef) && self.storeRef == oldSelf.storeRef)' \
    '(!(has(self.mode) && self.mode == \"otlp\") || (has(self.otlpEndpoint) && size(self.otlpEndpoint) > 0)) && (!(has(self.otlpEndpoint) && size(self.otlpEndpoint) > 0) || (has(self.mode) && self.mode == \"otlp\"))' \
    'spec.storage.storeRef cannot be set after status.storeName is pinned' \
    '!(has(oldSelf.status) && has(oldSelf.status.storeName)) || has(oldSelf.spec.storage.storeRef) || !has(self.spec.storage.storeRef)' \
    'self.all(key, key.matches(\"^[A-Za-z_][A-Za-z0-9_]*$\"))' \
    'size(bytes(self)) <= 65536' \
    'size(bytes(self)) <= 16384' \
    '(\"In\" == self.operator || \"NotIn\" == self.operator) ? (has(self.values) && size(self.values) > 0) : !has(self.values)'; do
    printf '%3d  %s\n' "$(grep -c -F -- "$f" "$TR/step-06-workers-crd.json")" "$f"
  done
  printf 'list-type map  => %s\n' "$(grep -o -F '\"x-kubernetes-list-type\":\"map\"' "$TR/step-06-workers-compact.json" | wc -l)"
  printf 'maxItems 64     => %s\n' "$(grep -o -F '\"maxItems\":64' "$TR/step-06-workers-compact.json" | wc -l)"
  printf 'maxLength 253   => %s\n' "$(grep -o -F '\"maxLength\":253' "$TR/step-06-workers-compact.json" | wc -l)"
  echo '--- workers.kworkerd.io, old forms, must be absent ---'
  for f in \
    '!self.split(\"/\").exists(s, s == \".\" || s == \"..\")' \
    'has(self.storeRef) == has(oldSelf.storeRef)' \
    '\"otlp\") == (has(self.otlpEndpoint)'; do
    printf '%3d  %s\n' "$(grep -c -F -- "$f" "$TR/step-06-workers-crd.json")" "$f"
  done
  echo '--- clusterstores.kworkerd.io ---'
  printf 'matchExpressions message => %s\n' "$(grep -c -F -- 'allowedNamespaces.selector.matchExpressions:' "$TR/step-06-clusterstores-crd.json")"
  printf 'matchExpressions rule    => %s\n' "$(grep -c -F -- '(\"In\" == self.operator || \"NotIn\" == self.operator) ? (has(self.values) && size(self.values) > 0) : !has(self.values)' "$TR/step-06-clusterstores-crd.json")"
  printf 'list-type map             => %s\n' "$(grep -o -F '\"x-kubernetes-list-type\":\"map\"' "$TR/step-06-clusterstores-compact.json" | wc -l)"
  printf 'maxItems 64               => %s\n' "$(grep -o -F '\"maxItems\":64' "$TR/step-06-clusterstores-compact.json" | wc -l)"
  kubectl get crd workers.kworkerd.io -o jsonpath='{.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties.storage.properties.storeRef.pattern}'
  echo
  kubectl get crd workers.kworkerd.io -o jsonpath='{.metadata.annotations.kworkerd\.io/spec-version}'
  echo
} > "$TR/step-06-rules.txt" 2>&1
cat "$TR/step-06-rules.txt"
```

Expected: in `workers.kworkerd.io` the rewritten `subPath` rule counts 1, the relaxed `spec.storage` rule counts 1, the rewritten first `telemetry` rule counts 1, the message and the rule of the new root pin count 1 each, the `vars` rule counts 1, the two byte rules count 1 each, the `matchExpressions` rule counts 2, the list declared as a map counts 9 (five reference lists keyed by `name`, three `keys` lists keyed by `key`, and `status.conditions`), `maxItems: 64` counts 5, `maxLength: 253` counts 1; the three old forms count 0. In `clusterstores.kworkerd.io` the `matchExpressions` message counts 1, its rule counts 1, the list declared as a map counts 1 (`status.conditions`), `maxItems: 64` counts 2. The jsonpath prints the `storeRef` pattern `^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$` and the annotation `v1alpha1`. **Corrected by the run:** the same encoding applies here (`step-06-rules.txt` holds the counts of the plan's fragments, `step-06-rules-decoded.txt` those of the decoded file); with the decoded file every count but that of the quoted `subPath` fragment is the one expected above; that rule is proven by `!self.matches` on the raw file. Fails when: any count differs — then the installed CRDs are not the ones of `config/crd`.

**Step 7 — Update the stored `Worker` without touching the offending field; record the outcome and the server version.**

```bash
{
  kubectl version
  kubectl patch wk legacy-vars -n default --type=merge -p '{"spec":{"runtime":{"replicas":3}}}'
  echo "exit=$?"
  kubectl get wk legacy-vars -n default -o jsonpath='{.spec.runtime.replicas}{"  vars="}{.spec.env.vars}'
  echo
} > "$TR/step-07-nontouching-update.txt" 2>&1
cat "$TR/step-07-nontouching-update.txt"
```

Expected: `kubectl version` records the client and the server version — on this cluster v1.36.1 and v1.35.5+k3s1 — because the outcome depends on the version; the patch exits 0, prints a line `Warning: spec.env.vars: Invalid value: ...` that names the invalid field, and the read-back prints `3  vars={"LOG_LEVEL":"info","log-level":"debug"}`: on Kubernetes 1.35 validation ratcheting (GA and on by default since 1.33) skips the unchanged `spec.env.vars`, so an update that does not touch the offending field is accepted although the stored object violates the new rule. On a server without ratcheting (1.25 to 1.29, feature gate off) the same update is rejected with the `vars` rule. Whatever happens, the exit code and the server version are in the transcript and name the version on which this is observed. Fails when: the outcome cannot be attributed to a recorded server version.

**Step 8 — Update the stored `Worker` touching the offending field; expect the rejection of the new rule.**

```bash
{
  kubectl patch wk legacy-vars -n default --type=merge -p '{"spec":{"env":{"vars":{"log-level":"trace"}}}}'
  echo "exit=$?"
  kubectl get wk legacy-vars -n default -o jsonpath='{.spec.env.vars}'
  echo
} > "$TR/step-08-touching-update.txt" 2>&1
cat "$TR/step-08-touching-update.txt"
```

Expected: exit non-zero with `Error from server (Invalid)` naming the field `spec.env.vars` and the message `env.vars: every key must be a valid binding name (a letter or an underscore, then letters, digits, or underscores)` — the new rule of this step fires because the update touches `spec.env.vars`; the read-back still prints `map[LOG_LEVEL:info log-level:debug]`, the object did not change. Fails when: the update is accepted, or rejected with a different field or message.

**Step 9 — Create a `Worker` without `storeRef`.**

```bash
cat > "$TR/pinned.yaml" <<'EOF'
apiVersion: kworkerd.io/v1alpha1
kind: Worker
metadata:
  name: pinned
  namespace: default
spec:
  source:
    inline:
      code: export default { fetch() { return new Response("ok"); } };
EOF
{
  kubectl apply --server-side -f "$TR/pinned.yaml"
  echo "exit=$?"
  kubectl get wk pinned -n default -o jsonpath='{.spec.storage}'
  echo
} > "$TR/step-09-pinned-create.txt" 2>&1
cat "$TR/step-09-pinned-create.txt"
```

Expected: `worker.kworkerd.io/pinned serverside-applied`, exit=0, and `.spec.storage` prints `map[deletionPolicy:Retain]` — the default, no `storeRef`. Fails when: the create is rejected.

**Step 10 — Pin the `Worker`: write `status.storeName` through the status subresource; read it back through the raw API.**

```bash
KCFG_WIN="$(cygpath -w "$KCFG")"
{
  kubectl patch wk pinned -n default --subresource=status --type=merge -p '{"status":{"storeName":"prod-r2"}}'
  echo "exit=$?"
  MSYS_NO_PATHCONV=1 KUBECONFIG="$KCFG_WIN" kubectl get --raw /apis/kworkerd.io/v1alpha1/namespaces/default/workers/pinned/status > "$TR/step-10-status.json"
  grep -o '"storeName":"[^"]*"' "$TR/step-10-status.json"
} > "$TR/step-10-pin.txt" 2>&1
cat "$TR/step-10-pin.txt"
```

Expected: the status patch exits 0 — the status subresource accepts `status.storeName: prod-r2` (no controller runs, so nothing else writes status); the raw read returns the status JSON and the grep prints `"storeName":"prod-r2"`. `MSYS_NO_PATHCONV=1` stops Git Bash from rewriting `/apis/...` into a Windows path, and with it `KUBECONFIG` must hold a Windows path (`C:/Users/...`), which is why `KCFG_WIN` is used there. Fails when: the patch is rejected, or the raw read fails or prints no `storeName`.

**Step 11 — Try to set `spec.storage.storeRef` on the pinned `Worker`; expect the rejection of the root rule.**

```bash
{
  kubectl patch wk pinned -n default --type=merge -p '{"spec":{"storage":{"storeRef":"prod-r2"}}}'
  echo "exit=$?"
  kubectl get wk pinned -n default -o jsonpath='{.spec.storage}{"  status.storeName="}{.status.storeName}'
  echo
} > "$TR/step-11-set-storeref.txt" 2>&1
cat "$TR/step-11-set-storeref.txt"
```

Expected: exit non-zero with `Error from server (Invalid)` and the cause message `spec.storage.storeRef cannot be set after status.storeName is pinned` — the new root rule of decision D12 (`docs/api-reference.md` §5, row `Worker` (root)); the server reports the field of a root rule as `<nil>`. The read-back prints `map[deletionPolicy:Retain]  status.storeName=prod-r2`: `storeRef` is still unset and nothing changed. Fails when: the update is accepted, or rejected with a different message — `spec.storage.storeRef is immutable once created` would mean the rule on `spec.storage` fired instead of the root rule.

**Step 12 — Another spec change on the pinned `Worker`; expect it to be accepted.**

```bash
{
  kubectl patch wk pinned -n default --type=merge -p '{"spec":{"runtime":{"replicas":4}}}'
  echo "exit=$?"
  kubectl get wk pinned -n default -o jsonpath='{.spec.runtime.replicas}{"  storage="}{.spec.storage}{"  status.storeName="}{.status.storeName}'
  echo
} > "$TR/step-12-other-change.txt" 2>&1
cat "$TR/step-12-other-change.txt"
```

Expected: exit=0 and the read-back prints `4  storage=map[deletionPolicy:Retain]  status.storeName=prod-r2` — an update that does not set `storeRef` is accepted on a pinned `Worker` (the table case `worker-storeref-stays-unset-on-pinned-worker` of `test/api/table/worker.yaml`). Fails when: the update is rejected.

**Step 13 — One rejection through `kubectl --dry-run=server`: the new `storeRef` pattern.**

```bash
{
  kubectl apply --server-side --dry-run=server -f - <<'EOF'
apiVersion: kworkerd.io/v1alpha1
kind: Worker
metadata:
  name: bad-storeref
  namespace: default
spec:
  source:
    inline:
      code: export default { fetch() { return new Response("ok"); } };
  storage:
    storeRef: Prod
EOF
  echo "exit=$?"
  kubectl get wk bad-storeref -n default
  echo "exit=$?"
} > "$TR/step-13-dry-run.txt" 2>&1
cat "$TR/step-13-dry-run.txt"
```

Expected: the dry run exits non-zero with `Error from server (Invalid)`: `spec.storage.storeRef: Invalid value: "Prod"` — the new pattern of this step (a DNS subdomain of at most 253 characters, `docs/api-reference.md` §3.2 and §5, row `Worker.spec.storage.storeRef`), HTTP 422, nothing persisted; the follow-up `kubectl get` exits non-zero with `NotFound`. Fails when: the object is accepted, or rejected by a different constraint.

**Step 14 — One rejection of a duplicate entry in a list declared as a map (`FieldValueDuplicate`).**

```bash
{
  kubectl apply --server-side -f - <<'EOF'
apiVersion: kworkerd.io/v1alpha1
kind: Worker
metadata:
  name: dup-refs
  namespace: default
spec:
  source:
    inline:
      code: export default { fetch() { return new Response("ok"); } };
  env:
    secretRefs:
      - name: tokens
      - name: tokens
EOF
  echo "exit=$?"
  kubectl get wk dup-refs -n default
  echo "exit=$?"
} > "$TR/step-14-duplicate.txt" 2>&1
cat "$TR/step-14-duplicate.txt"
```

Expected: exit non-zero with `Error from server (Invalid)` naming `spec.env.secretRefs[1]: Duplicate value: {"name":"tokens"}` — cause type `FieldValueDuplicate`, because `secretRefs` is declared `x-kubernetes-list-type: map` with `listMapKey: name` (this step, `docs/api-reference.md` §3.3); the follow-up `kubectl get` exits non-zero with `NotFound`, nothing was persisted. **Corrected by the run:** `kubectl apply --server-side` does not reach this cause: the managed-fields encoder refuses the list first, with `failed to create typed patch object (...): .spec.env.secretRefs: duplicate entries for key [name="tokens"]`. Use `kubectl apply` without `--server-side`, so that the request creates the object and the API server validates it. Fails when: the object is accepted, or rejected with a different field or cause type.

**Step 15 — Cleanup: delete only `kcelld-block1`, then prove that the user's context, `~/.kube/config`, and the stopped cluster are unchanged.** (`k3d` commands and the final checks with `KUBECONFIG` unset)

```bash
unset KUBECONFIG
{
  k3d cluster delete kcelld-block1
  echo "exit=$?"
  k3d cluster list
  kubectl config current-context
  test "$(sha256sum "$HOME/.kube/config" | cut -d' ' -f1)" = "$(cat "$HOME/kcelld-block1-step14.sha256")" \
    && echo KUBECONFIG-UNCHANGED || echo KUBECONFIG-CHANGED
  "$PODMAN" ps -a --format '{{.Names}} {{.Status}}' | grep multi-region-poc
  rm -f "$KCFG" "$HOME/kcelld-block1-step14.sha256"
  echo "transcripts kept in $TR"
} > "$TR/step-15-cleanup.txt" 2>&1
cat "$TR/step-15-cleanup.txt"
```

Expected: `k3d cluster delete kcelld-block1` deletes only that cluster's container and exits 0; `k3d cluster list` no longer shows `kcelld-block1` and still shows `multi-region-poc` stopped; `kubectl config current-context` still prints `avelier-k3s`; the checksum comparison prints `KUBECONFIG-UNCHANGED`, so `~/.kube/config` is byte-identical to the Step 1 recording; `podman ps -a` still lists the five `Exited` containers of `multi-region-poc`; the two temporary files are removed and the transcripts stay in `$TR`. Fails when: the cluster is still listed, the context changed, the checksum differs, or a container of `multi-region-poc` is gone — report exactly what changed before doing anything else.

**Pass/fail criteria.** The test passes when every step prints the exit code and the output its Expected line names — for Steps 8, 11, 13, and 14 a non-zero exit with exactly the named field and message — and Step 15 shows the user's context, kubeconfig, and stopped cluster untouched. Any other outcome fails the step that produced it; the run stops at the first failure, deletes the cluster with `k3d cluster delete kcelld-block1` if it still exists, and reports the transcript file of that step.

**Limits of this record.** This is a plan, not the record of a run: no result is claimed, and the outcome of Step 7 is recorded at run time together with the server version, because it depends on validation ratcheting, which is GA and on by default from Kubernetes 1.33 and off on 1.25 to 1.29. Only k3s `v1.35.5-k3s1` on a single server through Podman is exercised; the 1.25.0 leg stays with envtest (`TestCRDsInstall` and the behaviour table with `ENVTEST_K8S_VERSION=1.25.0`). No controller runs in the test cluster: nothing is staged, no bucket is contacted, and the pin of Step 10 is written by hand instead of by the manager, so the controller-side rule that never clears `status.storeName` is not exercised. The greps of Step 6 confirm that the installed CRDs carry the three rewritten rules and the new rules, but only four of the new constraints are triggered through `kubectl` (the `vars` rule in Steps 7 and 8, the root pin rule in Step 11, the `storeRef` pattern in Step 13, the map duplicate in Step 14); the rest stay with the behaviour table. The transcript files under `$TR` are the record of the run; they live outside the repository and are not committed.

### Implementation

**Commit 1, `355f6b1`: the three rewrites.** Each rule was rewritten alone, and the table and the sensitivity test ran on 1.28.3 after each one. The messages did not change, so no case changed with the first two rewrites. Before the `subPath` rule was rewritten, seven cases were added that tell the old form from the new one. The whole suite then ran on 1.25.0: both CRDs were accepted, and two cases failed for a reason the plan review had predicted. `ENVTEST_K8S_VERSION` returned to 1.25.0 in the `Makefile` and the two scripts, the CI matrix became 1.25.0, 1.28.3, and 1.35.0, and `docs/development.md` names the new default.

**Commit 2, `3b5be70`: the new rules and limits.** The lists of references, pull secrets, and keys are lists keyed by `name` or `key`. The two `matchExpressions` lists have a rule each, with a message that names its path; the peer rule needs `maxItems: 64` on `httpIngressFrom`, on the peer `matchExpressions`, and on their `values`, which the cost estimator of 1.25.0 requires. `spec.env.vars` has a rule on the `vars` field, with no limit. `storeRef` has a pattern and `maxLength: 253`. `inline.code` and `wranglerJson` have a CEL rule on `size(bytes(self))`, which the API server of 1.25.0 accepted. The table grew by 35 cases in this commit.

Three things went differently from the plan, and each was measured:

- The case `worker-storeref-empty` was not changed. The API server names only `minLength` for an empty string, because it does not apply a pattern to an empty value, so the case still breaks one constraint.
- The plan asked the inventory to refuse two rules of one kind with one message. The peer rule is written once in Go and emitted at both selectors, with one message, so the runner instead accepts a cause at any path that shares the message, and the sensitivity test removes the rules that share a message together. The inventory has no such check.
- A rejected case may name the list where the cause names an element: a cause of a rule on list items names the element (`matchExpressions[0]`), and a cause of a duplicate entry names the repeating entry (`configMapRefs[1]`). The runner matches both.

**Commit 3, `5b3b715`: the decision D12.** The rule on `spec.storage` was relaxed and keeps its message. A second rule on the root of the `Worker` type refuses to set `storeRef` once the stored object has `status.storeName`, and guards `oldSelf.status`. The case marked `flips: step-1.4` is accepted and renamed `worker-storeref-set-after-creation`; three cases cover the pin. The sensitivity test writes the status of a case before it updates the object. The first version of that replay kept the object from before the status write, whose resource version was stale, so every update of the replay failed with a conflict and the rule could not be flipped; the replay now uses the object the status write returned.

The API reference states the minimum version with its reasons, the two ways to set `storeRef`, and the table of checks made outside the API server, with a condition and a reason per row. The roadmap marks R4 and R8 as resolved and D12 as decided. `hack/test.sh` runs `go test` with `-count=1`: the cache of `go test` does not key on the control-plane binaries, and the script reported a cached result from another version during this step.

**Commit 4, `84c46c5`, and `507633a`: the fixes from the two reviews.** Four cases and two rules changed, as the review table below records. The message of the rule on `spec.storage` now says what the rule does, `spec.storage.storeRef is immutable once set`, because since D12 the field may be set after creation.

**Size of the table.** 196 cases (147 before this step; 49 were added and one was renamed). 25 CEL rules (18 before): 16 in `Worker` and 9 in `ClusterStore`. 41 rejected phases are bound to a rule by its message. No case carries a `flips` marker. A comparison of the case files with `b97b26c` shows new cases, the renamed case, the two cases whose expectation changed as planned, and the two status cases that now name `minServerVersion` and the rule of the list type.

**Case format and runner, for later steps.** A case may name `minServerVersion`, which skips it on an older server with the reason. `repeat` builds a list from `template` when `items` is set. A rule written once in Go may be emitted at several paths with one message; its cases are bound by the message. The inventory lists each field declared as a list of type map (`schema:<kind>:<path>:x-kubernetes-list-type`), and a rejected case for it names the list and has the cause type `FieldValueDuplicate`.

### Verification

| Criterion of the plan | Result |
| :--- | :--- |
| 1. `TestCRDsInstall` passes on 1.25.0; `go test ./...` passes on 1.25.0 and 1.35.0; the runner reports the two skipped cases on 1.25.0 | met: `go test ./... -count=1` passes on 1.25.0, 1.28.3, and 1.35.0; on 1.25.0 the two cases `*-status-conditions-with-one-type` are skipped with "the API server v1.25.0 is older than 1.26.0" |
| 2. The table, the coverage check, and the sensitivity test pass with every rule and limit covered | met on all three versions: 196 cases, 25 rules with at least one rejected case each, and every rule removed in turn makes its cases pass; the rules that share a message are removed together |
| 3. `worker-storeref-cannot-be-set-later` is accepted, and a case is rejected with the root rule's message after `status.storeName` is written | met: the case is renamed `worker-storeref-set-after-creation` and accepted; `worker-storeref-cannot-be-set-after-pin` is rejected with the message of the root rule |
| 4. The API reference states the minimum version with its reasons, the limits in bytes, and the table of controller-side checks with a reason per row | met: §7 holds the version and the table; §3.1 and §5 state the byte limits |
| 5. `hack/lint.sh`, `hack/build.sh`, and `hack/verify-crds.sh` pass | met: 0 lint issues; the regenerated CRDs and deepcopy equal the committed files |
| 6. The k3d plan is executed and its results are reviewed | see "k3d test results" below |

The cost of the `Worker` schema on 1.25.0 was not measured in this step; the API server accepts the CRD, which means the estimate of every rule and of the schema is inside the budget. Not run: the CI workflow, because the repository has no remote.

### k3d test results

Executed once, after the three commits, on the cluster `kcelld-block1` (k3s v1.35.5+k3s1, one server, through Podman). The transcripts of the fifteen steps are under the temporary directory of the user outside the repository (`/tmp/kcelld-block1-step14.<random>` in Git Bash, fifteen `step-NN-*.txt` files and the JSON files they read); they are not committed.

| Step | Result |
| :--- | :--- |
| 1. Preflight | pass: k3d v5.9.0 with k3s v1.35.5-k3s1, kubectl v1.36.1, the five containers of `multi-region-poc` `Exited`, `multi-region-poc` listed as stopped, the current context `avelier-k3s`, the checksum of `~/.kube/config` recorded |
| 2. Cluster | pass: created with the two kubeconfig safeguards; server v1.35.5+k3s1; one node `Ready`; the context is still `avelier-k3s` and the checksum of `~/.kube/config` is unchanged |
| 3. Previous CRDs (`b97b26c`) | pass: both `serverside-applied` and `Established`; the old `subPath` rule and the old `spec.storage` rule are installed, and neither byte rule nor the root pin rule is |
| 4. Stored `Worker` that violates the new `vars` rule | pass: `legacy-vars` accepted with the key `log-level` |
| 5. In-place upgrade | pass: the CRDs of `config/crd` are applied over the previous ones, both `Established`; the stored `Worker` keeps `log-level` |
| 6. Rules installed | pass: the three rewritten rules, the root pin rule and its message, the `vars` rule, the two byte rules, and the peer rule (twice) are present; the three old forms are absent; the lists declared as maps number 9 in `Worker` and 1 in `ClusterStore`; `maxItems: 64` numbers 5 and 2; the `storeRef` pattern and the annotation are read back |
| 7. Update that does not touch the offending field | as the plan expects for 1.35: accepted, exit 0, with the warning `spec.env.vars: Invalid value: env.vars: every key must be a valid binding name (...)`; the server is v1.35.5+k3s1 |
| 8. Update that touches the offending field | pass: exit 1, `spec.env.vars: Invalid value: env.vars: every key must be a valid binding name (a letter or an underscore, then letters, digits, or underscores)`; the object is unchanged |
| 9. `Worker` without `storeRef` | pass: `pinned` accepted; `spec.storage` holds only `deletionPolicy: Retain` |
| 10. Pin through the status subresource | pass: `status.storeName: prod-r2` written and read back through the raw API |
| 11. Set `storeRef` on the pinned `Worker` | pass: exit 1, `<nil>: Invalid value: spec.storage.storeRef cannot be set after status.storeName is pinned`, the message of the root rule; `storeRef` stays unset |
| 12. Another change on the pinned `Worker` | pass: exit 0; `replicas` 4, `storeRef` unset, `status.storeName` `prod-r2` |
| 13. Dry run | pass: exit 1, `spec.storage.storeRef: Invalid value: "Prod": spec.storage.storeRef in body should match '...'`; the object is not stored |
| 14. Duplicate entry | pass with one correction below: exit 1, `spec.env.secretRefs[1]: Duplicate value: {"name":"tokens"}`; the object is not stored |
| 15. Cleanup | pass: only `kcelld-block1` is deleted; `multi-region-poc` is still listed as stopped with its five containers `Exited`; the context is `avelier-k3s`; the checksum of `~/.kube/config` is unchanged |

Four statements of the plan were corrected by the run and are marked above, and the review of the results added the rendering of `jsonpath` and the expected cause of step 14 in place:

- **Step 6.** `kubectl -o json` writes `&`, `<`, and `>` as `\u0026`, `\u003c`, and `\u003e`, and keeps a quote as `\\"`. A grep for the text of a rule that contains one of the three counts 0 although the rule is installed. The run decoded the JSON (Python, `json.dumps(..., ensure_ascii=False)`) and grepped the decoded file, with fragments that contain no quote. The plan's fragments with `\"` count 0 for the same reason; a quote stays escaped in the decoded file too, so the run grepped `!self.matches` for the `subPath` rule.
- **Step 14.** `kubectl apply --server-side` does not reach the validation for this object: the managed-fields encoder refuses the list first, with `failed to create typed patch object (...): .spec.env.secretRefs: duplicate entries for key [name="tokens"]`. The expected cause comes from a request that creates the object (`kubectl apply` without `--server-side`). Both outputs are in the transcripts (`step-14-duplicate.txt` and `step-14-duplicate-create.txt`).
- **Step 3.** The greps of the previous CRDs were run with fragments that contain no quote (`self.split`, `has(self.storeRef) == has(oldSelf.storeRef)`), for the reason of step 6.

**Limits of this record.** The outcome of step 7 was observed on one version, v1.35.5+k3s1, where validation ratcheting accepts an update that leaves the invalid field untouched; the rejection that a server without ratcheting would give was not observed on a real cluster. The pin was written by hand: no controller runs, so the rule that the controller never clears `status.storeName` is not exercised. Only four of the new constraints were triggered through `kubectl`; the rest are proven by the behaviour table on the API servers of envtest, and the greps of step 6 prove that the text of every rule is installed, not that each rule fires. The claim that `~/.kube/config` is unchanged rests on a checksum that the run wrote and later deleted; the reviewer of the results compared the file again after the run and found the checksum of step 1.

**Review of the results.** Mistral Large 4 read the plan, the results, and the seventeen transcripts, re-ran the greps of steps 3 and 6 against the saved JSON, and checked the user's environment after the run: the test passed, the table of results is supported by the transcripts, and nothing in the run touched the user's cluster, context, or kubeconfig. The reviewer proposed eight corrections to the plan; the ones about the encoding in step 6, the raw file of step 3, the message of step 8, and the rendering of `jsonpath` are marked in place above, the expected cause of step 14 is corrected to the whole entry, and the warning of step 7 is now part of its expectation. One proposal is recorded for the next run: `k3d cluster delete` opens the default kubeconfig, so the next run exports the test `KUBECONFIG` for the deletion as well.

### Implementation review

One reviewer checked the three commits, ran the suite on 1.25.0, 1.28.3, and 1.35.0, and compared the table with the commit before this step. The findings and their handling:

| Severity | Finding | Handling |
| :--- | :--- | :--- |
| major | The sensitivity test grouped the rules that share a message by appending to the last group, which is right only while such rules are adjacent in the inventory. | Accepted: groups are found through a map from the key of a rule to its group. |
| major | The rule on `matchExpressions` rejected `values: []` for `Exists` and `DoesNotExist`, which the API server of Kubernetes accepts and the message calls empty. | Accepted: an empty list is empty; one accepted case per kind. |
| major | The API reference spoke of 1.25 and 1.26 for the missing check on the status subresource, while the source shows the check in 1.26 and the table skips the cases on 1.25 only. | Accepted: the text names 1.25. |
| major | The table of checks named a condition that §6 does not list and the roadmap names otherwise, and attributed the collision of `WORKERD_SECRET_*` names to the stager, which §3.3 gives to the controller. | Accepted: the condition is `InputsReady` everywhere and is listed in §6; the collision is checked by the controller. |
| minor | An empty `status.storeName` satisfied the root rule and locked `storeRef`, and no case covered a `Worker` with a status that has no `storeName`. | Accepted: the rule treats an empty name as no pin; two cases cover a status without the name and an empty name. |
| minor | The runner joined the segments of a path by any character, and did not accept the prefix `status.` for a rule on list items; a rule emitted at several paths was not covered at each path. | Accepted: a literal dot, the prefix, and one removal per path in the sensitivity test. |
| minor | Two counts of the record were wrong, and three literals were garbled. | Accepted. |
| nit | A rejected status write stopped the replay of the sensitivity test; a doubled document separator; a case named for the wrong operator; the message of the rule on `spec.storage` says "once created" where the reference says "once set". | Accepted, except the last: the message stays, as the plan requires, and is noted for a later change of messages. |

After the fixes the suite passes on 1.25.0, 1.28.3, and 1.35.0 with 196 cases, and `hack/lint.sh`, `hack/build.sh`, and `hack/verify-crds.sh` pass.

The k3d test was run a second time on the commit that holds these fixes, `507633a`, because the first run had tested `5b3b715` and the fixes changed two rules of the `Worker` CRD. Every step printed the outcome recorded above; the greps of step 6 were run with fragments of the new rules (the root rule now ends with `oldSelf.status.storeName != ""` and the rule on `matchExpressions` accepts an empty `values` list); and a sixteenth step, added for the two rules of the review, wrote an empty `status.storeName` on a `Worker`, set `storeRef` (accepted), and changed it (rejected with `immutable once set`). The transcripts are under the temporary directory of the user, next to those of the first run.

---

## Step 1.5 — Scheme and clients

### Plan

**Goal.** Roadmap sub-block 1.6: the Go types are registered in a runtime scheme, and the scheme is proven against a real API server through the typed client of controller-runtime that the controller of Block 2 will use. The roadmap's own acceptance for the sub-block, "the controller builds against the scheme", is observed in Block 2; this step observes the scheme through the harness. The decision on a generated clientset is recorded.

**1. The scheme.** `api/v1alpha1/groupversion_info.go` gains:

- a hand-written `addKnownTypes`, which calls `AddKnownTypes(GroupVersion, &ClusterStore{}, &ClusterStoreList{}, &Worker{}, &WorkerList{})` and `metav1.AddToGroupVersion`, so that the status and option types of the group version work;
- `SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)` and `AddToScheme = SchemeBuilder.AddToScheme`, with the `runtime` package of apimachinery. The `scheme.Builder` of controller-runtime is deprecated in the pinned v0.25.3 and fails the linter (`SA1019`), and it would make the API package import controller-runtime.

The registration is maintained by hand: a new root type must be added to `addKnownTypes`, and no generator reports the omission. Once the package imports apimachinery's `runtime`, `controller-gen object` writes the import of `zz_generated.deepcopy.go` without its alias; `hack/generate.sh` is run and that one line is committed. The CRDs do not change.

**2. Proof of the scheme, on full objects.** A test in `api/v1alpha1` (`scheme_test.go`) decodes the bases `clusterstore-full` and `worker-full` of the behaviour table (`test/api/table/bases.yaml`, read as data) into the Go types, converts each typed object to unstructured content and back, and requires that every leaf survives. It then makes a deep copy of each and compares the address of every pointer, map, and slice of the copy with that of the original: no copy shares memory with its object. A new object proves nothing (a new `Worker` converts to no leaf), so the test fails when a base no longer covers a field of the types.

**3. The typed client in the harness.** `internal/test/envtest` builds a typed client of controller-runtime once, in `newHarness`, with the scheme of `api/v1alpha1` and the dynamic REST mapper the harness already holds; the client is a field of `Harness`. The mapper reloads when it first meets the group, so the client may be built before the CRDs are installed. The scheme of the harness holds the project's types only; the core types (`clientgoscheme`) are added when a test needs them.

**4. The typed round trip.** A test of the package `test/api`, in a file of its own, creates two objects of each kind through the typed client and reads them back:

- the minimal base: what is read back must equal what was sent plus exactly the leaves that carry a `default` in the CRD and nothing else; each defaulted field is a non-nil pointer or value in the typed object;
- the full base, with `wranglerJson` added: every leaf sent comes back with an equal value. The API server prunes a field it does not know without an error, so only a full object, compared leaf by leaf, shows that the JSON tags of the Go types agree with the CRDs.

The comparison decodes the dynamic read-back into a second typed object and compares the two with `k8s.io/apimachinery/pkg/api/equality`'s `Semantic`, because a typed object read back carries an empty `GroupVersionKind` and serialises an empty status as `{}`. The test then writes a full status with `Status().Update()`, requires it to be read back equal, and requires that a main-resource update which carries a changed status does not store that status.

**5. Notes for Block 2.** The walkthrough records what the round trip shows and the controller will rely on: status sent on a create is dropped; a typed `Get` and `List` return objects with an empty `TypeMeta`, so the controller takes the `GroupVersionKind` from the scheme for owner references; status is written only through `Status()`; an unknown field is pruned silently.

**6. A generated clientset.** Not generated. Roadmap sub-block 1.6 asks for one only if a consumer is named, and none is: the controller of Block 2 uses the typed client of controller-runtime, which this step proves, and the stager reads ConfigMaps, Secrets, and its arguments, no custom resource. A clientset would come from `client-gen` of `k8s.io/code-generator`, which `tools/go.mod` does not pin. The decision is recorded in the roadmap row and in `docs/development.md`.

**7. Documentation.** `docs/development.md` names the scheme, the hand-maintained registration, and how the harness builds the typed client. The roadmap row of sub-block 1.6 marks the deepcopy task as done in Step 1.3, records the clientset decision, and states that its acceptance is observed in Block 2.

**Commits.** One: the scheme, the regenerated deepcopy file, the two tests, the typed client of the harness, and the documentation. A second commit follows only if the round trip exposes a defect in the types.

**Risks and fallbacks.**

| Risk | Fallback |
| :--- | :--- |
| Lint or `hack/verify-crds.sh` fails on the scheme file | The form of part 1 and the regenerated import line were shown to pass by the plan review |
| The round trip shows a lost or changed leaf | Stop: it is a defect in `api/v1alpha1`; if the CRD changes, the table needs a case |
| A status write is rejected, for example by the root pin rule | Write `status.storeName` last, as the controller will |
| One envtest version is unavailable | The three binaries are on this machine; the CI matrix runs them |

**Acceptance.**

1. `go test ./api/...` passes: the scheme registers the four types; every leaf of the two full bases survives the conversion; a deep copy shares no pointer, map, or slice with its object.
2. `ENVTEST_K8S_VERSION=<version> ./hack/test.sh` passes for 1.25.0, 1.28.3, and 1.35.0, including the typed round trip of part 4.
3. `git diff --exit-code 84c46c5 HEAD -- api/kworkerd.io/ test/api/table/` is empty, and `hack/verify-crds.sh` passes: the CRDs and the table are unchanged, and the deepcopy file matches the types.
4. `hack/lint.sh` and `hack/build.sh` pass.
5. `docs/development.md` names the scheme and its hand-maintained registration, and `docs/roadmap.md` records the clientset decision.

**Out of scope for this step.** The manager, its options, and its flags (Block 2); a cached client and the cache that strips Secret values (2.2, 6.3); field indexes (2.2); `/scale` through the typed client (4.4, 7.1); a generated clientset; any controller; a k3d run, because no manifest changes and nothing runs in a cluster.

**Deviations from the roadmap.** The acceptance of sub-block 1.6, "the controller builds against the scheme", cannot be observed before the controller exists; this step proves the scheme through the typed client of the harness, and Block 2 observes the acceptance itself.

### Plan review

Four reviewers read the first version of this plan; each prototyped the step in a copy of the repository outside the worktree, on the control planes of 1.25.0 and 1.35.0. Their findings and the handling:

| Severity | Finding | Handling |
| :--- | :--- | :--- |
| blocker | All four: the two identifiers of the kubebuilder layout register no type. `controller-gen` writes the deepcopy methods and never the call that registers the types, so the scheme would know none of the four. | Accepted: a hand-written `addKnownTypes`, and the plan says that it is maintained by hand. |
| blocker | All four: `scheme.Builder` of controller-runtime is deprecated in the pinned version, fails the linter, and makes the API package import controller-runtime. | Accepted: the builder of apimachinery. |
| blocker | Three reviewers: acceptance 3 compared the tree with `5b3b715`, which the review fixes of Step 1.4 had already changed. | Accepted: the comparison is with `84c46c5`. |
| major | Three reviewers: "nothing else in the package changes" is false: the import line of the deepcopy file changes and must be regenerated and committed. | Accepted. |
| major | Three reviewers: the conversion and deep-copy proof on new objects is vacuous; the full bases of the table set almost every field. | Accepted: the proof runs on the full bases, and the deep-copy check compares addresses. |
| major | Three reviewers: the round trip compared a typed read-back with unstructured content, which fails on the empty `GroupVersionKind` and the empty status; the full bases override every default; status is dropped on a create. | Accepted: two objects per kind, a semantic comparison of two typed objects, and a status write through `Status()`. |
| minor | The command that would generate a clientset cannot run with the pinned tools; the manager's scheme also needs the core types; the behaviours the controller will rely on were not recorded; no risks were named; the version list and the roadmap row. | Accepted. |
| declined | Nothing. | |

The plan was rewritten after the review; the sections above are the result.

### Implementation

Two commits: the implementation, `5b608a1`, and the fixes from its review, `86c13b5`. `api/v1alpha1/groupversion_info.go` holds `addKnownTypes`, which registers the four root types and calls `metav1.AddToGroupVersion`, and the two identifiers `SchemeBuilder` and `AddToScheme` built on apimachinery's `runtime.NewSchemeBuilder`. The package imports apimachinery only. `hack/generate.sh` changed one line of `zz_generated.deepcopy.go`, the import of `runtime`, which is now written without its alias.

`api/v1alpha1/scheme_test.go` checks the scheme and the conversion. The conversion runs on the full bases of the behaviour table, read as data, and on a third object for the inline source, because the full `Worker` base uses the OCI source and no base sets `wranglerJson`: 86 leaves of `worker-full`, 27 of `clusterstore-full`, and 5 of the inline object survive the conversion to and from unstructured content. A walk over the types by reflection requires every field of the Go types, outside the metadata and the int-or-string, to hold a value in at least one of the three objects, so a field that no object sets is reported. A deep copy of each object and of a list that holds it shares no pointer, map, or slice with the original, which the test checks by comparing addresses. Three details of the first version of the test were wrong and are recorded because the controller will meet them: a value decoded from YAML is an `int` and the same value read from the API server is an `int64`, so leaves are compared in the shape JSON gives them; `unstructured.NestedMap` copies through the JSON copier, which refuses an `int`; and the `managedFields` of an object are raw JSON whose byte order changes once it has been through a Go map, so two typed objects are compared by their `spec` and `status`, never by their metadata.

`internal/test/envtest` builds a typed client of controller-runtime in `newHarness`, with a scheme that holds the types of `api/v1alpha1` and the dynamic REST mapper the harness already had. Both are fields of `Harness`: `Typed` and `Scheme`. `test/api/typed_test.go` creates each kind from the minimal and the full base, and the `Worker` also from an object with the inline source and `wranglerJson`, through that client. What the server stores equals what was sent plus the defaults of the CRDs, which the table's own `applyDefaults` computes: the full bases leave no default to apply, the minimal bases receive at least one, and the typed object holds the spec with the defaults; a status sent on the create is dropped; a typed `Get` returns an empty `GroupVersionKind`; `List` returns the object for both kinds; a status written through `Status()` is read back with its leaves and raises no generation; and a status sent on an update of the main resource is not stored. The behaviour table does not change.

**Notes for Block 2.** The controller takes the `GroupVersionKind` of an object from the scheme when it writes an owner reference, because a typed `Get` returns an object with an empty one. It writes status only through `Status()`: status sent on a create or on an update of the main resource is dropped. It must not rely on the API server to reject a field the Go type names and the CRD does not: an unknown field is pruned without an error, which is why the typed round trip compares every leaf of a full object. The scheme of the manager will also hold the core types of Kubernetes; the scheme of the harness holds the types of the project only, and a test that reads a Namespace or a Deployment through the typed client adds them first. No clientset is generated; `docs/development.md` records why and what a consumer would need.

### Verification

| Criterion of the plan | Result |
| :--- | :--- |
| 1. `go test ./api/...` passes: the four types are registered, every leaf of the full bases survives the conversion, a deep copy shares no memory with its object | met: 86, 27, and 5 leaves; no shared pointer, map, or slice |
| 2. `ENVTEST_K8S_VERSION=<version> ./hack/test.sh` passes for 1.25.0, 1.28.3, and 1.35.0, including the typed round trip | met: all four packages pass on the three versions; the round trip passes for both kinds and both bases |
| 3. `git diff --exit-code 84c46c5 HEAD -- api/kworkerd.io/ test/api/table/` is empty, and `hack/verify-crds.sh` passes | met |
| 4. `hack/lint.sh` and `hack/build.sh` pass | met: 0 lint issues, with the builder of apimachinery |
| 5. `docs/development.md` names the scheme and its hand-maintained registration, and `docs/roadmap.md` records the clientset decision | met |

Not run: a k3d cluster, because no manifest changed and nothing runs in a cluster; the CI workflow, because the repository has no remote.

### Implementation review

One reviewer checked the commit and tried to break its tests by changing the code in a copy. The findings and their handling:

| Severity | Finding | Handling |
| :--- | :--- | :--- |
| major | The round trip never sent `wranglerJson`, so a wrong JSON tag of that field went unnoticed. | Accepted: a third `Worker` object with the inline source; a mutated tag now fails the test. |
| major | The check of the defaults skipped the defaults inside lists and never proved that a minimal base receives a default; a base that sets no defaulted field was not noticed. | Accepted: the expected object is the sent object plus the defaults, computed by the function the table uses; a full base must leave none to apply and a minimal base must receive at least one. |
| major | The test did not send a status on the create, did not check the empty `GroupVersionKind`, and did not list, although the record and the development guide said so. | Accepted: all three are tested, for both kinds. |
| major | The least number of leaves per base was far below the real number, so a base that lost fields still passed. | Accepted: a walk over the types by reflection replaces the numbers. |
| minor | A deep copy of a list was not tested, and a comment named the wrong cause of a registration. | Accepted: a list that holds the object is copied and checked; the options of the group are what `AddToGroupVersion` registers. |
| minor | The numbers were compared through `float64`, errors of conversions were swallowed, and a function of the table was copied. | Accepted: the values of the YAML decoder are turned into `int64` once, conversion errors fail the test, and the helpers of the table are reused. |
| minor | The reader of the bases stopped on any error of the decoder rather than at the end of the file. | Accepted. |

After the fixes, `go test ./...` passes on 1.25.0, 1.28.3, and 1.35.0, `hack/lint.sh` and `hack/build.sh` pass, `hack/verify-crds.sh` passes, and the CRDs and the table are unchanged since `84c46c5`.

---

## Block 1 close-out

**Status.** The five steps are implemented and verified locally on Windows through `hack/*.sh` and envtest 1.25.0, 1.28.3, and 1.35.0. Two acceptance criteria of the roadmap are not met: the first PR has not run the workflow, because the repository has no remote, and no `make` target has run on Linux.

**Review of the block as a project.** One reviewer acting as project manager read the whole record and the roadmap. The verdict was that the block is complete in substance and not complete against the roadmap, for the two criteria above. The reviewer proposed corrections to the process; the ones in the hands of the implementer are adopted in the working loop of [README.md](README.md): a step's plan is written only after the fixes of the previous step have landed; the author probes an unfamiliar tool, flag, or version before a plan is reviewed; the implementation is compared with the plan and every departure is recorded before the implementation review; the k3d test runs on the commit after the review fixes and records that commit; and a block closes with a roadmap sync and this table. The reviewer also proposed fewer plan reviewers and a second implementation reviewer whose task is to mutate the code and check every claim of the record; the number of reviewers is set by the user and stays as it is, and the mutation check is done by the implementer before each implementation review.

**Open follow-ups.**

| Follow-up | Where it is recorded | Owner |
| :--- | :--- | :--- |
| Push the branch to a remote and get the first CI run; check the `make` targets, the `+x` mode of `hack/*.sh`, and the image build on Linux | Step 1.1, deviations; the criterion stays open until the run is green | user |
| Decide the minimum Kubernetes version: 1.25, with the gap on the status subresource and the cost estimator, or 1.28 | roadmap D11, Step 1.4 plan | user |
| The acceptance of sub-block 1.6, "the controller builds against the scheme", is observed when the manager exists | Step 1.5, deviations | Block 2 |
| The Podman machine has 2 GiB of memory; the manager, an S3 emulator, and `workerd` pods must fit in it or the machine grows | k3d plans | user, before Block 2 |
