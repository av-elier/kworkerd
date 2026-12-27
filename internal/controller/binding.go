package controller

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// BucketPrefix returns the prefix of a Worker under the bucket of its
// store, <bucket>/<namespace>/<name>/, keeping the trailing slash for
// Purge. WORKERD_CLUSTER_BUCKET trims the trailing slash in deployment.go.
func BucketPrefix(storeBucket, namespace, name string) string {
	return strings.TrimSuffix(storeBucket, "/") + "/" + namespace + "/" + name + "/"
}

// NamespaceAllowed reports whether the store admits a namespace. An
// absent policy, an absent from, or All admits every namespace; a
// Selector admits a namespace whose labels match it. A namespace that
// is nil, does not exist (nil), or is being deleted admits nothing, and
// a selector that cannot be converted admits nothing: the check fails
// closed.
func NamespaceAllowed(store *v1alpha1.ClusterStore, namespace *corev1.Namespace) bool {
	if namespace == nil || namespace.GetDeletionTimestamp() != nil {
		return false
	}
	policy := store.Spec.AllowedNamespaces
	if policy == nil || policy.From == nil || *policy.From == "All" {
		return true
	}
	if policy.Selector == nil {
		return false
	}
	selector, err := metav1.LabelSelectorAsSelector(namespaceSelector(policy.Selector))
	if err != nil {
		return false
	}
	return selector.Matches(labels.Set(namespace.GetLabels()))
}

// namespaceSelector converts the selector of the API to the type of
// apimachinery.
func namespaceSelector(selector *v1alpha1.NamespaceSelector) *metav1.LabelSelector {
	out := &metav1.LabelSelector{MatchLabels: selector.MatchLabels}
	for _, requirement := range selector.MatchExpressions {
		out.MatchExpressions = append(out.MatchExpressions, metav1.LabelSelectorRequirement{
			Key:      requirement.Key,
			Operator: metav1.LabelSelectorOperator(requirement.Operator),
			Values:   requirement.Values,
		})
	}
	return out
}

// ReferencesStore reports whether a Worker references a store: by its
// storeRef, or by the store it is pinned to. Either holds the finalizer.
func ReferencesStore(worker *v1alpha1.Worker, storeName string) bool {
	if pinned(worker) == storeName {
		return true
	}
	return worker.Spec.Storage != nil && worker.Spec.Storage.StoreRef != nil && *worker.Spec.Storage.StoreRef == storeName
}

// CountReferences counts the Workers that reference a store, each once.
func CountReferences(workers []v1alpha1.Worker, storeName string) int {
	count := 0
	for i := range workers {
		if ReferencesStore(&workers[i], storeName) {
			count++
		}
	}
	return count
}

// StoresOf returns the stores a Worker event concerns, each once: the
// one it is pinned to and the one its storeRef names. A Worker that
// names no store concerns none. Both are kept while they differ (a
// Worker in StoreMismatch), since both count the Worker as a reference
// and both must hear that the Worker changed or went away.
func StoresOf(worker *v1alpha1.Worker) []string {
	names := []string{}
	seen := map[string]bool{}
	for _, name := range []string{pinned(worker), storeRef(worker)} {
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// pinned returns the name of the store a Worker is pinned to, or an
// empty string.
func pinned(worker *v1alpha1.Worker) string {
	if worker.Status.StoreName == nil {
		return ""
	}
	return *worker.Status.StoreName
}

// DefaultStore picks the cluster default among the stores: the only
// one with isDefault. No default is ReasonNoDefaultStore and more than
// one is ReasonAmbiguousDefault; the reason is empty when a store
// is returned.
func DefaultStore(stores []v1alpha1.ClusterStore) (*v1alpha1.ClusterStore, string) {
	var found *v1alpha1.ClusterStore
	count := 0
	for i := range stores {
		if stores[i].Spec.IsDefault == nil || !*stores[i].Spec.IsDefault {
			continue
		}
		count++
		found = &stores[i]
	}
	switch count {
	case 0:
		return nil, ReasonNoDefaultStore
	case 1:
		return found, ""
	default:
		return nil, ReasonAmbiguousDefault
	}
}

// StoreCondition returns the StoreReady condition of a Worker from the
// store it is bound to, as that store was read: a store under deletion
// is StoreTerminating; one whose Ready is False fails with the reason
// of the store; one whose Ready is Unknown or absent is still being
// evaluated; one whose Ready is True is ready. A Worker that names its
// store, by spec.storage.storeRef or by its pin, is bound to that store
// whoever the default is: AmbiguousDefaultStore, which is about the
// choice of a default, leaves its StoreReady to follow BucketReachable.
func StoreCondition(store *v1alpha1.ClusterStore) v1alpha1.Condition {
	name := store.GetName()
	ready := FindCondition(store.Status.Conditions, CondReady)
	switch {
	case store.GetDeletionTimestamp() != nil:
		return NewCondition(CondStoreReady, False, ReasonStoreTerminating, "ClusterStore "+name+" is being deleted")
	case ready == nil || ready.Status == Unknown:
		return NewCondition(CondStoreReady, Unknown, ReasonReconciling, "ClusterStore "+name+" is not evaluated yet")
	case ready.Status == True:
		return NewCondition(CondStoreReady, True, "", "ClusterStore "+name+" is ready")
	case ready.Reason == ReasonAmbiguousDefault:
		return storeReadyOfBucket(store)
	default:
		reason := ready.Reason
		if reason == "" {
			reason = ReasonReconcileError
		}
		return NewCondition(CondStoreReady, False, reason, "ClusterStore "+name+" is not ready: "+ready.Message)
	}
}

// fleetPendingMessage is the message of Ready while the Worker waits for
// fleet reconciliation.
const fleetPendingMessage = "waiting for fleet reconciliation"

// WorkerConditions returns the StoreReady and Ready conditions of a
// Worker from its store. Ready repeats StoreReady while that condition
// is not True, with the same reason, and waits for the fleet when it
// is True. When StoreReady is True and projections succeed, the Worker
// reconciler derives Ready from StoreReady and ClusterKeyReady via
// deriveReady.
func WorkerConditions(store *v1alpha1.ClusterStore) []v1alpha1.Condition {
	storeReady := StoreCondition(store)
	ready := NewCondition(CondReady, Unknown, ReasonReconciling, fleetPendingMessage)
	if storeReady.Status != True {
		ready = NewCondition(CondReady, storeReady.Status, storeReady.Reason, storeReady.Message)
	}
	return []v1alpha1.Condition{storeReady, ready}
}

// storeReadyOfBucket returns the StoreReady condition of a Worker bound
// to a store that is one of several defaults: the condition follows
// the BucketReachable of the store as the Ready of the store does, True
// when the bucket passed its probe or is probed by the pods, and False
// with the reason of that condition otherwise.
func storeReadyOfBucket(store *v1alpha1.ClusterStore) v1alpha1.Condition {
	name := store.GetName()
	reachable := FindCondition(store.Status.Conditions, CondBucketReachable)
	switch {
	case reachable == nil:
		return NewCondition(CondStoreReady, Unknown, ReasonReconciling, "ClusterStore "+name+" is not evaluated yet")
	case reachable.Status == True || (reachable.Status == Unknown && reachable.Reason == ReasonProbedByWorkloadPods):
		return NewCondition(CondStoreReady, True, "", "ClusterStore "+name+" is ready")
	}
	reason := reachable.Reason
	if reason == "" {
		reason = ReasonReconcileError
	}
	return NewCondition(CondStoreReady, False, reason, "ClusterStore "+name+" is not ready: "+reachable.Message)
}

// failure returns the StoreReady and Ready conditions of a Worker
// whose store cannot be used, with a reason of the vocabulary and a
// fixed message.
func failure(reason, message string) []v1alpha1.Condition {
	return []v1alpha1.Condition{
		NewCondition(CondStoreReady, False, reason, message),
		NewCondition(CondReady, False, reason, message),
	}
}

// storeMissing is the failure of a Worker whose store does not exist.
func storeMissing(name string) []v1alpha1.Condition {
	return failure(ReasonStoreNotFound, fmt.Sprintf("ClusterStore %s does not exist", name))
}

// storeTerminating is the failure of a Worker whose store is being
// deleted.
func storeTerminating(name string) []v1alpha1.Condition {
	return failure(ReasonStoreTerminating, fmt.Sprintf("ClusterStore %s is being deleted", name))
}

// namespaceNotAdmitted is the failure of a Worker whose namespace is
// not admitted by its store.
func namespaceNotAdmitted(namespace, storeName string) []v1alpha1.Condition {
	return failure(ReasonNamespaceNotAllowed,
		fmt.Sprintf("the namespace %s is not admitted by ClusterStore %s", namespace, storeName))
}

// storeMismatch is the failure of a Worker whose storeRef and pin name
// different stores.
func storeMismatch(storeRef, pinned string) []v1alpha1.Condition {
	return failure(ReasonStoreMismatch,
		fmt.Sprintf("spec.storage.storeRef names ClusterStore %s, but the Worker is pinned to ClusterStore %s", storeRef, pinned))
}

// bucketMismatch is the failure of a Worker whose pinned store gives
// another prefix than the one that was pinned.
func bucketMismatch(storeName, bucket, prefix string) []v1alpha1.Condition {
	return failure(ReasonStoreMismatch,
		fmt.Sprintf("ClusterStore %s has the bucket %s, which does not give the pinned prefix %s", storeName, bucket, prefix))
}

// noDefault is the failure of a Worker that has no storeRef and no
// unambiguous default store.
func noDefault(reason string) []v1alpha1.Condition {
	message := "no ClusterStore is the default and spec.storage.storeRef is not set"
	if reason == ReasonAmbiguousDefault {
		message = "more than one ClusterStore is the default and spec.storage.storeRef is not set"
	}
	return failure(reason, message)
}
