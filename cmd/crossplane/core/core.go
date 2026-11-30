/*
Copyright 2019 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package core implements Crossplane's core controller manager.
package core

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/alecthomas/kong"
	"github.com/spf13/afero"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace/noop"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	kcache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/crossplane/crossplane-runtime/v2/pkg/certificates"
	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/customresourcesgate"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/parser"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/signature"

	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/circuit"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions"
	apiextensionscontroller "github.com/crossplane/crossplane/v2/internal/controller/apiextensions/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/ops"
	opscontroller "github.com/crossplane/crossplane/v2/internal/controller/ops/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg"
	pkgcontroller "github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/protection"
	"github.com/crossplane/crossplane/v2/internal/engine"
	"github.com/crossplane/crossplane/v2/internal/features"
	"github.com/crossplane/crossplane/v2/internal/initializer"
	"github.com/crossplane/crossplane/v2/internal/metrics"
	"github.com/crossplane/crossplane/v2/internal/protection/usage"
	"github.com/crossplane/crossplane/v2/internal/tracing"
	"github.com/crossplane/crossplane/v2/internal/transport"
	usagehook "github.com/crossplane/crossplane/v2/internal/webhook/protection/usage"
	"github.com/crossplane/crossplane/v2/internal/xfn"
	xfncached "github.com/crossplane/crossplane/v2/internal/xfn/cached"
	"github.com/crossplane/crossplane/v2/internal/xfn/inspected"
)

// Command runs the core crossplane controllers.
type Command struct {
	Start startCommand `cmd:"" help:"Start Crossplane controllers."`
	Init  initCommand  `cmd:"" help:"Make cluster ready for Crossplane controllers."`
}

// KongVars represent the kong variables associated with the CLI parser
// required for the Registry default variable interpolation.
var KongVars = kong.Vars{ //nolint:gochecknoglobals // We treat these as constants.
	"default_user_agent": transport.DefaultUserAgent(),
}

// Run is the no-op method required for kong call tree
// Kong requires each node in the calling path to have associated
// Run method.
func (c *Command) Run() error {
	return nil
}

type startCommand struct {
	Profile string `help:"Serve runtime profiling data via HTTP at /debug/pprof." placeholder:"host:port"`

	Namespace      string `default:"crossplane-system"     env:"POD_NAMESPACE"                                                      help:"Namespace used to unpack and run packages."                      short:"n"`
	ServiceAccount string `default:"crossplane"            env:"POD_SERVICE_ACCOUNT"                                                help:"Name of the Crossplane Service Account."`
	LeaderElection bool   `default:"false"                 env:"LEADER_ELECTION"                                                    help:"Use leader election for the controller manager."                 short:"l"`
	CABundlePath   string `env:"CA_BUNDLE_PATH"            help:"Additional CA bundle to use when fetching packages from registry."`
	UserAgent      string `default:"${default_user_agent}" env:"USER_AGENT"                                                         help:"The User-Agent header that will be set on all package requests."`

	XpkgCacheDir string `aliases:"cache-dir" default:"/cache/xpkg" env:"XPKG_CACHE_DIR,CACHE_DIR" help:"Directory used for caching package images." short:"c"`

	PackageRuntime string `default:"Deployment" env:"PACKAGE_RUNTIME" help:"The package runtime to use for packages with a runtime (e.g. Providers and Functions)" placeholder:"runtime | runtime1=package1;runtime2=package2"`

	SyncInterval                     time.Duration `default:"1h"                 help:"How often all resources will be double-checked for drift from the desired state."                  short:"s"`
	PollInterval                     time.Duration `default:"1m"                 help:"How often individual resources will be checked for drift from the desired state."`
	MinPollInterval                  time.Duration `default:"1s"                 help:"Minimum per-resource poll interval allowed via the crossplane.io/poll-interval annotation."`
	MaxConcurrentReconciles          int           `aliases:"max-reconcile-rate" default:"100"                                                                                            help:"The maximum number of concurrent reconcile operations (worker pool size)."`
	MaxConcurrentPackageEstablishers int           `default:"10"                 help:"The maximum number of goroutines to use for establishing Providers, Configurations and Functions."`

	CircuitBreakerBurst      float64       `default:"100.0" help:"XR circuit breaker token bucket capacity."`
	CircuitBreakerRefillRate float64       `default:"1.0"   help:"XR circuit breaker token refill rate (tokens/second)."`
	CircuitBreakerCooldown   time.Duration `default:"5m"    help:"How long XR circuit breakers stay open after triggering."`

	EnableWebhooks bool `aliases:"webhook-enabled" default:"true" env:"ENABLE_WEBHOOKS,WEBHOOK_ENABLED" help:"Enable webhook configuration."`

	WebhookPort     int `default:"9443" env:"WEBHOOK_PORT"      help:"The port the webhook server listens on."`
	MetricsPort     int `default:"8080" env:"METRICS_PORT"      help:"The port the metrics server listens on."`
	HealthProbePort int `default:"8081" env:"HEALTH_PROBE_PORT" help:"The port the health probe endpoint listens on."`

	TLSServerSecretName string `env:"TLS_SERVER_SECRET_NAME" help:"The name of the TLS Secret that will store Crossplane's server certificate."`
	TLSServerCertsDir   string `env:"TLS_SERVER_CERTS_DIR"   help:"The path of the folder which will store TLS server certificate of Crossplane."`
	TLSClientSecretName string `env:"TLS_CLIENT_SECRET_NAME" help:"The name of the TLS Secret that will be store Crossplane's client certificate."`
	TLSClientCertsDir   string `env:"TLS_CLIENT_CERTS_DIR"   help:"The path of the folder which will store TLS client certificate of Crossplane."`

	EnableDependencyVersionUpgrades   bool `group:"Alpha Features:" help:"Enable support for upgrading dependency versions when the parent package is updated."`
	EnableDependencyVersionDowngrades bool `group:"Alpha Features:" help:"Enable support for upgrading and downgrading dependency versions when a dependent package is updated."`
	EnableSignatureVerification       bool `group:"Alpha Features:" help:"Enable support for package signature verification via ImageConfig API."`
	EnableFunctionResponseCache       bool `group:"Alpha Features:" help:"Enable support for caching composition function responses."`
	EnableOperations                  bool `group:"Alpha Features:" help:"Enable support for Operations."`
	EnablePipelineInspector           bool `group:"Alpha Features:" help:"Enable support for emitting function pipeline execution data to a sidecar."`
	EnableProviderDeletionProtection  bool `group:"Alpha Features:" help:"Enable automatic protection of Providers from deletion when they have active managed resources. Requires --enable-usages."`
	EnablePipelineOCIReferences       bool `group:"Alpha Features:" help:"Enable support for referencing functions by OCI reference in Composition and Operation pipelines."`
	EnableCompositionRevisionGC       bool `group:"Alpha Features:" help:"Enable garbage collection of unused CompositionRevisions."`
	EnableFunctionControlledDeletion  bool `group:"Alpha Features:" help:"Enable support for Composition deletion policies (Background, Foreground, Pipeline), which control how a Composition's XRs are deleted."`
	EnableOTelTracing                 bool `env:"ENABLE_OTEL_TRACING" group:"Alpha Features:" help:"Enable support for OpenTelemetry distributed tracing." name:"enable-otel-tracing"`

	XfnCacheDir             string        `default:"/cache/xfn"                         env:"XFN_CACHE_DIR"               group:"Alpha Features:" help:"Directory used for caching function responses. Requires --enable-function-response-cache."`
	XfnCacheMaxTTL          time.Duration `default:"24h"                                env:"XFN_CACHE_MAX_TTL"           group:"Alpha Features:" help:"Maximum TTL for cached function responses. Set to 0 to disable. Requires --enable-function-response-cache."`
	PipelineInspectorSocket string        `default:"/var/run/pipeline-inspector/socket" env:"PIPELINE_INSPECTOR_SOCKET"   group:"Alpha Features:" help:"Unix socket path for pipeline inspector sidecar. Requires --enable-pipeline-inspector."`
	OTelEndpoint            string        `env:"OTEL_EXPORTER_OTLP_ENDPOINT"            group:"Alpha Features:"           help:"OTLP gRPC collector endpoint for OpenTelemetry traces. Requires --enable-otel-tracing."       name:"otel-endpoint"`
	OTelSamplingRatio       float64       `default:"1.0"                                env:"OTEL_SAMPLING_RATIO"         group:"Alpha Features:" help:"Sampling ratio (0.0 to 1.0) for OpenTelemetry root spans. Requires --enable-otel-tracing."    name:"otel-sampling-ratio"`

	EnableDeploymentRuntimeConfigs          bool `default:"true" group:"Beta Features:" help:"Enable support for Deployment Runtime Configs."`
	EnableUsages                            bool `default:"true" env:"ENABLE_USAGES"    group:"Beta Features:"                                                                                                                                                    help:"Enable support for deletion ordering and resource protection with Usages."`
	EnableSSAClaims                         bool `default:"true" group:"Beta Features:" help:"Enable support for using Kubernetes server-side apply to sync claims with composite resources (XRs)."`
	EnableRealtimeCompositions              bool `default:"true" group:"Beta Features:" help:"Enable support for realtime compositions, i.e. watching composed resources and reconciling compositions immediately when any of the composed resources is updated."`
	EnableCustomToManagedResourceConversion bool `default:"true" group:"Beta Features:" help:"Enable support CRD to MRD conversion when installing a package."`

	RestrictNamespacedEvents bool `default:"false" help:"Prevent events from being produced on resources that are not namespaced. Useful when crossplane does not have permissions in the default namespace."`
	WatchCacheNamespaced     bool `default:"false" help:"Restrict resource caching to Crossplane's namespace only. Use this when Crossplane lacks cluster-wide permissions."`

	// These are features that we've removed support for. Crossplane returns an
	// error when you enable them. This ensures you'll see an explicit and
	// informative error on startup, instead of a potentially surprising one
	// later.
	EnableCompositionWebhookSchemaValidation bool   `hidden:""`
	EnableExternalSecretStores               bool   `hidden:""`
	Registry                                 string `hidden:""`

	otelEndpointExplicit bool
}

// AfterApply records whether --otel-endpoint was passed explicitly on the CLI.
func (c *startCommand) AfterApply(kctx *kong.Context) error { //nolint:unparam // AfterApply requires this signature.
	c.otelEndpointExplicit = false
	for _, p := range kctx.Path {
		if p.Flag != nil && !p.Resolved && p.Flag.Name == "otel-endpoint" {
			c.otelEndpointExplicit = true
			break
		}
	}

	return nil
}

// Run core Crossplane controllers.
func (c *startCommand) Run(s *runtime.Scheme, log logging.Logger) error { //nolint:gocognit // Only slightly over.
	if c.EnableCompositionWebhookSchemaValidation {
		//nolint:revive // This is long and easier to read with punctuation.
		return errors.New("Crossplane now uses CEL to validate Compositions. The --enable-composition-webhook-schema-validation flag will be removed in a future release.")
	}

	if c.EnableExternalSecretStores {
		//nolint:revive // This is long and easier to read with punctuation.
		return errors.New("Crossplane removed support for external secret stores. The --enable-external-secret-stores flag will be removed in a future release.")
	}

	if c.Registry != "" {
		return errors.New("the --registry flag is no longer supported since support for a default registry value has been removed. Please ensure that all packages have fully qualified names that explicitly state their registry. This also applies to all of a packages dependencies")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg, err := ctrl.GetConfig()
	if err != nil {
		return errors.Wrap(err, "cannot get config")
	}

	if c.EnableOTelTracing {
		shutdown, err := tracing.Setup(ctx, tracing.Config{
			Endpoint:         c.OTelEndpoint,
			EndpointExplicit: c.otelEndpointExplicit,
			SamplingRatio:    c.OTelSamplingRatio,
			Namespace:        c.Namespace,
		})
		if err != nil {
			return errors.Wrap(err, "cannot setup OpenTelemetry tracing")
		}

		defer func() {
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer shutdownCancel()

			if err := shutdown(shutdownCtx); err != nil {
				log.Info("Cannot shutdown OpenTelemetry tracer provider", "error", err)
			}
		}()

		cfg.Wrap(tracing.NewKubernetesRoundTripper)
	} else {
		otel.SetTracerProvider(noop.NewTracerProvider())
	}

	cfg.WarningHandler = rest.NewWarningWriter(os.Stderr, rest.WarningWriterOptions{
		// Warnings from API requests should be deduplicated so they are only logged once
		Deduplicate: true,
	})

	// The claim and XR controllers don't use the manager's cache or client.
	// They use their own. They're setup later in this method.
	eb := record.NewBroadcaster()

	cacheOptions := cache.Options{
		SyncPeriod: &c.SyncInterval,
	}
	if c.WatchCacheNamespaced {
		// This makes the cache controller watch resources only in crossplane's namespace.
		// Otherwise, it tries to watch resources in all namespaces, and crashes if the
		// crossplane ServiceAccount doesn't have enough permissions.
		cacheOptions.DefaultNamespaces = map[string]cache.Config{
			c.Namespace: {},
		}
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: s,
		Cache:  cacheOptions,
		WebhookServer: webhook.NewServer(webhook.Options{
			CertDir: c.TLSServerCertsDir,
			TLSOpts: []func(*tls.Config){
				func(t *tls.Config) {
					t.MinVersion = tls.VersionTLS13
				},
			},
			Port: c.WebhookPort,
		}),
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor:   []client.Object{&corev1.Secret{}},
				Unstructured: false, // this is the default to not cache unstructured objects
			},
		},

		EventBroadcaster: eb,

		Metrics: metricsserver.Options{
			BindAddress: fmt.Sprintf(":%d", c.MetricsPort),
		},

		// controller-runtime uses both ConfigMaps and Leases for leader
		// election by default. Leases expire after 15 seconds, with a
		// 10 second renewal deadline. We've observed leader loss due to
		// renewal deadlines being exceeded when under high load - i.e.
		// hundreds of reconciles per second and ~200rps to the API
		// server. Switching to Leases only and longer leases appears to
		// alleviate this.
		LeaderElection:                c.LeaderElection,
		LeaderElectionID:              "crossplane-leader-election-core",
		LeaderElectionResourceLock:    resourcelock.LeasesResourceLock,
		LeaderElectionReleaseOnCancel: true,
		LeaseDuration:                 func() *time.Duration { d := 60 * time.Second; return &d }(),
		RenewDeadline:                 func() *time.Duration { d := 50 * time.Second; return &d }(),

		PprofBindAddress:       c.Profile,
		HealthProbeBindAddress: fmt.Sprintf(":%d", c.HealthProbePort),
	})
	if err != nil {
		return errors.Wrap(err, "cannot create manager")
	}

	eb.StartLogging(func(format string, args ...any) {
		log.Debug(fmt.Sprintf(format, args...))
	})
	defer eb.Shutdown()

	eventFilterFns := []event.FilterFn{}
	// If the option to restrict event emission to namespaced resources if active,
	// we create a filter function accordingly
	if c.RestrictNamespacedEvents {
		eventFilterFns = append(eventFilterFns, func(obj runtime.Object, _ event.Event) bool {
			m, err := kmeta.Accessor(obj)
			return (err == nil && m.GetNamespace() != "" && m.GetNamespace() != "default")
		})
	}

	o := controller.Options{
		Logger:                  log,
		MaxConcurrentReconciles: c.MaxConcurrentReconciles,
		PollInterval:            c.PollInterval,
		Features:                &feature.Flags{},
		EventFilterFunctions:    eventFilterFns,
	}

	clienttls, err := certificates.LoadMTLSConfig(
		filepath.Join(c.TLSClientCertsDir, initializer.SecretKeyCACert),
		filepath.Join(c.TLSClientCertsDir, corev1.TLSCertKey),
		filepath.Join(c.TLSClientCertsDir, corev1.TLSPrivateKeyKey),
		false)
	if err != nil {
		return errors.Wrap(err, "cannot load client TLS certificates")
	}

	pfrm := xfn.NewPrometheusMetrics()
	metrics.Registry.MustRegister(pfrm)

	pfrOpts := []xfn.PackagedFunctionRunnerOption{
		xfn.WithLogger(log),
		xfn.WithTLSConfig(clienttls),
		xfn.WithInterceptorCreators(pfrm),
	}
	if c.EnableOTelTracing {
		pfrOpts = append(pfrOpts, xfn.WithStatsHandlers(otelgrpc.NewClientHandler()))
	}

	// We want all XR controllers to share the same gRPC clients.
	pfr := xfn.NewPackagedFunctionRunner(mgr.GetClient(), pfrOpts...)

	// Periodically remove clients for Functions that no longer exist.
	go pfr.GarbageCollectConnections(ctx, 10*time.Minute)

	var runner xfn.FunctionRunner = pfr

	if c.EnablePipelineInspector {
		o.Features.Enable(features.EnableAlphaPipelineInspector)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaPipelineInspector)
	}

	if c.EnableFunctionResponseCache {
		o.Features.Enable(features.EnableAlphaFunctionResponseCache)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaFunctionResponseCache)
	}

	if c.EnableUsages {
		o.Features.Enable(features.EnableBetaUsages)
		log.Info("Beta feature enabled", "flag", features.EnableBetaUsages)
	}

	if c.EnableRealtimeCompositions {
		o.Features.Enable(features.EnableBetaRealtimeCompositions)
		log.Info("Beta feature enabled", "flag", features.EnableBetaRealtimeCompositions)
	}

	if c.EnableCustomToManagedResourceConversion {
		o.Features.Enable(features.EnableBetaCustomToManagedResourceConversion)
		log.Info("Beta feature enabled", "flag", features.EnableBetaCustomToManagedResourceConversion)
	}

	if c.EnableDeploymentRuntimeConfigs {
		o.Features.Enable(features.EnableBetaDeploymentRuntimeConfigs)
		log.Info("Beta feature enabled", "flag", features.EnableBetaDeploymentRuntimeConfigs)
	}

	if c.EnableSSAClaims {
		o.Features.Enable(features.EnableBetaClaimSSA)
		log.Info("Beta feature enabled", "flag", features.EnableBetaClaimSSA)
	}
	// Enabling downgrades implicitly enables upgrades.
	if c.EnableDependencyVersionUpgrades || c.EnableDependencyVersionDowngrades {
		o.Features.Enable(features.EnableAlphaDependencyVersionUpgrades)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaDependencyVersionUpgrades)
	}

	if c.EnableDependencyVersionDowngrades {
		o.Features.Enable(features.EnableAlphaDependencyVersionDowngrades)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaDependencyVersionDowngrades)
	}

	if c.EnableSignatureVerification {
		o.Features.Enable(features.EnableAlphaSignatureVerification)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaSignatureVerification)
	}

	if c.EnableOperations {
		o.Features.Enable(features.EnableAlphaOperations)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaOperations)
	}

	if c.EnableProviderDeletionProtection {
		o.Features.Enable(features.EnableAlphaProviderDeletionProtection)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaProviderDeletionProtection)
	}

	if c.EnablePipelineOCIReferences {
		o.Features.Enable(features.EnableAlphaPipelineOCIReferences)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaPipelineOCIReferences)
	}

	if c.EnableCompositionRevisionGC {
		o.Features.Enable(features.EnableAlphaCompositionRevisionGC)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaCompositionRevisionGC)
	}

	if c.EnableFunctionControlledDeletion {
		o.Features.Enable(features.EnableAlphaFunctionControlledDeletion)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaFunctionControlledDeletion)
	}

	if c.EnableOTelTracing {
		o.Features.Enable(features.EnableAlphaOTelTracing)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaOTelTracing)
	}

	cacheOptionsAPIExt := cache.Options{
		HTTPClient: mgr.GetHTTPClient(),
		Scheme:     mgr.GetScheme(),
		Mapper:     mgr.GetRESTMapper(),
		SyncPeriod: &c.SyncInterval,

		// When a CRD is deleted, any informers for its GVKs will start trying
		// to restart their watches, and fail with scary errors. This should
		// only happen when realtime composition is enabled, and we should GC
		// the informer within 60 seconds. This handler tries to make the error
		// a little more informative, and less scary.
		DefaultWatchErrorHandler: func(_ context.Context, _ *kcache.Reflector, err error) {
			if errors.Is(io.EOF, err) {
				// Watch closed normally.
				return
			}
			log.Debug("Watch error - probably due to CRD being uninstalled", "error", err)
		},

		// Strip the OpenAPI schemas (most of CRDs' size) from typed CRDs in this cache.
		// Typed CRD readers, like the informer GC and the OpenAPI discovery cache invalidation,
		// only need names and versions.
		//
		// Required resources and composed resources are read as unstructured,
		// from a separate unstructured informer.
		// The transform only strips typed CRDs, so a function that requires a
		// CRD still gets its schemas.
		ByObject: map[client.Object]cache.ByObject{
			&extv1.CustomResourceDefinition{}: {Transform: customresourcesgate.TransformStripCRDSchema},
		},
	}

	if c.WatchCacheNamespaced {
		cacheOptionsAPIExt.DefaultNamespaces = map[string]cache.Config{
			c.Namespace: {},
		}
	}

	// Claim and XR controllers are started and stopped dynamically by the
	// ControllerEngine below. When realtime compositions are enabled, they also
	// start and stop their watches (e.g. of composed resources) dynamically. To
	// do this, the ControllerEngine must have exclusive ownership of a cache.
	// This allows it to track what controllers are using the cache's informers.
	ca, err := cache.New(mgr.GetConfig(), cacheOptionsAPIExt)
	if err != nil {
		return errors.Wrap(err, "cannot create cache for API extension controllers")
	}

	go func() {
		// Don't start the cache until the manager is elected.
		<-mgr.Elected()

		if err := ca.Start(ctx); err != nil {
			log.Info("API extensions cache returned an error", "error", err)
		}

		log.Info("API extensions cache stopped")
	}()

	cached, err := client.New(mgr.GetConfig(), client.Options{
		HTTPClient: mgr.GetHTTPClient(),
		Scheme:     mgr.GetScheme(),
		Mapper:     mgr.GetRESTMapper(),
		Cache: &client.CacheOptions{
			Reader: ca,

			// Don't cache secrets - there may be a lot of them.
			DisableFor: []client.Object{&corev1.Secret{}},

			// Cache unstructured resources (like XRs and MRs) on Get and List.
			Unstructured: true,
		},
	})
	if err != nil {
		return errors.Wrap(err, "cannot create client for API extension controllers")
	}

	// Create a separate no-cache client for use when the composite controller does not find an Unstructured
	// resource that it expects to find in the cache.
	uncached, err := client.New(mgr.GetConfig(), client.Options{
		HTTPClient: mgr.GetHTTPClient(),
		Scheme:     mgr.GetScheme(),
		Mapper:     mgr.GetRESTMapper(),
	})
	if err != nil {
		return errors.Wrap(err, "cannot create uncached client for API extension controllers")
	}

	cem := engine.NewPrometheusMetrics()
	metrics.Registry.MustRegister(cem)

	ceOpts := []engine.ControllerEngineOption{
		engine.WithLogger(log),
		engine.WithMetrics(cem),
		engine.WithNamespace(c.Namespace),
		engine.WithServiceAccount(c.ServiceAccount),
	}
	if c.EnableOTelTracing {
		ceOpts = append(ceOpts, engine.WithTracing(true))
	}

	// It's important the engine's client is wrapped with unstructured.NewClient
	// because controller-runtime always caches *unstructured.Unstructured, not
	// our wrapper types like *composite.Unstructured. This client takes care of
	// automatically wrapping and unwrapping *unstructured.Unstructured.
	ce := engine.New(mgr,
		engine.TrackInformers(ca, mgr.GetScheme()),
		unstructured.NewClient(cached),
		unstructured.NewClient(uncached),
		ceOpts...,
	)

	// TODO(negz): Garbage collect informers for CRs that are still defined
	// (i.e. still have CRDs) but aren't used? Currently if an XR starts
	// composing a kind of CR then stops, we won't stop the unused informer
	// until the CRD that defines the CR is deleted. That could never happen.
	// Consider for example composing two types of MR from the same provider,
	// then updating to compose only one.

	// Garbage collect informers for custom resources when their CRD is deleted.
	if err := ce.GarbageCollectCustomResourceInformers(ctx); err != nil {
		return errors.Wrap(err, "cannot start garbage collector for custom resource informers")
	}

	// Create a memory-cached discovery client for fetching OpenAPI schemas.
	dc, err := discovery.NewDiscoveryClientForConfig(mgr.GetConfig())
	if err != nil {
		return errors.Wrap(err, "cannot create discovery client for OpenAPI schemas")
	}
	oac := xfn.NewCachedOpenAPIClient(memory.NewMemCacheClient(dc))
	if err := oac.InvalidateOnCRDChanges(ctx, ca); err != nil {
		return errors.Wrap(err, "cannot setup discovery cache invalidation")
	}

	// Middleware layering: We want Cache → FetchingFunctionRunner → gRPC.
	// First, wrap the runner with FetchingFunctionRunner to handle
	// requirements.
	runner = xfn.NewFetchingFunctionRunner(runner,
		xfn.NewExistingRequiredResourcesFetcher(cached),
		xfn.NewOpenAPIRequiredSchemasFetcher(oac))

	// Then, if caching is enabled, wrap with the cache layer.
	// This ensures the cache stores final responses after all requirements are fulfilled.
	if c.EnableFunctionResponseCache {
		cfrm := xfncached.NewPrometheusMetrics()
		metrics.Registry.MustRegister(cfrm)

		cfr := xfncached.NewFileBackedRunner(runner, c.XfnCacheDir,
			xfncached.WithLogger(log),
			xfncached.WithMaxTTL(c.XfnCacheMaxTTL),
			xfncached.WithMetrics(cfrm),
		)

		// Periodically delete expired cache entries.
		go cfr.GarbageCollectFiles(ctx, 1*time.Minute)

		runner = cfr
	}

	// Then, last, if pipeline inspection is enabled, wrap with the inspector layer.
	// This ensures inspection sees requests before and responses after all
	// other layers, including requirement fetching and response caching.
	if c.EnablePipelineInspector {
		ifrm := inspected.NewPrometheusMetrics()
		metrics.Registry.MustRegister(ifrm)

		inspector, err := inspected.NewSocketPipelineInspector(c.PipelineInspectorSocket)
		if err != nil {
			return errors.Wrap(err, "cannot create pipeline inspector")
		}

		defer func() {
			if err := inspector.Close(); err != nil {
				log.Info("Cannot close pipeline inspector", "error", err)
			}
		}()

		runner = inspected.NewRunner(runner, inspector,
			inspected.WithMetrics(ifrm),
			inspected.WithLogger(log))
	}

	cbm := circuit.NewPrometheusMetrics()
	metrics.Registry.MustRegister(cbm)

	ao := apiextensionscontroller.Options{
		Options:                  o,
		ControllerEngine:         ce,
		FunctionRunner:           runner,
		OpenAPIClient:            oac,
		CircuitBreakerMetrics:    cbm,
		CircuitBreakerBurst:      c.CircuitBreakerBurst,
		CircuitBreakerRefillRate: c.CircuitBreakerRefillRate,
		CircuitBreakerCooldown:   c.CircuitBreakerCooldown,
		MinPollInterval:          c.MinPollInterval,
	}

	if err := apiextensions.Setup(mgr, ao); err != nil {
		return errors.Wrap(err, "cannot setup API extension controllers")
	}

	if o.Features.Enabled(features.EnableAlphaOperations) {
		oo := opscontroller.Options{
			Options:          o,
			FunctionRunner:   runner,
			OpenAPIClient:    oac,
			ControllerEngine: ce,
		}
		if err := ops.Setup(mgr, oo); err != nil {
			return errors.Wrap(err, "cannot setup ops controllers")
		}
	}

	var pr pkgcontroller.ActiveRuntime
	switch rt := pkgcontroller.PackageRuntime(c.PackageRuntime); rt {
	case pkgcontroller.PackageRuntimeUnspecified:
		rt = pkgcontroller.PackageRuntimeDeployment
		fallthrough
	case pkgcontroller.PackageRuntimeDeployment, pkgcontroller.PackageRuntimeExternal:
		pr = pkgcontroller.NewActiveRuntime(
			pkgcontroller.WithDefaultPackageRuntime(rt),
		)
	default:
		pr, err = pkgcontroller.ParsePackageRuntime(string(rt))
		if err != nil {
			return errors.Errorf("unsupported package runtime %q, supported runtimes are [%q, %q]",
				c.PackageRuntime, pkgcontroller.PackageRuntimeDeployment,
				pkgcontroller.PackageRuntimeExternal)
		}
	}

	log.Info("Package Runtime for Provider: " + string(pr.For(pkgv1.ProviderKind)))
	log.Info("Package Runtime for Function: " + string(pr.For(pkgv1.FunctionKind)))

	fetcherOpts := []xpkg.FetcherOpt{
		xpkg.WithNamespace(c.Namespace),
		xpkg.WithServiceAccount(c.ServiceAccount),
		xpkg.WithUserAgent(c.UserAgent),
	}

	// We need to set the TUF_ROOT environment variable so that the TUF client
	// knows where to store its data. A directory under CacheDir is a good place
	// for this because it's a place that Crossplane has write access to, and
	// we already use it for caching package images.
	// Check the following to see how it defaults otherwise and where those
	// ".sigstore/root" is coming from: https://github.com/sigstore/sigstore/blob/ecaaf75cf3a942cf224533ae15aee6eec19dc1e2/pkg/tuf/client.go#L558
	// Check the following to read more about what TUF is and why it exists
	// in this context: https://blog.sigstore.dev/the-update-framework-and-you-2f5cbaa964d5/
	if err = os.Setenv("TUF_ROOT", filepath.Join(c.XpkgCacheDir, ".sigstore", "root")); err != nil {
		return errors.Wrap(err, "cannot set TUF_ROOT environment variable")
	}

	if c.CABundlePath != "" {
		rootCAs, err := ParseCertificatesFromPath(c.CABundlePath)
		if err != nil {
			return errors.Wrap(err, "cannot parse CA bundle")
		}

		fetcherOpts = append(fetcherOpts, xpkg.WithCustomCA(rootCAs))
	}

	cs, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		return errors.Wrap(err, "cannot create kubernetes clientset")
	}

	fetcher, err := xpkg.NewK8sFetcher(cs, fetcherOpts...)
	if err != nil {
		return errors.Wrap(err, "cannot build package fetcher")
	}

	metaScheme, err := xpkg.BuildMetaScheme()
	if err != nil {
		return errors.Wrap(err, "cannot build package meta scheme")
	}

	objScheme, err := xpkg.BuildObjectScheme()
	if err != nil {
		return errors.Wrap(err, "cannot build package object scheme")
	}

	pkgCache := xpkg.NewFsPackageCache(c.XpkgCacheDir, afero.NewOsFs())

	var val signature.Validator = signature.NopValidator{}
	if o.Features.Enabled(features.EnableAlphaSignatureVerification) {
		val, err = signature.NewCosignValidator(mgr.GetClient(), cs, c.Namespace, c.ServiceAccount)
		if err != nil {
			return errors.Wrap(err, "cannot create cosign signature validator")
		}
	}

	po := pkgcontroller.Options{
		Options:                          o,
		Client:                           xpkg.NewCachedClient(fetcher, parser.New(metaScheme, objScheme), pkgCache, xpkg.NewImageConfigStore(mgr.GetClient(), c.Namespace), val),
		Namespace:                        c.Namespace,
		ServiceAccount:                   c.ServiceAccount,
		PackageRuntime:                   pr,
		MaxConcurrentPackageEstablishers: c.MaxConcurrentPackageEstablishers,
	}

	if err := pkg.Setup(mgr, po); err != nil {
		return errors.Wrap(err, "cannot add package manager controllers to manager")
	}

	// Registering webhooks with the manager is what actually starts the webhook
	// server.
	if c.EnableWebhooks && o.Features.Enabled(features.EnableBetaUsages) {
		f, err := usage.NewFinder(mgr.GetClient(), mgr.GetFieldIndexer())
		if err != nil {
			return errors.Wrap(err, "cannot setup usage finder")
		}

		if err := protection.Setup(mgr, f, o); err != nil {
			return errors.Wrap(err, "cannot add protection (usage) controllers to manager")
		}

		usagehook.SetupWebhookWithManager(mgr, f, o)
	}

	if err := c.SetupProbes(mgr); err != nil {
		return errors.Wrap(err, "cannot setup probes")
	}

	return errors.Wrap(mgr.Start(ctrl.SetupSignalHandler()), "cannot start controller manager")
}

// SetupProbes sets up the health and readiness probes.
func (c *startCommand) SetupProbes(mgr ctrl.Manager) error {
	// Add default readiness probe
	if err := mgr.AddReadyzCheck("ping", healthz.Ping); err != nil {
		return errors.Wrap(err, "cannot create ping ready check")
	}

	// Add default health probe
	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return errors.Wrap(err, "cannot create ping health check")
	}

	// Add probes waiting for the webhook server if webhooks are enabled
	if c.EnableWebhooks {
		hookServer := mgr.GetWebhookServer()
		if err := mgr.AddReadyzCheck("webhook", hookServer.StartedChecker()); err != nil {
			return errors.Wrap(err, "cannot create webhook ready check")
		}

		if err := mgr.AddHealthzCheck("webhook", hookServer.StartedChecker()); err != nil {
			return errors.Wrap(err, "cannot create webhook health check")
		}
	}

	return nil
}
