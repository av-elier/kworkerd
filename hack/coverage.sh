#!/usr/bin/env bash
# Runs the full unit and envtest suites with atomic statement coverage and
# enforces MIN_COVERAGE. Pins GOTOOLCHAIN from go.mod so [no test files]
# packages (e.g. cmd/manager at 0.0%) compile and are counted honestly on hosts
# with an older bootstrap Go toolchain.
#
# Environment variables:
#   COVERAGE_OUT         path to write coverage profile (default: temp file cleaned on EXIT)
#   MIN_COVERAGE         minimum total statement coverage % (default: 75.0)
#   ENVTEST_K8S_VERSION  envtest control-plane version (default: 1.28.3 via hack/test.sh)
#   ENVTEST_BIN_DIR      setup-envtest binary cache directory
set -euo pipefail
cd "$(dirname "$0")/.."

go_ver="$(awk '/^go /{print $2; exit}' go.mod | tr -d '\r')"
if [ -z "${go_ver}" ]; then
  echo "FATAL: could not read Go version from go.mod" >&2
  exit 1
fi
export GOTOOLCHAIN="go${go_ver}"

MIN_COVERAGE="${MIN_COVERAGE:-75.0}"
OUT="${COVERAGE_OUT:-}"
TEMP_OUT=""
cleanup() {
  if [ -n "${TEMP_OUT}" ] && [ -f "${TEMP_OUT}" ]; then
    rm -f "${TEMP_OUT}"
  fi
}
trap cleanup EXIT

if [ -z "${OUT}" ]; then
  TEMP_OUT="$(mktemp "${TMPDIR:-/tmp}/kworkerd-cover.XXXXXX.out")"
  OUT="${TEMP_OUT}"
fi

./hack/test.sh -covermode=atomic -coverprofile="${OUT}"

summary="$(go tool cover -func="${OUT}")"
total_line="$(printf '%s\n' "${summary}" | tail -n 1)"
total_pct="$(printf '%s\n' "${total_line}" | awk '{gsub(/%/, "", $NF); print $NF}')"
if [ -z "${total_pct}" ]; then
  echo "FATAL: could not parse total coverage from: ${total_line}" >&2
  exit 1
fi

echo "coverage_total=${total_pct}% min_coverage=${MIN_COVERAGE}%"
LC_ALL=C awk -v got="${total_pct}" -v min="${MIN_COVERAGE}" 'BEGIN {
  if (got + 0 < min + 0) {
    printf("FAIL: coverage %.1f%% is below MIN_COVERAGE %.1f%%\n", got + 0, min + 0) > "/dev/stderr"
    exit 1
  }
}'
echo "coverage_gate=ok"
