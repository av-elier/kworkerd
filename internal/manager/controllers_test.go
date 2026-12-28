package manager_test

import (
	"context"

	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/manager"
)

// managerForTest returns options for a manager without leader election.
func managerForTest(t *testing.T, namespace string) manager.Options {
	t.Helper()
	o := shortLease(t)
	o.LeaderElect = false
	o.SystemNamespace = namespace
	return o
}

// eventually waits until the condition holds or fails the test.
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

// runManager runs the manager in the background until the test ends.
func runManager(t *testing.T, m *manager.Manager, config *rest.Config) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, config) }()
	t.Cleanup(func() {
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
	eventually(t, "the manager to be elected", func() bool {
		select {
		case <-m.Elected():
			return true
		default:
			return false
		}
	})
}

// countingClient counts every write that goes through it and succeeds,
// status writes included, by namespace. A write the API server refused,
// such as a patch that met a conflict, is kept in the trail and is not
// counted: the object was not changed.
type countingClient struct {
	ctrlclient.Client
	mu     sync.Mutex
	writes map[string]int
	// trail is every write in its order, with what the API server
	// answered, for a test that needs to tell them apart.
	trail []string
	// reads counts, by name, the ClusterStores the store controller read.
	reads map[string]int
}

// count records a write under "namespace/name"; a cluster-scoped object
// is counted under "/name". Only a write that succeeded is counted.
func (c *countingClient) count(obj ctrlclient.Object, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := obj.GetNamespace() + "/" + obj.GetName()
	note := ""
	if err != nil {
		note = " (refused: " + err.Error() + ")"
	}
	c.trail = append(c.trail, fmt.Sprintf("%s %T%s", key, obj, note))
	if err != nil {
		return
	}
	if c.writes == nil {
		c.writes = map[string]int{}
	}
	c.writes[key]++
}

// Get counts the reads of a ClusterStore: the store controller reads
// its store once per reconcile, so the count says how often a store was
// reconciled.
func (c *countingClient) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	err := c.Client.Get(ctx, key, obj, opts...)
	if _, isStore := obj.(*v1alpha1.ClusterStore); isStore && err == nil {
		c.mu.Lock()
		if c.reads == nil {
			c.reads = map[string]int{}
		}
		c.reads[key.Name]++
		c.mu.Unlock()
	}
	return err
}

// readsOf returns how often the store was read by its controller.
func (c *countingClient) readsOf(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads[name]
}

// recorded returns the writes in their order.
func (c *countingClient) recorded() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.trail...)
}

// total returns the writes on the named objects; a name without a
// namespace is a cluster-scoped one.
func (c *countingClient) total(names ...string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	sum := 0
	for _, name := range names {
		if i := strings.IndexByte(name, '/'); i < 0 {
			name = "/" + name
		}
		sum += c.writes[name]
	}
	return sum
}

func (c *countingClient) Create(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
	err := c.Client.Create(ctx, obj, opts...)
	c.count(obj, err)
	return err
}

func (c *countingClient) Update(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.UpdateOption) error {
	err := c.Client.Update(ctx, obj, opts...)
	c.count(obj, err)
	return err
}

func (c *countingClient) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
	err := c.Client.Patch(ctx, obj, patch, opts...)
	c.count(obj, err)
	return err
}

func (c *countingClient) Delete(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.DeleteOption) error {
	err := c.Client.Delete(ctx, obj, opts...)
	c.count(obj, err)
	return err
}

func (c *countingClient) DeleteAllOf(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.DeleteAllOfOption) error {
	err := c.Client.DeleteAllOf(ctx, obj, opts...)
	c.count(obj, err)
	return err
}

// countingStatus is the status sub-resource of the counting client.
type countingStatus struct {
	ctrlclient.SubResourceClient
	parent *countingClient
}

func (s *countingStatus) Create(ctx context.Context, obj ctrlclient.Object, subResource ctrlclient.Object, opts ...ctrlclient.SubResourceCreateOption) error {
	err := s.SubResourceClient.Create(ctx, obj, subResource, opts...)
	s.parent.count(obj, err)
	return err
}

func (s *countingStatus) Update(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.SubResourceUpdateOption) error {
	err := s.SubResourceClient.Update(ctx, obj, opts...)
	s.parent.count(obj, err)
	return err
}

func (s *countingStatus) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.SubResourcePatchOption) error {
	err := s.SubResourceClient.Patch(ctx, obj, patch, opts...)
	s.parent.count(obj, err)
	return err
}

func (c *countingClient) Status() ctrlclient.SubResourceWriter {
	return &countingStatus{SubResourceClient: c.SubResource("status"), parent: c}
}

type secretGetRecord struct {
	name   string
	accept string
}

// requestCounter counts Secret/ConfigMap watch/list/get and PATCH requests
// sent by the manager.
type requestCounter struct {
	mu      sync.Mutex
	watches int
	lists   int
	gets    int
	patches int
	// patchPaths records "METHOD path" for every PATCH (for idle diagnostics).
	patchPaths []string
	// cmWatches counts ConfigMap watches opened (e.g. standby must be 0).
	cmWatches int
	// namespaces are the namespaces named by the lists and the watches.
	namespaces []string
	// getNames records "namespace/name" for each Secret GET.
	getNames []string
	// getRecords records "namespace/name" and Accept header for each Secret GET.
	getRecords []secretGetRecord
	// listWatchAccepts records Accept headers on Secret and ConfigMap list/watch requests.
	listWatchAccepts []string
}

type countingTransport struct {
	transport http.RoundTripper
	counter   *requestCounter
}

// namespaceOf returns the namespace a request for Secrets names, in
// its path or in its query, and an empty string for the whole cluster.
func namespaceOf(req *http.Request) string {
	if namespace := req.URL.Query().Get("namespace"); namespace != "" {
		return namespace
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(parts) >= 5 && parts[2] == "namespaces" {
		return parts[3]
	}
	return ""
}

// RoundTrip counts the requests for Secrets; a list or a watch also
// records the namespace it names, empty for the whole cluster.
func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.counter.mu.Lock()
	if req.Method == http.MethodPatch {
		t.counter.patches++
		t.counter.patchPaths = append(t.counter.patchPaths, req.URL.Path)
	}
	if strings.HasSuffix(req.URL.Path, "/secrets") {
		if req.URL.Query().Get("watch") == "true" {
			t.counter.watches++
			t.counter.namespaces = append(t.counter.namespaces, namespaceOf(req))
			t.counter.listWatchAccepts = append(t.counter.listWatchAccepts, req.Header.Get("Accept"))
		} else if req.Method == http.MethodGet {
			t.counter.lists++
			t.counter.namespaces = append(t.counter.namespaces, namespaceOf(req))
			t.counter.listWatchAccepts = append(t.counter.listWatchAccepts, req.Header.Get("Accept"))
		}
	}
	if strings.HasSuffix(req.URL.Path, "/configmaps") {
		if req.URL.Query().Get("watch") == "true" {
			t.counter.cmWatches++
			t.counter.listWatchAccepts = append(t.counter.listWatchAccepts, req.Header.Get("Accept"))
		} else if req.Method == http.MethodGet {
			t.counter.listWatchAccepts = append(t.counter.listWatchAccepts, req.Header.Get("Accept"))
		}
	}
	if strings.Contains(req.URL.Path, "/secrets/") && req.Method == http.MethodGet {
		t.counter.gets++
		ns := namespaceOf(req)
		parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
		if len(parts) > 0 {
			fullName := ns + "/" + parts[len(parts)-1]
			t.counter.getNames = append(t.counter.getNames, fullName)
			t.counter.getRecords = append(t.counter.getRecords, secretGetRecord{
				name:   fullName,
				accept: req.Header.Get("Accept"),
			})
		}
	}
	t.counter.mu.Unlock()
	return t.transport.RoundTrip(req)
}

func (r *requestCounter) patchCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.patches
}

func (r *requestCounter) patchPathsSince(idx int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if idx >= len(r.patchPaths) {
		return nil
	}
	return append([]string(nil), r.patchPaths[idx:]...)
}

func (r *requestCounter) refWatchCounts() (secWatches, cmWatches int, accepts []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.watches, r.cmWatches, append([]string(nil), r.listWatchAccepts...)
}

func (r *requestCounter) secretRequests() (watches, lists, gets int, namespaces []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.watches, r.lists, r.gets, append([]string(nil), r.namespaces...)
}

// secretGetNames returns "namespace/name" for each Secret GET recorded.
func (r *requestCounter) secretGetNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.getNames...)
}

// secretGetRecords returns "namespace/name" and Accept header for each Secret GET.
func (r *requestCounter) secretGetRecords() []secretGetRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]secretGetRecord(nil), r.getRecords...)
}

// countingConfig returns a copy of the configuration whose transport
// counts the requests to Secrets.
func countingConfig(_ *testing.T, config *rest.Config) (*rest.Config, *requestCounter) {
	counter := &requestCounter{}
	copy := rest.CopyConfig(config)
	copy.WrapTransport = func(transport http.RoundTripper) http.RoundTripper {
		return &countingTransport{transport: transport, counter: counter}
	}
	return copy, counter
}

// TestSecretsAreNeverCached reads a Secret through the manager's client
// and checks on the wire that no watch on Secrets was ever opened.
func TestSecretsAreNeverCached(t *testing.T) {
	h := controlPlane(t)
	c, err := h.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	ns := h.NewNamespace(t)
	config, counter := countingConfig(t, h.Config)
	m, err := manager.New(managerForTest(t, ns), &logBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	var runtimeClient ctrlclient.Client
	if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, _ *manager.Manager) error {
		runtimeClient = mgr.GetClient()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runManager(t, m, config)
	eventually(t, "the key to be read", func() bool { return m.Holder().Ready() })
	secret := &corev1.Secret{Data: map[string][]byte{"value": []byte("a value")}}
	secret.Name = "tenant"
	secret.Namespace = ns
	if err := c.Create(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	read := &corev1.Secret{}
	if err := runtimeClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "tenant"}, read); err != nil {
		t.Fatalf("a Secret read through the manager's client failed: %v", err)
	}
	if string(read.Data["value"]) != "a value" {
		t.Errorf("the Secret was read as %v", read.Data)
	}
	time.Sleep(2 * time.Second)
	watches, lists, gets, _ := counter.secretRequests()
	if watches != 0 || lists != 0 {
		t.Errorf("the manager sent %d watches and %d lists of Secrets; an informer would have sent both", watches, lists)
	}
	if gets < 2 {
		t.Errorf("the manager sent %d GET requests for a Secret, want at least the key and the tenant Secret", gets)
	}
}

func TestRegisterErrorStopsRun(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	m, err := manager.New(managerForTest(t, ns), &logBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("a registration that fails")
	if err := m.Register(func(context.Context, ctrl.Manager, *manager.Manager) error { return failure }); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(t.Context(), h.Config); err == nil || !strings.Contains(err.Error(), failure.Error()) {
		t.Errorf("Run returned %v, want the error of the registration", err)
	}
}

func TestRegisterAfterRunIsRefused(t *testing.T) {
	h := controlPlane(t)
	o := shortLease(t)
	o.SystemNamespace = h.NewNamespace(t)
	m, err := manager.New(o, &logBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Register(func(context.Context, ctrl.Manager, *manager.Manager) error { return nil }); err != nil {
		t.Errorf("Register before Run was refused: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, h.Config) }()
	eventually(t, "the key to be read", func() bool { return m.Holder().Ready() })
	if err := m.Register(func(context.Context, ctrl.Manager, *manager.Manager) error { return nil }); err == nil {
		t.Error("Register after Run was accepted")
	}
	if err := m.Configure(func(*ctrl.Options) {}); err == nil {
		t.Error("Configure after Run was accepted")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the manager stopped with an error: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the manager did not stop within 20 seconds")
	}
}

func TestConfigureRunsBeforeTheManagerIsBuilt(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	o := managerForTest(t, ns)
	m, err := manager.New(o, &logBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	// The metrics server is turned off through the options the manager is
	// built with: nothing listens on its port.
	if err := m.Configure(func(options *ctrl.Options) { options.Metrics.BindAddress = "0" }); err != nil {
		t.Fatal(err)
	}
	runManager(t, m, h.Config)
	conn, err := net.DialTimeout("tcp", o.MetricsBindAddress, 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Errorf("something listens on %s although the metrics server was turned off", o.MetricsBindAddress)
	}
	if got := m.Options().SystemNamespace; got != ns {
		t.Errorf("Options().SystemNamespace is %q, want %q", got, ns)
	}
	if _, err := m.Direct(); err != nil {
		t.Errorf("Direct after Run: %v", err)
	}
}
