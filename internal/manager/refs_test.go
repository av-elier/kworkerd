package manager_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// TestManagerCanaryRefsAndFastRotation verifies under the real manager that:
//   - RefCache strips Data, StringData, BinaryData, Annotations (including
//     last-applied-configuration), and ManagedFields from canary Secrets and
//     ConfigMaps while preserving UID and ResourceVersion.
//   - Canary values appear in zero manager logs, zero Worker status/conditions/
//     annotations, zero <name>-env ConfigMaps, zero Deployment JSON, and zero
//     serialized metrics.Registry.Gather() samples.
//   - Rotating each indexed Secret (including a dedicated otlpHeadersSecretRef-
//     only Worker) and ConfigMap rolls sourceDigest and Deployment revision
//     annotation once in less than storeProbeInterval/2 without editing Worker.
func TestManagerCanaryRefsAndFastRotation(t *testing.T) {
	h := controlPlane(t)
	ns := h.NewNamespace(t)
	ctrl := realControllers(t)
	c, err := shared.ManagerClient()
	if err != nil {
		t.Fatal(err)
	}
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("refs-mgr")},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://refs-mgr"},
	}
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

	const (
		secEnvCanary  = "CANARY_SECRET_REF_VAL_63"
		secSSCanary   = "CANARY_SS_REF_VAL_63"
		secOtelCanary = "CANARY_OTLP_REF_VAL_63"
		cmDataCanary  = "CANARY_CM_DATA_VAL_63"
		cmBinCanary   = "CANARY_CM_BIN_VAL_63"
		annCanary     = "CANARY_LAST_APPLIED_VAL_63"
	)
	canaries := []string{secEnvCanary, secSSCanary, secOtelCanary, cmDataCanary, cmBinCanary, annCanary}

	for _, s := range []*corev1.Secret{
		{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   ns,
				Name:        "c-env",
				Annotations: map[string]string{"kubectl.kubernetes.io/last-applied-configuration": annCanary},
			},
			Data: map[string][]byte{"ENV_K": []byte(secEnvCanary)},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   ns,
				Name:        "c-ss",
				Annotations: map[string]string{"kubectl.kubernetes.io/last-applied-configuration": annCanary},
			},
			Data: map[string][]byte{"SS_K": []byte(secSSCanary)},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   ns,
				Name:        "c-otel",
				Annotations: map[string]string{"kubectl.kubernetes.io/last-applied-configuration": annCanary},
			},
			Data: map[string][]byte{"headers": []byte("authorization=" + secOtelCanary)},
		},
	} {
		if err := c.Create(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        "c-cm",
			Annotations: map[string]string{"kubectl.kubernetes.io/last-applied-configuration": annCanary},
		},
		Data:       map[string]string{"CM_K": cmDataCanary},
		BinaryData: map[string][]byte{"CM_BIN": []byte(cmBinCanary)},
	}); err != nil {
		t.Fatal(err)
	}

	// Worker 1 exercises secretRefs and secretsStoreRefs.
	wEnv := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "w-env-refs"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Env: &v1alpha1.WorkerEnv{
				SecretRefs:       []v1alpha1.SecretKeyRef{{Name: "c-env"}},
				SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: "c-ss"}},
			},
		},
	}
	// Dedicated Worker 2 references ONLY configMapRefs so dropping
	// ConfigMapRefIndex cannot be masked by another ref's Deployment event.
	wCM := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "w-cm-only"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Env: &v1alpha1.WorkerEnv{
				ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "c-cm", Keys: []v1alpha1.KeyMapping{{Key: "CM_K"}, {Key: "CM_BIN"}}}},
			},
		},
	}
	// Dedicated Worker 3 references ONLY otlpHeadersSecretRef so dropping it
	// from SecretRefIndex cannot be masked by another Worker.
	wOtel := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "w-otel-only"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
			Storage: &v1alpha1.WorkerStorage{StoreRef: ptr.To(store.Name)},
			Runtime: &v1alpha1.WorkerRuntime{
				Telemetry: &v1alpha1.WorkerTelemetry{
					Mode:                 ptr.To("otlp"),
					OTLPEndpoint:         ptr.To("https://otel.example.com:4318"),
					OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "c-otel"},
				},
			},
		},
	}
	for _, w := range []*v1alpha1.Worker{wEnv, wCM, wOtel} {
		if err := c.Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}

	waitRev := func(name string) (string, int64) {
		t.Helper()
		var rev string
		var gen int64
		eventually(t, "initial Deployment revision for "+name, func() bool {
			dep := &appsv1.Deployment{}
			if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, dep); err != nil {
				return false
			}
			rev = dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
			gen = dep.Generation
			return rev != ""
		})
		return rev, gen
	}
	envRev0, envGen0 := waitRev(wEnv.Name)
	cmRev0, cmGen0 := waitRev(wCM.Name)
	otelRev0, otelGen0 := waitRev(wOtel.Name)

	// Confirm PartialObjectMetadata RefCache strips Annotations and ManagedFields.
	for _, sName := range []string{"c-env", "c-ss", "c-otel"} {
		cached := &metav1.PartialObjectMetadata{}
		cached.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
		if err := ctrl.sources.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: sName}, cached); err != nil {
			t.Fatalf("Secret %s missing from RefCache: %v", sName, err)
		}
		if len(cached.Annotations) != 0 || len(cached.ManagedFields) != 0 || cached.UID == "" || cached.ResourceVersion == "" {
			t.Fatalf("RefCache Secret %s not properly stripped: %+v", sName, cached)
		}
	}
	cachedCM := &metav1.PartialObjectMetadata{}
	cachedCM.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMap"))
	if err := ctrl.sources.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "c-cm"}, cachedCM); err != nil {
		t.Fatalf("ConfigMap c-cm missing from RefCache: %v", err)
	}
	if len(cachedCM.Annotations) != 0 || len(cachedCM.ManagedFields) != 0 || cachedCM.UID == "" || cachedCM.ResourceVersion == "" {
		t.Fatalf("RefCache ConfigMap c-cm not properly stripped: %+v", cachedCM)
	}

	// Rotation helper: must update sourceDigest & Deployment annotation in < storeProbeInterval/2.
	maxWait := storeProbeInterval / 2
	waitRotated := func(workerName, prevRev string, prevGen int64) (string, int64) {
		t.Helper()
		deadline := time.Now().Add(maxWait)
		for time.Now().Before(deadline) {
			dep := &appsv1.Deployment{}
			if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: workerName}, dep); err == nil {
				curRev := dep.Spec.Template.Annotations[controller.ReconciledRevisionAnnotation]
				if curRev != "" && curRev != prevRev && dep.Generation > prevGen {
					return curRev, dep.Generation
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("%s did not roll within %v (storeProbeInterval=%v) after referenced object rotation", workerName, maxWait, storeProbeInterval)
		return "", 0
	}

	rotateSecret := func(secName, key, val string) {
		t.Helper()
		s := &corev1.Secret{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: secName}, s); err != nil {
			t.Fatal(err)
		}
		patch := ctrlclient.MergeFrom(s.DeepCopy())
		s.Data[key] = []byte(val)
		if err := c.Patch(t.Context(), s, patch); err != nil {
			t.Fatal(err)
		}
	}

	rotateSecret("c-env", "ENV_K", secEnvCanary+"-v2")
	envRev1, envGen1 := waitRotated(wEnv.Name, envRev0, envGen0)
	if envGen1 != envGen0+1 {
		t.Fatalf("c-env rotation caused Generation %d -> %d, want +1", envGen0, envGen1)
	}

	rotateSecret("c-ss", "SS_K", secSSCanary+"-v2")
	_, envGen2 := waitRotated(wEnv.Name, envRev1, envGen1)
	if envGen2 != envGen1+1 {
		t.Fatalf("c-ss rotation caused Generation %d -> %d, want +1", envGen1, envGen2)
	}

	cm := &corev1.ConfigMap{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "c-cm"}, cm); err != nil {
		t.Fatal(err)
	}
	cmPatch := ctrlclient.MergeFrom(cm.DeepCopy())
	cm.Data["CM_K"] = cmDataCanary + "-v2"
	if err := c.Patch(t.Context(), cm, cmPatch); err != nil {
		t.Fatal(err)
	}
	_, cmGen1 := waitRotated(wCM.Name, cmRev0, cmGen0)
	if cmGen1 != cmGen0+1 {
		t.Fatalf("c-cm rotation caused Generation %d -> %d, want +1", cmGen0, cmGen1)
	}

	rotateSecret("c-otel", "headers", "authorization="+secOtelCanary+"-v2")
	_, otelGen1 := waitRotated(wOtel.Name, otelRev0, otelGen0)
	if otelGen1 != otelGen0+1 {
		t.Fatalf("c-otel rotation caused Generation %d -> %d, want +1", otelGen0, otelGen1)
	}

	// Zero canary occurrences across logs, Worker status/annotations,
	// <name>-env ConfigMap, Deployment JSON, and metrics.Registry.Gather().
	logText := ctrl.logs.String()
	for _, wName := range []string{wEnv.Name, wCM.Name, wOtel.Name} {
		w := &v1alpha1.Worker{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: wName}, w); err != nil {
			t.Fatal(err)
		}
		wBytes, err := json.Marshal(struct {
			Annotations map[string]string
			Status      v1alpha1.WorkerStatus
		}{w.Annotations, w.Status})
		if err != nil {
			t.Fatal(err)
		}
		dep := &appsv1.Deployment{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: wName}, dep); err != nil {
			t.Fatal(err)
		}
		depBytes, err := json.Marshal(dep)
		if err != nil {
			t.Fatal(err)
		}
		for _, canary := range canaries {
			if strings.Contains(string(wBytes), canary) {
				t.Fatalf("canary %q leaked into Worker %s status/annotations", canary, wName)
			}
			if strings.Contains(string(depBytes), canary) {
				t.Fatalf("canary %q leaked into Deployment %s JSON", canary, wName)
			}
		}
	}
	for _, envOwner := range []*v1alpha1.Worker{wEnv, wCM} {
		envCM := &corev1.ConfigMap{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: controller.EnvOverlayConfigMapName(envOwner)}, envCM); err != nil {
			t.Fatal(err)
		}
		envCMBytes, err := json.Marshal(envCM)
		if err != nil {
			t.Fatal(err)
		}
		for _, canary := range canaries {
			if strings.Contains(string(envCMBytes), canary) {
				t.Fatalf("canary %q leaked into %s-env ConfigMap", canary, envOwner.Name)
			}
		}
	}
	mfs, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var metricsBuf strings.Builder
	for _, mf := range mfs {
		fmt.Fprintln(&metricsBuf, mf.String())
	}
	metricsText := metricsBuf.String()
	for _, canary := range canaries {
		if strings.Contains(logText, canary) {
			t.Fatalf("canary %q leaked into manager logs", canary)
		}
		if strings.Contains(metricsText, canary) {
			t.Fatalf("canary %q leaked into metrics.Registry.Gather()", canary)
		}
	}
}
