#!/usr/bin/env bash
# Runs the full live kind + Calico e2e suite (Steps 8.1 + 8.2) in two passes
# (with Pass 2 executed per-test and pre-teardown manager logs saved outside
# WORK_DIR), probes manager /metrics over loopback port-forward, and always
# tears down the ephemeral cluster on exit.
set -euo pipefail
cd "$(dirname "$0")/.."

CLUSTER="${CLUSTER:-kcelld-e2e}"
WORK_DIR="${WORK_DIR:-/tmp/${CLUSTER}}"
KUBECONFIG_OUT="${KUBECONFIG_OUT:-${WORK_DIR}/kubeconfig}"
E2E_ENV_OUT="${E2E_ENV_OUT:-${WORK_DIR}/e2e.env}"
E2E_LOG_DIR="${E2E_LOG_DIR:-${WORK_DIR}-logs}"
E2E_ENABLE_MATRIX="${E2E_ENABLE_MATRIX:-1}"
E2E_MODE="${E2E_MODE:-core}"
if [ "${1:-}" = "--helm" ]; then
  E2E_MODE="helm"
fi

python3 - "${WORK_DIR}" "${E2E_LOG_DIR}" <<'PY'
import os, sys
work = os.path.realpath(sys.argv[1])
log = os.path.realpath(sys.argv[2])
try:
    common = os.path.commonpath([work, log])
except ValueError:
    common = ""
if common == work:
    raise SystemExit(f"FATAL: E2E_LOG_DIR ({sys.argv[2]}) resolves inside WORK_DIR ({sys.argv[1]})")
PY
mkdir -p -m 0700 "${E2E_LOG_DIR}"
export CLUSTER WORK_DIR KUBECONFIG_OUT E2E_ENV_OUT E2E_LOG_DIR E2E_ENABLE_MATRIX

PASS1_RE='^(TestE2EBaselineInlineHappyPath|TestE2EClusterNetworkPolicyAndAdmission|TestE2EOCIAndORASBundles|TestE2ESecretRotationAndEnvInspection|TestE2EHTTPIngressFromAndDefaultDenyEgress|TestE2EScaleSuspendHPAAndGitOps|TestE2EPurgeLifecycleAndErrors|TestE2EWorkerdCrashLoop|TestE2EV030FeaturesAndObservability|TestE2EValidatingAdmissionPolicy|TestE2ERouteFailClosedWithoutCRDs|TestE2ECLIDevLoop|TestE2EGCSRequiresCloudAccount)$'
PASS2_TESTS=(
  TestE2ECustomCAAndOTEL
  TestE2ESilentStoreLatencyBound
  TestE2EPurgeJobFailedAndRetry
  TestE2ELeaderFailoverDuringReconcile
  TestE2EWorkerdUpgradeAndDOContinuity
  TestE2EStagerMismatchAndImagePullBackOff
  TestE2EManagerUpgradeFromPrev
  TestE2EV030WorkerdChannels
  TestE2EStoreUIDPinningAndUpgrade
  TestE2EFleetRolloutGate
  TestE2ERouteHTTPRouteAndURL
  TestE2ELifecycleTTLPurge
)

pf_pid=""
cleanup_pf() {
  if [ -n "${pf_pid}" ]; then
    kill "${pf_pid}" >/dev/null 2>&1 || true
    wait "${pf_pid}" >/dev/null 2>&1 || true
    pf_pid=""
  fi
}
cleanup() {
  trap - EXIT INT TERM
  cleanup_pf
  if [ -f "${KUBECONFIG_OUT}" ]; then
    mgr_ns="kworkerd-controller"
    [ "${E2E_MODE}" = "helm" ] && mgr_ns="kworkerd-helm"
    kubectl --kubeconfig "${KUBECONFIG_OUT}" -n "${mgr_ns}" logs -l app.kubernetes.io/name=kworkerd,app.kubernetes.io/component=manager --all-containers=true --prefix=true > "${E2E_LOG_DIR}/manager-final.log" 2>&1 || true
    kubectl --kubeconfig "${KUBECONFIG_OUT}" -n "${mgr_ns}" logs -l app.kubernetes.io/name=kworkerd,app.kubernetes.io/component=manager --all-containers=true --prefix=true --previous=true > "${E2E_LOG_DIR}/manager-final-previous.log" 2>&1 || true
  fi
  ./hack/e2e-kind.sh --down || true
}
trap cleanup EXIT INT TERM

if [ "${E2E_MODE}" = "helm" ]; then
  ./hack/e2e-kind.sh --up --skip-manager 2>&1 | tee "${E2E_LOG_DIR}/run.out"
  suite_rc=0
  (
    set -a
    # shellcheck disable=SC1090
    . "${E2E_ENV_OUT}"
    set +a
    set +e
    go test -tags=e2e -v -count=1 -timeout 20m -run '^TestE2EHelmInstallAndUpgrade$' ./test/e2e 2>&1 | tee "${E2E_LOG_DIR}/helm.log" | tee -a "${E2E_LOG_DIR}/run.out"
    hrc="${PIPESTATUS[0]}"
    echo "helm_rc=${hrc}" | tee -a "${E2E_LOG_DIR}/run.out"
    exit "${hrc}"
  ) || suite_rc=1
  if [ "${suite_rc}" -ne 0 ]; then
    echo "FATAL: helm e2e failed (see ${E2E_LOG_DIR})" | tee -a "${E2E_LOG_DIR}/run.out" >&2
    exit 1
  fi
  exit 0
fi

./hack/e2e-kind.sh --up 2>&1 | tee "${E2E_LOG_DIR}/run.out"

suite_rc=0
(
  set -a
  # shellcheck disable=SC1090
  . "${E2E_ENV_OUT}"
  set +a
  set +e
  go test -tags=e2e -v -count=1 -timeout 25m -run "${PASS1_RE}" ./test/e2e 2>&1 | tee "${E2E_LOG_DIR}/pass1.log" | tee -a "${E2E_LOG_DIR}/run.out"
  p1="${PIPESTATUS[0]}"
  echo "pass1_rc=${p1}" | tee -a "${E2E_LOG_DIR}/run.out"
  p2=0
  for tname in "${PASS2_TESTS[@]}"; do
    go test -tags=e2e -v -count=1 -timeout 15m -run "^${tname}$" ./test/e2e 2>&1 | tee "${E2E_LOG_DIR}/pass2-${tname}.log" | tee -a "${E2E_LOG_DIR}/run.out"
    trc="${PIPESTATUS[0]}"
    echo "pass2_test=${tname} rc=${trc}" | tee -a "${E2E_LOG_DIR}/run.out"
    if [ "${trc}" -ne 0 ]; then
      p2=1
    fi
  done
  echo "pass2_rc=${p2}" | tee -a "${E2E_LOG_DIR}/run.out"
  if [ "${p1}" -ne 0 ] || [ "${p2}" -ne 0 ]; then
    exit 1
  fi
) || suite_rc=1

metrics_ok=0
for attempt in 1 2 3 4 5; do
  port="$((18080 + attempt))"
  kubectl --kubeconfig "${KUBECONFIG_OUT}" -n kworkerd-controller port-forward --address 127.0.0.1 deploy/kworkerd-controller "${port}:8080" >/dev/null 2>&1 &
  pf_pid="$!"
  sleep 2
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:${port}/metrics" || true)"
  cleanup_pf
  if [ "${code}" = "200" ]; then
    echo "metrics_http=200 attempt=${attempt}" | tee -a "${E2E_LOG_DIR}/run.out"
    metrics_ok=1
    break
  fi
  sleep 2
done
if [ "${metrics_ok}" -ne 1 ]; then
  echo "FATAL: manager /metrics did not return HTTP 200" | tee -a "${E2E_LOG_DIR}/run.out" >&2
  exit 1
fi
if [ "${suite_rc}" -ne 0 ]; then
  echo "FATAL: e2e suite failed (see ${E2E_LOG_DIR})" | tee -a "${E2E_LOG_DIR}/run.out" >&2
  exit 1
fi
