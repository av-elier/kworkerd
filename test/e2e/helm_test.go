//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// helmReleaseNamespace is the release namespace of the chart install; the
// dedicated kind-e2e-helm cluster is booted with --skip-manager, so this test
// installs the CRDs and the manager itself through the chart.
const helmReleaseNamespace = "kworkerd-helm"

// runHelm invokes the helm binary (HELM_CMD or "helm") with the isolated e2e
// kubeconfig and fails the test on any non-zero exit.
func runHelm(t *testing.T, e *testEnv, args ...string) string {
	t.Helper()
	helmCmd := strings.TrimSpace(os.Getenv("HELM_CMD"))
	if helmCmd == "" {
		helmCmd = "helm"
	}
	full := make([]string, 0, len(args)+2)
	full = append(full, "--kubeconfig", e.cfg.Kubeconfig)
	full = append(full, args...)
	// #nosec G204 G702 -- e2e helper invokes the operator-chosen helm binary (HELM_CMD) with the validated isolated kubeconfig and fixed chart paths.
	cmd := exec.CommandContext(t.Context(), helmCmd, full...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helm %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// splitDigestRef splits a digest-pinned image reference
// (repository@sha256:...) into the repository and the digest of the chart's
// image.* values.
func splitDigestRef(t *testing.T, ref string) (repository, digest string) {
	t.Helper()
	i := strings.LastIndex(ref, "@")
	if i <= 0 || i >= len(ref)-1 {
		t.Fatalf("image reference %q is not digest-pinned (want repository@sha256:...)", ref)
	}
	return ref[:i], ref[i+1:]
}

// crdClient returns the apiextensions clientset for CRD reads (the
// kubernetes clientset does not serve the apiextensions API).
func crdClient(t *testing.T, e *testEnv) apiextensionsclientset.Interface {
	t.Helper()
	c, err := apiextensionsclientset.NewForConfig(e.restConfig)
	if err != nil {
		t.Fatalf("creating the apiextensions clientset: %v", err)
	}
	return c
}

// waitCRDEstablished polls until the CRD reports the Established condition.
func waitCRDEstablished(t *testing.T, e *testEnv, name string, timeout time.Duration) {
	t.Helper()
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		crd, err := crdClient(t, e).ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		for _, c := range crd.Status.Conditions {
			if c.Type == "Established" && c.Status == "True" {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("CRD %s did not become Established within %s: %v", name, timeout, err)
	}
}

// TestE2EHelmInstallAndUpgrade runs on the dedicated kind-e2e-helm cluster
// booted with --skip-manager (no CRDs, no manager installed): it installs the
// official chart with the small-cluster profile, proves a Worker serves
// through the chart-installed manager, upgrades to the HA profile with the
// manager NetworkPolicy, the metrics Service, and the controller
// ValidatingAdmissionPolicy, and proves helm uninstall keeps the CRDs
// (helm.sh/resource-policy: keep) and the custom resources.
func TestE2EHelmInstallAndUpgrade(t *testing.T) {
	e := loadEnv(t)
	ctx := t.Context()

	root := repoRoot(t)
	chartDir := filepath.Join(root, "charts", "kworkerd")

	mgrRepo, mgrDigest := splitDigestRef(t, e.cfg.ManagerImage)
	stgRepo, stgDigest := splitDigestRef(t, e.cfg.StagerImage)
	wkdRepo, wkdDigest := splitDigestRef(t, e.cfg.WorkerdImage)
	imageSets := []string{
		"--set", "image.manager.repository=" + mgrRepo,
		"--set", "image.manager.digest=" + mgrDigest,
		"--set", "image.stager.repository=" + stgRepo,
		"--set", "image.stager.digest=" + stgDigest,
		"--set", "image.workerd.repository=" + wkdRepo,
		"--set", "image.workerd.digest=" + wkdDigest,
		"--set", "credentialsSecretNamespace=" + e.cfg.S3CredsNamespace,
		"--set", "allowHttpBucketEndpoints=true",
		"--set", "storeProbeInterval=5s",
	}

	// Install the small-cluster profile: one manager replica, no PDB.
	installArgs := []string{
		"install", "kworkerd", chartDir,
		"-n", helmReleaseNamespace, "--create-namespace",
		"-f", filepath.Join(chartDir, "values-small-cluster.yaml"),
	}
	installArgs = append(installArgs, imageSets...)
	installArgs = append(installArgs, "--wait", "--timeout", "180s")
	runHelm(t, e, installArgs...)

	// Deployment replicas 1, zero PDBs, CRDs established.
	dep, err := e.kube.AppsV1().Deployments(helmReleaseNamespace).Get(ctx, "kworkerd-controller", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting the helm manager Deployment: %v", err)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 1 {
		t.Fatalf("helm manager Deployment replicas = %v, want 1", dep.Spec.Replicas)
	}
	pdbs, err := e.kube.PolicyV1().PodDisruptionBudgets(helmReleaseNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pdbs.Items) != 0 {
		t.Fatalf("helm small-cluster install rendered %d PDBs, want 0", len(pdbs.Items))
	}
	for _, crd := range []string{"workers.kworkerd.io", "clusterstores.kworkerd.io"} {
		waitCRDEstablished(t, e, crd, 2*time.Minute)
	}
	t.Log("helm_install_small_cluster_ok=yes")

	// A store and a Worker serve through the chart-installed manager.
	createS3Store(t, e, "e2e-helm-store", false)
	ns := e.newNamespace(t, "e2e-helm", true)
	// Registered AFTER the store/namespace cleanups so LIFO strips the
	// finalizers the uninstalled manager can no longer clear before they run.
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		stripAndDeleteWorkers(bgCtx, e.client, ns)
		var cs v1alpha1.ClusterStore
		if err := e.client.Get(bgCtx, types.NamespacedName{Name: "e2e-helm-store"}, &cs); err == nil {
			_ = e.client.Patch(bgCtx, &cs, ctrlclient.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`)))
			_ = e.client.Delete(bgCtx, &cs)
		}
	})

	helmW := inlineWorker(ns, "helm-w", "e2e-helm-store", 1, helloInlineCode)
	createWorker(t, e, helmW)
	waitWorkerReady(t, e, ns, "helm-w", 3*time.Minute)
	res := runProbeJob(t, e, ns, "probe-helm-w", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "helm-w", "/helm")), probeOptions{})
	if !res.Succeeded || !strings.Contains(res.Logs, "hello from kworkerd: /helm") {
		t.Fatalf("helm-w HTTP probe failed: ok=%v rc=%d logs=%q", res.Succeeded, res.ExitCode, res.Logs)
	}

	// Test-only egress NetworkPolicy: the chart's manager NetworkPolicy
	// (enabled by the upgrade below) carries no in-cluster S3 rule, so keep
	// the RustFS of e.cfg.S3Namespace reachable on TCP 9000.
	np := &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: helmReleaseNamespace, Name: "e2e-allow-rustfs"},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{
				"app.kubernetes.io/name":      "kworkerd",
				"app.kubernetes.io/component": "manager",
			}},
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeEgress},
			Egress: []netv1.NetworkPolicyEgressRule{{
				To: []netv1.NetworkPolicyPeer{{
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app": "rustfs"}},
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": e.cfg.S3Namespace}},
				}},
				Ports: []netv1.NetworkPolicyPort{{
					Protocol: ptr.To(corev1.ProtocolTCP),
					Port:     ptr.To(intstr.FromInt32(9000)),
				}},
			}},
		},
	}
	if _, err := e.kube.NetworkingV1().NetworkPolicies(helmReleaseNamespace).Create(ctx, np, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the test-only rustfs egress NetworkPolicy: %v", err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.NetworkingV1().NetworkPolicies(helmReleaseNamespace).Delete(bgCtx, np.Name, metav1.DeleteOptions{})
	})

	// Upgrade to the HA profile: 2 replicas + PDB, the manager NetworkPolicy,
	// the metrics Service, and the controller ValidatingAdmissionPolicy.
	upgradeArgs := []string{
		"upgrade", "kworkerd", chartDir,
		"-n", helmReleaseNamespace,
		"-f", filepath.Join(chartDir, "values-ha.yaml"),
	}
	upgradeArgs = append(upgradeArgs, imageSets...)
	upgradeArgs = append(upgradeArgs,
		"--set", "networkPolicy.enabled=true",
		"--set", "networkPolicy.apiCidrs={"+e.cfg.ControlPlaneIP+"/32}",
		"--set", "monitoring.service.enabled=true",
		"--set", "monitoring.networkPolicy.prometheusNamespace=monitoring",
		"--wait", "--timeout", "180s",
	)
	runHelm(t, e, upgradeArgs...)

	// Deployment replicas 2 (ready) and the PDB exists.
	err = wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		d, derr := e.kube.AppsV1().Deployments(helmReleaseNamespace).Get(ctx, "kworkerd-controller", metav1.GetOptions{})
		if derr != nil {
			return false, nil
		}
		return d.Spec.Replicas != nil && *d.Spec.Replicas == 2 && d.Status.ReadyReplicas == 2, nil
	})
	if err != nil {
		t.Fatalf("helm manager Deployment did not reach 2/2 ready after the upgrade: %v", err)
	}
	if _, err := e.kube.PolicyV1().PodDisruptionBudgets(helmReleaseNamespace).Get(ctx, "kworkerd-controller", metav1.GetOptions{}); err != nil {
		t.Fatalf("helm HA upgrade did not render the manager PDB: %v", err)
	}

	// helm-w keeps serving through the upgrade and the NetworkPolicy lockdown.
	res = runProbeJob(t, e, ns, "probe-helm-w-after", fmt.Sprintf("wget -q -T 5 -O - %q", workerHTTPProbeURL(ns, "helm-w", "/helm2")), probeOptions{})
	if !res.Succeeded || !strings.Contains(res.Logs, "hello from kworkerd: /helm2") {
		t.Fatalf("helm-w stopped serving after the HA upgrade: ok=%v rc=%d logs=%q", res.Succeeded, res.ExitCode, res.Logs)
	}

	// The chart-templated VAP denies the release controller SA spec changes on
	// helm-w. Enforcement can lag the upgrade, so first poll a label patch
	// until it is denied (a label landing early is harmless), then assert the
	// spec denial itself.
	helmSA := impersonatingClient(t, e, "system:serviceaccount:"+helmReleaseNamespace+":kworkerd-controller")
	helmWKey := types.NamespacedName{Namespace: ns, Name: "helm-w"}
	i := 0
	err = wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 60*time.Second, true, func(ctx context.Context) (bool, error) {
		var cur v1alpha1.Worker
		if err := helmSA.Get(ctx, helmWKey, &cur); err != nil {
			return false, err
		}
		i++
		changed := cur.DeepCopy()
		if changed.Labels == nil {
			changed.Labels = map[string]string{}
		}
		changed.Labels["e2e-helm.example.com/probe"] = strconv.Itoa(i % 2)
		err := helmSA.Patch(ctx, changed, ctrlclient.MergeFrom(&cur))
		if err == nil {
			return false, nil
		}
		return strings.Contains(err.Error(), vapMsgLabels), nil
	})
	if err != nil {
		t.Fatalf("the chart VAP was not enforced against the release controller SA within 60s: %v", err)
	}
	var curW v1alpha1.Worker
	if err := helmSA.Get(ctx, helmWKey, &curW); err != nil {
		t.Fatal(err)
	}
	changedW := curW.DeepCopy()
	changedW.Spec.Source.Inline.Code = "export default { fetch() { return new Response('denied') } };\n"
	err = helmSA.Patch(ctx, changedW, ctrlclient.MergeFrom(&curW))
	expectVAPDenied(t, "the release controller SA spec patch on helm-w", vapMsgSpec, err)
	t.Log("helm_upgrade_ha_vap_ok=yes")

	// helm uninstall keeps the CRDs (helm.sh/resource-policy: keep) and the
	// custom resources.
	runHelm(t, e, "uninstall", "kworkerd", "-n", helmReleaseNamespace, "--wait")
	for _, crd := range []string{"workers.kworkerd.io", "clusterstores.kworkerd.io"} {
		if _, err := crdClient(t, e).ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crd, metav1.GetOptions{}); err != nil {
			t.Fatalf("CRD %s did not survive helm uninstall: %v", crd, err)
		}
	}
	var survived v1alpha1.Worker
	if err := e.client.Get(ctx, helmWKey, &survived); err != nil {
		t.Fatalf("Worker helm-w did not survive helm uninstall: %v", err)
	}
	t.Log("helm_uninstall_keeps_crds_and_crs_ok=yes")
	t.Log("helm_install_and_upgrade_ok=yes")
}
