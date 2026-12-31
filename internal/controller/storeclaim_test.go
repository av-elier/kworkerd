package controller

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// TestClaimInUseUIDChanged pins how ClaimInUse maps a claim refused because
// the store was deleted and created again under the same name: the re-read
// shows another UID, and the refusal is a wait (ErrConflict) that names the
// UID change, never a claim of the recreated store.
func TestClaimInUseUIDChanged(t *testing.T) {
	kind := schema.GroupKind{Group: "kworkerd.io", Kind: "ClusterStore"}
	invalid := apierrors.NewInvalid(kind, "prod", field.ErrorList{})
	live := namedStore("prod", nil)
	// The store as a client of the API server read it.
	read := live.DeepCopy()
	if err := indexedBuilder(t, live).Build().Get(t.Context(), ctrlclient.ObjectKeyFromObject(live), read); err != nil {
		t.Fatal(err)
	}
	// The store was deleted and created again under the same name: the
	// re-read holds another UID.
	recreated := live.DeepCopy()
	recreated.UID = "uid-recreated"
	recreated.ResourceVersion = "2"
	direct := indexedBuilder(t, live).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, ctrlclient.WithWatch, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.PatchOption) error {
			return invalid
		},
		Get: func(_ context.Context, _ ctrlclient.WithWatch, _ ctrlclient.ObjectKey, obj ctrlclient.Object, _ ...ctrlclient.GetOption) error {
			*(obj.(*v1alpha1.ClusterStore)) = *recreated
			return nil
		},
	}).Build()
	claimed, reason, err := ClaimInUse(t.Context(), direct, read)
	if claimed != nil || reason != "" {
		t.Fatalf("the claim of a recreated store returned %+v, %q, want nil, \"\"", claimed, reason)
	}
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("the claim of a recreated store returned %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "UID changed") {
		t.Errorf("the error %q does not name the UID change", err.Error())
	}
	// The recreated store never holds the finalizer.
	if HasFinalizer(recreated, InUseFinalizer) {
		t.Error("the recreated store holds the finalizer")
	}
}

// TestClaimInUseSendsTheUIDPrecondition pins that ClaimInUse puts the UID of
// the store it read into the patch it sends: the claim of a store whose UID
// moved since the read is refused by the API server, not by the client.
func TestClaimInUseSendsTheUIDPrecondition(t *testing.T) {
	live := namedStore("prod", nil)
	read := live.DeepCopy()
	if err := indexedBuilder(t, live).Build().Get(t.Context(), ctrlclient.ObjectKeyFromObject(live), read); err != nil {
		t.Fatal(err)
	}
	var sent []byte
	direct := indexedBuilder(t, live).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(_ context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
			if patch.Type() == apitypes.JSONPatchType {
				data, err := patch.Data(obj)
				if err != nil {
					return err
				}
				sent = data
			}
			return c.Patch(context.Background(), obj, patch, opts...)
		},
	}).Build()
	claimed, reason, err := ClaimInUse(t.Context(), direct, read)
	if err != nil || reason != "" {
		t.Fatalf("the claim of a live store returned %q, %v", reason, err)
	}
	if claimed == nil || !HasFinalizer(claimed, InUseFinalizer) {
		t.Fatalf("the claim of a live store returned %+v, want the finalizer", claimed)
	}
	var ops []jsonPatchOperation
	if err := json.Unmarshal(sent, &ops); err != nil {
		t.Fatalf("the sent patch does not decode: %v", err)
	}
	if len(ops) == 0 || ops[0].Op != "test" || ops[0].Path != "/metadata/uid" || string(ops[0].Value) != `"uid-prod"` {
		t.Errorf("the sent patch does not test the UID of the store that was read first: %s", sent)
	}
}
