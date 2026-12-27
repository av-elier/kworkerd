#!/usr/bin/env bash
# Runs the unit and envtest suites against the envtest control plane version
# ENVTEST_K8S_VERSION (default 1.28.3, the minimum supported version, see the Makefile). Set ENVTEST_BIN_DIR to choose where
# setup-envtest stores the control-plane binaries. Extra arguments go to go test.
set -euo pipefail
cd "$(dirname "$0")/.."
version="${ENVTEST_K8S_VERSION:-1.28.3}"
bin_dir=()
if [ -n "${ENVTEST_BIN_DIR:-}" ]; then
  bin_dir=(--bin-dir "$ENVTEST_BIN_DIR")
fi
assets="$(go -C tools tool setup-envtest "${bin_dir[@]}" use "$version" -p path)"
echo "envtest control plane $version from $assets"
# -count=1: the cache of go test does not key on the control-plane
# binaries, so a result from another Kubernetes version would be reused.
KUBEBUILDER_ASSETS="$assets" go test -count=1 "$@" ./...
