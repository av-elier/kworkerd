package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// State tells what an object found under a managed name is.
type State int

const (
	// Missing: no object of that name exists.
	Missing State = iota
	// Managed: the object is managed by this owner.
	Managed
	// Foreign: the object exists and is not managed by this owner.
	Foreign
)

func (s State) String() string {
	switch s {
	case Missing:
		return "missing"
	case Managed:
		return "managed"
	}
	return "foreign"
}

// ErrForeignObject says that an object found under a managed name is not
// managed by this owner. Nothing is written to it.
type ErrForeignObject struct {
	Kind      string
	Namespace string
	Name      string
	Why       string
}

func (e *ErrForeignObject) Error() string {
	return fmt.Sprintf("%s %s in %s is not managed by this owner: %s", e.Kind, e.Name, e.Namespace, e.Why)
}

// ForeignCondition returns the Ready=False condition of a foreign object.
func ForeignCondition(err *ErrForeignObject) v1alpha1.Condition {
	return NewCondition(CondReady, False, ReasonForeignObject, err.Error())
}

// SetManagedLabels sets the three labels of a managed object. Other
// labels already present are kept.
func SetManagedLabels(object, owner ctrlclient.Object, component string) {
	labels := object.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[ManagedByLabel] = ManagedByValue
	labels[NameLabel] = owner.GetName()
	labels[ComponentLabel] = component
	object.SetLabels(labels)
}

// IsManaged reports whether an object is managed by owner: it carries the
// managed-by label, its name label names the owner, and it has either no
// controller owner reference or one whose UID is the owner's. Any other
// object is foreign, including one owned by a controller that no longer
// exists, until the garbage collector removes it.
func IsManaged(object, owner ctrlclient.Object) bool {
	labels := object.GetLabels()
	if labels[ManagedByLabel] != ManagedByValue || labels[NameLabel] != owner.GetName() {
		return false
	}
	if ref := metav1.GetControllerOf(object); ref != nil && ref.UID != owner.GetUID() {
		return false
	}
	return true
}

// freshObject returns a new empty object of the kind of probe. A Get into
// an object that already holds values keeps them where the server sends
// none: a Get of an unlabelled Secret into a labelled copy leaves the
// labels, and the object would pass for managed.
func freshObject(probe ctrlclient.Object, scheme *runtime.Scheme) (ctrlclient.Object, error) {
	if _, ok := probe.(*unstructured.Unstructured); ok {
		gvk := probe.GetObjectKind().GroupVersionKind()
		if gvk.Kind == "" {
			return nil, errors.New("unstructured probe has empty GroupVersionKind")
		}
		out := &unstructured.Unstructured{}
		out.SetGroupVersionKind(gvk)
		return out, nil
	}
	gvk, err := apiutil.GVKForObject(probe, scheme)
	if err != nil {
		return nil, err
	}
	object, err := scheme.New(gvk)
	if err != nil {
		return nil, err
	}
	return object.(ctrlclient.Object), nil
}

// projectionSnapshot holds metadata read via PartialObjectMetadata so Secret
// values are never decoded into controller memory.
type projectionSnapshot struct {
	kind        string
	ns          string
	name        string
	state       State
	uid         apitypes.UID
	rv          string
	controlled  bool
	labels      map[string]string
	annotations map[string]string
}

// classifyMeta probes ns/name of the given core/v1 kind ("Secret" or
// "ConfigMap") using metav1.PartialObjectMetadata with an explicit full GVK so
// Secret .data is never decoded into Go memory.
func classifyMeta(ctx context.Context, reader ctrlclient.Reader, owner ctrlclient.Object, kind, ns, name string) (projectionSnapshot, error) {
	meta := &metav1.PartialObjectMetadata{}
	meta.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(kind))
	err := reader.Get(ctx, apitypes.NamespacedName{Namespace: ns, Name: name}, meta)
	if apierrors.IsNotFound(err) {
		return projectionSnapshot{kind: kind, ns: ns, name: name, state: Missing}, nil
	}
	if err != nil {
		return projectionSnapshot{}, fmt.Errorf("reading %s %s/%s metadata: %w", kind, ns, name, err)
	}
	snap := projectionSnapshot{
		kind:        kind,
		ns:          ns,
		name:        name,
		uid:         meta.GetUID(),
		rv:          meta.GetResourceVersion(),
		controlled:  metav1.IsControlledBy(meta, owner),
		labels:      copyStringMap(meta.GetLabels()),
		annotations: copyStringMap(meta.GetAnnotations()),
	}
	if IsManaged(meta, owner) {
		snap.state = Managed
	} else {
		snap.state = Foreign
	}
	return snap, nil
}

func copyStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mergeStringMaps(existing, desired map[string]string) map[string]string {
	out := make(map[string]string, len(existing)+len(desired))
	for k, v := range existing {
		out[k] = v
	}
	for k, v := range desired {
		out[k] = v
	}
	return out
}

func foreignProjectionCondition(snap projectionSnapshot) *v1alpha1.Condition {
	return conditionPointer(NewCondition(CondReady, False, ReasonForeignObject, fmt.Sprintf(
		"the %s %s/%s, under the name of a projection, is not managed by this Worker and cannot be replaced: remove or rename it",
		snap.kind, snap.ns, snap.name)))
}

// Classify reads the object of the name and namespace of probe and tells
// whether it is missing, managed by owner, or foreign. An error is
// returned for an API error other than NotFound, and for an object whose
// kind the scheme does not know.
func Classify(ctx context.Context, reader ctrlclient.Reader, scheme *runtime.Scheme, owner, probe ctrlclient.Object) (State, *ErrForeignObject, error) {
	state, _, foreignErr, err := classifyLive(ctx, reader, scheme, owner, probe)
	return state, foreignErr, err
}

// classifyLive is like Classify and also returns the live object when found,
// so callers such as deleteManaged can attach UID/resourceVersion preconditions.
func classifyLive(ctx context.Context, reader ctrlclient.Reader, scheme *runtime.Scheme, owner, probe ctrlclient.Object) (State, ctrlclient.Object, *ErrForeignObject, error) {
	existing, err := freshObject(probe, scheme)
	if err != nil {
		return Missing, nil, nil, err
	}
	err = reader.Get(ctx, ctrlclient.ObjectKeyFromObject(probe), existing)
	if apierrors.IsNotFound(err) {
		return Missing, nil, nil, nil
	}
	if err != nil {
		return Missing, nil, nil, fmt.Errorf("reading %s %s: %w", probe.GetNamespace(), probe.GetName(), err)
	}
	if IsManaged(existing, owner) {
		return Managed, existing, nil, nil
	}
	return Foreign, existing, foreignError(existing, owner, scheme), nil
}

func foreignError(existing, owner ctrlclient.Object, scheme *runtime.Scheme) *ErrForeignObject {
	kind := ""
	if gvk, err := apiutil.GVKForObject(existing, scheme); err == nil {
		kind = gvk.Kind
	} else {
		kind = existing.GetObjectKind().GroupVersionKind().Kind
	}
	return &ErrForeignObject{Kind: kind, Namespace: existing.GetNamespace(), Name: existing.GetName(), Why: whyForeign(existing, owner)}
}

func whyForeign(object, owner ctrlclient.Object) string {
	labels := object.GetLabels()
	switch {
	case labels[ManagedByLabel] != ManagedByValue:
		return "it is not labelled " + ManagedByLabel + "=" + ManagedByValue
	case labels[NameLabel] == "":
		return "it has no label " + NameLabel
	case labels[NameLabel] != owner.GetName():
		return "its label " + NameLabel + " names " + labels[NameLabel]
	default:
		return "it is owned by another controller"
	}
}

// FieldManager is the field manager under which the controller applies
// its children. The API server attributes the fields of an apply to it,
// so that a field set by somebody else is never taken over silently.
const FieldManager = "kworkerd"

// ApplyChild creates, adopts, or updates the child desired for owner
// under component, and reports whether the API server changed the
// object. desired is read, never changed. copyOwned copies the fields the
// controller owns from desired onto the stored object (for example the
// spec of a Deployment); everything else the API server holds is kept:
// defaults, status, finalizers, other owner references, and the labels
// and annotations the controller did not set. Missing: the object is
// created with the labels and the owner reference. Foreign: an
// ErrForeignObject, and no write. Managed: the next state is compared
// with the stored one and, on a difference, applied on the server under
// FieldManager, which merges the fields of the manager and reports
// changed when the resource version moved. A server-side apply that
// changes nothing is one request and no write: the resource version stays
// and no watch event follows, so a steady child does not loop. The apply
// body is the typed object as JSON, so a zero value that the encoder omits
// (a 0 replica count, an empty string) cannot be set by this call. A
// conflict is returned as it came: a caller maps it to a wait with Outcome.
func ApplyChild(ctx context.Context, c ctrlclient.Client, scheme *runtime.Scheme, owner ctrlclient.Object, component string, desired ctrlclient.Object, copyOwned func(existing, desired ctrlclient.Object)) (bool, error) {
	key := ctrlclient.ObjectKeyFromObject(desired)
	existing, err := freshObject(desired, scheme)
	if err != nil {
		return false, err
	}
	err = c.Get(ctx, key, existing)
	if apierrors.IsNotFound(err) {
		toCreate := desired.DeepCopyObject().(ctrlclient.Object)
		if err := own(toCreate, owner, component, scheme); err != nil {
			return false, err
		}
		if createErr := c.Create(ctx, toCreate); createErr != nil {
			if !apierrors.IsAlreadyExists(createErr) {
				return false, fmt.Errorf("creating %s %s: %w", toCreate.GetNamespace(), toCreate.GetName(), createErr)
			}
			// Another writer created the object between the read and
			// the create. It is read once more and classified here, so
			// that the caller reports a foreign object in this
			// reconcile rather than after an empty one.
			existing, err = freshObject(desired, scheme)
			if err != nil {
				return false, err
			}
			err = c.Get(ctx, key, existing)
			if apierrors.IsNotFound(err) {
				return false, fmt.Errorf("%s %s appears and disappears: %w", desired.GetNamespace(), desired.GetName(), err)
			}
		} else {
			return true, nil
		}
	}
	if err != nil {
		return false, fmt.Errorf("reading %s %s: %w", desired.GetNamespace(), desired.GetName(), err)
	}
	if !IsManaged(existing, owner) {
		return false, foreignError(existing, owner, scheme)
	}
	next := existing.DeepCopyObject().(ctrlclient.Object)
	copyOwned(next, desired)
	if err := own(next, owner, component, scheme); err != nil {
		return false, err
	}
	if equality.Semantic.DeepEqual(existing, next) {
		return false, nil
	}
	storedVersion := existing.GetResourceVersion()
	next.SetResourceVersion("")
	applied := next.DeepCopyObject().(ctrlclient.Object)
	// An apply configuration must name its kind; a typed object read from
	// the API server has an empty TypeMeta.
	if gvk, err := apiutil.GVKForObject(applied, scheme); err == nil {
		applied.GetObjectKind().SetGroupVersionKind(gvk)
	}
	applied.SetManagedFields(nil)
	body, err := json.Marshal(applied)
	if err != nil {
		return false, fmt.Errorf("encoding %s %s: %w", next.GetNamespace(), next.GetName(), err)
	}
	patch := ctrlclient.RawPatch(apitypes.ApplyPatchType, body)
	if err := c.Patch(ctx, applied, patch, ctrlclient.FieldOwner(FieldManager), ctrlclient.ForceOwnership); err != nil {
		return false, fmt.Errorf("applying %s %s: %w", next.GetNamespace(), next.GetName(), err)
	}
	return applied.GetResourceVersion() != storedVersion, nil
}

// own sets the labels and the controller owner reference of a child.
func own(object, owner ctrlclient.Object, component string, scheme *runtime.Scheme) error {
	SetManagedLabels(object, owner, component)
	if ref := metav1.GetControllerOf(object); ref != nil && ref.UID == owner.GetUID() {
		return nil
	}
	return controllerutil.SetControllerReference(owner, object, scheme)
}

// apiStatusCauses returns the structured causes of an API Status error, and
// nil for any other error or an answer without details.
func apiStatusCauses(err error) []metav1.StatusCause {
	var apiStatus apierrors.APIStatus
	if !errors.As(err, &apiStatus) {
		return nil
	}
	if details := apiStatus.Status().Details; details != nil {
		return details.Causes
	}
	return nil
}

// isBinaryDataInvalid reports whether an Invalid answer names binaryData,
// preferring the structured causes over the message text.
func isBinaryDataInvalid(err error) bool {
	for _, cause := range apiStatusCauses(err) {
		low := strings.ToLower(cause.Field)
		if low == "binarydata" || strings.HasPrefix(low, "binarydata.") || strings.HasPrefix(low, "binarydata[") ||
			strings.Contains(cause.Message, "binaryData") {
			return true
		}
	}
	return strings.Contains(err.Error(), "binaryData")
}

// IsImmutableFieldError reports whether the API server refused an update
// of a field that cannot change: the selector of a Deployment, the type
// or the immutable flag of a Secret, clusterIP. The caller reports it as
// a condition and does not retry on its own.
func IsImmutableFieldError(err error) bool {
	// The API server answers an Invalid for the type of a Secret and
	// for the data of an immutable one, whose field is called Forbidden
	// in the answer.
	if !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) {
		return false
	}
	// Prefer the structured causes: the top-level message may not repeat
	// them. The substring check on err.Error() remains the fallback for
	// answers that carry no causes.
	for _, cause := range apiStatusCauses(err) {
		message := strings.ToLower(cause.Message)
		if strings.Contains(message, "immutable") || strings.Contains(message, "may not change") ||
			strings.Contains(message, "may not be updated") {
			return true
		}
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "immutable") || strings.Contains(message, "may not change") || strings.Contains(message, "may not be updated")
}
