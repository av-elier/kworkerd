package controller_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/manager"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// The package runs one control plane and one manager: controller names
// are a process-global set, and controller metrics accumulate across
// managers, so a second manager in this process would fail or mislead.
var (
	harness    *envtest.Harness
	tester     *testReconciler
	counted    *writeCounter
	direct     ctrlclient.Client
	managerRun chan error
	systemNS   string
)

func TestMain(m *testing.M) {
	h, err := envtest.StartMain()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	harness = h
	systemNS = envtest.UniqueName("kworkerd-controller")
	namespace := &unstructured.Unstructured{}
	namespace.SetAPIVersion("v1")
	namespace.SetKind("Namespace")
	namespace.SetName(systemNS)
	if _, err := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).Create(context.Background(), namespace, metav1.CreateOptions{}); err != nil {
		fmt.Fprintln(os.Stderr, "creating the namespace of the manager:", err)
		_ = h.Close()
		os.Exit(1)
	}
	direct, err = h.ManagerClient()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = h.Close()
		os.Exit(1)
	}
	options := manager.DefaultOptions()
	options.WorkerdImage = "ghcr.io/av-elier/workerd@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	options.StagerImage = "ghcr.io/av-elier/kworkerd-stager@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	options.LeaderElect = false
	options.SystemNamespace = systemNS
	options.MetricsBindAddress = "0"
	options.HealthProbeBindAddress = "127.0.0.1:0"
	mgr, err := manager.New(options, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = h.Close()
		os.Exit(1)
	}
	counted = &writeCounter{}
	tester = &testReconciler{calls: map[types.NamespacedName][]time.Time{}}
	if err := mgr.Register(func(ctx context.Context, runtime ctrl.Manager, m *manager.Manager) error {
		if err := controller.RegisterIndexes(ctx, runtime); err != nil {
			return err
		}
		counted.Client = runtime.GetClient()
		tester.client = counted
		tester.scheme = m.Scheme()
		return ctrl.NewControllerManagedBy(runtime).
			For(&v1alpha1.Worker{}, builder.WithPredicates(frameworkWorkers())).
			Named("test").
			WithOptions(controller.ControllerOptions()).
			Complete(tester)
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = h.Close()
		os.Exit(1)
	}
	managerRun = make(chan error, 1)
	runCtx, stopManager := context.WithCancel(context.Background())
	go func() { managerRun <- mgr.Run(runCtx, h.Config) }()
	select {
	case <-mgr.Elected():
	case err := <-managerRun:
		fmt.Fprintln(os.Stderr, "the manager stopped:", err)
		_ = h.Close()
		os.Exit(1)
	case <-time.After(30 * time.Second):
		fmt.Fprintln(os.Stderr, "the manager was not ready within 30 seconds")
		_ = h.Close()
		os.Exit(1)
	}
	code := m.Run()
	stopManager()
	if code == 0 {
		select {
		case err := <-managerRun:
			if err != nil {
				fmt.Fprintln(os.Stderr, "the manager stopped with an error:", err)
				code = 1
			}
		case <-time.After(30 * time.Second):
			fmt.Fprintln(os.Stderr, "the manager did not stop")
			code = 1
		}
	}
	_ = h.Close()
	os.Exit(code)
}

// writeCounter counts every write that goes through the manager's client,
// status writes included, by namespace.
type writeCounter struct {
	ctrlclient.Client
	mu     sync.Mutex
	writes map[string]int
}

func (c *writeCounter) count(namespace string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writes == nil {
		c.writes = map[string]int{}
	}
	c.writes[namespace]++
}

// total returns the writes counted for one namespace.
func (c *writeCounter) total(namespace string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes[namespace]
}

func (c *writeCounter) Create(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
	c.count(obj.GetNamespace())
	return c.Client.Create(ctx, obj, opts...)
}

func (c *writeCounter) Update(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.UpdateOption) error {
	c.count(obj.GetNamespace())
	return c.Client.Update(ctx, obj, opts...)
}

func (c *writeCounter) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
	c.count(obj.GetNamespace())
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func (c *writeCounter) Delete(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.DeleteOption) error {
	c.count(obj.GetNamespace())
	return c.Client.Delete(ctx, obj, opts...)
}

func (c *writeCounter) DeleteAllOf(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.DeleteAllOfOption) error {
	c.count(obj.GetNamespace())
	return c.Client.DeleteAllOf(ctx, obj, opts...)
}

func (c *writeCounter) Status() ctrlclient.SubResourceWriter {
	return &writeCountingSubResource{SubResourceClient: c.Client.SubResource("status"), parent: c}
}

func (c *writeCounter) SubResource(subResource string) ctrlclient.SubResourceClient {
	return &writeCountingSubResource{SubResourceClient: c.Client.SubResource(subResource), parent: c}
}

// appliedNamespace is the key under which a server-side apply is counted:
// the apply configuration does not say which namespace it is for.
const appliedNamespace = "*apply*"

func (s *writeCountingSubResource) Apply(ctx context.Context, applied runtime.ApplyConfiguration, opts ...ctrlclient.SubResourceApplyOption) error {
	s.parent.count(appliedNamespace)
	return s.SubResourceClient.Apply(ctx, applied, opts...)
}

type writeCountingSubResource struct {
	ctrlclient.SubResourceClient
	parent *writeCounter
}

func (s *writeCountingSubResource) Create(ctx context.Context, obj ctrlclient.Object, subResource ctrlclient.Object, opts ...ctrlclient.SubResourceCreateOption) error {
	s.parent.count(obj.GetNamespace())
	return s.SubResourceClient.Create(ctx, obj, subResource, opts...)
}

func (s *writeCountingSubResource) Update(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.SubResourceUpdateOption) error {
	s.parent.count(obj.GetNamespace())
	return s.SubResourceClient.Update(ctx, obj, opts...)
}

func (s *writeCountingSubResource) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
	s.parent.count(obj.GetNamespace())
	return s.SubResourceClient.Patch(ctx, obj, patch, opts...)
}

// frameworkLabel marks the Workers the test reconciler handles.
const frameworkLabel = "kworkerd.io/test-framework"

// frameworkWorkers admits to the test reconciler the Workers that carry
// the label of the framework tests.
func frameworkWorkers() predicate.TypedPredicate[ctrlclient.Object] {
	return predicate.NewTypedPredicateFuncs[ctrlclient.Object](func(object ctrlclient.Object) bool {
		return object.GetLabels()[frameworkLabel] != ""
	})
}

// testReconciler exercises the framework the way the real controllers
// will. Its behaviour follows the name and labels of the Worker:
//   - always-fails: writes Ready=False/ReconcileError and returns an error;
//   - panics: panics;
//   - waits: returns RequeueAfter three times, then succeeds;
//   - labelled foreign or child: applies a Deployment through ApplyChild,
//     which reports a foreign object as a terminal outcome;
//   - otherwise: Ready=True.
type testReconciler struct {
	client ctrlclient.Client
	scheme *runtime.Scheme
	mu     sync.Mutex
	calls  map[types.NamespacedName][]time.Time
}

func (r *testReconciler) record(key types.NamespacedName) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[key] = append(r.calls[key], time.Now())
	return len(r.calls[key])
}

func (r *testReconciler) times(key types.NamespacedName) []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.calls[key]...)
}

func (r *testReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	r.record(request.NamespacedName)
	worker := &v1alpha1.Worker{}
	if err := r.client.Get(ctx, request.NamespacedName, worker); err != nil {
		return controller.Outcome(ctrlclient.IgnoreNotFound(err))
	}
	switch {
	case worker.Name == "always-fails":
		_, _ = controller.WriteStatus(ctx, r.client, worker, false, func(status controller.StatusNext) {
			controller.SetCondition(status.Conditions, controller.ErrorCondition(errSteady), worker.Generation, time.Now())
		})
		return controller.Outcome(errSteady)
	case worker.Name == "panics":
		panic("a panic in a reconcile")
	case worker.Name == "waits" && len(r.times(request.NamespacedName)) <= 3:
		return controller.RequeueAfter(200 * time.Millisecond), nil
	case worker.Labels["foreign"] != "" || worker.Labels["child"] != "":
		return r.reconcileChild(ctx, worker)
	}
	_, err := controller.WriteStatus(ctx, r.client, worker, true, func(status controller.StatusNext) {
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.True, "", "ready"), worker.Generation, time.Now())
	})
	return controller.Outcome(err)
}

var errSteady = errors.New("a steady failure")

// reconcileChild applies the Deployment of the Worker and reports a
// foreign object as a terminal outcome.
func (r *testReconciler) reconcileChild(ctx context.Context, worker *v1alpha1.Worker) (reconcile.Result, error) {
	deployment := desiredDeployment(worker)
	_, err := controller.ApplyChild(ctx, r.client, r.scheme, worker, controller.ComponentDeployment, deployment, func(existing, desired ctrlclient.Object) {
		existing.(*appsv1.Deployment).Spec = desired.(*appsv1.Deployment).Spec
	})
	if foreign := (*controller.ErrForeignObject)(nil); errors.As(err, &foreign) {
		_, err := controller.WriteStatus(ctx, r.client, worker, true, func(status controller.StatusNext) {
			controller.SetCondition(status.Conditions, controller.ForeignCondition(foreign), worker.Generation, time.Now())
		})
		return controller.Outcome(err)
	}
	if err != nil {
		_, _ = controller.WriteStatus(ctx, r.client, worker, false, func(status controller.StatusNext) {
			controller.SetCondition(status.Conditions, controller.ErrorCondition(err), worker.Generation, time.Now())
		})
		return controller.Outcome(err)
	}
	_, err = controller.WriteStatus(ctx, r.client, worker, true, func(status controller.StatusNext) {
		controller.SetCondition(status.Conditions, controller.NewCondition(controller.CondReady, controller.True, "", "ready"), worker.Generation, time.Now())
	})
	return controller.Outcome(err)
}

func desiredDeployment(worker *v1alpha1.Worker) *appsv1.Deployment {
	replicas := int32(2)
	d := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": worker.Name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": worker.Name}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "workerd", Image: "workerd"}}},
			},
		},
	}
	d.Name = worker.Name + "-cluster"
	d.Namespace = worker.Namespace
	return d
}

// foreignDeployment is a valid Deployment that nobody manages.
func foreignDeployment(namespace, name string) *appsv1.Deployment {
	d := desiredDeployment(&v1alpha1.Worker{})
	d.Name = name
	d.Namespace = namespace
	return d
}

func newWorker(namespace, name string, labels map[string]string) *v1alpha1.Worker {
	w := &v1alpha1.Worker{Spec: v1alpha1.WorkerSpec{Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}}}}
	w.Name = name
	w.Namespace = namespace
	w.Labels = labels
	if w.Labels == nil {
		w.Labels = map[string]string{}
	}
	// Only the Workers of the framework tests reach the test reconciler;
	// the binding tests drive the real reconcilers by hand.
	w.Labels[frameworkLabel] = "true"
	return w
}

func create(t *testing.T, obj ctrlclient.Object) {
	t.Helper()
	if err := direct.Create(t.Context(), obj); err != nil {
		t.Fatal(err)
	}
}

func readWorker(t *testing.T, namespace, name string) *v1alpha1.Worker {
	t.Helper()
	w := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), types.NamespacedName{Namespace: namespace, Name: name}, w); err != nil {
		t.Fatal(err)
	}
	return w
}

func ready(t *testing.T, namespace, name string) *v1alpha1.Condition {
	t.Helper()
	for _, condition := range readWorker(t, namespace, name).Status.Conditions {
		if condition.Type == controller.CondReady {
			return &condition
		}
	}
	return nil
}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within 15 seconds", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
