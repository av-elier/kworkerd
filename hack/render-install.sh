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
#     [--workerd-image-channels <channel>=<ref>[,..]] \
#     [--api-cidr <cidr>[,<cidr>...]] \
#     [--credentials-secret-namespace <dns-1123-ns>] \
#     [--purge-deadline <15s..1h>] \
#     [--registry-ca-configmap <ns/name> [--registry-ca-key <key>]] \
#     [--allowed-bearer-realms <csv>] \
#     [--default-gateway <ns/name> [--default-gateway-section-name <name>]] \
#     [--default-route-domain <fqdn>] \
#     [--default-route-scheme <http|https>] \
#     [--allowed-route-domains <csv>] \
#     [--allowed-route-gateways <csv>] \
#     [--replicas <1..10>] \
#     [--output-dir <dir>]
#
# --api-cidr accepts 1..4 comma-separated canonical IPv4 and/or IPv6 CIDRs
# (for example 10.96.0.1/32, fd00:10:96::1/128, or both). Without it the
# manager NetworkPolicy is OMITTED: its base config/networkpolicy holds the
# RFC 5737 placeholder 192.0.2.0/24, which routes nowhere and would block
# API-server access on any enforcing network plugin, so the default
# install.yaml installs cleanly. With it, config/networkpolicy joins the
# overlay and the placeholder rule is replaced non-positionally (the rule
# is located by its cidr, never by list index); any IPv6 CIDR also appends
# an IPv6 public-bucket egress rule (TCP 443 to ::/0 with the private,
# loopback, link-local, and translation blocks excepted).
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
WORKERD_CHANNELS=""
API_CIDR=""
CREDENTIALS_NS=""
PURGE_DEADLINE=""
REGISTRY_CA_CONFIGMAP=""
REGISTRY_CA_KEY=""
ALLOWED_BEARER_REALMS=""
DEFAULT_GATEWAY=""
DEFAULT_GATEWAY_SECTION=""
DEFAULT_ROUTE_DOMAIN=""
DEFAULT_ROUTE_SCHEME=""
ALLOWED_ROUTE_DOMAINS=""
ALLOWED_ROUTE_GATEWAYS=""
REPLICAS=""
OUTPUT_DIR="${REPO_ROOT}/dist"

SEEN_MGR=0
SEEN_STG=0
SEEN_WKD=0
SEEN_CHANNELS=0
SEEN_CIDR=0
SEEN_CREDS=0
SEEN_PURGE=0
SEEN_REGCM=0
SEEN_REGKEY=0
SEEN_REALMS=0
SEEN_DEF_GW=0
SEEN_DEF_GW_SEC=0
SEEN_DEF_DOMAIN=0
SEEN_DEF_SCHEME=0
SEEN_ALLOW_DOMAINS=0
SEEN_ALLOW_GWS=0
SEEN_REPLICAS=0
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
    --workerd-image-channels)
      [ $# -ge 2 ] || die "--workerd-image-channels requires a value"
      set_once SEEN_CHANNELS WORKERD_CHANNELS "--workerd-image-channels" "$2"
      shift 2
      ;;
    --workerd-image-channels=*)
      set_once SEEN_CHANNELS WORKERD_CHANNELS "--workerd-image-channels" "${1#*=}"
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
    --purge-deadline)
      [ $# -ge 2 ] || die "--purge-deadline requires a value"
      set_once SEEN_PURGE PURGE_DEADLINE "--purge-deadline" "$2"
      shift 2
      ;;
    --purge-deadline=*)
      set_once SEEN_PURGE PURGE_DEADLINE "--purge-deadline" "${1#*=}"
      shift
      ;;
    --registry-ca-configmap)
      [ $# -ge 2 ] || die "--registry-ca-configmap requires a value"
      set_once SEEN_REGCM REGISTRY_CA_CONFIGMAP "--registry-ca-configmap" "$2"
      shift 2
      ;;
    --registry-ca-configmap=*)
      set_once SEEN_REGCM REGISTRY_CA_CONFIGMAP "--registry-ca-configmap" "${1#*=}"
      shift
      ;;
    --registry-ca-key)
      [ $# -ge 2 ] || die "--registry-ca-key requires a value"
      set_once SEEN_REGKEY REGISTRY_CA_KEY "--registry-ca-key" "$2"
      shift 2
      ;;
    --registry-ca-key=*)
      set_once SEEN_REGKEY REGISTRY_CA_KEY "--registry-ca-key" "${1#*=}"
      shift
      ;;
    --allowed-bearer-realms)
      [ $# -ge 2 ] || die "--allowed-bearer-realms requires a value"
      set_once SEEN_REALMS ALLOWED_BEARER_REALMS "--allowed-bearer-realms" "$2"
      shift 2
      ;;
    --allowed-bearer-realms=*)
      set_once SEEN_REALMS ALLOWED_BEARER_REALMS "--allowed-bearer-realms" "${1#*=}"
      shift
      ;;
    --default-gateway)
      [ $# -ge 2 ] || die "--default-gateway requires a value"
      set_once SEEN_DEF_GW DEFAULT_GATEWAY "--default-gateway" "$2"
      shift 2
      ;;
    --default-gateway=*)
      set_once SEEN_DEF_GW DEFAULT_GATEWAY "--default-gateway" "${1#*=}"
      shift
      ;;
    --default-gateway-section-name)
      [ $# -ge 2 ] || die "--default-gateway-section-name requires a value"
      set_once SEEN_DEF_GW_SEC DEFAULT_GATEWAY_SECTION "--default-gateway-section-name" "$2"
      shift 2
      ;;
    --default-gateway-section-name=*)
      set_once SEEN_DEF_GW_SEC DEFAULT_GATEWAY_SECTION "--default-gateway-section-name" "${1#*=}"
      shift
      ;;
    --default-route-domain)
      [ $# -ge 2 ] || die "--default-route-domain requires a value"
      set_once SEEN_DEF_DOMAIN DEFAULT_ROUTE_DOMAIN "--default-route-domain" "$2"
      shift 2
      ;;
    --default-route-domain=*)
      set_once SEEN_DEF_DOMAIN DEFAULT_ROUTE_DOMAIN "--default-route-domain" "${1#*=}"
      shift
      ;;
    --default-route-scheme)
      [ $# -ge 2 ] || die "--default-route-scheme requires a value"
      set_once SEEN_DEF_SCHEME DEFAULT_ROUTE_SCHEME "--default-route-scheme" "$2"
      shift 2
      ;;
    --default-route-scheme=*)
      set_once SEEN_DEF_SCHEME DEFAULT_ROUTE_SCHEME "--default-route-scheme" "${1#*=}"
      shift
      ;;
    --allowed-route-domains)
      [ $# -ge 2 ] || die "--allowed-route-domains requires a value"
      set_once SEEN_ALLOW_DOMAINS ALLOWED_ROUTE_DOMAINS "--allowed-route-domains" "$2"
      shift 2
      ;;
    --allowed-route-domains=*)
      set_once SEEN_ALLOW_DOMAINS ALLOWED_ROUTE_DOMAINS "--allowed-route-domains" "${1#*=}"
      shift
      ;;
    --allowed-route-gateways)
      [ $# -ge 2 ] || die "--allowed-route-gateways requires a value"
      set_once SEEN_ALLOW_GWS ALLOWED_ROUTE_GATEWAYS "--allowed-route-gateways" "$2"
      shift 2
      ;;
    --allowed-route-gateways=*)
      set_once SEEN_ALLOW_GWS ALLOWED_ROUTE_GATEWAYS "--allowed-route-gateways" "${1#*=}"
      shift
      ;;
    --replicas)
      [ $# -ge 2 ] || die "--replicas requires a value"
      set_once SEEN_REPLICAS REPLICAS "--replicas" "$2"
      shift 2
      ;;
    --replicas=*)
      set_once SEEN_REPLICAS REPLICAS "--replicas" "${1#*=}"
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

# --workerd-image-channels: comma-separated <channel>=<digest-ref> pairs
# (max 16). Channel names and duplicates are checked here; each reference
# is then validated by validate_digest_image, exactly like --workerd-image.
if [ "${SEEN_CHANNELS}" -eq 1 ]; then
  check_single_line "--workerd-image-channels" "${WORKERD_CHANNELS}"
  python3 - "${WORKERD_CHANNELS}" "${WORKERD_IMAGE}" <<'PY'
import re, sys, unicodedata
raw, default_stable = sys.argv[1], sys.argv[2]
if any(c.isspace() or unicodedata.category(c) == "Cc" for c in raw):
    raise SystemExit(f"FATAL: --workerd-image-channels contains whitespace or control characters: {raw!r}")
items = raw.split(",")
if len(items) > 16:
    raise SystemExit(f"FATAL: --workerd-image-channels accepts at most 16 entries (got {len(items)})")
name_pat = re.compile(r"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$")
seen = set()
for item in items:
    if item == "":
        raise SystemExit(f"FATAL: --workerd-image-channels has an empty entry: {raw!r}")
    if "=" not in item:
        raise SystemExit(f"FATAL: --workerd-image-channels entry must be <channel>=<digest-ref> (got {item!r})")
    name, ref = item.split("=", 1)
    if not name_pat.fullmatch(name):
        raise SystemExit(f"FATAL: --workerd-image-channels channel name {name!r} must match ^[a-z0-9]([a-z0-9-]{{0,30}}[a-z0-9])?$")
    if name in seen:
        raise SystemExit(f"FATAL: --workerd-image-channels holds duplicate channel {name!r}: {raw!r}")
    seen.add(name)
    if ref == "":
        raise SystemExit(f"FATAL: --workerd-image-channels channel {name!r} has an empty image reference")
    if name == "stable" and default_stable and ref != default_stable:
        raise SystemExit(f"FATAL: --workerd-image-channels stable={ref!r} conflicts with --workerd-image={default_stable!r}")
PY
  IFS=',' read -ra CHANNEL_ENTRIES <<< "${WORKERD_CHANNELS}"
  for entry in "${CHANNEL_ENTRIES[@]}"; do
    validate_digest_image "--workerd-image-channels[${entry%%=*}]" "${entry#*=}"
  done
fi

# --api-cidr: 1..4 comma-separated canonical IPv4/IPv6 CIDRs. Prints the
# address family (v4, v6, or dual) for the install.yaml header note.
API_FAMILY=""
if [ "${SEEN_CIDR}" -eq 1 ]; then
  check_single_line "--api-cidr" "${API_CIDR}"
  API_FAMILY="$(python3 - "${API_CIDR}" <<'PY'
import ipaddress, sys
raw = sys.argv[1]
if raw == "":
    raise SystemExit("FATAL: --api-cidr must not be empty")
items = raw.split(",")
if len(items) > 4:
    raise SystemExit(f"FATAL: --api-cidr accepts at most 4 CIDRs (got {len(items)}): {raw!r}")
cidrs = []
for item in items:
    if item == "":
        raise SystemExit(f"FATAL: --api-cidr has an empty entry (leading, trailing, or double comma): {raw!r}")
    if any(c.isspace() for c in item):
        raise SystemExit(f"FATAL: --api-cidr entry contains whitespace: {item!r}")
    try:
        net = ipaddress.ip_network(item, strict=False)
    except ValueError as exc:
        raise SystemExit(f"FATAL: invalid --api-cidr entry {item!r}: {exc}")
    if net.prefixlen == 0:
        raise SystemExit(f"FATAL: --api-cidr must not cover the whole address space: {item!r}")
    if str(net) in ("192.0.2.0/24", "::/128"):
        raise SystemExit(f"FATAL: --api-cidr must not be placeholder/unspecified {item!r}")
    if str(net) != item:
        raise SystemExit(f"FATAL: --api-cidr entry must be a canonical CIDR without host bits (got {item!r}, want {net})")
    cidrs.append(item)
if len(set(cidrs)) != len(cidrs):
    raise SystemExit(f"FATAL: --api-cidr holds duplicate entries: {raw!r}")
families = {ipaddress.ip_network(c).version for c in cidrs}
print("dual" if len(families) > 1 else ("v6" if families == {6} else "v4"))
PY
)"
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

if [ "${SEEN_PURGE}" -eq 1 ]; then
  check_single_line "--purge-deadline" "${PURGE_DEADLINE}"
  python3 - "${PURGE_DEADLINE}" <<'PY'
from decimal import Decimal, getcontext
import re, sys
# Match Go time.ParseDuration truncation toward zero at nanosecond
# precision. prec 80 (default 28) keeps amount*unit exact for any amount
# of up to 67 significant digits — far beyond any duration inside the
# 15s..1h bound — so int() truncates like Go instead of rounding a
# many-digit product up across a bound.
getcontext().prec = 80
raw = sys.argv[1]
if not re.fullmatch(r"([0-9]+(?:\.[0-9]+)?(?:ns|us|ms|s|m|h))+", raw):
    raise SystemExit(f"FATAL: --purge-deadline must be a Go duration (e.g. 30s, 5m, 1h): {raw!r}")
unit_ns = {
    "ns": Decimal(1),
    "us": Decimal(1_000),
    "ms": Decimal(1_000_000),
    "s": Decimal(1_000_000_000),
    "m": Decimal(60_000_000_000),
    "h": Decimal(3_600_000_000_000),
}
total_ns = 0
for amount, unit in re.findall(r"([0-9]+(?:\.[0-9]+)?)(ns|us|ms|s|m|h)", raw):
    total_ns += int(Decimal(amount) * unit_ns[unit])
if not 15_000_000_000 <= total_ns <= 3_600_000_000_000:
    raise SystemExit(f"FATAL: --purge-deadline must be between 15s and 1h (got {raw!r})")
PY
fi

if [ "${SEEN_REGCM}" -eq 1 ]; then
  check_single_line "--registry-ca-configmap" "${REGISTRY_CA_CONFIGMAP}"
  python3 - "${REGISTRY_CA_CONFIGMAP}" <<'PY'
import re, sys
raw = sys.argv[1]
if any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in raw):
    raise SystemExit(f"FATAL: --registry-ca-configmap contains whitespace or control characters: {raw!r}")
if raw.count("/") != 1:
    raise SystemExit(f"FATAL: --registry-ca-configmap must be <namespace>/<name> (got {raw!r})")
ns, name = raw.split("/")
label = r"[a-z0-9]([-a-z0-9]*[a-z0-9])?"
if not re.fullmatch(label, ns) or len(ns) > 63:
    raise SystemExit(f"FATAL: --registry-ca-configmap namespace {ns!r} is not a DNS-1123 label")
if not re.fullmatch(label + r"(\." + label + r")*", name) or len(name) > 253:
    raise SystemExit(f"FATAL: --registry-ca-configmap name {name!r} is not a DNS-1123 subdomain")
PY
fi

if [ "${SEEN_REGKEY}" -eq 1 ]; then
  check_single_line "--registry-ca-key" "${REGISTRY_CA_KEY}"
  if [ "${SEEN_REGCM}" -ne 1 ]; then
    die "--registry-ca-key requires --registry-ca-configmap"
  fi
  python3 - "${REGISTRY_CA_KEY}" <<'PY'
import re, sys
key = sys.argv[1]
# Match stagercontract.ValidConfigKey: ASCII [-._a-zA-Z0-9]+, <=253, not ".", "..", or ".."-prefixed.
if not (1 <= len(key) <= 253) or not re.fullmatch(r"[-._a-zA-Z0-9]+", key) or key in (".", "..") or key.startswith(".."):
    raise SystemExit(f"FATAL: --registry-ca-key is not a valid ConfigMap key: {key!r}")
PY
fi

if [ "${SEEN_REALMS}" -eq 1 ]; then
  check_single_line "--allowed-bearer-realms" "${ALLOWED_BEARER_REALMS}"
  python3 - "${ALLOWED_BEARER_REALMS}" <<'PY'
import sys
from urllib.parse import urlsplit
raw = sys.argv[1]
if any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in raw):
    raise SystemExit(f"FATAL: --allowed-bearer-realms contains whitespace or control characters: {raw!r}")
if "*" in raw:
    raise SystemExit(f"FATAL: --allowed-bearer-realms must not contain wildcards: {raw!r}")
items = raw.split(",")
if len(items) > 32:
    raise SystemExit(f"FATAL: --allowed-bearer-realms accepts at most 32 entries (got {len(items)})")
for item in items:
    if item == "":
        raise SystemExit(f"FATAL: --allowed-bearer-realms has an empty entry: {raw!r}")
    u = urlsplit(item)
    if u.scheme != "https" or not u.hostname:
        raise SystemExit(f"FATAL: --allowed-bearer-realms entries must be https:// origins with optional path (got {item!r})")
    if u.username is not None or u.password is not None or "@" in u.netloc:
        raise SystemExit(f"FATAL: --allowed-bearer-realms must not contain userinfo (got {item!r})")
    if u.query or u.fragment or "?" in item or "#" in item:
        raise SystemExit(f"FATAL: --allowed-bearer-realms must not contain query or fragment (got {item!r})")
    # Match contract.go ParseAllowedBearerRealms rejecting u.RawPath != "":
    # urlsplit keeps percent-encoding in .path, so any % means an encoded
    # path character (e.g. /a%2Fb) that Go refuses.
    if "%" in u.path:
        raise SystemExit(f"FATAL: --allowed-bearer-realms must not contain percent-encoded path characters (got {item!r})")
    try:
        port = u.port
    except ValueError:
        raise SystemExit(f"FATAL: --allowed-bearer-realms has invalid port (got {item!r})")
    if port is not None and not (1 <= port <= 65535):
        raise SystemExit(f"FATAL: --allowed-bearer-realms port out of range (got {item!r})")
PY
fi

if [ "${SEEN_REPLICAS}" -eq 1 ]; then
  check_single_line "--replicas" "${REPLICAS}"
  if ! printf '%s' "${REPLICAS}" | LC_ALL=C grep -Eq '^([1-9]|10)$'; then
    die "--replicas must be an integer between 1 and 10 (got: ${REPLICAS})"
  fi
fi

# Validate the 6 additive v0.5.0 route flags identically to internal/manager/options.go.
if [ "${SEEN_DEF_GW}" -eq 1 ]; then
  check_single_line "--default-gateway" "${DEFAULT_GATEWAY}"
fi
if [ "${SEEN_DEF_GW_SEC}" -eq 1 ]; then
  check_single_line "--default-gateway-section-name" "${DEFAULT_GATEWAY_SECTION}"
  if [ "${SEEN_DEF_GW}" -ne 1 ] || [ -z "${DEFAULT_GATEWAY}" ]; then
    die "--default-gateway-section-name requires --default-gateway"
  fi
fi
if [ "${SEEN_DEF_DOMAIN}" -eq 1 ]; then
  check_single_line "--default-route-domain" "${DEFAULT_ROUTE_DOMAIN}"
fi
if [ "${SEEN_DEF_SCHEME}" -eq 1 ]; then
  check_single_line "--default-route-scheme" "${DEFAULT_ROUTE_SCHEME}"
fi
if [ "${SEEN_ALLOW_DOMAINS}" -eq 1 ]; then
  check_single_line "--allowed-route-domains" "${ALLOWED_ROUTE_DOMAINS}"
fi
if [ "${SEEN_ALLOW_GWS}" -eq 1 ]; then
  check_single_line "--allowed-route-gateways" "${ALLOWED_ROUTE_GATEWAYS}"
fi
python3 - "${DEFAULT_GATEWAY}" "${DEFAULT_GATEWAY_SECTION}" "${DEFAULT_ROUTE_DOMAIN}" "${DEFAULT_ROUTE_SCHEME}" "${SEEN_DEF_SCHEME}" "${ALLOWED_ROUTE_DOMAINS}" "${ALLOWED_ROUTE_GATEWAYS}" <<'PY'
import re, sys
def_gw, def_sec, def_dom, def_scheme, seen_def_scheme, allow_doms, allow_gws = sys.argv[1:8]
label_re = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
sub_re = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$")
def check_gw(flag, val):
    if any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in val):
        raise SystemExit(f"FATAL: {flag} contains whitespace or control characters: {val!r}")
    if val.count("/") != 1:
        raise SystemExit(f"FATAL: {flag} must be <namespace>/<name> (got {val!r})")
    ns, name = val.split("/")
    if not label_re.fullmatch(ns) or len(ns) > 63:
        raise SystemExit(f"FATAL: {flag} namespace {ns!r} is not a DNS-1123 label")
    if not sub_re.fullmatch(name) or len(name) > 253:
        raise SystemExit(f"FATAL: {flag} name {name!r} is not a DNS-1123 subdomain")
def check_dom(flag, val, max_len):
    if any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in val):
        raise SystemExit(f"FATAL: {flag} contains whitespace or control characters: {val!r}")
    if val.startswith("*.") or val.endswith(".") or "." not in val:
        raise SystemExit(f"FATAL: {flag} must be a lowercase FQDN without leading *. or trailing .: {val!r}")
    if len(val) > max_len:
        raise SystemExit(f"FATAL: {flag} length {len(val)} exceeds maximum {max_len}")
    if not sub_re.fullmatch(val):
        raise SystemExit(f"FATAL: {flag} is not a valid lowercase DNS-1123 subdomain: {val!r}")
    for lbl in val.split("."):
        if len(lbl) > 63 or not label_re.fullmatch(lbl):
            raise SystemExit(f"FATAL: {flag} label {lbl!r} invalid")
if def_gw:
    check_gw("--default-gateway", def_gw)
if def_sec:
    if not sub_re.fullmatch(def_sec) or len(def_sec) > 253:
        raise SystemExit(f"FATAL: --default-gateway-section-name invalid: {def_sec!r}")
if def_dom:
    check_dom("--default-route-domain", def_dom, 189)
if (seen_def_scheme == "1" or def_scheme) and def_scheme not in ("http", "https"):
    raise SystemExit(f"FATAL: --default-route-scheme must be http or https (got {def_scheme!r})")
if allow_doms:
    items = allow_doms.split(",")
    if len(items) > 32 or len(set(items)) != len(items):
        raise SystemExit("FATAL: --allowed-route-domains max 32 unique entries")
    for item in items:
        if not item:
            raise SystemExit("FATAL: --allowed-route-domains has an empty entry")
        check_dom("--allowed-route-domains", item, 253)
if allow_gws:
    items = allow_gws.split(",")
    if len(items) > 32 or len(set(items)) != len(items):
        raise SystemExit("FATAL: --allowed-route-gateways max 32 unique entries")
    for item in items:
        if not item:
            raise SystemExit("FATAL: --allowed-route-gateways has an empty entry")
        check_gw("--allowed-route-gateways", item)
PY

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
# reordering can never silently swap WORKERD_IMAGE / STAGER_IMAGE. The
# NetworkPolicy patch is deliberately NON-positional: the placeholder rule
# is located by its cidr (192.0.2.0/24), never by list index, with a
# stdlib-only indentation scan so no PyYAML dependency is assumed.
mkdir -p "${TMP_DIR}/overlay"
python3 - "${TMP_DIR}/config" "${TMP_DIR}/overlay" "${MANAGER_IMAGE}" "${STAGER_IMAGE}" "${WORKERD_IMAGE}" "${CREDENTIALS_NS}" "${API_CIDR}" "${PURGE_DEADLINE}" "${REGISTRY_CA_CONFIGMAP}" "${REGISTRY_CA_KEY}" "${ALLOWED_BEARER_REALMS}" "${REPLICAS}" "${WORKERD_CHANNELS}" "${DEFAULT_GATEWAY}" "${DEFAULT_GATEWAY_SECTION}" "${DEFAULT_ROUTE_DOMAIN}" "${DEFAULT_ROUTE_SCHEME}" "${ALLOWED_ROUTE_DOMAINS}" "${ALLOWED_ROUTE_GATEWAYS}" <<'PY'
import ipaddress, json, os, re, sys
(cfg_dir, ov_dir, mgr, stg, wkd, creds_ns, api_cidr, purge_deadline,
 reg_cm, reg_key, realms, replicas, channels,
 def_gw, def_sec, def_dom, def_scheme, allow_doms, allow_gws) = sys.argv[1:20]

dep = open(os.path.join(cfg_dir, "manager", "deployment.yaml"), encoding="utf-8").read()
if not re.search(r'^\s*-\s*name:\s*manager\s*$', dep, re.M):
    raise SystemExit("FATAL: deployment.yaml missing container 'manager'")
env_names = re.findall(r'^\s*-\s*name:\s*(SYSTEM_NAMESPACE|WORKERD_IMAGE|STAGER_IMAGE)\s*$', dep, re.M)
if env_names != ["SYSTEM_NAMESPACE", "WORKERD_IMAGE", "STAGER_IMAGE"]:
    raise SystemExit(f"FATAL: unexpected deployment.yaml env order: {env_names}")

ops = [
    {"op": "replace", "path": "/spec/template/spec/containers/0/image", "value": mgr},
    {"op": "replace", "path": "/spec/template/spec/containers/0/env/1/value", "value": wkd},
    {"op": "replace", "path": "/spec/template/spec/containers/0/env/2/value", "value": stg},
]
if replicas:
    ops.append({"op": "replace", "path": "/spec/replicas", "value": int(replicas)})
for flag, value in [
    ("--credentials-secret-namespace", creds_ns),
    ("--purge-deadline", purge_deadline),
    ("--registry-ca-configmap", reg_cm),
    ("--registry-ca-key", reg_key),
    ("--allowed-bearer-realms", realms),
    ("--workerd-image-channels", channels),
    ("--default-gateway", def_gw),
    ("--default-gateway-section-name", def_sec),
    ("--default-route-domain", def_dom),
    ("--default-route-scheme", def_scheme),
    ("--allowed-route-domains", allow_doms),
    ("--allowed-route-gateways", allow_gws),
]:
    if value:
        ops.append({
            "op": "add",
            "path": "/spec/template/spec/containers/0/args/-",
            "value": f"{flag}={value}",
        })
open(os.path.join(ov_dir, "manager-patch.json"), "w", encoding="utf-8", newline="\n").write(json.dumps(ops, indent=2) + "\n")

if api_cidr:
    cidrs = api_cidr.split(",")
    np = open(os.path.join(cfg_dir, "networkpolicy", "networkpolicy.yaml"), encoding="utf-8").read()
    if "k8s-app: kube-dns" not in np:
        raise SystemExit("FATAL: networkpolicy.yaml structure changed; refusing to patch")
    # Locate the egress rules by indentation (no PyYAML assumed): the single
    # 'egress:' key, then the list items that share the indent of the first
    # '- ' line under it. Each rule's cidr keys are matched inside its block.
    lines = np.splitlines()
    egress_at = [i for i, l in enumerate(lines) if re.match(r'^\s+egress:\s*(#.*)?$', l)]
    if len(egress_at) != 1:
        raise SystemExit(f"FATAL: networkpolicy.yaml must hold exactly one 'egress:' key (found {len(egress_at)})")
    start = egress_at[0]
    egress_indent = len(lines[start]) - len(lines[start].lstrip())
    items = []  # (item indent, [line indices of the rule block])
    i = start + 1
    while i < len(lines):
        line = lines[i]
        stripped = line.strip()
        if stripped == "" or stripped.startswith("#"):
            i += 1
            continue
        indent = len(line) - len(line.lstrip())
        if indent <= egress_indent:
            break
        if re.match(r'^\s*-\s', line) and (not items or indent == items[0][0]):
            items.append((indent, [i]))
        elif items:
            items[-1][1].append(i)
        else:
            raise SystemExit(f"FATAL: unexpected content under 'egress:' at line {i + 1}: {line!r}")
        i += 1
    if not items:
        raise SystemExit("FATAL: networkpolicy.yaml holds an empty egress list")
    placeholder = []  # (rule index, occurrences of the placeholder cidr)
    ipv6_public_present = False
    for idx, (_, idxs) in enumerate(items):
        rule_cidrs = []
        for li in idxs:
            m = re.match(r'^\s*cidr:\s*["\']?([^"\'\s#]+)["\']?\s*(#.*)?$', lines[li])
            if m:
                rule_cidrs.append(m.group(1))
        if "192.0.2.0/24" in rule_cidrs:
            placeholder.append((idx, rule_cidrs.count("192.0.2.0/24")))
        if "::/0" in rule_cidrs:
            ipv6_public_present = True
    if len(placeholder) != 1 or placeholder[0][1] != 1:
        raise SystemExit(f"FATAL: networkpolicy.yaml must hold the placeholder cidr 192.0.2.0/24 in exactly one egress rule (found {placeholder})")
    rule_index = placeholder[0][0]
    np_ops = [{
        "op": "replace",
        "path": f"/spec/egress/{rule_index}/to",
        "value": [{"ipBlock": {"cidr": c}} for c in cidrs],
    }]
    if any(ipaddress.ip_network(c).version == 6 for c in cidrs) and not ipv6_public_present:
        np_ops.append({
            "op": "add",
            "path": "/spec/egress/-",
            "value": {
                "to": [{"ipBlock": {"cidr": "::/0", "except": [
                    "::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
                    "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48",
                ]}}],
                "ports": [{"protocol": "TCP", "port": 443}],
            },
        })
    open(os.path.join(ov_dir, "np-patch.json"), "w", encoding="utf-8", newline="\n").write(json.dumps(np_ops, indent=2) + "\n")
PY

{
  echo "apiVersion: kustomize.config.k8s.io/v1beta1"
  echo "kind: Kustomization"
  echo "resources:"
  echo "  - ../config"
  if [ -n "${API_CIDR}" ]; then
    echo "  - ../config/networkpolicy"
  fi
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
  if [ "${SEEN_REPLICAS}" -eq 1 ] && [ "${REPLICAS}" = "1" ]; then
    # A single replica cannot honour minAvailable: 1; drop the budget.
    echo "  - target:"
    echo "      group: policy"
    echo "      version: v1"
    echo "      kind: PodDisruptionBudget"
    echo "      name: kworkerd-controller"
    echo "      namespace: kworkerd-controller"
    echo "    patch: |-"
    echo "      \$patch: delete"
    echo "      apiVersion: policy/v1"
    echo "      kind: PodDisruptionBudget"
    echo "      metadata:"
    echo "        name: kworkerd-controller"
    echo "        namespace: kworkerd-controller"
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

NP_SUFFIX=""
if [ -n "${API_CIDR}" ]; then
  NP_SUFFIX=", NetworkPolicy"
fi

{
  echo "# kworkerd v1alpha1 CRDs (install/upgrade before controller manifests)."
  echo "# Generated by hack/render-install.sh."
  cat "${TMP_DIR}/crds.yaml"
} > "${CRDS_OUT}"

{
  echo "# kworkerd v1alpha1 combined install manifest (CRDs first, then RBAC, namespaces, manager${NP_SUFFIX})."
  echo "# Generated by hack/render-install.sh."
  echo "# Apply with: kubectl apply --server-side -f install.yaml"
  if [ -n "${API_CIDR}" ]; then
    echo "# API-server egress CIDR(s): ${API_CIDR} (manager NetworkPolicy included; the RFC 5737 placeholder is replaced)."
    if [ "${API_FAMILY}" != "v4" ]; then
      echo "# IPv6 is admitted: an extra egress rule allows public buckets on TCP 443 over ::/0"
      echo "# (loopback, private, link-local, and translation blocks excepted)."
    fi
  else
    echo "# The manager NetworkPolicy is OMITTED by default: its base config/networkpolicy holds"
    echo "# the RFC 5737 placeholder 192.0.2.0/24, which routes nowhere and would block"
    echo "# API-server access on any enforcing network plugin, so this manifest installs"
    echo "# cleanly without it. To enforce the egress lockdown, re-render with"
    echo "# --api-cidr <cidr>[,<cidr>...] (1..4 canonical IPv4/IPv6 CIDRs), or apply"
    echo "# config/networkpolicy/ through a kustomize overlay that replaces the placeholder"
    echo "# with your cluster's API-server CIDR."
  fi
  cat "${TMP_DIR}/crds.yaml"
  echo "---"
  cat "${TMP_DIR}/controller.yaml"
} > "${INSTALL_OUT}"

echo "rendered_crds=${CRDS_OUT}"
echo "rendered_install=${INSTALL_OUT}"
