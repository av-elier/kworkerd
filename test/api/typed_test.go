package api

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/test/envtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestTypedRoundTrip creates each kind through the typed client of the
// harness, from the minimal and the full base of the behaviour table and,
// for the Worker, from an object with the inline source, and reads it back.
// The API server prunes a field it does not know without an error, so a
// full object compared field by field is what shows that the JSON tags of
// the Go types agree with the CRDs; a minimal object shows that the defaults
// of the CRDs come back in the typed object. It then writes a status
// through Status(), the path the controller uses.
func TestTypedRoundTrip(t *testing.T) {
	bases, _ := loadTable(t)
	inv := inv(t)
	variants := map[string][]string{"ClusterStore": {"minimal", "full"}, "Worker": {"minimal", "full", "inline"}}
	for _, kind := range []string{"ClusterStore", "Worker"} {
		for _, variant := range variants[kind] {
			base := bases[strings.ToLower(kind)+"-"+variant]
			if variant == "inline" {
				// No base of the table holds wranglerJson: the full
				// Worker uses the OCI source.
				base = bases["worker-minimal"]
			}
			if base == nil {
				t.Fatalf("the behaviour table has no base for %s/%s", kind, variant)
			}
			t.Run(kind+"/"+variant, func(t *testing.T) {
				typedRoundTrip(t, inv, kind, base, variant == "full")
			})
		}
	}
}

func newTyped(kind string) client.Object {
	if kind == "ClusterStore" {
		return &v1alpha1.ClusterStore{}
	}
	return &v1alpha1.Worker{}
}

func typedRoundTrip(t *testing.T, inv *inventory, kind string, base map[string]any, full bool) {
	t.Helper()
	ctx := t.Context()
	// The YAML decoder gives an int where the API server gives an int64.
	sent := copyMap(yamlToJSON(base).(map[string]any))
	if !full && strings.Contains(t.Name(), "inline") {
		inline := sent["spec"].(map[string]any)["source"].(map[string]any)["inline"].(map[string]any)
		inline["wranglerJson"] = `{"name":"base","main":"index.js","no_bundle":true}`
	}
	status, _, _ := unstructured.NestedMap(sent, "status")
	unstructured.RemoveNestedField(sent, "status")

	obj := newTyped(kind)
	if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(sent, obj); err != nil {
		t.Fatal(err)
	}
	meta := obj.(metav1.Object)
	name := envtest.UniqueName("rt")
	meta.SetName(name)
	if kind == "Worker" {
		meta.SetNamespace(harness.NewNamespace(t))
	}
	// A status sent on a create is dropped by the API server.
	if full {
		copyStatus(t, kind, obj, status)
	}
	if err := harness.Typed.Create(ctx, obj); err != nil {
		t.Fatalf("creating the %s through the typed client: %v", kind, err)
	}
	t.Cleanup(func() {
		_ = client.IgnoreNotFound(harness.Typed.Delete(context.Background(), obj))
	})
	key := client.ObjectKey{Name: name, Namespace: meta.GetNamespace()}

	// What the server must store: what was sent, plus the defaults of the
	// CRD. A full base leaves no default to apply; a minimal base must
	// receive at least one.
	expected := copyMap(sent)
	unstructured.RemoveNestedField(expected, "metadata")
	expected["metadata"] = map[string]any{"name": name}
	if ns := meta.GetNamespace(); ns != "" {
		expected["metadata"].(map[string]any)["namespace"] = ns
	}
	applied := applyDefaults(expected, inv.defaultsOf(kind))
	if full && len(applied) != 0 {
		t.Errorf("the full base leaves these defaults to apply: %s", strings.Join(applied, ", "))
	}
	if !full && len(applied) == 0 {
		t.Error("no default of the CRD applies to the minimal base")
	}

	// The object as the API server stores it, read without the scheme.
	u := &unstructured.Unstructured{}
	u.SetKind(kind)
	u.SetAPIVersion(v1alpha1.GroupVersion.String())
	u.SetNamespace(meta.GetNamespace())
	res, err := harness.ResourceFor(u)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := res.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !apiequality(serverView(expected), serverView(stored.Object)) {
		t.Fatalf("the stored object differs from the sent object plus defaults.\nwant %s\ngot  %s", asJSON(serverView(expected)), asJSON(serverView(stored.Object)))
	}
	if _, ok, _ := unstructured.NestedFieldNoCopy(stored.Object, "status"); ok {
		t.Error("the create stored a status")
	}

	// The same object through the scheme: its spec must hold what the
	// server stored, defaults included, and its status must be empty.
	// The metadata is left out: managedFields is raw JSON whose byte
	// order differs once it has been through a Go map.
	typed := newTyped(kind)
	if err := harness.Typed.Get(ctx, key, typed); err != nil {
		t.Fatalf("reading the %s through the typed client: %v", kind, err)
	}
	if !typed.GetObjectKind().GroupVersionKind().Empty() {
		t.Errorf("a typed Get returns the GroupVersionKind %s; the controller takes it from the scheme", typed.GetObjectKind().GroupVersionKind())
	}
	back := objOf(t, typed)
	typedSpec, _, _ := unstructured.NestedMap(back, "spec")
	expectedSpec, _, _ := unstructured.NestedMap(expected, "spec")
	if !apiequality(typedSpec, expectedSpec) {
		t.Fatalf("the typed read-back differs from the stored object in spec.\ntyped  %s\nwant   %s", asJSON(typedSpec), asJSON(expectedSpec))
	}
	if !statusIsZero(typed) {
		t.Errorf("the typed object holds a status after the create: %s", asJSON(back))
	}
	list := listTyped(kind)
	if err := harness.Typed.List(ctx, list, client.InNamespace(meta.GetNamespace())); err != nil {
		t.Fatalf("listing the %s objects through the typed client: %v", kind, err)
	}
	if reflect.ValueOf(list).Elem().FieldByName("Items").Len() < 1 {
		t.Errorf("the list of the %s objects does not hold the object", kind)
	}

	// Status is written through Status(), as the controller writes it.
	if len(status) == 0 {
		return
	}
	generation := typed.(metav1.Object).GetGeneration()
	copyStatus(t, kind, typed, status)
	if err := harness.Typed.Status().Update(ctx, typed); err != nil {
		t.Fatalf("writing the status through the typed client: %v", err)
	}
	after := newTyped(kind)
	if err := harness.Typed.Get(ctx, key, after); err != nil {
		t.Fatal(err)
	}
	if got := after.(metav1.Object).GetGeneration(); got != generation {
		t.Errorf("the status write changed metadata.generation from %d to %d", generation, got)
	}
	checkStatus(t, after, status)

	// A status sent on an update of the main resource is not stored.
	copyStatus(t, kind, after, map[string]any{"phase": "Degraded"})
	if err := harness.Typed.Update(ctx, after); err != nil {
		t.Fatalf("updating the %s with a changed status: %v", kind, err)
	}
	final := newTyped(kind)
	if err := harness.Typed.Get(ctx, key, final); err != nil {
		t.Fatal(err)
	}
	checkStatus(t, final, status)
}

func listTyped(kind string) client.ObjectList {
	if kind == "ClusterStore" {
		return &v1alpha1.ClusterStoreList{}
	}
	return &v1alpha1.WorkerList{}
}

// copyStatus converts a status into a typed object through a second
// object, because the converter would also clear the metadata of the
// object it is given.
func copyStatus(t *testing.T, kind string, dst client.Object, status map[string]any) {
	t.Helper()
	tmp := newTyped(kind)
	if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(map[string]any{"status": status}, tmp); err != nil {
		t.Fatal(err)
	}
	switch kind {
	case "ClusterStore":
		dst.(*v1alpha1.ClusterStore).Status = tmp.(*v1alpha1.ClusterStore).Status
	default:
		dst.(*v1alpha1.Worker).Status = tmp.(*v1alpha1.Worker).Status
	}
}

func statusIsZero(obj client.Object) bool {
	switch o := obj.(type) {
	case *v1alpha1.ClusterStore:
		return reflect.ValueOf(o.Status).IsZero()
	default:
		return reflect.ValueOf(o.(*v1alpha1.Worker).Status).IsZero()
	}
}

// checkStatus requires that the status of a typed object holds exactly
// the leaves of the status that was written.
func checkStatus(t *testing.T, obj client.Object, status map[string]any) {
	t.Helper()
	got := objOf(t, obj)
	want := map[string]any{"status": status}
	if !apiequality(want, statusOnly(got)) {
		t.Errorf("the status differs from what was written.\nwant %s\ngot  %s", asJSON(want), asJSON(statusOnly(got)))
	}
}

// statusOnly keeps the status of an object and nothing else.
func statusOnly(m map[string]any) map[string]any {
	out := map[string]any{}
	if s, ok := m["status"]; ok {
		out["status"] = s
	}
	return out
}

// yamlToJSON returns content of the YAML decoder in the shape the API
// server gives: its int becomes an int64.
func yamlToJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			out[k] = yamlToJSON(c)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = yamlToJSON(c)
		}
		return out
	case int:
		return int64(x)
	}
	return v
}

func objOf(t *testing.T, o client.Object) map[string]any {
	t.Helper()
	m, err := k8sruntime.DefaultUnstructuredConverter.ToUnstructured(o)
	if err != nil {
		t.Fatalf("converting a %T to unstructured content: %v", o, err)
	}
	return m
}
