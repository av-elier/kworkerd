package controller

import (
	"context"
	"crypto/sha256"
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
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
)

// PinStoreUIDAnnotation lets an operator pin a legacy Worker (bound before
// v0.4.0, so holding no status.storeUID) to the verified metadata.uid of
// its ClusterStore. The controller never backfills status.storeUID on its
// own: only this annotation, naming the live UID exactly, pins it (#15).
const PinStoreUIDAnnotation = "kworkerd.io/pin-store-uid"

// ProjectionOptions are what the Worker controller needs to project
// the credentials of a store into the namespace of a Worker.
type ProjectionOptions struct {
	// CredentialsNamespace is the one namespace where the sources of a
	// store may live.
	CredentialsNamespace string
	// Interval is the fallback requeue delay for unwatched states such as
	// foreign/refused projections, missing/invalid --registry-ca-configmap,
	// RuntimeClassNotFound, ReferenceNotFound (ServiceAccount), or child
	// apply refusals. Referenced Secrets/ConfigMaps and owned child objects
	// are watched via the leader-only PartialObjectMetadata RefCache, so
	// healthy Workers return RequeueAfter == 0.
	// Zero turns the fallback requeue off; a refusal is then looked at again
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
	// recorder emits the Events of the controller; nil emits nothing, so a
	// reconciler built without a manager never panics.
	recorder events.EventRecorder
	// rolloutGate bounds concurrent fleet rollouts and circuit-breaks
	// (channel, workerdImage) promotions (roadmap 13.2).
	rolloutGate *RolloutCoordinator
	// discovery probes Gateway API availability directly (15s TTL cache,
	// bypassing RESTMapper negative caching).
	discovery routeDiscoveryState
	// routeCache is the leader-only sanitizing HTTPRoute cache, populated
	// only when gateway.networking.k8s.io/v1 httproutes existed at startup.
	routeCache SourceCache
	now        func() time.Time
	// memory guards known and memo.
	memory sync.Mutex
	// known tells, per name of a projection, the UID of the Worker for
	// which the controller found the name absent, or deleted what it
	// held, since it started: such a name is not deleted again on every
	// reconcile, only for a Worker created again under the name, or
	// once a projection was written under it. The entries of a Worker
	// go when the Worker does.
	known map[string]apitypes.UID
	// memo caches (ownerUID, objUID, resourceVersion, sha256(desiredPayload))
	// per managed child and projection so steady-state reconciles skip no-op
	// PATCH requests while retaining zero Secret values in memory.
	memo map[memoKey]memoEntry
}

type memoKey struct {
	workerNS   string
	workerName string
	kind       string
	objName    string
}

type memoEntry struct {
	ownerUID apitypes.UID
	objUID   apitypes.UID
	rv       string
	specHash [sha256.Size]byte
}

// NewWorkerReconciler returns the reconciler of Worker, which projects
// the credentials of the store into the namespace of the Worker with
// projection and builds the Deployment with runtimeOpts.
func NewWorkerReconciler(client, direct ctrlclient.Client, holder *hmackey.Holder, projection ProjectionOptions, runtimeOpts RuntimeOptions) *WorkerReconciler {
	return &WorkerReconciler{
		client: client, direct: direct, holder: holder, projection: projection, runtime: runtimeOpts,
		known: map[string]apitypes.UID{},
		memo:  map[memoKey]memoEntry{},
	}
}

// SetRolloutCoordinator attaches the leader-only fleet rollout gate to the
// reconciler. Call before the controller starts reconciling.
func (r *WorkerReconciler) SetRolloutCoordinator(gate *RolloutCoordinator) {
	r.rolloutGate = gate
}

// SetDiscoveryClient attaches the shared discovery client used to probe
// Gateway API availability directly (bypassing RESTMapper negative caching).
func (r *WorkerReconciler) SetDiscoveryClient(dc discovery.DiscoveryInterface) {
	r.discovery.setClient(dc)
}

// SetRouteCache attaches the leader-only sanitizing HTTPRoute cache created
// when Gateway API CRDs are present at startup.
func (r *WorkerReconciler) SetRouteCache(c SourceCache) {
	r.routeCache = c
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
		lc := evaluateLifecycle(worker, r.currentTime())
		switch {
		case lc.invalidMsg != "":
			result, err = r.invalidLifecycle(ctx, worker, lc)
		case lc.expired:
			result, err = r.expireWorker(ctx, worker, lc)
		default:
			result, err = r.bindWithLifecycle(ctx, worker, lc)
		}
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
	err := r.writeStatusAndEmit(ctx, worker, false, func(status StatusNext) {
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

// bindWithLifecycle wraps bind so every non-error exit (including claim()
// direct returns, degraded, unbound, refused projection, and rollout holds)
// merges lifecycleRequeue unless deletion started mid-reconcile.
func (r *WorkerReconciler) bindWithLifecycle(ctx context.Context, worker *v1alpha1.Worker, lc lifecycleEval) (reconcile.Result, error) {
	res, err := r.bind(ctx, worker)
	if err != nil || !lc.active || lc.requeue <= 0 || worker.GetDeletionTimestamp() != nil {
		return res, err
	}
	res.RequeueAfter = minNonZeroDuration(res.RequeueAfter, lc.requeue)
	return res, nil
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
			if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
				return reconcile.Result{}, err
			}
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
			if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
				return reconcile.Result{}, err
			}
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
		if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
			return reconcile.Result{}, err
		}
		return r.write(ctx, worker, bucketMismatch(storeName, store.Spec.Bucket, *worker.Status.BucketPrefix), "", "", 0)
	}

	// 5b. The pinned store must be the store the pin names, by UID as
	// well as by name (#15): a store deleted and created again under the
	// same name holds a new UID and is a different store, so the Worker
	// fails closed instead of silently rebinding to its bucket. storeUID
	// is the UID the status writes of this reconcile persist: the live UID
	// on a first bind or a verified legacy pin, and empty for a legacy
	// Worker without one, whose status.storeUID stays unset.
	storeUID := ""
	legacyUnpinned := false
	if pin != "" {
		pinnedUID := ""
		if worker.Status.StoreUID != nil {
			pinnedUID = *worker.Status.StoreUID
		}
		if pinnedUID != "" {
			// Case A: the pin holds a UID. It must be the UID of the
			// live store; a mismatch is never re-pinned and never
			// claimed.
			if string(store.GetUID()) != pinnedUID {
				if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
					return reconcile.Result{}, err
				}
				return r.write(ctx, worker, storeUIDMismatch(storeName, pinnedUID, string(store.GetUID())), "", "", 0)
			}
			storeUID = pinnedUID
		} else {
			// Case B: a Worker bound before v0.4.0 holds no
			// status.storeUID. It is never backfilled automatically:
			// only the verified kworkerd.io/pin-store-uid annotation
			// pins it.
			annotation := strings.TrimSpace(worker.GetAnnotations()[PinStoreUIDAnnotation])
			switch {
			case annotation == "":
				// No verified UID: the Worker keeps serving and
				// projecting on the store it is pinned to by name,
				// but never claims it (the finalizer is a write to
				// the store, and the store is not verified) and
				// never writes a UID it did not verify. The warning
				// is emitted once per generation.
				legacyUnpinned = true
				noteStoreUIDUnpinned(r.recorder, worker)
			case annotation != string(store.GetUID()):
				if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
					return reconcile.Result{}, err
				}
				return r.write(ctx, worker, failure(ReasonStoreMismatch,
					fmt.Sprintf("ClusterStore %s has the UID %s, which does not match the %s annotation %s; verify the UID or remove the annotation", storeName, store.GetUID(), PinStoreUIDAnnotation, pinAnnForMessage(annotation))), "", "", 0)
			default:
				// The annotation names the live UID exactly: persist
				// it as the pin before any further write to the
				// store, and proceed normally, the claim included.
				// The generation stays incomplete (false): the claim,
				// the projections, and the fleet reconciliation of the
				// steps below are still pending.
				if err := r.writeStatusWithCompleted(ctx, worker, WorkerConditions(store), storeName, prefix, annotation, false); err != nil {
					return reconcile.Result{}, err
				}
				storeUID = annotation
			}
		}
	} else {
		// A first bind persists the UID of the store it claims,
		// atomically with the name and the prefix (#15).
		storeUID = string(store.GetUID())
	}

	// 6. A bound Worker claims again only when the pinned store does not
	// hold the finalizer, so that a store created again is protected. A
	// legacy Worker without a verified UID pin never claims.
	if pin != "" && !legacyUnpinned && !HasFinalizer(store, InUseFinalizer) {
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

	// 7. Re-check deletion before persisting the first-bind pin, projecting
	// credentials, or writing any child object.
	if deleting, err := r.deletionStarted(ctx, worker); err != nil {
		return reconcile.Result{}, err
	} else if deleting {
		return r.reconcileDeletion(ctx, worker)
	}
	conditions := WorkerConditions(store)
	storeReady := FindCondition(conditions, CondStoreReady)
	// Persist status.storeName, status.storeUID, and status.bucketPrefix
	// before creating any projection or child object (#20, #15). Unevaluated
	// Workload Identity stores skip this intermediate write so pending binds
	// emit a single status write.
	if pin == "" && (store.Spec.CredentialsSecretRef != nil || store.Spec.CABundleConfigMapRef != nil || (storeReady != nil && storeReady.Status == True)) {
		if err := r.writeStatusWithCompleted(ctx, worker, conditions, storeName, prefix, storeUID, false); err != nil {
			return reconcile.Result{}, err
		}
		pin = storeName
		freshStore := &v1alpha1.ClusterStore{}
		if err := r.direct.Get(ctx, apitypes.NamespacedName{Name: storeName}, freshStore); err != nil {
			if apierrors.IsNotFound(err) {
				return r.unbound(ctx, worker, pin, storeMissing(storeName))
			}
			return reconcile.Result{}, fmt.Errorf("re-reading ClusterStore %s after pin: %w", storeName, err)
		}
		if freshStore.GetDeletionTimestamp() != nil {
			return r.unbound(ctx, worker, pin, storeTerminating(storeName))
		}
		if string(freshStore.GetUID()) != string(store.GetUID()) {
			// The store was deleted and created again under the same
			// name between the claim and the pin: the pin records the
			// UID of the store that was claimed, and the Worker fails
			// closed on the recreated store (#15).
			return r.unbound(ctx, worker, pin, storeUIDMismatch(storeName, string(store.GetUID()), string(freshStore.GetUID())))
		}
		store = freshStore
		conditions = WorkerConditions(store)
		storeReady = FindCondition(conditions, CondStoreReady)
	}
	sources, refused, err := r.project(ctx, worker, store)
	if err != nil {
		return reconcile.Result{}, err
	}
	requeue := time.Duration(0)
	var applyStatus func(StatusNext)
	if refused != nil {
		// The API server refuses the projection for good: the reason is
		// reported in place of the Ready of the store, and the Worker is
		// looked at again after the delay of the projections (foreign
		// objects do not fire Owns()). ClusterKeyReady, FleetAvailable,
		// and the Deployment are left untouched.
		conditions = replaceCondition(conditions, *refused)
		requeue = r.projectionDelay()
		if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
			return reconcile.Result{}, err
		}
	} else if storeReady != nil && storeReady.Status == True {
		if deleting, err := r.deletionStarted(ctx, worker); err != nil {
			return reconcile.Result{}, err
		} else if deleting {
			return r.reconcileDeletion(ctx, worker)
		}
		var routeRequeue time.Duration
		conditions, applyStatus, routeRequeue, err = r.reconcileFleet(ctx, worker, store, prefix, *storeReady, sources, conditions)
		if err != nil {
			return reconcile.Result{}, err
		}
		if applyStatus == nil {
			// Unwatched refusal/failure exit (foreign child, RuntimeClass,
			// missing ServiceAccount, invalid --registry-ca-configmap, or
			// !sources.valid): retain projectionDelay() requeue fallback.
			requeue = r.projectionDelay()
			if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
				return reconcile.Result{}, err
			}
		} else {
			requeue = minNonZeroDuration(requeue, routeRequeue)
		}
	} else {
		if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
			return reconcile.Result{}, err
		}
	}
	return r.writeWith(ctx, worker, conditions, storeName, prefix, storeUID, requeue, applyStatus)
}

// SetRecorder installs the Event recorder of the controller. It is called
// by RegisterWorker with the recorder of the manager; a reconciler built
// directly (tests) keeps the nil recorder, which emits nothing.
func (r *WorkerReconciler) SetRecorder(recorder events.EventRecorder) { r.recorder = recorder }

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
// Deployment once StoreReady==True and projections succeeded. The rollout
// gate is evaluated after every read-only input check and before the first
// mutating child write, so a held rollout touches no child object at all.
func (r *WorkerReconciler) reconcileFleet(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, prefix string, storeReady v1alpha1.Condition, sources projectedSources, conditions []v1alpha1.Condition) (outConditions []v1alpha1.Condition, outApplyStatus func(StatusNext), outRequeue time.Duration, outErr error) {
	desired := effectiveReplicas(worker)
	workerKey := apitypes.NamespacedName{Namespace: worker.GetNamespace(), Name: worker.GetName()}
	// gateAdmitted records that Evaluate newly reserved the in-flight slot
	// of this Worker; slotLiveDep is the newest Deployment state seen (the
	// applied object once the Deployment SSA succeeded). When a later step
	// fails before the rollout settles, the deferred rollback releases the
	// newly reserved slot so a failed apply never leaks it.
	var gateAdmitted bool
	var slotLiveDep *appsv1.Deployment
	defer func() {
		if gateAdmitted && r.rolloutGate != nil && (outErr != nil || outApplyStatus == nil) {
			r.rolloutGate.ReleaseSlotIfIdle(workerKey, slotLiveDep, desired)
		}
	}()
	scheme := r.client.Scheme()
	depProbe := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: worker.GetName()}}
	depState, depForeignErr, err := Classify(ctx, r.direct, scheme, worker, depProbe)
	if err != nil {
		return nil, nil, 0, err
	}
	deploymentExists := depState == Managed

	clusterKey, err := r.ensureClusterKey(ctx, worker, deploymentExists)
	if err != nil {
		return nil, nil, 0, err
	}
	conditions = replaceCondition(conditions, clusterKey)
	if clusterKey.Status != True {
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, nil))
		return conditions, nil, 0, nil
	}
	if !sources.valid {
		wait := NewCondition(CondReady, Unknown, ReasonReconciling, "waiting for ClusterStore credential sources to become valid")
		conditions = replaceCondition(conditions, wait)
		return conditions, nil, 0, nil
	}
	fleetFail := func(reason, msg string) []v1alpha1.Condition {
		fa := NewCondition(CondFleetAvailable, False, reason, msg)
		conditions = replaceCondition(conditions, fa)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, &fa))
		return conditions
	}
	if depState == Foreign {
		return fleetFail(ReasonForeignObject, depForeignErr.Error()), nil, 0, nil
	}
	if worker.Spec.Runtime != nil && worker.Spec.Runtime.RuntimeClassName != nil {
		rcName := *worker.Spec.Runtime.RuntimeClassName
		if err := r.direct.Get(ctx, apitypes.NamespacedName{Name: rcName}, &nodev1.RuntimeClass{}); err != nil {
			if apierrors.IsNotFound(err) {
				return fleetFail(ReasonRuntimeClassNotFound, fmt.Sprintf("RuntimeClass %s does not exist", rcName)), nil, 0, nil
			}
			return nil, nil, 0, fmt.Errorf("reading RuntimeClass %s: %w", rcName, err)
		}
	}
	// The workerd image channel is resolved before any child write and
	// before the digest: an unknown channel fails closed, leaving any
	// existing Deployment untouched, and a suspended Worker still scales
	// down. The resolved image rides on a shallow copy of the runtime
	// options, because r.runtime is shared by concurrent reconciles.
	resolvedImage, channel, channelOK := resolveWorkerdImage(worker, r.runtime)
	if !channelOK {
		if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
			return nil, nil, 0, err
		}
		msg := fmt.Sprintf("spec.runtime.channel %q is not defined in --workerd-image-channels", channel)
		inputs := NewCondition(CondInputsReady, False, ReasonRuntimeChannelNotFound, msg)
		conditions = replaceCondition(conditions, inputs)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, &inputs, nil))
		// A non-nil applyStatus keeps RequeueAfter at 0: the Worker comes
		// back on a watch (a spec fix, or a manager restart whose flags
		// define the channel), never on a timer.
		return conditions, func(StatusNext) {}, 0, nil
	}
	workerOpts := r.runtime
	workerOpts.WorkerdImage = resolvedImage
	res, err := resolveResources(worker, r.runtime.SystemNamespace)
	if err != nil {
		return fleetFail(ReasonInvalidResources, err.Error()), nil, 0, nil
	}
	secretsStoreEnv, refVersions, absentCMs, absentSecs, refInputsCond, invalidErr, err := resolveWorkerRefs(ctx, r.direct, worker, r.runtime.SystemNamespace)
	if err != nil {
		return nil, nil, 0, err
	}
	if invalidErr != nil {
		return fleetFail(ReasonInvalidResources, invalidErr.Error()), nil, 0, nil
	}
	if refInputsCond != nil {
		// Leave Deployment, Service, NetworkPolicy, PDB, and FleetAvailable
		// untouched (including at replicas: 0, where PhaseFromReady moves
		// status.phase from Suspended to Degraded so the failure stays visible).
		conditions = replaceCondition(conditions, *refInputsCond)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, refInputsCond, nil))
		return conditions, nil, 0, nil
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
			return fleetFail(ReasonInvalidResources, err.Error()), nil, 0, nil
		}
	}
	// Split holder==nil (direct tests without HMAC key) from holder!=nil && !Ready
	// (startup/failover race): never strip kworkerd.io/reconciled-revision while
	// waiting for the key loader to populate Holder.
	var regCAPEM []byte
	var regCAVer sourceVersion
	needRegistryCA := worker.Spec.Source.OCI != nil && r.runtime.RegistryCAConfigMap != ""
	if needRegistryCA {
		caNS, caName, perr := ParseRegistryCAConfigMap(r.runtime.RegistryCAConfigMap)
		if perr != nil {
			return fleetFail(ReasonInvalidResources, fmt.Sprintf("invalid --registry-ca-configmap: %s", perr.Error())), nil, 0, nil
		}
		var invalidMsg string
		regCAPEM, regCAVer, invalidMsg, err = readRegistryCA(ctx, r.direct, caNS, caName, r.runtime.RegistryCAKey)
		if err != nil {
			return nil, nil, 0, err
		}
		if invalidMsg != "" {
			return fleetFail(ReasonInvalidResources, invalidMsg), nil, 0, nil
		}
		refVersions = append(refVersions, refDigestEntry{
			kind:            "registry-ca",
			name:            caNS + "/" + caName,
			uid:             string(regCAVer.uid),
			resourceVersion: regCAVer.version,
		})
	}
	var digest string
	if r.holder != nil {
		if !r.holder.Ready() {
			return nil, nil, 0, ErrConflict
		}
		digest, err = computeReconciledDigest(r.holder, worker, workerOpts, res.envOverlayJSON, refVersions)
		if err != nil {
			if errors.Is(err, hmackey.ErrNoKey) {
				return nil, nil, 0, ErrConflict
			}
			return nil, nil, 0, err
		}
	}
	// The rollout gate is evaluated here, after every read-only input check
	// and before the first mutating child write: a held rollout touches no
	// <name>-source, <name>-env, <name>-registry-ca, NetworkPolicy, Service,
	// PDB, or Deployment. Evaluate needs only the Worker, the live
	// Deployment (classified on the lightweight probe), and the resolved
	// target image — BuildDeployment is not needed to decide.
	if r.rolloutGate != nil && (r.rolloutGate.Enabled() || IsRolloutPaused(worker)) {
		if r.rolloutGate.NeedsRehydrate() {
			if err := r.rolloutGate.Rehydrate(ctx, r.client); err != nil {
				return nil, nil, 0, err
			}
		}
		liveState, liveObj, foreignErr, err := classifyLive(ctx, r.direct, scheme, worker, depProbe)
		if err != nil {
			return nil, nil, 0, err
		}
		if liveState == Foreign {
			r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: "Deployment", objName: depProbe.Name})
			failed := conditionPointer(NewCondition(CondFleetAvailable, False, ReasonForeignObject, foreignErr.Error()))
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, 0, nil
		}
		var liveDep *appsv1.Deployment
		if liveState == Managed && liveObj != nil {
			liveDep = liveObj.(*appsv1.Deployment)
		}
		slotLiveDep = liveDep
		decision := r.rolloutGate.Evaluate(worker, liveDep, workerOpts.WorkerdImage)
		gateAdmitted = decision.AdmittedNew
		if !decision.Allow {
			var pf podFailure
			stageSucceeded := false
			if desired > 0 && liveDep != nil && liveDep.Status.ObservedGeneration >= liveDep.Generation {
				pf, stageSucceeded, err = inspectPods(ctx, r.client, worker, liveDep)
				if err != nil {
					return nil, nil, 0, err
				}
			}
			var inputsCond *v1alpha1.Condition
			removeInputs := false
			switch {
			case pf.inputsReason != "":
				c := NewCondition(CondInputsReady, False, pf.inputsReason, pf.inputsMsg)
				inputsCond = &c
				conditions = replaceCondition(conditions, c)
			case pf.fleetReason == ReasonContainerOOMKilled || pf.fleetReason == ReasonWorkerdCrashLoop:
				if stageSucceeded {
					c := NewCondition(CondInputsReady, True, "", "all referenced objects exist and bundle staging succeeded")
					inputsCond = &c
					conditions = replaceCondition(conditions, c)
				} else {
					removeInputs = true
				}
			case pf.fleetReason != "":
				removeInputs = true
			case stageSucceeded:
				c := NewCondition(CondInputsReady, True, "", "all referenced objects exist and bundle staging succeeded")
				inputsCond = &c
				conditions = replaceCondition(conditions, c)
			}
			// Never mask a real live failure behind a hold reason: any
			// FleetAvailable=False of the live fleet (crash, OOM, stalled,
			// staging, digest, contract, or pull failure) is reported as is.
			liveFleet, _ := evaluateFleet(worker, liveDep, pf)
			r.rolloutGate.ReportLiveHealth(workerKey, workerdChannelOf(worker), workerdImageOfDeployment(liveDep), desired, liveFleet, isMidRollout(liveDep, desired), true)
			fleetCond := NewCondition(CondFleetAvailable, Unknown, decision.Reason, decision.Message)
			explicitPhase := PhaseRollingOut
			if liveFleet.Status == False {
				fleetCond = liveFleet
				explicitPhase = ""
			}
			if inputsCond != nil && inputsCond.Status == False {
				// A real input failure derives Degraded from Ready; the
				// hold must not paint the Worker RollingOut over it.
				explicitPhase = ""
			}
			conditions = replaceCondition(conditions, fleetCond)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, inputsCond, &fleetCond))
			selector := metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: podLabels(worker)})
			serviceName := worker.GetName()
			replicas := liveDep.Status.Replicas
			readyReplicas := liveDep.Status.ReadyReplicas
			updatedReplicas := liveDep.Status.UpdatedReplicas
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
				// Intentionally leave Status.ReconciledRevision at the live Deployment revision.
				if explicitPhase != "" {
					*status.Phase = explicitPhase
				}
			}
			return conditions, applyStatus, 0, nil
		}
	}
	deleteSource := false
	if worker.Spec.Source.Inline != nil {
		cm, err := BuildSourceConfigMap(worker, scheme)
		if err != nil {
			return nil, nil, 0, err
		}
		if failed, err := r.applyConfigMap(ctx, worker, cm); err != nil {
			return nil, nil, 0, err
		} else if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, 0, nil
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
			return nil, nil, 0, err
		}
		if failed, err := r.applyConfigMap(ctx, worker, envCM); err != nil {
			return nil, nil, 0, err
		} else if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, 0, nil
		}
	} else {
		// Defer Managed <name>-env deletion until after Deployment SSA succeeds
		// so existing pods mounting env-overlay never stall in ContainerCreating.
		deleteEnv = true
	}
	// Fail-closed ordering: classify and project <name>-registry-ca BEFORE
	// creating/updating NetworkPolicy, Service, PDB, or Deployment so a
	// foreign ConfigMap never gets mounted into stage and initial creates
	// never race FailedMount.
	if needRegistryCA {
		regSnap, err := classifyMeta(ctx, r.direct, worker, "ConfigMap", worker.GetNamespace(), RegistryCAName(worker))
		if err != nil {
			return nil, nil, 0, err
		}
		if regSnap.state != Missing && (regSnap.state != Managed || !regSnap.controlled) {
			r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: regSnap.kind, objName: regSnap.name})
			conditions = replaceCondition(conditions, *foreignProjectionCondition(regSnap))
			return conditions, nil, 0, nil
		}
		regCM, err := ProjectedRegistryCAConfigMap(worker, regCAPEM, regCAVer, scheme)
		if err != nil {
			return nil, nil, 0, err
		}
		if cond, err := r.applyProjection(ctx, worker, regSnap, regCM, regCM.Data); err != nil {
			return nil, nil, 0, err
		} else if cond != nil {
			conditions = replaceCondition(conditions, *cond)
			return conditions, nil, 0, nil
		}
	}
	// Fail-closed ordering: reconcile NetworkPolicy, Service, and PDB before
	// creating/updating Deployment so unencrypted :7000 is never exposed
	// before its policy exists and Foreign children block initial creation.
	if !r.runtime.DisableManagedNetworkPolicy {
		np, err := BuildNetworkPolicy(worker, scheme)
		if err != nil {
			return fleetFail(ReasonInvalidResources, err.Error()), nil, 0, nil
		}
		_, failed, err := r.applyFreshMemo(ctx, worker, np)
		if err != nil {
			return nil, nil, 0, err
		}
		if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, 0, nil
		}
	} else {
		npProbe := &netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: NetworkPolicyName(worker)}}
		r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: "NetworkPolicy", objName: npProbe.Name})
		if err := deleteManaged(ctx, r.direct, scheme, worker, npProbe); err != nil {
			return nil, nil, 0, err
		}
	}
	svc, err := BuildService(worker, scheme)
	if err != nil {
		return nil, nil, 0, err
	}
	if _, failed, err := r.applyFreshMemo(ctx, worker, svc); err != nil {
		return nil, nil, 0, err
	} else if failed != nil {
		conditions = replaceCondition(conditions, *failed)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
		return conditions, nil, 0, nil
	}
	if effectiveReplicas(worker) >= 2 {
		pdb, err := BuildPodDisruptionBudget(worker, scheme)
		if err != nil {
			return nil, nil, 0, err
		}
		if _, failed, err := r.applyFreshMemo(ctx, worker, pdb); err != nil {
			return nil, nil, 0, err
		} else if failed != nil {
			conditions = replaceCondition(conditions, *failed)
			conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
			return conditions, nil, 0, nil
		}
	} else {
		pdbProbe := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: worker.GetName()}}
		r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: "PodDisruptionBudget", objName: pdbProbe.Name})
		if err := deleteManaged(ctx, r.direct, scheme, worker, pdbProbe); err != nil {
			return nil, nil, 0, err
		}
	}
	dep, err := BuildDeployment(worker, store, prefix, sources, workerOpts, res, digest, scheme)
	if err != nil {
		return nil, nil, 0, err
	}
	appliedDepObj, failed, err := r.applyFreshMemo(ctx, worker, dep)
	if err != nil {
		return nil, nil, 0, err
	}
	if failed != nil {
		conditions = replaceCondition(conditions, *failed)
		conditions = replaceCondition(conditions, deriveReady(storeReady, clusterKey, nil, failed))
		return conditions, nil, 0, nil
	}
	// The Deployment SSA succeeded: the applied object is the newest live
	// state, and a genuine mid-rollout on it keeps its admitted slot.
	slotLiveDep = appliedDepObj.(*appsv1.Deployment)
	// Defer Managed <name>-registry-ca deletion until after Deployment SSA
	// succeeds so existing OCI pods never lose their CA mount mid-rollout.
	deleteRegistryCA := !needRegistryCA
	if deleteSource {
		srcProbe := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: SourceConfigMapName(worker)}}
		r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: "ConfigMap", objName: srcProbe.Name})
		if err := deleteManaged(ctx, r.direct, scheme, worker, srcProbe); err != nil {
			return nil, nil, 0, err
		}
	}
	if deleteEnv {
		envProbe := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: worker.GetNamespace(), Name: EnvOverlayConfigMapName(worker)}}
		r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: "ConfigMap", objName: envProbe.Name})
		if err := deleteManaged(ctx, r.direct, scheme, worker, envProbe); err != nil {
			return nil, nil, 0, err
		}
	}
	if deleteRegistryCA {
		if err := r.removeByName(ctx, worker, &corev1.ConfigMap{}, RegistryCAName(worker)); err != nil {
			return nil, nil, 0, err
		}
	}
	liveDep := appliedDepObj.(*appsv1.Deployment)
	var pf podFailure
	stageSucceeded := false
	// Run inspectPods even when isRolloutStalled is true so persistent stager
	// exits 10/11/12 stay surfaced in InputsReady/Ready and exits 20/21 stay
	// surfaced in FleetAvailable/Ready past 600s.
	if desired > 0 && liveDep.Status.ObservedGeneration >= liveDep.Generation {
		pf, stageSucceeded, err = inspectPods(ctx, r.client, worker, liveDep)
		if err != nil {
			return nil, nil, 0, err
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
	case pf.fleetReason == ReasonContainerOOMKilled || pf.fleetReason == ReasonWorkerdCrashLoop:
		// workerd container crashes occur after stage completed exit 0, so
		// InputsReady=True is unambiguous when stageSucceeded; Ready still
		// surfaces WorkerdCrashLoop/ContainerOOMKilled via FleetAvailable.
		if stageSucceeded {
			setInputsTrue = true
			inputsTrueMsg = "all referenced objects exist and bundle staging succeeded"
		} else {
			removeInputs = true
		}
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
	if r.rolloutGate != nil {
		// An unheld report: any stale hold entry of a previous target or
		// a removed pause annotation is cleared by the gate.
		r.rolloutGate.ReportLiveHealth(workerKey, workerdChannelOf(worker), workerdImageOfDeployment(liveDep), desired, fleetCond, desired > 0 && isMidRollout(liveDep, desired), false)
	}
	conditions = replaceCondition(conditions, fleetCond)
	// Reconcile optional Gateway API HTTPRoute after Service+Deployment SSA
	// succeed and before deriveReadyWithRoute so route health never blocks
	// pod startup and unwatched route states can return an explicit requeue
	// even with non-nil applyStatus.
	routeRes, err := r.reconcileRoute(ctx, worker)
	if err != nil {
		return nil, nil, 0, err
	}
	if routeRes.cond != nil {
		conditions = replaceCondition(conditions, *routeRes.cond)
	}
	conditions = replaceCondition(conditions, deriveReadyWithRoute(storeReady, clusterKey, inputsCond, &fleetCond, routeRes.cond))

	selector := metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: podLabels(worker)})
	serviceName := worker.GetName()
	replicas := liveDep.Status.Replicas
	readyReplicas := liveDep.Status.ReadyReplicas
	updatedReplicas := liveDep.Status.UpdatedReplicas
	workerdImage := workerOpts.WorkerdImage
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
		if routeRes.clearCond {
			RemoveCondition(status.Conditions, CondRouteReady)
		}
		if routeRes.clearURL {
			bound.Status.URL = nil
		} else if routeRes.url != nil {
			bound.Status.URL = routeRes.url
		}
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
	return conditions, applyStatus, routeRes.requeue, nil
}

// applyConfigMap applies a managed ConfigMap (<name>-source or <name>-env)
// via memoized fresh-object SSA, stripping colliding binaryData or foreign keys.
func (r *WorkerReconciler) applyConfigMap(ctx context.Context, worker *v1alpha1.Worker, cm *corev1.ConfigMap) (*v1alpha1.Condition, error) {
	applied, failed, err := r.applyFreshMemo(ctx, worker, cm)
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
		r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: "ConfigMap", objName: cm.Name})
		if err := r.removePaths(ctx, cm, paths); err != nil {
			return nil, err
		}
		return nil, ErrConflict
	}
	return nil, nil
}

// applyFreshMemo skips Server-Side Apply PATCH when classifyLive returns a
// Managed object whose (ownerUID, objUID, resourceVersion, sha256(body))
// matches r.memo. Out-of-band edits advance resourceVersion and trigger a fresh apply.
func (r *WorkerReconciler) applyFreshMemo(ctx context.Context, owner ctrlclient.Object, desired ctrlclient.Object) (ctrlclient.Object, *v1alpha1.Condition, error) {
	return r.applyFreshMemoFor(ctx, owner, desired, CondFleetAvailable)
}

// applyFreshMemoFor is like applyFreshMemo and reports ForeignObject and
// ImmutableFieldMismatch failures on condType (e.g. CondRouteReady for HTTPRoute).
func (r *WorkerReconciler) applyFreshMemoFor(ctx context.Context, owner ctrlclient.Object, desired ctrlclient.Object, condType string) (ctrlclient.Object, *v1alpha1.Condition, error) {
	scheme := r.client.Scheme()
	gvk, _ := apiutil.GVKForObject(desired, scheme)
	kind := gvk.Kind
	if kind == "" {
		gvk = desired.GetObjectKind().GroupVersionKind()
		kind = gvk.Kind
	}
	mk := memoKey{
		workerNS:   owner.GetNamespace(),
		workerName: owner.GetName(),
		kind:       kind,
		objName:    desired.GetName(),
	}
	state, live, foreignErr, err := classifyLive(ctx, r.direct, scheme, owner, desired)
	if err != nil {
		return nil, nil, err
	}
	if state == Foreign {
		r.memoDelete(mk)
		return nil, conditionPointer(NewCondition(condType, False, ReasonForeignObject, foreignErr.Error())), nil
	}
	if state == Missing {
		r.memoDelete(mk)
	}
	applied := desired.DeepCopyObject().(ctrlclient.Object)
	if gvk.Kind != "" {
		applied.GetObjectKind().SetGroupVersionKind(gvk)
	}
	applied.SetManagedFields(nil)
	body, err := json.Marshal(applied)
	if err != nil {
		return nil, nil, fmt.Errorf("encoding %s/%s: %w", desired.GetNamespace(), desired.GetName(), err)
	}
	if dep, ok := desired.(*appsv1.Deployment); ok && dep.Spec.Template.Spec.ServiceAccountName == "" {
		body, err = setNullServiceAccount(body)
		if err != nil {
			return nil, nil, err
		}
	}
	specHash := sha256.Sum256(body)
	if state == Managed && live != nil && r.memoMatches(mk, owner.GetUID(), live.GetUID(), live.GetResourceVersion(), specHash) {
		return live, nil, nil
	}
	if err := r.direct.Patch(ctx, applied, ctrlclient.RawPatch(apitypes.ApplyPatchType, body), ctrlclient.FieldOwner(FieldManager), ctrlclient.ForceOwnership); err != nil {
		r.memoDelete(mk)
		if apierrors.IsInvalid(err) && strings.Contains(err.Error(), "ownerReferences") {
			return nil, conditionPointer(NewCondition(condType, False, ReasonForeignObject,
				fmt.Sprintf("%s %s in %s is owned by another controller", kind, desired.GetName(), desired.GetNamespace()))), nil
		}
		if IsImmutableFieldError(err) {
			return nil, conditionPointer(NewCondition(condType, False, ReasonImmutableField,
				fmt.Sprintf("%s %s in %s differs in an immutable field: remove or recreate it", kind, desired.GetName(), desired.GetNamespace()))), nil
		}
		return nil, nil, fmt.Errorf("applying %s %s/%s: %w", kind, desired.GetNamespace(), desired.GetName(), err)
	}
	r.memoStore(mk, owner.GetUID(), applied.GetUID(), applied.GetResourceVersion(), specHash)
	return applied, nil, nil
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
		if err := r.removeByName(ctx, worker, &corev1.ConfigMap{}, RegistryCAName(worker)); err != nil {
			return reconcile.Result{}, err
		}
	}
	if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
		return reconcile.Result{}, err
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
	// Preflight both projection names via PartialObjectMetadata before any
	// write so foreign/unowned objects are never modified or adopted and
	// Secret .data is never decoded into Go memory.
	var secSnap, caSnap projectionSnapshot
	if store.Spec.CredentialsSecretRef != nil {
		secSnap, err = classifyMeta(ctx, r.direct, worker, "Secret", worker.GetNamespace(), StoreCredsName(worker))
		if err != nil {
			return projectedSources{}, nil, err
		}
		if secSnap.state != Missing && (secSnap.state != Managed || !secSnap.controlled) {
			r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: secSnap.kind, objName: secSnap.name})
			return projectedSources{}, foreignProjectionCondition(secSnap), nil
		}
	}
	if store.Spec.CABundleConfigMapRef != nil {
		caSnap, err = classifyMeta(ctx, r.direct, worker, "ConfigMap", worker.GetNamespace(), StoreCAName(worker))
		if err != nil {
			return projectedSources{}, nil, err
		}
		if caSnap.state != Missing && (caSnap.state != Managed || !caSnap.controlled) {
			r.memoDelete(memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: caSnap.kind, objName: caSnap.name})
			return projectedSources{}, foreignProjectionCondition(caSnap), nil
		}
	}
	if store.Spec.CredentialsSecretRef != nil {
		if cond, err := r.applySecretProjection(ctx, worker, store, secSnap, credentials, secret, bundle); err != nil || cond != nil {
			return projectedSources{}, cond, err
		}
	}
	if store.Spec.CABundleConfigMapRef != nil {
		if cond, err := r.applyConfigMapProjection(ctx, worker, store, caSnap, pem, secret, bundle); err != nil || cond != nil {
			return projectedSources{}, cond, err
		}
	}
	return sources, nil, nil
}

// applySecretProjection writes <name>-store-creds using Create when Missing
// or an atomic UID/RV-preconditioned JSONPatch when Managed and controlled by
// worker (never ForceOwnership SSA over foreign objects).
func (r *WorkerReconciler) applySecretProjection(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, snap projectionSnapshot, credentials Credentials, secret, bundle sourceVersion) (*v1alpha1.Condition, error) {
	desired, _, err := ProjectedSecret(worker, store, credentials, secret, bundle, r.client.Scheme())
	if err != nil {
		return nil, err
	}
	return r.applyProjection(ctx, worker, snap, desired, desired.Data)
}

// applyConfigMapProjection writes <name>-store-ca using Create when Missing or
// an atomic UID/RV-preconditioned JSONPatch when Managed and controlled by
// worker, healing colliding binaryData["ca.crt"] atomically under the same
// UID/RV preconditions.
func (r *WorkerReconciler) applyConfigMapProjection(ctx context.Context, worker *v1alpha1.Worker, store *v1alpha1.ClusterStore, snap projectionSnapshot, pem []byte, secret, bundle sourceVersion) (*v1alpha1.Condition, error) {
	desired, _, err := ProjectedConfigMap(worker, store, pem, secret, bundle, r.client.Scheme())
	if err != nil {
		return nil, err
	}
	return r.applyProjection(ctx, worker, snap, desired, desired.Data)
}

// applyProjection atomically creates a missing projection (returning
// ErrConflict on AlreadyExists so the next reconcile re-classifies) or updates
// a Managed+controlled projection via RFC 6902 test+add operations (preserving
// non-kworkerd user labels/annotations and replacing the entire /data map).
func (r *WorkerReconciler) applyProjection(ctx context.Context, worker *v1alpha1.Worker, snap projectionSnapshot, desired ctrlclient.Object, desiredData any) (*v1alpha1.Condition, error) {
	mk := memoKey{
		workerNS:   worker.GetNamespace(),
		workerName: worker.GetName(),
		kind:       snap.kind,
		objName:    snap.name,
	}
	labelsBytes, err := json.Marshal(mergeStringMaps(snap.labels, desired.GetLabels()))
	if err != nil {
		return nil, err
	}
	annBytes, err := json.Marshal(mergeStringMaps(snap.annotations, desired.GetAnnotations()))
	if err != nil {
		return nil, err
	}
	dataBytes, err := json.Marshal(desiredData)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	_, _ = h.Write([]byte(snap.kind))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(labelsBytes)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(annBytes)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(dataBytes)
	var specHash [sha256.Size]byte
	copy(specHash[:], h.Sum(nil))

	if snap.state == Missing {
		r.memoDelete(mk)
		created := desired.DeepCopyObject().(ctrlclient.Object)
		if err := r.direct.Create(ctx, created); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("%w: %s %s/%s already exists: %v", ErrConflict, snap.kind, snap.ns, snap.name, err)
			}
			return nil, fmt.Errorf("creating %s %s/%s: %w", snap.kind, snap.ns, snap.name, err)
		}
		r.clearKnownProjection(snap.kind, snap.ns, snap.name)
		r.memoStore(mk, worker.GetUID(), created.GetUID(), created.GetResourceVersion(), specHash)
		return nil, nil
	}
	if snap.state != Managed || !snap.controlled {
		r.memoDelete(mk)
		return foreignProjectionCondition(snap), nil
	}
	if r.memoMatches(mk, worker.GetUID(), snap.uid, snap.rv, specHash) {
		return nil, nil
	}
	uidBytes, err := json.Marshal(snap.uid)
	if err != nil {
		return nil, err
	}
	rvBytes, err := json.Marshal(snap.rv)
	if err != nil {
		return nil, err
	}
	ops := []jsonPatchOperation{
		{Op: "test", Path: "/metadata/uid", Value: uidBytes},
		{Op: "test", Path: "/metadata/resourceVersion", Value: rvBytes},
		{Op: "add", Path: "/metadata/labels", Value: labelsBytes},
		{Op: "add", Path: "/metadata/annotations", Value: annBytes},
		{Op: "add", Path: "/data", Value: dataBytes},
	}
	if snap.kind == "Secret" {
		// Include /type so a managed wrong-type Secret (e.g. kubernetes.io/tls)
		// fails with IsImmutableFieldError instead of missing-key validation.
		ops = append(ops, jsonPatchOperation{Op: "add", Path: "/type", Value: json.RawMessage(`"Opaque"`)})
	}
	body, err := json.Marshal(ops)
	if err != nil {
		return nil, fmt.Errorf("encoding %s %s/%s patch: %w", snap.kind, snap.ns, snap.name, err)
	}
	target := newProjectionTarget(snap.kind, snap.ns, snap.name)
	patchErr := r.direct.Patch(ctx, target, ctrlclient.RawPatch(apitypes.JSONPatchType, body))
	if patchErr == nil {
		r.clearKnownProjection(snap.kind, snap.ns, snap.name)
		r.memoStore(mk, worker.GetUID(), target.GetUID(), target.GetResourceVersion(), specHash)
		if snap.kind == "Secret" {
			emitEvent(r.recorder, worker, EventTypeNormal, EventReasonCredentialsRotated,
				fmt.Sprintf("updated %s %s/%s of Worker %s/%s", snap.kind, snap.ns, snap.name, worker.GetNamespace(), worker.GetName()))
		}
		return nil, nil
	}
	r.memoDelete(mk)
	if apierrors.IsNotFound(patchErr) || apierrors.IsConflict(patchErr) {
		return nil, fmt.Errorf("%w: %s %s/%s: %v", ErrConflict, snap.kind, snap.ns, snap.name, patchErr)
	}
	// Re-read metadata first (never matching JSONPatch error text) so a
	// concurrent replacement with a foreign object becomes ErrConflict instead
	// of misreporting ImmutableFieldMismatch.
	curr, readErr := classifyMeta(ctx, r.direct, worker, snap.kind, snap.ns, snap.name)
	if readErr != nil {
		return nil, readErr
	}
	if curr.state == Missing || curr.uid != snap.uid || curr.rv != snap.rv {
		return nil, fmt.Errorf("%w: %s %s/%s changed during projection write: %v", ErrConflict, snap.kind, snap.ns, snap.name, patchErr)
	}
	if cond, rerr := r.refused(patchErr, desired); cond != nil {
		return cond, rerr
	}
	if snap.kind == "ConfigMap" && apierrors.IsInvalid(patchErr) && isBinaryDataInvalid(patchErr) {
		rmOps := []jsonPatchOperation{
			{Op: "test", Path: "/metadata/uid", Value: uidBytes},
			{Op: "test", Path: "/metadata/resourceVersion", Value: rvBytes},
			{Op: "remove", Path: "/binaryData"},
		}
		rmBody, mErr := json.Marshal(rmOps)
		if mErr != nil {
			return nil, mErr
		}
		rmTarget := newProjectionTarget(snap.kind, snap.ns, snap.name)
		if rmErr := r.direct.Patch(ctx, rmTarget, ctrlclient.RawPatch(apitypes.JSONPatchType, rmBody)); rmErr != nil {
			if apierrors.IsNotFound(rmErr) || apierrors.IsConflict(rmErr) {
				return nil, fmt.Errorf("%w: %s %s/%s: %v", ErrConflict, snap.kind, snap.ns, snap.name, rmErr)
			}
			after, aErr := classifyMeta(ctx, r.direct, worker, snap.kind, snap.ns, snap.name)
			if aErr != nil {
				return nil, aErr
			}
			if after.state == Missing || after.uid != snap.uid || after.rv != snap.rv {
				return nil, fmt.Errorf("%w: %s %s/%s changed during binaryData cleanup: %v", ErrConflict, snap.kind, snap.ns, snap.name, rmErr)
			}
			return nil, fmt.Errorf("removing binaryData from ConfigMap %s/%s: %w", snap.ns, snap.name, rmErr)
		}
		return nil, ErrConflict
	}
	return nil, fmt.Errorf("patching %s %s/%s: %w", snap.kind, snap.ns, snap.name, patchErr)
}

func newProjectionTarget(kind, ns, name string) ctrlclient.Object {
	if kind == "Secret" {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	}
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
}

func (r *WorkerReconciler) clearKnownProjection(kind, ns, name string) {
	key := kind + "/" + ns + "/" + name
	r.memory.Lock()
	delete(r.known, key)
	r.memory.Unlock()
}

// storeRefusedCredentials reports whether the store refused the source
// it names: its BucketReachable is CredentialsInvalid, be the source
// unusable or refused by the bucket.
func storeRefusedCredentials(store *v1alpha1.ClusterStore) bool {
	held := FindCondition(store.Status.Conditions, CondBucketReachable)
	return held != nil && held.Reason == ReasonCredentialsInvalid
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

// removePaths removes foreign keys or colliding binaryData from a managed
// <name>-source or <name>-env ConfigMap with one JSON patch.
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
	name := StoreCAName(worker)
	if _, ok := prototype.(*corev1.Secret); ok {
		name = StoreCredsName(worker)
	}
	return r.removeByName(ctx, worker, prototype, name)
}

func (r *WorkerReconciler) removeByName(ctx context.Context, worker *v1alpha1.Worker, prototype ctrlclient.Object, name string) error {
	object, err := freshObject(prototype, r.client.Scheme())
	if err != nil {
		return err
	}
	object.SetNamespace(worker.GetNamespace())
	object.SetName(name)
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
		delete(r.memo, memoKey{workerNS: worker.GetNamespace(), workerName: worker.GetName(), kind: kindOf(object), objName: name})
		r.memory.Unlock()
	}
	return nil
}

func (r *WorkerReconciler) memoMatches(k memoKey, ownerUID, objUID apitypes.UID, rv string, hash [sha256.Size]byte) bool {
	if ownerUID == "" || objUID == "" || rv == "" {
		return false
	}
	r.memory.Lock()
	entry, ok := r.memo[k]
	r.memory.Unlock()
	return ok && entry.ownerUID == ownerUID && entry.objUID == objUID && entry.rv == rv && entry.specHash == hash
}

func (r *WorkerReconciler) memoStore(k memoKey, ownerUID, objUID apitypes.UID, rv string, hash [sha256.Size]byte) {
	if ownerUID == "" || objUID == "" || rv == "" {
		return
	}
	r.memory.Lock()
	r.memo[k] = memoEntry{ownerUID: ownerUID, objUID: objUID, rv: rv, specHash: hash}
	r.memory.Unlock()
}

func (r *WorkerReconciler) memoDelete(k memoKey) {
	r.memory.Lock()
	delete(r.memo, k)
	r.memory.Unlock()
}

func (r *WorkerReconciler) evictChildMemo(ns, workerName, kind, objName string) {
	r.memoDelete(memoKey{workerNS: ns, workerName: workerName, kind: kind, objName: objName})
}

// forget drops what was remembered for a Worker that is gone or going:
// both projection absence tracking and diff-before-SSA memo entries, the
// metric series of the Worker, and the Event emission memory. When
// worker.UID is empty (NotFound), all entries for (ns, name) are evicted.
func (r *WorkerReconciler) forget(worker *v1alpha1.Worker) {
	uid := worker.GetUID()
	ns, wname := worker.GetNamespace(), worker.GetName()
	forgetWorkerMetrics(ns, wname)
	forgetReservedAnnotations(ns, wname)
	forgetStoreUIDUnpinned(ns, wname)
	forgetRouteIngressBlocked(ns, wname)
	if r.rolloutGate != nil {
		r.rolloutGate.Forget(apitypes.NamespacedName{Namespace: ns, Name: wname})
	}
	r.memory.Lock()
	defer r.memory.Unlock()
	for _, name := range []string{StoreCredsName(worker), StoreCAName(worker), RegistryCAName(worker)} {
		for _, kind := range []string{"Secret", "ConfigMap"} {
			key := kind + "/" + ns + "/" + name
			if held, found := r.known[key]; found && (uid == "" || held == uid) {
				delete(r.known, key)
			}
		}
	}
	routeKey := RouteKind + "/" + ns + "/" + wname
	if held, found := r.known[routeKey]; found && (uid == "" || held == uid) {
		delete(r.known, routeKey)
	}
	for k, entry := range r.memo {
		if k.workerNS == ns && k.workerName == wname && (uid == "" || entry.ownerUID == uid) {
			delete(r.memo, k)
		}
	}
}

// projectionKey is the name of a projection in the memory of the
// controller.
func projectionKey(object ctrlclient.Object) string {
	return kindOf(object) + "/" + object.GetNamespace() + "/" + object.GetName()
}

// kindOf names the kind of a projection or managed unstructured child in a message.
func kindOf(object ctrlclient.Object) string {
	if kind := object.GetObjectKind().GroupVersionKind().Kind; kind != "" {
		return kind
	}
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
			if err := r.removeByName(ctx, worker, &corev1.ConfigMap{}, RegistryCAName(worker)); err != nil {
				return nil, err
			}
		}
		if err := r.scaleDownIfSuspended(ctx, worker); err != nil {
			return nil, err
		}
		return nil, r.writeStatus(ctx, worker, unavailable(reason, storeName), "", "", "")
	}
	return claimed, nil
}

// write writes the status of the Worker and says, with requeue, when it
// is to be looked at again; zero is never.
func (r *WorkerReconciler) write(ctx context.Context, worker *v1alpha1.Worker, conditions []v1alpha1.Condition, storeName, prefix string, requeue time.Duration) (reconcile.Result, error) {
	return r.writeWith(ctx, worker, conditions, storeName, prefix, "", requeue, nil)
}

func (r *WorkerReconciler) writeWith(ctx context.Context, worker *v1alpha1.Worker, conditions []v1alpha1.Condition, storeName, prefix, storeUID string, requeue time.Duration, applyStatus func(StatusNext)) (reconcile.Result, error) {
	if err := r.writeStatus(ctx, worker, conditions, storeName, prefix, storeUID, applyStatus); err != nil {
		return reconcile.Result{}, err
	}
	return RequeueAfter(requeue), nil
}

// writeStatus writes the status of the Worker: the conditions, the pin
// when storeName is not empty and the Worker has none, the prefix, and
// optional fleet status fields. The generation is complete: the outcome
// for it is known, and only an event on another object changes it.
func (r *WorkerReconciler) writeStatus(ctx context.Context, worker *v1alpha1.Worker, conditions []v1alpha1.Condition, storeName, prefix, storeUID string, applyStatus ...func(StatusNext)) error {
	return r.writeStatusWithCompleted(ctx, worker, conditions, storeName, prefix, storeUID, true, applyStatus...)
}

func (r *WorkerReconciler) writeStatusWithCompleted(ctx context.Context, worker *v1alpha1.Worker, conditions []v1alpha1.Condition, storeName, prefix, storeUID string, completed bool, applyStatus ...func(StatusNext)) error {
	err := r.writeStatusAndEmit(ctx, worker, completed, func(status StatusNext) {
		bound := status.Object.(*v1alpha1.Worker)
		if pinned(worker) == "" && storeName != "" {
			bound.Status.StoreName = &storeName
		}
		// The UID pin is written only where it is absent: a stored
		// status.storeUID is never overwritten by a reconcile, and a
		// legacy Worker without a verified pin keeps it unset.
		if storeUID != "" && (worker.Status.StoreUID == nil || *worker.Status.StoreUID == "") {
			bound.Status.StoreUID = &storeUID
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

// writeStatusAndEmit runs one status write and, when the write succeeded,
// emits the Events and the metrics of the transition it produced. The
// diff runs against the status as it was read, so a refused write emits
// nothing and a steady-state no-op write emits nothing either.
func (r *WorkerReconciler) writeStatusAndEmit(ctx context.Context, worker *v1alpha1.Worker, completed bool, next func(StatusNext)) error {
	before := worker.DeepCopy()
	wrapped := func(status StatusNext) {
		if next != nil {
			next(status)
		}
		if bound, ok := status.Object.(*v1alpha1.Worker); ok {
			stampLifecycleStatus(bound, r.currentTime())
		}
	}
	if _, err := WriteStatus(ctx, r.client, worker, completed, wrapped); err != nil {
		return err
	}
	r.afterStatusWrite(before, worker)
	return nil
}

// afterStatusWrite emits the Events and refreshes the metrics that follow
// a succeeded status write, by diffing the status as it was read (before)
// against the status the write stored (after). Every emission is a
// discrete action or a (status, reason) transition: a steady-state
// reconcile emits nothing, and no Event ever carries a Secret value or a
// raw digest.
func (r *WorkerReconciler) afterStatusWrite(before, after *v1alpha1.Worker) {
	// Bound: the first pin of the Worker to its store.
	if pinned(before) == "" && pinned(after) != "" {
		emitEvent(r.recorder, after, EventTypeNormal, EventReasonBound,
			fmt.Sprintf("Worker %s/%s bound to ClusterStore %s", after.GetNamespace(), after.GetName(), pinned(after)))
	}
	// RolloutStarted: the reconciled revision moved to a new source digest
	// or workerd image. The note names the channel only, never a digest.
	if revision := after.Status.ReconciledRevision; revision != nil {
		prior := before.Status.ReconciledRevision
		if prior == nil || !equalOptionalString(prior.SourceDigest, revision.SourceDigest) ||
			!equalOptionalString(prior.WorkerdImage, revision.WorkerdImage) {
			emitEvent(r.recorder, after, EventTypeNormal, EventReasonRolloutStarted,
				fmt.Sprintf("Worker %s/%s rolls out a new revision on channel %q", after.GetNamespace(), after.GetName(), workerdChannelOf(after)))
		}
	}
	// Warning: every transition of a condition into False, with the reason
	// of the condition as the Event reason.
	for i := range after.Status.Conditions {
		condition := &after.Status.Conditions[i]
		prior := FindCondition(before.Status.Conditions, condition.Type)
		if !transitionedIntoFalse(prior, condition) {
			continue
		}
		emitEvent(r.recorder, after, EventTypeWarning, condition.Reason, condition.Message)
		if condition.Type == CondReady && condition.Reason == ReasonPurgeFailed {
			recordPurgeResult("failed")
		}
	}
	// RolloutPaused / RolloutQueued / RolloutHalted: emit one transition Event
	// when FleetAvailable enters one of the rollout gate hold reasons.
	if fleet := FindCondition(after.Status.Conditions, CondFleetAvailable); fleet != nil && fleet.Status == Unknown &&
		(fleet.Reason == ReasonRolloutPaused || fleet.Reason == ReasonRolloutQueued || fleet.Reason == ReasonRolloutHalted) {
		prior := FindCondition(before.Status.Conditions, CondFleetAvailable)
		if prior == nil || prior.Status != Unknown || prior.Reason != fleet.Reason {
			evType := EventTypeNormal
			if fleet.Reason == ReasonRolloutHalted {
				evType = EventTypeWarning
			}
			emitEvent(r.recorder, after, evType, fleet.Reason, fleet.Message)
		}
	}
	// RouteConfigured: emitted when status.url is newly assigned or changes.
	if after.Status.URL != nil && *after.Status.URL != "" && !equalOptionalString(before.Status.URL, after.Status.URL) {
		emitEvent(r.recorder, after, EventTypeNormal, EventReasonRouteConfigured,
			fmt.Sprintf("Worker %s/%s route configured at %s", after.GetNamespace(), after.GetName(), *after.Status.URL))
	}
	// ReservedAnnotationIgnored: once per generation of a stored Worker
	// that carries reserved kworkerd.io/* pod annotations.
	noteReservedAnnotations(r.recorder, after)
	// Metrics follow the stored status.
	observeWorkerMetrics(after)
}

// equalOptionalString reports whether two optional strings are equal.
func equalOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// unavailable returns the conditions of a Worker whose store cannot be
// claimed, by the reason the claim reported.
func unavailable(reason, storeName string) []v1alpha1.Condition {
	if reason == ReasonStoreTerminating {
		return storeTerminating(storeName)
	}
	return storeMissing(storeName)
}

// storeUIDMismatch is the failure of a Worker whose pinned store holds
// another UID than the one the pin recorded: the store was deleted and
// created again under the same name, and the Worker must not silently
// rebind to the bucket of a different store, nor purge it (#15). The
// message names the expected and the actual UID; a UID is not a secret.
func storeUIDMismatch(storeName, expected, actual string) []v1alpha1.Condition {
	return failure(ReasonStoreMismatch,
		fmt.Sprintf("ClusterStore %s has the UID %s, which does not match the pinned status.storeUID %s; restore the original store", storeName, actual, expected))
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
