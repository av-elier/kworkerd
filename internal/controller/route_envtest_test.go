package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

func httpRouteObjGVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: controller.RouteGroup, Version: controller.RouteVersion, Kind: controller.RouteKind}
}

func routeReadyMetricExists(t *testing.T, ns, name string) (float64, bool) {
	t.Helper()
	mfs, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "kworkerd_worker_route_ready" {
			continue
		}
		for _, m := range mf.GetMetric() {
			var gotNS, gotName string
			for _, lp := range m.GetLabel() {
				switch lp.GetName() {
				case "namespace":
					gotNS = lp.GetValue()
				case "worker":
					gotName = lp.GetValue()
				}
			}
			if gotNS == ns && gotName == name {
				return m.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

// TestRouteFailClosedPostStartupInstallAndLifecycle runs on a dedicated
// envtest control plane so Gateway API CRDs are absent initially and installed
// after manager/discovery initialization without polluting package harness.
func TestRouteFailClosedPostStartupInstallAndLifecycle(t *testing.T) {
	h := envtest.Start(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(h.Config)
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "route-store"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://route-store"},
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	// Mark store Ready so Worker reaches reconcileFleet.
	sBase := store.DeepCopy()
	controller.SetCondition(&store.Status.Conditions, controller.NewCondition(controller.CondReady, controller.True, "", "ready"), 1, time.Now().UTC())
	store.Status.Phase = ptr.To(controller.PhaseReady)
	if err := c.Status().Patch(t.Context(), store, ctrlclient.MergeFrom(sBase)); err != nil {
		t.Fatal(err)
	}

	rec := &fakeRecorder{}
	opts := controller.RuntimeOptions{
		WorkerdImage:       "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("a", 64),
		StagerImage:        "ghcr.io/av-elier/kworkerd-stager@sha256:" + strings.Repeat("b", 64),
		SystemNamespace:    "kworkerd-controller",
		DefaultGateway:     "gateway-system/shared",
		DefaultRouteDomain: "workers.example.com",
		DefaultRouteScheme: "https",
	}
	r := controller.NewWorkerReconciler(c, c, nil, controller.ProjectionOptions{Interval: 60 * time.Second}, opts)
	r.SetRecorder(rec)
	r.SetDiscoveryClient(dc)
	now := time.Now().UTC()
	r.SetClock(func() time.Time { return now })

	// 1. Without Gateway API CRDs: fail closed with GatewayAPINotInstalled and requeue.
	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "r-a-main"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Runtime: &v1alpha1.WorkerRuntime{
				Replicas:      ptr.To[int32](0),
				NetworkPolicy: &v1alpha1.NetworkPolicy{HTTPIngressFrom: []v1alpha1.IngressPeer{}},
			},
			Route: &v1alpha1.WorkerRoute{
				Hostnames:  []string{"app.workers.example.com"},
				PathPrefix: ptr.To("/"),
			},
		},
	}
	if err := c.Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
	if err != nil {
		t.Fatalf("absent CRD reconcile err: %v", err)
	}
	if res.RequeueAfter != 60*time.Second {
		t.Fatalf("absent CRD RequeueAfter = %s, want 60s", res.RequeueAfter)
	}
	got := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), got); err != nil {
		t.Fatal(err)
	}
	if rc := controller.FindCondition(got.Status.Conditions, controller.CondRouteReady); rc == nil || rc.Status != controller.False || rc.Reason != controller.ReasonGatewayAPINotInstalled {
		t.Fatalf("absent CRD RouteReady = %+v, want False/GatewayAPINotInstalled", rc)
	}
	if got.Status.URL != nil {
		t.Fatalf("absent CRD wrote status.url = %v", *got.Status.URL)
	}

	// 2. Install Gateway API v1.7.1 core CRDs post-startup and advance clock past
	// discovery TTL (15s) to prove direct discovery bypasses negative caching and
	// DynamicRESTMapper refreshes on miss.
	if _, err := h.ApplyFile(t.Context(), "test/fixtures/gateway-api/gw-core-v1.7.1.yaml"); err != nil {
		t.Fatalf("installing Gateway API CRDs: %v", err)
	}
	now = now.Add(20 * time.Second)
	deadline := time.Now().Add(15 * time.Second)
	var applied bool
	for time.Now().Before(deadline) {
		now = now.Add(20 * time.Second)
		res, err = r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err != nil {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		rt := &unstructured.Unstructured{}
		rt.SetGroupVersionKind(httpRouteObjGVK())
		if gerr := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), rt); gerr == nil {
			applied = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !applied {
		t.Fatal("HTTPRoute was not created after installing Gateway API CRDs post-startup")
	}
	// Verify RouteIngressBlocked warning emitted once per generation for [].
	if rec.count(controller.EventReasonRouteIngressBlocked) != 1 {
		t.Fatalf("RouteIngressBlocked count = %d, want 1", rec.count(controller.EventReasonRouteIngressBlocked))
	}
	// Re-reconcile steady state: no duplicate warning, status.url set, replicas: 0 stays Suspended.
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
		t.Fatal(err)
	}
	if rec.count(controller.EventReasonRouteIngressBlocked) != 1 {
		t.Fatalf("RouteIngressBlocked repeated on steady state: %d", rec.count(controller.EventReasonRouteIngressBlocked))
	}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), got); err != nil {
		t.Fatal(err)
	}
	if got.Status.URL == nil || *got.Status.URL != "https://app.workers.example.com" {
		t.Fatalf("status.url = %v, want https://app.workers.example.com", got.Status.URL)
	}
	if got.Status.Phase == nil || *got.Status.Phase != controller.PhaseSuspended {
		t.Fatalf("replicas=0 phase = %v, want Suspended", got.Status.Phase)
	}
	if val, ok := routeReadyMetricExists(t, ns, w.Name); !ok || val != 0 {
		t.Fatalf("kworkerd_worker_route_ready = (%v, %v), want (0, true)", val, ok)
	}

	// 3. Different pathPrefix (/api) on the same Gateway + hostname COEXISTS.
	apiWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "r-api"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)},
			Route: &v1alpha1.WorkerRoute{
				Hostnames:  []string{"app.workers.example.com"},
				PathPrefix: ptr.To("/api"),
			},
		},
	}
	if err := c.Create(t.Context(), apiWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(apiWorker)}); err != nil {
		t.Fatal(err)
	}
	apiRT := &unstructured.Unstructured{}
	apiRT.SetGroupVersionKind(httpRouteObjGVK())
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(apiWorker), apiRT); err != nil {
		t.Fatalf("/api route should coexist with /, got error: %v", err)
	}

	// 4. Newer Worker claiming the exact same (gateway, hostname, "/") fails closed
	// with RouteHostConflict and creates no HTTPRoute.
	dupWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "r-z-dup"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)},
			Route: &v1alpha1.WorkerRoute{
				Hostnames:  []string{"app.workers.example.com"},
				PathPrefix: ptr.To("/"),
			},
		},
	}
	if err := c.Create(t.Context(), dupWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(dupWorker)}); err != nil {
		t.Fatal(err)
	}
	gotDup := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(dupWorker), gotDup); err != nil {
		t.Fatal(err)
	}
	if rc := controller.FindCondition(gotDup.Status.Conditions, controller.CondRouteReady); rc == nil || rc.Status != controller.False || rc.Reason != controller.ReasonRouteHostConflict {
		t.Fatalf("duplicate Worker RouteReady = %+v, want False/RouteHostConflict", rc)
	}

	// 5. Foreign HTTPRoute claiming an explicit hostname blocks even a sole Worker.
	foreignRT := &unstructured.Unstructured{}
	foreignRT.SetGroupVersionKind(httpRouteObjGVK())
	foreignRT.SetNamespace(ns)
	foreignRT.SetName("preexisting-foreign")
	foreignRT.Object["spec"] = map[string]any{
		"parentRefs": []any{map[string]any{"group": controller.RouteGroup, "kind": "Gateway", "name": "shared", "namespace": "gateway-system"}},
		"hostnames":  []any{"taken.workers.example.com"},
		"rules": []any{map[string]any{
			"matches": []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/"}}},
		}},
	}
	if err := c.Create(t.Context(), foreignRT); err != nil {
		t.Fatal(err)
	}
	takenWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "r-taken"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)},
			Route:   &v1alpha1.WorkerRoute{Hostnames: []string{"taken.workers.example.com"}},
		},
	}
	if err := c.Create(t.Context(), takenWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(takenWorker)}); err != nil {
		t.Fatal(err)
	}
	gotTaken := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(takenWorker), gotTaken); err != nil {
		t.Fatal(err)
	}
	if rc := controller.FindCondition(gotTaken.Status.Conditions, controller.CondRouteReady); rc == nil || rc.Reason != controller.ReasonRouteHostConflict {
		t.Fatalf("foreign HTTPRoute collision = %+v, want RouteHostConflict", rc)
	}

	// 6. Foreign object under Worker's own HTTPRoute name reports ForeignObject on
	// CondRouteReady (never corrupting CondFleetAvailable).
	ownForeign := &unstructured.Unstructured{}
	ownForeign.SetGroupVersionKind(httpRouteObjGVK())
	ownForeign.SetNamespace(ns)
	ownForeign.SetName("r-own-foreign")
	ownForeign.Object["spec"] = map[string]any{
		"parentRefs": []any{map[string]any{"name": "other-gw"}},
		"hostnames":  []any{"unrelated.workers.example.com"},
	}
	if err := c.Create(t.Context(), ownForeign); err != nil {
		t.Fatal(err)
	}
	ofWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "r-own-foreign"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)},
			Route:   &v1alpha1.WorkerRoute{Hostnames: []string{"ownforeign.workers.example.com"}},
		},
	}
	if err := c.Create(t.Context(), ofWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(ofWorker)}); err != nil {
		t.Fatal(err)
	}
	gotOF := &v1alpha1.Worker{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(ofWorker), gotOF); err != nil {
		t.Fatal(err)
	}
	if rc := controller.FindCondition(gotOF.Status.Conditions, controller.CondRouteReady); rc == nil || rc.Reason != controller.ReasonForeignObject {
		t.Fatalf("own foreign HTTPRoute RouteReady = %+v, want ForeignObject", rc)
	}
	if fc := controller.FindCondition(gotOF.Status.Conditions, controller.CondFleetAvailable); fc == nil || fc.Reason != controller.ReasonScaledToZero {
		t.Fatalf("own foreign HTTPRoute corrupted FleetAvailable: %+v", fc)
	}

	// 7. Removing spec.route deletes managed HTTPRoute, clears status.url, removes
	// RouteReady, and deletes kworkerd_worker_route_ready gauge.
	patch := ctrlclient.MergeFrom(got.DeepCopy())
	got.Spec.Route = nil
	if err := c.Patch(t.Context(), got, patch); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), got); err != nil {
		t.Fatal(err)
	}
	if got.Status.URL != nil {
		t.Fatalf("removal left status.url = %v", *got.Status.URL)
	}
	if rc := controller.FindCondition(got.Status.Conditions, controller.CondRouteReady); rc != nil {
		t.Fatalf("removal left RouteReady = %+v", rc)
	}
	if _, ok := routeReadyMetricExists(t, ns, w.Name); ok {
		t.Fatal("removal left kworkerd_worker_route_ready gauge behind")
	}
	checkRT := &unstructured.Unstructured{}
	checkRT.SetGroupVersionKind(httpRouteObjGVK())
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), checkRT); err == nil {
		t.Fatal("removal left managed HTTPRoute behind")
	}
	_ = context.Background()
}
