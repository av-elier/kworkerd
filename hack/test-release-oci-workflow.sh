#!/usr/bin/env bash
# test-release-oci-workflow.sh — extracts the input-validation block from
# .github/workflows/release-oci-bundle.yml and tests it against valid and
# hostile inputs. Exits non-zero if any case behaves unexpectedly.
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

PASS=0
FAIL=0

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

  # Write the script to a temp file and execute it.
  local script_file
  script_file="$(mktemp)"
  printf '%s\n' "${SCRIPT_BODY}" > "${script_file}"

  # Set GITHUB_OUTPUT to a temp file.
  local output_file
  output_file="$(mktemp)"

  local result
  if env -i \
    PATH="${PATH}" \
    HOME="${HOME}" \
    GITHUB_OUTPUT="${output_file}" \
    GITHUB_SHA="abc123def456" \
    "${env_args[@]}" \
    bash "${script_file}" >/dev/null 2>&1; then
    result="pass"
  else
    result="fail"
  fi

  rm -f "${script_file}" "${output_file}"

  if [ "${result}" = "${expected}" ]; then
    echo "PASS: ${name} (expected ${expected}, got ${result})"
    PASS=$((PASS + 1))
  else
    echo "FAIL: ${name} (expected ${expected}, got ${result})"
    FAIL=$((FAIL + 1))
  fi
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
  INPUT_IMAGE="ghcr.io/acme/app" \
  INPUT_REGISTRY="ghcr.io" INPUT_TAG="" INPUT_DOCKERFILE="Containerfile" \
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
# Summary.
# ---------------------------------------------------------------------------

echo ""
echo "Results: ${PASS} passed, ${FAIL} failed"

if [ "${FAIL}" -gt 0 ]; then
  exit 1
fi
exit 0
