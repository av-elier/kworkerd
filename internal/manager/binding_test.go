package manager_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// controllers is the one manager of this package that runs the real
// controllers. Controller names are a process-global set, so a second
// manager that registered them would fail: the first test that needs
// the controllers starts it, TestMain stops it, and every such test
// isolates its objects in a namespace of its own.
type controllers struct {
	manager *manager.Manager
	// counted counts the writes that go through the client of the
	// manager, which the controllers use.
	counted *countingClient
	logs    *logBuffer
	// sources is the cache of the sources of the stores. sourceCounter
	// counts, on the wire, the requests for Secrets that the manager
	// sends: from its cache, from its client without a cache, and from
	// the cache of the sources, which share one configuration.
	// systemNamespace is the namespace of the controller of this manager,
	// where it reads its HMAC key.
	sources         controller.SourceCache
	sourceCounter   *requestCounter
	systemNamespace string
}

var (
	controllersOnce sync.Once
	controllersRun  chan error
	controllersStop context.CancelFunc
	controllersInst *controllers
)

// startControllers starts the manager of the controllers against the
// control plane of the package.
func startControllers() error {
	h := shared
	ns := envtest.UniqueName("kworkerd-controller")
	namespace := &unstructured.Unstructured{}
	namespace.SetAPIVersion("v1")
	namespace.SetKind("Namespace")
	namespace.SetName(ns)
	if _, err := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).Create(context.Background(), namespace, metav1.CreateOptions{}); err != nil {
		return err
	}
	// The namespace of the credentials, where the Secret of a store with
	// static credentials lives.
	credentials := &unstructured.Unstructured{}
	credentials.SetAPIVersion("v1")
	credentials.SetKind("Namespace")
	credentials.SetName(credentialsNamespace)
	if _, err := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).Create(context.Background(), credentials, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	options := manager.DefaultOptions()
	options.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	options.StagerImage = "ghcr.io/av-elier/kworkerd-stager@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	options.LeaderElect = false
	options.SystemNamespace = ns
	options.MetricsBindAddress = "0"
	options.HealthProbeBindAddress = "127.0.0.1:0"
	// The manager of the package probes a static store every five
	// seconds, and reaches the fakes of the tests on http.
	options.StoreProbeInterval = storeProbeInterval
	options.AllowHTTPBucketEndpoints = true
	logs := &logBuffer{}
	m, err := manager.New(options, logs)
	if err != nil {
		return err
	}
	counted := &countingClient{}
	// The manager runs on a configuration whose transport counts the
	// requests for Secrets: everything it sends is seen, and counted
	// once, whatever client of the manager sends it.
	runConfig, sourceCounter := countingConfig(nil, h.Config)
	controllersInst = &controllers{counted: counted, logs: logs, sourceCounter: sourceCounter, systemNamespace: ns}
	registered := make(chan struct{}, 1)
	if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		defer func() { registered <- struct{}{} }()
		counted.Client = mgr.GetClient()
		direct, err := m.Direct()
		if err != nil {
			return err
		}
		// The controllers read and write through the counting client, so
		// that the test can tell what they wrote.
		if err := controller.RegisterIndexes(ctx, mgr); err != nil {
			return err
		}
		// The unified value-stripping RefCache of the real controllers,
		// built as Register builds it, on the counting manager config.
		sources, err := controller.NewRefCache(mgr.GetConfig(), mgr.GetScheme())
		if err != nil {
			return err
		}
		controllersInst.sources = sources
		if err := mgr.Add(sources); err != nil {
			return err
		}
		interval := options.StoreProbeInterval
		if interval <= 0 {
			interval = controller.DefaultProjectionInterval
		}
		projection := controller.ProjectionOptions{CredentialsNamespace: options.CredentialsSecretNamespace, Interval: interval}
		runtimeOpts := controller.RuntimeOptions{
			WorkerdImage:                options.WorkerdImage,
			StagerImage:                 options.StagerImage,
			SystemNamespace:             options.SystemNamespace,
			DisableManagedNetworkPolicy: options.DisableManagedNetworkPolicy,
			AllowHTTPRegistry:           options.AllowHTTPRegistry,
			AllowHTTPBucketEndpoints:    options.AllowHTTPBucketEndpoints,
		}
		if err := controller.RegisterWorker(mgr, counted, direct, m.Holder(), projection, runtimeOpts, sources); err != nil {
			return err
		}
		return controller.RegisterClusterStore(mgr, counted, direct, controller.StoreProbeOptions{
			Interval:             options.StoreProbeInterval,
			CredentialsNamespace: options.CredentialsSecretNamespace,
			AllowHTTP:            options.AllowHTTPBucketEndpoints,
		}, sources)
	}); err != nil {
		return err
	}
	runCtx, stop := context.WithCancel(context.Background())
	controllersStop = stop
	controllersRun = make(chan error, 1)
	go func() { controllersRun <- m.Run(runCtx, runConfig) }()
	controllersInst.manager = m
	// The controllers are registered before the manager runs them: a
	// test that reads what they registered finds it.
	select {
	case <-registered:
	case err := <-controllersRun:
		return fmt.Errorf("the manager stopped before it registered the controllers: %w", err)
	case <-time.After(30 * time.Second):
		return errors.New("the manager did not register its controllers in 30 seconds")
	}
	return nil
}

// stopControllers stops the manager of the controllers and returns how
// its run ended. It is called once, by TestMain.
func stopControllers() error {
	if controllersStop == nil {
		return nil
	}
	controllersStop()
	select {
	case err := <-controllersRun:
		return err
	case <-time.After(30 * time.Second):
		return errors.New("the manager of the controllers did not stop within 30 seconds")
	}
}

// realControllers returns the manager of the controllers, starting it
// on the first call.
func realControllers(t *testing.T) *controllers {
	t.Helper()
	controllersOnce.Do(func() {
		if err := startControllers(); err != nil {
			t.Fatalf("starting the manager of the controllers: %v", err)
		}
	})
	// Every test that ran the controllers prints what they logged when
	// it fails.
	t.Cleanup(func() {
		if t.Failed() {
			lines := strings.Split(strings.TrimSpace(controllersInst.logs.String()), "\n")
			if len(lines) > 40 {
				lines = lines[len(lines)-40:]
			}
			t.Logf("the manager of the controllers logged:\n%s", strings.Join(lines, "\n"))
		}
	})
	return controllersInst
}

// condition returns the condition of a type.
func condition(conditions []v1alpha1.Condition, conditionType string) *v1alpha1.Condition {
	for i := range conditions {
		if conditions[i].Type == conditionType {
			return &conditions[i]
		}
	}
	return nil
}

// newWorker creates an inline Worker in the namespace.
func newWorker(t *testing.T, c ctrlclient.Client, namespace, name string, storeRef *string) *v1alpha1.Worker {
	t.Helper()
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       v1alpha1.WorkerSpec{Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}}},
	}
	if storeRef != nil {
		worker.Spec.Storage = &v1alpha1.WorkerStorage{StoreRef: storeRef}
	}
	if err := c.Create(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	return worker
}

// newStore creates a ClusterStore with a unique name and removes it
// when the test ends. A ClusterStore is cluster-scoped and a default
// store counts for every later test, so the cleanup deletes the Workers
// of the namespace first, then takes the finalizer off and deletes the
// store, whatever the controller did.
func newStore(t *testing.T, c ctrlclient.Client, namespace string, mutate func(*v1alpha1.ClusterStore)) *v1alpha1.ClusterStore {
	t.Helper()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("store")},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://" + "kcelld-" + envtest.UniqueName("bucket")},
	}
	if mutate != nil {
		mutate(store)
	}
	if err := c.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		background := metav1.DeletePropagationBackground
		_ = c.DeleteAllOf(ctx, &v1alpha1.Worker{}, ctrlclient.InNamespace(namespace), ctrlclient.PropagationPolicy(background))
		list := &v1alpha1.WorkerList{}
		if err := c.List(ctx, list, ctrlclient.InNamespace(namespace)); err == nil {
			for i := range list.Items {
				name := list.Items[i].Name
				_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
					cur := &v1alpha1.Worker{}
					if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, cur); err != nil {
						return ctrlclient.IgnoreNotFound(err)
					}
					if len(cur.Finalizers) == 0 {
						return nil
					}
					cur.Finalizers = nil
					return ctrlclient.IgnoreNotFound(c.Update(ctx, cur))
				})
			}
		}
		// The controller may write the store while the cleanup runs, so
		// the removal of the finalizers is retried on a conflict.
		_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current := &v1alpha1.ClusterStore{}
			if err := c.Get(context.Background(), types.NamespacedName{Name: store.Name}, current); err != nil {
				return ctrlclient.IgnoreNotFound(err)
			}
			current.Finalizers = nil
			return ctrlclient.IgnoreNotFound(c.Update(context.Background(), current))
		})
		_ = c.Delete(context.Background(), &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: store.Name}})
	})
	return store
}

// TestControllersWriteOncePerGeneration runs the real controllers on a
// Worker without a store and on a store that is not the default: each
// writes its status once for its first generation, nothing while
// nothing changes, nothing on a label change, and once for a change of
// its spec.
func TestControllersWriteOncePerGeneration(t *testing.T) {
	h := controlPlane(t)
	realControllers(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	worker := newWorker(t, c, ns, "unbound", nil)
	store := newStore(t, c, ns, nil)

	readWorker := func() *v1alpha1.Worker {
		w := &v1alpha1.Worker{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: worker.Name}, w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	readStore := func() *v1alpha1.ClusterStore {
		s := &v1alpha1.ClusterStore{}
		if err := c.Get(t.Context(), types.NamespacedName{Name: store.Name}, s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	settled := func(phase *string, conditions []v1alpha1.Condition, observed *int64, generation int64, status, reason string) bool {
		ready := condition(conditions, controller.CondReady)
		ok := phase != nil && *phase == phaseOf(status) && ready != nil && ready.Status == status && ready.Reason == reason &&
			observed != nil && *observed == generation
		if !ok {
			t.Logf("phase %v, ready %+v, observed %v, generation %d", phase, ready, observed, generation)
		}
		return ok
	}
	eventually(t, "the Worker to be Degraded with NoDefaultStore", func() bool {
		w := readWorker()
		return settled(w.Status.Phase, w.Status.Conditions, w.Status.ObservedGeneration, w.Generation, controller.False, controller.ReasonNoDefaultStore) &&
			w.Status.StoreName == nil
	})
	// A store in Workload Identity mode is ready at once: its bucket is
	// probed by the workerd pods, not by the controller.
	eventually(t, "the store to be Ready", func() bool {
		s := readStore()
		return settled(s.Status.Phase, s.Status.Conditions, s.Status.ObservedGeneration, s.Generation, controller.True, "") &&
			s.Status.WorkerCount != nil && *s.Status.WorkerCount == 0 && !controller.HasFinalizer(s, controller.InUseFinalizer)
	})
	baseline := realControllers(t).counted.total(ns+"/"+worker.Name, store.Name)
	if baseline != 2 {
		t.Errorf("the first generations caused %d writes, want 2: %v", baseline, realControllers(t).counted.recorded())
	}
	time.Sleep(2 * time.Second)
	if got := realControllers(t).counted.total(ns+"/"+worker.Name, store.Name); got != 2 {
		t.Errorf("%d writes happened while nothing changed", got-2)
	}
	w := readWorker()
	w.Labels = map[string]string{"changed": "true"}
	if err := c.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1 * time.Second)
	if got := realControllers(t).counted.total(ns+"/"+worker.Name, store.Name); got != 2 {
		t.Errorf("a label change caused %d writes, want 0", got-2)
	}
	w = readWorker()
	w.Spec.Source.Inline.Code = "export default { fetch() { return new Response('changed') } }"
	if err := c.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	s := readStore()
	region := "auto"
	s.Spec.Region = &region
	if err := c.Update(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both objects to be reconciled for their new generation", func() bool {
		w, s := readWorker(), readStore()
		return w.Status.ObservedGeneration != nil && *w.Status.ObservedGeneration == w.Generation &&
			s.Status.ObservedGeneration != nil && *s.Status.ObservedGeneration == s.Generation
	})
	time.Sleep(1 * time.Second)
	if got := realControllers(t).counted.total(ns+"/"+worker.Name, store.Name) - 2; got != 2 {
		t.Errorf("a spec change of both objects caused %d writes, want 2: %v", got, realControllers(t).counted.recorded())
	}
}

func phaseOf(status string) string {
	switch status {
	case controller.Unknown:
		return controller.PhasePending
	case controller.False:
		return controller.PhaseDegraded
	default:
		return controller.PhaseReady
	}
}
