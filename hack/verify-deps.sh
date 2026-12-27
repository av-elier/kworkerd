#!/usr/bin/env bash
# Fails when go.mod does not resolve sigs.k8s.io/controller-runtime to the
# version passed as the first argument.
set -euo pipefail
cd "$(dirname "$0")/.."
want="${1:?usage: verify-deps.sh <controller-runtime version>}"
got="$(go list -m -f '{{.Version}}' sigs.k8s.io/controller-runtime)"
if [ "$got" != "$want" ]; then
  echo "error: sigs.k8s.io/controller-runtime resolves to $got, want $want" >&2
  exit 1
fi
