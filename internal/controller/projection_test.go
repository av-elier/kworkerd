package controller

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// projectionWorker returns a Worker with a UID, as the API server holds
// it, in the namespace tenants.
func projectionWorker() *v1alpha1.Worker {
	return &v1alpha1.Worker{ObjectMeta: metav1.ObjectMeta{
		Namespace: "tenants", Name: "wk", UID: types.UID("uid-wk"), Generation: 3,
	}}
}

func TestCredentialFile(t *testing.T) {
	base := Credentials{"AWS_ACCESS_KEY_ID": "AKIA", "AWS_SECRET_ACCESS_KEY": "secret/"}
	if got, want := credentialFile(base), "AWS_ACCESS_KEY_ID=AKIA\nAWS_SECRET_ACCESS_KEY=secret/\n"; got != want {
		t.Fatalf("the file is %q, want %q", got, want)
	}
	withToken := Credentials{"AWS_SESSION_TOKEN": "tok", "AWS_SECRET_ACCESS_KEY": "s", "AWS_ACCESS_KEY_ID": "a"}
	if got, want := credentialFile(withToken), "AWS_ACCESS_KEY_ID=a\nAWS_SECRET_ACCESS_KEY=s\nAWS_SESSION_TOKEN=tok\n"; got != want {
		t.Fatalf("with a session token the file is %q, want %q: the documented order", got, want)
	}
	empty := Credentials{"AWS_ACCESS_KEY_ID": "a", "AWS_SECRET_ACCESS_KEY": "s", "AWS_SESSION_TOKEN": ""}
	if got, want := credentialFile(empty), "AWS_ACCESS_KEY_ID=a\nAWS_SECRET_ACCESS_KEY=s\n"; got != want {
		t.Fatalf("with an empty session token the file is %q, want %q: no line for it", got, want)
	}
}

func TestProjectedSecret(t *testing.T) {
	scheme := testScheme(t)
	worker := projectionWorker()
	secretSource := sourceVersion{uid: "uid-source", version: "12"}
	for _, tc := range []struct {
		name        string
		store       *v1alpha1.ClusterStore
		credentials Credentials
		want        string
	}{
		{"s3", staticProjectionStore(), Credentials{"AWS_ACCESS_KEY_ID": "a", "AWS_SECRET_ACCESS_KEY": "s"}, "AWS_ACCESS_KEY_ID=a\nAWS_SECRET_ACCESS_KEY=s\n"},
		// #nosec G101 -- synthetic JSON stub for unit test, not real GCP credentials.
		{"gs", gcsProjectionStore(), Credentials{"GOOGLE_APPLICATION_CREDENTIALS_JSON": "{\n  \"type\": \"service_account\"\n}"}, "{\n  \"type\": \"service_account\"\n}"},
	} {
		object, revision, err := ProjectedSecret(worker, tc.store, tc.credentials, secretSource, sourceVersion{}, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if object.Name != "wk-store-creds" || object.Namespace != "tenants" || object.Type != corev1.SecretTypeOpaque {
			t.Fatalf("%s: the Secret is %s/%s of type %s", tc.name, object.Namespace, object.Name, object.Type)
		}
		if len(object.Data) != 1 || string(object.Data[ProjectionKey]) != tc.want {
			t.Fatalf("%s: the Secret holds %q, want the one key %s with %q", tc.name, object.Data, ProjectionKey, tc.want)
		}
		if object.APIVersion != "v1" || object.Kind != "Secret" {
			t.Fatalf("%s: the object has no type for a server-side apply: %s/%s", tc.name, object.APIVersion, object.Kind)
		}
		if object.Labels[ManagedByLabel] != ManagedByValue || object.Labels[NameLabel] != "wk" || object.Labels[ComponentLabel] != ComponentStoreCreds {
			t.Fatalf("%s: the labels are %v", tc.name, object.Labels)
		}
		owner := metav1.GetControllerOf(object)
		if owner == nil || owner.UID != "uid-wk" || owner.Kind != "Worker" || owner.BlockOwnerDeletion == nil || !*owner.BlockOwnerDeletion {
			t.Fatalf("%s: the controller owner is %+v", tc.name, owner)
		}
		want := ProjectionRevision(tc.store, secretSource, sourceVersion{})
		if object.Annotations[ProjectionRevisionAnnotation] != want || revision != want {
			t.Fatalf("%s: the revision on the Secret is %q, the one returned %q, want %q", tc.name, object.Annotations[ProjectionRevisionAnnotation], revision, want)
		}
	}
}

func TestProjectedConfigMap(t *testing.T) {
	scheme := testScheme(t)
	worker := projectionWorker()
	store := staticProjectionStore()
	store.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{Name: "ca", Namespace: probeNamespace, Key: stringPointer("root.pem")}
	bundle := sourceVersion{uid: "uid-ca", version: "30"}
	object, revision, err := ProjectedConfigMap(worker, store, []byte("PEM"), sourceVersion{version: "12"}, bundle, scheme)
	if err != nil {
		t.Fatal(err)
	}
	if object.Name != "wk-store-ca" || object.Namespace != "tenants" {
		t.Fatalf("the ConfigMap is %s/%s", object.Namespace, object.Name)
	}
	if len(object.Data) != 1 || object.Data[CAKey] != "PEM" {
		t.Fatalf("the ConfigMap holds %v, want the PEM under %s, whatever key the source used", object.Data, CAKey)
	}
	if object.APIVersion != "v1" || object.Kind != "ConfigMap" || object.Labels[ComponentLabel] != ComponentStoreCA {
		t.Fatalf("the ConfigMap is not a typed, labelled object: %s/%s %v", object.APIVersion, object.Kind, object.Labels)
	}
	if owner := metav1.GetControllerOf(object); owner == nil || owner.UID != "uid-wk" {
		t.Fatalf("the controller owner is %+v", owner)
	}
	if want := ProjectionRevision(store, sourceVersion{version: "12"}, bundle); revision != want || object.Annotations[ProjectionRevisionAnnotation] != want {
		t.Fatalf("the revision is %q, want %q", revision, want)
	}
}

func TestProjectionRevision(t *testing.T) {
	store := staticProjectionStore()
	secret := sourceVersion{uid: "uid-secret", version: "12"}
	bundle := sourceVersion{uid: "uid-bundle", version: "30"}
	base := ProjectionRevision(store, secret, bundle)
	if !strings.HasPrefix(base, "sha256:") || len(base) != len("sha256:")+64 {
		t.Fatalf("the revision is %q, want sha256 and 64 hex digits", base)
	}
	if ProjectionRevision(staticProjectionStore(), sourceVersion{uid: "uid-secret", version: "12"}, sourceVersion{uid: "uid-bundle", version: "30"}) != base {
		t.Fatal("the revision of the same sources read the same way differs")
	}
	for name, change := range map[string]func(*v1alpha1.ClusterStore, *sourceVersion, *sourceVersion){
		"the UID of the Secret":     func(_ *v1alpha1.ClusterStore, s *sourceVersion, _ *sourceVersion) { s.uid = "another" },
		"the version of the Secret": func(_ *v1alpha1.ClusterStore, s *sourceVersion, _ *sourceVersion) { s.version = "13" },
		"the UID of the bundle":     func(_ *v1alpha1.ClusterStore, _ *sourceVersion, b *sourceVersion) { b.uid = "another" },
		"the version of the bundle": func(_ *v1alpha1.ClusterStore, _ *sourceVersion, b *sourceVersion) { b.version = "31" },
		"the bucket":                func(s *v1alpha1.ClusterStore, _ *sourceVersion, _ *sourceVersion) { s.Spec.Bucket = "s3://other/base" },
		"the name of the Secret": func(s *v1alpha1.ClusterStore, _ *sourceVersion, _ *sourceVersion) {
			s.Spec.CredentialsSecretRef.Name = "other"
		},
		"the key of the bundle": func(s *v1alpha1.ClusterStore, _ *sourceVersion, _ *sourceVersion) {
			s.Spec.CABundleConfigMapRef.Key = stringPointer("other.pem")
		},
		"the provider": func(s *v1alpha1.ClusterStore, _ *sourceVersion, _ *sourceVersion) {
			s.Spec.Bucket = "gs://kworkerd-probe/base"
		},
		"a store without the bundle": func(s *v1alpha1.ClusterStore, _ *sourceVersion, _ *sourceVersion) { s.Spec.CABundleConfigMapRef = nil },
	} {
		store, secret, bundle := staticProjectionStore(), sourceVersion{uid: "uid-secret", version: "12"}, sourceVersion{uid: "uid-bundle", version: "30"}
		change(store, &secret, &bundle)
		if got := ProjectionRevision(store, secret, bundle); got == base {
			t.Errorf("the revision does not change with %s", name)
		}
	}
}

func TestForeignKeys(t *testing.T) {
	secret := &corev1.Secret{Data: map[string][]byte{"db-password": []byte("x"), ProjectionKey: []byte("f"), "other": []byte("y")}}
	if got, want := strings.Join(foreignKeys(secret), ","), "db-password,other"; got != want {
		t.Fatalf("the keys other than the one of the projection are %q, want %q", got, want)
	}
}

// staticProjectionStore returns a store with static credentials and a
// CA bundle, both in the namespace of the credentials.
func staticProjectionStore() *v1alpha1.ClusterStore {
	return &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: "store", UID: "uid-store", Generation: 1},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket:               "s3://kworkerd-probe/base",
			CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Name: "source", Namespace: probeNamespace},
			CABundleConfigMapRef: &v1alpha1.CABundleConfigMapRef{Name: "ca", Namespace: probeNamespace},
		}}
}

func gcsProjectionStore() *v1alpha1.ClusterStore {
	store := staticProjectionStore()
	store.Spec.Bucket = "gs://kworkerd-probe/base"
	store.Spec.CABundleConfigMapRef = nil
	return store
}

func stringPointer(value string) *string { return &value }
