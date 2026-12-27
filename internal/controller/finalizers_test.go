package controller

import (
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

func TestPatchFinalizers(t *testing.T) {
	worker := newWorker(1, nil, nil)
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(worker).WithStatusSubresource(&v1alpha1.Worker{}).Build()
	ctx := t.Context()
	fetched := &v1alpha1.Worker{}
	key := ctrlclient.ObjectKeyFromObject(worker)
	if err := c.Get(ctx, key, fetched); err != nil {
		t.Fatal(err)
	}

	changed, err := PatchFinalizers(ctx, c, testScheme(t), fetched, []string{PurgeFinalizer}, nil)
	if err != nil || !changed || !HasFinalizer(fetched, PurgeFinalizer) {
		t.Fatalf("add: changed %v, err %v, finalizers %v", changed, err, fetched.GetFinalizers())
	}
	changed, err = PatchFinalizers(ctx, c, testScheme(t), fetched, []string{PurgeFinalizer}, nil)
	if err != nil || changed {
		t.Fatalf("add again: changed %v, err %v", changed, err)
	}
	// The object passed in is a stale copy: the patch is built from a fresh
	// read, so a finalizer added meanwhile is kept.
	stale := fetched.DeepCopy()
	fresh := &v1alpha1.Worker{}
	if err := c.Get(ctx, key, fresh); err != nil {
		t.Fatal(err)
	}
	fresh.Finalizers = append(fresh.GetFinalizers(), "example.com/other")
	if err := c.Update(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	changed, err = PatchFinalizers(ctx, c, testScheme(t), stale, nil, []string{PurgeFinalizer})
	if err != nil || !changed {
		t.Fatalf("remove: changed %v, err %v", changed, err)
	}
	if HasFinalizer(stale, PurgeFinalizer) || !HasFinalizer(stale, "example.com/other") {
		t.Errorf("finalizers are %v, want only example.com/other", stale.GetFinalizers())
	}
	changed, err = PatchFinalizers(ctx, c, testScheme(t), stale, nil, []string{PurgeFinalizer})
	if err != nil || changed {
		t.Fatalf("remove again: changed %v, err %v", changed, err)
	}
}

func TestIsFinalizerForbidden(t *testing.T) {
	if !IsFinalizerForbidden(forbiddenFinalizerError()) {
		t.Error("the refusal of a new finalizer on an object under deletion is not recognized")
	}
	if IsFinalizerForbidden(nil) {
		t.Error("nil is taken for the refusal")
	}
}

func forbiddenFinalizerError() error {
	return apierrors.NewInvalid(
		schema.GroupKind{Group: "kworkerd.io", Kind: "Worker"}, "wk",
		field.ErrorList{field.Forbidden(field.NewPath("metadata", "finalizers"), "no new finalizers can be added if the object is being deleted")},
	)
}
