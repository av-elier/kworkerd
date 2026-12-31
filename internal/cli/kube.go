package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

const (
	// CLIFieldManager is distinct from the operator's "kworkerd" manager so the
	// CLI never silently steals controller- or GitOps-owned fields.
	CLIFieldManager = "kworkerd-cli"

	labelManagedBy = "app.kubernetes.io/managed-by"
	labelComponent = "app.kubernetes.io/component"
	labelName      = "app.kubernetes.io/name"

	managedByValue   = "kworkerd"
	componentWorkerd = "workerd"
	stageContainer   = "stage"
	workerdContainer = "workerd"
	workerdHTTPPort  = 8787

	maxInlineCodeBytes     = 65536
	maxInlineWranglerBytes = 16384
)

var workerGVR = schema.GroupVersionResource{
	Group:    "kworkerd.io",
	Version:  "v1alpha1",
	Resource: "workers",
}

// KubeFlags holds standard kubectl/clientcmd override flags (also forwarded
// when invoked as a `kubectl kworkerd` plugin).
type KubeFlags struct {
	Kubeconfig            string
	Context               string
	Namespace             string
	Server                string
	Token                 string
	User                  string
	Cluster               string
	Impersonate           string
	CertificateAuthority  string
	InsecureSkipTLSVerify bool
}

// KubeClients bundles typed and dynamic clients plus an optional port-forward
// runner (injected in unit tests).
type KubeClients struct {
	RestConfig *rest.Config
	Kube       kubernetes.Interface
	Dynamic    dynamic.Interface
	Namespace  string
	PFRunner   PortForwardRunner
}

// PortForwardRunner opens a loopback-only tunnel to podName:remotePort on
// localPort and blocks until stopCh closes or the connection breaks.
type PortForwardRunner interface {
	Forward(ctx context.Context, ns, podName string, localPort, remotePort int, readyCh chan<- int, errOut io.Writer) error
}

// NewKubeClients builds clients from standard kubeconfig loading rules plus
// explicit clientcmd overrides.
func NewKubeClients(f KubeFlags) (*KubeClients, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if f.Kubeconfig != "" {
		loadingRules.ExplicitPath = f.Kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{}
	if f.Context != "" {
		overrides.CurrentContext = f.Context
	}
	if f.Namespace != "" {
		overrides.Context.Namespace = f.Namespace
	}
	if f.Cluster != "" {
		overrides.Context.Cluster = f.Cluster
	}
	if f.User != "" {
		overrides.Context.AuthInfo = f.User
	}
	if f.Server != "" {
		overrides.ClusterInfo.Server = f.Server
	}
	if f.CertificateAuthority != "" {
		overrides.ClusterInfo.CertificateAuthority = f.CertificateAuthority
	}
	if f.InsecureSkipTLSVerify {
		overrides.ClusterInfo.InsecureSkipTLSVerify = true
	}
	if f.Token != "" {
		overrides.AuthInfo.Token = f.Token
	}
	if f.Impersonate != "" {
		overrides.AuthInfo.Impersonate = f.Impersonate
	}

	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
	restCfg, err := cc.ClientConfig()
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to load kubeconfig"}
	}
	ns := f.Namespace
	if ns == "" {
		if ctxNS, _, nsErr := cc.Namespace(); nsErr == nil && ctxNS != "" {
			ns = ctxNS
		} else {
			ns = "default"
		}
	}
	kubeCli, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to initialize Kubernetes client"}
	}
	dynCli, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return nil, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to initialize dynamic Kubernetes client"}
	}
	return &KubeClients{
		RestConfig: restCfg,
		Kube:       kubeCli,
		Dynamic:    dynCli,
		Namespace:  ns,
		PFRunner:   spdyPortForwardRunner{restCfg: restCfg},
	}, nil
}

// workerStatusURL reads status.url from an unstructured Worker CR without
// coupling the CLI to CRD Go structs (forward-compatible with spec.route ->
// status.url in v0.5.0).
func workerStatusURL(u *unstructured.Unstructured) string {
	if u == nil {
		return ""
	}
	s, found, err := unstructured.NestedString(u.Object, "status", "url")
	if !found || err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func workerdPodSelector(workerName string) string {
	return labels.SelectorFromSet(labels.Set{
		labelManagedBy: managedByValue,
		labelComponent: componentWorkerd,
		labelName:      workerName,
	}).String()
}

// ApplyWorkerOptions configures Server-Side Apply of a Worker CR.
type ApplyWorkerOptions struct {
	Namespace      string
	WorkerName     string
	OCIReference   string
	InlineCode     string
	InlineWrangler string
	StoreRef       string
	Replicas       *int32
	ForceConflicts bool
	DryRun         bool
	BaseManifest   *unstructured.Unstructured
	WarningSink    io.Writer
}

// ApplyWorkerResult reports the resulting Worker state after SSA (or server dry-run).
type ApplyWorkerResult struct {
	Worker *unstructured.Unstructured
	URL    string
	Phase  string
	Ready  string
}

// ApplyWorkerSSA builds the minimal Worker apply object (omitting
// spec.runtime.replicas unless opts.Replicas is explicitly set, and never
// touching status), applies it with fieldManager="kworkerd-cli" (without
// ForceOwnership unless opts.ForceConflicts), warns on Argo CD / Flux tracking
// annotations, and updates replicas on existing Workers through /scale.
func ApplyWorkerSSA(ctx context.Context, kc *KubeClients, opts ApplyWorkerOptions) (ApplyWorkerResult, error) {
	if opts.Namespace == "" {
		opts.Namespace = kc.Namespace
	}
	if !stagercontract.ValidWorkerName(opts.WorkerName) {
		return ApplyWorkerResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid worker name"}
	}
	if (opts.OCIReference == "") == (opts.InlineCode == "") {
		return ApplyWorkerResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "exactly one of OCI reference or inline code is required"}
	}
	if opts.InlineCode != "" {
		if len(opts.InlineCode) > maxInlineCodeBytes {
			return ApplyWorkerResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "inline code exceeds 65536 UTF-8 bytes"}
		}
		if len(opts.InlineWrangler) > maxInlineWranglerBytes {
			return ApplyWorkerResult{}, &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "inline wrangler.json exceeds 16384 UTF-8 bytes"}
		}
	}

	// Check existing object for GitOps tracking annotations and /scale handling.
	existing, getErr := kc.Dynamic.Resource(workerGVR).Namespace(opts.Namespace).Get(ctx, opts.WorkerName, metav1.GetOptions{})
	exists := getErr == nil
	if getErr != nil && !apierrors.IsNotFound(getErr) {
		return ApplyWorkerResult{}, fmt.Errorf("getting Worker %s/%s: %w", opts.Namespace, opts.WorkerName, getErr)
	}
	if exists && opts.WarningSink != nil {
		anns := existing.GetAnnotations()
		if anns["argocd.argoproj.io/tracking-id"] != "" {
			_, _ = fmt.Fprintf(opts.WarningSink, "warning: Worker %s/%s is tracked by Argo CD; direct apply may drift from GitOps\n", opts.Namespace, opts.WorkerName)
		}
		if anns["kustomize.toolkit.fluxcd.io/name"] != "" || anns["helm.toolkit.fluxcd.io/name"] != "" {
			_, _ = fmt.Fprintf(opts.WarningSink, "warning: Worker %s/%s is tracked by Flux; direct apply may drift from GitOps\n", opts.Namespace, opts.WorkerName)
		}
	}

	obj := buildWorkerApplyObject(opts, exists)
	payload, err := json.Marshal(obj.Object)
	if err != nil {
		return ApplyWorkerResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "failed to encode Worker apply payload"}
	}

	patchOpts := metav1.PatchOptions{
		FieldManager: CLIFieldManager,
	}
	if opts.ForceConflicts {
		f := true
		patchOpts.Force = &f
	}
	if opts.DryRun {
		patchOpts.DryRun = []string{metav1.DryRunAll}
	}

	applied, err := kc.Dynamic.Resource(workerGVR).Namespace(opts.Namespace).Patch(ctx, opts.WorkerName, types.ApplyPatchType, payload, patchOpts)
	if err != nil {
		if apierrors.IsConflict(err) {
			return ApplyWorkerResult{}, &stagercontract.StagerError{
				Code: stagercontract.ExitFailed,
				Msg:  formatSSAConflict(err),
			}
		}
		return ApplyWorkerResult{}, fmt.Errorf("applying Worker %s/%s: %w", opts.Namespace, opts.WorkerName, err)
	}

	// For existing Workers, update replicas strictly via the /scale subresource
	// so kworkerd-cli never battles HPA/KEDA/GitOps over parent spec.runtime.replicas.
	if exists && opts.Replicas != nil {
		scalePayload, _ := json.Marshal(map[string]any{
			"spec": map[string]any{"replicas": *opts.Replicas},
		})
		scaleOpts := metav1.PatchOptions{FieldManager: CLIFieldManager}
		if opts.DryRun {
			scaleOpts.DryRun = []string{metav1.DryRunAll}
		}
		if _, err := kc.Dynamic.Resource(workerGVR).Namespace(opts.Namespace).Patch(ctx, opts.WorkerName, types.MergePatchType, scalePayload, scaleOpts, "scale"); err != nil {
			return ApplyWorkerResult{}, fmt.Errorf("scaling Worker %s/%s via /scale: %w", opts.Namespace, opts.WorkerName, err)
		}
	}

	return ApplyWorkerResult{
		Worker: applied,
		URL:    workerStatusURL(applied),
		Phase:  nestedStringOr(applied, "status", "phase"),
		Ready:  readyConditionStatus(applied),
	}, nil
}

func buildWorkerApplyObject(opts ApplyWorkerOptions, exists bool) *unstructured.Unstructured {
	var base map[string]any
	if opts.BaseManifest != nil {
		base = opts.BaseManifest.DeepCopy().Object
		delete(base, "status")
		if meta, ok := base["metadata"].(map[string]any); ok {
			delete(meta, "resourceVersion")
			delete(meta, "uid")
			delete(meta, "creationTimestamp")
			delete(meta, "generation")
			delete(meta, "managedFields")
		}
		// Never silently re-assert spec.runtime.replicas from a base manifest
		// when unset OR on existing Workers (existing Workers scale strictly via /scale).
		if opts.Replicas == nil || exists {
			unstructured.RemoveNestedField(base, "spec", "runtime", "replicas")
		}
	} else {
		base = map[string]any{
			"apiVersion": "kworkerd.io/v1alpha1",
			"kind":       "Worker",
			"metadata": map[string]any{
				"name":      opts.WorkerName,
				"namespace": opts.Namespace,
			},
			"spec": map[string]any{},
		}
	}
	_ = unstructured.SetNestedField(base, "kworkerd.io/v1alpha1", "apiVersion")
	_ = unstructured.SetNestedField(base, "Worker", "kind")
	_ = unstructured.SetNestedField(base, opts.WorkerName, "metadata", "name")
	_ = unstructured.SetNestedField(base, opts.Namespace, "metadata", "namespace")

	if opts.OCIReference != "" {
		unstructured.RemoveNestedField(base, "spec", "source", "inline")
		_ = unstructured.SetNestedField(base, opts.OCIReference, "spec", "source", "oci", "reference")
	} else {
		unstructured.RemoveNestedField(base, "spec", "source", "oci")
		_ = unstructured.SetNestedField(base, opts.InlineCode, "spec", "source", "inline", "code")
		if opts.InlineWrangler != "" {
			_ = unstructured.SetNestedField(base, opts.InlineWrangler, "spec", "source", "inline", "wranglerJson")
		}
	}
	if opts.StoreRef != "" {
		_ = unstructured.SetNestedField(base, opts.StoreRef, "spec", "storage", "storeRef")
	}
	// Only write spec.runtime.replicas on create; existing Workers scale via /scale.
	if opts.Replicas != nil && !exists {
		_ = unstructured.SetNestedField(base, int64(*opts.Replicas), "spec", "runtime", "replicas")
	}
	return &unstructured.Unstructured{Object: base}
}

func formatSSAConflict(err error) string {
	var managers []string
	var se *apierrors.StatusError
	if errors.As(err, &se) && se.ErrStatus.Details != nil {
		seen := map[string]bool{}
		for _, c := range se.ErrStatus.Details.Causes {
			if c.Message != "" && !seen[c.Message] {
				seen[c.Message] = true
				managers = append(managers, c.Message)
			}
		}
	}
	if len(managers) > 0 {
		return fmt.Sprintf("server-side apply conflict (%s); pass --force-conflicts to take ownership", strings.Join(managers, "; "))
	}
	return "server-side apply conflict with existing field manager; pass --force-conflicts to take ownership"
}

// WaitOptions configures rollout waiting after `kworkerd deploy --apply`.
type WaitOptions struct {
	Namespace string
	Name      string
	Timeout   time.Duration
	PollEvery time.Duration
	Out       io.Writer
	Now       func() time.Time
}

// WaitForWorker polls Worker status until Ready=True, a terminal failure
// occurs (returning exit 10/11/12 for mapped stager reasons or 1 otherwise),
// or Timeout elapses.
func WaitForWorker(ctx context.Context, kc *KubeClients, opts WaitOptions) (ApplyWorkerResult, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 3 * time.Minute
	}
	poll := opts.PollEvery
	if poll <= 0 {
		poll = 1 * time.Second
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	deadline := nowFn().Add(opts.Timeout)
	var lastSummary string

	for {
		u, err := kc.Dynamic.Resource(workerGVR).Namespace(opts.Namespace).Get(ctx, opts.Name, metav1.GetOptions{})
		if err != nil {
			return ApplyWorkerResult{}, fmt.Errorf("reading Worker status: %w", err)
		}
		phase := nestedStringOr(u, "status", "phase")
		ready := readyConditionStatus(u)
		gen := u.GetGeneration()
		obsGen, _, _ := unstructured.NestedInt64(u.Object, "status", "observedGeneration")
		readyRep, _, _ := unstructured.NestedInt64(u.Object, "status", "readyReplicas")
		desRep, _, _ := unstructured.NestedInt64(u.Object, "status", "desiredReplicas")
		urlStr := workerStatusURL(u)

		summary := fmt.Sprintf("phase=%s ready=%s replicas=%d/%d url=%s", phase, ready, readyRep, desRep, urlStr)
		if opts.Out != nil && summary != lastSummary {
			lastSummary = summary
			if urlStr != "" {
				_, _ = fmt.Fprintf(opts.Out, "  status: phase=%s ready=%s replicas=%d/%d url=%s\n", orDash(phase), orDash(ready), readyRep, desRep, urlStr)
			} else {
				_, _ = fmt.Fprintf(opts.Out, "  status: phase=%s ready=%s replicas=%d/%d\n", orDash(phase), orDash(ready), readyRep, desRep)
			}
		}

		if obsGen >= gen {
			if ready == "True" && (phase == "Ready" || phase == "") {
				return ApplyWorkerResult{Worker: u, URL: urlStr, Phase: phase, Ready: ready}, nil
			}
			if code, reason, failed := terminalFailureFromWorker(u); failed {
				return ApplyWorkerResult{Worker: u, URL: urlStr, Phase: phase, Ready: ready}, &stagercontract.StagerError{
					Code: code,
					Msg:  fmt.Sprintf("Worker %s/%s failed (%s); inspect with: kworkerd tail %s -n %s", opts.Namespace, opts.Name, reason, opts.Name, opts.Namespace),
				}
			}
		}

		if !nowFn().Before(deadline) {
			return ApplyWorkerResult{Worker: u, URL: urlStr, Phase: phase, Ready: ready}, &stagercontract.StagerError{
				Code: stagercontract.ExitFailed,
				Msg:  fmt.Sprintf("timed out waiting for Worker %s/%s to become Ready; inspect with: kworkerd tail %s -n %s", opts.Namespace, opts.Name, opts.Name, opts.Namespace),
			}
		}

		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ApplyWorkerResult{}, &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "wait cancelled"}
		case <-timer.C:
		}
	}
}

func terminalFailureFromWorker(u *unstructured.Unstructured) (exitCode int, reason string, failed bool) {
	phase := nestedStringOr(u, "status", "phase")
	if phase == "Suspended" || phase == "Purging" {
		return stagercontract.ExitFailed, "phase=" + phase, true
	}
	conds := extractConditions(u)
	for _, c := range conds {
		if c.Status != "False" {
			continue
		}
		switch c.Reason {
		case stagercontract.ReasonWranglerJsonInvalid:
			return stagercontract.ExitWranglerJsonInvalid, c.Reason, true
		case stagercontract.ReasonBindingNameConflict:
			return stagercontract.ExitBindingNameConflict, c.Reason, true
		case stagercontract.ReasonBundleTooLarge:
			return stagercontract.ExitBundleTooLarge, c.Reason, true
		}
	}
	if phase == "Degraded" || phase == "Failed" {
		for _, c := range conds {
			if c.Type == "Ready" && c.Status == "False" && c.Reason != "" {
				return stagercontract.ExitFailed, c.Reason, true
			}
		}
		return stagercontract.ExitFailed, "phase=" + phase, true
	}
	return 0, "", false
}

// ConditionSummary is the sanitized condition representation in `status --json`.
type ConditionSummary struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// WorkerStatusSummary is the structured view emitted by `kworkerd status`.
type WorkerStatusSummary struct {
	Name            string             `json:"name"`
	Namespace       string             `json:"namespace"`
	Phase           string             `json:"phase"`
	Ready           string             `json:"ready"`
	Replicas        int32              `json:"replicas"`
	DesiredReplicas int32              `json:"desiredReplicas"`
	ReadyReplicas   int32              `json:"readyReplicas"`
	Channel         string             `json:"channel,omitempty"`
	Source          string             `json:"source"`
	URL             string             `json:"url,omitempty"`
	StoreName       string             `json:"storeName,omitempty"`
	StoreUID        string             `json:"storeUID,omitempty"`
	BucketPrefix    string             `json:"bucketPrefix,omitempty"`
	ServiceName     string             `json:"serviceName,omitempty"`
	WorkerdImage    string             `json:"workerdImage,omitempty"`
	Conditions      []ConditionSummary `json:"conditions,omitempty"`
	Age             string             `json:"age"`
}

// SummarizeWorker converts an unstructured Worker into WorkerStatusSummary.
func SummarizeWorker(u *unstructured.Unstructured, now time.Time) WorkerStatusSummary {
	rep, _, _ := unstructured.NestedInt64(u.Object, "status", "replicas")
	des, _, _ := unstructured.NestedInt64(u.Object, "status", "desiredReplicas")
	rdy, _, _ := unstructured.NestedInt64(u.Object, "status", "readyReplicas")
	src := "unknown"
	if ref := nestedStringOr(u, "spec", "source", "oci", "reference"); ref != "" {
		if idx := strings.Index(ref, "@sha256:"); idx >= 0 && len(ref) >= idx+20 {
			src = ref[idx+1:idx+20] + "..."
		} else {
			src = ref
		}
	} else if code := nestedStringOr(u, "spec", "source", "inline", "code"); code != "" {
		src = "inline"
	}
	age := "-"
	if ts := u.GetCreationTimestamp(); !ts.IsZero() {
		age = formatCompactAge(now.Sub(ts.Time))
	}
	return WorkerStatusSummary{
		Name:            u.GetName(),
		Namespace:       u.GetNamespace(),
		Phase:           nestedStringOr(u, "status", "phase"),
		Ready:           readyConditionStatus(u),
		Replicas:        int32(rep), // #nosec G115 -- replica counts bounded by Kubernetes int32 API schema.
		DesiredReplicas: int32(des), // #nosec G115 -- replica counts bounded by Kubernetes int32 API schema.
		ReadyReplicas:   int32(rdy), // #nosec G115 -- replica counts bounded by Kubernetes int32 API schema.
		Channel:         nestedStringOr(u, "spec", "runtime", "channel"),
		Source:          src,
		URL:             workerStatusURL(u),
		StoreName:       nestedStringOr(u, "status", "storeName"),
		StoreUID:        nestedStringOr(u, "status", "storeUID"),
		BucketPrefix:    nestedStringOr(u, "status", "bucketPrefix"),
		ServiceName:     nestedStringOr(u, "status", "serviceName"),
		WorkerdImage:    nestedStringOr(u, "status", "reconciledRevision", "workerdImage"),
		Conditions:      extractConditions(u),
		Age:             age,
	}
}

func formatCompactAge(d time.Duration) string {
	if d < 0 {
		return "0s"
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func nestedStringOr(u *unstructured.Unstructured, fields ...string) string {
	s, found, err := unstructured.NestedString(u.Object, fields...)
	if !found || err != nil {
		return ""
	}
	return s
}

func readyConditionStatus(u *unstructured.Unstructured) string {
	for _, c := range extractConditions(u) {
		if c.Type == "Ready" {
			return c.Status
		}
	}
	return "Unknown"
}

func extractConditions(u *unstructured.Unstructured) []ConditionSummary {
	raw, found, err := unstructured.NestedSlice(u.Object, "status", "conditions")
	if !found || err != nil {
		return nil
	}
	out := make([]ConditionSummary, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		t, _ := m["type"].(string)
		s, _ := m["status"].(string)
		r, _ := m["reason"].(string)
		msg, _ := m["message"].(string)
		out = append(out, ConditionSummary{Type: t, Status: s, Reason: r, Message: msg})
	}
	return out
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ListWorkerStatuses lists Workers in namespace (or all namespaces when allNS is true).
func ListWorkerStatuses(ctx context.Context, kc *KubeClients, namespace string, allNS bool, now time.Time) ([]WorkerStatusSummary, error) {
	var res *unstructured.UnstructuredList
	var err error
	if allNS {
		res, err = kc.Dynamic.Resource(workerGVR).List(ctx, metav1.ListOptions{})
	} else {
		res, err = kc.Dynamic.Resource(workerGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("listing Workers: %w", err)
	}
	out := make([]WorkerStatusSummary, 0, len(res.Items))
	for i := range res.Items {
		out = append(out, SummarizeWorker(&res.Items[i], now))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// selectReadyWorkerdPod returns the sorted first Ready non-terminating pod for workerName.
func selectReadyWorkerdPod(ctx context.Context, kube kubernetes.Interface, ns, workerName string) (string, error) {
	pods, err := kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: workerdPodSelector(workerName),
	})
	if err != nil {
		return "", err
	}
	var ready []string
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				ready = append(ready, p.Name)
				break
			}
		}
	}
	if len(ready) == 0 {
		return "", errors.New("no Ready workerd pod found")
	}
	sort.Strings(ready)
	return ready[0], nil
}

// RunPortForwardLoop keeps a loopback-only (127.0.0.1) port-forward to a Ready
// workerd pod (:8787), re-resolving if the pod rolls out or disconnects until
// ctx is cancelled.
func RunPortForwardLoop(ctx context.Context, kc *KubeClients, ns, workerName string, localPort int, out, errOut io.Writer, onReady func(localURL string)) error {
	if kc.PFRunner == nil {
		return &stagercontract.StagerError{Code: stagercontract.ExitFailed, Msg: "port-forward runner is not configured"}
	}
	var announced sync.Once
	for {
		if ctx.Err() != nil {
			return nil
		}
		podName, err := selectReadyWorkerdPod(ctx, kc.Kube, ns, workerName)
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(1 * time.Second):
				continue
			}
		}
		readyCh := make(chan int, 1)
		attemptDone := make(chan struct{})
		var readyWG sync.WaitGroup
		readyWG.Add(1)
		go func() {
			defer readyWG.Done()
			select {
			case port := <-readyCh:
				localURL := fmt.Sprintf("http://127.0.0.1:%d/", port)
				announced.Do(func() {
					if onReady != nil {
						onReady(localURL)
					}
				})
				if out != nil {
					_, _ = fmt.Fprintf(out, "Forwarding %s -> %s/%s:%d (Ctrl+C to stop)\n", localURL, ns, podName, workerdHTTPPort)
				}
			case <-attemptDone:
			case <-ctx.Done():
			}
		}()
		pfErr := kc.PFRunner.Forward(ctx, ns, podName, localPort, workerdHTTPPort, readyCh, errOut)
		close(attemptDone)
		readyWG.Wait()
		if ctx.Err() != nil {
			return nil
		}
		if pfErr != nil && errOut != nil {
			_, _ = fmt.Fprintf(errOut, "port-forward disconnected from %s (%v); re-resolving Ready pod...\n", podName, pfErr)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(1 * time.Second):
		}
	}
}

type spdyPortForwardRunner struct {
	restCfg *rest.Config
}

func (s spdyPortForwardRunner) Forward(ctx context.Context, ns, podName string, localPort, remotePort int, readyCh chan<- int, errOut io.Writer) error {
	transport, upgrader, err := spdy.RoundTripperFor(s.restCfg)
	if err != nil {
		return err
	}
	reqURL, err := url.Parse(s.restCfg.Host)
	if err != nil {
		return err
	}
	reqURL.Path = fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/portforward", ns, podName)
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, reqURL)

	stopCh := make(chan struct{})
	pfDone := make(chan struct{})
	var stopWG sync.WaitGroup
	stopWG.Add(1)
	go func() {
		defer stopWG.Done()
		select {
		case <-ctx.Done():
			close(stopCh)
		case <-pfDone:
		}
	}()
	fwReady := make(chan struct{})
	ports := []string{fmt.Sprintf("%d:%d", localPort, remotePort)}
	fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, ports, stopCh, fwReady, io.Discard, errOut)
	if err != nil {
		close(pfDone)
		stopWG.Wait()
		return err
	}
	stopWG.Add(1)
	go func() {
		defer stopWG.Done()
		select {
		case <-fwReady:
			if forwarded, gErr := fw.GetPorts(); gErr == nil && len(forwarded) > 0 {
				readyCh <- int(forwarded[0].Local)
			}
		case <-stopCh:
		case <-pfDone:
		}
	}()
	err = fw.ForwardPorts()
	close(pfDone)
	stopWG.Wait()
	return err
}
