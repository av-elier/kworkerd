//go:build e2e

package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const (
	managerSelector = "app.kubernetes.io/name=kworkerd,app.kubernetes.io/component=manager"
	leaseName       = "kworkerd-controller"
)

func loadMatrixEnv(t *testing.T) *testEnv {
	t.Helper()
	e := loadEnv(t)
	if err := validateMatrixConfig(e.cfg); err != nil {
		t.Fatalf("matrix e2e config invalid: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			dumpManagerLogs(t, e, t.Name()+"-failed")
		}
	})
	return e
}

func waitWorkerCondition(t *testing.T, e *testEnv, ns, name, condType, wantStatus, wantReason string, timeout time.Duration) *v1alpha1.Worker {
	t.Helper()
	var w v1alpha1.Worker
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &w); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		st, reason, _ := condStatus(w.Status.Conditions, condType)
		if st != wantStatus {
			return false, nil
		}
		if wantReason != "" && reason != wantReason {
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("Worker %s/%s did not reach %s=%s/%s: %v (conds=%+v)", ns, name, condType, wantStatus, wantReason, err, w.Status.Conditions)
	}
	return &w
}

func waitStoreCondition(t *testing.T, e *testEnv, name, condType, wantStatus, wantReason string, timeout time.Duration) (*v1alpha1.ClusterStore, time.Duration) {
	t.Helper()
	start := time.Now()
	var cs v1alpha1.ClusterStore
	err := wait.PollUntilContextTimeout(t.Context(), 500*time.Millisecond, timeout, true, func(ctx context.Context) (bool, error) {
		if err := e.client.Get(ctx, types.NamespacedName{Name: name}, &cs); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		st, reason, _ := condStatus(cs.Status.Conditions, condType)
		if st != wantStatus {
			return false, nil
		}
		if wantReason != "" && reason != wantReason {
			return false, nil
		}
		return true, nil
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ClusterStore %s did not reach %s=%s/%s within %s: %v (conds=%+v)", name, condType, wantStatus, wantReason, timeout, err, cs.Status.Conditions)
	}
	return &cs, elapsed
}

func createCustomS3Store(t *testing.T, e *testEnv, name string, spec v1alpha1.ClusterStoreSpec) {
	t.Helper()
	cs := &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}
	if err := e.client.Create(t.Context(), cs); err != nil {
		t.Fatalf("creating ClusterStore %s: %v", name, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		_ = e.client.Delete(bgCtx, &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: name}})
		_ = wait.PollUntilContextTimeout(bgCtx, time.Second, 60*time.Second, true, func(ctx context.Context) (bool, error) {
			var got v1alpha1.ClusterStore
			err := e.client.Get(ctx, types.NamespacedName{Name: name}, &got)
			return apierrors.IsNotFound(err), nil
		})
	})
}

func createWorker(t *testing.T, e *testEnv, w *v1alpha1.Worker) {
	t.Helper()
	if err := e.client.Create(t.Context(), w); err != nil {
		t.Fatalf("creating Worker %s/%s: %v", w.Namespace, w.Name, err)
	}
}

func restrictedPodSecurityContext() *corev1.PodSecurityContext {
	return &corev1.PodSecurityContext{
		RunAsNonRoot:   ptr.To(true),
		RunAsUser:      ptr.To[int64](65532),
		RunAsGroup:     ptr.To[int64](65532),
		FSGroup:        ptr.To[int64](65532),
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func restrictedContainerSecurityContext() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptr.To(false),
		ReadOnlyRootFilesystem:   ptr.To(true),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}

func deployStub(t *testing.T, e *testEnv, ns, name string, args []string, ports []corev1.ContainerPort, env []corev1.EnvVar, volumes []corev1.Volume, mounts []corev1.VolumeMount) {
	t.Helper()
	labels := map[string]string{"app": name}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: ptr.To(false),
					EnableServiceLinks:           ptr.To(false),
					SecurityContext:              restrictedPodSecurityContext(),
					Containers: []corev1.Container{{
						Name:            "stub",
						Image:           e.cfg.StubImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args:            args,
						Ports:           ports,
						Env:             env,
						VolumeMounts:    mounts,
						SecurityContext: restrictedContainerSecurityContext(),
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(ports[0].ContainerPort)},
							},
							InitialDelaySeconds: 1,
							PeriodSeconds:       2,
						},
					}},
					Volumes: volumes,
				},
			},
		},
	}
	var svcPorts []corev1.ServicePort
	for _, p := range ports {
		svcPorts = append(svcPorts, corev1.ServicePort{
			Name:       p.Name,
			Port:       p.ContainerPort,
			TargetPort: intstr.FromInt32(p.ContainerPort),
		})
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       corev1.ServiceSpec{Selector: labels, Ports: svcPorts},
	}
	if _, err := e.kube.AppsV1().Deployments(ns).Create(t.Context(), dep, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating stub Deployment %s/%s: %v", ns, name, err)
	}
	if _, err := e.kube.CoreV1().Services(ns).Create(t.Context(), svc, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating stub Service %s/%s: %v", ns, name, err)
	}
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		got, err := e.kube.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return got.Status.ReadyReplicas >= 1, nil
	})
	if err != nil {
		t.Fatalf("stub Deployment %s/%s did not become Ready: %v", ns, name, err)
	}
}

func addManagerEgressNP(t *testing.T, e *testEnv, npName, targetNS, targetApp string, port int32) {
	t.Helper()
	np := &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: managerNamespace,
			Name:      npName,
		},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					"app.kubernetes.io/name":      "kworkerd",
					"app.kubernetes.io/component": "manager",
				},
			},
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeEgress},
			Egress: []netv1.NetworkPolicyEgressRule{{
				To: []netv1.NetworkPolicyPeer{{
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app": targetApp}},
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": targetNS}},
				}},
				Ports: []netv1.NetworkPolicyPort{{
					Protocol: ptr.To(corev1.ProtocolTCP),
					Port:     ptr.To(intstr.FromInt32(port)),
				}},
			}},
		},
	}
	if _, err := e.kube.NetworkingV1().NetworkPolicies(managerNamespace).Create(t.Context(), np, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating additive manager NetworkPolicy %s: %v", npName, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.NetworkingV1().NetworkPolicies(managerNamespace).Delete(bgCtx, npName, metav1.DeleteOptions{})
	})
}

func waitManagerRolloutReady(ctx context.Context, e *testEnv, wantPods int32) error {
	return wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		dep, err := e.kube.AppsV1().Deployments(managerNamespace).Get(ctx, managerDeployment, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if dep.Status.ObservedGeneration < dep.Generation {
			return false, nil
		}
		if dep.Status.UpdatedReplicas != wantPods || dep.Status.ReadyReplicas != wantPods {
			return false, nil
		}
		pods, err := e.kube.CoreV1().Pods(managerNamespace).List(ctx, metav1.ListOptions{LabelSelector: managerSelector})
		if err != nil {
			return false, err
		}
		var ready int32
		for _, p := range pods.Items {
			if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning {
				continue
			}
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					ready++
					break
				}
			}
		}
		if ready != wantPods || int32(len(pods.Items)) != wantPods { // #nosec G115 -- pod count is small (1 or 2) in e2e tests.
			return false, nil
		}
		lease, err := e.kube.CoordinationV1().Leases(managerNamespace).Get(ctx, leaseName, metav1.GetOptions{})
		if err != nil || lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity == "" {
			return false, nil
		}
		return true, nil
	})
}

// sanitizeLogToken keeps only ASCII alphanumerics, '.', '_', and '-' so
// test labels and pod names cannot escape E2E_LOG_DIR.
func sanitizeLogToken(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "empty"
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "empty"
	}
	return out
}

// dumpManagerLogs captures current and --previous logs from every pod matching
// managerSelector before mid-test deletions, image swaps, or teardown (#22).
// It never fails the test if a pod or previous container is already gone.
func dumpManagerLogs(t *testing.T, e *testEnv, label string) {
	t.Helper()
	bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pods, err := e.kube.CoreV1().Pods(managerNamespace).List(bgCtx, metav1.ListOptions{LabelSelector: managerSelector})
	if err != nil {
		t.Logf("dumpManagerLogs(%s): listing manager pods failed: %v", label, err)
		return
	}
	holder := ""
	if lease, lerr := e.kube.CoordinationV1().Leases(managerNamespace).Get(bgCtx, leaseName, metav1.GetOptions{}); lerr == nil && lease.Spec.HolderIdentity != nil {
		holder = *lease.Spec.HolderIdentity
	}
	logDir := strings.TrimSpace(os.Getenv("E2E_LOG_DIR"))
	safeLabel := sanitizeLogToken(label)
	stamp := time.Now().UTC().Format("20060102T150405.000Z")
	if logDir != "" {
		logDir = filepath.Clean(logDir)
		// #nosec G703 -- E2E_LOG_DIR is an operator-controlled e2e output directory.
		if mkErr := os.MkdirAll(logDir, 0o700); mkErr != nil {
			t.Logf("dumpManagerLogs(%s): mkdir %s failed: %v", label, logDir, mkErr)
			logDir = ""
		}
	}
	var root *os.Root
	if logDir != "" {
		var rerr error
		root, rerr = os.OpenRoot(logDir)
		if rerr != nil {
			t.Logf("dumpManagerLogs(%s): open root %s failed: %v", label, logDir, rerr)
		} else {
			defer func() { _ = root.Close() }()
		}
	}

	writeOne := func(podName, containerName string, previous bool) {
		raw, gerr := e.kube.CoreV1().Pods(managerNamespace).GetLogs(podName, &corev1.PodLogOptions{
			Container: containerName,
			Previous:  previous,
		}).DoRaw(bgCtx)
		if gerr != nil {
			if !previous {
				t.Logf("dumpManagerLogs(%s) pod=%s container=%s prev=false err=%v", label, podName, containerName, gerr)
			}
			return
		}
		if previous && len(raw) == 0 {
			return
		}
		mode := "current"
		if previous {
			mode = "previous"
		}
		if root != nil {
			fileName := fmt.Sprintf("%s-%s-%s-%s-%s.log", stamp, safeLabel, sanitizeLogToken(podName), sanitizeLogToken(containerName), mode)
			header := fmt.Sprintf("# label=%s pod=%s container=%s mode=%s leaseHolder=%s capturedAt=%s\n", label, podName, containerName, mode, holder, stamp)
			// #nosec G703 -- confined to E2E_LOG_DIR via os.OpenRoot and sanitized flat filename.
			f, ferr := root.OpenFile(fileName, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if ferr != nil {
				t.Logf("dumpManagerLogs(%s): opening %s failed: %v", label, fileName, ferr)
				return
			}
			_, werr := f.Write(append([]byte(header), raw...))
			cerr := f.Close()
			if werr != nil || cerr != nil {
				t.Logf("dumpManagerLogs(%s): writing %s failed: write=%v close=%v", label, fileName, werr, cerr)
				return
			}
			t.Logf("dumpManagerLogs(%s): saved %s bytes=%d leaseHolder=%s", label, fileName, len(raw), holder)
			return
		}
		const maxInlineLog = 8192
		snippet := string(raw)
		if len(snippet) > maxInlineLog {
			snippet = "...(truncated)\n" + snippet[len(snippet)-maxInlineLog:]
		}
		t.Logf("dumpManagerLogs(%s) pod=%s container=%s mode=%s bytes=%d leaseHolder=%s\n%s", label, podName, containerName, mode, len(raw), holder, snippet)
	}

	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			writeOne(p.Name, c.Name, false)
			writeOne(p.Name, c.Name, true)
		}
	}
}

// snapshotAndRestoreManager captures the full Deployment/kworkerd-controller
// Spec.Template and Spec.Replicas, and restores both with optimistic locking
// in t.Cleanup. Callers MUST register this AFTER ClusterStore/newNamespace so
// LIFO teardown restores the HEAD manager before deleting Workers/namespaces.
func snapshotAndRestoreManager(t *testing.T, e *testEnv) {
	t.Helper()
	orig, err := e.kube.AppsV1().Deployments(managerNamespace).Get(t.Context(), managerDeployment, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("snapshotting manager Deployment: %v", err)
	}
	origTemplate := orig.Spec.Template.DeepCopy()
	origReplicas := ptr.To[int32](1)
	if orig.Spec.Replicas != nil {
		origReplicas = ptr.To(*orig.Spec.Replicas)
	}
	t.Cleanup(func() {
		dumpManagerLogs(t, e, t.Name()+"-cleanup-before-restore")
		bgCtx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cur, gerr := e.kube.AppsV1().Deployments(managerNamespace).Get(bgCtx, managerDeployment, metav1.GetOptions{})
			if gerr != nil {
				return gerr
			}
			cur.Spec.Replicas = ptr.To(*origReplicas)
			cur.Spec.Template = *origTemplate.DeepCopy()
			_, uerr := e.kube.AppsV1().Deployments(managerNamespace).Update(bgCtx, cur, metav1.UpdateOptions{})
			return uerr
		})
		if err != nil {
			t.Errorf("failed restoring manager Deployment: %v", err)
			return
		}
		if err := waitManagerRolloutReady(bgCtx, e, *origReplicas); err != nil {
			t.Errorf("manager Deployment did not become Ready after restore: %v", err)
		}
	})
}

func updateManagerDeployment(t *testing.T, e *testEnv, mutate func(dep *appsv1.Deployment)) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, gerr := e.kube.AppsV1().Deployments(managerNamespace).Get(t.Context(), managerDeployment, metav1.GetOptions{})
		if gerr != nil {
			return gerr
		}
		mutate(cur)
		_, uerr := e.kube.AppsV1().Deployments(managerNamespace).Update(t.Context(), cur, metav1.UpdateOptions{})
		return uerr
	})
	if err != nil {
		t.Fatalf("updating manager Deployment: %v", err)
	}
}

func setContainerEnv(c *corev1.Container, name, value string) {
	for i := range c.Env {
		if c.Env[i].Name == name {
			c.Env[i].Value = value
			c.Env[i].ValueFrom = nil
			return
		}
	}
	c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: value})
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func generateSelfSignedCAAndLeaf(t *testing.T, dnsName string) (caPEM, certPEM, keyPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kworkerd-e2e-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER})
	return caPEM, certPEM, keyPEM
}

func startLongLivedProbePod(t *testing.T, e *testEnv, ns, name string, labels map[string]string) string {
	t.Helper()
	podLabels := map[string]string{"app": name}
	for k, v := range labels {
		podLabels[k] = v
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: podLabels},
		Spec: corev1.PodSpec{
			AutomountServiceAccountToken: ptr.To(false),
			EnableServiceLinks:           ptr.To(false),
			SecurityContext:              restrictedPodSecurityContext(),
			Containers: []corev1.Container{{
				Name:            "probe",
				Image:           e.cfg.ProbeImage,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         []string{"sleep", "300"},
				SecurityContext: restrictedContainerSecurityContext(),
			}},
		},
	}
	if _, err := e.kube.CoreV1().Pods(ns).Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating probe pod %s/%s: %v", ns, name, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.CoreV1().Pods(ns).Delete(bgCtx, name, metav1.DeleteOptions{})
	})
	var podIP string
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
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
		t.Fatalf("probe pod %s/%s did not start: %v", ns, name, err)
	}
	return podIP
}

func TestE2EOCIAndORASBundles(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-oci-store", true)
	ns := e.newNamespace(t, "e2e-oci", true)

	ociRef := pushOCIIndexBundle(t, e)
	orasRef := pushORASBundle(t, e)

	// 1. Multi-layer OCI index (attestation skipped, whiteout old.txt -> 404, asset -> asset-v2, subPath dist).
	wOCI := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "oci-idx"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				OCI: &v1alpha1.WorkerSourceOCI{
					Reference: ociRef,
					SubPath:   ptr.To("dist"),
				},
			},
			Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)},
		},
	}
	createWorker(t, e, wOCI)
	waitWorkerReady(t, e, ns, "oci-idx", 3*time.Minute)

	rootRes := runProbeJob(t, e, ns, "probe-oci-root", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "oci-idx", "/hello")), probeOptions{})
	if !rootRes.Succeeded || !strings.Contains(rootRes.Logs, "oci-index-ok: /hello") {
		t.Fatalf("OCI root probe failed: ok=%v logs=%q", rootRes.Succeeded, rootRes.Logs)
	}
	assetRes := runProbeJob(t, e, ns, "probe-oci-asset", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "oci-idx", "/asset.txt")), probeOptions{})
	if !assetRes.Succeeded || !strings.Contains(assetRes.Logs, "asset-v2") {
		t.Fatalf("OCI asset probe failed: ok=%v logs=%q", assetRes.Succeeded, assetRes.Logs)
	}
	oldRes := runProbeJob(t, e, ns, "probe-oci-old", fmt.Sprintf("code=$(wget -S -T 5 -O /dev/null %q 2>&1 | awk '$1 ~ /^HTTP\\//{c=$2} END{print c}'); echo CODE=$code", workerHTTPProbeURL(ns, "oci-idx", "/old.txt")), probeOptions{})
	if !oldRes.Succeeded || !strings.Contains(oldRes.Logs, "CODE=404") {
		t.Fatalf("expected whiteout /old.txt to return 404, got ok=%v logs=%q", oldRes.Succeeded, oldRes.Logs)
	}

	// 2. ORAS artifact.
	wORAS := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "oras-ok"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: orasRef}},
			Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)},
		},
	}
	createWorker(t, e, wORAS)
	waitWorkerReady(t, e, ns, "oras-ok", 3*time.Minute)
	orasRes := runProbeJob(t, e, ns, "probe-oras", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "oras-ok", "/")), probeOptions{})
	if !orasRes.Succeeded || !strings.Contains(orasRes.Logs, "oras-ok") {
		t.Fatalf("ORAS probe failed: ok=%v logs=%q", orasRes.Succeeded, orasRes.Logs)
	}

	// 3. Broken bundles: stager exit 10/11/12 surface on InputsReady (FleetAvailable=False/StagingFailed).
	badJSON := inlineWorker(ns, "bad-json", "", 1, helloInlineCode)
	badJSON.Spec.Source.Inline.WranglerJSON = ptr.To(`{"compatibility_date": "2026-01-01", "unsupported_key": true}`)
	createWorker(t, e, badJSON)
	waitWorkerCondition(t, e, ns, "bad-json", "InputsReady", "False", "WranglerJsonInvalid", 2*time.Minute)
	waitWorkerCondition(t, e, ns, "bad-json", "FleetAvailable", "False", "StagingFailed", 30*time.Second)

	dupVar := inlineWorker(ns, "dup-var", "", 1, helloInlineCode)
	dupVar.Spec.Source.Inline.WranglerJSON = ptr.To(`{"compatibility_date":"2026-01-01","vars":{"DUP":"1","DUP":"2"}}`)
	createWorker(t, e, dupVar)
	waitWorkerCondition(t, e, ns, "dup-var", "InputsReady", "False", "BindingNameConflict", 2*time.Minute)
	waitWorkerCondition(t, e, ns, "dup-var", "FleetAvailable", "False", "StagingFailed", 30*time.Second)

	collSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "coll-sec"},
		StringData: map[string]string{"api-token": "a", "api_token": "b"},
	}
	if _, err := e.kube.CoreV1().Secrets(ns).Create(ctx, collSec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	collW := inlineWorker(ns, "ss-collide", "", 1, helloInlineCode)
	collW.Spec.Env = &v1alpha1.WorkerEnv{
		SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{{Name: "coll-sec"}},
	}
	createWorker(t, e, collW)
	waitWorkerCondition(t, e, ns, "ss-collide", "InputsReady", "False", "BindingNameConflict", 2*time.Minute)

	bigCode := "export default { fetch() { return new Response(\"" + strings.Repeat("x", 1500) + "\"); } };\n"
	tooLarge := inlineWorker(ns, "too-large", "", 1, bigCode)
	tooLarge.Spec.Runtime.AppDirSizeLimit = ptr.To(intstr.FromString("1Ki"))
	createWorker(t, e, tooLarge)
	waitWorkerCondition(t, e, ns, "too-large", "InputsReady", "False", "BundleTooLarge", 2*time.Minute)
	waitWorkerCondition(t, e, ns, "too-large", "FleetAvailable", "False", "StagingFailed", 30*time.Second)

	// 4. Tampered manifest via stub --mode=bad-digest-registry -> DigestMismatch (21).
	deployStub(t, e, ns, "bad-reg", []string{"--mode=bad-digest-registry", "--listen=:5000"},
		[]corev1.ContainerPort{{Name: "http", ContainerPort: 5000}}, nil, nil, nil)
	badDigestRef := fmt.Sprintf("bad-reg.%s.svc.cluster.local:5000/kcelld/tampered@%s", ns, bogusDigest())
	badDigestW := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-digest"},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: badDigestRef}},
			Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)},
		},
	}
	createWorker(t, e, badDigestW)
	waitWorkerCondition(t, e, ns, "bad-digest", "FleetAvailable", "False", "DigestMismatch", 2*time.Minute)
	t.Log("oci_oras_broken_digest_ok=yes")
}

func TestE2ESecretRotationAndEnvInspection(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-rot-default", true)
	ns := e.newNamespace(t, "e2e-env", true)

	// Canary values are never logged or returned raw; Worker returns SHA-256 hex digests.
	secRefV1 := "canary-sec-" + randomSuffix(t)
	secRefV2 := "canary-sec-" + randomSuffix(t)
	ssV1 := "canary-ss-" + randomSuffix(t)
	ssV2 := "canary-ss-" + randomSuffix(t)

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "env-cm"},
		Data:       map[string]string{"CM_KEY": "cm-val"},
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "env-sec"},
		StringData: map[string]string{"SEC_KEY": secRefV1},
	}
	ssSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "env-ss"},
		StringData: map[string]string{"api-token": ssV1},
	}
	if _, err := e.kube.CoreV1().ConfigMaps(ns).Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.kube.CoreV1().Secrets(ns).Create(ctx, sec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.kube.CoreV1().Secrets(ns).Create(ctx, ssSec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	hashWorkerCode := `async function h(s) {
  const buf = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s));
  return [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, "0")).join("");
}
export default {
  async fetch(_req, env) {
    const ssVal = await env.API_TOKEN.get();
    return Response.json({
      cm: env.CM_KEY,
      lit: env.LIT_KEY,
      secHash: await h(env.SEC_KEY),
      ssHash: await h(ssVal),
    });
  },
};
`
	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "env-w"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{
					Code: hashWorkerCode,
					WranglerJSON: ptr.To(`{
  "compatibility_date": "2026-01-01",
  "secrets_store_secrets": [
    { "binding": "API_TOKEN", "store_id": "default", "secret_name": "api-token" }
  ]
}`),
				},
			},
			Env: &v1alpha1.WorkerEnv{
				Vars: map[string]string{"LIT_KEY": "lit-val"},
				ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{
					{Name: "env-cm"},
					{Name: "absent-opt-cm", Optional: ptr.To(true), Keys: []v1alpha1.KeyMapping{{Key: "missing", As: ptr.To("OPT_CM")}}},
				},
				SecretRefs: []v1alpha1.SecretKeyRef{
					{Name: "env-sec"},
					{Name: "absent-opt-sec", Optional: ptr.To(true), Keys: []v1alpha1.KeyMapping{{Key: "missing", As: ptr.To("OPT_SEC")}}},
				},
				SecretsStoreRefs: []v1alpha1.SecretsStoreKeyRef{
					{Name: "env-ss", Keys: []v1alpha1.SecretsStoreKeyMapping{{Key: "api-token", As: ptr.To("api-token")}}},
				},
			},
			Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)},
		},
	}
	createWorker(t, e, w)
	waitWorkerReady(t, e, ns, "env-w", 3*time.Minute)

	checkHashes := func(label, wantSec, wantSS string) {
		res := runProbeJob(t, e, ns, "probe-env-"+label, fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "env-w", "/")), probeOptions{})
		if !res.Succeeded {
			t.Fatalf("env probe %s failed: rc=%d logs=%q", label, res.ExitCode, res.Logs)
		}
		var body struct {
			CM      string `json:"cm"`
			Lit     string `json:"lit"`
			SecHash string `json:"secHash"`
			SSHash  string `json:"ssHash"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(res.Logs)), &body); err != nil {
			t.Fatalf("parsing env probe %s JSON: %v", label, err)
		}
		if body.CM != "cm-val" || body.Lit != "lit-val" || body.SecHash != sha256Hex(wantSec) || body.SSHash != sha256Hex(wantSS) {
			t.Fatalf("env probe %s mismatch: cm=%q lit=%q secHashMatch=%v ssHashMatch=%v", label, body.CM, body.Lit, body.SecHash == sha256Hex(wantSec), body.SSHash == sha256Hex(wantSS))
		}
	}
	checkHashes("v1", secRefV1, ssV1)

	depBefore, err := e.kube.AppsV1().Deployments(ns).Get(ctx, "env-w", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	revBefore := depBefore.Spec.Template.Annotations["kworkerd.io/reconciled-revision"]

	// Rotate both secretRefs and secretsStoreRefs -> Deployment.Generation MUST increment.
	secGot, err := e.kube.CoreV1().Secrets(ns).Get(ctx, "env-sec", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secGot.Data["SEC_KEY"] = []byte(secRefV2)
	if _, err := e.kube.CoreV1().Secrets(ns).Update(ctx, secGot, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	ssGot, err := e.kube.CoreV1().Secrets(ns).Get(ctx, "env-ss", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ssGot.Data["api-token"] = []byte(ssV2)
	if _, err := e.kube.CoreV1().Secrets(ns).Update(ctx, ssGot, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		dep, err := e.kube.AppsV1().Deployments(ns).Get(ctx, "env-w", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		revAfter := dep.Spec.Template.Annotations["kworkerd.io/reconciled-revision"]
		return dep.Generation > depBefore.Generation &&
			dep.Status.ObservedGeneration >= dep.Generation &&
			revAfter != "" && revAfter != revBefore &&
			dep.Status.Replicas == 1 &&
			dep.Status.UpdatedReplicas == 1 &&
			dep.Status.ReadyReplicas == 1 &&
			dep.Status.AvailableReplicas == 1, nil
	})
	if err != nil {
		t.Fatalf("secretRefs/secretsStoreRefs rotation did not roll Deployment: %v", err)
	}
	// Two separate Secret updates can trigger two back-to-back rollouts; poll briefly for both hashes.
	attempt := 0
	var lastEnvErr string
	if err := wait.PollUntilContextTimeout(ctx, 3*time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		attempt++
		res := runProbeJob(t, e, ns, fmt.Sprintf("probe-env-v2-%d", attempt), fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "env-w", "/")), probeOptions{})
		if !res.Succeeded {
			lastEnvErr = fmt.Sprintf("rc=%d", res.ExitCode)
			return false, nil
		}
		var body struct {
			CM      string `json:"cm"`
			Lit     string `json:"lit"`
			SecHash string `json:"secHash"`
			SSHash  string `json:"ssHash"`
		}
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(res.Logs)), &body); jerr != nil {
			lastEnvErr = jerr.Error()
			return false, nil
		}
		ok := body.CM == "cm-val" && body.Lit == "lit-val" && body.SecHash == sha256Hex(secRefV2) && body.SSHash == sha256Hex(ssV2)
		if !ok {
			lastEnvErr = fmt.Sprintf("cm=%q lit=%q secHashMatch=%v ssHashMatch=%v", body.CM, body.Lit, body.SecHash == sha256Hex(secRefV2), body.SSHash == sha256Hex(ssV2))
		}
		return ok, nil
	}); err != nil {
		t.Fatalf("env probe v2 did not converge to both rotated hashes: %v (%s)", err, lastEnvErr)
	}

	// Test-scoped s3:// rotation (trailing newline stripped by readCredentials):
	// <name>-store-creds kworkerd.io/revision changes, Deployment.Generation unchanged.
	creds := readS3Credentials(t, e)
	rotSecName := "e2e-s3-rot-" + randomSuffix(t)
	rotSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: e.cfg.S3CredsNamespace, Name: rotSecName},
		StringData: map[string]string{
			"AWS_ACCESS_KEY_ID":     creds.accessKey,
			"AWS_SECRET_ACCESS_KEY": creds.secretKey,
		},
	}
	if _, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Create(ctx, rotSec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Delete(bgCtx, rotSecName, metav1.DeleteOptions{})
	})
	rotStoreName := "e2e-s3-rot-store-" + randomSuffix(t)
	createCustomS3Store(t, e, rotStoreName, v1alpha1.ClusterStoreSpec{
		Bucket:   "s3://" + e.cfg.S3Bucket,
		Endpoint: ptr.To(e.cfg.S3Endpoint),
		Region:   ptr.To(e.cfg.S3Region),
		CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{
			Name:      rotSecName,
			Namespace: e.cfg.S3CredsNamespace,
		},
		AllowedNamespaces: &v1alpha1.AllowedNamespaces{From: ptr.To("All")},
	})
	waitStoreReady(t, e, rotStoreName, 2*time.Minute)
	s3W := inlineWorker(ns, "s3-rot-w", rotStoreName, 1, helloInlineCode)
	createWorker(t, e, s3W)
	waitWorkerReady(t, e, ns, "s3-rot-w", 3*time.Minute)

	s3DepBefore, err := e.kube.AppsV1().Deployments(ns).Get(ctx, "s3-rot-w", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := s3DepBefore.Spec.Template.Annotations["kworkerd.io/store-creds-revision"]; exists {
		t.Fatalf("unexpected kworkerd.io/store-creds-revision on s3:// Deployment")
	}
	projBefore, err := e.kube.CoreV1().Secrets(ns).Get(ctx, "s3-rot-w-store-creds", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	projRevBefore := projBefore.Annotations["kworkerd.io/revision"]

	rotGot, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Get(ctx, rotSecName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rotGot.Data["AWS_SECRET_ACCESS_KEY"] = []byte(creds.secretKey + "\n")
	if _, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Update(ctx, rotGot, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		proj, err := e.kube.CoreV1().Secrets(ns).Get(ctx, "s3-rot-w-store-creds", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return proj.Annotations["kworkerd.io/revision"] != "" && proj.Annotations["kworkerd.io/revision"] != projRevBefore, nil
	})
	if err != nil {
		t.Fatalf("s3:// projection revision did not rotate: %v", err)
	}
	s3DepAfter, err := e.kube.AppsV1().Deployments(ns).Get(ctx, "s3-rot-w", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s3DepAfter.Generation != s3DepBefore.Generation {
		t.Fatalf("s3:// rotation unexpectedly changed Deployment.Generation %d -> %d", s3DepBefore.Generation, s3DepAfter.Generation)
	}
	if _, exists := s3DepAfter.Spec.Template.Annotations["kworkerd.io/store-creds-revision"]; exists {
		t.Fatalf("unexpected kworkerd.io/store-creds-revision after s3:// rotation")
	}

	// Kubelet ..data/ symlink layout inspection via readlink only (never reading secret values).
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "dotdata-check"},
		Spec: batchv1.JobSpec{
			BackoffLimit:          ptr.To[int32](0),
			ActiveDeadlineSeconds: ptr.To[int64](60),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptr.To(false),
					EnableServiceLinks:           ptr.To(false),
					SecurityContext:              restrictedPodSecurityContext(),
					Containers: []corev1.Container{{
						Name:            "probe",
						Image:           e.cfg.ProbeImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"sh", "-c", "printf '%s\\n%s\\n%s\\n%s\\n' \"$(readlink /mnt/cm/..data)\" \"$(readlink /mnt/cm/CM_KEY)\" \"$(readlink /mnt/sec/..data)\" \"$(readlink /mnt/sec/SEC_KEY)\""},
						SecurityContext: restrictedContainerSecurityContext(),
						VolumeMounts: []corev1.VolumeMount{
							{Name: "cm", MountPath: "/mnt/cm", ReadOnly: true},
							{Name: "sec", MountPath: "/mnt/sec", ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
						{
							Name: "cm",
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{Name: "env-cm"},
									Items:                []corev1.KeyToPath{{Key: "CM_KEY", Path: "CM_KEY"}},
								},
							},
						},
						{
							Name: "sec",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName:  "env-sec",
									DefaultMode: ptr.To[int32](0o400),
									Items:       []corev1.KeyToPath{{Key: "SEC_KEY", Path: "SEC_KEY"}},
								},
							},
						},
					},
				},
			},
		},
	}
	if err := e.client.Create(ctx, job); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		delProp := metav1.DeletePropagationForeground
		_ = e.kube.BatchV1().Jobs(ns).Delete(bgCtx, job.Name, metav1.DeleteOptions{PropagationPolicy: &delProp})
		_ = wait.PollUntilContextTimeout(bgCtx, 500*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			_, gerr := e.kube.BatchV1().Jobs(ns).Get(ctx, job.Name, metav1.GetOptions{})
			if !apierrors.IsNotFound(gerr) {
				return false, nil
			}
			pods, perr := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job.Name})
			return perr == nil && len(pods.Items) == 0, nil
		})
	})
	var jobFailed bool
	err = wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		got, err := e.kube.BatchV1().Jobs(ns).Get(ctx, job.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		for _, c := range got.Status.Conditions {
			if c.Status == corev1.ConditionTrue && c.Type == batchv1.JobFailed {
				jobFailed = true
				return true, nil
			}
			if c.Status == corev1.ConditionTrue && c.Type == batchv1.JobComplete {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil || jobFailed {
		t.Fatalf("dotdata-check Job did not succeed: failed=%v err=%v", jobFailed, err)
	}
	pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=dotdata-check"})
	if err != nil || len(pods.Items) == 0 {
		t.Fatalf("listing dotdata-check pods: count=%d err=%v", len(pods.Items), err)
	}
	raw, err := e.kube.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{Container: "probe"}).DoRaw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 readlink lines, got %q", string(raw))
	}
	validTS := func(s string) bool { return strings.HasPrefix(s, "..") && s != ".." && s != "..data" }
	if !validTS(lines[0]) || lines[1] != "..data/CM_KEY" || !validTS(lines[2]) || lines[3] != "..data/SEC_KEY" {
		t.Fatalf("unexpected ..data symlink layout: %v", lines)
	}
	t.Log("secret_rotation_and_dotdata_ok=yes")
}

func TestE2EHTTPIngressFromAndDefaultDenyEgress(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-np2-store", true)
	ns := e.newNamespace(t, "e2e-ing", true)
	otherNS := e.newNamespace(t, "e2e-ing-other", true)
	ociRef := pushOCIIndexBundle(t, e)

	// 1. httpIngressFrom: [] -> deny-all on :8787 and Service:80.
	w := inlineWorker(ns, "ing-w", "", 1, helloInlineCode)
	w.Spec.Runtime.NetworkPolicy = &v1alpha1.NetworkPolicy{
		HTTPIngressFrom: []v1alpha1.IngressPeer{},
	}
	createWorker(t, e, w)
	waitWorkerReady(t, e, ns, "ing-w", 3*time.Minute)

	pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s,%s=ing-w,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd),
	})
	if err != nil || len(pods.Items) == 0 || pods.Items[0].Status.PodIP == "" {
		t.Fatalf("listing ing-w pods: count=%d err=%v", len(pods.Items), err)
	}
	podIP := pods.Items[0].Status.PodIP

	denyPod := runProbeJob(t, e, otherNS, "deny-pod", fmt.Sprintf("wget -q -T 3 -O - http://%s:8787/", podIP), probeOptions{})
	denySvc := runProbeJob(t, e, otherNS, "deny-svc", fmt.Sprintf("wget -q -T 3 -O - %q", workerHTTPProbeURL(ns, "ing-w", "/")), probeOptions{})
	if denyPod.Succeeded || denySvc.Succeeded {
		t.Fatalf("httpIngressFrom: [] allowed traffic: pod=%v svc=%v", denyPod.Succeeded, denySvc.Succeeded)
	}

	// 2. podSelector + namespaceSelector.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ing-w"}, &cur); err != nil {
			return err
		}
		cur.Spec.Runtime.NetworkPolicy.HTTPIngressFrom = []v1alpha1.IngressPeer{{
			PodSelector:       &v1alpha1.PeerSelector{MatchLabels: map[string]string{"allow": "yes"}},
			NamespaceSelector: &v1alpha1.PeerSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": ns}},
		}}
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		np, gerr := e.kube.NetworkingV1().NetworkPolicies(ns).Get(ctx, "ing-w-cluster", metav1.GetOptions{})
		if gerr != nil {
			return false, nil
		}
		for _, ing := range np.Spec.Ingress {
			for _, p := range ing.From {
				if p.PodSelector != nil && p.PodSelector.MatchLabels["allow"] == "yes" {
					return true, nil
				}
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("NetworkPolicy/ing-w-cluster did not converge to selector allowlist: %v", err)
	}
	allowMatch := runProbeJob(t, e, ns, "ing-allow", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "ing-w", "/ok")), probeOptions{Labels: map[string]string{"allow": "yes"}})
	blockLbl := runProbeJob(t, e, ns, "ing-block-lbl", fmt.Sprintf("wget -q -T 3 -O - %q", workerHTTPProbeURL(ns, "ing-w", "/")), probeOptions{Labels: map[string]string{"allow": "no"}})
	blockNS := runProbeJob(t, e, otherNS, "ing-block-ns", fmt.Sprintf("wget -q -T 3 -O - %q", workerHTTPProbeURL(ns, "ing-w", "/")), probeOptions{Labels: map[string]string{"allow": "yes"}})
	if !allowMatch.Succeeded || blockLbl.Succeeded || blockNS.Succeeded {
		t.Fatalf("selector allowlist mismatch: allow=%v blockLbl=%v blockNS=%v", allowMatch.Succeeded, blockLbl.Succeeded, blockNS.Succeeded)
	}

	// 3. ipBlock /32 using long-lived restricted busybox pod + remotecommand podExec.
	allowIP := startLongLivedProbePod(t, e, otherNS, "ip-allow-pod", nil)
	startLongLivedProbePod(t, e, otherNS, "ip-block-pod", nil)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ing-w"}, &cur); err != nil {
			return err
		}
		cur.Spec.Runtime.NetworkPolicy.HTTPIngressFrom = []v1alpha1.IngressPeer{{
			IPBlock: &v1alpha1.IPBlock{CIDR: allowIP + "/32"},
		}}
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatal(err)
	}
	var lastIPOut string
	if err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		out, _, perr := podExec(ctx, e, otherNS, "ip-allow-pod", "probe", []string{"sh", "-c", fmt.Sprintf("wget -q -T 3 -O - http://%s:8787/ip", podIP)})
		lastIPOut = out
		return perr == nil && strings.Contains(out, "hello from kworkerd: /ip"), nil
	}); err != nil {
		t.Fatalf("ipBlock /32 allowed pod did not converge: err=%v out=%q", err, lastIPOut)
	}
	if err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		_, _, berr := podExec(ctx, e, otherNS, "ip-block-pod", "probe", []string{"sh", "-c", fmt.Sprintf("wget -q -T 3 -O - http://%s:8787/ip", podIP)})
		return berr != nil, nil
	}); err != nil {
		t.Fatal("ipBlock /32 unexpectedly kept allowing non-matching pod")
	}

	// 4. Test-only default-deny egress namespace (policyTypes: [Egress], TCP 7000 peer egress, 2 replicas).
	denyNS := e.newNamespace(t, "e2e-egress-deny", true)
	egNP := &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: denyNS, Name: "default-deny-egress-with-allows"},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeEgress},
			Egress: []netv1.NetworkPolicyEgressRule{
				{
					To: []netv1.NetworkPolicyPeer{{
						PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}},
						NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
					}},
					Ports: []netv1.NetworkPolicyPort{
						{Protocol: ptr.To(corev1.ProtocolUDP), Port: ptr.To(intstr.FromInt32(53))},
						{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(53))},
					},
				},
				{
					To: []netv1.NetworkPolicyPeer{{
						PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app": "registry"}},
						NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": e.cfg.RegistryNamespace}},
					}},
					Ports: []netv1.NetworkPolicyPort{{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(5000))}},
				},
				{
					To: []netv1.NetworkPolicyPeer{{
						PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app": "rustfs"}},
						NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": e.cfg.S3Namespace}},
					}},
					Ports: []netv1.NetworkPolicyPort{{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(9000))}},
				},
				{
					To: []netv1.NetworkPolicyPeer{{
						PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
							managedByLabel: managedByValue,
							nameLabel:      "oci-eg",
							componentLabel: componentWorkerd,
						}},
					}},
					Ports: []netv1.NetworkPolicyPort{{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(7000))}},
				},
			},
		},
	}
	if _, err := e.kube.NetworkingV1().NetworkPolicies(denyNS).Create(ctx, egNP, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	decoyIP := startDecoyHTTPPod(t, e, otherNS, "eg-decoy")
	egBlock := runProbeJob(t, e, denyNS, "eg-block", fmt.Sprintf("nc -z -w 3 %s 8080", decoyIP), probeOptions{})
	if egBlock.Succeeded {
		t.Fatalf("default-deny egress namespace reached decoy %s:8080", decoyIP)
	}
	wEg := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: denyNS, Name: "oci-eg"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				OCI: &v1alpha1.WorkerSourceOCI{Reference: ociRef, SubPath: ptr.To("dist")},
			},
			Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](2)},
		},
	}
	createWorker(t, e, wEg)
	waitWorkerReady(t, e, denyNS, "oci-eg", 3*time.Minute)
	svcRes := runProbeJob(t, e, otherNS, "eg-svc-ok", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(denyNS, "oci-eg", "/eg")), probeOptions{})
	if !svcRes.Succeeded || !strings.Contains(svcRes.Logs, "oci-index-ok: /eg") {
		t.Fatalf("default-deny egress Worker Service:80 failed: ok=%v logs=%q", svcRes.Succeeded, svcRes.Logs)
	}
	egPods, err := e.kube.CoreV1().Pods(denyNS).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s,%s=oci-eg,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd),
	})
	if err != nil || len(egPods.Items) < 2 {
		t.Fatalf("expected 2 oci-eg pods, got %d (err=%v)", len(egPods.Items), err)
	}
	podRes := runProbeJob(t, e, otherNS, "eg-pod-ok", fmt.Sprintf("wget -q -T 5 -O - http://%s:8787/egp", egPods.Items[0].Status.PodIP), probeOptions{})
	if !podRes.Succeeded || !strings.Contains(podRes.Logs, "oci-index-ok: /egp") {
		t.Fatalf("default-deny egress Worker pod:8787 failed: ok=%v logs=%q", podRes.Succeeded, podRes.Logs)
	}
	t.Log("http_ingress_from_and_default_deny_egress_ok=yes")
}

func TestE2EScaleSuspendHPAAndGitOps(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-scale-store", true)
	ns := e.newNamespace(t, "e2e-scale", true)

	w := inlineWorker(ns, "scale-w", "", 2, helloInlineCode)
	createWorker(t, e, w)
	waitWorkerReady(t, e, ns, "scale-w", 3*time.Minute)

	patchScale := func(reps int32) {
		t.Helper()
		payload := fmt.Sprintf(`{"spec":{"replicas":%d}}`, reps)
		if err := e.client.SubResource("scale").Patch(ctx, &v1alpha1.Worker{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "scale-w"},
		}, ctrlclient.RawPatch(types.MergePatchType, []byte(payload)), ctrlclient.FieldOwner("scaler")); err != nil {
			t.Fatalf("patching /scale to %d: %v", reps, err)
		}
	}

	// 1. Suspend 2 -> 0 -> 2 (PDB absent at 0, restored at 2).
	patchScale(0)
	waitWorkerCondition(t, e, ns, "scale-w", "Ready", "False", "ScaledToZero", 2*time.Minute)
	waitObjectGone(t, func(ctx context.Context) error {
		_, err := e.kube.PolicyV1().PodDisruptionBudgets(ns).Get(ctx, "scale-w", metav1.GetOptions{})
		return err
	}, "PDB/scale-w at replicas=0", 60*time.Second)

	patchScale(2)
	waitWorkerReady(t, e, ns, "scale-w", 3*time.Minute)
	if _, err := e.kube.PolicyV1().PodDisruptionBudgets(ns).Get(ctx, "scale-w", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected PDB/scale-w restored at replicas=2: %v", err)
	}

	// 2. HPA binding /scale (honestly scoped: no metrics-server in stock kind).
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "scale-w-hpa"},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "kworkerd.io/v1alpha1",
				Kind:       "Worker",
				Name:       "scale-w",
			},
			MinReplicas: ptr.To[int32](2),
			MaxReplicas: 4,
			Metrics: []autoscalingv2.MetricSpec{{
				Type: autoscalingv2.ResourceMetricSourceType,
				Resource: &autoscalingv2.ResourceMetricSource{
					Name: corev1.ResourceCPU,
					Target: autoscalingv2.MetricTarget{
						Type:               autoscalingv2.UtilizationMetricType,
						AverageUtilization: ptr.To[int32](50),
					},
				},
			}},
		},
	}
	if _, err := e.kube.AutoscalingV2().HorizontalPodAutoscalers(ns).Create(ctx, hpa, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var gotHPA autoscalingv2.HorizontalPodAutoscaler
	var lastHPAErr error
	err := wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		h, gerr := e.kube.AutoscalingV2().HorizontalPodAutoscalers(ns).Get(ctx, "scale-w-hpa", metav1.GetOptions{})
		if gerr != nil {
			lastHPAErr = gerr
			return false, nil
		}
		gotHPA = *h
		return gotHPA.Status.CurrentReplicas == 2, nil
	})
	if err != nil {
		t.Fatalf("HPA did not bind Worker /scale and report currentReplicas=2: %v (lastErr=%v status=%+v)", err, lastHPAErr, gotHPA.Status)
	}
	t.Logf("hpa_scale_bound=yes currentReplicas=%d conds=%+v", gotHPA.Status.CurrentReplicas, gotHPA.Status.Conditions)
	if err := e.kube.AutoscalingV2().HorizontalPodAutoscalers(ns).Delete(ctx, "scale-w-hpa", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}

	// 3. GitOps SSA: creator sets replicas=2, scaler patches /scale -> 3, flux-test applies omitting replicas.
	ssaObj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "kworkerd.io/v1alpha1",
			"kind":       "Worker",
			"metadata": map[string]any{
				"namespace": ns,
				"name":      "ssa-w",
			},
			"spec": map[string]any{
				"source":  map[string]any{"inline": map[string]any{"code": helloInlineCode}},
				"storage": map[string]any{"deletionPolicy": "Retain"},
				"runtime": map[string]any{"replicas": int64(2)},
			},
		},
	}
	ssaObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "kworkerd.io", Version: "v1alpha1", Kind: "Worker"})
	if err := e.client.Apply(ctx, ctrlclient.ApplyConfigurationFromUnstructured(ssaObj), ctrlclient.FieldOwner("creator"), ctrlclient.ForceOwnership); err != nil {
		t.Fatalf("creator SSA apply failed: %v", err)
	}
	waitWorkerReady(t, e, ns, "ssa-w", 3*time.Minute)
	if err := e.client.SubResource("scale").Patch(ctx, &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "ssa-w"},
	}, ctrlclient.RawPatch(types.MergePatchType, []byte(`{"spec":{"replicas":3}}`)), ctrlclient.FieldOwner("scaler")); err != nil {
		t.Fatalf("scaler /scale patch failed: %v", err)
	}
	fluxObj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "kworkerd.io/v1alpha1",
			"kind":       "Worker",
			"metadata": map[string]any{
				"namespace": ns,
				"name":      "ssa-w",
			},
			"spec": map[string]any{
				"source":  map[string]any{"inline": map[string]any{"code": helloInlineCode}},
				"storage": map[string]any{"deletionPolicy": "Retain"},
			},
		},
	}
	fluxObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "kworkerd.io", Version: "v1alpha1", Kind: "Worker"})
	if err := e.client.Apply(ctx, ctrlclient.ApplyConfigurationFromUnstructured(fluxObj), ctrlclient.FieldOwner("flux-test")); err != nil {
		t.Fatalf("flux-test SSA apply (omitting replicas) failed: %v", err)
	}
	var gotSSA v1alpha1.Worker
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ssa-w"}, &gotSSA); err != nil {
		t.Fatal(err)
	}
	gotReps := int32(-1)
	if gotSSA.Spec.Runtime != nil && gotSSA.Spec.Runtime.Replicas != nil {
		gotReps = *gotSSA.Spec.Runtime.Replicas
	}
	if gotReps != 3 {
		t.Fatalf("GitOps SSA omitting spec.runtime.replicas changed replicas to %d (want 3)", gotReps)
	}
	t.Log("scale_suspend_hpa_ssa_ok=yes")
}

func TestE2EPurgeLifecycleAndErrors(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-purge-store", true)
	ns := e.newNamespace(t, "e2e-purge", true)
	s3 := newS3PortForwardClient(t, e)

	// 1. Purge happy path + prefix jail (w1=0, w10=1, w2=1).
	for _, name := range []string{"w1", "w10", "w2"} {
		key := fmt.Sprintf("%s/%s/sentinel.txt", ns, name)
		if err := s3.putObject(ctx, key, []byte("data-"+name)); err != nil {
			t.Fatal(err)
		}
	}
	w1 := inlineWorker(ns, "w1", "", 1, helloInlineCode)
	w1.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	createWorker(t, e, w1)
	waitWorkerReady(t, e, ns, "w1", 3*time.Minute)

	delBG := metav1.DeletePropagationBackground
	if err := e.client.Delete(ctx, w1, &ctrlclient.DeleteOptions{PropagationPolicy: &delBG}); err != nil {
		t.Fatal(err)
	}
	waitWorkerGone(t, e, ns, "w1", 3*time.Minute)
	for name, want := range map[string]int{"w1": 0, "w10": 1, "w2": 1} {
		keys, err := s3.listPrefix(ctx, fmt.Sprintf("%s/%s/", ns, name))
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) != want {
			t.Fatalf("prefix jail %s/%s/: got %d keys (%v), want %d", ns, name, len(keys), keys, want)
		}
	}

	// 2. Retain survival.
	retKey := fmt.Sprintf("%s/ret1/sentinel.txt", ns)
	if err := s3.putObject(ctx, retKey, []byte("retain")); err != nil {
		t.Fatal(err)
	}
	retW := inlineWorker(ns, "ret1", "", 1, helloInlineCode)
	createWorker(t, e, retW)
	waitWorkerReady(t, e, ns, "ret1", 3*time.Minute)
	if err := e.client.Delete(ctx, retW, &ctrlclient.DeleteOptions{PropagationPolicy: &delBG}); err != nil {
		t.Fatal(err)
	}
	waitWorkerGone(t, e, ns, "ret1", 2*time.Minute)
	retKeys, err := s3.listPrefix(ctx, fmt.Sprintf("%s/ret1/", ns))
	if err != nil || !slices.Contains(retKeys, retKey) {
		t.Fatalf("Retain did not preserve sentinel %q: keys=%v err=%v", retKey, retKeys, err)
	}

	// 3. foregroundDeletion refusal + skip-purge-on-delete escape.
	fgW := inlineWorker(ns, "fg1", "", 1, helloInlineCode)
	fgW.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	createWorker(t, e, fgW)
	waitWorkerReady(t, e, ns, "fg1", 3*time.Minute)
	delFG := metav1.DeletePropagationForeground
	if err := e.client.Delete(ctx, fgW, &ctrlclient.DeleteOptions{PropagationPolicy: &delFG}); err != nil {
		t.Fatal(err)
	}
	waitWorkerCondition(t, e, ns, "fg1", "Ready", "False", "PurgeFailed", 2*time.Minute)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "fg1"}, &cur); err != nil {
			return err
		}
		if cur.Annotations == nil {
			cur.Annotations = map[string]string{}
		}
		cur.Annotations["kworkerd.io/skip-purge-on-delete"] = "true"
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitWorkerGone(t, e, ns, "fg1", 2*time.Minute)

	// 4. CredentialsInvalid refusal + skip escape using separate test-scoped Secret & Store.
	badSecName := "e2e-bad-creds-" + randomSuffix(t)
	badStoreName := "e2e-bad-store-" + randomSuffix(t)
	creds := readS3Credentials(t, e)
	badSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: e.cfg.S3CredsNamespace, Name: badSecName},
		StringData: map[string]string{"AWS_ACCESS_KEY_ID": creds.accessKey, "AWS_SECRET_ACCESS_KEY": creds.secretKey},
	}
	if _, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Create(ctx, badSec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Delete(bgCtx, badSecName, metav1.DeleteOptions{})
	})
	createCustomS3Store(t, e, badStoreName, v1alpha1.ClusterStoreSpec{
		Bucket:   "s3://" + e.cfg.S3Bucket,
		Endpoint: ptr.To(e.cfg.S3Endpoint),
		Region:   ptr.To(e.cfg.S3Region),
		CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{
			Name:      badSecName,
			Namespace: e.cfg.S3CredsNamespace,
		},
		AllowedNamespaces: &v1alpha1.AllowedNamespaces{From: ptr.To("All")},
	})
	waitStoreReady(t, e, badStoreName, 2*time.Minute)
	badW := inlineWorker(ns, "badcred1", badStoreName, 1, helloInlineCode)
	badW.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	createWorker(t, e, badW)
	waitWorkerReady(t, e, ns, "badcred1", 3*time.Minute)

	// Break test-scoped Secret with an undocumented key so purge refuses.
	secGot, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Get(ctx, badSecName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secGot.Data["EXTRA_INVALID_KEY"] = []byte("boom")
	if _, err := e.kube.CoreV1().Secrets(e.cfg.S3CredsNamespace).Update(ctx, secGot, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitStoreCondition(t, e, badStoreName, "BucketReachable", "Unknown", "CredentialsInvalid", 90*time.Second)
	if err := e.client.Delete(ctx, badW, &ctrlclient.DeleteOptions{PropagationPolicy: &delBG}); err != nil {
		t.Fatal(err)
	}
	waitWorkerCondition(t, e, ns, "badcred1", "Ready", "False", "PurgeFailed", 2*time.Minute)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "badcred1"}, &cur); err != nil {
			return err
		}
		if cur.Annotations == nil {
			cur.Annotations = map[string]string{}
		}
		cur.Annotations["kworkerd.io/skip-purge-on-delete"] = "true"
		return e.client.Update(ctx, &cur)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitWorkerGone(t, e, ns, "badcred1", 2*time.Minute)
	t.Log("purge_lifecycle_and_errors_ok=yes")
}

// --- Pass 2: mutating / destructive tests ---

func TestE2ECustomCAAndOTEL(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	ns := e.newNamespace(t, "e2e-ca-otel", true)
	// Register additive manager NP cleanup BEFORE creating ClusterStore so LIFO
	// deletes the store before closing egress.
	addManagerEgressNP(t, e, "e2e-allow-tls-proxy-"+randomSuffix(t), ns, "tls-s3", 9443)

	dnsName := fmt.Sprintf("tls-s3.%s.svc.cluster.local", ns)
	caPEM, certPEM, keyPEM := generateSelfSignedCAAndLeaf(t, dnsName)

	tlsSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "tls-s3-cert"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM},
	}
	if _, err := e.kube.CoreV1().Secrets(ns).Create(ctx, tlsSec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	deployStub(t, e, ns, "tls-s3",
		[]string{"--mode=tls-proxy", "--listen=:9443", "--cert=/tls/tls.crt", "--key=/tls/tls.key", "--upstream=" + e.cfg.S3Endpoint},
		[]corev1.ContainerPort{{Name: "https", ContainerPort: 9443}},
		nil,
		// #nosec G101 -- Kubernetes Secret volume name reference for ephemeral test TLS cert.
		[]corev1.Volume{{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "tls-s3-cert", DefaultMode: ptr.To[int32](0o444)}}}},
		[]corev1.VolumeMount{{Name: "tls", MountPath: "/tls", ReadOnly: true}},
	)

	// Register CA ConfigMap cleanup BEFORE createCustomS3Store so LIFO deletes the store first.
	caCMName := "e2e-tls-ca-" + randomSuffix(t)
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.CoreV1().ConfigMaps(e.cfg.S3CredsNamespace).Delete(bgCtx, caCMName, metav1.DeleteOptions{})
	})

	// Negative control: without caBundleConfigMapRef, self-signed TLS must fail.
	caStoreName := "e2e-tls-store-" + randomSuffix(t)
	createCustomS3Store(t, e, caStoreName, v1alpha1.ClusterStoreSpec{
		Bucket:   "s3://" + e.cfg.S3Bucket,
		Endpoint: ptr.To("https://" + dnsName + ":9443"),
		Region:   ptr.To(e.cfg.S3Region),
		CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{
			Name:      e.cfg.S3CredsSecret,
			Namespace: e.cfg.S3CredsNamespace,
		},
		AllowedNamespaces: &v1alpha1.AllowedNamespaces{From: ptr.To("All")},
	})
	waitStoreCondition(t, e, caStoreName, "BucketReachable", "False", "BucketUnreachable", 90*time.Second)

	// Positive control: mount CA ConfigMap in kworkerd-system; manager & workerd trust it.
	caCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: e.cfg.S3CredsNamespace, Name: caCMName},
		Data:       map[string]string{"ca.crt": string(caPEM)},
	}
	if _, err := e.kube.CoreV1().ConfigMaps(e.cfg.S3CredsNamespace).Create(ctx, caCM, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cs v1alpha1.ClusterStore
		if err := e.client.Get(ctx, types.NamespacedName{Name: caStoreName}, &cs); err != nil {
			return err
		}
		cs.Spec.CABundleConfigMapRef = &v1alpha1.CABundleConfigMapRef{
			Name:      caCMName,
			Namespace: e.cfg.S3CredsNamespace,
		}
		return e.client.Update(ctx, &cs)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitStoreReady(t, e, caStoreName, 2*time.Minute)

	// OTLP collector stub with header secret loaded via secretKeyRef (never argv/logged).
	otlpToken := "otlp-canary-" + randomSuffix(t)
	otlpExpectSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "otlp-expect"},
		StringData: map[string]string{"token": otlpToken},
	}
	otlpHdrSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "otlp-headers"},
		StringData: map[string]string{"headers": "x-e2e-token=" + otlpToken},
	}
	if _, err := e.kube.CoreV1().Secrets(ns).Create(ctx, otlpExpectSec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.kube.CoreV1().Secrets(ns).Create(ctx, otlpHdrSec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	deployStub(t, e, ns, "otlp",
		[]string{"--mode=otlp", "--listen=:4318", "--expect-header-name=x-e2e-token"},
		[]corev1.ContainerPort{{Name: "otlp", ContainerPort: 4318}},
		[]corev1.EnvVar{{
			Name: "E2E_OTLP_EXPECT_HEADER_VALUE",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "otlp-expect"},
					Key:                  "token",
				},
			},
		}},
		nil, nil,
	)

	w := inlineWorker(ns, "ca-otel-w", caStoreName, 1, helloInlineCode)
	w.Spec.Runtime.Telemetry = &v1alpha1.WorkerTelemetry{
		Mode:                 ptr.To("otlp"),
		OTLPEndpoint:         ptr.To(fmt.Sprintf("http://otlp.%s.svc.cluster.local:4318", ns)),
		TracesSampleRatio:    ptr.To("1.0"),
		OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "otlp-headers"},
	}
	createWorker(t, e, w)
	waitWorkerReady(t, e, ns, "ca-otel-w", 3*time.Minute)

	for i := range 3 {
		res := runProbeJob(t, e, ns, fmt.Sprintf("probe-ca-otel-%d", i), fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "ca-otel-w", fmt.Sprintf("/t/%d", i))), probeOptions{})
		if !res.Succeeded || !strings.Contains(res.Logs, "hello from kworkerd:") {
			t.Fatalf("custom-CA+OTEL Worker probe %d failed: ok=%v logs=%q", i, res.Succeeded, res.Logs)
		}
	}
	otlpPort := openServicePortForward(t, e, ns, "otlp", 4318)
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 60*time.Second, true, func(ctx context.Context) (bool, error) {
		st, body, gerr := httpGetLocal(ctx, fmt.Sprintf("http://127.0.0.1:%d/status", otlpPort), 5*time.Second)
		if gerr != nil || st != http.StatusOK {
			return false, nil
		}
		var out struct {
			Posts       int64 `json:"posts"`
			HeaderMatch bool  `json:"headerMatch"`
		}
		if json.Unmarshal([]byte(body), &out) != nil {
			return false, nil
		}
		return out.Posts >= 1 && out.HeaderMatch, nil
	})
	if err != nil {
		t.Fatalf("OTLP stub did not receive matching authenticated POSTs: %v", err)
	}
	t.Log("custom_ca_and_otel_ok=yes")
}

func TestE2ESilentStoreLatencyBound(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	ns := e.newNamespace(t, "e2e-tarpit", true)
	addManagerEgressNP(t, e, "e2e-allow-tarpit-"+randomSuffix(t), ns, "tarpit", 9000)

	deployStub(t, e, ns, "tarpit",
		[]string{"--mode=tarpit", "--listen=:9000", "--status-listen=:9001"},
		[]corev1.ContainerPort{
			{Name: "s3", ContainerPort: 9000},
			{Name: "status", ContainerPort: 9001},
		},
		nil, nil, nil,
	)
	storeName := "e2e-tarpit-store-" + randomSuffix(t)
	start := time.Now()
	createCustomS3Store(t, e, storeName, v1alpha1.ClusterStoreSpec{
		Bucket:   "s3://" + e.cfg.S3Bucket,
		Endpoint: ptr.To(fmt.Sprintf("http://tarpit.%s.svc.cluster.local:9000", ns)),
		Region:   ptr.To(e.cfg.S3Region),
		CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{
			Name:      e.cfg.S3CredsSecret,
			Namespace: e.cfg.S3CredsNamespace,
		},
		AllowedNamespaces: &v1alpha1.AllowedNamespaces{From: ptr.To("All")},
	})
	_, _ = waitStoreCondition(t, e, storeName, "BucketReachable", "False", "BucketUnreachable", 25*time.Second)
	elapsed := time.Since(start)
	if elapsed < 4*time.Second || elapsed > 20*time.Second {
		t.Fatalf("silent-store latency bound violated: elapsed=%s (want 4s..20s)", elapsed)
	}
	stPort := openServicePortForward(t, e, ns, "tarpit", 9001)
	code, body, err := httpGetLocal(ctx, fmt.Sprintf("http://127.0.0.1:%d/status", stPort), 5*time.Second)
	if err != nil || code != http.StatusOK {
		t.Fatalf("tarpit /status failed: code=%d err=%v", code, err)
	}
	var st struct {
		Accepted int64 `json:"accepted"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Accepted < 1 {
		t.Fatalf("tarpit did not receive probe connection (possible broken NP): body=%q err=%v", body, err)
	}
	t.Logf("silent_store_bound_ok=yes elapsed=%s accepted=%d", elapsed.Round(100*time.Millisecond), st.Accepted)
}

func TestE2EPurgeJobFailedAndRetry(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-pf-store", true)
	ns := e.newNamespace(t, "e2e-pf", true)
	s3 := newS3PortForwardClient(t, e)
	prefix := fmt.Sprintf("%s/pf1/", ns)
	if err := s3.putObject(ctx, prefix+"a.txt", []byte("alpha")); err != nil {
		t.Fatal(err)
	}
	w := inlineWorker(ns, "pf1", "", 1, helloInlineCode)
	w.Spec.Storage.DeletionPolicy = ptr.To("Purge")
	createWorker(t, e, w)
	waitWorkerReady(t, e, ns, "pf1", 3*time.Minute)

	restoreRustFS := func(bgCtx context.Context) {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			d, gerr := e.kube.AppsV1().Deployments(e.cfg.S3Namespace).Get(bgCtx, "rustfs", metav1.GetOptions{})
			if gerr != nil {
				return gerr
			}
			d.Spec.Replicas = ptr.To[int32](1)
			_, uerr := e.kube.AppsV1().Deployments(e.cfg.S3Namespace).Update(bgCtx, d, metav1.UpdateOptions{})
			return uerr
		})
		if err != nil {
			t.Errorf("restoring rustfs replicas=1: %v", err)
			return
		}
		_ = wait.PollUntilContextTimeout(bgCtx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
			d, gerr := e.kube.AppsV1().Deployments(e.cfg.S3Namespace).Get(ctx, "rustfs", metav1.GetOptions{})
			return gerr == nil && d.Status.ReadyReplicas >= 1, nil
		})
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		d, gerr := e.kube.AppsV1().Deployments(e.cfg.S3Namespace).Get(ctx, "rustfs", metav1.GetOptions{})
		if gerr != nil {
			return gerr
		}
		d.Spec.Replicas = ptr.To[int32](0)
		_, uerr := e.kube.AppsV1().Deployments(e.cfg.S3Namespace).Update(ctx, d, metav1.UpdateOptions{})
		return uerr
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		restoreRustFS(bgCtx)
		if err := ensureBucketCtx(bgCtx, e); err != nil {
			t.Errorf("recreating S3 bucket after rustfs restore: %v", err)
		}
	})

	if err := wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		pods, perr := e.kube.CoreV1().Pods(e.cfg.S3Namespace).List(ctx, metav1.ListOptions{LabelSelector: "app=rustfs"})
		return perr == nil && len(pods.Items) == 0, nil
	}); err != nil {
		t.Fatalf("rustfs pods did not terminate after scale-to-0: %v", err)
	}

	delBG := metav1.DeletePropagationBackground
	if err := e.client.Delete(ctx, w, &ctrlclient.DeleteOptions{PropagationPolicy: &delBG}); err != nil {
		t.Fatal(err)
	}
	waitWorkerCondition(t, e, ns, "pf1", "Ready", "False", "PurgeFailed", 360*time.Second)

	// Restore RustFS, recreate bucket, and repopulate objects (emptyDir wiped on scale-to-0).
	restoreRustFS(ctx)
	s3After := newS3PortForwardClient(t, e)
	if err := s3After.ensureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s3After.putObject(ctx, prefix+"a.txt", []byte("alpha-retry")); err != nil {
		t.Fatal(err)
	}
	jobs, err := e.kube.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{LabelSelector: nameLabel + "=pf1"})
	if err != nil || len(jobs.Items) == 0 {
		t.Fatalf("expected failed purge Job for pf1: count=%d err=%v", len(jobs.Items), err)
	}
	for i := range jobs.Items {
		delFG := metav1.DeletePropagationForeground
		if err := e.kube.BatchV1().Jobs(ns).Delete(ctx, jobs.Items[i].Name, metav1.DeleteOptions{PropagationPolicy: &delFG}); err != nil {
			t.Fatal(err)
		}
	}
	waitWorkerGone(t, e, ns, "pf1", 3*time.Minute)
	keys, err := s3After.listPrefix(ctx, prefix)
	if err != nil || len(keys) != 0 {
		t.Fatalf("expected 0 objects after purge retry, got %v (err=%v)", keys, err)
	}
	t.Log("purge_job_failed_and_retry_ok=yes")
}

func TestE2ELeaderFailoverDuringReconcile(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-ha-store", true)
	ns := e.newNamespace(t, "e2e-ha", true)
	snapshotAndRestoreManager(t, e)

	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		dep.Spec.Replicas = ptr.To[int32](2)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatalf("manager did not reach 2 Ready pods: %v", err)
	}
	lease, err := e.kube.CoordinationV1().Leases(managerNamespace).Get(ctx, leaseName, metav1.GetOptions{})
	if err != nil || lease.Spec.HolderIdentity == nil {
		t.Fatalf("reading Lease: %v", err)
	}
	oldHolder := *lease.Spec.HolderIdentity
	pods, err := e.kube.CoreV1().Pods(managerNamespace).List(ctx, metav1.ListOptions{LabelSelector: managerSelector})
	if err != nil || len(pods.Items) != 2 {
		t.Fatalf("expected 2 manager pods, got %d (err=%v)", len(pods.Items), err)
	}
	var leaderPod, standbyPod string
	for _, p := range pods.Items {
		if oldHolder == p.Name || strings.HasPrefix(oldHolder, p.Name+"_") {
			leaderPod = p.Name
		} else {
			standbyPod = p.Name
		}
	}
	if leaderPod == "" || standbyPod == "" {
		t.Fatalf("could not match Lease holder %q to 2 pods: %s, %s", oldHolder, pods.Items[0].Name, pods.Items[1].Name)
	}

	w := inlineWorker(ns, "ha-w", "", 1, helloInlineCode)
	createWorker(t, e, w)
	dumpManagerLogs(t, e, "ha-before-leader-delete")
	if err := e.kube.CoreV1().Pods(managerNamespace).Delete(ctx, leaderPod, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	// With LeaderElectionReleaseOnCancel: true, the deleted leader releases
	// the Lease on SIGTERM, so either the pre-existing standby pod or the
	// ReplicaSet's replacement pod may win the immediate election.
	var newHolder string
	err = wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		l, gerr := e.kube.CoordinationV1().Leases(managerNamespace).Get(ctx, leaseName, metav1.GetOptions{})
		if gerr != nil || l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity == "" {
			return false, nil
		}
		h := *l.Spec.HolderIdentity
		if h == oldHolder || h == leaderPod || strings.HasPrefix(h, leaderPod+"_") {
			return false, nil
		}
		curPods, lerr := e.kube.CoreV1().Pods(managerNamespace).List(ctx, metav1.ListOptions{LabelSelector: managerSelector})
		if lerr != nil {
			return false, nil
		}
		for _, p := range curPods.Items {
			if p.DeletionTimestamp == nil && (h == p.Name || strings.HasPrefix(h, p.Name+"_")) {
				newHolder = h
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("no surviving/replacement manager pod acquired Lease after deleting %s (old=%s, standby=%s): %v", leaderPod, oldHolder, standbyPod, err)
	}
	waitWorkerReady(t, e, ns, "ha-w", 3*time.Minute)
	res := runProbeJob(t, e, ns, "probe-ha", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "ha-w", "/ha")), probeOptions{})
	if !res.Succeeded || !strings.Contains(res.Logs, "hello from kworkerd: /ha") {
		t.Fatalf("HA failover Worker HTTP probe failed: ok=%v logs=%q", res.Succeeded, res.Logs)
	}
	t.Logf("leader_failover_ok=yes old=%s standby=%s new=%s", leaderPod, standbyPod, newHolder)
}

func TestE2EWorkerdUpgradeAndDOContinuity(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-wkd-store", true)
	ns := e.newNamespace(t, "e2e-wkd", true)
	snapshotAndRestoreManager(t, e)

	doCode := `import { DurableObject } from "cloudflare:workers";

export class Counter extends DurableObject {
  async increment() {
    const next = ((await this.ctx.storage.get("n")) ?? 0) + 1;
    await this.ctx.storage.put("n", next);
    return next;
  }
}

export default {
  async fetch(_req, env) {
    const stub = env.COUNTER.get(env.COUNTER.idFromName("global"));
    const count = await stub.increment();
    return Response.json({ count });
  },
};
`
	doWrangler := `{
  "compatibility_date": "2026-01-01",
  "durable_objects": {
    "bindings": [
      { "name": "COUNTER", "class_name": "Counter" }
    ]
  },
  "migrations": [
    { "tag": "v1", "new_sqlite_classes": ["Counter"] }
  ]
}`
	w := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "do-w"},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{Code: doCode, WranglerJSON: ptr.To(doWrangler)},
			},
			Storage: &v1alpha1.WorkerStorage{DeletionPolicy: ptr.To("Retain")},
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](2)},
		},
	}
	createWorker(t, e, w)
	waitWorkerReady(t, e, ns, "do-w", 3*time.Minute)

	fetchCount := func(label string) int {
		res := runProbeJob(t, e, ns, "probe-do-"+label, fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "do-w", "/")), probeOptions{})
		if !res.Succeeded {
			t.Fatalf("DO probe %s failed: rc=%d logs=%q", label, res.ExitCode, res.Logs)
		}
		var body struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(res.Logs)), &body); err != nil {
			t.Fatalf("parsing DO count %s: %v (%q)", label, err, res.Logs)
		}
		return body.Count
	}
	if c1 := fetchCount("1"); c1 != 1 {
		t.Fatalf("DO count #1 = %d, want 1", c1)
	}
	if c2 := fetchCount("2"); c2 != 2 {
		t.Fatalf("DO count #2 = %d, want 2", c2)
	}
	ckBefore, err := e.kube.CoreV1().Secrets(ns).Get(ctx, "do-w-cluster-key", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	dumpManagerLogs(t, e, "workerd-before-v2-swap")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		setContainerEnv(&dep.Spec.Template.Spec.Containers[0], "WORKERD_IMAGE", e.cfg.WorkerdV2Image)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}

	workerSel := fmt.Sprintf("%s=%s,%s=do-w,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd)
	err = wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		var cur v1alpha1.Worker
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "do-w"}, &cur); err != nil {
			return false, err
		}
		if cur.Status.ReconciledRevision == nil || cur.Status.ReconciledRevision.WorkerdImage == nil || *cur.Status.ReconciledRevision.WorkerdImage != e.cfg.WorkerdV2Image {
			return false, nil
		}
		st, _, _ := condStatus(cur.Status.Conditions, "FleetAvailable")
		if st != "True" {
			return false, nil
		}
		dep, err := e.kube.AppsV1().Deployments(ns).Get(ctx, "do-w", metav1.GetOptions{})
		if err != nil || dep.Status.UpdatedReplicas != 2 || dep.Status.ReadyReplicas != 2 {
			return false, nil
		}
		pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: workerSel})
		if err != nil || len(pods.Items) != 2 {
			return false, nil
		}
		for _, p := range pods.Items {
			found := false
			for _, c := range p.Spec.Containers {
				if c.Name == "workerd" && c.Image == e.cfg.WorkerdV2Image {
					found = true
				}
			}
			if !found {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("DO Worker did not converge to workerd-v2: %v", err)
	}
	ckAfter, err := e.kube.CoreV1().Secrets(ns).Get(ctx, "do-w-cluster-key", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ckAfter.UID != ckBefore.UID || ckAfter.ResourceVersion != ckBefore.ResourceVersion {
		t.Fatalf("cluster-key changed across workerd rollout: uid=%s->%s rv=%s->%s", ckBefore.UID, ckAfter.UID, ckBefore.ResourceVersion, ckAfter.ResourceVersion)
	}
	if c3 := fetchCount("3"); c3 != 3 {
		t.Fatalf("DO count #3 after rollout = %d, want 3", c3)
	}
	t.Log("workerd_upgrade_do_continuity_ok=yes")
}

func TestE2EStagerMismatchAndImagePullBackOff(t *testing.T) {
	e := loadMatrixEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-stg-store", true)
	ns := e.newNamespace(t, "e2e-stg", true)
	snapshotAndRestoreManager(t, e)

	okW := inlineWorker(ns, "ok-stg", "", 1, helloInlineCode)
	createWorker(t, e, okW)
	waitWorkerReady(t, e, ns, "ok-stg", 3*time.Minute)

	// (a) Stager contract mismatch (v0.2.0 / 35b8903 = ContractVersion 5 vs HEAD = 6).
	if e.cfg.StagerMismatchImage != "" {
		dumpManagerLogs(t, e, "stager-before-mismatch-swap")
		updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
			setContainerEnv(&dep.Spec.Template.Spec.Containers[0], "STAGER_IMAGE", e.cfg.StagerMismatchImage)
		})
		if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
			t.Fatal(err)
		}
		badW := inlineWorker(ns, "bad-stg", "", 1, helloInlineCode)
		createWorker(t, e, badW)
		waitWorkerCondition(t, e, ns, "bad-stg", "FleetAvailable", "False", "StagerContractMismatch", 2*time.Minute)
		waitWorkerCondition(t, e, ns, "ok-stg", "FleetAvailable", "False", "StagerContractMismatch", 2*time.Minute)
		res := runProbeJob(t, e, ns, "probe-ok-stg", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "ok-stg", "/still-up")), probeOptions{})
		if !res.Succeeded || !strings.Contains(res.Logs, "hello from kworkerd: /still-up") {
			t.Fatalf("healthy Worker stopped serving during StagerContractMismatch: ok=%v logs=%q", res.Succeeded, res.Logs)
		}
	} else {
		t.Log("stager_mismatch_subtest=skipped (E2E_STAGER_MISMATCH_IMAGE unset; PREV_COMMIT absent)")
	}

	// (b) Full kubelet ImagePullBackOff against plain-HTTP in-cluster registry:2.
	unpullable := fmt.Sprintf("%s/no-such-stager@sha256:%s", e.cfg.RegistryHost, strings.Repeat("0", 64))
	dumpManagerLogs(t, e, "stager-before-unpullable-swap")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		setContainerEnv(&dep.Spec.Template.Spec.Containers[0], "STAGER_IMAGE", unpullable)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}
	pullW := inlineWorker(ns, "pull-stg", "", 1, helloInlineCode)
	createWorker(t, e, pullW)
	waitWorkerCondition(t, e, ns, "pull-stg", "FleetAvailable", "False", "ImagePullBackOff", 3*time.Minute)

	pullSel := fmt.Sprintf("%s=%s,%s=pull-stg,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd)
	var pullPodName string
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: pullSel})
		if err != nil {
			return false, err
		}
		for _, p := range pods.Items {
			for _, ics := range p.Status.InitContainerStatuses {
				if ics.Name == "stage" && ics.State.Waiting != nil && ics.State.Waiting.Reason == "ImagePullBackOff" && ics.Image == unpullable {
					pullPodName = p.Name
					return true, nil
				}
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("stage initContainer did not enter ImagePullBackOff on %s: %v", unpullable, err)
	}
	events, err := e.kube.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.name=" + pullPodName})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events.Items {
		if ev.Reason != "Failed" {
			continue
		}
		low := strings.ToLower(ev.Message)
		for _, bad := range []string{"http response to https client", "x509", "tls", "no such host"} {
			if strings.Contains(low, bad) {
				t.Fatalf("unexpected containerd transport/DNS error (hosts.toml broken): %q", ev.Message)
			}
		}
	}
	t.Log("stager_mismatch_and_image_pull_backoff_ok=yes")
}

func TestE2EManagerUpgradeFromPrev(t *testing.T) {
	e := loadMatrixEnv(t)
	if e.cfg.ManagerPrevImage == "" || e.cfg.StagerPrevImage == "" {
		t.Skip("E2E_MANAGER_PREV_IMAGE/E2E_STAGER_PREV_IMAGE unset (PREV_COMMIT absent in git history; ensure fetch-depth: 0 or set PREV_COMMIT)")
	}
	ctx := t.Context()

	createS3Store(t, e, "e2e-upg-store", true)
	ns := e.newNamespace(t, "e2e-upg", true)
	// Registered AFTER ClusterStore/newNamespace so LIFO restores HEAD manager
	// before deleting Workers carrying PurgeFinalizer.
	snapshotAndRestoreManager(t, e)

	upgA := inlineWorker(ns, "upg-a", "", 1, helloInlineCode)
	createWorker(t, e, upgA)
	waitWorkerReady(t, e, ns, "upg-a", 3*time.Minute)

	dumpManagerLogs(t, e, "upgrade-before-prev-swap")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		c.Image = e.cfg.ManagerPrevImage
		setContainerEnv(c, "STAGER_IMAGE", e.cfg.StagerPrevImage)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}
	resA1 := runProbeJob(t, e, ns, "probe-upg-a1", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "upg-a", "/prev")), probeOptions{})
	if !resA1.Succeeded || !strings.Contains(resA1.Logs, "hello from kworkerd: /prev") {
		t.Fatalf("upg-a failed under v0.3.0 (b022f81) manager: ok=%v logs=%q", resA1.Succeeded, resA1.Logs)
	}
	upgB := inlineWorker(ns, "upg-b", "", 1, helloInlineCode)
	createWorker(t, e, upgB)
	waitWorkerReady(t, e, ns, "upg-b", 3*time.Minute)

	// Upgrade manager + stager back to HEAD (ContractVersion 6 -> 6; storeUID pinning).
	dumpManagerLogs(t, e, "upgrade-before-head-swap")
	updateManagerDeployment(t, e, func(dep *appsv1.Deployment) {
		c := &dep.Spec.Template.Spec.Containers[0]
		c.Image = e.cfg.ManagerImage
		setContainerEnv(c, "STAGER_IMAGE", e.cfg.StagerImage)
	})
	if err := waitManagerRolloutReady(ctx, e, 2); err != nil {
		t.Fatal(err)
	}
	// Wait for both Deployments to actually roll onto HEAD stagerImage (not stale phase=Ready).
	for _, wName := range []string{"upg-a", "upg-b"} {
		if err := wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
			dep, derr := e.kube.AppsV1().Deployments(ns).Get(ctx, wName, metav1.GetOptions{})
			if derr != nil {
				return false, nil
			}
			if dep.Status.ObservedGeneration < dep.Generation || dep.Status.UpdatedReplicas != 1 || dep.Status.ReadyReplicas != 1 {
				return false, nil
			}
			for _, ic := range dep.Spec.Template.Spec.InitContainers {
				if ic.Name == "stage" && ic.Image == e.cfg.StagerImage {
					return true, nil
				}
			}
			return false, nil
		}); err != nil {
			t.Fatalf("Deployment %s/%s did not converge to HEAD stager image %s: %v", ns, wName, e.cfg.StagerImage, err)
		}
	}
	waitWorkerReady(t, e, ns, "upg-a", 3*time.Minute)
	waitWorkerReady(t, e, ns, "upg-b", 3*time.Minute)
	resA2 := runProbeJob(t, e, ns, "probe-upg-a2", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "upg-a", "/head")), probeOptions{})
	resB2 := runProbeJob(t, e, ns, "probe-upg-b2", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "upg-b", "/head")), probeOptions{})
	if !resA2.Succeeded || !resB2.Succeeded {
		t.Fatalf("post-upgrade probes failed: a=%v b=%v", resA2.Succeeded, resB2.Succeeded)
	}
	t.Log("manager_upgrade_v0_3_0_to_head_ok=yes")
}

func TestE2EWorkerdCrashLoop(t *testing.T) {
	e := loadMatrixEnv(t)
	createS3Store(t, e, "e2e-crash-store", true)
	ns := e.newNamespace(t, "e2e-crash", true)

	broken := inlineWorker(ns, "crash-wk", "", 1, `import { missing } from "./does-not-exist.js";
export default { fetch() { return new Response(missing); } };
`)
	createWorker(t, e, broken)

	waitWorkerCondition(t, e, ns, "crash-wk", "FleetAvailable", "False", "WorkerdCrashLoop", 2*time.Minute)
	waitWorkerCondition(t, e, ns, "crash-wk", "Ready", "False", "WorkerdCrashLoop", 30*time.Second)
	waitWorkerCondition(t, e, ns, "crash-wk", "InputsReady", "True", "", 30*time.Second)

	var got v1alpha1.Worker
	if err := e.client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "crash-wk"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase == nil || *got.Status.Phase != "Degraded" {
		t.Fatalf("status.phase = %v, want Degraded", got.Status.Phase)
	}
	t.Log("workerd_crashloop_ok=yes")
}

func TestE2EGCSRequiresCloudAccount(t *testing.T) {
	t.Skip("gs:// e2e requires a real GCS cloud account (roadmap R2: fake-gcs-server routes paths real GCS refuses); carried to 9.4")
}
