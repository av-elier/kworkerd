package controller

import (
	"context"
	"fmt"
	"slices"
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
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

type countingGetReader struct {
	ctrlclient.Reader
	gets int
}

func (c *countingGetReader) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	c.gets++
	return c.Reader.Get(ctx, key, obj, opts...)
}

func secretsStoreTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func TestNormalizeSecretsStoreName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"api-token", "API_TOKEN"},
		{"my..dot--key", "MY__DOT__KEY"},
		{"-lead_1.a-", "_LEAD_1_A_"},
		{"foo.bar", "FOO_BAR"},
		{"123num", "123NUM"},
		{"Already_OK9", "ALREADY_OK9"},
	}
	for _, tc := range cases {
		if got := NormalizeSecretsStoreName(tc.in); got != tc.want {
			t.Errorf("NormalizeSecretsStoreName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsReservedWorkerdEnvName(t *testing.T) {
	reserved := []string{
		"WORKERD_CLUSTER_BUCKET", "WORKERD_OTEL",
		"AWS_ACCESS_KEY_ID", "AWS_ENDPOINT_URL",
		"GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_FOO",
		"AZURE_CLIENT_ID", "AZURE_STORAGE_KEY",
		"OTEL_EXPORTER_OTLP_HEADERS",
		"SSL_CERT_FILE", "SSL_CERT_DIR",
		"POD_IP", "POD_NAME",
		"ECS_CONTAINER_METADATA_URI",
		"LD_PRELOAD", "LD_LIBRARY_PATH",
		"KUBERNETES_SERVICE_HOST",
		"GLIBC_TUNABLES", "MALLOC_ARENA_MAX", "RUST_BACKTRACE", "V8_FLAGS",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
		"PATH", "HOME", "TMPDIR", "TMP", "TEMP",
		"USER", "LOGNAME", "SHELL", "IFS", "ENV", "BASH_ENV",
		"NODE_OPTIONS", "GODEBUG", "HOSTALIASES", "RES_OPTIONS",
		"LOCALDOMAIN", "TZDIR", "NLSPATH", "LOCPATH", "GCONV_PATH",
		"GETCONF_DIR", "HOSTNAME",
	}
	for _, name := range reserved {
		if !isReservedWorkerdEnvName(name) {
			t.Errorf("expected %q to be reserved", name)
		}
	}
	allowed := []string{"API_TOKEN", "DB_PASS", "WORKFLOW_TOKEN", "MY_AWS_HINT", "_LEAD_1_A_"}
	for _, name := range allowed {
		if isReservedWorkerdEnvName(name) {
			t.Errorf("expected %q to be allowed", name)
		}
	}
}

func TestResolveSecretsStoreEnv(t *testing.T) {
	scheme := secretsStoreTestScheme(t)
	const (
		ns       = "prod"
		sysNS    = "kworkerd-controller"
		canary   = "SUPER_SECRET_CANARY_VALUE_999"
		canaryK  = "secret_canary_key"
		workerNm = "payments"
	)
	newWorker := func(namespace string, refs []v1alpha1.SecretsStoreKeyRef) *v1alpha1.Worker {
		return &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: workerNm},
			Spec: v1alpha1.WorkerSpec{
				Source: v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"}},
				Env:    &v1alpha1.WorkerEnv{SecretsStoreRefs: refs},
			},
		}
	}

	t.Run("keyed and keyless merge, sorted deterministically, empty value and empty secret", func(t *testing.T) {
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sec-z"},
				Data:       map[string][]byte{"z-key": []byte(canary), "empty-val": {}},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sec-a"},
				Data:       map[string][]byte{"a.key": []byte("a"), "skip": []byte("s")},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sec-empty"},
				Data:       map[string][]byte{},
			},
		).Build()
		reader := &countingGetReader{Reader: fc}
		w := newWorker(ns, []v1alpha1.SecretsStoreKeyRef{
			{Name: "sec-z"},
			{Name: "sec-a", Prefix: ptr.To("PRE_"), Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "a.key", As: ptr.To("custom-a")}}},
			{Name: "sec-empty"},
			{Name: "sec-missing-opt", Optional: ptr.To(true)},
		})
		got, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), reader, w, sysNS)
		if err != nil || invalidErr != nil || inputsCond != nil {
			t.Fatalf("unexpected failure: inputs=%+v invalid=%v err=%v", inputsCond, invalidErr, err)
		}
		if reader.gets != 4 {
			t.Fatalf("expected 4 direct Gets, got %d", reader.gets)
		}
		names := make([]string, 0, len(got))
		for _, e := range got {
			names = append(names, e.Name)
		}
		if !slices.Equal(names, []string{"EMPTY_VAL", "PRE_CUSTOM_A", "Z_KEY"}) {
			t.Fatalf("env var names = %v, want [EMPTY_VAL PRE_CUSTOM_A Z_KEY]", names)
		}
		if got[0].ValueFrom.SecretKeyRef.Optional != nil {
			t.Fatalf("expected nil Optional on non-optional ref, got %v", got[0].ValueFrom.SecretKeyRef.Optional)
		}
	})

	t.Run("optional true propagates and skips missing keyed entry", func(t *testing.T) {
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sec-opt"},
				Data:       map[string][]byte{"present": []byte("v")},
			},
		).Build()
		w := newWorker(ns, []v1alpha1.SecretsStoreKeyRef{
			{
				Name:     "sec-opt",
				Optional: ptr.To(true),
				Keys: []v1alpha1.SecretsStoreKeyMapping{
					{Key: "present"},
					{Key: "absent"},
				},
			},
			{
				Name:     "sec-opt-keyless",
				Optional: ptr.To(true),
			},
			{
				Name:     "sec-opt-missing-keyed",
				Optional: ptr.To(true),
				Keys:     []v1alpha1.SecretsStoreKeyMapping{{Key: "k"}},
			},
		})
		got, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc, w, sysNS)
		if err != nil || invalidErr != nil || inputsCond != nil {
			t.Fatalf("unexpected failure: inputs=%+v invalid=%v err=%v", inputsCond, invalidErr, err)
		}
		if len(got) != 1 || got[0].Name != "PRESENT" || got[0].ValueFrom.SecretKeyRef.Optional == nil || !*got[0].ValueFrom.SecretKeyRef.Optional {
			t.Fatalf("unexpected envVars = %+v", got)
		}
		// Existing keyless Secret with Optional: true propagates Optional: true.
		fc2 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sec-opt-keyless"},
				Data:       map[string][]byte{"kl-key": []byte("v")},
			},
		).Build()
		got2, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc2, newWorker(ns, []v1alpha1.SecretsStoreKeyRef{{Name: "sec-opt-keyless", Optional: ptr.To(true)}}), sysNS)
		if err != nil || invalidErr != nil || inputsCond != nil || len(got2) != 1 || got2[0].ValueFrom.SecretKeyRef.Optional == nil || !*got2[0].ValueFrom.SecretKeyRef.Optional {
			t.Fatalf("keyless optional propagation failed: got=%+v inputs=%+v invalid=%v err=%v", got2, inputsCond, invalidErr, err)
		}
		// Keyed ref to missing Optional: true Secret yields 0 env vars and no condition.
		got3, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc2, newWorker(ns, []v1alpha1.SecretsStoreKeyRef{{Name: "missing-keyed", Optional: ptr.To(true), Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "k"}}}}), sysNS)
		if err != nil || invalidErr != nil || inputsCond != nil || len(got3) != 0 {
			t.Fatalf("missing keyed optional failed: got=%+v inputs=%+v invalid=%v err=%v", got3, inputsCond, invalidErr, err)
		}
	})

	t.Run("missing optional false secret or key reports ReferenceNotFound without raw key", func(t *testing.T) {
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sec-partial"},
				Data:       map[string][]byte{"other": []byte("v")},
			},
		).Build()
		cases := []struct {
			name string
			ref  v1alpha1.SecretsStoreKeyRef
		}{
			{"keyless missing secret", v1alpha1.SecretsStoreKeyRef{Name: "missing"}},
			{"keyed missing secret", v1alpha1.SecretsStoreKeyRef{Name: "missing", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: canaryK}}}},
			{"keyed missing key", v1alpha1.SecretsStoreKeyRef{Name: "sec-partial", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: canaryK}}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc, newWorker(ns, []v1alpha1.SecretsStoreKeyRef{tc.ref}), sysNS)
				if err != nil || invalidErr != nil || inputsCond == nil || inputsCond.Reason != ReasonReferenceNotFound {
					t.Fatalf("got inputs=%+v invalid=%v err=%v, want ReferenceNotFound", inputsCond, invalidErr, err)
				}
				if strings.Contains(inputsCond.Message, canaryK) {
					t.Fatalf("ReferenceNotFound echoed raw key: %q", inputsCond.Message)
				}
			})
		}
	})

	t.Run("leading digit, reserved names, and collisions report BindingNameConflict without leaking", func(t *testing.T) {
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-digit"},
				Data:       map[string][]byte{"123num": []byte(canary)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-res"},
				Data:       map[string][]byte{"workerd-cluster-bucket": []byte(canary)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-ld"},
				Data:       map[string][]byte{"ld-preload": []byte(canary)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-proxy"},
				Data:       map[string][]byte{"http-proxy": []byte(canary)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-resopt"},
				Data:       map[string][]byte{"res-options": []byte(canary)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "dup-a"},
				Data:       map[string][]byte{"api-token": []byte(canary), "other": []byte("o")},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "dup-b"},
				Data:       map[string][]byte{"api_token": []byte(canary)},
			},
		).Build()
		cases := []struct {
			name string
			refs []v1alpha1.SecretsStoreKeyRef
		}{
			{"leading digit key no prefix", []v1alpha1.SecretsStoreKeyRef{{Name: "bad-digit"}}},
			{"leading digit prefix on missing optional ref", []v1alpha1.SecretsStoreKeyRef{{Name: "absent-opt", Optional: ptr.To(true), Prefix: ptr.To("1-")}}},
			{"reserved WORKERD_CLUSTER_BUCKET", []v1alpha1.SecretsStoreKeyRef{{Name: "bad-res"}}},
			{"reserved LD_PRELOAD", []v1alpha1.SecretsStoreKeyRef{{Name: "bad-ld"}}},
			{"reserved HTTP_PROXY", []v1alpha1.SecretsStoreKeyRef{{Name: "bad-proxy"}}},
			{"reserved RES_OPTIONS", []v1alpha1.SecretsStoreKeyRef{{Name: "bad-resopt"}}},
			{"cross-ref collision api-token vs api_token", []v1alpha1.SecretsStoreKeyRef{{Name: "dup-a"}, {Name: "dup-b"}}},
			{"same-ref collision via as", []v1alpha1.SecretsStoreKeyRef{{Name: "dup-a", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "api-token", As: ptr.To("same")}, {Key: "other", As: ptr.To("SAME")}}}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc, newWorker(ns, tc.refs), sysNS)
				if err != nil || invalidErr != nil || inputsCond == nil || inputsCond.Reason != ReasonBindingNameConflict {
					t.Fatalf("got inputs=%+v invalid=%v err=%v, want BindingNameConflict", inputsCond, invalidErr, err)
				}
				if strings.Contains(inputsCond.Message, canary) || strings.Contains(inputsCond.Message, "123num") || strings.Contains(inputsCond.Message, "api-token") {
					t.Fatalf("BindingNameConflict leaked secret data/key: %q", inputsCond.Message)
				}
			})
		}
	})

	t.Run("security guards refuse HMAC key, managed secrets, SA tokens, and invalid names", func(t *testing.T) {
		wBase := newWorker(sysNS, nil)
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: sysNS, Name: hmackey.SecretName}, Data: map[string][]byte{"key": []byte(canary)}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: ClusterKeyName(wBase)}, Data: map[string][]byte{"key": []byte(canary)}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: StoreCredsName(wBase)}, Data: map[string][]byte{"credentials": []byte(canary)}},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "victim-cluster-key", Labels: map[string]string{ManagedByLabel: ManagedByValue}},
				Data:       map[string][]byte{"key": []byte(canary)},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sa-tok"},
				Type:       corev1.SecretTypeServiceAccountToken,
				Data:       map[string][]byte{"token": []byte(canary)},
			},
		).Build()

		// HMAC key with matching systemNamespace must issue 0 Get calls.
		reader := &countingGetReader{Reader: fc}
		_, _, invalidErr, err := resolveSecretsStoreEnv(t.Context(), reader, newWorker(sysNS, []v1alpha1.SecretsStoreKeyRef{{Name: hmackey.SecretName}}), sysNS)
		if err != nil || invalidErr == nil || reader.gets != 0 {
			t.Fatalf("HMAC guard failed: invalidErr=%v err=%v gets=%d", invalidErr, err, reader.gets)
		}
		// With empty systemNamespace, HMAC guard is disabled (explicitly tested).
		reader.gets = 0
		if _, _, invalidErr, err := resolveSecretsStoreEnv(t.Context(), reader, newWorker(sysNS, []v1alpha1.SecretsStoreKeyRef{{Name: hmackey.SecretName}}), ""); err != nil || invalidErr != nil || reader.gets != 1 {
			t.Fatalf("empty systemNamespace behavior unexpected: invalidErr=%v err=%v gets=%d", invalidErr, err, reader.gets)
		}

		// Own cluster-key / store-creds / invalid DNS-1123 issue 0 Get calls.
		for _, badName := range []string{ClusterKeyName(wBase), StoreCredsName(wBase), "BAD_NAME", "a/b", "$(FOO)"} {
			reader.gets = 0
			_, _, invalidErr, err := resolveSecretsStoreEnv(t.Context(), reader, newWorker(ns, []v1alpha1.SecretsStoreKeyRef{{Name: badName}}), sysNS)
			if err != nil || invalidErr == nil || reader.gets != 0 {
				t.Fatalf("static guard for %q failed: invalidErr=%v err=%v gets=%d", badName, invalidErr, err, reader.gets)
			}
		}

		// Sibling managed Secret and SA token refused for both keyed and keyless refs.
		for _, tc := range []struct {
			name string
			ref  v1alpha1.SecretsStoreKeyRef
		}{
			{"sibling managed keyless", v1alpha1.SecretsStoreKeyRef{Name: "victim-cluster-key"}},
			{"sibling managed keyed", v1alpha1.SecretsStoreKeyRef{Name: "victim-cluster-key", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "key"}}}},
			{"sibling managed optional true", v1alpha1.SecretsStoreKeyRef{Name: "victim-cluster-key", Optional: ptr.To(true)}},
			{"SA token keyless", v1alpha1.SecretsStoreKeyRef{Name: "sa-tok"}},
			{"SA token keyed", v1alpha1.SecretsStoreKeyRef{Name: "sa-tok", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "token"}}}},
			{"SA token optional true", v1alpha1.SecretsStoreKeyRef{Name: "sa-tok", Optional: ptr.To(true)}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc, newWorker(ns, []v1alpha1.SecretsStoreKeyRef{tc.ref}), sysNS)
				if err != nil || invalidErr == nil {
					t.Fatalf("expected InvalidResources for %s, got invalidErr=%v err=%v", tc.name, invalidErr, err)
				}
				if strings.Contains(invalidErr.Error(), canary) {
					t.Fatalf("leaked canary: %q", invalidErr.Error())
				}
			})
		}
		// Outside systemNamespace, a regular Secret named kworkerd-hmac-key is allowed.
		fcNonSys := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: hmackey.SecretName}, Data: map[string][]byte{"app-key": []byte("v")}},
		).Build()
		gotNonSys, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fcNonSys, newWorker(ns, []v1alpha1.SecretsStoreKeyRef{{Name: hmackey.SecretName}}), sysNS)
		if err != nil || invalidErr != nil || inputsCond != nil || len(gotNonSys) != 1 || gotNonSys[0].Name != "APP_KEY" {
			t.Fatalf("non-systemNamespace hmac-named secret failed: got=%+v inputs=%+v invalid=%v err=%v", gotNonSys, inputsCond, invalidErr, err)
		}
	})

	t.Run("bounds checks reject >32 refs, >256 keys, >1024 total, >256B name, invalid key", func(t *testing.T) {
		manyRefs := make([]v1alpha1.SecretsStoreKeyRef, MaxSecretsStoreRefs+1)
		for i := range manyRefs {
			manyRefs[i] = v1alpha1.SecretsStoreKeyRef{Name: fmt.Sprintf("s%d", i)}
		}
		manyKeys := make([]v1alpha1.KeyMapping, stagercontract.MaxEnvRefKeys+1)
		manySSKeys := make([]v1alpha1.SecretsStoreKeyMapping, len(manyKeys))
		bigData := map[string][]byte{}
		for i := 0; i <= stagercontract.MaxEnvRefKeys; i++ {
			k := fmt.Sprintf("k%d", i)
			manySSKeys[i] = v1alpha1.SecretsStoreKeyMapping{Key: k}
			bigData[k] = []byte("v")
		}
		var objs []ctrlclient.Object
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "big-sec"}, Data: bigData})
		objs = append(objs, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "long-key-sec"},
			Data:       map[string][]byte{strings.Repeat("k", 100): []byte("v")},
		})
		fiveRefs := make([]v1alpha1.SecretsStoreKeyRef, 0, 5)
		for r := 0; r < 5; r++ {
			d := map[string][]byte{}
			for j := 0; j < stagercontract.MaxEnvRefKeys; j++ {
				d[fmt.Sprintf("r%d_k%d", r, j)] = []byte("v")
			}
			name := fmt.Sprintf("bulk-%d", r)
			objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: d})
			fiveRefs = append(fiveRefs, v1alpha1.SecretsStoreKeyRef{Name: name})
		}
		exact32Refs := make([]v1alpha1.SecretsStoreKeyRef, MaxSecretsStoreRefs)
		for i := 0; i < MaxSecretsStoreRefs; i++ {
			name := fmt.Sprintf("ex-%d", i)
			objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: map[string][]byte{fmt.Sprintf("e%d", i): []byte("v")}})
			exact32Refs[i] = v1alpha1.SecretsStoreKeyRef{Name: name}
		}
		exact256Data := map[string][]byte{}
		exact256Keys := make([]v1alpha1.SecretsStoreKeyMapping, 0, stagercontract.MaxEnvRefKeys)
		for i := 0; i < stagercontract.MaxEnvRefKeys; i++ {
			k := fmt.Sprintf("x%d", i)
			exact256Data[k] = []byte("v")
			exact256Keys = append(exact256Keys, v1alpha1.SecretsStoreKeyMapping{Key: k})
		}
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "ex-256"}, Data: exact256Data})
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()

		cases := []struct {
			name string
			refs []v1alpha1.SecretsStoreKeyRef
		}{
			{"too many refs", manyRefs},
			{"too many explicit keys", []v1alpha1.SecretsStoreKeyRef{{Name: "s0", Keys: manySSKeys}}},
			{"too many keyless keys in secret.Data", []v1alpha1.SecretsStoreKeyRef{{Name: "big-sec"}}},
			{"total entries >1024 across 5 refs", fiveRefs},
			{"prefix+as >256 bytes", []v1alpha1.SecretsStoreKeyRef{{Name: "s0", Prefix: ptr.To(strings.Repeat("P", 200)), Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "k", As: ptr.To(strings.Repeat("A", 100))}}}}},
			{"keyless prefix >256 bytes", []v1alpha1.SecretsStoreKeyRef{{Name: "long-key-sec", Prefix: ptr.To(strings.Repeat("P", stagercontract.MaxBindingNameLen+1))}}},
			{"keyless prefix+key >256 bytes", []v1alpha1.SecretsStoreKeyRef{{Name: "long-key-sec", Prefix: ptr.To(strings.Repeat("P", 157))}}},
			{"invalid key name", []v1alpha1.SecretsStoreKeyRef{{Name: "s0", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "..CANARY_BAD"}}}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, _, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc, newWorker(ns, tc.refs), sysNS)
				if err != nil || invalidErr == nil {
					t.Fatalf("expected InvalidResources for %s, got invalidErr=%v err=%v", tc.name, invalidErr, err)
				}
				if strings.Contains(invalidErr.Error(), "CANARY_BAD") {
					t.Fatalf("leaked raw key: %q", invalidErr.Error())
				}
			})
		}
		// Exact-limit acceptance (off-by-one guards).
		for _, okCase := range []struct {
			name string
			refs []v1alpha1.SecretsStoreKeyRef
			want int
		}{
			{"exact 32 refs", exact32Refs, MaxSecretsStoreRefs},
			{"exact 256 explicit keys", []v1alpha1.SecretsStoreKeyRef{{Name: "ex-256", Keys: exact256Keys}}, stagercontract.MaxEnvRefKeys},
			{"exact 256 keyless keys", []v1alpha1.SecretsStoreKeyRef{{Name: "ex-256"}}, stagercontract.MaxEnvRefKeys},
			{"exact 1024 total entries across 4x256 refs", fiveRefs[:4], stagercontract.MaxEnvOverlayEntries},
		} {
			t.Run(okCase.name, func(t *testing.T) {
				got, inputsCond, invalidErr, err := resolveSecretsStoreEnv(t.Context(), fc, newWorker(ns, okCase.refs), sysNS)
				if err != nil || invalidErr != nil || inputsCond != nil || len(got) != okCase.want {
					t.Fatalf("%s failed: len=%d want=%d inputs=%+v invalid=%v err=%v", okCase.name, len(got), okCase.want, inputsCond, invalidErr, err)
				}
			})
		}
	})
}

func TestValidateWorkerSecretRefNameAllFiveFields(t *testing.T) {
	const sysNS = "kworkerd-controller"
	for _, bad := range []string{"BAD_NAME", "a/b", "$(FOO)", hmackey.SecretName, "payments-cluster-key", "payments-store-creds"} {
		for _, field := range []string{"pullSecretRefs", "imagePullSecrets", "otlpHeadersSecretRef", "secretRefs", "secretsStoreRefs"} {
			t.Run(field+"/"+bad, func(t *testing.T) {
				w := baseWorkerForDeployment()
				w.Namespace = sysNS
				switch field {
				case "pullSecretRefs":
					w.Spec.Source = v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{
						Reference:      "ghcr.io/acme/app@sha256:" + strings.Repeat("c", 64),
						PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: bad}},
					}}
				case "imagePullSecrets":
					w.Spec.Runtime = &v1alpha1.WorkerRuntime{ImagePullSecrets: []v1alpha1.LocalObjectRef{{Name: bad}}}
				case "otlpHeadersSecretRef":
					w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{
						Mode:                 ptr.To("otlp"),
						OTLPEndpoint:         ptr.To("http://otel:4318"),
						OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: bad},
					}}
				case "secretRefs":
					w.Spec.Env = &v1alpha1.WorkerEnv{SecretRefs: []v1alpha1.SecretKeyRef{{Name: bad}}}
				case "secretsStoreRefs":
					w.Spec.Env = &v1alpha1.WorkerEnv{SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: bad}}}
				}
				if _, err := resolveResources(w, sysNS); err == nil {
					t.Fatalf("expected resolveResources error for %s=%q", field, bad)
				}
			})
		}
	}
}
