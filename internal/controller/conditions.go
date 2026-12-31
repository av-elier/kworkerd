// Package controller holds what the controllers of kworkerd share: the
// ownership of managed objects, the vocabulary of conditions, the one
// writer of status, finalizers, the backoff of errors, and the field
// indexes. The controllers of Blocks 3 to 7 are built on it.
package controller

import (
	"time"
	"unicode/utf8"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// Labels that every managed object carries.
const (
	// ManagedByLabel marks an object as managed by kworkerd.
	ManagedByLabel = "app.kubernetes.io/managed-by"
	// ManagedByValue is the value of ManagedByLabel.
	ManagedByValue = "kworkerd"
	// NameLabel holds the name of the owner: the Worker, or the ClusterStore
	// for its own children.
	NameLabel = "app.kubernetes.io/name"
	// ComponentLabel tells the managed objects of one owner apart.
	ComponentLabel = "app.kubernetes.io/component"
)

// Components, the values of ComponentLabel.
const (
	ComponentDeployment    = "deployment"
	ComponentWorkerd       = "workerd"
	ComponentService       = "service"
	ComponentNetworkPolicy = "networkpolicy"
	ComponentPDB           = "pdb"
	ComponentClusterKey    = "cluster-key"
	ComponentStoreCreds    = "store-creds"
	ComponentSource        = "source"
	ComponentEnv           = "env"
	ComponentStoreCA       = "store-ca"
	ComponentRegistryCA    = "registry-ca"
	ComponentPurge         = "purge"
	ComponentHTTPRoute     = "httproute"
)

// Finalizers and annotations of the roadmap.
const (
	// InUseFinalizer holds a ClusterStore while a Worker is bound to it.
	InUseFinalizer = "kworkerd.io/in-use"
	// PurgeFinalizer holds a Worker until its bucket prefix is purged.
	PurgeFinalizer = "kworkerd.io/purge-bucket-prefix"
	// SkipPurgeAnnotation releases the purge finalizer without a purge.
	SkipPurgeAnnotation = "kworkerd.io/skip-purge-on-delete"
)

// Condition types.
const (
	CondStoreReady      = "StoreReady"
	CondInputsReady     = "InputsReady"
	CondClusterKeyReady = "ClusterKeyReady"
	CondFleetAvailable  = "FleetAvailable"
	CondRouteReady      = "RouteReady"
	CondBucketReachable = "BucketReachable"
	CondReady           = "Ready"
)

// Condition statuses.
const (
	True    = "True"
	False   = "False"
	Unknown = "Unknown"
)

// Phases.
const (
	PhasePending    = "Pending"
	PhaseRollingOut = "RollingOut"
	PhaseReady      = "Ready"
	PhaseDegraded   = "Degraded"
	PhaseSuspended  = "Suspended"
	PhasePurging    = "Purging"
	PhaseFailed     = "Failed"
)

// Reasons of conditions: every reason of the API reference, section 7,
// and the lifecycle reasons of the controllers.
const (
	ReasonStoreNotFound          = "StoreNotFound"
	ReasonNoDefaultStore         = "NoDefaultStore"
	ReasonAmbiguousDefault       = "AmbiguousDefaultStore"
	ReasonNamespaceNotAllowed    = "NamespaceNotAllowed"
	ReasonStoreTerminating       = "StoreTerminating"
	ReasonStoreMismatch          = "StoreMismatch"
	ReasonCredentialsInvalid     = "CredentialsInvalid"
	ReasonBucketUnreachable      = "BucketUnreachable"
	ReasonProbedByWorkloadPods   = "ProbedByWorkloadPods"
	ReasonReferenceNotFound      = "ReferenceNotFound"
	ReasonRuntimeClassNotFound   = "RuntimeClassNotFound"
	ReasonRuntimeChannelNotFound = "RuntimeChannelNotFound"
	ReasonBindingNameConflict    = "BindingNameConflict"
	ReasonWranglerJsonInvalid    = "WranglerJsonInvalid"
	ReasonBundleTooLarge         = "BundleTooLarge"
	ReasonScaledToZero           = "ScaledToZero"
	ReasonRolloutStalled         = "RolloutStalled"
	ReasonRolloutPaused          = RolloutReasonPaused
	ReasonRolloutQueued          = RolloutReasonQueued
	ReasonRolloutHalted          = RolloutReasonHalted
	ReasonStagingFailed          = "StagingFailed"
	ReasonStagerContractMismatch = "StagerContractMismatch"
	ReasonDigestMismatch         = "DigestMismatch"
	ReasonContainerOOMKilled     = "ContainerOOMKilled"
	ReasonWorkerdCrashLoop       = "WorkerdCrashLoop"
	ReasonImagePullBackOff       = "ImagePullBackOff"
	ReasonForeignObject          = "ForeignObject"
	ReasonReconciling            = "Reconciling"
	ReasonGenerationStale        = "GenerationStale"
	ReasonReconcileError         = "ReconcileError"
	ReasonImmutableField         = "ImmutableFieldMismatch"
	ReasonClusterKeyMissing      = "ClusterKeyMissing"
	ReasonInvalidResources       = "InvalidResources"
	ReasonPurgeFailed            = "PurgeFailed"
	ReasonGatewayAPINotInstalled = "GatewayAPINotInstalled"
	ReasonRouteDomainNotAllowed  = "RouteDomainNotAllowed"
	ReasonRouteParentNotAllowed  = "RouteParentNotAllowed"
	ReasonRouteHostConflict      = "RouteHostConflict"
	ReasonRouteRejected          = "RouteRejected"
)

// reasons lists every reason constant; the vocabulary test checks the
// list against the API reference.
var reasons = []string{
	ReasonStoreNotFound, ReasonNoDefaultStore, ReasonAmbiguousDefault, ReasonNamespaceNotAllowed,
	ReasonStoreTerminating, ReasonStoreMismatch, ReasonCredentialsInvalid, ReasonBucketUnreachable,
	ReasonProbedByWorkloadPods, ReasonReferenceNotFound, ReasonRuntimeClassNotFound, ReasonRuntimeChannelNotFound, ReasonBindingNameConflict,
	ReasonWranglerJsonInvalid, ReasonBundleTooLarge, ReasonScaledToZero, ReasonRolloutStalled,
	ReasonRolloutPaused, ReasonRolloutQueued, ReasonRolloutHalted,
	ReasonStagingFailed, ReasonStagerContractMismatch, ReasonDigestMismatch, ReasonContainerOOMKilled, ReasonWorkerdCrashLoop, ReasonImagePullBackOff, ReasonForeignObject, ReasonReconciling,
	ReasonGenerationStale, ReasonReconcileError, ReasonImmutableField, ReasonClusterKeyMissing,
	ReasonInvalidResources, ReasonPurgeFailed,
	ReasonGatewayAPINotInstalled, ReasonRouteDomainNotAllowed, ReasonRouteParentNotAllowed, ReasonRouteHostConflict, ReasonRouteRejected,
}

// MaxMessageLength is the longest message of a condition; a longer one is
// cut, because the CRD sets no limit.
const MaxMessageLength = 1024

// NewCondition returns a condition of a type, a status, a reason, and a
// message, without a time: SetCondition sets the time.
func NewCondition(conditionType, status, reason, message string) v1alpha1.Condition {
	return v1alpha1.Condition{Type: conditionType, Status: status, Reason: reason, Message: message}
}

// FormatTime returns the time in the form the API server accepts for
// lastTransitionTime: RFC 3339 in UTC with the zone.
func FormatTime(now time.Time) string {
	return now.UTC().Format(time.RFC3339)
}

// SetCondition sets a condition as meta.SetStatusCondition does, with the
// time of the transition taken from now: a condition of the same type is
// updated in place; lastTransitionTime changes only when the status
// changes; observedGeneration is the generation of the object being
// reconciled; an unknown type is appended. It reports whether the list
// changed.
func SetCondition(conditions *[]v1alpha1.Condition, condition v1alpha1.Condition, generation int64, now time.Time) bool {
	if len(condition.Message) > MaxMessageLength {
		cut := condition.Message[:MaxMessageLength]
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		condition.Message = cut
	}
	condition.ObservedGeneration = &generation
	condition.LastTransitionTime = FormatTime(now)
	for i, existing := range *conditions {
		if existing.Type != condition.Type {
			continue
		}
		if existing.Status == condition.Status {
			condition.LastTransitionTime = existing.LastTransitionTime
		}
		if equalCondition(existing, condition) {
			return false
		}
		(*conditions)[i] = condition
		return true
	}
	*conditions = append(*conditions, condition)
	return true
}

func equalCondition(a, b v1alpha1.Condition) bool {
	return a.Status == b.Status && a.Reason == b.Reason && a.Message == b.Message &&
		a.LastTransitionTime == b.LastTransitionTime && pointerEqual(a.ObservedGeneration, b.ObservedGeneration)
}

func pointerEqual(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// FindCondition returns the condition of a type, or nil.
func FindCondition(conditions []v1alpha1.Condition, conditionType string) *v1alpha1.Condition {
	for i := range conditions {
		if conditions[i].Type == conditionType {
			return &conditions[i]
		}
	}
	return nil
}

// RemoveCondition removes the condition of a type and reports whether the
// list changed.
func RemoveCondition(conditions *[]v1alpha1.Condition, conditionType string) bool {
	for i, existing := range *conditions {
		if existing.Type == conditionType {
			*conditions = append((*conditions)[:i], (*conditions)[i+1:]...)
			return true
		}
	}
	return false
}

// NewConditions copies a stored list and keeps the first condition of
// each type, so that a list written by hand on Kubernetes 1.25, which
// accepts a duplicate type, cannot make every later write fail.
func NewConditions(stored []v1alpha1.Condition) []v1alpha1.Condition {
	seen := map[string]bool{}
	var out []v1alpha1.Condition
	for _, condition := range stored {
		if seen[condition.Type] {
			continue
		}
		seen[condition.Type] = true
		out = append(out, condition)
	}
	return out
}

// PhaseFromReady maps the Ready condition to a phase: Unknown is Pending,
// False is Degraded, True is Ready. Suspended and Purging take precedence
// and are set by the controllers that own them; Failed is not used.
func PhaseFromReady(ready *v1alpha1.Condition) string {
	if ready == nil {
		return PhasePending
	}
	switch ready.Status {
	case True:
		return PhaseReady
	case False:
		return PhaseDegraded
	default:
		return PhasePending
	}
}

// CamelCase reports whether a reason is CamelCase: letters and digits,
// starting with an upper-case letter.
func CamelCase(reason string) bool {
	if reason == "" || reason[0] < 'A' || reason[0] > 'Z' {
		return false
	}
	for _, c := range reason {
		letter := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
		digit := c >= '0' && c <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}
