package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
)

func refsTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

type getCountingReader struct {
	ctrlclient.Reader
	gets map[string]int
}

func (r *getCountingReader) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	if r.gets == nil {
		r.gets = map[string]int{}
	}
	r.gets[key.Namespace+"/"+key.Name]++
	return r.Reader.Get(ctx, key, obj, opts...)
}

func baseRefsWorker(ns, name string) *v1alpha1.Worker {
	return &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: "w-uid-1"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"}},
		},
	}
}

func TestIsKworkerdManagedObject(t *testing.T) {
	labelOnly := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{ManagedByLabel: ManagedByValue}},
	}
	if !isKworkerdManagedObject(labelOnly) {
		t.Fatal("label-only managed Secret must be treated as managed")
	}
	ownerOnly := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: v1alpha1.GroupVersion.String(),
				Kind:       "Worker",
				Name:       "sibling",
				UID:        "sibling-uid",
			}},
		},
	}
	if !isKworkerdManagedObject(ownerOnly) {
		t.Fatal("OwnerReference-only managed Secret (label removed) must be treated as managed")
	}
	foreignOwner := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "other",
				UID:        "other-uid",
			}},
		},
	}
	if isKworkerdManagedObject(foreignOwner) {
		t.Fatal("unrelated Deployment-owned ConfigMap must not be treated as managed")
	}
	wrongGVWorker := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "other.example.com/v1",
				Kind:       "Worker",
				Name:       "other",
				UID:        "other-uid",
			}},
		},
	}
	if isKworkerdManagedObject(wrongGVWorker) {
		t.Fatal("Kind=Worker under a foreign APIVersion must not be treated as managed")
	}
}

func TestValidateStaticRefNames(t *testing.T) {
	w := baseRefsWorker("ns", "wk")
	if err := validateWorkerConfigMapRefName(w, SourceConfigMapName(w), "spec.env.configMapRefs[0].name"); err == nil {
		t.Fatal("expected SourceConfigMapName rejected")
	}
	if err := validateWorkerConfigMapRefName(w, EnvOverlayConfigMapName(w), "spec.env.configMapRefs[0].name"); err == nil {
		t.Fatal("expected EnvOverlayConfigMapName rejected")
	}
	if err := validateWorkerConfigMapRefName(w, StoreCAName(w), "spec.env.configMapRefs[0].name"); err == nil {
		t.Fatal("expected StoreCAName rejected")
	}
	if err := validateWorkerConfigMapRefName(w, RegistryCAName(w), "spec.env.configMapRefs[0].name"); err == nil {
		t.Fatal("expected RegistryCAName rejected")
	}
	if err := validateWorkerConfigMapRefName(w, "BAD_NAME", "spec.env.configMapRefs[0].name"); err == nil {
		t.Fatal("expected invalid DNS-1123 ConfigMap name rejected")
	}
	if err := validateWorkerConfigMapRefName(w, "app-config", "spec.env.configMapRefs[0].name"); err != nil {
		t.Fatalf("unexpected error on valid ConfigMap name: %v", err)
	}
	if err := validateServiceAccountName("BAD_SA"); err == nil {
		t.Fatal("expected invalid DNS-1123 ServiceAccount name rejected")
	}
	if err := validateServiceAccountName("worker-sa"); err != nil {
		t.Fatalf("unexpected error on valid ServiceAccount name: %v", err)
	}
	// Verify resolveResources wires both static checks directly.
	badSA := baseRefsWorker("ns", "wk")
	badSA.Spec.Runtime = &v1alpha1.WorkerRuntime{ServiceAccountName: ptr.To("BAD_SA")}
	if _, err := resolveResources(badSA, "kworkerd-controller"); err == nil {
		t.Fatal("resolveResources must reject invalid serviceAccountName")
	}
	badCM := baseRefsWorker("ns", "wk")
	badCM.Spec.Env = &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: SourceConfigMapName(badCM)}}}
	if _, err := resolveResources(badCM, "kworkerd-controller"); err == nil {
		t.Fatal("resolveResources must reject operator-managed configMapRefs[0].name")
	}
}

func TestResolveWorkerRefsAllSevenPaths(t *testing.T) {
	scheme := refsTestScheme(t)
	const ns = "tenant"
	const secretCanary = "SUPER_SECRET_CANARY_63"
	const rawKey = "sensitive_raw_key_name"

	t.Run("happy path collects runtime refDigestEntries and excludes pull secrets", func(t *testing.T) {
		w := baseRefsWorker(ns, "wk")
		w.Spec.Source = v1alpha1.WorkerSource{
			OCI: &v1alpha1.WorkerSourceOCI{
				Reference:      "ghcr.io/acme/w@sha256:" + strings.Repeat("a", 64),
				PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "oci-pull"}},
			},
		}
		w.Spec.Env = &v1alpha1.WorkerEnv{
			ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{
				{Name: "cm-ok", Keys: []v1alpha1.KeyMapping{{Key: "k1"}, {Key: "bin-utf8"}}},
				{Name: "cm-absent", Optional: ptr.To(true)},
			},
			SecretRefs: []v1alpha1.SecretKeyRef{
				{Name: "sec-ok", Keys: []v1alpha1.KeyMapping{{Key: "s1"}}},
				{Name: "sec-absent", Optional: ptr.To(true)},
			},
			SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{
				{Name: "sec-ok"},
				{Name: "ss-absent", Optional: ptr.To(true)},
			},
		}
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			ServiceAccountName: ptr.To("wk-sa"),
			ImagePullSecrets:   []v1alpha1.LocalObjectRef{{Name: "img-dockercfg"}},
			Telemetry: &v1alpha1.WorkerTelemetry{
				Mode:                 ptr.To("otlp"),
				OTLPEndpoint:         ptr.To("https://otel.example.com"),
				OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "otel-sec"},
			},
		}
		cl := &getCountingReader{Reader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "cm-ok", UID: "cm-uid", ResourceVersion: "11"},
				Data:       map[string]string{"k1": "v1"},
				BinaryData: map[string][]byte{"bin-utf8": []byte("hello")},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sec-ok", UID: "sec-uid", ResourceVersion: "22"},
				Data:       map[string][]byte{"s1": []byte(secretCanary)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "oci-pull", UID: "pull-uid", ResourceVersion: "33"},
				Type:       corev1.SecretTypeDockerConfigJson,
				Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "img-dockercfg", UID: "dcfg-uid", ResourceVersion: "44"},
				Type:       corev1.SecretTypeDockercfg,
				Data:       map[string][]byte{corev1.DockerConfigKey: []byte(`{}`)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "otel-sec", UID: "otel-uid", ResourceVersion: "55"},
				Data:       map[string][]byte{"headers": []byte("authorization=Bearer%20tok")},
			},
			&corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wk-sa", UID: "sa-uid", ResourceVersion: "66"},
			},
		).Build()}

		ssEnv, refVersions, absentCMs, absentSecs, inputsCond, invErr, err := resolveWorkerRefs(t.Context(), cl, w, "kworkerd-controller")
		if err != nil || invErr != nil || inputsCond != nil {
			t.Fatalf("unexpected failure: err=%v invErr=%v inputsCond=%+v", err, invErr, inputsCond)
		}
		if !absentCMs["cm-absent"] || absentCMs["cm-ok"] {
			t.Fatalf("unexpected absentCMs: %+v", absentCMs)
		}
		if !absentSecs["sec-absent"] || absentSecs["sec-ok"] {
			t.Fatalf("unexpected absentSecs: %+v", absentSecs)
		}
		if len(ssEnv) != 1 || ssEnv[0].Name != "S1" {
			t.Fatalf("unexpected secretsStoreEnv: %+v", ssEnv)
		}
		// sec-ok is referenced by both secretRefs and secretsStoreRefs -> 1 Get.
		if got := cl.gets[ns+"/sec-ok"]; got != 1 {
			t.Fatalf("sec-ok fetched %d times, want 1 via secretMemo", got)
		}
		// ss-absent is missing optional; ensure NotFound memoization works when shared.
		kinds := map[string]refDigestEntry{}
		for _, e := range refVersions {
			if e.kind == "pull" || e.name == "oci-pull" || e.name == "img-dockercfg" {
				t.Fatalf("pull secret leaked into refVersions: %+v", e)
			}
			kinds[e.kind+":"+e.name] = e
		}
		want := map[string]refDigestEntry{
			"cm:cm-ok":                {kind: "cm", name: "cm-ok", uid: "cm-uid", resourceVersion: "11"},
			"cm:cm-absent":            {kind: "cm", name: "cm-absent"},
			"secret:sec-ok":           {kind: "secret", name: "sec-ok", uid: "sec-uid", resourceVersion: "22"},
			"secret:sec-absent":       {kind: "secret", name: "sec-absent"},
			"secrets-store:sec-ok":    {kind: "secrets-store", name: "sec-ok", uid: "sec-uid", resourceVersion: "22"},
			"secrets-store:ss-absent": {kind: "secrets-store", name: "ss-absent"},
			"otlp-secret:otel-sec":    {kind: "otlp-secret", name: "otel-sec", uid: "otel-uid", resourceVersion: "55"},
			"sa:wk-sa":                {kind: "sa", name: "wk-sa", uid: "sa-uid", resourceVersion: ""},
		}
		if len(kinds) != len(want) {
			t.Fatalf("got %d entries (%+v), want %d (%+v)", len(kinds), kinds, len(want), want)
		}
		for k, wEntry := range want {
			if gEntry := kinds[k]; gEntry != wEntry {
				t.Fatalf("entry %s = %+v, want %+v", k, gEntry, wEntry)
			}
		}
	})

	t.Run("NotFound memoization hits direct once across two fields", func(t *testing.T) {
		w := baseRefsWorker(ns, "wk")
		w.Spec.Env = &v1alpha1.WorkerEnv{
			SecretRefs:       []v1alpha1.SecretKeyRef{{Name: "shared-missing", Optional: ptr.To(true)}},
			SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: "shared-missing", Optional: ptr.To(true)}},
		}
		cl := &getCountingReader{Reader: fake.NewClientBuilder().WithScheme(scheme).Build()}
		_, _, _, _, inputsCond, invErr, err := resolveWorkerRefs(t.Context(), cl, w, "kworkerd-controller")
		if err != nil || invErr != nil || inputsCond != nil {
			t.Fatalf("unexpected failure: err=%v invErr=%v inputsCond=%+v", err, invErr, inputsCond)
		}
		if got := cl.gets[ns+"/shared-missing"]; got != 1 {
			t.Fatalf("shared-missing fetched %d times, want 1 via NotFound memo", got)
		}
	})

	t.Run("ReferenceNotFound on missing objects and missing keys hides raw key names", func(t *testing.T) {
		cases := []struct {
			name string
			objs []ctrlclient.Object
			edit func(*v1alpha1.Worker)
		}{
			{
				name: "missing configMap",
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Env = &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "m-cm"}}}
				},
			},
			{
				name: "missing configMap key",
				objs: []ctrlclient.Object{&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "m-cm"}, Data: map[string]string{"other": "1"}}},
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Env = &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "m-cm", Keys: []v1alpha1.KeyMapping{{Key: rawKey}}}}}
				},
			},
			{
				name: "missing secret",
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Env = &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: "m-sec"}}}
				},
			},
			{
				name: "missing secret key",
				objs: []ctrlclient.Object{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "m-sec"}, Data: map[string][]byte{"other": []byte(secretCanary)}}},
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Env = &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: "m-sec", Keys: []v1alpha1.KeyMapping{{Key: rawKey}}}}}
				},
			},
			{
				name: "missing pullSecretRef",
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Source = v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{
						Reference:      "ghcr.io/acme/w@sha256:" + strings.Repeat("a", 64),
						PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "m-pull"}},
					}}
				},
			},
			{
				name: "pullSecretRef missing .dockerconfigjson",
				objs: []ctrlclient.Object{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "m-pull"}, Type: corev1.SecretTypeDockercfg, Data: map[string][]byte{corev1.DockerConfigKey: []byte("{}")}}},
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Source = v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{
						Reference:      "ghcr.io/acme/w@sha256:" + strings.Repeat("a", 64),
						PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "m-pull"}},
					}}
				},
			},
			{
				name: "missing imagePullSecret",
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Runtime = &v1alpha1.WorkerRuntime{ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: "m-img"}}}
				},
			},
			{
				name: "imagePullSecret Opaque with .dockercfg only rejected",
				objs: []ctrlclient.Object{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "m-img"}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{corev1.DockerConfigKey: []byte("{}")}}},
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Runtime = &v1alpha1.WorkerRuntime{ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: "m-img"}}}
				},
			},
			{
				name: "missing otlpHeadersSecretRef",
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{
						Mode: ptr.To("otlp"), OTLPEndpoint: ptr.To("https://otel.example.com"),
						OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "m-otel"},
					}}
				},
			},
			{
				name: "otlpHeadersSecretRef missing key",
				objs: []ctrlclient.Object{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "m-otel"}, Data: map[string][]byte{"other": []byte(secretCanary)}}},
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{
						Mode: ptr.To("otlp"), OTLPEndpoint: ptr.To("https://otel.example.com"),
						OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "m-otel", Key: ptr.To(rawKey)},
					}}
				},
			},
			{
				name: "missing serviceAccountName",
				edit: func(w *v1alpha1.Worker) {
					w.Spec.Runtime = &v1alpha1.WorkerRuntime{ServiceAccountName: ptr.To("m-sa")}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				w := baseRefsWorker(ns, "wk")
				tc.edit(w)
				cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objs...).Build()
				_, _, _, _, inputsCond, invErr, err := resolveWorkerRefs(t.Context(), cl, w, "kworkerd-controller")
				if err != nil || invErr != nil {
					t.Fatalf("unexpected err=%v invErr=%v", err, invErr)
				}
				if inputsCond == nil || inputsCond.Status != False || inputsCond.Reason != ReasonReferenceNotFound {
					t.Fatalf("got inputsCond=%+v, want False/ReferenceNotFound", inputsCond)
				}
				if strings.Contains(inputsCond.Message, secretCanary) || strings.Contains(inputsCond.Message, rawKey) {
					t.Fatalf("message leaked canary or raw key name: %q", inputsCond.Message)
				}
			})
		}
	})

	t.Run("SA token and managed objects (including ownerRef-only) refused across all ref fields", func(t *testing.T) {
		saTok := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-obj"},
			Type:       corev1.SecretTypeServiceAccountToken,
			Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte("{}"), "headers": []byte("a=b")},
		}
		managedLabel := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-obj", Labels: map[string]string{ManagedByLabel: ManagedByValue}},
			Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte("{}"), "headers": []byte("a=b")},
		}
		managedOwner := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns, Name: "bad-obj",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Worker", Name: "sib", UID: "sib-uid"}},
			},
			Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte("{}"), "headers": []byte("a=b")},
		}
		secretFields := []struct {
			name string
			edit func(*v1alpha1.Worker)
		}{
			{"secretRefs", func(w *v1alpha1.Worker) {
				w.Spec.Env = &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: "bad-obj"}}}
			}},
			{"secretsStoreRefs", func(w *v1alpha1.Worker) {
				w.Spec.Env = &v1alpha1.WorkerEnv{SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: "bad-obj"}}}
			}},
			{"pullSecretRefs", func(w *v1alpha1.Worker) {
				w.Spec.Source = v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{
					Reference: "ghcr.io/acme/w@sha256:" + strings.Repeat("a", 64), PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "bad-obj"}},
				}}
			}},
			{"imagePullSecrets", func(w *v1alpha1.Worker) {
				w.Spec.Runtime = &v1alpha1.WorkerRuntime{ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: "bad-obj"}}}
			}},
			{"otlpHeadersSecretRef", func(w *v1alpha1.Worker) {
				w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{
					Mode: ptr.To("otlp"), OTLPEndpoint: ptr.To("https://otel.example.com"),
					OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "bad-obj"},
				}}
			}},
		}
		for _, kind := range []struct {
			label string
			obj   *corev1.Secret
		}{
			{"saToken", saTok},
			{"managedLabel", managedLabel},
			{"managedOwnerOnly", managedOwner},
		} {
			for _, sf := range secretFields {
				t.Run(kind.label+"/"+sf.name, func(t *testing.T) {
					w := baseRefsWorker(ns, "wk")
					sf.edit(w)
					cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(kind.obj.DeepCopy()).Build()
					_, _, _, _, inputsCond, invErr, err := resolveWorkerRefs(t.Context(), cl, w, "kworkerd-controller")
					if err != nil || inputsCond != nil || invErr == nil {
						t.Fatalf("expected invalidErr, got err=%v inputsCond=%+v invErr=%v", err, inputsCond, invErr)
					}
				})
			}
		}

		// Managed ConfigMap (label removed, OwnerReference retained) + non-UTF-8 BinaryData.
		for _, tc := range []struct {
			name string
			cm   *corev1.ConfigMap
			keys []v1alpha1.KeyMapping
		}{
			{
				name: "configMapRefs managedOwnerOnly",
				cm: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					Namespace: ns, Name: "bad-cm",
					OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Worker", Name: "sib", UID: "sib-uid"}},
				}},
			},
			{
				name: "configMapRefs non-UTF-8 binaryData",
				cm: &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-cm"},
					BinaryData: map[string][]byte{"bin": {0xff, 0xfe}},
				},
				keys: []v1alpha1.KeyMapping{{Key: "bin"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := baseRefsWorker(ns, "wk")
				w.Spec.Env = &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "bad-cm", Keys: tc.keys}}}
				cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.cm).Build()
				_, _, _, _, inputsCond, invErr, err := resolveWorkerRefs(t.Context(), cl, w, "kworkerd-controller")
				if err != nil || inputsCond != nil || invErr == nil {
					t.Fatalf("expected invalidErr, got err=%v inputsCond=%+v invErr=%v", err, inputsCond, invErr)
				}
			})
		}
	})
}

func TestRefIndexKeysAndDigestBehavior(t *testing.T) {
	w := baseRefsWorker("ns-a", "wk")
	w.Spec.Source = v1alpha1.WorkerSource{
		OCI: &v1alpha1.WorkerSourceOCI{
			Reference:      "ghcr.io/acme/w@sha256:" + strings.Repeat("a", 64),
			PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "s-pull"}, {Name: "s-shared"}},
		},
	}
	w.Spec.Env = &v1alpha1.WorkerEnv{
		ConfigMapRefs:    []v1alpha1.ConfigMapKeyRef{{Name: "cm-1"}, {Name: "cm-1"}},
		SecretRefs:       []v1alpha1.SecretKeyRef{{Name: "s-env"}, {Name: "s-shared"}},
		SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: "s-ss"}},
	}
	w.Spec.Runtime = &v1alpha1.WorkerRuntime{
		ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: "s-img"}},
		Telemetry: &v1alpha1.WorkerTelemetry{
			Mode: ptr.To("otlp"), OTLPEndpoint: ptr.To("https://otel.example.com"),
			OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "s-otel"},
		},
	}
	secKeys := SecretRefIndexKeys(w)
	wantSec := []string{"ns-a/s-env", "ns-a/s-shared", "ns-a/s-ss", "ns-a/s-pull", "ns-a/s-img", "ns-a/s-otel"}
	if strings.Join(secKeys, ",") != strings.Join(wantSec, ",") {
		t.Fatalf("SecretRefIndexKeys = %v, want %v", secKeys, wantSec)
	}
	cmKeys := ConfigMapRefIndexKeys(w)
	if len(cmKeys) != 1 || cmKeys[0] != "ns-a/cm-1" {
		t.Fatalf("ConfigMapRefIndexKeys = %v, want [ns-a/cm-1]", cmKeys)
	}

	// Digest sorts by ALL fields (kind, name, uid, resourceVersion) deterministically.
	key, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	holder := &hmackey.Holder{}
	holder.Set(key)
	opts := RuntimeOptions{WorkerdImage: "ghcr.io/av-elier/workerd@sha256:aaa", StagerImage: "ghcr.io/av-elier/kworkerd-stager@sha256:bbb"}
	d1, err := computeReconciledDigest(holder, w, opts, "", []refDigestEntry{
		{kind: "secret", name: "b", uid: "u1", resourceVersion: "1"},
		{kind: "secret", name: "a", uid: "u2", resourceVersion: "1"},
		{kind: "secret", name: "a", uid: "u1", resourceVersion: "2"},
		{kind: "secret", name: "a", uid: "u1", resourceVersion: "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := computeReconciledDigest(holder, w, opts, "", []refDigestEntry{
		{kind: "secret", name: "a", uid: "u1", resourceVersion: "1"},
		{kind: "secret", name: "a", uid: "u1", resourceVersion: "2"},
		{kind: "secret", name: "a", uid: "u2", resourceVersion: "1"},
		{kind: "secret", name: "b", uid: "u1", resourceVersion: "1"},
	})
	if err != nil || d1 != d2 {
		t.Fatalf("digest not invariant to full-field input ordering: d1=%q d2=%q err=%v", d1, d2, err)
	}
	dNil, err := computeReconciledDigest(holder, w, opts, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	dAbsent, err := computeReconciledDigest(holder, w, opts, "", []refDigestEntry{{kind: "cm", name: "opt-missing"}})
	if err != nil || dNil == dAbsent {
		t.Fatalf("digest([absent optional]) must differ from digest(nil): dNil=%q dAbsent=%q err=%v", dNil, dAbsent, err)
	}
}
