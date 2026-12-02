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

// Package revision reports the health of package revisions. It fetches the
// digest a revision installs, verifies and parses it, and checks that the
// objects an active revision installs exist. It doesn't apply anything.
package revision

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	cevent "sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/version"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	xpv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	pkgrevision "github.com/crossplane/crossplane/v2/internal/controller/pkg/revision"
)

const (
	timeout = 2 * time.Minute

	// FieldOwner is the field manager the revision controller applies a
	// revision's status with.
	FieldOwner = "pkg.crossplane.io/lock-revision-health"

	// How often to check on the objects an active revision installs while
	// some are missing. We don't watch every object a package installs, or
	// the CRDs MRDs and XRDs generate, so nothing tells us when they
	// exist and are established.
	missingWait = 10 * time.Second
)

// Event reasons.
const (
	reasonFetch  event.Reason = "FetchPackage"
	reasonHealth event.Reason = "CheckHealth"
)

// A Fetcher fetches packages.
type Fetcher interface {
	// Fetch the package at the supplied reference.
	Fetch(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error)
}

// A FetcherFn is a function that satisfies Fetcher.
type FetcherFn func(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error)

// Fetch the package at the supplied reference.
func (fn FetcherFn) Fetch(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error) {
	return fn(ctx, ref, pullSecrets...)
}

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

// WithVersioner specifies how the Reconciler checks a package's Crossplane
// version constraint.
func WithVersioner(v version.Operations) ReconcilerOption {
	return func(r *Reconciler) {
		r.versioner = v
	}
}

// WithImageConfigStore specifies where the Reconciler finds the ImageConfig
// that chooses a revision's runtime config.
func WithImageConfigStore(cs ImageConfigStore) ReconcilerOption {
	return func(r *Reconciler) {
		r.config = cs
	}
}

// A Reconciler reports the health of package revisions of one kind.
type Reconciler struct {
	client    client.Client
	fetcher   Fetcher
	versioner version.Operations
	config    ImageConfigStore
	newRev    func() v1.PackageRevision

	conditions conditions.Manager
	log        logging.Logger
	record     event.Recorder
}

// NewReconciler returns a Reconciler of the kind of package revision newRev
// returns, which fetches their packages with the supplied Fetcher.
func NewReconciler(c client.Client, f Fetcher, newRev func() v1.PackageRevision, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:     c,
		fetcher:    f,
		versioner:  version.New(),
		config:     NopImageConfigStore{},
		newRev:     newRev,
		conditions: conditions.ObservedGenerationPropagationManager{},
		log:        logging.NewNopLogger(),
		record:     event.NewNopRecorder(),
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Reconcile a package revision.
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

	if meta.IsPaused(rev) || meta.WasDeleted(rev) {
		return reconcile.Result{}, nil
	}

	log = log.WithValues("uid", rev.GetUID(), "version", rev.GetResourceVersion(), "name", rev.GetName())
	status := r.conditions.For(rev)
	spec := rev.GetPackageRevisionSpec()

	lrs := &v1alpha1.LockRevisionList{}
	if err := r.client.List(ctx, lrs); err != nil {
		err = errors.Wrap(err, "cannot list LockRevisions")
		status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonFetch, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	// We never fetch a tag, which could move. A revision installs the
	// digest a LockRevision pins. A LockRevision being created reconciles
	// us again.
	digest := history.Digest(lrs.Items, rev)
	if digest == "" {
		log.Debug("Waiting for a LockRevision to pin the revision to a digest")
		status.MarkConditions(v1.RevisionUnknownHealth().WithMessage("Waiting for a LockRevision to pin the revision to a digest"))
		return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
	}

	source, version, err := plan.ParseRef(spec.Package)
	if err != nil {
		status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonFetch, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	pkg, err := r.fetcher.Fetch(ctx, plan.Ref(source, digest), v1.RefNames(spec.PackagePullSecrets)...)
	if err != nil {
		err = errors.Wrapf(err, "cannot fetch %s", plan.Ref(source, digest))
		status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonFetch, err))
		_ = ApplyStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	// Propagate the package's labels and annotations to its revision. Some,
	// like the provider family label, are meaningful to other controllers.
	// Updating the revision reconciles it again.
	labels, annotations := maps.Clone(rev.GetLabels()), maps.Clone(rev.GetAnnotations())
	meta.AddLabels(rev, pkg.Meta.GetLabels())
	add := maps.Clone(pkg.Meta.GetAnnotations())
	// Package metadata can't change the digest planning pinned.
	delete(add, v1alpha1.AnnotationDigest)
	meta.AddAnnotations(rev, add)
	if !maps.Equal(labels, rev.GetLabels()) || !maps.Equal(annotations, rev.GetAnnotations()) {
		return reconcile.Result{}, errors.Wrap(r.client.Update(ctx, rev), "cannot add the package's labels and annotations to its revision")
	}

	// The runtime controller uses the runtime config an ImageConfig
	// chooses, but we record the ImageConfig with the others, because the
	// list of them is one field of the revision's status.
	resolved := plan.Ref(pkg.ResolvedSource, version)
	runtimeConfig := ""
	if _, ok := rev.(v1.PackageRevisionWithRuntime); ok {
		ic, rt, err := r.config.RuntimeConfigFor(ctx, resolved)
		if err != nil {
			err = errors.Wrapf(err, "cannot look up the runtime ImageConfig for %s", resolved)
			status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
			r.record.Event(rev, event.Warning(reasonFetch, err))
			_ = ApplyStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
		if rt != nil && rt.ConfigReference != nil {
			runtimeConfig = ic
		}
	}
	Record(rev, pkg, resolved, runtimeConfig)

	if spec.IgnoreCrossplaneConstraints == nil || !*spec.IgnoreCrossplaneConstraints {
		if cs := pkg.Meta.GetCrossplaneConstraints(); cs != nil {
			ok, err := r.versioner.InConstraints(cs.Version)
			if err != nil {
				err = errors.Wrapf(err, "cannot check the package's Crossplane version constraint %s", cs.Version)
				status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
				r.record.Event(rev, event.Warning(reasonHealth, err))
				_ = ApplyStatus(ctx, r.client, rev)
				return reconcile.Result{}, err
			}
			if !ok {
				status.MarkConditions(v1.RevisionUnhealthy().WithMessage(fmt.Sprintf("Crossplane %s doesn't satisfy the package's constraint %s", r.versioner.GetVersionString(), cs.Version)))
				return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
			}
		}
	}

	// Activation installs an active revision's objects. Watching them
	// reconciles us again when they change.
	if spec.DesiredState == v1.PackageRevisionActive {
		missing, err := Missing(ctx, r.client, pkg)
		if err != nil {
			err = errors.Wrap(err, "cannot check the objects the package installs")
			status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
			r.record.Event(rev, event.Warning(reasonHealth, err))
			_ = ApplyStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
		if len(missing) > 0 {
			status.MarkConditions(v1.RevisionUnhealthy().WithMessage(strings.Join(missing, "; ")))
			if err := ApplyStatus(ctx, r.client, rev); err != nil {
				return reconcile.Result{}, err
			}
			return reconcile.Result{RequeueAfter: missingWait}, nil
		}
	}

	status.MarkConditions(v1.RevisionHealthy())
	return reconcile.Result{}, ApplyStatus(ctx, r.client, rev)
}

// Record what a revision's package declares, where it came from, and which
// ImageConfigs applied to it in the revision's status. The resolved package is
// the package's source after ImageConfig rewriting, at the supplied version.
// The supplied runtime ImageConfig, if any, chose the revision's runtime
// config.
func Record(rev v1.PackageRevision, pkg *content.Package, resolved, runtimeConfig string) {
	st := rev.GetPackageRevisionStatus()
	st.ResolvedPackage = resolved
	st.AppliedImageConfigRefs = nil
	for _, c := range pkg.AppliedImageConfigs {
		st.AppliedImageConfigRefs = append(st.AppliedImageConfigRefs, v1.ImageConfigRef{Name: c.Name, Reason: v1.ImageConfigRefReason(c.Reason)})
	}
	if runtimeConfig != "" {
		st.AppliedImageConfigRefs = append(st.AppliedImageConfigRefs, v1.ImageConfigRef{Name: runtimeConfig, Reason: v1.ImageConfigReasonRuntime})
	}
	st.Capabilities = pkg.Meta.GetCapabilities()
	st.ObjectRefs = nil
	for _, o := range pkg.Objects {
		st.ObjectRefs = append(st.ObjectRefs, xpv2.TypedReference{APIVersion: o.GetAPIVersion(), Kind: o.GetKind(), Name: o.GetName()})
	}
}

// Missing returns which objects a package installs that don't exist, and which
// APIs they define that the API server hasn't established. An inactive MRD
// defines no API.
func Missing(ctx context.Context, c client.Client, pkg *content.Package) ([]string, error) {
	var out []string
	for _, o := range pkg.Objects {
		// Webhook configurations are renamed after their package, so we
		// can't find them by the name in the package.
		if o.GetKind() == "ValidatingWebhookConfiguration" || o.GetKind() == "MutatingWebhookConfiguration" {
			continue
		}
		live, err := apply.Get(ctx, c, o)
		if kerrors.IsNotFound(err) {
			out = append(out, fmt.Sprintf("%s %s doesn't exist", o.GetKind(), o.GetName()))
			continue
		}
		if err != nil {
			return nil, errors.Wrapf(err, "cannot get %s %s", o.GetKind(), o.GetName())
		}
		if mrd, ok := live.(*extv1alpha1.ManagedResourceDefinition); ok && !mrd.Spec.State.IsActive() {
			continue
		}
		for _, name := range content.APIsOf(o) {
			crd := &extv1.CustomResourceDefinition{}
			err := c.Get(ctx, types.NamespacedName{Name: name}, crd)
			if resource.IgnoreNotFound(err) != nil {
				return nil, errors.Wrapf(err, "cannot get CustomResourceDefinition %s", name)
			}
			if kerrors.IsNotFound(err) || !xcrd.IsEstablished(crd.Status) {
				out = append(out, fmt.Sprintf("the API %s isn't established", name))
			}
		}
	}
	return out, nil
}

// ApplyStatus applies the parts of a revision's status the revision controller
// owns: its RevisionHealthy condition, what its package declares, where the
// package came from, and which ImageConfigs applied to it. The runtime
// controller applies the rest of its status, so each field has one writer.
//
// Applying removes any field we own that we leave out, so a status built from
// a stale read of the revision would remove what we wrote since. Applying at
// the resourceVersion we read makes a stale read conflict instead.
func ApplyStatus(ctx context.Context, c client.Client, rev v1.PackageRevision) error {
	gvk, err := apiutil.GVKForObject(rev, c.Scheme())
	if err != nil {
		return errors.Wrap(err, "cannot determine the kind of package revision")
	}
	s := *rev.GetPackageRevisionStatus()
	s.Conditions = nil
	if cd := rev.GetCondition(v1.TypeRevisionHealthy); cd.Reason != "" {
		s.Conditions = []xpv2.Condition{cd}
	}
	// The other package manager counts a revision's dependencies. We don't,
	// so we leave any counts it wrote alone.
	s.FoundDependencies, s.InstalledDependencies, s.InvalidDependencies = 0, 0, 0
	st, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&s)
	if err != nil {
		return errors.Wrap(err, "cannot read revision status")
	}
	u := &unstructured.Unstructured{Object: map[string]any{"status": st}}
	u.SetGroupVersionKind(gvk)
	u.SetName(rev.GetName())
	u.SetResourceVersion(rev.GetResourceVersion())

	//nolint:staticcheck // Applying with client.Apply needs typed apply configurations, which Crossplane's APIs don't have.
	err = c.Status().Patch(ctx, u, client.Apply, client.FieldOwner(FieldOwner), client.ForceOwnership)
	return errors.Wrap(resource.IgnoreNotFound(err), "cannot apply package revision status")
}

// Setup adds controllers that report the health of each kind of package
// revision.
func Setup(mgr ctrl.Manager, f Fetcher, o controller.Options) error {
	for _, k := range []struct {
		kind    string
		pkgKind string
		obj     func() v1.PackageRevision
		list    v1.PackageRevisionList
	}{
		{kind: v1.ProviderRevisionKind, pkgKind: v1.ProviderKind, obj: func() v1.PackageRevision { return &v1.ProviderRevision{} }, list: &v1.ProviderRevisionList{}},
		{kind: v1.ConfigurationRevisionKind, pkgKind: v1.ConfigurationKind, obj: func() v1.PackageRevision { return &v1.ConfigurationRevision{} }, list: &v1.ConfigurationRevisionList{}},
		{kind: v1.FunctionRevisionKind, pkgKind: v1.FunctionKind, obj: func() v1.PackageRevision { return &v1.FunctionRevision{} }, list: &v1.FunctionRevisionList{}},
	} {
		name := "lockrevision/revision/" + strings.ToLower(k.kind)
		log := o.Logger.WithValues("controller", name)
		opts := []ReconcilerOption{
			WithLogger(log),
			WithImageConfigStore(xpkg.NewImageConfigStore(mgr.GetClient(), o.Namespace)),
			WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
		}
		if o.Versioner != nil {
			opts = append(opts, WithVersioner(o.Versioner))
		}
		r := NewReconciler(mgr.GetClient(), f, k.obj, opts...)

		b := ctrl.NewControllerManagedBy(mgr).Named(name).For(k.obj())
		// A revision reports whether the objects it installs exist, so
		// creating or deleting them matters. Their status doesn't.
		for _, owned := range []client.Object{&extv1.CustomResourceDefinition{}, &extv1alpha1.ManagedResourceDefinition{}, &xpv1.CompositeResourceDefinition{}, &xpv1.Composition{}} {
			b = b.Owns(owned, builder.WithPredicates(predicate.GenerationChangedPredicate{}))
		}
		// ImageConfigs decide where a revision's package comes from.
		b = b.Watches(&v1beta1.ImageConfig{}, pkgrevision.EnqueuePackageRevisionsForImageConfig(mgr.GetClient(), k.list, log))
		// Creating a LockRevision can pin a revision to a digest. Its
		// packages can't change.
		b = b.Watches(&v1alpha1.LockRevision{}, handler.EnqueueRequestsFromMapFunc(lockedBy(k.pkgKind)), builder.WithPredicates(created()))
		if err := b.WithOptions(o.ForControllerRuntime()).Complete(errors.WithSilentRequeueOnConflict(r)); err != nil {
			return errors.Wrapf(err, "cannot set up the %s controller", name)
		}
	}
	return nil
}

// lockedBy enqueues the revisions of the supplied kind of package a
// LockRevision locks.
func lockedBy(kind string) handler.MapFunc {
	return func(_ context.Context, o client.Object) []reconcile.Request {
		lr, ok := o.(*v1alpha1.LockRevision)
		if !ok {
			return nil
		}
		var out []reconcile.Request
		for _, p := range lr.Spec.Packages {
			if p.Kind == kind {
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Revision}})
			}
		}
		return out
	}
}

// created accepts only create events.
func created() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc:  func(cevent.UpdateEvent) bool { return false },
		DeleteFunc:  func(cevent.DeleteEvent) bool { return false },
		GenericFunc: func(cevent.GenericEvent) bool { return false },
	}
}
