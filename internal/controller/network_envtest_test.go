package controller_test

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/test/envtest"
)

func TestNetworkCreateIdempotentAndClearingHTTPIngress(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("net-store"))
	r := newDepReconciler(envtest.UniqueName("net-creds"))

	w := createTestWorker(t, direct, ns, "wk-net", store.Name, func(w *v1alpha1.Worker) {
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			NetworkPolicy: &v1alpha1.NetworkPolicy{
				HTTPIngressFrom: []v1alpha1.IngressPeer{{IPBlock: &v1alpha1.IPBlock{CIDR: "10.0.0.0/8"}}},
			},
		}
	})
	_, out := reconcileDepWorker(t, r, w)
	expectFleetCond(t, out, controller.CondFleetAvailable, controller.Unknown, controller.ReasonReconciling)

	svc := &corev1.Service{}
	np := &netv1.NetworkPolicy{}
	pdb := &policyv1.PodDisruptionBudget{}
	svcKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
	npKey := apitypes.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(w)}
	if err := direct.Get(t.Context(), svcKey, svc); err != nil {
		t.Fatalf("Service not created: %v", err)
	}
	if err := direct.Get(t.Context(), npKey, np); err != nil {
		t.Fatalf("NetworkPolicy not created: %v", err)
	}
	if err := direct.Get(t.Context(), svcKey, pdb); err != nil {
		t.Fatalf("PDB not created: %v", err)
	}
	if svc.Spec.Type != corev1.ServiceTypeClusterIP || svc.Spec.ClusterIP == "" {
		t.Fatalf("Service type/clusterIP = %s/%q", svc.Spec.Type, svc.Spec.ClusterIP)
	}
	if len(np.Spec.Ingress) != 2 || len(np.Spec.Ingress[1].From) != 1 {
		t.Fatalf("initial NetworkPolicy Ingress = %+v", np.Spec.Ingress)
	}

	// Repeated reconcile leaves Service, NetworkPolicy, PDB, and clusterIP unchanged.
	svcRV, ip0, npRV, pdbRV := svc.ResourceVersion, svc.Spec.ClusterIP, np.ResourceVersion, pdb.ResourceVersion
	reconcileDepWorker(t, r, out)
	if err := direct.Get(t.Context(), svcKey, svc); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), npKey, np); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), svcKey, pdb); err != nil {
		t.Fatal(err)
	}
	if svc.ResourceVersion != svcRV || svc.Spec.ClusterIP != ip0 || np.ResourceVersion != npRV || pdb.ResourceVersion != pdbRV {
		t.Fatalf("repeated reconcile wrote: svc %s->%s (ip %s->%s), np %s->%s, pdb %s->%s",
			svcRV, svc.ResourceVersion, ip0, svc.Spec.ClusterIP, npRV, np.ResourceVersion, pdbRV, pdb.ResourceVersion)
	}

	// Clearing httpIngressFrom restores unrestricted :8787.
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	patch := ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Runtime = nil
	if err := direct.Patch(t.Context(), w, patch); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), npKey, np); err != nil {
		t.Fatal(err)
	}
	if len(np.Spec.Ingress) != 2 || len(np.Spec.Ingress[1].From) != 0 {
		t.Fatalf("clearing httpIngressFrom did not reopen :8787: %+v", np.Spec.Ingress)
	}

	// Explicit empty httpIngressFrom: [] via typed Go client survives round-trip
	// (MarshalJSON preserves []) and denies all HTTP ingress (only :7000 rule).
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	w.Spec.Runtime = &v1alpha1.WorkerRuntime{
		NetworkPolicy: &v1alpha1.NetworkPolicy{HTTPIngressFrom: []v1alpha1.IngressPeer{}},
	}
	if err := direct.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, w)
	if err := direct.Get(t.Context(), npKey, np); err != nil {
		t.Fatal(err)
	}
	if len(np.Spec.Ingress) != 1 || np.Spec.Ingress[0].Ports[0].Port.IntVal != 7000 {
		t.Fatalf("typed httpIngressFrom: [] must deny :8787, got %+v", np.Spec.Ingress)
	}

	// Raw JSON httpIngressFrom: [] round-tripped through typed Get->Update stays deny-all.
	rawW := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kworkerd.io/v1alpha1",
		"kind":       "Worker",
		"metadata":   map[string]any{"name": "wk-raw-deny", "namespace": ns},
		"spec": map[string]any{
			"source":  map[string]any{"inline": map[string]any{"code": "export default { fetch() { return new Response('ok') } }"}},
			"storage": map[string]any{"storeRef": store.Name},
			"runtime": map[string]any{"networkPolicy": map[string]any{"httpIngressFrom": []any{}}},
		},
	}}
	if err := direct.Create(t.Context(), rawW); err != nil {
		t.Fatal(err)
	}
	typedDeny := &v1alpha1.Worker{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: "wk-raw-deny"}, typedDeny); err != nil {
		t.Fatal(err)
	}
	if typedDeny.Labels == nil {
		typedDeny.Labels = map[string]string{}
	}
	typedDeny.Labels["roundtrip"] = "yes"
	if err := direct.Update(t.Context(), typedDeny); err != nil {
		t.Fatal(err)
	}
	reconcileDepWorker(t, r, typedDeny)
	denyNP := &netv1.NetworkPolicy{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(typedDeny)}, denyNP); err != nil {
		t.Fatal(err)
	}
	if len(denyNP.Spec.Ingress) != 1 || denyNP.Spec.Ingress[0].Ports[0].Port.IntVal != 7000 {
		t.Fatalf("raw->typed round-trip httpIngressFrom: [] must deny :8787, got %+v", denyNP.Spec.Ingress)
	}

	// Invalid CIDR in ipBlock reports InvalidResources without altering existing Deployment/NetworkPolicy.
	dep := &appsv1.Deployment{}
	if err := direct.Get(t.Context(), svcKey, dep); err != nil {
		t.Fatal(err)
	}
	depRV := dep.ResourceVersion
	npRV = np.ResourceVersion
	if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
		t.Fatal(err)
	}
	patch = ctrlclient.MergeFrom(w.DeepCopy())
	w.Spec.Runtime = &v1alpha1.WorkerRuntime{
		NetworkPolicy: &v1alpha1.NetworkPolicy{
			HTTPIngressFrom: []v1alpha1.IngressPeer{{IPBlock: &v1alpha1.IPBlock{CIDR: "bad-cidr"}}},
		},
	}
	if err := direct.Patch(t.Context(), w, patch); err != nil {
		t.Fatal(err)
	}
	_, out = reconcileDepWorker(t, r, w)
	expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonInvalidResources)
	expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonInvalidResources)
	if err := direct.Get(t.Context(), svcKey, dep); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), npKey, np); err != nil {
		t.Fatal(err)
	}
	if dep.ResourceVersion != depRV || np.ResourceVersion != npRV {
		t.Fatalf("invalid CIDR altered live objects: dep %s->%s np %s->%s", depRV, dep.ResourceVersion, npRV, np.ResourceVersion)
	}
}

func TestNetworkDisableFlagAndPDBLifecycle(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("net-opt-store"))
	credsNS := envtest.UniqueName("net-opt-creds")
	enabled := newDepReconciler(credsNS)
	disabledOpts := testRuntimeOptions
	disabledOpts.DisableManagedNetworkPolicy = true
	disabled := controller.NewWorkerReconciler(direct, direct, nil, controller.ProjectionOptions{
		CredentialsNamespace: credsNS,
		Interval:             5 * time.Second,
	}, disabledOpts)

	t.Run("DisableManagedNetworkPolicy deletes Managed policy and spares Foreign", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-opt", store.Name, nil)
		npKey := apitypes.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(w)}
		reconcileDepWorker(t, enabled, w)
		if err := direct.Get(t.Context(), npKey, &netv1.NetworkPolicy{}); err != nil {
			t.Fatalf("expected managed NetworkPolicy before opt-out: %v", err)
		}
		reconcileDepWorker(t, disabled, w)
		if err := direct.Get(t.Context(), npKey, &netv1.NetworkPolicy{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected managed NetworkPolicy deleted on opt-out, got %v", err)
		}

		// Create an unlabelled foreign NetworkPolicy under the reserved name -> spared.
		foreign := &netv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: npKey.Name},
			Spec:       netv1.NetworkPolicySpec{PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress}},
		}
		if err := direct.Create(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
		reconcileDepWorker(t, disabled, w)
		if err := direct.Get(t.Context(), npKey, &netv1.NetworkPolicy{}); err != nil {
			t.Fatalf("Foreign NetworkPolicy must never be deleted on opt-out: %v", err)
		}
	})

	t.Run("PDB lifecycle across replicas 0, 1, 2, and Foreign PDB spared", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-pdb", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)}
		})
		pdbKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
		reconcileDepWorker(t, enabled, w)
		if err := direct.Get(t.Context(), pdbKey, &policyv1.PodDisruptionBudget{}); !apierrors.IsNotFound(err) {
			t.Fatalf("PDB must not exist at replicas=0: %v", err)
		}

		setReplicas := func(n int32) {
			t.Helper()
			if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
				t.Fatal(err)
			}
			p := ctrlclient.MergeFrom(w.DeepCopy())
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To(n)}
			if err := direct.Patch(t.Context(), w, p); err != nil {
				t.Fatal(err)
			}
			reconcileDepWorker(t, enabled, w)
		}

		setReplicas(1)
		if err := direct.Get(t.Context(), pdbKey, &policyv1.PodDisruptionBudget{}); !apierrors.IsNotFound(err) {
			t.Fatalf("PDB must not exist at replicas=1: %v", err)
		}
		setReplicas(2)
		if err := direct.Get(t.Context(), pdbKey, &policyv1.PodDisruptionBudget{}); err != nil {
			t.Fatalf("PDB must be created on 1->2: %v", err)
		}
		setReplicas(1)
		if err := direct.Get(t.Context(), pdbKey, &policyv1.PodDisruptionBudget{}); !apierrors.IsNotFound(err) {
			t.Fatalf("Managed PDB must be deleted on 2->1: %v", err)
		}
		setReplicas(2)
		if err := direct.Get(t.Context(), pdbKey, &policyv1.PodDisruptionBudget{}); err != nil {
			t.Fatalf("PDB must be recreated on 1->2: %v", err)
		}
		setReplicas(0)
		if err := direct.Get(t.Context(), pdbKey, &policyv1.PodDisruptionBudget{}); !apierrors.IsNotFound(err) {
			t.Fatalf("Managed PDB must be deleted on 2->0: %v", err)
		}

		// Foreign PDB under reserved name is never deleted at replicas < 2.
		foreign := &policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: pdbKey.Name},
			Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "foreign"}}},
		}
		if err := direct.Create(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
		reconcileDepWorker(t, enabled, w)
		if err := direct.Get(t.Context(), pdbKey, &policyv1.PodDisruptionBudget{}); err != nil {
			t.Fatalf("Foreign PDB must never be deleted: %v", err)
		}
	})
}

func TestNetworkForeignBlocksDeploymentAndImmutableAndDeleteRace(t *testing.T) {
	ns := harness.NewNamespace(t)
	store := readyStore(t, direct, envtest.UniqueName("net-for-store"))
	r := newDepReconciler(envtest.UniqueName("net-for-creds"))

	t.Run("unlabelled foreign NetworkPolicy blocks initial Deployment", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-fnp", store.Name, nil)
		foreign := &netv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: controller.NetworkPolicyName(w)},
			Spec:       netv1.NetworkPolicySpec{PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress}},
		}
		if err := direct.Create(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
		rv := foreign.ResourceVersion
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonForeignObject)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonForeignObject)
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreign), foreign); err != nil {
			t.Fatal(err)
		}
		if foreign.ResourceVersion != rv {
			t.Fatalf("foreign NetworkPolicy modified: %s -> %s", rv, foreign.ResourceVersion)
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("Deployment must not be created when NetworkPolicy is Foreign: %v", err)
		}
	})

	t.Run("unlabelled foreign Service blocks initial Deployment", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-fsvc", store.Name, nil)
		foreign := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: w.Name},
			Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8080}}},
		}
		if err := direct.Create(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
		rv := foreign.ResourceVersion
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonForeignObject)
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreign), foreign); err != nil {
			t.Fatal(err)
		}
		if foreign.ResourceVersion != rv {
			t.Fatalf("foreign Service modified: %s -> %s", rv, foreign.ResourceVersion)
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("Deployment must not be created when Service is Foreign: %v", err)
		}
	})

	t.Run("unlabelled foreign PDB blocks initial Deployment", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-fpdb", store.Name, nil)
		foreign := &policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: w.Name},
			Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "foreign"}}},
		}
		if err := direct.Create(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
		rv := foreign.ResourceVersion
		_, out := reconcileDepWorker(t, r, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonForeignObject)
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(foreign), foreign); err != nil {
			t.Fatal(err)
		}
		if foreign.ResourceVersion != rv {
			t.Fatalf("foreign PDB modified: %s -> %s", rv, foreign.ResourceVersion)
		}
		if err := direct.Get(t.Context(), apitypes.NamespacedName{Namespace: ns, Name: w.Name}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("Deployment must not be created when PDB is Foreign: %v", err)
		}
	})

	t.Run("immutable Service conflict reports ImmutableFieldMismatch", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-isvc", store.Name, nil)
		immClient := &servicePatchFailClient{
			Client: direct,
			err: apierrors.NewInvalid(
				corev1.SchemeGroupVersion.WithKind("Service").GroupKind(),
				w.Name,
				fieldErrorList("spec.clusterIP", "field is immutable"),
			),
		}
		immReconciler := controller.NewWorkerReconciler(direct, immClient, nil, controller.ProjectionOptions{
			CredentialsNamespace: envtest.UniqueName("net-isvc-creds"),
			Interval:             5 * time.Second,
		}, testRuntimeOptions)
		_, out := reconcileDepWorker(t, immReconciler, w)
		expectFleetCond(t, out, controller.CondFleetAvailable, controller.False, controller.ReasonImmutableField)
		expectFleetCond(t, out, controller.CondReady, controller.False, controller.ReasonImmutableField)
	})

	t.Run("deleteManaged returns ConflictWait when object replaced concurrently", func(t *testing.T) {
		w := createTestWorker(t, direct, ns, "wk-delrace", store.Name, func(w *v1alpha1.Worker) {
			w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](2)}
		})
		reconcileDepWorker(t, r, w)
		pdbKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}

		// Scale to 1 with a hooked client that replaces the PDB with a foreign
		// object before Delete executes — UID/RV preconditions must reject it.
		if err := direct.Get(t.Context(), ctrlclient.ObjectKeyFromObject(w), w); err != nil {
			t.Fatal(err)
		}
		p := ctrlclient.MergeFrom(w.DeepCopy())
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)}
		if err := direct.Patch(t.Context(), w, p); err != nil {
			t.Fatal(err)
		}
		raced := &pdbReplaceOnDeleteClient{Client: direct, key: pdbKey, t: t}
		raceReconciler := controller.NewWorkerReconciler(direct, raced, nil, controller.ProjectionOptions{
			CredentialsNamespace: envtest.UniqueName("net-delrace-creds"),
			Interval:             5 * time.Second,
		}, testRuntimeOptions)
		res, err := raceReconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(w)})
		if err != nil || res.RequeueAfter != controller.ConflictWait {
			t.Fatalf("expected ConflictWait with nil err on delete race, got res=%+v err=%v", res, err)
		}
		live := &policyv1.PodDisruptionBudget{}
		if err := direct.Get(t.Context(), pdbKey, live); err != nil {
			t.Fatalf("concurrently replaced Foreign PDB was deleted: %v", err)
		}
		if live.Labels[controller.ManagedByLabel] == controller.ManagedByValue {
			t.Fatalf("expected foreign PDB to survive, got labels=%v", live.Labels)
		}
	})
}

type servicePatchFailClient struct {
	ctrlclient.Client
	err error
}

func (c *servicePatchFailClient) Patch(ctx context.Context, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
	if _, ok := obj.(*corev1.Service); ok {
		return c.err
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

type pdbReplaceOnDeleteClient struct {
	ctrlclient.Client
	key      apitypes.NamespacedName
	t        *testing.T
	replaced bool
}

func (c *pdbReplaceOnDeleteClient) Delete(ctx context.Context, obj ctrlclient.Object, opts ...ctrlclient.DeleteOption) error {
	if _, ok := obj.(*policyv1.PodDisruptionBudget); ok && !c.replaced {
		c.replaced = true
		// Mutate the live object so the UID/resourceVersion precondition fails.
		live := &policyv1.PodDisruptionBudget{}
		if err := c.Get(ctx, c.key, live); err != nil {
			return err
		}
		p := ctrlclient.MergeFrom(live.DeepCopy())
		delete(live.Labels, controller.ManagedByLabel)
		if err := c.Patch(ctx, live, p); err != nil {
			return err
		}
	}
	return c.Client.Delete(ctx, obj, opts...)
}

func TestNetworkRevocationLeavesResourcesUntouched(t *testing.T) {
	ns := envtest.UniqueName("net-rev-ns")
	if err := direct.Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{"allow": "yes"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stripAndDeleteWorkers(direct, ns)
		_ = direct.DeleteAllOf(context.Background(), &appsv1.Deployment{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Service{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &netv1.NetworkPolicy{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &policyv1.PodDisruptionBudget{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.ConfigMap{}, ctrlclient.InNamespace(ns))
		_ = direct.DeleteAllOf(context.Background(), &corev1.Secret{}, ctrlclient.InNamespace(ns))
		_ = direct.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: envtest.UniqueName("net-rev-store")},
		Spec: v1alpha1.ClusterStoreSpec{
			Bucket: "s3://net-rev",
			AllowedNamespaces: &v1alpha1.AllowedNamespaces{
				From:     ptr.To("Selector"),
				Selector: &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"allow": "yes"}},
			},
		},
	}
	if err := direct.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cur := &v1alpha1.ClusterStore{}
		if err := direct.Get(context.Background(), ctrlclient.ObjectKeyFromObject(store), cur); err == nil {
			p := ctrlclient.MergeFrom(cur.DeepCopy())
			cur.Finalizers = nil
			_ = direct.Patch(context.Background(), cur, p)
			_ = direct.Delete(context.Background(), cur)
		}
	})
	setStoreReady(t, direct, store)
	r := newDepReconciler(envtest.UniqueName("net-rev-creds"))
	w := createTestWorker(t, direct, ns, "wk-rev", store.Name, nil)
	reconcileDepWorker(t, r, w)

	svcKey := apitypes.NamespacedName{Namespace: ns, Name: w.Name}
	npKey := apitypes.NamespacedName{Namespace: ns, Name: controller.NetworkPolicyName(w)}
	svc, np, pdb := &corev1.Service{}, &netv1.NetworkPolicy{}, &policyv1.PodDisruptionBudget{}
	if err := direct.Get(t.Context(), svcKey, svc); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), npKey, np); err != nil {
		t.Fatal(err)
	}
	if err := direct.Get(t.Context(), svcKey, pdb); err != nil {
		t.Fatal(err)
	}
	svcRV, npRV, pdbRV := svc.ResourceVersion, np.ResourceVersion, pdb.ResourceVersion

	nsObj := &corev1.Namespace{}
	if err := direct.Get(t.Context(), apitypes.NamespacedName{Name: ns}, nsObj); err != nil {
		t.Fatal(err)
	}
	nsPatch := ctrlclient.MergeFrom(nsObj.DeepCopy())
	nsObj.Labels["allow"] = "no"
	if err := direct.Patch(t.Context(), nsObj, nsPatch); err != nil {
		t.Fatal(err)
	}
	_, out := reconcileDepWorker(t, r, w)
	expectFleetCond(t, out, controller.CondStoreReady, controller.False, controller.ReasonNamespaceNotAllowed)
	if err := direct.Get(t.Context(), svcKey, svc); err != nil || svc.ResourceVersion != svcRV {
		t.Fatalf("revocation altered Service: %v (%s -> %s)", err, svcRV, svc.ResourceVersion)
	}
	if err := direct.Get(t.Context(), npKey, np); err != nil || np.ResourceVersion != npRV {
		t.Fatalf("revocation altered NetworkPolicy: %v (%s -> %s)", err, npRV, np.ResourceVersion)
	}
	if err := direct.Get(t.Context(), svcKey, pdb); err != nil || pdb.ResourceVersion != pdbRV {
		t.Fatalf("revocation altered PDB: %v (%s -> %s)", err, pdbRV, pdb.ResourceVersion)
	}
}
