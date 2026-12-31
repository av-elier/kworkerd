package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// LogOpener opens a pod container log stream (injected in unit tests).
type LogOpener interface {
	Open(ctx context.Context, ns, podName string, opts *corev1.PodLogOptions) (io.ReadCloser, error)
}

type kubeLogOpener struct {
	kube kubernetes.Interface
}

func (k kubeLogOpener) Open(ctx context.Context, ns, podName string, opts *corev1.PodLogOptions) (io.ReadCloser, error) {
	return k.kube.CoreV1().Pods(ns).GetLogs(podName, opts).Stream(ctx)
}

// TailEvent is the structured NDJSON record emitted by `kworkerd tail --json`.
type TailEvent struct {
	TS        string `json:"ts"`
	Source    string `json:"source"` // "workerd" | "stage" | "event" | "status"
	Pod       string `json:"pod,omitempty"`
	Container string `json:"container,omitempty"`
	EventAPI  string `json:"eventApi,omitempty"`
	Type      string `json:"type,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Phase     string `json:"phase,omitempty"`
	URL       string `json:"url,omitempty"`
	Message   string `json:"message"`
}

// TailOptions configures `kworkerd tail`.
type TailOptions struct {
	Namespace  string
	WorkerName string
	Follow     bool
	Since      time.Duration
	TailLines  int64
	Events     bool
	StageLogs  bool
	PodFilter  string
	JSON       bool
	Out        io.Writer
	LogOpener  LogOpener
	Now        func() time.Time
}

// RunTail streams multiplexed workerd container logs, failed stage init-container
// logs, dual events.k8s.io/v1 + core/v1 Events (deduplicated), and Worker.status
// transitions until ctx finishes (or initial snapshot completes when Follow=false).
func RunTail(ctx context.Context, kc *KubeClients, opts TailOptions) error {
	if !stagercontract.ValidWorkerName(opts.WorkerName) {
		return &stagercontract.StagerError{Code: stagercontract.ExitUsage, Msg: "invalid worker name"}
	}
	if opts.Namespace == "" {
		opts.Namespace = kc.Namespace
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.LogOpener == nil {
		opts.LogOpener = kubeLogOpener{kube: kc.Kube}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	var outMu sync.Mutex
	emit := func(ev TailEvent) {
		if ev.TS == "" {
			ev.TS = nowFn().UTC().Format(time.RFC3339)
		}
		outMu.Lock()
		defer outMu.Unlock()
		if opts.JSON {
			b, err := json.Marshal(ev)
			if err == nil {
				_, _ = fmt.Fprintf(opts.Out, "%s\n", b)
			}
			return
		}
		switch ev.Source {
		case "workerd":
			_, _ = fmt.Fprintf(opts.Out, "[%s] [%s] %s\n", ev.TS, ev.Pod, ev.Message)
		case "stage":
			_, _ = fmt.Fprintf(opts.Out, "[%s] [%s/stage] %s\n", ev.TS, ev.Pod, ev.Message)
		case "event":
			target := ev.Pod
			if target == "" {
				target = opts.WorkerName
			}
			_, _ = fmt.Fprintf(opts.Out, "[%s] [event:%s %s/%s] %s\n", ev.TS, target, ev.Type, ev.Reason, ev.Message)
		case "status":
			extra := ""
			if ev.URL != "" {
				extra = " url=" + ev.URL
			}
			_, _ = fmt.Fprintf(opts.Out, "[%s] [status phase=%s%s] %s\n", ev.TS, orDash(ev.Phase), extra, ev.Message)
		}
	}

	var (
		mu          sync.Mutex
		activePods  = map[string]context.CancelFunc{}
		stageDumped = map[string]bool{}
		podUIDs     = map[string]string{}
		seenEvents  = map[string]struct{}{}
		lastStatus  string
		wg          sync.WaitGroup
	)
	sinceTime := metav1.NewTime(nowFn().Add(-opts.Since))

	dedupEvent := func(objUID, reason, msg string, ts time.Time) bool {
		key := fmt.Sprintf("%s|%s|%s|%d", objUID, reason, msg, ts.UTC().Unix())
		mu.Lock()
		defer mu.Unlock()
		if _, dup := seenEvents[key]; dup {
			return false
		}
		if len(seenEvents) > 4096 {
			seenEvents = map[string]struct{}{}
		}
		seenEvents[key] = struct{}{}
		return true
	}

	handleWorker := func(u *unstructured.Unstructured) {
		if u == nil {
			return
		}
		phase := nestedStringOr(u, "status", "phase")
		ready := readyConditionStatus(u)
		urlStr := workerStatusURL(u)
		var condReason, condMsg string
		for _, c := range extractConditions(u) {
			if c.Type == "Ready" {
				condReason = c.Reason
				condMsg = c.Message
				break
			}
		}
		snap := fmt.Sprintf("%s|%s|%s|%s|%s", phase, ready, condReason, condMsg, urlStr)
		mu.Lock()
		if snap == lastStatus {
			mu.Unlock()
			return
		}
		lastStatus = snap
		mu.Unlock()
		msg := fmt.Sprintf("Ready=%s", ready)
		if condReason != "" {
			msg += " (" + condReason + ")"
		}
		if condMsg != "" {
			msg += ": " + condMsg
		}
		emit(TailEvent{
			Source:  "status",
			Reason:  condReason,
			Phase:   phase,
			URL:     urlStr,
			Message: msg,
		})
	}

	attachPod := func(p *corev1.Pod) {
		if p == nil {
			return
		}
		if opts.PodFilter != "" && p.Name != opts.PodFilter {
			return
		}
		mu.Lock()
		podUIDs[p.Name] = string(p.UID)
		mu.Unlock()

		// Dump failed stage initContainer logs once per pod when enabled.
		if opts.StageLogs && podStageFailed(p) {
			mu.Lock()
			already := stageDumped[p.Name]
			if !already {
				stageDumped[p.Name] = true
			}
			mu.Unlock()
			if !already {
				wg.Add(1)
				go func(podName string) {
					defer wg.Done()
					streamContainerLogs(ctx, opts.LogOpener, opts.Namespace, podName, stageContainer, false, 0, nil, func(line string) {
						emit(TailEvent{Source: "stage", Pod: podName, Container: stageContainer, Message: line})
					})
				}(p.Name)
			}
		}

		if !podHasWorkerdStarted(p) {
			return
		}
		mu.Lock()
		if _, running := activePods[p.Name]; running {
			mu.Unlock()
			return
		}
		podCtx, cancel := context.WithCancel(ctx)
		activePods[p.Name] = cancel
		mu.Unlock()

		wg.Add(1)
		go func(podName string) {
			defer wg.Done()
			defer func() {
				mu.Lock()
				delete(activePods, podName)
				mu.Unlock()
				cancel()
			}()
			var sincePtr *metav1.Time
			if opts.Since > 0 {
				tCopy := sinceTime
				sincePtr = &tCopy
			}
			streamContainerLogs(podCtx, opts.LogOpener, opts.Namespace, podName, workerdContainer, opts.Follow, opts.TailLines, sincePtr, func(line string) {
				emit(TailEvent{Source: "workerd", Pod: podName, Container: workerdContainer, Message: line})
			})
		}(p.Name)
	}

	detachPod := func(name string) {
		mu.Lock()
		cancel := activePods[name]
		delete(activePods, name)
		mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}

	isRelevantObject := func(ref corev1.ObjectReference) bool {
		if ref.Kind == "Worker" && ref.Name == opts.WorkerName {
			return true
		}
		if ref.Kind == "Pod" {
			if opts.PodFilter != "" && ref.Name != opts.PodFilter {
				return false
			}
			mu.Lock()
			_, ok := podUIDs[ref.Name]
			mu.Unlock()
			return ok
		}
		return false
	}

	emitCoreEvent := func(ev *corev1.Event) {
		if ev == nil || !isRelevantObject(ev.InvolvedObject) {
			return
		}
		ts := ev.LastTimestamp.Time
		if ts.IsZero() {
			ts = ev.EventTime.Time
		}
		if ts.IsZero() {
			ts = ev.CreationTimestamp.Time
		}
		if !dedupEvent(string(ev.InvolvedObject.UID), ev.Reason, ev.Message, ts) {
			return
		}
		podName := ""
		if ev.InvolvedObject.Kind == "Pod" {
			podName = ev.InvolvedObject.Name
		}
		emit(TailEvent{
			TS:       ts.UTC().Format(time.RFC3339),
			Source:   "event",
			Pod:      podName,
			EventAPI: "core/v1",
			Type:     ev.Type,
			Reason:   ev.Reason,
			Message:  ev.Message,
		})
	}

	emitEventsV1 := func(ev *eventsv1.Event) {
		if ev == nil || !isRelevantObject(ev.Regarding) {
			return
		}
		ts := ev.EventTime.Time
		if ts.IsZero() {
			ts = ev.DeprecatedLastTimestamp.Time
		}
		if ts.IsZero() {
			ts = ev.CreationTimestamp.Time
		}
		if !dedupEvent(string(ev.Regarding.UID), ev.Reason, ev.Note, ts) {
			return
		}
		podName := ""
		if ev.Regarding.Kind == "Pod" {
			podName = ev.Regarding.Name
		}
		emit(TailEvent{
			TS:       ts.UTC().Format(time.RFC3339),
			Source:   "event",
			Pod:      podName,
			EventAPI: "events.k8s.io/v1",
			Type:     ev.Type,
			Reason:   ev.Reason,
			Message:  ev.Note,
		})
	}

	// Initial snapshot (Worker + Pods + Events).
	if w, err := kc.Dynamic.Resource(workerGVR).Namespace(opts.Namespace).Get(ctx, opts.WorkerName, metav1.GetOptions{}); err == nil {
		handleWorker(w)
	}
	podList, err := kc.Kube.CoreV1().Pods(opts.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: workerdPodSelector(opts.WorkerName),
	})
	if err != nil {
		return fmt.Errorf("listing pods for Worker %s/%s: %w", opts.Namespace, opts.WorkerName, err)
	}
	for i := range podList.Items {
		attachPod(&podList.Items[i])
	}
	if opts.Events {
		if coreEvs, err := kc.Kube.CoreV1().Events(opts.Namespace).List(ctx, metav1.ListOptions{}); err == nil {
			for i := range coreEvs.Items {
				emitCoreEvent(&coreEvs.Items[i])
			}
		}
		if evsV1, err := kc.Kube.EventsV1().Events(opts.Namespace).List(ctx, metav1.ListOptions{}); err == nil {
			for i := range evsV1.Items {
				emitEventsV1(&evsV1.Items[i])
			}
		}
	}

	if !opts.Follow {
		wg.Wait()
		return nil
	}

	// Dynamic watch loops (pods, Worker status, dual Events APIs).
	var watches []watch.Interface
	stopWatches := func() {
		for _, w := range watches {
			w.Stop()
		}
	}
	defer stopWatches()

	podWatch, pErr := kc.Kube.CoreV1().Pods(opts.Namespace).Watch(ctx, metav1.ListOptions{
		LabelSelector:   workerdPodSelector(opts.WorkerName),
		ResourceVersion: podList.ResourceVersion,
	})
	if pErr == nil {
		watches = append(watches, podWatch)
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch := podWatch.ResultChan()
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-ch:
					if !ok {
						return
					}
					p, ok := ev.Object.(*corev1.Pod)
					if !ok {
						continue
					}
					if ev.Type == watch.Deleted {
						detachPod(p.Name)
						continue
					}
					attachPod(p)
				}
			}
		}()
	}

	workerWatch, wErr := kc.Dynamic.Resource(workerGVR).Namespace(opts.Namespace).Watch(ctx, metav1.ListOptions{
		FieldSelector: "metadata.name=" + opts.WorkerName,
	})
	if wErr == nil {
		watches = append(watches, workerWatch)
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch := workerWatch.ResultChan()
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-ch:
					if !ok {
						return
					}
					if u, ok := ev.Object.(*unstructured.Unstructured); ok {
						handleWorker(u)
					}
				}
			}
		}()
	}

	if opts.Events {
		if coreW, err := kc.Kube.CoreV1().Events(opts.Namespace).Watch(ctx, metav1.ListOptions{}); err == nil {
			watches = append(watches, coreW)
			wg.Add(1)
			go func() {
				defer wg.Done()
				ch := coreW.ResultChan()
				for {
					select {
					case <-ctx.Done():
						return
					case ev, ok := <-ch:
						if !ok {
							return
						}
						if e, ok := ev.Object.(*corev1.Event); ok {
							emitCoreEvent(e)
						}
					}
				}
			}()
		}
		if v1W, err := kc.Kube.EventsV1().Events(opts.Namespace).Watch(ctx, metav1.ListOptions{}); err == nil {
			watches = append(watches, v1W)
			wg.Add(1)
			go func() {
				defer wg.Done()
				ch := v1W.ResultChan()
				for {
					select {
					case <-ctx.Done():
						return
					case ev, ok := <-ch:
						if !ok {
							return
						}
						if e, ok := ev.Object.(*eventsv1.Event); ok {
							emitEventsV1(e)
						}
					}
				}
			}()
		}
	}

	<-ctx.Done()
	stopWatches()
	mu.Lock()
	for _, c := range activePods {
		c()
	}
	mu.Unlock()
	wg.Wait()
	return nil
}

func streamContainerLogs(ctx context.Context, opener LogOpener, ns, podName, container string, follow bool, tailLines int64, since *metav1.Time, onLine func(string)) {
	opts := &corev1.PodLogOptions{
		Container: container,
		Follow:    follow,
		SinceTime: since,
	}
	if tailLines > 0 {
		tl := tailLines
		opts.TailLines = &tl
	}
	rc, err := opener.Open(ctx, ns, podName, opts)
	if err != nil {
		return
	}
	defer func() { _ = rc.Close() }()
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		onLine(sc.Text())
	}
}

func podStageFailed(p *corev1.Pod) bool {
	for _, cs := range p.Status.InitContainerStatuses {
		if cs.Name != stageContainer {
			continue
		}
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			return true
		}
		if cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.ExitCode != 0 {
			return true
		}
	}
	return false
}

func podHasWorkerdStarted(p *corev1.Pod) bool {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name != workerdContainer {
			continue
		}
		if cs.State.Running != nil || cs.State.Terminated != nil || cs.LastTerminationState.Terminated != nil {
			return true
		}
	}
	return false
}
