#!/usr/bin/env bash
# Builds the kworkerd developer-loop CLI binary (CGO_ENABLED=0).
# Usage:
#   ./hack/build-cli.sh                          # local OS/arch -> bin/kworkerd[.exe]
#   ./hack/build-cli.sh --dist --version v0.5.0  # 6-target matrix -> dist/cli/ + SHA256SUMS.txt
#   ./hack/build-cli.sh --version v0.5.0 --out /path/to/dir
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${VERSION:-dev}"
OUT_DIR=""
DIST=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --dist)
      DIST=1
      shift
      ;;
    --version)
      VERSION="${2:?--version requires a value}"
      shift 2
      ;;
    --out)
      OUT_DIR="${2:?--out requires a value}"
      shift 2
      ;;
    -h|--help)
      echo "usage: $0 [--dist] [--version <ver>] [--out <dir>]"
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

go_ver="$(awk '/^go /{print $2; exit}' go.mod | tr -d '\r')"
if [ -n "${go_ver}" ]; then
  export GOTOOLCHAIN="go${go_ver}"
fi
export CGO_ENABLED=0

ldflags="-s -w -X github.com/av-elier/kworkerd/internal/cli.Version=${VERSION}"

if [ "${DIST}" -eq 0 ] && [ -z "${OUT_DIR}" ]; then
  OUT_DIR="bin"
  mkdir -p "${OUT_DIR}"
  ext=""
  case "$(go env GOOS)" in
    windows) ext=".exe" ;;
  esac
  go build -trimpath -ldflags "${ldflags}" -o "${OUT_DIR}/kworkerd${ext}" ./cmd/kworkerd
  echo "built ${OUT_DIR}/kworkerd${ext} (version=${VERSION})"
  exit 0
fi

if [ -z "${OUT_DIR}" ]; then
  OUT_DIR="dist/cli"
fi
mkdir -p "${OUT_DIR}"
rm -f "${OUT_DIR}/SHA256SUMS.txt"

targets=(
  "linux/amd64"
  "linux/arm64"
  "darwin/amd64"
  "darwin/arm64"
  "windows/amd64"
  "windows/arm64"
)

files=()
for target in "${targets[@]}"; do
  goos="${target%/*}"
  goarch="${target#*/}"
  ext=""
  if [ "${goos}" = "windows" ]; then
    ext=".exe"
  fi
  name="kworkerd-${goos}-${goarch}${ext}"
  GOOS="${goos}" GOARCH="${goarch}" go build -trimpath -ldflags "${ldflags}" -o "${OUT_DIR}/${name}" ./cmd/kworkerd
  files+=("${name}")
  echo "built ${OUT_DIR}/${name}"
done

(
  cd "${OUT_DIR}"
  if command -v sha256sum >/dev/null 2>&1; then
    LC_ALL=C sha256sum "${files[@]}" > SHA256SUMS.txt
  else
    LC_ALL=C shasum -a 256 "${files[@]}" > SHA256SUMS.txt
  fi
)
echo "wrote ${OUT_DIR}/SHA256SUMS.txt"
