package manifests

import (
	"fmt"
	"os"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// One control plane serves the package: starting one takes about four
// seconds, and every test here paid it. A test isolates its objects in a
// namespace of its own through h.NewNamespace.
var shared *envtest.Harness

func TestMain(m *testing.M) {
	h, err := envtest.StartMain()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	shared = h
	code := m.Run()
	if err := h.Close(); err != nil && code == 0 {
		fmt.Fprintln(os.Stderr, "stopping the control plane:", err)
		code = 1
	}
	os.Exit(code)
}

// controlPlane returns the control plane of the package.
func controlPlane(t *testing.T) *envtest.Harness {
	t.Helper()
	if shared == nil {
		t.Fatal("the control plane of the package is not started")
	}
	return shared
}

// installRBAC creates, once for the package, the namespace of the
// controller, the namespace of the credentials, the service account,
// the roles, and the bindings as the files hold them. A second call
// finds them and changes nothing.
func installRBAC(t *testing.T, h *envtest.Harness) {
	t.Helper()
	ctx := t.Context()
	install := func(resource dynamic.ResourceInterface, doc *unstructured.Unstructured) error {
		_, err := resource.Create(ctx, doc, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("creating %s %s: %w", doc.GetKind(), doc.GetName(), err)
		}
		return nil
	}
	namespaces := h.Client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"})
	for _, name := range []string{controllerNamespace, credentialsNamespace, "default"} {
		if err := install(namespaces, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": name},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"role.yaml", "role_bindings.yaml", "../manager/serviceaccount.yaml"} {
		for _, doc := range readRBAC(t, name) {
			resource, err := h.ResourceFor(doc)
			if err != nil {
				t.Fatal(err)
			}
			if err := install(resource, doc); err != nil {
				t.Fatal(err)
			}
		}
	}
}
