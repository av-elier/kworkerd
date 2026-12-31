package v1alpha1

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	intstr "k8s.io/apimachinery/pkg/util/intstr"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Worker declares a single cloudflare/workerd cluster fleet on Kubernetes.
// Each Worker maps 1:1 to a workerd cluster rooted at
// <ClusterStore.spec.bucket>/<namespace>/<metadata.name>/, authenticated with
// a unique operator-generated WORKERD_CLUSTER_KEY, exposed via a ClusterIP
// Service (:80 -> :8787), and protected on its unencrypted cluster RPC port
// (:7000) by a managed NetworkPolicy. Application bindings stay in native
// wrangler.json / wrangler.jsonc ("no_bundle": true) and code is staged into
// pod-local RAM-backed /app without in-cluster esbuild or per-Worker workerd
// image rebuilds.
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=workers,scope=Namespaced,shortName=wk
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.runtime.replicas,statuspath=.status.replicas,selectorpath=.status.selector
// +kubebuilder:metadata:annotations="kworkerd.io/spec-version=v1alpha1"
// +kubebuilder:validation:XValidation:rule=`self.metadata.name.matches("^[a-z]([a-z0-9-]{0,48}[a-z0-9])?$")`,message=`Worker metadata.name must be a lowercase RFC 1035 label of at most 50 characters (to fit managed Service, NetworkPolicy, Secret, ConfigMap, and purge Job name suffixes without truncation)`
// +kubebuilder:validation:XValidation:rule=`!(has(oldSelf.status) && has(oldSelf.status.storeName) && oldSelf.status.storeName != "") || has(oldSelf.spec.storage.storeRef) || !has(self.spec.storage.storeRef)`,message=`spec.storage.storeRef cannot be set after status.storeName is pinned`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +kubebuilder:printcolumn:name="Available",type=integer,JSONPath=".status.readyReplicas"
// +kubebuilder:printcolumn:name="Desired",type=integer,JSONPath=".status.desiredReplicas"
// +kubebuilder:printcolumn:name="Service",type=string,JSONPath=".status.serviceName"
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=".status.url"
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=".status.expiresAt",priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type Worker struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec WorkerSpec `json:"spec"`

	// +kubebuilder:validation:Optional
	Status WorkerStatus `json:"status,omitempty"`
}

// WorkerList holds a list of Worker objects.
// +kubebuilder:object:root=true
type WorkerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Worker `json:"items"`
}

// WorkerSpec is the desired state of a Worker.

type WorkerSpec struct {
	// +kubebuilder:validation:XValidation:rule=`(has(self.oci) ? 1 : 0) + (has(self.inline) ? 1 : 0) == 1`,message=`exactly one of source.oci or source.inline must be set`
	Source WorkerSource `json:"source"`

	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule=`!has(oldSelf.storeRef) || (has(self.storeRef) && self.storeRef == oldSelf.storeRef)`,message=`spec.storage.storeRef is immutable once set`
	Storage *WorkerStorage `json:"storage,omitempty"`

	Env *WorkerEnv `json:"env,omitempty"`

	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule=`(!has(self.terminationGracePeriodSeconds) ? 45 : self.terminationGracePeriodSeconds) * 1000 >= ((has(self.workerd) && has(self.workerd.shutdownDelayMs)) ? self.workerd.shutdownDelayMs : 20000) + ((has(self.workerd) && has(self.workerd.clusterStopTimeoutMs)) ? self.workerd.clusterStopTimeoutMs : 8000) + 5000`,message=`terminationGracePeriodSeconds must exceed (workerd.shutdownDelayMs + workerd.clusterStopTimeoutMs) by at least 5 seconds so SIGKILL never interrupts Durable Object handoff`
	Runtime *WorkerRuntime `json:"runtime,omitempty"`

	// Optional HTTP routing via a managed Kubernetes Gateway API HTTPRoute
	// targeting the Worker's ClusterIP Service (:80 -> :8787). When omitted,
	// no HTTPRoute is created and v0.4.0 behavior is preserved.
	Route *WorkerRoute `json:"route,omitempty"`

	// Optional declarative expiration lifecycle for ephemeral Workers (CI
	// integration tests, temporary demos, agent sandboxes, PR previews).
	// Fully PR/VCS-agnostic. When omitted, the Worker never expires.
	Lifecycle *WorkerLifecycle `json:"lifecycle,omitempty"`
}

// WorkerStatus is the observed state of a Worker.

type WorkerStatus struct {
	// +kubebuilder:validation:Format=int64
	ObservedGeneration *int64 `json:"observedGeneration,omitempty"`

	// +kubebuilder:validation:Enum=Pending;RollingOut;Ready;Degraded;Suspended;Purging;Failed
	// Phase Failed is reserved for a future v1alpha2 termination reason and is
	// never written by the v1alpha1 controller.
	Phase *string `json:"phase,omitempty"`

	// Pinned name of the resolved ClusterStore assigned at first bind. Prevents
	// silent rebinding if the cluster default ClusterStore changes.
	StoreName *string `json:"storeName,omitempty"`

	// Pinned metadata.uid of the bound ClusterStore, recorded atomically with
	// StoreName and BucketPrefix at first bind. Prevents a wrong-bucket Purge
	// and a silent rebind when the store is deleted and created again under
	// the same name (a recreated store holds a new UID): bind and Purge fail
	// closed with StoreMismatch until the original store is restored (#15).
	// Workers bound before v0.4.0 hold no StoreUID; they are never backfilled
	// automatically and fail closed until the operator sets the verified
	// kworkerd.io/pin-store-uid annotation.
	// +kubebuilder:validation:MaxLength=128
	StoreUID *string `json:"storeUID,omitempty"`

	// Current Deployment replica count (wired to /scale).
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Format=int32
	Replicas *int32 `json:"replicas,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Format=int32
	DesiredReplicas *int32 `json:"desiredReplicas,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Format=int32
	ReadyReplicas *int32 `json:"readyReplicas,omitempty"`

	// Number of pods running the latest reconciled source, env, and workerd
	// runtime specification.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Format=int32
	UpdatedReplicas *int32 `json:"updatedReplicas,omitempty"`

	// Serialized label selector of managed workerd pods (used by the /scale
	// subresource and HPA).
	Selector *string `json:"selector,omitempty"`

	// Name of the managed ClusterIP Service exposing the Worker's public HTTP
	// listener (:80 -> :8787).
	ServiceName *string `json:"serviceName,omitempty"`

	// Canonical URL of the managed Gateway API HTTPRoute
	// (<scheme>://<hostnames[0]>[<pathPrefix-if-not-root>], no trailing slash).
	// Written when the HTTPRoute is applied (even while RouteReady=Unknown);
	// wait for Ready=True (or RouteReady=True + FleetAvailable=True) before
	// treating traffic as routable. Retained on subsequent route errors while
	// spec.route stays set; cleared when spec.route is removed.
	// +kubebuilder:validation:MaxLength=2048
	URL *string `json:"url,omitempty"`

	// Effective UTC RFC 3339 expiration timestamp derived from spec.lifecycle.
	// Cleared when spec.lifecycle is removed.
	// +kubebuilder:validation:Format=date-time
	ExpiresAt *string `json:"expiresAt,omitempty"`

	// Pinned object-storage bucket URI and prefix
	// (<store.bucket>/<namespace>/<name>/) assigned to WORKERD_CLUSTER_BUCKET.
	// Purge always targets this recorded prefix.
	BucketPrefix *string `json:"bucketPrefix,omitempty"`

	ReconciledRevision *ReconciledRevision `json:"reconciledRevision,omitempty"`

	// +listType=map
	// +listMapKey=type
	Conditions []Condition `json:"conditions,omitempty"`
}

// WorkerSource is a type of the Worker API.

// Pre-bundled Worker OCI artifact or single-file inline ESM JS for this
// Worker. Exactly one of oci or inline must be set. v1alpha1 runs no
// in-cluster esbuild; both modes require "no_bundle": true and are staged into
// a pod-local RAM-backed /app volume mounted read-only into the
// operator-managed cloudflare/workerd container.
type WorkerSource struct {
	OCI *WorkerSourceOCI `json:"oci,omitempty"`

	Inline *WorkerSourceInline `json:"inline,omitempty"`
}

// WorkerSourceOCI is a type of the Worker API.

// Recommended production delivery path. References an immutable, digest-pinned
// OCI image (e.g. FROM scratch) or ORAS artifact containing a pre-bundled
// workerd project (wrangler.json or wrangler.jsonc with "no_bundle": true and
// compatibility_date, compiled JS/Wasm modules, optional static assets).
// Separates app delivery from operator-managed workerd runtime upgrades.
type WorkerSourceOCI struct {
	// Digest-pinned OCI reference (@sha256:...), e.g.
	// ghcr.io/acme/my-worker@sha256:0123... Mutable tags are rejected so GitOps
	// state is deterministic and the controller never polls external OCI
	// registries. The repository name is limited to registry/path characters and
	// must start with a letter or digit, so it can never be mistaken for a
	// command-line flag.
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[a-f0-9]{64}$`
	Reference string `json:"reference"`

	// Optional relative subdirectory inside the OCI artifact root containing the
	// pre-bundled project (e.g. dist, .open-next, _worker). Leading/trailing
	// slashes and path traversal segments (. and ..) are forbidden.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^[^/\s]+(/[^/\s]+)*$`
	// +kubebuilder:validation:XValidation:rule=`!self.matches("(^|/)[.][.]?($|/)")`,message=`source.oci.subPath must not contain "." or ".." path segments`
	SubPath *string `json:"subPath,omitempty"`

	// Image pull Secrets in the Worker's namespace used to pull private OCI
	// artifacts.
	// +listType=map
	// +listMapKey=name
	PullSecretRefs []LocalObjectRef `json:"pullSecretRefs,omitempty"`
}

// LocalObjectRef is a type of the Worker API.

type LocalObjectRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// WorkerSourceInline is a type of the Worker API.

// Lightweight dev/glue path embedding a single-file ESM JavaScript Worker
// directly in the Worker manifest (staged with "no_bundle": true; no esbuild
// or TypeScript transpilation in-cluster).
type WorkerSourceInline struct {
	// Single-file ESM JavaScript entrypoint written to index.js (max 64 KiB). Do
	// not embed secrets here; use spec.env.secretsStoreRefs or
	// spec.env.secretRefs.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	// +kubebuilder:validation:XValidation:rule=`size(bytes(self)) <= 65536`,message=`source.inline.code must not exceed 65536 bytes (UTF-8)`
	Code string `json:"code"`

	// Optional native wrangler.json configuration string for declaring Durable
	// Objects, migrations, KV, D1, R2, Queues, Workflows, Crons, Secrets Store
	// bindings, or Rate Limits alongside inline code (max 16 KiB). The staging
	// initContainer enforces name=<metadata.name>, main="index.js",
	// no_bundle=true, and injects a deterministic operator-pinned
	// compatibility_date if omitted. The general compatibility_date floor is
	// 2021-11-03; cluster caveats: kv_namespaces reads can be
	// up to cacheTtl (60s by default) stale, ratelimits count per pod, and
	// secrets_store_secrets needs compatibility_date >= 2024-04-03 (enforced
	// by the stager with no rpc-flag exception).
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=16384
	// +kubebuilder:validation:XValidation:rule=`size(bytes(self)) <= 16384`,message=`source.inline.wranglerJson must not exceed 16384 bytes (UTF-8)`
	WranglerJSON *string `json:"wranglerJson,omitempty"`
}

// WorkerStorage is a type of the Worker API.

// Object-storage binding and deletion lifecycle. Every Worker is rooted
// exclusively at <ClusterStore.spec.bucket>/<namespace>/<metadata.name>/
// (WORKERD_CLUSTER_BUCKET), guaranteeing zero prefix collisions within a
// namespace and preventing cross-namespace or nested Purge overlap.
type WorkerStorage struct {
	// Name of the cluster-scoped ClusterStore to bind to. When omitted at
	// creation, resolves to the cluster ClusterStore with isDefault=true and is
	// pinned in status.storeName so future default changes never silently rebind
	// this fleet.
	// The name of a ClusterStore object: lower-case letters, digits, dots,
	// and hyphens, as a DNS subdomain.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	StoreRef *string `json:"storeRef,omitempty"`

	// Controls what happens to workerd bucket state (v1/ leases, Durable Objects,
	// D1, R2, Workflows, telemetry) when this Worker is deleted. Retain leaves
	// bucket objects intact; Purge scales the fleet to 0, waits for all pods to
	// terminate, and runs an isolated purge Job deleting objects strictly under
	// status.bucketPrefix before removing the finalizer.
	// +kubebuilder:validation:Enum=Retain;Purge
	// +kubebuilder:default=Retain
	DeletionPolicy *string `json:"deletionPolicy,omitempty"`
}

// WorkerEnv is a type of the Worker API.

// Kubernetes-native Worker vars and Secrets Store overlay so the same
// immutable OCI digest promotes cleanly across dev/staging/prod without
// secrets in Git, Worker CRs, OCI artifacts, node disk, or the ClusterStore
// bucket.
type WorkerEnv struct {
	// Non-secret string variables overlaid onto wrangler.json vars inside the
	// pod-local RAM-backed /app volume.
	// +kubebuilder:validation:XValidation:rule=`self.all(key, key.matches("^[A-Za-z_][A-Za-z0-9_]*$"))`,message=`env.vars: every key must be a valid binding name (a letter or an underscore, then letters, digits, or underscores)`
	Vars map[string]string `json:"vars,omitempty"`

	// Same-namespace Kubernetes ConfigMaps merged into wrangler.json vars inside
	// the pod-local RAM-backed /app volume. Duplicate keys within configMapRefs
	// fail staging.
	// +listType=map
	// +listMapKey=name
	ConfigMapRefs []ConfigMapKeyRef `json:"configMapRefs,omitempty"`

	// Same-namespace Kubernetes Secrets merged into wrangler.json vars inside the
	// pod-local RAM-backed /app volume (medium: Memory) for Workers reading
	// synchronous env.MY_SECRET strings. Values never touch node disk or the
	// ClusterStore bucket. For native workerd Secrets Store bindings (await
	// env.MY_SECRET.get()), prefer secretsStoreRefs.
	// +listType=map
	// +listMapKey=name
	SecretRefs []SecretKeyRef `json:"secretRefs,omitempty"`

	// Native workerd Secrets Store integration. Same-namespace Kubernetes Secrets
	// injected directly into the workerd container as bare <NAME> environment
	// variables (1:1 upper-cased, non-alphanumerics replaced with "_", matching
	// wrangler.json secrets_store_secrets secret_name; workerd 2026-12-17 removed
	// the WORKERD_SECRET_ prefix). Read at startup into memory and never written
	// to wrangler.json, disk, or the ClusterStore bucket. Reserved operator/runtime
	// names and normalized names starting with a digit are rejected controller-side
	// as BindingNameConflict.
	// +listType=map
	// +listMapKey=name
	SecretsStoreRefs []SecretsStoreKeyRef `json:"secretsStoreRefs,omitempty"`
}

// ConfigMapKeyRef is a type of the Worker API.

type ConfigMapKeyRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:default=false
	Optional *bool `json:"optional,omitempty"`

	// Optional identifier prefix prepended to imported keys.
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	Prefix *string `json:"prefix,omitempty"`

	// Optional allowlist/rename mapping of ConfigMap keys. When omitted, all keys
	// in the ConfigMap are imported.
	// +listType=map
	// +listMapKey=key
	Keys []KeyMapping `json:"keys,omitempty"`
}

// KeyMapping is a type of the Worker API.

type KeyMapping struct {
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`

	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	As *string `json:"as,omitempty"`
}

// SecretKeyRef is a type of the Worker API.

type SecretKeyRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:default=false
	Optional *bool `json:"optional,omitempty"`

	// Optional identifier prefix prepended to imported keys.
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	Prefix *string `json:"prefix,omitempty"`

	// Optional allowlist/rename mapping of Secret keys. When omitted, all keys in
	// the Secret are imported.
	// +listType=map
	// +listMapKey=key
	Keys []KeyMapping `json:"keys,omitempty"`
}

// SecretsStoreKeyRef is a type of the Worker API.

type SecretsStoreKeyRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:default=false
	Optional *bool `json:"optional,omitempty"`

	// Optional prefix prepended literally (prefix + name) to each secret name
	// before bare <NAME> normalization. Leading digits are accepted here and
	// rejected controller-side as BindingNameConflict.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]+$`
	Prefix *string `json:"prefix,omitempty"`

	// Optional allowlist/rename mapping from Secret keys to wrangler.json
	// secrets_store_secrets secret_name values.
	// +listType=map
	// +listMapKey=key
	Keys []SecretsStoreKeyMapping `json:"keys,omitempty"`
}

// SecretsStoreKeyMapping is a type of the Worker API.

type SecretsStoreKeyMapping struct {
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`

	// Target secret_name before bare <NAME> normalization. Leading digits are
	// accepted here and rejected controller-side as BindingNameConflict.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+$`
	As *string `json:"as,omitempty"`
}

// WorkerRuntime is a type of the Worker API.

// Kubernetes fleet sizing, isolation, scheduling, and workerd daemon runtime
// controls. The cloudflare/workerd image version is managed at the operator
// level to prevent RBAC bypass and enable centralized runtime/V8 security
// patching.
type WorkerRuntime struct {
	// Desired number of workerd pods. Exposed via /scale for kubectl scale, HPA,
	// and KEDA. Defaults to 2 for high availability and zero-downtime Durable
	// Object handoff during rollouts and node drains (set 1 for single-node dev or
	// 0 to suspend). When attaching an HPA with GitOps, configure
	// ignoreDifferences (Argo CD) or field-manager ownership (Flux) on
	// .spec.runtime.replicas.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Format=int32
	// +kubebuilder:default=2
	Replicas *int32 `json:"replicas,omitempty"`

	// Optional zero-RBAC ServiceAccount in the Worker's namespace applied to
	// workerd pods and purge Jobs (automountServiceAccountToken is always false).
	// Intended for EKS Pod Identity or Workload Identity Federation for GKE scoped
	// to <ClusterStore.spec.bucket>/<namespace>/*.
	// +kubebuilder:validation:MinLength=1
	ServiceAccountName *string `json:"serviceAccountName,omitempty"`

	// Optional image pull Secrets in the Worker's namespace used when pulling the
	// operator's workerd and staging images from a private registry.
	// +listType=map
	// +listMapKey=name
	ImagePullSecrets []LocalObjectRef `json:"imagePullSecrets,omitempty"`

	// Optional Kubernetes RuntimeClass (e.g. gvisor or kata) for pods running
	// untrusted or high-isolation workloads. Recommended when executing untrusted
	// code because workerd is not a hardened multi-tenant sandbox.
	// +kubebuilder:validation:MinLength=1
	RuntimeClassName *string `json:"runtimeClassName,omitempty"`

	// Kubernetes compute requests and limits for each workerd container. Note:
	// each workerd instance runs JavaScript on a single thread (1 CPU core); scale
	// replicas to use more cores.
	Resources *ResourceRequirements `json:"resources,omitempty"`

	// Optional Kubernetes compute requests and limits for the bundle staging
	// initContainer.
	StageResources *ResourceRequirements `json:"stageResources,omitempty"`

	// emptyDir sizeLimit for --data-dir=/data (local SQLite Durable
	// Object/D1/Workflows scratch state and Cache API storage on each workerd
	// pod).
	// +kubebuilder:default=1Gi
	WorkDirSizeLimit *intstr.IntOrString `json:"workDirSizeLimit,omitempty"`

	// RAM-backed emptyDir (medium: Memory) sizeLimit for staged /app bundle files
	// (JS/Wasm, static assets, and rendered wrangler.json). Increase for bundles
	// with large static assets.
	// +kubebuilder:default=128Mi
	AppDirSizeLimit *intstr.IntOrString `json:"appDirSizeLimit,omitempty"`

	// Grace period on SIGTERM for workerd to wait out shutdownDelayMs (answering
	// 503 on GET :7000/ready while load balancers deregister) and hand off active
	// Durable Objects within clusterStopTimeoutMs. Enforced >= (shutdownDelayMs +
	// clusterStopTimeoutMs) + 5s.
	// +kubebuilder:validation:Minimum=15
	// +kubebuilder:validation:Format=int64
	// +kubebuilder:default=45
	TerminationGracePeriodSeconds *int64 `json:"terminationGracePeriodSeconds,omitempty"`

	// Additional annotations merged onto managed workerd pods (e.g. for service
	// mesh or scraping integrations). Keys under the reserved kworkerd.io/
	// prefix are rejected here and stripped defensively by the controller.
	// +kubebuilder:validation:MaxProperties=64
	// +kubebuilder:validation:XValidation:rule=`self.all(k, !k.startsWith("kworkerd.io/"))`,message=`podAnnotations keys must not use the reserved kworkerd.io/ prefix`
	PodAnnotations map[string]string `json:"podAnnotations,omitempty"`

	// Additional labels merged onto the managed workerd pod template metadata
	// only (never onto Deployment, Service, NetworkPolicy, or PDB selectors).
	// Keys under the reserved kworkerd.io/ or app.kubernetes.io/ prefixes are
	// rejected here and stripped defensively by the controller.
	// +kubebuilder:validation:MaxProperties=32
	// +kubebuilder:validation:XValidation:rule=`self.all(k, !k.startsWith("kworkerd.io/") && !k.startsWith("app.kubernetes.io/"))`,message=`podLabels keys must not use reserved kworkerd.io/ or app.kubernetes.io/ prefixes`
	PodLabels map[string]string `json:"podLabels,omitempty"`

	// Node selector constraints applied to managed workerd pods and ephemeral
	// purge Jobs.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Tolerations applied to managed workerd pods and ephemeral purge Jobs.
	Tolerations []Toleration `json:"tolerations,omitempty"`

	// Optional scheduling affinity for managed workerd pods (Deployment PodSpec
	// only; ephemeral purge Jobs never inherit it).
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// Optional pod topology spread constraints for managed workerd pods
	// (Deployment PodSpec only). When set, they replace the operator default
	// hostname+zone spread; an item without a labelSelector defaults to the
	// Worker's own pod labels.
	// +kubebuilder:validation:MaxItems=8
	TopologySpreadConstraints []corev1.TopologySpreadConstraint `json:"topologySpreadConstraints,omitempty"`

	// Optional PriorityClass name for managed workerd pods (Deployment PodSpec
	// only; ephemeral purge Jobs never inherit it).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	PriorityClassName *string `json:"priorityClassName,omitempty"`

	// +kubebuilder:default={}
	NetworkPolicy *NetworkPolicy `json:"networkPolicy,omitempty"`

	// +kubebuilder:default={}
	Workerd *WorkerdConfig `json:"workerd,omitempty"`

	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule=`(!(has(self.mode) && self.mode == "otlp") || (has(self.otlpEndpoint) && size(self.otlpEndpoint) > 0)) && (!(has(self.otlpEndpoint) && size(self.otlpEndpoint) > 0) || (has(self.mode) && self.mode == "otlp"))`,message=`telemetry.otlpEndpoint must be set if and only if telemetry.mode is otlp`
	// +kubebuilder:validation:XValidation:rule=`!has(self.otlpProtocol) || (has(self.mode) && self.mode == "otlp")`,message=`telemetry.otlpProtocol is only valid when telemetry.mode is otlp`
	// +kubebuilder:validation:XValidation:rule=`!has(self.otlpHeadersSecretRef) || (has(self.mode) && self.mode == "otlp")`,message=`telemetry.otlpHeadersSecretRef is only valid when telemetry.mode is otlp`
	// +kubebuilder:validation:XValidation:rule=`!has(self.tracesSampleRatio) || (has(self.mode) && self.mode != "off")`,message=`telemetry.tracesSampleRatio is only applicable when telemetry.mode is bucket or otlp`
	Telemetry *WorkerTelemetry `json:"telemetry,omitempty"`

	// Optional tuning of the managed ClusterIP Service (<name>, :80 -> :8787).
	Service *WorkerServiceConfig `json:"service,omitempty"`

	// Optional PodDisruptionBudget override for the managed PDB (<name>),
	// which exists only while desired replicas >= 2.
	PDB *WorkerPDBConfig `json:"pdb,omitempty"`

	// Optional Deployment rollout strategy override. MaxUnavailable stays
	// locked to 0 so a rollout never removes a serving pod before its
	// replacement is ready.
	Rollout *WorkerRolloutConfig `json:"rollout,omitempty"`

	// workerd image channel this fleet tracks (e.g. stable), resolved via the
	// operator --workerd-image-channels flag. Unknown channels fail closed
	// with InputsReady=False/RuntimeChannelNotFound.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`
	// +kubebuilder:default=stable
	Channel *string `json:"channel,omitempty"`
}

// WorkerServiceConfig is a type of the Worker API.

// Optional tuning of the managed ClusterIP Service. Selectors always stay
// operator-managed; only annotations and traffic policy are user-settable.
type WorkerServiceConfig struct {
	// Additional annotations merged onto the managed Service (e.g. for cloud
	// load-balancer integrations). Keys under the reserved kworkerd.io/
	// prefix are rejected here and stripped defensively by the controller.
	// +kubebuilder:validation:MaxProperties=32
	// +kubebuilder:validation:XValidation:rule=`self.all(k, !k.startsWith("kworkerd.io/"))`,message=`service.annotations keys must not use the reserved kworkerd.io/ prefix`
	Annotations map[string]string `json:"annotations,omitempty"`

	// Maps to Service spec.trafficDistribution (Kubernetes 1.33+). On older
	// clusters the managed Service apply is refused while this field is set,
	// so remove it before running the operator there.
	// +kubebuilder:validation:Enum=PreferClose;PreferSameZone;PreferSameNode
	TrafficDistribution *string `json:"trafficDistribution,omitempty"`

	// Maps to Service spec.sessionAffinity.
	// +kubebuilder:validation:Enum=None;ClientIP
	SessionAffinity *string `json:"sessionAffinity,omitempty"`
}

// WorkerPDBConfig is a type of the Worker API.

// Optional override of the managed PodDisruptionBudget. Exactly one of
// minAvailable or maxUnavailable may be set; when neither is set the
// operator default maxUnavailable: 1 applies.
// +kubebuilder:validation:XValidation:rule=`!(has(self.minAvailable) && has(self.maxUnavailable))`,message=`pdb.minAvailable and pdb.maxUnavailable are mutually exclusive`
type WorkerPDBConfig struct {
	MinAvailable *intstr.IntOrString `json:"minAvailable,omitempty"`

	MaxUnavailable *intstr.IntOrString `json:"maxUnavailable,omitempty"`
}

// WorkerRolloutConfig is a type of the Worker API.

// Optional override of the Deployment rolling update strategy.
type WorkerRolloutConfig struct {
	// Maps to Deployment spec.strategy.rollingUpdate.maxSurge. The controller
	// validates it as a strictly positive int or a non-zero percentage.
	MaxSurge *intstr.IntOrString `json:"maxSurge,omitempty"`
}

// ResourceRequirements is a type of the Worker API.

type ResourceRequirements struct {
	Requests map[string]intstr.IntOrString `json:"requests,omitempty"`

	Limits map[string]intstr.IntOrString `json:"limits,omitempty"`
}

// Toleration is a type of the Worker API.

type Toleration struct {
	Key *string `json:"key,omitempty"`

	// +kubebuilder:validation:Enum=Exists;Equal
	Operator *string `json:"operator,omitempty"`

	Value *string `json:"value,omitempty"`

	// +kubebuilder:validation:Enum=NoSchedule;PreferNoSchedule;NoExecute
	Effect *string `json:"effect,omitempty"`

	// +kubebuilder:validation:Format=int64
	TolerationSeconds *int64 `json:"tolerationSeconds,omitempty"`
}

// NetworkPolicy is a type of the Worker API.

// Ingress scoping for the managed NetworkPolicy (<name>-cluster). Cluster RPC
// port :7000 is always restricted strictly to pods of this Worker. Public HTTP
// port :8787 is allowed from any source by default (matching
// workerd.dev/docs/kubernetes/); set httpIngressFrom in zero-trust namespaces
// so the managed NetworkPolicy does not widen existing ingress rules.
type NetworkPolicy struct {
	// Optional list of NetworkPolicyPeer rules restricting which namespaces or
	// pods may connect to HTTP port :8787. Omitted (nil) allows all sources to
	// reach :8787; an explicit empty list ([]) denies all HTTP ingress by
	// omitting the :8787 rule.
	// +kubebuilder:validation:MaxItems=64
	HTTPIngressFrom []IngressPeer `json:"httpIngressFrom,omitempty"`
}

// MarshalJSON preserves the distinction between omitted (nil: allow all :8787)
// and explicit empty ([]IngressPeer{}: deny all :8787), which encoding/json's
// omitempty would otherwise collapse during typed Go client round-trips.
func (n NetworkPolicy) MarshalJSON() ([]byte, error) {
	if n.HTTPIngressFrom != nil && len(n.HTTPIngressFrom) == 0 {
		return []byte(`{"httpIngressFrom":[]}`), nil
	}
	type alias NetworkPolicy
	return json.Marshal(alias(n))
}

// IngressPeer is a type of the Worker API.

// +kubebuilder:validation:XValidation:rule=`has(self.namespaceSelector) || has(self.podSelector) || has(self.ipBlock)`,message=`each httpIngressFrom peer must set at least one of namespaceSelector, podSelector, or ipBlock`
// +kubebuilder:validation:XValidation:rule=`!(has(self.ipBlock) && (has(self.namespaceSelector) || has(self.podSelector)))`,message=`each httpIngressFrom peer must not combine ipBlock with namespaceSelector or podSelector`
type IngressPeer struct {
	NamespaceSelector *PeerSelector `json:"namespaceSelector,omitempty"`

	PodSelector *PeerSelector `json:"podSelector,omitempty"`

	IPBlock *IPBlock `json:"ipBlock,omitempty"`
}

// PeerSelector is a type of the Worker API.

type PeerSelector struct {
	MatchLabels map[string]string `json:"matchLabels,omitempty"`

	// +kubebuilder:validation:MaxItems=64
	MatchExpressions []PeerSelectorRequirement `json:"matchExpressions,omitempty"`
}

// PeerSelectorRequirement is a type of the Worker API.

// +kubebuilder:validation:XValidation:rule=`("In" == self.operator || "NotIn" == self.operator) ? (has(self.values) && size(self.values) > 0) : (!has(self.values) || size(self.values) == 0)`,message=`httpIngressFrom matchExpressions: values must be given for In and NotIn, and must be empty for Exists and DoesNotExist`
type PeerSelectorRequirement struct {
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`

	// +kubebuilder:validation:Enum=In;NotIn;Exists;DoesNotExist
	Operator string `json:"operator"`

	// +kubebuilder:validation:MaxItems=64
	Values []string `json:"values,omitempty"`
}

// IPBlock is a type of the Worker API.

type IPBlock struct {
	// +kubebuilder:validation:MinLength=1
	CIDR string `json:"cidr"`

	Except []string `json:"except,omitempty"`
}

// WorkerdConfig is a type of the Worker API.

// Direct cloudflare/workerd cluster runtime controls.
type WorkerdConfig struct {
	// Maps to WORKERD_SHUTDOWN_DELAY_MS. Time after SIGTERM during which the pod
	// keeps serving HTTP while GET :7000/ready returns 503 so load balancers and
	// kube-proxy stop routing new requests.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=300000
	// +kubebuilder:default=20000
	ShutdownDelayMs *int `json:"shutdownDelayMs,omitempty"`

	// Maps to WORKERD_CLUSTER_STOP_TIMEOUT_MS. Time budget after shutdownDelayMs
	// to finish in-flight requests and hand off Durable Objects to peer pods
	// before exiting. Also drives Deployment minReadySeconds
	// (ceil(clusterStopTimeoutMs/1000) + 2s).
	// +kubebuilder:validation:Minimum=1000
	// +kubebuilder:validation:Maximum=3600000
	// +kubebuilder:default=8000
	ClusterStopTimeoutMs *int `json:"clusterStopTimeoutMs,omitempty"`

	// Passes --verbose to workerd to log verbose runtime diagnostics to stderr.
	// +kubebuilder:default=false
	Verbose *bool `json:"verbose,omitempty"`
}

// WorkerTelemetry is a type of the Worker API.

// workerd OpenTelemetry traces and logs configuration. Choose at most one
// sink: bucket files (WORKERD_OTEL=1) or an OTLP/HTTP collector
// (OTEL_EXPORTER_OTLP_ENDPOINT); setting both causes workerd to refuse
// startup.
type WorkerTelemetry struct {
	// "off" disables telemetry; "bucket" sets WORKERD_OTEL=1 to write gzipped
	// NDJSON files under <prefix>/v1/services/telemetry/{traces,logs}/; "otlp"
	// sets OTEL_EXPORTER_OTLP_ENDPOINT.
	// +kubebuilder:validation:Enum=off;bucket;otlp
	// +kubebuilder:default=off
	Mode *string `json:"mode,omitempty"`

	// HTTP/HTTPS OTLP collector URL (e.g. http://otel-collector:4318). workerd
	// appends /v1/traces and /v1/logs. Userinfo is forbidden.
	// +kubebuilder:validation:Pattern=`^https?://[^/@\s]+(/[^@\s]*)?$`
	OTLPEndpoint *string `json:"otlpEndpoint,omitempty"`

	// Maps to OTEL_EXPORTER_OTLP_PROTOCOL (workerd defaults to http/protobuf).
	// +kubebuilder:validation:Enum=http/protobuf;http/json
	OTLPProtocol *string `json:"otlpProtocol,omitempty"`

	OTLPHeadersSecretRef *OTLPHeadersSecretRef `json:"otlpHeadersSecretRef,omitempty"`

	// Maps to OTEL_TRACES_SAMPLER_ARG (decimal between 0 and 1, workerd default
	// "1"). Sampling traces (e.g. "0.05") materially reduces event-loop CPU
	// overhead while continuing to export logs.
	// +kubebuilder:validation:Pattern=`^(0(\.[0-9]+)?|1(\.0+)?)$`
	TracesSampleRatio *string `json:"tracesSampleRatio,omitempty"`
}

// OTLPHeadersSecretRef is a type of the Worker API.

// Optional same-namespace Secret holding the OTLP headers injected as
// OTEL_EXPORTER_OTLP_HEADERS (comma-separated name=value pairs with
// percent-encoded values).
type OTLPHeadersSecretRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:default=headers
	Key *string `json:"key,omitempty"`
}

// ReconciledRevision is a type of the Worker API.

// Latest source, overlay, and workerd runtime revision rolled out to the
// managed Deployment.
type ReconciledRevision struct {
	// Controller-keyed HMAC digest of the reconciled source and resolved
	// ConfigMap/Secret overlay (not an unkeyed secret hash).
	SourceDigest *string `json:"sourceDigest,omitempty"`

	// Pinned operator-managed cloudflare/workerd container image reference
	// currently deployed to this fleet.
	WorkerdImage *string `json:"workerdImage,omitempty"`

	// +kubebuilder:validation:Format=date-time
	UpdatedAt *string `json:"updatedAt,omitempty"`
}

// WorkerRoute declares an optional Kubernetes Gateway API HTTPRoute targeting
// the Worker's managed ClusterIP Service (<name>:80 -> :8787). An empty object
// ({}) opts into cluster defaults (--default-gateway and
// --default-route-domain).
type WorkerRoute struct {
	// Explicit lowercase RFC 1123 hostnames (no wildcards). When omitted, the
	// controller generates
	// <worker.name>-<sha256(namespace+"\x00"+name)[:12]>.<default-route-domain>
	// from --default-route-domain, or fails closed with InvalidResources if
	// unset.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+$`
	// +listType=set
	Hostnames []string `json:"hostnames,omitempty"`

	// Target Gateway parentRefs (group gateway.networking.k8s.io, kind
	// Gateway). When omitted, uses --default-gateway (and optional
	// --default-gateway-section-name), or fails closed with InvalidResources
	// if unset.
	// +kubebuilder:validation:MaxItems=16
	ParentRefs []RouteParentRef `json:"parentRefs,omitempty"`

	// Optional URL path prefix matched by the HTTPRoute and appended to
	// status.url (when not "/"). Defaults to "/". Must start with "/", contain
	// no "." or ".." segments, no "//", and no trailing "/" except "/".
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^/[A-Za-z0-9._~:@!$&'()*+,;=/-]*$`
	// +kubebuilder:validation:XValidation:rule=`self == "/" || (!self.endsWith("/") && !self.matches("(^|/)[.][.]?($|/)") && !self.contains("//"))`,message=`route.pathPrefix must not contain "." or ".." segments, "//", or a trailing "/" (except "/")`
	PathPrefix *string `json:"pathPrefix,omitempty"`

	// URL scheme written into status.url ("http" or "https"). Defaults to
	// --default-route-scheme (default "https"). Affects status.url only;
	// workerd always listens on plain HTTP :8787 behind the Gateway.
	// +kubebuilder:validation:Enum=http;https
	Scheme *string `json:"scheme,omitempty"`
}

// RouteParentRef selects a Gateway (gateway.networking.k8s.io/v1) to attach
// the managed HTTPRoute to.
type RouteParentRef struct {
	// Name of the target Gateway object.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// Optional namespace of the target Gateway. Defaults to the Worker's
	// namespace when omitted. Cross-namespace attachment must be allowed by
	// both --allowed-route-gateways (when set) and the Gateway's
	// spec.listeners[].allowedRoutes.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace *string `json:"namespace,omitempty"`

	// Optional listener sectionName on the target Gateway.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	SectionName *string `json:"sectionName,omitempty"`
}

// WorkerLifecycle declares optional automatic expiration for ephemeral
// Workers. Exactly one of ttlAfterCreated or expiresAt must be set.
// +kubebuilder:validation:MinProperties=1
// +kubebuilder:validation:XValidation:rule=`!(has(self.ttlAfterCreated) && has(self.expiresAt))`,message=`lifecycle.ttlAfterCreated and lifecycle.expiresAt are mutually exclusive`
type WorkerLifecycle struct {
	// Relative lifetime measured from metadata.creationTimestamp (s, m, and h
	// units only, e.g. "30m", "24h", "2h30m"). Fractional values and ms/d
	// units are rejected at admission; the controller enforces 1m <= d <= 8760h
	// (out-of-range values surface as InputsReady=False/InvalidResources).
	// Recommended for GitOps-managed Workers.
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^([0-9]+(s|m|h))+$`
	TTLAfterCreated *string `json:"ttlAfterCreated,omitempty"`

	// Absolute RFC 3339 expiration timestamp. Timezone offsets and fractional
	// seconds are accepted and normalized to UTC in status.expiresAt.
	// Recommended for CI workflows that extend previews on push; avoid leaving
	// a past expiresAt in a GitOps repo with auto-sync enabled.
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Format=date-time
	ExpiresAt *string `json:"expiresAt,omitempty"`
}
