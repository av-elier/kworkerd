package controller

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// ManagedPodCacheOptions scopes the manager's Pod informer strictly to managed
// workerd pods and strips Spec, Annotations, and raw status messages so no
// foreign pod or sensitive container env/log text enters memory.
func ManagedPodCacheOptions() cache.ByObject {
	return cache.ByObject{
		Label: labels.SelectorFromSet(labels.Set{
			ManagedByLabel: ManagedByValue,
			ComponentLabel: ComponentWorkerd,
		}),
		Transform: sanitizeCachedPod,
	}
}

func sanitizeCachedPod(in any) (any, error) {
	pod, ok := in.(*corev1.Pod)
	if !ok {
		return in, nil
	}
	return &corev1.Pod{
		TypeMeta: pod.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         pod.Namespace,
			Name:              pod.Name,
			UID:               pod.UID,
			ResourceVersion:   pod.ResourceVersion,
			Labels:            pod.Labels,
			OwnerReferences:   pod.OwnerReferences,
			DeletionTimestamp: pod.DeletionTimestamp,
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: sanitizeContainerStatuses(pod.Status.InitContainerStatuses),
			ContainerStatuses:     sanitizeContainerStatuses(pod.Status.ContainerStatuses),
		},
	}, nil
}

func sanitizeContainerStatuses(in []corev1.ContainerStatus) []corev1.ContainerStatus {
	if len(in) == 0 {
		return nil
	}
	out := make([]corev1.ContainerStatus, 0, len(in))
	for _, cs := range in {
		clean := corev1.ContainerStatus{Name: cs.Name}
		if cs.State.Waiting != nil {
			clean.State.Waiting = &corev1.ContainerStateWaiting{Reason: whitelistWaitingReason(cs.State.Waiting.Reason)}
		}
		if cs.State.Terminated != nil {
			clean.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: cs.State.Terminated.ExitCode}
		}
		if cs.LastTerminationState.Terminated != nil {
			clean.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{ExitCode: cs.LastTerminationState.Terminated.ExitCode}
		}
		out = append(out, clean)
	}
	return out
}

func whitelistWaitingReason(reason string) string {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "CrashLoopBackOff":
		return reason
	default:
		return ""
	}
}

// computeReconciledDigest computes the controller-keyed HMAC digest over the
// Worker source, non-secret env overlay JSON, sorted runtime ref identities
// (UID + resourceVersion, no Secret/ConfigMap values per D3), and
// operator-managed image references.
func computeReconciledDigest(holder *hmackey.Holder, worker *v1alpha1.Worker, opts RuntimeOptions, envOverlayJSON string, refVersions []refDigestEntry) (string, error) {
	parts := make([]string, 0, 12+len(refVersions)*5)
	if in := worker.Spec.Source.Inline; in != nil {
		parts = append(parts, "inline", in.Code)
		if in.WranglerJSON != nil {
			parts = append(parts, "1", *in.WranglerJSON)
		} else {
			parts = append(parts, "0")
		}
	} else if oci := worker.Spec.Source.OCI; oci != nil {
		parts = append(parts, "oci", oci.Reference)
		if oci.SubPath != nil {
			parts = append(parts, "1", *oci.SubPath)
		} else {
			parts = append(parts, "0")
		}
	}
	if envOverlayJSON != "" {
		parts = append(parts, "env", envOverlayJSON)
	}
	if len(refVersions) > 0 {
		sorted := make([]refDigestEntry, len(refVersions))
		copy(sorted, refVersions)
		sort.Slice(sorted, func(i, j int) bool {
			a, b := sorted[i], sorted[j]
			if a.kind != b.kind {
				return a.kind < b.kind
			}
			if a.name != b.name {
				return a.name < b.name
			}
			if a.uid != b.uid {
				return a.uid < b.uid
			}
			return a.resourceVersion < b.resourceVersion
		})
		for _, rv := range sorted {
			parts = append(parts, "refs", rv.kind, rv.name, rv.uid, rv.resourceVersion)
		}
	}
	parts = append(parts, "workerd", opts.WorkerdImage, "stager", opts.StagerImage)
	return holder.Digest(parts...)
}

// ManagedReplicaSetCacheOptions scopes the manager's ReplicaSet informer
// strictly to managed workerd ReplicaSets and strips Spec and Status so no
// foreign ReplicaSet or historical PodTemplate enters memory.
func ManagedReplicaSetCacheOptions() cache.ByObject {
	return cache.ByObject{
		Label: labels.SelectorFromSet(labels.Set{
			ManagedByLabel: ManagedByValue,
			ComponentLabel: ComponentWorkerd,
		}),
		Transform: sanitizeCachedReplicaSet,
	}
}

func sanitizeCachedReplicaSet(in any) (any, error) {
	rs, ok := in.(*appsv1.ReplicaSet)
	if !ok {
		return in, nil
	}
	var anns map[string]string
	if rev, ok := rs.Annotations["deployment.kubernetes.io/revision"]; ok {
		anns = map[string]string{"deployment.kubernetes.io/revision": rev}
	}
	return &appsv1.ReplicaSet{
		TypeMeta: rs.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         rs.Namespace,
			Name:              rs.Name,
			UID:               rs.UID,
			ResourceVersion:   rs.ResourceVersion,
			Labels:            rs.Labels,
			Annotations:       anns,
			OwnerReferences:   rs.OwnerReferences,
			DeletionTimestamp: rs.DeletionTimestamp,
		},
	}, nil
}

// currentReplicaSetUID returns the UID of the Deployment's current ReplicaSet
// (matching deployment.kubernetes.io/revision, or highest revision if unset).
func currentReplicaSetUID(ctx context.Context, reader ctrlclient.Reader, worker *v1alpha1.Worker, dep *appsv1.Deployment) (types.UID, error) {
	rsList := &appsv1.ReplicaSetList{}
	if err := reader.List(ctx, rsList,
		ctrlclient.InNamespace(dep.Namespace),
		ctrlclient.MatchingLabels(podLabels(worker)),
	); err != nil {
		return "", fmt.Errorf("listing ReplicaSets for Deployment %s/%s: %w", dep.Namespace, dep.Name, err)
	}
	wantRev := dep.Annotations["deployment.kubernetes.io/revision"]
	sort.Slice(rsList.Items, func(i, j int) bool { return rsList.Items[i].Name < rsList.Items[j].Name })
	var bestUID types.UID
	bestRev := int64(-1)
	for i := range rsList.Items {
		rs := &rsList.Items[i]
		if rs.DeletionTimestamp != nil {
			continue
		}
		ref := metav1.GetControllerOf(rs)
		if ref == nil || ref.UID != dep.UID {
			continue
		}
		revStr := rs.Annotations["deployment.kubernetes.io/revision"]
		if wantRev != "" && revStr == wantRev {
			return rs.UID, nil
		}
		if wantRev == "" {
			if rev, err := strconv.ParseInt(revStr, 10, 64); err == nil && rev > bestRev {
				bestRev = rev
				bestUID = rs.UID
			}
		}
	}
	if wantRev != "" {
		return "", nil
	}
	return bestUID, nil
}

// podFailure captures the sanitized fleet-level failure and, when the stage
// init container exited with a mapped stagercontract code, the corresponding
// InputsReady reason and fixed message.
type podFailure struct {
	fleetReason  string
	fleetMsg     string
	inputsReason string
	inputsMsg    string
}

// inspectPods scans non-terminating Pods belonging to the Deployment's current
// ReplicaSet in deterministic name order. It also reports stageSucceeded=true
// only when rsUID != "" and at least one non-terminating pod owned by rsUID
// has completed the stage init container with exit code 0. Tier precedence is:
//  1. StagerContractMismatch (exit 20; returns immediately on first match)
//  2. DigestMismatch (exit 21; collected first-by-name)
//  3. StagingFailed with a mapped InputsReady reason (exits 10/11/12)
//  4. Generic StagingFailed
//  5. ImagePullBackOff
//
// First pod by sorted name wins within each tier.
func inspectPods(ctx context.Context, reader ctrlclient.Reader, worker *v1alpha1.Worker, dep *appsv1.Deployment) (podFailure, bool, error) {
	rsUID, err := currentReplicaSetUID(ctx, reader, worker, dep)
	if err != nil {
		return podFailure{}, false, err
	}
	if rsUID == "" {
		return podFailure{}, false, nil
	}
	podList := &corev1.PodList{}
	if err := reader.List(ctx, podList,
		ctrlclient.InNamespace(dep.Namespace),
		ctrlclient.MatchingLabels(podLabels(worker)),
	); err != nil {
		return podFailure{}, false, fmt.Errorf("listing Pods for Deployment %s/%s: %w", dep.Namespace, dep.Name, err)
	}
	sort.Slice(podList.Items, func(i, j int) bool { return podList.Items[i].Name < podList.Items[j].Name })
	stageSucceeded := false
	var digestFail, inputsFail, stageFail, pullFail podFailure
	for i := range podList.Items {
		pod := &podList.Items[i]
		if pod.DeletionTimestamp != nil {
			continue
		}
		ref := metav1.GetControllerOf(pod)
		if ref == nil || ref.UID != rsUID {
			continue
		}
		for _, cs := range pod.Status.InitContainerStatuses {
			if cs.Name == StageContainerName && cs.State.Terminated != nil && cs.State.Terminated.ExitCode == 0 {
				stageSucceeded = true
				break
			}
		}
		pf := classifyPodFailure(pod)
		if pf.fleetReason == ReasonStagerContractMismatch {
			return pf, stageSucceeded, nil
		}
		if pf.fleetReason == ReasonDigestMismatch && digestFail.fleetReason == "" {
			digestFail = pf
		} else if pf.inputsReason != "" && inputsFail.inputsReason == "" {
			inputsFail = pf
		} else if pf.fleetReason == ReasonStagingFailed && stageFail.fleetReason == "" {
			stageFail = pf
		} else if pf.fleetReason == ReasonImagePullBackOff && pullFail.fleetReason == "" {
			pullFail = pf
		}
	}
	if digestFail.fleetReason != "" {
		return digestFail, stageSucceeded, nil
	}
	if inputsFail.inputsReason != "" {
		return inputsFail, stageSucceeded, nil
	}
	if stageFail.fleetReason != "" {
		return stageFail, stageSucceeded, nil
	}
	return pullFail, stageSucceeded, nil
}

// classifyPodFailure inspects one Pod's init and app container statuses and
// returns StagingFailed or ImagePullBackOff with fixed, whitelisted text only.
// Mapped stagercontract exit codes are attached only for the stage container.
func classifyPodFailure(pod *corev1.Pod) podFailure {
	var pullFail podFailure
	for _, cs := range pod.Status.InitContainerStatuses {
		if cs.State.Waiting != nil {
			if w := whitelistWaitingReason(cs.State.Waiting.Reason); w == "ImagePullBackOff" || w == "ErrImagePull" || w == "InvalidImageName" {
				if pullFail.fleetReason == "" {
					pullFail = podFailure{
						fleetReason: ReasonImagePullBackOff,
						fleetMsg:    fmt.Sprintf("Pod %s init container %s is waiting: %s", pod.Name, cs.Name, w),
					}
				}
			}
			if cs.State.Waiting.Reason == "CrashLoopBackOff" && cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.ExitCode != 0 {
				code := cs.LastTerminationState.Terminated.ExitCode
				return initStageFailure(pod.Name, cs.Name, code, fmt.Sprintf("Pod %s init container %s failed (exit %d, CrashLoopBackOff)", pod.Name, cs.Name, code))
			}
		}
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			code := cs.State.Terminated.ExitCode
			return initStageFailure(pod.Name, cs.Name, code, fmt.Sprintf("Pod %s init container %s exited with code %d", pod.Name, cs.Name, code))
		}
		if cs.State.Terminated == nil && cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.ExitCode != 0 {
			code := cs.LastTerminationState.Terminated.ExitCode
			return initStageFailure(pod.Name, cs.Name, code, fmt.Sprintf("Pod %s init container %s failed previously (exit %d, restarting)", pod.Name, cs.Name, code))
		}
	}
	if pullFail.fleetReason != "" {
		return pullFail
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Waiting != nil {
			if w := whitelistWaitingReason(cs.State.Waiting.Reason); w == "ImagePullBackOff" || w == "ErrImagePull" || w == "InvalidImageName" {
				return podFailure{
					fleetReason: ReasonImagePullBackOff,
					fleetMsg:    fmt.Sprintf("Pod %s container %s is waiting: %s", pod.Name, cs.Name, w),
				}
			}
		}
	}
	return podFailure{}
}

func initStageFailure(podName, containerName string, exitCode int32, fleetMsg string) podFailure {
	if containerName == StageContainerName {
		if reason, ok := stagercontract.FleetExitCodeToReason(exitCode); ok {
			return podFailure{
				fleetReason: reason,
				fleetMsg:    fmt.Sprintf("%s (%s)", fleetMsg, reason),
			}
		}
	}
	pf := podFailure{
		fleetReason: ReasonStagingFailed,
		fleetMsg:    fleetMsg,
	}
	if containerName == StageContainerName {
		if reason, ok := stagercontract.ExitCodeToReason(exitCode); ok {
			pf.inputsReason = reason
			pf.inputsMsg = fmt.Sprintf("Pod %s init container %s exited with code %d (%s)", podName, containerName, exitCode, reason)
		}
	}
	return pf
}

func isRolloutStalled(dep *appsv1.Deployment) bool {
	if dep.Status.ObservedGeneration < dep.Generation {
		return false
	}
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			return true
		}
	}
	return false
}

// evaluateFleet derives FleetAvailable and any explicit Phase override
// (Suspended or RollingOut) from the Deployment status and Pod failure check.
func evaluateFleet(worker *v1alpha1.Worker, dep *appsv1.Deployment, pf podFailure) (fleet v1alpha1.Condition, explicitPhase string) {
	desired := effectiveReplicas(worker)
	if desired == 0 {
		msg := fmt.Sprintf("Deployment %s/%s is scaled to 0", dep.Namespace, dep.Name)
		return NewCondition(CondFleetAvailable, False, ReasonScaledToZero, msg), PhaseSuspended
	}
	if pf.fleetReason == ReasonStagerContractMismatch || pf.fleetReason == ReasonDigestMismatch {
		return NewCondition(CondFleetAvailable, False, pf.fleetReason, pf.fleetMsg), ""
	}
	if isRolloutStalled(dep) {
		msg := fmt.Sprintf("Deployment %s/%s exceeded progressDeadlineSeconds", dep.Namespace, dep.Name)
		return NewCondition(CondFleetAvailable, False, ReasonRolloutStalled, msg), ""
	}
	if pf.fleetReason == ReasonStagingFailed || pf.fleetReason == ReasonImagePullBackOff {
		return NewCondition(CondFleetAvailable, False, pf.fleetReason, pf.fleetMsg), ""
	}
	if dep.Status.ObservedGeneration >= dep.Generation &&
		dep.Status.Replicas == desired &&
		dep.Status.UpdatedReplicas == desired &&
		dep.Status.ReadyReplicas == desired &&
		dep.Status.AvailableReplicas == desired &&
		dep.Status.UnavailableReplicas == 0 {
		msg := fmt.Sprintf("Deployment %s/%s has %d/%d ready updated replicas", dep.Namespace, dep.Name, dep.Status.ReadyReplicas, desired)
		return NewCondition(CondFleetAvailable, True, "", msg), ""
	}
	msg := fmt.Sprintf("Deployment %s/%s rollout in progress (%d/%d ready, %d/%d updated)",
		dep.Namespace, dep.Name, dep.Status.ReadyReplicas, desired, dep.Status.UpdatedReplicas, desired)
	phase := ""
	if dep.Status.ObservedGeneration >= dep.Generation && (dep.Status.Replicas > 0 || dep.Status.UnavailableReplicas > 0) {
		phase = PhaseRollingOut
	}
	return NewCondition(CondFleetAvailable, Unknown, ReasonReconciling, msg), phase
}

func isManagedWorkerdPod(obj ctrlclient.Object) bool {
	if obj == nil {
		return false
	}
	lbls := obj.GetLabels()
	return lbls[ManagedByLabel] == ManagedByValue &&
		lbls[ComponentLabel] == ComponentWorkerd &&
		lbls[NameLabel] != ""
}

// podReachesWorker filters Pod watch events to managed workerd pods whose
// deletion timestamp or init/container statuses changed.
func podReachesWorker() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(e event.CreateEvent) bool { return isManagedWorkerdPod(e.Object) },
		DeleteFunc:  func(e event.DeleteEvent) bool { return isManagedWorkerdPod(e.Object) },
		GenericFunc: func(e event.GenericEvent) bool { return isManagedWorkerdPod(e.Object) },
		UpdateFunc: func(e event.UpdateEvent) bool {
			if !isManagedWorkerdPod(e.ObjectNew) {
				return false
			}
			oldPod, ok1 := e.ObjectOld.(*corev1.Pod)
			newPod, ok2 := e.ObjectNew.(*corev1.Pod)
			if !ok1 || !ok2 {
				return false
			}
			oldDel := oldPod.DeletionTimestamp != nil
			newDel := newPod.DeletionTimestamp != nil
			if oldDel != newDel {
				return true
			}
			return !statusesEqual(oldPod.Status.InitContainerStatuses, newPod.Status.InitContainerStatuses) ||
				!statusesEqual(oldPod.Status.ContainerStatuses, newPod.Status.ContainerStatuses)
		},
	}
}

func statusesEqual(a, b []corev1.ContainerStatus) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		ac, aset := terminatedExit(a[i].State)
		bc, bset := terminatedExit(b[i].State)
		alc, alset := terminatedExit(a[i].LastTerminationState)
		blc, blset := terminatedExit(b[i].LastTerminationState)
		if a[i].Name != b[i].Name ||
			waitingReason(a[i].State) != waitingReason(b[i].State) ||
			ac != bc || aset != bset ||
			alc != blc || alset != blset {
			return false
		}
	}
	return true
}

func waitingReason(s corev1.ContainerState) string {
	if s.Waiting != nil {
		return s.Waiting.Reason
	}
	return ""
}

func terminatedExit(s corev1.ContainerState) (code int32, set bool) {
	if s.Terminated != nil {
		return s.Terminated.ExitCode, true
	}
	return 0, false
}

func podToWorker(_ context.Context, obj ctrlclient.Object) []reconcile.Request {
	pod, ok := obj.(*corev1.Pod)
	if !ok || !isManagedWorkerdPod(pod) {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: pod.Namespace,
		Name:      pod.Labels[NameLabel],
	}}}
}
