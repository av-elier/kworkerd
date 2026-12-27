//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const (
	managerNamespace  = "kworkerd-controller"
	managerDeployment = "kworkerd-controller"
	// #nosec G101 -- Kubernetes Secret object name constant, not a credential.
	hmacKeySecret    = "kworkerd-hmac-key"
	managedByLabel   = "app.kubernetes.io/managed-by"
	managedByValue   = "kworkerd"
	nameLabel        = "app.kubernetes.io/name"
	componentLabel   = "app.kubernetes.io/component"
	componentWorkerd = "workerd"
)

type testEnv struct {
	cfg        Config
	restConfig *rest.Config
	client     ctrlclient.Client
	kube       kubernetes.Interface
	scheme     *runtime.Scheme
}

func loadEnv(t *testing.T) *testEnv {
	t.Helper()
	ctrllog.SetLogger(logr.Discard())
	cfg, err := configFromEnv(os.Getenv)
	if err != nil {
		t.Fatalf("e2e config invalid: %v", err)
	}
	rc, err := clientcmd.BuildConfigFromFlags("", cfg.Kubeconfig)
	if err != nil {
		t.Fatalf("loading kubeconfig %q: %v", cfg.Kubeconfig, err)
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c, err := ctrlclient.New(rc, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("creating controller-runtime client: %v", err)
	}
	kc, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatalf("creating kubernetes clientset: %v", err)
	}
	return &testEnv{
		cfg:        cfg,
		restConfig: rc,
		client:     c,
		kube:       kc,
		scheme:     scheme,
	}
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("reading random suffix: %v", err)
	}
	return hex.EncodeToString(b[:])
}

func (e *testEnv) newNamespace(t *testing.T, prefix string, restricted bool) string {
	t.Helper()
	ctx := context.Background()
	nsName := fmt.Sprintf("%s-%s", prefix, randomSuffix(t))
	labels := map[string]string{
		"kubernetes.io/metadata.name": nsName,
	}
	if restricted {
		labels["pod-security.kubernetes.io/enforce"] = "restricted"
		labels["pod-security.kubernetes.io/audit"] = "restricted"
		labels["pod-security.kubernetes.io/warn"] = "restricted"
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName, Labels: labels}}
	if err := e.client.Create(ctx, ns); err != nil {
		t.Fatalf("creating namespace %s: %v", nsName, err)
	}
	t.Cleanup(func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		stripAndDeleteWorkers(bgCtx, e.client, nsName)
		delProp := metav1.DeletePropagationBackground
		_ = e.kube.CoreV1().Namespaces().Delete(bgCtx, nsName, metav1.DeleteOptions{PropagationPolicy: &delProp})
		if err := wait.PollUntilContextTimeout(bgCtx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
			_, err := e.kube.CoreV1().Namespaces().Get(ctx, nsName, metav1.GetOptions{})
			return apierrors.IsNotFound(err), nil
		}); err != nil {
			t.Logf("warning: namespace %s deletion poll timed out: %v", nsName, err)
		}
	})
	return nsName
}

// stripAndDeleteWorkers follows delete-before-strip so the controller never
// re-adds PurgeFinalizer during namespace teardown.
func stripAndDeleteWorkers(ctx context.Context, c ctrlclient.Client, ns string) {
	var list v1alpha1.WorkerList
	if err := c.List(ctx, &list, ctrlclient.InNamespace(ns)); err != nil {
		return
	}
	delProp := metav1.DeletePropagationBackground
	for i := range list.Items {
		_ = c.Delete(ctx, &list.Items[i], &ctrlclient.DeleteOptions{PropagationPolicy: &delProp})
	}
	for i := range list.Items {
		w := &list.Items[i]
		patch := ctrlclient.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`))
		_ = c.Patch(ctx, w, patch)
	}
}

func condStatus(conds []v1alpha1.Condition, condType string) (string, string, string) {
	for _, c := range conds {
		if c.Type == condType {
			return c.Status, c.Reason, c.Message
		}
	}
	return "", "", ""
}

func waitStoreReady(t *testing.T, e *testEnv, name string, timeout time.Duration) *v1alpha1.ClusterStore {
	t.Helper()
	var cs v1alpha1.ClusterStore
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := e.client.Get(ctx, types.NamespacedName{Name: name}, &cs); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		st, _, _ := condStatus(cs.Status.Conditions, "Ready")
		return cs.Status.ObservedGeneration != nil && *cs.Status.ObservedGeneration == cs.Generation && st == "True", nil
	})
	if err != nil {
		t.Fatalf("ClusterStore %s did not become Ready: %v (phase=%v conds=%+v)", name, err, cs.Status.Phase, cs.Status.Conditions)
	}
	return &cs
}

func waitWorkerReady(t *testing.T, e *testEnv, ns, name string, timeout time.Duration) *v1alpha1.Worker {
	t.Helper()
	var w v1alpha1.Worker
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &w); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		st, _, _ := condStatus(w.Status.Conditions, "Ready")
		return w.Status.ObservedGeneration != nil && *w.Status.ObservedGeneration == w.Generation && w.Status.Phase != nil && *w.Status.Phase == "Ready" && st == "True", nil
	})
	if err != nil {
		t.Fatalf("Worker %s/%s did not become Ready: %v (phase=%v conds=%+v)", ns, name, err, w.Status.Phase, w.Status.Conditions)
	}
	return &w
}

func waitWorkerGone(t *testing.T, e *testEnv, ns, name string, timeout time.Duration) {
	t.Helper()
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		var w v1alpha1.Worker
		err := e.client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &w)
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
	if err != nil {
		t.Fatalf("Worker %s/%s did not disappear: %v", ns, name, err)
	}
}
