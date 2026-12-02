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

// Package runtime runs package revisions' runtimes as Deployments. It's the
// only code in the LockRevision package manager that builds runtimes. It runs
// every active provider and function revision that a LockRevision locks, or
// whose package reference pins a digest. It stops every inactive revision's
// runtime.
package runtime

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/initializer"
	"github.com/crossplane/crossplane/v2/internal/ssa"
)

const (
	timeout = 2 * time.Minute

	// FieldOwner is the field manager the runtime controllers apply
	// runtime objects with. Crossplane's other package manager uses
	// another, so the first time we apply an object it created we take
	// over every field it set.
	FieldOwner = "pkg.crossplane.io/lock-revision-runtime"

	// How often to check on a runtime whose pods we wait for. Nothing
	// watches pods, so nothing tells us when they start or stop.
	podWait = 10 * time.Second
)

// Event reasons.
const (
	reasonRun  event.Reason = "RunRuntime"
	reasonStop event.Reason = "StopRuntime"
)

// An ImageConfigStore finds the ImageConfig that chooses the runtime config of
// a package.
type ImageConfigStore interface {
	// RuntimeConfigFor returns the name of the ImageConfig that chooses the
	// runtime config of the supplied image, and what it chooses, if any
	// ImageConfig does.
	RuntimeConfigFor(ctx context.Context, image string) (imageConfig string, rc *v1beta1.ImageRuntime, err error)
}

// A NopImageConfigStore finds no ImageConfigs.
type NopImageConfigStore struct{}

// RuntimeConfigFor returns no ImageConfig.
func (NopImageConfigStore) RuntimeConfigFor(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
	return "", nil, nil
}

// An Applier applies runtime objects.
type Applier interface {
	// Apply the supplied object, and update it with the applied object.
	Apply(ctx context.Context, o client.Object) error
}

// An ApplyFn is a function that satisfies Applier.
type ApplyFn func(ctx context.Context, o client.Object) error

// Apply the supplied object, and update it with the applied object.
func (fn ApplyFn) Apply(ctx context.Context, o client.Object) error {
	return fn(ctx, o)
}

// An APIApplier applies runtime objects with server-side apply, as FieldOwner.
type APIApplier struct {
	client   client.Client
	upgrader ssa.ManagedFieldsUpgrader
}

// An APIApplierOption configures an APIApplier.
type APIApplierOption func(a *APIApplier)

// WithManagedFieldsUpgrader specifies how the APIApplier takes over the
// fields of existing objects.
func WithManagedFieldsUpgrader(u ssa.ManagedFieldsUpgrader) APIApplierOption {
	return func(a *APIApplier) {
		a.upgrader = u
	}
}

// NewAPIApplier returns an Applier that applies runtime objects with
// server-side apply.
func NewAPIApplier(c client.Client, opts ...APIApplierOption) *APIApplier {
	a := &APIApplier{client: c, upgrader: ssa.NewPatchingManagedFieldsUpgrader(c, ssa.ExactMatch(FieldOwner))}
	for _, o := range opts {
		o(a)
	}
	return a
}

// Apply the supplied object, and update it with the applied object. It first
// takes over the fields of an existing object, so applying can remove fields
// another writer set, and demotes its controller to an owner. Server-side
// apply only removes owner references the applier owns, and the API server
// rejects an object with two controllers.
func (a *APIApplier) Apply(ctx context.Context, o client.Object) error {
	u, err := content.ToUnstructured(o)
	if err != nil {
		return errors.Wrapf(err, "cannot read %s %s", o.GetObjectKind().GroupVersionKind().Kind, o.GetName())
	}
	live, err := apply.Get(ctx, a.client, u)
	if resource.IgnoreNotFound(err) != nil {
		return errors.Wrapf(err, "cannot get %s %s", u.GetKind(), u.GetName())
	}
	if err == nil {
		if err := a.upgrader.Upgrade(ctx, live); err != nil {
			return errors.Wrapf(err, "cannot take over the fields of %s %s", u.GetKind(), u.GetName())
		}
		if err := apply.Demote(ctx, a.client, live, metav1.GetControllerOf(o)); err != nil {
			return err
		}
	}
	//nolint:staticcheck // Applying with client.Apply needs typed apply configurations, which Crossplane's APIs don't have.
	if err := a.client.Patch(ctx, u, client.Apply, client.FieldOwner(FieldOwner), client.ForceOwnership); err != nil {
		return errors.Wrapf(err, "cannot apply %s %s", u.GetKind(), u.GetName())
	}
	return errors.Wrapf(runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, o), "cannot read applied %s %s", u.GetKind(), u.GetName())
}

// A ReconcilerOption configures a Reconciler.
type ReconcilerOption func(*Reconciler)

// WithLogger specifies how the Reconciler logs.
func WithLogger(l logging.Logger) ReconcilerOption {
	return func(r *Reconciler) {
		r.log = l
	}
}

// WithRecorder specifies how the Reconciler records events.
func WithRecorder(er event.Recorder) ReconcilerOption {
	return func(r *Reconciler) {
		r.record = er
	}
}

// WithPodReader specifies how the Reconciler reads a runtime's pods. Reading
// them through a cache would cache every pod in the cluster.
func WithPodReader(pods client.Reader) ReconcilerOption {
	return func(r *Reconciler) {
		r.pods = pods
	}
}

// WithImageConfigStore specifies where the Reconciler finds ImageConfigs.
func WithImageConfigStore(cs ImageConfigStore) ReconcilerOption {
	return func(r *Reconciler) {
		r.config = cs
	}
}

// WithApplier specifies how the Reconciler applies runtime objects.
func WithApplier(a Applier) ReconcilerOption {
	return func(r *Reconciler) {
		r.apply = a
	}
}

// WithNamespace specifies the namespace runtimes run in.
func WithNamespace(n string) ReconcilerOption {
	return func(r *Reconciler) {
		r.namespace = n
	}
}

// WithServiceAccount specifies Crossplane's ServiceAccount. Runtimes pull
// images with its pull secrets.
func WithServiceAccount(sa string) ReconcilerOption {
	return func(r *Reconciler) {
		r.serviceAccount = sa
	}
}

// A Reconciler runs or stops the runtimes of package revisions of one kind.
type Reconciler struct {
	client client.Client
	newRev func() v1.PackageRevisionWithRuntime

	pods   client.Reader
	config ImageConfigStore
	apply  Applier

	namespace      string
	serviceAccount string

	conditions conditions.Manager
	log        logging.Logger
	record     event.Recorder
}

// NewReconciler returns a Reconciler of the kind of package revision newRev
// returns.
func NewReconciler(c client.Client, newRev func() v1.PackageRevisionWithRuntime, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:         c,
		newRev:         newRev,
		pods:           c,
		config:         NopImageConfigStore{},
		apply:          NewAPIApplier(c),
		namespace:      "crossplane-system",
		serviceAccount: "crossplane",
		conditions:     conditions.ObservedGenerationPropagationManager{},
		log:            logging.NewNopLogger(),
		record:         event.NewNopRecorder(),
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Reconcile a package revision's runtime. A write that conflicts means we read
// a stale object, so we try again rather than report the runtime unhealthy.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit // Reconcilers are complex.
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rev := r.newRev()
	if err := r.client.Get(ctx, req.NamespacedName, rev); err != nil {
		log.Debug("Cannot get package revision", "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get package revision")
	}

	// Kubernetes garbage collects a deleted revision's runtime.
	if meta.IsPaused(rev) || meta.WasDeleted(rev) {
		return reconcile.Result{}, nil
	}

	log = log.WithValues("uid", rev.GetUID(), "version", rev.GetResourceVersion(), "name", rev.GetName())
	status := r.conditions.For(rev)
	NameSecrets(rev)

	// A runtime config decides the names of a runtime's objects, so we need
	// it to stop a runtime too.
	rc, err := DeploymentRuntimeConfig(ctx, r.client, r.config, rev)
	inactive := rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive

	if inactive {
		// We still want to stop the runtime if we can't get its runtime
		// config. Without it we look for its objects by their default
		// names.
		if err != nil {
			log.Debug("Cannot get runtime config of inactive revision", "error", err)
			rc = &v1beta1.DeploymentRuntimeConfig{}
		}

		stopped, err := Stop(ctx, r.client, r.pods, rev, rc, r.namespace)
		if err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{}, err
			}
			err = errors.Wrap(err, "cannot stop runtime")
			status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
			r.record.Event(rev, event.Warning(reasonStop, err))
			_ = ApplyStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
		if !stopped {
			// Deleting a runtime's Deployment doesn't delete its pods
			// right away. Until they're gone the runtime's health is
			// whatever it was.
			log.Debug("Waiting for runtime to stop")
			if err := ApplyStatus(ctx, r.client, rev); err != nil {
				return reconcile.Result{}, err
			}
			return reconcile.Result{RequeueAfter: podWait}, nil
		}
		status.MarkConditions(v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped"))
		return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
	}

	if err != nil {
		err = errors.Wrap(err, "cannot get runtime config")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonRun, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	// The revision controller records where the package comes from after
	// ImageConfig rewriting. Its status changing reconciles us again.
	if rev.GetPackageRevisionStatus().ResolvedPackage == "" {
		log.Debug("Waiting for the revision controller to resolve the package")
		status.MarkConditions(v1.RuntimeUnknownHealth().WithMessage("Waiting for the revision to resolve its package"))
		return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
	}

	lrs := &v1alpha1.LockRevisionList{}
	if err := r.client.List(ctx, lrs); err != nil {
		err = errors.Wrap(err, "cannot list LockRevisions")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonRun, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	// We never run a tag, which could move. We leave any runtime another
	// package manager started alone until a LockRevision pins a digest. A
	// LockRevision being created reconciles us again.
	digest := history.Digest(lrs.Items, rev)
	if digest == "" {
		log.Debug("Waiting for a LockRevision to pin the revision to a digest")
		status.MarkConditions(v1.RuntimeUnknownHealth().WithMessage("Waiting for a LockRevision to pin the revision to a digest"))
		return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
	}

	img, err := Image(rev, digest)
	if err != nil {
		err = errors.Wrap(err, "cannot determine runtime image")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonRun, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	// A runtime's ServiceAccount pulls images with Crossplane's pull
	// secrets. Its Deployment pulls them with the one an ImageConfig sets.
	core := &corev1.ServiceAccount{}
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: r.namespace, Name: r.serviceAccount}, core); err != nil {
		err = errors.Wrap(err, "cannot get Crossplane's ServiceAccount")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonRun, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}
	pullSecrets, err := ImageConfigPullSecrets(ctx, r.client, rev)
	if err != nil {
		err = errors.Wrap(err, "cannot get the pull secret ImageConfig sets")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonRun, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	sa := deployment.ServiceAccount(rev, rc, r.namespace, core.ImagePullSecrets)
	var d *appsv1.Deployment
	awaiting := false
	switch rev.(type) {
	case *v1.ProviderRevision:
		// A provider that can start safely runs nothing until one of its
		// MRDs is active.
		if awaiting, err = AwaitingActivation(ctx, r.client, rev); err != nil {
			err = errors.Wrap(err, "cannot determine whether runtime awaits activation")
			status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
			r.record.Event(rev, event.Warning(reasonRun, err))
			_ = ApplyStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
		d = deployment.ProviderDeployment(rev, rc, r.namespace, sa.Name, img, pullSecrets, awaiting)
	case *v1.FunctionRevision:
		// Each function revision has its own Service and TLS server
		// certificate. A provider's belong to the provider.
		svc := deployment.FunctionService(rev, rc, r.namespace)
		if err := r.apply.Apply(ctx, svc); err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{}, err
			}
			err = errors.Wrap(err, "cannot apply function Service")
			status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
			r.record.Event(rev, event.Warning(reasonRun, err))
			_ = ApplyStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
		owner := []metav1.OwnerReference{meta.AsController(meta.TypedReferenceTo(rev, rev.GetObjectKind().GroupVersionKind()))}
		if err := initializer.NewTLSCertificateGenerator(r.namespace, initializer.RootCACertSecretName,
			initializer.TLSCertificateGeneratorWithServerSecretName(deployment.TLSServerSecret(rev, r.namespace).GetName(), initializer.DNSNamesForService(svc.Name, svc.Namespace)),
			initializer.TLSCertificateGeneratorWithOwner(owner)).Run(ctx, r.client); err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{}, err
			}
			err = errors.Wrap(err, "cannot generate function TLS certificates")
			status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
			r.record.Event(rev, event.Warning(reasonRun, err))
			_ = ApplyStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
		SetEndpoint(rev, svc)
		d = deployment.FunctionDeployment(rev, rc, r.namespace, sa.Name, img, pullSecrets)
	}

	// A DeploymentRuntimeConfig can name a ServiceAccount a user manages
	// instead.
	if sa.Name == d.Spec.Template.Spec.ServiceAccountName {
		if err := ApplyServiceAccount(ctx, r.client, rev, sa); err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{}, err
			}
			err = errors.Wrap(err, "cannot apply runtime ServiceAccount")
			status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
			r.record.Event(rev, event.Warning(reasonRun, err))
			_ = ApplyStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
	}

	if err := r.apply.Apply(ctx, d); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{}, err
		}
		err = errors.Wrap(err, "cannot apply runtime Deployment")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonRun, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	available, msg := Available(d)
	switch {
	case available && awaiting:
		status.MarkConditions(v1.RuntimeHealthy(), v1.RuntimeAwaitingActivation().WithMessage("Package runtime is scaled to zero; awaiting the first ManagedResourceDefinition to be activated"))
		return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
	case available:
		status.MarkConditions(v1.RuntimeHealthy(), v1.RuntimeActive())
		return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
	}

	// A provider that can hand off safely reports ready only once it takes
	// over from the old revision's runtime, so its Deployment isn't
	// available until then. It's on standby once its pods have started.
	standby, err := Standby(ctx, r.pods, rev, d)
	if err != nil {
		err = errors.Wrap(err, "cannot determine whether runtime is on standby")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonRun, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}
	if standby {
		status.MarkConditions(v1.RuntimeStandby().WithMessage("The runtime has started, and waits to take over"))
	} else {
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(msg))
	}

	// Watching the Deployment tells us when it becomes available, but not
	// when its pods start, so we check on it again.
	log.Debug("Waiting for runtime to become available", "standby", standby)
	if err := ApplyStatus(ctx, r.client, rev); err != nil {
		return reconcile.Result{}, err
	}
	return reconcile.Result{RequeueAfter: podWait}, nil
}

// ConfigName returns the name of the DeploymentRuntimeConfig a package's
// runtime uses, and of the ImageConfig that selects it, if any. An ImageConfig
// that matches the resolved package overrides the runtime config the package
// references.
func ConfigName(ctx context.Context, cs ImageConfigStore, ref *v1.RuntimeConfigReference, resolved string) (name, imageConfig string, err error) {
	name = "default"
	if ref != nil && ref.Name != "" {
		name = ref.Name
	}
	if resolved == "" {
		return name, "", nil
	}
	cfg, ic, err := cs.RuntimeConfigFor(ctx, resolved)
	if err != nil {
		return "", "", errors.Wrapf(err, "cannot look up the runtime ImageConfig for %s", resolved)
	}
	if ic == nil || ic.ConfigReference == nil {
		return name, "", nil
	}
	return ic.ConfigReference.Name, cfg, nil
}

// DeploymentRuntimeConfig returns the DeploymentRuntimeConfig a revision's
// runtime uses. The revision controller records the ImageConfig that chose
// it, if any.
func DeploymentRuntimeConfig(ctx context.Context, c client.Reader, cs ImageConfigStore, rev v1.PackageRevisionWithRuntime) (*v1beta1.DeploymentRuntimeConfig, error) {
	name, _, err := ConfigName(ctx, cs, rev.GetPackageRevisionRuntimeSpec().RuntimeConfigReference, rev.GetPackageRevisionStatus().ResolvedPackage)
	if err != nil {
		return nil, err
	}
	rc := &v1beta1.DeploymentRuntimeConfig{}
	return rc, errors.Wrapf(c.Get(ctx, types.NamespacedName{Name: name}, rc), "cannot get DeploymentRuntimeConfig %s", name)
}

// NameSecrets records the names of the Secrets that hold a revision's TLS
// certificates. A provider's are its package's, which every revision of the
// provider shares. A function's are its revision's own.
func NameSecrets(rev v1.PackageRevisionWithRuntime) {
	spec, st := rev.GetPackageRevisionRuntimeSpec(), rev.GetPackageRevisionRuntimeStatus()
	base := rev.GetName()
	if _, ok := rev.(*v1.ProviderRevision); ok {
		base = rev.GetLabels()[v1.LabelParentPackage]
		st.TLSClientSecretName = v1.GetSecretNameWithSuffix(base, v1.TLSClientSecretNameSuffix)
		if spec.TLSClientSecretName != nil {
			st.TLSClientSecretName = spec.TLSClientSecretName
		}
	}
	st.TLSServerSecretName = v1.GetSecretNameWithSuffix(base, v1.TLSServerSecretNameSuffix)
	if spec.TLSServerSecretName != nil {
		st.TLSServerSecretName = spec.TLSServerSecretName
	}
}

// SetEndpoint records the endpoint composite resources call a function
// revision's runtime at, behind the supplied Service.
func SetEndpoint(rev v1.PackageRevisionWithRuntime, svc *corev1.Service) {
	if fr, ok := rev.(*v1.FunctionRevision); ok {
		fr.Status.Endpoint = fmt.Sprintf(deployment.ServiceEndpointFmt, svc.Name, svc.Namespace, deployment.GRPCPort)
	}
}

// Image returns the image a revision's runtime runs: the supplied digest of
// its package, at the location ImageConfigs rewrite the package to.
func Image(rev v1.PackageRevisionWithRuntime, digest string) (string, error) {
	src, _, err := plan.ParseRef(rev.GetPackageRevisionStatus().ResolvedPackage)
	if err != nil {
		return "", errors.Wrap(err, "cannot parse the revision's resolved package")
	}
	_, ver, err := plan.ParseRef(rev.GetPackageRevisionSpec().Package)
	if err != nil {
		return "", errors.Wrap(err, "cannot parse the revision's package")
	}
	if ver == digest {
		return plan.Ref(src, ver), nil
	}
	return plan.Ref(src, ver) + "@" + digest, nil
}

// ImageConfigPullSecrets returns the pull secret the ImageConfig the revision
// controller applied gave the revision, if any.
func ImageConfigPullSecrets(ctx context.Context, c client.Reader, rev v1.PackageRevisionWithRuntime) ([]string, error) {
	for _, icr := range rev.GetPackageRevisionStatus().AppliedImageConfigRefs {
		if icr.Reason != v1.ImageConfigReasonSetPullSecret {
			continue
		}
		ic := &v1beta1.ImageConfig{}
		if err := c.Get(ctx, types.NamespacedName{Name: icr.Name}, ic); err != nil {
			return nil, errors.Wrapf(err, "cannot get ImageConfig %s", icr.Name)
		}
		if ic.Spec.Registry == nil || ic.Spec.Registry.Authentication == nil || ic.Spec.Registry.Authentication.PullSecretRef.Name == "" {
			return nil, nil
		}
		return []string{ic.Spec.Registry.Authentication.PullSecretRef.Name}, nil
	}
	return nil, nil
}

// AwaitingActivation returns true if a provider with the safe-start capability
// installs MRDs, none of which is active, and its runtime has never been
// active. Its runtime is scaled to zero until one is.
func AwaitingActivation(ctx context.Context, c client.Reader, rev v1.PackageRevisionWithRuntime) (bool, error) {
	if !pkgmetav1.CapabilitiesContainFuzzyMatch(rev.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeStart) {
		return false, nil
	}
	if rev.GetCondition(v1.TypeRuntimeActive).Reason == v1.ReasonActiveRuntime {
		return false, nil
	}
	mrds := &extv1alpha1.ManagedResourceDefinitionList{}
	if err := c.List(ctx, mrds); err != nil {
		return false, errors.Wrap(err, "cannot list ManagedResourceDefinitions")
	}
	owned := false
	for i := range mrds.Items {
		if !metav1.IsControlledBy(&mrds.Items[i], rev) {
			continue
		}
		owned = true
		if mrds.Items[i].Spec.State.IsActive() {
			return false, nil
		}
	}
	return owned, nil
}

// Available returns true if a runtime's Deployment is available at its current
// generation, and otherwise a message saying why it isn't.
func Available(d *appsv1.Deployment) (bool, string) {
	for _, c := range d.Status.Conditions {
		if c.Type != appsv1.DeploymentAvailable {
			continue
		}
		if c.Status == corev1.ConditionTrue && d.Status.ObservedGeneration >= d.Generation {
			return true, ""
		}
		return false, fmt.Sprintf("Deployment %s is unavailable: %s", d.GetName(), c.Message)
	}
	return false, fmt.Sprintf("Deployment %s has no Available condition yet", d.GetName())
}

// Standby returns true if a provider revision with the SafeHandoff capability
// has started its runtime's pods. A pod has started once it's running: it's
// scheduled, and every one of its containers has started. A pod that's being
// deleted, or that has terminated, like an evicted pod, doesn't count.
func Standby(ctx context.Context, pods client.Reader, rev v1.PackageRevisionWithRuntime, d *appsv1.Deployment) (bool, error) {
	if !pkgmetav1.CapabilitiesContainFuzzyMatch(rev.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeHandoff) {
		return false, nil
	}
	l := &corev1.PodList{}
	if err := pods.List(ctx, l, client.InNamespace(d.GetNamespace()), client.MatchingLabels(d.Spec.Selector.MatchLabels)); err != nil {
		return false, errors.Wrap(err, "cannot list runtime pods")
	}
	started := 0
	for _, p := range l.Items {
		if meta.WasDeleted(&p) || p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
			continue
		}
		// A pending pod, for example one the scheduler hasn't placed,
		// has no container statuses.
		if p.Status.Phase != corev1.PodRunning || len(p.Status.ContainerStatuses) < len(p.Spec.Containers) {
			return false, nil
		}
		for _, cs := range p.Status.ContainerStatuses {
			if cs.State.Running == nil {
				return false, nil
			}
		}
		started++
	}
	return started > 0, nil
}

// Stop deletes an inactive revision's runtime, and returns true once its pods
// are gone. A function revision's own Service and TLS Secret go too.
func Stop(ctx context.Context, c client.Client, pods client.Reader, rev v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig, namespace string) (bool, error) {
	sa := deployment.ServiceAccount(rev, rc, namespace, nil)
	var d *appsv1.Deployment
	objs := []client.Object{}
	switch rev.(type) {
	case *v1.ProviderRevision:
		d = deployment.ProviderDeployment(rev, rc, namespace, sa.Name, "", nil, false)
		objs = append(objs, d)
	case *v1.FunctionRevision:
		d = deployment.FunctionDeployment(rev, rc, namespace, sa.Name, "", nil)
		objs = append(objs, d, deployment.FunctionService(rev, rc, namespace), deployment.TLSServerSecret(rev, namespace))
	}
	selector := d.Spec.Selector.MatchLabels

	gone := true
	for _, o := range objs {
		kind := o.GetObjectKind().GroupVersionKind().Kind
		err := c.Get(ctx, types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}, o)
		if kerrors.IsNotFound(err) || (err == nil && !metav1.IsControlledBy(o, rev)) {
			continue
		}
		if err != nil {
			return false, errors.Wrapf(err, "cannot get %s %s", kind, o.GetName())
		}
		gone = false
		if err := c.Delete(ctx, o, client.Preconditions{UID: new(o.GetUID())}); resource.IgnoreNotFound(err) != nil {
			return false, errors.Wrapf(err, "cannot delete %s %s", kind, o.GetName())
		}
	}
	if !gone {
		return false, nil
	}

	// Pods only run while their Deployment exists, so once we've seen them
	// gone at this generation we needn't list them again.
	if h := rev.GetCondition(v1.TypeRuntimeHealthy); h.Reason == v1.ReasonRuntimeStopped && h.ObservedGeneration == rev.GetGeneration() {
		return true, nil
	}

	// Deleting a Deployment doesn't wait for its pods.
	l := &corev1.PodList{}
	if err := pods.List(ctx, l, client.InNamespace(namespace), client.MatchingLabels(selector)); err != nil {
		return false, errors.Wrap(err, "cannot list runtime pods")
	}
	return len(l.Items) == 0, nil
}

// ApplyServiceAccount applies a revision's ServiceAccount. A ServiceAccount
// named after the revision is controlled by it. One a DeploymentRuntimeConfig
// names may be shared by several revisions, so each revision owns it, but none
// controls it. The ServiceAccount keeps the labels, annotations, owners, and
// pull secrets other controllers add.
func ApplyServiceAccount(ctx context.Context, c client.Client, rev v1.PackageRevisionWithRuntime, sa *corev1.ServiceAccount) error {
	if sa.GetName() != rev.GetName() {
		sa.SetOwnerReferences([]metav1.OwnerReference{meta.AsOwner(meta.TypedReferenceTo(rev, rev.GetObjectKind().GroupVersionKind()))})
	}
	live := &corev1.ServiceAccount{}
	err := c.Get(ctx, types.NamespacedName{Namespace: sa.GetNamespace(), Name: sa.GetName()}, live)
	if kerrors.IsNotFound(err) {
		return errors.Wrap(c.Create(ctx, sa, client.FieldOwner(FieldOwner)), "cannot create ServiceAccount")
	}
	if err != nil {
		return errors.Wrap(err, "cannot get ServiceAccount")
	}

	want := live.DeepCopy()
	if want.Labels == nil && len(sa.Labels) > 0 {
		want.Labels = map[string]string{}
	}
	maps.Copy(want.Labels, sa.Labels)
	if want.Annotations == nil && len(sa.Annotations) > 0 {
		want.Annotations = map[string]string{}
	}
	maps.Copy(want.Annotations, sa.Annotations)
	for _, s := range sa.ImagePullSecrets {
		if !slices.Contains(want.ImagePullSecrets, s) {
			want.ImagePullSecrets = append(want.ImagePullSecrets, s)
		}
	}
	for _, ref := range sa.GetOwnerReferences() {
		if !slices.ContainsFunc(want.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == ref.UID }) {
			want.OwnerReferences = append(want.OwnerReferences, ref)
		}
	}
	if equality.Semantic.DeepEqual(live, want) {
		return nil
	}
	return errors.Wrap(c.Update(ctx, want, client.FieldOwner(FieldOwner)), "cannot update ServiceAccount")
}

// runtimeStatus is the part of a package revision's status the runtime
// controller owns. The revision controller owns the rest.
type runtimeStatus struct {
	xpv2.ConditionedStatus          `json:",inline"`
	v1.PackageRevisionRuntimeStatus `json:",inline"`

	// Endpoint of a function revision's runtime.
	Endpoint string `json:"endpoint,omitempty"`
}

// ApplyStatus applies the parts of a revision's status the runtime controller
// owns: its RuntimeHealthy and RuntimeActive conditions, the names of its TLS
// Secrets, and a function revision's endpoint. The revision controller applies
// the rest of its status, so each field has one writer.
//
// Applying removes any field we own that we leave out, so a status built from
// a stale read of the revision would remove what we wrote since. Applying at
// the resourceVersion we read makes a stale read conflict instead.
func ApplyStatus(ctx context.Context, c client.Client, rev v1.PackageRevisionWithRuntime) error {
	gvk, err := apiutil.GVKForObject(rev, c.Scheme())
	if err != nil {
		return errors.Wrap(err, "cannot determine the kind of package revision")
	}
	s := runtimeStatus{PackageRevisionRuntimeStatus: *rev.GetPackageRevisionRuntimeStatus()}
	for _, t := range []xpv2.ConditionType{v1.TypeRuntimeHealthy, v1.TypeRuntimeActive} {
		if cd := rev.GetCondition(t); cd.Reason != "" {
			s.Conditions = append(s.Conditions, cd)
		}
	}
	if fr, ok := rev.(*v1.FunctionRevision); ok {
		s.Endpoint = fr.Status.Endpoint
	}
	st, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&s)
	if err != nil {
		return errors.Wrap(err, "cannot read runtime status")
	}
	u := &unstructured.Unstructured{Object: map[string]any{"status": st}}
	u.SetGroupVersionKind(gvk)
	u.SetName(rev.GetName())
	u.SetResourceVersion(rev.GetResourceVersion())

	//nolint:staticcheck // Applying with client.Apply needs typed apply configurations, which Crossplane's APIs don't have.
	err = c.Status().Patch(ctx, u, client.Apply, client.FieldOwner(FieldOwner), client.ForceOwnership)
	return errors.Wrap(resource.IgnoreNotFound(err), "cannot apply package revision status")
}
