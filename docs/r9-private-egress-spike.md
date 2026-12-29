# `R9` / `services`: Upstream Private-Egress Research & Workaround Design Note

Status: **early upstream-tracking spike** (roadmap `12.7`, decisions `D18` / risk `R9`,
integration target `14.3`). This note records the exact upstream `workerd` boundaries as probed,
the realistic workarounds available **today**, the hard project boundary, and the concrete
criteria for wiring opt-in private egress once upstream exposes it.

> **Batch 3 will link this note from [architecture.md](architecture.md)** (alongside the
> invariant list and the pod-runtime wiring section). Until then, the canonical disclosures live
> in [README.md](../README.md) and [roadmap.md](roadmap.md) (`D18`, `R9`).

Related: [Migration guide](migration.md) · [Homelab guide](homelab.md) ·
[API reference](api-reference.md).

---

## 1. Exact Upstream Boundaries (`workerd 2026-12-23`, probed live)

All claims below were verified against the pinned binary
`docker.io/cloudflare/workerd@sha256:157a3e0a2cef88b7063c296d035cbdad28616ddd9451fe66656a89cfb1a9a112`
(`config/release/workerd-image.txt`), in `wrangler.json` mode — the only mode `kworkerd` uses.

- **Loopback / RFC 1918 outbound is blocked.** In `wrangler.json` mode, `workerd` restricts
  outbound `fetch()` / `connect()` to **public IP addresses**. Connections to loopback
  (`127.0.0.0/8`, `::1`) and private ranges (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`,
  and the other non-public blocks) are refused by the runtime itself — not by Kubernetes
  `NetworkPolicy`, not by configuration. This blocks direct calls to in-cluster `ClusterIP`
  Services, private databases, and sibling Workers' pod IPs.
- **`services` (Service Bindings) is rejected.** A `wrangler.json` containing a top-level
  `services` key fails with `rc=1` / `unknown field` on `workerd 2026-12-23`. The same probe
  confirmed all 8 build/CLI-only keys (`rules`, `limits`, `dev`, `placement`, `build`,
  `find_additional_modules`, `tsconfig`, `minify`) are rejected the same way — the full accepted
  field list is exactly the 27 keys documented in the [migration guide](migration.md) plus
  `secrets` (which `kworkerd` deliberately excludes).
- **The proxy escape hatch is deliberately narrow.** `workerd 2026-12-23 --help` states for
  outbound `fetch()`: `HTTP_PROXY` and `HTTPS_PROXY` take `http://host[:port]` **without
  credentials**; HTTPS uses `CONNECT`; **"The proxy resolves names and must block non-public
  IPs"**; `NO_PROXY` lists domains or IPs with optional ports, CIDR ranges, or `*`. In other
  words: upstream explicitly deputizes the proxy to keep the public-IP-only invariant — pointing
  `HTTPS_PROXY` at an open forward proxy to reach RFC 1918 space contradicts the documented
  contract and is not a supported configuration.
- **Cluster mode itself is `--experimental` upstream**, and the Kubernetes manifests published at
  `workerd.dev/docs/kubernetes/` target single-team setups; `kworkerd` exists for the multi-team
  GitOps case on top of the same runtime.

## 2. Realistic Workarounds Today

No workaround changes the runtime boundary — each one routes around it at the architecture level:

1. **Public/TLS edge ingress hairpin with auth or mTLS.** Expose the target service through your
   Gateway/Ingress on a **public** IP (or a public DNS name resolving to one) with TLS, and call
   it from the Worker over the public internet path — protected with mTLS, signed tokens
   (e.g. a JWT verified at the edge), or an IP allowlist. The hairpin leaves the cluster and
   re-enters through the ingress; latency and hairpin bandwidth cost apply. This is the closest
   supported equivalent of a Service Binding.
2. **External gateway / reverse proxy with an explicit allowlist.** Terminate Worker egress at a
   dedicated proxy outside the cluster that enforces a strict destination allowlist (and auth).
   Remember the upstream contract: the proxy **must** block non-public IPs, so this pattern is
   for reaching *public* third-party APIs through a controlled egress point — not for smuggling
   RFC 1918 traffic.
3. **Combine tightly coupled routes into one Worker bundle.** If two "services" always talk to
   each other, ship them as one Worker (multiple `export`s / routes inside a single
   `wrangler.json` + bundle). In-process calls have no network boundary at all. This is the
   zero-latency, zero-config option and often the right answer for homelab monoliths.
4. **Keep backend DB access behind an authenticated HTTPS API.** Put a small public-TLS API in
   front of the private database (Postgres, MariaDB, …) and have the Worker call that API over
   the public path with credentials in `spec.env.secretsStoreRefs`. The database itself never
   needs to be reachable from the Worker sandbox.

What does **not** work: `services` bindings, direct `ClusterIP`/pod-IP `fetch()`, and
`HTTP_PROXY` pointing at an open proxy to reach private addresses (see §1).

## 3. Hard Project Boundary (`D18`, Invariant #1)

**`kworkerd` will not generate raw `config.capnp`.** Invariant #1 of
[architecture.md](architecture.md) is strict separation: `workerd` owns app bindings, `kworkerd`
owns the Kubernetes fleet, and application configuration stays in **native `wrangler.json` /
`wrangler.jsonc`**. Synthesizing `config.capnp` (upstream's native capability config format)
inside the operator would:

- fork the app-config contract away from Wrangler tooling and break bundle portability,
- put tenant-adjacent config generation inside the privileged controller (against invariant #2:
  zero tenant execution in the controller),
- and silently diverge from whatever upstream ships next.

Any future private-egress or `services` support must therefore arrive as **upstream-exposed
`wrangler.json`-mode configuration** that `kworkerd` merely passes through and pairs with
Kubernetes-side enforcement — never as operator-generated capnp.

## 4. Criteria & Checklist for `14.3` (Upstream Private-Egress Integration)

`14.3` executes **only once upstream `cloudflare/workerd` ships opt-in private/RFC 1918 outbound
`fetch()`/`connect()` and/or `services` bindings in `wrangler.json` mode** (may be pulled into an
earlier `v0.x` minor if upstream lands it before `v1.0.0`). Entry criteria:

- [ ] Upstream release notes document the `wrangler.json`-mode key/flag for private egress
      and/or `services`, with semantics (DNS resolution, port ranges, CIDR blocks allowed).
- [ ] The pinned `workerd` image in `config/release/workerd-image.txt` is bumped to a release
      containing the feature; live probe confirms the key is accepted (no more `rc=1 unknown
      field`) and documents the exact allow/deny behavior for loopback, RFC 1918, CGNAT
      (`100.64.0.0/10`), and link-local targets.
- [ ] The stager allowlist (`internal/stager/wrangler.go`) is extended deliberately — the new key
      joins `allowedTopLevelKeys` only after the probe above; `ContractVersion` bump assessed.
- [ ] `kworkerd` exposes the opt-in as **pass-through native config plus explicit Kubernetes
      `NetworkPolicy` egress rules** (per-Worker `spec.runtime.networkPolicy` extension or a
      documented additive policy pattern) — default remains deny; nothing widens silently.
- [ ] Security review covers the new trust boundary: which namespaces may target which CIDRs,
      interaction with the managed `:7000` cluster-RPC isolation policy, and the manager's own
      egress lockdown (`config/networkpolicy/`).
- [ ] E2E coverage on `kind` + enforcing CNI (Calico) proves: private egress works when opted in,
      is refused when not, and `NetworkPolicy` actually enforcement-matches the runtime behavior.
- [ ] Docs updated: this note's §1 boundaries rewritten to the new upstream truth, migration
      matrix row for `services` flipped, and architecture.md invariant text amended if the
      boundary moved.

Until every box is checked, the answer to "can my Worker call my in-cluster database?" remains:
**no — use a workaround from §2.**
