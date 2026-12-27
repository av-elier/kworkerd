package controller

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// ErrConflict is returned when a write met a conflict: another writer,
// usually the controller itself on the other resource of the same object,
// has moved the object on. Outcome maps it to a wait.
var ErrConflict = fmt.Errorf("the object changed during the reconcile")

// HasFinalizer reports whether an object holds a finalizer.
func HasFinalizer(object ctrlclient.Object, finalizer string) bool {
	for _, existing := range object.GetFinalizers() {
		if existing == finalizer {
			return true
		}
	}
	return false
}

// PatchFinalizers adds and removes finalizers. It reads the object fresh,
// builds the next state on a copy, adds before it removes, and patches
// with an optimistic lock only when something changes; the object passed
// in then holds the written finalizers and resource version. A conflict
// is returned as ErrConflict.
func PatchFinalizers(ctx context.Context, c ctrlclient.Client, scheme *runtime.Scheme, object ctrlclient.Object, add, remove []string) (bool, error) {
	current, err := freshObject(object, scheme)
	if err != nil {
		return false, err
	}
	key := ctrlclient.ObjectKeyFromObject(object)
	if err := c.Get(ctx, key, current); err != nil {
		return false, fmt.Errorf("reading %s %s for its finalizers: %w", object.GetNamespace(), object.GetName(), err)
	}
	next := current.DeepCopyObject().(ctrlclient.Object)
	changed := false
	for _, finalizer := range add {
		changed = controllerutil.AddFinalizer(next, finalizer) || changed
	}
	for _, finalizer := range remove {
		changed = controllerutil.RemoveFinalizer(next, finalizer) || changed
	}
	if !changed {
		return false, nil
	}
	patch := ctrlclient.MergeFromWithOptions(current, ctrlclient.MergeFromWithOptimisticLock{})
	if err := c.Patch(ctx, next, patch); err != nil {
		if apierrors.IsConflict(err) {
			return false, fmt.Errorf("%w: %s %s: %v", ErrConflict, object.GetNamespace(), object.GetName(), err)
		}
		return false, fmt.Errorf("patching the finalizers of %s %s: %w", object.GetNamespace(), object.GetName(), err)
	}
	object.SetFinalizers(next.GetFinalizers())
	object.SetResourceVersion(next.GetResourceVersion())
	return true, nil
}

// IsFinalizerForbidden reports whether the API server refused a new
// finalizer because the object is being deleted.
func IsFinalizerForbidden(err error) bool {
	return apierrors.IsInvalid(err) && strings.Contains(err.Error(), "no new finalizers can be added")
}
