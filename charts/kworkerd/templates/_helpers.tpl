{{- /*
The name of the controller ServiceAccount (default kworkerd-controller).
Templated into the Deployment, the binding subjects, and the
ValidatingAdmissionPolicy matchConditions.
*/}}
{{- define "kworkerd.serviceAccountName" -}}
{{- default "kworkerd-controller" .Values.serviceAccount.name -}}
{{- end -}}

{{- /* The digest-pinned manager image reference (repository@sha256:...). */}}
{{- define "kworkerd.managerImage" -}}
{{- printf "%s@%s" .Values.image.manager.repository .Values.image.manager.digest -}}
{{- end -}}

{{- /* The digest-pinned stager image reference, passed as STAGER_IMAGE. */}}
{{- define "kworkerd.stagerImage" -}}
{{- printf "%s@%s" .Values.image.stager.repository .Values.image.stager.digest -}}
{{- end -}}

{{- /* The digest-pinned workerd image reference, passed as WORKERD_IMAGE. */}}
{{- define "kworkerd.workerdImage" -}}
{{- printf "%s@%s" .Values.image.workerd.repository .Values.image.workerd.digest -}}
{{- end -}}

{{- /*
The metrics bind address: the explicit metrics.bindAddress, else the
fail-closed loopback 127.0.0.1:8080, or :8080 when the metrics Service is
enabled (the metrics-overlay.yaml of config/monitoring).
*/}}
{{- define "kworkerd.metricsBindAddress" -}}
{{- if .Values.metrics.bindAddress -}}
{{- .Values.metrics.bindAddress -}}
{{- else if .Values.monitoring.service.enabled -}}
:8080
{{- else -}}
127.0.0.1:8080
{{- end -}}
{{- end -}}

{{- /*
The value of --workerd-image-channels: comma-separated <channel>=<ref> pairs
with the keys sorted alphabetically, so the rendered flag is deterministic
regardless of the input key order. Channel names and references are
re-validated here (defense in depth behind values.schema.json).
*/}}
{{- define "kworkerd.workerdImageChannelsFlag" -}}
{{- $pairs := list -}}
{{- range $name := keys .Values.workerdImageChannels | sortAlpha -}}
{{- if not (mustRegexMatch `^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$` $name) -}}
{{- fail (printf "workerdImageChannels key %q must match ^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$" $name) -}}
{{- end -}}
{{- $ref := index $.Values.workerdImageChannels $name -}}
{{- if not (mustRegexMatch `^([a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?(:[0-9]+)?/)?[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)*(:[a-zA-Z0-9_][a-zA-Z0-9._-]*)?@sha256:[0-9a-f]{64}$` $ref) -}}
{{- fail (printf "workerdImageChannels.%s must be a digest-pinned image reference (repository[:tag]@sha256:<64 lower-case hex>)" $name) -}}
{{- end -}}
{{- $pairs = append $pairs (printf "%s=%s" $name $ref) -}}
{{- end -}}
{{- join "," $pairs -}}
{{- end -}}

{{- /*
Cross-field validation of the whole values tree. Fails closed on the first
violation; renders nothing on success. Called from deployment.yaml, which
every render evaluates.
*/}}
{{- define "kworkerd.validateValues" -}}
{{- $ns := .Release.Namespace -}}
{{- if eq .Values.credentialsSecretNamespace $ns -}}
{{- fail (printf "credentialsSecretNamespace %q must differ from the release namespace %q: the manager refuses credentials in the controller namespace, which holds the HMAC key" .Values.credentialsSecretNamespace $ns) -}}
{{- end -}}
{{- if hasKey .Values.workerdImageChannels "stable" -}}
{{- $stable := index .Values.workerdImageChannels "stable" -}}
{{- $workerd := include "kworkerd.workerdImage" . -}}
{{- if ne $stable $workerd -}}
{{- fail (printf "workerdImageChannels.stable is %q, which conflicts with image.workerd (%s): the two can never pin two different stable images" $stable $workerd) -}}
{{- end -}}
{{- end -}}
{{- if .Values.monitoring.service.enabled -}}
{{- $gated := or (and .Values.networkPolicy.enabled (ne .Values.monitoring.networkPolicy.prometheusNamespace "")) .Values.monitoring.allowUnrestrictedPlaintextMetrics -}}
{{- if not $gated -}}
{{- fail "monitoring.service.enabled exposes the plaintext metrics endpoint on :8080 and requires either networkPolicy.enabled: true with monitoring.networkPolicy.prometheusNamespace (TCP 8080 ingress strictly from the Prometheus namespace) or an explicit monitoring.allowUnrestrictedPlaintextMetrics: true" -}}
{{- end -}}
{{- end -}}
{{- if and (or .Values.monitoring.serviceMonitor.enabled .Values.monitoring.prometheusRule.enabled) (not .Values.monitoring.service.enabled) -}}
{{- fail "monitoring.serviceMonitor and monitoring.prometheusRule require monitoring.service.enabled: true (they select the metrics Service)" -}}
{{- end -}}
{{- if and (ne .Values.monitoring.networkPolicy.prometheusNamespace "") (not .Values.networkPolicy.enabled) -}}
{{- fail "monitoring.networkPolicy.prometheusNamespace requires networkPolicy.enabled: true" -}}
{{- end -}}
{{- if and (eq .Values.registryCA.configMap "") (ne .Values.registryCA.key "ca.crt") -}}
{{- fail "registryCA.key requires registryCA.configMap (the manager refuses --registry-ca-key without --registry-ca-configmap)" -}}
{{- end -}}
{{- if or (eq .Values.registryCA.key ".") (eq .Values.registryCA.key "..") (hasPrefix ".." .Values.registryCA.key) -}}
{{- fail (printf "registryCA.key %q is not a valid ConfigMap key" .Values.registryCA.key) -}}
{{- end -}}
{{- if and .Values.security.tenantAnnotationsPolicy.enabled (empty .Values.security.tenantAnnotationsPolicy.adminGroups) -}}
{{- fail "security.tenantAnnotationsPolicy.enabled requires at least one security.tenantAnnotationsPolicy.adminGroups entry (without it the guardrail locks out the cluster administrators the operator annotations exist for)" -}}
{{- end -}}
{{- end -}}

{{- /*
Validates networkPolicy.apiCidrs like hack/render-install.sh --api-cidr:
1..4 canonical IPv4/IPv6 CIDRs, no 0.0.0.0/0, no ::/0, no 192.0.2.0/24 or
::/128 placeholder, no host bits, no duplicates. Fails on the first
violation; renders nothing on success.
*/}}
{{- define "kworkerd.validateApiCidrs" -}}
{{- $cidrs := . -}}
{{- if eq (len $cidrs) 0 -}}
{{- fail "networkPolicy.enabled requires 1..4 networkPolicy.apiCidrs (canonical IPv4/IPv6 CIDRs of the API server, for example 10.96.0.1/32 or fd00:10:96::1/128)" -}}
{{- end -}}
{{- if gt (len $cidrs) 4 -}}
{{- fail (printf "networkPolicy.apiCidrs accepts at most 4 CIDRs (got %d)" (len $cidrs)) -}}
{{- end -}}
{{- if ne (len $cidrs) (len (uniq $cidrs)) -}}
{{- fail (printf "networkPolicy.apiCidrs holds duplicate entries: %v" $cidrs) -}}
{{- end -}}
{{- range $cidr := $cidrs -}}
{{- if or (eq $cidr "0.0.0.0/0") (eq $cidr "::/0") -}}
{{- fail (printf "networkPolicy.apiCidrs must not cover the whole address space: %q" $cidr) -}}
{{- end -}}
{{- if or (eq $cidr "192.0.2.0/24") (eq $cidr "::/128") -}}
{{- fail (printf "networkPolicy.apiCidrs must not be the placeholder/unspecified %q" $cidr) -}}
{{- end -}}
{{- if contains ":" $cidr -}}
{{- include "kworkerd.validateIPv6Cidr" $cidr -}}
{{- else -}}
{{- include "kworkerd.validateIPv4Cidr" $cidr -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* Validates one IPv4 CIDR: shape, octet range, prefix range, no host bits. */}}
{{- define "kworkerd.validateIPv4Cidr" -}}
{{- $cidr := . -}}
{{- if not (mustRegexMatch `^([0-9]{1,3}\.){3}[0-9]{1,3}/[0-9]{1,2}$` $cidr) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q is not an IPv4 CIDR (want a.b.c.d/prefix)" $cidr) -}}
{{- end -}}
{{- $parts := splitList "/" $cidr -}}
{{- $octets := splitList "." (index $parts 0) -}}
{{- $prefix := int (index $parts 1) -}}
{{- if ne (printf "%d" $prefix) (index $parts 1) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has a non-canonical prefix length" $cidr) -}}
{{- end -}}
{{- range $i, $o := $octets -}}
{{- $n := int $o -}}
{{- if or (lt $n 0) (gt $n 255) (ne (printf "%d" $n) $o) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has an invalid octet %q" $cidr $o) -}}
{{- end -}}
{{- end -}}
{{- if or (lt $prefix 0) (gt $prefix 32) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has an invalid prefix length (want 0..32)" $cidr) -}}
{{- end -}}
{{- $hostBits := int (sub 32 $prefix) -}}
{{- $fullOctets := int (div $hostBits 8) -}}
{{- $remBits := int (mod $hostBits 8) -}}
{{- range $i, $o := $octets -}}
{{- if ge (int $i) (int (sub 4 $fullOctets)) -}}
{{- if ne (int $o) 0 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q must be a canonical CIDR without host bits" $cidr) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if gt $remBits 0 -}}
{{- $boundary := int (index $octets (int (sub 3 $fullOctets))) -}}
{{- $factor := int (index (list 1 2 4 8 16 32 64 128) $remBits) -}}
{{- if ne (int (mod $boundary $factor)) 0 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q must be a canonical CIDR without host bits" $cidr) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /*
Validates one IPv6 CIDR: shape, prefix range, and no host bits. The address
may use one :: compression; it is expanded to the full 8 groups and the low
(128 - prefix) bits must be zero, so only canonical prefixes pass (matching
hack/render-install.sh).
*/}}
{{- define "kworkerd.validateIPv6Cidr" -}}
{{- $cidr := . -}}
{{- if not (mustRegexMatch `^[0-9a-f:]+/[0-9]{1,3}$` $cidr) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q is not a lowercase IPv6 CIDR (want groups/prefix)" $cidr) -}}
{{- end -}}
{{- $parts := splitList "/" $cidr -}}
{{- $addr := index $parts 0 -}}
{{- $prefix := int (index $parts 1) -}}
{{- if ne (printf "%d" $prefix) (index $parts 1) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has a non-canonical prefix length" $cidr) -}}
{{- end -}}
{{- if or (lt $prefix 0) (gt $prefix 128) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has an invalid prefix length (want 0..128)" $cidr) -}}
{{- end -}}
{{- $groups := list -}}
{{- if contains "::" $addr -}}
{{- $halves := splitList "::" $addr -}}
{{- if gt (len $halves) 2 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q holds more than one ::" $cidr) -}}
{{- end -}}
{{- $lgroups := list -}}
{{- if ne (index $halves 0) "" -}}
{{- $lgroups = splitList ":" (index $halves 0) -}}
{{- end -}}
{{- $rgroups := list -}}
{{- if ne (index $halves 1) "" -}}
{{- $rgroups = splitList ":" (index $halves 1) -}}
{{- end -}}
{{- $missing := int (sub 8 (add (len $lgroups) (len $rgroups))) -}}
{{- if lt $missing 1 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q: :: must compress at least one group" $cidr) -}}
{{- end -}}
{{- range $g := $lgroups -}}
{{- $groups = append $groups $g -}}
{{- end -}}
{{- range $i := until $missing -}}
{{- $groups = append $groups "0" -}}
{{- end -}}
{{- range $g := $rgroups -}}
{{- $groups = append $groups $g -}}
{{- end -}}
{{- else -}}
{{- $groups = splitList ":" $addr -}}
{{- if ne (len $groups) 8 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q must hold exactly 8 groups without ::" $cidr) -}}
{{- end -}}
{{- end -}}
{{- $pad := list "" "000" "00" "0" "" -}}
{{- $hex := "" -}}
{{- range $g := $groups -}}
{{- if not (mustRegexMatch `^[0-9a-f]{1,4}$` $g) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has an invalid group %q" $cidr $g) -}}
{{- end -}}
{{- $hex = printf "%s%s%s" $hex (index $pad (len $g)) $g -}}
{{- end -}}
{{- $hostBits := int (sub 128 $prefix) -}}
{{- $fullDigits := int (div $hostBits 4) -}}
{{- $remBits := int (mod $hostBits 4) -}}
{{- $digits := splitList "" $hex -}}
{{- range $i, $d := $digits -}}
{{- if ge (int $i) (int (sub 32 $fullDigits)) -}}
{{- if ne $d "0" -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q must be a canonical CIDR without host bits" $cidr) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if gt $remBits 0 -}}
{{- $hexvals := dict "0" 0 "1" 1 "2" 2 "3" 3 "4" 4 "5" 5 "6" 6 "7" 7 "8" 8 "9" 9 "a" 10 "b" 11 "c" 12 "d" 13 "e" 14 "f" 15 -}}
{{- $boundary := int (index $hexvals (index $digits (int (sub 31 $fullDigits)))) -}}
{{- $factor := int (index (list 1 2 4 8) $remBits) -}}
{{- if ne (int (mod $boundary $factor)) 0 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q must be a canonical CIDR without host bits" $cidr) -}}
{{- end -}}
{{- end -}}
{{- end -}}
