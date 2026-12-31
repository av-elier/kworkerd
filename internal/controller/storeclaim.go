package controller

import (
	"context"
	"encoding/json"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apitypes "k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// jsonPatchOperation is one operation of the claim.
type jsonPatchOperation struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value,omitempty"`
}

// claimPatch returns the JSON patch that claims a store as it was read:
// it tests that the API server still holds the version, the UID, and the
// deletion state that were read, and, when the store does not hold the
// finalizer yet, sets the finalizer list to the one that was read plus
// kworkerd.io/in-use. The UID test fails closed on a store that was
// deleted and created again under the same name: a recreated store is a
// different store, and claiming it would pin the Worker to a bucket the
// pin never named (#15). A store that already holds the finalizer is
// claimed by the tests alone, which change nothing.
func claimPatch(resourceVersion, uid string, finalizers []string, add bool) ([]byte, error) {
	rv, err := json.Marshal(resourceVersion)
	if err != nil {
		return nil, err
	}
	uidJSON, err := json.Marshal(uid)
	if err != nil {
		return nil, err
	}
	patch := []jsonPatchOperation{
		{Op: "test", Path: "/metadata/uid", Value: uidJSON},
		{Op: "test", Path: "/metadata/resourceVersion", Value: rv},
		{Op: "test", Path: "/metadata/deletionTimestamp", Value: json.RawMessage(`null`)},
	}
	if add {
		value, err := json.Marshal(append(append([]string{}, finalizers...), InUseFinalizer))
		if err != nil {
			return nil, err
		}
		patch = append(patch, jsonPatchOperation{Op: "add", Path: "/metadata/finalizers", Value: value})
	}
	return json.Marshal(patch)
}

// ClaimInUse makes a store hold the finalizer kworkerd.io/in-use and
// proves, in the same request, that the store was not being deleted
// when the claim was made. store must be the object as read through
// direct, the client without a cache, right before the call: the
// request tests the version of that read, so whatever was decided on
// that read (the admission of the namespace) still holds when the
// store is claimed. On success the returned store is the one the API
// server holds after the request, with the finalizer. The second
// result is a reason of the vocabulary when the store cannot be bound
// (StoreNotFound, StoreTerminating), and the third is an error
// otherwise: ErrConflict when another writer moved the store on, which
// is a wait, and any other refusal as it came.
func ClaimInUse(ctx context.Context, direct ctrlclient.Client, store *v1alpha1.ClusterStore) (*v1alpha1.ClusterStore, string, error) {
	add := !HasFinalizer(store, InUseFinalizer)
	body, err := claimPatch(store.GetResourceVersion(), string(store.GetUID()), store.GetFinalizers(), add)
	if err != nil {
		return nil, "", fmt.Errorf("building the claim of ClusterStore %s: %w", store.GetName(), err)
	}
	claimed := store.DeepCopy()
	patchErr := direct.Patch(ctx, claimed, ctrlclient.RawPatch(apitypes.JSONPatchType, body))
	if patchErr == nil {
		return claimed, "", nil
	}
	switch {
	case apierrors.IsNotFound(patchErr):
		return nil, ReasonStoreNotFound, nil
	case apierrors.IsConflict(patchErr):
		return nil, "", fmt.Errorf("%w: ClusterStore %s: %v", ErrConflict, store.GetName(), patchErr)
	case apierrors.IsInvalid(patchErr):
		// A test failed. The store is read once more to learn which:
		// gone, recreated under the same name, being deleted, or moved
		// on by another writer.
		current := &v1alpha1.ClusterStore{}
		readErr := direct.Get(ctx, apitypes.NamespacedName{Name: store.GetName()}, current)
		switch {
		case apierrors.IsNotFound(readErr):
			return nil, ReasonStoreNotFound, nil
		case readErr != nil:
			return nil, "", fmt.Errorf("reading ClusterStore %s after its claim was refused: %w", store.GetName(), readErr)
		case string(current.GetUID()) != string(store.GetUID()):
			// The store was deleted and created again under the same
			// name: a different store, which the claim must never pin
			// the Worker to.
			return nil, "", fmt.Errorf("%w: ClusterStore %s UID changed: %v", ErrConflict, store.GetName(), patchErr)
		case current.GetDeletionTimestamp() != nil:
			return nil, ReasonStoreTerminating, nil
		case current.GetResourceVersion() != store.GetResourceVersion():
			return nil, "", fmt.Errorf("%w: ClusterStore %s was changed by another writer: %v", ErrConflict, store.GetName(), patchErr)
		default:
			// The store is as it was tested and was refused anyway: the
			// backoff applies and the error is reported.
			return nil, "", fmt.Errorf("claiming ClusterStore %s: %w", store.GetName(), patchErr)
		}
	default:
		return nil, "", fmt.Errorf("claiming ClusterStore %s: %w", store.GetName(), patchErr)
	}
}

// listPage is the number of Workers one page of the uncached list holds.
const listPage = 500

// ListWorkers pages through every Worker of the cluster through the
// client without a cache. The pages share one resource version, so the
// list is one consistent read.
func ListWorkers(ctx context.Context, direct ctrlclient.Client) ([]v1alpha1.Worker, error) {
	var workers []v1alpha1.Worker
	options := &ctrlclient.ListOptions{Limit: listPage}
	for {
		page := &v1alpha1.WorkerList{}
		if err := direct.List(ctx, page, options); err != nil {
			return nil, fmt.Errorf("listing the Workers: %w", err)
		}
		workers = append(workers, page.Items...)
		if page.Continue == "" {
			return workers, nil
		}
		options.Continue = page.Continue
	}
}
