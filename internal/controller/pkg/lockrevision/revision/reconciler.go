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
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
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

const timeout = 2 * time.Minute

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

// A Reconciler reports the health of package revisions of one kind.
type Reconciler struct {
	client    client.Client
	fetcher   Fetcher
	versioner version.Operations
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
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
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
		_ = UpdateStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	// We never fetch a tag, which could move. A revision installs the
	// digest a LockRevision pins. A LockRevision being created reconciles
	// us again.
	digest := history.Digest(lrs.Items, rev)
	if digest == "" {
		log.Debug("Waiting for a LockRevision to pin the revision to a digest")
		status.MarkConditions(v1.RevisionUnknownHealth().WithMessage("Waiting for a LockRevision to pin the revision to a digest"))
		return reconcile.Result{}, UpdateStatus(ctx, r.client, rev)
	}

	source, version, err := plan.ParseRef(spec.Package)
	if err != nil {
		status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonFetch, err))
		_ = UpdateStatus(ctx, r.client, rev)
		return reconcile.Result{}, err
	}

	pkg, err := r.fetcher.Fetch(ctx, plan.Ref(source, digest), v1.RefNames(spec.PackagePullSecrets)...)
	if err != nil {
		err = errors.Wrapf(err, "cannot fetch %s", plan.Ref(source, digest))
		status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning(reasonFetch, err))
		_ = UpdateStatus(ctx, r.client, rev)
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

	Record(rev, pkg, version)

	if spec.IgnoreCrossplaneConstraints == nil || !*spec.IgnoreCrossplaneConstraints {
		if cs := pkg.Meta.GetCrossplaneConstraints(); cs != nil {
			ok, err := r.versioner.InConstraints(cs.Version)
			if err != nil {
				err = errors.Wrapf(err, "cannot check the package's Crossplane version constraint %s", cs.Version)
				status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
				r.record.Event(rev, event.Warning(reasonHealth, err))
				_ = UpdateStatus(ctx, r.client, rev)
				return reconcile.Result{}, err
			}
			if !ok {
				status.MarkConditions(v1.RevisionUnhealthy().WithMessage(fmt.Sprintf("Crossplane %s doesn't satisfy the package's constraint %s", r.versioner.GetVersionString(), cs.Version)))
				return reconcile.Result{}, UpdateStatus(ctx, r.client, rev)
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
			_ = UpdateStatus(ctx, r.client, rev)
			return reconcile.Result{}, err
		}
		if len(missing) > 0 {
			status.MarkConditions(v1.RevisionUnhealthy().WithMessage(strings.Join(missing, "; ")))
			return reconcile.Result{}, UpdateStatus(ctx, r.client, rev)
		}
	}

	status.MarkConditions(v1.RevisionHealthy())
	return reconcile.Result{}, UpdateStatus(ctx, r.client, rev)
}

// Record what a revision's package declares, and where it came from, in the
// revision's status.
func Record(rev v1.PackageRevision, pkg *content.Package, version string) {
	st := rev.GetPackageRevisionStatus()
	// The resolved package is the source after ImageConfig rewriting, at the
	// version the user installed.
	st.ResolvedPackage = plan.Ref(pkg.ResolvedSource, version)
	// The runtime controller records the runtime ImageConfig, which isn't
	// one of these. Update these in place, so neither controller reorders
	// the other's.
	applied := map[v1.ImageConfigRefReason]string{}
	for _, c := range pkg.AppliedImageConfigs {
		applied[v1.ImageConfigRefReason(c.Reason)] = c.Name
	}
	for _, reason := range xpkg.SupportedImageConfigs() {
		ir := v1.ImageConfigRefReason(reason)
		if name, ok := applied[ir]; ok {
			st.SetAppliedImageConfigRefs(v1.ImageConfigRef{Name: name, Reason: ir})
			continue
		}
		st.ClearAppliedImageConfigRef(ir)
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

// UpdateStatus updates a revision's status.
func UpdateStatus(ctx context.Context, c client.Client, rev v1.PackageRevision) error {
	return errors.Wrap(resource.IgnoreNotFound(c.Status().Update(ctx, rev)), "cannot update package revision status")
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
