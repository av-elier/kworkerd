package controller

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	// StoreCredsRevisionAnnotation triggers a Deployment rollout when gs://
	// static credentials rotate (s3:// auto-reloads AWS_CREDENTIALS_FILE
	// without restart and omits this annotation).
	// #nosec G101 -- Kubernetes annotation key name, not a credential.
	StoreCredsRevisionAnnotation = "kworkerd.io/store-creds-revision"
	// StoreCARevisionAnnotation triggers a Deployment rollout when a store's
	// CA bundle rotates (hashed independently from s3:// credentials).
	StoreCARevisionAnnotation = "kworkerd.io/store-ca-revision"
	// ReconciledRevisionAnnotation carries the controller-keyed HMAC revision
	// digest so inline source edits and image changes trigger a rollout.
	ReconciledRevisionAnnotation = "kworkerd.io/reconciled-revision"

	// ReservedAnnotationPrefix is reserved for operator-managed pod template
	// annotations; user entries in spec.runtime.podAnnotations with this
	// prefix are ignored so they cannot spoof rollout state.
	ReservedAnnotationPrefix = "kworkerd.io/"
	// ReservedLabelPrefix is the Kubernetes recommended-label prefix that
	// spec.runtime.podLabels must not use, so user labels can never collide
	// with ecosystem tooling selectors.
	ReservedLabelPrefix = "app.kubernetes.io/"

	// Pod volume mount paths and container names.
	AppMountPath        = "/app"
	DataMountPath       = "/data"
	ClusterKeyMountPath = "/var/run/kworkerd/cluster"
	SourceMountPath     = "/var/run/kworkerd/source"
	EnvOverlayMountPath = "/var/run/kworkerd/env"
	EnvRefsMountPath    = "/var/run/kworkerd/env-refs"
	StageTmpMountPath   = "/var/run/kworkerd/tmp"
	// #nosec G101 -- container mount path constants, not credentials.
	PullSecretsMountPath = "/var/run/kworkerd/pull-secrets"
	// #nosec G101 -- container mount path constant, not a credential.
	S3CredsMountPath = "/var/run/kworkerd/s3"
	// #nosec G101 -- container mount path constant, not a credential.
	GCPCredsMountPath    = "/var/run/kworkerd/gcp"
	CABundleMountPath    = "/var/run/kworkerd/ca"
	RegistryCAMountPath  = "/var/run/kworkerd/registry-ca"
	GCPCredsFileName     = "credentials.json"
	EnvOverlayFileName   = "overlay.json"
	WorkerdContainerName = "workerd"
	StageContainerName   = "stage"

	// Ports exposed by the workerd container.
	HTTPPort    int32 = 8787
	ClusterPort int32 = 7000

	// Runtime defaults from docs/architecture.md §2 and api-reference.md §3.4.
	DefaultReplicas                int32 = 2
	DefaultAppDirSizeLimit               = "128Mi"
	DefaultWorkDirSizeLimit              = "1Gi"
	DefaultShutdownDelayMs               = 20000
	DefaultClusterStopTimeoutMs          = 8000
	DefaultTerminationGraceSeconds int64 = 45
	DefaultProgressDeadlineSeconds int32 = 600
	DefaultSecretMode              int32 = 0o400
	RestrictedUID                  int64 = 65532

	// Memory margins required above appDirSizeLimit (RAM-backed /app tmpfs).
	AppDirMemoryMargin = "64Mi"
	// StageMemoryMargin is the validation floor for an explicit user-set
	// stageResources.limits.memory (backward-compatible with v0.2.0).
	StageMemoryMargin = "32Mi"
	// DefaultStageAutoMemoryMargin is the headroom the controller adds above
	// appDirSizeLimit when auto-sizing stageResources.limits.memory: 32 MiB
	// of maxZstdWindow headroom plus 32 MiB of extra safety, so a max-window
	// zstd layer never OOMKills the staging initContainer.
	DefaultStageAutoMemoryMargin = "64Mi"

	// Default compute resources.
	DefaultWorkerdCPURequest    = "100m"
	DefaultWorkerdMemoryRequest = "256Mi"
	DefaultWorkerdCPULimit      = "1"
	DefaultWorkerdMemoryLimit   = "512Mi"
	DefaultStageCPURequest      = "50m"
	DefaultStageMemoryRequest   = "64Mi"
	DefaultStageCPULimit        = "500m"
	DefaultStageMemoryLimit     = "256Mi"
)

// RuntimeOptions carries operator-level container images (pinned by digest,
// roadmap D8), network-policy mode, and dev-only plain-HTTP registry mode into
// the Worker controller.
type RuntimeOptions struct {
	WorkerdImage string
	// WorkerdImageChannels maps a runtime channel name to the digest-pinned
	// workerd image its fleet tracks; empty keeps the single --workerd-image
	// behavior. It is read concurrently and never mutated after registration.
	WorkerdImageChannels        map[string]string
	StagerImage                 string
	SystemNamespace             string
	DisableManagedNetworkPolicy bool
	AllowHTTPRegistry           bool
	AllowHTTPBucketEndpoints    bool
	PurgeDeadline               time.Duration
	RegistryCAConfigMap         string
	RegistryCAKey               string
	AllowedBearerRealms         string
	WorkerConcurrency           int
	StoreConcurrency            int
	// MaxConcurrentFleetRollouts bounds how many Worker fleets roll out to
	// a new workerd image at the same time (0 = unbounded, the v0.3.0
	// behavior). It feeds the RolloutCoordinator of the Worker controller.
	MaxConcurrentFleetRollouts int
	// HaltRolloutOnDegraded stops remaining Worker rollouts that target the
	// same (channel, workerdImage) when a Worker already running that image
	// reports WorkerdCrashLoop, ContainerOOMKilled, or RolloutStalled.
	HaltRolloutOnDegraded bool
	// DefaultGateway optionally names "<namespace>/<name>" of the default
	// Gateway attached when spec.route.parentRefs is omitted.
	DefaultGateway string
	// DefaultGatewaySectionName optionally names the listener sectionName
	// paired with DefaultGateway.
	DefaultGatewaySectionName string
	// DefaultRouteDomain optionally sets the base domain used to generate
	// single-label hostnames when spec.route.hostnames is omitted.
	DefaultRouteDomain string
	// DefaultRouteScheme sets the URL scheme written into status.url when
	// spec.route.scheme is omitted ("http" or "https", default "https").
	DefaultRouteScheme string
	// AllowedRouteDomains optionally restricts route hostnames (CSV, max 32).
	AllowedRouteDomains string
	// AllowedRouteGateways optionally restricts target Gateways (CSV, max 32
	// of "<namespace>/<name>").
	AllowedRouteGateways string
}

// DefaultWorkerdChannel is the channel a Worker tracks when
// spec.runtime.channel is unset.
const DefaultWorkerdChannel = "stable"

// workerdChannelOf returns the runtime channel a Worker tracks: the value
// of spec.runtime.channel, or "stable" when it is unset or empty.
func workerdChannelOf(worker *v1alpha1.Worker) string {
	if rt := worker.Spec.Runtime; rt != nil && rt.Channel != nil && *rt.Channel != "" {
		return *rt.Channel
	}
	return DefaultWorkerdChannel
}

// resolveWorkerdImage returns the workerd image the fleet of worker tracks
// and the channel it resolved through. The channel is "stable" unless
// spec.runtime.channel names another one. An empty WorkerdImageChannels
// keeps the single --workerd-image behavior for zero-config callers;
// otherwise the image is looked up in the map, and ok is false when the
// channel is not defined (the caller reports RuntimeChannelNotFound and
// touches no Deployment).
func resolveWorkerdImage(worker *v1alpha1.Worker, opts RuntimeOptions) (image, channel string, ok bool) {
	channel = workerdChannelOf(worker)
	if len(opts.WorkerdImageChannels) == 0 {
		if channel == DefaultWorkerdChannel {
			return opts.WorkerdImage, channel, true
		}
		return "", channel, false
	}
	image, ok = opts.WorkerdImageChannels[channel]
	return image, channel, ok
}

// SourceConfigMapName returns the name of the inline source ConfigMap.
func SourceConfigMapName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-" + ComponentSource
}

// EnvOverlayConfigMapName returns the name of the non-secret env overlay ConfigMap.
func EnvOverlayConfigMapName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-" + ComponentEnv
}

// hasVarsOverlay reports whether worker declares any vars overlay inputs
// (spec.env.vars, configMapRefs, or secretRefs).
func hasVarsOverlay(worker *v1alpha1.Worker) bool {
	if worker.Spec.Env == nil {
		return false
	}
	return len(worker.Spec.Env.Vars) > 0 ||
		len(worker.Spec.Env.ConfigMapRefs) > 0 ||
		len(worker.Spec.Env.SecretRefs) > 0
}

// podLabels returns the labels selecting pods of this Worker (distinct from
// the Deployment's component=deployment label).
func podLabels(worker *v1alpha1.Worker) map[string]string {
	return map[string]string{
		ManagedByLabel: ManagedByValue,
		NameLabel:      worker.GetName(),
		ComponentLabel: ComponentWorkerd,
	}
}

// effectiveReplicas returns the desired replica count copied from the Worker
// spec (never written back to spec, D7).
func effectiveReplicas(worker *v1alpha1.Worker) int32 {
	if worker.Spec.Runtime != nil && worker.Spec.Runtime.Replicas != nil {
		return *worker.Spec.Runtime.Replicas
	}
	return DefaultReplicas
}

// effectiveWorkerdConfig returns shutdown delay, cluster stop timeout, and
// verbose flag with API defaults applied.
func effectiveWorkerdConfig(worker *v1alpha1.Worker) (shutdownDelayMs, stopTimeoutMs int, verbose bool) {
	shutdownDelayMs = DefaultShutdownDelayMs
	stopTimeoutMs = DefaultClusterStopTimeoutMs
	if worker.Spec.Runtime == nil || worker.Spec.Runtime.Workerd == nil {
		return shutdownDelayMs, stopTimeoutMs, false
	}
	w := worker.Spec.Runtime.Workerd
	if w.ShutdownDelayMs != nil {
		shutdownDelayMs = *w.ShutdownDelayMs
	}
	if w.ClusterStopTimeoutMs != nil {
		stopTimeoutMs = *w.ClusterStopTimeoutMs
	}
	if w.Verbose != nil {
		verbose = *w.Verbose
	}
	return shutdownDelayMs, stopTimeoutMs, verbose
}

// minReadySeconds computes ceil(clusterStopTimeoutMs / 1000) + 2.
func minReadySeconds(stopTimeoutMs int) int32 {
	return int32(math.Ceil(float64(stopTimeoutMs)/1000.0)) + 2
}

// progressDeadlineSeconds keeps the Deployment progress deadline above
// minReadySeconds with 120s headroom for pull, startup, and readiness so large
// clusterStopTimeoutMs values (up to 3600000ms) never trip RolloutStalled.
func progressDeadlineSeconds(minReady int32) int32 {
	if minReady > math.MaxInt32-120 {
		return math.MaxInt32
	}
	if minReady > DefaultProgressDeadlineSeconds-120 {
		return minReady + 120
	}
	return DefaultProgressDeadlineSeconds
}

type resolvedResources struct {
	workerd            corev1.ResourceRequirements
	stage              corev1.ResourceRequirements
	appDirLimit        resource.Quantity
	workDirLimit       resource.Quantity
	envOverlayJSON     string
	absentOptionalCMs  map[string]bool
	absentOptionalSecs map[string]bool
	secretsStoreEnv    []corev1.EnvVar
}

func parsePositiveQuantity(field string, value *intstr.IntOrString, fallback string) (resource.Quantity, error) {
	raw := fallback
	if value != nil {
		raw = value.String()
	}
	q, err := resource.ParseQuantity(raw)
	if err != nil {
		return resource.Quantity{}, fmt.Errorf("%s %q is not a valid quantity: %w", field, raw, err)
	}
	if q.Sign() <= 0 {
		return resource.Quantity{}, fmt.Errorf("%s %q must be greater than zero", field, raw)
	}
	return q, nil
}

// pdbPercentPattern matches a PDB minAvailable/maxUnavailable percentage:
// 0-99 as one or two digits without a leading zero, or exactly 100.
var pdbPercentPattern = regexp.MustCompile(`^([0-9]|[1-9][0-9]|100)%$`)

// validatePDBIntOrPercent validates a PDB minAvailable/maxUnavailable value:
// a non-negative int or a 0..100% percentage (Kubernetes PDB semantics).
func validatePDBIntOrPercent(field string, v intstr.IntOrString) error {
	if v.Type == intstr.Int {
		if v.IntVal < 0 {
			return fmt.Errorf("%s (%d) must not be negative", field, v.IntVal)
		}
		return nil
	}
	if !pdbPercentPattern.MatchString(v.StrVal) {
		return fmt.Errorf("%s (%q) must be a non-negative int or a percentage between 0%% and 100%%", field, v.StrVal)
	}
	return nil
}

// maxSurgePercentPattern matches a rollout maxSurge percentage: 1-99 as one
// or two digits without a leading zero, or exactly 100. Zero is rejected
// because MaxUnavailable stays locked to 0, so a zero surge could stall a
// rollout forever (Kubernetes Deployment semantics).
var maxSurgePercentPattern = regexp.MustCompile(`^([1-9][0-9]?|100)%$`)

// validateMaxSurge validates a rollout maxSurge value: a strictly positive
// int or a non-zero 1..100% percentage.
func validateMaxSurge(v intstr.IntOrString) error {
	if v.Type == intstr.Int {
		if v.IntVal < 1 {
			return fmt.Errorf("spec.runtime.rollout.maxSurge (%d) must be at least 1", v.IntVal)
		}
		return nil
	}
	if !maxSurgePercentPattern.MatchString(v.StrVal) {
		return fmt.Errorf("spec.runtime.rollout.maxSurge (%q) must be a positive int or a percentage between 1%% and 100%%", v.StrVal)
	}
	return nil
}

func parseResourceList(field string, in map[string]intstr.IntOrString) (corev1.ResourceList, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := corev1.ResourceList{}
	for name, val := range in {
		q, err := resource.ParseQuantity(val.String())
		if err != nil {
			return nil, fmt.Errorf("%s.%s %q is not a valid quantity: %w", field, name, val.String(), err)
		}
		if q.Sign() < 0 {
			return nil, fmt.Errorf("%s.%s %q must not be negative", field, name, val.String())
		}
		out[corev1.ResourceName(name)] = q
	}
	return out, nil
}

// mergeDefaultResources overlays user fields on defaults. When the user
// specifies any resource field, a default limit is applied only if it is
// omitted and not exceeded by the user's corresponding request (so a valid
// Burstable request like memory: 1Gi without a limit is preserved).
func mergeDefaultResources(field string, spec *v1alpha1.ResourceRequirements, defReq, defLim corev1.ResourceList) (corev1.ResourceRequirements, error) {
	if spec == nil || (len(spec.Requests) == 0 && len(spec.Limits) == 0) {
		return corev1.ResourceRequirements{
			Requests: defReq.DeepCopy(),
			Limits:   defLim.DeepCopy(),
		}, nil
	}
	reqs, err := parseResourceList(field+".requests", spec.Requests)
	if err != nil {
		return corev1.ResourceRequirements{}, err
	}
	lims, err := parseResourceList(field+".limits", spec.Limits)
	if err != nil {
		return corev1.ResourceRequirements{}, err
	}
	if reqs == nil {
		reqs = corev1.ResourceList{}
	}
	if lims == nil {
		lims = corev1.ResourceList{}
	}
	for k, dv := range defReq {
		if _, ok := reqs[k]; !ok {
			if lv, hasLim := lims[k]; hasLim && lv.Cmp(dv) < 0 {
				reqs[k] = lv.DeepCopy()
			} else {
				reqs[k] = dv.DeepCopy()
			}
		}
	}
	for k, dv := range defLim {
		if _, ok := lims[k]; !ok {
			if rv, hasReq := reqs[k]; hasReq && rv.Cmp(dv) > 0 {
				continue
			}
			lims[k] = dv.DeepCopy()
		}
	}
	for k, rv := range reqs {
		if lv, hasLim := lims[k]; hasLim && rv.Cmp(lv) > 0 {
			return corev1.ResourceRequirements{}, fmt.Errorf("%s.%s request (%s) exceeds limit (%s)", field, k, rv.String(), lv.String())
		}
	}
	return corev1.ResourceRequirements{Requests: reqs, Limits: lims}, nil
}

// resolveResources parses and validates spec.runtime resources,
// appDirSizeLimit, workDirSizeLimit, and static Secret-ref names across all
// five Worker Secret-reference paths, checking memory margins above the
// RAM-backed /app tmpfs.
func resolveResources(worker *v1alpha1.Worker, systemNamespace string) (resolvedResources, error) {
	var rt *v1alpha1.WorkerRuntime
	if worker.Spec.Runtime != nil {
		rt = worker.Spec.Runtime
	}
	var appRaw, workRaw *intstr.IntOrString
	var workerdSpec, stageSpec *v1alpha1.ResourceRequirements
	if rt != nil {
		appRaw = rt.AppDirSizeLimit
		workRaw = rt.WorkDirSizeLimit
		workerdSpec = rt.Resources
		stageSpec = rt.StageResources
	}
	appDir, err := parsePositiveQuantity("spec.runtime.appDirSizeLimit", appRaw, DefaultAppDirSizeLimit)
	if err != nil {
		return resolvedResources{}, err
	}
	if appDir.CmpInt64(stagercontract.MaxAppDirSizeLimit) > 0 {
		return resolvedResources{}, fmt.Errorf("spec.runtime.appDirSizeLimit (%s) must not exceed %d bytes", appDir.String(), stagercontract.MaxAppDirSizeLimit)
	}
	if worker.Spec.Source.OCI != nil {
		if len(worker.Spec.Source.OCI.PullSecretRefs) > stagercontract.MaxPullSecrets {
			return resolvedResources{}, fmt.Errorf("spec.source.oci.pullSecretRefs count (%d) must not exceed %d", len(worker.Spec.Source.OCI.PullSecretRefs), stagercontract.MaxPullSecrets)
		}
		for i, ref := range worker.Spec.Source.OCI.PullSecretRefs {
			if err := validateWorkerSecretRefName(worker, ref.Name, fmt.Sprintf("spec.source.oci.pullSecretRefs[%d].name", i), systemNamespace); err != nil {
				return resolvedResources{}, err
			}
		}
	}
	if rt != nil {
		for i, ref := range rt.ImagePullSecrets {
			if err := validateWorkerSecretRefName(worker, ref.Name, fmt.Sprintf("spec.runtime.imagePullSecrets[%d].name", i), systemNamespace); err != nil {
				return resolvedResources{}, err
			}
		}
		if rt.ServiceAccountName != nil {
			if err := validateServiceAccountName(*rt.ServiceAccountName); err != nil {
				return resolvedResources{}, err
			}
		}
		if rt.Telemetry != nil && rt.Telemetry.OTLPHeadersSecretRef != nil {
			if err := validateWorkerSecretRefName(worker, rt.Telemetry.OTLPHeadersSecretRef.Name, "spec.runtime.telemetry.otlpHeadersSecretRef.name", systemNamespace); err != nil {
				return resolvedResources{}, err
			}
		}
		for k, v := range rt.PodLabels {
			if errs := validation.IsQualifiedName(k); len(errs) > 0 {
				return resolvedResources{}, fmt.Errorf("spec.runtime.podLabels key %q is not a qualified name: %s", k, strings.Join(errs, "; "))
			}
			if strings.HasPrefix(k, ReservedAnnotationPrefix) || strings.HasPrefix(k, ReservedLabelPrefix) {
				return resolvedResources{}, fmt.Errorf("spec.runtime.podLabels key %q must not use the reserved %s or %s prefix", k, ReservedAnnotationPrefix, ReservedLabelPrefix)
			}
			if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
				return resolvedResources{}, fmt.Errorf("spec.runtime.podLabels[%q] value %q is not a valid label value: %s", k, v, strings.Join(errs, "; "))
			}
		}
		if rt.Service != nil {
			for k := range rt.Service.Annotations {
				if errs := validation.IsQualifiedName(k); len(errs) > 0 {
					return resolvedResources{}, fmt.Errorf("spec.runtime.service.annotations key %q is not a qualified name: %s", k, strings.Join(errs, "; "))
				}
				if strings.HasPrefix(k, ReservedAnnotationPrefix) {
					return resolvedResources{}, fmt.Errorf("spec.runtime.service.annotations key %q must not use the reserved %s prefix", k, ReservedAnnotationPrefix)
				}
			}
		}
		if rt.PDB != nil {
			if rt.PDB.MinAvailable != nil && rt.PDB.MaxUnavailable != nil {
				return resolvedResources{}, fmt.Errorf("spec.runtime.pdb.minAvailable and spec.runtime.pdb.maxUnavailable are mutually exclusive")
			}
			if rt.PDB.MinAvailable != nil {
				if err := validatePDBIntOrPercent("spec.runtime.pdb.minAvailable", *rt.PDB.MinAvailable); err != nil {
					return resolvedResources{}, err
				}
			}
			if rt.PDB.MaxUnavailable != nil {
				if err := validatePDBIntOrPercent("spec.runtime.pdb.maxUnavailable", *rt.PDB.MaxUnavailable); err != nil {
					return resolvedResources{}, err
				}
			}
		}
		if rt.Rollout != nil && rt.Rollout.MaxSurge != nil {
			if err := validateMaxSurge(*rt.Rollout.MaxSurge); err != nil {
				return resolvedResources{}, err
			}
		}
	}
	if worker.Spec.Env != nil {
		for i, ref := range worker.Spec.Env.ConfigMapRefs {
			if err := validateWorkerConfigMapRefName(worker, ref.Name, fmt.Sprintf("spec.env.configMapRefs[%d].name", i)); err != nil {
				return resolvedResources{}, err
			}
		}
		for i, ref := range worker.Spec.Env.SecretRefs {
			if err := validateWorkerSecretRefName(worker, ref.Name, fmt.Sprintf("spec.env.secretRefs[%d].name", i), systemNamespace); err != nil {
				return resolvedResources{}, err
			}
		}
		for i, ref := range worker.Spec.Env.SecretsStoreRefs {
			if err := validateWorkerSecretRefName(worker, ref.Name, fmt.Sprintf("spec.env.secretsStoreRefs[%d].name", i), systemNamespace); err != nil {
				return resolvedResources{}, err
			}
		}
	}
	envOverlayJSON, err := encodeEnvOverlay(worker, nil, nil)
	if err != nil {
		return resolvedResources{}, err
	}
	workDir, err := parsePositiveQuantity("spec.runtime.workDirSizeLimit", workRaw, DefaultWorkDirSizeLimit)
	if err != nil {
		return resolvedResources{}, err
	}
	workerdRes, err := mergeDefaultResources(
		"spec.runtime.resources", workerdSpec,
		corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(DefaultWorkerdCPURequest),
			corev1.ResourceMemory: resource.MustParse(DefaultWorkerdMemoryRequest),
		},
		corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(DefaultWorkerdCPULimit),
			corev1.ResourceMemory: resource.MustParse(DefaultWorkerdMemoryLimit),
		},
	)
	if err != nil {
		return resolvedResources{}, err
	}
	stageDefLimits := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse(DefaultStageCPULimit),
		corev1.ResourceMemory: resource.MustParse(DefaultStageMemoryLimit),
	}
	// Auto-size the stage memory limit when the user did not set one:
	// max(DefaultStageMemoryLimit, appDirSizeLimit + DefaultStageAutoMemoryMargin).
	// An explicit user limit keeps StageMemoryMargin as its validation floor
	// below, and an explicit user request above the auto limit without a limit
	// stays preserved by mergeDefaultResources.
	stageMemLimitSet := false
	if stageSpec != nil && stageSpec.Limits != nil {
		_, stageMemLimitSet = stageSpec.Limits["memory"]
	}
	if !stageMemLimitSet {
		autoLim := resource.MustParse(DefaultStageMemoryLimit)
		need := appDir.DeepCopy()
		need.Add(resource.MustParse(DefaultStageAutoMemoryMargin))
		if need.Cmp(autoLim) > 0 {
			autoLim = need
		}
		stageDefLimits[corev1.ResourceMemory] = autoLim
	}
	stageRes, err := mergeDefaultResources(
		"spec.runtime.stageResources", stageSpec,
		corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(DefaultStageCPURequest),
			corev1.ResourceMemory: resource.MustParse(DefaultStageMemoryRequest),
		},
		stageDefLimits,
	)
	if err != nil {
		return resolvedResources{}, err
	}
	if lim, ok := workerdRes.Limits[corev1.ResourceMemory]; ok {
		need := appDir.DeepCopy()
		need.Add(resource.MustParse(AppDirMemoryMargin))
		if lim.Cmp(need) < 0 {
			return resolvedResources{}, fmt.Errorf("spec.runtime.resources.limits.memory (%s) must be at least appDirSizeLimit + %s (%s)", lim.String(), AppDirMemoryMargin, need.String())
		}
	}
	if lim, ok := stageRes.Limits[corev1.ResourceMemory]; ok {
		need := appDir.DeepCopy()
		need.Add(resource.MustParse(StageMemoryMargin))
		if lim.Cmp(need) < 0 {
			return resolvedResources{}, fmt.Errorf("spec.runtime.stageResources.limits.memory (%s) must be at least appDirSizeLimit + %s (%s)", lim.String(), StageMemoryMargin, need.String())
		}
	}
	return resolvedResources{
		workerd:        workerdRes,
		stage:          stageRes,
		appDirLimit:    appDir,
		workDirLimit:   workDir,
		envOverlayJSON: envOverlayJSON,
	}, nil
}

// encodeEnvOverlay validates non-secret spec.env overlay limits/keys and
// returns canonical overlay.json (empty string when no active overlay inputs
// exist). Absent optional: true refs are omitted from overlay.json while
// preserving original slice indices for subdir matching. Zero Secret values
// ever enter the returned JSON.
func encodeEnvOverlay(worker *v1alpha1.Worker, absentCMs, absentSecs map[string]bool) (string, error) {
	if !hasVarsOverlay(worker) {
		return "", nil
	}
	env := worker.Spec.Env
	if len(env.ConfigMapRefs) > stagercontract.MaxConfigMapRefs {
		return "", fmt.Errorf("spec.env.configMapRefs count (%d) must not exceed %d", len(env.ConfigMapRefs), stagercontract.MaxConfigMapRefs)
	}
	if len(env.SecretRefs) > stagercontract.MaxSecretRefs {
		return "", fmt.Errorf("spec.env.secretRefs count (%d) must not exceed %d", len(env.SecretRefs), stagercontract.MaxSecretRefs)
	}
	if len(env.Vars) > stagercontract.MaxEnvOverlayEntries {
		return "", fmt.Errorf("spec.env.vars count (%d) must not exceed %d", len(env.Vars), stagercontract.MaxEnvOverlayEntries)
	}
	for k := range env.Vars {
		if len(k) > stagercontract.MaxBindingNameLen {
			return "", fmt.Errorf("spec.env.vars key exceeds %d bytes", stagercontract.MaxBindingNameLen)
		}
	}

	buildSpecs := func(field string, kind string, count int, nameAt func(int) string, absent map[string]bool, optionalAt func(int) *bool, prefixAt func(int) *string, keysAt func(int) []v1alpha1.KeyMapping) ([]stagercontract.EnvRefSpec, error) {
		if count == 0 {
			return nil, nil
		}
		specs := make([]stagercontract.EnvRefSpec, 0, count)
		for i := 0; i < count; i++ {
			keys := keysAt(i)
			if len(keys) > stagercontract.MaxEnvRefKeys {
				return nil, fmt.Errorf("%s[%d].keys count (%d) must not exceed %d", field, i, len(keys), stagercontract.MaxEnvRefKeys)
			}
			prefix := ""
			if p := prefixAt(i); p != nil {
				if len(*p) > stagercontract.MaxBindingNameLen {
					return nil, fmt.Errorf("%s[%d].prefix exceeds %d bytes", field, i, stagercontract.MaxBindingNameLen)
				}
				prefix = *p
			}
			opt := false
			if o := optionalAt(i); o != nil {
				opt = *o
			}
			var mappings []stagercontract.EnvKeyMapping
			if len(keys) > 0 {
				mappings = make([]stagercontract.EnvKeyMapping, 0, len(keys))
				for j, km := range keys {
					if !stagercontract.ValidConfigKey(km.Key) {
						return nil, fmt.Errorf("%s[%d].keys[%d].key is not a valid ConfigMap/Secret key", field, i, j)
					}
					as := ""
					if km.As != nil {
						if len(*km.As) > stagercontract.MaxBindingNameLen {
							return nil, fmt.Errorf("%s[%d].keys[%d].as exceeds %d bytes", field, i, j, stagercontract.MaxBindingNameLen)
						}
						as = *km.As
					}
					base := km.Key
					if as != "" {
						base = as
					}
					if len(prefix)+len(base) > stagercontract.MaxBindingNameLen {
						return nil, fmt.Errorf("%s[%d].keys[%d] resulting binding name exceeds %d bytes", field, i, j, stagercontract.MaxBindingNameLen)
					}
					mappings = append(mappings, stagercontract.EnvKeyMapping{Key: km.Key, As: as})
				}
			}
			if absent[nameAt(i)] {
				continue
			}
			specs = append(specs, stagercontract.EnvRefSpec{
				Subdir:   fmt.Sprintf("%s/%04d", kind, i),
				Optional: opt,
				Prefix:   prefix,
				Keys:     mappings,
			})
		}
		return specs, nil
	}

	cmSpecs, err := buildSpecs(
		"spec.env.configMapRefs", "cm", len(env.ConfigMapRefs),
		func(i int) string { return env.ConfigMapRefs[i].Name }, absentCMs,
		func(i int) *bool { return env.ConfigMapRefs[i].Optional },
		func(i int) *string { return env.ConfigMapRefs[i].Prefix },
		func(i int) []v1alpha1.KeyMapping { return env.ConfigMapRefs[i].Keys },
	)
	if err != nil {
		return "", err
	}
	secSpecs, err := buildSpecs(
		"spec.env.secretRefs", "sec", len(env.SecretRefs),
		func(i int) string { return env.SecretRefs[i].Name }, absentSecs,
		func(i int) *bool { return env.SecretRefs[i].Optional },
		func(i int) *string { return env.SecretRefs[i].Prefix },
		func(i int) []v1alpha1.KeyMapping { return env.SecretRefs[i].Keys },
	)
	if err != nil {
		return "", err
	}
	if len(env.Vars) == 0 && len(cmSpecs) == 0 && len(secSpecs) == 0 {
		return "", nil
	}

	overlay := stagercontract.EnvOverlay{
		Vars:          env.Vars,
		ConfigMapRefs: cmSpecs,
		SecretRefs:    secSpecs,
	}
	raw, err := json.Marshal(overlay)
	if err != nil {
		return "", fmt.Errorf("encoding spec.env overlay: %w", err)
	}
	if int64(len(raw)) > stagercontract.MaxEnvOverlayBytes {
		return "", fmt.Errorf("spec.env overlay (%d bytes) must not exceed %d bytes", len(raw), stagercontract.MaxEnvOverlayBytes)
	}
	return string(raw), nil
}

// BuildEnvOverlayConfigMap constructs a fresh ConfigMap holding non-secret
// overlay.json consumed by the staging initContainer, owned by worker.
func BuildEnvOverlayConfigMap(worker *v1alpha1.Worker, overlayJSON string, scheme *runtime.Scheme) (*corev1.ConfigMap, error) {
	cm := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      EnvOverlayConfigMapName(worker),
		},
		Data: map[string]string{EnvOverlayFileName: overlayJSON},
	}
	if err := own(cm, worker, ComponentEnv, scheme); err != nil {
		return nil, err
	}
	return cm, nil
}

// BuildSourceConfigMap constructs a fresh ConfigMap holding inline Worker
// code and optional wrangler.json, owned by worker.
func BuildSourceConfigMap(worker *v1alpha1.Worker, scheme *runtime.Scheme) (*corev1.ConfigMap, error) {
	inline := worker.Spec.Source.Inline
	data := map[string]string{"index.js": inline.Code}
	if inline.WranglerJSON != nil {
		data["wrangler.json"] = *inline.WranglerJSON
	}
	cm := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      SourceConfigMapName(worker),
		},
		Data: data,
	}
	if err := own(cm, worker, ComponentSource, scheme); err != nil {
		return nil, err
	}
	return cm, nil
}

// podAnnotations merges user annotations (filtering out reserved kworkerd.io/*
// keys) with operator-managed revision annotations. s3:// credentials are
// deliberately omitted because workerd auto-reloads AWS_CREDENTIALS_FILE.
func podAnnotations(worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, sources projectedSources, reconciledRevision string) map[string]string {
	out := map[string]string{}
	if worker.Spec.Runtime != nil {
		for k, v := range worker.Spec.Runtime.PodAnnotations {
			if strings.HasPrefix(k, ReservedAnnotationPrefix) {
				continue
			}
			out[k] = v
		}
	}
	if store.Spec.CredentialsSecretRef != nil && providerOf(store) == "gs" {
		if rev := CredentialsRevision(store, sources.secret); rev != "" {
			out[StoreCredsRevisionAnnotation] = rev
		}
	}
	if store.Spec.CABundleConfigMapRef != nil {
		if rev := CABundleRevision(store, sources.bundle); rev != "" {
			out[StoreCARevisionAnnotation] = rev
		}
	}
	if reconciledRevision != "" {
		out[ReconciledRevisionAnnotation] = reconciledRevision
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// telemetryEnv maps spec.runtime.telemetry to workerd environment variables.
// otlpHeadersSecretRef is injected directly via SecretKeyRef (Optional: false);
// Step 6.3 validates existence/type/ownership via resolveWorkerRefs.
func telemetryEnv(worker *v1alpha1.Worker) []corev1.EnvVar {
	if worker.Spec.Runtime == nil || worker.Spec.Runtime.Telemetry == nil {
		return nil
	}
	t := worker.Spec.Runtime.Telemetry
	if t.Mode == nil || *t.Mode == "off" {
		return nil
	}
	var env []corev1.EnvVar
	switch *t.Mode {
	case "bucket":
		env = append(env, corev1.EnvVar{Name: "WORKERD_OTEL", Value: "1"})
	case "otlp":
		if t.OTLPEndpoint != nil {
			env = append(env, corev1.EnvVar{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: *t.OTLPEndpoint})
		}
		if t.OTLPProtocol != nil {
			env = append(env, corev1.EnvVar{Name: "OTEL_EXPORTER_OTLP_PROTOCOL", Value: *t.OTLPProtocol})
		}
		if ref := t.OTLPHeadersSecretRef; ref != nil {
			key := "headers"
			if ref.Key != nil && *ref.Key != "" {
				key = *ref.Key
			}
			env = append(env, corev1.EnvVar{
				Name: "OTEL_EXPORTER_OTLP_HEADERS",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name},
						Key:                  key,
					},
				},
			})
		}
	}
	if (*t.Mode == "bucket" || *t.Mode == "otlp") && t.TracesSampleRatio != nil {
		env = append(env, corev1.EnvVar{Name: "OTEL_TRACES_SAMPLER_ARG", Value: *t.TracesSampleRatio})
	}
	return env
}

func convertTolerations(in []v1alpha1.Toleration) []corev1.Toleration {
	if len(in) == 0 {
		return nil
	}
	out := make([]corev1.Toleration, 0, len(in))
	for _, t := range in {
		item := corev1.Toleration{TolerationSeconds: t.TolerationSeconds}
		if t.Key != nil {
			item.Key = *t.Key
		}
		if t.Operator != nil {
			item.Operator = corev1.TolerationOperator(*t.Operator)
		}
		if t.Value != nil {
			item.Value = *t.Value
		}
		if t.Effect != nil {
			item.Effect = corev1.TaintEffect(*t.Effect)
		}
		out = append(out, item)
	}
	return out
}

// BuildDeployment constructs a fresh Deployment owning only the fields
// managed by kworkerd (suitable for fresh-object Server-Side Apply).
func BuildDeployment(worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, bucketPrefix string, sources projectedSources, opts RuntimeOptions, res resolvedResources, reconciledRevision string, scheme *runtime.Scheme) (*appsv1.Deployment, error) {
	replicas := effectiveReplicas(worker)
	shutdownDelayMs, stopTimeoutMs, verbose := effectiveWorkerdConfig(worker)
	gracePeriod := DefaultTerminationGraceSeconds
	if worker.Spec.Runtime != nil && worker.Spec.Runtime.TerminationGracePeriodSeconds != nil {
		gracePeriod = *worker.Spec.Runtime.TerminationGracePeriodSeconds
	}
	labels := podLabels(worker)
	secretMode := DefaultSecretMode

	volumes := []corev1.Volume{
		{
			Name: "app",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					Medium:    corev1.StorageMediumMemory,
					SizeLimit: ptr.To(res.appDirLimit),
				},
			},
		},
		{
			Name: "data",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: ptr.To(res.workDirLimit),
				},
			},
		},
		{
			Name: "cluster-key",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName:  ClusterKeyName(worker),
					DefaultMode: ptr.To(secretMode),
					Items:       []corev1.KeyToPath{{Key: ClusterKeyEntry, Path: ClusterKeyEntry}},
				},
			},
		},
	}

	stageArgs := []string{
		stagercontract.StageSubcommand,
		"--" + stagercontract.FlagContract + "=" + strconv.Itoa(stagercontract.ContractVersion),
		"--" + stagercontract.FlagWorkerName + "=" + worker.GetName(),
		"--" + stagercontract.FlagAppDir + "=" + AppMountPath,
		"--" + stagercontract.FlagAppDirSizeLimit + "=" + strconv.FormatInt(res.appDirLimit.Value(), 10),
	}
	stageMounts := []corev1.VolumeMount{{Name: "app", MountPath: AppMountPath}}
	if worker.Spec.Source.Inline != nil {
		volumes = append(volumes, corev1.Volume{
			Name:         "source",
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: SourceConfigMapName(worker)}}},
		})
		stageArgs = append(stageArgs, "--"+stagercontract.FlagSourceDir+"="+SourceMountPath)
		stageMounts = append(stageMounts, corev1.VolumeMount{Name: "source", MountPath: SourceMountPath, ReadOnly: true})
	} else if oci := worker.Spec.Source.OCI; oci != nil {
		// Disk-backed scratch volume mounted only on stage so verify-before-extract
		// never doubles RAM-backed /app tmpfs usage or stage memory cgroup pressure.
		volumes = append(volumes, corev1.Volume{
			Name: "stage-tmp",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: ptr.To(res.appDirLimit),
				},
			},
		})
		stageMounts = append(stageMounts, corev1.VolumeMount{Name: "stage-tmp", MountPath: StageTmpMountPath})
		stageArgs = append(stageArgs,
			"--"+stagercontract.FlagOCIRef+"="+oci.Reference,
			"--"+stagercontract.FlagTmpDir+"="+StageTmpMountPath,
		)
		if oci.SubPath != nil && *oci.SubPath != "" {
			stageArgs = append(stageArgs, "--"+stagercontract.FlagSubPath+"="+*oci.SubPath)
		}
		if len(oci.PullSecretRefs) > 0 {
			for i, ref := range oci.PullSecretRefs {
				volName := fmt.Sprintf("pull-secret-%d", i)
				volumes = append(volumes, corev1.Volume{
					Name: volName,
					VolumeSource: corev1.VolumeSource{
						Secret: &corev1.SecretVolumeSource{
							SecretName:  ref.Name,
							DefaultMode: ptr.To(secretMode),
							Items:       []corev1.KeyToPath{{Key: corev1.DockerConfigJsonKey, Path: "config.json"}},
						},
					},
				})
				stageMounts = append(stageMounts, corev1.VolumeMount{
					Name:      volName,
					MountPath: fmt.Sprintf("%s/%04d", PullSecretsMountPath, i),
					ReadOnly:  true,
				})
			}
			stageArgs = append(stageArgs, "--"+stagercontract.FlagPullSecretsDir+"="+PullSecretsMountPath)
		}
		if opts.AllowHTTPRegistry {
			stageArgs = append(stageArgs, "--"+stagercontract.FlagAllowHTTPRegistry+"=true")
		}
		if opts.RegistryCAConfigMap != "" {
			volumes = append(volumes, corev1.Volume{
				Name: "registry-ca",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: RegistryCAName(worker)},
						Items:                []corev1.KeyToPath{{Key: CAKey, Path: CAKey}},
					},
				},
			})
			stageMounts = append(stageMounts, corev1.VolumeMount{
				Name:      "registry-ca",
				MountPath: RegistryCAMountPath,
				ReadOnly:  true,
			})
			stageArgs = append(stageArgs, "--"+stagercontract.FlagRegistryCAFile+"="+RegistryCAMountPath+"/"+CAKey)
		}
		if opts.AllowedBearerRealms != "" {
			stageArgs = append(stageArgs, "--"+stagercontract.FlagAllowedBearerRealms+"="+opts.AllowedBearerRealms)
		}
	}
	if res.envOverlayJSON != "" {
		volumes = append(volumes, corev1.Volume{
			Name: "env-overlay",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: EnvOverlayConfigMapName(worker)},
				},
			},
		})
		stageMounts = append(stageMounts, corev1.VolumeMount{Name: "env-overlay", MountPath: EnvOverlayMountPath, ReadOnly: true})
		stageArgs = append(stageArgs, "--"+stagercontract.FlagEnvOverlayDir+"="+EnvOverlayMountPath)

		env := worker.Spec.Env
		mountedRef := false
		if env != nil {
			for i, ref := range env.ConfigMapRefs {
				if res.absentOptionalCMs[ref.Name] {
					continue
				}
				mountedRef = true
				volName := fmt.Sprintf("env-cm-%d", i)
				cmSrc := &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name},
				}
				if ref.Optional != nil {
					cmSrc.Optional = ptr.To(*ref.Optional)
				}
				if len(ref.Keys) > 0 {
					cmSrc.Items = keyMappingsToPaths(ref.Keys)
				}
				volumes = append(volumes, corev1.Volume{
					Name:         volName,
					VolumeSource: corev1.VolumeSource{ConfigMap: cmSrc},
				})
				stageMounts = append(stageMounts, corev1.VolumeMount{
					Name:      volName,
					MountPath: fmt.Sprintf("%s/cm/%04d", EnvRefsMountPath, i),
					ReadOnly:  true,
				})
			}
			for i, ref := range env.SecretRefs {
				if res.absentOptionalSecs[ref.Name] {
					continue
				}
				mountedRef = true
				volName := fmt.Sprintf("env-sec-%d", i)
				secSrc := &corev1.SecretVolumeSource{
					SecretName:  ref.Name,
					DefaultMode: ptr.To(secretMode),
				}
				if ref.Optional != nil {
					secSrc.Optional = ptr.To(*ref.Optional)
				}
				if len(ref.Keys) > 0 {
					secSrc.Items = keyMappingsToPaths(ref.Keys)
				}
				volumes = append(volumes, corev1.Volume{
					Name:         volName,
					VolumeSource: corev1.VolumeSource{Secret: secSrc},
				})
				stageMounts = append(stageMounts, corev1.VolumeMount{
					Name:      volName,
					MountPath: fmt.Sprintf("%s/sec/%04d", EnvRefsMountPath, i),
					ReadOnly:  true,
				})
			}
		}
		if mountedRef {
			stageArgs = append(stageArgs, "--"+stagercontract.FlagEnvRefsDir+"="+EnvRefsMountPath)
		}
	}

	workerdArgs := []string{"--experimental", "--cluster-addr=$(POD_IP):7000", "--data-dir=" + DataMountPath}
	if verbose {
		workerdArgs = append(workerdArgs, "--verbose")
	}

	// workerd appends /v1/deploy/catalog.json without trimming a trailing /,
	// which S3-compatible stores reject with 400 InvalidArgument (R1 spike).
	// status.bucketPrefix keeps its trailing / for Purge collision safety.
	workerdEnv := []corev1.EnvVar{
		{
			Name:      "POD_IP",
			ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.podIP"}},
		},
		{Name: "WORKERD_CLUSTER_BUCKET", Value: strings.TrimSuffix(bucketPrefix, "/")},
		{Name: "WORKERD_CLUSTER_KEY_FILE", Value: ClusterKeyMountPath + "/" + ClusterKeyEntry},
		{Name: "WORKERD_SHUTDOWN_DELAY_MS", Value: fmt.Sprintf("%d", shutdownDelayMs)},
		{Name: "WORKERD_CLUSTER_STOP_TIMEOUT_MS", Value: fmt.Sprintf("%d", stopTimeoutMs)},
	}
	workerdMounts := []corev1.VolumeMount{
		{Name: "app", MountPath: AppMountPath, ReadOnly: true},
		{Name: "data", MountPath: DataMountPath},
		{Name: "cluster-key", MountPath: ClusterKeyMountPath, ReadOnly: true},
	}

	provider := providerOf(store)
	if provider == "s3" {
		if store.Spec.Endpoint != nil {
			workerdEnv = append(workerdEnv, corev1.EnvVar{Name: "AWS_ENDPOINT_URL", Value: *store.Spec.Endpoint})
		}
		if store.Spec.Region != nil {
			workerdEnv = append(workerdEnv, corev1.EnvVar{Name: "AWS_REGION", Value: *store.Spec.Region})
		}
		// Explicit addressing style override (Block 12.6). Auto omits the variable
		// entirely for 100% v0.2.0 parity; it is appended here, before
		// secretsStoreEnv, so no user secret can shadow it.
		switch s3AddressingStyle(store) {
		case "Path":
			workerdEnv = append(workerdEnv, corev1.EnvVar{Name: "AWS_VIRTUAL_HOSTED_STYLE_REQUEST", Value: "false"})
		case "VirtualHosted":
			workerdEnv = append(workerdEnv, corev1.EnvVar{Name: "AWS_VIRTUAL_HOSTED_STYLE_REQUEST", Value: "true"})
		}
	}
	if store.Spec.CredentialsSecretRef != nil {
		itemPath := ProjectionKey
		mountPath := S3CredsMountPath
		envName := "AWS_CREDENTIALS_FILE"
		if provider == "gs" {
			itemPath = GCPCredsFileName
			mountPath = GCPCredsMountPath
			envName = "GOOGLE_APPLICATION_CREDENTIALS"
		}
		volumes = append(volumes, corev1.Volume{
			Name: "store-creds",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName:  StoreCredsName(worker),
					DefaultMode: ptr.To(secretMode),
					Items:       []corev1.KeyToPath{{Key: ProjectionKey, Path: itemPath}},
				},
			},
		})
		workerdMounts = append(workerdMounts, corev1.VolumeMount{Name: "store-creds", MountPath: mountPath, ReadOnly: true})
		workerdEnv = append(workerdEnv, corev1.EnvVar{Name: envName, Value: mountPath + "/" + itemPath})
	}
	if store.Spec.CABundleConfigMapRef != nil {
		volumes = append(volumes, corev1.Volume{
			Name: "store-ca",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: StoreCAName(worker)},
					Items:                []corev1.KeyToPath{{Key: CAKey, Path: CAKey}},
				},
			},
		})
		workerdMounts = append(workerdMounts, corev1.VolumeMount{Name: "store-ca", MountPath: CABundleMountPath, ReadOnly: true})
		workerdEnv = append(workerdEnv, corev1.EnvVar{Name: "SSL_CERT_FILE", Value: CABundleMountPath + "/" + CAKey})
	}
	workerdEnv = append(workerdEnv, telemetryEnv(worker)...)
	if len(res.secretsStoreEnv) > 0 {
		// Append secretsStoreEnv strictly after all literal operator env vars
		// and telemetryEnv so nothing later can shadow operator wiring, and
		// reject any duplicate name as defense-in-depth.
		existingEnv := make(map[string]struct{}, len(workerdEnv)+len(res.secretsStoreEnv))
		for _, e := range workerdEnv {
			existingEnv[e.Name] = struct{}{}
		}
		for _, e := range res.secretsStoreEnv {
			if _, dup := existingEnv[e.Name]; dup {
				return nil, fmt.Errorf("spec.env.secretsStoreRefs duplicates an existing workerd environment variable")
			}
			existingEnv[e.Name] = struct{}{}
		}
		workerdEnv = append(workerdEnv, res.secretsStoreEnv...)
	}

	containerSecurity := &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptr.To(false),
		ReadOnlyRootFilesystem:   ptr.To(true),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}

	podSpec := corev1.PodSpec{
		AutomountServiceAccountToken:  ptr.To(false),
		EnableServiceLinks:            ptr.To(false),
		TerminationGracePeriodSeconds: ptr.To(gracePeriod),
		// FSGroup 65532 is required so UID 65532 can read defaultMode: 0400 Secret volumes.
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot:   ptr.To(true),
			RunAsUser:      ptr.To(RestrictedUID),
			RunAsGroup:     ptr.To(RestrictedUID),
			FSGroup:        ptr.To(RestrictedUID),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		InitContainers: []corev1.Container{{
			Name:            StageContainerName,
			Image:           opts.StagerImage,
			Args:            stageArgs,
			SecurityContext: containerSecurity.DeepCopy(),
			Resources:       res.stage,
			VolumeMounts:    stageMounts,
		}},
		Containers: []corev1.Container{{
			Name:  WorkerdContainerName,
			Image: opts.WorkerdImage,
			Args:  workerdArgs,
			Ports: []corev1.ContainerPort{
				{Name: "http", ContainerPort: HTTPPort, Protocol: corev1.ProtocolTCP},
				{Name: "cluster", ContainerPort: ClusterPort, Protocol: corev1.ProtocolTCP},
			},
			Env:             workerdEnv,
			SecurityContext: containerSecurity,
			Resources:       res.workerd,
			VolumeMounts:    workerdMounts,
			ReadinessProbe: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{Path: "/ready", Port: intstr.FromString("cluster")},
				},
				PeriodSeconds: 2,
			},
			// StartupProbe gives slow-starting workers (large Wasm modules,
			// cold V8 isolates) a 60s window (30 x 2s) ahead of LivenessProbe
			// so they are never restarted mid-startup.
			StartupProbe: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString("http")},
				},
				PeriodSeconds:    2,
				FailureThreshold: 30,
				TimeoutSeconds:   1,
				SuccessThreshold: 1,
			},
			LivenessProbe: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString("http")},
				},
			},
		}},
		Volumes: volumes,
	}

	if replicas >= 2 {
		selector := &metav1.LabelSelector{MatchLabels: labels}
		podSpec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{
			{MaxSkew: 1, TopologyKey: "kubernetes.io/hostname", WhenUnsatisfiable: corev1.ScheduleAnyway, LabelSelector: selector},
			{MaxSkew: 1, TopologyKey: "topology.kubernetes.io/zone", WhenUnsatisfiable: corev1.ScheduleAnyway, LabelSelector: selector.DeepCopy()},
		}
	}

	if rt := worker.Spec.Runtime; rt != nil {
		if rt.ServiceAccountName != nil {
			podSpec.ServiceAccountName = *rt.ServiceAccountName
		}
		if rt.RuntimeClassName != nil {
			podSpec.RuntimeClassName = ptr.To(*rt.RuntimeClassName)
		}
		for _, ref := range rt.ImagePullSecrets {
			podSpec.ImagePullSecrets = append(podSpec.ImagePullSecrets, corev1.LocalObjectReference{Name: ref.Name})
		}
		if len(rt.NodeSelector) > 0 {
			podSpec.NodeSelector = map[string]string{}
			for k, v := range rt.NodeSelector {
				podSpec.NodeSelector[k] = v
			}
		}
		podSpec.Tolerations = convertTolerations(rt.Tolerations)
		if rt.Affinity != nil {
			podSpec.Affinity = rt.Affinity.DeepCopy()
		}
		if len(rt.TopologySpreadConstraints) > 0 {
			// User constraints replace the operator default hostname+zone
			// spread entirely; an item without a labelSelector defaults to
			// the Worker's own operator-managed pod labels.
			constraints := make([]corev1.TopologySpreadConstraint, 0, len(rt.TopologySpreadConstraints))
			for i := range rt.TopologySpreadConstraints {
				item := *rt.TopologySpreadConstraints[i].DeepCopy()
				if item.LabelSelector == nil {
					item.LabelSelector = (&metav1.LabelSelector{MatchLabels: labels}).DeepCopy()
				}
				constraints = append(constraints, item)
			}
			podSpec.TopologySpreadConstraints = constraints
		}
		if rt.PriorityClassName != nil {
			podSpec.PriorityClassName = *rt.PriorityClassName
		}
	}

	// User pod labels merge onto the pod template metadata ONLY, never onto
	// the Deployment selector, Service, NetworkPolicy, or PDB selectors.
	// Reserved prefixes are stripped defensively on top of the CEL rule and
	// the resolveResources validation.
	templateLabels := make(map[string]string, len(labels)+8)
	for k, v := range labels {
		templateLabels[k] = v
	}
	if rt := worker.Spec.Runtime; rt != nil {
		for k, v := range rt.PodLabels {
			if strings.HasPrefix(k, ReservedAnnotationPrefix) || strings.HasPrefix(k, ReservedLabelPrefix) {
				continue
			}
			templateLabels[k] = v
		}
	}

	maxSurge := intstr.FromInt32(1)
	if rt := worker.Spec.Runtime; rt != nil && rt.Rollout != nil && rt.Rollout.MaxSurge != nil {
		maxSurge = *rt.Rollout.MaxSurge
	}

	minReady := minReadySeconds(stopTimeoutMs)
	dep := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      worker.GetName(),
		},
		Spec: appsv1.DeploymentSpec{
			Replicas:                ptr.To(replicas),
			MinReadySeconds:         minReady,
			ProgressDeadlineSeconds: ptr.To(progressDeadlineSeconds(minReady)),
			Selector:                &metav1.LabelSelector{MatchLabels: labels},
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{
					MaxSurge:       ptr.To(maxSurge),
					MaxUnavailable: ptr.To(intstr.FromInt32(0)),
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      templateLabels,
					Annotations: podAnnotations(worker, store, sources, reconciledRevision),
				},
				Spec: podSpec,
			},
		},
	}
	if err := own(dep, worker, ComponentDeployment, scheme); err != nil {
		return nil, err
	}
	return dep, nil
}

func keyMappingsToPaths(keys []v1alpha1.KeyMapping) []corev1.KeyToPath {
	out := make([]corev1.KeyToPath, 0, len(keys))
	for _, km := range keys {
		out = append(out, corev1.KeyToPath{Key: km.Key, Path: km.Key})
	}
	return out
}

func setNullServiceAccount(body []byte) ([]byte, error) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	if spec, ok := raw["spec"].(map[string]any); ok {
		if tpl, ok := spec["template"].(map[string]any); ok {
			if pspec, ok := tpl["spec"].(map[string]any); ok {
				// Both fields must be cleared: the API server mirrors
				// serviceAccountName into the deprecated serviceAccount field
				// and re-populates serviceAccountName if only one is nulled.
				pspec["serviceAccountName"] = nil
				pspec["serviceAccount"] = nil
			}
		}
	}
	return json.Marshal(raw)
}
