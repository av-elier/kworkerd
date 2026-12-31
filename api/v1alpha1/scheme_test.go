package v1alpha1

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// TestSchemeRegistersTypes checks that a new scheme knows the root types
// of the group version and the types that every group version has.
func TestSchemeRegistersTypes(t *testing.T) {
	s := runtime.NewScheme()
	if err := AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		obj  runtime.Object
		kind string
	}{
		{&ClusterStore{}, "ClusterStore"},
		{&ClusterStoreList{}, "ClusterStoreList"},
		{&Worker{}, "Worker"},
		{&WorkerList{}, "WorkerList"},
	} {
		gvks, _, err := s.ObjectKinds(want.obj)
		if err != nil {
			t.Fatalf("%T is not registered: %v", want.obj, err)
		}
		if len(gvks) != 1 || gvks[0] != GroupVersion.WithKind(want.kind) {
			t.Fatalf("%T is registered as %v, want %s", want.obj, gvks, GroupVersion.WithKind(want.kind))
		}
	}
	// AddToGroupVersion registers the options of the group.
	if !s.Recognizes(GroupVersion.WithKind("ListOptions")) {
		t.Error("the scheme does not recognise the ListOptions of the group")
	}
	if s.Recognizes(GroupVersion.WithKind("Nope")) {
		t.Error("the scheme recognises a type that was not registered")
	}
}

// TestRoundTripConversion checks, on the full bases of the behaviour table
// and on an object with the inline source, that every leaf survives the
// conversion from unstructured content into a typed object and back, that
// every field of the types is set by at least one of these objects, and
// that a deep copy of an object or of a list shares no pointer, map, or
// slice with it. A new object proves nothing: it holds no leaf.
func TestRoundTripConversion(t *testing.T) {
	bases := fullBases(t)
	set := map[string]bool{}
	for name, obj := range bases {
		t.Run(name, func(t *testing.T) {
			typed := newOfType(obj["kind"])
			if typed == nil {
				t.Fatalf("no Go type for kind %v", obj["kind"])
			}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, typed); err != nil {
				t.Fatal(err)
			}
			back, err := runtime.DefaultUnstructuredConverter.ToUnstructured(typed)
			if err != nil {
				t.Fatal(err)
			}
			sent, got := leaves(obj), leaves(back)
			for path, want := range sent {
				if have, ok := got[path]; !ok || !equalLeaf(have, want) {
					t.Errorf("leaf %s is %v after the conversion, want %v", path, have, want)
				}
			}
			for path := range got {
				if _, ok := sent[path]; !ok {
					t.Errorf("the conversion added leaf %s", path)
				}
			}
			t.Logf("%d leaves survived the conversion", len(sent))
			for field := range setFields(reflect.ValueOf(typed).Elem(), "") {
				set[field] = true
			}
			checkDeepCopy(t, typed)
		})
	}
	kind := reflect.TypeOf(Worker{})
	if missing := missingFields(kind, set); len(missing) > 0 {
		t.Errorf("no object sets the fields %s of the Worker types", strings.Join(missing, ", "))
	}
	missing := missingFields(reflect.TypeOf(ClusterStore{}), set)
	if len(missing) > 0 {
		t.Errorf("no object sets the fields %s of the ClusterStore types", strings.Join(missing, ", "))
	}
}

// checkDeepCopy requires that a deep copy of an object shares no pointer,
// map, or slice with it, and that a list copies its items.
func checkDeepCopy(t *testing.T, obj runtime.Object) {
	t.Helper()
	copied := obj.DeepCopyObject()
	if !reflect.DeepEqual(copied, obj) {
		t.Fatalf("the deep copy of a %T differs from its object", obj)
	}
	for _, p := range sharedMemory(reflect.ValueOf(obj), reflect.ValueOf(copied), "root") {
		t.Errorf("the deep copy of a %T shares %s with its object", obj, p)
	}
	var list runtime.Object
	switch o := obj.(type) {
	case *ClusterStore:
		list = &ClusterStoreList{Items: []ClusterStore{*o}}
	case *Worker:
		list = &WorkerList{Items: []Worker{*o}}
	}
	copiedList := list.DeepCopyObject()
	if !reflect.DeepEqual(copiedList, list) {
		t.Fatalf("the deep copy of a %T differs from its list", list)
	}
	for _, p := range sharedMemory(reflect.ValueOf(list), reflect.ValueOf(copiedList), "root") {
		t.Errorf("the deep copy of a %T shares %s with its list", list, p)
	}
}

// missingFields returns the fields of a type tree, by their path, that no
// decoded object set. The metadata of an object is left out.
func missingFields(typ reflect.Type, set map[string]bool) []string {
	var missing []string
	var walk func(t reflect.Type, prefix string)
	walk = func(t reflect.Type, prefix string) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		// An int-or-string holds one of its two fields; it is a leaf here.
		if t.Kind() != reflect.Struct || t == reflect.TypeOf(metav1.ObjectMeta{}) || t == reflect.TypeOf(metav1.TypeMeta{}) || t == reflect.TypeOf(intstr.IntOrString{}) {
			return
		}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() || f.Anonymous {
				continue
			}
			path := f.Name
			if prefix != "" {
				path = prefix + "." + f.Name
			}
			if !set[path] {
				missing = append(missing, path)
			}
			walk(f.Type, path)
		}
	}
	walk(typ, "")
	return missing
}

// setFields returns the paths of the fields that hold a value.
func setFields(v reflect.Value, prefix string) map[string]bool {
	out := map[string]bool{}
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return out
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(metav1.ObjectMeta{}) || v.Type() == reflect.TypeOf(metav1.TypeMeta{}) || v.Type() == reflect.TypeOf(intstr.IntOrString{}) {
			if !v.IsZero() {
				out[prefix] = true
			}
			return out
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() || f.Anonymous {
				continue
			}
			path := f.Name
			if prefix != "" {
				path = prefix + "." + f.Name
			}
			c := v.Field(i)
			if c.Kind() == reflect.Slice || c.Kind() == reflect.Map {
				for k := range setFields(c, path) {
					out[k] = true
				}
				if !c.IsZero() {
					out[path] = true
				}
				continue
			}
			if c.Kind() == reflect.Struct || (c.Kind() == reflect.Pointer && !c.IsNil() && c.Elem().Kind() == reflect.Struct) {
				for k := range setFields(c, path) {
					out[k] = true
				}
				if !c.IsZero() {
					out[path] = true
				}
				continue
			}
			if !c.IsZero() {
				out[path] = true
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			for k := range setFields(v.Index(i), prefix) {
				out[k] = true
			}
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			for kk := range setFields(v.MapIndex(k), prefix) {
				out[kk] = true
			}
		}
	}
	return out
}

// fullBases reads the bases of the behaviour table that set every field,
// and adds an object with the inline source, which the full Worker base
// does not use.
func fullBases(t *testing.T) map[string]map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "test", "api", "table", "bases.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	bases := map[string]map[string]any{}
	for {
		var base struct {
			Name   string         `yaml:"name"`
			Object map[string]any `yaml:"object"`
		}
		err := dec.Decode(&base)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if base.Name == "worker-full" || base.Name == "clusterstore-full" || base.Name == "worker-minimal" {
			bases[base.Name] = base.Object
		}
	}
	for _, name := range []string{"worker-full", "clusterstore-full", "worker-minimal"} {
		if bases[name] == nil {
			t.Fatalf("the behaviour table has no base %s", name)
		}
	}
	inline, _ := copyYAML(bases["worker-minimal"]).(map[string]any)
	source := inline["spec"].(map[string]any)["source"].(map[string]any)["inline"].(map[string]any)
	source["code"] = "export default { fetch() { return new Response(\"ok\"); } };"
	source["wranglerJson"] = `{"name":"base","main":"index.js","no_bundle":true}`
	// The mutually exclusive pdb fields split across the bases like
	// source.oci and source.inline do: the full base sets minAvailable,
	// this variant sets maxUnavailable.
	inline["spec"].(map[string]any)["runtime"] = map[string]any{
		"pdb": map[string]any{"maxUnavailable": "1"},
	}
	// The mutually exclusive lifecycle fields split across the bases like
	// pdb: worker-full sets expiresAt, this variant sets ttlAfterCreated.
	inline["spec"].(map[string]any)["lifecycle"] = map[string]any{
		"ttlAfterCreated": "24h",
	}
	bases["worker-inline"] = inline
	delete(bases, "worker-minimal")
	return bases
}

// newOfType returns a new typed object of a kind.
func newOfType(kind any) runtime.Object {
	switch kind {
	case "ClusterStore":
		return &ClusterStore{}
	case "Worker":
		return &Worker{}
	}
	return nil
}

// equalLeaf compares two leaf values as JSON would: an int and an int64
// of one value are equal.
func equalLeaf(a, b any) bool {
	if ai, ok := a.(int); ok {
		a = int64(ai)
	}
	if bi, ok := b.(int); ok {
		b = int64(bi)
	}
	return reflect.DeepEqual(a, b)
}

// leaves flattens nested content to a path and a value for every leaf. An
// empty map is no leaf: a typed object holds an empty status as a value.
func leaves(m map[string]any) map[string]any {
	out := map[string]any{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			if len(x) == 0 {
				return
			}
			for k, c := range x {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				walk(p, c)
			}
		case []any:
			if len(x) == 0 {
				out[prefix] = x
				return
			}
			for i, c := range x {
				walk(prefix+"["+strconv.Itoa(i)+"]", c)
			}
		default:
			out[prefix] = v
		}
	}
	walk("", m)
	return out
}

// copyYAML copies content that the YAML decoder produced.
func copyYAML(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			out[k] = copyYAML(c)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = copyYAML(c)
		}
		return out
	}
	return v
}

// sharedMemory walks an object and its deep copy together and returns the
// paths at which a pointer, a map, or a non-empty slice is the same in
// both.
func sharedMemory(a, b reflect.Value, path string) []string {
	var out []string
	if !a.IsValid() || !b.IsValid() {
		return out
	}
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() {
			break
		}
		if a.Pointer() == b.Pointer() {
			out = append(out, path)
			break
		}
		out = sharedMemory(a.Elem(), b.Elem(), path)
	case reflect.Map:
		if a.IsNil() {
			break
		}
		if a.Pointer() == b.Pointer() {
			out = append(out, path)
			break
		}
		for _, key := range a.MapKeys() {
			out = append(out, sharedMemory(a.MapIndex(key), b.MapIndex(key), path+"["+key.String()+"]")...)
		}
	case reflect.Slice:
		if a.IsNil() || a.Len() == 0 {
			break
		}
		if a.Pointer() == b.Pointer() {
			out = append(out, path)
			break
		}
		for i := 0; i < a.Len(); i++ {
			out = append(out, sharedMemory(a.Index(i), b.Index(i), path+"["+strconv.Itoa(i)+"]")...)
		}
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			out = append(out, sharedMemory(a.Field(i), b.Field(i), path+"."+a.Type().Field(i).Name)...)
		}
	case reflect.Interface:
		if !a.IsNil() {
			out = append(out, sharedMemory(a.Elem(), b.Elem(), path)...)
		}
	}
	return out
}
