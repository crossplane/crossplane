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

// Package manager implements the Crossplane Package controllers.
package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
)

const (
	reconcileTimeout = 1 * time.Minute

	// pullWait is the time after which the package manager will check for
	// updated content for the given package reference. This behavior is only
	// enabled when the packagePullPolicy is Always.
	pullWait = 1 * time.Minute

	reconcilePausedMsg = "Reconciliation (including deletion) is paused via the pause annotation"
)

func pullBasedRequeue(p *corev1.PullPolicy) reconcile.Result {
	if p != nil && *p == corev1.PullAlways {
		return reconcile.Result{RequeueAfter: pullWait}
	}

	return reconcile.Result{}
}

const (
	errGetPackage           = "cannot get package"
	errListRevisions        = "cannot list revisions for package"
	errUnpack               = "cannot unpack package"
	errApplyPackageRevision = "cannot apply package revision"
	errGCPackageRevision    = "cannot garbage collect old package revision"

	errUpdateStatus                  = "cannot update package status"
	errUpdateInactivePackageRevision = "cannot update inactive package revision"
)

// Event reasons.
const (
	reasonList               event.Reason = "ListRevision"
	reasonUnpack             event.Reason = "UnpackPackage"
	reasonTransitionRevision event.Reason = "TransitionRevision"
	reasonGarbageCollect     event.Reason = "GarbageCollect"
	reasonInstall            event.Reason = "InstallPackageRevision"
	reasonPaused             event.Reason = "ReconciliationPaused"
)

// ReconcilerOption is used to configure the Reconciler.
type ReconcilerOption func(*Reconciler)

// WithNewPackageFn determines the type of package being reconciled.
func WithNewPackageFn(f func() v1.Package) ReconcilerOption {
	return func(r *Reconciler) {
		r.newPackage = f
	}
}

// packageRevisionID returns the revision identifier used to derive a PackageRevision name.
func packageRevisionID(digest string, generation int64) string {
	h := sha256.Sum256([]byte(digest + "|" + strconv.FormatInt(generation, 10)))
	return hex.EncodeToString(h[:])
}

// WithNewPackageRevisionFn determines the type of package being reconciled.
func WithNewPackageRevisionFn(f func() v1.PackageRevision) ReconcilerOption {
	return func(r *Reconciler) {
		r.newPackageRevision = f
	}
}

// WithNewPackageRevisionListFn determines the type of package being reconciled.
func WithNewPackageRevisionListFn(f func() v1.PackageRevisionList) ReconcilerOption {
	return func(r *Reconciler) {
		r.newPackageRevisionList = f
	}
}

// WithClient specifies the package client to use.
func WithClient(c xpkg.Client) ReconcilerOption {
	return func(r *Reconciler) {
		r.pkg = c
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

// WithSetRevisionRuntimeSpecFunc configures how the reconciler sets runtime
// fields in package revisions.
func WithSetRevisionRuntimeSpecFunc(fn func(p v1.Package, pr v1.PackageRevision)) ReconcilerOption {
	return func(r *Reconciler) {
		r.setPackageRuntimeManagedFields = fn
	}
}

// Reconciler reconciles packages.
type Reconciler struct {
	kube       resource.ClientApplicator
	pkg        xpkg.Client
	log        logging.Logger
	record     event.Recorder
	conditions conditions.Manager

	setPackageRuntimeManagedFields func(p v1.Package, pr v1.PackageRevision)

	newPackage             func() v1.Package
	newPackageRevision     func() v1.PackageRevision
	newPackageRevisionList func() v1.PackageRevisionList
}

// SetupProvider adds a controller that reconciles Providers.
func SetupProvider(mgr ctrl.Manager, o controller.Options) error {
	name := "packages/" + strings.ToLower(v1.ProviderGroupKind)
	np := func() v1.Package { return &v1.Provider{} }
	nr := func() v1.PackageRevision { return &v1.ProviderRevision{} }
	nrl := func() v1.PackageRevisionList { return &v1.ProviderRevisionList{} }

	log := o.Logger.WithValues("controller", name)
	opts := []ReconcilerOption{
		WithNewPackageFn(np),
		WithNewPackageRevisionFn(nr),
		WithNewPackageRevisionListFn(nrl),
		WithClient(o.Client),
		WithLogger(log),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
	}

	if o.PackageRuntime.For(v1.ProviderKind) == controller.PackageRuntimeDeployment {
		opts = append(opts, WithSetRevisionRuntimeSpecFunc(func(p v1.Package, pr v1.PackageRevision) {
			pwr, pwok := p.(v1.PackageWithRuntime)
			prwr, prok := pr.(v1.PackageRevisionWithRuntime)
			if pwok && prok {
				prwr.SetRuntimeConfigRef(pwr.GetRuntimeConfigRef())
				prwr.SetTLSServerSecretName(v1.GetSecretNameWithSuffix(p.GetName(), v1.TLSServerSecretNameSuffix))
				prwr.SetTLSClientSecretName(v1.GetSecretNameWithSuffix(p.GetName(), v1.TLSClientSecretNameSuffix))
			}
		}))
	}

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.Provider{}).
		Owns(&v1.ProviderRevision{}).
		Watches(&v1beta1.ImageConfig{}, EnqueuePackagesForImageConfig(mgr.GetClient(), &v1.ProviderList{}, log)).
		WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(NewReconciler(mgr, opts...)))
}

// SetupConfiguration adds a controller that reconciles Configurations.
func SetupConfiguration(mgr ctrl.Manager, o controller.Options) error {
	name := "packages/" + strings.ToLower(v1.ConfigurationGroupKind)
	np := func() v1.Package { return &v1.Configuration{} }
	nr := func() v1.PackageRevision { return &v1.ConfigurationRevision{} }
	nrl := func() v1.PackageRevisionList { return &v1.ConfigurationRevisionList{} }

	log := o.Logger.WithValues("controller", name)
	r := NewReconciler(mgr,
		WithNewPackageFn(np),
		WithNewPackageRevisionFn(nr),
		WithNewPackageRevisionListFn(nrl),
		WithClient(o.Client),
		WithLogger(log),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
	)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.Configuration{}).
		Owns(&v1.ConfigurationRevision{}).
		Watches(&v1beta1.ImageConfig{}, EnqueuePackagesForImageConfig(mgr.GetClient(), &v1.ConfigurationList{}, log)).
		WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(r))
}

// SetupFunction adds a controller that reconciles Functions.
func SetupFunction(mgr ctrl.Manager, o controller.Options) error {
	name := "packages/" + strings.ToLower(v1.FunctionGroupKind)
	np := func() v1.Package { return &v1.Function{} }
	nr := func() v1.PackageRevision { return &v1.FunctionRevision{} }
	nrl := func() v1.PackageRevisionList { return &v1.FunctionRevisionList{} }

	log := o.Logger.WithValues("controller", name)
	opts := []ReconcilerOption{
		WithNewPackageFn(np),
		WithNewPackageRevisionFn(nr),
		WithNewPackageRevisionListFn(nrl),
		WithClient(o.Client),
		WithLogger(log),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
	}

	if o.PackageRuntime.For(v1.FunctionKind) == controller.PackageRuntimeDeployment {
		opts = append(opts, WithSetRevisionRuntimeSpecFunc(func(p v1.Package, pr v1.PackageRevision) {
			pwr, pwok := p.(v1.PackageWithRuntime)
			prwr, prok := pr.(v1.PackageRevisionWithRuntime)
			if pwok && prok {
				prwr.SetRuntimeConfigRef(pwr.GetRuntimeConfigRef())
				prwr.SetTLSServerSecretName(v1.GetSecretNameWithSuffix(pr.GetName(), v1.TLSServerSecretNameSuffix))
				// Functions don't have a client certificate, so the client
				// certificate name is intentionally unset.
			}
		}))
	}

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.Function{}).
		Owns(&v1.FunctionRevision{}).
		// Owns only matches revisions the Function controls, so we also watch
		// revisions by their parent package label in order to catch external
		// revisions, which the Function doesn't own.
		Watches(&v1.FunctionRevision{}, EnqueueParentPackageForRevision(log)).
		Watches(&v1beta1.ImageConfig{}, EnqueuePackagesForImageConfig(mgr.GetClient(), &v1.FunctionList{}, log)).
		WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(NewReconciler(mgr, opts...)))
}

// NewReconciler creates a new package reconciler.
func NewReconciler(mgr ctrl.Manager, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		kube: resource.ClientApplicator{
			Client:     mgr.GetClient(),
			Applicator: resource.NewAPIPatchingApplicator(mgr.GetClient()),
		},
		log:        logging.NewNopLogger(),
		record:     event.NewNopRecorder(),
		conditions: conditions.ObservedGenerationPropagationManager{},
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

// Reconcile package.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit // Reconcilers are complex. Be wary of adding more.
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()

	p := r.newPackage()
	if err := r.kube.Get(ctx, req.NamespacedName, p); err != nil {
		// There's no need to requeue if we no longer exist. Otherwise
		// we'll be requeued implicitly because we return an error.
		log.Debug(errGetPackage, "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), errGetPackage)
	}

	status := r.conditions.For(p)

	// Check the pause annotation and return if it has the value "true"
	// after logging, publishing an event and updating the SYNC status condition
	if meta.IsPaused(p) {
		r.record.Event(p, event.Normal(reasonPaused, reconcilePausedMsg))
		status.MarkConditions(xpv2.ReconcilePaused().WithMessage(reconcilePausedMsg))
		// If the pause annotation is removed, we will have a chance to reconcile again and resume
		// and if status update fails, we will reconcile again to retry to update the status
		return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, p), errUpdateStatus)
	}

	if c := p.GetCondition(xpv2.ReconcilePaused().Type); c.Reason == xpv2.ReconcilePaused().Reason {
		p.CleanConditions()
		// Persist the removal of conditions and return. We'll be requeued
		// with the updated status and resume reconciliation.
		return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, p), errUpdateStatus)
	}

	// Get existing package revisions.
	prs := r.newPackageRevisionList()
	if err := r.kube.List(ctx, prs, client.MatchingLabels(map[string]string{v1.LabelParentPackage: p.GetName()})); resource.IgnoreNotFound(err) != nil {
		err = errors.Wrap(err, errListRevisions)
		r.record.Event(p, event.Warning(reasonList, err))

		return reconcile.Result{}, err
	}

	// A package that supports external revisions (a Function) and has no
	// source has its revisions managed externally - for example by the
	// composition revision controller. In that case we don't manage revisions
	// here; we only propagate the status of the externally-managed revisions
	// back to the package.
	if pe, ok := p.(v1.PackageWithExternalRevisions); ok && pe.GetSource() == "" {
		return reconcile.Result{}, r.reconcileExternalRevisions(ctx, pe, externalRevisions(p, prs.GetRevisions()))
	}

	// Don't create or update package revisions while the package is being deleted.
	// Kubernetes garbage collection owns deletion of controlled package revisions.
	if meta.WasDeleted(p) {
		return reconcile.Result{}, nil
	}

	// Fetch the package to get its digest and any applied ImageConfigs.
	pkg, err := r.pkg.Get(ctx, p.GetSource(),
		xpkg.WithPullSecrets(v1.RefNames(p.GetPackagePullSecrets())...),
		xpkg.WithPullPolicy(ptr.Deref(p.GetPackagePullPolicy(), corev1.PullIfNotPresent)),
	)
	if err != nil {
		err = errors.Wrap(err, errUnpack)
		status.MarkConditions(v1.Unpacking().WithMessage(err.Error()), v1.Unhealthy().WithMessage(err.Error()))
		r.record.Event(p, event.Warning(reasonUnpack, err))

		if updateErr := r.kube.Status().Update(ctx, p); updateErr != nil {
			return reconcile.Result{}, errors.Wrap(updateErr, errUpdateStatus)
		}

		return reconcile.Result{}, err
	}

	// Clear previous ImageConfig refs and set the ones that were applied.
	for _, reason := range xpkg.SupportedImageConfigs() {
		p.ClearAppliedImageConfigRef(v1.ImageConfigRefReason(reason))
	}

	for _, cfg := range pkg.AppliedImageConfigs {
		p.SetAppliedImageConfigRefs(v1.ImageConfigRef{
			Name:   cfg.Name,
			Reason: v1.ImageConfigRefReason(cfg.Reason),
		})
	}

	p.SetResolvedSource(pkg.ResolvedRef())

	// Calculate the revision ID from the package digest and package generation.
	revisionID := packageRevisionID(pkg.DigestHex(), p.GetGeneration())

	revisionName := xpkg.FriendlyID(p.GetName(), revisionID)

	// Set the current revision and identifier.
	p.SetCurrentRevision(revisionName)
	// Use the original source as the identifier, even if it was rewritten by
	// ImageConfig. The revisioning and dependency resolution logic are all
	// based on the original package sources, so it's important that we preserve
	// the original until it's time to actually pull an image.
	p.SetCurrentIdentifier(p.GetSource())

	pr := r.newPackageRevision()
	maxRevision := int64(0)
	oldestRevision := int64(math.MaxInt64)
	oldestRevisionIndex := -1

	revisions := prs.GetRevisions()

	// Filter out any revisions we don't control, since we don't manage them.
	// Record the external ones in the package's status.
	if pe, ok := p.(v1.PackageWithExternalRevisions); ok {
		pe.SetExternalRevisionRefs(revisionRefs(externalRevisions(p, revisions)))
		revisions = slices.DeleteFunc(revisions, func(pr v1.PackageRevision) bool {
			return !metav1.IsControlledBy(pr, p)
		})
	}

	// Only one revision may be active: the current one, or under the manual
	// policy while the current one is inactive, the newest one the user activated.
	manual := p.GetActivationPolicy() != nil && *p.GetActivationPolicy() == v1.ManualActivation
	keep := p.GetCurrentRevision()
	var newestActive v1.PackageRevision

	// Check to see if revision already exists.
	for _, rev := range revisions {
		// Set max revision to the highest numbered existing revision.
		maxRevision = max(maxRevision, rev.GetRevision())

		// If revision name is same as current revision, then revision
		// already exists.
		if rev.GetName() == p.GetCurrentRevision() {
			pr = rev
		}

		if rev.GetDesiredState() == v1.PackageRevisionActive && (newestActive == nil || rev.GetRevision() > newestActive.GetRevision()) {
			newestActive = rev
		}
	}

	if manual && pr.GetDesiredState() != v1.PackageRevisionActive && newestActive != nil {
		keep = newestActive.GetName()
	}

	for index, rev := range revisions {
		if rev.GetName() != keep && rev.GetDesiredState() == v1.PackageRevisionActive {
			rev.SetDesiredState(v1.PackageRevisionInactive)

			if err := r.kube.Applicator.Apply(ctx, rev, resource.MustBeControllableBy(p.GetUID())); err != nil {
				if kerrors.IsConflict(err) {
					return reconcile.Result{RequeueAfter: time.Second}, nil
				}

				err = errors.Wrap(err, errUpdateInactivePackageRevision)
				r.record.Event(p, event.Warning(reasonTransitionRevision, err))

				return reconcile.Result{}, err
			}
		}

		// Never garbage collect a revision that may still be running.
		if rev.GetName() != p.GetCurrentRevision() && rev.GetDesiredState() != v1.PackageRevisionActive && rev.GetRevision() < oldestRevision {
			oldestRevision = rev.GetRevision()
			oldestRevisionIndex = index
		}
	}

	// The current revision should always be the highest numbered revision.
	if pr.GetRevision() < maxRevision || maxRevision == 0 {
		pr.SetRevision(maxRevision + 1)
	}

	// Check to see if there are revisions eligible for garbage collection.
	if oldestRevisionIndex >= 0 &&
		p.GetRevisionHistoryLimit() != nil &&
		*p.GetRevisionHistoryLimit() != 0 &&
		len(revisions) > (int(*p.GetRevisionHistoryLimit())+1) {
		gcRev := revisions[oldestRevisionIndex]
		// Find the oldest revision and delete it.
		if err := r.kube.Delete(ctx, gcRev); err != nil {
			err = errors.Wrap(err, errGCPackageRevision)
			r.record.Event(p, event.Warning(reasonGarbageCollect, err))

			return reconcile.Result{}, err
		}
	}

	health := v1.PackageHealth(pr)
	if health.Status == corev1.ConditionTrue && p.GetCondition(v1.TypeHealthy).Status != corev1.ConditionTrue {
		// NOTE(phisco): We don't want to spam the user with events if the
		// package is already healthy.
		r.record.Event(p, event.Normal(reasonInstall, "Successfully installed package revision"))
	}

	status.MarkConditions(health)

	// Create the non-existent package revision.
	pr.SetName(revisionName)
	pr.SetLabels(map[string]string{v1.LabelParentPackage: p.GetName()})
	// Use the original source; the revision reconciler will rewrite it if
	// needed. The revision reconciler also inserts packages into the dependency
	// manager's lock, which must use the original source to ensure dependency
	// packages have the expected names even when rewritten.
	pr.SetSource(p.GetSource())
	pr.SetPackagePullPolicy(p.GetPackagePullPolicy())
	pr.SetPackagePullSecrets(p.GetPackagePullSecrets())
	pr.SetIgnoreCrossplaneConstraints(p.GetIgnoreCrossplaneConstraints())
	pr.SetSkipDependencyResolution(p.GetSkipDependencyResolution())
	pr.SetCommonLabels(p.GetCommonLabels())
	pr.SetCommonAnnotations(p.GetCommonAnnotations())

	if r.setPackageRuntimeManagedFields != nil {
		r.setPackageRuntimeManagedFields(p, pr)
	}

	// Activate the current revision unless the user does so. A new revision
	// under the manual policy starts inactive.
	switch {
	case !manual:
		pr.SetDesiredState(v1.PackageRevisionActive)
	case pr.GetDesiredState() == "":
		pr.SetDesiredState(v1.PackageRevisionInactive)
	}

	controlRef := meta.AsController(meta.TypedReferenceTo(p, p.GetObjectKind().GroupVersionKind()))
	controlRef.BlockOwnerDeletion = new(true)
	meta.AddOwnerReference(pr, controlRef)

	if err := r.kube.Applicator.Apply(ctx, pr, resource.MustBeControllableBy(p.GetUID())); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{RequeueAfter: time.Second}, nil
		}

		err = errors.Wrap(err, errApplyPackageRevision)
		r.record.Event(p, event.Warning(reasonInstall, err))

		return reconcile.Result{}, err
	}

	// Handle changes in labels or annotations
	sameLabels := reflect.DeepEqual(pr.GetCommonLabels(), p.GetCommonLabels())
	sameAnnotations := reflect.DeepEqual(pr.GetCommonAnnotations(), p.GetCommonAnnotations())
	if !sameLabels || !sameAnnotations {
		pr.SetCommonLabels(p.GetCommonLabels())
		pr.SetCommonAnnotations(p.GetCommonAnnotations())

		if err := r.kube.Update(ctx, pr); err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{RequeueAfter: time.Second}, nil
			}

			err = errors.Wrap(err, errApplyPackageRevision)
			r.record.Event(p, event.Warning(reasonInstall, err))

			return reconcile.Result{}, err
		}
	}

	status.MarkConditions(v1.Active())

	// If current revision is still not active, the package is inactive.
	if pr.GetDesiredState() != v1.PackageRevisionActive {
		msg := "Package is inactive"
		if keep != p.GetCurrentRevision() {
			msg = "Current revision is inactive; revision " + keep + " is active"
		}

		status.MarkConditions(v1.Inactive().WithMessage(msg))
	}

	// NOTE(hasheddan): when the first package revision is created for a
	// package, the health of the package is not set until the revision reports
	// its health. If updating from an existing revision, the package health
	// will match the health of the old revision until the next reconcile.
	return pullBasedRequeue(p.GetPackagePullPolicy()), errors.Wrap(r.kube.Status().Update(ctx, p), errUpdateStatus)
}

// reconcileExternalRevisions handles packages whose revisions are managed only
// externally (i.e. they have no spec.package). It does not create or activate
// revisions; it only records the supplied external revisions in the package's
// status and propagates their aggregate health to it. This is not called for
// packages that have both external and regular revisions (in that case, status
// is handled by the regular manager reconciliation logic).
func (r *Reconciler) reconcileExternalRevisions(ctx context.Context, p v1.PackageWithExternalRevisions, revs []v1.PackageRevision) error {
	status := r.conditions.For(p)

	// Packages with only external revisions don't have a "current" revision,
	// since multiple revisions may be active.
	p.SetCurrentRevision("")
	p.SetExternalRevisionRefs(revisionRefs(revs))

	// If there are no external revisions, the package is inactive. If there's
	// at least one external revision, it's active and we can determine health.
	if len(revs) == 0 {
		// Clear any leftover conditions, in case this package used to have
		// external revisions but they've all been removed.
		p.CleanConditions()
		status.MarkConditions(v1.Inactive().WithMessage("Package has no external revisions"), v1.UnknownHealth())
		return errors.Wrap(r.kube.Status().Update(ctx, p), errUpdateStatus)
	}

	status.MarkConditions(v1.Active())

	// Consider the package healthy only if all its external revisions are
	// healthy.
	status.MarkConditions(v1.Healthy())
	for _, pr := range revs {
		if health := v1.PackageHealth(pr); health.Status != corev1.ConditionTrue {
			status.MarkConditions(health)
			break
		}
	}

	return errors.Wrap(r.kube.Status().Update(ctx, p), errUpdateStatus)
}

// externalRevisions returns the supplied revisions that are not controlled by
// the given package.
func externalRevisions(p v1.Package, revs []v1.PackageRevision) []v1.PackageRevision {
	ext := make([]v1.PackageRevision, 0, len(revs))
	for _, pr := range revs {
		if !metav1.IsControlledBy(pr, p) {
			ext = append(ext, pr)
		}
	}
	slices.SortFunc(ext, func(a, b v1.PackageRevision) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	return ext
}

// revisionRefs returns references to the supplied revisions.
func revisionRefs(revs []v1.PackageRevision) []corev1.LocalObjectReference {
	if len(revs) == 0 {
		return nil
	}
	refs := make([]corev1.LocalObjectReference, len(revs))
	for i, pr := range revs {
		refs[i] = corev1.LocalObjectReference{Name: pr.GetName()}
	}
	return refs
}
