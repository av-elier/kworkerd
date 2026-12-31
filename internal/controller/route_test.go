package controller

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

func TestGeneratedHostnameAndCanonicalURL(t *testing.T) {
	name50 := "a" + strings.Repeat("b", 48) + "c"
	domain189 := strings.Repeat("a", 62) + "." + strings.Repeat("b", 62) + "." + strings.Repeat("c", 51) + ".example.com"
	h := generatedRouteHostname("prod-ns", name50, domain189)
	label, rest, ok := strings.Cut(h, ".")
	if !ok || rest != domain189 {
		t.Fatalf("unexpected hostname %q", h)
	}
	if len(label) != 63 {
		t.Fatalf("label len = %d, want 63 (%q)", len(label), label)
	}
	if len(h) != 253 {
		t.Fatalf("fqdn len = %d, want 253 (%q)", len(h), h)
	}
	// Deterministic and namespace-separated.
	h2 := generatedRouteHostname("staging-ns", name50, domain189)
	if h == h2 {
		t.Fatalf("different namespaces produced identical hostname %q", h)
	}
	if got := canonicalRouteURL("https", "app.example.com", "/"); got != "https://app.example.com" {
		t.Errorf("root URL = %q", got)
	}
	if got := canonicalRouteURL("http", "app.example.com", "/api/v1"); got != "http://app.example.com/api/v1" {
		t.Errorf("prefix URL = %q", got)
	}
}

func TestResolveRouteAllowlistsAndDefaults(t *testing.T) {
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "hello"},
		Spec:       v1alpha1.WorkerSpec{Route: &v1alpha1.WorkerRoute{}},
	}
	// Missing default domain fails closed.
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main"}); cond == nil || cond.Reason != ReasonInvalidResources {
		t.Fatalf("missing domain = %+v, want InvalidResources", cond)
	}
	// Missing default gateway fails closed.
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultRouteDomain: "workers.example.com"}); cond == nil || cond.Reason != ReasonInvalidResources {
		t.Fatalf("missing gateway = %+v, want InvalidResources", cond)
	}
	// Defaults resolve cleanly.
	res, cond := resolveRoute(worker, RuntimeOptions{
		DefaultGateway:            "gw/main",
		DefaultGatewaySectionName: "https",
		DefaultRouteDomain:        "workers.example.com",
	})
	if cond != nil {
		t.Fatalf("unexpected condition: %+v", cond)
	}
	if !strings.HasPrefix(res.hostnames[0], "hello-") || !strings.HasSuffix(res.hostnames[0], ".workers.example.com") {
		t.Fatalf("generated hostname = %q", res.hostnames[0])
	}
	if res.url != "https://"+res.hostnames[0] || res.parentRefs[0].gatewayKey() != "gw/main" || res.parentRefs[0].sectionName != "https" {
		t.Fatalf("resolved = %+v", res)
	}
	// Strict subdomain under --default-route-domain rejects apex and sibling.
	worker.Spec.Route.Hostnames = []string{"workers.example.com"}
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", DefaultRouteDomain: "workers.example.com"}); cond == nil || cond.Reason != ReasonRouteDomainNotAllowed {
		t.Fatalf("apex under default-route-domain = %+v, want RouteDomainNotAllowed", cond)
	}
	worker.Spec.Route.Hostnames = []string{"evil-workers.example.com"}
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", DefaultRouteDomain: "workers.example.com"}); cond == nil || cond.Reason != ReasonRouteDomainNotAllowed {
		t.Fatalf("label-boundary bypass = %+v, want RouteDomainNotAllowed", cond)
	}
	// Explicit apex allowed when listed in --allowed-route-domains.
	worker.Spec.Route.Hostnames = []string{"example.com"}
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", AllowedRouteDomains: "example.com"}); cond != nil {
		t.Fatalf("explicit apex rejected: %+v", cond)
	}
	// Hostnames outside --allowed-route-domains (including label-boundary suffix spoofs) fail closed.
	for _, disallowed := range []string{"other.net", "evil-example.com"} {
		worker.Spec.Route.Hostnames = []string{disallowed}
		if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", AllowedRouteDomains: "example.com"}); cond == nil || cond.Reason != ReasonRouteDomainNotAllowed {
			t.Fatalf("disallowed hostname %q = %+v, want RouteDomainNotAllowed", disallowed, cond)
		}
	}
	worker.Spec.Route.Hostnames = []string{"example.com"}
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", AllowedRouteDomains: "apps.example.com"}); cond == nil || cond.Reason != ReasonRouteDomainNotAllowed {
		t.Fatalf("apex against subdomain allowlist = %+v, want RouteDomainNotAllowed", cond)
	}
	worker.Spec.Route.Hostnames = []string{"sub.apps.example.com"}
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", AllowedRouteDomains: "apps.example.com"}); cond != nil {
		t.Fatalf("subdomain of allowlist rejected: %+v", cond)
	}
	// Cross-namespace parentRef refused unless allowed or default gateway.
	worker.Spec.Route.Hostnames = []string{"app.example.com"}
	worker.Spec.Route.ParentRefs = []v1alpha1.RouteParentRef{{Name: "other", Namespace: ptr.To("team-b")}}
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", AllowedRouteDomains: "example.com"}); cond == nil || cond.Reason != ReasonRouteParentNotAllowed {
		t.Fatalf("cross-ns gateway = %+v, want RouteParentNotAllowed", cond)
	}
	// Same-namespace parentRef allowed when --allowed-route-gateways unset.
	worker.Spec.Route.ParentRefs = []v1alpha1.RouteParentRef{{Name: "local"}}
	if _, cond := resolveRoute(worker, RuntimeOptions{DefaultGateway: "gw/main", AllowedRouteDomains: "example.com"}); cond != nil {
		t.Fatalf("same-ns gateway rejected: %+v", cond)
	}
	// Explicit --allowed-route-gateways rejects even same-ns if omitted.
	if _, cond := resolveRoute(worker, RuntimeOptions{AllowedRouteDomains: "example.com", AllowedRouteGateways: "gw/main"}); cond == nil || cond.Reason != ReasonRouteParentNotAllowed {
		t.Fatalf("unlisted same-ns gateway = %+v, want RouteParentNotAllowed", cond)
	}
}

func TestConflictPrecedenceAndDeriveReadyWithRoute(t *testing.T) {
	p1 := resolvedParentRef{namespace: "gw", name: "shared", sectionName: "https"}
	pAll := resolvedParentRef{namespace: "gw", name: "shared"}
	pHTTP := resolvedParentRef{namespace: "gw", name: "shared", sectionName: "http"}

	// Different prefixes coexist (Gateway API longest-prefix precedence).
	if routeClaimsConflict(p1, "app.example.com", "/", p1, "app.example.com", "/api") {
		t.Error("/ and /api must coexist")
	}
	// Disjoint sectionNames do not overlap.
	if routeClaimsConflict(p1, "app.example.com", "/", pHTTP, "app.example.com", "/") {
		t.Error("https and http listeners must not overlap")
	}
	// Empty sectionName overlaps named listener.
	if !routeClaimsConflict(p1, "app.example.com", "/", pAll, "app.example.com", "/") {
		t.Error("empty sectionName must overlap https")
	}

	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	older := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "z", Name: "w1", CreationTimestamp: metav1.NewTime(t0)}}
	newer := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "w2", CreationTimestamp: metav1.NewTime(t0.Add(time.Second))}}
	if !workerPrecedes(older, newer) || workerPrecedes(newer, older) {
		t.Error("oldest creationTimestamp must win")
	}
	sameA := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "w1", CreationTimestamp: metav1.NewTime(t0)}}
	sameB := &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "w1", CreationTimestamp: metav1.NewTime(t0)}}
	if !workerPrecedes(sameA, sameB) {
		t.Error("ns/name tie-break failed")
	}

	// Priority order: StoreReady -> ClusterKeyReady -> InputsReady -> FleetAvailable -> RouteReady -> Unknown/Reconciling.
	okStore := NewCondition(CondStoreReady, True, "", "")
	badStore := NewCondition(CondStoreReady, False, ReasonStoreNotFound, "no store")
	okKey := NewCondition(CondClusterKeyReady, True, "", "")
	badKey := NewCondition(CondClusterKeyReady, False, ReasonClusterKeyMissing, "no key")
	badInputs := NewCondition(CondInputsReady, False, ReasonReferenceNotFound, "no secret")
	okFleet := NewCondition(CondFleetAvailable, True, "", "ok")
	badFleet := NewCondition(CondFleetAvailable, False, ReasonWorkerdCrashLoop, "crash")
	okRoute := NewCondition(CondRouteReady, True, "", "accepted")
	badRoute := NewCondition(CondRouteReady, False, ReasonRouteHostConflict, "conflict")
	pendRoute := NewCondition(CondRouteReady, Unknown, ReasonReconciling, "waiting")

	if got := deriveReadyWithRoute(badStore, okKey, &badInputs, &badFleet, &badRoute); got.Reason != ReasonStoreNotFound {
		t.Errorf("store must dominate: %+v", got)
	}
	if got := deriveReadyWithRoute(okStore, badKey, &badInputs, &badFleet, &badRoute); got.Reason != ReasonClusterKeyMissing {
		t.Errorf("key must dominate: %+v", got)
	}
	if got := deriveReadyWithRoute(okStore, okKey, &badInputs, &badFleet, &badRoute); got.Reason != ReasonReferenceNotFound {
		t.Errorf("inputs must dominate: %+v", got)
	}
	if got := deriveReadyWithRoute(okStore, okKey, nil, &badFleet, &badRoute); got.Reason != ReasonWorkerdCrashLoop {
		t.Errorf("fleet must dominate route: %+v", got)
	}
	if got := deriveReadyWithRoute(okStore, okKey, nil, &okFleet, &badRoute); got.Status != False || got.Reason != ReasonRouteHostConflict {
		t.Errorf("bad route must surface when fleet ok: %+v", got)
	}
	if got := deriveReadyWithRoute(okStore, okKey, nil, &okFleet, &pendRoute); got.Status != Unknown || got.Reason != ReasonReconciling {
		t.Errorf("pending route must surface when fleet ok: %+v", got)
	}
	if got := deriveReadyWithRoute(okStore, okKey, nil, &okFleet, &okRoute); got.Status != True {
		t.Errorf("both true must yield Ready=True: %+v", got)
	}
	if got := deriveReadyWithRoute(okStore, okKey, nil, nil, &okRoute); got.Status != Unknown || got.Reason != ReasonReconciling {
		t.Errorf("nil fleet must remain Unknown/Reconciling: %+v", got)
	}
}

func TestStripHTTPRouteAndPredicate(t *testing.T) {
	raw := newHTTPRouteUnstructured()
	raw.SetNamespace("ns")
	raw.SetName("r1")
	raw.SetUID("u1")
	raw.SetResourceVersion("10")
	raw.SetCreationTimestamp(metav1.NewTime(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)))
	raw.SetAnnotations(map[string]string{"secret": "drop-me"})
	raw.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "x"}})
	raw.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Worker", Name: "w1", UID: "wuid", Controller: ptr.To(true)}})
	raw.Object["spec"] = map[string]any{
		"parentRefs": []any{map[string]any{"name": "gw"}},
		"hostnames":  []any{"a.example.com"},
		"rules": []any{
			map[string]any{
				"matches":     []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/api"}}},
				"filters":     []any{map[string]any{"type": "RequestHeaderModifier"}},
				"backendRefs": []any{map[string]any{"name": "svc", "port": int64(80)}},
			},
		},
	}
	raw.Object["status"] = map[string]any{"parents": []any{map[string]any{"controllerName": "example.com/gw"}}}

	strippedAny, err := stripHTTPRoute(raw)
	if err != nil {
		t.Fatal(err)
	}
	stripped := strippedAny.(*unstructured.Unstructured)
	if len(stripped.GetAnnotations()) != 0 || len(stripped.GetManagedFields()) != 0 {
		t.Fatalf("annotations/managedFields not stripped: %+v", stripped)
	}
	if len(stripped.GetOwnerReferences()) != 1 || stripped.GetCreationTimestamp().Time.IsZero() {
		t.Fatalf("ownerReferences or creationTimestamp dropped: %+v", stripped)
	}
	rules, _, _ := unstructured.NestedSlice(stripped.Object, "spec", "rules")
	rule0 := rules[0].(map[string]any)
	if _, hasFilters := rule0["filters"]; hasFilters {
		t.Fatal("filters not stripped")
	}
	if _, hasBackends := rule0["backendRefs"]; hasBackends {
		t.Fatal("backendRefs not stripped")
	}
	if parents, found, _ := unstructured.NestedSlice(stripped.Object, "status", "parents"); !found || len(parents) != 1 {
		t.Fatalf("status.parents dropped: %+v", stripped.Object["status"])
	}

	evicted := false
	pred := httpRouteChangedPredicate(func(ns, workerName, kind, objName string) {
		evicted = ns == "ns" && workerName == "w1" && kind == RouteKind && objName == "r1"
	})
	if pred.Create(event.TypedCreateEvent[*unstructured.Unstructured]{Object: stripped, IsInInitialList: true}) {
		t.Error("initial list replay must be filtered")
	}
	foreignOld := stripped.DeepCopy()
	foreignOld.SetOwnerReferences(nil)
	foreignNew := foreignOld.DeepCopy()
	foreignNew.SetResourceVersion("11")
	foreignNew.Object["status"] = map[string]any{"parents": []any{map[string]any{"controllerName": "changed"}}}
	if pred.Update(event.TypedUpdateEvent[*unstructured.Unstructured]{ObjectOld: foreignOld, ObjectNew: foreignNew}) {
		t.Error("foreign status-only update must be filtered")
	}
	ownedNew := stripped.DeepCopy()
	ownedNew.SetResourceVersion("11")
	ownedNew.Object["status"] = map[string]any{"parents": []any{map[string]any{"controllerName": "changed"}}}
	if !pred.Update(event.TypedUpdateEvent[*unstructured.Unstructured]{ObjectOld: stripped, ObjectNew: ownedNew}) {
		t.Error("owned status.parents update must wake Worker")
	}
	if !equality.Semantic.DeepEqual(foreignOld.Object["spec"], foreignNew.Object["spec"]) {
		t.Fatal("test setup mutated spec")
	}
	pred.Delete(event.TypedDeleteEvent[*unstructured.Unstructured]{Object: stripped})
	if !evicted {
		t.Error("delete of owned HTTPRoute did not evict memo")
	}
}

func TestEvaluateRouteStatusMultiParent(t *testing.T) {
	resolved := resolvedRoute{
		parentRefs: []resolvedParentRef{
			{namespace: "ns", name: "gw1"},
			{namespace: "gw-sys", name: "gw2", sectionName: "https"},
		},
	}
	live := newHTTPRouteUnstructured()
	live.SetNamespace("ns")
	// Pending with no status.
	if c := evaluateRouteStatus(live, resolved); c.Status != Unknown || c.Reason != ReasonReconciling {
		t.Fatalf("empty status = %+v", c)
	}
	// Only one parent accepted -> still Unknown.
	live.Object["status"] = map[string]any{
		"parents": []any{
			map[string]any{
				"parentRef":  map[string]any{"name": "gw1"},
				"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}},
			},
		},
	}
	if c := evaluateRouteStatus(live, resolved); c.Status != Unknown {
		t.Fatalf("partial accept = %+v", c)
	}
	// Second parent rejected -> False/RouteRejected.
	live.Object["status"] = map[string]any{
		"parents": []any{
			map[string]any{
				"parentRef":  map[string]any{"name": "gw1"},
				"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}},
			},
			map[string]any{
				"parentRef":  map[string]any{"name": "gw2", "namespace": "gw-sys", "sectionName": "https"},
				"conditions": []any{map[string]any{"type": "Accepted", "status": "False", "reason": "NotAllowedByListeners", "message": "ns denied"}},
			},
		},
	}
	if c := evaluateRouteStatus(live, resolved); c.Status != False || c.Reason != ReasonRouteRejected || !strings.Contains(c.Message, "NotAllowedByListeners") {
		t.Fatalf("rejected = %+v", c)
	}
	// Both accepted -> True.
	live.Object["status"] = map[string]any{
		"parents": []any{
			map[string]any{
				"parentRef":  map[string]any{"name": "gw1"},
				"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}, map[string]any{"type": "ResolvedRefs", "status": "True"}},
			},
			map[string]any{
				"parentRef":  map[string]any{"name": "gw2", "namespace": "gw-sys", "sectionName": "https"},
				"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}},
			},
		},
	}
	if c := evaluateRouteStatus(live, resolved); c.Status != True {
		t.Fatalf("both accepted = %+v", c)
	}
}

func TestStripHTTPRoutePreservesPathlessMatches(t *testing.T) {
	raw := newHTTPRouteUnstructured()
	raw.SetNamespace("ns")
	raw.SetName("header-plus-api")
	raw.Object["spec"] = map[string]any{
		"parentRefs": []any{map[string]any{"name": "gw"}},
		"hostnames":  []any{"app.example.com"},
		"rules": []any{
			map[string]any{
				"matches": []any{
					map[string]any{"headers": []any{map[string]any{"name": "x-canary", "value": "1"}}},
					map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/api"}},
				},
			},
			map[string]any{
				"backendRefs": []any{map[string]any{"name": "fallback", "port": int64(80)}},
			},
		},
	}
	strippedAny, err := stripHTTPRoute(raw)
	if err != nil {
		t.Fatal(err)
	}
	stripped := strippedAny.(*unstructured.Unstructured)
	_, _, prefixes := extractHTTPRouteClaims(stripped)
	want := []string{"/", "/api", "/"}
	if !equality.Semantic.DeepEqual(prefixes, want) {
		t.Fatalf("prefixes after stripHTTPRoute = %v, want %v", prefixes, want)
	}
}

func TestCheckRouteConflictsStaleUIDFailsClosed(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "ns",
			Name:              "older-w",
			UID:               "uid-older",
			CreationTimestamp: metav1.NewTime(t0),
		},
		Spec: v1alpha1.WorkerSpec{Route: &v1alpha1.WorkerRoute{Hostnames: []string{"app.example.com"}}},
	}
	recreatedSibling := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "ns",
			Name:              "sibling-w",
			UID:               "uid-new",
			CreationTimestamp: metav1.NewTime(t0.Add(time.Minute)),
		},
		Spec: v1alpha1.WorkerSpec{Route: &v1alpha1.WorkerRoute{Hostnames: []string{"other.example.com"}}},
	}
	staleRoute := newHTTPRouteUnstructured()
	staleRoute.SetNamespace("ns")
	staleRoute.SetName("sibling-w")
	staleRoute.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: v1alpha1.GroupVersion.String(),
		Kind:       "Worker",
		Name:       "sibling-w",
		UID:        "uid-predecessor",
		Controller: ptr.To(true),
	}})
	staleRoute.Object["spec"] = map[string]any{
		"parentRefs": []any{map[string]any{"name": "gw", "namespace": "gw-ns"}},
		"hostnames":  []any{"app.example.com"},
		"rules":      []any{map[string]any{"matches": []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/"}}}}},
	}
	fc := fake.NewClientBuilder().
		WithScheme(scheme).
		WithIndex(&v1alpha1.Worker{}, RouteHostIndex, func(obj ctrlclient.Object) []string {
			return workerRouteIndexKeys(obj.(*v1alpha1.Worker), "")
		}).
		WithObjects(worker, recreatedSibling, staleRoute).
		Build()
	r := &WorkerReconciler{client: fc, direct: fc}
	resolved := resolvedRoute{
		hostnames:  []string{"app.example.com"},
		parentRefs: []resolvedParentRef{{namespace: "gw-ns", name: "gw"}},
		pathPrefix: "/",
	}
	cond, err := r.checkRouteConflicts(t.Context(), worker, resolved)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cond == nil || cond.Reason != ReasonRouteHostConflict || !strings.Contains(cond.Message, "foreign HTTPRoute") {
		t.Fatalf("stale-UID conflict = %+v, want RouteHostConflict citing foreign HTTPRoute", cond)
	}
}

func TestRouteHandlersEnqueueOldAndNewHostnamesOnUpdate(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	wOld := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "waiter-old"},
		Spec:       v1alpha1.WorkerSpec{Route: &v1alpha1.WorkerRoute{Hostnames: []string{"old.example.com"}}},
	}
	wNew := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "waiter-new"},
		Spec:       v1alpha1.WorkerSpec{Route: &v1alpha1.WorkerRoute{Hostnames: []string{"new.example.com"}}},
	}
	mover := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "mover"},
		Spec:       v1alpha1.WorkerSpec{Route: &v1alpha1.WorkerRoute{Hostnames: []string{"old.example.com"}}},
	}
	fc := fake.NewClientBuilder().
		WithScheme(scheme).
		WithIndex(&v1alpha1.Worker{}, RouteHostIndex, func(obj ctrlclient.Object) []string {
			return workerRouteIndexKeys(obj.(*v1alpha1.Worker), "")
		}).
		WithObjects(wOld, wNew, mover).
		Build()

	drain := func(q workqueue.TypedRateLimitingInterface[reconcile.Request]) map[types.NamespacedName]bool {
		got := map[types.NamespacedName]bool{}
		for q.Len() > 0 {
			item, _ := q.Get()
			got[item.NamespacedName] = true
			q.Done(item)
		}
		return got
	}

	// 1. HTTPRoute Update moving from old.example.com -> new.example.com wakes both.
	rOld := newHTTPRouteUnstructured()
	rOld.SetNamespace("ns")
	rOld.SetName("foreign")
	rOld.Object["spec"] = map[string]any{"hostnames": []any{"old.example.com"}}
	rNew := rOld.DeepCopy()
	rNew.Object["spec"] = map[string]any{"hostnames": []any{"new.example.com"}}
	q1 := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer q1.ShutDown()
	httpRouteToWorkers(fc).Update(t.Context(), event.TypedUpdateEvent[*unstructured.Unstructured]{ObjectOld: rOld, ObjectNew: rNew}, q1)
	got1 := drain(q1)
	if !got1[types.NamespacedName{Namespace: "ns", Name: "waiter-old"}] || !got1[types.NamespacedName{Namespace: "ns", Name: "waiter-new"}] {
		t.Fatalf("httpRouteToWorkers Update enqueued %v, want waiter-old and waiter-new", got1)
	}

	// 2. Sibling Worker Update moving from old.example.com -> new.example.com wakes both siblings.
	moverNew := mover.DeepCopy()
	moverNew.Spec.Route = &v1alpha1.WorkerRoute{Hostnames: []string{"new.example.com"}}
	q2 := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer q2.ShutDown()
	routeWorkerToSiblings(fc, "").Update(t.Context(), event.TypedUpdateEvent[ctrlclient.Object]{ObjectOld: mover, ObjectNew: moverNew}, q2)
	got2 := drain(q2)
	if !got2[types.NamespacedName{Namespace: "ns", Name: "waiter-old"}] || !got2[types.NamespacedName{Namespace: "ns", Name: "waiter-new"}] || got2[types.NamespacedName{Namespace: "ns", Name: "mover"}] {
		t.Fatalf("routeWorkerToSiblings Update enqueued %v, want waiter-old and waiter-new (not mover)", got2)
	}
}
