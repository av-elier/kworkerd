package manager_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestScalePOMCacheStandbyConcurrencyAndMemo(t *testing.T) {
	// Dedicated control plane so background realControllers(t) from other tests
	// in the package never competes on w-00..w-49 or storeA/storeB.
	h := envtest.Start(t)
	ctx := t.Context()

	sysNS := h.NewNamespace(t)
	standbyNS := h.NewNamespace(t)
	credsNS := h.NewNamespace(t)
	workerNS := h.NewNamespace(t)

	// Hold the standby namespace Lease under another identity so the standby
	// manager remains non-leader for the full test window.
	now := metav1.NewMicroTime(time.Now())
	lease := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Namespace: standbyNS, Name: manager.LeaderElectionID},
		Spec: coordinationv1.LeaseSpec{
			HolderIdentity:       ptr.To("other-leader-holder"),
			LeaseDurationSeconds: ptr.To[int32](300),
			AcquireTime:          &now,
			RenewTime:            &now,
		},
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	directC, err := ctrlclient.New(h.Config, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	if err := directC.Create(ctx, lease); err != nil {
		t.Fatal(err)
	}
	// Pre-create HMAC key Secrets in both system namespaces.
	keySecret := func(ns string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "kworkerd-hmac-key"},
			Data:       map[string][]byte{"key": bytes.Repeat([]byte{0x42}, 32)},
		}
	}
	if err := directC.Create(ctx, keySecret(sysNS)); err != nil {
		t.Fatal(err)
	}
	if err := directC.Create(ctx, keySecret(standbyNS)); err != nil {
		t.Fatal(err)
	}
	s3Sec := credentialsSecret("s3-creds", accessKey)
	s3Sec.Namespace = credsNS
	if err := directC.Create(ctx, s3Sec); err != nil {
		t.Fatal(err)
	}

	// (1) Standby manager with LeaderElect=true must open 0 Secret/ConfigMap watches.
	standbyCounter := &requestCounter{}
	leasePolled := make(chan struct{}, 1)
	standbyCfg := rest.CopyConfig(h.Config)
	standbyCfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return &countingTransport{
			counter: standbyCounter,
			transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/leases/") {
					select {
					case leasePolled <- struct{}{}:
					default:
					}
				}
				return rt.RoundTrip(r)
			}),
		}
	})
	standbyOpts := managerForTest(t, standbyNS)
	standbyOpts.CredentialsSecretNamespace = credsNS
	standbyOpts.LeaderElect = true
	standbyOpts.WorkerConcurrency = 4
	standbyOpts.StoreConcurrency = 4
	var standbyBuf syncBuffer
	standbyMgr, err := manager.New(standbyOpts, &standbyBuf)
	if err != nil {
		t.Fatal(err)
	}
	if err := standbyMgr.Configure(func(o *ctrl.Options) {
		o.Controller.SkipNameValidation = ptr.To(true)
	}); err != nil {
		t.Fatal(err)
	}
	if err := standbyMgr.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		d, err := m.Direct()
		if err != nil {
			return err
		}
		return controller.Register(ctx, mgr, d, m.Holder(), controller.StoreProbeOptions{
			Interval:             0,
			CredentialsNamespace: standbyOpts.CredentialsSecretNamespace,
			AllowHTTP:            true,
		}, controller.RuntimeOptions{
			WorkerdImage:             standbyOpts.WorkerdImage,
			StagerImage:              standbyOpts.StagerImage,
			SystemNamespace:          standbyOpts.SystemNamespace,
			AllowHTTPBucketEndpoints: true,
			WorkerConcurrency:        standbyOpts.WorkerConcurrency,
			StoreConcurrency:         standbyOpts.StoreConcurrency,
		})
	}); err != nil {
		t.Fatal(err)
	}
	sbCtx, sbCancel := context.WithCancel(ctx)
	sbDone := make(chan error, 1)
	go func() { sbDone <- standbyMgr.Run(sbCtx, standbyCfg) }()
	t.Cleanup(func() {
		sbCancel()
		if err := <-sbDone; err != nil {
			t.Errorf("standby manager exited with error: %v", err)
		}
	})
	select {
	case <-leasePolled:
	case <-time.After(15 * time.Second):
		t.Fatal("standby manager never polled leader election lease")
	}
	time.Sleep(500 * time.Millisecond)
	if sw, cw, _ := standbyCounter.refWatchCounts(); sw != 0 || cw != 0 {
		t.Fatalf("standby manager opened Secret/ConfigMap watches: sec=%d cm=%d, want 0/0", sw, cw)
	}

	// (2) Active manager with WorkerConcurrency=4, StoreConcurrency=4, QPS high for 50 Workers.
	// Register slowSrv.Close BEFORE close(blockCh) so LIFO cleanup unblocks
	// any in-flight probe before closing the test server.
	blockCh := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(blockCh) }) }
	blockedHit := make(chan struct{}, 1)
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case blockedHit <- struct{}{}:
		default:
		}
		select {
		case <-blockCh:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(slowSrv.Close)
	t.Cleanup(unblock)
	_, fastURL := newBucketFake(t)

	workerBlockCh := make(chan struct{})
	var workerUnblockOnce sync.Once
	unblockWorker := func() { workerUnblockOnce.Do(func() { close(workerBlockCh) }) }
	t.Cleanup(unblockWorker)
	workerBlockedHit := make(chan struct{}, 1)
	var workerBlockOnce sync.Once
	activeCounter := &requestCounter{}
	activeCfg := rest.CopyConfig(h.Config)
	activeCfg.QPS = 200
	activeCfg.Burst = 400
	activeCfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return &countingTransport{
			counter: activeCounter,
			transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workers/w-00") {
					workerBlockOnce.Do(func() {
						select {
						case workerBlockedHit <- struct{}{}:
						default:
						}
						select {
						case <-workerBlockCh:
						case <-r.Context().Done():
						}
					})
				}
				return rt.RoundTrip(r)
			}),
		}
	})
	activeOpts := managerForTest(t, sysNS)
	activeOpts.CredentialsSecretNamespace = credsNS
	activeOpts.AllowHTTPBucketEndpoints = true
	activeOpts.StoreProbeInterval = 0
	activeOpts.WorkerConcurrency = 4
	activeOpts.StoreConcurrency = 4
	var activeBuf bytes.Buffer
	activeMgr, err := manager.New(activeOpts, &activeBuf)
	if err != nil {
		t.Fatal(err)
	}
	if err := activeMgr.Configure(func(o *ctrl.Options) {
		o.Controller.SkipNameValidation = ptr.To(true)
	}); err != nil {
		t.Fatal(err)
	}
	if err := activeMgr.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		d, err := m.Direct()
		if err != nil {
			return err
		}
		return controller.Register(ctx, mgr, d, m.Holder(), controller.StoreProbeOptions{
			Interval:             0,
			CredentialsNamespace: activeOpts.CredentialsSecretNamespace,
			AllowHTTP:            true,
		}, controller.RuntimeOptions{
			WorkerdImage:             activeOpts.WorkerdImage,
			StagerImage:              activeOpts.StagerImage,
			SystemNamespace:          activeOpts.SystemNamespace,
			AllowHTTPBucketEndpoints: true,
			WorkerConcurrency:        activeOpts.WorkerConcurrency,
			StoreConcurrency:         activeOpts.StoreConcurrency,
		})
	}); err != nil {
		t.Fatal(err)
	}
	runManager(t, activeMgr, activeCfg)

	// (3) Concurrency check: store A blocks in probe; store B converges Ready concurrently.
	storeA := envtest.UniqueName("scale-slow")
	storeB := envtest.UniqueName("scale-fast")
	mkStore := func(name, endpoint string) *v1alpha1.ClusterStore {
		return &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: v1alpha1.ClusterStoreSpec{
				Bucket:               "s3://bkt",
				Endpoint:             ptr.To(endpoint),
				Region:               ptr.To("us-east-1"),
				CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Namespace: credsNS, Name: "s3-creds"},
			},
		}
	}
	if err := directC.Create(ctx, mkStore(storeA, slowSrv.URL)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blockedHit:
	case <-time.After(10 * time.Second):
		t.Fatal("store A probe never started")
	}
	if err := directC.Create(ctx, mkStore(storeB, fastURL)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "store B Ready while store A probe is blocked", func() bool {
		s := &v1alpha1.ClusterStore{}
		if err := directC.Get(ctx, types.NamespacedName{Name: storeB}, s); err != nil {
			return false
		}
		c := controller.FindCondition(s.Status.Conditions, controller.CondReady)
		return c != nil && c.Status == controller.True
	})
	unblock()
	eventually(t, "store A probe finishes", func() bool {
		s := &v1alpha1.ClusterStore{}
		if err := directC.Get(ctx, types.NamespacedName{Name: storeA}, s); err != nil {
			return false
		}
		return controller.FindCondition(s.Status.Conditions, controller.CondBucketReachable) != nil
	})

	// (4) Prove WorkerConcurrency > 1 (blocked w-00 does not block w-01), then
	// converge 50 healthy Workers and assert 0 steady-state PATCHes while idle.
	const workerCount = 50
	newW := func(i int) *v1alpha1.Worker {
		return &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: workerNS, Name: fmt.Sprintf("w-%02d", i)},
			Spec: v1alpha1.WorkerSpec{
				Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(storeB)},
				Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {};"}},
			},
		}
	}
	if err := directC.Create(ctx, newW(0)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-workerBlockedHit:
	case <-time.After(10 * time.Second):
		t.Fatal("w-00 direct GET was never intercepted")
	}
	if err := directC.Create(ctx, newW(1)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "w-01 converges ClusterKeyReady while w-00 reconcile is blocked", func() bool {
		w := &v1alpha1.Worker{}
		if err := directC.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: "w-01"}, w); err != nil {
			return false
		}
		ck := controller.FindCondition(w.Status.Conditions, controller.CondClusterKeyReady)
		return ck != nil && ck.Status == controller.True
	})
	unblockWorker()
	for i := 2; i < workerCount; i++ {
		if err := directC.Create(ctx, newW(i)); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(45 * time.Second)
	for {
		var deps appsv1.DeploymentList
		if err := directC.List(ctx, &deps, ctrlclient.InNamespace(workerNS)); err == nil && len(deps.Items) == workerCount {
			var workers v1alpha1.WorkerList
			if err := directC.List(ctx, &workers, ctrlclient.InNamespace(workerNS)); err == nil && len(workers.Items) == workerCount {
				readyAll := true
				for i := range workers.Items {
					ck := controller.FindCondition(workers.Items[i].Status.Conditions, controller.CondClusterKeyReady)
					if ck == nil || ck.Status != controller.True {
						readyAll = false
						break
					}
				}
				if readyAll {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("50 Workers did not converge within 45s")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Wait for storeB.Status.WorkerCount to settle at 50 and let final status
	// writes drain, then assert zero PATCHes fire during a 1.5s idle window.
	eventually(t, "storeB workerCount reaches 50", func() bool {
		s := &v1alpha1.ClusterStore{}
		if err := directC.Get(ctx, types.NamespacedName{Name: storeB}, s); err != nil {
			return false
		}
		return s.Status.WorkerCount != nil && *s.Status.WorkerCount == workerCount
	})
	time.Sleep(500 * time.Millisecond)
	patchesBefore := activeCounter.patchCount()
	time.Sleep(1500 * time.Millisecond)
	if patchesAfter := activeCounter.patchCount(); patchesAfter != patchesBefore {
		t.Fatalf("steady-state PATCHes fired during idle window: %d -> %d (paths=%v)", patchesBefore, patchesAfter, activeCounter.patchPathsSince(patchesBefore))
	}

	// Wire check: every RefCache Secret/ConfigMap list/watch uses PartialObjectMetadata.
	sw, cw, accepts := activeCounter.refWatchCounts()
	if sw == 0 || cw == 0 {
		t.Fatalf("active manager missing RefCache watches: sec=%d cm=%d", sw, cw)
	}
	for _, acc := range accepts {
		if !strings.Contains(acc, "as=PartialObjectMetadata") {
			t.Fatalf("active RefCache list/watch missing as=PartialObjectMetadata: %q", acc)
		}
	}

	// (5) Owned-Secret watch fast wake on deleting w-00-cluster-key (no 60s poll).
	if err := directC.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: workerNS, Name: "w-00-cluster-key"}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "w-00 detects deleted cluster-key via owned-Secret watch", func() bool {
		w := &v1alpha1.Worker{}
		if err := directC.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: "w-00"}, w); err != nil {
			return false
		}
		ck := controller.FindCondition(w.Status.Conditions, controller.CondClusterKeyReady)
		return ck != nil && ck.Status == controller.False && ck.Reason == controller.ReasonClusterKeyMissing
	})

	// (6) Out-of-band edit to managed Deployment moves RV and triggers re-apply.
	dep := &appsv1.Deployment{}
	if err := directC.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: "w-01"}, dep); err != nil {
		t.Fatal(err)
	}
	baseDep := dep.DeepCopy()
	dep.Spec.Replicas = ptr.To[int32](1)
	if err := directC.Patch(ctx, dep, ctrlclient.MergeFrom(baseDep)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "controller re-applies w-01 Deployment replicas=2 after drift", func() bool {
		got := &appsv1.Deployment{}
		if err := directC.Get(ctx, types.NamespacedName{Namespace: workerNS, Name: "w-01"}, got); err != nil {
			return false
		}
		return got.Spec.Replicas != nil && *got.Spec.Replicas == 2
	})
}
