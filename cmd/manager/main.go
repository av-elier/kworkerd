// Command manager runs the controller manager of kworkerd: its endpoints,
// its logging, the HMAC key, and the controllers of the later blocks,
// which register through Manager.Register.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/manager"
)

func main() {
	opts := manager.DefaultOptions()
	flag.StringVar(&opts.CredentialsSecretNamespace, "credentials-secret-namespace", opts.CredentialsSecretNamespace,
		"the namespace where tenant credentials may live")
	flag.StringVar(&opts.WorkerdImage, "workerd-image", "", "the workerd image, pinned by digest (required)")
	flag.StringVar(&opts.StagerImage, "stager-image", "", "the stager image, pinned by digest (required)")
	flag.StringVar(&opts.SystemNamespace, "system-namespace", "", "the namespace of the controller: the HMAC key Secret and the leader-election Lease (required)")
	flag.BoolVar(&opts.DisableManagedNetworkPolicy, "disable-managed-network-policy", false,
		"opt out of the managed NetworkPolicy of each Worker")
	flag.BoolVar(&opts.AllowHTTPBucketEndpoints, "allow-http-bucket-endpoints", false,
		"development only: permit http:// bucket endpoints")
	flag.BoolVar(&opts.AllowHTTPRegistry, "allow-http-registry", false,
		"development only: force plain http:// for all OCI registry pulls (HTTPS registries are not contacted while set)")
	flag.StringVar(&opts.RegistryCAConfigMap, "registry-ca-configmap", "",
		"optional <namespace>/<name> of a ConfigMap holding a PEM CA bundle for OCI registry pulls")
	flag.StringVar(&opts.RegistryCAKey, "registry-ca-key", opts.RegistryCAKey,
		"ConfigMap key holding the OCI registry PEM CA bundle")
	flag.StringVar(&opts.AllowedBearerRealms, "allowed-bearer-realms", "",
		"optional comma-separated list of allowed cross-origin OCI Bearer token realms (scheme://host[:port][/path])")
	flag.IntVar(&opts.WorkerConcurrency, "worker-concurrency", opts.WorkerConcurrency,
		"number of concurrent Worker reconciles (1..64)")
	flag.IntVar(&opts.StoreConcurrency, "store-concurrency", opts.StoreConcurrency,
		"number of concurrent ClusterStore reconciles (1..64)")
	flag.DurationVar(&opts.StoreProbeInterval, "store-probe-interval", opts.StoreProbeInterval,
		"how often a ClusterStore with static credentials is probed again; 0 turns the periodic probe off")
	flag.DurationVar(&opts.PurgeDeadline, "purge-deadline", opts.PurgeDeadline,
		"timeout passed to the purge Job stager (15s..1h); Job activeDeadlineSeconds adds 30s headroom")
	flag.BoolVar(&opts.LeaderElect, "leader-elect", true,
		"elect a leader through a Lease before the controllers run")
	flag.DurationVar(&opts.LeaderLeaseDuration, "leader-lease-duration", opts.LeaderLeaseDuration,
		"the duration a non-leader waits before it acquires the Lease")
	flag.DurationVar(&opts.LeaderRenewDeadline, "leader-renew-deadline", opts.LeaderRenewDeadline,
		"the time the leader retries the Lease before it steps down")
	flag.DurationVar(&opts.LeaderRetryPeriod, "leader-retry-period", opts.LeaderRetryPeriod,
		"the time between two attempts to renew the Lease")
	flag.StringVar(&opts.MetricsBindAddress, "metrics-bind-address", opts.MetricsBindAddress,
		"the address of the metrics endpoint; 0 turns it off")
	flag.StringVar(&opts.HealthProbeBindAddress, "health-probe-bind-address", opts.HealthProbeBindAddress,
		"the address of /healthz and /readyz; 0 turns them off")
	flag.StringVar(&opts.PprofBindAddress, "pprof-bind-address", "",
		"the address of the pprof endpoint, loopback only; empty turns it off")
	flag.StringVar(&opts.LogLevel, "log-level", opts.LogLevel, "debug, info, or error")
	flag.Parse()

	m, err := manager.New(opts, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kworkerd-manager:", err)
		os.Exit(2)
	}
	cfg, err := config.GetConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kworkerd-manager: reading the kubeconfig:", err)
		os.Exit(2)
	}
	if err := m.Register(func(ctx context.Context, mgr ctrl.Manager, m *manager.Manager) error {
		direct, err := m.Direct()
		if err != nil {
			return err
		}
		return controller.Register(ctx, mgr, direct, m.Holder(), controller.StoreProbeOptions{
			Interval:             opts.StoreProbeInterval,
			CredentialsNamespace: opts.CredentialsSecretNamespace,
			AllowHTTP:            opts.AllowHTTPBucketEndpoints,
		}, controller.RuntimeOptions{
			WorkerdImage:                opts.WorkerdImage,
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
		})
	}); err != nil {
		fmt.Fprintln(os.Stderr, "kworkerd-manager:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := m.Run(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "kworkerd-manager:", err)
		os.Exit(1)
	}
}
