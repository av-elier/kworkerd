#!/usr/bin/env bash
# Builds the manager and stager images from the Containerfile. The first
# argument is the container tool (docker or podman).
set -euo pipefail
cd "$(dirname "$0")/.."
tool="${1:?usage: image.sh <docker|podman>}"
"$tool" build -f Containerfile --target manager -t kworkerd-manager:dev .
"$tool" build -f Containerfile --target stager -t kworkerd-stager:dev .
