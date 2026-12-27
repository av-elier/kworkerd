#!/usr/bin/env bash
# Writes the deepcopy code of the Go API types from their markers. The
# generator is pinned in tools/go.mod and is called by its path, because
# `go -C tools tool` would run it inside tools/ and it would not find the
# package.
set -euo pipefail
cd "$(dirname "$0")/.."
controller_gen="$(go -C tools tool -n controller-gen)"
"$controller_gen" object paths=./api/v1alpha1
