package manager_test

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestManagerDeploymentSelfHealingAndRotations verifies under the real
// manager that deleting a managed Deployment or <name>-source ConfigMap
// triggers immediate recreation via Owns, that watching an s3:// Secret
// rotation leaves the Deployment untouched, and that watching a CA bundle
// rotation updates kworkerd.io/store-ca-revision on the pod template.
func TestManagerDeploymentSelfHealingAndRotations(t *testing.T) {
	ensureCredentialsNamespace(t)
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	_, endpoint := newBucketFake(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	secName := envtest.UniqueName("dep-mgr-sec")
	sec := credentialsSecret(secName, accessKey)
	if err := c.Create(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
	caName := envtest.UniqueName("dep-mgr-ca")
	bundles := [2]string{projectionBundle(t, 1), projectionBundle(t, 2)}
	ca := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: credentialsNamespace, Name: caName},
		Data:       map[string]string{"ca.crt": bundles[0]},
	}
	if err := c.Create(t.Context(), ca); err != nil {
		t.Fatal(err)
	}
	store := staticStore(envtest.UniqueName("dep-mgr-store"), endpoint, secName)
	store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: caName, Namespace: credentialsNamespace}
	if err := c.Create(t.Context(), store); err != nil {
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
	w := newWorker(t, c, ns, "mgr-dep", &store.Name)
	realControllers(t)

	depKey := types.NamespacedName{Namespace: ns, Name: w.Name}
	cmKey := types.NamespacedName{Namespace: ns, Name: controller.SourceConfigMapName(w)}
	dep := &appsv1.Deployment{}
	cm := &corev1.ConfigMap{}
	eventually(t, "Deployment and source ConfigMap created", func() bool {
		return c.Get(t.Context(), depKey, dep) == nil && c.Get(t.Context(), cmKey, cm) == nil
	})
	uidDep0, uidCM0 := dep.UID, cm.UID
	caAnn0 := dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation]
	if caAnn0 == "" {
		t.Fatalf("expected %s on Deployment template", controller.StoreCARevisionAnnotation)
	}

	// Delete Deployment -> Owns watch recreates it.
	if err := c.Delete(t.Context(), dep); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Deployment recreated after deletion", func() bool {
		return c.Get(t.Context(), depKey, dep) == nil && dep.UID != uidDep0
	})
	rvDep0 := dep.ResourceVersion

	// Delete <name>-source ConfigMap -> Owns watch recreates it.
	if err := c.Delete(t.Context(), cm); err != nil {
		t.Fatal(err)
	}
	eventually(t, "source ConfigMap recreated after deletion", func() bool {
		return c.Get(t.Context(), cmKey, cm) == nil && cm.UID != uidCM0
	})

	// Rotate s3:// Secret -> projection updates, Deployment RV stays unchanged.
	secPatch := ctrlclient.MergeFrom(sec.DeepCopy())
	sec.Data["AWS_SECRET_ACCESS_KEY"] = []byte(secretKey + "-rotated")
	if err := c.Patch(t.Context(), sec, secPatch); err != nil {
		t.Fatal(err)
	}
	eventually(t, "s3 projection rotated", func() bool {
		proj := &corev1.Secret{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.StoreCredsName(w)}, proj); err != nil {
			return false
		}
		return strings.Contains(string(proj.Data[controller.ProjectionKey]), secretKey+"-rotated")
	})
	if err := c.Get(t.Context(), depKey, dep); err != nil {
		t.Fatal(err)
	}
	if dep.ResourceVersion != rvDep0 || dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation] != caAnn0 {
		t.Fatalf("s3 rotation modified Deployment: rv %s->%s ca %s->%s",
			rvDep0, dep.ResourceVersion, caAnn0, dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation])
	}

	// Rotate CA bundle -> store-ca-revision annotation updates automatically.
	caPatch := ctrlclient.MergeFrom(ca.DeepCopy())
	ca.Data["ca.crt"] = bundles[1]
	if err := c.Patch(t.Context(), ca, caPatch); err != nil {
		t.Fatal(err)
	}
	eventually(t, "CA annotation updated on Deployment", func() bool {
		if err := c.Get(t.Context(), depKey, dep); err != nil {
			return false
		}
		return dep.Spec.Template.Annotations[controller.StoreCARevisionAnnotation] != caAnn0
	})
}
