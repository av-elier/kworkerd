package controller

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// NetworkPolicyName returns the name of the managed cluster NetworkPolicy.
func NetworkPolicyName(worker *v1alpha1.Worker) string {
	return worker.GetName() + "-cluster"
}

// BuildService constructs the ClusterIP Service exposing port 80 -> http (8787).
func BuildService(worker *v1alpha1.Worker, scheme *runtime.Scheme) (*corev1.Service, error) {
	svc := &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      worker.GetName(),
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: podLabels(worker),
			Ports: []corev1.ServicePort{{
				Name:       "http",
				Port:       80,
				TargetPort: intstr.FromString("http"),
				Protocol:   corev1.ProtocolTCP,
			}},
		},
	}
	if rt := worker.Spec.Runtime; rt != nil && rt.Service != nil {
		if len(rt.Service.Annotations) > 0 {
			// Reserved prefixes are stripped defensively on top of the CEL
			// rule and the resolveResources validation.
			anns := make(map[string]string, len(rt.Service.Annotations))
			for k, v := range rt.Service.Annotations {
				if strings.HasPrefix(k, ReservedAnnotationPrefix) {
					continue
				}
				anns[k] = v
			}
			if len(anns) > 0 {
				svc.Annotations = anns
			}
		}
		if rt.Service.TrafficDistribution != nil {
			// Kubernetes 1.33+; older API servers refuse client-side SSA
			// apply because the field is absent from their OpenAPI schema.
			svc.Spec.TrafficDistribution = ptr.To(*rt.Service.TrafficDistribution)
		}
		if rt.Service.SessionAffinity != nil {
			svc.Spec.SessionAffinity = corev1.ServiceAffinity(*rt.Service.SessionAffinity)
		}
	}
	if err := own(svc, worker, ComponentService, scheme); err != nil {
		return nil, err
	}
	return svc, nil
}

// convertPeerSelector converts a PeerSelector, preserving non-nil empty
// selectors (which mean "match all" in Kubernetes NetworkPolicy).
func convertPeerSelector(in *v1alpha1.PeerSelector) *metav1.LabelSelector {
	if in == nil {
		return nil
	}
	out := &metav1.LabelSelector{}
	if len(in.MatchLabels) > 0 {
		out.MatchLabels = make(map[string]string, len(in.MatchLabels))
		for k, v := range in.MatchLabels {
			out.MatchLabels[k] = v
		}
	}
	if len(in.MatchExpressions) > 0 {
		out.MatchExpressions = make([]metav1.LabelSelectorRequirement, 0, len(in.MatchExpressions))
		for _, expr := range in.MatchExpressions {
			req := metav1.LabelSelectorRequirement{
				Key:      expr.Key,
				Operator: metav1.LabelSelectorOperator(expr.Operator),
			}
			if len(expr.Values) > 0 {
				req.Values = append([]string(nil), expr.Values...)
			}
			out.MatchExpressions = append(out.MatchExpressions, req)
		}
	}
	return out
}

// convertIngressPeers validates CIDR fields and converts Worker IngressPeers
// to Kubernetes NetworkPolicyPeers.
func convertIngressPeers(in []v1alpha1.IngressPeer) ([]netv1.NetworkPolicyPeer, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]netv1.NetworkPolicyPeer, 0, len(in))
	for i, p := range in {
		peer := netv1.NetworkPolicyPeer{
			NamespaceSelector: convertPeerSelector(p.NamespaceSelector),
			PodSelector:       convertPeerSelector(p.PodSelector),
		}
		if p.IPBlock != nil {
			if _, err := netip.ParsePrefix(p.IPBlock.CIDR); err != nil {
				return nil, fmt.Errorf("spec.runtime.networkPolicy.httpIngressFrom[%d].ipBlock.cidr %q is not a valid CIDR: %w", i, p.IPBlock.CIDR, err)
			}
			block := &netv1.IPBlock{CIDR: p.IPBlock.CIDR}
			for j, ex := range p.IPBlock.Except {
				if _, err := netip.ParsePrefix(ex); err != nil {
					return nil, fmt.Errorf("spec.runtime.networkPolicy.httpIngressFrom[%d].ipBlock.except[%d] %q is not a valid CIDR: %w", i, j, ex, err)
				}
				block.Except = append(block.Except, ex)
			}
			peer.IPBlock = block
		}
		out = append(out, peer)
	}
	return out, nil
}

// BuildNetworkPolicy constructs the ingress-only NetworkPolicy isolating
// cluster RPC port 7000 strictly to pods of this Worker and scoping HTTP port
// 8787 according to spec.runtime.networkPolicy.httpIngressFrom (omitted = open,
// explicit empty slice [] = deny all by omitting the 8787 rule).
func BuildNetworkPolicy(worker *v1alpha1.Worker, scheme *runtime.Scheme) (*netv1.NetworkPolicy, error) {
	labels := podLabels(worker)
	tcp := corev1.ProtocolTCP
	ingress := []netv1.NetworkPolicyIngressRule{{
		Ports: []netv1.NetworkPolicyPort{{Protocol: &tcp, Port: ptr.To(intstr.FromInt32(ClusterPort))}},
		From:  []netv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: labels}}},
	}}

	var rawPeers []v1alpha1.IngressPeer
	if worker.Spec.Runtime != nil && worker.Spec.Runtime.NetworkPolicy != nil {
		rawPeers = worker.Spec.Runtime.NetworkPolicy.HTTPIngressFrom
	}
	// nil = unrestricted :8787; non-nil empty [] = deny all HTTP ingress.
	if rawPeers == nil {
		ingress = append(ingress, netv1.NetworkPolicyIngressRule{
			Ports: []netv1.NetworkPolicyPort{{Protocol: &tcp, Port: ptr.To(intstr.FromInt32(HTTPPort))}},
		})
	} else if len(rawPeers) > 0 {
		peers, err := convertIngressPeers(rawPeers)
		if err != nil {
			return nil, err
		}
		ingress = append(ingress, netv1.NetworkPolicyIngressRule{
			Ports: []netv1.NetworkPolicyPort{{Protocol: &tcp, Port: ptr.To(intstr.FromInt32(HTTPPort))}},
			From:  peers,
		})
	}

	np := &netv1.NetworkPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      NetworkPolicyName(worker),
		},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: labels},
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress},
			Ingress:     ingress,
		},
	}
	if err := own(np, worker, ComponentNetworkPolicy, scheme); err != nil {
		return nil, err
	}
	return np, nil
}

// BuildPodDisruptionBudget constructs the PDB created whenever desired
// replicas >= 2. The default is maxUnavailable: 1; spec.runtime.pdb overrides
// it with exactly one of minAvailable or maxUnavailable.
func BuildPodDisruptionBudget(worker *v1alpha1.Worker, scheme *runtime.Scheme) (*policyv1.PodDisruptionBudget, error) {
	spec := policyv1.PodDisruptionBudgetSpec{
		MaxUnavailable: ptr.To(intstr.FromInt32(1)),
		Selector:       &metav1.LabelSelector{MatchLabels: podLabels(worker)},
	}
	if rt := worker.Spec.Runtime; rt != nil && rt.PDB != nil {
		switch {
		case rt.PDB.MinAvailable != nil:
			minAvailable := *rt.PDB.MinAvailable
			spec.MinAvailable = &minAvailable
			spec.MaxUnavailable = nil
		case rt.PDB.MaxUnavailable != nil:
			maxUnavailable := *rt.PDB.MaxUnavailable
			spec.MaxUnavailable = &maxUnavailable
		}
	}
	pdb := &policyv1.PodDisruptionBudget{
		TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudget"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: worker.GetNamespace(),
			Name:      worker.GetName(),
		},
		Spec: spec,
	}
	if err := own(pdb, worker, ComponentPDB, scheme); err != nil {
		return nil, err
	}
	return pdb, nil
}

// deleteManagedResult deletes the object named by probe only when it is
// classified as Managed by owner, attaching UID and resourceVersion
// preconditions so a Foreign object created or replaced concurrently is never
// deleted. It reports safeToCacheAbsent=true only when the object was Missing
// or a Managed object was deleted (never for a Foreign object).
func deleteManagedResult(ctx context.Context, direct ctrlclient.Client, scheme *runtime.Scheme, owner, probe ctrlclient.Object) (bool, error) {
	state, live, _, err := classifyLive(ctx, direct, scheme, owner, probe)
	if err != nil {
		return false, err
	}
	if state == Missing {
		return true, nil
	}
	if state != Managed {
		return false, nil
	}
	uid := live.GetUID()
	rv := live.GetResourceVersion()
	err = direct.Delete(ctx, live, &ctrlclient.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv},
	})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if apierrors.IsConflict(err) {
		return false, ErrConflict
	}
	if err != nil {
		return false, fmt.Errorf("deleting %s/%s: %w", live.GetNamespace(), live.GetName(), err)
	}
	return true, nil
}

// deleteManaged deletes the object named by probe only when it is classified
// as Managed by owner, attaching UID and resourceVersion preconditions so a
// Foreign object created or replaced concurrently is never deleted.
func deleteManaged(ctx context.Context, direct ctrlclient.Client, scheme *runtime.Scheme, owner, probe ctrlclient.Object) error {
	_, err := deleteManagedResult(ctx, direct, scheme, owner, probe)
	return err
}
