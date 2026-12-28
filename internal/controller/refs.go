package controller

import (
	"context"
	"fmt"
	"maps"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// refDigestEntry identifies one runtime-consumed Worker reference (plus its
// UID and resourceVersion) fed into the controller-keyed sourceDigest HMAC.
// No Secret or ConfigMap values ever enter this struct (D3).
type refDigestEntry struct {
	kind            string
	name            string
	uid             string
	resourceVersion string
}

// cachedSecretMeta caches immutable metadata/key-names of one Secret for the
// duration of a single reconcile (never storing Secret values and memoizing
// NotFound results via found: false).
type cachedSecretMeta struct {
	found       bool
	isSAToken   bool
	isDockercfg bool
	isManaged   bool
	uid         apitypes.UID
	rv          string
	keys        map[string]struct{}
}

// isKworkerdManagedObject reports whether obj is managed by kworkerd either
// via the managed-by label or via an OwnerReference to a Worker (closing the
// label-removal bypass on sibling Workers' Secrets and ConfigMaps).
func isKworkerdManagedObject(obj metav1.Object) bool {
	if obj.GetLabels()[ManagedByLabel] == ManagedByValue {
		return true
	}
	gv := v1alpha1.GroupVersion.String()
	for _, ref := range obj.GetOwnerReferences() {
		if ref.APIVersion == gv && ref.Kind == "Worker" {
			return true
		}
	}
	return false
}

// validateWorkerConfigMapRefName performs static safety checks on
// spec.env.configMapRefs[i].name before any Get or Deployment SSA.
func validateWorkerConfigMapRefName(worker *v1alpha1.Worker, refName, field string) error {
	if len(validation.IsDNS1123Subdomain(refName)) > 0 {
		return fmt.Errorf("%s is not a valid ConfigMap name", field)
	}
	if refName == SourceConfigMapName(worker) || refName == EnvOverlayConfigMapName(worker) || refName == StoreCAName(worker) || refName == RegistryCAName(worker) {
		return fmt.Errorf("%s refuses to reference operator-managed ConfigMap", field)
	}
	return nil
}

// validateServiceAccountName performs static DNS-1123 validation on
// spec.runtime.serviceAccountName before any Get or Deployment SSA.
func validateServiceAccountName(name string) error {
	if len(validation.IsDNS1123Subdomain(name)) > 0 {
		return fmt.Errorf("spec.runtime.serviceAccountName is not a valid ServiceAccount name")
	}
	return nil
}

// fetchSecretMeta fetches a Secret through direct once per reconcile and
// returns an immutable metadata/key-name summary with no values retained.
func fetchSecretMeta(ctx context.Context, direct ctrlclient.Reader, namespace, name string, memo map[string]cachedSecretMeta) (cachedSecretMeta, error) {
	if meta, ok := memo[name]; ok {
		return meta, nil
	}
	secret := &corev1.Secret{}
	if err := direct.Get(ctx, apitypes.NamespacedName{Namespace: namespace, Name: name}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			meta := cachedSecretMeta{found: false}
			memo[name] = meta
			return meta, nil
		}
		return cachedSecretMeta{}, err
	}
	keys := make(map[string]struct{}, len(secret.Data))
	for k := range maps.Keys(secret.Data) {
		keys[k] = struct{}{}
	}
	meta := cachedSecretMeta{
		found:       true,
		isSAToken:   secret.Type == corev1.SecretTypeServiceAccountToken,
		isDockercfg: secret.Type == corev1.SecretTypeDockercfg,
		isManaged:   isKworkerdManagedObject(secret),
		uid:         secret.GetUID(),
		rv:          secret.GetResourceVersion(),
		keys:        keys,
	}
	memo[name] = meta
	return meta, nil
}

// resolveWorkerRefs validates all Worker object references (configMapRefs,
// secretRefs, secretsStoreRefs, pullSecretRefs, imagePullSecrets,
// otlpHeadersSecretRef, serviceAccountName) using a single per-reconcile
// immutable Secret metadata memo, returning resolved secretsStoreRefs EnvVars
// and runtime refDigestEntries for computeReconciledDigest. Error and condition
// messages never contain Secret values or raw key names.
func resolveWorkerRefs(ctx context.Context, direct ctrlclient.Reader, worker *v1alpha1.Worker, systemNamespace string) (
	secretsStoreEnv []corev1.EnvVar,
	refVersions []refDigestEntry,
	absentOptionalCMs map[string]bool,
	absentOptionalSecs map[string]bool,
	inputsCond *v1alpha1.Condition,
	invalidErr error,
	err error,
) {
	ns := worker.GetNamespace()
	refNotFound := func(msg string) *v1alpha1.Condition {
		return conditionPointer(NewCondition(CondInputsReady, False, ReasonReferenceNotFound, msg))
	}
	secretMemo := map[string]cachedSecretMeta{}

	checkSecretCommon := func(field, refName string, optional bool) (cachedSecretMeta, *v1alpha1.Condition, error, error) {
		meta, gerr := fetchSecretMeta(ctx, direct, ns, refName, secretMemo)
		if gerr != nil {
			return cachedSecretMeta{}, nil, nil, fmt.Errorf("reading Secret referenced by %s: %w", field, gerr)
		}
		if !meta.found {
			if optional {
				return meta, nil, nil, nil
			}
			return meta, refNotFound(fmt.Sprintf("Secret %s/%s referenced by %s does not exist", ns, refName, field)), nil, nil
		}
		if meta.isSAToken {
			return meta, nil, fmt.Errorf("%s refuses to reference a service-account token Secret", field), nil
		}
		if meta.isManaged {
			return meta, nil, fmt.Errorf("%s refuses to reference a kworkerd-managed Secret", field), nil
		}
		return meta, nil, nil, nil
	}

	if worker.Spec.Env != nil {
		// 1. configMapRefs
		for i, ref := range worker.Spec.Env.ConfigMapRefs {
			field := fmt.Sprintf("spec.env.configMapRefs[%d]", i)
			optional := ref.Optional != nil && *ref.Optional
			cm := &corev1.ConfigMap{}
			if gerr := direct.Get(ctx, apitypes.NamespacedName{Namespace: ns, Name: ref.Name}, cm); gerr != nil {
				if apierrors.IsNotFound(gerr) {
					if optional {
						if absentOptionalCMs == nil {
							absentOptionalCMs = map[string]bool{}
						}
						absentOptionalCMs[ref.Name] = true
						refVersions = append(refVersions, refDigestEntry{kind: "cm", name: ref.Name})
						continue
					}
					return nil, nil, nil, nil, refNotFound(fmt.Sprintf("ConfigMap %s/%s referenced by %s does not exist", ns, ref.Name, field)), nil, nil
				}
				return nil, nil, nil, nil, nil, nil, fmt.Errorf("reading ConfigMap referenced by %s: %w", field, gerr)
			}
			if isKworkerdManagedObject(cm) {
				return nil, nil, nil, nil, nil, fmt.Errorf("%s refuses to reference a kworkerd-managed ConfigMap", field), nil
			}
			for _, km := range ref.Keys {
				_, inData := cm.Data[km.Key]
				if !inData {
					binVal, inBin := cm.BinaryData[km.Key]
					if !inBin {
						if optional {
							continue
						}
						return nil, nil, nil, nil, refNotFound(fmt.Sprintf("ConfigMap %s/%s referenced by %s is missing a required key", ns, ref.Name, field)), nil, nil
					}
					if !utf8.Valid(binVal) {
						return nil, nil, nil, nil, nil, fmt.Errorf("%s contains non-UTF-8 binaryData entry", field), nil
					}
				}
			}
			refVersions = append(refVersions, refDigestEntry{
				kind:            "cm",
				name:            ref.Name,
				uid:             string(cm.GetUID()),
				resourceVersion: cm.GetResourceVersion(),
			})
		}

		// 2. secretRefs
		for i, ref := range worker.Spec.Env.SecretRefs {
			field := fmt.Sprintf("spec.env.secretRefs[%d]", i)
			optional := ref.Optional != nil && *ref.Optional
			meta, nf, inv, gerr := checkSecretCommon(field, ref.Name, optional)
			if gerr != nil {
				return nil, nil, nil, nil, nil, nil, gerr
			}
			if inv != nil {
				return nil, nil, nil, nil, nil, inv, nil
			}
			if nf != nil {
				return nil, nil, nil, nil, nf, nil, nil
			}
			if !meta.found {
				if absentOptionalSecs == nil {
					absentOptionalSecs = map[string]bool{}
				}
				absentOptionalSecs[ref.Name] = true
				refVersions = append(refVersions, refDigestEntry{kind: "secret", name: ref.Name})
				continue
			}
			for _, km := range ref.Keys {
				if _, ok := meta.keys[km.Key]; !ok {
					if optional {
						continue
					}
					return nil, nil, nil, nil, refNotFound(fmt.Sprintf("Secret %s/%s referenced by %s is missing a required key", ns, ref.Name, field)), nil, nil
				}
			}
			refVersions = append(refVersions, refDigestEntry{
				kind:            "secret",
				name:            ref.Name,
				uid:             string(meta.uid),
				resourceVersion: meta.rv,
			})
		}

		// 3. secretsStoreRefs (reuses secretMemo — zero duplicate Gets).
		if len(worker.Spec.Env.SecretsStoreRefs) > 0 {
			var ssRefs []refDigestEntry
			secretsStoreEnv, ssRefs, inputsCond, invalidErr, err = resolveSecretsStoreEnvWithMemo(ctx, direct, worker, systemNamespace, secretMemo)
			if err != nil || invalidErr != nil || inputsCond != nil {
				return nil, nil, nil, nil, inputsCond, invalidErr, err
			}
			refVersions = append(refVersions, ssRefs...)
		}
	}

	// 4. source.oci.pullSecretRefs (excluded from refVersions: pull-time only).
	if worker.Spec.Source.OCI != nil {
		for i, ref := range worker.Spec.Source.OCI.PullSecretRefs {
			field := fmt.Sprintf("spec.source.oci.pullSecretRefs[%d]", i)
			meta, nf, inv, gerr := checkSecretCommon(field, ref.Name, false)
			if gerr != nil {
				return nil, nil, nil, nil, nil, nil, gerr
			}
			if inv != nil {
				return nil, nil, nil, nil, nil, inv, nil
			}
			if nf != nil {
				return nil, nil, nil, nil, nf, nil, nil
			}
			if _, ok := meta.keys[corev1.DockerConfigJsonKey]; !ok {
				return nil, nil, nil, nil, refNotFound(fmt.Sprintf("Secret %s/%s referenced by %s is missing a required key", ns, ref.Name, field)), nil, nil
			}
		}
	}

	if rt := worker.Spec.Runtime; rt != nil {
		// 5. runtime.imagePullSecrets (excluded from refVersions: pull-time only).
		for i, ref := range rt.ImagePullSecrets {
			field := fmt.Sprintf("spec.runtime.imagePullSecrets[%d]", i)
			meta, nf, inv, gerr := checkSecretCommon(field, ref.Name, false)
			if gerr != nil {
				return nil, nil, nil, nil, nil, nil, gerr
			}
			if inv != nil {
				return nil, nil, nil, nil, nil, inv, nil
			}
			if nf != nil {
				return nil, nil, nil, nil, nf, nil, nil
			}
			_, hasJSON := meta.keys[corev1.DockerConfigJsonKey]
			_, hasCfg := meta.keys[corev1.DockerConfigKey]
			if !hasJSON && (!meta.isDockercfg || !hasCfg) {
				return nil, nil, nil, nil, refNotFound(fmt.Sprintf("Secret %s/%s referenced by %s is missing a required key", ns, ref.Name, field)), nil, nil
			}
		}

		// 6. runtime.telemetry.otlpHeadersSecretRef (included in refVersions).
		if rt.Telemetry != nil && rt.Telemetry.OTLPHeadersSecretRef != nil {
			ref := rt.Telemetry.OTLPHeadersSecretRef
			field := "spec.runtime.telemetry.otlpHeadersSecretRef"
			meta, nf, inv, gerr := checkSecretCommon(field, ref.Name, false)
			if gerr != nil {
				return nil, nil, nil, nil, nil, nil, gerr
			}
			if inv != nil {
				return nil, nil, nil, nil, nil, inv, nil
			}
			if nf != nil {
				return nil, nil, nil, nil, nf, nil, nil
			}
			key := "headers"
			if ref.Key != nil && *ref.Key != "" {
				key = *ref.Key
			}
			if _, ok := meta.keys[key]; !ok {
				return nil, nil, nil, nil, refNotFound(fmt.Sprintf("Secret %s/%s referenced by %s is missing a required key", ns, ref.Name, field)), nil, nil
			}
			refVersions = append(refVersions, refDigestEntry{
				kind:            "otlp-secret",
				name:            ref.Name,
				uid:             string(meta.uid),
				resourceVersion: meta.rv,
			})
		}

		// 7. runtime.serviceAccountName (UID only so same-name replacement rolls
		// pods while harmless metadata edits do not).
		if rt.ServiceAccountName != nil {
			saName := *rt.ServiceAccountName
			sa := &corev1.ServiceAccount{}
			if gerr := direct.Get(ctx, apitypes.NamespacedName{Namespace: ns, Name: saName}, sa); gerr != nil {
				if apierrors.IsNotFound(gerr) {
					return nil, nil, nil, nil, refNotFound(fmt.Sprintf("ServiceAccount %s/%s referenced by spec.runtime.serviceAccountName does not exist", ns, saName)), nil, nil
				}
				return nil, nil, nil, nil, nil, nil, fmt.Errorf("reading ServiceAccount referenced by spec.runtime.serviceAccountName: %w", gerr)
			}
			refVersions = append(refVersions, refDigestEntry{
				kind: "sa",
				name: saName,
				uid:  string(sa.GetUID()),
			})
		}
	}

	return secretsStoreEnv, refVersions, absentOptionalCMs, absentOptionalSecs, nil, nil, nil
}
