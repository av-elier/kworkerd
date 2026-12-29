package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClusterStore declares an object-storage backend (S3-compatible with
// conditional writes or Google Cloud Storage) for cloudflare/workerd clusters.
// Each bound Worker is rooted under <spec.bucket>/<namespace>/<worker-name>/
// (passed to WORKERD_CLUSTER_BUCKET, where workerd stores cluster state under
// v1/). When credentialsSecretRef is set, one ClusterStore defines a single
// trust domain; omit credentialsSecretRef to authenticate per namespace via
// EKS Pod Identity or Workload Identity Federation for GKE on
// Worker.spec.runtime.serviceAccountName.
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=clusterstores,scope=Cluster,shortName=cstore
// +kubebuilder:subresource:status
// +kubebuilder:metadata:annotations="kworkerd.io/spec-version=v1alpha1"
// +kubebuilder:validation:XValidation:rule=`self.metadata.name.matches("^[a-z]([a-z0-9-]{0,48}[a-z0-9])?$")`,message=`ClusterStore metadata.name must be a lowercase RFC 1035 label of at most 50 characters (it is written as a label value and into names derived from it, which hold at most 63 characters)`
// +kubebuilder:printcolumn:name="Bucket",type=string,JSONPath=".spec.bucket"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Default",type=boolean,JSONPath=".spec.isDefault"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type ClusterStore struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:XValidation:rule=`!has(self.endpoint) || self.bucket.startsWith("s3://")`,message=`endpoint (AWS_ENDPOINT_URL) is only supported for s3:// buckets`
	// +kubebuilder:validation:XValidation:rule=`!has(self.region) || self.bucket.startsWith("s3://")`,message=`region (AWS_REGION) is only applicable to s3:// buckets`
	// +kubebuilder:validation:XValidation:rule=`!has(self.caBundleConfigMapRef) || self.bucket.startsWith("s3://")`,message=`caBundleConfigMapRef is only applicable to custom s3:// endpoints`
	// +kubebuilder:validation:XValidation:rule=`!has(self.s3) || self.bucket.startsWith("s3://")`,message=`s3 is only applicable to s3:// buckets`
	Spec ClusterStoreSpec `json:"spec"`

	// +kubebuilder:validation:Optional
	Status ClusterStoreStatus `json:"status,omitempty"`
}

// ClusterStoreList holds a list of ClusterStore objects.
// +kubebuilder:object:root=true
type ClusterStoreList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterStore `json:"items"`
}

// ClusterStoreSpec is the desired state of a ClusterStore.

type ClusterStoreSpec struct {
	// Immutable object-storage bucket URI (with optional per-cluster base prefix,
	// no trailing slash) forming the base for WORKERD_CLUSTER_BUCKET. Upstream
	// workerd supports s3:// stores with conditional writes (Amazon S3, Cloudflare
	// R2, Tigris, etc.) and gs:// (Google Cloud Storage using native generation
	// preconditions; never use GCS's S3-compatible API). Disable bucket object
	// versioning and soft delete because workerd renews pod leases every few
	// seconds. Include a unique cluster prefix when multiple Kubernetes clusters
	// share one physical bucket.
	// +kubebuilder:validation:MinLength=8
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:Pattern=`^(s3|gs)://[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/[a-zA-Z0-9]([a-zA-Z0-9._-]*[a-zA-Z0-9])?)*$`
	// +kubebuilder:validation:XValidation:rule=`self == oldSelf`,message=`spec.bucket is immutable once created`
	// +kubebuilder:validation:XValidation:rule=`!self.contains("..")`,message=`spec.bucket must not contain consecutive dots ("..")`
	Bucket string `json:"bucket"`

	// Optional custom S3-compatible endpoint URL passed as AWS_ENDPOINT_URL (e.g.
	// Cloudflare R2 or Tigris). Userinfo (user:pass@host) is forbidden; only valid
	// for s3:// buckets.
	// +kubebuilder:validation:Pattern=`^https?://[^/@\s]+(/[^@\s]*)?$`
	Endpoint *string `json:"endpoint,omitempty"`

	// Optional S3 storage region passed as AWS_REGION (e.g. us-east-1, or auto for
	// Cloudflare R2; workerd defaults to us-east-1 when unset). Only valid for
	// s3:// buckets.
	// +kubebuilder:validation:MinLength=1
	Region *string `json:"region,omitempty"`

	CABundleConfigMapRef *CABundleConfigMapRef `json:"caBundleConfigMapRef,omitempty"`

	CredentialsSecretRef *CredentialsSecretRef `json:"credentialsSecretRef,omitempty"`

	// Optional S3-specific settings, only applicable to s3:// buckets.
	S3 *ClusterStoreS3Config `json:"s3,omitempty"`

	// Marks this ClusterStore as the cluster default for newly created Workers
	// that omit spec.storage.storeRef. Existing Workers stay pinned to
	// status.storeName and are never silently rebound if the default changes.
	// +kubebuilder:default=false
	IsDefault *bool `json:"isDefault,omitempty"`

	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule=`!has(self.selector) || (has(self.from) && self.from == "Selector")`,message=`allowedNamespaces.selector is only allowed when allowedNamespaces.from is Selector`
	// +kubebuilder:validation:XValidation:rule=`!(has(self.from) && self.from == "Selector") || has(self.selector)`,message=`allowedNamespaces.selector is required when allowedNamespaces.from is Selector`
	// +kubebuilder:validation:XValidation:rule=`!has(self.selector) || (has(self.selector.matchLabels) && size(self.selector.matchLabels) > 0) || (has(self.selector.matchExpressions) && size(self.selector.matchExpressions) > 0)`,message=`allowedNamespaces.selector must not be empty (an empty selector matches all namespaces)`
	AllowedNamespaces *AllowedNamespaces `json:"allowedNamespaces,omitempty"`
}

// ClusterStoreStatus is the observed state of a ClusterStore.

type ClusterStoreStatus struct {
	// +kubebuilder:validation:Format=int64
	ObservedGeneration *int64 `json:"observedGeneration,omitempty"`

	// +kubebuilder:validation:Enum=Pending;Ready;Degraded
	Phase *string `json:"phase,omitempty"`

	// Number of Workers that reference this store, by a pinned
	// status.storeName or by spec.storage.storeRef, each counted once. It
	// is the count that holds the kworkerd.io/in-use finalizer: while it
	// is not zero, a store under deletion is not removed.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Format=int32
	WorkerCount *int32 `json:"workerCount,omitempty"`

	// Timestamp of the most recent bucket connectivity/CAS probe. Reserved and
	// never written in v1alpha1: probe recency is tracked in memory by the
	// controller to avoid periodic status-write churn.
	// +kubebuilder:validation:Format=date-time
	LastProbedAt *string `json:"lastProbedAt,omitempty"`

	// +listType=map
	// +listMapKey=type
	Conditions []Condition `json:"conditions,omitempty"`
}

// CABundleConfigMapRef is a type of the ClusterStore API.

// Optional ConfigMap containing a custom CA certificate bundle (PEM) for
// private TLS S3-compatible endpoints. Projected into each bound Worker's
// namespace and wired via SSL_CERT_FILE (honored by workerd's
// rustls-platform-verifier bucket HTTP client). Must reside in an
// operator-permitted credentials namespace (--credentials-secret-namespace).
type CABundleConfigMapRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:default=ca.crt
	Key *string `json:"key,omitempty"`
}

// CredentialsSecretRef is a type of the ClusterStore API.

// Optional reference to a Kubernetes Secret containing static cloud storage
// credentials. Must reside in an operator-permitted namespace
// (--credentials-secret-namespace, default kworkerd-system). Projected into
// each bound Worker's namespace (mounted as AWS_CREDENTIALS_FILE for s3:// for
// zero-restart rotation, or GOOGLE_APPLICATION_CREDENTIALS for gs://), so a
// ClusterStore using a shared credentialsSecretRef is a single trust domain.
// Omit to use per-namespace EKS Pod Identity or Workload Identity Federation
// for GKE on Worker.spec.runtime.serviceAccountName (note: workerd does not
// support AWS IRSA or EC2 instance profiles).
type CredentialsSecretRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`
}

// ClusterStoreS3Config is a type of the ClusterStore API.

// Optional S3-specific settings for s3:// buckets.
type ClusterStoreS3Config struct {
	// AddressingStyle overrides how the operator, the stager purge, and the
	// workerd bucket client address the bucket: Auto keeps the historical
	// behavior (path-style when a custom endpoint is set, virtual-hosted
	// otherwise), Path forces path-style requests, and VirtualHosted forces
	// virtual-hosted-style requests.
	// +kubebuilder:validation:Enum=Auto;Path;VirtualHosted
	// +kubebuilder:default=Auto
	AddressingStyle *string `json:"addressingStyle,omitempty"`
}

// AllowedNamespaces is a type of the ClusterStore API.

// Controls which namespaces may bind Workers to this ClusterStore. Defaults to
// from=All; use from=Selector with a non-empty label selector to restrict
// access.
type AllowedNamespaces struct {
	// +kubebuilder:validation:MaxLength=16
	// +kubebuilder:validation:Enum=All;Selector
	// +kubebuilder:default=All
	From *string `json:"from,omitempty"`

	Selector *NamespaceSelector `json:"selector,omitempty"`
}

// NamespaceSelector is a type of the ClusterStore API.

// Non-empty label selector over Namespace labels when from=Selector.
type NamespaceSelector struct {
	// +kubebuilder:validation:MaxProperties=64
	MatchLabels map[string]string `json:"matchLabels,omitempty"`

	// +kubebuilder:validation:MaxItems=64
	MatchExpressions []NamespaceSelectorRequirement `json:"matchExpressions,omitempty"`
}

// NamespaceSelectorRequirement is a type of the ClusterStore API.

// +kubebuilder:validation:XValidation:rule=`("In" == self.operator || "NotIn" == self.operator) ? (has(self.values) && size(self.values) > 0) : (!has(self.values) || size(self.values) == 0)`,message=`allowedNamespaces.selector.matchExpressions: values must be given for In and NotIn, and must be empty for Exists and DoesNotExist`
type NamespaceSelectorRequirement struct {
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`

	// +kubebuilder:validation:Enum=In;NotIn;Exists;DoesNotExist
	Operator string `json:"operator"`

	// +kubebuilder:validation:MaxItems=64
	Values []string `json:"values,omitempty"`
}
