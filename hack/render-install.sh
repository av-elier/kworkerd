#!/usr/bin/env bash
# Renders crds.yaml and combined CRDs-first install.yaml from config/crd and
# config/ using verified JSON 6902 patches (preserving unkeyed egress/args
# lists and never leaking :dev tags).
#
# Usage:
#   hack/render-install.sh \
#     --manager-image ghcr.io/av-elier/kworkerd-manager@sha256:<64-hex> \
#     --stager-image ghcr.io/av-elier/kworkerd-stager@sha256:<64-hex> \
#     [--workerd-image docker.io/cloudflare/workerd@sha256:<64-hex>] \
#     [--api-cidr <ipv4/prefix>] \
#     [--credentials-secret-namespace <dns-1123-ns>] \
#     [--output-dir <dir>]
#
# Tool selection:
#   REQUIRE_PINNED_KUSTOMIZE=1 enforces kustomize v5.8.3 and ignores
#   ALLOW_AMBIENT_KUSTOMIZE and KUSTOMIZE_CMD (always set in release.yml).
#   Local dev/tests without kustomize v5.8.3 may set ALLOW_AMBIENT_KUSTOMIZE=1
#   to fall back to kubectl kustomize.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PINNED_KUSTOMIZE_VERSION="v5.8.3"

MANAGER_IMAGE=""
STAGER_IMAGE=""
WORKERD_IMAGE=""
API_CIDR=""
CREDENTIALS_NS=""
OUTPUT_DIR="${REPO_ROOT}/dist"

SEEN_MGR=0
SEEN_STG=0
SEEN_WKD=0
SEEN_CIDR=0
SEEN_CREDS=0
SEEN_OUT=0

die() {
  echo "FATAL: $*" >&2
  exit 1
}

set_once() {
  local seen_var="$1"
  local dest_var="$2"
  local flag="$3"
  local val="$4"
  if [ "${!seen_var}" -eq 1 ]; then
    die "duplicate flag: ${flag}"
  fi
  printf -v "${seen_var}" '%s' "1"
  printf -v "${dest_var}" '%s' "${val}"
}

while [ $# -gt 0 ]; do
  case "$1" in
    --manager-image)
      [ $# -ge 2 ] || die "--manager-image requires a value"
      set_once SEEN_MGR MANAGER_IMAGE "--manager-image" "$2"
      shift 2
      ;;
    --manager-image=*)
      set_once SEEN_MGR MANAGER_IMAGE "--manager-image" "${1#*=}"
      shift
      ;;
    --stager-image)
      [ $# -ge 2 ] || die "--stager-image requires a value"
      set_once SEEN_STG STAGER_IMAGE "--stager-image" "$2"
      shift 2
      ;;
    --stager-image=*)
      set_once SEEN_STG STAGER_IMAGE "--stager-image" "${1#*=}"
      shift
      ;;
    --workerd-image)
      [ $# -ge 2 ] || die "--workerd-image requires a value"
      set_once SEEN_WKD WORKERD_IMAGE "--workerd-image" "$2"
      shift 2
      ;;
    --workerd-image=*)
      set_once SEEN_WKD WORKERD_IMAGE "--workerd-image" "${1#*=}"
      shift
      ;;
    --api-cidr)
      [ $# -ge 2 ] || die "--api-cidr requires a value"
      set_once SEEN_CIDR API_CIDR "--api-cidr" "$2"
      shift 2
      ;;
    --api-cidr=*)
      set_once SEEN_CIDR API_CIDR "--api-cidr" "${1#*=}"
      shift
      ;;
    --credentials-secret-namespace)
      [ $# -ge 2 ] || die "--credentials-secret-namespace requires a value"
      set_once SEEN_CREDS CREDENTIALS_NS "--credentials-secret-namespace" "$2"
      shift 2
      ;;
    --credentials-secret-namespace=*)
      set_once SEEN_CREDS CREDENTIALS_NS "--credentials-secret-namespace" "${1#*=}"
      shift
      ;;
    --output-dir)
      [ $# -ge 2 ] || die "--output-dir requires a value"
      set_once SEEN_OUT OUTPUT_DIR "--output-dir" "$2"
      shift 2
      ;;
    --output-dir=*)
      set_once SEEN_OUT OUTPUT_DIR "--output-dir" "${1#*=}"
      shift
      ;;
    *)
      die "unknown argument: $1"
      ;;
  esac
done

check_single_line() {
  local label="$1"
  local val="$2"
  case "${val}" in
    *$'\n'*|*$'\r'*) die "${label} must be a single line" ;;
  esac
}

validate_digest_image() {
  local label="$1"
  local val="$2"
  check_single_line "${label}" "${val}"
  if [ -z "${val}" ]; then
    die "${label} is required"
  fi
  python3 - "${label}" "${val}" <<'PY'
import re, sys
label, ref = sys.argv[1:3]
if any(c.isspace() for c in ref) or "\x00" in ref:
    raise SystemExit(f"FATAL: {label} contains whitespace or NUL: {ref!r}")
if ref.count("@sha256:") != 1:
    raise SystemExit(f"FATAL: {label} must contain exactly one @sha256: digest: {ref!r}")
name, digest = ref.split("@sha256:", 1)
if not re.fullmatch(r"[a-f0-9]{64}", digest):
    raise SystemExit(f"FATAL: {label} digest must be 64 lowercase hex chars: {ref!r}")
# Require explicit registry host (contains '/') matching options.go grammar.
if "/" not in name:
    raise SystemExit(f"FATAL: {label} must include registry host and repository path: {ref!r}")
host, rest = name.split("/", 1)
host_m = re.fullmatch(r"([a-zA-Z0-9](?:[a-zA-Z0-9.-]*[a-zA-Z0-9])?)(?::([0-9]+))?", host)
if not host_m or ".." in host:
    raise SystemExit(f"FATAL: {label} has invalid registry host: {ref!r}")
if host_m.group(2) is not None:
    port = int(host_m.group(2))
    if port < 1 or port > 65535:
        raise SystemExit(f"FATAL: {label} port out of range 1..65535: {ref!r}")
# Optional :tag only on the final path component.
tag_pat = re.compile(r"^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$")
if ":" in rest:
    repo_path, tag = rest.rsplit(":", 1)
    if ":" in repo_path or not tag_pat.fullmatch(tag):
        raise SystemExit(f"FATAL: {label} has invalid tag syntax: {ref!r}")
else:
    repo_path = rest
seg_pat = re.compile(r"^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$")
for seg in repo_path.split("/"):
    if not seg or not seg_pat.fullmatch(seg):
        raise SystemExit(f"FATAL: {label} has invalid repository path segment {seg!r}: {ref!r}")
PY
}

if [ -z "${WORKERD_IMAGE}" ]; then
  WORKERD_FILE="${REPO_ROOT}/config/release/workerd-image.txt"
  [ -f "${WORKERD_FILE}" ] && [ ! -L "${WORKERD_FILE}" ] || die "missing regular file ${WORKERD_FILE}"
  line_count="$(awk 'END{print NR}' "${WORKERD_FILE}")"
  [ "${line_count}" -eq 1 ] || die "${WORKERD_FILE} must contain exactly one line (got ${line_count})"
  WORKERD_IMAGE="$(tr -d '\r' < "${WORKERD_FILE}")"
fi

validate_digest_image "--manager-image" "${MANAGER_IMAGE}"
validate_digest_image "--stager-image" "${STAGER_IMAGE}"
validate_digest_image "--workerd-image" "${WORKERD_IMAGE}"

if [ -n "${API_CIDR}" ]; then
  check_single_line "--api-cidr" "${API_CIDR}"
  python3 - "${API_CIDR}" <<'PY'
import ipaddress, sys
raw = sys.argv[1]
try:
    net = ipaddress.ip_network(raw, strict=False)
except ValueError as exc:
    raise SystemExit(f"FATAL: invalid --api-cidr {raw!r}: {exc}")
if net.version != 4:
    raise SystemExit(f"FATAL: --api-cidr must be IPv4 until NetworkPolicy supports IPv6 (got {raw!r})")
if net.prefixlen == 0:
    raise SystemExit(f"FATAL: --api-cidr must not be {raw!r}")
if str(net) != raw:
    raise SystemExit(f"FATAL: --api-cidr must be canonical network CIDR (got {raw!r}, want {net})")
PY
fi

if [ -n "${CREDENTIALS_NS}" ]; then
  check_single_line "--credentials-secret-namespace" "${CREDENTIALS_NS}"
  if [ "${#CREDENTIALS_NS}" -gt 63 ]; then
    die "--credentials-secret-namespace exceeds 63 characters"
  fi
  if ! printf '%s' "${CREDENTIALS_NS}" | grep -Eq '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'; then
    die "--credentials-secret-namespace must be a DNS-1123 label (got: ${CREDENTIALS_NS})"
  fi
  if [ "${CREDENTIALS_NS}" = "kworkerd-controller" ]; then
    die "--credentials-secret-namespace must not equal kworkerd-controller"
  fi
fi

REQUIRE_PINNED="${REQUIRE_PINNED_KUSTOMIZE:-0}"
KUST_MODE=""
KUST_BIN=""
if [ "${REQUIRE_PINNED}" = "1" ]; then
  command -v kustomize >/dev/null 2>&1 || die "REQUIRE_PINNED_KUSTOMIZE=1 requires kustomize ${PINNED_KUSTOMIZE_VERSION} on PATH"
  got_ver="$(kustomize version 2>/dev/null | head -n 1 | tr -d '\r' || true)"
  if ! printf '%s' "${got_ver}" | grep -Eq '(^|[^0-9A-Za-z])v5\.8\.3([^0-9.]|$)'; then
    die "REQUIRE_PINNED_KUSTOMIZE=1 requires kustomize ${PINNED_KUSTOMIZE_VERSION}, got: ${got_ver}"
  fi
  KUST_MODE="kustomize"
  KUST_BIN="kustomize"
elif [ -n "${KUSTOMIZE_CMD:-}" ]; then
  KUST_MODE="custom"
  KUST_BIN="${KUSTOMIZE_CMD}"
elif command -v kustomize >/dev/null 2>&1; then
  KUST_MODE="kustomize"
  KUST_BIN="kustomize"
elif [ "${ALLOW_AMBIENT_KUSTOMIZE:-0}" = "1" ] && command -v kubectl >/dev/null 2>&1; then
  KUST_MODE="kubectl"
  KUST_BIN="kubectl"
else
  die "kustomize ${PINNED_KUSTOMIZE_VERSION} not found (for local dev, set ALLOW_AMBIENT_KUSTOMIZE=1 to use kubectl kustomize)"
fi

run_kustomize() {
  local dir="$1"
  case "${KUST_MODE}" in
    kustomize) "${KUST_BIN}" build "${dir}" ;;
    kubectl) "${KUST_BIN}" kustomize "${dir}" ;;
    custom) "${KUST_BIN}" build "${dir}" ;;
  esac
}

TMP_DIR="$(mktemp -d)"
cleanup() {
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT INT TERM

cp -R "${REPO_ROOT}/api" "${TMP_DIR}/api"
cp -R "${REPO_ROOT}/config" "${TMP_DIR}/config"

# Verify positional patch indices against the copied base manifests so base
# reordering can never silently swap WORKERD_IMAGE / STAGER_IMAGE or drop rules.
mkdir -p "${TMP_DIR}/overlay"
python3 - "${TMP_DIR}/config" "${TMP_DIR}/overlay" "${MANAGER_IMAGE}" "${STAGER_IMAGE}" "${WORKERD_IMAGE}" "${CREDENTIALS_NS}" "${API_CIDR}" <<'PY'
import json, os, re, sys
cfg_dir, ov_dir, mgr, stg, wkd, creds_ns, api_cidr = sys.argv[1:8]

dep = open(os.path.join(cfg_dir, "manager", "deployment.yaml"), encoding="utf-8").read()
if not re.search(r'^\s*-\s*name:\s*manager\s*$', dep, re.M):
    raise SystemExit("FATAL: deployment.yaml missing container 'manager'")
env_names = re.findall(r'^\s*-\s*name:\s*(SYSTEM_NAMESPACE|WORKERD_IMAGE|STAGER_IMAGE)\s*$', dep, re.M)
if env_names != ["SYSTEM_NAMESPACE", "WORKERD_IMAGE", "STAGER_IMAGE"]:
    raise SystemExit(f"FATAL: unexpected deployment.yaml env order: {env_names}")

np = open(os.path.join(cfg_dir, "manager", "networkpolicy.yaml"), encoding="utf-8").read()
if "cidr: 192.0.2.0/24" not in np or "k8s-app: kube-dns" not in np:
    raise SystemExit("FATAL: networkpolicy.yaml structure changed; refusing positional JSON patch")

ops = [
    {"op": "replace", "path": "/spec/template/spec/containers/0/image", "value": mgr},
    {"op": "replace", "path": "/spec/template/spec/containers/0/env/1/value", "value": wkd},
    {"op": "replace", "path": "/spec/template/spec/containers/0/env/2/value", "value": stg},
]
if creds_ns:
    ops.append({
        "op": "add",
        "path": "/spec/template/spec/containers/0/args/-",
        "value": f"--credentials-secret-namespace={creds_ns}",
    })
open(os.path.join(ov_dir, "manager-patch.json"), "w", encoding="utf-8", newline="\n").write(json.dumps(ops, indent=2) + "\n")

if api_cidr:
    np_ops = [{"op": "replace", "path": "/spec/egress/0/to/0/ipBlock/cidr", "value": api_cidr}]
    open(os.path.join(ov_dir, "np-patch.json"), "w", encoding="utf-8", newline="\n").write(json.dumps(np_ops, indent=2) + "\n")
PY

{
  echo "apiVersion: kustomize.config.k8s.io/v1beta1"
  echo "kind: Kustomization"
  echo "resources:"
  echo "  - ../config"
  echo "patches:"
  echo "  - target:"
  echo "      group: apps"
  echo "      version: v1"
  echo "      kind: Deployment"
  echo "      name: kworkerd-controller"
  echo "      namespace: kworkerd-controller"
  echo "    path: manager-patch.json"
  if [ -n "${API_CIDR}" ]; then
    echo "  - target:"
    echo "      group: networking.k8s.io"
    echo "      version: v1"
    echo "      kind: NetworkPolicy"
    echo "      name: kworkerd-controller"
    echo "      namespace: kworkerd-controller"
    echo "    path: np-patch.json"
  fi
} > "${TMP_DIR}/overlay/kustomization.yaml"

mkdir -p "${OUTPUT_DIR}"
CRDS_OUT="${OUTPUT_DIR}/crds.yaml"
INSTALL_OUT="${OUTPUT_DIR}/install.yaml"

run_kustomize "${TMP_DIR}/config/crd" > "${TMP_DIR}/crds.yaml"
run_kustomize "${TMP_DIR}/overlay" > "${TMP_DIR}/controller.yaml"

if LC_ALL=C grep -qE '(^|\s)(image|value):.*:dev([[:space:]]|$)' "${TMP_DIR}/controller.yaml"; then
  die "rendered output still contains a mutable :dev image reference"
fi

API_CIDR_NOTE="192.0.2.0/24 (RFC 5737 placeholder — MUST be replaced with your cluster API server CIDR before use)"
if [ -n "${API_CIDR}" ]; then
  API_CIDR_NOTE="${API_CIDR}"
fi

{
  echo "# kworkerd v1alpha1 CRDs (install/upgrade before controller manifests)."
  echo "# Generated by hack/render-install.sh."
  cat "${TMP_DIR}/crds.yaml"
} > "${CRDS_OUT}"

{
  echo "# kworkerd v1alpha1 combined install manifest (CRDs first, then RBAC, namespaces, manager, NetworkPolicy)."
  echo "# Generated by hack/render-install.sh."
  echo "# Apply with: kubectl apply --server-side -f install.yaml"
  echo "# API-server egress CIDR: ${API_CIDR_NOTE}"
  cat "${TMP_DIR}/crds.yaml"
  echo "---"
  cat "${TMP_DIR}/controller.yaml"
} > "${INSTALL_OUT}"

echo "rendered_crds=${CRDS_OUT}"
echo "rendered_install=${INSTALL_OUT}"
