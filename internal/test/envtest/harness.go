// Package envtest starts a Kubernetes control plane for tests, installs the
// project's CRDs into it, and applies YAML fixtures through the dynamic client.
package envtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	yamlv3 "go.yaml.in/yaml/v3"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/crdcheck"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"
)

// CRDDir is the directory holding the CRD manifests, relative to the repository root.
const CRDDir = "api/kworkerd.io/v1alpha1"

// Harness is a running control plane with the project's CRDs installed.
type Harness struct {
	Env    *envtest.Environment
	Config *rest.Config
	Client dynamic.Interface
	// Typed is the typed client of controller-runtime, built with Scheme.
	// It is what the controller uses, and it talks to the API server
	// directly: it has no cache.
	Typed ctrlclient.Client
	// Scheme holds the types of api/v1alpha1 and no other type.
	Scheme *k8sruntime.Scheme
	// coreTyped is the client of ManagerClient, built on first use.
	coreTyped ctrlclient.Client
	mapper    apimeta.RESTMapper
}

// Start starts a control plane for one test, installs every CRD in CRDDir,
// and stops it when the test ends. See StartMain for a control plane that
// serves a whole package.
func Start(t testing.TB) *Harness {
	t.Helper()
	h, err := StartMain()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Logf("stopping the control plane: %v", err)
		}
	})
	return h
}

// StartMain starts a control plane, installs every CRD in CRDDir, and waits
// until the API server serves them. The caller stops it with Close.
func StartMain() (*Harness, error) {
	if err := checkAssets(); err != nil {
		return nil, err
	}
	env := &envtest.Environment{AttachControlPlaneOutput: true}
	// A cluster enables OwnerReferencesPermissionEnforcement by default;
	// envtest does not. Under it, a child that blocks the deletion of
	// its owner is written only by an account that can update the
	// finalizers of the owner: the manager holds that right for its
	// children, and a test that lacks it fails here as it would there.
	env.ControlPlane.GetAPIServer().Configure().Append("enable-admission-plugins", "OwnerReferencesPermissionEnforcement")
	cfg, err := env.Start()
	if err != nil {
		return nil, fmt.Errorf("starting the control plane: %w", err)
	}
	h, err := newHarness(env, cfg)
	if err != nil {
		_ = env.Stop()
		return nil, err
	}
	if err := h.installCRDs(context.Background()); err != nil {
		_ = env.Stop()
		return nil, fmt.Errorf("installing the CRDs: %w", err)
	}
	return h, nil
}

// Close stops the control plane.
func (h *Harness) Close() error {
	return h.Env.Stop()
}

func newHarness(env *envtest.Environment, cfg *rest.Config) (*Harness, error) {
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the dynamic client: %w", err)
	}
	httpClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the HTTP client: %w", err)
	}
	// The lazy mapper reloads its discovery data when it meets a group it has not seen.
	mapper, err := apiutil.NewDynamicRESTMapper(cfg, httpClient)
	if err != nil {
		return nil, fmt.Errorf("creating the REST mapper: %w", err)
	}
	scheme := k8sruntime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("adding the API types to the scheme: %w", err)
	}
	// The client is built before the CRDs are installed: the lazy mapper
	// reloads when it first meets the group.
	typed, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: scheme, Mapper: mapper})
	if err != nil {
		return nil, fmt.Errorf("creating the typed client: %w", err)
	}
	return &Harness{Env: env, Config: cfg, Client: client, Typed: typed, Scheme: scheme, mapper: mapper}, nil
}

// ManagerClient returns a typed client on the scheme the manager builds:
// the core types of Kubernetes and the types of api/v1alpha1. It talks to
// the API server directly, like the client of the manager for writes.
func (h *Harness) ManagerClient() (ctrlclient.Client, error) {
	if h.coreTyped != nil {
		return h.coreTyped, nil
	}
	scheme := k8sruntime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("adding the core types to the scheme: %w", err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("adding the API types to the scheme: %w", err)
	}
	typed, err := ctrlclient.New(h.Config, ctrlclient.Options{Scheme: scheme, Mapper: h.mapper})
	if err != nil {
		return nil, fmt.Errorf("creating the typed client: %w", err)
	}
	h.coreTyped = typed
	return typed, nil
}

// checkAssets fails with a hint when the control-plane binaries cannot be found.
func checkAssets() error {
	dir := os.Getenv("KUBEBUILDER_ASSETS")
	if dir == "" {
		return errors.New("KUBEBUILDER_ASSETS is not set; run hack/test.sh, or set it to the path printed by " +
			"`go -C tools tool setup-envtest use <version> -p path`")
	}
	// #nosec G703 -- envtest helper reads local control-plane binary directory from setup-envtest.
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("KUBEBUILDER_ASSETS points to %q, which cannot be read: %w", dir, err)
	}
	return nil
}

// installCRDs creates every CRD under CRDDir and waits for it to become established.
// A condition that is not established yet is not an error: the poll keeps waiting for it.
// An invalid CRD is reported with its file and the API server's reason.
func (h *Harness) installCRDs(ctx context.Context) error {
	paths, err := CRDFiles()
	if err != nil {
		return err
	}
	client, err := apiextensionsclientset.NewForConfig(h.Config)
	if err != nil {
		return err
	}
	for _, path := range paths {
		// #nosec G304 -- envtest helper loads YAML/CRD manifest from repo directory.
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(data, crd); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if _, err := client.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, crd, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			return established(ctx, client, crd.Name)
		}); err != nil {
			return fmt.Errorf("%s: %w; %s", path, err, describeCRDState(ctx, client, crd.Name))
		}
	}
	return nil
}

func established(ctx context.Context, client apiextensionsclientset.Interface, name string) (bool, error) {
	crd, err := client.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, nil // keep waiting; the timeout report repeats the request
	}
	for _, c := range crd.Status.Conditions {
		if c.Type == apiextensionsv1.Established {
			return c.Status == apiextensionsv1.ConditionTrue, nil
		}
	}
	return false, nil
}

// describeCRDState explains why a CRD is not established, for the timeout error.
func describeCRDState(ctx context.Context, client apiextensionsclientset.Interface, name string) string {
	crd, err := client.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "reading the CRD failed: " + err.Error()
	}
	if len(crd.Status.Conditions) == 0 {
		return "the CRD has no status conditions yet"
	}
	parts := make([]string, 0, len(crd.Status.Conditions))
	for _, c := range crd.Status.Conditions {
		parts = append(parts, fmt.Sprintf("%s=%s (%s) %s", c.Type, c.Status, c.Reason, c.Message))
	}
	return strings.Join(parts, "; ")
}

// ApplyResult reports how many documents a file held and how many were created.
type ApplyResult struct {
	Parsed  int
	Applied int
}

// ApplyFile creates every object in a multi-document YAML file, in file order.
// A relative path is taken to be relative to the repository root. An object
// without a namespace goes to the default namespace. Right before it creates
// an object, it creates the namespace the object lives in when that namespace
// is missing. Empty documents are skipped and not counted.
func (h *Harness) ApplyFile(ctx context.Context, path string) (ApplyResult, error) {
	var result ApplyResult
	if !filepath.IsAbs(path) {
		root := rootDir()
		path = filepath.Join(root, path)
	}
	// #nosec G304 -- envtest helper loads YAML/CRD manifest from repo directory.
	data, err := os.ReadFile(path)
	if err != nil {
		return result, err
	}
	docs, err := readDocuments(data)
	if err != nil {
		return result, fmt.Errorf("%s: %w", path, err)
	}
	result.Parsed = len(docs)
	for i, obj := range docs {
		mapping, err := h.mappingFor(obj)
		if err != nil {
			return result, describe(path, i, obj, err)
		}
		namespace := ""
		if mapping.Scope.Name() == apimeta.RESTScopeNameNamespace {
			namespace = obj.GetNamespace()
			if namespace == "" {
				namespace = "default"
				obj.SetNamespace(namespace)
			}
			if err := h.ensureNamespace(ctx, obj); err != nil {
				return result, describe(path, i, obj, err)
			}
		}
		if _, err := h.Client.Resource(mapping.Resource).Namespace(namespace).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return result, describe(path, i, obj, err)
		}
		result.Applied++
	}
	return result, nil
}

func describe(path string, index int, obj *unstructured.Unstructured, err error) error {
	return fmt.Errorf("%s: document %d (%s): %w", path, index, obj.GroupVersionKind().String()+" "+obj.GetName(), err)
}

// ensureNamespace creates the namespace an object lives in when it is missing.
// It is a no-op for cluster-scoped objects and for Namespace objects.
func (h *Harness) ensureNamespace(ctx context.Context, obj *unstructured.Unstructured) error {
	name := obj.GetNamespace()
	gvk := obj.GroupVersionKind()
	if name == "" || (gvk.Kind == "Namespace" && gvk.Group == "") {
		return nil
	}
	namespaces := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"})
	if _, err := namespaces.Get(ctx, name, metav1.GetOptions{}); err == nil || !apierrors.IsNotFound(err) {
		return err
	}
	ns := &unstructured.Unstructured{}
	ns.SetAPIVersion("v1")
	ns.SetKind("Namespace")
	ns.SetName(name)
	if _, err := namespaces.Create(ctx, ns, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating namespace %s: %w", name, err)
	}
	return nil
}

// mappingFor resolves the resource of an object.
func (h *Harness) mappingFor(obj *unstructured.Unstructured) (*apimeta.RESTMapping, error) {
	gvk := obj.GroupVersionKind()
	return h.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
}

// ResourceFor returns the client for the resource of an object. The client is
// namespace-scoped for a namespaced resource and cluster-scoped otherwise.
func (h *Harness) ResourceFor(obj *unstructured.Unstructured) (dynamic.ResourceInterface, error) {
	mapping, err := h.mappingFor(obj)
	if err != nil {
		return nil, err
	}
	if mapping.Scope.Name() == apimeta.RESTScopeNameNamespace {
		return h.Client.Resource(mapping.Resource).Namespace(obj.GetNamespace()), nil
	}
	return h.Client.Resource(mapping.Resource), nil
}

// NewNamespace creates a namespace with a unique name and deletes it when t ends.
func (h *Harness) NewNamespace(t testing.TB) string {
	t.Helper()
	name := UniqueName("test")
	ns := &unstructured.Unstructured{}
	ns.SetAPIVersion("v1")
	ns.SetKind("Namespace")
	ns.SetName(name)
	if _, err := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).Create(t.Context(), ns, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating namespace %s: %v", name, err)
	}
	t.Cleanup(func() {
		// envtest runs no namespace controller: a deleted namespace stays
		// Terminating and its Workers stay listed by the cluster-wide cache of
		// every later test. Delete with Background propagation first (stamping
		// DeletionTimestamp so controllers cannot re-add PurgeFinalizer), then
		// strip remaining finalizers on any Worker stuck in Terminating.
		background := metav1.DeletePropagationBackground
		workers := h.Client.Resource(schema.GroupVersionResource{Group: v1alpha1.GroupVersion.Group, Version: v1alpha1.GroupVersion.Version, Resource: "workers"}).Namespace(name)
		_ = workers.DeleteCollection(context.Background(), metav1.DeleteOptions{PropagationPolicy: &background}, metav1.ListOptions{})
		if list, err := workers.List(context.Background(), metav1.ListOptions{}); err == nil {
			for i := range list.Items {
				if len(list.Items[i].GetFinalizers()) == 0 {
					continue
				}
				_, _ = workers.Patch(context.Background(), list.Items[i].GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
			}
		}
		_ = h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).Delete(context.Background(), name, metav1.DeleteOptions{})
	})
	return name
}

var uniqueCounter atomic.Int64

// UniqueName returns a name that is unique within and across test runs. The
// suffix has at most 17 characters, so a prefix of up to 32 characters keeps
// the name within the 50-character limit of Worker names.
func UniqueName(prefix string) string {
	n := uint64(time.Now().UnixNano())<<16 | uint64(uniqueCounter.Add(1)&0xffff)
	return prefix + "-" + strconv.FormatUint(n, 36)
}

// readDocuments decodes the non-empty documents of a YAML stream.
func readDocuments(data []byte) ([]*unstructured.Unstructured, error) {
	var docs []*unstructured.Unstructured
	dec := yamlv3.NewDecoder(bytes.NewReader(data))
	for {
		var node yamlv3.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid YAML: %w", err)
		}
		if len(node.Content) == 0 || isNullScalar(node.Content[0]) {
			continue
		}
		raw, err := yamlv3.Marshal(node.Content[0])
		if err != nil {
			return nil, err
		}
		jsonData, err := yaml.YAMLToJSON(raw)
		if err != nil {
			return nil, err
		}
		object := map[string]any{}
		if err := json.Unmarshal(jsonData, &object); err != nil {
			return nil, err
		}
		docs = append(docs, &unstructured.Unstructured{Object: object})
	}
	return docs, nil
}

// isNullScalar reports whether a node is the null that a document without
// content decodes to, such as an empty document between two `---` lines.
func isNullScalar(node *yamlv3.Node) bool {
	return node.Kind == yamlv3.ScalarNode && node.Tag == "!!null"
}

// CRDFiles returns the absolute paths of the CRD manifests under CRDDir.
func CRDFiles() ([]string, error) {
	return crdcheck.CRDPaths(filepath.Join(rootDir(), CRDDir))
}

// Documents decodes the non-empty documents of a YAML stream.
func Documents(data []byte) ([]*unstructured.Unstructured, error) {
	return readDocuments(data)
}

// rootDir is the repository root, found from this file's location so that tests
// do not depend on the working directory.
func rootDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

// ExamplesDir is the directory holding the example manifests, relative to the repository root.
const ExamplesDir = "examples"

// ExampleFiles returns every YAML file in ExamplesDir.
func ExampleFiles() ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(rootDir(), ExamplesDir, "*.y*ml"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no YAML files in %s", ExamplesDir)
	}
	for i, path := range paths {
		rel, err := filepath.Rel(rootDir(), path)
		if err != nil {
			return nil, err
		}
		paths[i] = filepath.ToSlash(rel)
	}
	return paths, nil
}
