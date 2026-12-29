package controller

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// heldMessage is the message of the Ready condition of a store name
// under deletion whose finalizer is held. It holds no count: the count
// is status.workerCount.
func heldMessage(name string) string {
	return "ClusterStore " + name + " is under deletion and is held by the Workers that reference it"
}

// ClusterStoreReconciler is the controller of ClusterStore. It counts
// the Workers of a store and lists the stores through client, which is
// backed by the cache; it reads what the release of a store and what
// the probe of its bucket depend on through direct, the client without
// a cache. The probe of a store with static credentials runs at most
// once per StoreProbeOptions.Interval; between two runs the reconciler
// remembers, per store, what it evaluated.
type ClusterStoreReconciler struct {
	client ctrlclient.Client
	direct ctrlclient.Client
	scheme *runtime.Scheme
	probe  StoreProbeOptions
	// recorder emits the Events of the controller; nil emits nothing, so a
	// reconciler built without a manager never panics.
	recorder events.EventRecorder
	// now is the clock of the gate of the probe; a test moves it.
	now func() time.Time
	// probed is what the last evaluation of a store with static
	// credentials found, by name. It lives in this process alone.
	// probedMu guards probed across concurrent reconciles.
	probedMu sync.Mutex
	probed   map[string]probeState
	// tokens keeps the access tokens of the service accounts of gs://
	// buckets.
	tokens *TokenCache
	// targets builds the targets of the probe of a store; a test
	// replaces it to reach its fakes.
	targets func(*v1alpha1.ClusterStore, *x509.CertPool) (*BucketTarget, *GCSTarget, error)
}

// NewClusterStoreReconciler returns the reconciler of ClusterStore.
// client reads through the cache, direct without one, scheme is the
// scheme of both, and probe says how a store with static credentials
// is probed.
func NewClusterStoreReconciler(client, direct ctrlclient.Client, scheme *runtime.Scheme, probe StoreProbeOptions) *ClusterStoreReconciler {
	r := &ClusterStoreReconciler{
		client: client,
		direct: direct,
		scheme: scheme,
		probe:  probe,
		now:    time.Now,
		probed: map[string]probeState{},
		tokens: &TokenCache{},
	}
	r.targets = func(store *v1alpha1.ClusterStore, roots *x509.CertPool) (*BucketTarget, *GCSTarget, error) {
		return Targets(store, defaultRegion, roots, r.probe.AllowHTTP)
	}
	return r
}

// SetRecorder installs the Event recorder of the controller. It is called
// by RegisterClusterStoreWithConcurrency with the recorder of the manager;
// a reconciler built directly (tests) keeps the nil recorder, which emits
// nothing.
func (r *ClusterStoreReconciler) SetRecorder(recorder events.EventRecorder) { r.recorder = recorder }

// Reconcile reports the conditions and the Workers of a store, and
// releases a store under deletion when nothing references it any more.
// A store with static credentials that is not being deleted asks to be
// looked at again when its next probe is due.
func (r *ClusterStoreReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	store := &v1alpha1.ClusterStore{}
	if err := r.client.Get(ctx, request.NamespacedName, store); err != nil {
		if apierrors.IsNotFound(err) {
			r.probedMu.Lock()
			delete(r.probed, request.Name)
			r.probedMu.Unlock()
			forgetStoreMetrics(request.Name)
		}
		return Outcome(ctrlclient.IgnoreNotFound(err))
	}
	var err error
	var after time.Duration
	if store.GetDeletionTimestamp() == nil {
		after, err = r.report(ctx, store)
	} else {
		err = r.release(ctx, store)
	}
	// A store that went away while it was reconciled is done; a wait
	// is returned as such; any other error is written as ReconcileError
	// and returned, so that the backoff applies.
	if apierrors.IsNotFound(err) {
		r.probedMu.Lock()
		delete(r.probed, request.Name)
		r.probedMu.Unlock()
		forgetStoreMetrics(request.Name)
		return Outcome(nil)
	}
	if err == nil && after > 0 {
		return RequeueAfter(after), nil
	}
	if err == nil || errors.Is(err, ErrConflict) || apierrors.IsConflict(err) {
		return Outcome(err)
	}
	return Outcome(r.fail(ctx, store, err))
}

// fail writes the error of a reconcile as the Ready condition and
// returns it. A store that went away meanwhile is done.
func (r *ClusterStoreReconciler) fail(ctx context.Context, store *v1alpha1.ClusterStore, cause error) error {
	err := r.writeStatusAndEmit(ctx, store, false, func(status StatusNext) {
		SetCondition(status.Conditions, ErrorCondition(cause), store.GetGeneration(), clock())
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return errors.Join(cause, err)
	}
	return cause
}

// report writes the status of a store that is not being deleted: its
// BucketReachable and Ready conditions and the number of Workers that
// reference it. It returns when the next probe of the bucket is due, or
// zero when none is scheduled.
func (r *ClusterStoreReconciler) report(ctx context.Context, store *v1alpha1.ClusterStore) (time.Duration, error) {
	name := store.GetName()
	count, err := r.cachedReferences(ctx, name)
	if err != nil {
		return 0, err
	}
	ambiguous, err := r.ambiguousDefault(ctx, store)
	if err != nil {
		return 0, err
	}
	reachable, after, pending, err := r.evaluate(ctx, store)
	if err != nil {
		return 0, err
	}
	ready := storeReady(reachable, ambiguous)
	err = r.writeStatusAndEmit(ctx, store, true, func(status StatusNext) {
		SetCondition(status.Conditions, *reachable, store.GetGeneration(), clock())
		SetCondition(status.Conditions, ready, store.GetGeneration(), clock())
		status.Object.(*v1alpha1.ClusterStore).Status.WorkerCount = int32Pointer(count)
	})
	if err != nil {
		return 0, fmt.Errorf("ClusterStore %s: %w", name, err)
	}
	// The probe is remembered once its result is stored: a write that
	// was refused leaves no state, and the next reconcile probes again.
	if pending != nil {
		r.probedMu.Lock()
		r.probed[name] = *pending
		r.probedMu.Unlock()
	}
	return after, nil
}

// release handles a store under deletion. While a Worker references the
// store, the finalizer stays and the status says so. When nothing does,
// the finalizer is removed, as the last write of the reconcile, and the
// API server deletes the store. The decision is made in two reads:
// while the cache shows a referencing Worker the store waits, and the
// Workers are listed without the cache, in one consistent read, only
// when the cache shows none. That list alone decides, because a cache
// that has not yet received a pin written a moment ago would let the
// store go.
func (r *ClusterStoreReconciler) release(ctx context.Context, store *v1alpha1.ClusterStore) error {
	name := store.GetName()
	if !HasFinalizer(store, InUseFinalizer) {
		return nil
	}
	count, err := r.cachedReferences(ctx, name)
	if err != nil {
		return err
	}
	if count == 0 {
		workers, err := ListWorkers(ctx, r.direct)
		if err != nil {
			return err
		}
		count = CountReferences(workers, name)
		if count == 0 {
			if _, err := PatchFinalizers(ctx, r.direct, r.scheme, store, nil, []string{InUseFinalizer}); err != nil {
				return fmt.Errorf("ClusterStore %s: %w", name, err)
			}
			return nil
		}
	}
	err = r.writeStatusAndEmit(ctx, store, true, func(status StatusNext) {
		SetCondition(status.Conditions, NewCondition(CondReady, False, ReasonStoreTerminating, heldMessage(name)), store.GetGeneration(), clock())
		status.Object.(*v1alpha1.ClusterStore).Status.WorkerCount = int32Pointer(count)
	})
	if err != nil {
		return fmt.Errorf("ClusterStore %s: %w", name, err)
	}
	return nil
}

// writeStatusAndEmit runs one status write and, when the write succeeded,
// emits the Events and the metrics of the transition it produced. The diff
// runs against the status as it was read, so a refused write emits nothing
// and a steady-state no-op write emits nothing either.
func (r *ClusterStoreReconciler) writeStatusAndEmit(ctx context.Context, store *v1alpha1.ClusterStore, completed bool, next func(StatusNext)) error {
	before := store.DeepCopy()
	if _, err := WriteStatus(ctx, r.client, store, completed, next); err != nil {
		return err
	}
	r.afterStatusWrite(before, store)
	return nil
}

// afterStatusWrite emits the Events and refreshes the metrics that follow
// a succeeded status write of a ClusterStore: a Normal Event when the
// bucket becomes reachable, a Warning Event on every transition of a
// condition into False, and the bucket-reachable gauge. A steady-state
// reconcile emits nothing, and no Event carries a Secret value.
func (r *ClusterStoreReconciler) afterStatusWrite(before, after *v1alpha1.ClusterStore) {
	for i := range after.Status.Conditions {
		condition := &after.Status.Conditions[i]
		prior := FindCondition(before.Status.Conditions, condition.Type)
		if condition.Type == CondBucketReachable && condition.Status == True &&
			(prior == nil || prior.Status != True) {
			emitEvent(r.recorder, after, EventTypeNormal, EventReasonBucketReachable, condition.Message)
		}
		if !transitionedIntoFalse(prior, condition) {
			continue
		}
		emitEvent(r.recorder, after, EventTypeWarning, condition.Reason, condition.Message)
	}
	observeStoreMetrics(after)
}

// cachedReferences counts the Workers the cache shows for a store:
// those pinned to it and those whose storeRef names it, each once.
// The count may trail the API server by the delay of a watch, so it
// decides nothing.
func (r *ClusterStoreReconciler) cachedReferences(ctx context.Context, storeName string) (int, error) {
	seen := map[types.UID]bool{}
	for _, index := range []string{StoreIndex, StoreRefIndex} {
		list := &v1alpha1.WorkerList{}
		if err := r.client.List(ctx, list, ctrlclient.MatchingFields{index: storeName}); err != nil {
			return 0, fmt.Errorf("listing the Workers of ClusterStore %s: %w", storeName, err)
		}
		for i := range list.Items {
			seen[list.Items[i].GetUID()] = true
		}
	}
	return len(seen), nil
}

func int32Pointer(value int) *int32 {
	if value > math.MaxInt32 {
		v := int32(math.MaxInt32)
		return &v
	}
	if value < math.MinInt32 {
		v := int32(math.MinInt32)
		return &v
	}
	converted := int32(value)
	return &converted
}
