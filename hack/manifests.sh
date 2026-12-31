#!/usr/bin/env bash
# Writes the CRDs under api/kworkerd.io/v1alpha1/ from the markers of the Go
# API types, and the RBAC under config/rbac/role.yaml from the markers of
# internal/controller. The files there are generated: change the types and
# the markers, not the files.
#
# Also syncs the generated CRDs into the Helm chart at
# charts/kworkerd/templates/crds/, wrapped in the crds.install gate and
# stamped with the "helm.sh/resource-policy": keep annotation under the
# crds.keep gate, so the chart renders the CRDs byte-identical to the
# generated files (verify with: helm template charts/kworkerd).
set -euo pipefail
cd "$(dirname "$0")/.."
controller_gen="$(go -C tools tool -n controller-gen)"
"$controller_gen" crd paths=./api/v1alpha1 "output:crd:dir=api/kworkerd.io/v1alpha1"
"$controller_gen" rbac:roleName=kworkerd-controller paths=./internal/controller/... "output:rbac:dir=config/rbac"

# Copies api/kworkerd.io/v1alpha1/kworkerd.io_*.yaml into
# charts/kworkerd/templates/crds/ as Helm templates:
#   - the whole file is wrapped in {{- if .Values.crds.install }} ... {{- end }}
#   - "helm.sh/resource-policy": keep is stamped under metadata.annotations
#     inside {{- if .Values.crds.keep }} ... {{- end }}
#   - any literal {{ or }} in the CRD YAML (none in the generated files
#     today) is escaped to a quoted Helm action, so the rendered manifest
#     stays byte-identical to the generated file.
sync_chart_crds() {
  local src_dir="api/kworkerd.io/v1alpha1"
  local dst_dir="charts/kworkerd/templates/crds"
  mkdir -p "${dst_dir}"
  rm -f "${dst_dir}"/kworkerd.io_*.yaml
  local src name
  for src in "${src_dir}"/kworkerd.io_*.yaml; do
    name="$(basename "${src}")"
    {
      echo '{{- if .Values.crds.install }}'
      # Escape literal Helm action delimiters, then stamp the keep annotation
      # after the top-level metadata.annotations: line (exactly one per CRD).
      awk '
        {
          line = $0
          out = ""
          while (1) {
            i = index(line, "{{")
            j = index(line, "}}")
            if (i == 0 && j == 0) break
            if (i > 0 && (j == 0 || i < j)) {
              out = out substr(line, 1, i - 1) "{{\"{{\"}}"
              line = substr(line, i + 2)
            } else {
              out = out substr(line, 1, j - 1) "{{\"}}\"}}"
              line = substr(line, j + 2)
            }
          }
          print out line
        }
      ' "${src}" | awk '
        /^  annotations:$/ && !stamped {
          print
          print "    {{- if .Values.crds.keep }}"
          print "    \"helm.sh/resource-policy\": keep"
          print "    {{- end }}"
          stamped = 1
          next
        }
        { print }
        END {
          if (!stamped) {
            print "FATAL: CRD holds no top-level metadata.annotations block to stamp the keep annotation" > "/dev/stderr"
            exit 1
          }
        }
      '
      echo '{{- end }}'
    } > "${dst_dir}/${name}"
  done
}

sync_chart_crds

