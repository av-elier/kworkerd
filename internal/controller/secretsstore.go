package controller

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// MaxSecretsStoreRefs caps spec.env.secretsStoreRefs entries per Worker
// (matching MaxConfigMapRefs and MaxSecretRefs).
const MaxSecretsStoreRefs = 32

var (
	// secretsStoreEnvNamePattern enforces a portable C_IDENTIFIER starting with
	// an ASCII letter or underscore so leading-digit names (e.g. "123NUM",
	// rejected on Kubernetes 1.28.3 and accepted on 1.35.0) fail consistently.
	secretsStoreEnvNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

	// reservedWorkerdEnvPrefixes and reservedWorkerdEnvNames cover operator-set
	// env vars, the pinned workerd 2026-12-17 image surface (workerd serve --help
	// in probe-6-2-workerd.log and Config.Env PATH/SSL_CERT_FILE in
	// probe-6-2-env.log), and POSIX/glibc/proxy/loader variables. Review both
	// lists whenever --workerd-image advances. POD_ is reserved defensively for
	// POD_IP.
	reservedWorkerdEnvPrefixes = []string{
		"WORKERD_",
		"AWS_",
		"GOOGLE_",
		"AZURE_",
		"OTEL_",
		"SSL_",
		"POD_",
		"ECS_",
		"LD_",
		"KUBERNETES_",
		"GLIBC_",
		"MALLOC_",
		"RUST_",
		"V8_",
	}
	reservedWorkerdEnvNames = map[string]struct{}{
		"HTTP_PROXY":   {},
		"HTTPS_PROXY":  {},
		"NO_PROXY":     {},
		"ALL_PROXY":    {},
		"PATH":         {},
		"HOME":         {},
		"TMPDIR":       {},
		"TMP":          {},
		"TEMP":         {},
		"USER":         {},
		"LOGNAME":      {},
		"SHELL":        {},
		"IFS":          {},
		"ENV":          {},
		"BASH_ENV":     {},
		"NODE_OPTIONS": {},
		"GODEBUG":      {},
		"HOSTALIASES":  {},
		"RES_OPTIONS":  {},
		"LOCALDOMAIN":  {},
		"TZDIR":        {},
		"NLSPATH":      {},
		"LOCPATH":      {},
		"GCONV_PATH":   {},
		"GETCONF_DIR":  {},
		"HOSTNAME":     {},
	}
)

// NormalizeSecretsStoreName applies workerd 2026-12-17's 1:1 secrets_store_secrets
// env-var normalization: ASCII letters upper-cased, digits preserved, and every
// other byte mapped to '_' without collapsing runs or trimming edges.
func NormalizeSecretsStoreName(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'a' && c <= 'z':
			b.WriteByte(c - ('a' - 'A'))
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
			b.WriteByte(c)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func isReservedWorkerdEnvName(name string) bool {
	if _, ok := reservedWorkerdEnvNames[name]; ok {
		return true
	}
	for _, prefix := range reservedWorkerdEnvPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// validateWorkerSecretRefName performs static safety checks shared by all five
// Worker Secret-reference paths before any Secret read or Deployment SSA.
// Error messages name only the field path, never raw tenant values.
func validateWorkerSecretRefName(worker *v1alpha1.Worker, refName, field, systemNamespace string) error {
	if len(validation.IsDNS1123Subdomain(refName)) > 0 {
		return fmt.Errorf("%s is not a valid Secret name", field)
	}
	if systemNamespace != "" && worker.GetNamespace() == systemNamespace && refName == hmackey.SecretName {
		return fmt.Errorf("%s refuses to reference operator HMAC key Secret", field)
	}
	if refName == ClusterKeyName(worker) || refName == StoreCredsName(worker) {
		return fmt.Errorf("%s refuses to reference operator-managed Secret", field)
	}
	return nil
}

// resolveSecretsStoreEnv resolves spec.env.secretsStoreRefs into deterministic
// bare-<NAME> EnvVars backed by SecretKeyRef (zero Secret values are copied,
// logged, or stored in status). Both keyed and keyless refs are read via the
// uncached direct reader so ServiceAccountToken and kworkerd-managed Secrets
// (including sibling Workers' Secrets in the same namespace) are refused
// uniformly, and keyed vs keyless missing Secrets report ReferenceNotFound
// consistently.
func resolveSecretsStoreEnv(ctx context.Context, direct ctrlclient.Reader, worker *v1alpha1.Worker, systemNamespace string) (envVars []corev1.EnvVar, inputsCond *v1alpha1.Condition, invalidErr error, err error) {
	envVars, _, inputsCond, invalidErr, err = resolveSecretsStoreEnvWithMemo(ctx, direct, worker, systemNamespace, map[string]cachedSecretMeta{})
	return envVars, inputsCond, invalidErr, err
}

func resolveSecretsStoreEnvWithMemo(ctx context.Context, direct ctrlclient.Reader, worker *v1alpha1.Worker, systemNamespace string, memo map[string]cachedSecretMeta) (envVars []corev1.EnvVar, refVersions []refDigestEntry, inputsCond *v1alpha1.Condition, invalidErr error, err error) {
	if worker.Spec.Env == nil || len(worker.Spec.Env.SecretsStoreRefs) == 0 {
		return nil, nil, nil, nil, nil
	}
	refs := worker.Spec.Env.SecretsStoreRefs
	if len(refs) > MaxSecretsStoreRefs {
		return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs count (%d) must not exceed %d", len(refs), MaxSecretsStoreRefs), nil
	}
	bindingConflict := func(msg string) *v1alpha1.Condition {
		return conditionPointer(NewCondition(CondInputsReady, False, ReasonBindingNameConflict, msg))
	}
	refNotFound := func(msg string) *v1alpha1.Condition {
		return conditionPointer(NewCondition(CondInputsReady, False, ReasonReferenceNotFound, msg))
	}

	// Pre-flight bounds, static name guards, and leading-digit prefix check
	// (run before any direct.Get so invalid optional missing refs still fail).
	for i, ref := range refs {
		if verr := validateWorkerSecretRefName(worker, ref.Name, fmt.Sprintf("spec.env.secretsStoreRefs[%d].name", i), systemNamespace); verr != nil {
			return nil, nil, nil, verr, nil
		}
		if len(ref.Keys) > stagercontract.MaxEnvRefKeys {
			return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d].keys count (%d) must not exceed %d", i, len(ref.Keys), stagercontract.MaxEnvRefKeys), nil
		}
		prefix := ""
		if ref.Prefix != nil {
			if len(*ref.Prefix) > stagercontract.MaxBindingNameLen {
				return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d].prefix exceeds %d bytes", i, stagercontract.MaxBindingNameLen), nil
			}
			prefix = *ref.Prefix
		}
		if prefix != "" {
			normPrefix := NormalizeSecretsStoreName(prefix)
			if normPrefix[0] >= '0' && normPrefix[0] <= '9' {
				return nil, nil, bindingConflict(fmt.Sprintf("spec.env.secretsStoreRefs[%d].prefix normalizes to an invalid env var name (must not start with a digit)", i)), nil, nil
			}
		}
		for j, km := range ref.Keys {
			if !stagercontract.ValidConfigKey(km.Key) {
				return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d].keys[%d].key is not a valid Secret key", i, j), nil
			}
			as := ""
			if km.As != nil {
				if len(*km.As) > stagercontract.MaxBindingNameLen {
					return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d].keys[%d].as exceeds %d bytes", i, j, stagercontract.MaxBindingNameLen), nil
				}
				as = *km.As
			}
			base := km.Key
			if as != "" {
				base = as
			}
			if len(prefix)+len(base) > stagercontract.MaxBindingNameLen {
				return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d].keys[%d] resulting env var name exceeds %d bytes", i, j, stagercontract.MaxBindingNameLen), nil
			}
		}
	}

	seen := map[string]struct{}{}
	total := 0
	for i, ref := range refs {
		prefix := ""
		if ref.Prefix != nil {
			prefix = *ref.Prefix
		}
		optional := ref.Optional != nil && *ref.Optional
		var optPtr *bool
		if optional {
			optPtr = ptr.To(true)
		}

		meta, getErr := fetchSecretMeta(ctx, direct, worker.GetNamespace(), ref.Name, memo)
		if getErr != nil {
			return nil, nil, nil, nil, fmt.Errorf("reading Secret referenced by spec.env.secretsStoreRefs[%d]: %w", i, getErr)
		}
		if !meta.found {
			if optional {
				refVersions = append(refVersions, refDigestEntry{kind: "secrets-store", name: ref.Name})
				continue
			}
			return nil, nil, refNotFound(fmt.Sprintf("Secret %s/%s referenced by spec.env.secretsStoreRefs[%d] does not exist", worker.GetNamespace(), ref.Name, i)), nil, nil
		}
		if meta.isSAToken {
			return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d] refuses to reference a service-account token Secret", i), nil
		}
		if meta.isManaged {
			return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d] refuses to reference a kworkerd-managed Secret", i), nil
		}
		refVersions = append(refVersions, refDigestEntry{
			kind:            "secrets-store",
			name:            ref.Name,
			uid:             string(meta.uid),
			resourceVersion: meta.rv,
		})

		type entry struct {
			key    string
			target string
		}
		var entries []entry
		if len(ref.Keys) > 0 {
			for _, km := range ref.Keys {
				if _, exists := meta.keys[km.Key]; !exists {
					if optional {
						continue
					}
					return nil, nil, refNotFound(fmt.Sprintf("Secret %s/%s referenced by spec.env.secretsStoreRefs[%d] is missing a required key", worker.GetNamespace(), ref.Name, i)), nil, nil
				}
				base := km.Key
				if km.As != nil && *km.As != "" {
					base = *km.As
				}
				entries = append(entries, entry{key: km.Key, target: prefix + base})
			}
		} else {
			if len(meta.keys) > stagercontract.MaxEnvRefKeys {
				return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d] Secret key count (%d) exceeds %d", i, len(meta.keys), stagercontract.MaxEnvRefKeys), nil
			}
			for _, k := range slices.Sorted(maps.Keys(meta.keys)) {
				if len(prefix)+len(k) > stagercontract.MaxBindingNameLen {
					return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs[%d] resulting env var name exceeds %d bytes", i, stagercontract.MaxBindingNameLen), nil
				}
				entries = append(entries, entry{key: k, target: prefix + k})
			}
		}

		for _, e := range entries {
			if total >= stagercontract.MaxEnvOverlayEntries {
				return nil, nil, nil, fmt.Errorf("spec.env.secretsStoreRefs total entries exceed %d", stagercontract.MaxEnvOverlayEntries), nil
			}
			total++
			envName := NormalizeSecretsStoreName(e.target)
			if len(envName) > stagercontract.MaxBindingNameLen || !secretsStoreEnvNamePattern.MatchString(envName) {
				return nil, nil, bindingConflict(fmt.Sprintf("spec.env.secretsStoreRefs[%d] normalizes to an invalid env var name", i)), nil, nil
			}
			if isReservedWorkerdEnvName(envName) {
				return nil, nil, bindingConflict(fmt.Sprintf("spec.env.secretsStoreRefs[%d] shadows a reserved runtime or operator environment variable", i)), nil, nil
			}
			if _, dup := seen[envName]; dup {
				return nil, nil, bindingConflict(fmt.Sprintf("spec.env.secretsStoreRefs[%d] produces a duplicate normalized environment variable name", i)), nil, nil
			}
			seen[envName] = struct{}{}
			envVars = append(envVars, corev1.EnvVar{
				Name: envName,
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name},
						Key:                  e.key,
						Optional:             optPtr,
					},
				},
			})
		}
	}

	sort.Slice(envVars, func(i, j int) bool { return envVars[i].Name < envVars[j].Name })
	return envVars, refVersions, nil, nil, nil
}
