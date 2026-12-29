package controller

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

func networkTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := netv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := policyv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func baseWorkerForNetwork() *v1alpha1.Worker {
	return &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "payments",
			UID:       types.UID("11111111-2222-3333-4444-555555555555"),
		},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{Code: "export default { fetch() { return new Response('ok') } }"},
			},
		},
	}
}

func TestBuildService(t *testing.T) {
	scheme := networkTestScheme(t)
	worker := baseWorkerForNetwork()
	svc, err := BuildService(worker, scheme)
	if err != nil {
		t.Fatal(err)
	}
	if svc.APIVersion != "v1" || svc.Kind != "Service" {
		t.Fatalf("TypeMeta = %s/%s, want v1 Service", svc.APIVersion, svc.Kind)
	}
	if svc.Namespace != "prod" || svc.Name != "payments" {
		t.Fatalf("metadata = %s/%s", svc.Namespace, svc.Name)
	}
	if svc.Labels[ComponentLabel] != ComponentService || svc.Labels[ManagedByLabel] != ManagedByValue || svc.Labels[NameLabel] != "payments" {
		t.Fatalf("labels = %v", svc.Labels)
	}
	if ref := metav1.GetControllerOf(svc); ref == nil || ref.UID != worker.UID || ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Fatalf("OwnerReference = %+v", ref)
	}
	if svc.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Fatalf("type = %q, want ClusterIP", svc.Spec.Type)
	}
	wantSel := podLabels(worker)
	for k, v := range wantSel {
		if svc.Spec.Selector[k] != v {
			t.Fatalf("selector = %v, want %v", svc.Spec.Selector, wantSel)
		}
	}
	if len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Name != "http" ||
		svc.Spec.Ports[0].Port != 80 || svc.Spec.Ports[0].TargetPort.String() != "http" ||
		svc.Spec.Ports[0].Protocol != corev1.ProtocolTCP {
		t.Fatalf("ports = %+v, want http 80->http/TCP", svc.Spec.Ports)
	}
}

func TestBuildNetworkPolicy(t *testing.T) {
	scheme := networkTestScheme(t)
	worker := baseWorkerForNetwork()
	if got := NetworkPolicyName(worker); got != "payments-cluster" {
		t.Fatalf("NetworkPolicyName = %q, want payments-cluster", got)
	}
	wantLabels := podLabels(worker)

	t.Run("default omitted httpIngressFrom isolates 7000 and leaves 8787 open", func(t *testing.T) {
		np, err := BuildNetworkPolicy(worker, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if np.APIVersion != "networking.k8s.io/v1" || np.Kind != "NetworkPolicy" {
			t.Fatalf("TypeMeta = %s/%s", np.APIVersion, np.Kind)
		}
		if np.Name != "payments-cluster" || np.Labels[ComponentLabel] != ComponentNetworkPolicy {
			t.Fatalf("metadata/labels = %s %v", np.Name, np.Labels)
		}
		if ref := metav1.GetControllerOf(np); ref == nil || ref.UID != worker.UID {
			t.Fatalf("OwnerReference = %+v", ref)
		}
		if len(np.Spec.PolicyTypes) != 1 || np.Spec.PolicyTypes[0] != netv1.PolicyTypeIngress {
			t.Fatalf("PolicyTypes = %v, want [Ingress]", np.Spec.PolicyTypes)
		}
		for k, v := range wantLabels {
			if np.Spec.PodSelector.MatchLabels[k] != v {
				t.Fatalf("PodSelector = %v, want %v", np.Spec.PodSelector.MatchLabels, wantLabels)
			}
		}
		if len(np.Spec.Ingress) != 2 {
			t.Fatalf("Ingress len = %d, want 2", len(np.Spec.Ingress))
		}
		rpc := np.Spec.Ingress[0]
		if len(rpc.Ports) != 1 || rpc.Ports[0].Port.IntVal != 7000 || *rpc.Ports[0].Protocol != corev1.ProtocolTCP {
			t.Fatalf("cluster RPC port = %+v", rpc.Ports)
		}
		if len(rpc.From) != 1 || rpc.From[0].PodSelector == nil {
			t.Fatalf("cluster RPC From must restrict to fleet pods, got %+v", rpc.From)
		}
		for k, v := range wantLabels {
			if rpc.From[0].PodSelector.MatchLabels[k] != v {
				t.Fatalf("cluster RPC From PodSelector = %v, want %v", rpc.From[0].PodSelector.MatchLabels, wantLabels)
			}
		}
		http := np.Spec.Ingress[1]
		if len(http.Ports) != 1 || http.Ports[0].Port.IntVal != 8787 || *http.Ports[0].Protocol != corev1.ProtocolTCP {
			t.Fatalf("HTTP port = %+v", http.Ports)
		}
		if len(http.From) != 0 {
			t.Fatalf("default HTTP From must be empty (open), got %+v", http.From)
		}
	})

	t.Run("explicit empty httpIngressFrom denies all HTTP ingress", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			NetworkPolicy: &v1alpha1.NetworkPolicy{HTTPIngressFrom: []v1alpha1.IngressPeer{}},
		}
		np, err := BuildNetworkPolicy(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if len(np.Spec.Ingress) != 1 || np.Spec.Ingress[0].Ports[0].Port.IntVal != 7000 {
			t.Fatalf("explicit empty httpIngressFrom must omit 8787 rule, got %+v", np.Spec.Ingress)
		}
	})

	t.Run("restricted httpIngressFrom converts selectors, empty selectors, matchExpressions, and ipBlock", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			NetworkPolicy: &v1alpha1.NetworkPolicy{
				HTTPIngressFrom: []v1alpha1.IngressPeer{
					{
						NamespaceSelector: &v1alpha1.PeerSelector{
							MatchLabels: map[string]string{"env": "edge"},
							MatchExpressions: []v1alpha1.PeerSelectorRequirement{
								{Key: "tier", Operator: "In", Values: []string{"gw", "lb"}},
							},
						},
						PodSelector: &v1alpha1.PeerSelector{MatchLabels: map[string]string{"app": "ingress"}},
					},
					{NamespaceSelector: &v1alpha1.PeerSelector{}},
					{PodSelector: &v1alpha1.PeerSelector{}},
					{IPBlock: &v1alpha1.IPBlock{CIDR: "10.0.0.0/8", Except: []string{"10.1.0.0/16"}}},
				},
			},
		}
		np, err := BuildNetworkPolicy(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if len(np.Spec.Ingress) != 2 || len(np.Spec.Ingress[1].From) != 4 {
			t.Fatalf("Ingress[1].From = %+v, want 4 peers", np.Spec.Ingress)
		}
		p0 := np.Spec.Ingress[1].From[0]
		if p0.NamespaceSelector == nil || p0.NamespaceSelector.MatchLabels["env"] != "edge" ||
			len(p0.NamespaceSelector.MatchExpressions) != 1 || p0.NamespaceSelector.MatchExpressions[0].Key != "tier" ||
			p0.NamespaceSelector.MatchExpressions[0].Operator != metav1.LabelSelectorOpIn ||
			len(p0.NamespaceSelector.MatchExpressions[0].Values) != 2 ||
			p0.PodSelector == nil || p0.PodSelector.MatchLabels["app"] != "ingress" {
			t.Fatalf("peer 0 = %+v", p0)
		}
		if p1 := np.Spec.Ingress[1].From[1]; p1.NamespaceSelector == nil || p1.PodSelector != nil {
			t.Fatalf("empty namespaceSelector must stay non-nil: %+v", p1)
		}
		if p2 := np.Spec.Ingress[1].From[2]; p2.PodSelector == nil || p2.NamespaceSelector != nil {
			t.Fatalf("empty podSelector must stay non-nil: %+v", p2)
		}
		if p3 := np.Spec.Ingress[1].From[3]; p3.IPBlock == nil || p3.IPBlock.CIDR != "10.0.0.0/8" || len(p3.IPBlock.Except) != 1 || p3.IPBlock.Except[0] != "10.1.0.0/16" {
			t.Fatalf("peer 3 = %+v", p3)
		}
	})

	t.Run("invalid CIDR in ipBlock or except returns error", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ib   v1alpha1.IPBlock
		}{
			{name: "bad cidr", ib: v1alpha1.IPBlock{CIDR: "not-a-cidr"}},
			{name: "bad except", ib: v1alpha1.IPBlock{CIDR: "10.0.0.0/8", Except: []string{"999.0.0.0/8"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := baseWorkerForNetwork()
				w.Spec.Runtime = &v1alpha1.WorkerRuntime{
					NetworkPolicy: &v1alpha1.NetworkPolicy{HTTPIngressFrom: []v1alpha1.IngressPeer{{IPBlock: &tc.ib}}},
				}
				if _, err := BuildNetworkPolicy(w, scheme); err == nil || !strings.Contains(err.Error(), "not a valid CIDR") {
					t.Fatalf("expected invalid CIDR error, got %v", err)
				}
			})
		}
	})
}

func TestBuildPodDisruptionBudget(t *testing.T) {
	scheme := networkTestScheme(t)
	worker := baseWorkerForNetwork()
	pdb, err := BuildPodDisruptionBudget(worker, scheme)
	if err != nil {
		t.Fatal(err)
	}
	if pdb.APIVersion != "policy/v1" || pdb.Kind != "PodDisruptionBudget" {
		t.Fatalf("TypeMeta = %s/%s, want policy/v1 PodDisruptionBudget", pdb.APIVersion, pdb.Kind)
	}
	if pdb.Namespace != "prod" || pdb.Name != "payments" || pdb.Labels[ComponentLabel] != ComponentPDB {
		t.Fatalf("metadata/labels = %s/%s %v", pdb.Namespace, pdb.Name, pdb.Labels)
	}
	if ref := metav1.GetControllerOf(pdb); ref == nil || ref.UID != worker.UID {
		t.Fatalf("OwnerReference = %+v", ref)
	}
	if pdb.Spec.MaxUnavailable == nil || pdb.Spec.MaxUnavailable.IntVal != 1 {
		t.Fatalf("MaxUnavailable = %v, want 1", pdb.Spec.MaxUnavailable)
	}
	wantSel := podLabels(worker)
	for k, v := range wantSel {
		if pdb.Spec.Selector == nil || pdb.Spec.Selector.MatchLabels[k] != v {
			t.Fatalf("Selector = %+v, want %v", pdb.Spec.Selector, wantSel)
		}
	}
}

func TestBuildServiceRuntimeConfig(t *testing.T) {
	scheme := networkTestScheme(t)

	t.Run("annotations, trafficDistribution, and sessionAffinity are copied", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Service: &v1alpha1.WorkerServiceConfig{
				Annotations:         map[string]string{"example.com/lb": "true"},
				TrafficDistribution: ptr.To("PreferClose"),
				SessionAffinity:     ptr.To("ClientIP"),
			},
		}
		svc, err := BuildService(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if svc.Annotations["example.com/lb"] != "true" {
			t.Fatalf("annotations = %v", svc.Annotations)
		}
		if svc.Spec.TrafficDistribution == nil || *svc.Spec.TrafficDistribution != "PreferClose" {
			t.Fatalf("TrafficDistribution = %v", svc.Spec.TrafficDistribution)
		}
		if svc.Spec.SessionAffinity != corev1.ServiceAffinityClientIP {
			t.Fatalf("SessionAffinity = %q", svc.Spec.SessionAffinity)
		}
	})

	t.Run("reserved annotation prefix is stripped defensively", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Service: &v1alpha1.WorkerServiceConfig{
				Annotations: map[string]string{
					"kworkerd.io/spoofed": "true",
					"example.com/kept":    "yes",
				},
			},
		}
		svc, err := BuildService(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := svc.Annotations["kworkerd.io/spoofed"]; ok {
			t.Fatalf("reserved annotation was not stripped: %v", svc.Annotations)
		}
		if svc.Annotations["example.com/kept"] != "yes" {
			t.Fatalf("annotations = %v", svc.Annotations)
		}
	})

	t.Run("nil service config leaves the Service untouched", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{}
		svc, err := BuildService(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if len(svc.Annotations) != 0 || svc.Spec.TrafficDistribution != nil || svc.Spec.SessionAffinity != "" {
			t.Fatalf("unexpected service tuning: annotations=%v td=%v sa=%q", svc.Annotations, svc.Spec.TrafficDistribution, svc.Spec.SessionAffinity)
		}
	})
}

func TestBuildPodDisruptionBudgetOverrides(t *testing.T) {
	scheme := networkTestScheme(t)

	t.Run("minAvailable override clears maxUnavailable", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			PDB: &v1alpha1.WorkerPDBConfig{MinAvailable: ptr.To(intstr.FromString("50%"))},
		}
		pdb, err := BuildPodDisruptionBudget(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if pdb.Spec.MinAvailable == nil || pdb.Spec.MinAvailable.String() != "50%" {
			t.Fatalf("MinAvailable = %v", pdb.Spec.MinAvailable)
		}
		if pdb.Spec.MaxUnavailable != nil {
			t.Fatalf("MaxUnavailable = %v, want nil", pdb.Spec.MaxUnavailable)
		}
	})

	t.Run("maxUnavailable override replaces the default", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{
			PDB: &v1alpha1.WorkerPDBConfig{MaxUnavailable: ptr.To(intstr.FromInt32(2))},
		}
		pdb, err := BuildPodDisruptionBudget(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if pdb.Spec.MaxUnavailable == nil || pdb.Spec.MaxUnavailable.IntVal != 2 {
			t.Fatalf("MaxUnavailable = %v, want 2", pdb.Spec.MaxUnavailable)
		}
		if pdb.Spec.MinAvailable != nil {
			t.Fatalf("MinAvailable = %v, want nil", pdb.Spec.MinAvailable)
		}
	})

	t.Run("empty pdb config keeps the maxUnavailable 1 default", func(t *testing.T) {
		w := baseWorkerForNetwork()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{PDB: &v1alpha1.WorkerPDBConfig{}}
		pdb, err := BuildPodDisruptionBudget(w, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if pdb.Spec.MaxUnavailable == nil || pdb.Spec.MaxUnavailable.IntVal != 1 || pdb.Spec.MinAvailable != nil {
			t.Fatalf("Spec = %+v, want default maxUnavailable 1", pdb.Spec)
		}
	})
}
