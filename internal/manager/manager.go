package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/controller"
	"github.com/av-elier/kworkerd/internal/hmackey"
)

// LeaderElectionID is the name of the Lease of the manager.
const LeaderElectionID = "kworkerd-controller"

// Manager runs the controller manager: its endpoints, its logging, and
// the HMAC key. The controllers of the later blocks register with it.
type Manager struct {
	options Options
	holder  *hmackey.Holder
	out     io.Writer
	// elected is closed once this instance is elected.
	elected chan struct{}
	// scheme holds the core types and the types of api/v1alpha1.
	scheme *runtime.Scheme
	// registrations run in Run with the built manager, before it starts.
	registrations []func(context.Context, ctrl.Manager, *Manager) error
	// configurers run in Run on the options of the manager, before it is
	// built: the cache options live there.
	configurers []func(*ctrl.Options)
	// direct reads without the cache; built by Run for the key loader.
	direct ctrlclient.Client
	// started is set when Run begins: Register and Configure must come first.
	started atomic.Bool
}

// Register adds a function that Run calls with its context, the built
// manager, and this Manager, before the manager starts: controllers and
// field indexes are registered there. Register after Run started is an
// error. A function that returns an error stops Run.
func (m *Manager) Register(f func(context.Context, ctrl.Manager, *Manager) error) error {
	if m.started.Load() {
		return errors.New("Register was called after Run started")
	}
	m.registrations = append(m.registrations, f)
	return nil
}

// Configure adds a function that Run calls on the options of the
// controller manager before it is built (used by tests to override
// ctrl.Options; the value-stripping RefCache registers via mgr.Add in
// Register and DisableFor is set directly in Run).
func (m *Manager) Configure(f func(*ctrl.Options)) error {
	if m.started.Load() {
		return errors.New("Configure was called after Run started")
	}
	m.configurers = append(m.configurers, f)
	return nil
}

// Options returns a copy of the options the manager runs with.
func (m *Manager) Options() Options { return m.options }

// Direct returns the client that reads without the cache, for the
// controllers that must read Secret values (roadmap D3). It exists once
// Run has built the manager.
func (m *Manager) Direct() (ctrlclient.Client, error) {
	if m.direct == nil {
		return nil, errors.New("Direct was called before Run built the manager")
	}
	return m.direct, nil
}

// New validates the options and returns a manager that logs to out.
// It makes no request to the API server.
func New(options Options, out io.Writer) (*Manager, error) {
	if err := options.Validate(); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("the log output is nil")
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	return &Manager{
		options: options,
		holder:  &hmackey.Holder{},
		out:     out,
		elected: make(chan struct{}),
		scheme:  scheme,
	}, nil
}

// Holder holds the HMAC key once the elected manager has read it.
func (m *Manager) Holder() *hmackey.Holder { return m.holder }

// Elected is closed once this instance has won the election. Without
// leader election it is closed when Run starts.
func (m *Manager) Elected() <-chan struct{} { return m.elected }

// Scheme holds the core types and the types of api/v1alpha1.
func (m *Manager) Scheme() *runtime.Scheme { return m.scheme }

// Run builds the controller manager from the configuration and runs it
// until ctx is cancelled or the lease is lost, which it returns as an
// error. It must be called once.
func (m *Manager) Run(ctx context.Context, config *rest.Config) error {
	handler := slog.NewJSONHandler(m.out, &slog.HandlerOptions{Level: minLevel(m.options.LogLevel)})
	logger := useGlobalLogger(handler)

	m.logOptions(logger, slog.New(handler))

	m.started.Store(true)
	duration, deadline, retry := m.options.LeaderLeaseDuration, m.options.LeaderRenewDeadline, m.options.LeaderRetryPeriod
	options := ctrl.Options{
		Scheme:                        m.scheme,
		Logger:                        logger,
		LeaderElection:                m.options.LeaderElect,
		LeaderElectionID:              LeaderElectionID,
		LeaderElectionNamespace:       m.options.SystemNamespace,
		LeaderElectionReleaseOnCancel: true,
		LeaseDuration:                 &duration,
		RenewDeadline:                 &deadline,
		RetryPeriod:                   &retry,
		Metrics:                       metricsserver.Options{BindAddress: m.options.MetricsBindAddress},
		HealthProbeBindAddress:        m.options.HealthProbeBindAddress,
		PprofBindAddress:              m.options.PprofBindAddress,
		// No Secret or ConfigMap is ever read through the main client cache
		// (roadmap D3): typed Gets go directly to the API server and start
		// no unstripped informer, keeping all Secret/ConfigMap watches on
		// the single value-stripping RefCache.
		Client: ctrlclient.Options{Cache: &ctrlclient.CacheOptions{DisableFor: []ctrlclient.Object{&corev1.Secret{}, &corev1.ConfigMap{}}}},
		Cache: cache.Options{
			ByObject: map[ctrlclient.Object]cache.ByObject{
				&corev1.Pod{}:        controller.ManagedPodCacheOptions(),
				&appsv1.ReplicaSet{}: controller.ManagedReplicaSetCacheOptions(),
				&batchv1.Job{}:       controller.ManagedJobCacheOptions(),
			},
		},
	}
	for _, configure := range m.configurers {
		configure(&options)
	}
	mgr, err := ctrl.NewManager(config, options)
	if err != nil {
		return fmt.Errorf("creating the manager: %w", err)
	}
	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("ping", healthz.Ping); err != nil {
		return err
	}
	// The key is read through a client without a cache: the cache of the
	// manager would hold the Secrets of the cluster (roadmap D3).
	direct, err := ctrlclient.New(config, ctrlclient.Options{Scheme: m.scheme})
	if err != nil {
		return fmt.Errorf("creating the client of the key: %w", err)
	}
	m.direct = direct
	if err := mgr.Add(hmackey.NewLoader(direct, m.options.SystemNamespace, m.holder)); err != nil {
		return err
	}
	for _, register := range m.registrations {
		if err := register(ctx, mgr, m); err != nil {
			return fmt.Errorf("registering with the manager: %w", err)
		}
	}

	// Without leader election the manager closes its channel at its start.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-mgr.Elected():
			close(m.elected)
		case <-ctx.Done():
		case <-done:
		}
	}()
	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("running the manager: %w", err)
	}
	return nil
}

// logOptions logs the options the manager runs with. None of them is a
// Secret value.
func (m *Manager) logOptions(logger logr.Logger, plain *slog.Logger) {
	o := m.options
	logger.Info("starting the manager",
		"credentialsSecretNamespace", o.CredentialsSecretNamespace,
		"systemNamespace", o.SystemNamespace,
		"workerdImage", o.WorkerdImage,
		"stagerImage", o.StagerImage,
		"leaderElect", o.LeaderElect,
		"leaderLeaseDuration", o.LeaderLeaseDuration.String(),
		"leaderRenewDeadline", o.LeaderRenewDeadline.String(),
		"leaderRetryPeriod", o.LeaderRetryPeriod.String(),
		"metricsBindAddress", o.MetricsBindAddress,
		"healthProbeBindAddress", o.HealthProbeBindAddress,
		"pprofBindAddress", o.PprofBindAddress,
		"logLevel", o.LogLevel,
		"disableManagedNetworkPolicy", o.DisableManagedNetworkPolicy,
		"allowHTTPBucketEndpoints", o.AllowHTTPBucketEndpoints,
		"allowHTTPRegistry", o.AllowHTTPRegistry,
		"purgeDeadline", o.PurgeDeadline.String(),
		"registryCAConfigMap", o.RegistryCAConfigMap,
		"registryCAKey", o.RegistryCAKey,
		"allowedBearerRealms", o.AllowedBearerRealms,
		"workerConcurrency", o.WorkerConcurrency,
		"storeConcurrency", o.StoreConcurrency,
		"defaultGateway", o.DefaultGateway,
		"defaultGatewaySectionName", o.DefaultGatewaySectionName,
		"defaultRouteDomain", o.DefaultRouteDomain,
		"defaultRouteScheme", o.DefaultRouteScheme,
		"allowedRouteDomains", o.AllowedRouteDomains,
		"allowedRouteGateways", o.AllowedRouteGateways,
	)
	if o.DisableManagedNetworkPolicy {
		plain.Warn("--disable-managed-network-policy is set: managed NetworkPolicy isolation for cluster RPC port 7000 is disabled and left to the operator")
	}
	if o.AllowHTTPBucketEndpoints {
		plain.Warn("--allow-http-bucket-endpoints is set: bucket endpoints over plain http are permitted; use it for development only")
	}
	if o.AllowHTTPRegistry {
		plain.Warn("--allow-http-registry is set: plain http is forced for all OCI registry pulls (HTTPS registries are not contacted); use it for development only")
	}
}

// globalHandler is the one slog handler that controller-runtime and klog
// log through. Their loggers are package globals, so they are set once per
// process; each manager then points the handler at its own output.
type globalHandler struct {
	current atomic.Value
}

func (g *globalHandler) handler() slog.Handler {
	return g.current.Load().(slog.Handler)
}

func (g *globalHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return g.handler().Enabled(ctx, level)
}

func (g *globalHandler) Handle(ctx context.Context, record slog.Record) error {
	return g.handler().Handle(ctx, record)
}

func (g *globalHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return g.handler().WithAttrs(attrs)
}

func (g *globalHandler) WithGroup(name string) slog.Handler {
	return g.handler().WithGroup(name)
}

var (
	global       globalHandler
	globalOnce   sync.Once
	globalLogger logr.Logger
)

// useGlobalLogger points the global handler at handler and returns the
// logger the manager uses. The first call registers the handler with
// controller-runtime and klog.
func useGlobalLogger(handler slog.Handler) logr.Logger {
	global.current.Store(handler)
	globalOnce.Do(func() {
		globalLogger = logr.FromSlogHandler(&global)
		ctrllog.SetLogger(globalLogger)
		klog.SetLoggerWithOptions(globalLogger, klog.ContextualLogger(true))
	})
	return globalLogger
}

// minLevel is the lowest level the handler writes. With logr, V(0) is
// slog.Info and V(4) is slog.Debug, so the info level prints V(0) only and
// debug prints the verbosity levels up to 4.
func minLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
