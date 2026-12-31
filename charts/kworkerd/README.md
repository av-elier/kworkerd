# kworkerd Helm chart

The official Helm chart for [kworkerd](https://github.com/av-elier/kworkerd), the
Kubernetes controller that runs Cloudflare `workerd` fleets on `Worker` custom
resources. The chart mirrors [`config/`](../../config) structurally 1:1 and covers
all 31 `cmd/manager` flags through named values — there is deliberately **no raw
`extraArgs` escape hatch**, and `values.schema.json` is closed
(`additionalProperties: false` on the root and every nested object).

## Prerequisites

- Kubernetes `>= 1.28.0-0` (the chart `kubeVersion`; the
  `admissionregistration.k8s.io/v1` security policies need 1.30+, see below).
- Helm **v3.x** (the CI pins a SHA-256-verified Helm v3; local v3/v4 skew is not
  supported by the parity test unless `HELM_PARITY_REQUIRED=1`).

## Install

```sh
helm install kw oci://ghcr.io/av-elier/charts/kworkerd \
  --namespace kworkerd-controller --create-namespace
```

Or from a checkout of this repository:

```sh
helm install kw charts/kworkerd --namespace kworkerd-controller --create-namespace
```

Every image is pinned by digest (`image.*.repository` + `image.*.digest`, composed
as `repository@sha256:...`); the manager refuses to start with a mutable tag. The
default digests in `values.yaml` are the published `v0.3.0` pins and the
`config/release/workerd-image.txt` workerd pin; the release pipeline updates them
to the release being published.

The release namespace is the controller namespace (`--system-namespace` comes from
`.Release.Namespace`): it holds the HMAC key Secret and the leader-election Lease.
Tenant credentials live in `credentialsSecretNamespace` (default `kworkerd-system`),
which must differ from the release namespace.

## CRDs

The `kworkerd.io` CRDs are auto-synced from `api/kworkerd.io/v1alpha1/` into
`templates/crds/` by `hack/manifests.sh` (run `make manifests` after changing the
API types; CI verifies the sync is clean). They render wrapped in
`{{- if .Values.crds.install }}` and, when `crds.keep` is true (the default), carry
the `"helm.sh/resource-policy": keep` annotation so `helm uninstall` preserves them
— and the `Worker`/`ClusterStore` custom resources with them.

For GitOps setups that apply the CRDs out of band (server-side apply), or when
migrating from `install.yaml` to Helm:

```sh
# render the CRDs once, apply them with server-side apply, then install the
# chart without its CRD templates:
kubectl apply --server-side -f crds.yaml
helm install kw charts/kworkerd --namespace kworkerd-controller --create-namespace \
  --set crds.install=false
```

With `crds.install=false` the chart renders no CRD objects at all; pair it with
`crds.keep=false` only when the CRDs are managed entirely out of band.

## Profiles

- `values-ha.yaml` — `replicaCount: 2` (with the PodDisruptionBudget),
  `maxConcurrentFleetRollouts: 5`, `haltRolloutOnDegraded: true`, and the controller
  `ValidatingAdmissionPolicy` enabled (`apiVersion: v1`, Kubernetes 1.30+).
- `values-small-cluster.yaml` — `replicaCount: 1` (the PodDisruptionBudget is
  omitted automatically: `minAvailable: 1` would block every eviction of the only
  pod), `maxConcurrentFleetRollouts: 0`, `haltRolloutOnDegraded: false`.

```sh
helm install kw charts/kworkerd -n kworkerd-controller --create-namespace -f charts/kworkerd/values-ha.yaml
```

## Fail-closed defaults

- `replicaCount: 2` behind a `RollingUpdate` (`maxSurge: 1`, `maxUnavailable: 0`);
  the readiness probe is a plain ping of `/readyz` and is **not** leader-gated, so
  the standby reports Ready while it waits for the Lease. `replicaCount: 1` omits
  the PodDisruptionBudget.
- Metrics bind to `127.0.0.1:8080` (loopback, not scrapeable) unless
  `monitoring.service.enabled` is true, which binds `:8080` and declares the
  metrics port.
- `networkPolicy.enabled` defaults to `false`: the base
  `config/networkpolicy/` holds the RFC 5737 placeholder `192.0.2.0/24`, which
  routes nowhere, so the default install omits the policy. Enabling it requires
  1..4 canonical `networkPolicy.apiCidrs` (the API-server service network or
  endpoint address as a `/32`/`/128`); the template refuses `0.0.0.0/0`, `::/0`,
  `192.0.2.0/24`, `::/128`, host bits, and duplicates, exactly like
  `hack/render-install.sh --api-cidr`. Any IPv6 CIDR also appends the IPv6
  public-bucket egress rule (TCP 443 to `::/0` with the loopback, private,
  link-local, and translation blocks excepted).
- The pod and container security contexts are fixed by the chart
  (`runAsNonRoot: true`, `seccompProfile: RuntimeDefault`,
  `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true`,
  `capabilities.drop: [ALL]`); the schema accepts no overrides that could disable
  them (only `podSecurityContext.runAsUser/runAsGroup/fsGroup` are configurable).

## Monitoring (opt-in, gated)

`monitoring.service.enabled: true` exposes the plaintext metrics endpoint on
`:8080` and **fails to render** unless either:

- `networkPolicy.enabled: true` **and** `monitoring.networkPolicy.prometheusNamespace`
  is set — the NetworkPolicy then admits TCP `8080` ingress strictly from that
  namespace (plus an optional `monitoring.networkPolicy.prometheusPodSelector`),
  matching `config/monitoring/metrics-overlay.yaml`; or
- `monitoring.allowUnrestrictedPlaintextMetrics: true` — an explicit opt-in, in
  which case `templates/NOTES.txt` warns that plaintext `:8080` exposes namespace,
  Worker name, store name, channel, phase, and purge counts (metric labels) to any
  pod in the cluster — **not** environment variables or image digests.

`monitoring.serviceMonitor.enabled` and `monitoring.prometheusRule.enabled` render
the `ServiceMonitor` and `PrometheusRule` of `config/monitoring/` (they require the
`monitoring.coreos.com/v1` CRD of the Prometheus Operator and
`monitoring.service.enabled: true`).

## Security policies (opt-in)

- `security.validatingAdmissionPolicy.enabled: true` renders the controller
  `ValidatingAdmissionPolicy` + `Binding` of `config/security/`: it denies the
  controller service account updates that change the spec, labels, annotations, or
  ownerReferences of Workers and ClusterStores, and adds
  `kworkerd-controller-lifecycle-delete` blocking controller deletes of Workers
  without `spec.lifecycle`. Because CEL has no `now()`, both are accidental-patch/delete
  and audit guardrails — defense in depth, **not** a security boundary.
- `security.tenantAnnotationsPolicy.enabled: true` renders the tenant-annotation
  guardrail: only `security.tenantAnnotationsPolicy.adminGroups` (for example
  `["system:masters"]`) may set, change, or remove
  `kworkerd.io/skip-purge-on-delete`, `kworkerd.io/rollout-paused`, and
  `kworkerd.io/pin-store-uid` on Workers. `adminGroups` is required when the policy
  is enabled.
- `security.validatingAdmissionPolicy.apiVersion` is explicit (`v1` or `v1beta1`,
  never auto-detected): `v1` requires Kubernetes 1.30+, `v1beta1` serves 1.28–1.29
  and is removed in 1.33+. It applies to both policies. The `matchConditions`
  template the controller identity as
  `system:serviceaccount:<release namespace>:<serviceAccount.name>`.

## Values

See [`values.yaml`](values.yaml) for the annotated defaults and
[`values.schema.json`](values.schema.json) for the closed schema. Highlights:

| Value | Default | Meaning |
| --- | --- | --- |
| `image.manager/stager/workerd.{repository,digest}` | published pins | digest-pinned images (`repository` rejects tags) |
| `workerdImageChannels` | `{}` | channel → digest-pinned workerd image; rendered sorted; a `stable` entry must equal `image.workerd` |
| `credentialsSecretNamespace` | `kworkerd-system` | `--credentials-secret-namespace` |
| `storeProbeInterval` / `purgeDeadline` | `60s` / `4m30s` | probe interval (`"0"` quoted off, else ≥5s) / purge Job stager timeout (15s..1h); integer `ms`/`s`/`m`/`h` tokens like `4m30s` |
| `workerConcurrency` / `storeConcurrency` | `4` / `4` | 1..64 |
| `maxConcurrentFleetRollouts` | `0` | 0..1000, 0 = unbounded |
| `haltRolloutOnDegraded` | `false` | circuit breaker for fleet rollouts |
| `leaderElection.{enabled,leaseDuration,renewDeadline,retryPeriod}` | `true`, `15s`, `10s`, `2s` | leader election through the Lease |
| `metrics.bindAddress` | `""` (auto) | empty = `127.0.0.1:8080`, or `:8080` when the metrics Service is enabled; the parsed port flows into the containerPort, Service, and NetworkPolicy ingress (`"0"` disables metrics and is refused with the Service enabled) |
| `healthProbeBindAddress` / `pprofBindAddress` / `logLevel` | `:8081` / `""` / `info` | probes (`"0"` disables them and omits the probe + port), pprof (loopback only), log level |
| `registryCA.{configMap,key}` | `""`, `ca.crt` | PEM CA bundle for OCI registry pulls |
| `allowedBearerRealms` | `[]` | at most 32 `https://` Bearer token realms (`http://` only with `allowHttpRegistry: true`, which then refuses `https://`); no wildcards, userinfo, commas, percent-encoding, query, or fragment |
| `route.{defaultGateway,defaultGatewaySectionName,defaultDomain,defaultScheme,allowedDomains,allowedGateways}` | `""`, `""`, `""`, `https`, `[]`, `[]` | Gateway API `HTTPRoute` defaults and allowlists (`defaultDomain` max 189 chars; `allowedDomains` / `allowedGateways` max 32 entries) |
| `serviceAccount.name` | `kworkerd-controller` | templated into the Deployment, bindings, and VAP matchConditions |
| `namespace.create` | `false` | render the release + credentials namespaces (else use `--create-namespace`) |
| `crds.{install,keep}` | `true`, `true` | render the CRDs / stamp `helm.sh/resource-policy: keep` |
| `networkPolicy.{enabled,apiCidrs}` | `false`, `[]` | manager egress lockdown (1..4 canonical CIDRs) |
| `monitoring.*` | all `false` | metrics Service, ServiceMonitor, PrometheusRule, and their gate |
| `security.*` | all `false` | VAP guardrails (see above) |
| `podAnnotations` / `podLabels` / `nodeSelector` / `resources` | `{}` / `{}` / `{}` / requests 50m+64Mi, limits 500m+256Mi | pod customization |

Flags whose value equals the manager's built-in default are omitted from the
rendered args (so the default render matches `config/manager/deployment.yaml`
argument-for-argument); any non-default value renders its flag explicitly.

## Verification

`test/manifests/helm_parity_test.go` renders the chart with a real Helm v3 and
asserts structural parity with `config/` (RBAC, Deployment probes/ports/
securityContext/resources/env/args/topologySpread, PDB, CRD byte-parity after
stripping the keep annotation), the two profiles, the monitoring gate, the
dual-stack NetworkPolicy, deterministic `workerdImageChannels`, the CRD toggles,
and the schema rejections. It looks up `HELM_CMD` (default `helm`), skips cleanly
when the found Helm is missing or not v3.x (logging the exact version), and runs
strictly when the version is v3.x or `HELM_PARITY_REQUIRED=1`.
