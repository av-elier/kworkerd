package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// deploymentSpec copies the spec the controller owns from the desired
// Deployment onto the next state.
func deploymentSpec(existing, desired ctrlclient.Object) {
	existing.(*appsv1.Deployment).Spec = desired.(*appsv1.Deployment).Spec
}

func owner() *v1alpha1.Worker {
	w := &v1alpha1.Worker{}
	w.Name = "wk"
	w.Namespace = "default"
	w.UID = "owner-uid"
	return w
}

func deployment(name string, replicas int32) *appsv1.Deployment {
	d := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &replicas}}
	d.Name = name
	d.Namespace = "default"
	return d
}

func TestClassify(t *testing.T) {
	own := owner()
	scheme := testScheme(t)
	cases := []struct {
		name  string
		have  ctrlclient.Object
		state State
		why   string
	}{
		{"missing", nil, Missing, ""},
		{"managed", managedDeployment("wk-cluster", own), Managed, ""},
		{"unlabelled", deployment("wk-cluster", 1), Foreign, "it is not labelled"},
		{"labelled for another owner", managedDeploymentFor("other", "wk-cluster"), Foreign, "names other"},
		{"owned by another controller", ownedByAnother(managedDeployment("wk-cluster", own)), Foreign, "another controller"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			builder := fake.NewClientBuilder().WithScheme(scheme)
			if tc.have != nil {
				builder = builder.WithObjects(tc.have)
			}
			state, foreign, err := Classify(t.Context(), builder.Build(), scheme, own, deployment("wk-cluster", 1))
			if err != nil {
				t.Fatal(err)
			}
			if state != tc.state {
				t.Fatalf("state is %s, want %s", state, tc.state)
			}
			if tc.state == Foreign && (foreign.Kind != "Deployment" || foreign.Name != "wk-cluster" || !contains(foreign.Why, tc.why)) {
				t.Errorf("foreign is %+v", foreign)
			}
		})
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func managedDeployment(name string, own ctrlclient.Object) *appsv1.Deployment {
	d := deployment(name, 1)
	SetManagedLabels(d, own, ComponentDeployment)
	return d
}

func managedDeploymentFor(otherOwner, name string) *appsv1.Deployment {
	d := deployment(name, 1)
	d.Labels = map[string]string{ManagedByLabel: ManagedByValue, NameLabel: otherOwner}
	return d
}

func ownedByAnother(d *appsv1.Deployment) *appsv1.Deployment {
	d.OwnerReferences = []metav1.OwnerReference{{Controller: boolPtr(true), UID: "someone-else"}}
	return d
}

func boolPtr(b bool) *bool { return &b }

// TestApplyChildNeverWritesAForeignObject runs ApplyChild on a foreign
// object from both paths, create and update, and requires that the
// object is the same before and after.
func TestApplyChildNeverWritesAForeignObject(t *testing.T) {
	own := owner()
	scheme := testScheme(t)
	for name, existing := range map[string]*appsv1.Deployment{
		"unlabelled":                  deployment("wk-cluster", 1),
		"labelled for another owner":  managedDeploymentFor("other", "wk-cluster"),
		"owned by another controller": ownedByAnother(managedDeployment("wk-cluster", own)),
	} {
		t.Run(name, func(t *testing.T) {
			inner := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
			c := &refusingClient{Client: inner, t: t}
			before := existing.DeepCopy()
			for i := 0; i < 2; i++ {
				_, err := ApplyChild(t.Context(), c, scheme, own, ComponentDeployment, deployment("wk-cluster", 2), deploymentSpec)
				var foreign *ErrForeignObject
				if !errors.As(err, &foreign) {
					t.Fatalf("pass %d: ApplyChild returned %v, want ErrForeignObject", i, err)
				}
				if foreign.Kind != "Deployment" || foreign.Namespace != "default" || foreign.Name != "wk-cluster" {
					t.Errorf("the error names %+v", foreign)
				}
			}
			after := &appsv1.Deployment{}
			if err := c.Get(t.Context(), types.NamespacedName{Namespace: "default", Name: "wk-cluster"}, after); err != nil {
				t.Fatal(err)
			}
			if !equality.Semantic.DeepEqual(before, after) {
				t.Errorf("the foreign object changed: %v became %v", before, after)
			}
			// The AlreadyExists path: a create that meets an object created
			// meanwhile is read again and classified, and still not written.
			racing := &racingReader{Client: inner, missed: map[string]bool{}}
			_, raceErr := ApplyChild(t.Context(), racing, scheme, own, ComponentDeployment, deployment("wk-cluster", 2), deploymentSpec)
			var foreign *ErrForeignObject
			if !errors.As(raceErr, &foreign) {
				t.Errorf("through the AlreadyExists path ApplyChild returned %v, want ErrForeignObject", raceErr)
			}
		})
	}
}

// refusingClient fails the test on any write, so a test can prove that
// none happened.
type refusingClient struct {
	ctrlclient.Client
	t *testing.T
}

func (r *refusingClient) refuse(verb string) error {
	r.t.Helper()
	r.t.Errorf("%s was called on a foreign object", verb)
	return errors.New("a write on a foreign object")
}

func (r *refusingClient) Create(context.Context, ctrlclient.Object, ...ctrlclient.CreateOption) error {
	return r.refuse("Create")
}

func (r *refusingClient) Update(context.Context, ctrlclient.Object, ...ctrlclient.UpdateOption) error {
	return r.refuse("Update")
}

func (r *refusingClient) Patch(context.Context, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.PatchOption) error {
	return r.refuse("Patch")
}

func (r *refusingClient) Delete(context.Context, ctrlclient.Object, ...ctrlclient.DeleteOption) error {
	return r.refuse("Delete")
}

func (r *refusingClient) DeleteAllOf(context.Context, ctrlclient.Object, ...ctrlclient.DeleteAllOfOption) error {
	return r.refuse("DeleteAllOf")
}

func (r *refusingClient) Status() ctrlclient.SubResourceWriter {
	return &refusingStatus{refusing: r}
}

type refusingStatus struct{ refusing *refusingClient }

func (s *refusingStatus) Create(context.Context, ctrlclient.Object, ctrlclient.Object, ...ctrlclient.SubResourceCreateOption) error {
	return s.refusing.refuse("Status().Create")
}
func (s *refusingStatus) Update(context.Context, ctrlclient.Object, ...ctrlclient.SubResourceUpdateOption) error {
	return s.refusing.refuse("Status().Update")
}
func (s *refusingStatus) Patch(context.Context, ctrlclient.Object, ctrlclient.Patch, ...ctrlclient.SubResourcePatchOption) error {
	return s.refusing.refuse("Status().Patch")
}

func (s *refusingStatus) Apply(context.Context, runtime.ApplyConfiguration, ...ctrlclient.SubResourceApplyOption) error {
	return s.refusing.refuse("Status().Apply")
}

// racingReader answers NotFound to the first Get of a name, as when the
// object appears between the read and the create, and then reads on.
type racingReader struct {
	ctrlclient.Client
	missed map[string]bool
}

func (r *racingReader) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	if !r.missed[key.String()] {
		r.missed[key.String()] = true
		return apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "deployments"}, key.Name)
	}
	return r.Client.Get(ctx, key, obj, opts...)
}

func TestApplyChildCreatesAdoptsAndUpdates(t *testing.T) {
	own := owner()
	scheme := testScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	ctx := t.Context()

	// Create: the labels and the owner reference are set.
	changed, err := ApplyChild(ctx, c, scheme, own, ComponentDeployment, deployment("wk-cluster", 2), deploymentSpec)
	if err != nil || !changed {
		t.Fatalf("create: changed %v, err %v", changed, err)
	}
	stored := &appsv1.Deployment{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "wk-cluster"}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Labels[ManagedByLabel] != ManagedByValue || stored.Labels[NameLabel] != "wk" || stored.Labels[ComponentLabel] != ComponentDeployment {
		t.Errorf("labels are %v", stored.Labels)
	}
	if ref := metav1.GetControllerOf(stored); ref == nil || ref.UID != own.UID || ref.Kind != "Worker" {
		t.Errorf("owner reference is %+v", ref)
	}

	// No change: nothing is written.
	changed, err = ApplyChild(ctx, c, scheme, own, ComponentDeployment, deployment("wk-cluster", 2), deploymentSpec)
	if err != nil || changed {
		t.Fatalf("no change: changed %v, err %v", changed, err)
	}

	// An update replaces the spec and keeps a label the controller does not own.
	stored.Labels["team"] = "platform"
	storedCopy := stored.DeepCopy()
	if err := c.Update(ctx, storedCopy); err != nil {
		t.Fatal(err)
	}
	changed, err = ApplyChild(ctx, c, scheme, own, ComponentDeployment, deployment("wk-cluster", 3), deploymentSpec)
	if err != nil || !changed {
		t.Fatalf("update: changed %v, err %v", changed, err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "wk-cluster"}, stored); err != nil {
		t.Fatal(err)
	}
	if *stored.Spec.Replicas != 3 || stored.Labels["team"] != "platform" {
		t.Errorf("after the update: replicas %d, labels %v", *stored.Spec.Replicas, stored.Labels)
	}
}

func TestIsImmutableFieldError(t *testing.T) {
	immutable := apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "d", fieldCauses("spec.selector", "field is immutable"))
	if !IsImmutableFieldError(immutable) {
		t.Errorf("an immutable-field error is not recognized: %v", immutable)
	}
	other := apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "d", fieldCauses("spec.replicas", "must be positive"))
	if IsImmutableFieldError(other) {
		t.Errorf("another invalid error is taken for an immutable field: %v", other)
	}
	if IsImmutableFieldError(errors.New("field is immutable")) {
		t.Error("a plain error is taken for an immutable field")
	}
}

// syntheticStatusError builds a synthetic API Status error whose top-level
// message never repeats its structured causes.
func syntheticStatusError(reason metav1.StatusReason, code int32, message string, causes ...metav1.StatusCause) error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		Status:  metav1.StatusFailure,
		Code:    code,
		Reason:  reason,
		Message: message,
		Details: &metav1.StatusDetails{Kind: "secrets", Name: "s", Causes: causes},
	}}
}

func TestIsImmutableFieldErrorStructuredCauses(t *testing.T) {
	// Only the structured Details.Causes carry the immutability signal; the
	// top-level message does not repeat it.
	invalid := syntheticStatusError(metav1.StatusReasonInvalid, 422, `Secret "s" is invalid`, metav1.StatusCause{
		Type:    metav1.CauseTypeFieldValueInvalid,
		Field:   "type",
		Message: "field is immutable",
	})
	if !IsImmutableFieldError(invalid) {
		t.Errorf("an Invalid whose cause calls the field immutable is not recognized: %v", invalid)
	}
	forbidden := syntheticStatusError(metav1.StatusReasonForbidden, 403, `Secret "s" is forbidden`, metav1.StatusCause{
		Type:    metav1.CauseTypeForbidden,
		Message: "the data may not be updated when immutable is set",
	})
	if !IsImmutableFieldError(forbidden) {
		t.Errorf("a Forbidden whose cause signals immutability is not recognized: %v", forbidden)
	}
	other := syntheticStatusError(metav1.StatusReasonInvalid, 422, `Secret "s" is invalid`, metav1.StatusCause{
		Type:    metav1.CauseTypeFieldValueInvalid,
		Field:   "data",
		Message: "must be base64",
	})
	if IsImmutableFieldError(other) {
		t.Errorf("an unrelated cause is taken for an immutable field: %v", other)
	}
}

// TestIsImmutableFieldErrorUppercaseFallback verifies that the message-text
// fallback path (used when structured causes are absent or carry no
// immutability signal) catches UPPERCASE "IMMUTABLE" / "MAY NOT CHANGE" via
// its strings.ToLower normalization, matching the API server's occasional
// all-caps emphasis in forbidden answers.
func TestIsImmutableFieldErrorUppercaseFallback(t *testing.T) {
	// No structured causes at all: the top-level message carries uppercase
	// "IMMUTABLE" and the fallback must still match after ToLower.
	uppercaseImmutable := syntheticStatusError(metav1.StatusReasonInvalid, 422, `Deployment "d" is invalid: spec.selector: IMMUTABLE field cannot be changed`)
	if !IsImmutableFieldError(uppercaseImmutable) {
		t.Errorf("uppercase IMMUTABLE in message fallback is not recognized: %v", uppercaseImmutable)
	}

	// Uppercase "MAY NOT CHANGE" in the message fallback.
	uppercaseMayNotChange := syntheticStatusError(metav1.StatusReasonForbidden, 403, `Secret "s" is forbidden: data MAY NOT CHANGE when immutable is set`)
	if !IsImmutableFieldError(uppercaseMayNotChange) {
		t.Errorf("uppercase MAY NOT CHANGE in message fallback is not recognized: %v", uppercaseMayNotChange)
	}

	// Structured causes present but carrying no immutability signal; the
	// uppercase top-level message must still trigger the fallback.
	mixedCauses := syntheticStatusError(metav1.StatusReasonInvalid, 422, `Secret "s" is invalid: type IMMUTABLE`, metav1.StatusCause{
		Type:    metav1.CauseTypeFieldValueInvalid,
		Field:   "data",
		Message: "must be base64",
	})
	if !IsImmutableFieldError(mixedCauses) {
		t.Errorf("uppercase IMMUTABLE in message with unrelated causes is not recognized: %v", mixedCauses)
	}

	// A non-immutable uppercase message must NOT match (guard against
	// over-matching on any uppercase text).
	unrelated := syntheticStatusError(metav1.StatusReasonInvalid, 422, `Pod "p" is invalid: spec.containers: REQUIRED field missing`)
	if IsImmutableFieldError(unrelated) {
		t.Errorf("an unrelated uppercase message is taken for an immutable field: %v", unrelated)
	}
}

func TestIsBinaryDataInvalidStructuredCauses(t *testing.T) {
	invalid := func(causes ...metav1.StatusCause) error {
		return syntheticStatusError(metav1.StatusReasonInvalid, 422, `ConfigMap "c" is invalid`, causes...)
	}
	// The message text never mentions binaryData; only the causes do.
	if !isBinaryDataInvalid(invalid(metav1.StatusCause{
		Type: metav1.CauseTypeFieldValueInvalid, Field: "binaryData", Message: "duplicate key",
	})) {
		t.Error("a cause on the binaryData field is not recognized")
	}
	if !isBinaryDataInvalid(invalid(metav1.StatusCause{
		Type: metav1.CauseTypeFieldValueInvalid, Field: "binaryData.ca.crt", Message: "duplicate key",
	})) {
		t.Error("a cause on a binaryData subfield is not recognized")
	}
	if !isBinaryDataInvalid(invalid(metav1.StatusCause{
		Type: metav1.CauseTypeFieldValueDuplicate, Field: "data", Message: "binaryData holds the same key",
	})) {
		t.Error("a cause message naming binaryData is not recognized")
	}
	if !isBinaryDataInvalid(invalid(metav1.StatusCause{
		Type: metav1.CauseTypeFieldValueDuplicate, Field: "binaryData[ca.crt]", Message: "duplicate key",
	})) {
		t.Error("a bracketed binaryData[key] cause field is not recognized")
	}
	if !isBinaryDataInvalid(invalid(metav1.StatusCause{
		Type: metav1.CauseTypeFieldValueDuplicate, Field: "BINARYDATA.ca", Message: "duplicate key",
	})) {
		t.Error("a case-insensitive binaryData.key cause field is not recognized")
	}
	if isBinaryDataInvalid(invalid(metav1.StatusCause{
		Type: metav1.CauseTypeFieldValueInvalid, Field: "data", Message: "must be UTF-8",
	})) {
		t.Error("an unrelated cause is taken for binaryData")
	}
	// Fallback: no causes, the message text names binaryData.
	plain := &apierrors.StatusError{ErrStatus: metav1.Status{
		Status:  metav1.StatusFailure,
		Code:    422,
		Reason:  metav1.StatusReasonInvalid,
		Message: `ConfigMap "c" is invalid: binaryData: duplicate key`,
		Details: &metav1.StatusDetails{Kind: "configmaps", Name: "c"},
	}}
	if !isBinaryDataInvalid(plain) {
		t.Error("the message fallback for binaryData is lost")
	}
}

func fieldCauses(name, message string) field.ErrorList {
	return field.ErrorList{field.Invalid(field.NewPath(name), "", message)}
}

func TestIsManagedRequiresAllThree(t *testing.T) {
	own := owner()
	d := managedDeployment("wk-cluster", own)
	if !IsManaged(d, own) {
		t.Error("a managed object is not managed")
	}
	d.Labels[NameLabel] = "other"
	if IsManaged(d, own) {
		t.Error("an object labelled for another owner is managed")
	}
	d = managedDeployment("wk-cluster", own)
	d.OwnerReferences = []metav1.OwnerReference{{Controller: boolPtr(true), UID: "someone-else"}}
	if IsManaged(d, own) {
		t.Error("an object owned by another controller is managed")
	}
	d.OwnerReferences = []metav1.OwnerReference{{Controller: boolPtr(true), UID: own.UID}}
	if !IsManaged(d, own) {
		t.Error("an object owned by this owner is not managed")
	}
	if IsManaged(&corev1.Pod{}, own) {
		t.Error("an unlabelled object is managed")
	}
}

func TestRateLimiterBucketBoundsTheBurst(t *testing.T) {
	limiter := NewRateLimiter()
	// The bucket holds a hundred tokens: the hundred and first fresh item
	// in one instant waits for a token instead of being admitted at once.
	var longest time.Duration
	for i := 0; i < 200; i++ {
		if got := limiter.When(reconcile.Request{NamespacedName: ctrlKey("default", fmt.Sprintf("wk-%d", i))}); got > longest {
			longest = got
		}
	}
	if longest <= 0 {
		t.Error("two hundred fresh items were admitted at once: the bucket does not bound the controller")
	}
}
