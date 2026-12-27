package api

import (
	"testing"

	"github.com/av-elier/kworkerd/internal/test/envtest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	dynamicclient "k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/scale"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
)

// The tests of this file pin the semantics that Block 2 builds on: how
// `status` and the main resource stay apart, what raises
// `metadata.generation`, and how the `/scale` subresource maps onto the
// `Worker` fields.

// defaultReplicas is the default of `Worker.spec.runtime.replicas`.
const defaultReplicas = 2

// subresourceObject creates an object of the kind from its full base, with
// the default replica count.
func subresourceObject(t *testing.T, bases map[string]map[string]any, kind string) (*unstructured.Unstructured, dynamicclient.ResourceInterface) {
	t.Helper()
	obj, err := buildObject(bases[baseName(kind, true)], tablePhase{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if kind == "Worker" {
		unstructured.RemoveNestedField(obj.Object, "spec", "runtime", "replicas")
	}
	unstructured.RemoveNestedField(obj.Object, "status")
	obj.SetName(envtest.UniqueName("sub"))
	obj.SetNamespace(harness.NewNamespace(t))
	client, err := harness.ResourceFor(obj)
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.Create(t.Context(), obj, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return created, client
}

func baseName(kind string, full bool) string {
	name := "clusterstore-minimal"
	if kind == "Worker" {
		name = "worker-minimal"
	}
	if full {
		name = kindToLower(kind) + "-full"
	}
	return name
}

func kindToLower(kind string) string {
	if kind == "Worker" {
		return "worker"
	}
	return "clusterstore"
}

func generationOf(obj *unstructured.Unstructured) int64 {
	g, _ := obj.Object["metadata"].(map[string]any)["generation"].(int64)
	return g
}

func intField(t *testing.T, obj map[string]any, segs ...string) int64 {
	t.Helper()
	v, found, err := unstructured.NestedInt64(obj, segs...)
	if err != nil || !found {
		t.Fatalf("field %v is not an integer: %v (found %v)", segs, err, found)
	}
	return v
}

// fullStatusOf returns the status document of the kind from its full base.
func fullStatusOf(bases map[string]map[string]any, kind string) map[string]any {
	status, found, _ := unstructured.NestedFieldNoCopy(bases[baseName(kind, true)], "status")
	if !found {
		panic("the full base of " + kind + " has no status")
	}
	return copyMap(status.(map[string]any))
}

// changeSpec sets a field of the spec to a value other than the one of the
// full base.
func changeSpec(obj map[string]any, kind string) {
	spec := obj["spec"].(map[string]any)
	if kind == "Worker" {
		spec["runtime"].(map[string]any)["replicas"] = int64(5)
		return
	}
	spec["region"] = "us-east-2"
}

// TestStatusWriteLeavesSpecAndGeneration writes a status together with a
// changed spec. Only the status may be stored.
func TestStatusWriteLeavesSpecAndGeneration(t *testing.T) {
	bases, _ := loadTable(t)
	for _, kind := range []string{"ClusterStore", "Worker"} {
		t.Run(kind, func(t *testing.T) {
			created, client := subresourceObject(t, bases, kind)
			ctx := t.Context()
			stored, err := client.Get(ctx, created.GetName(), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			wantSpec := copyMap(stored.Object["spec"].(map[string]any))
			if g := generationOf(stored); g != 1 {
				t.Fatalf("a new object has generation %d, want 1", g)
			}

			sent := stored.DeepCopy()
			sent.Object["status"] = fullStatusOf(bases, kind)
			// The status endpoint must ignore a changed spec in the request.
			changeSpec(sent.Object, kind)
			written, err := client.UpdateStatus(ctx, sent, metav1.UpdateOptions{})
			if err != nil {
				t.Fatalf("writing the status: %v", err)
			}
			if g := generationOf(written); g != 1 {
				t.Fatalf("the status write moved the generation to %d", g)
			}
			after, err := client.Get(ctx, created.GetName(), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			gotSpec := after.Object["spec"].(map[string]any)
			if !apiequality(gotSpec, wantSpec) {
				t.Fatalf("the status write changed the spec:\nwant %s\ngot  %s", asJSON(wantSpec), asJSON(gotSpec))
			}
			wantStatus := serverView(fullStatusOf(bases, kind))
			gotStatus := copyMap(after.Object["status"].(map[string]any))
			if !apiequality(gotStatus, wantStatus) {
				t.Fatalf("the stored status differs from the one sent:\nwant %s\ngot  %s", asJSON(wantStatus), asJSON(gotStatus))
			}
		})
	}
}

// TestMainUpdateCannotChangeStatus updates the main resource with a
// different status in the request. The stored status must stay as it was.
// The test also pins which updates raise `metadata.generation`.
func TestMainUpdateCannotChangeStatus(t *testing.T) {
	bases, _ := loadTable(t)
	for _, kind := range []string{"ClusterStore", "Worker"} {
		t.Run(kind, func(t *testing.T) {
			created, client := subresourceObject(t, bases, kind)
			ctx := t.Context()
			sent, err := client.Get(ctx, created.GetName(), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			// A status is written first, so that the test also shows that
			// the main update cannot overwrite it.
			withStatus := sent.DeepCopy()
			withStatus.Object["status"] = fullStatusOf(bases, kind)
			if _, err := client.UpdateStatus(ctx, withStatus, metav1.UpdateOptions{}); err != nil {
				t.Fatalf("writing the status: %v", err)
			}
			sent, err = client.Get(ctx, created.GetName(), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := copyMap(sent.Object["status"].(map[string]any))
			before := generationOf(sent)
			sent.Object["status"] = map[string]any{"phase": "Purged"}
			changeSpec(sent.Object, kind)
			updated, err := client.Update(ctx, sent, metav1.UpdateOptions{})
			if err != nil {
				t.Fatalf("updating the main resource: %v", err)
			}
			if g := generationOf(updated); g != before+1 {
				t.Fatalf("a spec update moved the generation from %d to %d", before, g)
			}
			if !apiequality(updated.Object["status"].(map[string]any), wantStatus) {
				t.Fatalf("the main update changed the status:\nwant %s\ngot  %s", asJSON(wantStatus), asJSON(updated.Object["status"].(map[string]any)))
			}
			// A request that changes nothing must not raise the generation.
			again, err := client.Update(ctx, updated, metav1.UpdateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if g := generationOf(again); g != before+1 {
				t.Fatalf("a no-op update moved the generation from %d to %d", before+1, g)
			}
		})
	}
}

// scaleClient returns the client of the `/scale` subresources, as an HPA
// would build it.
func scaleClient(t *testing.T) scale.ScalesGetter {
	t.Helper()
	discoveryClient := discovery.NewDiscoveryClientForConfigOrDie(harness.Config)
	httpClient, err := rest.HTTPClientFor(harness.Config)
	if err != nil {
		t.Fatal(err)
	}
	mapper, err := apiutil.NewDynamicRESTMapper(harness.Config, httpClient)
	if err != nil {
		t.Fatal(err)
	}
	scales, err := scale.NewForConfig(harness.Config, mapper,
		dynamicclient.LegacyAPIPathResolverFunc, scale.NewDiscoveryScaleKindResolver(discoveryClient))
	if err != nil {
		t.Fatal(err)
	}
	return scales
}

// TestScaleSubresource checks the wiring of the `/scale` subresource of the
// `Worker`: which fields it reads, which it writes, and which errors it
// returns.
func TestScaleSubresource(t *testing.T) {
	bases, _ := loadTable(t)
	created, client := subresourceObject(t, bases, "Worker")
	ctx := t.Context()
	name, namespace := created.GetName(), created.GetNamespace()
	scales := scaleClient(t).Scales(namespace)
	worker := schema.GroupResource{Group: "kworkerd.io", Resource: "workers"}

	// The scale reads the replica counts from the status, which only a
	// controller writes.
	withStatus, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	status := fullStatusOf(bases, "Worker")
	status["replicas"] = int64(4)
	status["readyReplicas"] = int64(1)
	status["selector"] = "app.kubernetes.io/name=base"
	withStatus.Object["status"] = status
	if _, err := client.UpdateStatus(ctx, withStatus, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	generationBeforeScale := generationOf(withStatus)
	if intField(t, withStatus.Object["spec"].(map[string]any), "runtime", "replicas") != defaultReplicas {
		t.Fatal("the spec does not hold the default replica count")
	}

	got, err := scales.Get(ctx, worker, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the scale: %v", err)
	}
	if got.Spec.Replicas != defaultReplicas {
		t.Fatalf("the scale reports %d desired replicas, want spec.runtime.replicas (%d)", got.Spec.Replicas, defaultReplicas)
	}
	if got.Status.Replicas != 4 {
		t.Fatalf("the scale reports %d replicas, want 4 from status.replicas", got.Status.Replicas)
	}
	if got.Status.Selector != "app.kubernetes.io/name=base" {
		t.Fatalf("the scale reports the selector %q, want status.selector", got.Status.Selector)
	}
	if got.APIVersion != "autoscaling/v1" || got.Kind != "Scale" {
		t.Fatalf("the scale is served as %s %s, want autoscaling/v1 Scale", got.APIVersion, got.Kind)
	}
	before, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wantSpec := copyMap(before.Object["spec"].(map[string]any))
	wantStatus := copyMap(before.Object["status"].(map[string]any))

	// A scale write changes one field of the spec and nothing else.
	staleRV := got.ResourceVersion
	got.Spec.Replicas = 7
	written, err := scales.Update(ctx, worker, got, metav1.UpdateOptions{})
	if err != nil {
		t.Fatalf("writing the scale: %v", err)
	}
	if written.Spec.Replicas != 7 {
		t.Fatalf("the scale reports %d replicas after the write, want 7", written.Spec.Replicas)
	}
	after, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	spec := after.Object["spec"].(map[string]any)
	if intField(t, spec, "runtime", "replicas") != 7 {
		t.Fatalf("spec.runtime.replicas is %d after the scale write, want 7", intField(t, spec, "runtime", "replicas"))
	}
	wantSpec["runtime"].(map[string]any)["replicas"] = int64(7)
	if !apiequality(spec, wantSpec) {
		t.Fatalf("the scale write changed more than the replicas:\nwant %s\ngot  %s", asJSON(wantSpec), asJSON(spec))
	}
	if !apiequality(after.Object["status"].(map[string]any), wantStatus) {
		t.Fatal("the scale write changed the status")
	}
	if g := generationOf(after); g != generationBeforeScale+1 {
		t.Fatalf("the scale write moved the generation from %d to %d, want %d", generationBeforeScale, g, generationBeforeScale+1)
	}

	// A negative replica count is invalid.
	got = written.DeepCopy()
	got.Spec.Replicas = -1
	_, err = scales.Update(ctx, worker, got, metav1.UpdateOptions{})
	if !apierrors.IsInvalid(err) {
		t.Fatalf("a negative replica count returned %v, want Invalid", err)
	}

	// A stale resource version is a conflict, so two writers cannot
	// overwrite each other: the resource version from before the write to 7
	// no longer matches the stored object.
	stale := written.DeepCopy()
	stale.Spec.Replicas = 9
	stale.ResourceVersion = staleRV
	_, err = scales.Update(ctx, worker, stale, metav1.UpdateOptions{})
	if !apierrors.IsConflict(err) {
		t.Fatalf("a stale scale write returned %v, want Conflict", err)
	}
	final, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if intField(t, final.Object["spec"].(map[string]any), "runtime", "replicas") != 7 {
		t.Fatal("a rejected scale write changed the replicas")
	}
}

// TestClusterStoreHasNoScale pins that only the `Worker` is scalable.
func TestClusterStoreHasNoScale(t *testing.T) {
	bases, _ := loadTable(t)
	created, _ := subresourceObject(t, bases, "ClusterStore")
	_, err := scaleClient(t).Scales("").Get(t.Context(), schema.GroupResource{Group: "kworkerd.io", Resource: "clusterstores"}, created.GetName(), metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("reading the scale of a ClusterStore returned %v, want NotFound", err)
	}
}
