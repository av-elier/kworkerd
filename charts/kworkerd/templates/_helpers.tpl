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
enabled (the metrics-overlay.yaml of config/monitoring). Fails when
metrics.bindAddress is "0" while the metrics Service is enabled (the
Service would target a disabled endpoint), so every caller — the Deployment
args and port, the Service, the NetworkPolicy ingress, NOTES — fails with
the same message regardless of template render order.
*/}}
{{- define "kworkerd.metricsBindAddress" -}}
{{- if .Values.metrics.bindAddress -}}
{{- if and (eq .Values.metrics.bindAddress "0") .Values.monitoring.service.enabled -}}
{{- fail "monitoring.service.enabled requires the metrics endpoint: metrics.bindAddress cannot be \"0\"" -}}
{{- end -}}
{{- .Values.metrics.bindAddress -}}
{{- else if .Values.monitoring.service.enabled -}}
:8080
{{- else -}}
127.0.0.1:8080
{{- end -}}
{{- end -}}

{{- /*
Extracts the numeric TCP port from a bind address (":8080", "127.0.0.1:8080",
"[::1]:8080"). Fails cleanly when the address carries no valid port
(1..65535), so an enabled probe or metrics endpoint can never render a
broken containerPort, Service targetPort, or NetworkPolicy ingress port.
*/}}
{{- define "kworkerd.bindPort" -}}
{{- $addr := . -}}
{{- $portStr := last (splitList ":" $addr) -}}
{{- if or (eq $portStr "") (eq $portStr $addr) -}}
{{- fail (printf "bind address %q must be host:port with a numeric port (or \"0\" to disable the endpoint)" $addr) -}}
{{- end -}}
{{- if not (mustRegexMatch `^[0-9]+$` $portStr) -}}
{{- fail (printf "bind address %q has a non-numeric port %q" $addr $portStr) -}}
{{- end -}}
{{- $port := int $portStr -}}
{{- if or (lt $port 1) (gt $port 65535) -}}
{{- fail (printf "bind address %q has port %q outside 1..65535" $addr $portStr) -}}
{{- end -}}
{{- $port -}}
{{- end -}}

{{- /*
Parses a Go-style duration of integer <amount><unit> tokens (units ms, s, m,
h; the bare string "0" is zero) into whole nanoseconds, so validateValues can
enforce the manager's duration bounds (--store-probe-interval, --purge-deadline,
--leader-*) in pure template. Fails on any other shape.
*/}}
{{- define "kworkerd.durationNanos" -}}
{{- $d := . -}}
{{- if not (mustRegexMatch `^(0|([0-9]+(ms|s|m|h))+)$` $d) -}}
{{- fail (printf "%q is not a Go duration of integer ms/s/m/h tokens (for example 30s, 4m30s, 1h, or \"0\")" $d) -}}
{{- end -}}
{{- if eq $d "0" -}}
{{- 0 -}}
{{- else -}}
{{- $total := 0 -}}
{{- $rest := $d -}}
{{- range $i := until 32 -}}
{{- if ne $rest "" -}}
{{- $tok := regexFind `^[0-9]+(ms|s|m|h)` $rest -}}
{{- if eq $tok "" -}}
{{- fail (printf "duration %q has an invalid token at %q" $d $rest) -}}
{{- end -}}
{{- $unit := regexReplaceAll `^[0-9]+` $tok "" -}}
{{- $amountStr := trimSuffix $unit $tok -}}
{{- if gt (len $amountStr) 7 -}}
{{- fail (printf "duration %q token %q is too large" $d $tok) -}}
{{- end -}}
{{- $amount := int $amountStr -}}
{{- if gt $amount 2000000 -}}
{{- fail (printf "duration %q token %q is too large" $d $tok) -}}
{{- end -}}
{{- $unitNanos := 0 -}}
{{- if eq $unit "ms" -}}{{- $unitNanos = 1000000 -}}
{{- else if eq $unit "s" -}}{{- $unitNanos = 1000000000 -}}
{{- else if eq $unit "m" -}}{{- $unitNanos = 60000000000 -}}
{{- else if eq $unit "h" -}}{{- $unitNanos = 3600000000000 -}}
{{- else -}}{{- fail (printf "duration %q has an unsupported unit %q (want ms, s, m, or h)" $d $unit) -}}{{- end -}}
{{- $tokenNanos := mul $amount $unitNanos -}}
{{- if gt $tokenNanos 3600000000000000 -}}
{{- fail (printf "duration %q token %q exceeds the supported maximum of 1000h" $d $tok) -}}
{{- end -}}
{{- $total = add $total $tokenNanos -}}
{{- if gt $total 3600000000000000 -}}
{{- fail (printf "duration %q exceeds the supported maximum of 1000h" $d) -}}
{{- end -}}
{{- $rest = trimPrefix $tok $rest -}}
{{- end -}}
{{- end -}}
{{- if ne $rest "" -}}
{{- fail (printf "duration %q has too many tokens" $d) -}}
{{- end -}}
{{- $total -}}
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
{{- if and (ne .Values.route.defaultGatewaySectionName "") (eq .Values.route.defaultGateway "") -}}
{{- fail "route.defaultGatewaySectionName requires route.defaultGateway (--default-gateway-section-name)" -}}
{{- end -}}
{{- if ne .Values.route.defaultDomain "" -}}
{{- range $label := splitList "." .Values.route.defaultDomain -}}
{{- if gt (len $label) 63 -}}
{{- fail (printf "route.defaultDomain label %q exceeds 63 characters" $label) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if ne (len .Values.route.allowedDomains) (len (uniq .Values.route.allowedDomains)) -}}
{{- fail "route.allowedDomains contains duplicate entries" -}}
{{- end -}}
{{- range $d := .Values.route.allowedDomains -}}
{{- range $label := splitList "." $d -}}
{{- if gt (len $label) 63 -}}
{{- fail (printf "route.allowedDomains entry %q has label %q exceeding 63 characters" $d $label) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if ne (len .Values.route.allowedGateways) (len (uniq .Values.route.allowedGateways)) -}}
{{- fail "route.allowedGateways contains duplicate entries" -}}
{{- end -}}
{{- if or (eq .Values.registryCA.key ".") (eq .Values.registryCA.key "..") (hasPrefix ".." .Values.registryCA.key) -}}
{{- fail (printf "registryCA.key %q is not a valid ConfigMap key" .Values.registryCA.key) -}}
{{- end -}}
{{- if and .Values.security.tenantAnnotationsPolicy.enabled (empty .Values.security.tenantAnnotationsPolicy.adminGroups) -}}
{{- fail "security.tenantAnnotationsPolicy.enabled requires at least one security.tenantAnnotationsPolicy.adminGroups entry (without it the guardrail locks out the cluster administrators the operator annotations exist for)" -}}
{{- end -}}
{{- /* podLabels must not collide with the fixed selector labels. */}}
{{- if hasKey .Values.podLabels "app.kubernetes.io/name" -}}
{{- fail "podLabels must not set app.kubernetes.io/name: the chart fixes it to kworkerd and the Deployment selector, Service selector, and NetworkPolicy podSelector all depend on it" -}}
{{- end -}}
{{- if hasKey .Values.podLabels "app.kubernetes.io/component" -}}
{{- fail "podLabels must not set app.kubernetes.io/component: the chart fixes it to manager and the Deployment selector, Service selector, and NetworkPolicy podSelector all depend on it" -}}
{{- end -}}
{{- /* adminGroups: no control characters (the schema already rejects quotes, backslash, CR, and LF). */}}
{{- range $g := .Values.security.tenantAnnotationsPolicy.adminGroups -}}
{{- if mustRegexMatch `[\x00-\x1f\x7f]` $g -}}
{{- fail (printf "security.tenantAnnotationsPolicy.adminGroups entry %q contains a control character" $g) -}}
{{- end -}}
{{- end -}}
{{- /*
allowedBearerRealms, matching stagercontract.ParseAllowedBearerRealms and
hack/render-install.sh: no wildcards, userinfo, commas, percent-encoding,
whitespace, control characters, query, or fragment; a numeric port in
1..65535; and the scheme must match allowHttpRegistry (http only when
allowHttpRegistry is true, https otherwise).
*/}}
{{- range $realm := .Values.allowedBearerRealms -}}
{{- if mustRegexMatch `[\x00-\x20\x7f]` $realm -}}
{{- fail (printf "allowedBearerRealms entry %q contains whitespace or a control character" $realm) -}}
{{- end -}}
{{- if mustRegexMatch `[*@,%?#]` $realm -}}
{{- fail (printf "allowedBearerRealms entry %q must not contain *, @, a comma, %%, ?, or # (no wildcards, userinfo, percent-encoding, query, or fragment)" $realm) -}}
{{- end -}}
{{- if not (mustRegexMatch `^https?://[^/:]+(:[0-9]+)?(/[^\s]*)?$` $realm) -}}
{{- fail (printf "allowedBearerRealms entry %q must be an http(s)://host[:port][/path] origin" $realm) -}}
{{- end -}}
{{- $schemeHTTP := hasPrefix "http://" $realm -}}
{{- if and $.Values.allowHttpRegistry (not $schemeHTTP) -}}
{{- fail (printf "allowedBearerRealms entry %q must use http:// when allowHttpRegistry is true" $realm) -}}
{{- end -}}
{{- if and (not $.Values.allowHttpRegistry) $schemeHTTP -}}
{{- fail (printf "allowedBearerRealms entry %q must use https:// (http:// requires allowHttpRegistry: true)" $realm) -}}
{{- end -}}
{{- $authority := index (splitList "/" (trimPrefix "https://" (trimPrefix "http://" $realm))) 0 -}}
{{- if contains ":" $authority -}}
{{- $port := int (index (splitList ":" $authority) 1) -}}
{{- if or (lt $port 1) (gt $port 65535) -}}
{{- fail (printf "allowedBearerRealms entry %q has a port outside 1..65535" $realm) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* Image repositories: registry host/path required, no ".." in the host, port 1..65535 (hack/render-install.sh). */}}
{{- range $name, $img := dict "manager" .Values.image.manager "stager" .Values.image.stager "workerd" .Values.image.workerd -}}
{{- if not (contains "/" $img.repository) -}}
{{- fail (printf "image.%s.repository %q must include the registry host and path (host/path)" $name $img.repository) -}}
{{- end -}}
{{- $host := index (splitList "/" $img.repository) 0 -}}
{{- if contains ".." $host -}}
{{- fail (printf "image.%s.repository %q has an invalid registry host (no consecutive dots)" $name $img.repository) -}}
{{- end -}}
{{- if contains ":" $host -}}
{{- $port := int (index (splitList ":" $host) 1) -}}
{{- if or (lt $port 1) (gt $port 65535) -}}
{{- fail (printf "image.%s.repository %q has a registry port outside 1..65535" $name $img.repository) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* Durations, matching the manager's flag validation. */}}
{{- $storeProbeNanos := int (include "kworkerd.durationNanos" .Values.storeProbeInterval) -}}
{{- if and (ne $storeProbeNanos 0) (lt $storeProbeNanos 5000000000) -}}
{{- fail (printf "storeProbeInterval %q must be \"0\" or at least 5s (--store-probe-interval)" .Values.storeProbeInterval) -}}
{{- end -}}
{{- $purgeNanos := int (include "kworkerd.durationNanos" .Values.purgeDeadline) -}}
{{- if or (lt $purgeNanos 15000000000) (gt $purgeNanos 3600000000000) -}}
{{- fail (printf "purgeDeadline %q must be between 15s and 1h (--purge-deadline)" .Values.purgeDeadline) -}}
{{- end -}}
{{- if .Values.leaderElection.enabled -}}
{{- $leaseNanos := int (include "kworkerd.durationNanos" .Values.leaderElection.leaseDuration) -}}
{{- $renewNanos := int (include "kworkerd.durationNanos" .Values.leaderElection.renewDeadline) -}}
{{- $retryNanos := int (include "kworkerd.durationNanos" .Values.leaderElection.retryPeriod) -}}
{{- if or (le $leaseNanos 0) (le $renewNanos 0) (le $retryNanos 0) -}}
{{- fail "leaderElection leaseDuration, renewDeadline, and retryPeriod must all be positive" -}}
{{- end -}}
{{- if or (ge $renewNanos $leaseNanos) (ge $retryNanos $renewNanos) -}}
{{- fail (printf "leaderElection must satisfy retryPeriod (%s) < renewDeadline (%s) < leaseDuration (%s)" .Values.leaderElection.retryPeriod .Values.leaderElection.renewDeadline .Values.leaderElection.leaseDuration) -}}
{{- end -}}
{{- end -}}
{{- /* Bind addresses: "0" disables the endpoint; anything else must carry a valid port. */}}
{{- if ne .Values.healthProbeBindAddress "0" -}}
{{- $_ := include "kworkerd.bindPort" .Values.healthProbeBindAddress -}}
{{- end -}}
{{- if and (ne .Values.metrics.bindAddress "") (ne .Values.metrics.bindAddress "0") -}}
{{- $_ := include "kworkerd.bindPort" .Values.metrics.bindAddress -}}
{{- end -}}
{{- if .Values.monitoring.service.enabled -}}
{{- $_ := include "kworkerd.bindPort" (include "kworkerd.metricsBindAddress" .) -}}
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
{{- $canon := list -}}
{{- range $cidr := $cidrs -}}
{{- if or (eq $cidr "0.0.0.0/0") (eq $cidr "::/0") -}}
{{- fail (printf "networkPolicy.apiCidrs must not cover the whole address space: %q" $cidr) -}}
{{- end -}}
{{- if or (eq $cidr "192.0.2.0/24") (eq $cidr "::/128") -}}
{{- fail (printf "networkPolicy.apiCidrs must not be the placeholder/unspecified %q" $cidr) -}}
{{- end -}}
{{- if contains ":" $cidr -}}
{{- include "kworkerd.validateIPv6Cidr" $cidr -}}
{{- $canon = append $canon (include "kworkerd.canonicalIPv6Cidr" $cidr) -}}
{{- else -}}
{{- include "kworkerd.validateIPv4Cidr" $cidr -}}
{{- $canon = append $canon $cidr -}}
{{- end -}}
{{- end -}}
{{- /* Deduplicate on the canonical <addr>/<prefix> forms, so two spellings of the same network collide. */}}
{{- if ne (len $canon) (len (uniq $canon)) -}}
{{- fail (printf "networkPolicy.apiCidrs holds duplicate entries: %v" $cidrs) -}}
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
{{- if eq $prefix 0 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q must not cover the whole address space (prefix 0)" $cidr) -}}
{{- end -}}
{{- range $i, $o := $octets -}}
{{- $n := int $o -}}
{{- if or (lt $n 0) (gt $n 255) (ne (printf "%d" $n) $o) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has an invalid octet %q" $cidr $o) -}}
{{- end -}}
{{- end -}}
{{- if or (lt $prefix 0) (gt $prefix 32) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has an invalid prefix length (want 1..32)" $cidr) -}}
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
Validates one IPv6 CIDR and renders its canonical RFC 5952 form
(<addr>/<prefix>): the address expanded to the full 8 lowercase groups,
leading zeros stripped per group, and :: compressing only the longest run
of >=2 zero groups (leftmost on tie). Fails on any violation: bad shape,
prefix 0 or outside 1..128, more than one ::, :: compressing fewer than one
group, an invalid group, the all-zero unspecified address, or host bits set
(matching hack/render-install.sh, where Python's ipaddress rejects prefix 0,
the unspecified address, and any non-canonical spelling).
*/}}
{{- define "kworkerd.canonicalIPv6Cidr" -}}
{{- $cidr := . -}}
{{- if not (mustRegexMatch `^[0-9a-f:]+/[0-9]{1,3}$` $cidr) -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q is not a lowercase IPv6 CIDR (want groups/prefix)" $cidr) -}}
{{- end -}}
{{- $parts := splitList "/" $cidr -}}
{{- $addr := index $parts 0 -}}
{{- $prefixStr := index $parts 1 -}}
{{- $prefix := int $prefixStr -}}
{{- if ne (printf "%d" $prefix) $prefixStr -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has a non-canonical prefix length" $cidr) -}}
{{- end -}}
{{- if eq $prefix 0 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q must not cover the whole address space (prefix 0)" $cidr) -}}
{{- end -}}
{{- if gt $prefix 128 -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q has an invalid prefix length (want 1..128)" $cidr) -}}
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
{{- if eq $hex "00000000000000000000000000000000" -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q is the unspecified all-zero address" $cidr) -}}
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
{{- /* Canonical RFC 5952 form: strip leading zeros per group, then compress the longest run of >=2 zero groups (leftmost on tie). */}}
{{- $norm := list -}}
{{- range $g := $groups -}}
{{- $n := regexReplaceAll `^0+` $g "" -}}
{{- if eq $n "" -}}{{- $n = "0" -}}{{- end -}}
{{- $norm = append $norm $n -}}
{{- end -}}
{{- $bestStart := -1 -}}
{{- $bestLen := 0 -}}
{{- $curStart := -1 -}}
{{- $curLen := 0 -}}
{{- range $i, $g := $norm -}}
{{- if eq $g "0" -}}
{{- if lt $curStart 0 -}}{{- $curStart = int $i -}}{{- end -}}
{{- $curLen = add $curLen 1 -}}
{{- if gt $curLen $bestLen -}}{{- $bestStart = $curStart -}}{{- $bestLen = $curLen -}}{{- end -}}
{{- else -}}
{{- $curStart = -1 -}}
{{- $curLen = 0 -}}
{{- end -}}
{{- end -}}
{{- $canonAddr := "" -}}
{{- if ge $bestLen 2 -}}
{{- $left := list -}}
{{- range $i := until $bestStart -}}
{{- $left = append $left (index $norm $i) -}}
{{- end -}}
{{- $right := list -}}
{{- range $i := until (int (sub 8 (add $bestStart $bestLen))) -}}
{{- $right = append $right (index $norm (add (add $bestStart $bestLen) $i)) -}}
{{- end -}}
{{- $canonAddr = printf "%s::%s" (join ":" $left) (join ":" $right) -}}
{{- else -}}
{{- $canonAddr = join ":" $norm -}}
{{- end -}}
{{- printf "%s/%s" $canonAddr $prefixStr -}}
{{- end -}}

{{- /*
Validates one IPv6 CIDR: the entry must be exactly the canonical RFC 5952
form of its network. kworkerd.canonicalIPv6Cidr expands the address, rejects
prefix 0, the all-zero address, and host bits, and recomputes the canonical
string, which must equal the input byte-for-byte (so fd00::1/128 passes
while fd00:0:0:0:0:0:0:1/128 fails, exactly like hack/render-install.sh).
Renders nothing on success.
*/}}
{{- define "kworkerd.validateIPv6Cidr" -}}
{{- $cidr := . -}}
{{- $canon := include "kworkerd.canonicalIPv6Cidr" $cidr -}}
{{- if ne $canon $cidr -}}
{{- fail (printf "networkPolicy.apiCidrs entry %q is not in canonical RFC 5952 form (want %q): no leading zeros in any group, and :: only for the longest run of at least two zero groups (leftmost on tie)" $cidr $canon) -}}
{{- end -}}
{{- end -}}
