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

// Package deletion makes deleting a package wait until the APIs it defines
// hold no objects. Until then the package's revisions, and so its runtime,
// keep running, so a provider can delete the external resources its managed
// resources represent.
package deletion

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	xpv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
)

// Finalizer the package manager puts on providers and configurations. It
// removes it once the APIs the package defines hold no objects.
const Finalizer = "pkg.crossplane.io/wait-for-empty-apis"

const (
	timeout = 2 * time.Minute

	// How often to check whether a deleted package's APIs are empty. We
	// can't watch every API a package defines. Deleting a managed resource
	// usually means deleting an external resource, which takes a while.
	pollInterval = 30 * time.Second
)

// Event reasons.
const (
	reasonDelete event.Reason = "DeletePackage"
)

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

// WithAPIReader specifies how the Reconciler reads the objects of a package's
// APIs. Reading them through a cache would cache every object of every API.
func WithAPIReader(cr client.Reader) ReconcilerOption {
	return func(r *Reconciler) {
		r.reader = cr
	}
}

// WithFinalizer specifies how the Reconciler adds and removes its finalizer.
func WithFinalizer(f resource.Finalizer) ReconcilerOption {
	return func(r *Reconciler) {
		r.finalizer = f
	}
}

// A Reconciler makes deleting packages of one kind wait until their APIs are
// empty.
type Reconciler struct {
	client    client.Client
	reader    client.Reader
	finalizer resource.Finalizer

	newPkg  func() v1.Package
	newRevs func() v1.PackageRevisionList

	log    logging.Logger
	record event.Recorder
}

// NewReconciler returns a Reconciler of the kind of package newPkg returns,
// whose revisions newRevs lists.
func NewReconciler(c client.Client, newPkg func() v1.Package, newRevs func() v1.PackageRevisionList, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:    c,
		reader:    c,
		finalizer: resource.NewAPIFinalizer(c, Finalizer),
		newPkg:    newPkg,
		newRevs:   newRevs,
		log:       logging.NewNopLogger(),
		record:    event.NewNopRecorder(),
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Setup adds a controller that makes deleting providers and configurations
// wait until their APIs are empty. A function defines no APIs.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	for _, k := range []struct {
		name    string
		newPkg  func() v1.Package
		newRevs func() v1.PackageRevisionList
	}{
		{"provider", func() v1.Package { return &v1.Provider{} }, func() v1.PackageRevisionList { return &v1.ProviderRevisionList{} }},
		{"configuration", func() v1.Package { return &v1.Configuration{} }, func() v1.PackageRevisionList { return &v1.ConfigurationRevisionList{} }},
	} {
		name := "lockrevision/deletion/" + k.name
		r := NewReconciler(mgr.GetClient(), k.newPkg, k.newRevs,
			WithAPIReader(mgr.GetAPIReader()),
			WithLogger(o.Logger.WithValues("controller", name)),
			WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)))
		if err := ctrl.NewControllerManagedBy(mgr).
			Named(name).
			For(k.newPkg()).
			WithOptions(o.ForControllerRuntime()).
			Complete(errors.WithSilentRequeueOnConflict(r)); err != nil {
			return errors.Wrapf(err, "cannot set up the %s deletion controller", k.name)
		}
	}
	return nil
}

// Reconcile a package's deletion.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	p := r.newPkg()
	if err := r.client.Get(ctx, req.NamespacedName, p); err != nil {
		log.Debug("Cannot get package", "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get package")
	}

	if !meta.WasDeleted(p) {
		if err := r.finalizer.AddFinalizer(ctx, p); err != nil {
			err = errors.Wrap(err, "cannot add finalizer")
			r.record.Event(p, event.Warning(reasonDelete, err))
			return reconcile.Result{}, err
		}
		return reconcile.Result{}, nil
	}
	if !meta.FinalizerExists(p, Finalizer) {
		return reconcile.Result{}, nil
	}

	api, err := InUse(ctx, r.client, r.reader, p, r.newRevs())
	if err != nil {
		err = errors.Wrap(err, "cannot determine whether the package's APIs hold objects")
		r.record.Event(p, event.Warning(reasonDelete, err))
		return reconcile.Result{}, err
	}
	if api != "" {
		log.Debug("Waiting for the package's APIs to hold no objects", "api", api)
		r.record.Event(p, event.Normal(reasonDelete, fmt.Sprintf("Waiting for the API %s, and any others the package defines, to hold no objects", api)))
		return reconcile.Result{RequeueAfter: pollInterval}, nil
	}

	if err := r.finalizer.RemoveFinalizer(ctx, p); err != nil {
		err = errors.Wrap(err, "cannot remove finalizer")
		r.record.Event(p, event.Warning(reasonDelete, err))
		return reconcile.Result{}, err
	}
	return reconcile.Result{}, nil
}

// InUse returns an API the supplied package defines that holds objects, or an
// empty string if none do. A package defines an API if one of its revisions
// controls the API's CRD, or controls the MRD or XRD that generates it. It
// reads the objects of each API through the supplied reader, and everything
// else through the supplied client. It checks the APIs in name order, and
// stops at the first one that holds objects.
func InUse(ctx context.Context, c client.Reader, objects client.Reader, p v1.Package, revs v1.PackageRevisionList) (string, error) {
	if err := c.List(ctx, revs, client.MatchingLabels{v1.LabelParentPackage: p.GetName()}); err != nil {
		return "", errors.Wrap(err, "cannot list package revisions")
	}
	uids := map[types.UID]bool{}
	names := map[string]bool{}
	for _, rev := range revs.GetRevisions() {
		if !metav1.IsControlledBy(rev, p) {
			continue
		}
		uids[rev.GetUID()] = true
		crds, err := CRDs(ctx, c, rev)
		if err != nil {
			return "", err
		}
		for _, name := range crds {
			names[name] = true
		}
	}

	for _, name := range slices.Sorted(maps.Keys(names)) {
		crd := &extv1.CustomResourceDefinition{}
		if err := c.Get(ctx, types.NamespacedName{Name: name}, crd); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return "", errors.Wrapf(err, "cannot get CustomResourceDefinition %s", name)
		}
		defines, err := Defines(ctx, c, crd, uids)
		if err != nil {
			return "", err
		}
		if !defines {
			continue
		}
		empty, err := Empty(ctx, objects, crd)
		if err != nil {
			return "", err
		}
		if !empty {
			return name, nil
		}
	}
	return "", nil
}

// CRDs returns the names of the CRDs a revision's objects generate. A CRD or
// MRD generates a CRD with its own name. An XRD generates one with its own
// name, and one for its claims if it offers them.
func CRDs(ctx context.Context, c client.Reader, rev v1.PackageRevision) ([]string, error) {
	var out []string
	for _, ref := range rev.GetPackageRevisionStatus().ObjectRefs {
		switch ref.Kind {
		case "CustomResourceDefinition", "ManagedResourceDefinition":
			out = append(out, ref.Name)
		case "CompositeResourceDefinition":
			out = append(out, ref.Name)
			xrd := &xpv1.CompositeResourceDefinition{}
			if err := c.Get(ctx, types.NamespacedName{Name: ref.Name}, xrd); err != nil {
				if kerrors.IsNotFound(err) {
					continue
				}
				return nil, errors.Wrapf(err, "cannot get CompositeResourceDefinition %s", ref.Name)
			}
			if xrd.OffersClaim() {
				out = append(out, xrd.Spec.ClaimNames.Plural+"."+xrd.Spec.Group)
			}
		}
	}
	return out, nil
}

// Defines returns true if one of the supplied revisions controls a CRD, or
// controls the MRD or XRD that controls it.
func Defines(ctx context.Context, c client.Reader, crd *extv1.CustomResourceDefinition, revs map[types.UID]bool) (bool, error) {
	ref := metav1.GetControllerOf(crd)
	if ref == nil {
		return false, nil
	}
	if revs[ref.UID] {
		return true, nil
	}

	var gen client.Object
	switch ref.Kind {
	case "ManagedResourceDefinition":
		gen = &extv1alpha1.ManagedResourceDefinition{}
	case "CompositeResourceDefinition":
		gen = &xpv1.CompositeResourceDefinition{}
	default:
		return false, nil
	}
	if err := c.Get(ctx, types.NamespacedName{Name: ref.Name}, gen); err != nil {
		return false, errors.Wrapf(resource.IgnoreNotFound(err), "cannot get %s %s", ref.Kind, ref.Name)
	}
	gc := metav1.GetControllerOf(gen)
	return gc != nil && revs[gc.UID], nil
}

// Empty returns true if no objects of a CRD's kind exist.
func Empty(ctx context.Context, objects client.Reader, crd *extv1.CustomResourceDefinition) (bool, error) {
	var version string
	for _, v := range crd.Spec.Versions {
		if v.Served {
			version = v.Name
		}
		if v.Served && v.Storage {
			break
		}
	}
	if version == "" {
		// Nothing can create or read objects of a kind no version serves.
		return true, nil
	}

	// We only need to know whether any object exists, so we read only
	// the metadata of at most one.
	l := &metav1.PartialObjectMetadataList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Group: crd.Spec.Group, Version: version, Kind: crd.Spec.Names.ListKind})
	if err := objects.List(ctx, l, client.Limit(1)); err != nil {
		if kerrors.IsForbidden(err) {
			// Crossplane can only read a package's APIs if the RBAC
			// manager granted it access. Without it, don't block
			// deleting the package forever.
			return true, nil
		}
		return false, errors.Wrapf(err, "cannot list %s", crd.GetName())
	}
	return len(l.Items) == 0, nil
}

// RemoveFinalizers removes the finalizer from every provider and
// configuration. The other package manager doesn't know the finalizer, so it
// would block deleting a package forever after LockRevisions are turned off.
// It tries every package, and returns the errors it hit.
func RemoveFinalizers(ctx context.Context, c client.Client) error {
	var errs []error
	for _, l := range []v1.PackageList{&v1.ProviderList{}, &v1.ConfigurationList{}} {
		if err := c.List(ctx, l); err != nil {
			errs = append(errs, errors.Wrap(err, "cannot list packages"))
			continue
		}
		for _, p := range l.GetPackages() {
			if !meta.FinalizerExists(p, Finalizer) {
				continue
			}
			err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				if err := c.Get(ctx, types.NamespacedName{Name: p.GetName()}, p); err != nil {
					return err
				}
				meta.RemoveFinalizer(p, Finalizer)
				return c.Update(ctx, p)
			})
			if resource.IgnoreNotFound(err) != nil {
				errs = append(errs, errors.Wrapf(err, "cannot remove finalizer from %s", p.GetName()))
			}
		}
	}
	return errors.Join(errs...)
}
