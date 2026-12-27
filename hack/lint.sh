#!/usr/bin/env bash
# Runs go vet and golangci-lint with the version pinned in tools/go.mod. The
# linter binary is built from tools/ and run from the repository root, so it
# analyses the main module and not the tools module.
set -euo pipefail
cd "$(dirname "$0")/.."
go vet ./...
go vet -tags=e2e ./test/e2e/...
go vet ./hack/e2e/stub.go
golangci_lint="$(go -C tools tool -n golangci-lint)"
"$golangci_lint" run
"$golangci_lint" run --build-tags=e2e ./test/e2e/...
