package controller

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/hmackey"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestTelemetryEnv(t *testing.T) {
	t.Run("nil or off emits nothing", func(t *testing.T) {
		w := baseWorkerForDeployment()
		if got := telemetryEnv(w); len(got) != 0 {
			t.Fatalf("nil telemetry = %+v", got)
		}
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{Mode: ptr.To("off")}}
		if got := telemetryEnv(w); len(got) != 0 {
			t.Fatalf("off telemetry = %+v", got)
		}
	})

	t.Run("bucket sets WORKERD_OTEL=1 and optional tracesSampleRatio", func(t *testing.T) {
		w := baseWorkerForDeployment()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{
			Mode:              ptr.To("bucket"),
			TracesSampleRatio: ptr.To("0.05"),
		}}
		envs := envMap(telemetryEnv(w))
		if envs["WORKERD_OTEL"].Value != "1" || envs["OTEL_TRACES_SAMPLER_ARG"].Value != "0.05" {
			t.Fatalf("bucket telemetry env = %+v", envs)
		}
		if _, has := envs["OTEL_EXPORTER_OTLP_ENDPOINT"]; has {
			t.Fatalf("unexpected OTLP endpoint in bucket mode")
		}
	})

	t.Run("otlp sets endpoint, protocol, SecretKeyRef default and custom key, sample ratio", func(t *testing.T) {
		w := baseWorkerForDeployment()
		w.Spec.Runtime = &v1alpha1.WorkerRuntime{Telemetry: &v1alpha1.WorkerTelemetry{
			Mode:                 ptr.To("otlp"),
			OTLPEndpoint:         ptr.To("https://otel.example.com:4318"),
			OTLPProtocol:         ptr.To("http/json"),
			OTLPHeadersSecretRef: &v1alpha1.OTLPHeadersSecretRef{Name: "otel-headers"},
			TracesSampleRatio:    ptr.To("0.1"),
		}}
		envs := envMap(telemetryEnv(w))
		if envs["OTEL_EXPORTER_OTLP_ENDPOINT"].Value != "https://otel.example.com:4318" ||
			envs["OTEL_EXPORTER_OTLP_PROTOCOL"].Value != "http/json" ||
			envs["OTEL_TRACES_SAMPLER_ARG"].Value != "0.1" {
			t.Fatalf("otlp telemetry env = %+v", envs)
		}
		ref := envs["OTEL_EXPORTER_OTLP_HEADERS"].ValueFrom
		if ref == nil || ref.SecretKeyRef == nil || ref.SecretKeyRef.Name != "otel-headers" || ref.SecretKeyRef.Key != "headers" ||
			(ref.SecretKeyRef.Optional != nil && *ref.SecretKeyRef.Optional) {
			t.Fatalf("OTEL_EXPORTER_OTLP_HEADERS SecretKeyRef = %+v, want otel-headers/headers Optional=false", ref)
		}

		// Custom key override.
		w.Spec.Runtime.Telemetry.OTLPHeadersSecretRef.Key = ptr.To("auth")
		envs = envMap(telemetryEnv(w))
		if got := envs["OTEL_EXPORTER_OTLP_HEADERS"].ValueFrom.SecretKeyRef.Key; got != "auth" {
			t.Fatalf("custom key = %q, want auth", got)
		}
	})
}

func TestComputeReconciledDigest(t *testing.T) {
	key, err := hmackey.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	holder := &hmackey.Holder{}
	empty := &hmackey.Holder{}
	w := baseWorkerForDeployment()
	if _, err := computeReconciledDigest(empty, w, testRuntime, "", nil); err != hmackey.ErrNoKey {
		t.Fatalf("expected ErrNoKey on empty holder, got %v", err)
	}
	holder.Set(key)

	d1, err := computeReconciledDigest(holder, w, testRuntime, "", nil)
	if err != nil || d1 == "" {
		t.Fatalf("d1 = %q err=%v", d1, err)
	}
	d1Again, _ := computeReconciledDigest(holder, w, testRuntime, "", nil)
	if d1Again != d1 {
		t.Fatalf("digest not deterministic: %q != %q", d1, d1Again)
	}

	wCode := w.DeepCopy()
	wCode.Spec.Source.Inline.Code = "export default { fetch() { return new Response('v2') } }"
	if d, _ := computeReconciledDigest(holder, wCode, testRuntime, "", nil); d == d1 {
		t.Fatal("inline code change must change digest")
	}

	wWrangler := w.DeepCopy()
	wWrangler.Spec.Source.Inline.WranglerJSON = ptr.To(`{"name":"payments","no_bundle":true}`)
	if d, _ := computeReconciledDigest(holder, wWrangler, testRuntime, "", nil); d == d1 {
		t.Fatal("wranglerJson change must change digest")
	}

	rtWorkerd := testRuntime
	rtWorkerd.WorkerdImage = "docker.io/cloudflare/workerd@sha256:" + strings.Repeat("d", 64)
	if d, _ := computeReconciledDigest(holder, w, rtWorkerd, "", nil); d == d1 {
		t.Fatal("workerdImage change must change digest")
	}

	rtStager := testRuntime
	rtStager.StagerImage = "ghcr.io/av-elier/kworkerd-stager@sha256:" + strings.Repeat("e", 64)
	if d, _ := computeReconciledDigest(holder, w, rtStager, "", nil); d == d1 {
		t.Fatal("stagerImage change must change digest")
	}

	if d, _ := computeReconciledDigest(holder, w, testRuntime, `{"vars":{"A":"1"}}`, nil); d == d1 {
		t.Fatal("envOverlayJSON change must change digest")
	}
	if d, _ := computeReconciledDigest(holder, w, testRuntime, `{"vars":{"A":"2"}}`, nil); d == func() string {
		s, _ := computeReconciledDigest(holder, w, testRuntime, `{"vars":{"A":"1"}}`, nil)
		return s
	}() {
		t.Fatal("envOverlayJSON value edit must change digest")
	}

	wOCI := w.DeepCopy()
	wOCI.Spec.Source = v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{Reference: "ghcr.io/acme/w@sha256:" + strings.Repeat("1", 64)}}
	dOCI, err := computeReconciledDigest(holder, wOCI, testRuntime, "", nil)
	if err != nil || dOCI == d1 {
		t.Fatalf("OCI digest = %q err=%v", dOCI, err)
	}
	wOCISub := wOCI.DeepCopy()
	wOCISub.Spec.Source.OCI.SubPath = ptr.To("dist")
	if d, _ := computeReconciledDigest(holder, wOCISub, testRuntime, "", nil); d == dOCI {
		t.Fatal("OCI subPath change must change digest")
	}

	// refVersions: absent optional != nil, full-field sort order, rotation & SA UID change digest.
	absent := []refDigestEntry{{kind: "secret", name: "opt"}}
	dAbs, _ := computeReconciledDigest(holder, w, testRuntime, "", absent)
	if dAbs == d1 {
		t.Fatal("absent optional ref entry must differ from nil refVersions")
	}
	rvA := []refDigestEntry{
		{kind: "secret", name: "b", uid: "u2", resourceVersion: "2"},
		{kind: "cm", name: "a", uid: "u1", resourceVersion: "1"},
	}
	rvB := []refDigestEntry{rvA[1], rvA[0]}
	dRvA, _ := computeReconciledDigest(holder, w, testRuntime, "", rvA)
	dRvB, _ := computeReconciledDigest(holder, w, testRuntime, "", rvB)
	if dRvA != dRvB {
		t.Fatal("refVersions digest must be independent of input slice order")
	}
	rvRot := []refDigestEntry{
		{kind: "secret", name: "b", uid: "u2", resourceVersion: "3"},
		{kind: "cm", name: "a", uid: "u1", resourceVersion: "1"},
	}
	if d, _ := computeReconciledDigest(holder, w, testRuntime, "", rvRot); d == dRvA {
		t.Fatal("resourceVersion change must change digest")
	}
	rvSA1 := []refDigestEntry{{kind: "sa", name: "wk-sa", uid: "sa-1"}}
	rvSA2 := []refDigestEntry{{kind: "sa", name: "wk-sa", uid: "sa-2"}}
	dSA1, _ := computeReconciledDigest(holder, w, testRuntime, "", rvSA1)
	dSA2, _ := computeReconciledDigest(holder, w, testRuntime, "", rvSA2)
	if dSA1 == dSA2 {
		t.Fatal("ServiceAccount UID change must change digest")
	}
}

func TestEvaluateFleetPriorityAndSurge(t *testing.T) {
	dep := func(gen, obsGen int64, reps, updated, ready, avail, unavail int32, conds ...appsv1.DeploymentCondition) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "payments", Generation: gen},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration:  obsGen,
				Replicas:            reps,
				UpdatedReplicas:     updated,
				ReadyReplicas:       ready,
				AvailableReplicas:   avail,
				UnavailableReplicas: unavail,
				Conditions:          conds,
			},
		}
	}
	stalled := appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded"}
	w2 := baseWorkerForDeployment()
	w0 := baseWorkerForDeployment()
	w0.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)}

	cases := []struct {
		name       string
		w          *v1alpha1.Worker
		d          *appsv1.Deployment
		pf         podFailure
		wantStatus string
		wantReason string
		wantPhase  string
	}{
		{name: "replicas 0 -> ScaledToZero Suspended", w: w0, d: dep(1, 1, 0, 0, 0, 0, 0), wantStatus: False, wantReason: ReasonScaledToZero, wantPhase: PhaseSuspended},
		{name: "replicas 0 beats StagerContractMismatch", w: w0, d: dep(1, 1, 0, 0, 0, 0, 0), pf: podFailure{fleetReason: ReasonStagerContractMismatch, fleetMsg: "mismatch"}, wantStatus: False, wantReason: ReasonScaledToZero, wantPhase: PhaseSuspended},
		{name: "replicas 0 beats DigestMismatch", w: w0, d: dep(1, 1, 0, 0, 0, 0, 0), pf: podFailure{fleetReason: ReasonDigestMismatch, fleetMsg: "digest"}, wantStatus: False, wantReason: ReasonScaledToZero, wantPhase: PhaseSuspended},
		{name: "stalled on current gen", w: w2, d: dep(2, 2, 2, 1, 1, 1, 1, stalled), wantStatus: False, wantReason: ReasonRolloutStalled},
		{name: "stalled keeps FleetAvailable=RolloutStalled even with mapped inputsReason", w: w2, d: dep(2, 2, 2, 1, 1, 1, 1, stalled), pf: podFailure{fleetReason: ReasonStagingFailed, inputsReason: ReasonWranglerJsonInvalid}, wantStatus: False, wantReason: ReasonRolloutStalled},
		{name: "StagerContractMismatch beats RolloutStalled", w: w2, d: dep(2, 2, 2, 1, 1, 1, 1, stalled), pf: podFailure{fleetReason: ReasonStagerContractMismatch, fleetMsg: "mismatch"}, wantStatus: False, wantReason: ReasonStagerContractMismatch},
		{name: "DigestMismatch beats RolloutStalled", w: w2, d: dep(2, 2, 2, 1, 1, 1, 1, stalled), pf: podFailure{fleetReason: ReasonDigestMismatch, fleetMsg: "digest"}, wantStatus: False, wantReason: ReasonDigestMismatch},
		{name: "ContainerOOMKilled beats RolloutStalled", w: w2, d: dep(2, 2, 2, 1, 1, 1, 1, stalled), pf: podFailure{fleetReason: ReasonContainerOOMKilled, fleetMsg: "oom"}, wantStatus: False, wantReason: ReasonContainerOOMKilled},
		{name: "WorkerdCrashLoop beats RolloutStalled", w: w2, d: dep(2, 2, 2, 1, 1, 1, 1, stalled), pf: podFailure{fleetReason: ReasonWorkerdCrashLoop, fleetMsg: "crash"}, wantStatus: False, wantReason: ReasonWorkerdCrashLoop},
		{name: "replicas 0 beats ContainerOOMKilled", w: w0, d: dep(1, 1, 0, 0, 0, 0, 0), pf: podFailure{fleetReason: ReasonContainerOOMKilled, fleetMsg: "oom"}, wantStatus: False, wantReason: ReasonScaledToZero, wantPhase: PhaseSuspended},
		{name: "replicas 0 beats WorkerdCrashLoop", w: w0, d: dep(1, 1, 0, 0, 0, 0, 0), pf: podFailure{fleetReason: ReasonWorkerdCrashLoop, fleetMsg: "crash"}, wantStatus: False, wantReason: ReasonScaledToZero, wantPhase: PhaseSuspended},
		{name: "stale stalled ignored on newer gen", w: w2, d: dep(3, 2, 2, 1, 1, 1, 1, stalled), wantStatus: Unknown, wantReason: ReasonReconciling},
		{name: "StagingFailed", w: w2, d: dep(1, 1, 2, 1, 1, 1, 1), pf: podFailure{fleetReason: ReasonStagingFailed, fleetMsg: "stage failed"}, wantStatus: False, wantReason: ReasonStagingFailed},
		{name: "ImagePullBackOff", w: w2, d: dep(1, 1, 2, 1, 1, 1, 1), pf: podFailure{fleetReason: ReasonImagePullBackOff, fleetMsg: "pull backoff"}, wantStatus: False, wantReason: ReasonImagePullBackOff},
		{name: "fully ready", w: w2, d: dep(2, 2, 2, 2, 2, 2, 0), wantStatus: True, wantReason: ""},
		{name: "surge total replicas > desired stays RollingOut", w: w2, d: dep(2, 2, 3, 2, 2, 2, 0), wantStatus: Unknown, wantReason: ReasonReconciling, wantPhase: PhaseRollingOut},
		{name: "unavailable > 0 stays RollingOut", w: w2, d: dep(2, 2, 2, 2, 2, 2, 1), wantStatus: Unknown, wantReason: ReasonReconciling, wantPhase: PhaseRollingOut},
		{name: "updated < desired stays RollingOut", w: w2, d: dep(2, 2, 2, 1, 2, 2, 0), wantStatus: Unknown, wantReason: ReasonReconciling, wantPhase: PhaseRollingOut},
		{name: "obsGen < gen stays Pending", w: w2, d: dep(2, 1, 2, 2, 2, 2, 0), wantStatus: Unknown, wantReason: ReasonReconciling, wantPhase: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fa, phase := evaluateFleet(tc.w, tc.d, tc.pf)
			if fa.Status != tc.wantStatus || fa.Reason != tc.wantReason || phase != tc.wantPhase {
				t.Fatalf("got fleet=(%s,%s) phase=%q, want (%s,%s) phase=%q",
					fa.Status, fa.Reason, phase, tc.wantStatus, tc.wantReason, tc.wantPhase)
			}
		})
	}
}

func TestDeriveReadyPriority(t *testing.T) {
	tCond := func(typ string) v1alpha1.Condition { return NewCondition(typ, True, "", "ok") }
	uCond := func(typ, reason string) v1alpha1.Condition { return NewCondition(typ, Unknown, reason, "wait") }
	fCond := func(typ, reason string) v1alpha1.Condition { return NewCondition(typ, False, reason, "bad") }
	storeT, keyT, inT := tCond(CondStoreReady), tCond(CondClusterKeyReady), tCond(CondInputsReady)
	storeU, keyU, inU := uCond(CondStoreReady, ReasonReconciling), uCond(CondClusterKeyReady, ReasonReconciling), uCond(CondInputsReady, ReasonReconciling)
	storeF, keyF := fCond(CondStoreReady, ReasonNamespaceNotAllowed), fCond(CondClusterKeyReady, ReasonClusterKeyMissing)
	inF := fCond(CondInputsReady, ReasonWranglerJsonInvalid)
	fleetF := fCond(CondFleetAvailable, ReasonRolloutStalled)
	fleetT := tCond(CondFleetAvailable)

	cases := []struct {
		name              string
		store, key        v1alpha1.Condition
		inputs, fleet     *v1alpha1.Condition
		wantStatus, wantR string
	}{
		{"store false beats all", storeF, keyF, &inF, &fleetF, False, ReasonNamespaceNotAllowed},
		{"store unknown beats key/inputs/fleet", storeU, keyF, &inF, &fleetF, Unknown, ReasonReconciling},
		{"key false beats inputs and fleet", storeT, keyF, &inF, &fleetF, False, ReasonClusterKeyMissing},
		{"key unknown beats inputs and fleet", storeT, keyU, &inF, &fleetF, Unknown, ReasonReconciling},
		{"inputs false beats fleet", storeT, keyT, &inF, &fleetF, False, ReasonWranglerJsonInvalid},
		{"inputs unknown beats fleet", storeT, keyT, &inU, &fleetF, Unknown, ReasonReconciling},
		{"inputs true defers to fleet false", storeT, keyT, &inT, &fleetF, False, ReasonRolloutStalled},
		{"inputs true defers to fleet true", storeT, keyT, &inT, &fleetT, True, ""},
		{"early return inputs=nil lets fleetFail win", storeT, keyT, nil, &fleetF, False, ReasonRolloutStalled},
		{"all true returns fleet true", storeT, keyT, nil, &fleetT, True, ""},
		{"no fleet returns reconciling", storeT, keyT, nil, nil, Unknown, ReasonReconciling},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveReady(tc.store, tc.key, tc.inputs, tc.fleet)
			if got.Status != tc.wantStatus || got.Reason != tc.wantR {
				t.Fatalf("got (%s,%s), want (%s,%s)", got.Status, got.Reason, tc.wantStatus, tc.wantR)
			}
		})
	}
}

func TestClassifyPodFailureAndSanitizeCache(t *testing.T) {
	canary := "CANARY_SECRET_VALUE"
	cases := []struct {
		name             string
		pod              corev1.Pod
		wantReason       string
		wantSubstr       string
		wantInputsReason string
	}{
		{name: "healthy pod", pod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p1"}}},
		{
			name: "init ImagePullBackOff sanitizes message",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull", Message: canary}},
				}}},
			},
			wantReason: ReasonImagePullBackOff,
			wantSubstr: "ErrImagePull",
		},
		{
			name: "init Terminated exit 2 sanitizes reason and message",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: canary, Message: canary}},
				}}},
			},
			wantReason: ReasonStagingFailed,
			wantSubstr: "exit",
		},
		{
			name: "stage exit 10 maps to WranglerJsonInvalid",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitWranglerJsonInvalid, Reason: canary, Message: canary}},
				}}},
			},
			wantReason:       ReasonStagingFailed,
			wantSubstr:       "exit with code 10",
			wantInputsReason: ReasonWranglerJsonInvalid,
		},
		{
			name: "stage exit 11 maps to BindingNameConflict",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitBindingNameConflict, Reason: canary, Message: canary}},
				}}},
			},
			wantReason:       ReasonStagingFailed,
			wantSubstr:       "code 11",
			wantInputsReason: ReasonBindingNameConflict,
		},
		{
			name: "stage exit 12 maps to BundleTooLarge",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitBundleTooLarge, Reason: canary, Message: canary}},
				}}},
			},
			wantReason:       ReasonStagingFailed,
			wantSubstr:       "code 12",
			wantInputsReason: ReasonBundleTooLarge,
		},
		{
			name: "stage CrashLoopBackOff with last exit 10 maps to WranglerJsonInvalid",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:                 "stage",
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitWranglerJsonInvalid, Message: canary}},
				}}},
			},
			wantReason:       ReasonStagingFailed,
			wantSubstr:       "CrashLoopBackOff",
			wantInputsReason: ReasonWranglerJsonInvalid,
		},
		{
			name: "stage exit 137 and 143 stay unmapped",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}},
				}}},
			},
			wantReason: ReasonStagingFailed,
			wantSubstr: "137",
		},
		{
			name: "stage exit 143 stays unmapped",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 143}},
				}}},
			},
			wantReason: ReasonStagingFailed,
			wantSubstr: "143",
		},
		{
			name: "stage exit 20 maps to fleet StagerContractMismatch only",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitContractMismatch, Reason: canary, Message: canary}},
				}}},
			},
			wantReason: ReasonStagerContractMismatch,
			wantSubstr: "StagerContractMismatch",
		},
		{
			name: "stage CrashLoopBackOff with last exit 20 preserves CrashLoopBackOff context",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:                 "stage",
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitContractMismatch, Message: canary}},
				}}},
			},
			wantReason: ReasonStagerContractMismatch,
			wantSubstr: "CrashLoopBackOff",
		},
		{
			name: "stage Running with last exit 20 keeps StagerContractMismatch",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:                 "stage",
					State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitContractMismatch, Message: canary}},
				}}},
			},
			wantReason: ReasonStagerContractMismatch,
			wantSubstr: "restarting",
		},
		{
			name: "stage Running with last exit 0 stays healthy",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:                 "stage",
					State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
				}}},
			},
		},
		{
			name: "stage Terminated exit 0 clears prior last exit 20",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:                 "stage",
					State:                corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitContractMismatch}},
				}}},
			},
		},
		{
			name: "stage exit 21 maps to fleet DigestMismatch only",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "stage",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitDigestMismatch, Reason: canary, Message: canary}},
				}}},
			},
			wantReason: ReasonDigestMismatch,
			wantSubstr: "DigestMismatch",
		},
		{
			name: "non-stage init exit 21 is NOT mapped to DigestMismatch",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "other-init",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitDigestMismatch}},
				}}},
			},
			wantReason: ReasonStagingFailed,
			wantSubstr: "other-init",
		},
		{
			name: "non-stage init exit 20 is NOT mapped to StagerContractMismatch",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "other-init",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitContractMismatch}},
				}}},
			},
			wantReason: ReasonStagingFailed,
			wantSubstr: "other-init",
		},
		{
			name: "non-stage init exit 10 is NOT mapped",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "other-init",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: stagercontract.ExitWranglerJsonInvalid}},
				}}},
			},
			wantReason: ReasonStagingFailed,
			wantSubstr: "other-init",
		},
		{
			name: "init CrashLoopBackOff with non-zero last exit",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
					Name:                 "stage",
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: canary}},
				}}},
			},
			wantReason: ReasonStagingFailed,
			wantSubstr: "CrashLoopBackOff",
		},
		{
			name: "workerd InvalidImageName",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "workerd",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "InvalidImageName", Message: canary}},
				}}},
			},
			wantReason: ReasonImagePullBackOff,
			wantSubstr: "InvalidImageName",
		},
		{
			name: "workerd explicit OOMKilled terminated",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:  WorkerdContainerName,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", Message: canary}},
				}}},
			},
			wantReason: ReasonContainerOOMKilled,
			wantSubstr: "OOMKilled (exit 137)",
		},
		{
			name: "workerd CrashLoopBackOff with last OOMKilled",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:                 WorkerdContainerName,
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", Message: canary}},
				}}},
			},
			wantReason: ReasonContainerOOMKilled,
			wantSubstr: "CrashLoopBackOff",
		},
		{
			name: "workerd bare exit 137 without OOMKilled reason is WorkerdCrashLoop",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:  WorkerdContainerName,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error", Message: canary}},
				}}},
			},
			wantReason: ReasonWorkerdCrashLoop,
			wantSubstr: "code 137",
		},
		{
			name: "workerd CrashLoopBackOff with exit 1",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:                 WorkerdContainerName,
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: canary}},
				}}},
			},
			wantReason: ReasonWorkerdCrashLoop,
			wantSubstr: "exit 1, CrashLoopBackOff",
		},
		{
			name: "workerd CrashLoopBackOff without LastTerminationState",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:  WorkerdContainerName,
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: canary}},
				}}},
			},
			wantReason: ReasonWorkerdCrashLoop,
			wantSubstr: "in CrashLoopBackOff",
		},
		{
			name: "recovered Ready workerd ignores stale OOMKilled LastTerminationState",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:                 WorkerdContainerName,
					Ready:                true,
					State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", Message: canary}},
				}}},
			},
		},
		{
			name: "cleanly terminated exit 0 workerd ignores stale LastTerminationState",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:                 WorkerdContainerName,
					State:                corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
				}}},
			},
		},
		{
			name: "sidecar crash is ignored",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "sidecar",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
				}}},
			},
		},
		{
			name: "earlier sidecar ImagePullBackOff does not mask workerd crash",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
					{
						Name:  "sidecar",
						State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: canary}},
					},
					{
						Name:  WorkerdContainerName,
						State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: canary}},
					},
				}},
			},
			wantReason: ReasonWorkerdCrashLoop,
			wantSubstr: "code 1",
		},
		{
			name: "earlier sidecar ImagePullBackOff does not mask workerd OOMKilled",
			pod: corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "p1"},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
					{
						Name:  "sidecar",
						State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: canary}},
					},
					{
						Name:                 WorkerdContainerName,
						Ready:                false,
						State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
						LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", Message: canary}},
					},
				}},
			},
			wantReason: ReasonContainerOOMKilled,
			wantSubstr: "OOMKilled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pf := classifyPodFailure(&tc.pod)
			wantSub := tc.wantSubstr
			if tc.name == "stage exit 10 maps to WranglerJsonInvalid" {
				wantSub = "code 10"
			}
			if pf.fleetReason != tc.wantReason || (wantSub != "" && !strings.Contains(pf.fleetMsg, wantSub)) || pf.inputsReason != tc.wantInputsReason {
				t.Fatalf("got %+v, want fleet=(%q, substr %q) inputs=%q", pf, tc.wantReason, wantSub, tc.wantInputsReason)
			}
			if strings.Contains(pf.fleetMsg, canary) || strings.Contains(pf.inputsMsg, canary) {
				t.Fatalf("canary leaked into condition message: %+v", pf)
			}
		})
	}

	// Verify sanitizeCachedPod strips Spec, Annotations, and Messages/non-whitelisted reasons.
	raw := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "prod",
			Name:        "p1",
			Labels:      map[string]string{ManagedByLabel: ManagedByValue, ComponentLabel: ComponentWorkerd, NameLabel: "wk"},
			Annotations: map[string]string{"secret": canary},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "workerd", Env: []corev1.EnvVar{{Name: "TOK", Value: canary}}}}},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name:                 "stage",
				State:                corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: canary, Message: canary}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: canary, Message: canary}},
			}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:                 "workerd",
				Ready:                true,
				State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", Message: canary}},
			}, {
				Name:                 "other",
				State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: canary, Message: canary}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: canary, Message: canary}},
			}},
		},
	}
	out, err := sanitizeCachedPod(raw)
	if err != nil {
		t.Fatal(err)
	}
	cleaned := out.(*corev1.Pod)
	if len(cleaned.Annotations) != 0 || len(cleaned.Spec.Containers) != 0 {
		t.Fatalf("cache transform kept sensitive fields: annotations=%v spec=%+v", cleaned.Annotations, cleaned.Spec)
	}
	if initCS := cleaned.Status.InitContainerStatuses[0]; initCS.State.Terminated.Reason != "" || initCS.State.Terminated.Message != "" ||
		initCS.LastTerminationState.Terminated.Reason != "" || initCS.LastTerminationState.Terminated.Message != "" {
		t.Fatalf("cache transform kept unsanitized init terminated state: %+v", initCS)
	}
	if wCS := cleaned.Status.ContainerStatuses[0]; !wCS.Ready || wCS.State.Running == nil || !wCS.State.Running.StartedAt.IsZero() ||
		wCS.LastTerminationState.Terminated.Reason != "OOMKilled" || wCS.LastTerminationState.Terminated.Message != "" {
		t.Fatalf("cache transform mishandled workerd Ready/Running/OOMKilled: %+v", wCS)
	}
	if appCS := cleaned.Status.ContainerStatuses[1]; appCS.State.Waiting.Reason != "" || appCS.State.Waiting.Message != "" ||
		appCS.LastTerminationState.Terminated.Reason != "" || appCS.LastTerminationState.Terminated.Message != "" {
		t.Fatalf("cache transform kept unsanitized container state: %+v", appCS)
	}

	// Verify sanitizeCachedReplicaSet keeps revision annotation only and strips Spec/Status.
	rawRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "prod",
			Name:        "wk-rs1",
			Labels:      map[string]string{ManagedByLabel: ManagedByValue, ComponentLabel: ComponentWorkerd, NameLabel: "wk"},
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "3", "secret": canary},
		},
		Spec:   appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "workerd", Env: []corev1.EnvVar{{Name: "TOK", Value: canary}}}}}}},
		Status: appsv1.ReplicaSetStatus{Replicas: 2},
	}
	rsOut, err := sanitizeCachedReplicaSet(rawRS)
	if err != nil {
		t.Fatal(err)
	}
	cleanRS := rsOut.(*appsv1.ReplicaSet)
	if len(cleanRS.Annotations) != 1 || cleanRS.Annotations["deployment.kubernetes.io/revision"] != "3" || len(cleanRS.Spec.Template.Spec.Containers) != 0 || cleanRS.Status.Replicas != 0 {
		t.Fatalf("ReplicaSet cache transform kept sensitive fields: anns=%v spec=%+v status=%+v", cleanRS.Annotations, cleanRS.Spec, cleanRS.Status)
	}
}

func TestPodReachesWorkerPredicate(t *testing.T) {
	pred := podReachesWorker()
	managed := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "p1", Labels: map[string]string{
		ManagedByLabel: ManagedByValue, ComponentLabel: ComponentWorkerd, NameLabel: "wk",
	}}}
	foreign := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "other"}}
	if pred.Create(event.CreateEvent{Object: foreign}) || !pred.Create(event.CreateEvent{Object: managed}) {
		t.Fatal("Create predicate failed")
	}
	if pred.Update(event.UpdateEvent{ObjectOld: managed, ObjectNew: managed.DeepCopy()}) {
		t.Fatal("no-op Pod update should not enqueue")
	}
	changed := managed.DeepCopy()
	changed.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "stage", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
	if !pred.Update(event.UpdateEvent{ObjectOld: managed, ObjectNew: changed}) {
		t.Fatal("initContainerStatus change should enqueue")
	}
	appChanged := managed.DeepCopy()
	appChanged.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "workerd", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull"}}}}
	if !pred.Update(event.UpdateEvent{ObjectOld: managed, ObjectNew: appChanged}) {
		t.Fatal("containerStatus change should enqueue")
	}
	unreadyPod := managed.DeepCopy()
	unreadyPod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "workerd", Ready: false, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	readyPod := unreadyPod.DeepCopy()
	readyPod.Status.ContainerStatuses[0].Ready = true
	if !pred.Update(event.UpdateEvent{ObjectOld: unreadyPod, ObjectNew: readyPod}) {
		t.Fatal("Ready transition should enqueue")
	}
	waitToRun := managed.DeepCopy()
	waitToRun.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "workerd", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	if !pred.Update(event.UpdateEvent{ObjectOld: managed, ObjectNew: waitToRun}) {
		t.Fatal("State.Running transition should enqueue")
	}
	termErr := managed.DeepCopy()
	termErr.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "workerd", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}}}}
	termOOM := termErr.DeepCopy()
	termOOM.Status.ContainerStatuses[0].State.Terminated.Reason = "OOMKilled"
	if !pred.Update(event.UpdateEvent{ObjectOld: termErr, ObjectNew: termOOM}) {
		t.Fatal("Terminated.Reason -> OOMKilled transition should enqueue")
	}
	termLastErr := managed.DeepCopy()
	termLastErr.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "workerd", LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}}}}
	termLastOOM := termLastErr.DeepCopy()
	termLastOOM.Status.ContainerStatuses[0].LastTerminationState.Terminated.Reason = "OOMKilled"
	if !pred.Update(event.UpdateEvent{ObjectOld: termLastErr, ObjectNew: termLastOOM}) {
		t.Fatal("LastTerminationState.Terminated.Reason -> OOMKilled transition should enqueue")
	}
	deleting := managed.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	if !pred.Update(event.UpdateEvent{ObjectOld: managed, ObjectNew: deleting}) {
		t.Fatal("DeletionTimestamp change should enqueue")
	}
}

func TestInspectPodsTierPrecedence(t *testing.T) {
	scheme := deploymentTestScheme(t)
	worker := baseWorkerForDeployment()
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   worker.Namespace,
			Name:        worker.Name,
			UID:         "dep-uid",
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       worker.Namespace,
			Name:            worker.Name + "-rs1",
			UID:             "rs-uid",
			Labels:          podLabels(worker),
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
		},
	}
	makePod := func(name string, exitCode int32) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       worker.Namespace,
				Name:            name,
				Labels:          podLabels(worker),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
			Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
				Name:  StageContainerName,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exitCode}},
			}}},
		}
	}

	t.Run("exit 20 beats exit 21 and exit 10", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			rs,
			makePod("a-digest", stagercontract.ExitDigestMismatch),
			makePod("b-wrangler", stagercontract.ExitWranglerJsonInvalid),
			makePod("c-contract", stagercontract.ExitContractMismatch),
		).Build()
		pf, stageOK, err := inspectPods(t.Context(), cl, worker, dep)
		if err != nil {
			t.Fatal(err)
		}
		if stageOK || pf.fleetReason != ReasonStagerContractMismatch || pf.inputsReason != "" || !strings.Contains(pf.fleetMsg, "c-contract") {
			t.Fatalf("got (%+v, stageOK=%v), want StagerContractMismatch on c-contract with empty inputsReason and stageOK=false", pf, stageOK)
		}
	})

	t.Run("exit 21 beats exit 10 and first sorted pod wins", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			rs,
			makePod("a-wrangler", stagercontract.ExitWranglerJsonInvalid),
			makePod("b-digest", stagercontract.ExitDigestMismatch),
			makePod("c-digest", stagercontract.ExitDigestMismatch),
		).Build()
		pf, stageOK, err := inspectPods(t.Context(), cl, worker, dep)
		if err != nil {
			t.Fatal(err)
		}
		if stageOK || pf.fleetReason != ReasonDigestMismatch || pf.inputsReason != "" || !strings.Contains(pf.fleetMsg, "b-digest") {
			t.Fatalf("got (%+v, stageOK=%v), want DigestMismatch on b-digest with empty inputsReason and stageOK=false", pf, stageOK)
		}
	})

	t.Run("first sorted pod wins within inputsReady tier", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			rs,
			makePod("a-wrangler", stagercontract.ExitWranglerJsonInvalid),
			makePod("b-size", stagercontract.ExitBundleTooLarge),
		).Build()
		pf, stageOK, err := inspectPods(t.Context(), cl, worker, dep)
		if err != nil {
			t.Fatal(err)
		}
		if stageOK || pf.inputsReason != ReasonWranglerJsonInvalid || !strings.Contains(pf.inputsMsg, "a-wrangler") {
			t.Fatalf("got (%+v, stageOK=%v), want WranglerJsonInvalid on a-wrangler and stageOK=false", pf, stageOK)
		}
	})

	t.Run("first sorted pod wins within StagerContractMismatch tier", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			rs,
			makePod("a-contract", stagercontract.ExitContractMismatch),
			makePod("b-contract", stagercontract.ExitContractMismatch),
		).Build()
		pf, stageOK, err := inspectPods(t.Context(), cl, worker, dep)
		if err != nil {
			t.Fatal(err)
		}
		if stageOK || pf.fleetReason != ReasonStagerContractMismatch || !strings.Contains(pf.fleetMsg, "a-contract") {
			t.Fatalf("got (%+v, stageOK=%v), want StagerContractMismatch on a-contract and stageOK=false", pf, stageOK)
		}
	})

	t.Run("generic StagingFailed beats ImagePullBackOff", func(t *testing.T) {
		pullPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       worker.Namespace,
				Name:            "a-pull",
				Labels:          podLabels(worker),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
			Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
				Name:  StageContainerName,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}}},
		}
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			rs,
			pullPod,
			makePod("b-gen", stagercontract.ExitFailed),
		).Build()
		pf, stageOK, err := inspectPods(t.Context(), cl, worker, dep)
		if err != nil {
			t.Fatal(err)
		}
		if stageOK || pf.fleetReason != ReasonStagingFailed || !strings.Contains(pf.fleetMsg, "b-gen") {
			t.Fatalf("got (%+v, stageOK=%v), want StagingFailed on b-gen and stageOK=false", pf, stageOK)
		}
	})

	t.Run("OOMKilled beats WorkerdCrashLoop and ImagePullBackOff across pods", func(t *testing.T) {
		pullPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       worker.Namespace,
				Name:            "a-pull",
				Labels:          podLabels(worker),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				Name:  WorkerdContainerName,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}}},
		}
		crashPod := makePod("b-crash", 0)
		crashPod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  WorkerdContainerName,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}},
		}}
		oomPod := makePod("c-oom", 0)
		oomPod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  WorkerdContainerName,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
		}}
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rs, pullPod, crashPod, oomPod).Build()
		pf, stageOK, err := inspectPods(t.Context(), cl, worker, dep)
		if err != nil {
			t.Fatal(err)
		}
		if !stageOK || pf.fleetReason != ReasonContainerOOMKilled || !strings.Contains(pf.fleetMsg, "c-oom") {
			t.Fatalf("got (%+v, stageOK=%v), want ContainerOOMKilled on c-oom and stageOK=true", pf, stageOK)
		}
		clNoOOM := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rs, pullPod, crashPod).Build()
		pf2, stageOK2, err := inspectPods(t.Context(), clNoOOM, worker, dep)
		if err != nil {
			t.Fatal(err)
		}
		if !stageOK2 || pf2.fleetReason != ReasonWorkerdCrashLoop || !strings.Contains(pf2.fleetMsg, "b-crash") {
			t.Fatalf("got (%+v, stageOK=%v), want WorkerdCrashLoop on b-crash and stageOK=true", pf2, stageOK2)
		}
	})

	t.Run("no ReplicaSet, only terminating pod, or Pending pod yields stageSucceeded=false", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		if _, stageOK, err := inspectPods(t.Context(), cl, worker, dep); err != nil || stageOK {
			t.Fatalf("no RS: got stageOK=%v err=%v, want false, nil", stageOK, err)
		}
		term := metav1.Now()
		termPod := makePod("term-pod", 0)
		termPod.DeletionTimestamp = &term
		termPod.Finalizers = []string{"test/hold"}
		cl2 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rs, termPod).Build()
		if _, stageOK, err := inspectPods(t.Context(), cl2, worker, dep); err != nil || stageOK {
			t.Fatalf("only terminating pod: got stageOK=%v err=%v, want false, nil", stageOK, err)
		}
		pendingPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       worker.Namespace,
				Name:            "pending-pod",
				Labels:          podLabels(worker),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
		}
		clPending := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rs, pendingPod).Build()
		if _, stageOK, err := inspectPods(t.Context(), clPending, worker, dep); err != nil || stageOK {
			t.Fatalf("Pending pod with empty InitContainerStatuses: got stageOK=%v err=%v, want false, nil", stageOK, err)
		}
		runningStagePod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       worker.Namespace,
				Name:            "running-stage-pod",
				Labels:          podLabels(worker),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  StageContainerName,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}
		clRunning := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rs, runningStagePod).Build()
		if _, stageOK, err := inspectPods(t.Context(), clRunning, worker, dep); err != nil || stageOK {
			t.Fatalf("pod with stage still Running: got stageOK=%v err=%v, want false, nil", stageOK, err)
		}
		healthyPod := makePod("ok-pod", 0)
		cl3 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rs, healthyPod).Build()
		if pf, stageOK, err := inspectPods(t.Context(), cl3, worker, dep); err != nil || !stageOK || pf.fleetReason != "" || pf.inputsReason != "" {
			t.Fatalf("healthy pod: got (%+v, stageOK=%v, err=%v), want empty failure and stageOK=true", pf, stageOK, err)
		}
	})
}
