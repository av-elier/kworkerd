#!/usr/bin/env bash
# The demo of the current block: one command builds the manager, starts a
# k3d cluster, installs the CRDs, the manager, and its RBAC, creates the
# examples, and shows the controller at work on them.
#
#   hack/demo.sh              build the images, create the cluster, run
#   hack/demo.sh --no-build   reuse the images already built
#   hack/demo.sh --cleanup    delete the demo cluster and stop
#   hack/demo.sh --show       only print what the demo shows now
#
# The cluster is `kworkerd-demo`. It never touches the default kubeconfig
# or the current context: the demo uses its own kubeconfig file, printed
# at the end, so that every command below can be repeated by hand.
#
# Podman is the container runtime k3d creates clusters through. The
# images are built from the Containerfile with the tags the base expects
# plus `:dev`; the manager refuses to start unless the two runtime images
# are pinned by digest, so the demo pins the manager and the stager by the
# digest containerd holds after the import, and the workerd image by the
# digest of the pull. WORKERD_IMAGE overrides the workerd reference (it
# must carry a digest); the demo pulls docker.io/cloudflare/workerd:latest
# otherwise.
set -euo pipefail

cd "$(dirname "$0")/.."
CLUSTER="${CLUSTER:-kworkerd-demo}"
WORK="$HOME/.kworkerd-demo"
mkdir -p "$WORK"
KCFG="$WORK/kubeconfig"
OVERLAY="$WORK/overlay"
PODMAN="${PODMAN:-podman}"
command -v "$PODMAN" >/dev/null 2>&1 || { echo "Container runtime '$PODMAN' is not installed (install Podman or run with PODMAN=docker)"; exit 1; }
command -v k3d >/dev/null || { echo "k3d is not installed (https://k3d.io)"; exit 1; }
command -v kubectl >/dev/null || { echo "kubectl is not installed"; exit 1; }
podman_dir="$(dirname "$(command -v "$PODMAN")")"
export PATH="$PATH:$podman_dir"
# k3d writes the kubeconfig of a new cluster into ~/.kube/config unless told
# not to; the demo keeps the default kubeconfig and the context untouched.
export KUBECONFIG="$KCFG"

say() { printf '\n\033[1m== %s\033[0m\n' "$*"; }

if [ "${1:-}" = "--cleanup" ]; then
  say "Deleting the cluster $CLUSTER"
  env -u KUBECONFIG k3d cluster delete "$CLUSTER"
  rm -rf "$WORK"
  echo "The default kubeconfig and its current context were never touched."
  exit 0
fi

if [ "${1:-}" != "--show" ] && [ "${1:-}" != "--no-build" ]; then
  say "Building the manager and stager images"
  "$PODMAN" build -f Containerfile --target manager -t ghcr.io/av-elier/kworkerd-manager:dev .
  "$PODMAN" build -f Containerfile --target stager -t ghcr.io/av-elier/kworkerd-stager:dev .
fi

if [ "${1:-}" != "--show" ]; then
  if ! env -u KUBECONFIG k3d cluster list | grep -q "^$CLUSTER "; then
    say "Creating the cluster $CLUSTER"
    env -u KUBECONFIG k3d cluster create "$CLUSTER" \
      --kubeconfig-update-default=false --kubeconfig-switch-context=false
  fi
  env -u KUBECONFIG k3d kubeconfig get "$CLUSTER" > "$KCFG"
  kubectl wait --for=condition=Ready node/k3d-"$CLUSTER"-server-0 --timeout=300s

  say "Installing the CRDs"
  kubectl kustomize config/crd | kubectl apply --server-side -f -
  kubectl wait --for=condition=Established crd/clusterstores.kworkerd.io crd/workers.kworkerd.io --timeout=120s

  say "Importing the images and reading their digests"
  if [ -z "${WORKERD_IMAGE:-}" ]; then
    "$PODMAN" pull docker.io/cloudflare/workerd:latest
    WORKERD_IMAGE="$("$PODMAN" image inspect docker.io/cloudflare/workerd:latest --format '{{index .RepoDigests 0}}')"
  fi
  env -u KUBECONFIG k3d image load -c "$CLUSTER" \
    ghcr.io/av-elier/kworkerd-manager:dev ghcr.io/av-elier/kworkerd-stager:dev
  # The digest Podman prints is not the one containerd holds after the
  # import, and kubelet resolves a digest reference only when containerd
  # holds that reference: both are read and added on the node.
  NODE="k3d-$CLUSTER-server-0"
  digest_of() { "$PODMAN" exec "$NODE" ctr -n k8s.io images ls | awk -v n="$1" '$1==n {print $3}'; }
  MANAGER_DIGEST="$(digest_of ghcr.io/av-elier/kworkerd-manager:dev)"
  STAGER_DIGEST="$(digest_of ghcr.io/av-elier/kworkerd-stager:dev)"
  "$PODMAN" exec "$NODE" ctr -n k8s.io images tag ghcr.io/av-elier/kworkerd-manager:dev \
    "ghcr.io/av-elier/kworkerd-manager@$MANAGER_DIGEST" >/dev/null
  [ -n "$MANAGER_DIGEST" ] && [ -n "$STAGER_DIGEST" ]

  say "Rendering the release overlay"
  rm -rf "$OVERLAY"; mkdir -p "$OVERLAY"
  cp -r config "$OVERLAY/config"
  cat > "$OVERLAY/kustomization.yaml" <<EOF
resources:
  - config
  - config/networkpolicy
images:
  - name: ghcr.io/av-elier/kworkerd-manager
    newTag: dev
    digest: $MANAGER_DIGEST
patches:
  - patch: |-
      apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: kworkerd-controller
        namespace: kworkerd-controller
      spec:
        template:
          spec:
            containers:
              - name: manager
                env:
                  - name: WORKERD_IMAGE
                    value: $WORKERD_IMAGE
                  - name: STAGER_IMAGE
                    value: ghcr.io/av-elier/kworkerd-stager@$STAGER_DIGEST
  - patch: |-
      apiVersion: networking.k8s.io/v1
      kind: NetworkPolicy
      metadata:
        name: kworkerd-controller
        namespace: kworkerd-controller
      spec:
        egress:
          - to:
              - ipBlock:
                  cidr: 10.43.0.0/16
            ports:
              - protocol: TCP
                port: 443
              - protocol: TCP
                port: 6443
EOF
  say "Installing the manager, its RBAC, and its NetworkPolicy"
  (cd "$OVERLAY" && kubectl kustomize .) | kubectl apply --server-side -f -
fi

say "Waiting for the manager"
kubectl -n kworkerd-controller rollout status deploy/kworkerd-controller --timeout=180s

say "Creating the examples: a ClusterStore and a Worker"
kubectl apply --server-side -f examples/clusterstore-s3.yaml
kubectl apply -f examples/worker-inline.yaml
kubectl wait --for=jsonpath='{.status.phase}'=Degraded worker/hello -n default --timeout=60s || true
kubectl wait --for=jsonpath='{.status.phase}'=Degraded clusterstore/prod-r2 --timeout=60s || kubectl get clusterstore prod-r2

say "What the controller did"
kubectl get clusterstore
kubectl get worker -n default
echo
echo "The example ClusterStore uses a placeholder R2 endpoint and no Secret in"
echo "kworkerd-system, so it reports Degraded/CredentialsInvalid and the Worker"
echo "reports StoreReady=False until you configure real credentials."
echo
echo "The Lease of the leader election and the HMAC key, in the namespace of the controller:"
kubectl -n kworkerd-controller get lease,secret
echo
echo "The role of the controller, as the API server lists it for its service account"
echo "(the three rows of reviews are granted by the cluster to every authenticated user):"
kubectl auth can-i --list --as=system:serviceaccount:kworkerd-controller:kworkerd-controller | sed -n '1,12p'
echo
echo "To go on by hand:"
echo "  export KUBECONFIG=$KCFG"
echo "  kubectl get worker -n default -w"
echo "  kubectl -n kworkerd-controller logs deploy/kworkerd-controller -f"
echo "  hack/demo.sh --show      print this summary again"
echo "  hack/demo.sh --cleanup   delete the cluster"
