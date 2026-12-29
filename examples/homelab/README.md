# Homelab Example Stack (`kworkerd` `v0.3.0`)

A copy-pasteable small-cluster setup: self-hosted S3 (RustFS / Garage / MinIO) over TLS with a
private CA as the `ClusterStore`, one single-replica inline `Worker`, and a Gateway API
`HTTPRoute` exposing it. Full guide: [`docs/homelab.md`](../../docs/homelab.md).

All domains and names are **RFC 2606 / example placeholders** (`s3.home.arpa`, `api.example.com`)
and all credential values are **`<angle-bracket>` placeholders** — this directory contains no
real secrets and no personal paths. Replace them with your own before applying.

## Files

| File | Contents |
| :--- | :--- |
| [`kustomization.yaml`](kustomization.yaml) | Kustomize entry point composing the three manifests below |
| [`clusterstore-s3.yaml`](clusterstore-s3.yaml) | `ClusterStore/homelab-rustfs`: `s3://` bucket on `https://s3.home.arpa:9000`, private CA via `caBundleConfigMapRef`, static credentials via `credentialsSecretRef`, `s3.addressingStyle: Path`, `isDefault: true`, namespace allowlist by label |
| [`worker-inline.yaml`](worker-inline.yaml) | `Namespace/homelab` (with the required `kworkerd.io/enabled: "true"` label) + `Worker/hello-homelab`: inline ESM, `deletionPolicy: Retain`, `replicas: 1` |
| [`httproute.yaml`](httproute.yaml) | `HTTPRoute/hello-homelab` → managed Service `hello-homelab:80` behind your Gateway, hostname `api.example.com` |

## Prerequisites

1. **Kubernetes 1.28+** with an enforcing CNI (Calico, Cilium, …) — the managed `NetworkPolicy`
   isolating workerd cluster RPC port `:7000` depends on it.
2. **Gateway API CRDs + a Gateway** named `homelab-gateway` (TLS termination) if you want the
   `HTTPRoute`; skip `httproute.yaml` otherwise and use `kubectl port-forward`.
3. **A self-hosted S3 endpoint** (RustFS, Garage, or MinIO) reachable at an HTTPS URL with a
   certificate signed by your homelab CA, **conditional writes enabled**, and **bucket versioning
   and soft delete disabled** (workerd renews pod leases every few seconds). Create the bucket
   `kworkerd-homelab` first.
4. NTP-synced nodes (workerd exits on > 2 s clock skew vs the bucket).

## 1. Install the operator (once per cluster)

The default release `install.yaml` installs cleanly — no `192.0.2.0/24` patch needed (the
manager `NetworkPolicy` is opt-in since `v0.3.0`):

```bash
kubectl apply --server-side -f https://github.com/av-elier/kworkerd/releases/download/v0.3.0/install.yaml
kubectl -n kworkerd-controller rollout status deployment/kworkerd-controller --timeout=120s
```

For a single-replica manager plus the opt-in API-server egress lockdown (dual-stack example),
render your own instead — see [`docs/homelab.md` §1](../../docs/homelab.md) and the comment
block in [`kustomization.yaml`](kustomization.yaml).

## 2. Create the CA ConfigMap and credentials Secret

Both must live in the credentials namespace (`kworkerd-system` by default;
`--credentials-secret-namespace`):

```bash
# Private CA that signed your S3 endpoint's TLS certificate (PEM):
kubectl -n kworkerd-system create configmap rustfs-ca \
  --from-file=ca.crt=./homelab-ca.pem

# S3 credentials (placeholders — use your real keys locally, never commit them):
kubectl -n kworkerd-system create secret generic rustfs-credentials \
  --from-literal=AWS_ACCESS_KEY_ID=<your-access-key> \
  --from-literal=AWS_SECRET_ACCESS_KEY=<your-secret-key>
```

The Secret needs exactly the keys `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` (optional
`AWS_SESSION_TOKEN`); any other key makes the store report `CredentialsInvalid`.

## 3. Apply the stack

```bash
kubectl apply -k examples/homelab/          # from the repo root
# or: kubectl kustomize examples/homelab/ | kubectl apply --server-side -f -
```

## 4. Verify

```bash
kubectl get clusterstore homelab-rustfs
# → BucketReachable=True, Ready=True (the controller runs the conditional-write probe)

kubectl -n homelab get worker hello-homelab
# → Ready=True, readyReplicas 1/1; status.bucketPrefix = s3://kworkerd-homelab/cluster-home/homelab/hello-homelab/

kubectl -n homelab port-forward svc/hello-homelab 8080:80
curl http://127.0.0.1:8080/world
# → hello from kworkerd homelab: /world

# With the HTTPRoute applied and DNS for api.example.com pointing at your Gateway:
curl https://api.example.com/world
```

## 5. Clean up

```bash
kubectl delete -k examples/homelab/
kubectl -n kworkerd-system delete secret rustfs-credentials configmap rustfs-ca
# Bucket objects under .../homelab/hello-homelab/ are RETAINED (deletionPolicy: Retain);
# delete them from your S3 backend manually, or set deletionPolicy: Purge before deleting
# the Worker if you want the operator to purge the prefix.
```

## Next steps

- [Homelab guide](../../docs/homelab.md) — install variants, `replicas: 1` trade-offs,
  `X-Forwarded-Proto` caveat, multi-registry CAs.
- [Migration & backup/restore runbook](../../docs/migration.md) — stop-all `<prefix>/v1/`
  backup/restore for this exact bucket layout.
- [`R9` private-egress spike](../../docs/r9-private-egress-spike.md) — why this Worker cannot
  `fetch()` your in-cluster database directly, and the workarounds.
- [Installation guide](../../docs/install.md) · [API reference](../../docs/api-reference.md).
