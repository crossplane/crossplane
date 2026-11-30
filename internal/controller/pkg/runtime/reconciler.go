/*
Copyright 2020 The Crossplane Authors.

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

// Package runtime implements "Deployment" runtime for Crossplane packages.
package runtime

import (
	"context"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/revision"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/statusguard"
	"github.com/crossplane/crossplane/v2/internal/features"
)

const (
	reconcileTimeout = 3 * time.Minute
)

const (
	errGetPackageRevision = "cannot get package revision"
	errUpdateStatus       = "cannot update package revision status"

	errRuntimeConfig  = "cannot resolve deployment runtime config for package"
	errPreHook        = "pre establish runtime hook failed for package"
	errPostHook       = "post establish runtime hook failed for package"
	errDeactivateHook = "deactivation runtime hook failed for package"

	errNoRuntimeConfig          = "no deployment runtime config set"
	errGetRuntimeConfig         = "cannot get referenced deployment runtime config"
	errUnknownKindRuntimeConfig = "runtime config is set but is an unknown apiVersion and kind"
)

// Event reasons.
const (
	reasonImageConfig event.Reason = "FetchResolvedImageConfig"
	reasonSync        event.Reason = "SyncPackage"
	reasonDeactivate  event.Reason = "DeactivateRevision"
)

// ReconcilerOption is used to configure the Reconciler.
type ReconcilerOption func(*Reconciler)

// WithNewPackageRevisionWithRuntimeFn determines the type of package being reconciled.
func WithNewPackageRevisionWithRuntimeFn(f func() v1.PackageRevisionWithRuntime) ReconcilerOption {
	return func(r *Reconciler) {
		r.newPackageRevisionWithRuntime = f
	}
}

// WithLogger specifies how the Reconciler should log messages.
func WithLogger(log logging.Logger) ReconcilerOption {
	return func(r *Reconciler) {
		r.log = log
	}
}

// WithRecorder specifies how the Reconciler should record Kubernetes events.
func WithRecorder(er event.Recorder) ReconcilerOption {
	return func(r *Reconciler) {
		r.record = er
	}
}

// WithRuntimeHooks specifies how the Reconciler should perform preparations
// (pre- and post-establishment) and cleanup (deactivate) for package runtime.
// The hooks are only used when the package has a runtime and the runtime is
// configured as Deployment.
func WithRuntimeHooks(h Hooks) ReconcilerOption {
	return func(r *Reconciler) {
		r.runtimeHook = h
	}
}

// WithFeatureFlags specifies the feature flags to inject into the Reconciler.
func WithFeatureFlags(f *feature.Flags) ReconcilerOption {
	return func(r *Reconciler) {
		r.features = f
	}
}

// WithConfigStore specifies how the Reconciler should access image config store.
func WithConfigStore(c xpkg.ConfigStore) ReconcilerOption {
	return func(r *Reconciler) {
		r.pkgConfig = c
	}
}

// Reconciler reconciles packages.
type Reconciler struct {
	client      client.Client
	log         logging.Logger
	runtimeHook Hooks
	record      event.Recorder
	conditions  conditions.Manager
	features    *feature.Flags
	pkgConfig   xpkg.ConfigStore

	newPackageRevisionWithRuntime func() v1.PackageRevisionWithRuntime
}

// SetupProviderRevision adds a controller that reconciles ProviderRevisions.
func SetupProviderRevision(mgr ctrl.Manager, o controller.Options) error {
	name := "package-runtime/" + strings.ToLower(v1.ProviderRevisionGroupKind)
	nr := func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} }

	log := o.Logger.WithValues("controller", name)
	cb := ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.ProviderRevision{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		Watches(&v1beta1.ImageConfig{}, revision.EnqueuePackageRevisionsForImageConfig(mgr.GetClient(), &v1.ProviderRevisionList{}, log))

	if o.Features.Enabled(features.EnableBetaDeploymentRuntimeConfigs) {
		cb = cb.Watches(&v1beta1.DeploymentRuntimeConfig{}, EnqueuePackageRevisionsForRuntimeConfig(mgr.GetClient(), &v1.ProviderRevisionList{}, log))
	}

	// Watch MRDs so we can scale up a safe-start provider's runtime the moment
	// its first MRD becomes active, without waiting for the next scheduled sync.
	cb = cb.Watches(&extv1alpha1.ManagedResourceDefinition{}, EnqueueProviderRevisionsForMRDs(log), builder.WithPredicates(mrdActivated()))

	r := NewReconciler(mgr,
		WithNewPackageRevisionWithRuntimeFn(nr),
		WithLogger(log),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
		WithRuntimeHooks(NewProviderHooks(mgr.GetClient(), o.Namespace, o.ServiceAccount, NewDeletingDeploymentSelectorMigrator(mgr.GetClient(), log))),
		WithFeatureFlags(o.Features),
		WithConfigStore(xpkg.NewImageConfigStore(mgr.GetClient(), o.Namespace)),
	)

	return cb.WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(r))
}

// SetupFunctionRevision adds a controller that reconciles FunctionRevisions.
func SetupFunctionRevision(mgr ctrl.Manager, o controller.Options) error {
	name := "package-runtime/" + strings.ToLower(v1.FunctionRevisionGroupKind)
	nr := func() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} }

	log := o.Logger.WithValues("controller", name)
	cb := ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.FunctionRevision{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		Watches(&v1beta1.ImageConfig{}, revision.EnqueuePackageRevisionsForImageConfig(mgr.GetClient(), &v1.FunctionRevisionList{}, log))

	if o.Features.Enabled(features.EnableBetaDeploymentRuntimeConfigs) {
		cb = cb.Watches(&v1beta1.DeploymentRuntimeConfig{}, EnqueuePackageRevisionsForRuntimeConfig(mgr.GetClient(), &v1.FunctionRevisionList{}, log))
	}

	r := NewReconciler(mgr,
		WithNewPackageRevisionWithRuntimeFn(nr),
		WithLogger(log),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
		WithRuntimeHooks(NewFunctionHooks(mgr.GetClient(), o.Namespace, o.ServiceAccount)),
		WithFeatureFlags(o.Features),
		WithConfigStore(xpkg.NewImageConfigStore(mgr.GetClient(), o.Namespace)),
	)

	return cb.WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(r))
}

// NewReconciler creates a new package revision reconciler.
func NewReconciler(mgr manager.Manager, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:     mgr.GetClient(),
		log:        logging.NewNopLogger(),
		record:     event.NewNopRecorder(),
		conditions: conditions.ObservedGenerationPropagationManager{},
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

// Reconcile package revision.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()

	pr := r.newPackageRevisionWithRuntime()
	if err := r.client.Get(ctx, req.NamespacedName, pr); err != nil {
		// There's no need to requeue if we no longer exist. Otherwise
		// we'll be requeued implicitly because we return an error.
		log.Debug(errGetPackageRevision, "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), errGetPackageRevision)
	}

	status := r.conditions.For(pr)

	statusBefore := statusguard.Take(pr)

	log = log.WithValues(
		"uid", pr.GetUID(),
		"version", pr.GetResourceVersion(),
		"name", pr.GetName(),
	)

	// Check the pause annotation and return if it has the value "true"
	// after logging, publishing an event and updating the SYNC status condition
	if meta.IsPaused(pr) {
		log.Debug("Package revision is paused, skipping reconciliation")
		// Don't update conditions - other controllers manage Synced/ReconcilePaused conditions
		return reconcile.Result{}, nil
	}

	if meta.WasDeleted(pr) {
		log.Debug("Package revision is deleted, skipping reconciliation")
		return reconcile.Result{}, nil
	}

	// Resolve the deployment runtime config for the revision, if any. The
	// runtime hooks use it as the base of the objects they build.
	drc, err := r.runtimeConfig(ctx, pr)
	if err != nil {
		log.Debug(errRuntimeConfig, "error", err)
		err = errors.Wrap(err, errRuntimeConfig)
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))

		_ = r.client.Status().Update(ctx, pr)
		r.record.Event(pr, event.Warning(reasonSync, err))

		return reconcile.Result{}, err
	}

	// Deactivate revision if it is inactive.
	if pr.GetDesiredState() == v1.PackageRevisionInactive {
		if err := r.runtimeHook.Deactivate(ctx, pr, drc); err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{Requeue: true}, nil
			}

			err = errors.Wrap(err, errDeactivateHook)
			// A revision whose deactivation fails still has a runtime deployment
			// running, so it keeps serving requests it should have handed over.
			// Say so, rather than leaving the conditions it reported while it
			// was still the active revision.
			status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))

			_ = r.client.Status().Update(ctx, pr)
			r.record.Event(pr, event.Warning(reasonDeactivate, err))

			return reconcile.Result{}, err
		}

		status.MarkConditions(v1.RuntimeHealthy())

		return reconcile.Result{Requeue: false}, errors.Wrap(r.updateStatus(ctx, pr, statusBefore), errUpdateStatus)
	}

	// Run pre-establish hooks
	if err := r.runtimeHook.Pre(ctx, pr, drc); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errPreHook)
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))

		_ = r.client.Status().Update(ctx, pr)
		r.record.Event(pr, event.Warning(reasonSync, err))

		return reconcile.Result{}, err
	}

	// Wait for the package revision to be healthy before running the
	// post-establish hooks.
	if pr.GetCondition(v1.TypeRevisionHealthy).Status != corev1.ConditionTrue {
		log.Debug("Waiting for the package revision to be healthy before running post-establish hooks")
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage("Package revision is not healthy yet"))

		return reconcile.Result{}, errors.Wrap(r.updateStatus(ctx, pr, statusBefore), errUpdateStatus)
	}

	// Run post-establish hooks. Post will set the healthy condition if
	// appropriate; record the previous value so that we can report an event
	// when the condition transitions to true.
	wasHealthy := pr.GetCondition(v1.TypeRuntimeHealthy).Status
	if err := r.runtimeHook.Post(ctx, pr, drc); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errPostHook)
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))

		_ = r.client.Status().Update(ctx, pr)
		r.record.Event(pr, event.Warning(reasonSync, err))

		return reconcile.Result{}, err
	}

	if wasHealthy != corev1.ConditionTrue {
		// We don't want to spam the user with events if the package revision is
		// already healthy.
		r.record.Event(pr, event.Normal(reasonSync, "Successfully configured package revision"))
	}

	return reconcile.Result{Requeue: false}, errors.Wrap(r.updateStatus(ctx, pr, statusBefore), errUpdateStatus)
}

func (r *Reconciler) updateStatus(ctx context.Context, pr v1.PackageRevisionWithRuntime, before statusguard.Snapshot) error {
	if !before.Changed(pr) {
		return nil
	}

	return r.client.Status().Update(ctx, pr)
}

// runtimeConfig returns the DeploymentRuntimeConfig for the supplied revision.
// It returns nil if deployment runtime configs are disabled.
func (r *Reconciler) runtimeConfig(ctx context.Context, pwr v1.PackageRevisionWithRuntime) (*v1beta1.DeploymentRuntimeConfig, error) {
	if !r.features.Enabled(features.EnableBetaDeploymentRuntimeConfigs) {
		return nil, nil
	}

	drcRef := pwr.GetRuntimeConfigRef()
	if drcRef == nil {
		return nil, errors.New(errNoRuntimeConfig)
	}

	// Find any ImageConfigs that override the runtime config.
	configName, runtimeConfig, err := r.pkgConfig.RuntimeConfigFor(ctx, pwr.GetResolvedSource())
	if err != nil {
		err = errors.Wrapf(err, "failed to look up runtime ImageConfig for %s", pwr.GetResolvedSource())
		r.conditions.For(pwr).MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		r.record.Event(pwr, event.Warning(reasonImageConfig, err))

		return nil, err
	}

	if runtimeConfig != nil && runtimeConfig.ConfigReference != nil {
		drcRef = &v1.RuntimeConfigReference{
			APIVersion: runtimeConfig.ConfigReference.APIVersion,
			Kind:       runtimeConfig.ConfigReference.Kind,
			Name:       runtimeConfig.ConfigReference.Name,
		}

		pwr.SetAppliedImageConfigRefs(v1.ImageConfigRef{
			Name:   configName,
			Reason: v1.ImageConfigReasonRuntime,
		})
	} else {
		pwr.ClearAppliedImageConfigRef(v1.ImageConfigReasonRuntime)
	}

	if drcRef.Kind != nil && drcRef.APIVersion != nil &&
		(*drcRef.Kind != v1beta1.DeploymentRuntimeConfigKind && *drcRef.APIVersion != v1beta1.SchemeGroupVersion.String()) {
		return nil, errors.New(errUnknownKindRuntimeConfig)
	}

	drc := &v1beta1.DeploymentRuntimeConfig{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: drcRef.Name}, drc); err != nil {
		return nil, errors.Wrap(err, errGetRuntimeConfig)
	}

	return drc, nil
}
