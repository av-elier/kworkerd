#!/usr/bin/env bash
# Writes the CRDs under api/kworkerd.io/v1alpha1/ from the markers of the Go
# API types, and the RBAC under config/rbac/role.yaml from the markers of
# internal/controller. The files there are generated: change the types and
# the markers, not the files.
set -euo pipefail
cd "$(dirname "$0")/.."
controller_gen="$(go -C tools tool -n controller-gen)"
"$controller_gen" crd paths=./api/v1alpha1 "output:crd:dir=api/kworkerd.io/v1alpha1"
"$controller_gen" rbac:roleName=kworkerd-controller paths=./internal/controller/... "output:rbac:dir=config/rbac"
