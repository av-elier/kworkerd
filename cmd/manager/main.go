// Command manager runs the controller manager of kworkerd: its endpoints,
// its logging, the HMAC key, and the controllers of the later blocks,
// which register through Manager.Register.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/manager"
)

// runnableManager is the part of *manager.Manager that run drives: the
// controller registration and the run loop.
type runnableManager interface {
	Register(func(context.Context, ctrl.Manager, *manager.Manager) error) error
	Run(context.Context, *rest.Config) error
}

// parseFlags parses args into the manager options. The returned bool reports
// a help request (--help), which prints the usage to stderr and exits 0. A
// returned error is a flag syntax failure: the flag package already printed
// the error and the usage to stderr, and the exit code is 2.
func parseFlags(args []string, stderr io.Writer) (manager.Options, bool, error) {
	opts := manager.DefaultOptions()
	fs := flag.NewFlagSet("kworkerd-manager", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.CredentialsSecretNamespace, "credentials-secret-namespace", opts.CredentialsSecretNamespace,
		"the namespace where tenant credentials may live")
	fs.StringVar(&opts.WorkerdImage, "workerd-image", "", "the workerd image, pinned by digest (required)")
	fs.StringVar(&opts.WorkerdImageChannels, "workerd-image-channels", "",
		"optional comma-separated <channel>=<digest-ref> pairs (max 16) mapping spec.runtime.channel to the workerd image its fleet tracks; stable defaults to --workerd-image")
	fs.StringVar(&opts.StagerImage, "stager-image", "", "the stager image, pinned by digest (required)")
	fs.StringVar(&opts.SystemNamespace, "system-namespace", "", "the namespace of the controller: the HMAC key Secret and the leader-election Lease (required)")
	fs.BoolVar(&opts.DisableManagedNetworkPolicy, "disable-managed-network-policy", false,
		"opt out of the managed NetworkPolicy of each Worker")
	fs.BoolVar(&opts.AllowHTTPBucketEndpoints, "allow-http-bucket-endpoints", false,
		"development only: permit http:// bucket endpoints")
	fs.BoolVar(&opts.AllowHTTPRegistry, "allow-http-registry", false,
		"development only: force plain http:// for all OCI registry pulls (HTTPS registries are not contacted while set)")
	fs.StringVar(&opts.RegistryCAConfigMap, "registry-ca-configmap", "",
		"optional <namespace>/<name> of a ConfigMap holding a PEM CA bundle for OCI registry pulls")
	fs.StringVar(&opts.RegistryCAKey, "registry-ca-key", opts.RegistryCAKey,
		"ConfigMap key holding the OCI registry PEM CA bundle")
	fs.StringVar(&opts.AllowedBearerRealms, "allowed-bearer-realms", "",
		"optional comma-separated list of allowed cross-origin OCI Bearer token realms (scheme://host[:port][/path])")
	fs.IntVar(&opts.WorkerConcurrency, "worker-concurrency", opts.WorkerConcurrency,
		"number of concurrent Worker reconciles (1..64)")
	fs.IntVar(&opts.StoreConcurrency, "store-concurrency", opts.StoreConcurrency,
		"number of concurrent ClusterStore reconciles (1..64)")
	fs.IntVar(&opts.MaxConcurrentFleetRollouts, "max-concurrent-fleet-rollouts", opts.MaxConcurrentFleetRollouts,
		"maximum concurrent Worker fleet rollouts (0..1000; 0 = unbounded)")
	fs.BoolVar(&opts.HaltRolloutOnDegraded, "halt-rollout-on-degraded", opts.HaltRolloutOnDegraded,
		"halt remaining Worker rollouts targeting the same (channel, workerdImage) when a Worker on that image enters WorkerdCrashLoop, ContainerOOMKilled, or RolloutStalled")
	fs.StringVar(&opts.DefaultGateway, "default-gateway", "",
		"optional <namespace>/<name> of the default Gateway used when spec.route.parentRefs is omitted")
	fs.StringVar(&opts.DefaultGatewaySectionName, "default-gateway-section-name", "",
		"optional listener sectionName on --default-gateway (requires --default-gateway)")
	fs.StringVar(&opts.DefaultRouteDomain, "default-route-domain", "",
		"optional base domain (<= 189 chars, no leading *.) used to generate hostnames when spec.route.hostnames is omitted")
	fs.StringVar(&opts.DefaultRouteScheme, "default-route-scheme", opts.DefaultRouteScheme,
		"default URL scheme written into Worker.status.url when spec.route.scheme is omitted (http or https)")
	fs.StringVar(&opts.AllowedRouteDomains, "allowed-route-domains", "",
		"optional comma-separated allowlist (max 32) of route domains; exact apex allowed only when explicitly listed")
	fs.StringVar(&opts.AllowedRouteGateways, "allowed-route-gateways", "",
		"optional comma-separated allowlist (max 32) of <namespace>/<name> Gateways permitted in spec.route.parentRefs")
	fs.DurationVar(&opts.StoreProbeInterval, "store-probe-interval", opts.StoreProbeInterval,
		"how often a ClusterStore with static credentials is probed again; 0 turns the periodic probe off")
	fs.DurationVar(&opts.PurgeDeadline, "purge-deadline", opts.PurgeDeadline,
		"timeout passed to the purge Job stager (15s..1h); Job activeDeadlineSeconds adds 30s headroom")
	fs.BoolVar(&opts.LeaderElect, "leader-elect", true,
		"elect a leader through a Lease before the controllers run")
	fs.DurationVar(&opts.LeaderLeaseDuration, "leader-lease-duration", opts.LeaderLeaseDuration,
		"the duration a non-leader waits before it acquires the Lease")
	fs.DurationVar(&opts.LeaderRenewDeadline, "leader-renew-deadline", opts.LeaderRenewDeadline,
		"the time the leader retries the Lease before it steps down")
	fs.DurationVar(&opts.LeaderRetryPeriod, "leader-retry-period", opts.LeaderRetryPeriod,
		"the time between two attempts to renew the Lease")
	fs.StringVar(&opts.MetricsBindAddress, "metrics-bind-address", opts.MetricsBindAddress,
		"the address of the metrics endpoint; 0 turns it off")
	fs.StringVar(&opts.HealthProbeBindAddress, "health-probe-bind-address", opts.HealthProbeBindAddress,
		"the address of /healthz and /readyz; 0 turns them off")
	fs.StringVar(&opts.PprofBindAddress, "pprof-bind-address", "",
		"the address of the pprof endpoint, loopback only; empty turns it off")
	fs.StringVar(&opts.LogLevel, "log-level", opts.LogLevel, "debug, info, or error")
	if err := fs.Parse(args); err != nil {
		return opts, err == flag.ErrHelp, err
	}
	return opts, false, nil
}

// storeProbeOptions maps the command options to the probe settings of the
// ClusterStore controller.
func storeProbeOptions(opts manager.Options) controller.StoreProbeOptions {
	return controller.StoreProbeOptions{
		Interval:             opts.StoreProbeInterval,
		CredentialsNamespace: opts.CredentialsSecretNamespace,
		AllowHTTP:            opts.AllowHTTPBucketEndpoints,
	}
}

// runtimeOptions maps the command options to the runtime settings of the
// Worker controller.
func runtimeOptions(opts manager.Options) controller.RuntimeOptions {
	// ParseWorkerdImageChannels cannot fail here: run validated the options
	// before registering the controllers, and a direct caller passes
	// validated options; a refused value would already have exited run.
	channels, _ := manager.ParseWorkerdImageChannels(opts.WorkerdImageChannels, opts.WorkerdImage)
	return controller.RuntimeOptions{
		WorkerdImage:                opts.WorkerdImage,
		WorkerdImageChannels:        channels,
		StagerImage:                 opts.StagerImage,
		SystemNamespace:             opts.SystemNamespace,
		DisableManagedNetworkPolicy: opts.DisableManagedNetworkPolicy,
		AllowHTTPRegistry:           opts.AllowHTTPRegistry,
		AllowHTTPBucketEndpoints:    opts.AllowHTTPBucketEndpoints,
		PurgeDeadline:               opts.PurgeDeadline,
		RegistryCAConfigMap:         opts.RegistryCAConfigMap,
		RegistryCAKey:               opts.RegistryCAKey,
		AllowedBearerRealms:         opts.AllowedBearerRealms,
		WorkerConcurrency:           opts.WorkerConcurrency,
		StoreConcurrency:            opts.StoreConcurrency,
		MaxConcurrentFleetRollouts:  opts.MaxConcurrentFleetRollouts,
		HaltRolloutOnDegraded:       opts.HaltRolloutOnDegraded,
		DefaultGateway:              opts.DefaultGateway,
		DefaultGatewaySectionName:   opts.DefaultGatewaySectionName,
		DefaultRouteDomain:          opts.DefaultRouteDomain,
		DefaultRouteScheme:          opts.DefaultRouteScheme,
		AllowedRouteDomains:         opts.AllowedRouteDomains,
		AllowedRouteGateways:        opts.AllowedRouteGateways,
	}
}

// run parses args, builds the manager, and runs it until ctx is cancelled.
// It returns the process exit code: 0 for a clean run or a help request, 2
// for a command-line usage error (bad flags or invalid options), and 1 for
// a failure to build or to start the manager.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, build func(manager.Options, io.Writer) (runnableManager, error), getConfig func() (*rest.Config, error)) int {
	opts, help, err := parseFlags(args, stderr)
	if help {
		return 0
	}
	if err != nil {
		return 2
	}
	if err := opts.Validate(); err != nil {
		_, _ = fmt.Fprintln(stderr, "kworkerd-manager:", err)
		return 2
	}
	m, err := build(opts, stdout)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "kworkerd-manager:", err)
		return 1
	}
	cfg, err := getConfig()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "kworkerd-manager: reading the kubeconfig:", err)
		return 2
	}
	if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		direct, err := m.Direct()
		if err != nil {
			return err
		}
		return controller.Register(ctx, mgr, direct, m.Holder(), storeProbeOptions(opts), runtimeOptions(opts))
	}); err != nil {
		_, _ = fmt.Fprintln(stderr, "kworkerd-manager:", err)
		return 2
	}
	if err := m.Run(ctx, cfg); err != nil {
		_, _ = fmt.Fprintln(stderr, "kworkerd-manager:", err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr,
		func(opts manager.Options, out io.Writer) (runnableManager, error) {
			return manager.New(opts, out)
		},
		config.GetConfig))
}
