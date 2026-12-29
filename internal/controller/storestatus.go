package controller

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// defaultRegion signs the probe of an s3:// bucket that names no region,
// as workerd does.
const defaultRegion = "us-east-1"

// StoreProbeOptions is how the store controller probes a store that has
// static credentials.
type StoreProbeOptions struct {
	// Interval is how often the bucket of such a store is probed again;
	// 0 turns the periodic probe off.
	Interval time.Duration
	// CredentialsNamespace is the one namespace where the Secret of the
	// credentials and the ConfigMap of the CA bundle of a store may live.
	CredentialsNamespace string
	// AllowHTTP permits an endpoint on http, for development only.
	AllowHTTP bool
}

// probeState is what one evaluation of a store with static credentials
// read: the generation of the store, the versions of its Secret and of
// its CA bundle, and the time at which it ran. A later reconcile that
// reads the same three makes no request to the bucket before the
// interval has passed.
type probeState struct {
	// uid tells a store created again under the name of one that went
	// from the store whose probe the state remembers.
	uid        types.UID
	generation int64
	secretUID  types.UID
	secret     string
	bundleUID  types.UID
	bundle     string
	at         time.Time
}

// ambiguousDefault reports whether the store is one of two or more
// default stores. The count is made on the list through the cache, by
// the function the Worker controller uses, so that a store under
// deletion counts as long as the Worker controller counts it.
func (r *ClusterStoreReconciler) ambiguousDefault(ctx context.Context, store *v1alpha1.ClusterStore) (bool, error) {
	if store.Spec.IsDefault == nil || !*store.Spec.IsDefault {
		return false, nil
	}
	stores := &v1alpha1.ClusterStoreList{}
	if err := r.client.List(ctx, stores); err != nil {
		return false, fmt.Errorf("listing the ClusterStores: %w", err)
	}
	_, reason := DefaultStore(stores.Items)
	return reason == ReasonAmbiguousDefault, nil
}

// evaluate returns the BucketReachable condition of a store that is not
// being deleted, and the time left until its bucket is probed again, or
// zero when no probe is scheduled. A store in Workload Identity mode is
// probed by its workerd pods and leaves the bucket to them. A store
// with static credentials is probed when its generation, the version of
// its Secret, or the version of its CA bundle changed, or when the
// interval passed since the last probe; otherwise the condition stored
// by that probe is returned and nothing is read from the bucket. A
// refusal of the API server is returned as it came.
//
// A probe that ran is not remembered by evaluate: the state it would
// write is returned as pending, and the caller commits it once the
// status that holds the result of the probe is written. A reconcile
// whose write was refused finds no state, runs the probe again, and so
// never reports the result of a probe of another generation.
func (r *ClusterStoreReconciler) evaluate(ctx context.Context, store *v1alpha1.ClusterStore) (*v1alpha1.Condition, time.Duration, *probeState, error) {
	if store.Spec.CredentialsSecretRef == nil {
		// The pods prove the bucket, but the CA bundle they need is
		// read here: a bundle that cannot be used makes the store
		// refuse its source like a Secret that cannot be.
		if store.Spec.CABundleConfigMapRef != nil {
			if _, _, _, err := readCABundle(ctx, r.direct, r.probe.CredentialsNamespace, store); err != nil {
				if !isInvalid(err) {
					return nil, 0, nil, err
				}
				return conditionPointer(NewCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, err.Error())), 0, nil, nil
			}
		}
		return conditionPointer(NewCondition(CondBucketReachable, Unknown, ReasonProbedByWorkloadPods,
			"the bucket "+store.Spec.Bucket+" is probed by each workerd pod on its start")), 0, nil, nil
	}
	credentials, secretSource, secretErr := readCredentials(ctx, r.direct, r.probe.CredentialsNamespace, store)
	secretVersion := secretSource.version
	if secretErr != nil && !isInvalid(secretErr) {
		return nil, 0, nil, secretErr
	}
	var roots *x509.CertPool
	var bundleErr error
	var bundleSource sourceVersion
	bundleVersion := ""
	if secretErr == nil {
		roots, _, bundleSource, bundleErr = readCABundle(ctx, r.direct, r.probe.CredentialsNamespace, store)
		bundleVersion = bundleSource.version
		if bundleErr != nil && !isInvalid(bundleErr) {
			return nil, 0, nil, bundleErr
		}
	}
	now := r.now()
	r.probedMu.Lock()
	state, found := r.probed[store.GetName()]
	r.probedMu.Unlock()
	if found && state.uid == store.GetUID() &&
		state.generation == store.GetGeneration() &&
		state.secretUID == secretSource.uid && state.secret == secretVersion &&
		state.bundleUID == bundleSource.uid && state.bundle == bundleVersion &&
		(r.probe.Interval <= 0 || now.Sub(state.at) < r.probe.Interval) {
		if stored := FindCondition(store.Status.Conditions, CondBucketReachable); stored != nil {
			if r.probe.Interval > 0 {
				return stored, r.probe.Interval - now.Sub(state.at), nil, nil
			}
			return stored, 0, nil, nil
		}
	}
	var reachable v1alpha1.Condition
	switch {
	case secretErr != nil:
		reachable = NewCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, secretErr.Error())
	case bundleErr != nil:
		reachable = NewCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, bundleErr.Error())
	default:
		reachable = r.probeBucket(ctx, store, credentials, roots)
	}
	pending := probeState{
		uid:        store.GetUID(),
		generation: store.GetGeneration(),
		secretUID:  secretSource.uid,
		secret:     secretVersion,
		bundleUID:  bundleSource.uid,
		bundle:     bundleVersion,
		at:         now,
	}
	return &reachable, r.probe.Interval, &pending, nil
}

// isInvalid reports whether an error says that the credentials or the
// CA bundle of a store cannot be used, as opposed to a refusal of the
// API server.
func isInvalid(err error) bool {
	var invalid *invalidCredentials
	return errors.As(err, &invalid)
}

func conditionPointer(condition v1alpha1.Condition) *v1alpha1.Condition {
	return &condition
}

// invalidCredentials is why the credentials or the CA bundle of a store
// cannot be used. Its message names no value of the Secret.
type invalidCredentials struct {
	message string
}

func (e *invalidCredentials) Error() string {
	return e.message
}

// sourceVersion is what tells two readings of a source apart: the UID
// of the object and its resourceVersion. It is zero for a source that
// was not read.
type sourceVersion struct {
	uid     types.UID
	version string
}

// documentedKeys are the keys a Secret of the credentials may hold for
// each provider, as the API reference documents them.
var documentedKeys = map[string][]string{
	"s3": {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"},
	"gs": {"GOOGLE_APPLICATION_CREDENTIALS_JSON"},
}

// readCredentials reads the Secret a store names, through the reader
// without a cache, and returns its values and its version. The Secret
// must live in the namespace of the credentials, must not be a
// service-account token, and must hold the keys its provider documents
// and no other; a Secret that does not is an invalidCredentials. A
// value of s3:// loses one line break at its end, as a file made by an
// editor has, and may hold no other; an empty session token is left
// out. Any other refusal of the API server is returned as it came.
func readCredentials(ctx context.Context, direct ctrlclient.Reader, credentialsNamespace string, store *v1alpha1.ClusterStore) (Credentials, sourceVersion, error) {
	ref := store.Spec.CredentialsSecretRef
	name := fmt.Sprintf("the Secret %s/%s of the credentials", ref.Namespace, ref.Name)
	if ref.Namespace != credentialsNamespace {
		return nil, sourceVersion{}, &invalidCredentials{message: fmt.Sprintf(
			"%s is outside the namespace of the credentials, %s", name, credentialsNamespace)}
	}
	secret := &corev1.Secret{}
	if err := direct.Get(ctx, ctrlclient.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, sourceVersion{}, &invalidCredentials{message: name + " was not found"}
		}
		return nil, sourceVersion{}, fmt.Errorf("reading the Secret of the credentials of ClusterStore %s: %w", store.GetName(), err)
	}
	read := sourceVersion{uid: secret.GetUID(), version: secret.GetResourceVersion()}
	if secret.Type == corev1.SecretTypeServiceAccountToken {
		return nil, read, &invalidCredentials{message: name + " is a service-account token, which holds no credentials for a bucket"}
	}
	provider := providerOf(store)
	data := map[string][]byte{}
	// The keys are visited in order: the message names the first key
	// that is not documented, and the same one on every read.
	for _, key := range slices.Sorted(maps.Keys(secret.Data)) {
		value := secret.Data[key]
		if slices.Contains(documentedKeys[provider], key) {
			data[key] = value
			continue
		}
		return nil, read, &invalidCredentials{message: fmt.Sprintf(
			"%s holds the key %s, which is not documented for %s://", name, key, provider)}
	}
	if provider == "s3" {
		// One line break at the end of a value is the end of the file
		// it was made from; a line break inside would add a line to
		// the file the pods read.
		for _, key := range slices.Sorted(maps.Keys(data)) {
			data[key] = []byte(strings.TrimSuffix(strings.TrimSuffix(string(data[key]), "\n"), "\r"))
			if strings.ContainsAny(string(data[key]), "\r\n") {
				return nil, read, &invalidCredentials{message: fmt.Sprintf("%s holds a value of %s with a line break inside", name, key)}
			}
			if len(data[key]) == 0 && key == "AWS_SESSION_TOKEN" {
				delete(data, key)
			}
		}
	}
	credentials := Credentials{}
	for key, value := range data {
		credentials[key] = string(value)
	}
	missing := func(key string) error {
		switch {
		case data[key] == nil:
			return &invalidCredentials{message: fmt.Sprintf("%s lacks the key %s", name, key)}
		case len(data[key]) == 0:
			return &invalidCredentials{message: fmt.Sprintf("%s holds an empty value for %s", name, key)}
		}
		return nil
	}
	switch provider {
	case "s3":
		for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
			if err := missing(key); err != nil {
				return nil, read, err
			}
		}
	case "gs":
		if err := missing("GOOGLE_APPLICATION_CREDENTIALS_JSON"); err != nil {
			return nil, read, err
		}
		if _, err := ParseServiceAccount(credentials["GOOGLE_APPLICATION_CREDENTIALS_JSON"]); err != nil {
			return nil, read, &invalidCredentials{message: fmt.Sprintf(
				"the key GOOGLE_APPLICATION_CREDENTIALS_JSON of %s does not parse as a key of a service account", name)}
		}
	}
	return credentials, read, nil
}

// providerOf returns the scheme of the bucket of a store: s3 or gs.
func providerOf(store *v1alpha1.ClusterStore) string {
	if strings.HasPrefix(store.Spec.Bucket, "gs://") {
		return "gs"
	}
	return "s3"
}

// readCABundle returns the certificates the store names, to trust in
// addition to the system roots, the PEM they were read from, and the
// version of its ConfigMap; all are zero when the store names none. A
// ConfigMap outside the namespace of the credentials, a missing one,
// or one whose key holds no certificate is an invalidCredentials.
func readCABundle(ctx context.Context, direct ctrlclient.Reader, credentialsNamespace string, store *v1alpha1.ClusterStore) (*x509.CertPool, []byte, sourceVersion, error) {
	ref := store.Spec.CABundleConfigMapRef
	if ref == nil {
		return nil, nil, sourceVersion{}, nil
	}
	key := "ca.crt"
	if ref.Key != nil && *ref.Key != "" {
		key = *ref.Key
	}
	name := fmt.Sprintf("the ConfigMap %s/%s of the CA bundle", ref.Namespace, ref.Name)
	if ref.Namespace != credentialsNamespace {
		return nil, nil, sourceVersion{}, &invalidCredentials{message: fmt.Sprintf(
			"%s is outside the namespace of the credentials, %s", name, credentialsNamespace)}
	}
	bundle := &corev1.ConfigMap{}
	if err := direct.Get(ctx, ctrlclient.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, bundle); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, sourceVersion{}, &invalidCredentials{message: name + " was not found"}
		}
		return nil, nil, sourceVersion{}, fmt.Errorf("reading the CA bundle of ClusterStore %s: %w", store.GetName(), err)
	}
	// The key is read from Data, or from BinaryData when Data holds it
	// not; the API server accepts a value in either.
	value, found := bundle.Data[key]
	if !found {
		raw, inBinary := bundle.BinaryData[key]
		value, found = string(raw), inBinary
	}
	read := sourceVersion{uid: bundle.GetUID(), version: bundle.GetResourceVersion()}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	// AppendCertsFromPEM reports whether it parsed at least one
	// certificate: a public key or a block that does not parse adds none.
	if !found || !roots.AppendCertsFromPEM([]byte(value)) {
		return nil, nil, read, &invalidCredentials{message: fmt.Sprintf("the key %s of %s holds no PEM certificate", key, name)}
	}
	return roots, []byte(value), read, nil
}

// probeBucket runs the probe of the bucket of a store and returns its
// BucketReachable condition: True when every request answered as
// expected, CredentialsInvalid when the bucket answered that the
// credentials are refused, and BucketUnreachable otherwise, with a
// message that names the bucket and the step that failed. The duration
// and the result of the probe are observed in the store_probe_duration_seconds
// histogram.
func (r *ClusterStoreReconciler) probeBucket(ctx context.Context, store *v1alpha1.ClusterStore, credentials Credentials, roots *x509.CertPool) (condition v1alpha1.Condition) {
	started := time.Now()
	outcome := "error"
	defer func() {
		observeStoreProbe(store, outcome, time.Since(started).Seconds())
	}()
	bucket := "the bucket " + store.Spec.Bucket
	target, gcs, err := r.targets(store, roots)
	if err != nil {
		return NewCondition(CondBucketReachable, False, ReasonBucketUnreachable, bucket+" cannot be used: "+err.Error())
	}
	// The client of a probe keeps its connections idle for a while; a
	// probe every few seconds would keep one transport alive per store.
	defer func() {
		if target != nil {
			target.HTTP.CloseIdleConnections()
		} else {
			gcs.HTTP.CloseIdleConnections()
		}
	}()
	var result ProbeResult
	switch {
	case target != nil:
		result = ProbeS3(ctx, target, credentials)
	case gcs != nil:
		account, _ := ParseServiceAccount(credentials["GOOGLE_APPLICATION_CREDENTIALS_JSON"])
		gcs.Token = func(ctx context.Context) (string, error) {
			return r.tokens.Token(ctx, account)
		}
		result = ProbeGCS(ctx, gcs)
	default:
		result = ProbeResult{Message: "neither an S3 nor a GCS target was built"}
	}
	switch {
	case result.OK:
		outcome = "ok"
		return NewCondition(CondBucketReachable, True, "", bucket+" honours the conditional writes the probe made")
	case result.CredentialsRefused:
		outcome = "credentials_refused"
		return NewCondition(CondBucketReachable, Unknown, ReasonCredentialsInvalid, bucket+" refused the credentials: "+result.Message)
	default:
		return NewCondition(CondBucketReachable, False, ReasonBucketUnreachable, bucket+" cannot be used: "+result.Message)
	}
}

// storeReady returns the Ready condition of a store that is not being
// deleted from its BucketReachable condition and from whether it is one
// of several default stores. Ready follows BucketReachable: a store
// whose bucket is probed by its pods or passed the probe is ready,
// unless it is an ambiguous default.
func storeReady(reachable *v1alpha1.Condition, ambiguous bool) v1alpha1.Condition {
	if ambiguous {
		return NewCondition(CondReady, False, ReasonAmbiguousDefault, "more than one ClusterStore is the default")
	}
	if reachable == nil {
		return NewCondition(CondReady, Unknown, ReasonReconciling, "the bucket of this store is not evaluated yet")
	}
	switch reachable.Status {
	case True:
		return NewCondition(CondReady, True, "", reachable.Message)
	case Unknown:
		if reachable.Reason == ReasonProbedByWorkloadPods {
			return NewCondition(CondReady, True, "", reachable.Message)
		}
	}
	reason := reachable.Reason
	if reason == "" {
		reason = ReasonReconcileError
	}
	return NewCondition(CondReady, False, reason, reachable.Message)
}
