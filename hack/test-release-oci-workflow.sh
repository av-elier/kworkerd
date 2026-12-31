#!/usr/bin/env bash
# test-release-oci-workflow.sh — extracts the input-validation block plus the
# stage/verify step scripts from .github/workflows/release-oci-bundle.yml and
# tests them against valid and hostile inputs. Exits non-zero if any case
# behaves unexpectedly.
#
# Phases:
#   1. Input-validation cases (valid + hostile), run from an empty temp cwd so
#      git check-ref-format and relative-path probes never see the repo
#      checkout (identical behavior on Git Bash and WSL).
#   2. Stage step cases (symlink re-checks after inputs.build, context
#      resolution, manifest generation).
#   3. Verify step cases (symlink sweep, exact file-list match, artifact hash,
#      sha256sum -c --strict) against fixtures produced by the stage script.
#
# Symlink cases SKIP (not fail) on hosts without symlink privileges (stock
# Git Bash on Windows); WSL and Linux run them strictly.
#
# Usage: bash hack/test-release-oci-workflow.sh

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKFLOW="${REPO_ROOT}/.github/workflows/release-oci-bundle.yml"

if [ ! -f "${WORKFLOW}" ]; then
  echo "FATAL: workflow not found at ${WORKFLOW}" >&2
  exit 1
fi

# Extract the validation block (the `run: |` script between the markers).
VALIDATION_SCRIPT="$(awk '/# === VALIDATION BLOCK START ===/{flag=1;next}/# === VALIDATION BLOCK END ===/{flag=0}flag' "${WORKFLOW}")"

if [ -z "${VALIDATION_SCRIPT}" ]; then
  echo "FATAL: could not extract validation block from ${WORKFLOW}" >&2
  exit 1
fi

# The extracted block includes the `- name:` / `shell:` / `env:` YAML lines.
# Strip everything before the first `run: |` and dedent the script body.
SCRIPT_BODY="$(printf '%s\n' "${VALIDATION_SCRIPT}" | awk '/run: \|/{flag=1;next}flag' | sed 's/^          //')"

if [ -z "${SCRIPT_BODY}" ]; then
  echo "FATAL: could not extract script body from validation block" >&2
  exit 1
fi

# extract_step_script <exact step name> — print the dedented `run: |` body of
# the FIRST step with that name. Steps in this workflow are indented 6 spaces
# (`- name:`), 8 spaces (keys incl. `run: |`), and 10 spaces (script body).
extract_step_script() {
  awk -v target="$1" '
    /^      - name: / {
      if (state == 2) { state = 3 }
      else if (state != 3) { state = (substr($0, 15) == target) ? 1 : 0 }
      next
    }
    state == 1 && /^        run: \|/ { state = 2; next }
    state == 2 {
      if (/^          /) { print substr($0, 11); next }
      if (/^$/) { print ""; next }
      state = 3
    }
  ' "${WORKFLOW}"
}

STAGE_SCRIPT="$(extract_step_script "Stage artifact and generate SHA-256 manifest")"
VERIFY_SCRIPT="$(extract_step_script "Verify artifact SHA-256 before any login")"

if [ -z "${STAGE_SCRIPT}" ] || [ -z "${VERIFY_SCRIPT}" ]; then
  echo "FATAL: could not extract stage/verify step scripts from ${WORKFLOW}" >&2
  exit 1
fi

# Symlink support probe (stock Git Bash on Windows may lack the privilege).
SYMLINKS_OK=0
_probe_dir="$(mktemp -d)"
if ln -s target "${_probe_dir}/link" 2>/dev/null && [ -L "${_probe_dir}/link" ]; then
  SYMLINKS_OK=1
fi
rm -rf "${_probe_dir}"

PASS=0
FAIL=0
SKIP=0

# score <name> <expected: pass|fail> <result: pass|fail|skip>
score() {
  local name="$1" expected="$2" result="$3"
  if [ "${result}" = "skip" ]; then
    echo "SKIP: ${name} (symlinks unavailable on this host)"
    SKIP=$((SKIP + 1))
  elif [ "${result}" = "${expected}" ]; then
    echo "PASS: ${name} (expected ${expected}, got ${result})"
    PASS=$((PASS + 1))
  else
    echo "FAIL: ${name} (expected ${expected}, got ${result})"
    FAIL=$((FAIL + 1))
  fi
}

# run_case <name> <expected: pass|fail> <env assignments...>
run_case() {
  local name="$1"
  local expected="$2"
  shift 2

  # Build a clean env with only the test variables.
  local env_args=()
  for assignment in "$@"; do
    env_args+=("${assignment}")
  done

  # Execute from an empty temp cwd so git check-ref-format and the
  # relative-path symlink probes never see the repo checkout (works
  # identically on Git Bash and WSL).
  local work_dir
  work_dir="$(mktemp -d)"
  local script_file="${work_dir}/script.sh"
  printf '%s\n' "${SCRIPT_BODY}" > "${script_file}"
  local output_file="${work_dir}/github-output"

  local result
  if (cd "${work_dir}" && env -i \
    PATH="${PATH}" \
    HOME="${HOME}" \
    GITHUB_OUTPUT="${output_file}" \
    GITHUB_SHA="abc123def456" \
    "${env_args[@]}" \
    bash "${script_file}") >/dev/null 2>&1; then
    result="pass"
  else
    result="fail"
  fi

  rm -rf "${work_dir}"
  score "${name}" "${expected}" "${result}"
}

# run_case_output <name> <exact GITHUB_OUTPUT line that must appear> <env assignments...>
run_case_output() {
  local name="$1"
  local want_line="$2"
  shift 2

  local work_dir
  work_dir="$(mktemp -d)"
  local script_file="${work_dir}/script.sh"
  printf '%s\n' "${SCRIPT_BODY}" > "${script_file}"
  local output_file="${work_dir}/github-output"

  local result="fail"
  if (cd "${work_dir}" && env -i \
    PATH="${PATH}" \
    HOME="${HOME}" \
    GITHUB_OUTPUT="${output_file}" \
    GITHUB_SHA="abc123def456" \
    "$@" \
    bash "${script_file}") >/dev/null 2>&1; then
    if grep -qxF "${want_line}" "${output_file}"; then
      result="pass"
    fi
  fi

  rm -rf "${work_dir}"
  score "${name}" "pass" "${result}"
}

# ---------------------------------------------------------------------------
# Valid cases — these must all PASS.
# ---------------------------------------------------------------------------

run_case "valid: ghcr defaults" pass \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" \
  INPUT_TAG="" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="" \
  INPUT_AUTH_MODE="ghcr" \
  INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" \
  INPUT_PIN_BRANCH="" \
  INPUT_VALIDATE_BUNDLE="false" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" \
  INPUT_GCP_SA=""

run_case "valid: ghcr with manifest and tag" pass \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" \
  INPUT_TAG="v1.2.3" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="deploy/worker.yaml" \
  INPUT_AUTH_MODE="ghcr" \
  INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="commit" \
  INPUT_PIN_BRANCH="" \
  INPUT_VALIDATE_BUNDLE="false" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" \
  INPUT_GCP_SA=""

run_case "valid: aws-ecr-oidc" pass \
  INPUT_IMAGE="123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/app" \
  INPUT_REGISTRY="123456789012.dkr.ecr.us-east-1.amazonaws.com" \
  INPUT_TAG="latest" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="" \
  INPUT_AUTH_MODE="aws-ecr-oidc" \
  INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" \
  INPUT_PIN_BRANCH="" \
  INPUT_VALIDATE_BUNDLE="false" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="us-east-1" \
  INPUT_AWS_ROLE_ARN="arn:aws:iam::123456789012:role/github-actions-role" \
  INPUT_GCP_WIP="" \
  INPUT_GCP_SA=""

run_case "valid: gcp-gar-wif" pass \
  INPUT_IMAGE="us-central1-docker.pkg.dev/acme-project/acme/app" \
  INPUT_REGISTRY="us-central1-docker.pkg.dev" \
  INPUT_TAG="latest" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="" \
  INPUT_AUTH_MODE="gcp-gar-wif" \
  INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" \
  INPUT_PIN_BRANCH="" \
  INPUT_VALIDATE_BUNDLE="false" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="projects/123456789/locations/global/workloadIdentityPools/my-pool/providers/my-provider" \
  INPUT_GCP_SA="my-sa@acme-project.iam.gserviceaccount.com"

run_case "valid: basic auth" pass \
  INPUT_IMAGE="registry.example.com/acme/app" \
  INPUT_REGISTRY="registry.example.com" \
  INPUT_TAG="latest" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="" \
  INPUT_AUTH_MODE="basic" \
  INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" \
  INPUT_PIN_BRANCH="" \
  INPUT_VALIDATE_BUNDLE="false" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" \
  INPUT_GCP_SA=""

run_case "valid: validate_bundle with worker_name" pass \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" \
  INPUT_TAG="" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="" \
  INPUT_AUTH_MODE="ghcr" \
  INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" \
  INPUT_PIN_BRANCH="" \
  INPUT_VALIDATE_BUNDLE="true" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="my-worker" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" \
  INPUT_GCP_SA=""

run_case "valid: pin_mode pr with pin_branch" pass \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" \
  INPUT_TAG="" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="deploy/worker.yaml" \
  INPUT_AUTH_MODE="ghcr" \
  INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="pr" \
  INPUT_PIN_BRANCH="main" \
  INPUT_VALIDATE_BUNDLE="false" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" \
  INPUT_GCP_SA=""

run_case "valid: oras push_mode" pass \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" \
  INPUT_TAG="" \
  INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." \
  INPUT_MANIFEST="" \
  INPUT_AUTH_MODE="ghcr" \
  INPUT_PUSH_MODE="oras" \
  INPUT_PIN_MODE="" \
  INPUT_PIN_BRANCH="" \
  INPUT_VALIDATE_BUNDLE="false" \
  INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" \
  INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" \
  INPUT_GCP_SA=""

run_case "valid: app_dir_size_limit at 1 GiB boundary" pass \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="1073741824" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "valid: non-default context" pass \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="app" INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Context resolution must emit context-prefixed bundle_dir/dockerfile outputs.
run_case_output "valid: context resolution emits resolved paths" "bundle_dir_resolved=app/dist" \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="app" INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case_output "valid: context resolution emits resolved dockerfile" "dockerfile_resolved=app/Containerfile" \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="app" INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# ---------------------------------------------------------------------------
# Hostile cases — these must all FAIL.
# ---------------------------------------------------------------------------

# CR/LF injection.
run_case "hostile: CR in image" fail \
  INPUT_IMAGE=$'ghcr.io/acme/app\r' \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: LF in registry" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY=$'ghcr.io\n' INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Uppercase / trailing dot in registry.
run_case "hostile: uppercase registry" fail \
  INPUT_IMAGE="GHCR.IO/acme/app" \
  INPUT_REGISTRY="GHCR.IO" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: trailing dot registry" fail \
  INPUT_IMAGE="ghcr.io./acme/app" \
  INPUT_REGISTRY="ghcr.io." INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# GITHUB_TOKEN off-ghcr.io.
run_case "hostile: ghcr auth_mode with non-ghcr registry" fail \
  INPUT_IMAGE="registry.example.com/acme/app" \
  INPUT_REGISTRY="registry.example.com" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Path traversal.
run_case "hostile: dockerfile with .." fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="../etc/passwd" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: bundle_dir with .." fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="../../etc" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: manifest absolute path" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="/etc/passwd" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: context with backslash" fail \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT='..\\etc' INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Bad enum values.
run_case "hostile: bad auth_mode" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="evil" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: bad push_mode" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="evil" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: bad pin_mode" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="evil" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Bad stager_image (mutable tag instead of digest pin).
run_case "hostile: stager_image mutable tag" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager:latest" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: stager_image uppercase hex" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:EB5398594963EA5A54B27603E9F1ABC7C89D44E386B62566D98E318043BDD6E0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Bad pin_branch.
run_case "hostile: pin_branch not in allowlist" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="deploy/worker.yaml" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="pr" INPUT_PIN_BRANCH="evil-branch" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: pin_mode pr without pin_branch" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="deploy/worker.yaml" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="pr" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# ECR regex bypass attempts.
run_case "hostile: ECR wrong account ID length" fail \
  INPUT_IMAGE="12345.dkr.ecr.us-east-1.amazonaws.com/acme/app" \
  INPUT_REGISTRY="12345.dkr.ecr.us-east-1.amazonaws.com" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="aws-ecr-oidc" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="us-east-1" \
  INPUT_AWS_ROLE_ARN="arn:aws:iam::123456789012:role/foo" INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: ECR uppercase in region" fail \
  INPUT_IMAGE="123456789012.dkr.ecr.US-EAST-1.amazonaws.com/acme/app" \
  INPUT_REGISTRY="123456789012.dkr.ecr.US-EAST-1.amazonaws.com" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="aws-ecr-oidc" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="us-east-1" \
  INPUT_AWS_ROLE_ARN="arn:aws:iam::123456789012:role/foo" INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: ECR missing aws_region" fail \
  INPUT_IMAGE="123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/app" \
  INPUT_REGISTRY="123456789012.dkr.ecr.us-east-1.amazonaws.com" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="aws-ecr-oidc" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" \
  INPUT_AWS_ROLE_ARN="arn:aws:iam::123456789012:role/foo" INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: ECR bad role ARN" fail \
  INPUT_IMAGE="123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/app" \
  INPUT_REGISTRY="123456789012.dkr.ecr.us-east-1.amazonaws.com" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="aws-ecr-oidc" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="us-east-1" \
  INPUT_AWS_ROLE_ARN="not-an-arn" INPUT_GCP_WIP="" INPUT_GCP_SA=""

# GAR regex bypass attempts.
run_case "hostile: GAR wrong host format" fail \
  INPUT_IMAGE="us-central1.pkg.dev/acme/app" \
  INPUT_REGISTRY="us-central1.pkg.dev" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="gcp-gar-wif" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="projects/123/locations/global/workloadIdentityPools/pool/providers/provider" \
  INPUT_GCP_SA="sa@project.iam.gserviceaccount.com"

run_case "hostile: GAR bad service account email" fail \
  INPUT_IMAGE="us-central1-docker.pkg.dev/acme/app" \
  INPUT_REGISTRY="us-central1-docker.pkg.dev" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="gcp-gar-wif" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="none" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="projects/123/locations/global/workloadIdentityPools/pool/providers/provider" \
  INPUT_GCP_SA="not-an-email"

# validate_bundle without worker_name.
run_case "hostile: validate_bundle without worker_name" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="true" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Bad worker_name.
run_case "hostile: invalid worker_name" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="true" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="INVALID_NAME" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Bad app_dir_size_limit.
run_case "hostile: non-numeric app_dir_size_limit" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="not-a-number" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: zero app_dir_size_limit" fail \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="0" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: app_dir_size_limit int64 overflow" fail \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="99999999999999999999" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: app_dir_size_limit over 1 GiB" fail \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="1073741825" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: app_dir_size_limit leading zero" fail \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="0134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

run_case "hostile: negative app_dir_size_limit" fail \
  INPUT_IMAGE="ghcr.io/acme/app" INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="-5" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Bad tag.
run_case "hostile: invalid tag with spaces" fail \
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="bad tag!" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# Image host mismatch.
run_case "hostile: image host != registry" fail \
  INPUT_IMAGE="evil.registry.com/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
  INPUT_CONTEXT="." INPUT_MANIFEST="" INPUT_AUTH_MODE="ghcr" INPUT_PUSH_MODE="docker" \
  INPUT_PIN_MODE="" INPUT_PIN_BRANCH="" INPUT_VALIDATE_BUNDLE="false" INPUT_BUNDLE_DIR="dist" \
  INPUT_WORKER_NAME="" \
  INPUT_STAGER_IMAGE="ghcr.io/av-elier/kworkerd-stager@sha256:eb5398594963ea5a54b27603e9f1abc7c89d44e386b62566d98e318043bdd6e0" \
  INPUT_APP_DIR_SIZE_LIMIT="134217728" INPUT_AWS_REGION="" INPUT_AWS_ROLE_ARN="" \
  INPUT_GCP_WIP="" INPUT_GCP_SA=""

# ---------------------------------------------------------------------------
# Stage step cases — run the extracted stage script against fixtures.
# BUNDLE_DIR/DOCKERFILE are the context-resolved paths (as emitted by the
# validation step); CONTEXT is the raw context input.
# ---------------------------------------------------------------------------

# run_stage_case <name> <expected: pass|fail> <mode>
# Modes: ok | context_ok | bundle_symlink | dockerfile_symlink | inner_symlink | context_symlink
run_stage_case() {
  local name="$1" expected="$2" mode="$3"
  case "${mode}" in
    bundle_symlink|dockerfile_symlink|inner_symlink|context_symlink)
      if [ "${SYMLINKS_OK}" != "1" ]; then
        score "${name}" "${expected}" "skip"
        return
      fi
      ;;
  esac
  local work
  work="$(mktemp -d)"
  local runner_temp="${work}/runner-temp"
  mkdir -p "${runner_temp}" "${work}/repo/dist"
  printf 'export default {};\n' > "${work}/repo/dist/index.js"
  printf 'FROM scratch\nCOPY dist/ /\n' > "${work}/repo/Containerfile"
  local bundle_dir="dist" dockerfile="Containerfile" context="."
  case "${mode}" in
    ok)
      ;;
    context_ok)
      mkdir -p "${work}/repo/app/dist"
      mv "${work}/repo/dist/index.js" "${work}/repo/app/dist/index.js"
      mv "${work}/repo/Containerfile" "${work}/repo/app/Containerfile"
      rmdir "${work}/repo/dist"
      bundle_dir="app/dist"
      dockerfile="app/Containerfile"
      context="app"
      ;;
    bundle_symlink)
      rm -rf "${work}/repo/dist"
      mkdir -p "${work}/real-dist"
      printf 'x\n' > "${work}/real-dist/index.js"
      ln -s "${work}/real-dist" "${work}/repo/dist"
      ;;
    dockerfile_symlink)
      mv "${work}/repo/Containerfile" "${work}/real-Containerfile"
      ln -s "${work}/real-Containerfile" "${work}/repo/Containerfile"
      ;;
    inner_symlink)
      ln -s /etc/passwd "${work}/repo/dist/evil-link"
      ;;
    context_symlink)
      mkdir -p "${work}/real-app/dist"
      printf 'x\n' > "${work}/real-app/dist/index.js"
      printf 'FROM scratch\n' > "${work}/real-app/Containerfile"
      ln -s "${work}/real-app" "${work}/repo/app"
      bundle_dir="app/dist"
      dockerfile="app/Containerfile"
      context="app"
      ;;
  esac
  local script_file="${work}/stage.sh"
  printf '%s\n' "${STAGE_SCRIPT}" > "${script_file}"
  local output_file="${work}/github-output"
  local result
  if (cd "${work}/repo" && env -i PATH="${PATH}" HOME="${HOME}" \
      RUNNER_TEMP="${runner_temp}" GITHUB_OUTPUT="${output_file}" \
      BUNDLE_DIR="${bundle_dir}" DOCKERFILE="${dockerfile}" CONTEXT="${context}" \
      bash "${script_file}") >/dev/null 2>&1; then
    result="pass"
  else
    result="fail"
  fi
  score "${name}" "${expected}" "${result}"
  rm -rf "${work}"
}

run_stage_case "stage: valid bundle passes" pass ok
run_stage_case "stage: non-default context passes" pass context_ok
run_stage_case "stage: bundle_dir symlink rejected" fail bundle_symlink
run_stage_case "stage: dockerfile symlink rejected" fail dockerfile_symlink
run_stage_case "stage: symlink inside bundle rejected" fail inner_symlink
run_stage_case "stage: context symlink rejected" fail context_symlink

# ---------------------------------------------------------------------------
# Verify step cases — fixtures are produced by the stage script itself, then
# mutated per mode before running the extracted verify script.
# ---------------------------------------------------------------------------

# build_stage_fixture <work> — run the stage script, simulate artifact
# upload/download by copying oci-bundle-stage to oci-bundle, and print the
# artifact sha256 from the stage GITHUB_OUTPUT.
build_stage_fixture() {
  local work="$1"
  mkdir -p "${work}/runner-temp" "${work}/repo/dist"
  printf 'export default {};\n' > "${work}/repo/dist/index.js"
  printf '{"main":"index.js"}\n' > "${work}/repo/dist/wrangler.json"
  printf 'FROM scratch\nCOPY dist/ /\n' > "${work}/repo/Containerfile"
  local script_file="${work}/stage.sh"
  printf '%s\n' "${STAGE_SCRIPT}" > "${script_file}"
  if ! (cd "${work}/repo" && env -i PATH="${PATH}" HOME="${HOME}" \
      RUNNER_TEMP="${work}/runner-temp" GITHUB_OUTPUT="${work}/github-output" \
      BUNDLE_DIR="dist" DOCKERFILE="Containerfile" CONTEXT="." \
      bash "${script_file}") >/dev/null 2>&1; then
    return 1
  fi
  cp -r "${work}/runner-temp/oci-bundle-stage" "${work}/runner-temp/oci-bundle"
  awk -F= '/^artifact_sha256=/{print $2}' "${work}/github-output"
}

# run_verify_case <name> <expected: pass|fail> <mode>
# Modes: ok | tampered | extra_file | symlink | manifest_symlink | wrong_sha | missing_manifest
run_verify_case() {
  local name="$1" expected="$2" mode="$3"
  case "${mode}" in
    symlink|manifest_symlink)
      if [ "${SYMLINKS_OK}" != "1" ]; then
        score "${name}" "${expected}" "skip"
        return
      fi
      ;;
  esac
  local work
  work="$(mktemp -d)"
  local artifact_sha
  if ! artifact_sha="$(build_stage_fixture "${work}")" || [ -z "${artifact_sha}" ]; then
    score "${name}" "${expected}" "fail"
    rm -rf "${work}"
    return
  fi
  local bundle="${work}/runner-temp/oci-bundle"
  case "${mode}" in
    ok)
      ;;
    tampered)
      printf 'evil\n' >> "${bundle}/dist/index.js"
      ;;
    extra_file)
      printf 'extra\n' > "${bundle}/dist/extra.js"
      ;;
    symlink)
      ln -s /etc/passwd "${bundle}/dist/evil-link"
      ;;
    manifest_symlink)
      mv "${bundle}/bundle-sha256.txt" "${work}/real-manifest.txt"
      ln -s "${work}/real-manifest.txt" "${bundle}/bundle-sha256.txt"
      ;;
    wrong_sha)
      artifact_sha="0000000000000000000000000000000000000000000000000000000000000000"
      ;;
    missing_manifest)
      rm -f "${bundle}/bundle-sha256.txt"
      ;;
  esac
  local script_file="${work}/verify.sh"
  printf '%s\n' "${VERIFY_SCRIPT}" > "${script_file}"
  local result
  if (cd "${work}" && env -i PATH="${PATH}" HOME="${HOME}" \
      RUNNER_TEMP="${work}/runner-temp" ARTIFACT_SHA256="${artifact_sha}" \
      bash "${script_file}") >/dev/null 2>&1; then
    result="pass"
  else
    result="fail"
  fi
  score "${name}" "${expected}" "${result}"
  rm -rf "${work}"
}

run_verify_case "verify: untouched artifact passes" pass ok
run_verify_case "verify: tampered file rejected" fail tampered
run_verify_case "verify: extra unverified file rejected" fail extra_file
run_verify_case "verify: symlink in artifact rejected" fail symlink
run_verify_case "verify: symlinked manifest rejected" fail manifest_symlink
run_verify_case "verify: wrong artifact sha rejected" fail wrong_sha
run_verify_case "verify: missing manifest rejected" fail missing_manifest

# ---------------------------------------------------------------------------
# Summary.
# ---------------------------------------------------------------------------

echo ""
echo "Results: ${PASS} passed, ${FAIL} failed, ${SKIP} skipped"

if [ "${FAIL}" -gt 0 ]; then
  exit 1
fi
exit 0
