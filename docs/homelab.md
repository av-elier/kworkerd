# Small-Cluster / Homelab Deployment Guide

Scope: `kworkerd` `v0.3.0` on a single-node or small cluster (k3s, k3d, kind, microk8s, or a
3-node homelab). Production defaults stay intact — this guide only shows where the knobs are.
Pair it with the copy-pasteable manifests in [`examples/homelab/`](../examples/homelab/README.md).

Related: [Installation](install.md) · [Migration & backup/restore](migration.md) ·
[API reference](api-reference.md) · [`R9` egress spike](r9-private-egress-spike.md).

---

## 1. Installing Cleanly: Default `install.yaml` vs Opt-In Hardening

**Default `install.yaml` installs cleanly with no manual patching.** Since `v0.3.0` (`12.7`), the
breaking manager `NetworkPolicy` (whose base holds the RFC 5737 placeholder `192.0.2.0/24`, which
routes nowhere and would block API-server access on any enforcing CNI) is **omitted from the
default render**. The default manager Deployment is HA: `replicas: 2` with a `PodDisruptionBudget`
(`minAvailable: 1`).

```bash
# Clean install straight from the release asset (CRDs first, server-side apply):
kubectl apply --server-side -f https://github.com/av-elier/kworkerd/releases/download/v0.3.0/install.yaml
kubectl -n kworkerd-controller rollout status deployment/kworkerd-controller --timeout=120s
```

**Opt-in egress lockdown + single replica** — render your own `install.yaml` from source with
[`hack/render-install.sh`](../hack/render-install.sh):

```bash
# Dual-stack example: API-server IPv4 /32 + IPv6 /128 (1..4 comma-separated canonical CIDRs).
# Any IPv6 CIDR also appends a public-bucket egress rule (TCP 443 to ::/0 with private,
# loopback, link-local, and translation blocks excepted).
hack/render-install.sh \
  --manager-image ghcr.io/av-elier/kworkerd-manager@sha256:<64-hex> \
  --stager-image ghcr.io/av-elier/kworkerd-stager@sha256:<64-hex> \
  --api-cidr 10.96.0.1/32,fd00:10:96::1/128 \
  --replicas 1 \
  --output-dir ./dist
kubectl apply --server-side -f dist/install.yaml
```

- `--api-cidr` accepts 1–4 canonical IPv4 and/or IPv6 CIDRs (no host bits, no `0.0.0.0/0`, not the
  `192.0.2.0/24` placeholder). Choose the service CIDR or the API-server endpoint `/32` depending
  on where your CNI evaluates policy (see the header comments in
  [`config/networkpolicy/networkpolicy.yaml`](../config/networkpolicy/networkpolicy.yaml)).
- `--replicas 1` sets the manager Deployment to a single replica **and deletes its
  `PodDisruptionBudget`** (a `minAvailable: 1` budget would block every eviction of the only pod).
- Other supported flags: `--workerd-image`, `--credentials-secret-namespace`, `--purge-deadline`,
  `--registry-ca-configmap <ns/name>` (+ `--registry-ca-key`), `--allowed-bearer-realms <csv>`.
  Requires `kustomize v5.8.3` (or `ALLOW_AMBIENT_KUSTOMIZE=1` to use `kubectl kustomize` locally).

---

## 2. Self-Hosted S3 (RustFS / Garage / MinIO) with TLS

`workerd` cluster mode needs an object store with **conditional writes** (`If-None-Match: *` on
create, `If-Match` on overwrite), read-after-write and list-after-write consistency. RustFS,
Garage (with the right layout), and MinIO qualify; always verify with the controller's own probe —
`ClusterStore` `BucketReachable=True` runs exactly the six-request conditional-write probe
`workerd` needs.

```yaml
# See examples/homelab/clusterstore-s3.yaml for the full manifest.
apiVersion: kworkerd.io/v1alpha1
kind: ClusterStore
metadata:
  name: homelab-rustfs
spec:
  bucket: s3://kworkerd-homelab/cluster-home   # immutable; optional per-cluster base prefix
  endpoint: https://s3.home.arpa:9000          # custom S3 endpoint (AWS_ENDPOINT_URL)
  region: us-east-1                            # any value; workerd defaults to us-east-1
  caBundleConfigMapRef:                        # private CA for the TLS endpoint
    name: rustfs-ca
    namespace: kworkerd-system                 # must live in --credentials-secret-namespace
    key: ca.crt                                # default key name
  credentialsSecretRef:                        # keys: AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY
    name: rustfs-credentials                   # (+ optional AWS_SESSION_TOKEN)
    namespace: kworkerd-system
  s3:
    addressingStyle: Path                      # Auto (default) already resolves to path-style
  isDefault: true                              # for custom endpoints; VirtualHosted forces
                                               # virtual-hosted-style requests
  allowedNamespaces:
    from: Selector
    selector:
      matchLabels:
        kworkerd.io/enabled: "true"
```

Key points:

- **TLS + custom CA:** serve the S3 endpoint over HTTPS with a certificate from your homelab CA,
  store the PEM in a ConfigMap in the credentials namespace, and reference it with
  `caBundleConfigMapRef`. The bundle is projected into each bound Worker's namespace
  (`<worker>-store-ca`) and wired via `SSL_CERT_FILE` (honored by workerd's
  `rustls-platform-verifier` bucket client). Plain `http://` endpoints require the dev-only
  `--allow-http-bucket-endpoints=true` — avoid it outside local experiments.
- **Disable bucket versioning and soft delete.** workerd renews pod leases every few seconds;
  versioning would create thousands of lease object versions and soft delete breaks the
  conditional-write semantics workerd relies on.
- **`spec.s3.addressingStyle` (new in `v0.3.0`, `12.6`):** `Auto` (default) keeps historical
  behavior — **path-style when a custom `endpoint` is set**, virtual-hosted against AWS — and
  omits any env/flag. `Path` forces path-style (`AWS_VIRTUAL_HOSTED_STYLE_REQUEST=false`,
  `--s3-addressing-style=path` on purge), `VirtualHosted` forces virtual-hosted-style
  (`AWS_VIRTUAL_HOSTED_STYLE_REQUEST=true`, `--s3-addressing-style=virtual-hosted`). For RustFS /
  MinIO / Garage behind a plain hostname, `Auto` (or explicit `Path`) is correct; most
  self-hosted setups have no wildcard DNS for `*<bucket>.s3.home.arpa`, which virtual-hosted
  style would need.
- **Conditional writes are non-negotiable.** If the probe reports `BucketReachable=False`, the
  store ignored a precondition header — swap the backend, do not paper over it.
- NTP-sync your nodes: `workerd` exits if clock skew vs the bucket exceeds `2s`.

---

## 3. `replicas: 1` Trade-Offs

| Setting | Default (HA) | Homelab (`1`) |
| :--- | :--- | :--- |
| Manager Deployment | `replicas: 2` + PDB `minAvailable: 1` (leader election via `Lease`) | `--replicas 1`, PDB deleted; manager restart = brief reconcile pause |
| Worker fleet | `spec.runtime.replicas: 2` (default) + managed PDB (`maxUnavailable: 1` while replicas ≥ 2) | `spec.runtime.replicas: 1`; **no Worker PDB is created** (PDB exists only while desired replicas ≥ 2) |
| Durable Object handoff | Zero-downtime: draining pod hands active DOs to peers within `clusterStopTimeoutMs` (default 8 s) | No peer to hand off to — expect brief DO unavailability during pod replacement |
| Rollouts | `maxSurge: 1, maxUnavailable: 0` — old pod serves until replacement is Ready | Same strategy, but a node drain or crash means downtime until reschedule |

Single-replica is fine for dev/homelab state you can rebuild. For anything you would miss,
keep `replicas: 2` even on one node (two pods on one node still give you rolling-restart
handoff, though not node-failure survival), and rely on the [stop-all backup/restore runbook](migration.md)
for disaster recovery.

---

## 4. Exposing Workers: Gateway API `HTTPRoute` & the `X-Forwarded-Proto` Caveat

Each Worker gets a managed `ClusterIP` Service named **exactly `metadata.name`** in the Worker's
namespace, port `:80 → :8787` (target port `http`). You can either let `kworkerd` manage the
`HTTPRoute` via `spec.route` (`v0.5.0` / Block `14A`, populating `status.url` and the `kubectl get wk`
`URL` column when Gateway API CRDs are installed and `--default-gateway` / `--default-route-domain`
are configured), or expose the Service manually with a Gateway API `HTTPRoute`:

```yaml
# See examples/homelab/httproute.yaml for the full manifest.
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: hello-homelab
  namespace: homelab
spec:
  parentRefs:
    - name: homelab-gateway        # your Gateway (TLS termination lives there)
  hostnames:
    - api.example.com              # RFC 2606 example domain — replace with yours
  rules:
    - matches:
        - path: { type: PathPrefix, value: / }
      backendRefs:
        - name: hello-homelab      # the managed Service (= Worker metadata.name)
          port: 80
```

**`X-Forwarded-Proto` caveat:** `workerd` serves plain HTTP on `:8787` and **ignores
`X-Forwarded-Proto`** — it will not reconstruct `https` URLs from the header. Terminate TLS at
the Gateway/Ingress/reverse proxy **and make it overwrite `Host`** (and generate absolute URLs
from the request it actually received). If your Worker code builds redirects or cookie domains
from `req.url`, validate them behind your specific TLS-terminating proxy or tunnel
(cloudflared, Tailscale Funnel, nginx, Traefik, …) — some tunnels append forwarding headers that
workerd does not honor. See [architecture.md §2](architecture.md) for the pod runtime wiring.

---

## 5. Multi-Registry Private CAs & Bearer Realms

**Multiple private registry CAs:** `readRegistryCA` loads the single `--registry-ca-configmap`
key with `x509.CertPool.AppendCertsFromPEM` (up to `1 MiB`), so **concatenate several PEM
certificates into that one key** — there is no per-Worker CA CRD field (`D20`):

```bash
# Bundle several registry CAs into one ConfigMap key (order does not matter):
cat registry-one-ca.pem registry-two-ca.pem > bundle.pem
kubectl -n kworkerd-system create configmap registry-ca --from-file=ca.crt=bundle.pem

# Render with the CA + bearer realms (self-hosted registry token service, e.g. Harbor):
hack/render-install.sh \
  --manager-image ghcr.io/av-elier/kworkerd-manager@sha256:<64-hex> \
  --stager-image ghcr.io/av-elier/kworkerd-stager@sha256:<64-hex> \
  --registry-ca-configmap kworkerd-system/registry-ca \
  --registry-ca-key ca.crt \
  --allowed-bearer-realms https://registry.home.arpa/service/token,https://auth.example.com/jwt/auth \
  --output-dir ./dist
```

- `--registry-ca-configmap <ns>/<name>` projects the bundle into `<worker>-registry-ca` on **OCI
  `stage` init containers only** (never sets `SSL_CERT_FILE` on `workerd` itself; the bucket CA is
  the separate `caBundleConfigMapRef` above). Unset adds zero pod-template diff; enabling or
  rotating rolls OCI Workers once.
- `--allowed-bearer-realms` takes up to 32 comma-separated `https://host[:port][/path]` entries
  (exact origin + wire-path match; no wildcards, userinfo, query, or fragments). Built-in rules
  already allow Docker Hub (`auth.docker.io`) and GitLab (`gitlab.com/jwt/auth`).
- The CA bundle also matters for `--workerd-image` / `--stager-image` pulls if your homelab
  mirrors images into a private registry — pin everything by `@sha256:` digest either way.

**`v0.3.0` extras worth knowing on a small cluster:** `--workerd-image-channels`
(up to 16 comma-separated `channel=<digest-ref>` pairs mapping a `spec.runtime.channel` to the
workerd image its fleet tracks; empty defaults the `stable` channel to `--workerd-image`) with
per-fleet `Worker.spec.runtime.channel`, and the new `spec.runtime` scheduling fields (`podLabels`,
`affinity`, `topologySpreadConstraints`, `priorityClassName`, `service`, `pdb`, `rollout`) —
handy for pinning a homelab Worker to a specific node via `nodeSelector`/`affinity`. Manager
`kworkerd_*` metrics ship with opt-in `config/monitoring/` manifests (`service`,
`servicemonitor`, `metrics-overlay`) kept outside `install.yaml` so clusters without the
Prometheus Operator CRDs still apply it directly.
