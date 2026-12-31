package controller

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// StatusOf is the part of a status that the writer needs. The two status
// types of the API satisfy it through the adapters below.
type StatusOf interface {
	ObservedGeneration() *int64
	SetObservedGeneration(generation *int64)
	Conditions() *[]v1alpha1.Condition
	Phase() *string
	SetPhase(phase *string)
}

type workerStatus struct{ worker *v1alpha1.Worker }

func (w workerStatus) ObservedGeneration() *int64        { return w.worker.Status.ObservedGeneration }
func (w workerStatus) SetObservedGeneration(g *int64)    { w.worker.Status.ObservedGeneration = g }
func (w workerStatus) Conditions() *[]v1alpha1.Condition { return &w.worker.Status.Conditions }
func (w workerStatus) Phase() *string                    { return w.worker.Status.Phase }
func (w workerStatus) SetPhase(phase *string)            { w.worker.Status.Phase = phase }

type clusterStoreStatus struct{ store *v1alpha1.ClusterStore }

func (s clusterStoreStatus) ObservedGeneration() *int64        { return s.store.Status.ObservedGeneration }
func (s clusterStoreStatus) SetObservedGeneration(g *int64)    { s.store.Status.ObservedGeneration = g }
func (s clusterStoreStatus) Conditions() *[]v1alpha1.Condition { return &s.store.Status.Conditions }
func (s clusterStoreStatus) Phase() *string                    { return s.store.Status.Phase }
func (s clusterStoreStatus) SetPhase(phase *string)            { s.store.Status.Phase = phase }

// StatusOfObject returns the status adapter of a Worker or a ClusterStore.
func StatusOfObject(object ctrlclient.Object) (StatusOf, error) {
	switch typed := object.(type) {
	case *v1alpha1.Worker:
		return workerStatus{typed}, nil
	case *v1alpha1.ClusterStore:
		return clusterStoreStatus{typed}, nil
	}
	return nil, fmt.Errorf("%T has no status adapter", object)
}

// StatusNext is what the writer hands to a controller: a copy of the
// object whose status it may fill (observedGeneration is the writer's and
// is overwritten), the conditions, and the phase, already derived from
// Ready, which a controller that owns its phase may change.
type StatusNext struct {
	Object     ctrlclient.Object
	Conditions *[]v1alpha1.Condition
	Phase      *string
}

// clock is the time the writer stamps on a condition; a test replaces it.
var clock = time.Now

// WriteStatus is the one writer of status. completed tells whether every
// write of the reconcile succeeded: when it did, status.observedGeneration
// is set to metadata.generation in the same patch. object must be the
// object as it was read from the API server. The writer builds the next
// status on a copy, runs next on the copy, turns a Ready=True behind
// metadata.generation into Unknown/GenerationStale unless the reconcile
// completed, skips the write when the copy equals the object as read, and
// patches the status otherwise, with an optimistic lock on the version it
// read. The object passed in then holds the written status and resource
// version. A conflict is returned as ErrConflict: a caller maps it to a
// wait with Outcome.
func WriteStatus(ctx context.Context, c ctrlclient.Client, object ctrlclient.Object, completed bool, next func(status StatusNext)) (bool, error) {
	status, err := StatusOfObject(object)
	if err != nil {
		return false, err
	}
	generation := object.GetGeneration()
	storedObserved := status.ObservedGeneration()
	storedConditions := *status.Conditions()

	updated := object.DeepCopyObject().(ctrlclient.Object)
	updatedStatus, err := StatusOfObject(updated)
	if err != nil {
		return false, err
	}
	conditions := NewConditions(storedConditions)
	derived := PhaseFromReady(FindCondition(conditions, CondReady))
	phase := derived
	if next != nil {
		next(StatusNext{Object: updated, Conditions: &conditions, Phase: &phase})
	}
	if observed := storedObserved; !completed && (observed == nil || *observed < generation) {
		if ready := FindCondition(conditions, CondReady); ready != nil && ready.Status == True {
			stale := NewCondition(CondReady, Unknown, ReasonGenerationStale, ready.Message)
			SetCondition(&conditions, stale, generation, clock())
			// Ready is Unknown as it was stored: a repeated pass must not
			// move the transition time, or every pass would write.
			if storedReady := FindCondition(storedConditions, CondReady); storedReady != nil && storedReady.Status == Unknown {
				for i := range conditions {
					if conditions[i].Type == CondReady {
						conditions[i].LastTransitionTime = storedReady.LastTransitionTime
					}
				}
			}
		}
	}
	// The phase follows Ready unless the controller set it: a phase the
	// controller owns (Suspended, Purging, RollingOut) differs from the one
	// derived before the controller ran.
	if phase == derived {
		phase = PhaseFromReady(FindCondition(conditions, CondReady))
	}
	*updatedStatus.Conditions() = conditions
	updatedStatus.SetPhase(&phase)
	// The observed generation is the writer's: a completed reconcile sets
	// it, any other keeps what was stored.
	if completed {
		generationValue := generation
		updatedStatus.SetObservedGeneration(&generationValue)
	} else {
		updatedStatus.SetObservedGeneration(storedObserved)
	}

	base := object.DeepCopyObject().(ctrlclient.Object)
	if equality.Semantic.DeepEqual(base, updated) {
		return false, nil
	}
	patch := ctrlclient.MergeFromWithOptions(base, ctrlclient.MergeFromWithOptimisticLock{})
	if err := c.Status().Patch(ctx, updated, patch); err != nil {
		if apierrors.IsConflict(err) {
			return false, fmt.Errorf("%w: %s/%s: %v", ErrConflict, object.GetNamespace(), object.GetName(), err)
		}
		return false, fmt.Errorf("writing the status of %s/%s: %w", object.GetNamespace(), object.GetName(), err)
	}
	// Write back conditions, phase, observedGeneration, Worker binding fields,
	// and resourceVersion so subsequent writes in the same reconcile stay aligned.
	*status.Conditions() = conditions
	status.SetPhase(&phase)
	status.SetObservedGeneration(updatedStatus.ObservedGeneration())
	if w, ok := object.(*v1alpha1.Worker); ok {
		uw := updated.(*v1alpha1.Worker)
		w.Status.StoreName = uw.Status.StoreName
		w.Status.StoreUID = uw.Status.StoreUID
		w.Status.BucketPrefix = uw.Status.BucketPrefix
		w.Status.ReconciledRevision = uw.Status.ReconciledRevision
		w.Status.URL = uw.Status.URL
		w.Status.ExpiresAt = uw.Status.ExpiresAt
	}
	object.SetResourceVersion(updated.GetResourceVersion())
	return true, nil
}

// ErrorCondition returns the Ready=False condition of a failed reconcile.
// The message is the error's, and holds nothing that varies between
// attempts other than the error itself.
func ErrorCondition(err error) v1alpha1.Condition {
	return NewCondition(CondReady, False, ReasonReconcileError, err.Error())
}
