package api

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// The inventory is derived from the CRDs, so that a rule or a constraint
// cannot exist without the table knowing about it.

type celRule struct {
	ID      string
	Kind    string
	CRDName string
	Path    string
	Segs    []string
	// Loc is the path of the rule's list inside the CRD schema. Unlike Segs,
	// it contains the `properties` and `items` keywords.
	Loc     []string
	Index   int
	Rule    string
	Message string
}

type defaultEntry struct {
	ID    string
	Kind  string
	Segs  []string
	Value any
}

type schemaEntry struct {
	ID      string
	Kind    string
	Path    string
	Keyword string
}

type inventory struct {
	cel      []celRule
	defaults []defaultEntry
	schema   []schemaEntry
}

// unreachableSchema lists the constraints that no object can violate, with
// the reason. They exist to bound the cost of CEL rules, not to reject input.
var unreachableSchema = map[string]string{
	"schema:ClusterStore:spec.allowedNamespaces.from:maxLength": "the enum only allows values shorter than the limit",
	// The affinity and topologySpreadConstraints schemas inlined from
	// k8s.io/api carry +listType=atomic markers. An atomic list rejects no
	// request (the keyword only changes server-side apply merge semantics),
	// so no object can violate these keywords.
	"schema:Worker:spec.runtime.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution:x-kubernetes-list-type":                                                                  "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchExpressions:x-kubernetes-list-type":                                    "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchExpressions[].values:x-kubernetes-list-type":                           "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchFields:x-kubernetes-list-type":                                         "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchFields[].values:x-kubernetes-list-type":                                "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms:x-kubernetes-list-type":                                                 "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchExpressions:x-kubernetes-list-type":                              "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchExpressions[].values:x-kubernetes-list-type":                     "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchFields:x-kubernetes-list-type":                                   "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchFields[].values:x-kubernetes-list-type":                          "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution:x-kubernetes-list-type":                                                                   "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions:x-kubernetes-list-type":                  "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].values:x-kubernetes-list-type":         "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.matchLabelKeys:x-kubernetes-list-type":                                  "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.mismatchLabelKeys:x-kubernetes-list-type":                               "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions:x-kubernetes-list-type":              "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].values:x-kubernetes-list-type":     "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaces:x-kubernetes-list-type":                                      "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution:x-kubernetes-list-type":                                                                    "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions:x-kubernetes-list-type":                                   "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].values:x-kubernetes-list-type":                          "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].matchLabelKeys:x-kubernetes-list-type":                                                   "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].mismatchLabelKeys:x-kubernetes-list-type":                                                "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions:x-kubernetes-list-type":                               "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].values:x-kubernetes-list-type":                      "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaces:x-kubernetes-list-type":                                                       "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution:x-kubernetes-list-type":                                                               "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions:x-kubernetes-list-type":              "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].values:x-kubernetes-list-type":     "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.matchLabelKeys:x-kubernetes-list-type":                              "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.mismatchLabelKeys:x-kubernetes-list-type":                           "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions:x-kubernetes-list-type":          "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].values:x-kubernetes-list-type": "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaces:x-kubernetes-list-type":                                  "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution:x-kubernetes-list-type":                                                                "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions:x-kubernetes-list-type":                               "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].values:x-kubernetes-list-type":                      "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].matchLabelKeys:x-kubernetes-list-type":                                               "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].mismatchLabelKeys:x-kubernetes-list-type":                                            "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions:x-kubernetes-list-type":                           "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].values:x-kubernetes-list-type":                  "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaces:x-kubernetes-list-type":                                                   "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.topologySpreadConstraints[].labelSelector.matchExpressions:x-kubernetes-list-type":                                                                             "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.topologySpreadConstraints[].labelSelector.matchExpressions[].values:x-kubernetes-list-type":                                                                    "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
	"schema:Worker:spec.runtime.topologySpreadConstraints[].matchLabelKeys:x-kubernetes-list-type":                                                                                             "atomic list: the keyword only changes server-side apply merge semantics; no request is rejected",
}

// schemaKeywords are the schema keywords that the table covers. A list
// declared as a map rejects a duplicate key, so it is a constraint as well.
var schemaKeywords = []string{"pattern", "enum", "required", "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties", "x-kubernetes-list-type"}

func (inv *inventory) defaultsOf(kind string) []defaultEntry {
	var out []defaultEntry
	for _, d := range inv.defaults {
		if d.Kind == kind {
			out = append(out, d)
		}
	}
	return out
}

// loadInventory walks the CRD manifests under api/.
func loadInventory(t testing.TB) *inventory {
	t.Helper()
	paths, err := envtest.CRDFiles()
	if err != nil {
		t.Fatal(err)
	}
	inv := &inventory{}
	for _, path := range paths {
		// #nosec G304 -- test reads repository API markdown/YAML file.
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		docs, err := envtest.Documents(data)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(docs) != 1 {
			t.Fatalf("%s: expected one CRD, found %d documents", path, len(docs))
		}
		inv.addCRD(docs[0])
	}
	return inv
}

func (inv *inventory) addCRD(crd *unstructured.Unstructured) {
	kind, _, _ := unstructured.NestedString(crd.Object, "spec", "names", "kind")
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	for _, v := range versions {
		schemaMap, found, _ := unstructured.NestedMap(v.(map[string]any), "schema", "openAPIV3Schema")
		if found {
			inv.node(schemaMap, nil, nil, kind, crd.GetName())
		}
	}
}

func pathOf(segs []string) string {
	var b strings.Builder
	for i, seg := range segs {
		if seg == "[]" {
			b.WriteString("[]")
			continue
		}
		if i > 0 {
			b.WriteString(".")
		}
		b.WriteString(seg)
	}
	if b.Len() == 0 {
		return "(root)"
	}
	return b.String()
}

func (inv *inventory) node(n map[string]any, segs, loc []string, kind, crdName string) {
	if rules, ok := n["x-kubernetes-validations"].([]any); ok {
		count := 0
		for _, r := range inv.cel {
			if r.Kind == kind {
				count++
			}
		}
		for i, r := range rules {
			rm := r.(map[string]any)
			count++
			inv.cel = append(inv.cel, celRule{
				ID: "cel:" + kind + ":" + strconv.Itoa(count), Kind: kind, CRDName: crdName, Path: pathOf(segs),
				Segs: slices.Clone(segs), Loc: slices.Clone(loc), Index: i,
				Rule:    stringField(rm, "rule"),
				Message: stringField(rm, "message"),
			})
		}
	}
	if d, ok := n["default"]; ok {
		inv.defaults = append(inv.defaults, defaultEntry{ID: "default:" + kind + ":" + pathOf(segs), Kind: kind, Segs: slices.Clone(segs), Value: copyValue(d)})
	}
	for _, kw := range schemaKeywords {
		if _, ok := n[kw]; ok {
			inv.schema = append(inv.schema, schemaEntry{ID: "schema:" + kind + ":" + pathOf(segs) + ":" + kw, Kind: kind, Path: pathOf(segs), Keyword: kw})
		}
	}
	properties, _, _ := unstructured.NestedMap(n, "properties")
	keys := make([]string, 0, len(properties))
	for k := range properties {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		inv.node(properties[k].(map[string]any), append(slices.Clone(segs), k), append(slices.Clone(loc), "properties", k), kind, crdName)
	}
	if items, ok := n["items"].(map[string]any); ok {
		inv.node(items, append(slices.Clone(segs), "[]"), append(slices.Clone(loc), "items"), kind, crdName)
	}
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// checkCoverage fails when an inventory entry has no case.
func checkCoverage(t *testing.T, inv *inventory, cases []tableCase) {
	t.Helper()
	var problems []string
	byRule := map[string]int{}
	byMessage := map[string]int{}
	type phaseOf struct {
		kind string
		ph   tablePhase
		name string
	}
	var phases []phaseOf
	for _, tc := range cases {
		phases = append(phases, phaseOf{tc.Kind, tc.tablePhase, tc.Name})
		if tc.Update != nil {
			phases = append(phases, phaseOf{tc.Kind, *tc.Update, tc.Name})
		}
	}
	for _, p := range phases {
		if p.ph.Rule != "" {
			known := false
			for _, s := range inv.schema {
				known = known || s.ID == p.ph.Rule
			}
			if !known {
				problems = append(problems, "case "+p.name+" names unknown rule "+p.ph.Rule)
			}
			if p.ph.Expect == "reject" {
				byRule[p.ph.Rule]++
			}
		}
		if p.ph.Expect == "reject" && p.ph.Message != "" {
			byMessage[ruleKey(p.kind, p.ph.Message)]++
		}
	}
	for _, rule := range inv.cel {
		if byMessage[ruleKey(rule.Kind, rule.Message)] == 0 {
			problems = append(problems, rule.ID+" at "+rule.Path+" has no rejected case")
		}
	}
	for _, s := range inv.schema {
		if byRule[s.ID] == 0 && unreachableSchema[s.ID] == "" {
			problems = append(problems, s.ID+" has no rejected case")
		}
	}
	for _, d := range inv.defaults {
		if len(appliedDefaults[d.ID]) == 0 {
			problems = append(problems, d.ID+" is never read back")
		}
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// TestInstalledCRDShape checks the parts of the CRDs that validation cases
// cannot reach.
func TestInstalledCRDShape(t *testing.T) {
	client, err := apiextensionsclientset.NewForConfig(harness.Config)
	if err != nil {
		t.Fatal(err)
	}
	for plural, want := range map[string]struct {
		kind      string
		shortName string
		scale     bool
	}{
		"clusterstores": {kind: "ClusterStore", shortName: "cstore", scale: false},
		"workers":       {kind: "Worker", shortName: "wk", scale: true},
	} {
		crd, err := client.ApiextensionsV1().CustomResourceDefinitions().Get(t.Context(), plural+".kworkerd.io", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := crd.Annotations["kworkerd.io/spec-version"]; got != "v1alpha1" {
			t.Errorf("%s: annotation kworkerd.io/spec-version is %q, want v1alpha1", plural, got)
		}
		if crd.Spec.Names.Kind != want.kind || !slices.Contains(crd.Spec.Names.ShortNames, want.shortName) {
			t.Errorf("%s: names are %s %v, want kind %s with short name %s", plural, crd.Spec.Names.Kind, crd.Spec.Names.ShortNames, want.kind, want.shortName)
		}
		version := crd.Spec.Versions[0]
		if version.Subresources == nil || version.Subresources.Status == nil {
			t.Errorf("%s: no status subresource", plural)
		}
		if want.scale {
			s := version.Subresources.Scale
			if s == nil || s.SpecReplicasPath != ".spec.runtime.replicas" || s.StatusReplicasPath != ".status.replicas" || s.LabelSelectorPath == nil || *s.LabelSelectorPath != ".status.selector" {
				t.Errorf("%s: scale subresource is not wired to spec.runtime.replicas, status.replicas, and status.selector", plural)
			}
		} else if version.Subresources.Scale != nil {
			t.Errorf("%s: has a scale subresource", plural)
		}
		status, ok := version.Schema.OpenAPIV3Schema.Properties["status"]
		if !ok {
			t.Errorf("%s: the schema has no status", plural)
			continue
		}
		conditions, ok := status.Properties["conditions"]
		if !ok {
			t.Errorf("%s: the status schema has no conditions", plural)
			continue
		}
		if conditions.XListType == nil || *conditions.XListType != "map" || !slices.Equal(conditions.XListMapKeys, []string{"type"}) {
			t.Errorf("%s: status.conditions is not a list of type map keyed by type", plural)
		}
	}
}

// TestTableSensitivity removes every CEL rule in turn and requires that
// every case which the rule rejects is then accepted. A rule without such a
// case is not pinned by the table.
func TestTableSensitivity(t *testing.T) {
	inv := inv(t)
	bases, cases := loadTable(t)
	// A rule is bound by a phase whose rejection names its message. The
	// binding maps the message to the phases, because the update phase of a
	// case must be attempted after the create phase.
	type boundCase struct {
		tc     tableCase
		phase  tablePhase
		update bool
	}
	bound := map[string][]boundCase{}
	for _, tc := range cases {
		if tc.Expect == "reject" && tc.Message != "" {
			key := ruleKey(tc.Kind, tc.Message)
			bound[key] = append(bound[key], boundCase{tc: tc, phase: tc.tablePhase})
		}
		if tc.Update != nil && tc.Update.Expect == "reject" && tc.Update.Message != "" {
			key := ruleKey(tc.Kind, tc.Update.Message)
			bound[key] = append(bound[key], boundCase{tc: tc, phase: *tc.Update, update: true})
		}
	}
	crds := harness.Client.Resource(schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"})
	// A rule written once in Go is emitted once per field that uses its
	// type, with one message. The rules that share a kind and a message
	// are removed together, because the cases are bound to the message.
	var groups [][]celRule
	index := map[string]int{}
	for _, rule := range inv.cel {
		key := ruleKey(rule.Kind, rule.Message)
		if i, ok := index[key]; ok {
			groups[i] = append(groups[i], rule)
			continue
		}
		index[key] = len(groups)
		groups = append(groups, []celRule{rule})
	}
	for _, group := range groups {
		rule := group[0]
		name := rule.ID
		if len(group) > 1 {
			name = fmt.Sprintf("%s (and %d more with the same message)", rule.ID, len(group)-1)
		}
		t.Run(name, func(t *testing.T) {
			pin := bound[ruleKey(rule.Kind, rule.Message)]
			if len(pin) == 0 {
				t.Fatal("no case is bound to this rule")
			}
			// With the rule in place, every bound case must be rejected.
			// Otherwise the case passes for another reason and pins
			// nothing.
			for _, bc := range pin {
				if attemptCase(t, bases, bc.tc, bc.phase, bc.update) {
					t.Fatalf("case %s is accepted although the rule is in place", bc.tc.Name)
				}
			}
			// A rule that is emitted at several paths with one message
			// is covered at each path: removed at one path alone, it
			// must let at least one bound case pass.
			if len(group) > 1 {
				for _, one := range group {
					if err := setRules(t, crds, []celRule{one}, "true"); err != nil {
						t.Fatal(err)
					}
					flipped := false
					for _, bc := range pin {
						flipped = flipped || attemptCase(t, bases, bc.tc, bc.phase, bc.update)
					}
					if err := setRules(t, crds, []celRule{one}, ""); err != nil {
						t.Fatal(err)
					}
					if !flipped {
						t.Fatalf("no case covers the rule at %s alone", one.Path)
					}
				}
			}
			if err := setRules(t, crds, group, "true"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := setRules(t, crds, group, ""); err != nil {
					t.Errorf("restoring the rule: %v", err)
					return
				}
				// The restored rule must be in effect before the next
				// test runs.
				deadline := time.Now().Add(15 * time.Second)
				for {
					accepted := false
					for _, bc := range pin {
						accepted = accepted || attemptCase(t, bases, bc.tc, bc.phase, bc.update)
					}
					if !accepted {
						return
					}
					if time.Now().After(deadline) {
						t.Errorf("the restored rule did not take effect again: %s", rule.Message)
						return
					}
					time.Sleep(250 * time.Millisecond)
				}
			})
			deadline := time.Now().Add(15 * time.Second)
			for {
				var stillRejected []string
				for _, bc := range pin {
					if !attemptCase(t, bases, bc.tc, bc.phase, bc.update) {
						stillRejected = append(stillRejected, bc.tc.Name)
					}
				}
				if len(stillRejected) == 0 {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("removing the rule did not make these cases pass: %s (%s)", strings.Join(stillRejected, ", "), rule.Message)
				}
				time.Sleep(250 * time.Millisecond)
			}
		})
	}
}

// ruleKey identifies a rule by its kind and message.
func ruleKey(kind, message string) string {
	return kind + "|" + normalize(message)
}

// setRule replaces the text of one CEL rule of the installed CRD. The CRD
// is read again on every attempt, so that a concurrent change is no
// conflict. It uses the background context, because it also restores a
// rule while the test is being cleaned up.
// setRules sets the text of each rule of one CRD in one update. An empty
// text restores the rule that the CRD held when the inventory was read.
func setRules(t *testing.T, crds dynamic.ResourceInterface, rules []celRule, text string) error {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		crd, err := crds.Get(context.Background(), rules[0].CRDName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		for _, rule := range rules {
			ruleText := text
			if ruleText == "" {
				ruleText = rule.Rule
			}
			if err := setPath(crd.Object, ruleLocation(rule), ruleText); err != nil {
				return err
			}
		}
		if _, err := crds.Update(context.Background(), crd, metav1.UpdateOptions{}); err == nil || !apierrors.IsConflict(err) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("updating %s: %w", rules[0].CRDName, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// ruleLocation is the path of the rule inside its CRD object. Both CRDs have
// one version, at index 0.
func ruleLocation(rule celRule) []string {
	segs := []string{"spec", "versions", "0", "schema", "openAPIV3Schema"}
	segs = append(segs, rule.Loc...)
	return append(segs, "x-kubernetes-validations", strconv.Itoa(rule.Index), "rule")
}

// attemptCase runs the create phase of a case and, when asked, the update
// phase bound to the rule. It reports whether the last request was accepted.
// It uses the background context, because it also runs while the test is
// being cleaned up.
func attemptCase(t *testing.T, bases map[string]map[string]any, tc tableCase, ph tablePhase, update bool) bool {
	t.Helper()
	obj, err := buildObject(bases[tc.Base], tc.tablePhase, tc.Repeat)
	if err != nil {
		t.Fatal(err)
	}
	if !tc.KeepName {
		obj.SetName(envtest.UniqueName("s"))
	}
	ctx := context.Background()
	if tc.Kind != "ClusterStore" {
		// The namespace is created here rather than through the harness,
		// because the harness uses the context of the test, which is
		// cancelled before the cleanup that also runs this function.
		ns := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": envtest.UniqueName("s")},
		}}
		if _, err := harness.Client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Create(ctx, ns, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = harness.Client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Delete(ctx, ns.GetName(), metav1.DeleteOptions{})
		}()
		obj.SetNamespace(ns.GetName())
	}
	status := map[string]any(nil)
	if tc.Via == "status" {
		status = copyMap(obj.Object["status"].(map[string]any))
	}
	unstructured.RemoveNestedField(obj.Object, "status")
	client, err := harness.ResourceFor(obj)
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.Create(ctx, obj, metav1.CreateOptions{})
	if err != nil {
		return false
	}
	defer func() { _ = client.Delete(ctx, created.GetName(), metav1.DeleteOptions{}) }()
	if tc.Via == "status" {
		// The case writes its status before it updates the object.
		created.Object["status"] = status
		created, err = client.UpdateStatus(ctx, created, metav1.UpdateOptions{})
		if err != nil && !update {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !update {
		return true
	}
	if err := applyPhase(created.Object, ph); err != nil {
		t.Fatal(err)
	}
	_, err = client.Update(ctx, created, metav1.UpdateOptions{})
	return err == nil
}
