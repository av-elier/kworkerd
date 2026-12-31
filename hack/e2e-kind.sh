#!/usr/bin/env bash
# Bootstraps or tears down an isolated kind + Calico cluster for kworkerd e2e
# tests (test/e2e, //go:build e2e). Works with Docker (CI) and rootful Podman
# (WSL FedoraLinux-43 with NETAVARK_FW=iptables). Never reads or modifies
# ~/.kube/config, /root/.kube/config, or the user's current context.
#
# Usage:
#   hack/e2e-kind.sh --up [--skip-manager]
#   hack/e2e-kind.sh --down
#
# Environment variables:
#   CLUSTER               kind cluster name (default: kcelld-e2e)
#   WORK_DIR              isolated state directory (default: /tmp/<CLUSTER>)
#   KUBECONFIG_OUT        isolated kubeconfig path (default: <WORK_DIR>/kubeconfig)
#   E2E_ENV_OUT           non-secret env file path (default: <WORK_DIR>/e2e.env)
#   CONTAINER_TOOL        podman or docker (auto-detected)
#   E2E_REQUIRE_DIGEST    set to 1 in CI to forbid non-digest image overrides
#   E2E_ENABLE_MATRIX     set to 1 to deploy registry:2 and build Step 8.2 images
#   E2E_SKIP_MANAGER      set to 1 (or pass --skip-manager) to leave CRDs/manager uninstalled (for Helm e2e)
#   PREV_COMMIT           previous release commit for upgrade tests (default: b022f81 / v0.3.0, CV 6)
#   STAGER_MISMATCH_COMMIT prior ContractVersion commit for mismatch test (default: 35b8903 / v0.2.0, CV 5)
#   RUSTFS_IMAGE          digest-pinned RustFS image
#   WORKERD_IMAGE         digest-pinned cloudflare/workerd image
#   BUSYBOX_IMAGE         digest-pinned busybox probe image
#   REGISTRY_IMAGE        digest-pinned registry:2 image (when E2E_ENABLE_MATRIX=1)
set -euo pipefail
umask 077

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ACTION="${1:-}"
CLUSTER="${CLUSTER:-kcelld-e2e}"
WORK_DIR="${WORK_DIR:-/tmp/${CLUSTER}}"
KUBECONFIG_OUT="${KUBECONFIG_OUT:-${WORK_DIR}/kubeconfig}"
E2E_ENV_OUT="${E2E_ENV_OUT:-${WORK_DIR}/e2e.env}"
E2E_REQUIRE_DIGEST="${E2E_REQUIRE_DIGEST:-0}"
E2E_ENABLE_MATRIX="${E2E_ENABLE_MATRIX:-0}"
E2E_SKIP_MANAGER="${E2E_SKIP_MANAGER:-0}"
if [ "${ACTION}" = "--up" ] && [ "${2:-}" = "--skip-manager" ]; then
  E2E_SKIP_MANAGER=1
fi

CALICO_VERSION="v3.33.1"
CALICO_URL="https://raw.githubusercontent.com/projectcalico/calico/${CALICO_VERSION}/manifests/calico.yaml"
CALICO_SHA256="3368e62807b949438842e31f46c9b6df741731b4c755d0a622dd062b2cb20495"
CALICO_IMG_CALICO="quay.io/calico/calico@sha256:c8b397f3be89eb1fa802f92e45f6bad0b37875ff1a6e42354d0cb2feeb76d6cf"
CALICO_IMG_NODE="quay.io/calico/node@sha256:130a90a5b429eae4d9f682e6480e31a907a124d774eda7c1d0272ae897ccc56d"
CALICO_IMG_CNI="quay.io/calico/third-party-cni-plugins@sha256:3e1f07559df83c36cc3ff6db7d288e8893893ea9517434d5d9cf1e326737b6f3"

DEFAULT_RUSTFS_IMAGE="docker.io/rustfs/rustfs@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c"
WORKERD_IMAGE_FILE="${REPO_ROOT}/config/release/workerd-image.txt"
DEFAULT_BUSYBOX_IMAGE="docker.io/library/busybox@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028"
DEFAULT_REGISTRY_IMAGE="docker.io/library/registry@sha256:5899cc96578f6bebce9d7cf8a910ced5f15b42ca5914544d2552ba8e89cfb92a"
GO_BUILDER_IMAGE="golang:1.26.12@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3"
PREV_COMMIT="${PREV_COMMIT:-b022f81}"
STAGER_MISMATCH_COMMIT="${STAGER_MISMATCH_COMMIT:-35b8903}"

RUSTFS_IMAGE="${RUSTFS_IMAGE:-${DEFAULT_RUSTFS_IMAGE}}"
WORKERD_IMAGE="${WORKERD_IMAGE:-}"
BUSYBOX_IMAGE="${BUSYBOX_IMAGE:-${DEFAULT_BUSYBOX_IMAGE}}"
REGISTRY_IMAGE="${REGISTRY_IMAGE:-${DEFAULT_REGISTRY_IMAGE}}"

S3_NS="e2e-s3"
S3_BUCKET="kworkerd-e2e"
S3_CREDS_NS="kworkerd-system"
S3_CREDS_SECRET="e2e-s3-creds"
REGISTRY_NS="e2e-registry"
REGISTRY_HOST="registry.${REGISTRY_NS}.svc.cluster.local:5000"

if [ -z "${CONTAINER_TOOL:-}" ]; then
  if command -v docker >/dev/null 2>&1 && docker info --format '{{.ServerVersion}}' >/dev/null 2>&1 && ! docker --version 2>/dev/null | grep -qi podman; then
    CONTAINER_TOOL="docker"
  elif command -v podman >/dev/null 2>&1; then
    CONTAINER_TOOL="podman"
  elif command -v docker >/dev/null 2>&1; then
    CONTAINER_TOOL="docker"
  else
    echo "FATAL: neither docker nor podman found" >&2
    exit 1
  fi
fi

if [ "${CONTAINER_TOOL}" = "podman" ]; then
  export KIND_EXPERIMENTAL_PROVIDER=podman
  export NETAVARK_FW=iptables
fi

require_cmd() {
  local cmd="$1"
  command -v "${cmd}" >/dev/null 2>&1 || { echo "FATAL: missing required command: ${cmd}" >&2; exit 1; }
}

check_digest_ref() {
  local label="$1"
  local ref="$2"
  if [ "${E2E_REQUIRE_DIGEST}" = "1" ]; then
    case "${ref}" in
      *$'\n'*|*$'\r'*|*[[:space:]]*)
        echo "FATAL: ${label} must not contain whitespace or newlines when E2E_REQUIRE_DIGEST=1" >&2
        exit 1
        ;;
    esac
    if ! printf '%s' "${ref}" | grep -Eq '@sha256:[a-f0-9]{64}$'; then
      echo "FATAL: ${label} must be pinned by @sha256:<64 lowercase hex> when E2E_REQUIRE_DIGEST=1" >&2
      exit 1
    fi
  fi
}

rand_hex() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 12
  else
    python3 -c 'import secrets; print(secrets.token_hex(12))'
  fi
}

PF_PID=""
TMP_DIR=""
cleanup_tmp() {
  if [ -n "${PF_PID}" ]; then
    kill "${PF_PID}" >/dev/null 2>&1 || true
    wait "${PF_PID}" >/dev/null 2>&1 || true
    PF_PID=""
  fi
  if [ -n "${TMP_DIR}" ] && [ -d "${TMP_DIR}" ]; then
    rm -rf "${TMP_DIR}"
    TMP_DIR=""
  fi
}
trap cleanup_tmp EXIT INT TERM

do_down() {
  require_cmd kind
  kind delete cluster --name "${CLUSTER}" >/dev/null 2>&1 || true
  rm -rf "${WORK_DIR}"
  echo "e2e_down=ok cluster=${CLUSTER}"
}

ensure_image() {
  local ref="$1"
  if ! "${CONTAINER_TOOL}" image exists "${ref}" >/dev/null 2>&1; then
    if ! "${CONTAINER_TOOL}" image inspect "${ref}" >/dev/null 2>&1; then
      echo "pulling ${ref}"
      "${CONTAINER_TOOL}" pull -q "${ref}" >/dev/null
    fi
  fi
}

load_and_pin_image() {
  local src_ref="$1"
  local target_repo="$2"
  local target_tag="${target_repo}:e2e"
  local tar_name; tar_name="$(echo "${target_repo}" | tr '/:' '__').tar"
  local tar_path="${TMP_DIR}/${tar_name}"
  local node="${CLUSTER}-control-plane"
  local host_arch; host_arch="$(uname -m)"
  local platform="linux/${host_arch}"
  case "${host_arch}" in
    x86_64) platform="linux/amd64" ;;
    aarch64|arm64) platform="linux/arm64" ;;
  esac

  "${CONTAINER_TOOL}" tag "${src_ref}" "${target_tag}"
  if [ "${CONTAINER_TOOL}" = "docker" ]; then
    # Docker's containerd image store (default on ubuntu-24.04) can export
    # multi-arch index references whose foreign-arch blobs were never pulled,
    # causing `kind load`'s `ctr import --all-platforms` to fail with NotFound.
    if ! "${CONTAINER_TOOL}" save --platform "${platform}" -o "${tar_path}" "${target_tag}" 2>/dev/null; then
      "${CONTAINER_TOOL}" save -o "${tar_path}" "${target_tag}"
    fi
    "${CONTAINER_TOOL}" exec --privileged -i "${node}" \
      ctr --namespace=k8s.io images import --platform "${platform}" --digests --snapshotter=overlayfs - < "${tar_path}" >/dev/null
  else
    "${CONTAINER_TOOL}" save -o "${tar_path}" "${target_tag}"
    kind load image-archive --name "${CLUSTER}" "${tar_path}"
  fi
  rm -f "${tar_path}"

  local digest
  digest="$("${CONTAINER_TOOL}" exec "${node}" ctr -n k8s.io images ls | awk -v n="${target_tag}" '$1==n {print $3}' | head -n 1)"
  if [ -z "${digest}" ]; then
    echo "FATAL: containerd digest not found for ${target_tag}" >&2
    exit 1
  fi
  local pinned="${target_repo}@${digest}"
  "${CONTAINER_TOOL}" exec "${node}" ctr -n k8s.io images tag --force "${target_tag}" "${pinned}" >/dev/null
  echo "${pinned}"
}

create_s3_bucket() {
  local access_key="$1"
  local secret_key="$2"
  local attempt
  local port
  for attempt in 1 2 3 4 5; do
    port="$((19000 + attempt))"
    kubectl -n "${S3_NS}" port-forward --address 127.0.0.1 svc/rustfs "${port}:9000" >/dev/null 2>&1 &
    PF_PID="$!"
    sleep 2
    if E2E_S3_AK="${access_key}" E2E_S3_SK="${secret_key}" python3 -c '
import datetime, hashlib, hmac, os, sys, urllib.request, urllib.error

endpoint = sys.argv[1]
bucket = sys.argv[2]
ak = os.environ["E2E_S3_AK"]
sk = os.environ["E2E_S3_SK"]
region = "us-east-1"
service = "s3"

def sign(key, msg):
    return hmac.new(key, msg.encode("utf-8"), hashlib.sha256).digest()

def s3_req(method, path, query=""):
    now = datetime.datetime.now(datetime.timezone.utc)
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    date_stamp = now.strftime("%Y%m%d")
    host = endpoint.split("://", 1)[1]
    payload_hash = hashlib.sha256(b"").hexdigest()
    canon_hdrs = f"host:{host}\nx-amz-content-sha256:{payload_hash}\nx-amz-date:{amz_date}\n"
    signed_hdrs = "host;x-amz-content-sha256;x-amz-date"
    canon_req = "\n".join([method, path, query, canon_hdrs, signed_hdrs, payload_hash])
    scope = f"{date_stamp}/{region}/{service}/aws4_request"
    sts = "\n".join(["AWS4-HMAC-SHA256", amz_date, scope, hashlib.sha256(canon_req.encode("utf-8")).hexdigest()])
    k = sign(sign(sign(sign(("AWS4" + sk).encode("utf-8"), date_stamp), region), service), "aws4_request")
    sig = hmac.new(k, sts.encode("utf-8"), hashlib.sha256).hexdigest()
    auth = f"AWS4-HMAC-SHA256 Credential={ak}/{scope}, SignedHeaders={signed_hdrs}, Signature={sig}"
    url = endpoint + path + (("?" + query) if query else "")
    req = urllib.request.Request(url, method=method, headers={
        "x-amz-date": amz_date,
        "x-amz-content-sha256": payload_hash,
        "Authorization": auth,
    })
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            return resp.status
    except urllib.error.HTTPError as e:
        return e.code

st = s3_req("PUT", "/" + bucket)
if st not in (200, 204, 409):
    raise SystemExit(f"putbucket status={st}")
st2 = s3_req("GET", "/" + bucket, "list-type=2")
if st2 != 200:
    raise SystemExit(f"listbucket status={st2}")
print(f"s3_bucket_ready=yes put={st} list={st2}")
' "http://127.0.0.1:${port}" "${S3_BUCKET}"; then
      kill "${PF_PID}" >/dev/null 2>&1 || true
      wait "${PF_PID}" >/dev/null 2>&1 || true
      PF_PID=""
      echo "putbucket_ok=yes attempt=${attempt}"
      return 0
    fi
    kill "${PF_PID}" >/dev/null 2>&1 || true
    wait "${PF_PID}" >/dev/null 2>&1 || true
    PF_PID=""
    sleep 2
  done
  echo "FATAL: failed to create S3 bucket ${S3_BUCKET}" >&2
  return 1
}

do_up() {
  require_cmd kind
  require_cmd kubectl
  require_cmd curl
  require_cmd jq
  require_cmd python3
  require_cmd sha256sum
  require_cmd "${CONTAINER_TOOL}"

  if [ -z "${WORKERD_IMAGE}" ]; then
    [ -f "${WORKERD_IMAGE_FILE}" ] && [ ! -L "${WORKERD_IMAGE_FILE}" ] || { echo "FATAL: missing regular file ${WORKERD_IMAGE_FILE}" >&2; exit 1; }
    if LC_ALL=C grep -q $'\r' "${WORKERD_IMAGE_FILE}"; then
      echo "FATAL: ${WORKERD_IMAGE_FILE} must use LF line endings (CR rejected)" >&2
      exit 1
    fi
    local wkd_lines; wkd_lines="$(awk 'END{print NR}' "${WORKERD_IMAGE_FILE}")"
    [ "${wkd_lines}" -eq 1 ] || { echo "FATAL: ${WORKERD_IMAGE_FILE} must contain exactly one line (got ${wkd_lines})" >&2; exit 1; }
    WORKERD_IMAGE="$(cat "${WORKERD_IMAGE_FILE}")"
    [ -n "${WORKERD_IMAGE}" ] && printf '%s' "${WORKERD_IMAGE}" | grep -Eq '^[^[:space:]]+@sha256:[a-f0-9]{64}$' || { echo "FATAL: ${WORKERD_IMAGE_FILE} must contain a digest-pinned image ref" >&2; exit 1; }
  fi
  check_digest_ref "RUSTFS_IMAGE" "${RUSTFS_IMAGE}"
  check_digest_ref "WORKERD_IMAGE" "${WORKERD_IMAGE}"
  check_digest_ref "BUSYBOX_IMAGE" "${BUSYBOX_IMAGE}"
  local prev_available=0
  local mismatch_available=0
  if [ "${E2E_ENABLE_MATRIX}" = "1" ]; then
    require_cmd git
    require_cmd tar
    check_digest_ref "REGISTRY_IMAGE" "${REGISTRY_IMAGE}"
    if git -C "${REPO_ROOT}" cat-file -e "${PREV_COMMIT}^{commit}" 2>/dev/null; then
      prev_available=1
    else
      echo "prev_commit_absent=${PREV_COMMIT} (skipping previous-release upgrade fixture build)"
    fi
    if git -C "${REPO_ROOT}" cat-file -e "${STAGER_MISMATCH_COMMIT}^{commit}" 2>/dev/null; then
      mismatch_available=1
    else
      echo "stager_mismatch_commit_absent=${STAGER_MISMATCH_COMMIT} (skipping stager-mismatch fixture build)"
    fi
  fi

  if kind get clusters 2>/dev/null | grep -qx "${CLUSTER}"; then
    echo "FATAL: cluster ${CLUSTER} already exists; run with --down first" >&2
    exit 1
  fi

  mkdir -p "${WORK_DIR}" "$(dirname "${KUBECONFIG_OUT}")"
  chmod 700 "${WORK_DIR}"
  TMP_DIR="$(mktemp -d "${WORK_DIR}/tmp.XXXXXX")"

  echo "=== creating kind cluster ${CLUSTER} (${CONTAINER_TOOL}) ==="
  # Omit --wait on both docker and podman: disableDefaultCNI keeps the node
  # NotReady until Calico is applied.
  kind create cluster \
    --name "${CLUSTER}" \
    --config "${REPO_ROOT}/hack/e2e/kind-calico.yaml" \
    --kubeconfig "${KUBECONFIG_OUT}"
  chmod 600 "${KUBECONFIG_OUT}"
  export KUBECONFIG="${KUBECONFIG_OUT}"

  local node_name="${CLUSTER}-control-plane"
  local node_ip
  node_ip="$("${CONTAINER_TOOL}" inspect -f '{{with index .NetworkSettings.Networks "kind"}}{{.IPAddress}}{{end}}' "${node_name}")"
  if [ -z "${node_ip}" ]; then
    echo "FATAL: could not resolve control-plane IP for ${node_name}" >&2
    exit 1
  fi
  if [ "${CONTAINER_TOOL}" = "podman" ]; then
    kubectl config set-cluster "kind-${CLUSTER}" --server="https://${node_ip}:6443" >/dev/null
  fi
  echo "node_ip=${node_ip}"

  local ready_ok=0
  local i
  for i in $(seq 1 60); do
    if kubectl get --raw=/readyz >/dev/null 2>&1; then
      echo "apiserver_ready_attempt=${i}"
      ready_ok=1
      break
    fi
    sleep 2
  done
  if [ "${ready_ok}" -ne 1 ]; then
    echo "FATAL: apiserver did not become ready" >&2
    exit 1
  fi

  local adm_flags
  adm_flags="$(kubectl -n kube-system get pod -l component=kube-apiserver -o json | jq -r '.items[0].spec.containers[0].command[]' | grep '^--enable-admission-plugins=' || true)"
  echo "apiserver_admission=${adm_flags}"
  case "${adm_flags}" in
    *NodeRestriction*OwnerReferencesPermissionEnforcement*|*OwnerReferencesPermissionEnforcement*NodeRestriction*) ;;
    *)
      echo "FATAL: expected both NodeRestriction and OwnerReferencesPermissionEnforcement in ${adm_flags}" >&2
      exit 1
      ;;
  esac

  echo "=== installing Calico ${CALICO_VERSION} (digest-pinned, pre-apply patched) ==="
  local calico_file="${TMP_DIR}/calico.yaml"
  curl -fsSL --max-time 60 "${CALICO_URL}" -o "${calico_file}"
  local got_sha
  got_sha="$(sha256sum "${calico_file}" | awk '{print $1}')"
  if [ "${got_sha}" != "${CALICO_SHA256}" ]; then
    echo "FATAL: calico.yaml sha256 mismatch: got ${got_sha}, want ${CALICO_SHA256}" >&2
    exit 1
  fi
  echo "calico_sha256_ok=yes"

  python3 -c '
import sys
path, img_calico, img_node, img_cni = sys.argv[1:5]
s = open(path, encoding="utf-8").read()
repls = [
    ("quay.io/calico/calico:v3.33.1", img_calico),
    ("quay.io/calico/node:v3.33.1", img_node),
    ("quay.io/calico/third-party-cni-plugins:v3.33.1", img_cni),
    ("# - name: CALICO_IPV4POOL_CIDR", "- name: CALICO_IPV4POOL_CIDR"),
    ("#   value: \"192.168.0.0/16\"", "  value: \"10.244.0.0/16\""),
]
for old, new in repls:
    if old not in s:
        raise SystemExit(f"missing expected calico marker: {old}")
    s = s.replace(old, new)
needle = "            - name: FELIX_HEALTHENABLED\n              value: \"true\""
add = (
    needle
    + "\n            - name: FELIX_IGNORELOOSERPF\n              value: \"true\""
    + "\n            - name: FELIX_BPFENABLED\n              value: \"false\""
)
if needle not in s:
    raise SystemExit("missing FELIX_HEALTHENABLED")
s = s.replace(needle, add, 1)
open(path, "w", encoding="utf-8").write(s)
' "${calico_file}" "${CALICO_IMG_CALICO}" "${CALICO_IMG_NODE}" "${CALICO_IMG_CNI}"

  kubectl apply -f "${calico_file}" >/dev/null
  kubectl -n kube-system rollout status daemonset/calico-node --timeout=240s
  kubectl -n kube-system rollout status deployment/calico-kube-controllers --timeout=180s
  kubectl wait --for=condition=Ready node --all --timeout=120s

  local felix_env
  felix_env="$(kubectl -n kube-system get ds calico-node -o json | jq -r '.spec.template.spec.containers[] | select(.name=="calico-node") | .env[] | select(.name | test("CALICO_IPV4POOL_CIDR|FELIX_IGNORELOOSERPF|FELIX_BPFENABLED")) | "\(.name)=\(.value // .valueFrom)"' | tr '\n' ' ')"
  echo "calico_felix_env=${felix_env}"
  local ippool_info
  ippool_info="$(kubectl get ippool -o json | jq -r '.items[] | "\(.metadata.name)=\(.spec.cidr):nat=\(.spec.natOutgoing)"' | tr '\n' ' ')"
  echo "calico_ippool=${ippool_info}"

  echo "=== building and loading images ==="
  "${CONTAINER_TOOL}" build -f "${REPO_ROOT}/Containerfile" --target manager -t ghcr.io/av-elier/kworkerd-manager:e2e "${REPO_ROOT}" >/dev/null
  "${CONTAINER_TOOL}" build -f "${REPO_ROOT}/Containerfile" --target stager -t ghcr.io/av-elier/kworkerd-stager:e2e "${REPO_ROOT}" >/dev/null
  ensure_image "${RUSTFS_IMAGE}"
  ensure_image "${WORKERD_IMAGE}"
  ensure_image "${BUSYBOX_IMAGE}"

  local mgr_pinned; mgr_pinned="$(load_and_pin_image ghcr.io/av-elier/kworkerd-manager:e2e ghcr.io/av-elier/kworkerd-manager)"
  local stg_pinned; stg_pinned="$(load_and_pin_image ghcr.io/av-elier/kworkerd-stager:e2e ghcr.io/av-elier/kworkerd-stager)"
  local rfs_pinned; rfs_pinned="$(load_and_pin_image "${RUSTFS_IMAGE}" docker.io/rustfs/rustfs)"
  local wkd_pinned; wkd_pinned="$(load_and_pin_image "${WORKERD_IMAGE}" docker.io/cloudflare/workerd)"
  local bbx_pinned; bbx_pinned="$(load_and_pin_image "${BUSYBOX_IMAGE}" docker.io/library/busybox)"
  echo "manager_image=${mgr_pinned}"
  echo "stager_image=${stg_pinned}"
  echo "rustfs_image=${rfs_pinned}"
  echo "workerd_image=${wkd_pinned}"
  echo "busybox_image=${bbx_pinned}"

  local reg_pinned=""
  local wkd_v2_pinned=""
  local mgr_prev_pinned=""
  local stg_prev_pinned=""
  local stg_mismatch_pinned=""
  local stub_pinned=""
  if [ "${E2E_ENABLE_MATRIX}" = "1" ]; then
    echo "=== building and loading Step 8.2 matrix images ==="
    ensure_image "${REGISTRY_IMAGE}"
    reg_pinned="$(load_and_pin_image "${REGISTRY_IMAGE}" docker.io/library/registry)"

    local pull_flag="--pull=false"
    if [ -n "${WORKERD_V2_IMAGE:-}" ]; then
      "${CONTAINER_TOOL}" tag "${WORKERD_V2_IMAGE}" docker.io/cloudflare/workerd-v2:e2e
    else
      if [ "${CONTAINER_TOOL}" = "podman" ]; then
        pull_flag="--pull=never"
      fi
      "${CONTAINER_TOOL}" tag "${WORKERD_IMAGE}" kworkerd-workerd-base:e2e
      cat > "${TMP_DIR}/workerd-v2.Containerfile" <<'CF'
FROM kworkerd-workerd-base:e2e
LABEL kcelld.block8.rev="2"
CF
      "${CONTAINER_TOOL}" build "${pull_flag}" -f "${TMP_DIR}/workerd-v2.Containerfile" -t docker.io/cloudflare/workerd-v2:e2e "${TMP_DIR}" >/dev/null
    fi
    wkd_v2_pinned="$(load_and_pin_image docker.io/cloudflare/workerd-v2:e2e docker.io/cloudflare/workerd-v2)"

    if [ "${prev_available}" = "1" ]; then
      local prev_src="${TMP_DIR}/prev-src"
      mkdir -p "${prev_src}"
      git -C "${REPO_ROOT}" archive "${PREV_COMMIT}" | tar -x -C "${prev_src}"
      "${CONTAINER_TOOL}" build -f "${prev_src}/Containerfile" --target manager -t ghcr.io/av-elier/kworkerd-manager-prev:e2e "${prev_src}" >/dev/null
      "${CONTAINER_TOOL}" build -f "${prev_src}/Containerfile" --target stager -t ghcr.io/av-elier/kworkerd-stager-prev:e2e "${prev_src}" >/dev/null
      mgr_prev_pinned="$(load_and_pin_image ghcr.io/av-elier/kworkerd-manager-prev:e2e ghcr.io/av-elier/kworkerd-manager-prev)"
      stg_prev_pinned="$(load_and_pin_image ghcr.io/av-elier/kworkerd-stager-prev:e2e ghcr.io/av-elier/kworkerd-stager-prev)"
      rm -rf "${prev_src}"
    fi
    if [ "${mismatch_available}" = "1" ]; then
      local mm_src="${TMP_DIR}/mismatch-src"
      mkdir -p "${mm_src}"
      git -C "${REPO_ROOT}" archive "${STAGER_MISMATCH_COMMIT}" | tar -x -C "${mm_src}"
      "${CONTAINER_TOOL}" build -f "${mm_src}/Containerfile" --target stager -t ghcr.io/av-elier/kworkerd-stager-mismatch:e2e "${mm_src}" >/dev/null
      stg_mismatch_pinned="$(load_and_pin_image ghcr.io/av-elier/kworkerd-stager-mismatch:e2e ghcr.io/av-elier/kworkerd-stager-mismatch)"
      rm -rf "${mm_src}"
    fi

    local stub_ctx="${TMP_DIR}/stub-ctx"
    mkdir -p "${stub_ctx}"
    cp "${REPO_ROOT}/hack/e2e/stub.go" "${stub_ctx}/stub.go"
    cat > "${stub_ctx}/Containerfile" <<CF
FROM ${GO_BUILDER_IMAGE} AS build
WORKDIR /src
COPY stub.go ./stub.go
RUN CGO_ENABLED=0 GO111MODULE=off go build -trimpath -ldflags "-s -w" -o /out/stub ./stub.go

FROM scratch
COPY --from=build /out/stub /stub
USER 65532:65532
ENTRYPOINT ["/stub"]
CF
    "${CONTAINER_TOOL}" build -f "${stub_ctx}/Containerfile" -t ghcr.io/av-elier/kworkerd-e2e-stub:e2e "${stub_ctx}" >/dev/null
    stub_pinned="$(load_and_pin_image ghcr.io/av-elier/kworkerd-e2e-stub:e2e ghcr.io/av-elier/kworkerd-e2e-stub)"
    rm -rf "${stub_ctx}"

    echo "registry_image=${reg_pinned}"
    echo "workerd_v2_image=${wkd_v2_pinned}"
    echo "manager_prev_image=${mgr_prev_pinned}"
    echo "stager_prev_image=${stg_prev_pinned}"
    echo "stager_mismatch_image=${stg_mismatch_pinned}"
    echo "stub_image=${stub_pinned}"
  fi

  if [ "${E2E_SKIP_MANAGER}" = "1" ]; then
    echo "=== skipping CRDs and manager overlay install (E2E_SKIP_MANAGER=1 for Helm e2e) ==="
  else
  echo "=== installing CRDs ==="
  kubectl kustomize "${REPO_ROOT}/config/crd" | kubectl apply --server-side -f - >/dev/null
  kubectl wait --for=condition=Established crd/clusterstores.kworkerd.io crd/workers.kworkerd.io --timeout=120s
  fi

  echo "=== deploying RustFS S3 emulator ==="
  local s3_access; s3_access="$(rand_hex)"
  local s3_secret; s3_secret="$(rand_hex)"
  local rfs_yaml="${TMP_DIR}/rustfs.yaml"
  cat > "${rfs_yaml}" <<YAML
apiVersion: v1
kind: Namespace
metadata:
  name: ${S3_NS}
  labels:
    kubernetes.io/metadata.name: ${S3_NS}
YAML
  kubectl apply -f "${rfs_yaml}" >/dev/null
  rm -f "${rfs_yaml}"

  # Store RustFS credentials only in a Secret (never literal Deployment env).
  cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Secret
metadata:
  name: e2e-s3
  namespace: ${S3_NS}
type: Opaque
stringData:
  access-key: "${s3_access}"
  secret-key: "${s3_secret}"
YAML

  cat > "${rfs_yaml}" <<YAML
apiVersion: apps/v1
kind: Deployment
metadata:
  name: rustfs
  namespace: ${S3_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: rustfs
  template:
    metadata:
      labels:
        app: rustfs
    spec:
      automountServiceAccountToken: false
      containers:
        - name: rustfs
          image: ${rfs_pinned}
          imagePullPolicy: IfNotPresent
          env:
            - name: RUSTFS_ACCESS_KEY
              valueFrom:
                secretKeyRef:
                  name: e2e-s3
                  key: access-key
            - name: RUSTFS_SECRET_KEY
              valueFrom:
                secretKeyRef:
                  name: e2e-s3
                  key: secret-key
            - name: RUSTFS_ADDRESS
              value: ":9000"
            - name: RUSTFS_REGION
              value: "us-east-1"
          ports:
            - name: s3
              containerPort: 9000
          readinessProbe:
            tcpSocket:
              port: 9000
            initialDelaySeconds: 2
            periodSeconds: 3
          volumeMounts:
            - name: data
              mountPath: /data
      volumes:
        - name: data
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: rustfs
  namespace: ${S3_NS}
spec:
  selector:
    app: rustfs
  ports:
    - name: s3
      port: 9000
      targetPort: 9000
YAML
  kubectl apply -f "${rfs_yaml}" >/dev/null
  rm -f "${rfs_yaml}"
  kubectl -n "${S3_NS}" rollout status deployment/rustfs --timeout=180s
  create_s3_bucket "${s3_access}" "${s3_secret}"

  if [ "${E2E_ENABLE_MATRIX}" = "1" ]; then
    echo "=== deploying in-cluster registry:2 ==="
    local reg_yaml="${TMP_DIR}/registry.yaml"
    cat > "${reg_yaml}" <<YAML
apiVersion: v1
kind: Namespace
metadata:
  name: ${REGISTRY_NS}
  labels:
    kubernetes.io/metadata.name: ${REGISTRY_NS}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: registry
  namespace: ${REGISTRY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: registry
  template:
    metadata:
      labels:
        app: registry
    spec:
      automountServiceAccountToken: false
      containers:
        - name: registry
          image: ${reg_pinned}
          imagePullPolicy: IfNotPresent
          ports:
            - name: http
              containerPort: 5000
          readinessProbe:
            tcpSocket:
              port: 5000
            initialDelaySeconds: 1
            periodSeconds: 2
          volumeMounts:
            - name: data
              mountPath: /var/lib/registry
      volumes:
        - name: data
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: registry
  namespace: ${REGISTRY_NS}
spec:
  selector:
    app: registry
  ports:
    - name: http
      port: 5000
      targetPort: 5000
YAML
    kubectl apply -f "${reg_yaml}" >/dev/null
    rm -f "${reg_yaml}"
    kubectl -n "${REGISTRY_NS}" rollout status deployment/registry --timeout=120s
    local reg_ip
    reg_ip="$(kubectl -n "${REGISTRY_NS}" get svc registry -o jsonpath='{.spec.clusterIP}')"
    if [ -z "${reg_ip}" ]; then
      echo "FATAL: could not resolve ClusterIP for ${REGISTRY_NS}/registry" >&2
      exit 1
    fi
    # Node containerd runs outside CoreDNS, so point hosts.toml at the Service
    # ClusterIP (routed via kube-proxy iptables over plain HTTP).
    "${CONTAINER_TOOL}" exec -i "${node_name}" sh -c "mkdir -p /etc/containerd/certs.d/${REGISTRY_HOST} && cat > /etc/containerd/certs.d/${REGISTRY_HOST}/hosts.toml" <<TOML
[host."http://${reg_ip}:5000"]
  capabilities = ["pull", "resolve"]
TOML
    echo "registry_hosts_toml_ok=yes cluster_ip=${reg_ip}"
  fi

  if [ "${E2E_SKIP_MANAGER}" = "1" ]; then
    echo "=== skipping kustomize manager install (E2E_SKIP_MANAGER=1) ==="
    cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Namespace
metadata:
  name: ${S3_CREDS_NS}
  labels:
    kubernetes.io/metadata.name: ${S3_CREDS_NS}
---
apiVersion: v1
kind: Secret
metadata:
  name: ${S3_CREDS_SECRET}
  namespace: ${S3_CREDS_NS}
type: Opaque
stringData:
  AWS_ACCESS_KEY_ID: "${s3_access}"
  AWS_SECRET_ACCESS_KEY: "${s3_secret}"
YAML
  else
  echo "=== rendering and installing manager overlay ==="
  local overlay="${TMP_DIR}/overlay"
  mkdir -p "${overlay}"
  cp -r "${REPO_ROOT}/config" "${overlay}/config"
  local mgr_digest; mgr_digest="${mgr_pinned#*@}"
  cat > "${overlay}/kustomization.yaml" <<YAML
resources:
  - config
  - config/networkpolicy
images:
  - name: ghcr.io/av-elier/kworkerd-manager
    newTag: e2e
    digest: ${mgr_digest}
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
                args:
                  - --system-namespace=\$(SYSTEM_NAMESPACE)
                  - --workerd-image=\$(WORKERD_IMAGE)
                  - --stager-image=\$(STAGER_IMAGE)
                  - --leader-elect=true
                  - --metrics-bind-address=127.0.0.1:8080
                  - --health-probe-bind-address=:8081
                  - --log-level=info
                  - --allow-http-bucket-endpoints=true
                  - --store-probe-interval=5s
YAML
  if [ "${E2E_ENABLE_MATRIX}" = "1" ]; then
    echo "                  - --allow-http-registry=true" >> "${overlay}/kustomization.yaml"
  fi
  cat >> "${overlay}/kustomization.yaml" <<YAML
                env:
                  - name: SYSTEM_NAMESPACE
                    valueFrom:
                      fieldRef:
                        fieldPath: metadata.namespace
                  - name: WORKERD_IMAGE
                    value: ${wkd_pinned}
                  - name: STAGER_IMAGE
                    value: ${stg_pinned}
  - patch: |-
      apiVersion: networking.k8s.io/v1
      kind: NetworkPolicy
      metadata:
        name: kworkerd-controller
        namespace: kworkerd-controller
      spec:
        ingress: []
        egress:
          - to:
              - ipBlock:
                  cidr: ${node_ip}/32
            ports:
              - protocol: TCP
                port: 6443
          - to:
              - podSelector:
                  matchLabels:
                    k8s-app: kube-dns
                namespaceSelector:
                  matchLabels:
                    kubernetes.io/metadata.name: kube-system
            ports:
              - protocol: UDP
                port: 53
              - protocol: TCP
                port: 53
          - to:
              - podSelector:
                  matchLabels:
                    app: rustfs
                namespaceSelector:
                  matchLabels:
                    kubernetes.io/metadata.name: ${S3_NS}
            ports:
              - protocol: TCP
                port: 9000
          - to:
              - ipBlock:
                  cidr: 0.0.0.0/0
                  except:
                    - 10.0.0.0/8
                    - 172.16.0.0/12
                    - 192.168.0.0/16
                    - 169.254.0.0/16
                    - 100.64.0.0/10
            ports:
              - protocol: TCP
                port: 443
YAML

  local rendered="${TMP_DIR}/rendered.yaml"
  (cd "${overlay}" && kubectl kustomize .) > "${rendered}"
  python3 -c '
import sys
s = open(sys.argv[1], encoding="utf-8").read()
node_ip = sys.argv[2]
for want in [
    f"cidr: {node_ip}/32",
    "port: 6443",
    "k8s-app: kube-dns",
    "app: rustfs",
    "port: 9000",
    "cidr: 0.0.0.0/0",
    "100.64.0.0/10",
    "ingress: []",
]:
    if want not in s:
        raise SystemExit(f"rendered overlay missing NetworkPolicy marker: {want}")
print("manager_netpol_rendered_ok=yes")
' "${rendered}" "${node_ip}"

  kubectl apply --server-side -f "${rendered}" >/dev/null

  # Create credentials Secret in kworkerd-system via stdin (never argv or E2E_ENV_OUT).
  cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Secret
metadata:
  name: ${S3_CREDS_SECRET}
  namespace: ${S3_CREDS_NS}
type: Opaque
stringData:
  AWS_ACCESS_KEY_ID: "${s3_access}"
  AWS_SECRET_ACCESS_KEY: "${s3_secret}"
YAML

  kubectl -n kworkerd-controller rollout status deployment/kworkerd-controller --timeout=180s
  fi

  # Write non-secret metadata only (mode 0600).
  mkdir -p "$(dirname "${E2E_ENV_OUT}")"
  cat > "${E2E_ENV_OUT}" <<ENV
E2E_KUBECONFIG=${KUBECONFIG_OUT}
E2E_S3_ENDPOINT=http://rustfs.${S3_NS}.svc.cluster.local:9000
E2E_S3_BUCKET=${S3_BUCKET}
E2E_S3_REGION=us-east-1
E2E_S3_CREDS_SECRET=${S3_CREDS_SECRET}
E2E_S3_CREDS_NAMESPACE=${S3_CREDS_NS}
E2E_S3_NAMESPACE=${S3_NS}
E2E_PROBE_IMAGE=${bbx_pinned}
E2E_WORKERD_IMAGE=${wkd_pinned}
E2E_STAGER_IMAGE=${stg_pinned}
E2E_MANAGER_IMAGE=${mgr_pinned}
E2E_CONTROL_PLANE_IP=${node_ip}
ENV
  if [ "${E2E_ENABLE_MATRIX}" = "1" ]; then
    cat >> "${E2E_ENV_OUT}" <<ENV
E2E_REGISTRY_HOST=${REGISTRY_HOST}
E2E_REGISTRY_NAMESPACE=${REGISTRY_NS}
E2E_WORKERD_V2_IMAGE=${wkd_v2_pinned}
E2E_MANAGER_PREV_IMAGE=${mgr_prev_pinned}
E2E_STAGER_PREV_IMAGE=${stg_prev_pinned}
E2E_STAGER_MISMATCH_IMAGE=${stg_mismatch_pinned}
E2E_STUB_IMAGE=${stub_pinned}
ENV
  fi
  chmod 600 "${E2E_ENV_OUT}"
  echo "e2e_env_written=${E2E_ENV_OUT}"
  echo "e2e_up=ok cluster=${CLUSTER}"
}

case "${ACTION}" in
  --up) do_up ;;
  --down) do_down ;;
  *)
    echo "usage: $0 <--up [--skip-manager]|--down>" >&2
    exit 2
    ;;
esac
