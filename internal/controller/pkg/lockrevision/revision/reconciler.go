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
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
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
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

const timeout = 2 * time.Minute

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

// NewReconciler returns a Reconciler of package revisions.
func NewReconciler(c client.Client, f Fetcher, v version.Operations, newRev func() v1.PackageRevision, log logging.Logger, record event.Recorder) *Reconciler {
	return &Reconciler{
		client:     c,
		fetcher:    f,
		versioner:  v,
		newRev:     newRev,
		conditions: conditions.ObservedGenerationPropagationManager{},
		log:        log,
		record:     record,
	}
}

// record what a revision's package declares, and where it came from, in the
// revision's status.
func record(rev v1.PackageRevision, pkg *content.Package, version string) {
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

// Digest returns the digest a revision installs: the one the package manager
// pinned it to, or the one its package reference pins.
func Digest(rev v1.PackageRevision) string {
	if d := rev.GetAnnotations()[v1alpha1.AnnotationDigest]; d != "" {
		return d
	}
	return plan.PinnedDigest(rev.GetPackageRevisionSpec().Package)
}

// Reconcile a package revision.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rev := r.newRev()
	if err := r.client.Get(ctx, req.NamespacedName, rev); err != nil {
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get package revision")
	}
	if meta.IsPaused(rev) || meta.WasDeleted(rev) {
		return reconcile.Result{}, nil
	}
	status := r.conditions.For(rev)
	spec := rev.GetPackageRevisionSpec()

	digest := Digest(rev)
	if digest == "" {
		status.MarkConditions(v1.RevisionUnknownHealth().WithMessage("Waiting for the package manager to pin the revision to a digest"))
		return reconcile.Result{}, r.updateStatus(ctx, rev)
	}
	source, version, err := plan.ParseRef(spec.Package)
	if err != nil {
		status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
		return reconcile.Result{}, r.updateStatus(ctx, rev)
	}

	pkg, err := r.fetcher.Fetch(ctx, plan.Ref(source, digest), v1.RefNames(spec.PackagePullSecrets)...)
	if err != nil {
		err = errors.Wrapf(err, "cannot fetch %s", plan.Ref(source, digest))
		log.Debug("Cannot fetch package", "error", err)
		status.MarkConditions(v1.RevisionUnhealthy().WithMessage(err.Error()))
		r.record.Event(rev, event.Warning("FetchPackage", err))
		if uerr := r.updateStatus(ctx, rev); uerr != nil {
			return reconcile.Result{}, uerr
		}
		return reconcile.Result{}, err
	}

	// Propagate the package's labels and annotations to its revision, as
	// the package manager always has. Some, like the provider family
	// label, are meaningful to other controllers.
	labels, annotations := maps.Clone(rev.GetLabels()), maps.Clone(rev.GetAnnotations())
	meta.AddLabels(rev, pkg.Meta.GetLabels())
	add := maps.Clone(pkg.Meta.GetAnnotations())
	// Package metadata can't change the digest planning pinned.
	delete(add, v1alpha1.AnnotationDigest)
	meta.AddAnnotations(rev, add)
	if !maps.Equal(labels, rev.GetLabels()) || !maps.Equal(annotations, rev.GetAnnotations()) {
		if err := r.client.Update(ctx, rev); err != nil {
			return reconcile.Result{}, errors.Wrap(err, "cannot add the package's labels and annotations to its revision")
		}
		return reconcile.Result{Requeue: true}, nil
	}

	record(rev, pkg, version)

	if spec.IgnoreCrossplaneConstraints == nil || !*spec.IgnoreCrossplaneConstraints {
		if cs := pkg.Meta.GetCrossplaneConstraints(); cs != nil {
			ok, err := r.versioner.InConstraints(cs.Version)
			if err != nil || !ok {
				status.MarkConditions(v1.RevisionUnhealthy().WithMessage(fmt.Sprintf("Crossplane %s doesn't satisfy the package's constraint %s", r.versioner.GetVersionString(), cs.Version)))
				return reconcile.Result{}, r.updateStatus(ctx, rev)
			}
		}
	}

	if spec.DesiredState == v1.PackageRevisionActive {
		if missing, err := r.missing(ctx, pkg); err != nil || missing != "" {
			if err != nil {
				return reconcile.Result{}, err
			}
			status.MarkConditions(v1.RevisionUnhealthy().WithMessage(missing))
			return reconcile.Result{}, r.updateStatus(ctx, rev)
		}
	}

	status.MarkConditions(v1.RevisionHealthy())
	return reconcile.Result{}, r.updateStatus(ctx, rev)
}

// get reads the live copy of an object a package installs. It reads kinds the
// scheme knows as typed objects, which the client caches, and other kinds as
// unstructured objects, which it doesn't.
func (r *Reconciler) get(ctx context.Context, o *unstructured.Unstructured) (client.Object, error) {
	var live client.Object = &unstructured.Unstructured{}
	if obj, err := r.client.Scheme().New(o.GroupVersionKind()); err == nil {
		if co, ok := obj.(client.Object); ok {
			live = co
		}
	}
	live.GetObjectKind().SetGroupVersionKind(o.GroupVersionKind())
	return live, r.client.Get(ctx, types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}, live)
}

// activeMRD returns true if an MRD, typed or unstructured, is active.
func activeMRD(o client.Object) bool {
	if mrd, ok := o.(*extv1alpha1.ManagedResourceDefinition); ok {
		return mrd.Spec.State.IsActive()
	}
	u, ok := o.(*unstructured.Unstructured)
	if !ok {
		return false
	}
	s, _, _ := unstructured.NestedString(u.Object, "spec", "state")
	return s == string(extv1alpha1.ManagedResourceDefinitionActive)
}

// missing returns which objects a package installs that don't exist, or whose
// APIs aren't established.
func (r *Reconciler) missing(ctx context.Context, pkg *content.Package) (string, error) {
	var out []string
	for _, o := range pkg.Objects {
		gk := o.GroupVersionKind().GroupKind()
		// Webhook configurations are renamed after their package, so we
		// can't find them by the name in the package.
		if o.GetKind() == "ValidatingWebhookConfiguration" || o.GetKind() == "MutatingWebhookConfiguration" {
			continue
		}
		live, err := r.get(ctx, o)
		if kerrors.IsNotFound(err) {
			out = append(out, fmt.Sprintf("%s %s doesn't exist", o.GetKind(), o.GetName()))
			continue
		}
		if err != nil {
			return "", errors.Wrapf(err, "cannot get %s %s", o.GetKind(), o.GetName())
		}
		if !content.IsSchema(gk) {
			continue
		}
		if gk == content.MRD && !activeMRD(live) {
			continue
		}
		crd := &extv1.CustomResourceDefinition{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: o.GetName()}, crd); err != nil || !xcrd.IsEstablished(crd.Status) {
			out = append(out, fmt.Sprintf("the API %s isn't established", o.GetName()))
		}
	}
	return strings.Join(out, "; "), nil
}

func (r *Reconciler) updateStatus(ctx context.Context, rev v1.PackageRevision) error {
	err := r.client.Status().Update(ctx, rev)
	if kerrors.IsConflict(err) {
		return nil
	}
	return errors.Wrap(err, "cannot update package revision status")
}

// Setup adds controllers that report the health of each kind of package
// revision.
func Setup(mgr ctrl.Manager, f Fetcher, v version.Operations, log logging.Logger, o controller.Options) error {
	for _, k := range []struct {
		kind string
		obj  func() v1.PackageRevision
		list func() v1.PackageRevisionList
	}{
		{kind: v1.ProviderRevisionKind, obj: func() v1.PackageRevision { return &v1.ProviderRevision{} }, list: func() v1.PackageRevisionList { return &v1.ProviderRevisionList{} }},
		{kind: v1.ConfigurationRevisionKind, obj: func() v1.PackageRevision { return &v1.ConfigurationRevision{} }, list: func() v1.PackageRevisionList { return &v1.ConfigurationRevisionList{} }},
		{kind: v1.FunctionRevisionKind, obj: func() v1.PackageRevision { return &v1.FunctionRevision{} }, list: func() v1.PackageRevisionList { return &v1.FunctionRevisionList{} }},
	} {
		name := "lockrevision/revision/" + strings.ToLower(k.kind)
		r := NewReconciler(mgr.GetClient(), f, v, k.obj, log.WithValues("controller", name), event.NewAPIRecorder(mgr.GetEventRecorderFor(name)))
		b := ctrl.NewControllerManagedBy(mgr).Named(name).For(k.obj())
		// A revision reports whether the objects it installs exist, so
		// creating or deleting them matters. Their status doesn't.
		for _, owned := range []client.Object{&extv1.CustomResourceDefinition{}, &extv1alpha1.ManagedResourceDefinition{}, &xpv1.CompositeResourceDefinition{}, &xpv1.Composition{}} {
			b = b.Owns(owned, builder.WithPredicates(predicate.GenerationChangedPredicate{}))
		}
		// ImageConfigs decide where a revision's package comes from.
		newList := k.list
		b = b.Watches(&v1beta1.ImageConfig{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
			l := newList()
			if err := mgr.GetClient().List(ctx, l); err != nil {
				return nil
			}
			out := make([]reconcile.Request, 0, len(l.GetRevisions()))
			for _, rev := range l.GetRevisions() {
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: rev.GetName()}})
			}
			return out
		}))
		if err := b.WithOptions(o).Complete(errors.WithSilentRequeueOnConflict(r)); err != nil {
			return err
		}
	}
	return nil
}
