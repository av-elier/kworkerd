package manager_test

import (
	"bytes"
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// gateWorkerdImageOf returns the image of the workerd container of a
// Deployment, or "" when it has none.
func gateWorkerdImageOf(dep appsv1.Deployment) string {
	for _, container := range dep.Spec.Template.Spec.Containers {
		if container.Name == controller.WorkerdContainerName {
			return container.Image
		}
	}
	return ""
}

// TestFleetRolloutGateScaleAndFailover verifies the fleet rollout gate
// (roadmap 13.2) under a real manager against a dedicated control plane: a
// channel promotion admits exactly one fleet per slot, holds the rest with
// RolloutQueued at zero idle SSA PATCHes, a pause annotation holds a Worker
// with RolloutPaused without mutating its children, a scale-to-0 wakes the
// next queued Worker through the gate's source.Channel, and a fresh
// coordinator rehydrates the in-flight and circuit-breaker state from the
// live API after a failover.
func TestFleetRolloutGateScaleAndFailover(t *testing.T) {
	// Dedicated control plane so the background realControllers(t) of other
	// package tests never competes for the Workers of this test (AGENTS.md:
	// a test that runs its own manager starts its own envtest.Start).
	h := envtest.Start(t)
	ctx := t.Context()

	sysNS := h.NewNamespace(t)
	credsNS := h.NewNamespace(t)
	workerNS := h.NewNamespace(t)

	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}

	// Pre-create the HMAC key so both managers of this test digest with the
	// same key across the failover.
	if err := c.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: sysNS, Name: "kworkerd-hmac-key"},
		Data:       map[string][]byte{"key": bytes.Repeat([]byte{0x42}, 32)},
	}); err != nil {
		t.Fatal(err)
	}

	// A store whose bucket probe succeeds against the fake, so bound Workers
	// reach the fleet reconciliation.
	_, endpoint := newBucketFake(t)
	if err := c.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: credsNS, Name: "gate-creds"},
		Data: map[string][]byte{
			"AWS_ACCESS_KEY_ID":     []byte(accessKey),
			"AWS_SECRET_ACCESS_KEY": []byte(secretKey),
		},
	}); err != nil {
		t.Fatal(err)
	}
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("gate-store")},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket:               "s3://gate",
			Endpoint:             ptr.To(endpoint),
			Region:               ptr.To("us-east-1"),
			CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Namespace: credsNS, Name: "gate-creds"},
		},
	}
	if err := c.Create(ctx, store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		current := &v1alpha1.ClusterStore{}
		if err := c.Get(context.Background(), types.NamespacedName{Name: store.Name}, current); err == nil {
			current.Finalizers = nil
			_ = c.Update(context.Background(), current)
			_ = c.Delete(context.Background(), current)
		}
	})

	v1Image := "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("1", 64)
	v2Image := "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("2", 64)
	v3Image := "ghcr.io/av-elier/workerd@sha256:" + strings.Repeat("3", 64)

	// startGateManager runs one manager of this test against the dedicated
	// control plane with the given stable channel image, and returns an
	// idempotent stop function that waits for the run to end. The gate flags
	// are the same on both managers; only the channel digest moves, which is
	// how a production channel promotion happens (flag change + manager roll).
	startGateManager := func(stableImage string, counter *requestCounter) (stop func()) {
		opts := managerForTest(t, sysNS)
		opts.CredentialsSecretNamespace = credsNS
		opts.AllowHTTPBucketEndpoints = true
		opts.StoreProbeInterval = 0
		opts.WorkerdImage = v1Image
		m, err := manager.New(opts, &logBuffer{})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Configure(func(o *ctrl.Options) {
			o.Controller.SkipNameValidation = ptr.To(true)
		}); err != nil {
			t.Fatal(err)
		}
		if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, mm *manager.Manager) error {
			d, err := mm.Direct()
			if err != nil {
				return err
			}
			return controller.Register(ctx, mgr, d, mm.Holder(), controller.StoreProbeOptions{
				Interval:             0,
				CredentialsNamespace: credsNS,
				AllowHTTP:            true,
			}, controller.RuntimeOptions{
				WorkerdImage:               v1Image,
				WorkerdImageChannels:       map[string]string{"stable": stableImage},
				StagerImage:                opts.StagerImage,
				SystemNamespace:            sysNS,
				AllowHTTPBucketEndpoints:   true,
				WorkerConcurrency:          4,
				StoreConcurrency:           1,
				MaxConcurrentFleetRollouts: 1,
				HaltRolloutOnDegraded:      true,
			})
		}); err != nil {
			t.Fatal(err)
		}
		cfg := rest.CopyConfig(h.Config)
		if counter != nil {
			cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
				return &countingTransport{counter: counter, transport: rt}
			})
		}
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- m.Run(runCtx, cfg) }()
		eventually(t, "the manager key holder to be ready", func() bool { return m.Holder().Ready() })
		var once sync.Once
		stop = func() {
			once.Do(func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Errorf("the manager stopped with an error: %v", err)
					}
				case <-time.After(20 * time.Second):
					t.Error("the manager did not stop within 20 seconds")
				}
			})
		}
		t.Cleanup(stop)
		return stop
	}

	getWorker := func(name string) *v1alpha1.Worker {
		w := &v1alpha1.Worker{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: name}, w); err != nil {
			t.Fatalf("reading Worker %s: %v", name, err)
		}
		return w
	}
	getDeployment := func(name string) *appsv1.Deployment {
		dep := &appsv1.Deployment{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: name}, dep); err != nil {
			t.Fatalf("reading Deployment %s: %v", name, err)
		}
		return dep
	}

	// Phase 1: the first manager brings three Workers onto v1. Initial
	// creates bypass the concurrency cap, so all three deploy at once.
	stop1 := startGateManager(v1Image, nil)

	eventually(t, "the store to become Ready", func() bool {
		s := &v1alpha1.ClusterStore{}
		if err := c.Get(ctx, types.NamespacedName{Name: store.Name}, s); err != nil {
			return false
		}
		ready := controller.FindCondition(s.Status.Conditions, controller.CondReady)
		return ready != nil && ready.Status == controller.True
	})

	names := []string{"gate-a", "gate-b", "gate-c"}
	for _, name := range names {
		if err := c.Create(ctx, &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: workerNS, Name: name},
			Spec: v1alpha1.WorkerSpec{
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {};"}},
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range names {
		eventually(t, name+" to reconcile onto v1", func() bool {
			w := &v1alpha1.Worker{}
			if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: name}, w); err != nil {
				return false
			}
			rev := w.Status.ReconciledRevision
			if rev == nil || rev.WorkerdImage == nil || *rev.WorkerdImage != v1Image {
				return false
			}
			dep := &appsv1.Deployment{}
			return c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: name}, dep) == nil &&
				gateWorkerdImageOf(*dep) == v1Image
		})
	}

	// Mark every Deployment ready on v1: envtest runs no
	// kube-controller-manager, so the test plays the deployment controller.
	for _, name := range names {
		dep := getDeployment(name)
		base := dep.DeepCopy()
		dep.Status.ObservedGeneration = dep.Generation
		dep.Status.Replicas = 2
		dep.Status.UpdatedReplicas = 2
		dep.Status.ReadyReplicas = 2
		dep.Status.AvailableReplicas = 2
		dep.Status.UnavailableReplicas = 0
		if err := c.Status().Patch(ctx, dep, ctrlclient.MergeFrom(base)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range names {
		eventually(t, name+" to report FleetAvailable=True on v1", func() bool {
			w := &v1alpha1.Worker{}
			if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: name}, w); err != nil {
				return false
			}
			fa := controller.FindCondition(w.Status.Conditions, controller.CondFleetAvailable)
			return fa != nil && fa.Status == controller.True
		})
	}
	stop1()

	// Phase 2: fail over to a manager whose stable channel points at v2.
	// Its fresh coordinator rehydrates against the settled v1 fleets, then
	// the initial list re-reconciles every Worker toward v2: exactly one wins
	// the single slot, the other two queue.
	counter := &requestCounter{}
	stop2 := startGateManager(v2Image, counter)

	eventually(t, "exactly one Deployment to roll onto v2", func() bool {
		var deps appsv1.DeploymentList
		if err := c.List(ctx, &deps, ctrlclient.InNamespace(workerNS)); err != nil {
			return false
		}
		rolling := 0
		for i := range deps.Items {
			if gateWorkerdImageOf(deps.Items[i]) == v2Image {
				rolling++
			}
		}
		return len(deps.Items) == len(names) && rolling == 1
	})

	var roller string
	var queued []string
	for _, name := range names {
		if gateWorkerdImageOf(*getDeployment(name)) == v2Image {
			roller = name
		} else {
			queued = append(queued, name)
		}
	}
	if roller == "" || len(queued) != 2 {
		t.Fatalf("roller=%q queued=%v, want exactly one roller and two queued Workers", roller, queued)
	}
	sort.Strings(queued)

	// The queued Workers hold with FleetAvailable=Unknown/RolloutQueued,
	// status.phase=RollingOut, and status.reconciledRevision still on v1.
	for _, name := range queued {
		eventually(t, name+" to hold with RolloutQueued", func() bool {
			w := &v1alpha1.Worker{}
			if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: name}, w); err != nil {
				return false
			}
			fa := controller.FindCondition(w.Status.Conditions, controller.CondFleetAvailable)
			if fa == nil || fa.Status != controller.Unknown || fa.Reason != controller.ReasonRolloutQueued {
				return false
			}
			if w.Status.Phase == nil || *w.Status.Phase != controller.PhaseRollingOut {
				return false
			}
			rev := w.Status.ReconciledRevision
			return rev != nil && rev.WorkerdImage != nil && *rev.WorkerdImage == v1Image
		})
	}
	// The roller settles into its steady post-apply state before the idle
	// window opens.
	eventually(t, roller+" to settle into its rolling steady state", func() bool {
		w := &v1alpha1.Worker{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: roller}, w); err != nil {
			return false
		}
		rev := w.Status.ReconciledRevision
		return rev != nil && rev.WorkerdImage != nil && *rev.WorkerdImage == v2Image
	})

	// Zero idle SSA PATCHes over a steady-state window while two Workers are
	// queued: the held path mutates no child and writes no status, and the
	// gate wakes waiters only through its channel, never a polling timer.
	time.Sleep(500 * time.Millisecond)
	patchesBefore := counter.patchCount()
	time.Sleep(1500 * time.Millisecond)
	if after := counter.patchCount(); after != patchesBefore {
		t.Fatalf("steady-state PATCHes while queued: %d -> %d (paths=%v)",
			patchesBefore, after, counter.patchPathsSince(patchesBefore))
	}

	// Pause one queued Worker: the hold reason moves to RolloutPaused and no
	// child ConfigMap, PDB, or Deployment is mutated.
	pausedName := queued[1]
	pausedKey := types.NamespacedName{Namespace: workerNS, Name: pausedName}
	depRVBefore := getDeployment(pausedName).ResourceVersion
	srcCM := &corev1.ConfigMap{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: controller.SourceConfigMapName(getWorker(pausedName))}, srcCM); err != nil {
		t.Fatal(err)
	}
	srcCMRVBefore := srcCM.ResourceVersion
	pdb := &policyv1.PodDisruptionBudget{}
	if err := c.Get(ctx, pausedKey, pdb); err != nil {
		t.Fatal(err)
	}
	pdbRVBefore := pdb.ResourceVersion

	pw := getWorker(pausedName)
	pwBase := pw.DeepCopy()
	if pw.Annotations == nil {
		pw.Annotations = map[string]string{}
	}
	pw.Annotations[controller.RolloutPausedAnnotation] = "true"
	if err := c.Patch(ctx, pw, ctrlclient.MergeFrom(pwBase)); err != nil {
		t.Fatal(err)
	}
	eventually(t, pausedName+" to hold with RolloutPaused", func() bool {
		w := &v1alpha1.Worker{}
		if err := c.Get(ctx, pausedKey, w); err != nil {
			return false
		}
		fa := controller.FindCondition(w.Status.Conditions, controller.CondFleetAvailable)
		return fa != nil && fa.Status == controller.Unknown && fa.Reason == controller.ReasonRolloutPaused
	})
	if got := getDeployment(pausedName).ResourceVersion; got != depRVBefore {
		t.Errorf("paused Worker's Deployment mutated: rv %s -> %s", depRVBefore, got)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: srcCM.Name}, srcCM); err != nil {
		t.Fatal(err)
	}
	if srcCM.ResourceVersion != srcCMRVBefore {
		t.Errorf("paused Worker's source ConfigMap mutated: rv %s -> %s", srcCMRVBefore, srcCM.ResourceVersion)
	}
	if err := c.Get(ctx, pausedKey, pdb); err != nil {
		t.Fatal(err)
	}
	if pdb.ResourceVersion != pdbRVBefore {
		t.Errorf("paused Worker's PDB mutated: rv %s -> %s", pdbRVBefore, pdb.ResourceVersion)
	}

	// Scale the rolling Worker to 0: the gate releases its slot and wakes
	// the next sorted queued Worker through source.Channel — the queued
	// Workers carry no requeue timer (the held path returns a status writer,
	// so the 60s projection fallback never arms), so the wakeup channel is
	// the only thing that can bring the next Worker back well inside the
	// 15s eventually budget.
	nextUp := queued[0]
	rw := getWorker(roller)
	rwBase := rw.DeepCopy()
	rw.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To(int32(0))}
	if err := c.Patch(ctx, rw, ctrlclient.MergeFrom(rwBase)); err != nil {
		t.Fatal(err)
	}
	eventually(t, nextUp+" to be admitted and roll onto v2 after the scale-to-0 wakeup", func() bool {
		dep := &appsv1.Deployment{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: nextUp}, dep); err != nil {
			return false
		}
		return gateWorkerdImageOf(*dep) == v2Image
	})
	eventually(t, nextUp+" to move reconciledRevision onto v2", func() bool {
		w := &v1alpha1.Worker{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: nextUp}, w); err != nil {
			return false
		}
		rev := w.Status.ReconciledRevision
		return rev != nil && rev.WorkerdImage != nil && *rev.WorkerdImage == v2Image
	})
	// The paused Worker stays held on v1 throughout.
	if got := gateWorkerdImageOf(*getDeployment(pausedName)); got != v1Image {
		t.Errorf("paused Worker's Deployment image = %q, want it held on v1", got)
	}

	// Phase 3: failover rehydration. With no manager running, a fresh
	// coordinator reconstructs the in-flight slot of the mid-rollout Worker
	// and the circuit breaker of a Worker reporting WorkerdCrashLoop on the
	// target image, straight from the live API.
	stop2()

	nw := getWorker(nextUp)
	nwBase := nw.DeepCopy()
	replaced := false
	for i := range nw.Status.Conditions {
		if nw.Status.Conditions[i].Type == controller.CondFleetAvailable {
			nw.Status.Conditions[i].Status = controller.False
			nw.Status.Conditions[i].Reason = controller.ReasonWorkerdCrashLoop
			nw.Status.Conditions[i].Message = "workerd crashloopbackoff"
			replaced = true
		}
	}
	if !replaced {
		nw.Status.Conditions = append(nw.Status.Conditions, v1alpha1.Condition{
			Type: controller.CondFleetAvailable, Status: controller.False,
			Reason: controller.ReasonWorkerdCrashLoop, Message: "workerd crashloopbackoff",
		})
	}
	if err := c.Status().Patch(ctx, nw, ctrlclient.MergeFrom(nwBase)); err != nil {
		t.Fatal(err)
	}

	fresh := controller.NewRolloutCoordinator(1, true)
	if err := fresh.Rehydrate(ctx, c); err != nil {
		t.Fatalf("Rehydrate against the live client: %v", err)
	}
	candWorker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: workerNS, Name: "gate-probe"},
		Spec:       v1alpha1.WorkerSpec{Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To(int32(2))}},
	}
	candDepV1 := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: workerNS, Name: "gate-probe"},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: controller.WorkerdContainerName, Image: v1Image}},
				},
			},
		},
	}
	// The rehydrated in-flight slot of the mid-rollout Worker holds the only
	// concurrency slot: a fresh candidate to another image queues.
	if d := fresh.Evaluate(candWorker, candDepV1, v3Image); d.Allow || d.Reason != controller.RolloutReasonQueued {
		t.Errorf("candidate to v3 must queue behind the rehydrated in-flight slot, got %+v", d)
	}
	// The rehydrated breaker on (stable, v2) halts a fresh candidate to v2.
	if d := fresh.Evaluate(candWorker, candDepV1, v2Image); d.Allow || d.Reason != controller.RolloutReasonHalted {
		t.Errorf("candidate to v2 must be halted by the rehydrated breaker, got %+v", d)
	}
}
