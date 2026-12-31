package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/objstore"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	// PurgeJobBackoffLimit and PurgeJobActiveDeadlineSeconds bound one purge
	// Job execution (leaving 30s headroom over cmd/stager purge's 4m30s cap).
	PurgeJobBackoffLimit          int32 = 3
	PurgeJobActiveDeadlineSeconds int64 = 300
	purgePollInterval                   = 2 * time.Second
	purgeContainerName                  = "purge"
	msgPurgeJobRunning                  = "purge Job is running"
)

// PurgeJobName returns the deterministic name of a Worker's purge Job
// (metadata.name <= 50, so len <= 56 <= 63).
func PurgeJobName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-" + ComponentPurge
}

// ManagedJobCacheOptions scopes the manager's Job informer strictly to
// kworkerd purge Jobs and strips Spec, Annotations, and ManagedFields while
// keeping TypeMeta and ResourceVersion so Job status transitions wake
// Owns(&batchv1.Job{}) promptly.
func ManagedJobCacheOptions() cache.ByObject {
	return cache.ByObject{
		Label: labels.SelectorFromSet(labels.Set{
			ManagedByLabel: ManagedByValue,
			ComponentLabel: ComponentPurge,
		}),
		Transform: sanitizeCachedJob,
	}
}

func sanitizeCachedJob(in any) (any, error) {
	job, ok := in.(*batchv1.Job)
	if !ok {
		return in, nil
	}
	return &batchv1.Job{
		TypeMeta: job.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         job.Namespace,
			Name:              job.Name,
			UID:               job.UID,
			ResourceVersion:   job.ResourceVersion,
			Labels:            job.Labels,
			OwnerReferences:   job.OwnerReferences,
			DeletionTimestamp: job.DeletionTimestamp,
			CreationTimestamp: job.CreationTimestamp,
		},
		Status: batchv1.JobStatus{
			Conditions: job.Status.Conditions,
		},
	}, nil
}

func deletionPolicy(worker *v1alpha1.Worker) string {
	if worker.Spec.Storage == nil || worker.Spec.Storage.DeletionPolicy == nil || *worker.Spec.Storage.DeletionPolicy == "" {
		return "Retain"
	}
	return *worker.Spec.Storage.DeletionPolicy
}

func purgeJobLabels(worker *v1alpha1.Worker) map[string]string {
	return map[string]string{
		ManagedByLabel: ManagedByValue,
		NameLabel:      worker.GetName(),
		ComponentLabel: ComponentPurge,
	}
}

func isTerminatingNamespaceErr(err error) bool {
	return apierrors.IsForbidden(err) && strings.Contains(err.Error(), "being terminated")
}

func (r *WorkerReconciler) purgeFailed(ctx context.Context, worker *v1alpha1.Worker, msg string, requeue time.Duration) (reconcile.Result, error) {
	cond := NewCondition(CondReady, False, ReasonPurgeFailed, msg)
	err := r.writeStatusAndEmit(ctx, worker, true, func(status StatusNext) {
		SetCondition(status.Conditions, cond, worker.GetGeneration(), r.currentTime())
		*status.Phase = PhasePurging
	})
	if err != nil {
		return reconcile.Result{}, err
	}
	return RequeueAfter(requeue), nil
}

func (r *WorkerReconciler) purgeWait(ctx context.Context, worker *v1alpha1.Worker, msg string, requeue time.Duration) (reconcile.Result, error) {
	cond := NewCondition(CondReady, Unknown, ReasonReconciling, msg)
	err := r.writeStatusAndEmit(ctx, worker, true, func(status StatusNext) {
		SetCondition(status.Conditions, cond, worker.GetGeneration(), r.currentTime())
		*status.Phase = PhasePurging
	})
	if err != nil {
		return reconcile.Result{}, err
	}
	return RequeueAfter(requeue), nil
}

// maxPinAnnMessageChars bounds the kworkerd.io/pin-store-uid annotation
// value echoed into a PurgeFailed message: the annotation is operator input
// of unbounded length, and a status message must stay readable.
const maxPinAnnMessageChars = 128

// pinAnnForMessage cuts a pin-store-uid annotation value to
// maxPinAnnMessageChars bytes for echoing into a status message, without
// splitting a UTF-8 encoding.
func pinAnnForMessage(pinAnn string) string {
	if len(pinAnn) <= maxPinAnnMessageChars {
		return pinAnn
	}
	cut := pinAnn[:maxPinAnnMessageChars]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// reconcileDeletion drives Retain, skip-purge-on-delete, and Purge deletion
// flows for a Worker with DeletionTimestamp set.
func (r *WorkerReconciler) reconcileDeletion(ctx context.Context, worker *v1alpha1.Worker) (reconcile.Result, error) {
	r.forget(worker)
	if !HasFinalizer(worker, PurgeFinalizer) {
		return Outcome(nil)
	}
	scheme := r.client.Scheme()
	policy := deletionPolicy(worker)
	skip := worker.Annotations[SkipPurgeAnnotation] == "true"
	if policy == "Retain" || skip {
		if _, err := PatchFinalizers(ctx, r.direct, scheme, worker, nil, []string{PurgeFinalizer}); err != nil {
			return reconcile.Result{}, err
		}
		emitEvent(r.recorder, worker, EventTypeNormal, EventReasonPurgeSkipped,
			fmt.Sprintf("Worker %s/%s is deleted without a bucket purge (deletionPolicy %s)", worker.GetNamespace(), worker.GetName(), policy))
		recordPurgeResult("skipped")
		return Outcome(nil)
	}

	storeName := pinned(worker)
	prefix := ""
	if worker.Status.BucketPrefix != nil {
		prefix = *worker.Status.BucketPrefix
	}
	if storeName == "" && prefix == "" {
		hasChildren, err := r.hasManagedChildrenOrPods(ctx, worker)
		if err != nil {
			return reconcile.Result{}, err
		}
		if hasChildren {
			return r.purgeFailed(ctx, worker, "Worker status lost binding metadata while managed children exist; restore status.storeName/bucketPrefix or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
		}
		if _, err := PatchFinalizers(ctx, r.direct, scheme, worker, nil, []string{PurgeFinalizer}); err != nil {
			return reconcile.Result{}, err
		}
		emitEvent(r.recorder, worker, EventTypeNormal, EventReasonPurgeSkipped,
			fmt.Sprintf("Worker %s/%s is deleted without a bucket purge: it never bound to a store", worker.GetNamespace(), worker.GetName()))
		recordPurgeResult("skipped")
		return Outcome(nil)
	}
	if storeName == "" {
		return r.purgeFailed(ctx, worker, "status.storeName is missing while status.bucketPrefix is set; restore status.storeName or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
	}

	// Step 0: refuse foreground cascading deletion (which removes owned purge
	// Jobs and projections before purge completes).
	if HasFinalizer(worker, metav1.FinalizerDeleteDependents) {
		return r.purgeFailed(ctx, worker, "foreground cascading deletion removes owned purge Jobs and projections before purge completes; use default background deletion or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
	}

	// Step A: validate status.bucketPrefix before touching any object.
	if _, _, _, err := stagercontract.ValidatePurgePrefix(prefix, worker.GetNamespace(), worker.GetName()); err != nil {
		return r.purgeFailed(ctx, worker, "status.bucketPrefix is missing or invalid for purge; restore it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
	}

	// Step B: scale Managed Deployment to 0 (never touching spec.runtime.replicas
	// or foreign/unowned Deployments) and wait until controller observes 0.
	waiting, blockedMsg, err := r.scaleDeploymentToZero(ctx, worker)
	if err != nil {
		return reconcile.Result{}, err
	}
	if blockedMsg != "" {
		return r.purgeFailed(ctx, worker, blockedMsg, r.projectionDelay())
	}
	if waiting {
		return r.purgeWait(ctx, worker, "scaling Deployment to 0 before purge", purgePollInterval)
	}

	// Step C: wait until all non-terminal workerd pods are gone (uncached).
	livePods, err := r.listWorkerPods(ctx, worker)
	if err != nil {
		return reconcile.Result{}, err
	}
	if livePods > 0 {
		return r.purgeWait(ctx, worker, "waiting for workerd pods to terminate before purge", purgePollInterval)
	}

	// Step D: inspect deterministic <name>-purge Job and any labeled managed Jobs.
	if done, res, err := r.evaluatePurgeJobs(ctx, worker); done || err != nil {
		return res, err
	}

	// Step E: validate terminating namespace, ClusterStore, projections, pull
	// secrets, and WI ServiceAccount before creating the purge Job.
	ns := &corev1.Namespace{}
	if err := r.direct.Get(ctx, apitypes.NamespacedName{Name: worker.GetNamespace()}, ns); err != nil {
		if apierrors.IsNotFound(err) {
			return r.purgeFailed(ctx, worker, "namespace is missing or terminating; set kworkerd.io/skip-purge-on-delete=true to release", r.projectionDelay())
		}
		return reconcile.Result{}, err
	}
	if ns.DeletionTimestamp != nil {
		return r.purgeFailed(ctx, worker, "namespace is terminating; set kworkerd.io/skip-purge-on-delete=true to release", r.projectionDelay())
	}

	store := &v1alpha1.ClusterStore{}
	if err := r.direct.Get(ctx, apitypes.NamespacedName{Name: storeName}, store); err != nil {
		if apierrors.IsNotFound(err) {
			return r.purgeFailed(ctx, worker, fmt.Sprintf("ClusterStore %s no longer exists; restore it or set kworkerd.io/skip-purge-on-delete=true", storeName), r.projectionDelay())
		}
		return reconcile.Result{}, fmt.Errorf("reading ClusterStore %s for purge: %w", storeName, err)
	}
	if BucketPrefix(store.Spec.Bucket, worker.GetNamespace(), worker.GetName()) != prefix {
		return r.purgeFailed(ctx, worker, fmt.Sprintf("ClusterStore %s bucket no longer matches status.bucketPrefix; restore it or set kworkerd.io/skip-purge-on-delete=true", storeName), r.projectionDelay())
	}
	// The store must be the store the pin names, by UID as well as by
	// name (#15): a store deleted and created again under the same name
	// holds a new UID and its bucket may hold another workload's data, so
	// the purge fails closed instead of deleting the wrong prefix.
	expectedUID := ""
	if worker.Status.StoreUID != nil {
		expectedUID = *worker.Status.StoreUID
	}
	if expectedUID == "" {
		// A Worker bound before v0.4.0 holds no status.storeUID. The
		// purge is allowed only on the verified kworkerd.io/pin-store-uid
		// annotation naming the live UID exactly; it is never allowed on
		// an unverified store.
		pinAnn := strings.TrimSpace(worker.GetAnnotations()[PinStoreUIDAnnotation])
		switch {
		case pinAnn != "" && pinAnn == string(store.GetUID()):
			expectedUID = pinAnn
		case pinAnn != "":
			return r.purgeFailed(ctx, worker, fmt.Sprintf("ClusterStore %s UID %s does not match the %s annotation %s; verify the UID or set kworkerd.io/skip-purge-on-delete=true", storeName, store.GetUID(), PinStoreUIDAnnotation, pinAnnForMessage(pinAnn)), r.projectionDelay())
		default:
			return r.purgeFailed(ctx, worker, fmt.Sprintf("Worker status.storeUID is unset (legacy pre-v0.4.0 bind); verify ClusterStore %s UID and set %s=<uid> or set kworkerd.io/skip-purge-on-delete=true", storeName, PinStoreUIDAnnotation), r.projectionDelay())
		}
	}
	if expectedUID != string(store.GetUID()) {
		return r.purgeFailed(ctx, worker, fmt.Sprintf("ClusterStore %s UID %s does not match pinned status.storeUID %s; restore original store or set kworkerd.io/skip-purge-on-delete=true", storeName, store.GetUID(), expectedUID), r.projectionDelay())
	}
	provider := providerOf(store)
	if provider == "s3" && store.Spec.Endpoint != nil && *store.Spec.Endpoint != "" {
		if _, _, _, err := objstore.ParseEndpoint(*store.Spec.Endpoint, r.runtime.AllowHTTPBucketEndpoints); err != nil {
			return r.purgeFailed(ctx, worker, "ClusterStore endpoint is invalid for purge under current manager flags; fix it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
		}
	}
	if storeRefusedCredentials(store) {
		return r.purgeFailed(ctx, worker, "ClusterStore credentials are invalid; fix the store or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
	}

	// Read both sources together so both projections share one (secret, bundle) revision.
	var credentials Credentials
	var secretVer sourceVersion
	if store.Spec.CredentialsSecretRef != nil {
		var err error
		credentials, secretVer, err = readCredentials(ctx, r.direct, r.projection.CredentialsNamespace, store)
		if err != nil {
			if isInvalid(err) {
				return r.purgeFailed(ctx, worker, "ClusterStore credentials cannot be used for purge; fix the store or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
			}
			return reconcile.Result{}, err
		}
	}
	var caPEM []byte
	var bundleVer sourceVersion
	useCA := provider == "s3" && store.Spec.CABundleConfigMapRef != nil
	if useCA {
		var err error
		_, caPEM, bundleVer, err = readCABundle(ctx, r.direct, r.projection.CredentialsNamespace, store)
		if err != nil {
			if isInvalid(err) {
				return r.purgeFailed(ctx, worker, "ClusterStore CA bundle cannot be used for purge; fix the store or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
			}
			return reconcile.Result{}, err
		}
	}

	// Read-only Step E metadata preflight before writing any projection: use
	// PartialObjectMetadata so Secret values are never decoded, and keep the
	// snapshots to pass directly into applySecretProjection/applyConfigMapProjection.
	var secSnap, caSnap projectionSnapshot
	if store.Spec.CredentialsSecretRef != nil {
		var err error
		secSnap, err = classifyMeta(ctx, r.direct, worker, "Secret", worker.GetNamespace(), StoreCredsName(worker))
		if err != nil {
			return reconcile.Result{}, err
		}
		if secSnap.state != Missing && (secSnap.state != Managed || !secSnap.controlled) {
			return r.purgeFailed(ctx, worker, "foreign Secret occupies store credentials projection name; remove it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
		}
	}
	if useCA {
		var err error
		caSnap, err = classifyMeta(ctx, r.direct, worker, "ConfigMap", worker.GetNamespace(), StoreCAName(worker))
		if err != nil {
			return reconcile.Result{}, err
		}
		if caSnap.state != Missing && (caSnap.state != Managed || !caSnap.controlled) {
			return r.purgeFailed(ctx, worker, "foreign ConfigMap occupies store CA projection name; remove it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
		}
	}

	// Validate runtime.imagePullSecrets via fetchSecretMeta (never leaks NotFound).
	if rt := worker.Spec.Runtime; rt != nil {
		memo := map[string]cachedSecretMeta{}
		for i, ref := range rt.ImagePullSecrets {
			field := fmt.Sprintf("spec.runtime.imagePullSecrets[%d]", i)
			if err := validateWorkerSecretRefName(worker, ref.Name, field, r.runtime.SystemNamespace); err != nil {
				return r.purgeFailed(ctx, worker, err.Error(), r.projectionDelay())
			}
			meta, err := fetchSecretMeta(ctx, r.direct, worker.GetNamespace(), ref.Name, memo)
			if err != nil {
				return reconcile.Result{}, err
			}
			if !meta.found {
				return r.purgeFailed(ctx, worker, fmt.Sprintf("Secret %s/%s referenced by %s does not exist", worker.GetNamespace(), ref.Name, field), r.projectionDelay())
			}
			if meta.isSAToken || meta.isManaged {
				return r.purgeFailed(ctx, worker, fmt.Sprintf("%s refuses to reference service account token or operator-managed Secret", field), r.projectionDelay())
			}
			_, hasJSON := meta.keys[corev1.DockerConfigJsonKey]
			_, hasCfg := meta.keys[corev1.DockerConfigKey]
			if !hasJSON && (!meta.isDockercfg || !hasCfg) {
				return r.purgeFailed(ctx, worker, fmt.Sprintf("Secret %s/%s referenced by %s is missing a required key", worker.GetNamespace(), ref.Name, field), r.projectionDelay())
			}
		}
		if store.Spec.CredentialsSecretRef == nil && rt.ServiceAccountName != nil && *rt.ServiceAccountName != "" {
			if err := validateServiceAccountName(*rt.ServiceAccountName); err != nil {
				return r.purgeFailed(ctx, worker, err.Error(), r.projectionDelay())
			}
			sa := &corev1.ServiceAccount{}
			if err := r.direct.Get(ctx, apitypes.NamespacedName{Namespace: worker.GetNamespace(), Name: *rt.ServiceAccountName}, sa); err != nil {
				if apierrors.IsNotFound(err) {
					return r.purgeFailed(ctx, worker, fmt.Sprintf("ServiceAccount %s/%s does not exist for purge; restore it or set kworkerd.io/skip-purge-on-delete=true", worker.GetNamespace(), *rt.ServiceAccountName), r.projectionDelay())
				}
				return reconcile.Result{}, err
			}
		}
	}

	if store.Spec.CredentialsSecretRef != nil {
		if cond, err := r.applySecretProjection(ctx, worker, store, secSnap, credentials, secretVer, bundleVer); err != nil {
			if isTerminatingNamespaceErr(err) {
				return r.purgeFailed(ctx, worker, "namespace is terminating; set kworkerd.io/skip-purge-on-delete=true to release", r.projectionDelay())
			}
			return reconcile.Result{}, err
		} else if cond != nil {
			return r.purgeFailed(ctx, worker, cond.Message, r.projectionDelay())
		}
	}
	if useCA {
		if cond, err := r.applyConfigMapProjection(ctx, worker, store, caSnap, caPEM, secretVer, bundleVer); err != nil {
			if isTerminatingNamespaceErr(err) {
				return r.purgeFailed(ctx, worker, "namespace is terminating; set kworkerd.io/skip-purge-on-delete=true to release", r.projectionDelay())
			}
			return reconcile.Result{}, err
		} else if cond != nil {
			return r.purgeFailed(ctx, worker, cond.Message, r.projectionDelay())
		}
	}

	// Step F: create deterministic <name>-purge Job.
	job, err := BuildPurgeJob(worker, store, prefix, r.runtime, scheme)
	if err != nil {
		return r.purgeFailed(ctx, worker, err.Error(), r.projectionDelay())
	}
	if err := r.direct.Create(ctx, job); err != nil {
		if apierrors.IsAlreadyExists(err) {
			probe := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: PurgeJobName(worker)}}
			state, existing, _, cerr := classifyLive(ctx, r.direct, scheme, worker, probe)
			if cerr != nil {
				return reconcile.Result{}, cerr
			}
			if state == Missing {
				return reconcile.Result{}, ErrConflict
			}
			if state != Managed || !metav1.IsControlledBy(existing, worker) {
				return r.purgeFailed(ctx, worker, "foreign Job occupies purge Job name; remove it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
			}
			if done, res, evalErr := r.evaluatePurgeJobs(ctx, worker); done || evalErr != nil {
				return res, evalErr
			}
			return reconcile.Result{}, ErrConflict
		}
		if isTerminatingNamespaceErr(err) {
			return r.purgeFailed(ctx, worker, "namespace is terminating; set kworkerd.io/skip-purge-on-delete=true to release", r.projectionDelay())
		}
		return reconcile.Result{}, fmt.Errorf("creating purge Job %s/%s: %w", job.GetNamespace(), job.GetName(), err)
	}
	emitEvent(r.recorder, worker, EventTypeNormal, EventReasonPurgeStarted,
		fmt.Sprintf("purge Job %s/%s started to delete the bucket prefix of Worker %s/%s", job.GetNamespace(), job.GetName(), worker.GetNamespace(), worker.GetName()))
	return r.purgeWait(ctx, worker, msgPurgeJobRunning, 0)
}

func (r *WorkerReconciler) evaluatePurgeJobs(ctx context.Context, worker *v1alpha1.Worker) (bool, reconcile.Result, error) {
	scheme := r.client.Scheme()
	detProbe := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: PurgeJobName(worker)}}
	detState, detObj, _, err := classifyLive(ctx, r.direct, scheme, worker, detProbe)
	if err != nil {
		return true, reconcile.Result{}, err
	}
	if detState != Missing && (detState != Managed || !metav1.IsControlledBy(detObj, worker)) {
		res, werr := r.purgeFailed(ctx, worker, "foreign Job occupies purge Job name; remove it or set kworkerd.io/skip-purge-on-delete=true", r.projectionDelay())
		return true, res, werr
	}

	jobs, err := r.listManagedPurgeJobs(ctx, worker)
	if err != nil {
		return true, reconcile.Result{}, err
	}
	if detState == Managed && metav1.IsControlledBy(detObj, worker) {
		detJob := detObj.(*batchv1.Job)
		found := false
		for i := range jobs {
			if jobs[i].UID == detJob.UID {
				found = true
				break
			}
		}
		if !found {
			jobs = append(jobs, *detJob)
		}
	}
	if len(jobs) == 0 {
		return false, reconcile.Result{}, nil
	}

	// Strict precedence: active first, failed second, complete last.
	hasActive := false
	hasFailed := false
	hasComplete := false
	for i := range jobs {
		complete, failed := jobTerminalState(&jobs[i])
		switch {
		case failed:
			hasFailed = true
		case complete:
			hasComplete = true
		default:
			hasActive = true
		}
	}
	if hasActive {
		res, werr := r.purgeWait(ctx, worker, msgPurgeJobRunning, 0)
		return true, res, werr
	}
	if hasFailed {
		res, werr := r.purgeFailed(ctx, worker, "purge Job failed; inspect Job logs, fix the store or credentials, and delete the failed Job to retry, or set kworkerd.io/skip-purge-on-delete=true", 0)
		return true, res, werr
	}
	if hasComplete {
		if _, err := PatchFinalizers(ctx, r.direct, scheme, worker, nil, []string{PurgeFinalizer}); err != nil {
			return true, reconcile.Result{}, err
		}
		emitEvent(r.recorder, worker, EventTypeNormal, EventReasonPurgeSucceeded,
			fmt.Sprintf("purge of Worker %s/%s succeeded; the bucket prefix is deleted", worker.GetNamespace(), worker.GetName()))
		recordPurgeResult("succeeded")
		return true, reconcile.Result{}, nil
	}
	return false, reconcile.Result{}, nil
}

func jobTerminalState(job *batchv1.Job) (complete, failed bool) {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			complete = true
		case batchv1.JobFailed:
			failed = true
		}
	}
	return complete, failed
}

// patchDeploymentReplicasZero atomically sets /spec/replicas=0 and
// /spec/paused=false on liveDep using RFC 6902 JSONPatch preconditions on
// /metadata/uid and /metadata/resourceVersion ("add" works whether either
// optional field is absent, false, or true). On any non-NotFound/non-Conflict
// patch error it re-reads metadata directly (matching ClaimInUse) instead of
// matching JSONPatch error text.
func patchDeploymentReplicasZero(ctx context.Context, direct ctrlclient.Client, liveDep *appsv1.Deployment) error {
	uidBytes, err := json.Marshal(liveDep.GetUID())
	if err != nil {
		return fmt.Errorf("encoding UID for Deployment %s/%s: %w", liveDep.Namespace, liveDep.Name, err)
	}
	rvBytes, err := json.Marshal(liveDep.GetResourceVersion())
	if err != nil {
		return fmt.Errorf("encoding resourceVersion for Deployment %s/%s: %w", liveDep.Namespace, liveDep.Name, err)
	}
	ops := []jsonPatchOperation{
		{Op: "test", Path: "/metadata/uid", Value: uidBytes},
		{Op: "test", Path: "/metadata/resourceVersion", Value: rvBytes},
		{Op: "add", Path: "/spec/replicas", Value: json.RawMessage(`0`)},
		{Op: "add", Path: "/spec/paused", Value: json.RawMessage(`false`)},
	}
	body, err := json.Marshal(ops)
	if err != nil {
		return fmt.Errorf("encoding scale-to-zero patch for Deployment %s/%s: %w", liveDep.Namespace, liveDep.Name, err)
	}
	patched := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: liveDep.Namespace, Name: liveDep.Name}}
	patchErr := direct.Patch(ctx, patched, ctrlclient.RawPatch(apitypes.JSONPatchType, body))
	if patchErr == nil {
		return nil
	}
	if apierrors.IsNotFound(patchErr) || apierrors.IsConflict(patchErr) {
		return fmt.Errorf("%w: Deployment %s/%s: %v", ErrConflict, liveDep.Namespace, liveDep.Name, patchErr)
	}
	meta := &metav1.PartialObjectMetadata{}
	meta.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("Deployment"))
	if readErr := direct.Get(ctx, apitypes.NamespacedName{Namespace: liveDep.Namespace, Name: liveDep.Name}, meta); apierrors.IsNotFound(readErr) || (readErr == nil && (meta.GetUID() != liveDep.GetUID() || meta.GetResourceVersion() != liveDep.GetResourceVersion())) {
		return fmt.Errorf("%w: Deployment %s/%s changed during scale-to-zero: %v", ErrConflict, liveDep.Namespace, liveDep.Name, patchErr)
	}
	return fmt.Errorf("scaling Deployment %s/%s to 0: %w", liveDep.Namespace, liveDep.Name, patchErr)
}

// scaleDownIfSuspended scales a managed, Worker-controlled Deployment to
// replicas=0 and paused=false when effectiveReplicas(worker) == 0, so
// Suspended Workers still stop on Degraded store/key/input exits. Missing,
// foreign, and labeled-but-unowned Deployments are left untouched. Every
// successful exit also reports the scale to the rollout gate, so scaling a
// crashing or in-flight Worker to 0 under any error state (store mismatch,
// unbound, claim refusal, unknown channel, refused projection) releases its
// breaker, its in-flight slot, and any stale hold immediately.
func (r *WorkerReconciler) scaleDownIfSuspended(ctx context.Context, worker *v1alpha1.Worker) (err error) {
	if effectiveReplicas(worker) != 0 {
		return nil
	}
	defer func() {
		if err == nil && r.rolloutGate != nil {
			r.rolloutGate.ReportLiveHealth(apitypes.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()},
				workerdChannelOf(worker), "", 0, v1alpha1.Condition{}, false, false)
		}
	}()
	depProbe := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: worker.GetName()}}
	state, liveObj, _, classifyErr := classifyLive(ctx, r.direct, r.client.Scheme(), worker, depProbe)
	if classifyErr != nil {
		return classifyErr
	}
	if state == Missing {
		return nil
	}
	liveDep := liveObj.(*appsv1.Deployment)
	if state != Managed || !metav1.IsControlledBy(liveDep, worker) {
		return nil
	}
	if liveDep.Spec.Replicas == nil || *liveDep.Spec.Replicas != 0 || liveDep.Spec.Paused {
		return patchDeploymentReplicasZero(ctx, r.direct, liveDep)
	}
	return nil
}

func (r *WorkerReconciler) scaleDeploymentToZero(ctx context.Context, worker *v1alpha1.Worker) (waiting bool, blockedMsg string, err error) {
	depProbe := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: worker.GetName()}}
	state, liveObj, _, err := classifyLive(ctx, r.direct, r.client.Scheme(), worker, depProbe)
	if err != nil {
		return false, "", err
	}
	if state == Missing {
		return false, "", nil
	}
	liveDep := liveObj.(*appsv1.Deployment)
	if state != Managed || !metav1.IsControlledBy(liveDep, worker) {
		return false, "cannot scale foreign or unowned Deployment for purge; remove it or set kworkerd.io/skip-purge-on-delete=true", nil
	}
	if liveDep.Spec.Replicas == nil || *liveDep.Spec.Replicas != 0 || liveDep.Spec.Paused {
		if err := patchDeploymentReplicasZero(ctx, r.direct, liveDep); err != nil {
			return false, "", err
		}
		return true, "", nil
	}
	if liveDep.Status.ObservedGeneration < liveDep.Generation || liveDep.Status.Replicas > 0 {
		return true, "", nil
	}
	return false, "", nil
}

func (r *WorkerReconciler) listWorkerPods(ctx context.Context, worker *v1alpha1.Worker) (int, error) {
	pods := &corev1.PodList{}
	if err := r.direct.List(ctx, pods, ctrlclient.InNamespace(worker.GetNamespace()), ctrlclient.MatchingLabels(podLabels(worker))); err != nil {
		return 0, fmt.Errorf("listing pods for purge of %s/%s: %w", worker.GetNamespace(), worker.GetName(), err)
	}
	active := 0
	for i := range pods.Items {
		phase := pods.Items[i].Status.Phase
		if phase != corev1.PodSucceeded && phase != corev1.PodFailed {
			active++
		}
	}
	return active, nil
}

func (r *WorkerReconciler) listManagedPurgeJobs(ctx context.Context, worker *v1alpha1.Worker) ([]batchv1.Job, error) {
	list := &batchv1.JobList{}
	if err := r.direct.List(ctx, list, ctrlclient.InNamespace(worker.GetNamespace()), ctrlclient.MatchingLabels(purgeJobLabels(worker))); err != nil {
		return nil, fmt.Errorf("listing purge Jobs for %s/%s: %w", worker.GetNamespace(), worker.GetName(), err)
	}
	var managed []batchv1.Job
	for i := range list.Items {
		if metav1.IsControlledBy(&list.Items[i], worker) {
			managed = append(managed, list.Items[i])
		}
	}
	return managed, nil
}

func (r *WorkerReconciler) hasManagedChildrenOrPods(ctx context.Context, worker *v1alpha1.Worker) (bool, error) {
	ns, name := worker.GetNamespace(), worker.GetName()
	scheme := r.client.Scheme()
	checks := []ctrlclient.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}},
		&netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: NetworkPolicyName(worker)}},
		&policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: SourceConfigMapName(worker)}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: EnvOverlayConfigMapName(worker)}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: StoreCAName(worker)}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: RegistryCAName(worker)}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: PurgeJobName(worker)}},
	}
	for _, probe := range checks {
		_, obj, _, err := classifyLive(ctx, r.direct, scheme, worker, probe)
		if err != nil {
			return false, err
		}
		if obj != nil && metav1.IsControlledBy(obj, worker) {
			return true, nil
		}
	}
	// Probe <name>-cluster-key and <name>-store-creds via PartialObjectMetadata
	// so Secret values are never decoded into controller structs.
	for _, secretName := range []string{ClusterKeyName(worker), StoreCredsName(worker)} {
		meta := &metav1.PartialObjectMetadata{}
		meta.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Secret"})
		if err := r.direct.Get(ctx, apitypes.NamespacedName{Namespace: ns, Name: secretName}, meta); err != nil {
			if !apierrors.IsNotFound(err) {
				return false, err
			}
		} else if metav1.IsControlledBy(meta, worker) {
			return true, nil
		}
	}
	jobs, err := r.listManagedPurgeJobs(ctx, worker)
	if err != nil {
		return false, err
	}
	if len(jobs) > 0 {
		return true, nil
	}
	activePods, err := r.listWorkerPods(ctx, worker)
	if err != nil {
		return false, err
	}
	return activePods > 0, nil
}

// BuildPurgeJob constructs the deterministic, restricted-PSS batch/v1 Job that
// invokes cmd/stager purge for a deleting Worker. RuntimeClassName is
// intentionally omitted (operator-owned distroless stager, zero tenant code).
// TTLSecondsAfterFinished is intentionally omitted so failed Jobs stay intact
// for log inspection and manual retry; succeeded Jobs are GC'd via the Worker
// controller OwnerReference once PurgeFinalizer is removed.
func BuildPurgeJob(worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, bucketPrefix string, opts RuntimeOptions, scheme *runtime.Scheme) (*batchv1.Job, error) {
	deadline := opts.PurgeDeadline
	if deadline <= 0 {
		deadline = stagercontract.DefaultPurgeDeadline
	}
	activeDeadline := int64(math.Ceil(deadline.Seconds())) + 30
	provider := providerOf(store)
	args := []string{
		stagercontract.PurgeSubcommand,
		"--" + stagercontract.FlagContract + "=" + strconv.Itoa(stagercontract.ContractVersion),
		"--" + stagercontract.FlagBucketPrefix + "=" + bucketPrefix,
		"--" + stagercontract.FlagWorkerNamespace + "=" + worker.GetNamespace(),
		"--" + stagercontract.FlagWorkerName + "=" + worker.GetName(),
		"--" + stagercontract.FlagPurgeDeadline + "=" + deadline.String(),
	}
	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount
	secretMode := DefaultSecretMode

	if provider == "s3" {
		if store.Spec.Endpoint != nil && *store.Spec.Endpoint != "" {
			args = append(args, "--"+stagercontract.FlagEndpoint+"="+*store.Spec.Endpoint)
			if strings.HasPrefix(strings.ToLower(*store.Spec.Endpoint), "http://") && opts.AllowHTTPBucketEndpoints {
				args = append(args, "--"+stagercontract.FlagAllowHTTPBucket+"=true")
			}
		}
		if store.Spec.Region != nil && *store.Spec.Region != "" {
			args = append(args, "--"+stagercontract.FlagRegion+"="+*store.Spec.Region)
		}
		// Explicit addressing style override (Block 12.6); Auto omits the flag
		// for 100% v0.2.0 parity.
		switch s3AddressingStyle(store) {
		case "Path":
			args = append(args, "--"+stagercontract.FlagS3AddressingStyle+"="+stagercontract.S3AddressingPath)
		case "VirtualHosted":
			args = append(args, "--"+stagercontract.FlagS3AddressingStyle+"="+stagercontract.S3AddressingVirtualHosted)
		}
		if store.Spec.CABundleConfigMapRef != nil {
			volumes = append(volumes, corev1.Volume{
				Name: "store-ca",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: StoreCAName(worker)},
						Items:                []corev1.KeyToPath{{Key: CAKey, Path: CAKey}},
					},
				},
			})
			mounts = append(mounts, corev1.VolumeMount{Name: "store-ca", MountPath: CABundleMountPath, ReadOnly: true})
			args = append(args, "--"+stagercontract.FlagCAFile+"="+CABundleMountPath+"/"+CAKey)
		}
	}

	if store.Spec.CredentialsSecretRef != nil {
		credsDir := S3CredsMountPath
		if provider == "gs" {
			credsDir = GCPCredsMountPath
		}
		volumes = append(volumes, corev1.Volume{
			Name: "store-creds",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName:  StoreCredsName(worker),
					DefaultMode: ptr.To(secretMode),
					Items:       []corev1.KeyToPath{{Key: ProjectionKey, Path: ProjectionKey}},
				},
			},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: "store-creds", MountPath: credsDir, ReadOnly: true})
		args = append(args, "--"+stagercontract.FlagCredsFile+"="+credsDir+"/"+ProjectionKey)
	}

	podSpec := corev1.PodSpec{
		RestartPolicy:                corev1.RestartPolicyNever,
		AutomountServiceAccountToken: ptr.To(false),
		EnableServiceLinks:           ptr.To(false),
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: ptr.To(true),
			RunAsUser:    ptr.To(RestrictedUID),
			RunAsGroup:   ptr.To(RestrictedUID),
			FSGroup:      ptr.To(RestrictedUID),
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
		},
		Volumes: volumes,
		Containers: []corev1.Container{
			{
				Name:         purgeContainerName,
				Image:        opts.StagerImage,
				Args:         args,
				VolumeMounts: mounts,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse(DefaultStageCPURequest),
						corev1.ResourceMemory: resource.MustParse(DefaultStageMemoryRequest),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse(DefaultStageCPULimit),
						corev1.ResourceMemory: resource.MustParse(DefaultStageMemoryLimit),
					},
				},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(false),
					ReadOnlyRootFilesystem:   ptr.To(true),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
			},
		},
	}

	if rt := worker.Spec.Runtime; rt != nil {
		if len(rt.NodeSelector) > 0 {
			podSpec.NodeSelector = make(map[string]string, len(rt.NodeSelector))
			for k, v := range rt.NodeSelector {
				podSpec.NodeSelector[k] = v
			}
		}
		if len(rt.Tolerations) > 0 {
			podSpec.Tolerations = convertTolerations(rt.Tolerations)
		}
		if len(rt.ImagePullSecrets) > 0 {
			podSpec.ImagePullSecrets = make([]corev1.LocalObjectReference, 0, len(rt.ImagePullSecrets))
			for _, ref := range rt.ImagePullSecrets {
				podSpec.ImagePullSecrets = append(podSpec.ImagePullSecrets, corev1.LocalObjectReference{Name: ref.Name})
			}
		}
		if store.Spec.CredentialsSecretRef == nil && rt.ServiceAccountName != nil && *rt.ServiceAccountName != "" {
			podSpec.ServiceAccountName = *rt.ServiceAccountName
		}
	}

	labelsMap := purgeJobLabels(worker)
	job := &batchv1.Job{
		TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      PurgeJobName(worker),
			Labels:    labelsMap,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:          ptr.To(PurgeJobBackoffLimit),
			ActiveDeadlineSeconds: ptr.To(activeDeadline),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: purgeJobLabels(worker),
				},
				Spec: podSpec,
			},
		},
	}
	if err := own(job, worker, ComponentPurge, scheme); err != nil {
		return nil, err
	}
	return job, nil
}
