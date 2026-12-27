#!/usr/bin/env bash
# Checks the CRDs under api/ and the RBAC under config/rbac/: that the
# committed files are what the Go API types and the RBAC markers generate
# (CRDs, deepcopy code, and role.yaml), that the kustomize base lists
# exactly the generated CRDs, that the comparison tool itself is sound, that
# the CRDs are well formed, and that an API server accepts them. The
# regenerated files go to a temporary directory, so the script changes nothing
# in the working tree.
set -euo pipefail
cd "$(dirname "$0")/.."

generated="$(mktemp -d)"
trap 'rm -rf "$generated"' EXIT
controller_gen="$(go -C tools tool -n controller-gen)"
"$controller_gen" crd paths=./api/v1alpha1 "output:crd:dir=$generated/crds"
"$controller_gen" object paths=./api/v1alpha1 "output:dir=$generated/api"
"$controller_gen" rbac:roleName=kworkerd-controller paths=./internal/controller/... "output:rbac:dir=$generated/rbac"

status=0
# Line endings are normalised before the comparison, so that a checkout on
# Windows with other settings does not report a difference.
same() { # same <generated file> <committed file>
  tr -d '\r' < "$1" | cmp -s - <(tr -d '\r' < "$2")
}
for pair in "$generated/crds|api/kworkerd.io/v1alpha1" "$generated/api|api/v1alpha1" "$generated/rbac|config/rbac"; do
  dir="${pair%%|*}"
  committed="${pair##*|}"
  if ! ls "$dir" | grep -q .; then
    echo "EMPTY: the generator wrote nothing to $dir"
    exit 1
  fi
  # Every generated file must be committed with the same content.
  for file in "$dir"/*; do
    name="$(basename "$file")"
    if [ ! -f "$committed/$name" ]; then
      echo "MISSING: $committed/$name is not committed; run hack/manifests.sh and hack/generate.sh"
      status=1
    elif ! same "$file" "$committed/$name"; then
      echo "STALE: $committed/$name differs from what the types generate; run hack/manifests.sh and hack/generate.sh"
      status=1
    fi
  done
done
# No other file may sit beside the generated ones.
for file in api/kworkerd.io/v1alpha1/*; do
  name="$(basename "$file")"
  [ -f "$file" ] || continue
  [ "$name" = kustomization.yaml ] && continue
  if [ ! -f "$generated/crds/$name" ]; then
    echo "EXTRA: api/kworkerd.io/v1alpha1/$name is not generated; delete it"
    status=1
  fi
done
for file in api/v1alpha1/zz_generated.*.go; do
  [ -e "$file" ] || continue
  if [ ! -f "$generated/api/$(basename "$file")" ]; then
    echo "EXTRA: $file is not generated; delete it"
    status=1
  fi
done
# The kustomize base must list exactly the generated CRDs.
for file in "$generated/crds"/*; do
  name="$(basename "$file")"
  if ! grep -qx -- "[[:space:]]*- *$name" api/kworkerd.io/v1alpha1/kustomization.yaml; then
    echo "KUSTOMIZATION: api/kworkerd.io/v1alpha1/kustomization.yaml does not list $name"
    status=1
  fi
done
while IFS= read -r name; do
  if [ ! -f "$generated/crds/$name" ]; then
    echo "KUSTOMIZATION: api/kworkerd.io/v1alpha1/kustomization.yaml lists $name, which is not generated"
    status=1
  fi
done < <(sed -n 's/^[[:space:]]*- *//p' api/kworkerd.io/v1alpha1/kustomization.yaml)
for name in role.yaml role_bindings.yaml; do
  if ! tr -d '\r' < config/rbac/kustomization.yaml | grep -qx -- "[[:space:]]*- *$name"; then
    echo "KUSTOMIZATION: config/rbac/kustomization.yaml does not list $name"
    status=1
  fi
done
[ "$status" -eq 0 ] || exit 1

go test ./internal/crdcheck/... -count=1

export KUBEBUILDER_ASSETS
bin_dir=()
if [ -n "${ENVTEST_BIN_DIR:-}" ]; then
  bin_dir=(--bin-dir "$ENVTEST_BIN_DIR")
fi
KUBEBUILDER_ASSETS="$(go -C tools tool setup-envtest "${bin_dir[@]}" use "${ENVTEST_K8S_VERSION:-1.28.3}" -p path)"
go test ./test/api/... -run 'TestCRDsInstall' -count=1
