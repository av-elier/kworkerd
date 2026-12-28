package controller

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// The projections of a Worker: what the pods of a Worker read in place
// of the sources of its store. One per Worker, in its namespace, owned
// by it, so that the garbage collector removes them with the Worker
// and with its namespace.
const (
	// ProjectionRevisionAnnotation holds, on a projection, the revision
	// of the sources it was made from. For gs:// credentials and CA
	// bundles, deployment.go copies the per-source revision onto the
	// pod template (s3:// auto-reloads without restart).
	ProjectionRevisionAnnotation = "kworkerd.io/revision"
	// ProjectionKey is the one key of the Secret of the credentials:
	// the file workerd reads, NAME=value lines for s3:// and the JSON
	// key of the service account for gs://. Block 4 mounts it under
	// the path of each provider.
	ProjectionKey = "credentials"
	// CAKey is the one key of the ConfigMap of the CA bundle.
	CAKey = "ca.crt"
)

// StoreCredsName returns the name of the Secret of the credentials of
// a Worker.
func StoreCredsName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-" + ComponentStoreCreds
}

// StoreCAName returns the name of the ConfigMap of the CA bundle of a
// Worker.
func StoreCAName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-" + ComponentStoreCA
}

// RegistryCAName returns the name of the ConfigMap projecting the operator
// OCI registry CA bundle into an OCI Worker's namespace.
func RegistryCAName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-" + ComponentRegistryCA
}

// ParseRegistryCAConfigMap parses "<namespace>/<name>" and validates both
// components against Kubernetes DNS-1123 rules.
func ParseRegistryCAConfigMap(ref string) (ns, name string, err error) {
	ns, name, ok := strings.Cut(ref, "/")
	if !ok || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("must be <namespace>/<name>")
	}
	if len(validation.IsDNS1123Label(ns)) > 0 {
		return "", "", fmt.Errorf("invalid namespace %q", ns)
	}
	if len(validation.IsDNS1123Subdomain(name)) > 0 {
		return "", "", fmt.Errorf("invalid ConfigMap name %q", name)
	}
	return ns, name, nil
}

// readRegistryCA reads and PEM-validates the operator registry CA ConfigMap.
// invalidMsg is non-empty for permanent configuration errors surfaced as
// FleetAvailable=False/InvalidResources; err is reserved for transient API failures.
func readRegistryCA(ctx context.Context, direct ctrlclient.Reader, ns, name, key string) (pemData []byte, ver sourceVersion, invalidMsg string, err error) {
	if key == "" {
		key = CAKey
	}
	cm := &corev1.ConfigMap{}
	if gerr := direct.Get(ctx, apitypes.NamespacedName{Namespace: ns, Name: name}, cm); gerr != nil {
		if apierrors.IsNotFound(gerr) {
			return nil, sourceVersion{}, fmt.Sprintf("registry CA ConfigMap %s/%s does not exist", ns, name), nil
		}
		return nil, sourceVersion{}, "", fmt.Errorf("reading registry CA ConfigMap %s/%s: %w", ns, name, gerr)
	}
	val, found := cm.Data[key]
	if !found {
		raw, inBin := cm.BinaryData[key]
		val, found = string(raw), inBin
	}
	ver = sourceVersion{uid: cm.GetUID(), version: cm.GetResourceVersion()}
	if !found || len(val) == 0 || len(val) > (1<<20) {
		return nil, ver, fmt.Sprintf("registry CA ConfigMap %s/%s key %s is missing, empty, or exceeds 1 MiB", ns, name, key), nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(val)) {
		return nil, ver, fmt.Sprintf("registry CA ConfigMap %s/%s key %s holds no valid PEM certificate", ns, name, key), nil
	}
	return []byte(val), ver, "", nil
}

// ProjectedRegistryCAConfigMap returns the ConfigMap projecting the operator
// registry CA bundle into an OCI Worker's namespace under CAKey.
func ProjectedRegistryCAConfigMap(worker *v1alpha1.Worker, pem []byte, src sourceVersion, scheme *runtime.Scheme) (*corev1.ConfigMap, error) {
	object := &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: RegistryCAName(worker)},
		Data:       map[string]string{CAKey: string(pem)},
	}
	if err := own(object, worker, ComponentRegistryCA, scheme); err != nil {
		return nil, err
	}
	setRevision(object, hashFields([]string{"registry-ca", string(src.uid), src.version}))
	return object, nil
}

// credentialFile returns the content of the file of the credentials of
// s3://: one NAME=value line per key the source holds, in a fixed
// order, each ended by a line break. The values hold no line break:
// readCredentials refused one inside a value.
func credentialFile(credentials Credentials) string {
	file := &strings.Builder{}
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		if value, found := credentials[key]; found && value != "" {
			fmt.Fprintf(file, "%s=%s\n", key, value)
		}
	}
	return file.String()
}

// hashFields returns the sha256:<hex> digest of length-prefixed field tuples.
func hashFields(groups ...[]string) string {
	text := &strings.Builder{}
	for _, parts := range groups {
		for _, part := range parts {
			fmt.Fprintf(text, "%d:%s|", len(part), part)
		}
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text.String())))
}

// ProjectionRevision returns the revision of the sources of a store:
// the SHA-256 of the provider and the bucket of the store, of the name,
// the namespace, and the key of each source, and of the UID and the
// resourceVersion of each source object as it was read. No value
// enters it (D3). secret and bundle are zero for a store without the
// source.
func ProjectionRevision(store *v1alpha1.ClusterStore, secret, bundle sourceVersion) string {
	groups := [][]string{{providerOf(store), store.Spec.Bucket}}
	if ref := store.Spec.CredentialsSecretRef; ref != nil {
		groups = append(groups, []string{"secret", ref.Namespace, ref.Name, string(secret.uid), secret.version})
	}
	if ref := store.Spec.CABundleConfigMapRef; ref != nil {
		groups = append(groups, []string{"bundle", ref.Namespace, ref.Name, bundleKey(ref), string(bundle.uid), bundle.version})
	}
	return hashFields(groups...)
}

// CredentialsRevision returns the revision of a store's credentialsSecretRef
// alone (used on the pod template for gs://, which does not auto-reload).
// Returns "" when CredentialsSecretRef is nil. No Secret value enters it (D3).
func CredentialsRevision(store *v1alpha1.ClusterStore, secret sourceVersion) string {
	ref := store.Spec.CredentialsSecretRef
	if ref == nil {
		return ""
	}
	return hashFields(
		[]string{providerOf(store), store.Spec.Bucket},
		[]string{"secret", ref.Namespace, ref.Name, string(secret.uid), secret.version},
	)
}

// CABundleRevision returns the revision of a store's caBundleConfigMapRef
// alone, independent of s3:// credentials rotations. Returns "" when
// CABundleConfigMapRef is nil. No ConfigMap value enters it (D3).
func CABundleRevision(store *v1alpha1.ClusterStore, bundle sourceVersion) string {
	ref := store.Spec.CABundleConfigMapRef
	if ref == nil {
		return ""
	}
	return hashFields(
		[]string{providerOf(store), store.Spec.Bucket},
		[]string{"bundle", ref.Namespace, ref.Name, bundleKey(ref), string(bundle.uid), bundle.version},
	)
}

// bundleKey returns the key of the ConfigMap of the CA bundle a store
// names, ca.crt by default.
func bundleKey(ref *v1alpha1.CABundleConfigMapRef) string {
	if ref.Key != nil && *ref.Key != "" {
		return *ref.Key
	}
	return CAKey
}

// ProjectedSecret returns the Secret of the credentials of a Worker of
// a store with static credentials, and the revision of its sources. It
// is a fresh object, built for a server-side apply: nothing of what
// the API server holds is read into it.
func ProjectedSecret(worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, credentials Credentials, secret, bundle sourceVersion, scheme *runtime.Scheme) (*corev1.Secret, string, error) {
	content := ""
	if providerOf(store) == "gs" {
		content = credentials["GOOGLE_APPLICATION_CREDENTIALS_JSON"]
	} else {
		content = credentialFile(credentials)
	}
	object := &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: StoreCredsName(worker)},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{ProjectionKey: []byte(content)},
	}
	revision := ProjectionRevision(store, secret, bundle)
	if err := own(object, worker, ComponentStoreCreds, scheme); err != nil {
		return nil, "", err
	}
	setRevision(object, revision)
	return object, revision, nil
}

// ProjectedConfigMap returns the ConfigMap of the CA bundle of a Worker
// of a store that names one, and the revision of the sources of the
// store. The PEM is stored under CAKey whichever key of the source it
// was read from.
func ProjectedConfigMap(worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, pem []byte, secret, bundle sourceVersion, scheme *runtime.Scheme) (*corev1.ConfigMap, string, error) {
	object := &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: StoreCAName(worker)},
		Data:       map[string]string{CAKey: string(pem)},
	}
	revision := ProjectionRevision(store, secret, bundle)
	if err := own(object, worker, ComponentStoreCA, scheme); err != nil {
		return nil, "", err
	}
	setRevision(object, revision)
	return object, revision, nil
}

// setRevision puts the revision of the sources on a projection.
func setRevision(object metav1.Object, revision string) {
	annotations := object.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[ProjectionRevisionAnnotation] = revision
	object.SetAnnotations(annotations)
}

// foreignKeys returns the keys of the data of a Secret other than the
// key of the projection.
func foreignKeys(secret *corev1.Secret) []string {
	keys := []string{}
	for key := range secret.Data {
		if key != ProjectionKey {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}
