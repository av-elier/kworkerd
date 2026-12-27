package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
)

// ProjectionOptions are what the Worker controller needs to project
// the credentials of a store into the namespace of a Worker.
type ProjectionOptions struct {
	// CredentialsNamespace is the one namespace where the sources of a
	// store may live.
	CredentialsNamespace string
	// Interval is how long a Worker whose store is ready (or whose
	// store holds a source to project) is looked at again when nothing
	// else changed. Referenced Secrets and ConfigMaps are watched via
	// the value-stripping RefCache (Step 6.3), while cluster key,
	// projections, RuntimeClass, and ServiceAccount have no watch, so
	// this requeue detects their loss or creation.
	// Zero turns the requeue off; a refusal is then looked at again
	// after ConflictWait.
	Interval time.Duration
}

// WorkerReconciler is the controller of Worker. It reads through
// client, which is backed by the cache, and reads what a decision
// depends on (the store it binds, the finalizer it claims, the sources
// of its credentials) through direct, the client without a cache.
// It digests kworkerd.io/reconciled-revision with the holder.
type WorkerReconciler struct {
	client     ctrlclient.Client
	direct     ctrlclient.Client
	holder     *hmackey.Holder
	projection ProjectionOptions
	runtime    RuntimeOptions
	now        func() time.Time
	// memory guards known.
	memory sync.Mutex
	// known tells, per name of a projection, the UID of the Worker for
	// which the controller found the name absent, or deleted what it
	// held, since it started: such a name is not deleted again on every
	// reconcile, only for a Worker created again under the name, or
	// once a projection was written under it. The entries of a Worker
	// go when the Worker does.
	known map[string]apitypes.UID
}

// NewWorkerReconciler returns the reconciler of Worker, which projects
// the credentials of the store into the namespace of the Worker with
// projection and builds the Deployment with runtimeOpts.
func NewWorkerReconciler(client, direct ctrlclient.Client, holder *hmackey.Holder, projection ProjectionOptions, runtimeOpts RuntimeOptions) *WorkerReconciler {
	return &WorkerReconciler{
		client: client, direct: direct, holder: holder, projection: projection, runtime: runtimeOpts,
		known: map[string]apitypes.UID{},
	}
}

// Reconcile binds a Worker to its store, projects the credentials of
// the store into the namespace of the Worker, reconciles the fleet, and
// manages the purge finalizer on deletion. The Worker is read
// authoritatively through direct so a lagging cache never lets bind run
// once deletion starts.
func (r *WorkerReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	worker := &v1alpha1.Worker{}
	if err := r.direct.Get(ctx, request.NamespacedName, worker); err != nil {
		if apierrors.IsNotFound(err) {
			worker.Namespace, worker.Name = request.Namespace, request.Name
			r.forget(worker)
		}
		return Outcome(ctrlclient.IgnoreNotFound(err))
	}
	var (
		result reconcile.Result
		err    error
	)
	if worker.GetDeletionTimestamp() != nil {
		result, err = r.reconcileDeletion(ctx, worker)
	} else {
		result, err = r.bind(ctx, worker)
	}
	if err == nil || errors.Is(err, ErrConflict) || apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		// A NotFound is a Worker that went away while it was reconciled:
		// nothing is left to write to.
		return OutcomeOf(result, ctrlclient.IgnoreNotFound(err))
	}
	return reconcile.Result{}, r.fail(ctx, worker, err)
}

// fail writes the error of a reconcile as the Ready condition and
// returns it, preserving PhasePurging during an active Purge deletion.
func (r *WorkerReconciler) fail(ctx context.Context, worker *v1alpha1.Worker, cause error) error {
	_, err := WriteStatus(ctx, r.client, worker, false, func(status StatusNext) {
		SetCondition(status.Conditions, ErrorCondition(cause), worker.GetGeneration(), r.currentTime())
		if worker.GetDeletionTimestamp() != nil &&
			HasFinalizer(worker, PurgeFinalizer) &&
			deletionPolicy(worker) == "Purge" &&
			worker.Annotations[SkipPurgeAnnotation] != "true" {
			*status.Phase = PhasePurging
		}
	})
	if err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// deletionStarted re-reads worker directly before a mutating bind step so
// deletion beginning after the entry Get never lets bind claim or write.
func (r *WorkerReconciler) deletionStarted(ctx context.Context, worker *v1alpha1.Worker) (bool, error) {
	fresh := &v1alpha1.Worker{}
	if err := r.direct.Get(ctx, ctrlclient.ObjectKeyFromObject(worker), fresh); err != nil {
		return false, err
	}
	*worker = *fresh
	return worker.GetDeletionTimestamp() != nil, nil
}

// storeRef returns the name a Worker names in spec.storage.storeRef, or
// an empty string.
func storeRef(worker *v1alpha1.Worker) string {
	if worker.Spec.Storage == nil || worker.Spec.Storage.StoreRef == nil {
		return ""
	}
	return *worker.Spec.Storage.StoreRef
}

// bind resolves the store of the Worker, claims it, projects the
// credentials of the store, and writes the status. Every outcome that
// decides the status writes it with the generation complete, returns
// no error, and says when the Worker is to be looked at again.
func (r *WorkerReconciler) bind(ctx context.Context, worker *v1alpha1.Worker) (reconcile.Result, error) {
	// Ensure PurgeFinalizer is present before binding, claiming a store, or
	// creating any child object.
	if !HasFinalizer(worker, PurgeFinalizer) {
		added, err := PatchFinalizers(ctx, r.direct, r.client.Scheme(), worker, []string{PurgeFinalizer}, nil)
		if err != nil {
			if IsFinalizerForbidden(err) {
				return Outcome(nil)
			}
			return reconcile.Result{}, err
		}
		if added {
			deleting, err := r.deletionStarted(ctx, worker)
			if err != nil {
				return reconcile.Result{}, err
			}
			if deleting {
				return r.reconcileDeletion(ctx, worker)
			}
		}
	}

	namespaceName, name := worker.GetNamespace(), worker.GetName()
	pin := pinned(worker)
	reference := storeRef(worker)

	// 1. The store: the pin wins; without a pin, the storeRef, or the
	// default of the cluster.
	var storeName string
	switch {
	case pin != "":
		if reference != "" && reference != pin {
			return r.write(ctx, worker, storeMismatch(reference, pin), "", "", 0)
		}
		storeName = pin
	case reference != "":
		storeName = reference
	}

	// 2. The store as the API server holds it: the object the admission
	// is evaluated on and whose version the claim tests. The default is
	// resolved in the same uncached read, because a cache that has not
	// yet received a change of isDefault would pin the Worker to a
	// store that is no longer the default.
	var store *v1alpha1.ClusterStore
	if storeName != "" {
		store = &v1alpha1.ClusterStore{}
		err := r.direct.Get(ctx, apitypes.NamespacedName{Name: storeName}, store)
		switch {
		case apierrors.IsNotFound(err):
			return r.unbound(ctx, worker, pin, storeMissing(storeName))
		case err != nil:
			return reconcile.Result{}, fmt.Errorf("reading ClusterStore %s: %w", storeName, err)
		}
	} else {
		stores := &v1alpha1.ClusterStoreList{}
		if err := r.direct.List(ctx, stores); err != nil {
			return reconcile.Result{}, fmt.Errorf("listing the ClusterStores: %w", err)
		}
		var reason string
		store, reason = DefaultStore(stores.Items)
		if store == nil {
			return r.write(ctx, worker, noDefault(reason), "", "", 0)
		}
		storeName = store.GetName()
	}
	if store.GetDeletionTimestamp() != nil {
		return r.unbound(ctx, worker, pin, storeTerminating(storeName))
	}

	// 3. The namespace of the Worker must be admitted by the store. The
	// namespace of a Worker that is not pinned is read without the
	// cache, since the pin is permanent and a stale label would admit
	// the namespace for good.
	namespace := &corev1.Namespace{}
	reader := r.client
	if pin == "" {
		reader = r.direct
	}
	if err := reader.Get(ctx, apitypes.NamespacedName{Name: namespaceName}, namespace); err != nil {
		if !apierrors.IsNotFound(err) {
			return reconcile.Result{}, fmt.Errorf("reading the Namespace %s: %w", namespaceName, err)
		}
		namespace = nil
	}
	if !NamespaceAllowed(store, namespace) {
		return r.unbound(ctx, worker, pin, namespaceNotAdmitted(namespaceName, storeName))
	}

	// 4. A Worker that is not pinned claims the store before the pin.
	if pin == "" {
		if deleting, err := r.deletionStarted(ctx, worker); err != nil {
			return reconcile.Result{}, err
		} else if deleting {
			return r.reconcileDeletion(ctx, worker)
		}
		claimed, err := r.claim(ctx, worker, store, storeName)
		if claimed == nil {
			return reconcile.Result{}, err
		}
		store = claimed
	}

	// 5. A Worker is never re-pinned: the bucket of the pinned store
	// must give the prefix that was pinned. A store that gives another
	// prefix is neither restored nor claimed.
	prefix := BucketPrefix(store.Spec.Bucket, namespaceName, name)
	if pin != "" && worker.Status.BucketPrefix != nil && *worker.Status.BucketPrefix != prefix {
		return r.write(ctx, worker, bucketMismatch(storeName, store.Spec.Bucket, *worker.Status.BucketPrefix), "", "", 0)
	}

	// 6. A bound Worker claims again only when the pinned store does not
	// hold the finalizer, so that a store created again is protected.
	if pin != "" && !HasFinalizer(store, InUseFinalizer) {
		if deleting, err := r.deletionStarted(ctx, worker); err != nil {
			return reconcile.Result{}, err
		} else if deleting {
			return r.reconcileDeletion(ctx, worker)
		}
		claimed, err := r.claim(ctx, worker, store, storeName)
		if claimed == nil {
			return reconcile.Result{}, err
		}
		store = claimed
	}

	// 7. Re-check deletion before projecting credentials or writing children.
	if deleting, err := r.deletionStarted(ctx, worker); err != nil {
		return reconcile.Result{}, err
	} else if deleting {
		return r.reconcileDeletion(ctx, worker)
	}
	conditions := WorkerConditions(store)
	sources, refused, err := r.project(ctx, worker, store)
	if err != nil {
		return reconcile.Result{}, err
	}
	requeue := time.Duration(0)
	if store.Spec.CredentialsSecretRef != nil || store.Spec.CABundleConfigMapRef != nil {
		// Nothing else brings a Worker back to a projection that was
		// deleted in its namespace: the requeue does.
		requeue = r.projectionDelay()
	}
	var applyStatus func(StatusNext)
	if refused != nil {
		// The API server refuses the projection for good: the reason is
		// reported in place of the Ready of the store, and the Worker is
		// looked at again after the delay of the projections. ClusterKeyReady,
		// FleetAvailable, and the Deployment are left untouched.
		conditions = replaceCondition(conditions, *refused)
		requeue = r.projectionDelay()
	} else if storeReady := FindCondition(conditions, CondStoreReady); storeReady != nil && storeReady.Status == True {
		if deleting, err := r.deletionStarted(ctx, worker); err != nil {
			return reconcile.Result{}, err
		} else if deleting {
			return r.reconcileDeletion(ctx, worker)
		}
		// Unconditional requeue covers ClusterKeyReady, RuntimeClassNotFound,
		// InvalidResources, ForeignObject, ImmutableFieldMismatch, and
		// !sources.valid (none has a watch).
		requeue = r.projectionDelay()
		conditions, applyStatus, err = r.reconcileFleet(ctx, worker, store, prefix, *storeReady, sources, conditions)
		if err != nil {
			return reconcile.Result{}, err
		}
	}
	return r.writeWith(ctx, worker, conditions, storeName, prefix, requeue, applyStatus)
}

// SetClock replaces the clock used for status timestamps (for deterministic tests).
func (r *WorkerReconciler) SetClock(fn func() time.Time) { r.now = fn }

// currentTime returns the reconciler clock (falling back to package clock).
func (r *WorkerReconciler) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return clock()
}

// projectedSources carries the source versions read by r.project and whether
// those sources were valid for pod-template revision annotations.
type projectedSources struct {
	secret sourceVersion
	bundle sourceVersion
	valid  bool
}

// reconcileFleet reconciles <name>-cluster-key, <name>-source, and the
// Deployment once StoreReady==True and projections succeeded.
func (r *WorkerReconciler) reconcileFleet(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, prefix string, storeReady v1alpha1.Condition, sources projectedSources, conditions []v1alpha1.Condition) ([]v1alpha1.Condition, func(StatusNext), error) {
	scheme := r.client.Scheme()
	depProbe := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: worker.GetName()}}
	depState, depForeignErr, err := Classify(ctx, r.direct, scheme, worker, depProbe)
	if err != nil {
		return nil, nil, err
	}
	deploymentExists := depState == Managed

	clusterKey, err := r.ensureClusterKey(ctx, worker, deploymentExists)
	if err != nil {
		return nil, nil, err
	}
	conditions = replaceCondition(conditions, clusterKey)
	if clusterKey.Status != True {
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, nil))
		return conditions, nil, nil
	}
	if !sources.valid {
		wait := NewCondition(CondReady, Unknown, ReasonReconciling, "waiting for ClusterStore credential sources to become valid")
		conditions = replaceCondition(conditions, wait)
		return conditions, nil, nil
	}
	fleetFail := func(reason, msg string) []v1alpha1.Condition {
		fa := NewCondition(CondFleetAvailable, False, reason, msg)
		conditions = replaceCondition(conditions, fa)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, &fa))
		return conditions
	}
	if depState == Foreign {
		return fleetFail(ReasonForeignObject, depForeignErr.Error()), nil, nil
	}
	if worker.Spec.Runtime != nil && worker.Spec.Runtime.RuntimeClassName != nil {
		rcName := *worker.Spec.Runtime.RuntimeClassName
		if err := r.direct.Get(ctx, apitypes.NamespacedName{Name: rcName}, &nodev1.RuntimeClass{}); err != nil {
			if apierrors.IsNotFound(err) {
				return fleetFail(ReasonRuntimeClassNotFound, fmt.Sprintf("RuntimeClass %s does not exist", rcName)), nil, nil
			}
			return nil, nil, fmt.Errorf("reading RuntimeClass %s: %w", rcName, err)
		}
	}
	res, err := resolveResources(worker, r.runtime.SystemNamespace)
	if err != nil {
		return fleetFail(ReasonInvalidResources, err.Error()), nil, nil
	}
	secretsStoreEnv, refVersions, absentCMs, absentSecs, refInputsCond, invalidErr, err := resolveWorkerRefs(ctx, r.direct, worker, r.runtime.SystemNamespace)
	if err != nil {
		return nil, nil, err
	}
	if invalidErr != nil {
		return fleetFail(ReasonInvalidResources, invalidErr.Error()), nil, nil
	}
	if refInputsCond != nil {
		// Leave Deployment, Service, NetworkPolicy, PDB, and FleetAvailable
		// untouched (including at replicas: 0, where PhaseFromReady moves
		// status.phase from Suspended to Degraded so the failure stays visible).
		conditions = replaceCondition(conditions, *refInputsCond)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, refInputsCond, nil))
		return conditions, nil, nil
	}
	res.secretsStoreEnv = secretsStoreEnv
	// Omit absent optional: true configMapRefs/secretRefs from overlay.json and
	// Deployment volumes so a later-created kworkerd-managed Secret or SA token
	// is never mounted before resolveWorkerRefs validates it (RefCache wakes on
	// creation). Static limit/key checks already ran in resolveResources above.
	if len(absentCMs) > 0 || len(absentSecs) > 0 {
		res.absentOptionalCMs = absentCMs
		res.absentOptionalSecs = absentSecs
		res.envOverlayJSON, err = encodeEnvOverlay(worker, absentCMs, absentSecs)
		if err != nil {
			return fleetFail(ReasonInvalidResources, err.Error()), nil, nil
		}
	}
	// Split holder==nil (direct tests without HMAC key) from holder!=nil && !Ready
	// (startup/failover race): never strip kworkerd.io/reconciled-revision while
	// waiting for the key loader to populate Holder.
	var digest string
	if r.holder != nil {
		if !r.holder.Ready() {
			return nil, nil, ErrConflict
		}
		digest, err = computeReconciledDigest(r.holder, worker, r.runtime, res.envOverlayJSON, refVersions)
		if err != nil {
			if errors.Is(err, hmackey.ErrNoKey) {
				return nil, nil, ErrConflict
			}
			return nil, nil, err
		}
	}
	deleteSource := false
	if worker.Spec.Source.Inline != nil {
		cm, err := BuildSourceConfigMap(worker, scheme)
		if err != nil {
			return nil, nil, err
		}
		if failed, err := r.applyConfigMap(ctx, worker, cm); err != nil {
			return nil, nil, err
		} else if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, nil
		}
	} else {
		// Defer Managed <name>-source deletion until after Deployment SSA succeeds
		// so a failing child/Deployment apply never leaves running pods missing it.
		deleteSource = true
	}
	deleteEnv := false
	if res.envOverlayJSON != "" {
		envCM, err := BuildEnvOverlayConfigMap(worker, res.envOverlayJSON, scheme)
		if err != nil {
			return nil, nil, err
		}
		if failed, err := r.applyConfigMap(ctx, worker, envCM); err != nil {
			return nil, nil, err
		} else if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, nil
		}
	} else {
		// Defer Managed <name>-env deletion until after Deployment SSA succeeds
		// so existing pods mounting env-overlay never stall in ContainerCreating.
		deleteEnv = true
	}
	// Fail-closed ordering: reconcile NetworkPolicy, Service, and PDB before
	// creating/updating Deployment so unencrypted :7000 is never exposed
	// before its policy exists and Foreign children block initial creation.
	if !r.runtime.DisableManagedNetworkPolicy {
		np, err := BuildNetworkPolicy(worker, scheme)
		if err != nil {
			return fleetFail(ReasonInvalidResources, err.Error()), nil, nil
		}
		_, failed, err := applyFresh(ctx, r.direct, scheme, worker, np)
		if err != nil {
			return nil, nil, err
		}
		if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, nil
		}
	} else {
		npProbe := &netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: NetworkPolicyName(worker)}}
		if err := deleteManaged(ctx, r.direct, scheme, worker, npProbe); err != nil {
			return nil, nil, err
		}
	}
	svc, err := BuildService(worker, scheme)
	if err != nil {
		return nil, nil, err
	}
	if _, failed, err := applyFresh(ctx, r.direct, scheme, worker, svc); err != nil {
		return nil, nil, err
	} else if failed != nil {
		conditions = replaceCondition(conditions, *failed)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
		return conditions, nil, nil
	}
	if effectiveReplicas(worker) >= 2 {
		pdb, err := BuildPodDisruptionBudget(worker, scheme)
		if err != nil {
			return nil, nil, err
		}
		if _, failed, err := applyFresh(ctx, r.direct, scheme, worker, pdb); err != nil {
			return nil, nil, err
		} else if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, nil
		}
	} else {
		pdbProbe := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: worker.GetName()}}
		if err := deleteManaged(ctx, r.direct, scheme, worker, pdbProbe); err != nil {
			return nil, nil, err
		}
	}
	dep, err := BuildDeployment(worker, store, prefix, sources, r.runtime, res, digest, scheme)
	if err != nil {
		return nil, nil, err
	}
	appliedDepObj, failed, err := applyFresh(ctx, r.direct, scheme, worker, dep)
	if err != nil {
		return nil, nil, err
	}
	if failed != nil {
		conditions = replaceCondition(conditions, *failed)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
		return conditions, nil, nil
	}
	if deleteSource {
		srcProbe := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: SourceConfigMapName(worker)}}
		if err := deleteManaged(ctx, r.direct, scheme, worker, srcProbe); err != nil {
			return nil, nil, err
		}
	}
	if deleteEnv {
		envProbe := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: EnvOverlayConfigMapName(worker)}}
		if err := deleteManaged(ctx, r.direct, scheme, worker, envProbe); err != nil {
			return nil, nil, err
		}
	}
	liveDep := appliedDepObj.(*appsv1.Deployment)
	desired := effectiveReplicas(worker)
	var pf podFailure
	stageSucceeded := false
	// Run inspectPods even when isRolloutStalled is true so persistent stager
	// exits 10/11/12 stay surfaced in InputsReady/Ready and exits 20/21 stay
	// surfaced in FleetAvailable/Ready past 600s.
	if desired > 0 && liveDep.Status.ObservedGeneration >= liveDep.Generation {
		pf, stageSucceeded, err = inspectPods(ctx, r.client, worker, liveDep)
		if err != nil {
			return nil, nil, err
		}
	}
	var inputsCond *v1alpha1.Condition
	setInputsTrue := false
	inputsTrueMsg := ""
	removeInputs := false
	switch {
	case pf.inputsReason != "":
		c := NewCondition(CondInputsReady, False, pf.inputsReason, pf.inputsMsg)
		inputsCond = &c
		conditions = replaceCondition(conditions, c)
	case desired == 0:
		setInputsTrue = true
		inputsTrueMsg = "all referenced objects exist"
	case pf.fleetReason != "":
		// Exits 20/21, unmapped StagingFailed (e.g. exit 2), and
		// ImagePullBackOff never set InputsReady=True (and clear any stale
		// InputsReady=False).
		removeInputs = true
	case stageSucceeded:
		setInputsTrue = true
		inputsTrueMsg = "all referenced objects exist and bundle staging succeeded"
	}
	if setInputsTrue {
		c := NewCondition(CondInputsReady, True, "", inputsTrueMsg)
		inputsCond = &c
		conditions = replaceCondition(conditions, c)
	}
	fleetCond, explicitPhase := evaluateFleet(worker, liveDep, pf)
	conditions = replaceCondition(conditions, fleetCond)
	conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, inputsCond, &fleetCond))

	selector := metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: podLabels(worker)})
	serviceName := worker.GetName()
	replicas := liveDep.Status.Replicas
	readyReplicas := liveDep.Status.ReadyReplicas
	updatedReplicas := liveDep.Status.UpdatedReplicas
	workerdImage := r.runtime.WorkerdImage
	now := r.currentTime()
	applyStatus := func(status StatusNext) {
		if removeInputs {
			RemoveCondition(status.Conditions, CondInputsReady)
		}
		bound := status.Object.(*v1alpha1.Worker)
		bound.Status.Replicas = ptr.To(replicas)
		bound.Status.DesiredReplicas = ptr.To(desired)
		bound.Status.ReadyReplicas = ptr.To(readyReplicas)
		bound.Status.UpdatedReplicas = ptr.To(updatedReplicas)
		bound.Status.Selector = ptr.To(selector)
		bound.Status.ServiceName = ptr.To(serviceName)
		if digest != "" {
			prev := bound.Status.ReconciledRevision
			updatedAt := FormatTime(now)
			if prev != nil &&
				prev.SourceDigest != nil && *prev.SourceDigest == digest &&
				prev.WorkerdImage != nil && *prev.WorkerdImage == workerdImage &&
				prev.UpdatedAt != nil && *prev.UpdatedAt != "" {
				updatedAt = *prev.UpdatedAt
			}
			bound.Status.ReconciledRevision = &v1alpha1.ReconciledRevision{
				SourceDigest: ptr.To(digest),
				WorkerdImage: ptr.To(workerdImage),
				UpdatedAt:    ptr.To(updatedAt),
			}
		}
		if explicitPhase != "" {
			*status.Phase = explicitPhase
		}
	}
	return conditions, applyStatus, nil
}

// applyConfigMap applies a managed ConfigMap (<name>-source or <name>-env)
// via fresh-object SSA, stripping colliding binaryData or foreign keys.
func (r *WorkerReconciler) applyConfigMap(ctx context.Context, worker *v1alpha1.Worker, cm *corev1.ConfigMap) (*v1alpha1.Condition, error) {
	applied, failed, err := applyFresh(ctx, r.direct, r.client.Scheme(), worker, cm)
	if err != nil {
		if apierrors.IsInvalid(err) && strings.Contains(err.Error(), "binaryData") {
			if rerr := r.removePaths(ctx, cm, []string{"/binaryData"}); rerr != nil {
				return nil, rerr
			}
			return nil, ErrConflict
		}
		return nil, err
	}
	if failed != nil {
		return failed, nil
	}
	if paths := foreignSourcePaths(applied.(*corev1.ConfigMap), cm.Data); len(paths) > 0 {
		if err := r.removePaths(ctx, cm, paths); err != nil {
			return nil, err
		}
		return nil, ErrConflict
	}
	return nil, nil
}

// foreignSourcePaths returns JSON patch paths for keys on a managed
// <name>-source or <name>-env ConfigMap that are not part of desired data (or in binaryData).
func foreignSourcePaths(cm *corev1.ConfigMap, desired map[string]string) []string {
	var paths []string
	for name := range cm.Data {
		if _, ok := desired[name]; !ok {
			paths = append(paths, referencePath("/data/", name))
		}
	}
	for name := range cm.BinaryData {
		paths = append(paths, referencePath("/binaryData/", name))
	}
	return paths
}

// projectionDelay is how long a Worker is looked at again when nothing
// but the requeue brings it back: the interval of the probe, or
// ConflictWait when the requeue is off.
func (r *WorkerReconciler) projectionDelay() time.Duration {
	if r.projection.Interval > 0 {
		return r.projection.Interval
	}
	return ConflictWait
}

// unbound writes the status of a Worker that has no store to run on,
// after the projections of a pinned Worker are removed: the credentials
// of a store stay in no namespace the store no longer admits, and in
// none for a store that is terminating or gone.
func (r *WorkerReconciler) unbound(ctx context.Context, worker *v1alpha1.Worker, pin string, conditions []v1alpha1.Condition) (reconcile.Result, error) {
	if pin != "" {
		if err := r.remove(ctx, worker, &corev1.Secret{}); err != nil {
			return reconcile.Result{}, err
		}
		if err := r.remove(ctx, worker, &corev1.ConfigMap{}); err != nil {
			return reconcile.Result{}, err
		}
	}
	return r.write(ctx, worker, conditions, "", "", 0)
}

// project writes the projections a bound Worker holds and removes the
// ones its store no longer needs. It returns the Ready condition of a
// Worker whose projection the API server refuses for good, ErrConflict
// when the Worker is to be looked at again at once, and an error for
// any other refusal.
func (r *WorkerReconciler) project(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore) (projectedSources, *v1alpha1.Condition, error) {
	if storeRefusedCredentials(store) {
		// The store refused the source it names: a Worker must not run
		// with credentials its store refuses. Nothing is written and
		// nothing is removed, until the store accepts its source again.
		return projectedSources{}, nil, nil
	}
	if store.Spec.CredentialsSecretRef == nil {
		if err := r.remove(ctx, worker, &corev1.Secret{}); err != nil {
			return projectedSources{}, nil, err
		}
	}
	if store.Spec.CABundleConfigMapRef == nil {
		if err := r.remove(ctx, worker, &corev1.ConfigMap{}); err != nil {
			return projectedSources{}, nil, err
		}
	}
	var credentials Credentials
	secret := sourceVersion{}
	var err error
	if store.Spec.CredentialsSecretRef != nil {
		credentials, secret, err = readCredentials(ctx, r.direct, r.projection.CredentialsNamespace, store)
	}
	var pem []byte
	var bundle sourceVersion
	if err == nil && store.Spec.CABundleConfigMapRef != nil {
		_, pem, bundle, err = readCABundle(ctx, r.direct, r.projection.CredentialsNamespace, store)
	}
	if err != nil {
		// A source that cannot be used is left to the conditions of the
		// store: nothing is written and nothing is removed. Any other
		// refusal is returned.
		if isInvalid(err) {
			return projectedSources{}, nil, nil
		}
		return projectedSources{}, nil, err
	}
	sources := projectedSources{secret: secret, bundle: bundle, valid: true}
	if store.Spec.CredentialsSecretRef != nil {
		if cond, err := r.applySecretProjection(ctx, worker, store, credentials, secret, bundle); err != nil || cond != nil {
			return projectedSources{}, cond, err
		}
	}
	if store.Spec.CABundleConfigMapRef != nil {
		if cond, err := r.applyConfigMapProjection(ctx, worker, store, pem, secret, bundle); err != nil || cond != nil {
			return projectedSources{}, cond, err
		}
	}
	return sources, nil, nil
}

// applySecretProjection applies <name>-store-creds via SSA and strips foreign
// keys. Callers in deletion Step E must classifyLive before calling it so
// foreign objects are never force-taken; normal r.project intentionally omits
// a pre-apply direct.Get (internal/manager/projection_test.go).
func (r *WorkerReconciler) applySecretProjection(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, credentials Credentials, secret, bundle sourceVersion) (*v1alpha1.Condition, error) {
	desired, _, err := ProjectedSecret(worker, store, credentials, secret, bundle, r.client.Scheme())
	if err != nil {
		return nil, err
	}
	applied, err := r.apply(ctx, desired)
	if err != nil {
		return r.refused(err, desired)
	}
	if paths := foreignPaths(applied.(*corev1.Secret), ProjectionKey); len(paths) > 0 {
		if err := r.removePaths(ctx, desired, paths); err != nil {
			return nil, err
		}
		return nil, ErrConflict
	}
	return nil, nil
}

// applyConfigMapProjection applies <name>-store-ca via SSA, heals colliding
// binaryData["ca.crt"], and strips foreign keys.
func (r *WorkerReconciler) applyConfigMapProjection(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, pem []byte, secret, bundle sourceVersion) (*v1alpha1.Condition, error) {
	desired, _, err := ProjectedConfigMap(worker, store, pem, secret, bundle, r.client.Scheme())
	if err != nil {
		return nil, err
	}
	applied, err := r.apply(ctx, desired)
	if err != nil {
		// Check ownership/immutability refusals BEFORE attempting
		// /binaryData removal so a foreign ConfigMap's binaryData is never wiped.
		if cond, rerr := r.refused(err, desired); cond != nil {
			return cond, rerr
		}
		if apierrors.IsInvalid(err) && strings.Contains(err.Error(), "binaryData") {
			if rerr := r.removePaths(ctx, desired, []string{"/binaryData"}); rerr != nil {
				return nil, rerr
			}
			return nil, ErrConflict
		}
		return nil, err
	}
	if paths := foreignPaths(applied.(*corev1.ConfigMap), CAKey); len(paths) > 0 {
		if err := r.removePaths(ctx, desired, paths); err != nil {
			return nil, err
		}
		return nil, ErrConflict
	}
	return nil, nil
}

// storeRefusedCredentials reports whether the store refused the source
// it names: its BucketReachable is CredentialsInvalid, be the source
// unusable or refused by the bucket.
func storeRefusedCredentials(store *v1alpha1.ClusterStore) bool {
	held := FindCondition(store.Status.Conditions, CondBucketReachable)
	return held != nil && held.Reason == ReasonCredentialsInvalid
}

// apply writes a projection with a server-side apply from desired, a
// fresh object: nothing the API server holds was read into it, and the
// answer of the API server replaces it. The manager of the fields is
// kworkerd, and it takes the fields another manager set under the
// reserved name.
func (r *WorkerReconciler) apply(ctx context.Context, desired ctrlclient.Object) (ctrlclient.Object, error) {
	applied := desired.DeepCopyObject().(ctrlclient.Object)
	applied.SetManagedFields(nil)
	body, err := json.Marshal(applied)
	if err != nil {
		return nil, fmt.Errorf("encoding %s %s: %w", desired.GetNamespace(), desired.GetName(), err)
	}
	err = r.direct.Patch(ctx, applied, ctrlclient.RawPatch(apitypes.ApplyPatchType, body), ctrlclient.FieldOwner(FieldManager), ctrlclient.ForceOwnership)
	if err != nil {
		return nil, fmt.Errorf("applying %s %s: %w", desired.GetNamespace(), desired.GetName(), err)
	}
	r.memory.Lock()
	delete(r.known, projectionKey(desired))
	r.memory.Unlock()
	return applied, nil
}

// refused maps the answer of the API server that refuses the projection
// of desired for good to the Ready condition that reports it: an object
// of another type or one that is immutable, and an object whose
// controller owner is another. The message is fixed: it names the object
// and the cause, and no text of the API server, which is not the same
// from one answer to the next and would write the status on every
// reconcile. Any other answer is an error.
func (r *WorkerReconciler) refused(err error, desired ctrlclient.Object) (*v1alpha1.Condition, error) {
	reason, cause := "", ""
	switch {
	case IsImmutableFieldError(err):
		reason, cause = ReasonImmutableField, "is immutable or of another type"
	case apierrors.IsInvalid(err) && strings.Contains(err.Error(), "ownerReferences"):
		reason, cause = ReasonForeignObject, "is owned by another controller"
	default:
		return nil, err
	}
	return conditionPointer(NewCondition(CondReady, False, reason, fmt.Sprintf(
		"the %s %s/%s, under the name of a projection, %s and cannot be replaced: remove or rename it",
		kindOf(desired), desired.GetNamespace(), desired.GetName(), cause))), nil
}

// removePaths removes paths of the projection of a Worker with one JSON
// patch. The paths are those of keys another manager holds under the
// reserved name.
func (r *WorkerReconciler) removePaths(ctx context.Context, projection ctrlclient.Object, paths []string) error {
	operations := make([]string, 0, len(paths))
	for _, path := range paths {
		operations = append(operations, fmt.Sprintf(`{"op":"remove","path":"%s"}`, path))
	}
	patch := ctrlclient.RawPatch(apitypes.JSONPatchType, []byte("["+strings.Join(operations, ",")+"]"))
	if err := r.direct.Patch(ctx, projection.DeepCopyObject().(ctrlclient.Object), patch); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("removing the keys of another manager from the %s %s: %w",
			kindOf(projection), projection.GetName(), err)
	}
	return nil
}

// foreignPaths returns the JSON patch paths of the entries of a
// projection that belong to another manager: under data, every key but
// key, and under the binaryData of a ConfigMap every key.
func foreignPaths(object ctrlclient.Object, key string) []string {
	data := map[string]struct{}{}
	binary := map[string][]byte{}
	switch typed := object.(type) {
	case *corev1.Secret:
		for name := range typed.Data {
			data[name] = struct{}{}
		}
	case *corev1.ConfigMap:
		for name := range typed.Data {
			data[name] = struct{}{}
		}
		binary = typed.BinaryData
	}
	paths := make([]string, 0, len(data)+len(binary))
	for name := range data {
		if name != key {
			paths = append(paths, referencePath("/data/", name))
		}
	}
	for name := range binary {
		paths = append(paths, referencePath("/binaryData/", name))
	}
	return paths
}

// referencePath is the JSON patch path of an entry under prefix. RFC
// 6901: a ~ and a / in a reference are written ~0 and ~1.
func referencePath(prefix, name string) string {
	return prefix + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

// remove deletes a projection of a Worker by name. A name found absent,
// or whose object was deleted, is remembered for the UID of the Worker
// and not deleted again until a projection is written under the name or
// another Worker holds it.
func (r *WorkerReconciler) remove(ctx context.Context, worker *v1alpha1.Worker, prototype ctrlclient.Object) error {
	object, err := freshObject(prototype, r.client.Scheme())
	if err != nil {
		return err
	}
	object.SetNamespace(worker.GetNamespace())
	if _, ok := object.(*corev1.Secret); ok {
		object.SetName(StoreCredsName(worker))
	} else {
		object.SetName(StoreCAName(worker))
	}
	key := projectionKey(object)
	r.memory.Lock()
	uid, found := r.known[key]
	r.memory.Unlock()
	if found && uid == worker.GetUID() {
		return nil
	}
	absent, err := deleteManagedResult(ctx, r.direct, r.client.Scheme(), worker, object)
	if err != nil {
		return err
	}
	if absent {
		r.memory.Lock()
		r.known[key] = worker.GetUID()
		r.memory.Unlock()
	}
	return nil
}

// forget drops what was remembered for a Worker that is gone or going:
// its projections are not written again.
func (r *WorkerReconciler) forget(worker *v1alpha1.Worker) {
	uid := worker.GetUID()
	r.memory.Lock()
	defer r.memory.Unlock()
	for _, name := range []string{StoreCredsName(worker), StoreCAName(worker)} {
		for _, kind := range []string{"Secret", "ConfigMap"} {
			key := kind + "/" + worker.GetNamespace() + "/" + name
			if held, found := r.known[key]; found && held == uid {
				delete(r.known, key)
			}
		}
	}
}

// projectionKey is the name of a projection in the memory of the
// controller.
func projectionKey(object ctrlclient.Object) string {
	return kindOf(object) + "/" + object.GetNamespace() + "/" + object.GetName()
}

// kindOf names the kind of a projection in a message.
func kindOf(object ctrlclient.Object) string {
	if _, ok := object.(*corev1.Secret); ok {
		return "Secret"
	}
	return "ConfigMap"
}

// claim claims the store for the Worker. It returns the store the API
// server holds after the claim, or nil without an error when the store
// cannot be claimed and the status that says so was written.
func (r *WorkerReconciler) claim(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, storeName string) (*v1alpha1.ClusterStore, error) {
	claimed, reason, err := ClaimInUse(ctx, r.direct, store)
	if err != nil {
		return nil, err
	}
	if reason != "" {
		// A bound Worker whose store is terminating or gone keeps no
		// projection of its credentials.
		if pinned(worker) != "" {
			if err := r.remove(ctx, worker, &corev1.Secret{}); err != nil {
				return nil, err
			}
			if err := r.remove(ctx, worker, &corev1.ConfigMap{}); err != nil {
				return nil, err
			}
		}
		return nil, r.writeStatus(ctx, worker, unavailable(reason, storeName), "", "")
	}
	return claimed, nil
}

// write writes the status of the Worker and says, with requeue, when it
// is to be looked at again; zero is never.
func (r *WorkerReconciler) write(ctx context.Context, worker *v1alpha1.Worker, conditions []v1alpha1.Condition, storeName, prefix string, requeue time.Duration) (reconcile.Result, error) {
	return r.writeWith(ctx, worker, conditions, storeName, prefix, requeue, nil)
}

func (r *WorkerReconciler) writeWith(ctx context.Context, worker *v1alpha1.Worker, conditions []v1alpha1.Condition, storeName, prefix string, requeue time.Duration, applyStatus func(StatusNext)) (reconcile.Result, error) {
	if err := r.writeStatus(ctx, worker, conditions, storeName, prefix, applyStatus); err != nil {
		return reconcile.Result{}, err
	}
	return RequeueAfter(requeue), nil
}

// writeStatus writes the status of the Worker: the conditions, the pin
// when storeName is not empty and the Worker has none, the prefix, and
// optional fleet status fields. The generation is complete: the outcome
// for it is known, and only an event on another object changes it.
func (r *WorkerReconciler) writeStatus(ctx context.Context, worker *v1alpha1.Worker, conditions []v1alpha1.Condition, storeName, prefix string, applyStatus ...func(StatusNext)) error {
	_, err := WriteStatus(ctx, r.client, worker, true, func(status StatusNext) {
		bound := status.Object.(*v1alpha1.Worker)
		if pinned(worker) == "" && storeName != "" {
			bound.Status.StoreName = &storeName
		}
		if storeName != "" && (worker.Status.BucketPrefix == nil || *worker.Status.BucketPrefix != prefix) {
			bound.Status.BucketPrefix = &prefix
		}
		for _, condition := range conditions {
			SetCondition(status.Conditions, condition, worker.GetGeneration(), r.currentTime())
		}
		for _, fn := range applyStatus {
			if fn != nil {
				fn(status)
			}
		}
	})
	if err != nil {
		return fmt.Errorf("writing the status of Worker %s: %w", worker.GetName(), err)
	}
	return nil
}

// unavailable returns the conditions of a Worker whose store cannot be
// claimed, by the reason the claim reported.
func unavailable(reason, storeName string) []v1alpha1.Condition {
	if reason == ReasonStoreTerminating {
		return storeTerminating(storeName)
	}
	return storeMissing(storeName)
}

// replaceCondition puts condition in place of the condition of its
// type, or appends it.
func replaceCondition(conditions []v1alpha1.Condition, condition v1alpha1.Condition) []v1alpha1.Condition {
	for i := range conditions {
		if conditions[i].Type == condition.Type {
			conditions[i] = condition
			return conditions
		}
	}
	return append(conditions, condition)
}
