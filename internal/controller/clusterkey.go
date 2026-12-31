package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const (
	// ClusterKeyEntry is the key inside <name>-cluster-key holding the
	// hex-encoded WORKERD_CLUSTER_KEY.
	ClusterKeyEntry = "key"
	// ClusterKeyBytes is the raw random length of the cluster key; hex
	// encoding produces 64 lowercase characters (workerd requires >= 32 bytes).
	ClusterKeyBytes = 32
)

// ClusterKeyName returns the name of the cluster key Secret of a Worker.
func ClusterKeyName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-" + ComponentClusterKey
}

// newClusterKey generates ClusterKeyBytes of cryptographically random data
// and returns it hex-encoded in lowercase. It is independent of the
// revision-digest HMAC key in internal/hmackey.
func newClusterKey() (string, error) {
	raw := make([]byte, ClusterKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating cluster key: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// NewClusterKeySecret constructs a fresh, immutable Secret holding hexKey
// under ClusterKeyEntry, labelled and owned by worker with
// blockOwnerDeletion: true.
func NewClusterKeySecret(worker *v1alpha1.Worker, hexKey string, scheme *runtime.Scheme) (*corev1.Secret, error) {
	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      ClusterKeyName(worker),
		},
		Type:      corev1.SecretTypeOpaque,
		Immutable: ptr.To(true),
		Data:      map[string][]byte{ClusterKeyEntry: []byte(hexKey)},
	}
	if err := own(secret, worker, ComponentClusterKey, scheme); err != nil {
		return nil, err
	}
	return secret, nil
}

// checkClusterKey probes whether <name>-cluster-key exists and is managed by
// worker without using get on Secrets (retained from Block 4 even though
// Step 6.2 added cluster-wide get for secretsStoreRefs, so cluster-key
// values are never decoded into controller structs). It sends a no-op
// JSONPatch test on /metadata/name and decodes the response into
// PartialObjectMetadata so .data is discarded during decoding.
// Unlike credential projections, a cluster-key Secret must also carry a
// controller OwnerReference pointing to worker.
func checkClusterKey(ctx context.Context, direct ctrlclient.Client, worker *v1alpha1.Worker, scheme *runtime.Scheme) (State, *ErrForeignObject, error) {
	name := ClusterKeyName(worker)
	gvk := corev1.SchemeGroupVersion.WithKind("Secret")
	meta := &metav1.PartialObjectMetadata{}
	meta.SetGroupVersionKind(gvk)
	meta.SetNamespace(worker.GetNamespace())
	meta.SetName(name)

	value, err := json.Marshal(name)
	if err != nil {
		return Missing, nil, fmt.Errorf("encoding cluster key test value: %w", err)
	}
	body, err := json.Marshal([]jsonPatchOperation{{Op: "test", Path: "/metadata/name", Value: value}})
	if err != nil {
		return Missing, nil, fmt.Errorf("encoding cluster key patch: %w", err)
	}
	err = direct.Patch(ctx, meta, ctrlclient.RawPatch(apitypes.JSONPatchType, body))
	if apierrors.IsNotFound(err) {
		return Missing, nil, nil
	}
	if err != nil {
		return Missing, nil, fmt.Errorf("checking cluster key Secret %s/%s: %w", worker.GetNamespace(), name, err)
	}
	// Restore GVK before calling foreignError so Kind is reliably "Secret".
	meta.SetGroupVersionKind(gvk)
	if !IsManaged(meta, worker) {
		return Foreign, foreignError(meta, worker, scheme), nil
	}
	if ref := metav1.GetControllerOf(meta); ref == nil || ref.UID != worker.GetUID() {
		return Foreign, &ErrForeignObject{
			Kind:      "Secret",
			Namespace: meta.GetNamespace(),
			Name:      meta.GetName(),
			Why:       "it has no controller owner reference to this Worker",
		}, nil
	}
	return Managed, nil, nil
}

// keyWasCreated reports whether the Worker already had a cluster key created
// for it (either recorded in ClusterKeyReady or evidenced by a Managed
// Deployment). Absent, Unknown, and False reasons other than ClusterKeyMissing
// (such as ForeignObject) are treated as not created unless deploymentExists
// is true; if a key does exist, Create returns AlreadyExists and the next
// reconcile re-runs checkClusterKey.
func keyWasCreated(worker *v1alpha1.Worker, deploymentExists bool) bool {
	if deploymentExists {
		return true
	}
	cond := FindCondition(worker.Status.Conditions, CondClusterKeyReady)
	if cond == nil {
		return false
	}
	return cond.Status == True || cond.Reason == ReasonClusterKeyMissing
}

// clusterKeyPresent returns the ClusterKeyReady=True condition.
func clusterKeyPresent(worker *v1alpha1.Worker) v1alpha1.Condition {
	return NewCondition(CondClusterKeyReady, True, "", fmt.Sprintf(
		"Secret %s/%s exists", worker.GetNamespace(), ClusterKeyName(worker)))
}

// clusterKeyMissing returns the ClusterKeyReady=False/ClusterKeyMissing
// condition with a fixed message naming the Secret and stating that workerd
// cluster keys are never auto-regenerated.
func clusterKeyMissing(worker *v1alpha1.Worker, detail string) v1alpha1.Condition {
	msg := fmt.Sprintf("Secret %s/%s is missing", worker.GetNamespace(), ClusterKeyName(worker))
	if detail != "" {
		msg = fmt.Sprintf("Secret %s/%s is missing or replaced: %s", worker.GetNamespace(), ClusterKeyName(worker), detail)
	}
	msg += "; workerd cluster keys are never auto-regenerated, restore the original Secret or recreate the Worker"
	return NewCondition(CondClusterKeyReady, False, ReasonClusterKeyMissing, msg)
}

// deriveReady derives Ready using the single priority order across all
// Worker reconcile paths: StoreReady -> ClusterKeyReady -> InputsReady ->
// FleetAvailable -> Unknown/Reconciling. Early returns pass inputs=nil so an
// active higher-priority or fleetFail condition is never masked by a preserved
// stale InputsReady condition.
func deriveReady(storeReady, clusterKey v1alpha1.Condition, inputs, fleet *v1alpha1.Condition) v1alpha1.Condition {
	return deriveReadyWithRoute(storeReady, clusterKey, inputs, fleet, nil)
}

// deriveReadyWithRoute extends deriveReady with optional RouteReady evaluation
// after FleetAvailable (fleet health dominates route state; RouteReady is nil
// when spec.route is unset, preserving v0.4.0 behavior identically).
func deriveReadyWithRoute(storeReady, clusterKey v1alpha1.Condition, inputs, fleet, route *v1alpha1.Condition) v1alpha1.Condition {
	if storeReady.Status != True {
		return NewCondition(CondReady, storeReady.Status, storeReady.Reason, storeReady.Message)
	}
	if clusterKey.Status != True {
		return NewCondition(CondReady, clusterKey.Status, clusterKey.Reason, clusterKey.Message)
	}
	if inputs != nil && inputs.Status != True {
		return NewCondition(CondReady, inputs.Status, inputs.Reason, inputs.Message)
	}
	if fleet != nil && fleet.Status != True {
		return NewCondition(CondReady, fleet.Status, fleet.Reason, fleet.Message)
	}
	if route != nil && route.Status != True {
		return NewCondition(CondReady, route.Status, route.Reason, route.Message)
	}
	if fleet != nil {
		return NewCondition(CondReady, fleet.Status, fleet.Reason, fleet.Message)
	}
	return NewCondition(CondReady, Unknown, ReasonReconciling, fleetPendingMessage)
}

// ensureClusterKey ensures <name>-cluster-key exists for a bound Worker whose
// store is ready, creating it exactly once if absent and never regenerating
// it once created. It returns the ClusterKeyReady condition to record, or
// ErrConflict on AlreadyExists so the next reconcile re-classifies the Secret.
func (r *WorkerReconciler) ensureClusterKey(ctx context.Context, worker *v1alpha1.Worker, deploymentExists bool) (v1alpha1.Condition, error) {
	state, foreignErr, err := checkClusterKey(ctx, r.direct, worker, r.client.Scheme())
	if err != nil {
		return v1alpha1.Condition{}, err
	}
	switch state {
	case Managed:
		return clusterKeyPresent(worker), nil
	case Foreign:
		if keyWasCreated(worker, deploymentExists) {
			return clusterKeyMissing(worker, foreignErr.Why), nil
		}
		return NewCondition(CondClusterKeyReady, False, ReasonForeignObject, foreignErr.Error()), nil
	case Missing:
		if keyWasCreated(worker, deploymentExists) {
			return clusterKeyMissing(worker, ""), nil
		}
		hexKey, err := newClusterKey()
		if err != nil {
			return v1alpha1.Condition{}, err
		}
		secret, err := NewClusterKeySecret(worker, hexKey, r.client.Scheme())
		if err != nil {
			return v1alpha1.Condition{}, err
		}
		if err := r.direct.Create(ctx, secret); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return v1alpha1.Condition{}, ErrConflict
			}
			return v1alpha1.Condition{}, fmt.Errorf("creating cluster key Secret %s/%s: %w", secret.GetNamespace(), secret.GetName(), err)
		}
		return clusterKeyPresent(worker), nil
	default:
		return v1alpha1.Condition{}, fmt.Errorf("unexpected cluster key state %v", state)
	}
}
