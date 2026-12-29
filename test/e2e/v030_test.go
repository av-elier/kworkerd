//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"

	ocispec "github.com/opencontainers/image-spec/specs-go"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// pushV030AssetsBundle pushes an OCI bundle whose wrangler.json declares
// "assets": {"directory": "./dist/", "binding": "ASSETS"} with a trailing
// slash: the Block 12.2 normalization must strip it, stage the bundle, and
// real workerd must serve dist/index.html through the ASSETS binding. The
// shape mirrors pushOCIIndexBundle (image config + gzip layer + manifest).
func pushV030AssetsBundle(t *testing.T, e *testEnv) string {
	t.Helper()
	ctx := t.Context()
	repo := newLocalRegistryRepo(t, e, "kcelld/v030-assets")

	layer := makeLayerTarGzip(t, []tarFile{
		{
			name: "index.js",
			body: []byte(`export default {
  async fetch(req, env) {
    const url = new URL(req.url);
    if (url.pathname === "/index.html") {
      return env.ASSETS.fetch(req);
    }
    return new Response("v030-assets-ok: " + url.pathname + "\n");
  },
};
`),
		},
		{
			name: "wrangler.json",
			body: []byte(`{
  "main": "index.js",
  "no_bundle": true,
  "compatibility_date": "2026-01-01",
  "assets": {
    "directory": "./dist/",
    "binding": "ASSETS"
  }
}
`),
		},
		{name: "dist/index.html", body: []byte("v030-asset-index-html\n")},
	})

	cfgDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageConfig, []byte(`{"os":"linux","architecture":"amd64","rootfs":{"type":"layers","diff_ids":[]}}`))
	layerDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageLayerGzip, layer)
	manifest := v1.Manifest{
		Versioned: ocispec.Versioned{SchemaVersion: 2},
		MediaType: v1.MediaTypeImageManifest,
		Config:    cfgDesc,
		Layers:    []v1.Descriptor{layerDesc},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestDesc := pushDescriptor(ctx, t, repo, v1.MediaTypeImageManifest, manifestBytes)
	return fmt.Sprintf("%s/kcelld/v030-assets@%s", e.cfg.RegistryHost, manifestDesc.Digest)
}

// TestE2EV030FeaturesAndObservability is a PASS1 test: it never mutates the
// manager Deployment, it only reads manager state and port-forwards pods.
func TestE2EV030FeaturesAndObservability(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	// ClusterStore with spec.s3.addressingStyle: Path (12.6) against RustFS.
	storeName := "e2e-v030-store-" + randomSuffix(t)
	createCustomS3Store(t, e, storeName, v1alpha1.ClusterStoreSpec{
		Bucket:   "s3://" + e.cfg.S3Bucket,
		Endpoint: ptr.To(e.cfg.S3Endpoint),
		Region:   ptr.To(e.cfg.S3Region),
		S3:       &v1alpha1.ClusterStoreS3Config{AddressingStyle: ptr.To("Path")},
		CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{
			Name:      e.cfg.S3CredsSecret,
			Namespace: e.cfg.S3CredsNamespace,
		},
		AllowedNamespaces: &v1alpha1.AllowedNamespaces{From: ptr.To("All")},
	})
	waitStoreReady(t, e, storeName, 2*time.Minute)
	t.Logf("path_addressing_store_ready=yes store=%s", storeName)
	ns := e.newNamespace(t, "e2e-v030", true)

	// Inline Worker proving the v0.3.0 spec surface: compatibility_date at the
	// lowered 2021-11-03 floor (12.2), appDirSizeLimit 256Mi auto-sizing
	// stageResources.limits.memory to 320Mi (12.3), podLabels (12.4), Service
	// annotations + sessionAffinity, PDB minAvailable override, rollout
	// maxSurge 2 with maxUnavailable locked to 0.
	featW := inlineWorker(ns, "v030-feat", storeName, 2, helloInlineCode)
	featW.Spec.Source.Inline.WranglerJSON = ptr.To(`{"compatibility_date": "2021-11-03"}`)
	featW.Spec.Runtime.AppDirSizeLimit = ptr.To(intstr.FromString("256Mi"))
	featW.Spec.Runtime.PodLabels = map[string]string{"example.com/tier": "edge"}
	featW.Spec.Runtime.Service = &v1alpha1.WorkerServiceConfig{
		Annotations:     map[string]string{"example.com/svc": "v1"},
		SessionAffinity: ptr.To("ClientIP"),
	}
	featW.Spec.Runtime.PDB = &v1alpha1.WorkerPDBConfig{MinAvailable: ptr.To(intstr.FromInt32(1))}
	featW.Spec.Runtime.Rollout = &v1alpha1.WorkerRolloutConfig{MaxSurge: ptr.To(intstr.FromInt32(2))}
	createWorker(t, e, featW)
	waitWorkerReady(t, e, ns, "v030-feat", 3*time.Minute)

	var dep appsv1.Deployment
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "v030-feat"}, &dep); err != nil {
		t.Fatalf("missing Deployment/v030-feat: %v", err)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 2 {
		t.Fatalf("Deployment replicas = %v, want 2", dep.Spec.Replicas)
	}
	if dep.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType ||
		dep.Spec.Strategy.RollingUpdate == nil ||
		dep.Spec.Strategy.RollingUpdate.MaxSurge == nil || dep.Spec.Strategy.RollingUpdate.MaxSurge.String() != "2" ||
		dep.Spec.Strategy.RollingUpdate.MaxUnavailable == nil || dep.Spec.Strategy.RollingUpdate.MaxUnavailable.String() != "0" {
		t.Fatalf("unexpected rollout strategy (want RollingUpdate maxSurge=2 maxUnavailable=0): %+v", dep.Spec.Strategy)
	}
	// podLabels land on the pod template ONLY, never on selectors.
	if dep.Spec.Template.Labels["example.com/tier"] != "edge" {
		t.Fatalf("pod template labels missing example.com/tier=edge: %v", dep.Spec.Template.Labels)
	}
	if _, ok := dep.Spec.Selector.MatchLabels["example.com/tier"]; ok {
		t.Fatalf("podLabels leaked into Deployment selector: %v", dep.Spec.Selector.MatchLabels)
	}
	var stageC, workerdC *corev1.Container
	for i := range dep.Spec.Template.Spec.InitContainers {
		if dep.Spec.Template.Spec.InitContainers[i].Name == "stage" {
			stageC = &dep.Spec.Template.Spec.InitContainers[i]
		}
	}
	for i := range dep.Spec.Template.Spec.Containers {
		if dep.Spec.Template.Spec.Containers[i].Name == "workerd" {
			workerdC = &dep.Spec.Template.Spec.Containers[i]
		}
	}
	if stageC == nil || workerdC == nil {
		t.Fatalf("missing stage initContainer or workerd container")
	}
	// 12.3: appDirSizeLimit 256Mi + 64Mi auto margin = 320Mi stage memory limit.
	if got := stageC.Resources.Limits[corev1.ResourceMemory]; got.String() != "320Mi" {
		t.Fatalf("stage limits.memory = %s, want 320Mi (256Mi appDir + 64Mi auto margin)", got.String())
	}
	// 12.3: workerd startupProbe TCP :http, periodSeconds 2, failureThreshold 30.
	sp := workerdC.StartupProbe
	if sp == nil || sp.TCPSocket == nil || sp.TCPSocket.Port.String() != "http" ||
		sp.PeriodSeconds != 2 || sp.FailureThreshold != 30 {
		t.Fatalf("workerd startupProbe = %+v, want TCPSocket :http periodSeconds=2 failureThreshold=30", sp)
	}

	var svc corev1.Service
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "v030-feat"}, &svc); err != nil {
		t.Fatalf("missing Service/v030-feat: %v", err)
	}
	if svc.Annotations["example.com/svc"] != "v1" {
		t.Fatalf("Service annotations missing example.com/svc=v1: %v", svc.Annotations)
	}
	if svc.Spec.SessionAffinity != corev1.ServiceAffinityClientIP {
		t.Fatalf("Service sessionAffinity = %q, want ClientIP", svc.Spec.SessionAffinity)
	}
	if _, ok := svc.Spec.Selector["example.com/tier"]; ok {
		t.Fatalf("podLabels leaked into Service selector: %v", svc.Spec.Selector)
	}
	var np netv1.NetworkPolicy
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "v030-feat-cluster"}, &np); err != nil {
		t.Fatalf("missing NetworkPolicy/v030-feat-cluster: %v", err)
	}
	if _, ok := np.Spec.PodSelector.MatchLabels["example.com/tier"]; ok {
		t.Fatalf("podLabels leaked into NetworkPolicy selector: %v", np.Spec.PodSelector.MatchLabels)
	}
	var pdb policyv1.PodDisruptionBudget
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "v030-feat"}, &pdb); err != nil {
		t.Fatalf("missing PodDisruptionBudget/v030-feat: %v", err)
	}
	if pdb.Spec.MinAvailable == nil || pdb.Spec.MinAvailable.String() != "1" {
		t.Fatalf("PDB minAvailable = %v, want 1", pdb.Spec.MinAvailable)
	}
	if _, ok := pdb.Spec.Selector.MatchLabels["example.com/tier"]; ok {
		t.Fatalf("podLabels leaked into PDB selector: %v", pdb.Spec.Selector.MatchLabels)
	}
	featPods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s,%s=v030-feat,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd),
	})
	if err != nil || len(featPods.Items) != 2 {
		t.Fatalf("expected 2 v030-feat pods, got %d (err=%v)", len(featPods.Items), err)
	}
	for _, p := range featPods.Items {
		if p.Labels["example.com/tier"] != "edge" {
			t.Fatalf("pod %s missing label example.com/tier=edge: %v", p.Name, p.Labels)
		}
	}
	t.Log("v030_spec_surface_ok=yes compat_floor=2021-11-03 stage_mem=320Mi startup_probe=tcp-http podlabels=template-only")

	// HTTP probe serves cleanly through the Service.
	featRes := runProbeJob(t, e, ns, "probe-v030-feat", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "v030-feat", "/v030")), probeOptions{})
	if !featRes.Succeeded || !strings.Contains(featRes.Logs, "hello from kworkerd: /v030") {
		t.Fatalf("v030-feat HTTP probe via Service failed: ok=%v rc=%d logs=%q", featRes.Succeeded, featRes.ExitCode, featRes.Logs)
	}

	// OCI Worker whose wrangler.json declares assets.directory "./dist/"
	// (trailing slash): 12.2 normalization end-to-end on real workerd.
	assetsRef := pushV030AssetsBundle(t, e)
	assetsW := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "v030-assets"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: assetsRef}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(storeName), DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)},
		},
	}
	createWorker(t, e, assetsW)
	waitWorkerReady(t, e, ns, "v030-assets", 3*time.Minute)
	assetRes := runProbeJob(t, e, ns, "probe-v030-asset", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "v030-assets", "/index.html")), probeOptions{})
	if !assetRes.Succeeded || !strings.Contains(assetRes.Logs, "v030-asset-index-html") {
		t.Fatalf("trailing-slash assets probe failed: ok=%v rc=%d logs=%q", assetRes.Succeeded, assetRes.ExitCode, assetRes.Logs)
	}
	t.Log("v030_assets_trailing_slash_ok=yes")

	// An inline Worker with assets is refused: WranglerJsonInvalid.
	badAssetsW := inlineWorker(ns, "v030-bad-assets", storeName, 1, helloInlineCode)
	badAssetsW.Spec.Source.Inline.WranglerJSON = ptr.To(`{"compatibility_date": "2026-01-01", "assets": {"directory": "./dist/"}}`)
	createWorker(t, e, badAssetsW)
	waitWorkerCondition(t, e, ns, "v030-bad-assets", "InputsReady", "False", "WranglerJsonInvalid", 2*time.Minute)

	// Unknown runtime channel fails closed: InputsReady and Ready both
	// False/RuntimeChannelNotFound.
	badChanW := inlineWorker(ns, "v030-bad-chan", storeName, 1, helloInlineCode)
	badChanW.Spec.Runtime.Channel = ptr.To("does-not-exist")
	createWorker(t, e, badChanW)
	waitWorkerCondition(t, e, ns, "v030-bad-chan", "InputsReady", "False", "RuntimeChannelNotFound", 2*time.Minute)
	waitWorkerCondition(t, e, ns, "v030-bad-chan", "Ready", "False", "RuntimeChannelNotFound", 30*time.Second)
	t.Log("v030_invalid_inputs_ok=yes inline_assets=WranglerJsonInvalid unknown_channel=RuntimeChannelNotFound")

	// 12.1 events.k8s.io/v1 Events: Normal/Bound + Normal/RolloutStarted on the
	// healthy Worker, Warning/RuntimeChannelNotFound on the unknown-channel one.
	var sawBound, sawRollout, sawChanWarning bool
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		events, lerr := e.kube.EventsV1().Events(ns).List(ctx, metav1.ListOptions{})
		if lerr != nil {
			return false, lerr
		}
		for _, ev := range events.Items {
			if ev.Regarding.Kind != "Worker" {
				continue
			}
			switch ev.Regarding.Name {
			case "v030-feat":
				if ev.Type == "Normal" && ev.Reason == "Bound" {
					sawBound = true
				}
				if ev.Type == "Normal" && ev.Reason == "RolloutStarted" {
					sawRollout = true
				}
			case "v030-bad-chan":
				if ev.Type == "Warning" && ev.Reason == "RuntimeChannelNotFound" {
					sawChanWarning = true
				}
			}
		}
		return sawBound && sawRollout && sawChanWarning, nil
	})
	if err != nil {
		t.Fatalf("missing v0.3.0 Events (Bound=%v RolloutStarted=%v RuntimeChannelNotFound=%v): %v", sawBound, sawRollout, sawChanWarning, err)
	}
	t.Log("v030_events_ok=yes bound=Normal rollout=Normal channel_warning=Warning")

	// 12.1 metrics: port-forward every manager pod's :8080 and require at
	// least one pod (the leader) to expose all kworkerd_* families.
	metricNames := []string{
		"kworkerd_worker_info",
		"kworkerd_worker_ready",
		"kworkerd_worker_phase",
		"kworkerd_clusterstore_bucket_reachable",
		"kworkerd_store_probe_duration_seconds",
		"kworkerd_purge_total",
	}
	mgrPods, err := e.kube.CoreV1().Pods(managerNamespace).List(ctx, metav1.ListOptions{LabelSelector: managerSelector})
	if err != nil || len(mgrPods.Items) == 0 {
		t.Fatalf("listing manager pods: count=%d err=%v", len(mgrPods.Items), err)
	}
	leaderExposesAll := false
	for i := range mgrPods.Items {
		podName := mgrPods.Items[i].Name
		port, cleanup, perr := startKubectlPortForward(e.cfg.Kubeconfig, managerNamespace, podName, 8080)
		if perr != nil {
			t.Logf("port-forward to manager pod %s failed: %v", podName, perr)
			continue
		}
		func() {
			defer cleanup()
			code, body, gerr := httpGetLocal(ctx, fmt.Sprintf("http://127.0.0.1:%d/metrics", port), 5*time.Second)
			if gerr != nil || code != 200 {
				t.Logf("manager pod %s /metrics: code=%d err=%v", podName, code, gerr)
				return
			}
			var missing []string
			for _, mn := range metricNames {
				if !strings.Contains(body, mn) {
					missing = append(missing, mn)
				}
			}
			if len(missing) == 0 {
				leaderExposesAll = true
				t.Logf("manager pod %s exposes all kworkerd_* metric families", podName)
			} else {
				t.Logf("manager pod %s missing metric families: %v", podName, missing)
			}
		}()
	}
	if !leaderExposesAll {
		t.Fatalf("no manager pod exposed all required metric families: %v", metricNames)
	}
	t.Log("v030_metrics_ok=yes")

	// HA manager (12.7): Deployment replicas 2 + RollingUpdate, 2 Ready pods
	// with a held Lease, and PDB kworkerd-controller with minAvailable: 1.
	mgrDep, err := e.kube.AppsV1().Deployments(managerNamespace).Get(ctx, managerDeployment, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting manager Deployment: %v", err)
	}
	if mgrDep.Spec.Replicas == nil || *mgrDep.Spec.Replicas != 2 ||
		mgrDep.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
		t.Fatalf("manager Deployment not HA: replicas=%v strategy=%s", mgrDep.Spec.Replicas, mgrDep.Spec.Strategy.Type)
	}
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatalf("manager not at 2 Ready pods with a held Lease: %v", err)
	}
	mgrPDB, err := e.kube.PolicyV1().PodDisruptionBudgets(managerNamespace).Get(ctx, managerDeployment, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting manager PodDisruptionBudget: %v", err)
	}
	if mgrPDB.Spec.MinAvailable == nil || mgrPDB.Spec.MinAvailable.String() != "1" {
		t.Fatalf("manager PDB minAvailable = %v, want 1", mgrPDB.Spec.MinAvailable)
	}
	t.Log("v030_manager_ha_ok=yes replicas=2 pdb_minavailable=1")
	t.Log("v030_features_and_observability_ok=yes")
}

// TestE2EV030WorkerdChannels is a PASS2 test: it mutates the manager
// Deployment (restored by snapshotAndRestoreManager in t.Cleanup).
func TestE2EV030WorkerdChannels(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-v030-chan-store", true)
	ns := e.newNamespace(t, "e2e-v030-chan", true)
	// Registered AFTER ClusterStore/newNamespace so LIFO restores the HEAD
	// manager before deleting Workers carrying PurgeFinalizer.
	snapshotAndRestoreManager(t, e)

	// Phase 1: define the canary channel pinned at the current workerd image
	// so the canary Worker can become Ready on e.cfg.WorkerdImage. Unknown
	// channels fail closed with RuntimeChannelNotFound (proven in
	// TestE2EV030FeaturesAndObservability), so the channel must exist first.
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		c.Args = append(c.Args, "--workerd-image-channels=canary="+e.cfg.WorkerdImage)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	// 2-replica DO SQLite Worker on channel "canary" + 1-replica inline Worker
	// on the default "stable" channel; both Ready on e.cfg.WorkerdImage.
	doCode := `import { DurableObject } from "cloudflare:workers";

export class Counter extends DurableObject {
  async increment() {
    const next = ((await this.ctx.storage.get("n")) ?? 0) + 1;
    await this.ctx.storage.put("n", next);
    return next;
  }
}

export default {
  async fetch(_req, env) {
    const stub = env.COUNTER.get(env.COUNTER.idFromName("global"));
    const count = await stub.increment();
    return Response.json({ count });
  },
};
`
	doWrangler := `{
  "compatibility_date": "2026-01-01",
  "durable_objects": {
    "bindings": [
      { "name": "COUNTER", "class_name": "Counter" }
    ]
  },
  "migrations": [
    { "tag": "v1", "new_sqlite_classes": ["Counter"] }
  ]
}`
	canaryW := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "v030-canary"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{Code: doCode, WranglerJSON: ptr.To(doWrangler)},
			},
			Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](2), Channel: ptr.To("canary")},
		},
	}
	createWorker(t, e, canaryW)
	waitWorkerReady(t, e, ns, "v030-canary", 3*time.Minute)

	stableW := inlineWorker(ns, "v030-stable", "", 1, helloInlineCode)
	createWorker(t, e, stableW)
	waitWorkerReady(t, e, ns, "v030-stable", 3*time.Minute)

	workerdImageOf := func(name string) string {
		t.Helper()
		var w v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &w); err != nil {
			t.Fatalf("getting Worker %s: %v", name, err)
		}
		if w.Status.ReconciledRevision == nil || w.Status.ReconciledRevision.WorkerdImage == nil {
			t.Fatalf("Worker %s has no status.reconciledRevision.workerdImage", name)
		}
		return *w.Status.ReconciledRevision.WorkerdImage
	}
	if got := workerdImageOf("v030-canary"); got != e.cfg.WorkerdImage {
		t.Fatalf("canary workerdImage = %s, want %s", got, e.cfg.WorkerdImage)
	}
	if got := workerdImageOf("v030-stable"); got != e.cfg.WorkerdImage {
		t.Fatalf("stable workerdImage = %s, want %s", got, e.cfg.WorkerdImage)
	}

	// Seed the DO counter on the canary Worker.
	fetchCount := func(label string) int {
		t.Helper()
		res := runProbeJob(t, e, ns, "probe-v030-do-"+label, fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "v030-canary", "/")), probeOptions{})
		if !res.Succeeded {
			t.Fatalf("DO probe %s failed: rc=%d logs=%q", label, res.ExitCode, res.Logs)
		}
		var body struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(res.Logs)), &body); err != nil {
			t.Fatalf("parsing DO count %s: %v (%q)", label, err, res.Logs)
		}
		return body.Count
	}
	if c1 := fetchCount("1"); c1 != 1 {
		t.Fatalf("DO count #1 = %d, want 1", c1)
	}

	// Phase 2: re-pin canary to the v2 image by replacing the existing
	// --workerd-image-channels arg in place so the Deployment never carries
	// duplicate channel flags.
	dumpManagerLogs(t, e, "v030-channels-before-v2-repin")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		want := "--workerd-image-channels=canary=" + e.cfg.WorkerdV2Image
		replaced := false
		for i, a := range c.Args {
			if strings.HasPrefix(a, "--workerd-image-channels=") {
				c.Args[i] = want
				replaced = true
			}
		}
		if !replaced {
			c.Args = append(c.Args, want)
		}
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	// The canary Worker rolls onto WorkerdV2Image: reconciledRevision,
	// Deployment 2/2, and every pod on the v2 image.
	workerSel := fmt.Sprintf("%s=%s,%s=v030-canary,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd)
	err := wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "v030-canary"}, &cur); err != nil {
			return false, err
		}
		if cur.Status.ReconciledRevision == nil || cur.Status.ReconciledRevision.WorkerdImage == nil ||
			*cur.Status.ReconciledRevision.WorkerdImage != e.cfg.WorkerdV2Image {
			return false, nil
		}
		st, _, _ := condStatus(cur.Status.Conditions, "FleetAvailable")
		if st != "True" {
			return false, nil
		}
		dep, derr := e.kube.AppsV1().Deployments(ns).Get(ctx, "v030-canary", metav1.GetOptions{})
		if derr != nil || dep.Status.UpdatedReplicas != 2 || dep.Status.ReadyReplicas != 2 {
			return false, nil
		}
		pods, lerr := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: workerSel})
		if lerr != nil || len(pods.Items) != 2 {
			return false, nil
		}
		for _, p := range pods.Items {
			found := false
			for _, c := range p.Spec.Containers {
				if c.Name == "workerd" && c.Image == e.cfg.WorkerdV2Image {
					found = true
				}
			}
			if !found {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("canary Worker did not converge to the v2 workerd image: %v", err)
	}

	// Zero state loss: the DO counter advances to 2 across the image roll.
	if c2 := fetchCount("2"); c2 != 2 {
		t.Fatalf("DO count #2 after the canary roll = %d, want 2", c2)
	}

	// The stable Worker never leaves e.cfg.WorkerdImage.
	if got := workerdImageOf("v030-stable"); got != e.cfg.WorkerdImage {
		t.Fatalf("stable workerdImage = %s after the canary roll, want %s", got, e.cfg.WorkerdImage)
	}
	t.Log("v030_channels_ok=yes")
}
