//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
)

type probeResult struct {
	Succeeded bool
	ExitCode  int32
	Logs      string
}

type probeOptions struct {
	Labels             map[string]string
	NeverReady         bool
	ActiveDeadlineSecs int64
}

// runProbeJob executes a short-lived busybox script inside a batch/v1 Job
// (restricted PSS, UID/GID 65532, readOnlyRootFilesystem, no SA token). Using
// a Job guarantees the pod carries a controller OwnerReference to the Job, so
// pods carrying Worker or manager labels can never be adopted by a Deployment
// ReplicaSet.
func runProbeJob(t *testing.T, e *testEnv, ns, name, script string, opts probeOptions) probeResult {
	t.Helper()
	ctx := t.Context()
	deadline := opts.ActiveDeadlineSecs
	if deadline <= 0 {
		deadline = 60
	}
	podLabels := map[string]string{"app.kubernetes.io/probe": name}
	for k, v := range opts.Labels {
		podLabels[k] = v
	}
	var readiness *corev1.Probe
	if opts.NeverReady {
		readiness = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				Exec: &corev1.ExecAction{Command: []string{"false"}},
			},
			InitialDelaySeconds: 0,
			PeriodSeconds:       60,
		}
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:          ptr.To[int32](0),
			ActiveDeadlineSeconds: ptr.To(deadline),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: podLabels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptr.To(false),
					EnableServiceLinks:           ptr.To(false),
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   ptr.To(true),
						RunAsUser:      ptr.To[int64](65532),
						RunAsGroup:     ptr.To[int64](65532),
						FSGroup:        ptr.To[int64](65532),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:            "probe",
						Image:           e.cfg.ProbeImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"sh", "-c", script},
						ReadinessProbe:  readiness,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptr.To(false),
							ReadOnlyRootFilesystem:   ptr.To(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
	if err := e.client.Create(ctx, job); err != nil {
		t.Fatalf("creating probe Job %s/%s: %v", ns, name, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		delProp := metav1.DeletePropagationForeground
		_ = e.kube.BatchV1().Jobs(ns).Delete(bgCtx, name, metav1.DeleteOptions{PropagationPolicy: &delProp})
		_ = wait.PollUntilContextTimeout(bgCtx, 500*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			_, err := e.kube.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
			if !apierrors.IsNotFound(err) {
				return false, nil
			}
			pods, perr := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + name})
			return perr == nil && len(pods.Items) == 0, nil
		})
	})

	var doneJob batchv1.Job
	waitTimeout := time.Duration(deadline+45) * time.Second
	err := wait.PollUntilContextTimeout(ctx, time.Second, waitTimeout, true, func(ctx context.Context) (bool, error) {
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &doneJob); err != nil {
			return false, err
		}
		for _, c := range doneJob.Status.Conditions {
			if c.Status == corev1.ConditionTrue && (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("probe Job %s/%s did not complete: %v", ns, name, err)
	}

	pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + name})
	if err != nil {
		t.Fatalf("listing probe Job %s/%s pods: %v", ns, name, err)
	}
	if len(pods.Items) == 0 {
		t.Fatalf("probe Job %s/%s created zero pods", ns, name)
	}
	pod := &pods.Items[0]
	var exitCode int32 = -1
	if len(pod.Status.ContainerStatuses) > 0 && pod.Status.ContainerStatuses[0].State.Terminated != nil {
		exitCode = pod.Status.ContainerStatuses[0].State.Terminated.ExitCode
	}
	stream, err := e.kube.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{Container: "probe"}).Stream(ctx)
	logs := ""
	if err == nil {
		defer func() { _ = stream.Close() }()
		if data, rerr := io.ReadAll(io.LimitReader(stream, 64<<10)); rerr == nil {
			logs = string(data)
		}
	}
	succeeded := false
	for _, c := range doneJob.Status.Conditions {
		if c.Type == batchv1.JobComplete && c.Status == corev1.ConditionTrue {
			succeeded = true
		}
	}
	return probeResult{Succeeded: succeeded, ExitCode: exitCode, Logs: logs}
}

func startDecoyHTTPPod(t *testing.T, e *testEnv, ns, name string) string {
	t.Helper()
	ctx := t.Context()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			Labels:    map[string]string{"app": name},
		},
		Spec: corev1.PodSpec{
			AutomountServiceAccountToken: ptr.To(false),
			EnableServiceLinks:           ptr.To(false),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   ptr.To(true),
				RunAsUser:      ptr.To[int64](65532),
				RunAsGroup:     ptr.To[int64](65532),
				FSGroup:        ptr.To[int64](65532),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            "httpd",
				Image:           e.cfg.ProbeImage,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         []string{"sh", "-c", "echo decoy-ok > /data/index.html && exec httpd -f -p 8080 -h /data"},
				Ports:           []corev1.ContainerPort{{ContainerPort: 8080}},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(false),
					ReadOnlyRootFilesystem:   ptr.To(true),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
			}},
			Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
		},
	}
	if err := e.client.Create(ctx, pod); err != nil {
		t.Fatalf("creating decoy pod %s/%s: %v", ns, name, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.CoreV1().Pods(ns).Delete(bgCtx, name, metav1.DeleteOptions{})
	})
	var podIP string
	err := wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		p, err := e.kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if p.Status.Phase == corev1.PodRunning && p.Status.PodIP != "" {
			podIP = p.Status.PodIP
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("decoy pod %s/%s did not start: %v", ns, name, err)
	}
	return podIP
}

func waitObjectGone(t *testing.T, check func(context.Context) error, desc string, timeout time.Duration) {
	t.Helper()
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		err := check(ctx)
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
	if err != nil {
		t.Fatalf("%s was not garbage-collected: %v", desc, err)
	}
}

func workerHTTPProbeURL(ns, name, path string) string {
	return fmt.Sprintf("http://%s.%s.svc.cluster.local%s", name, ns, path)
}
