package controller

import (
	"strconv"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

var testRuntime = RuntimeOptions{
	WorkerdImage: "docker.io/cloudflare/workerd@sha256:" + strings.Repeat("a", 64),
	StagerImage:  "ghcr.io/av-elier/kworkerd-stager@sha256:" + strings.Repeat("b", 64),
}

func deploymentTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func baseWorkerForDeployment() *v1alpha1.Worker {
	return &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "payments",
			UID:       types.UID("11111111-2222-3333-4444-555555555555"),
		},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{
					Code: "export default { fetch() { return new Response('ok') } }",
				},
			},
		},
	}
}

func envMap(envs []corev1.EnvVar) map[string]corev1.EnvVar {
	out := make(map[string]corev1.EnvVar, len(envs))
	for _, e := range envs {
		out[e.Name] = e
	}
	return out
}

func volumeMap(vols []corev1.Volume) map[string]corev1.Volume {
	out := make(map[string]corev1.Volume, len(vols))
	for _, v := range vols {
		out[v.Name] = v
	}
	return out
}

func mountMap(mounts []corev1.VolumeMount) map[string]corev1.VolumeMount {
	out := make(map[string]corev1.VolumeMount, len(mounts))
	for _, m := range mounts {
		out[m.Name] = m
	}
	return out
}

func TestBuildDeploymentDefaultInline(t *testing.T) {
	scheme := deploymentTestScheme(t)
	worker := baseWorkerForDeployment()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "primary"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"},
	}
	res, err := resolveResources(worker, "")
	if err != nil {
		t.Fatalf("resolveResources: %v", err)
	}
	dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
	if err != nil {
		t.Fatalf("BuildDeployment: %v", err)
	}

	if dep.Namespace != "prod" || dep.Name != "payments" {
		t.Fatalf("metadata = %s/%s, want prod/payments", dep.Namespace, dep.Name)
	}
	if dep.APIVersion != "apps/v1" || dep.Kind != "Deployment" {
		t.Fatalf("TypeMeta = %s/%s, want apps/v1 Deployment", dep.APIVersion, dep.Kind)
	}
	if dep.Labels[ManagedByLabel] != ManagedByValue || dep.Labels[NameLabel] != "payments" || dep.Labels[ComponentLabel] != ComponentDeployment {
		t.Fatalf("Deployment labels = %v", dep.Labels)
	}
	ref := metav1.GetControllerOf(dep)
	if ref == nil || ref.Kind != "Worker" || ref.Name != "payments" || ref.UID != worker.UID || ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Fatalf("controller OwnerReference = %+v", ref)
	}

	// Strategy, replicas, readiness & progress deadline.
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 2 {
		t.Fatalf("replicas = %v, want 2", dep.Spec.Replicas)
	}
	if dep.Spec.MinReadySeconds != 10 {
		t.Fatalf("minReadySeconds = %d, want 10", dep.Spec.MinReadySeconds)
	}
	if dep.Spec.ProgressDeadlineSeconds == nil || *dep.Spec.ProgressDeadlineSeconds != 600 {
		t.Fatalf("progressDeadlineSeconds = %v, want 600", dep.Spec.ProgressDeadlineSeconds)
	}
	for _, tc := range []struct {
		stopMs   int
		wantMin  int32
		wantDead int32
	}{
		{8000, 10, 600},
		{478000, 480, 600},
		{479000, 481, 601},
		{597000, 599, 719},
		{600000, 602, 722},
		{3600000, 3602, 3722},
	} {
		gotMin := minReadySeconds(tc.stopMs)
		gotDead := progressDeadlineSeconds(gotMin)
		if gotMin != tc.wantMin || gotDead != tc.wantDead {
			t.Fatalf("stopMs=%d: (minReady=%d, progressDeadline=%d), want (%d, %d)", tc.stopMs, gotMin, gotDead, tc.wantMin, tc.wantDead)
		}
	}
	longWorker := worker.DeepCopy()
	longWorker.Spec.Runtime = &v1alpha1.WorkerRuntime{
		Workerd: &v1alpha1.WorkerdConfig{ClusterStopTimeoutMs: ptr.To(600000)},
	}
	longDep, err := BuildDeployment(longWorker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
	if err != nil {
		t.Fatal(err)
	}
	if longDep.Spec.MinReadySeconds != 602 || longDep.Spec.ProgressDeadlineSeconds == nil || *longDep.Spec.ProgressDeadlineSeconds != 722 {
		t.Fatalf("BuildDeployment(600000ms) = (minReady=%d, deadline=%v), want (602, 722)", longDep.Spec.MinReadySeconds, longDep.Spec.ProgressDeadlineSeconds)
	}
	if dep.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType ||
		dep.Spec.Strategy.RollingUpdate == nil ||
		dep.Spec.Strategy.RollingUpdate.MaxSurge.IntValue() != 1 ||
		dep.Spec.Strategy.RollingUpdate.MaxUnavailable.IntValue() != 0 {
		t.Fatalf("strategy = %+v, want RollingUpdate maxSurge=1 maxUnavailable=0", dep.Spec.Strategy)
	}

	wantPodLabels := map[string]string{
		ManagedByLabel: ManagedByValue,
		NameLabel:      "payments",
		ComponentLabel: ComponentWorkerd,
	}
	for k, v := range wantPodLabels {
		if dep.Spec.Selector.MatchLabels[k] != v || dep.Spec.Template.Labels[k] != v {
			t.Fatalf("selector/template label %s mismatch: sel=%v tpl=%v", k, dep.Spec.Selector.MatchLabels, dep.Spec.Template.Labels)
		}
	}
	if len(dep.Spec.Template.Annotations) != 0 {
		t.Fatalf("expected no template annotations for WI store, got %v", dep.Spec.Template.Annotations)
	}

	ps := dep.Spec.Template.Spec
	if ps.AutomountServiceAccountToken == nil || *ps.AutomountServiceAccountToken {
		t.Fatalf("automountServiceAccountToken = %v, want false", ps.AutomountServiceAccountToken)
	}
	if ps.TerminationGracePeriodSeconds == nil || *ps.TerminationGracePeriodSeconds != 45 {
		t.Fatalf("terminationGracePeriodSeconds = %v, want 45", ps.TerminationGracePeriodSeconds)
	}
	psc := ps.SecurityContext
	if psc == nil || psc.RunAsNonRoot == nil || !*psc.RunAsNonRoot ||
		psc.RunAsUser == nil || *psc.RunAsUser != 65532 ||
		psc.RunAsGroup == nil || *psc.RunAsGroup != 65532 ||
		psc.FSGroup == nil || *psc.FSGroup != 65532 ||
		psc.SeccompProfile == nil || psc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatalf("PodSecurityContext = %+v, want restricted UID/GID/FSGroup 65532 + RuntimeDefault", psc)
	}

	// Topology spread constraints (hostname + zone, ScheduleAnyway) for replicas >= 2.
	if len(ps.TopologySpreadConstraints) != 2 {
		t.Fatalf("TopologySpreadConstraints len = %d, want 2", len(ps.TopologySpreadConstraints))
	}
	keys := map[string]bool{}
	for _, tsc := range ps.TopologySpreadConstraints {
		if tsc.MaxSkew != 1 || tsc.WhenUnsatisfiable != corev1.ScheduleAnyway {
			t.Fatalf("unexpected TopologySpreadConstraint: %+v", tsc)
		}
		if tsc.LabelSelector == nil {
			t.Fatalf("TopologySpreadConstraint missing LabelSelector: %+v", tsc)
		}
		for k, v := range wantPodLabels {
			if tsc.LabelSelector.MatchLabels[k] != v {
				t.Fatalf("TopologySpreadConstraint LabelSelector = %v, want %v", tsc.LabelSelector.MatchLabels, wantPodLabels)
			}
		}
		keys[tsc.TopologyKey] = true
	}
	if !keys["kubernetes.io/hostname"] || !keys["topology.kubernetes.io/zone"] {
		t.Fatalf("TopologySpreadConstraints keys = %v, want hostname and zone", keys)
	}

	// Volumes.
	vols := volumeMap(ps.Volumes)
	if appVol := vols["app"]; appVol.EmptyDir == nil || appVol.EmptyDir.Medium != corev1.StorageMediumMemory || appVol.EmptyDir.SizeLimit.String() != "128Mi" {
		t.Fatalf("app volume = %+v", appVol)
	}
	if dataVol := vols["data"]; dataVol.EmptyDir == nil || dataVol.EmptyDir.Medium != "" || dataVol.EmptyDir.SizeLimit.String() != "1Gi" {
		t.Fatalf("data volume = %+v", dataVol)
	}
	if keyVol := vols["cluster-key"]; keyVol.Secret == nil || keyVol.Secret.SecretName != "payments-cluster-key" ||
		keyVol.Secret.DefaultMode == nil || *keyVol.Secret.DefaultMode != 0o400 ||
		len(keyVol.Secret.Items) != 1 || keyVol.Secret.Items[0].Key != ClusterKeyEntry || keyVol.Secret.Items[0].Path != ClusterKeyEntry {
		t.Fatalf("cluster-key volume = %+v", keyVol)
	}
	if srcVol := vols["source"]; srcVol.ConfigMap == nil || srcVol.ConfigMap.Name != "payments-source" {
		t.Fatalf("source volume = %+v", srcVol)
	}

	// Stage initContainer.
	if len(ps.InitContainers) != 1 {
		t.Fatalf("InitContainers len = %d, want 1", len(ps.InitContainers))
	}
	stage := ps.InitContainers[0]
	if stage.Name != StageContainerName || stage.Image != testRuntime.StagerImage {
		t.Fatalf("stage container = %+v", stage)
	}
	wantStageArgs := "stage --contract=" + strconv.Itoa(stagercontract.ContractVersion) + " --worker-name=payments --app-dir=/app --app-dir-size-limit=134217728 --source-dir=/var/run/kworkerd/source"
	if got := strings.Join(stage.Args, " "); got != wantStageArgs {
		t.Fatalf("stage args = %q, want %q", got, wantStageArgs)
	}
	if ps.EnableServiceLinks == nil || *ps.EnableServiceLinks {
		t.Fatalf("EnableServiceLinks = %v, want false", ps.EnableServiceLinks)
	}
	if _, hasTmp := vols["stage-tmp"]; hasTmp {
		t.Fatal("inline Worker must not mount stage-tmp volume")
	}
	if stage.SecurityContext == nil || stage.SecurityContext.AllowPrivilegeEscalation == nil || *stage.SecurityContext.AllowPrivilegeEscalation ||
		stage.SecurityContext.ReadOnlyRootFilesystem == nil || !*stage.SecurityContext.ReadOnlyRootFilesystem ||
		stage.SecurityContext.Capabilities == nil || len(stage.SecurityContext.Capabilities.Drop) != 1 || stage.SecurityContext.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("stage SecurityContext = %+v", stage.SecurityContext)
	}
	if stage.Resources.Requests.Cpu().String() != "50m" || stage.Resources.Requests.Memory().String() != "64Mi" ||
		stage.Resources.Limits.Cpu().String() != "500m" || stage.Resources.Limits.Memory().String() != "256Mi" {
		t.Fatalf("stage resources = %+v", stage.Resources)
	}
	sm := mountMap(stage.VolumeMounts)
	if sm["app"].MountPath != "/app" || sm["app"].ReadOnly || sm["source"].MountPath != "/var/run/kworkerd/source" || !sm["source"].ReadOnly {
		t.Fatalf("stage mounts = %+v", sm)
	}

	// workerd container.
	if len(ps.Containers) != 1 {
		t.Fatalf("Containers len = %d, want 1", len(ps.Containers))
	}
	w := ps.Containers[0]
	if w.Name != WorkerdContainerName || w.Image != testRuntime.WorkerdImage {
		t.Fatalf("workerd container = %+v", w)
	}
	if got := strings.Join(w.Args, " "); got != "--experimental --cluster-addr=$(POD_IP):7000 --data-dir=/data" {
		t.Fatalf("workerd args = %q", got)
	}
	if len(w.Ports) != 2 ||
		w.Ports[0].Name != "http" || w.Ports[0].ContainerPort != 8787 || w.Ports[0].Protocol != corev1.ProtocolTCP ||
		w.Ports[1].Name != "cluster" || w.Ports[1].ContainerPort != 7000 || w.Ports[1].Protocol != corev1.ProtocolTCP {
		t.Fatalf("workerd ports = %+v, want http:8787/TCP and cluster:7000/TCP", w.Ports)
	}
	if w.SecurityContext == nil || w.SecurityContext.AllowPrivilegeEscalation == nil || *w.SecurityContext.AllowPrivilegeEscalation ||
		w.SecurityContext.ReadOnlyRootFilesystem == nil || !*w.SecurityContext.ReadOnlyRootFilesystem ||
		w.SecurityContext.Capabilities == nil || len(w.SecurityContext.Capabilities.Drop) != 1 || w.SecurityContext.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("workerd SecurityContext = %+v", w.SecurityContext)
	}
	if w.Resources.Requests.Cpu().String() != "100m" || w.Resources.Requests.Memory().String() != "256Mi" ||
		w.Resources.Limits.Cpu().String() != "1" || w.Resources.Limits.Memory().String() != "512Mi" {
		t.Fatalf("workerd resources = %+v", w.Resources)
	}
	envs := envMap(w.Env)
	if envs["POD_IP"].ValueFrom == nil || envs["POD_IP"].ValueFrom.FieldRef == nil || envs["POD_IP"].ValueFrom.FieldRef.FieldPath != "status.podIP" {
		t.Fatalf("POD_IP env = %+v", envs["POD_IP"])
	}
	if got := envs["WORKERD_CLUSTER_BUCKET"].Value; got != "s3://my-bucket/prod/payments" {
		t.Fatalf("WORKERD_CLUSTER_BUCKET = %q, want no trailing slash", got)
	}
	if got := envs["WORKERD_CLUSTER_KEY_FILE"].Value; got != "/var/run/kworkerd/cluster/key" {
		t.Fatalf("WORKERD_CLUSTER_KEY_FILE = %q", got)
	}
	if got := envs["WORKERD_SHUTDOWN_DELAY_MS"].Value; got != "20000" {
		t.Fatalf("WORKERD_SHUTDOWN_DELAY_MS = %q", got)
	}
	if got := envs["WORKERD_CLUSTER_STOP_TIMEOUT_MS"].Value; got != "8000" {
		t.Fatalf("WORKERD_CLUSTER_STOP_TIMEOUT_MS = %q", got)
	}
	if w.ReadinessProbe == nil || w.ReadinessProbe.HTTPGet == nil || w.ReadinessProbe.HTTPGet.Path != "/ready" ||
		w.ReadinessProbe.HTTPGet.Port.String() != "cluster" || w.ReadinessProbe.PeriodSeconds != 2 {
		t.Fatalf("ReadinessProbe = %+v", w.ReadinessProbe)
	}
	if w.LivenessProbe == nil || w.LivenessProbe.TCPSocket == nil || w.LivenessProbe.TCPSocket.Port.String() != "http" {
		t.Fatalf("LivenessProbe = %+v", w.LivenessProbe)
	}
	wm := mountMap(w.VolumeMounts)
	if !wm["app"].ReadOnly || wm["data"].ReadOnly || !wm["cluster-key"].ReadOnly {
		t.Fatalf("workerd mounts = %+v", wm)
	}
}

func TestBuildDeploymentReplicasAndOCI(t *testing.T) {
	scheme := deploymentTestScheme(t)
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "primary"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"},
	}

	t.Run("replicas 1 omits topology spread constraints", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](1)}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		if *dep.Spec.Replicas != 1 {
			t.Fatalf("replicas = %d, want 1", *dep.Spec.Replicas)
		}
		if len(dep.Spec.Template.Spec.TopologySpreadConstraints) != 0 {
			t.Fatalf("expected no TopologySpreadConstraints for replicas=1, got %+v", dep.Spec.Template.Spec.TopologySpreadConstraints)
		}
	})

	t.Run("replicas 0 encodes 0", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{Replicas: ptr.To[int32](0)}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 {
			t.Fatalf("replicas = %v, want 0", dep.Spec.Replicas)
		}
		if len(dep.Spec.Template.Spec.TopologySpreadConstraints) != 0 {
			t.Fatalf("expected no TopologySpreadConstraints for replicas=0")
		}
	})

	t.Run("source.oci omits source volume, adds stage-tmp, pullSecretRefs, and never mounts bucket CA", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		ref := "ghcr.io/acme/my-worker@sha256:" + strings.Repeat("c", 64)
		worker.Spec.Source = v1alpha1.WorkerSource{
			OCI: &v1alpha1.WorkerSourceOCI{
				Reference:      ref,
				SubPath:        ptr.To("dist"),
				PullSecretRefs: []v1alpha1.LocalObjectRef{{Name: "regcred"}},
			},
		}
		caStore := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: "s3-ca"},
			Spec: v1alpha1.ClusterStoreSpec{
				Bucket:               "s3://my-bucket",
				CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Name: "s3-creds"},
				CABundleConfigMapRef: &v1alpha1.CABundleConfigMapRef{Name: "s3-ca"},
			},
		}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := BuildDeployment(worker, caStore, "s3://my-bucket/prod/payments/", projectedSources{valid: true, secret: sourceVersion{uid: "s", version: "1"}, bundle: sourceVersion{uid: "c", version: "1"}}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		vols := volumeMap(dep.Spec.Template.Spec.Volumes)
		if _, ok := vols["source"]; ok {
			t.Fatal("OCI Worker must not mount source volume")
		}
		if tmpVol, ok := vols["stage-tmp"]; !ok || tmpVol.EmptyDir == nil || tmpVol.EmptyDir.Medium != "" || tmpVol.EmptyDir.SizeLimit == nil || tmpVol.EmptyDir.SizeLimit.Value() != 134217728 {
			t.Fatalf("OCI Worker stage-tmp volume = %+v, want disk-backed EmptyDir 128Mi", tmpVol)
		}
		psVol, ok := vols["pull-secret-0"]
		if !ok || psVol.Secret == nil || psVol.Secret.SecretName != "regcred" || psVol.Secret.DefaultMode == nil || *psVol.Secret.DefaultMode != 0o400 ||
			len(psVol.Secret.Items) != 1 || psVol.Secret.Items[0].Key != corev1.DockerConfigJsonKey || psVol.Secret.Items[0].Path != "config.json" {
			t.Fatalf("pull-secret-0 volume = %+v", psVol)
		}
		stage := dep.Spec.Template.Spec.InitContainers[0]
		sm := mountMap(stage.VolumeMounts)
		if _, ok := sm["source"]; ok {
			t.Fatal("OCI Worker stage container must not mount source")
		}
		for _, forbidden := range []string{"store-ca", "store-creds", "cluster-key"} {
			if _, ok := sm[forbidden]; ok {
				t.Fatalf("stage container must NEVER mount %s", forbidden)
			}
		}
		if sm["stage-tmp"].MountPath != StageTmpMountPath || sm["stage-tmp"].ReadOnly {
			t.Fatalf("stage-tmp mount = %+v", sm["stage-tmp"])
		}
		if sm["pull-secret-0"].MountPath != PullSecretsMountPath+"/0000" || !sm["pull-secret-0"].ReadOnly {
			t.Fatalf("pull-secret-0 mount = %+v", sm["pull-secret-0"])
		}
		gotArgs := strings.Join(stage.Args, " ")
		wantArgs := "stage --contract=" + strconv.Itoa(stagercontract.ContractVersion) + " --worker-name=payments --app-dir=/app --app-dir-size-limit=134217728 --oci-ref=" + ref + " --tmp-dir=/var/run/kworkerd/tmp --sub-path=dist --pull-secrets-dir=/var/run/kworkerd/pull-secrets"
		if gotArgs != wantArgs {
			t.Fatalf("OCI stage args = %q, want %q", gotArgs, wantArgs)
		}

		// With AllowHTTPRegistry enabled, --allow-http-registry=true is appended.
		httpRT := testRuntime
		httpRT.AllowHTTPRegistry = true
		depHTTP, err := BuildDeployment(worker, caStore, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, httpRT, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(depHTTP.Spec.Template.Spec.InitContainers[0].Args, " "), "--allow-http-registry=true") {
			t.Fatalf("expected --allow-http-registry=true, got %v", depHTTP.Spec.Template.Spec.InitContainers[0].Args)
		}
		if dep.Spec.Template.Spec.EnableServiceLinks == nil || *dep.Spec.Template.Spec.EnableServiceLinks {
			t.Fatalf("EnableServiceLinks = %v, want false", dep.Spec.Template.Spec.EnableServiceLinks)
		}
	})

	t.Run("resolveResources enforces shared MaxAppDirSizeLimit and MaxPullSecrets", func(t *testing.T) {
		wBig := baseWorkerForDeployment()
		wBig.Spec.Runtime = &v1alpha1.WorkerRuntime{AppDirSizeLimit: ptr.To(intstr.FromString("2Gi"))}
		if _, err := resolveResources(wBig, ""); err == nil {
			t.Fatal("expected error for appDirSizeLimit > 1Gi")
		}
		wMany := baseWorkerForDeployment()
		refs := make([]v1alpha1.LocalObjectRef, stagercontract.MaxPullSecrets+1)
		for i := range refs {
			refs[i] = v1alpha1.LocalObjectRef{Name: "s"}
		}
		wMany.Spec.Source = v1alpha1.WorkerSource{OCI: &v1alpha1.WorkerSourceOCI{
			Reference:      "ghcr.io/acme/my-worker@sha256:" + strings.Repeat("c", 64),
			PullSecretRefs: refs,
		}}
		if _, err := resolveResources(wMany, ""); err == nil {
			t.Fatal("expected error for pullSecretRefs > MaxPullSecrets")
		}
	})
}

func TestBuildDeploymentCustomOverridesAndFilteredAnnotations(t *testing.T) {
	scheme := deploymentTestScheme(t)
	worker := baseWorkerForDeployment()
	worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
		Resources: &v1alpha1.ResourceRequirements{
			// Burstable: request exceeds default 512Mi limit -> no memory limit applied.
			Requests: map[string]intstr.IntOrString{"memory": intstr.FromString("1Gi")},
		},
		StageResources: &v1alpha1.ResourceRequirements{
			Requests: map[string]intstr.IntOrString{"cpu": intstr.FromString("100m")},
			Limits:   map[string]intstr.IntOrString{"memory": intstr.FromString("512Mi")},
		},
		AppDirSizeLimit:               ptr.To(intstr.FromString("256Mi")),
		WorkDirSizeLimit:              ptr.To(intstr.FromString("2Gi")),
		TerminationGracePeriodSeconds: ptr.To[int64](60),
		RuntimeClassName:              ptr.To("gvisor"),
		ServiceAccountName:            ptr.To("workload-sa"),
		ImagePullSecrets:              []v1alpha1.LocalObjectRef{{Name: "regcred"}},
		NodeSelector:                  map[string]string{"pool": "workers"},
		Tolerations: []v1alpha1.Toleration{{
			Key:               ptr.To("dedicated"),
			Operator:          ptr.To("Equal"),
			Value:             ptr.To("workers"),
			Effect:            ptr.To("NoSchedule"),
			TolerationSeconds: ptr.To[int64](30),
		}},
		PodAnnotations: map[string]string{
			"example.com/scrape":                 "true",
			"kworkerd.io/store-creds-revision":   "spoofed",
			"kworkerd.io/store-ca-revision":      "spoofed",
			"kworkerd.io/anything-else-reserved": "spoofed",
		},
		Workerd: &v1alpha1.WorkerdConfig{
			ShutdownDelayMs:      ptr.To(15000),
			ClusterStopTimeoutMs: ptr.To(5500),
			Verbose:              ptr.To(true),
		},
	}
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "primary"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"},
	}
	res, err := resolveResources(worker, "")
	if err != nil {
		t.Fatalf("resolveResources: %v", err)
	}
	if _, hasLimit := res.workerd.Limits[corev1.ResourceMemory]; hasLimit {
		t.Fatalf("Burstable memory request 1Gi must not receive default 512Mi limit, got %v", res.workerd.Limits)
	}
	dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
	if err != nil {
		t.Fatalf("BuildDeployment: %v", err)
	}

	// ceil(5500/1000) + 2 = 8
	if dep.Spec.MinReadySeconds != 8 {
		t.Fatalf("minReadySeconds = %d, want 8", dep.Spec.MinReadySeconds)
	}
	ps := dep.Spec.Template.Spec
	if *ps.TerminationGracePeriodSeconds != 60 {
		t.Fatalf("gracePeriod = %d, want 60", *ps.TerminationGracePeriodSeconds)
	}
	if ps.RuntimeClassName == nil || *ps.RuntimeClassName != "gvisor" {
		t.Fatalf("runtimeClassName = %v, want gvisor", ps.RuntimeClassName)
	}
	if ps.ServiceAccountName != "workload-sa" {
		t.Fatalf("serviceAccountName = %q, want workload-sa", ps.ServiceAccountName)
	}
	if len(ps.ImagePullSecrets) != 1 || ps.ImagePullSecrets[0].Name != "regcred" {
		t.Fatalf("imagePullSecrets = %+v", ps.ImagePullSecrets)
	}
	if ps.NodeSelector["pool"] != "workers" {
		t.Fatalf("nodeSelector = %v", ps.NodeSelector)
	}
	if len(ps.Tolerations) != 1 || ps.Tolerations[0].Key != "dedicated" || ps.Tolerations[0].Operator != corev1.TolerationOpEqual ||
		ps.Tolerations[0].Value != "workers" || ps.Tolerations[0].Effect != corev1.TaintEffectNoSchedule ||
		*ps.Tolerations[0].TolerationSeconds != 30 {
		t.Fatalf("tolerations = %+v", ps.Tolerations)
	}
	if got := dep.Spec.Template.Annotations; len(got) != 1 || got["example.com/scrape"] != "true" {
		t.Fatalf("podAnnotations = %v, want only example.com/scrape=true (reserved kworkerd.io/* filtered)", got)
	}
	vols := volumeMap(ps.Volumes)
	if vols["app"].EmptyDir.SizeLimit.String() != "256Mi" || vols["data"].EmptyDir.SizeLimit.String() != "2Gi" {
		t.Fatalf("emptyDir limits = app:%s data:%s", vols["app"].EmptyDir.SizeLimit, vols["data"].EmptyDir.SizeLimit)
	}
	w := ps.Containers[0]
	if got := strings.Join(w.Args, " "); !strings.HasSuffix(got, "--verbose") {
		t.Fatalf("expected --verbose in workerd args, got %q", got)
	}
	envs := envMap(w.Env)
	if envs["WORKERD_SHUTDOWN_DELAY_MS"].Value != "15000" || envs["WORKERD_CLUSTER_STOP_TIMEOUT_MS"].Value != "5500" {
		t.Fatalf("shutdown/stop env mismatch: %v", envs)
	}
	stageArgs := strings.Join(ps.InitContainers[0].Args, " ")
	if !strings.Contains(stageArgs, "--app-dir-size-limit=268435456") {
		t.Fatalf("expected --app-dir-size-limit=268435456 in stage args, got %q", stageArgs)
	}
}

func TestBuildDeploymentProviderCredentialsAndAnnotations(t *testing.T) {
	scheme := deploymentTestScheme(t)
	worker := baseWorkerForDeployment()
	res, err := resolveResources(worker, "")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("s3 static creds with endpoint, region, and CA bundle omits store-creds-revision", func(t *testing.T) {
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: "s3-store"},
			Spec: v1alpha1.ClusterStoreSpec{
				Bucket:               "s3://bucket",
				Endpoint:             ptr.To("https://s3.internal:9000"),
				Region:               ptr.To("eu-west-1"),
				CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Name: "s3-creds"},
				CABundleConfigMapRef: &v1alpha1.CABundleConfigMapRef{Name: "s3-ca"},
			},
		}
		s1 := projectedSources{
			secret: sourceVersion{uid: "sec-uid", version: "1"},
			bundle: sourceVersion{uid: "ca-uid", version: "10"},
			valid:  true,
		}
		s2 := projectedSources{
			secret: sourceVersion{uid: "sec-uid", version: "2"},
			bundle: sourceVersion{uid: "ca-uid", version: "10"},
			valid:  true,
		}
		dep1, err := BuildDeployment(worker, store, "s3://bucket/prod/payments/", s1, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		dep2, err := BuildDeployment(worker, store, "s3://bucket/prod/payments/", s2, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := dep1.Spec.Template.Annotations[StoreCredsRevisionAnnotation]; ok {
			t.Fatalf("s3:// store must not set %s", StoreCredsRevisionAnnotation)
		}
		ca1 := dep1.Spec.Template.Annotations[StoreCARevisionAnnotation]
		ca2 := dep2.Spec.Template.Annotations[StoreCARevisionAnnotation]
		if ca1 == "" || ca1 != ca2 {
			t.Fatalf("CA annotation must be set and independent of s3 secret version: ca1=%q ca2=%q", ca1, ca2)
		}
		vols := volumeMap(dep1.Spec.Template.Spec.Volumes)
		credsVol := vols["store-creds"].Secret
		if credsVol == nil || len(credsVol.Items) != 1 || credsVol.DefaultMode == nil || *credsVol.DefaultMode != 0o400 {
			t.Fatalf("s3 store-creds volume = %+v", credsVol)
		}
		w := dep1.Spec.Template.Spec.Containers[0]
		envs := envMap(w.Env)
		mounts := mountMap(w.VolumeMounts)
		wantCredsPath := mounts["store-creds"].MountPath + "/" + credsVol.Items[0].Path
		if envs["AWS_CREDENTIALS_FILE"].Value != wantCredsPath {
			t.Fatalf("AWS_CREDENTIALS_FILE = %q, want %q", envs["AWS_CREDENTIALS_FILE"].Value, wantCredsPath)
		}
		if envs["AWS_ENDPOINT_URL"].Value != "https://s3.internal:9000" || envs["AWS_REGION"].Value != "eu-west-1" {
			t.Fatalf("endpoint/region envs = %+v", envs)
		}
		caVol := vols["store-ca"].ConfigMap
		if caVol == nil || len(caVol.Items) != 1 || caVol.Items[0].Key != CAKey || caVol.Items[0].Path != CAKey {
			t.Fatalf("store-ca volume = %+v, want %s -> %s", caVol, CAKey, CAKey)
		}
		if envs["SSL_CERT_FILE"].Value != "/var/run/kworkerd/ca/ca.crt" {
			t.Fatalf("SSL_CERT_FILE = %q", envs["SSL_CERT_FILE"].Value)
		}
	})

	t.Run("gs static creds mount credentials.json and set store-creds-revision", func(t *testing.T) {
		store := &v1alpha1.ClusterStore{
			ObjectMeta: metav1.ObjectMeta{Name: "gs-store"},
			Spec: v1alpha1.ClusterStoreSpec{
				Bucket:               "gs://bucket",
				CredentialsSecretRef: &v1alpha1.CredentialsSecretRef{Name: "gs-creds"},
			},
		}
		s := projectedSources{
			secret: sourceVersion{uid: "gs-uid", version: "7"},
			valid:  true,
		}
		dep, err := BuildDeployment(worker, store, "gs://bucket/prod/payments/", s, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		if rev := dep.Spec.Template.Annotations[StoreCredsRevisionAnnotation]; rev == "" {
			t.Fatalf("gs:// store must set %s", StoreCredsRevisionAnnotation)
		}
		vols := volumeMap(dep.Spec.Template.Spec.Volumes)
		credsVol := vols["store-creds"].Secret
		if credsVol == nil || len(credsVol.Items) != 1 || credsVol.Items[0].Key != ProjectionKey || credsVol.Items[0].Path != "credentials.json" {
			t.Fatalf("gs store-creds volume items = %+v, want %s -> credentials.json", credsVol, ProjectionKey)
		}
		w := dep.Spec.Template.Spec.Containers[0]
		envs := envMap(w.Env)
		mounts := mountMap(w.VolumeMounts)
		wantCredsPath := mounts["store-creds"].MountPath + "/" + credsVol.Items[0].Path
		if !strings.HasSuffix(wantCredsPath, "/credentials.json") || envs["GOOGLE_APPLICATION_CREDENTIALS"].Value != wantCredsPath {
			t.Fatalf("GOOGLE_APPLICATION_CREDENTIALS = %q, want %q ending in /credentials.json", envs["GOOGLE_APPLICATION_CREDENTIALS"].Value, wantCredsPath)
		}
		if _, hasCA := dep.Spec.Template.Annotations[StoreCARevisionAnnotation]; hasCA {
			t.Fatalf("unexpected %s without CABundleConfigMapRef", StoreCARevisionAnnotation)
		}
	})
}

func TestResolveResourcesValidation(t *testing.T) {
	qty := func(s string) *intstr.IntOrString { return ptr.To(intstr.FromString(s)) }
	cases := []struct {
		name    string
		rt      *v1alpha1.WorkerRuntime
		wantErr string
	}{
		{name: "defaults valid", rt: nil},
		{name: "unparseable appDirSizeLimit", rt: &v1alpha1.WorkerRuntime{AppDirSizeLimit: qty("not-a-qty")}, wantErr: "not a valid quantity"},
		{name: "unparseable resource request", rt: &v1alpha1.WorkerRuntime{Resources: &v1alpha1.ResourceRequirements{Requests: map[string]intstr.IntOrString{"memory": intstr.FromString("bogus")}}}, wantErr: "not a valid quantity"},
		{name: "negative quantity", rt: &v1alpha1.WorkerRuntime{Resources: &v1alpha1.ResourceRequirements{Requests: map[string]intstr.IntOrString{"memory": intstr.FromString("-10Mi")}}}, wantErr: "must not be negative"},
		{name: "appDirSizeLimit zero", rt: &v1alpha1.WorkerRuntime{AppDirSizeLimit: qty("0")}, wantErr: "greater than zero"},
		{name: "workDirSizeLimit zero", rt: &v1alpha1.WorkerRuntime{WorkDirSizeLimit: qty("0Mi")}, wantErr: "greater than zero"},
		{name: "requests exceed limits", rt: &v1alpha1.WorkerRuntime{Resources: &v1alpha1.ResourceRequirements{
			Requests: map[string]intstr.IntOrString{"cpu": intstr.FromString("2")},
			Limits:   map[string]intstr.IntOrString{"cpu": intstr.FromString("1")},
		}}, wantErr: "exceeds limit"},
		{name: "workerd memory limit below appDirSizeLimit + 64Mi", rt: &v1alpha1.WorkerRuntime{
			AppDirSizeLimit: qty("128Mi"),
			Resources:       &v1alpha1.ResourceRequirements{Limits: map[string]intstr.IntOrString{"memory": intstr.FromString("191Mi")}},
		}, wantErr: "at least appDirSizeLimit + 64Mi"},
		{name: "workerd memory limit exact boundary accepted", rt: &v1alpha1.WorkerRuntime{
			AppDirSizeLimit: qty("128Mi"),
			Resources:       &v1alpha1.ResourceRequirements{Limits: map[string]intstr.IntOrString{"memory": intstr.FromString("192Mi")}},
		}},
		{name: "stage memory limit below appDirSizeLimit + 32Mi", rt: &v1alpha1.WorkerRuntime{
			AppDirSizeLimit: qty("128Mi"),
			StageResources:  &v1alpha1.ResourceRequirements{Limits: map[string]intstr.IntOrString{"memory": intstr.FromString("159Mi")}},
		}, wantErr: "at least appDirSizeLimit + 32Mi"},
		{name: "stage memory limit exact boundary accepted", rt: &v1alpha1.WorkerRuntime{
			AppDirSizeLimit: qty("128Mi"),
			StageResources:  &v1alpha1.ResourceRequirements{Limits: map[string]intstr.IntOrString{"memory": intstr.FromString("160Mi")}},
		}},
		{name: "burstable request without limit accepted", rt: &v1alpha1.WorkerRuntime{
			Resources: &v1alpha1.ResourceRequirements{Requests: map[string]intstr.IntOrString{"memory": intstr.FromString("1Gi")}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			worker := baseWorkerForDeployment()
			worker.Spec.Runtime = tc.rt
			res, err := resolveResources(worker, "")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("resolveResources err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.appDirLimit.Cmp(resource.MustParse("0")) <= 0 || res.workDirLimit.Cmp(resource.MustParse("0")) <= 0 {
				t.Fatalf("expected positive limits, got %+v", res)
			}
		})
	}
}

func TestBuildSourceConfigMap(t *testing.T) {
	scheme := deploymentTestScheme(t)
	worker := baseWorkerForDeployment()
	cm, err := BuildSourceConfigMap(worker, scheme)
	if err != nil {
		t.Fatal(err)
	}
	if cm.Namespace != "prod" || cm.Name != "payments-source" {
		t.Fatalf("metadata = %s/%s", cm.Namespace, cm.Name)
	}
	if len(cm.Data) != 1 || cm.Data["index.js"] != worker.Spec.Source.Inline.Code {
		t.Fatalf("Data without wranglerJson = %v", cm.Data)
	}
	ref := metav1.GetControllerOf(cm)
	if ref == nil || ref.UID != worker.UID || cm.Labels[ComponentLabel] != ComponentSource {
		t.Fatalf("owner/labels = ref:%+v labels:%v", ref, cm.Labels)
	}

	worker.Spec.Source.Inline.WranglerJSON = ptr.To(`{"name":"payments","no_bundle":true}`)
	cm, err = BuildSourceConfigMap(worker, scheme)
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.Data) != 2 || cm.Data["wrangler.json"] != `{"name":"payments","no_bundle":true}` {
		t.Fatalf("Data with wranglerJson = %v", cm.Data)
	}
}

func TestEnvOverlayAndDeploymentMounts(t *testing.T) {
	scheme := deploymentTestScheme(t)
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "primary"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"},
	}

	t.Run("nil or empty spec.env omits env volumes and overlay JSON", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Env = &v1alpha1.WorkerEnv{}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		if res.envOverlayJSON != "" {
			t.Fatalf("expected empty envOverlayJSON, got %q", res.envOverlayJSON)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		vols := volumeMap(dep.Spec.Template.Spec.Volumes)
		if _, ok := vols["env-overlay"]; ok {
			t.Fatal("empty spec.env must not mount env-overlay")
		}
		args := strings.Join(dep.Spec.Template.Spec.InitContainers[0].Args, " ")
		if strings.Contains(args, "--env-overlay-dir") || strings.Contains(args, "--env-refs-dir") {
			t.Fatalf("unexpected env flags in args: %q", args)
		}
	})

	t.Run("stage-only mounts with 0400 Secrets, Optional, Items, and deterministic overlay JSON", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Env = &v1alpha1.WorkerEnv{
			Vars: map[string]string{"B": "2", "A": "1"},
			ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{
				{Name: "cfg", Prefix: ptr.To("APP_"), Keys: []v1alpha1.KeyMapping{{Key: "k-1", As: ptr.To("K1")}}},
			},
			SecretRefs: []v1alpha1.SecretKeyRef{
				{Name: "sec", Optional: ptr.To(true)},
			},
		}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		cm, err := BuildEnvOverlayConfigMap(worker, res.envOverlayJSON, scheme)
		if err != nil {
			t.Fatal(err)
		}
		if cm.Name != "payments-env" || cm.Labels[ComponentLabel] != ComponentEnv {
			t.Fatalf("unexpected env cm metadata: %s %v", cm.Name, cm.Labels)
		}
		if strings.Contains(res.envOverlayJSON, `"optional":true`) == false {
			t.Fatalf("expected optional:true in overlay.json, got %s", res.envOverlayJSON)
		}
		if strings.Contains(res.envOverlayJSON, `"subdir":"cm/0000"`) == false || strings.Contains(res.envOverlayJSON, `"subdir":"sec/0000"`) == false {
			t.Fatalf("unexpected subdirs in overlay.json: %s", res.envOverlayJSON)
		}
		// Nil Optional in configMapRefs serializes as omitted/false (not true).
		if strings.Contains(res.envOverlayJSON, `"subdir":"cm/0000","optional":true`) {
			t.Fatalf("nil Optional must default to false: %s", res.envOverlayJSON)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		vols := volumeMap(dep.Spec.Template.Spec.Volumes)
		if v, ok := vols["env-overlay"]; !ok || v.ConfigMap == nil || v.ConfigMap.Name != "payments-env" {
			t.Fatalf("env-overlay vol = %+v", v)
		}
		if v, ok := vols["env-cm-0"]; !ok || v.ConfigMap == nil || v.ConfigMap.Name != "cfg" || len(v.ConfigMap.Items) != 1 || v.ConfigMap.Items[0].Key != "k-1" || v.ConfigMap.Items[0].Path != "k-1" || v.ConfigMap.Optional != nil {
			t.Fatalf("env-cm-0 vol = %+v", v)
		}
		if v, ok := vols["env-sec-0"]; !ok || v.Secret == nil || v.Secret.SecretName != "sec" || v.Secret.DefaultMode == nil || *v.Secret.DefaultMode != 0o400 || v.Secret.Optional == nil || !*v.Secret.Optional {
			t.Fatalf("env-sec-0 vol = %+v", v)
		}
		sm := mountMap(dep.Spec.Template.Spec.InitContainers[0].VolumeMounts)
		if sm["env-overlay"].MountPath != EnvOverlayMountPath || !sm["env-overlay"].ReadOnly ||
			sm["env-cm-0"].MountPath != EnvRefsMountPath+"/cm/0000" || !sm["env-cm-0"].ReadOnly ||
			sm["env-sec-0"].MountPath != EnvRefsMountPath+"/sec/0000" || !sm["env-sec-0"].ReadOnly {
			t.Fatalf("stage mounts = %+v", sm)
		}
		wm := mountMap(dep.Spec.Template.Spec.Containers[0].VolumeMounts)
		for _, forbidden := range []string{"env-overlay", "env-cm-0", "env-sec-0"} {
			if _, ok := wm[forbidden]; ok {
				t.Fatalf("workerd container must NEVER mount %s", forbidden)
			}
		}
		args := strings.Join(dep.Spec.Template.Spec.InitContainers[0].Args, " ")
		if !strings.Contains(args, "--env-overlay-dir=/var/run/kworkerd/env") || !strings.Contains(args, "--env-refs-dir=/var/run/kworkerd/env-refs") {
			t.Fatalf("missing env flags in stage args: %q", args)
		}
	})

	t.Run("resolveResources rejects invalid overlay limits and keys", func(t *testing.T) {
		manyCM := make([]v1alpha1.ConfigMapKeyRef, stagercontract.MaxConfigMapRefs+1)
		manySec := make([]v1alpha1.SecretKeyRef, stagercontract.MaxSecretRefs+1)
		manyKeys := make([]v1alpha1.KeyMapping, stagercontract.MaxEnvRefKeys+1)
		manyVars := map[string]string{}
		for i := 0; i <= stagercontract.MaxEnvOverlayEntries; i++ {
			k := "K"
			n := i
			for j := 0; j < 4; j++ {
				k += string(rune('a' + (n % 26)))
				n /= 26
			}
			manyVars[k] = "x"
		}
		bigVars := map[string]string{"BIG": strings.Repeat("z", int(stagercontract.MaxEnvOverlayBytes)+1)}
		cases := []struct {
			name string
			env  *v1alpha1.WorkerEnv
		}{
			{"too many configMapRefs", &v1alpha1.WorkerEnv{ConfigMapRefs: manyCM}},
			{"too many secretRefs", &v1alpha1.WorkerEnv{SecretRefs: manySec}},
			{"too many keys in ref", &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "c", Keys: manyKeys}}}},
			{"too many vars", &v1alpha1.WorkerEnv{Vars: manyVars}},
			{"invalid keys[].key", &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "c", Keys: []v1alpha1.KeyMapping{{Key: "..CANARY_BAD_KEY"}}}}}},
			{"binding name too long", &v1alpha1.WorkerEnv{ConfigMapRefs: []v1alpha1.ConfigMapKeyRef{{Name: "c", Prefix: ptr.To(strings.Repeat("P", 200)), Keys: []v1alpha1.KeyMapping{{Key: "k", As: ptr.To(strings.Repeat("A", 100))}}}}}},
			{"overlay.json over 512KiB", &v1alpha1.WorkerEnv{Vars: bigVars}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				w := baseWorkerForDeployment()
				w.Spec.Env = tc.env
				if _, err := resolveResources(w, ""); err == nil {
					t.Fatalf("expected resolveResources error for %s", tc.name)
				} else if strings.Contains(err.Error(), "CANARY_BAD_KEY") {
					t.Fatalf("resolveResources error echoed raw key: %q", err.Error())
				}
			})
		}
	})

	t.Run("secretsStoreEnv appended after operator env on workerd only and rejects duplicate", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Telemetry: &v1alpha1.WorkerTelemetry{
				Mode:         ptr.To("otlp"),
				OTLPEndpoint: ptr.To("http://otel:4318"),
			},
		}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		res.secretsStoreEnv = []corev1.EnvVar{{
			Name: "API_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "app-secrets"},
					Key:                  "api-token",
					Optional:             ptr.To(true),
				},
			},
		}}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		wEnv := dep.Spec.Template.Spec.Containers[0].Env
		otelIdx, apiIdx := -1, -1
		for i, e := range wEnv {
			if e.Name == "OTEL_EXPORTER_OTLP_ENDPOINT" {
				otelIdx = i
			}
			if e.Name == "API_TOKEN" {
				apiIdx = i
			}
		}
		if otelIdx < 0 || apiIdx <= otelIdx {
			t.Fatalf("expected API_TOKEN strictly after OTEL_EXPORTER_OTLP_ENDPOINT, got otelIdx=%d apiIdx=%d env=%+v", otelIdx, apiIdx, wEnv)
		}
		last := wEnv[len(wEnv)-1]
		if last.Name != "API_TOKEN" || last.ValueFrom == nil || last.ValueFrom.SecretKeyRef == nil || last.ValueFrom.SecretKeyRef.Optional == nil || !*last.ValueFrom.SecretKeyRef.Optional {
			t.Fatalf("expected API_TOKEN last on workerd container, got %+v", last)
		}
		if len(dep.Spec.Template.Spec.InitContainers[0].Env) != 0 {
			t.Fatalf("stage container must not receive secretsStoreEnv, got %+v", dep.Spec.Template.Spec.InitContainers[0].Env)
		}
		for _, dup := range [][]corev1.EnvVar{
			{{Name: "POD_IP", Value: "spoofed"}},
			{{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "spoofed"}},
			{{Name: "API_TOKEN", Value: "a"}, {Name: "API_TOKEN", Value: "b"}},
		} {
			res.secretsStoreEnv = dup
			if _, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme); err == nil {
				t.Fatalf("expected BuildDeployment to reject duplicate env var slice %+v", dup)
			}
		}
	})
}

func TestBuildDeploymentStartupProbe(t *testing.T) {
	scheme := deploymentTestScheme(t)
	worker := baseWorkerForDeployment()
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "primary"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"},
	}
	res, err := resolveResources(worker, "")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
	if err != nil {
		t.Fatal(err)
	}
	c := dep.Spec.Template.Spec.Containers[0]
	sp := c.StartupProbe
	if sp == nil {
		t.Fatal("StartupProbe is nil")
	}
	if sp.TCPSocket == nil || sp.TCPSocket.Port.String() != "http" {
		t.Fatalf("StartupProbe handler = %+v, want TCPSocket on named port http", sp.ProbeHandler)
	}
	if sp.PeriodSeconds != 2 || sp.FailureThreshold != 30 || sp.TimeoutSeconds != 1 || sp.SuccessThreshold != 1 {
		t.Fatalf("StartupProbe timing = period %d failure %d timeout %d success %d, want 2/30/1/1",
			sp.PeriodSeconds, sp.FailureThreshold, sp.TimeoutSeconds, sp.SuccessThreshold)
	}
	if c.LivenessProbe == nil || c.LivenessProbe.TCPSocket == nil || c.LivenessProbe.TCPSocket.Port.String() != "http" {
		t.Fatalf("LivenessProbe changed: %+v", c.LivenessProbe)
	}
	if c.ReadinessProbe == nil || c.ReadinessProbe.HTTPGet == nil || c.ReadinessProbe.HTTPGet.Path != "/ready" {
		t.Fatalf("ReadinessProbe changed: %+v", c.ReadinessProbe)
	}
	// The stage initContainer must not inherit probes.
	if dep.Spec.Template.Spec.InitContainers[0].StartupProbe != nil {
		t.Fatal("stage initContainer must not have a StartupProbe")
	}
}

func TestResolveResourcesAutoStageMemory(t *testing.T) {
	qty := func(s string) *intstr.IntOrString { return ptr.To(intstr.FromString(s)) }
	memLimit := func(res resolvedResources) string {
		q, ok := res.stage.Limits[corev1.ResourceMemory]
		if !ok {
			return ""
		}
		return q.String()
	}

	t.Run("default appDir keeps the 256Mi default", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := memLimit(res); got != "256Mi" {
			t.Fatalf("stage memory limit = %q, want 256Mi", got)
		}
	})

	t.Run("appDirSizeLimit 256Mi auto-sizes to 320Mi", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{AppDirSizeLimit: qty("256Mi")}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := memLimit(res); got != "320Mi" {
			t.Fatalf("stage memory limit = %q, want 320Mi (256Mi appDir + 64Mi auto margin)", got)
		}
		if got := res.stage.Requests[corev1.ResourceMemory]; got.String() != "64Mi" {
			t.Fatalf("stage memory request = %q, want 64Mi Burstable", got.String())
		}
	})

	t.Run("explicit user limit at the 32Mi floor stays accepted", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
			AppDirSizeLimit: qty("256Mi"),
			StageResources:  &v1alpha1.ResourceRequirements{Limits: map[string]intstr.IntOrString{"memory": intstr.FromString("288Mi")}},
		}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatalf("explicit appDir+32Mi limit must stay accepted: %v", err)
		}
		if got := memLimit(res); got != "288Mi" {
			t.Fatalf("stage memory limit = %q, want the explicit 288Mi", got)
		}
	})

	t.Run("explicit user request above the auto limit without a limit is preserved", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
			AppDirSizeLimit: qty("256Mi"),
			StageResources:  &v1alpha1.ResourceRequirements{Requests: map[string]intstr.IntOrString{"memory": intstr.FromString("1Gi")}},
		}
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := res.stage.Limits[corev1.ResourceMemory]; ok {
			t.Fatalf("user request 1Gi above auto limit must stay without a limit, got %+v", res.stage.Limits)
		}
		if got := res.stage.Requests[corev1.ResourceMemory]; got.String() != "1Gi" {
			t.Fatalf("stage memory request = %q, want 1Gi", got.String())
		}
	})
}

func TestBuildDeploymentSchedulingFields(t *testing.T) {
	scheme := deploymentTestScheme(t)
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "primary"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"},
	}
	build := func(t *testing.T, worker *v1alpha1.Worker) *appsv1.Deployment {
		t.Helper()
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		return dep
	}

	t.Run("podLabels merge onto the template only, never selectors", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
			PodLabels: map[string]string{
				"example.com/team":    "payments",
				"kworkerd.io/spoofed": "true",
				"app.kubernetes.io/x": "true",
			},
		}
		// resolveResources rejects reserved prefixes, so build the resources
		// from a clean worker to exercise the defensive strip in
		// BuildDeployment itself (defense-in-depth behind the validation).
		res, err := resolveResources(baseWorkerForDeployment(), "")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		tpl := dep.Spec.Template.Labels
		if tpl["example.com/team"] != "payments" {
			t.Fatalf("template labels = %v", tpl)
		}
		if _, ok := tpl["kworkerd.io/spoofed"]; ok {
			t.Fatalf("reserved kworkerd.io/ label was not stripped: %v", tpl)
		}
		if _, ok := tpl["app.kubernetes.io/x"]; ok {
			t.Fatalf("reserved app.kubernetes.io/ label was not stripped: %v", tpl)
		}
		operator := podLabels(worker)
		for k, v := range operator {
			if tpl[k] != v {
				t.Fatalf("template lost operator label %s=%s: %v", k, v, tpl)
			}
			if dep.Spec.Selector.MatchLabels[k] != v {
				t.Fatalf("Deployment selector changed: %v", dep.Spec.Selector.MatchLabels)
			}
		}
		if len(dep.Spec.Selector.MatchLabels) != len(operator) {
			t.Fatalf("Deployment selector gained user labels: %v", dep.Spec.Selector.MatchLabels)
		}
	})

	t.Run("affinity and priorityClassName land on the Deployment PodSpec only", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Affinity: &corev1.Affinity{
				NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{{
							MatchExpressions: []corev1.NodeSelectorRequirement{{
								Key: "kubernetes.io/os", Operator: corev1.NodeSelectorOpIn, Values: []string{"linux"},
							}},
						}},
					},
				},
			},
			PriorityClassName: ptr.To("high-priority"),
		}
		dep := build(t, worker)
		ps := dep.Spec.Template.Spec
		if ps.Affinity == nil || ps.Affinity.NodeAffinity == nil ||
			ps.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil ||
			len(ps.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms) != 1 {
			t.Fatalf("Affinity = %+v", ps.Affinity)
		}
		if ps.PriorityClassName != "high-priority" {
			t.Fatalf("PriorityClassName = %q", ps.PriorityClassName)
		}
	})

	t.Run("user topologySpreadConstraints replace the default and default a nil selector", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
			TopologySpreadConstraints: []corev1.TopologySpreadConstraint{
				{
					MaxSkew:           2,
					TopologyKey:       "topology.kubernetes.io/zone",
					WhenUnsatisfiable: corev1.DoNotSchedule,
				},
				{
					MaxSkew:           1,
					TopologyKey:       "kubernetes.io/hostname",
					WhenUnsatisfiable: corev1.ScheduleAnyway,
					LabelSelector:     &metav1.LabelSelector{MatchLabels: map[string]string{"example.com/team": "payments"}},
				},
			},
		}
		dep := build(t, worker)
		tsc := dep.Spec.Template.Spec.TopologySpreadConstraints
		if len(tsc) != 2 {
			t.Fatalf("TopologySpreadConstraints = %+v, want the 2 user constraints", tsc)
		}
		if tsc[0].MaxSkew != 2 || tsc[0].TopologyKey != "topology.kubernetes.io/zone" || tsc[0].WhenUnsatisfiable != corev1.DoNotSchedule {
			t.Fatalf("constraint 0 = %+v", tsc[0])
		}
		// Nil selector defaults to the operator pod labels.
		want := podLabels(worker)
		if tsc[0].LabelSelector == nil || len(tsc[0].LabelSelector.MatchLabels) != len(want) {
			t.Fatalf("constraint 0 LabelSelector = %+v, want operator labels %v", tsc[0].LabelSelector, want)
		}
		for k, v := range want {
			if tsc[0].LabelSelector.MatchLabels[k] != v {
				t.Fatalf("constraint 0 LabelSelector = %v, want %v", tsc[0].LabelSelector.MatchLabels, want)
			}
		}
		if tsc[1].LabelSelector == nil || tsc[1].LabelSelector.MatchLabels["example.com/team"] != "payments" {
			t.Fatalf("constraint 1 must keep its explicit selector: %+v", tsc[1].LabelSelector)
		}
	})

	t.Run("default hostname+zone spread still applies without user constraints", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		dep := build(t, worker)
		tsc := dep.Spec.Template.Spec.TopologySpreadConstraints
		if len(tsc) != 2 || tsc[0].TopologyKey != "kubernetes.io/hostname" || tsc[1].TopologyKey != "topology.kubernetes.io/zone" {
			t.Fatalf("default TopologySpreadConstraints = %+v", tsc)
		}
	})
}

func TestBuildDeploymentRolloutMaxSurge(t *testing.T) {
	scheme := deploymentTestScheme(t)
	store := &v1alpha1.ClusterStore{
		ObjectMeta: metav1.ObjectMeta{Name: "primary"},
		Spec:       v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"},
	}
	build := func(t *testing.T, worker *v1alpha1.Worker) *appsv1.Deployment {
		t.Helper()
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		return dep
	}

	t.Run("default maxSurge 1 with maxUnavailable locked to 0", func(t *testing.T) {
		dep := build(t, baseWorkerForDeployment())
		ru := dep.Spec.Strategy.RollingUpdate
		if ru == nil || ru.MaxSurge == nil || ru.MaxSurge.IntVal != 1 {
			t.Fatalf("MaxSurge = %+v, want 1", ru)
		}
		if ru.MaxUnavailable == nil || ru.MaxUnavailable.IntVal != 0 {
			t.Fatalf("MaxUnavailable = %+v, want locked 0", ru.MaxUnavailable)
		}
	})

	t.Run("user maxSurge overrides while maxUnavailable stays 0", func(t *testing.T) {
		worker := baseWorkerForDeployment()
		worker.Spec.Runtime = &v1alpha1.WorkerRuntime{
			Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: ptr.To(intstr.FromString("25%"))},
		}
		dep := build(t, worker)
		ru := dep.Spec.Strategy.RollingUpdate
		if ru.MaxSurge == nil || ru.MaxSurge.String() != "25%" {
			t.Fatalf("MaxSurge = %+v, want 25%%", ru.MaxSurge)
		}
		if ru.MaxUnavailable == nil || ru.MaxUnavailable.IntVal != 0 {
			t.Fatalf("MaxUnavailable = %+v, want locked 0", ru.MaxUnavailable)
		}
	})
}

func TestBuildDeploymentS3AddressingEnv(t *testing.T) {
	scheme := deploymentTestScheme(t)
	build := func(t *testing.T, store *v1alpha1.ClusterStore) *appsv1.Deployment {
		t.Helper()
		worker := baseWorkerForDeployment()
		res, err := resolveResources(worker, "")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := BuildDeployment(worker, store, "s3://my-bucket/prod/payments/", projectedSources{valid: true}, testRuntime, res, "", scheme)
		if err != nil {
			t.Fatal(err)
		}
		return dep
	}
	envValue := func(dep *appsv1.Deployment, name string) (string, bool) {
		for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
			if e.Name == name {
				return e.Value, true
			}
		}
		return "", false
	}
	style := func(s string) *v1alpha1.ClusterStoreS3Config {
		return &v1alpha1.ClusterStoreS3Config{AddressingStyle: ptr.To(s)}
	}

	t.Run("Auto omits the env var for v0.2.0 parity", func(t *testing.T) {
		for _, store := range []*v1alpha1.ClusterStore{
			{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"}},
			{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", S3: style("Auto")}},
			{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", Endpoint: ptr.To("https://s3.example.test")}},
		} {
			dep := build(t, store)
			if v, ok := envValue(dep, "AWS_VIRTUAL_HOSTED_STYLE_REQUEST"); ok {
				t.Fatalf("Auto must omit AWS_VIRTUAL_HOSTED_STYLE_REQUEST, got %q (store %+v)", v, store.Spec)
			}
		}
	})

	t.Run("Path sets false and VirtualHosted sets true", func(t *testing.T) {
		dep := build(t, &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", S3: style("Path")}})
		if v, ok := envValue(dep, "AWS_VIRTUAL_HOSTED_STYLE_REQUEST"); !ok || v != "false" {
			t.Fatalf("Path: AWS_VIRTUAL_HOSTED_STYLE_REQUEST = %q (present %v), want false", v, ok)
		}
		dep = build(t, &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", Endpoint: ptr.To("https://s3.example.test"), S3: style("VirtualHosted")}})
		if v, ok := envValue(dep, "AWS_VIRTUAL_HOSTED_STYLE_REQUEST"); !ok || v != "true" {
			t.Fatalf("VirtualHosted: AWS_VIRTUAL_HOSTED_STYLE_REQUEST = %q (present %v), want true", v, ok)
		}
	})

	t.Run("gs stores never get the env var", func(t *testing.T) {
		dep := build(t, &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "gs://my-bucket", S3: style("Path")}})
		if v, ok := envValue(dep, "AWS_VIRTUAL_HOSTED_STYLE_REQUEST"); ok {
			t.Fatalf("gs store must not get AWS_VIRTUAL_HOSTED_STYLE_REQUEST, got %q", v)
		}
	})
}

func TestResolveResourcesSchedulingValidation(t *testing.T) {
	qty := func(s string) *intstr.IntOrString { return ptr.To(intstr.FromString(s)) }
	cases := []struct {
		name    string
		rt      *v1alpha1.WorkerRuntime
		wantErr string
	}{
		{name: "podLabels valid", rt: &v1alpha1.WorkerRuntime{PodLabels: map[string]string{"example.com/team": "payments"}}},
		{name: "podLabels reserved kworkerd.io prefix", rt: &v1alpha1.WorkerRuntime{PodLabels: map[string]string{"kworkerd.io/x": "1"}}, wantErr: "reserved"},
		{name: "podLabels reserved app.kubernetes.io prefix", rt: &v1alpha1.WorkerRuntime{PodLabels: map[string]string{"app.kubernetes.io/x": "1"}}, wantErr: "reserved"},
		{name: "podLabels invalid key", rt: &v1alpha1.WorkerRuntime{PodLabels: map[string]string{"bad key": "1"}}, wantErr: "not a qualified name"},
		{name: "podLabels invalid value", rt: &v1alpha1.WorkerRuntime{PodLabels: map[string]string{"example.com/x": "bad value!"}}, wantErr: "not a valid label value"},
		{name: "service annotations valid", rt: &v1alpha1.WorkerRuntime{Service: &v1alpha1.WorkerServiceConfig{Annotations: map[string]string{"example.com/lb": "true"}}}},
		{name: "service annotations reserved prefix", rt: &v1alpha1.WorkerRuntime{Service: &v1alpha1.WorkerServiceConfig{Annotations: map[string]string{"kworkerd.io/x": "1"}}}, wantErr: "reserved"},
		{name: "service annotations invalid key", rt: &v1alpha1.WorkerRuntime{Service: &v1alpha1.WorkerServiceConfig{Annotations: map[string]string{"bad key": "1"}}}, wantErr: "not a qualified name"},
		{name: "pdb both set", rt: &v1alpha1.WorkerRuntime{PDB: &v1alpha1.WorkerPDBConfig{MinAvailable: qty("1"), MaxUnavailable: qty("1")}}, wantErr: "mutually exclusive"},
		{name: "pdb minAvailable negative", rt: &v1alpha1.WorkerRuntime{PDB: &v1alpha1.WorkerPDBConfig{MinAvailable: ptr.To(intstr.FromInt32(-1))}}, wantErr: "must not be negative"},
		{name: "pdb minAvailable bad percent", rt: &v1alpha1.WorkerRuntime{PDB: &v1alpha1.WorkerPDBConfig{MinAvailable: qty("101%")}}, wantErr: "percentage"},
		{name: "pdb minAvailable zero percent accepted", rt: &v1alpha1.WorkerRuntime{PDB: &v1alpha1.WorkerPDBConfig{MinAvailable: qty("0%")}}},
		{name: "pdb maxUnavailable 100 percent accepted", rt: &v1alpha1.WorkerRuntime{PDB: &v1alpha1.WorkerPDBConfig{MaxUnavailable: qty("100%")}}},
		{name: "pdb maxUnavailable malformed", rt: &v1alpha1.WorkerRuntime{PDB: &v1alpha1.WorkerPDBConfig{MaxUnavailable: qty("abc")}}, wantErr: "percentage"},
		{name: "rollout maxSurge valid int", rt: &v1alpha1.WorkerRuntime{Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: ptr.To(intstr.FromInt32(3))}}},
		{name: "rollout maxSurge valid percent", rt: &v1alpha1.WorkerRuntime{Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: qty("100%")}}},
		{name: "rollout maxSurge zero int", rt: &v1alpha1.WorkerRuntime{Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: ptr.To(intstr.FromInt32(0))}}, wantErr: "at least 1"},
		{name: "rollout maxSurge negative", rt: &v1alpha1.WorkerRuntime{Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: ptr.To(intstr.FromInt32(-2))}}, wantErr: "at least 1"},
		{name: "rollout maxSurge zero percent", rt: &v1alpha1.WorkerRuntime{Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: qty("0%")}}, wantErr: "percentage"},
		{name: "rollout maxSurge over 100 percent", rt: &v1alpha1.WorkerRuntime{Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: qty("101%")}}, wantErr: "percentage"},
		{name: "rollout maxSurge malformed", rt: &v1alpha1.WorkerRuntime{Rollout: &v1alpha1.WorkerRolloutConfig{MaxSurge: qty("lots")}}, wantErr: "percentage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			worker := baseWorkerForDeployment()
			worker.Spec.Runtime = tc.rt
			_, err := resolveResources(worker, "")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("resolveResources err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
