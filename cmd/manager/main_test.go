package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/manager"
)

var (
	workerdRef       = "example.com/ns/workerd@sha256:" + strings.Repeat("a", 64)
	workerdCanaryRef = "example.com/ns/workerd-canary@sha256:" + strings.Repeat("c", 64)
	stagerRef        = "example.com/ns/stager@sha256:" + strings.Repeat("b", 64)
)

// minimalValidArgs returns the flags that pass options validation.
func minimalValidArgs() []string {
	return []string{
		"--workerd-image=" + workerdRef,
		"--stager-image=" + stagerRef,
		"--system-namespace=kworkerd-system",
		"--credentials-secret-namespace=tenants",
	}
}

// fakeRunner is a runnableManager that records its calls and answers with
// canned errors.
type fakeRunner struct {
	mu           sync.Mutex
	registered   bool
	ran          bool
	registerErr  error
	runErr       error
	runFunc      func(ctx context.Context, cfg *rest.Config) error
	callRegister bool
}

func (f *fakeRunner) Register(fn func(context.Context, ctrl.Manager, *manager.Manager) error) error {
	f.mu.Lock()
	f.registered = true
	f.mu.Unlock()
	if f.callRegister {
		// A zero Manager fails Direct(), which exercises the head of the
		// registration closure without a cluster.
		return fn(context.Background(), nil, &manager.Manager{})
	}
	return f.registerErr
}

func (f *fakeRunner) Run(ctx context.Context, cfg *rest.Config) error {
	f.mu.Lock()
	f.ran = true
	f.mu.Unlock()
	if f.runFunc != nil {
		return f.runFunc(ctx, cfg)
	}
	return f.runErr
}

func (f *fakeRunner) calls() (registered, ran bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registered, f.ran
}

// buildReturning answers build with runner or err and captures the options.
func buildReturning(runner runnableManager, err error, captured *manager.Options) func(manager.Options, io.Writer) (runnableManager, error) {
	return func(opts manager.Options, out io.Writer) (runnableManager, error) {
		if captured != nil {
			*captured = opts
		}
		if err != nil {
			return nil, err
		}
		return runner, nil
	}
}

// getConfigReturning answers getConfig with a fake config or err.
func getConfigReturning(err error) func() (*rest.Config, error) {
	return func() (*rest.Config, error) {
		if err != nil {
			return nil, err
		}
		return &rest.Config{Host: "https://test.invalid"}, nil
	}
}

// buildMustNotBeCalled fails the test when run reaches the build step.
func buildMustNotBeCalled(t *testing.T) func(manager.Options, io.Writer) (runnableManager, error) {
	t.Helper()
	return func(manager.Options, io.Writer) (runnableManager, error) {
		t.Error("build was called")
		return nil, errors.New("must not be called")
	}
}

func TestParseFlagsDefaults(t *testing.T) {
	opts, help, err := parseFlags(nil, io.Discard)
	if err != nil || help {
		t.Fatalf("parseFlags(nil) = (help %v, err %v)", help, err)
	}
	if want := manager.DefaultOptions(); opts != want {
		t.Fatalf("defaults = %+v, want %+v", opts, want)
	}
}

func TestParseFlagsHelp(t *testing.T) {
	for _, arg := range []string{"--help", "-h"} {
		var stderr bytes.Buffer
		_, help, err := parseFlags([]string{arg}, &stderr)
		if !help || !errors.Is(err, flag.ErrHelp) {
			t.Errorf("parseFlags(%q) = (help %v, err %v), want help with ErrHelp", arg, help, err)
		}
		if !strings.Contains(stderr.String(), "Usage of kworkerd-manager:") {
			t.Errorf("parseFlags(%q) printed no usage to stderr: %q", arg, stderr.String())
		}
	}
}

func TestRunHelp(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), []string{"--help"}, io.Discard, &stderr,
		buildMustNotBeCalled(t), getConfigReturning(nil))
	if code != 0 {
		t.Fatalf("--help exit code = %d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "Usage of kworkerd-manager:") {
		t.Fatalf("--help printed no usage: %q", stderr.String())
	}
}

func TestRunUnknownFlag(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), []string{"--nope"}, io.Discard, &stderr,
		buildMustNotBeCalled(t), getConfigReturning(nil))
	if code != 2 {
		t.Fatalf("unknown flag exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined: -nope") {
		t.Fatalf("unknown flag stderr = %q", stderr.String())
	}
}

func TestRunInvalidFlagValue(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), []string{"--worker-concurrency=abc"}, io.Discard, &stderr,
		buildMustNotBeCalled(t), getConfigReturning(nil))
	if code != 2 {
		t.Fatalf("invalid flag value exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "invalid value") {
		t.Fatalf("invalid flag value stderr = %q", stderr.String())
	}
}

func TestRunMissingRequiredFlags(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), nil, io.Discard, &stderr,
		buildMustNotBeCalled(t), getConfigReturning(nil))
	if code != 2 {
		t.Fatalf("missing required flags exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "kworkerd-manager: --workerd-image") {
		t.Fatalf("missing required flags stderr = %q", stderr.String())
	}
}

func TestRunInvalidOptions(t *testing.T) {
	args := append(minimalValidArgs(), "--worker-concurrency=0")
	var stderr bytes.Buffer
	code := run(context.Background(), args, io.Discard, &stderr,
		buildMustNotBeCalled(t), getConfigReturning(nil))
	if code != 2 {
		t.Fatalf("invalid options exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "--worker-concurrency") {
		t.Fatalf("invalid options stderr = %q", stderr.String())
	}
}

// TestRunAllFlags passes all 31 flags and checks every one of them lands in
// the options the build receives and in the controller settings derived from
// them.
func TestRunAllFlags(t *testing.T) {
	args := []string{
		"--credentials-secret-namespace=tenants",
		"--workerd-image=" + workerdRef,
		"--workerd-image-channels=canary=" + workerdCanaryRef,
		"--stager-image=" + stagerRef,
		"--system-namespace=kworkerd-system",
		"--disable-managed-network-policy=true",
		"--allow-http-bucket-endpoints=true",
		"--allow-http-registry=true",
		"--registry-ca-configmap=kworkerd-system/registry-ca",
		"--registry-ca-key=tls.crt",
		"--allowed-bearer-realms=http://auth.example.com/token",
		"--worker-concurrency=8",
		"--store-concurrency=6",
		"--max-concurrent-fleet-rollouts=3",
		"--halt-rollout-on-degraded=true",
		"--default-gateway=gateway-system/shared",
		"--default-gateway-section-name=https",
		"--default-route-domain=workers.example.com",
		"--default-route-scheme=http",
		"--allowed-route-domains=example.com,workers.example.com",
		"--allowed-route-gateways=gateway-system/shared",
		"--store-probe-interval=30s",
		"--purge-deadline=5m",
		"--leader-elect=true",
		"--leader-lease-duration=20s",
		"--leader-renew-deadline=10s",
		"--leader-retry-period=2s",
		"--metrics-bind-address=:9090",
		"--health-probe-bind-address=:9091",
		"--pprof-bind-address=127.0.0.1:6060",
		"--log-level=debug",
	}
	if len(args) != 31 {
		t.Fatalf("the test must pass all 31 flags, passes %d", len(args))
	}
	var captured manager.Options
	var capturedOut io.Writer
	runner := &fakeRunner{}
	stdout := &bytes.Buffer{}
	build := func(opts manager.Options, out io.Writer) (runnableManager, error) {
		captured = opts
		capturedOut = out
		return runner, nil
	}
	code := run(context.Background(), args, stdout, io.Discard, build, getConfigReturning(nil))
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if capturedOut != io.Writer(stdout) {
		t.Error("build did not receive the stdout writer")
	}
	// #nosec G101 -- test fixture struct literal with non-secret flag strings.
	want := manager.Options{
		CredentialsSecretNamespace:  "tenants",
		WorkerdImage:                workerdRef,
		WorkerdImageChannels:        "canary=" + workerdCanaryRef,
		StagerImage:                 stagerRef,
		SystemNamespace:             "kworkerd-system",
		DisableManagedNetworkPolicy: true,
		StoreProbeInterval:          30 * time.Second,
		PurgeDeadline:               5 * time.Minute,
		AllowHTTPBucketEndpoints:    true,
		AllowHTTPRegistry:           true,
		RegistryCAConfigMap:         "kworkerd-system/registry-ca",
		RegistryCAKey:               "tls.crt",
		AllowedBearerRealms:         "http://auth.example.com/token",
		WorkerConcurrency:           8,
		StoreConcurrency:            6,
		MaxConcurrentFleetRollouts:  3,
		HaltRolloutOnDegraded:       true,
		DefaultGateway:              "gateway-system/shared",
		DefaultGatewaySectionName:   "https",
		DefaultRouteDomain:          "workers.example.com",
		DefaultRouteScheme:          "http",
		AllowedRouteDomains:         "example.com,workers.example.com",
		AllowedRouteGateways:        "gateway-system/shared",
		LeaderElect:                 true,
		LeaderLeaseDuration:         20 * time.Second,
		LeaderRenewDeadline:         10 * time.Second,
		LeaderRetryPeriod:           2 * time.Second,
		MetricsBindAddress:          ":9090",
		HealthProbeBindAddress:      ":9091",
		PprofBindAddress:            "127.0.0.1:6060",
		LogLevel:                    "debug",
	}
	if captured != want {
		t.Errorf("options = %+v, want %+v", captured, want)
	}
	wantProbe := controller.StoreProbeOptions{
		Interval:             30 * time.Second,
		CredentialsNamespace: "tenants",
		AllowHTTP:            true,
	}
	if got := storeProbeOptions(captured); got != wantProbe {
		t.Errorf("storeProbeOptions = %+v, want %+v", got, wantProbe)
	}
	// #nosec G101 -- test fixture struct literal with non-secret flag strings.
	wantRuntime := controller.RuntimeOptions{
		WorkerdImage:                workerdRef,
		WorkerdImageChannels:        map[string]string{"canary": workerdCanaryRef, "stable": workerdRef},
		StagerImage:                 stagerRef,
		SystemNamespace:             "kworkerd-system",
		DisableManagedNetworkPolicy: true,
		AllowHTTPRegistry:           true,
		AllowHTTPBucketEndpoints:    true,
		PurgeDeadline:               5 * time.Minute,
		RegistryCAConfigMap:         "kworkerd-system/registry-ca",
		RegistryCAKey:               "tls.crt",
		AllowedBearerRealms:         "http://auth.example.com/token",
		WorkerConcurrency:           8,
		StoreConcurrency:            6,
		MaxConcurrentFleetRollouts:  3,
		HaltRolloutOnDegraded:       true,
		DefaultGateway:              "gateway-system/shared",
		DefaultGatewaySectionName:   "https",
		DefaultRouteDomain:          "workers.example.com",
		DefaultRouteScheme:          "http",
		AllowedRouteDomains:         "example.com,workers.example.com",
		AllowedRouteGateways:        "gateway-system/shared",
	}
	if got := runtimeOptions(captured); !reflect.DeepEqual(got, wantRuntime) {
		t.Errorf("runtimeOptions = %+v, want %+v", got, wantRuntime)
	}
	if registered, ran := runner.calls(); !registered || !ran {
		t.Errorf("registered %v, ran %v, want both true", registered, ran)
	}
}

func TestRunBuildError(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), minimalValidArgs(), io.Discard, &stderr,
		buildReturning(nil, errors.New("no manager"), nil), getConfigReturning(nil))
	if code != 1 {
		t.Fatalf("build error exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "kworkerd-manager: no manager") {
		t.Fatalf("build error stderr = %q", stderr.String())
	}
}

func TestRunGetConfigError(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), minimalValidArgs(), io.Discard, &stderr,
		buildReturning(&fakeRunner{}, nil, nil), getConfigReturning(errors.New("no kubeconfig")))
	if code != 2 {
		t.Fatalf("getConfig error exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "kworkerd-manager: reading the kubeconfig: no kubeconfig") {
		t.Fatalf("getConfig error stderr = %q", stderr.String())
	}
}

func TestRunRegisterError(t *testing.T) {
	// The registration closure runs against a zero Manager, whose Direct
	// fails: the error must surface as exit code 2.
	runner := &fakeRunner{callRegister: true}
	var stderr bytes.Buffer
	code := run(context.Background(), minimalValidArgs(), io.Discard, &stderr,
		buildReturning(runner, nil, nil), getConfigReturning(nil))
	if code != 2 {
		t.Fatalf("register error exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "Direct was called before Run") {
		t.Fatalf("register error stderr = %q", stderr.String())
	}
	if _, ran := runner.calls(); ran {
		t.Error("Run was called after a register error")
	}
}

func TestRunStartError(t *testing.T) {
	runner := &fakeRunner{runErr: errors.New("boom")}
	var stderr bytes.Buffer
	code := run(context.Background(), minimalValidArgs(), io.Discard, &stderr,
		buildReturning(runner, nil, nil), getConfigReturning(nil))
	if code != 1 {
		t.Fatalf("start error exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "kworkerd-manager: boom") {
		t.Fatalf("start error stderr = %q", stderr.String())
	}
}

func TestRunCleanShutdown(t *testing.T) {
	runner := &fakeRunner{}
	code := run(context.Background(), minimalValidArgs(), io.Discard, io.Discard,
		buildReturning(runner, nil, nil), getConfigReturning(nil))
	if code != 0 {
		t.Fatalf("clean shutdown exit code = %d, want 0", code)
	}
	if registered, ran := runner.calls(); !registered || !ran {
		t.Errorf("registered %v, ran %v, want both true", registered, ran)
	}
}

func TestRunContextCancellation(t *testing.T) {
	// The ctx of run reaches Run: a cancelled signal context stops the run
	// loop, and a clean stop exits 0.
	runner := &fakeRunner{runFunc: func(ctx context.Context, cfg *rest.Config) error {
		if cfg == nil || cfg.Host != "https://test.invalid" {
			return errors.New("run received no config")
		}
		<-ctx.Done()
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code := run(ctx, minimalValidArgs(), io.Discard, io.Discard,
		buildReturning(runner, nil, nil), getConfigReturning(nil))
	if code != 0 {
		t.Fatalf("cancelled run exit code = %d, want 0", code)
	}

	// A run loop that reports the cancellation as an error exits 1.
	failing := &fakeRunner{runFunc: func(ctx context.Context, cfg *rest.Config) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	code = run(ctx, minimalValidArgs(), io.Discard, io.Discard,
		buildReturning(failing, nil, nil), getConfigReturning(nil))
	if code != 1 {
		t.Fatalf("cancelled run with error exit code = %d, want 1", code)
	}
}
