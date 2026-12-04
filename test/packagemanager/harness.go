/*
Copyright 2026 The Crossplane Authors.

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

// Package packagemanager tests Crossplane's package manager in-process,
// against a real API server and an in-process OCI registry.
package packagemanager

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/spf13/afero"
	admv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/version"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/parser"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/signature"

	"github.com/crossplane/crossplane/apis/v2"
	apiextensionsv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	apiextensionsv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/activationpolicy"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/composition"
	apiextensionscontroller "github.com/crossplane/crossplane/v2/internal/controller/apiextensions/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/definition"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/managed"
	compositionrevision "github.com/crossplane/crossplane/v2/internal/controller/apiextensions/revision"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg"
	pkgcontroller "github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	rbaccontroller "github.com/crossplane/crossplane/v2/internal/controller/rbac/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/grant"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/provider/roles"
	"github.com/crossplane/crossplane/v2/internal/features"
	"github.com/crossplane/crossplane/v2/internal/initializer"
)

// Crossplane's namespace and service account, as the Helm chart installs them.
const (
	namespace      = "crossplane-system"
	serviceAccount = "crossplane"

	coreTLSClientSecret = "crossplane-tls-client"
)

// A ControllerSet is a set of package manager controllers. The current package
// manager is the only one today. The LockRevision package manager will be a
// second, which pkg.Setup will start when a feature flag is enabled.
type ControllerSet struct {
	// Name of the controller set.
	Name string

	// Features to enable so pkg.Setup starts this controller set.
	Features []feature.Flag

	// Deliberate differences from every scenario's Want. A scenario's Want
	// describes the LockRevision package manager. Where another controller
	// set deliberately differs in the same way in every scenario, it derives
	// the state it reaches here, rather than in each scenario's divergences.
	Deliberate []Derivation

	// LockRevisions is true if the controller set uses LockRevisions. The
	// harness observes them, and runs the RBAC manager's role controller in
	// the mode that pairs with them.
	LockRevisions bool

	// Quiet is how long the package manager's state must go unchanged
	// before a scenario considers it settled. Defaults to DefaultQuiet. A
	// controller set that waits before acting, for example for a runtime to
	// stay available for a minute, needs a longer quiet period.
	Quiet time.Duration
}

// A Derivation is a way a controller set deliberately differs from
// every scenario's Want.
type Derivation struct {
	// Reason the controller set differs.
	Reason string

	// Derive the state the controller set reaches from a scenario's Want.
	Derive func(State) State
}

// The package manager's controller sets.
const (
	CurrentPackageManager       = "Current"
	LockRevisionsPackageManager = "LockRevisions"
)

// ControllerSets the harness runs every scenario against.
var ControllerSets = []ControllerSet{ //nolint:gochecknoglobals // Treated as a constant.
	{Name: CurrentPackageManager, Deliberate: []Derivation{
		{Reason: "runtime Deployments run the tag a package was installed from, not the digest the package manager pinned", Derive: TagImages},
		{Reason: "a provider's revision controls the provider's Service and TLS Secrets, rather than the provider", Derive: RevisionControlsProviderRuntime},
		{Reason: "it has no LockRevisions", Derive: WithoutLockRevisions},
	}},
	{Name: LockRevisionsPackageManager, Features: []feature.Flag{features.EnableAlphaLockRevisions}, LockRevisions: true, Quiet: LockRevisionsQuiet},
}

// The LockRevision package manager waits for a runtime to stay healthy, and
// gives up on one that doesn't become ready by a deadline. The harness shortens
// both, so scenarios run in seconds rather than minutes.
const (
	ReadyFor = 2 * time.Second

	// DefaultActivationDeadline is long enough that no scenario reaches it
	// unless it means to.
	DefaultActivationDeadline = 5 * time.Minute

	// LockRevisionsQuiet is longer than ReadyFor plus the resync period, so
	// a control plane waiting on a runtime to stay healthy hasn't settled.
	LockRevisionsQuiet = 12 * time.Second

	// Handoffs is how many runtimes the LockRevision package manager hands
	// over at once. It's fewer than Crossplane's default, so a scenario that
	// changes three runtimes at once spans more than one hand-off batch.
	Handoffs = 2
)

// Config configures a harness.
type Config struct {
	// Set of package manager controllers to run.
	Set ControllerSet

	// Features to enable in addition to Crossplane's defaults.
	Features []feature.Flag

	// Version of Crossplane the package manager reports. Packages' Crossplane
	// version constraints are checked against it.
	Version string

	// ActivationDeadline by which a LockRevision's runtimes must become
	// ready. Defaults to DefaultActivationDeadline.
	ActivationDeadline time.Duration

	// ReadyFor is how long the LockRevision package manager waits for a
	// runtime to stay healthy. Defaults to ReadyFor.
	ReadyFor time.Duration

	// PackageRuntime runs package runtimes. Defaults to
	// PackageRuntimeDeployment. PackageRuntimeExternal runs a stand-in for
	// the external controller.
	PackageRuntime pkgcontroller.PackageRuntime

	// RBAC runs the RBAC manager's role controller, and observes the APIs it
	// grants each provider.
	RBAC bool

	// Fields of CRD schemas to observe. See Scenario.
	Fields []string

	// Pods runs a pod for each runtime Deployment, and observes providers
	// that ran pods of two revisions at once.
	Pods bool

	// Log controller output to the test log.
	Log bool
}

// A Harness runs Crossplane's package manager in-process, against an API
// server and an in-process registry. The API server runs no controllers of
// its own, so nothing garbage collects objects and no kubelet runs pods.
type Harness struct {
	Registry *Registry
	Kubelet  *Kubelet
	Starts   *StartCounter

	cfg      Config
	rest     *rest.Config
	scheme   *runtime.Scheme
	client   client.Client
	coreCRDs map[string]bool

	// The package cache survives restarts, as an emptyDir survives a
	// container restart.
	cache afero.Fs

	stop func()
}

var setLogger sync.Once //nolint:gochecknoglobals // controller-runtime's logger is global too.

// crdsDir holds Crossplane's CRDs, relative to this package.
const crdsDir = "../../cluster/crds"

// Start a harness. It skips the test if the API server binaries aren't
// available.
func Start(t *testing.T, f *Fixtures, cfg Config) *Harness {
	t.Helper()

	// controller-runtime warns, at length, if nothing sets its global logger.
	setLogger.Do(func() { ctrllog.SetLogger(logr.Discard()) })

	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("set KUBEBUILDER_ASSETS to a directory holding kube-apiserver and etcd")
	}

	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{crdsDir},
		ErrorIfCRDPathMissing: true,
	}

	// Without an advertise address the API server derives one from the
	// default route, which the Nix build sandbox doesn't have.
	env.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "127.0.0.1")

	rc, err := env.Start()
	if err != nil {
		t.Fatalf("cannot start API server: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("cannot stop API server: %v", err)
		}
	})

	s, err := Scheme()
	if err != nil {
		t.Fatal(err)
	}

	c, err := client.New(rc, client.Options{Scheme: s})
	if err != nil {
		t.Fatalf("cannot create client: %v", err)
	}

	core := map[string]bool{}
	for _, crd := range env.CRDs {
		core[crd.GetName()] = true
	}

	reg := NewRegistry(f)
	t.Cleanup(reg.Close)

	h := &Harness{
		Registry: reg,
		Kubelet:  NewKubelet(c, namespace, kubeletOptions(cfg, reg)...),
		Starts:   NewStartCounter(),
		cfg:      cfg,
		rest:     rc,
		scheme:   s,
		client:   c,
		coreCRDs: core,
		cache:    afero.NewMemMapFs(),
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	if err := h.initialize(ctx); err != nil {
		t.Fatalf("cannot initialize control plane: %v", err)
	}

	// The start counter outlives the package manager's restarts, so it has
	// a cache of its own.
	sc, err := cache.New(rc, cache.Options{Scheme: s})
	if err != nil {
		t.Fatalf("cannot create cache: %v", err)
	}
	if err := h.Starts.Watch(ctx, sc); err != nil {
		t.Fatalf("cannot count runtime starts: %v", err)
	}
	go func() { _ = sc.Start(ctx) }()
	if !sc.WaitForCacheSync(ctx) {
		t.Fatal("cannot sync the start counter's cache")
	}

	go h.Kubelet.Run(ctx)
	if cfg.PackageRuntime == pkgcontroller.PackageRuntimeExternal {
		go NewExternalRuntime(c, namespace).Run(ctx)
	}

	if err := h.start(ctx, t); err != nil {
		t.Fatalf("cannot start package manager: %v", err)
	}
	t.Cleanup(func() { h.stop() })

	return h
}

// Restart the package manager's controllers, as if Crossplane's pod restarted.
// They stay stopped for the supplied duration first.
func (h *Harness) Restart(ctx context.Context, t *testing.T, down time.Duration) error {
	t.Helper()

	h.stop()

	// Cleanup calls stop again, so make it a no-op until start succeeds.
	h.stop = func() {}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(down):
	}
	return h.start(ctx, t)
}

// initialize the control plane as Crossplane's Helm chart and init container
// do.
func (h *Harness) initialize(ctx context.Context) error {
	for _, o := range []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: serviceAccount}},
	} {
		if err := h.client.Create(ctx, o); err != nil {
			return errors.Wrapf(err, "cannot create %s", o.GetName())
		}
	}

	return initializer.New(h.client, logging.NewNopLogger(),
		initializer.NewTLSCertificateGenerator(namespace, initializer.RootCACertSecretName,
			initializer.TLSCertificateGeneratorWithClientSecretName(coreTLSClientSecret, []string{serviceAccount + "." + namespace})),
		initializer.NewLockObject(),
		initializer.StepFunc(initializer.DefaultDeploymentRuntimeConfig),
		initializer.DefaultManagedResourceActivationPolicy(apiextensionsv1alpha1.ActivationPolicy("*")),
	).Init(ctx)
}

// fetcher returns a package fetcher whose requests go to the harness registry.
func (h *Harness) fetcher() (*Fetcher, error) {
	cs, err := kubernetes.NewForConfig(h.rest)
	if err != nil {
		return nil, errors.Wrap(err, "cannot create clientset")
	}

	return &Fetcher{client: cs, transport: h.Registry.Transport()}, nil
}

// start the package manager's controllers, the way Crossplane's core start
// command does.
func (h *Harness) start(ctx context.Context, t *testing.T) error {
	t.Helper()

	log := logging.NewNopLogger()
	if h.cfg.Log {
		log = logging.NewLogrLogger(logr.New(&testSink{t: t, name: h.cfg.Set.Name}))
	}

	mgr, err := ctrl.NewManager(h.rest, ctrl.Options{
		Scheme:                 h.scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Logger:                 logr.Discard(),
		// Controllers retry failed reconciles with exponential backoff, up to a
		// minute apart. Resyncing often caps how long a retry waits, so a
		// control plane that stops changing has settled. Crossplane resyncs
		// hourly, so this only compresses time.
		Cache: cache.Options{SyncPeriod: new(5 * time.Second)},
		Client: client.Options{
			Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}},
		},
		// Every scenario starts its own controllers, with the same names,
		// in the same process.
		Controller: config.Controller{SkipNameValidation: new(true)},
	})
	if err != nil {
		return errors.Wrap(err, "cannot create manager")
	}

	o := controller.Options{
		Logger:                  log,
		MaxConcurrentReconciles: 10,
		// The LockRevision package manager resolves the tag of a package
		// whose pull policy is Always this often. Match the resync period.
		PollInterval: 5 * time.Second,
		Features:     &feature.Flags{},
	}

	// Crossplane's beta features are on by default. These are the ones
	// the package manager and the controllers it relies on read.
	for _, f := range []feature.Flag{
		features.EnableBetaCustomToManagedResourceConversion,
	} {
		o.Features.Enable(f)
	}
	for _, f := range append(h.cfg.Set.Features, h.cfg.Features...) {
		o.Features.Enable(f)
	}

	fetcher, err := h.fetcher()
	if err != nil {
		return errors.Wrap(err, "cannot create package fetcher")
	}

	metaScheme, err := xpkg.BuildMetaScheme()
	if err != nil {
		return errors.Wrap(err, "cannot build package meta scheme")
	}

	objScheme, err := xpkg.BuildObjectScheme()
	if err != nil {
		return errors.Wrap(err, "cannot build package object scheme")
	}

	po := pkgcontroller.Options{
		Options:                          o,
		Client:                           xpkg.NewCachedClient(fetcher, parser.New(metaScheme, objScheme), xpkg.NewFsPackageCache("/cache", h.cache), xpkg.NewImageConfigStore(mgr.GetClient(), namespace), signature.NopValidator{}),
		Namespace:                        namespace,
		ServiceAccount:                   serviceAccount,
		PackageRuntime:                   pkgcontroller.NewActiveRuntime(pkgcontroller.WithDefaultPackageRuntime(cmp.Or(h.cfg.PackageRuntime, pkgcontroller.PackageRuntimeDeployment))),
		MaxConcurrentPackageEstablishers: 10,
		Versioner:                        fixedVersion(h.cfg.Version),
		ActivationDeadline:               cmp.Or(h.cfg.ActivationDeadline, DefaultActivationDeadline),
		ReadyFor:                         cmp.Or(h.cfg.ReadyFor, ReadyFor),
		MaxConcurrentHandoffs:            Handoffs,
	}

	if err := pkg.Setup(mgr, po); err != nil {
		return errors.Wrap(err, "cannot set up package manager")
	}

	// The package manager relies on these controllers. The MRD controller
	// creates the CRDs a provider's MRDs define, and hands their control to
	// the provider's revision. The activation policy controller activates
	// MRDs. The Composition and CompositionRevision controllers create the
	// FunctionRevisions Compositions reference by OCI reference.
	ao := apiextensionscontroller.Options{Options: o}
	for _, setup := range []func(ctrl.Manager, apiextensionscontroller.Options) error{
		managed.Setup,
		activationpolicy.Setup,
		composition.Setup,
		compositionrevision.Setup,
	} {
		if err := setup(mgr, ao); err != nil {
			return errors.Wrap(err, "cannot set up supporting controller")
		}
	}

	// The XRD controller creates the CRDs a Configuration's XRDs define. It
	// would start a controller for each kind of composite resource too; the
	// harness gives it an engine that starts nothing.
	dr := definition.NewReconciler(definition.NewClientApplicator(mgr.GetClient()), definition.WithLogger(log), definition.WithOptions(ao))
	if err := ctrl.NewControllerManagedBy(mgr).
		Named("defined/compositeresourcedefinition").
		For(&apiextensionsv1.CompositeResourceDefinition{}).
		Owns(&extv1.CustomResourceDefinition{}).
		WithOptions(o.ForControllerRuntime()).
		Complete(dr); err != nil {
		return errors.Wrap(err, "cannot set up supporting controller")
	}

	if h.cfg.RBAC {
		if err := h.setupRBAC(ctx, mgr, o); err != nil {
			return err
		}
	}

	mctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)

	go func() { done <- mgr.Start(mctx) }()

	h.stop = func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("controller manager stopped with an error: %v", err)
		}
	}

	return nil
}

// setupRBAC runs the RBAC manager's role controller, which creates the
// ClusterRoles a provider's ServiceAccount binds to.
func (h *Harness) setupRBAC(ctx context.Context, mgr ctrl.Manager, o controller.Options) error {
	if err := mgr.GetFieldIndexer().IndexField(ctx, grant.CRDMetadata(), grant.IndexOwnerUID, grant.OwnerUIDs); err != nil {
		return errors.Wrap(err, "cannot index CustomResourceDefinitions by owner")
	}
	ro := rbaccontroller.Options{Options: o, Namespace: namespace, LockRevisions: h.cfg.Set.LockRevisions}
	return errors.Wrap(roles.Setup(mgr, ro), "cannot set up the RBAC manager's role controller")
}

// Scheme returns a scheme with the types Crossplane's core uses.
func Scheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		appsv1.AddToScheme,
		rbacv1.AddToScheme,
		coordinationv1.AddToScheme,
		extv1.AddToScheme,
		admv1.AddToScheme,
		apis.AddToScheme,
	} {
		if err := add(s); err != nil {
			return nil, errors.Wrap(err, "cannot build scheme")
		}
	}
	return s, nil
}

// FixturesDir is the directory holding the harness's fixtures.
const FixturesDir = "testdata/registry"

// fixedVersion is a Crossplane version.
type fixedVersion string

var _ version.Operations = fixedVersion("")

func (v fixedVersion) GetVersionString() string { return string(v) }

func (v fixedVersion) GetSemVer() (*semver.Version, error) { return semver.NewVersion(string(v)) }

func (v fixedVersion) InConstraints(c string) (bool, error) {
	ver, err := v.GetSemVer()
	if err != nil {
		return false, err
	}

	cs, err := semver.NewConstraint(c)
	if err != nil {
		return false, err
	}

	return cs.Check(ver), nil
}

// testSink logs to a test's log.
type testSink struct {
	t      *testing.T
	name   string
	values []any
}

func (s *testSink) Init(logr.RuntimeInfo) {}
func (s *testSink) Enabled(int) bool      { return true }

func (s *testSink) Info(_ int, msg string, kv ...any) {
	s.t.Log(append([]any{fmt.Sprintf("[%s] %s", s.name, msg)}, append(s.values, kv...)...)...)
}

func (s *testSink) Error(err error, msg string, kv ...any) {
	s.Info(0, msg, append(kv, "error", err)...)
}

func (s *testSink) WithValues(kv ...any) logr.LogSink {
	return &testSink{t: s.t, name: s.name, values: append(append([]any{}, s.values...), kv...)}
}

func (s *testSink) WithName(name string) logr.LogSink {
	return &testSink{t: s.t, name: s.name + "/" + name, values: s.values}
}

func kubeletOptions(cfg Config, reg *Registry) []KubeletOption {
	if cfg.Pods {
		return []KubeletOption{WithPods(reg.Resolve)}
	}
	return nil
}
