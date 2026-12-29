//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

func createS3Store(t *testing.T, e *testEnv, name string, isDefault bool) *v1alpha1.ClusterStore {
	t.Helper()
	ctx := t.Context()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.ClusterStoreSpec{
			IsDefault: ptr.To(isDefault),
			Bucket:    "s3://" + e.cfg.S3Bucket,
			Endpoint:  ptr.To(e.cfg.S3Endpoint),
			Region:    ptr.To(e.cfg.S3Region),
			CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{
				Name:      e.cfg.S3CredsSecret,
				Namespace: e.cfg.S3CredsNamespace,
			},
			AllowedNamespaces: &v1alpha1.AllowedNamespaces{From: ptr.To("All")},
		},
	}
	if err := e.client.Create(ctx, store); err != nil {
		t.Fatalf("creating ClusterStore %s: %v", name, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		_ = e.client.Delete(bgCtx, &v1alpha1.ClusterStore{ObjectMeta: metav1.ObjectMeta{Name: name}})
		_ = wait.PollUntilContextTimeout(bgCtx, time.Second, 60*time.Second, true, func(ctx context.Context) (bool, error) {
			var cs v1alpha1.ClusterStore
			err := e.client.Get(ctx, types.NamespacedName{Name: name}, &cs)
			return apierrors.IsNotFound(err), nil
		})
	})
	return waitStoreReady(t, e, name, 2*time.Minute)
}

func inlineWorker(ns, name, storeRef string, replicas int32, code string) *v1alpha1.Worker {
	var storage *v1alpha1.WorkerStorage
	if storeRef != "" {
		storage = &v1alpha1.WorkerStorage{
			StoreRef:       ptr.To(storeRef),
			DeletionPolicy: ptr.To("Retain"),
		}
	} else {
		storage = &v1alpha1.WorkerStorage{
			DeletionPolicy: ptr.To("Retain"),
		}
	}
	return &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.WorkerSpec{
			Source:  v1alpha1.WorkerSource{Inline: &v1alpha1.WorkerSourceInline{Code: code}},
			Storage: storage,
			Runtime: &v1alpha1.WorkerRuntime{Replicas: ptr.To(replicas)},
		},
	}
}

const helloInlineCode = `export default {
  fetch(req) {
    return new Response("hello from kworkerd: " + new URL(req.url).pathname + "\n");
  },
};
`

func TestE2EBaselineInlineHappyPath(t *testing.T) {
	e := loadEnv(t)
	ctx := t.Context()

	// ClusterStore cleanup is registered first so LIFO deletes the Worker first.
	createS3Store(t, e, "e2e-s3", true)
	ns := e.newNamespace(t, "e2e-base", true)

	w := inlineWorker(ns, "hello", "", 2, helloInlineCode)
	if err := e.client.Create(ctx, w); err != nil {
		t.Fatalf("creating Worker %s/%s: %v", ns, w.Name, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		_ = e.client.Delete(bgCtx, w)
	})

	readyW := waitWorkerReady(t, e, ns, "hello", 3*time.Minute)
	if readyW.Status.StoreName == nil || *readyW.Status.StoreName != "e2e-s3" {
		t.Fatalf("unexpected status.storeName: %v", readyW.Status.StoreName)
	}
	var prefix string
	if readyW.Status.BucketPrefix != nil {
		prefix = *readyW.Status.BucketPrefix
	}
	t.Logf("worker_ready=yes ns=%s name=%s store=%s prefix=%s", ns, w.Name, *readyW.Status.StoreName, prefix)

	// Assert all 7 managed objects exist (PDB exists because replicas == 2 >= 2).
	var dep appsv1.Deployment
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello"}, &dep); err != nil {
		t.Fatalf("missing Deployment/hello: %v", err)
	}
	var svc corev1.Service
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello"}, &svc); err != nil {
		t.Fatalf("missing Service/hello: %v", err)
	}
	var np netv1.NetworkPolicy
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello-cluster"}, &np); err != nil {
		t.Fatalf("missing NetworkPolicy/hello-cluster: %v", err)
	}
	var pdb policyv1.PodDisruptionBudget
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello"}, &pdb); err != nil {
		t.Fatalf("missing PodDisruptionBudget/hello: %v", err)
	}
	var srcCM corev1.ConfigMap
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello-source"}, &srcCM); err != nil {
		t.Fatalf("missing ConfigMap/hello-source: %v", err)
	}
	var ckSec corev1.Secret
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello-cluster-key"}, &ckSec); err != nil {
		t.Fatalf("missing Secret/hello-cluster-key: %v", err)
	}
	var credsSec corev1.Secret
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello-store-creds"}, &credsSec); err != nil {
		t.Fatalf("missing Secret/hello-store-creds: %v", err)
	}
	t.Log("managed_objects=7/7")

	// Assert stage initContainer exited 0.
	pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s,%s=hello,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd),
	})
	if err != nil || len(pods.Items) < 2 {
		t.Fatalf("expected 2 workerd pods, got %d (err=%v)", len(pods.Items), err)
	}
	for _, p := range pods.Items {
		if len(p.Status.InitContainerStatuses) == 0 || p.Status.InitContainerStatuses[0].State.Terminated == nil || p.Status.InitContainerStatuses[0].State.Terminated.ExitCode != 0 {
			t.Fatalf("pod %s stage initContainer did not exit 0: %+v", p.Name, p.Status.InitContainerStatuses)
		}
	}
	t.Log("stage_exit_zero=yes")

	// Serve HTTP through Service/<name>:80.
	url := workerHTTPProbeURL(ns, "hello", "/hi")
	res := runProbeJob(t, e, ns, "probe-svc-hi", fmt.Sprintf("wget -q -T 5 -O - %q", url), probeOptions{})
	if !res.Succeeded || !strings.Contains(res.Logs, "hello from kworkerd: /hi") {
		t.Fatalf("HTTP probe via %s failed: ok=%v rc=%d logs=%q", url, res.Succeeded, res.ExitCode, res.Logs)
	}
	t.Logf("service_http_ok=yes body=%q", strings.TrimSpace(res.Logs))

	// Assert HMAC key is immutable and 32 bytes.
	hmacSec, err := e.kube.CoreV1().Secrets(managerNamespace).Get(ctx, hmacKeySecret, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting %s/%s: %v", managerNamespace, hmacKeySecret, err)
	}
	if hmacSec.Immutable == nil || !*hmacSec.Immutable {
		t.Fatalf("HMAC key %s is not immutable", hmacKeySecret)
	}
	if len(hmacSec.Data["key"]) != 32 {
		t.Fatalf("HMAC key size=%d, want 32", len(hmacSec.Data["key"]))
	}
	t.Log("hmac_key_immutable_32b=yes")

	// Background deletion GC check (ClusterStore must stay intact).
	delProp := metav1.DeletePropagationBackground
	if err := e.client.Delete(ctx, w, &ctrlclient.DeleteOptions{PropagationPolicy: &delProp}); err != nil {
		t.Fatalf("deleting Worker: %v", err)
	}
	waitWorkerGone(t, e, ns, "hello", 2*time.Minute)
	waitObjectGone(t, func(ctx context.Context) error {
		_, err := e.kube.AppsV1().Deployments(ns).Get(ctx, "hello", metav1.GetOptions{})
		return err
	}, "Deployment/hello", 90*time.Second)
	var storeCheck v1alpha1.ClusterStore
	if err := e.client.Get(ctx, types.NamespacedName{Name: "e2e-s3"}, &storeCheck); err != nil {
		t.Fatalf("ClusterStore/e2e-s3 missing after Worker Retain delete: %v", err)
	}
	t.Log("retain_gc_ok=yes store_intact=yes")
}

func TestE2EClusterNetworkPolicyAndAdmission(t *testing.T) {
	e := loadEnv(t)
	ctx := t.Context()

	createS3Store(t, e, "e2e-s3-np", false)
	ns := e.newNamespace(t, "e2e-np", true)
	foreignNS := e.newNamespace(t, "e2e-np-foreign", true)

	w := inlineWorker(ns, "hello-np", "e2e-s3-np", 2, helloInlineCode)
	if err := e.client.Create(ctx, w); err != nil {
		t.Fatalf("creating Worker: %v", err)
	}
	waitWorkerReady(t, e, ns, "hello-np", 3*time.Minute)

	workerSel := fmt.Sprintf("%s=%s,%s=hello-np,%s=%s", managedByLabel, managedByValue, nameLabel, componentLabel, componentWorkerd)
	pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: workerSel})
	if err != nil || len(pods.Items) < 2 {
		t.Fatalf("expected 2 workerd pods, got %d (err=%v)", len(pods.Items), err)
	}
	targetPod := &pods.Items[0]
	targetIP := targetPod.Status.PodIP
	if targetIP == "" {
		t.Fatal("target workerd pod has empty PodIP")
	}

	// 1. :7000 negative tests (same-ns & cross-ns) + positive fleet-labeled control + open :8787 check.
	sameNeg := runProbeJob(t, e, ns, "np-7000-same-neg", fmt.Sprintf("nc -z -w 3 %s 7000", targetIP), probeOptions{})
	if sameNeg.Succeeded {
		t.Fatalf("same-namespace foreign pod reached :7000 on %s", targetIP)
	}
	crossNeg := runProbeJob(t, e, foreignNS, "np-7000-cross-neg", fmt.Sprintf("nc -z -w 3 %s 7000", targetIP), probeOptions{})
	if crossNeg.Succeeded {
		t.Fatalf("cross-namespace foreign pod reached :7000 on %s", targetIP)
	}
	fleetLabels := map[string]string{
		managedByLabel: managedByValue,
		nameLabel:      "hello-np",
		componentLabel: componentWorkerd,
	}
	fleetPos := runProbeJob(t, e, ns, "np-7000-pos", fmt.Sprintf("nc -z -w 3 %s 7000", targetIP), probeOptions{
		Labels:     fleetLabels,
		NeverReady: true,
	})
	if !fleetPos.Succeeded {
		t.Fatalf("fleet-labeled positive control could not reach :7000 on %s: rc=%d logs=%q", targetIP, fleetPos.ExitCode, fleetPos.Logs)
	}
	open8787 := runProbeJob(t, e, foreignNS, "np-8787-open", fmt.Sprintf("wget -q -T 5 -O - http://%s:8787/open", targetIP), probeOptions{})
	if !open8787.Succeeded || !strings.Contains(open8787.Logs, "hello from kworkerd: /open") {
		t.Fatalf("omitted httpIngressFrom failed :8787 probe: ok=%v rc=%d logs=%q", open8787.Succeeded, open8787.ExitCode, open8787.Logs)
	}
	t.Log("netpol_7000_pos_and_neg_ok=yes open_8787_ok=yes")

	// 2. Kubelet :7000/ready probe check via fresh pod replacement.
	var workerdContainer *corev1.Container
	for i := range targetPod.Spec.Containers {
		if targetPod.Spec.Containers[i].Name == "workerd" {
			workerdContainer = &targetPod.Spec.Containers[i]
		}
	}
	if workerdContainer == nil || workerdContainer.ReadinessProbe == nil || workerdContainer.ReadinessProbe.HTTPGet == nil {
		t.Fatalf("workerd container missing HTTP readinessProbe")
	}
	if workerdContainer.ReadinessProbe.HTTPGet.Path != "/ready" || workerdContainer.ReadinessProbe.HTTPGet.Port.StrVal != "cluster" {
		t.Fatalf("unexpected readinessProbe: %+v", workerdContainer.ReadinessProbe.HTTPGet)
	}
	preDeleteUIDs := map[types.UID]bool{}
	for _, p := range pods.Items {
		preDeleteUIDs[p.UID] = true
	}
	oldName := targetPod.Name
	if err := e.kube.CoreV1().Pods(ns).Delete(ctx, oldName, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting pod %s for fresh readiness check: %v", oldName, err)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		list, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: workerSel})
		if err != nil {
			return false, err
		}
		var readyCount int
		sawNew := false
		for _, p := range list.Items {
			if preDeleteUIDs[p.UID] && p.Name == oldName {
				continue
			}
			for _, cs := range p.Status.ContainerStatuses {
				if cs.Name == "workerd" && cs.Ready && cs.RestartCount == 0 {
					readyCount++
					if !preDeleteUIDs[p.UID] {
						sawNew = true
					}
				}
			}
		}
		return sawNew && readyCount >= 2, nil
	})
	if err != nil {
		t.Fatalf("replacement workerd pod did not pass kubelet :7000/ready probe: %v", err)
	}
	t.Log("kubelet_7000_ready_fresh_pod_ok=yes")

	// 3. Manager NetworkPolicy enforcement (selector + ingress: [] + 4 egress rules + decoy Job).
	mgrNP, err := e.kube.NetworkingV1().NetworkPolicies(managerNamespace).Get(ctx, managerDeployment, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting manager NetworkPolicy: %v", err)
	}
	if mgrNP.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] != "kworkerd" ||
		mgrNP.Spec.PodSelector.MatchLabels["app.kubernetes.io/component"] != "manager" {
		t.Fatalf("unexpected manager NetworkPolicy selector: %+v", mgrNP.Spec.PodSelector.MatchLabels)
	}
	if len(mgrNP.Spec.Ingress) != 0 || len(mgrNP.Spec.Egress) != 4 {
		t.Fatalf("unexpected manager NetworkPolicy ingress=%d egress=%d (want 0 and 4)", len(mgrNP.Spec.Ingress), len(mgrNP.Spec.Egress))
	}
	var sawAPI, sawDNS, sawRustFS, sawPublic bool
	for _, r := range mgrNP.Spec.Egress {
		for _, to := range r.To {
			if to.IPBlock != nil && to.IPBlock.CIDR == e.cfg.ControlPlaneIP+"/32" {
				for _, p := range r.Ports {
					if p.Port != nil && p.Port.IntVal == 6443 {
						sawAPI = true
					}
				}
			}
			if to.PodSelector != nil && to.PodSelector.MatchLabels["k8s-app"] == "kube-dns" {
				sawDNS = true
			}
			if to.PodSelector != nil && to.PodSelector.MatchLabels["app"] == "rustfs" {
				for _, p := range r.Ports {
					if p.Port != nil && p.Port.IntVal == 9000 {
						sawRustFS = true
					}
				}
			}
			if to.IPBlock != nil && to.IPBlock.CIDR == "0.0.0.0/0" {
				for _, p := range r.Ports {
					if p.Port != nil && p.Port.IntVal == 443 {
						sawPublic = true
					}
				}
			}
		}
	}
	if !sawAPI || !sawDNS || !sawRustFS || !sawPublic {
		t.Fatalf("manager NetworkPolicy missing expected egress rule: api=%v dns=%v rustfs=%v public=%v", sawAPI, sawDNS, sawRustFS, sawPublic)
	}
	// The manager Deployment is HA since v0.3.0: replicas: 2 behind a
	// RollingUpdate, protected by a PodDisruptionBudget (minAvailable: 1).
	mgrDep, err := e.kube.AppsV1().Deployments(managerNamespace).Get(ctx, managerDeployment, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting manager Deployment: %v", err)
	}
	if mgrDep.Spec.Replicas == nil || *mgrDep.Spec.Replicas != 2 {
		t.Fatalf("manager Deployment replicas = %v, want 2", mgrDep.Spec.Replicas)
	}
	if mgrDep.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
		t.Fatalf("manager Deployment strategy = %s, want RollingUpdate", mgrDep.Spec.Strategy.Type)
	}
	mgrPDB, err := e.kube.PolicyV1().PodDisruptionBudgets(managerNamespace).Get(ctx, managerDeployment, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting manager PodDisruptionBudget: %v", err)
	}
	if mgrPDB.Spec.MinAvailable == nil || mgrPDB.Spec.MinAvailable.String() != "1" {
		t.Fatalf("manager PDB minAvailable = %v, want 1", mgrPDB.Spec.MinAvailable)
	}
	var mgrPods *corev1.PodList
	err = wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		list, lerr := e.kube.CoreV1().Pods(managerNamespace).List(ctx, metav1.ListOptions{
			LabelSelector: "app.kubernetes.io/name=kworkerd,app.kubernetes.io/component=manager",
		})
		if lerr != nil {
			return false, lerr
		}
		if len(list.Items) != 2 {
			return false, nil
		}
		for _, p := range list.Items {
			if p.Status.PodIP == "" {
				return false, nil
			}
		}
		mgrPods = list
		return true, nil
	})
	if err != nil {
		t.Fatalf("manager did not reach 2 pods with IPs: %v", err)
	}
	// The ingress-negative probe runs against EVERY manager pod IP, not just
	// the first one: ingress: [] must protect both HA replicas.
	for i := range mgrPods.Items {
		mgrIP := mgrPods.Items[i].Status.PodIP
		mgrIngNeg := runProbeJob(t, e, foreignNS, fmt.Sprintf("mgr-ingress-neg-%d", i), fmt.Sprintf("nc -z -w 3 %s 8081", mgrIP), probeOptions{})
		if mgrIngNeg.Succeeded {
			t.Fatalf("foreign pod reached manager pod %s (%s) :8081 despite ingress: []", mgrPods.Items[i].Name, mgrIP)
		}
	}
	t.Log("manager_ha_replicas2_pdb_minavailable1_ok=yes")
	decoyIP := startDecoyHTTPPod(t, e, foreignNS, "decoy-http")
	// Positive control proves decoy HTTP server is reachable from an unconstrained pod.
	decoyPos := runProbeJob(t, e, foreignNS, "decoy-pos", fmt.Sprintf("wget -q -T 3 -O - http://%s:8080/", decoyIP), probeOptions{})
	if !decoyPos.Succeeded || !strings.Contains(decoyPos.Logs, "decoy-ok") {
		t.Fatalf("decoy HTTP server unreachable from unconstrained pod: ok=%v rc=%d logs=%q", decoyPos.Succeeded, decoyPos.ExitCode, decoyPos.Logs)
	}
	mgrDecoyName := fmt.Sprintf("mgr-egress-decoy-%s", randomSuffix(t))
	mgrDecoy := runProbeJob(t, e, managerNamespace, mgrDecoyName,
		fmt.Sprintf("nslookup kubernetes.default.svc.cluster.local >/dev/null 2>&1 && echo DNS=ok || echo DNS=fail; nc -z -w 3 %s 8080 && echo OTHER=open || echo OTHER=blocked", decoyIP),
		probeOptions{
			Labels: map[string]string{
				"app.kubernetes.io/name":      "kworkerd",
				"app.kubernetes.io/component": "manager",
			},
		},
	)
	if !mgrDecoy.Succeeded || !strings.Contains(mgrDecoy.Logs, "DNS=ok") || !strings.Contains(mgrDecoy.Logs, "OTHER=blocked") {
		t.Fatalf("manager egress NetworkPolicy probe unexpected output: ok=%v rc=%d logs=%q", mgrDecoy.Succeeded, mgrDecoy.ExitCode, mgrDecoy.Logs)
	}
	// Note: e2e-s3-np already became Ready at test entry under this NetworkPolicy.
	t.Log("manager_netpol_ingress_and_egress_ok=yes")

	// 4. Live OwnerReferencesPermissionEnforcement proof.
	saName := "orpe-test-sa"
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: saName}}
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "orpe-test-role"},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"create"}},
			{APIGroups: []string{"kworkerd.io"}, Resources: []string{"workers"}, Verbs: []string{"get"}},
		},
	}
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "orpe-test-rb"},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: saName, Namespace: ns}},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: role.Name},
	}
	if _, err := e.kube.CoreV1().ServiceAccounts(ns).Create(ctx, sa, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.kube.RbacV1().Roles(ns).Create(ctx, role, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.kube.RbacV1().RoleBindings(ns).Create(ctx, rb, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = e.kube.CoreV1().ConfigMaps(ns).Delete(bgCtx, "orpe-denied", metav1.DeleteOptions{})
		_ = e.kube.RbacV1().RoleBindings(ns).Delete(bgCtx, rb.Name, metav1.DeleteOptions{})
		_ = e.kube.RbacV1().Roles(ns).Delete(bgCtx, role.Name, metav1.DeleteOptions{})
		_ = e.kube.CoreV1().ServiceAccounts(ns).Delete(bgCtx, sa.Name, metav1.DeleteOptions{})
	})

	var liveW v1alpha1.Worker
	if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: "hello-np"}, &liveW); err != nil {
		t.Fatal(err)
	}
	impCfg := rest.CopyConfig(e.restConfig)
	impCfg.Impersonate = rest.ImpersonationConfig{UserName: fmt.Sprintf("system:serviceaccount:%s:%s", ns, saName)}
	impKube, err := kubernetes.NewForConfig(impCfg)
	if err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      "orpe-denied",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion:         "kworkerd.io/v1alpha1",
				Kind:               "Worker",
				Name:               liveW.Name,
				UID:                liveW.UID,
				Controller:         ptr.To(true),
				BlockOwnerDeletion: ptr.To(true),
			}},
		},
	}
	_, err = impKube.CoreV1().ConfigMaps(ns).Create(ctx, cm, metav1.CreateOptions{})
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "cannot set blockOwnerDeletion") {
		t.Fatalf("expected OwnerReferencesPermissionEnforcement 403, got: %v", err)
	}
	srcCM, err := e.kube.CoreV1().ConfigMaps(ns).Get(ctx, "hello-np-source", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("getting manager-owned ConfigMap hello-np-source: %v", err)
	}
	ownerRef := metav1.GetControllerOf(srcCM)
	if ownerRef == nil || ownerRef.BlockOwnerDeletion == nil || !*ownerRef.BlockOwnerDeletion || ownerRef.UID != liveW.UID {
		t.Fatalf("hello-np-source missing controller blockOwnerDeletion ownerRef to Worker: %+v", srcCM.OwnerReferences)
	}
	t.Log("orpe_live_enforced=yes")
}
