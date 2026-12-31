#!/usr/bin/env bash
# Offline security & input-validation guard test for
# .github/workflows/preview-worker.yml.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WF="${REPO_ROOT}/.github/workflows/preview-worker.yml"

die() { echo "FAIL: $*" >&2; exit 1; }

[ -f "${WF}" ] || die "missing ${WF}"

# 1. Static workflow security invariants.
if grep -vE '^\s*#' "${WF}" | grep -q 'pull_request_target'; then
  die "preview-worker.yml must never use pull_request_target"
fi
if [ "$(grep -c 'cancel-in-progress: false' "${WF}")" -lt 2 ]; then
  die "deploy-preview and cleanup-preview must both set cancel-in-progress: false"
fi
if [ "$(grep -c "is_fork == 'false'" "${WF}")" -lt 6 ]; then
  die "expected is_fork == 'false' guard on checkout, build, stage, upload, push-ghcr, deploy-preview, and cleanup-preview"
fi
verify_line="$(grep -n 'sha256sum -c SHA256SUMS' "${WF}" | tail -n 1 | cut -d: -f1)"
login_line="$(grep -n 'docker/login-action@' "${WF}" | head -n 1 | cut -d: -f1)"
if [ -z "${verify_line}" ] || [ -z "${login_line}" ] || [ "${verify_line}" -ge "${login_line}" ]; then
  die "SHA256SUMS verification (line ${verify_line}) must precede docker/login-action (line ${login_line})"
fi
if ! grep -q 'if \[ "${ready}" != "True" \] || \[ -z "${preview_url}" \]; then' "${WF}"; then
  die "deploy-preview must fail closed unless ready == True AND preview_url is non-empty"
fi
while IFS= read -r line; do
  if ! printf '%s' "${line}" | grep -Eq 'uses: [A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+@[a-f0-9]{40}( #|$)'; then
    die "unpinned GitHub Action reference: ${line}"
  fi
done < <(grep -E '^\s*-?\s*uses:\s*' "${WF}")

# 2. Extract VALIDATION BLOCK verbatim and exercise valid + hostile matrices.
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT
awk '/# === VALIDATION BLOCK START ===/{flag=1; next} /# === VALIDATION BLOCK END ===/{flag=0} flag' "${WF}" \
  | sed 's/^          //' > "${WORK_DIR}/validate.sh"
[ -s "${WORK_DIR}/validate.sh" ] || die "failed to extract VALIDATION BLOCK"
bash -n "${WORK_DIR}/validate.sh"

run_case() {
  local expect="$1" label="$2"
  shift 2
  set +e
  (
    set -euo pipefail
    export INPUT_IMAGE="ghcr.io/acme/my-worker"
    export INPUT_NAMESPACE="pr-previews"
    export INPUT_WORKER_PREFIX="app"
    export INPUT_TTL_HOURS="48"
    export INPUT_ACTION="deploy"
    export INPUT_CONTEXT="."
    export INPUT_BUNDLE_DIR="dist"
    export INPUT_DOCKERFILE="Containerfile"
    export INPUT_STORE_REF=""
    export INPUT_ROUTE_DOMAIN=""
    export INPUT_GATEWAY_REF=""
    export INPUT_GATEWAY_SECTION=""
    export INPUT_WAIT_TIMEOUT="180"
    export EVENT_NAME="pull_request"
    export PR_NUMBER="42"
    export HEAD_REPO="acme/my-worker"
    export BASE_REPO="acme/my-worker"
    export COMMIT_SHA="0123456789abcdef0123456789abcdef01234567"
    for kv in "$@"; do
      export "${kv}"
    done
    # shellcheck disable=SC1090
    . "${WORK_DIR}/validate.sh"
    printf 'IS_FORK=%s WORKER_NAME=%s\n' "${IS_FORK}" "${WORKER_NAME}"
  ) > "${WORK_DIR}/out.txt" 2>&1
  local rc=$?
  set -e
  if [ "${expect}" = "ok" ] && [ "${rc}" -ne 0 ]; then
    die "valid case '${label}' failed (rc=${rc}): $(cat "${WORK_DIR}/out.txt")"
  fi
  if [ "${expect}" = "fail" ] && [ "${rc}" -eq 0 ]; then
    die "hostile case '${label}' was accepted: $(cat "${WORK_DIR}/out.txt")"
  fi
}

run_case ok "default deploy"
grep -q 'IS_FORK=false WORKER_NAME=app-pr-42' "${WORK_DIR}/out.txt" || die "unexpected default outputs"

run_case ok "fork detected" HEAD_REPO="stranger/my-worker"
grep -q 'IS_FORK=true' "${WORK_DIR}/out.txt" || die "fork was not flagged IS_FORK=true"

run_case ok "deleted or null head repo fails closed as fork" HEAD_REPO=""
grep -q 'IS_FORK=true' "${WORK_DIR}/out.txt" || die "empty HEAD_REPO was not flagged IS_FORK=true"

# 3. Verify sticky-comment URL guard rejects multiline and non-http(s) URLs.
COMMENT_URL_RE="$(grep -oE 'r"https\?://[^"]+"' "${WF}" | head -n 1 | sed 's/^r"\(.*\)"$/\1/')"
[ -n "${COMMENT_URL_RE}" ] || die "missing sticky-comment URL regex in preview-worker.yml"
python3 - "${COMMENT_URL_RE}" <<'PY'
import re, sys
pat = re.compile(sys.argv[1])
assert pat.fullmatch("https://app-pr-42.workers.example.com"), "valid https rejected"
assert pat.fullmatch("http://app-pr-42.workers.example.com/api"), "valid http rejected"
for bad in [
    "javascript:alert(1)",
    "https://a.example.com\nInjected line",
    "https://a.example.com\r\nInjected",
    "https://a.example.com`backtick`",
    "https://a.example.com\\escape",
    "https://a.example.com<script>",
    "ftp://a.example.com",
]:
    assert not pat.fullmatch(bad), f"bad URL accepted: {bad!r}"
PY

run_case ok "explicit route and gateway" \
  INPUT_ROUTE_DOMAIN="preview.example.com" \
  INPUT_GATEWAY_REF="gateway-system/shared" \
  INPUT_GATEWAY_SECTION="https" \
  INPUT_STORE_REF="prod.store"

run_case fail "image with tag" INPUT_IMAGE="ghcr.io/acme/my-worker:latest"
run_case fail "non-ghcr image" INPUT_IMAGE="docker.io/acme/my-worker"
run_case fail "path traversal bundle_dir" INPUT_BUNDLE_DIR="../secrets"
run_case fail "absolute dockerfile" INPUT_DOCKERFILE="/etc/passwd"
run_case fail "newline in store_ref" $'INPUT_STORE_REF=ok\nevil'
run_case fail "ttl_hours zero" INPUT_TTL_HOURS="0"
run_case fail "ttl_hours > 720" INPUT_TTL_HOURS="721"
run_case fail "ttl_hours alpha" INPUT_TTL_HOURS="48h"
run_case fail "bad action" INPUT_ACTION="apply"
run_case fail "gateway section without ref" INPUT_GATEWAY_SECTION="https"
run_case fail "gateway ref missing slash" INPUT_GATEWAY_REF="shared"
run_case fail "route_domain wildcard" INPUT_ROUTE_DOMAIN="*.preview.example.com"
run_case fail "worker_prefix too long" INPUT_WORKER_PREFIX="abcdefghijklmnopqrstuvwxyz0123456789abc"
run_case fail "pr number non-digit" PR_NUMBER="42;id"
run_case fail "bad commit sha" COMMIT_SHA="main"

echo "PASS: preview-worker.yml security and validation guards passed"
