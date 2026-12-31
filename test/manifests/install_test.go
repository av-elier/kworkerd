package manifests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

const (
	testMgrImg       = "ghcr.io/av-elier/kworkerd-manager@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testStgImg       = "ghcr.io/av-elier/kworkerd-stager@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	testWkdImg       = "docker.io/cloudflare/workerd@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	testWkdCanaryImg = "docker.io/cloudflare/workerd@sha256:4444444444444444444444444444444444444444444444444444444444444444"
)

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// findBash avoids WindowsApps\bash.exe (WSL shim) when running under Go on Windows.
func findBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		for _, candidate := range []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files\Git\usr\bin\bash.exe`,
		} {
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
	}
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash not found: %v", err)
	}
	return p
}

func runRenderInstall(t *testing.T, extraEnv []string, args ...string) ([]byte, error) {
	t.Helper()
	bash := findBash(t)
	script := filepath.ToSlash(filepath.Join(repoRoot(), "hack", "render-install.sh"))
	// #nosec G204 -- test invokes repository hack/render-install.sh via resolved bash.
	cmd := exec.Command(bash, append([]string{script}, args...)...)
	env := make([]string, 0, len(os.Environ())+len(extraEnv))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "REQUIRE_PINNED_KUSTOMIZE=") || strings.HasPrefix(kv, "ALLOW_AMBIENT_KUSTOMIZE=") || strings.HasPrefix(kv, "KUSTOMIZE_CMD=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, extraEnv...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

func TestRenderInstallOrderPinsAndEgress(t *testing.T) {
	outDir := t.TempDir()
	taggedMgrImg := "ghcr.io/av-elier/kworkerd-manager:v0.1.0@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image="+taggedMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--api-cidr", "10.96.0.1/32",
		"--credentials-secret-namespace", "tenant-creds",
		"--output-dir", outDir,
	)
	if err != nil {
		t.Fatalf("render-install.sh failed: %v\n%s", err, out)
	}
	// #nosec G304 -- test reads generated install.yaml inside t.TempDir().
	raw, err := os.ReadFile(filepath.Join(outDir, "install.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(":dev")) {
		t.Fatalf("install.yaml leaked a mutable :dev reference")
	}
	docs, err := envtest.Documents(raw)
	if err != nil {
		t.Fatalf("parsing install.yaml: %v", err)
	}
	if len(docs) < 8 {
		t.Fatalf("expected at least 8 documents in install.yaml, got %d", len(docs))
	}
	if docs[0].GetKind() != "CustomResourceDefinition" || docs[1].GetKind() != "CustomResourceDefinition" {
		t.Fatalf("CRDs must come first in install.yaml, got %q and %q", docs[0].GetKind(), docs[1].GetKind())
	}
	var sawDep, sawNP, sawPDB bool
	for _, doc := range docs {
		switch doc.GetKind() {
		case "Deployment":
			sawDep = true
			c, _ := container(t, doc)
			if got := c["image"].(string); got != taggedMgrImg {
				t.Errorf("Deployment image = %q, want %q", got, taggedMgrImg)
			}
			if got := environment(t, c, "WORKERD_IMAGE"); got != testWkdImg {
				t.Errorf("WORKERD_IMAGE = %q, want %q", got, testWkdImg)
			}
			if got := environment(t, c, "STAGER_IMAGE"); got != testStgImg {
				t.Errorf("STAGER_IMAGE = %q, want %q", got, testStgImg)
			}
			args, _, _ := unstructured.NestedStringSlice(c, "args")
			if !slicesContains(args, "--credentials-secret-namespace=tenant-creds") {
				t.Errorf("Deployment args missing --credentials-secret-namespace=tenant-creds: %v", args)
			}
			if got, _, _ := unstructured.NestedFieldNoCopy(doc.Object, "spec", "replicas"); fmt.Sprint(got) != "2" {
				t.Errorf("Deployment replicas = %v, want 2", got)
			}
		case "PodDisruptionBudget":
			sawPDB = true
			if got, _, _ := unstructured.NestedFieldNoCopy(doc.Object, "spec", "minAvailable"); fmt.Sprint(got) != "1" {
				t.Errorf("PodDisruptionBudget minAvailable = %v, want 1", got)
			}
		case "NetworkPolicy":
			sawNP = true
			egress, _, _ := unstructured.NestedSlice(doc.Object, "spec", "egress")
			if len(egress) != 3 {
				t.Fatalf("NetworkPolicy egress has %d rules, want 3 (API, DNS, public 443)", len(egress))
			}
			apiRule, err := json.Marshal(egress[0])
			if err != nil {
				t.Fatal(err)
			}
			dnsRule, err := json.Marshal(egress[1])
			if err != nil {
				t.Fatal(err)
			}
			pubRule, err := json.Marshal(egress[2])
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(apiRule), "10.96.0.1/32") {
				t.Errorf("API egress rule missing 10.96.0.1/32: %s", apiRule)
			}
			if !strings.Contains(string(dnsRule), "kube-dns") {
				t.Errorf("DNS egress rule missing kube-dns: %s", dnsRule)
			}
			if !strings.Contains(string(pubRule), "0.0.0.0/0") {
				t.Errorf("public bucket egress rule missing 0.0.0.0/0: %s", pubRule)
			}
			whole, err := json.Marshal(doc.Object)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(whole), "192.0.2.0/24") {
				t.Errorf("NetworkPolicy still holds the RFC 5737 placeholder 192.0.2.0/24: %s", whole)
			}
		case "Role":
			if doc.GetNamespace() != controllerNamespace {
				t.Errorf("unexpected Role in namespace %q", doc.GetNamespace())
			}
		}
	}
	if !sawDep || !sawNP || !sawPDB {
		t.Fatalf("missing expected manifests: sawDep=%v sawNP=%v sawPDB=%v", sawDep, sawNP, sawPDB)
	}
}

// TestRenderInstallDefaultOmitsNetworkPolicy checks the release invariant:
// without --api-cidr the render emits strictly crds.yaml and install.yaml,
// the manager NetworkPolicy is omitted so the manifest installs cleanly,
// and the HA posture (two replicas, PodDisruptionBudget) is present.
func TestRenderInstallDefaultOmitsNetworkPolicy(t *testing.T) {
	outDir := t.TempDir()
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image", testMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--output-dir", outDir,
	)
	docs := renderInstall(t, outDir, out, err)

	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"crds.yaml", "install.yaml"}) {
		t.Errorf("output dir holds %v, want exactly [crds.yaml install.yaml]", names)
	}

	var sawDep, sawPDB bool
	for _, doc := range docs {
		switch doc.GetKind() {
		case "NetworkPolicy":
			t.Errorf("default install.yaml holds NetworkPolicy %s; want it omitted", doc.GetName())
		case "Deployment":
			sawDep = true
			if got, _, _ := unstructured.NestedFieldNoCopy(doc.Object, "spec", "replicas"); fmt.Sprint(got) != "2" {
				t.Errorf("Deployment replicas = %v, want 2", got)
			}
		case "PodDisruptionBudget":
			sawPDB = true
			if got, _, _ := unstructured.NestedFieldNoCopy(doc.Object, "spec", "minAvailable"); fmt.Sprint(got) != "1" {
				t.Errorf("PodDisruptionBudget minAvailable = %v, want 1", got)
			}
		}
	}
	if !sawDep || !sawPDB {
		t.Fatalf("missing expected manifests: sawDep=%v sawPDB=%v", sawDep, sawPDB)
	}
	// #nosec G304 -- test reads generated install.yaml inside t.TempDir().
	raw, err := os.ReadFile(filepath.Join(outDir, "install.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("NetworkPolicy is OMITTED")) {
		t.Error("install.yaml header does not explain the NetworkPolicy omission")
	}
}

// TestRenderInstallIPv6APICIDR checks that an IPv6 --api-cidr succeeds: the
// API rule holds the IPv6 ipBlock and an IPv6 public-bucket rule (TCP 443
// to ::/0 with the private excepts) is appended.
func TestRenderInstallIPv6APICIDR(t *testing.T) {
	outDir := t.TempDir()
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image", testMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--api-cidr", "fd00:10:96::1/128",
		"--output-dir", outDir,
	)
	docs := renderInstall(t, outDir, out, err)
	np := networkPolicyOf(t, docs)
	egress, _, _ := unstructured.NestedSlice(np.Object, "spec", "egress")
	if len(egress) != 4 {
		t.Fatalf("NetworkPolicy egress has %d rules, want 4 (API, DNS, IPv4 public, IPv6 public)", len(egress))
	}
	cidrs, ports := egressRule(t, egress[0])
	if !slices.Contains(cidrs, "fd00:10:96::1/128") {
		t.Errorf("API egress rule missing fd00:10:96::1/128: %v", cidrs)
	}
	if !slices.Contains(ports, "TCP 443") || !slices.Contains(ports, "TCP 6443") {
		t.Errorf("API egress rule ports are %v, want TCP 443 and TCP 6443", ports)
	}
	assertIPv6PublicRule(t, egress)
}

// TestRenderInstallDualStackAPICIDR checks that a comma-separated IPv4 and
// IPv6 --api-cidr lands both ipBlocks in the API rule and still appends the
// IPv6 public-bucket rule exactly once.
func TestRenderInstallDualStackAPICIDR(t *testing.T) {
	outDir := t.TempDir()
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image", testMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--api-cidr", "10.96.0.1/32,fd00:10:96::1/128",
		"--output-dir", outDir,
	)
	docs := renderInstall(t, outDir, out, err)
	np := networkPolicyOf(t, docs)
	egress, _, _ := unstructured.NestedSlice(np.Object, "spec", "egress")
	if len(egress) != 4 {
		t.Fatalf("NetworkPolicy egress has %d rules, want 4 (API, DNS, IPv4 public, IPv6 public)", len(egress))
	}
	cidrs, _ := egressRule(t, egress[0])
	for _, want := range []string{"10.96.0.1/32", "fd00:10:96::1/128"} {
		if !slices.Contains(cidrs, want) {
			t.Errorf("API egress rule missing %s: %v", want, cidrs)
		}
	}
	if slices.Contains(cidrs, "192.0.2.0/24") {
		t.Errorf("API egress rule still holds the placeholder: %v", cidrs)
	}
	assertIPv6PublicRule(t, egress)
}

// assertIPv6PublicRule checks that exactly one egress rule admits public
// IPv6 buckets on TCP 443: ::/0 with the loopback, private, link-local,
// and translation blocks excepted.
func assertIPv6PublicRule(t *testing.T, egress []any) {
	t.Helper()
	const want = "::/0 except ::/128,::1/128,fc00::/7,fe80::/10,ff00::/8,::ffff:0:0/96,64:ff9b::/96,64:ff9b:1::/48"
	count := 0
	for _, raw := range egress {
		cidrs, ports := egressRule(t, raw)
		if slices.Contains(cidrs, want) {
			count++
			if !slices.Contains(ports, "TCP 443") {
				t.Errorf("IPv6 public rule ports are %v, want TCP 443", ports)
			}
		}
	}
	if count != 1 {
		t.Errorf("found %d IPv6 public-bucket rules, want exactly 1", count)
	}
}

// TestRenderInstallOptionalFlags checks the optional manager flags: each
// validated value is appended to the manager args, --replicas 1 patches the
// Deployment and deletes the PodDisruptionBudget.
func TestRenderInstallOptionalFlags(t *testing.T) {
	outDir := t.TempDir()
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image", testMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--purge-deadline", "10m",
		"--registry-ca-configmap", "ops/reg-ca",
		"--registry-ca-key", "bundle.crt",
		"--allowed-bearer-realms", "https://auth.example.com/token",
		"--replicas", "1",
		"--output-dir", outDir,
	)
	docs := renderInstall(t, outDir, out, err)
	var sawDep bool
	for _, doc := range docs {
		switch doc.GetKind() {
		case "PodDisruptionBudget":
			t.Errorf("--replicas 1 must omit the PodDisruptionBudget, got %s", doc.GetName())
		case "Deployment":
			sawDep = true
			if got, _, _ := unstructured.NestedFieldNoCopy(doc.Object, "spec", "replicas"); fmt.Sprint(got) != "1" {
				t.Errorf("Deployment replicas = %v, want 1", got)
			}
			c, _ := container(t, doc)
			args, _, _ := unstructured.NestedStringSlice(c, "args")
			for _, want := range []string{
				"--purge-deadline=10m",
				"--registry-ca-configmap=ops/reg-ca",
				"--registry-ca-key=bundle.crt",
				"--allowed-bearer-realms=https://auth.example.com/token",
			} {
				if !slicesContains(args, want) {
					t.Errorf("Deployment args missing %q: %v", want, args)
				}
			}
		}
	}
	if !sawDep {
		t.Fatal("install.yaml holds no Deployment")
	}
}

// TestRenderInstallWorkerdImageChannels checks the happy path of
// --workerd-image-channels: the validated CSV lands as one manager arg.
func TestRenderInstallWorkerdImageChannels(t *testing.T) {
	outDir := t.TempDir()
	channels := "canary=" + testWkdCanaryImg + ",stable=" + testWkdImg
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image", testMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--workerd-image-channels", channels,
		"--output-dir", outDir,
	)
	docs := renderInstall(t, outDir, out, err)
	var sawDep bool
	for _, doc := range docs {
		if doc.GetKind() != "Deployment" {
			continue
		}
		sawDep = true
		c, _ := container(t, doc)
		args, _, _ := unstructured.NestedStringSlice(c, "args")
		if !slicesContains(args, "--workerd-image-channels="+channels) {
			t.Errorf("Deployment args missing --workerd-image-channels=%s: %v", channels, args)
		}
	}
	if !sawDep {
		t.Fatal("install.yaml holds no Deployment")
	}
}

func TestRenderInstallValidationFailures(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		args []string
	}{
		{
			name: "mutable manager tag",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "ghcr.io/av-elier/kworkerd-manager:latest", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "mutable stager tag",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", "ghcr.io/av-elier/kworkerd-stager:v0.1.0", "--workerd-image", testWkdImg},
		},
		{
			name: "zero api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "0.0.0.0/0"},
		},
		{
			name: "ipv6 zero api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "::/0"},
		},
		{
			name: "non canonical api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "10.96.0.5/24"},
		},
		{
			name: "empty api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", ""},
		},
		{
			name: "duplicate api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "10.96.0.1/32,10.96.0.1/32"},
		},
		{
			name: "too many api cidrs",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "10.0.0.1/32,10.0.0.2/32,10.0.0.3/32,10.0.0.4/32,10.0.0.5/32"},
		},
		{
			name: "trailing comma api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "10.96.0.1/32,"},
		},
		{
			name: "whitespace api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "10.96.0.1/32, fd00:10:96::1/128"},
		},
		{
			name: "purge deadline below bound",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--purge-deadline", "10s"},
		},
		{
			name: "purge deadline garbage",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--purge-deadline", "soon"},
		},
		{
			name: "registry ca key without configmap",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--registry-ca-key", "bundle.crt"},
		},
		{
			name: "replicas int64 overflow",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--replicas", "9223372036854775808"},
		},
		{
			name: "replicas out of range",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--replicas", "11"},
		},
		{
			name: "purge deadline float rounding below 15s",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--purge-deadline", "14.9999999999999999999s"},
		},
		{
			name: "registry ca key double dot prefix",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--registry-ca-configmap", "ops/reg-ca", "--registry-ca-key", "..hidden"},
		},
		{
			name: "allowed bearer realm http query fragment",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--allowed-bearer-realms", "http://evil.example/tok?q=1#f"},
		},
		{
			name: "allowed bearer realm percent-encoded path",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--allowed-bearer-realms", "https://evil.example/a%2Fb"},
		},
		{
			name: "ipv6 unspecified api cidr",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "::/128"},
		},
		{
			name: "purge deadline many-digit rounding below 15s",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--purge-deadline", "14.999999999999999999999999999999s"},
		},
		{
			name: "workerd image channels duplicate channel",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "canary=" + testWkdCanaryImg + ",canary=" + testWkdImg},
		},
		{
			name: "workerd image channels conflicting stable",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "stable=" + testWkdCanaryImg},
		},
		{
			name: "workerd image channels invalid name",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "Canary=" + testWkdCanaryImg},
		},
		{
			name: "workerd image channels missing equals",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "canary"},
		},
		{
			name: "workerd image channels empty entry",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "canary=" + testWkdCanaryImg + ","},
		},
		{
			name: "workerd image channels empty ref",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "canary="},
		},
		{
			name: "workerd image channels mutable ref",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "canary=docker.io/cloudflare/workerd:latest"},
		},
		{
			name: "workerd image channels too many",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--workerd-image-channels", "c0=" + testWkdImg + ",c1=" + testWkdImg + ",c2=" + testWkdImg + ",c3=" + testWkdImg + ",c4=" + testWkdImg + ",c5=" + testWkdImg + ",c6=" + testWkdImg + ",c7=" + testWkdImg + ",c8=" + testWkdImg + ",c9=" + testWkdImg + ",c10=" + testWkdImg + ",c11=" + testWkdImg + ",c12=" + testWkdImg + ",c13=" + testWkdImg + ",c14=" + testWkdImg + ",c15=" + testWkdImg + ",c16=" + testWkdImg},
		},
		{
			name: "placeholder api cidr rejected",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--api-cidr", "192.0.2.0/24"},
		},
		{
			name: "replicas not an integer",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--replicas", "two"},
		},
		{
			name: "credentials ns equals controller ns",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--credentials-secret-namespace", "kworkerd-controller"},
		},
		{
			name: "credentials ns invalid dns label",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--credentials-secret-namespace", "BAD_NS"},
		},
		{
			name: "double slash image",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "ghcr.io//bad@sha256:1111111111111111111111111111111111111111111111111111111111111111", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "port out of range",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "ghcr.io:99999/org/mgr@sha256:1111111111111111111111111111111111111111111111111111111111111111", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "port inside path",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", "a/b:123/c@sha256:1111111111111111111111111111111111111111111111111111111111111111", "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
		{
			name: "duplicate flag",
			env:  []string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--credentials-secret-namespace", "a", "--credentials-secret-namespace", "b"},
		},
		{
			name: "require pinned blocks ambient fallback",
			env:  []string{"REQUIRE_PINNED_KUSTOMIZE=1", "ALLOW_AMBIENT_KUSTOMIZE=1", "KUSTOMIZE_CMD=echo"},
			args: []string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outDir := t.TempDir()
			args := append(tc.args, "--output-dir", outDir)
			env := tc.env
			if tc.name == "require pinned blocks ambient fallback" {
				// Fake wrong-version kustomize shim (v5.8.30 must not match v5.8.3).
				shimDir := t.TempDir()
				shim := filepath.Join(shimDir, "kustomize")
				// #nosec G306 -- executable test shim inside t.TempDir().
				if err := os.WriteFile(shim, []byte("#!/usr/bin/env sh\nif [ \"$1\" = version ]; then echo '{Version:kustomize/v5.8.30 GitCommit:abc}'; exit 0; fi\necho unexpected\nexit 0\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				env = append(append([]string{}, env...), "PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			}
			out, err := runRenderInstall(t, env, args...)
			if err == nil {
				t.Fatalf("expected failure for %s, got exit 0:\n%s", tc.name, out)
			}
		})
	}
}

func slicesContains(in []string, want string) bool {
	for _, s := range in {
		if s == want {
			return true
		}
	}
	return false
}

// egressRule summarizes one NetworkPolicy egress rule as its ipBlock cidrs
// (each with its except list) and its sorted "PROTOCOL port" pairs, so
// tests can compare rules without depending on mapping key order.
func egressRule(t *testing.T, raw any) (cidrs []string, ports []string) {
	t.Helper()
	rule, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("egress rule is %T, want a mapping", raw)
	}
	to, _, _ := unstructured.NestedSlice(rule, "to")
	for _, peer := range to {
		block, ok := peer.(map[string]any)
		if !ok {
			continue
		}
		if cidr, _, _ := unstructured.NestedString(block, "ipBlock", "cidr"); cidr != "" {
			entry := cidr
			if except, _, _ := unstructured.NestedStringSlice(block, "ipBlock", "except"); len(except) > 0 {
				entry += " except " + strings.Join(except, ",")
			}
			cidrs = append(cidrs, entry)
		}
	}
	rawPorts, _, _ := unstructured.NestedSlice(rule, "ports")
	for _, p := range rawPorts {
		port, ok := p.(map[string]any)
		if !ok {
			continue
		}
		number, _, _ := unstructured.NestedFieldNoCopy(port, "port")
		protocol, _, _ := unstructured.NestedString(port, "protocol")
		ports = append(ports, fmt.Sprintf("%s %v", protocol, number))
	}
	slices.Sort(ports)
	return cidrs, ports
}

// renderInstall reads install.yaml of a successful render.
func renderInstall(t *testing.T, outDir string, out []byte, err error) []*unstructured.Unstructured {
	t.Helper()
	if err != nil {
		t.Fatalf("render-install.sh failed: %v\n%s", err, out)
	}
	// #nosec G304 -- test reads generated install.yaml inside t.TempDir().
	raw, err := os.ReadFile(filepath.Join(outDir, "install.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(":dev")) {
		t.Fatalf("install.yaml leaked a mutable :dev reference")
	}
	docs, err := envtest.Documents(raw)
	if err != nil {
		t.Fatalf("parsing install.yaml: %v", err)
	}
	return docs
}

// networkPolicyOf returns the manager NetworkPolicy of the rendered docs.
func networkPolicyOf(t *testing.T, docs []*unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	for _, doc := range docs {
		if doc.GetKind() == "NetworkPolicy" {
			return doc
		}
	}
	t.Fatal("install.yaml holds no NetworkPolicy")
	return nil
}

func TestRenderInstallRouteFlags(t *testing.T) {
	outDir := t.TempDir()
	domain189 := strings.Repeat("a", 62) + "." + strings.Repeat("b", 62) + "." + strings.Repeat("c", 51) + ".example.com"
	out, err := runRenderInstall(
		t,
		[]string{"ALLOW_AMBIENT_KUSTOMIZE=1"},
		"--manager-image", testMgrImg,
		"--stager-image", testStgImg,
		"--workerd-image", testWkdImg,
		"--default-gateway", "gateway-system/shared",
		"--default-gateway-section-name", "https",
		"--default-route-domain", domain189,
		"--default-route-scheme", "http",
		"--allowed-route-domains", "example.com,workers.example.com",
		"--allowed-route-gateways", "gateway-system/shared",
		"--output-dir", outDir,
	)
	docs := renderInstall(t, outDir, out, err)
	var dep *unstructured.Unstructured
	for _, d := range docs {
		if d.GetKind() == "Deployment" {
			dep = d
		}
	}
	if dep == nil {
		t.Fatal("missing Deployment in install.yaml")
	}
	c, _ := container(t, dep)
	args, _, _ := unstructured.NestedStringSlice(c, "args")
	for _, want := range []string{
		"--default-gateway=gateway-system/shared",
		"--default-gateway-section-name=https",
		"--default-route-domain=" + domain189,
		"--default-route-scheme=http",
		"--allowed-route-domains=example.com,workers.example.com",
		"--allowed-route-gateways=gateway-system/shared",
	} {
		if !slicesContains(args, want) {
			t.Errorf("install.yaml missing arg %q in %v", want, args)
		}
	}
	// Invalid route flags must fail.
	domain190 := strings.Repeat("a", 62) + "." + strings.Repeat("b", 62) + "." + strings.Repeat("c", 52) + ".example.com"
	for _, bad := range [][]string{
		{"--default-route-domain", domain190},
		{"--default-route-domain", "*.workers.example.com"},
		{"--default-route-scheme", "ws"},
		{"--default-gateway-section-name", "https"},
		{"--allowed-route-gateways", "no-slash"},
	} {
		args := append([]string{"--manager-image", testMgrImg, "--stager-image", testStgImg, "--workerd-image", testWkdImg, "--output-dir", t.TempDir()}, bad...)
		if _, err := runRenderInstall(t, []string{"ALLOW_AMBIENT_KUSTOMIZE=1"}, args...); err == nil {
			t.Errorf("render-install.sh accepted invalid route args %v", bad)
		}
	}
}
