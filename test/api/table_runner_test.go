package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/test/envtest"
	yamlv3 "go.yaml.in/yaml/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/discovery"
)

// tableDir is the directory of the behaviour table, relative to the package.
const tableDir = "table"

// tablePhase is one request to the API server: the object is created, or
// updated when the phase is the `update` of a case.
type tablePhase struct {
	Set     map[string]any `yaml:"set"`
	Unset   []string       `yaml:"unset"`
	Expect  string         `yaml:"expect"`
	Rule    string         `yaml:"rule"`
	Field   string         `yaml:"field"`
	Reason  string         `yaml:"reason"`
	Message string         `yaml:"message"`
	// Type is the type of the API cause. It is derived from the rule when
	// the case names no type.
	Type string `yaml:"type"`
	// Also lists fragments of further messages that the same request must
	// produce, for a value that no constraint can reject on its own.
	Also []string `yaml:"also"`
}

type tableRepeat struct {
	Count   int    `yaml:"count"`
	Char    string `yaml:"char"`
	Entries int    `yaml:"entries"`
	Items   int    `yaml:"items"`
	Strings int    `yaml:"strings"`
	Prefix  string `yaml:"prefix"`
	Suffix  string `yaml:"suffix"`
	// Template is copied once per item when Items is set.
	Template map[string]any `yaml:"template"`
}

type tableCase struct {
	Name     string                 `yaml:"name"`
	Kind     string                 `yaml:"kind"`
	Base     string                 `yaml:"base"`
	Repeat   map[string]tableRepeat `yaml:"repeat"`
	Update   *tablePhase            `yaml:"update"`
	Via      string                 `yaml:"via"`
	KeepName bool                   `yaml:"keepName"`
	// MinServerVersion skips the case on an API server that is older.
	// It is used for a check that an older server does not make.
	MinServerVersion string   `yaml:"minServerVersion"`
	Flips            string   `yaml:"flips"`
	Readback         bool     `yaml:"readback"`
	Pruned           []string `yaml:"pruned"`
	tablePhase       `yaml:",inline"`
}

type tableBase struct {
	Name   string         `yaml:"name"`
	Object map[string]any `yaml:"object"`
}

var (
	// appliedDefaults records, per default identifier, the cases whose read-back applied it.
	appliedDefaults = map[string][]string{}
)

// TestTable runs every case of the behaviour table.
func TestTable(t *testing.T) {
	bases, cases := loadTable(t)
	if len(cases) == 0 {
		t.Fatal("the behaviour table holds no case")
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		if seen[tc.Name] {
			t.Fatalf("two cases are named %q", tc.Name)
		}
		seen[tc.Name] = true
		t.Run(tc.Name, func(t *testing.T) {
			if tc.MinServerVersion != "" && !serverVersionAtLeast(t, tc.MinServerVersion) {
				t.Skipf("the API server %s is older than %s", serverVersion(t), tc.MinServerVersion)
			}
			runCase(t, bases, inv(t), tc)
		})
	}
	checkCoverage(t, inv(t), cases)
}

// serverVersionCache holds the Git version of the API server of the
// package's control plane.
var serverVersionCache string

// serverVersion returns the version of the API server that answers the
// package's control plane.
func serverVersion(t *testing.T) string {
	t.Helper()
	if serverVersionCache == "" {
		client := discovery.NewDiscoveryClientForConfigOrDie(harness.Config)
		info, err := client.ServerVersion()
		if err != nil {
			t.Fatalf("reading the version of the API server: %v", err)
		}
		serverVersionCache = info.GitVersion
	}
	return serverVersionCache
}

// serverVersionAtLeast reports whether the API server is of a version or
// newer. The version is compared without its prefix and suffix, so
// "v1.25.0+k3s1" is 1.25.0.
func serverVersionAtLeast(t *testing.T, min string) bool {
	t.Helper()
	have, err := version.ParseGeneric(serverVersion(t))
	if err != nil {
		t.Fatalf("the API server reports the version %q: %v", serverVersion(t), err)
	}
	want, err := version.ParseGeneric(min)
	if err != nil {
		t.Fatalf("minServerVersion %q: %v", min, err)
	}
	return have.AtLeast(want)
}

// inv caches the inventory for the package.
var inventoryCache *inventory

func inv(t *testing.T) *inventory {
	t.Helper()
	if inventoryCache == nil {
		inventoryCache = loadInventory(t)
	}
	return inventoryCache
}

func loadTable(t testing.TB) (map[string]map[string]any, []tableCase) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(tableDir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no files in %s", tableDir)
	}
	bases := map[string]map[string]any{}
	var cases []tableCase
	for k := range appliedDefaults {
		// A new run must prove every default again.
		delete(appliedDefaults, k)
	}
	for _, path := range paths {
		before := len(cases)
		// #nosec G304 -- test reads repository API fixture file.
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		dec := yamlv3.NewDecoder(strings.NewReader(string(data)))
		for {
			var node yamlv3.Node
			err := dec.Decode(&node)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if len(node.Content) == 0 || (len(node.Content) == 1 && node.Content[0].Kind == yamlv3.ScalarNode && node.Content[0].Tag == "!!null") {
				continue
			}
			doc := node.Content[0]
			if filepath.Base(path) == "bases.yaml" {
				var base tableBase
				if err := doc.Decode(&base); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				if base.Name == "" || base.Object == nil {
					t.Fatalf("%s: a base needs a name and an object", path)
				}
				bases[base.Name] = base.Object
				continue
			}
			var tc tableCase
			if err := doc.Decode(&tc); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if tc.Name == "" {
				t.Fatalf("%s: a case has no name", path)
			}
			if tc.Update == nil && tc.Expect == "" {
				t.Fatalf("%s: case %q has no expect", path, tc.Name)
			}
			cases = append(cases, tc)
		}
		if filepath.Base(path) != "bases.yaml" && len(cases) == before {
			t.Fatalf("%s holds no case", path)
		}
	}
	return bases, cases
}

func runCase(t *testing.T, bases map[string]map[string]any, inv *inventory, tc tableCase) {
	t.Helper()
	base, ok := bases[tc.Base]
	if !ok {
		t.Fatalf("unknown base %q", tc.Base)
	}
	obj, err := buildObject(base, tc.tablePhase, tc.Repeat)
	if err != nil {
		t.Fatal(err)
	}
	if obj.GetKind() != tc.Kind {
		t.Fatalf("base %q holds a %s, the case names %s", tc.Base, obj.GetKind(), tc.Kind)
	}
	if !tc.KeepName {
		obj.SetName(envtest.UniqueName("t"))
	}
	if obj.GetNamespace() == "" && tc.Kind != "ClusterStore" {
		obj.SetNamespace(harness.NewNamespace(t))
	}
	client, err := harness.ResourceFor(obj)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	sent := copyMap(obj.UnstructuredContent())
	status := map[string]any(nil)
	if tc.Via != "status" {
		// The main endpoint ignores status, so it is not part of what is compared.
		unstructured.RemoveNestedField(sent, "status")
	}
	if tc.Via == "status" {
		status = copyMap(obj.UnstructuredContent()["status"].(map[string]any))
		unstructured.RemoveNestedField(obj.Object, "status")
	} else if tc.Via != "" && tc.Via != "create" {
		t.Fatalf("unknown via %q", tc.Via)
	}
	created, err := client.Create(ctx, obj, metav1.CreateOptions{})
	if tc.Via == "status" {
		// The object itself must be accepted before its status is written.
		if err != nil {
			t.Fatalf("creating the object before the status write: %v", err)
		}
		name := created.GetName()
		t.Cleanup(func() { _ = client.Delete(context.Background(), name, metav1.DeleteOptions{}) })
		created.Object["status"] = status
		sent["status"] = status
		created, err = client.UpdateStatus(ctx, created, metav1.UpdateOptions{})
	}
	checkRequest(t, inv, tc.Kind, tc.tablePhase, readbackOf(tc), sent, objectOf(created), err)
	if err != nil || tc.Expect == "reject" {
		return
	}
	if tc.Via != "status" {
		name := created.GetName()
		t.Cleanup(func() { _ = client.Delete(context.Background(), name, metav1.DeleteOptions{}) })
	}

	if tc.Update != nil {
		current, err := client.Get(ctx, created.GetName(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		before := copyMap(current.UnstructuredContent())
		if err := applyPhase(current.Object, *tc.Update); err != nil {
			t.Fatal(err)
		}
		updated, err := client.Update(ctx, current, metav1.UpdateOptions{})
		checkRequest(t, inv, tc.Kind, *tc.Update, readback{}, nil, objectOf(updated), err)
		if err != nil {
			after, getErr := client.Get(ctx, created.GetName(), metav1.GetOptions{})
			if getErr != nil {
				t.Fatal(getErr)
			}
			if !apiequality(before, after.UnstructuredContent()) {
				t.Fatalf("a rejected update changed the object:\nbefore %s\nafter  %s", asJSON(before), asJSON(after.UnstructuredContent()))
			}
		}
	}
}

// objectOf returns the content of an object that may be nil after a failed request.
func objectOf(obj *unstructured.Unstructured) map[string]any {
	if obj == nil {
		return nil
	}
	return obj.Object
}

// checkRequest verifies the outcome of one request against its phase.
// readbackOf tells whether the stored object is compared with the sent one.
type readback struct {
	enabled bool
	pruned  []string
}

func readbackOf(tc tableCase) readback {
	return readback{enabled: tc.Readback, pruned: tc.Pruned}
}

func checkRequest(t *testing.T, inv *inventory, kind string, ph tablePhase, rb readback, sent, stored map[string]any, err error) {
	t.Helper()
	switch ph.Expect {
	case "reject":
		if err == nil {
			t.Fatalf("the API server accepted the object, want a rejection: %s", asJSON(stored))
		}
		checkRejected(t, inv, kind, ph, err)
	case "accept":
		if err != nil {
			t.Fatalf("the API server rejected the object: %v", err)
		}
		if rb.enabled {
			expect := copyMap(sent)
			for _, path := range rb.pruned {
				if err := unsetPath(expect, strings.Split(path, ".")); err != nil {
					t.Fatalf("pruned %s: %v", path, err)
				}
			}
			applied := applyDefaults(expect, inv.defaultsOf(kindOf(stored)))
			for _, id := range applied {
				appliedDefaults[id] = append(appliedDefaults[id], t.Name())
			}
			if !apiequality(serverView(expect), serverView(stored)) {
				t.Fatalf("the stored object differs from the sent object plus defaults.\nwant %s\ngot  %s", asJSON(serverView(expect)), asJSON(serverView(stored)))
			}
		}
	default:
		t.Fatalf("unknown expect %q", ph.Expect)
	}
}

// checkRejected verifies that an API error names the constraints of the
// phase and no other.
func checkRejected(t *testing.T, inv *inventory, kind string, ph tablePhase, err error) {
	t.Helper()
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		t.Fatalf("the error is not an API status: %v", err)
	}
	st := status.Status()
	wantReason := ph.Reason
	if wantReason == "" {
		wantReason = "Invalid"
	}
	if string(st.Reason) != wantReason {
		t.Fatalf("the error has reason %q, want %q: %v", st.Reason, wantReason, err)
	}
	if ph.Field == "" && ph.Message == "" {
		t.Fatal("a rejected case must name a field or a message")
	}
	// When schema validation fails, the API server adds a cause saying that
	// the CEL rules were not evaluated. It is not a constraint of its own.
	var causes []metav1.StatusCause
	if st.Details != nil {
		for _, c := range st.Details.Causes {
			if !strings.Contains(c.Message, "some validation rules were not checked") {
				causes = append(causes, c)
			}
		}
	}
	if len(causes) != 1+len(ph.Also) {
		t.Fatalf("the error names %d constraints, want %d: %v", len(causes), 1+len(ph.Also), err)
	}

	// The primary cause is found first and taken out of the list, so that a
	// fragment under `also` cannot be satisfied by the primary cause.
	wantField, wantType := expectedCause(t, inv, kind, ph)
	primary := -1
	for i, c := range causes {
		if slices.ContainsFunc(strings.Split(wantField, "|"), func(f string) bool { return causeNamesField(c, f, wantType) }) && (ph.Message == "" || strings.HasSuffix(normalize(c.Message), normalize(ph.Message))) && string(c.Type) == wantType {
			primary = i
			break
		}
	}
	if primary < 0 {
		var got []string
		for _, c := range causes {
			got = append(got, fmt.Sprintf("{field %d %q, type %q, message %q}", len(c.Field), c.Field, c.Type, normalize(c.Message)))
		}
		t.Fatalf("no cause of the error names field %q, type %q and message %q; the error names %s",
			wantField, wantType, ph.Message, strings.Join(got, "; "))
	}
	rest := append(causes[:primary:primary], causes[primary+1:]...)
	for _, fragment := range ph.Also {
		found := -1
		for i, c := range rest {
			if strings.Contains(normalize(c.Message), normalize(fragment)) {
				found = i
				break
			}
		}
		if found < 0 {
			t.Fatalf("no further cause of the error contains %q: %v", fragment, err)
		}
		rest = append(rest[:found:found], rest[found+1:]...)
	}
}

// expectedCause returns the field and the type of the API cause that the
// phase must produce.
func expectedCause(t *testing.T, inv *inventory, kind string, ph tablePhase) (string, string) {
	t.Helper()
	wantField := ph.Field
	wantType := ph.Type
	if wantField == "" && ph.Message != "" {
		// A CEL error names the scope of its rule as its field. A rule at
		// the root names no field.
		// A rule written once in Go is emitted at each field that uses
		// its type, so one message may name several scopes.
		scope := ""
		for _, rule := range inv.cel {
			if rule.Kind == kind && normalize(rule.Message) == normalize(ph.Message) {
				path := rule.Path
				if path == "(root)" {
					path = rootRuleField
				}
				if scope == "" {
					scope = path
				} else {
					scope += "|" + path
				}
			}
		}
		wantField = scope
	}
	if wantType == "" {
		wantType = "FieldValueInvalid"
		if ph.Message == "" && ph.Rule != "" {
			switch ph.Rule[strings.LastIndex(ph.Rule, ":")+1:] {
			case "required":
				wantType = "FieldValueRequired"
			case "enum":
				wantType = "FieldValueNotSupported"
			case "maxLength":
				wantType = "FieldValueTooLong"
			case "maxItems", "maxProperties":
				wantType = "FieldValueTooMany"
			case "x-kubernetes-list-type":
				wantType = "FieldValueDuplicate"
			}
		}
	}
	return wantField, wantType
}

// rootRuleField is the field that the API server names in the cause of a
// CEL rule at the root of the schema: it has no field path and prints it
// as this string.
const rootRuleField = "<nil>"

// causeNamesField reports whether a cause names the field of a case. The
// field of a case is a path such as spec.runtime.replicas; the cause may
// name the same path with the prefix status removed. Two kinds of cause
// name an element where the case names the list: a rule on the items of a
// list names the element it rejects, and a duplicate in a list declared as
// a map names the entry that repeats a key.
func causeNamesField(c metav1.StatusCause, wantField, wantType string) bool {
	if wantField == "" || wantField == rootRuleField {
		return c.Field == "" || c.Field == rootRuleField
	}
	wantField = strings.TrimPrefix(wantField, "status.")
	got := c.Field
	if strings.Contains(wantField, "[]") {
		// spec.a[].b becomes spec.a[0].b in the cause.
		re, err := regexp.Compile("^" + elementField(wantField) + "$")
		if err != nil {
			return false
		}
		return re.MatchString(c.Field) || re.MatchString(strings.TrimPrefix(c.Field, "status."))
	}
	if wantType == "FieldValueDuplicate" && (got == errorField(wantField) || got == "status."+errorField(wantField)) {
		return true
	}
	if wantType == "FieldValueDuplicate" {
		// The cause may name the repeating entry, spec.a[1] for a case
		// that names the list spec.a.
		if i := strings.LastIndex(got, "["); i > 0 && strings.HasSuffix(got, "]") {
			if _, err := strconv.Atoi(got[i+1 : len(got)-1]); err == nil {
				got = got[:i]
			}
		}
	}
	return got == errorField(wantField) || got == "status."+errorField(wantField)
}

// elementField turns a path with list items into a regular expression
// that matches the field of a cause: spec.a[].b matches spec.a[0].b.
func elementField(path string) string {
	var b strings.Builder
	for _, seg := range strings.Split(path, ".") {
		if b.Len() > 0 {
			b.WriteString("\\.")
		}
		if strings.HasSuffix(seg, "[]") {
			b.WriteString(regexp.QuoteMeta(strings.TrimSuffix(seg, "[]")))
			b.WriteString("\\[[0-9]+\\]")
			continue
		}
		b.WriteString(regexp.QuoteMeta(seg))
	}
	return b.String()
}

// errorField turns a case path such as a.0.b into the field of an API cause, a[0].b.
func errorField(path string) string {
	var b strings.Builder
	for i, seg := range strings.Split(path, ".") {
		if isIndex(seg) {
			fmt.Fprintf(&b, "[%s]", seg)
			continue
		}
		if i > 0 {
			b.WriteString(".")
		}
		b.WriteString(seg)
	}
	return b.String()
}

func isIndex(seg string) bool {
	_, err := strconv.Atoi(seg)
	return err == nil
}

func normalize(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func kindOf(obj map[string]any) string {
	k, _ := obj["kind"].(string)
	return k
}

// buildObject starts from a base and applies the set, unset, and repeat fields.
func buildObject(base map[string]any, ph tablePhase, repeat map[string]tableRepeat) (*unstructured.Unstructured, error) {
	obj := copyMap(base)
	if err := applyPhase(obj, ph); err != nil {
		return nil, err
	}
	for path, r := range repeat {
		switch {
		case r.Entries > 0:
			entries := map[string]any{}
			for i := 0; i < r.Entries; i++ {
				entries["key"+strconv.Itoa(i)] = "value"
			}
			if err := setPath(obj, strings.Split(path, "."), entries); err != nil {
				return nil, err
			}
		case r.Items > 0 && r.Template != nil:
			items := make([]any, 0, r.Items)
			for i := 0; i < r.Items; i++ {
				items = append(items, copyMap(r.Template))
			}
			if err := setPath(obj, strings.Split(path, "."), items); err != nil {
				return nil, err
			}
		case r.Items > 0:
			items := make([]any, 0, r.Items)
			for i := 0; i < r.Items; i++ {
				items = append(items, map[string]any{"key": "key" + strconv.Itoa(i), "operator": "Exists"})
			}
			if err := setPath(obj, strings.Split(path, "."), items); err != nil {
				return nil, err
			}
		case r.Strings > 0:
			items := make([]any, 0, r.Strings)
			for i := 0; i < r.Strings; i++ {
				items = append(items, "value"+strconv.Itoa(i))
			}
			if err := setPath(obj, strings.Split(path, "."), items); err != nil {
				return nil, err
			}
		case r.Count >= 0 && r.Char != "":
			if err := setPath(obj, strings.Split(path, "."), r.Prefix+strings.Repeat(r.Char, r.Count)+r.Suffix); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("repeat of %s needs a character and a count, or a number of entries", path)
		}
	}
	u := &unstructured.Unstructured{}
	u.SetUnstructuredContent(obj)
	if u.GetAPIVersion() == "" || u.GetKind() == "" {
		return nil, fmt.Errorf("the base %q has no apiVersion or kind", u.GetName())
	}
	return u, nil
}

func applyPhase(obj map[string]any, ph tablePhase) error {
	for path, value := range ph.Set {
		if err := setPath(obj, strings.Split(path, "."), value); err != nil {
			return fmt.Errorf("set %s: %w", path, err)
		}
	}
	for _, path := range ph.Unset {
		if err := unsetPath(obj, strings.Split(path, ".")); err != nil {
			return fmt.Errorf("unset %s: %w", path, err)
		}
	}
	return nil
}

// setAt writes value below container, creating the containers on the way.
func setAt(container any, segs []string, value any) (any, error) {
	seg := segs[0]
	if isIndex(seg) {
		list, _ := container.([]any)
		idx, _ := strconv.Atoi(seg)
		for len(list) <= idx {
			list = append(list, map[string]any{})
		}
		if len(segs) == 1 {
			list[idx] = value
			return list, nil
		}
		child, err := setAt(list[idx], segs[1:], value)
		if err != nil {
			return nil, err
		}
		list[idx] = child
		return list, nil
	}
	m, _ := container.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	if len(segs) == 1 {
		m[seg] = value
		return m, nil
	}
	child, err := setAt(m[seg], segs[1:], value)
	if err != nil {
		return nil, err
	}
	m[seg] = child
	return m, nil
}

func setPath(root map[string]any, segs []string, value any) error {
	if len(segs) == 1 {
		root[segs[0]] = value
		return nil
	}
	child, err := setAt(root[segs[0]], segs[1:], value)
	if err != nil {
		return err
	}
	root[segs[0]] = child
	return nil
}

func unsetPath(obj map[string]any, segs []string) error {
	container := any(obj)
	for _, seg := range segs[:len(segs)-1] {
		var err error
		container, err = childOf(container, seg)
		if err != nil {
			return err
		}
	}
	last := segs[len(segs)-1]
	switch c := container.(type) {
	case map[string]any:
		if _, ok := c[last]; !ok {
			return fmt.Errorf("no value at %s", strings.Join(segs, "."))
		}
		delete(c, last)
		return nil
	case []any:
		idx, err := strconv.Atoi(last)
		if err != nil || idx >= len(c) {
			return fmt.Errorf("no value at %s", strings.Join(segs, "."))
		}
		c[idx] = map[string]any{}
		return nil
	}
	return fmt.Errorf("no value at %s", strings.Join(segs, "."))
}

func childOf(container any, seg string) (any, error) {
	if isIndex(seg) {
		list, ok := container.([]any)
		idx, _ := strconv.Atoi(seg)
		if !ok || idx >= len(list) {
			return nil, fmt.Errorf("no value at index %s", seg)
		}
		return list[idx], nil
	}
	m, ok := container.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("no value at %s", seg)
	}
	v, ok := m[seg]
	if !ok {
		return nil, fmt.Errorf("no value at %s", seg)
	}
	return v, nil
}

// applyDefault sets value at segs when every parent exists and the leaf is
// absent. A "[]" segment applies to every element of the list. It reports
// whether it set the value.
func applyDefault(container any, segs []string, value any) bool {
	seg := segs[0]
	if seg == "[]" {
		list, ok := container.([]any)
		if !ok {
			return false
		}
		set := false
		for _, item := range list {
			if applyDefault(item, segs[1:], value) {
				set = true
			}
		}
		return set
	}
	m, ok := container.(map[string]any)
	if !ok {
		return false
	}
	if len(segs) == 1 {
		if _, exists := m[seg]; exists {
			return false
		}
		m[seg] = copyValue(value)
		return true
	}
	child, exists := m[seg]
	if !exists {
		return false
	}
	return applyDefault(child, segs[1:], value)
}

// applyDefaults applies every default whose parents exist, shallow entries
// first, and returns the identifiers of the defaults it set.
func applyDefaults(obj map[string]any, entries []defaultEntry) []string {
	ordered := slices.Clone(entries)
	slices.SortStableFunc(ordered, func(a, b defaultEntry) int { return len(a.Segs) - len(b.Segs) })
	var applied []string
	for _, e := range ordered {
		if applyDefault(obj, e.Segs, e.Value) {
			applied = append(applied, e.ID)
		}
	}
	return applied
}

func copyMap(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = copyValue(v)
	}
	return out
}

func copyValue(v any) any {
	switch value := v.(type) {
	case map[string]any:
		return copyMap(value)
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = copyValue(item)
		}
		return out
	}
	return v
}

// serverView drops the metadata that the API server adds, so that a sent
// object and a stored object can be compared.
func serverView(obj map[string]any) map[string]any {
	out := copyMap(obj)
	if meta, ok := out["metadata"].(map[string]any); ok {
		for _, key := range []string{"creationTimestamp", "resourceVersion", "uid", "generation", "managedFields"} {
			delete(meta, key)
		}
	}
	return out
}

// apiequality compares two objects as the API server would: through JSON.
func apiequality(a, b map[string]any) bool {
	return asJSON(a) == asJSON(b)
}

func asJSON(obj map[string]any) string {
	data, err := json.Marshal(obj)
	if err != nil {
		return fmt.Sprintf("%v", obj)
	}
	return string(data)
}
