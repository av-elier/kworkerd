//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const (
	gwCoreFixtureRel = "test/fixtures/gateway-api/gw-core-v1.7.1.yaml"
	gwCoreFixtureSHA = "420e8ee36d8db713847a885e9fe61f5df6aa125064c05e8ac3476d3220ed9e70"
)

var httpRouteGVR = schema.GroupVersionResource{
	Group:    "gateway.networking.k8s.io",
	Version:  "v1",
	Resource: "httproutes",
}

func verifyGatewayFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(repoRoot(t), gwCoreFixtureRel)
	// #nosec G304 -- e2e verifies committed Gateway API CRD fixture SHA-256.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != gwCoreFixtureSHA {
		t.Fatalf("%s SHA-256 mismatch: got %s, want %s", path, got, gwCoreFixtureSHA)
	}
	return path
}

func setContainerArg(c *corev1.Container, flag, value string) {
	prefix := flag + "="
	entry := prefix + value
	for i, a := range c.Args {
		if strings.HasPrefix(a, prefix) {
			c.Args[i] = entry
			return
		}
	}
	c.Args = append(c.Args, entry)
}

// TestE2ERouteFailClosedWithoutCRDs is a PASS1 test (Gateway API CRDs are not
// installed): setting spec.route fails closed with GatewayAPINotInstalled and
// never writes status.url while pods stay untouched.
func TestE2ERouteFailClosedWithoutCRDs(t *testing.T) {
	e := loadMatrixEnv(t)
	createS3Store(t, e, "e2e-route-nocrd-store", false)
	ns := e.newNamespace(t, "e2e-route-nocrd", true)

	w := inlineWorker(ns, "nocrd-w", "e2e-route-nocrd-store", 1, helloInlineCode)
	w.Spec.Route = &v1alpha1.WorkerRoute{
		Hostnames:  []string{"nocrd.workers.example.com"},
		ParentRefs: []v1alpha1.RouteParentRef{{Name: "shared", Namespace: ptr.To("gateway-system")}},
	}
	createWorker(t, e, w)
	got := waitWorkerCondition(t, e, ns, "nocrd-w", "RouteReady", "False", "GatewayAPINotInstalled", 2*time.Minute)
	if got.Status.URL != nil {
		t.Fatalf("nocrd-w wrote status.url=%q without Gateway API CRDs", *got.Status.URL)
	}
	t.Log("route_fail_closed_without_crds_ok=yes")
}

// TestE2ERouteHTTPRouteAndURL is a PASS2 test: installs the SHA-256-verified
// Gateway API v1.7.1 core CRDs, configures default Gateway/domain flags via
// snapshotAndRestoreManager, restarts the manager so HTTPRouteCache activates,
// exercises HTTPRoute SSA, status.url, `kubectl get wk` URL column, stub
// Accepted=True/False status patches, conflict/domain/parent rejections, and
// clean removal on spec.route=nil.
func TestE2ERouteHTTPRouteAndURL(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	fixturePath := verifyGatewayFixture(t)
	applyManifest(t, e, fixturePath)
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// #nosec G204 -- e2e cleanup invokes kubectl with isolated kubeconfig and verified fixture path.
		cmd := exec.CommandContext(bgCtx, "kubectl", "--kubeconfig", e.cfg.Kubeconfig, "delete", "--ignore-not-found", "-f", fixturePath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("cleanup Gateway API CRDs: %v\n%s", err, out)
		}
	})

	createS3Store(t, e, "e2e-route-store", false)
	ns := e.newNamespace(t, "e2e-route", true)
	snapshotAndRestoreManager(t, e)

	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		setContainerArg(c, "--default-gateway", "gateway-system/shared")
		setContainerArg(c, "--default-route-domain", "workers.example.com")
		setContainerArg(c, "--allowed-route-domains", "example.com,workers.example.com")
		setContainerArg(c, "--allowed-route-gateways", "gateway-system/shared")
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	dyn, err := dynamic.NewForConfig(e.restConfig)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Default route (spec.route: {}) generates hostname, creates HTTPRoute, sets status.url.
	w := inlineWorker(ns, "route-a", "e2e-route-store", 1, helloInlineCode)
	w.Spec.Route = &v1alpha1.WorkerRoute{}
	createWorker(t, e, w)
	var got v1alpha1.Worker
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "route-a"}, &got); err != nil {
			return false, nil
		}
		_, err := dyn.Resource(httpRouteGVR).Namespace(ns).Get(ctx, "route-a", metav1.GetOptions{})
		return err == nil && got.Status.URL != nil && strings.HasPrefix(*got.Status.URL, "https://route-a-") && strings.HasSuffix(*got.Status.URL, ".workers.example.com"), nil
	})
	if err != nil {
		t.Fatalf("route-a HTTPRoute/status.url did not appear: %v (url=%v conds=%+v)", err, got.Status.URL, got.Status.Conditions)
	}
	wantURL := *got.Status.URL
	// Verify `kubectl get wk` renders the URL printcolumn.
	// #nosec G204 -- e2e invokes kubectl with isolated kubeconfig.
	out, kerr := exec.CommandContext(ctx, "kubectl", "--kubeconfig", e.cfg.Kubeconfig, "-n", ns, "get", "wk", "route-a").CombinedOutput()
	if kerr != nil || !strings.Contains(string(out), wantURL) {
		t.Fatalf("kubectl get wk URL column missing %q: err=%v out=%s", wantURL, kerr, out)
	}

	// 2. Patch stub HTTPRoute status Accepted=True -> RouteReady=True & Ready=True.
	patchRouteStatus := func(status, reason, msg string) {
		t.Helper()
		patch := fmt.Sprintf(`{"status":{"parents":[{"parentRef":{"group":"gateway.networking.k8s.io","kind":"Gateway","name":"shared","namespace":"gateway-system"},"controllerName":"e2e.kworkerd.io/stub","conditions":[{"type":"Accepted","status":%q,"observedGeneration":1,"lastTransitionTime":"2026-01-01T00:00:00Z","reason":%q,"message":%q},{"type":"ResolvedRefs","status":"True","observedGeneration":1,"lastTransitionTime":"2026-01-01T00:00:00Z","reason":"ResolvedRefs","message":"ok"}]}]}}`, status, reason, msg)
		if _, err := dyn.Resource(httpRouteGVR).Namespace(ns).Patch(ctx, "route-a", types.MergePatchType, []byte(patch), metav1.PatchOptions{}, "status"); err != nil {
			t.Fatalf("patching HTTPRoute status: %v", err)
		}
	}
	patchRouteStatus("True", "Accepted", "stub accepted")
	waitWorkerReady(t, e, ns, "route-a", 2*time.Minute)

	// 3. Patch Accepted=False/NotAllowedByListeners -> RouteReady=False/RouteRejected.
	patchRouteStatus("False", "NotAllowedByListeners", "denied by listener")
	waitWorkerCondition(t, e, ns, "route-a", "RouteReady", "False", "RouteRejected", 2*time.Minute)

	// 4. Domain and parent allowlist rejections.
	badDomain := inlineWorker(ns, "route-baddom", "e2e-route-store", 1, helloInlineCode)
	badDomain.Spec.Route = &v1alpha1.WorkerRoute{Hostnames: []string{"evil.other.test"}}
	createWorker(t, e, badDomain)
	waitWorkerCondition(t, e, ns, "route-baddom", "RouteReady", "False", "RouteDomainNotAllowed", 2*time.Minute)

	badParent := inlineWorker(ns, "route-badgw", "e2e-route-store", 1, helloInlineCode)
	badParent.Spec.Route = &v1alpha1.WorkerRoute{
		Hostnames:  []string{"badgw.workers.example.com"},
		ParentRefs: []v1alpha1.RouteParentRef{{Name: "unauthorized", Namespace: ptr.To("other-ns")}},
	}
	createWorker(t, e, badParent)
	waitWorkerCondition(t, e, ns, "route-badgw", "RouteReady", "False", "RouteParentNotAllowed", 2*time.Minute)

	// 5. Foreign HTTPRoute conflict fails closed.
	foreign := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "gateway.networking.k8s.io/v1",
			"kind":       "HTTPRoute",
			"metadata":   map[string]any{"name": "foreign-conflict", "namespace": ns},
			"spec": map[string]any{
				"parentRefs": []any{map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "shared", "namespace": "gateway-system"}},
				"hostnames":  []any{"taken.workers.example.com"},
				"rules": []any{map[string]any{
					"matches": []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/"}}},
				}},
			},
		},
	}
	if _, err := dyn.Resource(httpRouteGVR).Namespace(ns).Create(ctx, foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	conflictW := inlineWorker(ns, "route-conflict", "e2e-route-store", 1, helloInlineCode)
	conflictW.Spec.Route = &v1alpha1.WorkerRoute{Hostnames: []string{"taken.workers.example.com"}}
	createWorker(t, e, conflictW)
	waitWorkerCondition(t, e, ns, "route-conflict", "RouteReady", "False", "RouteHostConflict", 2*time.Minute)

	// 6. Removing spec.route deletes managed HTTPRoute and clears status.url + RouteReady.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "route-a"}, &cur); err != nil {
			return err
		}
		cur.Spec.Route = nil
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "route-a"}, &cur); err != nil {
			return false, nil
		}
		_, rerr := dyn.Resource(httpRouteGVR).Namespace(ns).Get(ctx, "route-a", metav1.GetOptions{})
		st, _, _ := condStatus(cur.Status.Conditions, "RouteReady")
		return apierrors.IsNotFound(rerr) && cur.Status.URL == nil && st == "", nil
	})
	if err != nil {
		t.Fatalf("removing spec.route did not clean HTTPRoute/status.url/RouteReady: %v", err)
	}
	t.Log("route_httproute_and_url_ok=yes")
}

// TestE2ELifecycleTTLPurge is a PASS2 test proving live automatic TTL expiry
// deletes the Worker and runs deletionPolicy: Purge to empty its RustFS bucket
// prefix, and that extending expiresAt prevents premature deletion.
func TestE2ELifecycleTTLPurge(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-ttl-store", false)
	ns := e.newNamespace(t, "e2e-ttl", true)
	s3 := newS3PortForwardClient(t, e)

	// 1. Worker with ttlAfterCreated: "1m" + deletionPolicy: Purge.
	w := inlineWorker(ns, "ttl-purge-w", "e2e-ttl-store", 1, helloInlineCode)
	w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	w.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{TTLAfterCreated: ptr.To("1m")}
	createWorker(t, e, w)
	ready := waitWorkerReady(t, e, ns, "ttl-purge-w", 2*time.Minute)
	if ready.Status.ExpiresAt == nil || *ready.Status.ExpiresAt == "" {
		t.Fatalf("ttl-purge-w missing status.expiresAt")
	}
	prefix := fmt.Sprintf("%s/%s/", ns, "ttl-purge-w")
	sentinelKey := prefix + "v1/services/e2e-sentinel.txt"
	if err := s3.putObject(ctx, sentinelKey, []byte("ttl-purge-sentinel")); err != nil {
		t.Fatalf("seeding RustFS sentinel: %v", err)
	}
	waitWorkerGone(t, e, ns, "ttl-purge-w", 4*time.Minute)
	keys, err := s3.listPrefix(ctx, prefix)
	if err != nil {
		t.Fatalf("listing RustFS prefix %q after TTL purge: %v", prefix, err)
	}
	if len(keys) != 0 {
		t.Fatalf("RustFS prefix %q not empty after TTL purge: %v", prefix, keys)
	}
	t.Log("lifecycle_ttl_purge_ok=yes")

	// 2. Verify extending expiresAt propagates the new UTC timestamp into
	// status.expiresAt (survival past the original deadline is asserted
	// deterministically via clock injection in lifecycle_envtest_test.go).
	now := time.Now().UTC()
	extW := inlineWorker(ns, "ttl-extend-w", "e2e-ttl-store", 1, helloInlineCode)
	extW.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To(now.Add(2 * time.Minute).Format(time.RFC3339))}
	createWorker(t, e, extW)
	waitWorkerReady(t, e, ns, "ttl-extend-w", 2*time.Minute)
	later := now.Add(time.Hour).Format(time.RFC3339)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ttl-extend-w"}, &cur); err != nil {
			return err
		}
		cur.Spec.Lifecycle = &v1alpha1.WorkerLifecycle{ExpiresAt: ptr.To(later)}
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ttl-extend-w"}, &cur); err != nil {
			return false, err
		}
		return cur.Status.ExpiresAt != nil && *cur.Status.ExpiresAt == later, nil
	})
	if err != nil {
		t.Fatalf("ttl-extend-w did not update status.expiresAt to %s: %v", later, err)
	}
	t.Log("lifecycle_extend_ok=yes")
}
