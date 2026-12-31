package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

const routeDefaultPathPrefix = "/"

type resolvedParentRef struct {
	namespace   string
	name        string
	sectionName string
}

func (p resolvedParentRef) gatewayKey() string {
	return p.namespace + "/" + p.name
}

type resolvedRoute struct {
	hostnames  []string
	parentRefs []resolvedParentRef
	pathPrefix string
	scheme     string
	url        string
}

// generatedRouteHostname builds a deterministic RFC 1123 single-label
// subdomain under defaultDomain: <name>-<sha256(ns+"\x00"+name)[:12]>.<domain>.
// The 48-bit hash fits within 63 chars for any <= 50-char Worker name
// (50 + 1 + 12 = 63); collisions fail closed via RouteHostConflict.
func generatedRouteHostname(namespace, name, defaultDomain string) string {
	sum := sha256.Sum256([]byte(namespace + "\x00" + name))
	return name + "-" + hex.EncodeToString(sum[:6]) + "." + defaultDomain
}

// canonicalRouteURL formats Worker.status.url without a trailing slash.
func canonicalRouteURL(scheme, hostname, pathPrefix string) string {
	if pathPrefix == "" || pathPrefix == routeDefaultPathPrefix {
		return scheme + "://" + hostname
	}
	return scheme + "://" + hostname + pathPrefix
}

// domainMatchesAllowlist performs a DNS label-boundary match: exact apex or
// subdomain (.<allowed>).
func domainMatchesAllowlist(hostname, allowed string) bool {
	return hostname == allowed || strings.HasSuffix(hostname, "."+allowed)
}

func validateRoutePathPrefix(p string) error {
	if p == "" {
		return fmt.Errorf("spec.route.pathPrefix must not be empty")
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("spec.route.pathPrefix %q must start with \"/\"", p)
	}
	if p == "/" {
		return nil
	}
	if strings.HasSuffix(p, "/") {
		return fmt.Errorf("spec.route.pathPrefix %q must not end with \"/\"", p)
	}
	if strings.Contains(p, "//") {
		return fmt.Errorf("spec.route.pathPrefix %q must not contain \"//\"", p)
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("spec.route.pathPrefix %q must not contain \".\" or \"..\" segments", p)
		}
	}
	return nil
}

func validateRouteHostname(h string) error {
	if h == "" || strings.Contains(h, "*") || !strings.Contains(h, ".") || strings.HasSuffix(h, ".") {
		return fmt.Errorf("hostname %q must be a lowercase FQDN without wildcards", h)
	}
	if errs := validation.IsDNS1123Subdomain(h); len(errs) > 0 {
		return fmt.Errorf("hostname %q is invalid: %s", h, strings.Join(errs, ", "))
	}
	for _, label := range strings.Split(h, ".") {
		if len(label) > 63 || !dnsLabelPattern.MatchString(label) {
			return fmt.Errorf("hostname %q has invalid DNS-1123 label %q", h, label)
		}
	}
	return nil
}

// resolveRoute validates spec.route against manager defaults and tenant
// allowlists, returning either the resolved route or a RouteReady=False
// condition.
func resolveRoute(worker *v1alpha1.Worker, opts RuntimeOptions) (resolvedRoute, *v1alpha1.Condition) {
	fail := func(reason, msg string) (resolvedRoute, *v1alpha1.Condition) {
		return resolvedRoute{}, conditionPointer(NewCondition(CondRouteReady, False, reason, msg))
	}
	route := worker.Spec.Route
	pathPrefix := routeDefaultPathPrefix
	if route.PathPrefix != nil {
		pathPrefix = *route.PathPrefix
	}
	if err := validateRoutePathPrefix(pathPrefix); err != nil {
		return fail(ReasonInvalidResources, err.Error())
	}
	scheme := opts.DefaultRouteScheme
	if scheme == "" {
		scheme = DefaultRouteScheme
	}
	if route.Scheme != nil {
		scheme = *route.Scheme
	}
	if err := ValidateRouteScheme(scheme); err != nil {
		return fail(ReasonInvalidResources, "spec.route.scheme: "+err.Error())
	}

	var hostnames []string
	if len(route.Hostnames) == 0 {
		if opts.DefaultRouteDomain == "" {
			return fail(ReasonInvalidResources, "spec.route.hostnames is empty and --default-route-domain is not configured")
		}
		h := generatedRouteHostname(worker.GetNamespace(), worker.GetName(), opts.DefaultRouteDomain)
		if err := validateRouteHostname(h); err != nil {
			return fail(ReasonInvalidResources, err.Error())
		}
		hostnames = []string{h}
	} else {
		seen := make(map[string]struct{}, len(route.Hostnames))
		for _, h := range route.Hostnames {
			if err := validateRouteHostname(h); err != nil {
				return fail(ReasonInvalidResources, err.Error())
			}
			if _, dup := seen[h]; dup {
				continue
			}
			seen[h] = struct{}{}
			hostnames = append(hostnames, h)
		}
	}

	allowedDomains, err := ParseAllowedRouteDomains(opts.AllowedRouteDomains)
	if err != nil {
		return fail(ReasonInvalidResources, "invalid --allowed-route-domains: "+err.Error())
	}
	if len(allowedDomains) > 0 {
		for _, h := range hostnames {
			matched := false
			for _, allowed := range allowedDomains {
				if domainMatchesAllowlist(h, allowed) {
					matched = true
					break
				}
			}
			if !matched {
				return fail(ReasonRouteDomainNotAllowed, fmt.Sprintf("hostname %q is not allowed by --allowed-route-domains", h))
			}
		}
	} else if opts.DefaultRouteDomain != "" {
		suffix := "." + opts.DefaultRouteDomain
		for _, h := range hostnames {
			if !strings.HasSuffix(h, suffix) {
				return fail(ReasonRouteDomainNotAllowed, fmt.Sprintf("hostname %q must be a subdomain of --default-route-domain %q", h, opts.DefaultRouteDomain))
			}
		}
	}

	var parentRefs []resolvedParentRef
	if len(route.ParentRefs) == 0 {
		if opts.DefaultGateway == "" {
			return fail(ReasonInvalidResources, "spec.route.parentRefs is empty and --default-gateway is not configured")
		}
		gw, err := ParseGatewayRef(opts.DefaultGateway)
		if err != nil {
			return fail(ReasonInvalidResources, "invalid --default-gateway: "+err.Error())
		}
		parentRefs = []resolvedParentRef{{
			namespace:   gw.Namespace,
			name:        gw.Name,
			sectionName: opts.DefaultGatewaySectionName,
		}}
	} else {
		for i, ref := range route.ParentRefs {
			ns := worker.GetNamespace()
			if ref.Namespace != nil && *ref.Namespace != "" {
				ns = *ref.Namespace
			}
			if _, err := ParseGatewayRef(ns + "/" + ref.Name); err != nil {
				return fail(ReasonInvalidResources, fmt.Sprintf("spec.route.parentRefs[%d]: %v", i, err))
			}
			section := ""
			if ref.SectionName != nil {
				section = *ref.SectionName
				if section != "" {
					if err := ValidateSectionName(section); err != nil {
						return fail(ReasonInvalidResources, fmt.Sprintf("spec.route.parentRefs[%d].sectionName: %v", i, err))
					}
				}
			}
			parentRefs = append(parentRefs, resolvedParentRef{
				namespace:   ns,
				name:        ref.Name,
				sectionName: section,
			})
		}
	}

	allowedGateways, err := ParseAllowedRouteGateways(opts.AllowedRouteGateways)
	if err != nil {
		return fail(ReasonInvalidResources, "invalid --allowed-route-gateways: "+err.Error())
	}
	if len(allowedGateways) > 0 {
		for _, pr := range parentRefs {
			matched := false
			for _, ag := range allowedGateways {
				if pr.namespace == ag.Namespace && pr.name == ag.Name {
					matched = true
					break
				}
			}
			if !matched {
				return fail(ReasonRouteParentNotAllowed, fmt.Sprintf("Gateway %s is not allowed by --allowed-route-gateways", pr.gatewayKey()))
			}
		}
	} else {
		var defaultGW GatewayRef
		hasDefaultGW := false
		if opts.DefaultGateway != "" {
			if gw, err := ParseGatewayRef(opts.DefaultGateway); err == nil {
				defaultGW = gw
				hasDefaultGW = true
			}
		}
		for _, pr := range parentRefs {
			sameNS := pr.namespace == worker.GetNamespace()
			isDefault := hasDefaultGW && pr.namespace == defaultGW.Namespace && pr.name == defaultGW.Name
			if !sameNS && !isDefault {
				return fail(ReasonRouteParentNotAllowed, fmt.Sprintf("cross-namespace Gateway %s requires --allowed-route-gateways or --default-gateway", pr.gatewayKey()))
			}
		}
	}

	return resolvedRoute{
		hostnames:  hostnames,
		parentRefs: parentRefs,
		pathPrefix: pathPrefix,
		scheme:     scheme,
		url:        canonicalRouteURL(scheme, hostnames[0], pathPrefix),
	}, nil
}

func listenerOverlaps(a, b string) bool {
	return a == "" || b == "" || a == b
}

func routeClaimsConflict(aParent resolvedParentRef, aHost, aPrefix string, bParent resolvedParentRef, bHost, bPrefix string) bool {
	return aParent.gatewayKey() == bParent.gatewayKey() &&
		listenerOverlaps(aParent.sectionName, bParent.sectionName) &&
		aHost == bHost &&
		aPrefix == bPrefix
}

// workerPrecedes orders two Workers deterministically: oldest
// creationTimestamp wins; ties break by namespace/name.
func workerPrecedes(a, b *v1alpha1.Worker) bool {
	at, bt := a.CreationTimestamp.Time, b.CreationTimestamp.Time
	if !at.Equal(bt) {
		return at.Before(bt)
	}
	ak := a.GetNamespace() + "/" + a.GetName()
	bk := b.GetNamespace() + "/" + b.GetName()
	return ak < bk
}

func extractHTTPRouteClaims(u *unstructured.Unstructured) (parents []resolvedParentRef, hostnames []string, prefixes []string) {
	defaultNS := u.GetNamespace()
	rawParents, _, _ := unstructured.NestedSlice(u.Object, "spec", "parentRefs")
	for _, rp := range rawParents {
		pm, ok := rp.(map[string]any)
		if !ok {
			continue
		}
		if g, ok := pm["group"].(string); ok && g != "" && g != RouteGroup {
			continue
		}
		if k, ok := pm["kind"].(string); ok && k != "" && k != "Gateway" {
			continue
		}
		name, _ := pm["name"].(string)
		if name == "" {
			continue
		}
		ns, _ := pm["namespace"].(string)
		if ns == "" {
			ns = defaultNS
		}
		section, _ := pm["sectionName"].(string)
		parents = append(parents, resolvedParentRef{namespace: ns, name: name, sectionName: section})
	}
	hostnames, _, _ = unstructured.NestedStringSlice(u.Object, "spec", "hostnames")
	rawRules, _, _ := unstructured.NestedSlice(u.Object, "spec", "rules")
	for _, rr := range rawRules {
		rm, ok := rr.(map[string]any)
		if !ok {
			continue
		}
		rawMatches, _, _ := unstructured.NestedSlice(rm, "matches")
		if len(rawMatches) == 0 {
			prefixes = append(prefixes, routeDefaultPathPrefix)
			continue
		}
		for _, m := range rawMatches {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			val, found, _ := unstructured.NestedString(mm, "path", "value")
			if !found || val == "" {
				val = routeDefaultPathPrefix
			}
			prefixes = append(prefixes, val)
		}
	}
	if len(prefixes) == 0 {
		prefixes = []string{routeDefaultPathPrefix}
	}
	return parents, hostnames, prefixes
}

// checkRouteConflicts checks exact (gatewayKey, listenerOverlap, hostname,
// pathPrefix) collisions against all live HTTPRoutes (foreign routes always
// fail closed) and sibling Workers (oldest creationTimestamp, then ns/name).
func (r *WorkerReconciler) checkRouteConflicts(ctx context.Context, worker *v1alpha1.Worker, resolved resolvedRoute) (*v1alpha1.Condition, error) {
	conflict := func(msg string) (*v1alpha1.Condition, error) {
		return conditionPointer(NewCondition(CondRouteReady, False, ReasonRouteHostConflict, msg)), nil
	}

	// 1. Live HTTPRoutes (from leader-only routeCache, falling back to direct.List
	// when CRDs were installed after manager startup).
	routes := newHTTPRouteListUnstructured()
	var listErr error
	if r.routeCache != nil {
		listErr = r.routeCache.List(ctx, routes)
	} else {
		listErr = r.direct.List(ctx, routes)
	}
	if listErr != nil {
		return nil, fmt.Errorf("listing HTTPRoutes for conflict check: %w", listErr)
	}
	for i := range routes.Items {
		live := &routes.Items[i]
		if live.GetDeletionTimestamp() != nil {
			continue
		}
		if live.GetNamespace() == worker.GetNamespace() && live.GetName() == worker.GetName() {
			if IsManaged(live, worker) {
				continue
			}
			// Foreign object under our own name is reported as ForeignObject by applyFreshMemoFor.
			continue
		}
		otherParents, otherHosts, otherPrefixes := extractHTTPRouteClaims(live)
		if len(otherParents) == 0 || len(otherHosts) == 0 {
			continue
		}
		hit := false
		var hitGW, hitHost, hitPrefix string
		for _, mp := range resolved.parentRefs {
			for _, mh := range resolved.hostnames {
				for _, op := range otherParents {
					for _, oh := range otherHosts {
						for _, opx := range otherPrefixes {
							if routeClaimsConflict(mp, mh, resolved.pathPrefix, op, oh, opx) {
								hit = true
								hitGW, hitHost, hitPrefix = mp.gatewayKey(), mh, resolved.pathPrefix
							}
						}
					}
				}
			}
		}
		if !hit {
			continue
		}
		if ref, owned := isOwnedByWorker(live); owned {
			other := &v1alpha1.Worker{}
			err := r.direct.Get(ctx, apitypes.NamespacedName{Namespace: live.GetNamespace(), Name: ref.Name}, other)
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("reading sibling Worker %s/%s: %w", live.GetNamespace(), ref.Name, err)
			}
			if other.GetUID() != ref.UID {
				// Stale route left by a deleted predecessor with the same name:
				// treat it as foreign (fail closed).
				return conflict(fmt.Sprintf("route (%s, %s, %s) conflicts with foreign HTTPRoute %s/%s", hitGW, hitHost, hitPrefix, live.GetNamespace(), live.GetName()))
			}
			if other.GetDeletionTimestamp() != nil || other.Spec.Route == nil {
				continue
			}
			if workerPrecedes(other, worker) {
				return conflict(fmt.Sprintf("route (%s, %s, %s) conflicts with Worker %s/%s", hitGW, hitHost, hitPrefix, other.GetNamespace(), other.GetName()))
			}
			continue
		}
		return conflict(fmt.Sprintf("route (%s, %s, %s) conflicts with foreign HTTPRoute %s/%s", hitGW, hitHost, hitPrefix, live.GetNamespace(), live.GetName()))
	}

	// 2. Sibling Workers claiming the same hostname via RouteHostIndex (covers
	// Workers whose HTTPRoute has not been applied yet).
	seen := map[apitypes.NamespacedName]bool{}
	for _, host := range resolved.hostnames {
		list := &v1alpha1.WorkerList{}
		if err := r.client.List(ctx, list, ctrlclient.MatchingFields{RouteHostIndex: host}); err != nil {
			continue
		}
		for i := range list.Items {
			other := &list.Items[i]
			if other.GetNamespace() == worker.GetNamespace() && other.GetName() == worker.GetName() {
				continue
			}
			nn := apitypes.NamespacedName{Namespace: other.GetNamespace(), Name: other.GetName()}
			if seen[nn] || other.GetDeletionTimestamp() != nil || other.Spec.Route == nil {
				continue
			}
			seen[nn] = true
			otherResolved, inv := resolveRoute(other, r.runtime)
			if inv != nil {
				continue
			}
			for _, mp := range resolved.parentRefs {
				for _, mh := range resolved.hostnames {
					for _, op := range otherResolved.parentRefs {
						for _, oh := range otherResolved.hostnames {
							if routeClaimsConflict(mp, mh, resolved.pathPrefix, op, oh, otherResolved.pathPrefix) && workerPrecedes(other, worker) {
								return conflict(fmt.Sprintf("route (%s, %s, %s) conflicts with Worker %s/%s", mp.gatewayKey(), mh, resolved.pathPrefix, other.GetNamespace(), other.GetName()))
							}
						}
					}
				}
			}
		}
	}
	return nil, nil
}

// BuildHTTPRoute constructs the desired unstructured Gateway API v1 HTTPRoute
// pointing at the Worker's managed ClusterIP Service (<name>:80).
func BuildHTTPRoute(worker *v1alpha1.Worker, resolved resolvedRoute, scheme *runtime.Scheme) (*unstructured.Unstructured, error) {
	u := newHTTPRouteUnstructured()
	u.SetNamespace(worker.GetNamespace())
	u.SetName(worker.GetName())
	if err := own(u, worker, ComponentHTTPRoute, scheme); err != nil {
		return nil, err
	}
	parentRefs := make([]any, 0, len(resolved.parentRefs))
	for _, pr := range resolved.parentRefs {
		entry := map[string]any{
			"group": RouteGroup,
			"kind":  "Gateway",
			"name":  pr.name,
		}
		if pr.namespace != worker.GetNamespace() {
			entry["namespace"] = pr.namespace
		}
		if pr.sectionName != "" {
			entry["sectionName"] = pr.sectionName
		}
		parentRefs = append(parentRefs, entry)
	}
	hostnames := make([]any, 0, len(resolved.hostnames))
	for _, h := range resolved.hostnames {
		hostnames = append(hostnames, h)
	}
	u.Object["spec"] = map[string]any{
		"parentRefs": parentRefs,
		"hostnames":  hostnames,
		"rules": []any{
			map[string]any{
				"matches": []any{
					map[string]any{
						"path": map[string]any{
							"type":  "PathPrefix",
							"value": resolved.pathPrefix,
						},
					},
				},
				"backendRefs": []any{
					map[string]any{
						"group":  "",
						"kind":   "Service",
						"name":   worker.GetName(),
						"port":   int64(80),
						"weight": int64(1),
					},
				},
			},
		},
	}
	return u, nil
}

// evaluateRouteStatus computes RouteReady from HTTPRoute.status.parents.
func evaluateRouteStatus(live *unstructured.Unstructured, resolved resolvedRoute) v1alpha1.Condition {
	parents, _, _ := unstructured.NestedSlice(live.Object, "status", "parents")
	defaultNS := live.GetNamespace()
	matchedCount := 0
	for _, want := range resolved.parentRefs {
		var matched map[string]any
		for _, rp := range parents {
			pm, ok := rp.(map[string]any)
			if !ok {
				continue
			}
			pr, _, _ := unstructured.NestedMap(pm, "parentRef")
			name, _ := pr["name"].(string)
			ns, _ := pr["namespace"].(string)
			if ns == "" {
				ns = defaultNS
			}
			sec, _ := pr["sectionName"].(string)
			if name == want.name && ns == want.namespace && sec == want.sectionName {
				matched = pm
				break
			}
		}
		if matched == nil {
			continue
		}
		conds, _, _ := unstructured.NestedSlice(matched, "conditions")
		accepted := ""
		acceptedReason, acceptedMsg := "", ""
		resolvedRefs := ""
		resolvedReason, resolvedMsg := "", ""
		for _, rc := range conds {
			cm, ok := rc.(map[string]any)
			if !ok {
				continue
			}
			ctype, _ := cm["type"].(string)
			status, _ := cm["status"].(string)
			reason, _ := cm["reason"].(string)
			msg, _ := cm["message"].(string)
			switch ctype {
			case "Accepted":
				accepted, acceptedReason, acceptedMsg = status, reason, msg
			case "ResolvedRefs":
				resolvedRefs, resolvedReason, resolvedMsg = status, reason, msg
			}
		}
		if accepted == False {
			detail := acceptedReason
			if acceptedMsg != "" {
				detail += ": " + acceptedMsg
			}
			return NewCondition(CondRouteReady, False, ReasonRouteRejected, fmt.Sprintf("Gateway %s rejected HTTPRoute (%s)", want.gatewayKey(), detail))
		}
		if resolvedRefs == False {
			detail := resolvedReason
			if resolvedMsg != "" {
				detail += ": " + resolvedMsg
			}
			return NewCondition(CondRouteReady, False, ReasonRouteRejected, fmt.Sprintf("Gateway %s could not resolve HTTPRoute refs (%s)", want.gatewayKey(), detail))
		}
		if accepted == True {
			matchedCount++
		}
	}
	if matchedCount == len(resolved.parentRefs) && len(resolved.parentRefs) > 0 {
		return NewCondition(CondRouteReady, True, "", fmt.Sprintf("HTTPRoute accepted by %d Gateway parent(s)", matchedCount))
	}
	return NewCondition(CondRouteReady, Unknown, ReasonReconciling, "waiting for Gateway controller to accept HTTPRoute")
}

// routeResult captures the output of reconcileRoute for reconcileFleet.
type routeResult struct {
	cond      *v1alpha1.Condition
	url       *string
	clearURL  bool
	clearCond bool
	requeue   time.Duration
}

// reconcileRoute reconciles or removes the optional managed Gateway API
// HTTPRoute for worker.
func (r *WorkerReconciler) reconcileRoute(ctx context.Context, worker *v1alpha1.Worker) (routeResult, error) {
	if worker.Spec.Route == nil {
		available, err := r.discovery.isAvailable(r.currentTime())
		if err != nil {
			return routeResult{}, err
		}
		if available {
			if err := r.removeByName(ctx, worker, newHTTPRouteUnstructured(), worker.GetName()); err != nil {
				return routeResult{}, err
			}
		}
		return routeResult{clearURL: true, clearCond: true}, nil
	}

	available, err := r.discovery.isAvailable(r.currentTime())
	if err != nil {
		return routeResult{}, fmt.Errorf("probing Gateway API discovery: %w", err)
	}
	if !available {
		cond := NewCondition(CondRouteReady, False, ReasonGatewayAPINotInstalled,
			fmt.Sprintf("Gateway API resource %s (%s) is not installed in this cluster", RouteResource, RouteGroupVersion))
		return routeResult{cond: &cond, requeue: r.projectionDelay()}, nil
	}
	resolved, invalidCond := resolveRoute(worker, r.runtime)
	if invalidCond != nil {
		return routeResult{cond: invalidCond}, nil
	}
	conflictCond, err := r.checkRouteConflicts(ctx, worker, resolved)
	if err != nil {
		return routeResult{}, err
	}
	if conflictCond != nil {
		return routeResult{cond: conflictCond, requeue: r.projectionDelay()}, nil
	}
	desired, err := BuildHTTPRoute(worker, resolved, r.client.Scheme())
	if err != nil {
		return routeResult{}, err
	}
	appliedObj, failed, err := r.applyFreshMemoFor(ctx, worker, desired, CondRouteReady)
	if err != nil {
		return routeResult{}, err
	}
	if failed != nil {
		return routeResult{cond: failed, requeue: r.projectionDelay()}, nil
	}
	r.clearKnownProjection(RouteKind, worker.GetNamespace(), worker.GetName())
	noteRouteIngressBlocked(r.recorder, worker)

	cond := evaluateRouteStatus(appliedObj.(*unstructured.Unstructured), resolved)
	var requeue time.Duration
	if r.routeCache == nil {
		r.logRouteRestartNotice(ctx)
		requeue = r.projectionDelay()
	}
	return routeResult{
		cond:    &cond,
		url:     ptr.To(resolved.url),
		requeue: requeue,
	}, nil
}
