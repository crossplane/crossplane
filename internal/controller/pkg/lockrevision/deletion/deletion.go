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
	"slices"
	"strings"
	"time"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

// Finalizer the package manager puts on providers and configurations. It
// removes it once the APIs the package defines hold no objects.
const Finalizer = "pkg.crossplane.io/wait-for-empty-apis"

const (
	timeout = 2 * time.Minute

	// How often to check whether a deleted package's APIs are empty.
	wait = 5 * time.Second
)

// A Reconciler makes deleting packages of one kind wait until their APIs are
// empty.
type Reconciler struct {
	client client.Client

	// reader reads objects of the package's APIs without caching them.
	reader client.Reader

	newPkg  func() v1.Package
	newRevs func() v1.PackageRevisionList
	log     logging.Logger
	record  event.Recorder
}

// Setup adds a controller that makes deleting providers and configurations
// wait until their APIs are empty. A function defines no APIs.
func Setup(mgr ctrl.Manager, log logging.Logger, o controller.Options, filters ...event.FilterFn) error {
	for _, k := range []struct {
		name    string
		pkg     client.Object
		newPkg  func() v1.Package
		newRevs func() v1.PackageRevisionList
	}{
		{"provider", &v1.Provider{}, func() v1.Package { return &v1.Provider{} }, func() v1.PackageRevisionList { return &v1.ProviderRevisionList{} }},
		{"configuration", &v1.Configuration{}, func() v1.Package { return &v1.Configuration{} }, func() v1.PackageRevisionList { return &v1.ConfigurationRevisionList{} }},
	} {
		name := "lockrevision/deletion/" + k.name
		r := &Reconciler{
			client:  mgr.GetClient(),
			reader:  mgr.GetAPIReader(),
			newPkg:  k.newPkg,
			newRevs: k.newRevs,
			log:     log.WithValues("controller", name),
			record:  event.NewAPIRecorder(mgr.GetEventRecorderFor(name), filters...),
		}
		if err := ctrl.NewControllerManagedBy(mgr).
			Named(name).
			For(k.pkg).
			WithOptions(o).
			Complete(errors.WithSilentRequeueOnConflict(r)); err != nil {
			return errors.Wrapf(err, "cannot set up the %s deletion controller", k.name)
		}
	}
	return nil
}

// Reconcile a package's deletion.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	p := r.newPkg()
	if err := r.client.Get(ctx, req.NamespacedName, p); err != nil {
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get package")
	}

	if !meta.WasDeleted(p) {
		if meta.FinalizerExists(p, Finalizer) {
			return reconcile.Result{}, nil
		}
		meta.AddFinalizer(p, Finalizer)
		return reconcile.Result{}, errors.Wrap(r.client.Update(ctx, p), "cannot add finalizer")
	}
	if !meta.FinalizerExists(p, Finalizer) {
		return reconcile.Result{}, nil
	}

	inUse, err := r.inUse(ctx, p)
	if err != nil {
		return reconcile.Result{}, err
	}
	if len(inUse) > 0 {
		r.record.Event(p, event.Normal("Delete", fmt.Sprintf("Waiting for these APIs to hold no objects: %s", strings.Join(inUse, ", "))))
		return reconcile.Result{RequeueAfter: wait}, nil
	}

	meta.RemoveFinalizer(p, Finalizer)
	return reconcile.Result{}, errors.Wrap(r.client.Update(ctx, p), "cannot remove finalizer")
}

// inUse returns the APIs a package defines that hold objects. A package
// defines an API if one of its revisions controls the API's CRD, or controls
// the MRD or XRD that generates it.
func (r *Reconciler) inUse(ctx context.Context, p v1.Package) ([]string, error) {
	revs := r.newRevs()
	if err := r.client.List(ctx, revs, client.MatchingLabels{v1.LabelParentPackage: p.GetName()}); err != nil {
		return nil, errors.Wrap(err, "cannot list package revisions")
	}
	uids := map[types.UID]bool{}
	names := map[string]bool{}
	for _, rev := range revs.GetRevisions() {
		if !metav1.IsControlledBy(rev, p) {
			continue
		}
		uids[rev.GetUID()] = true
		crds, err := r.crds(ctx, rev)
		if err != nil {
			return nil, err
		}
		for _, name := range crds {
			names[name] = true
		}
	}

	var out []string
	for name := range names {
		crd := &extv1.CustomResourceDefinition{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: name}, crd); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return nil, errors.Wrapf(err, "cannot get CustomResourceDefinition %s", name)
		}
		defines, err := r.defines(ctx, crd, uids)
		if err != nil {
			return nil, err
		}
		if !defines {
			continue
		}
		empty, err := r.empty(ctx, crd)
		if err != nil {
			return nil, err
		}
		if !empty {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// crds returns the names of the CRDs a revision's objects generate.
func (r *Reconciler) crds(ctx context.Context, rev v1.PackageRevision) ([]string, error) {
	var out []string
	for _, ref := range rev.GetPackageRevisionStatus().ObjectRefs {
		switch ref.Kind {
		case "CustomResourceDefinition", "ManagedResourceDefinition":
			// Each generates a CRD with its own name.
			out = append(out, ref.Name)
		case "CompositeResourceDefinition":
			// An XRD generates a CRD with its own name, and one for
			// its claims.
			out = append(out, ref.Name)
			claims, err := r.claimCRD(ctx, ref.APIVersion, ref.Name)
			if err != nil {
				return nil, err
			}
			if claims != "" {
				out = append(out, claims)
			}
		}
	}
	return out, nil
}

// claimCRD returns the name of the CRD an XRD generates for its claims, if it
// offers claims.
func (r *Reconciler) claimCRD(ctx context.Context, apiVersion, name string) (string, error) {
	xrd := &unstructured.Unstructured{}
	xrd.SetAPIVersion(apiVersion)
	xrd.SetKind("CompositeResourceDefinition")
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, xrd); err != nil {
		return "", errors.Wrapf(resource.IgnoreNotFound(err), "cannot get CompositeResourceDefinition %s", name)
	}
	plural, _, _ := unstructured.NestedString(xrd.Object, "spec", "claimNames", "plural")
	group, _, _ := unstructured.NestedString(xrd.Object, "spec", "group")
	if plural == "" || group == "" {
		return "", nil
	}
	return plural + "." + group, nil
}

// defines returns true if one of the supplied revisions controls a CRD, or
// controls the MRD or XRD that controls it.
func (r *Reconciler) defines(ctx context.Context, crd *extv1.CustomResourceDefinition, revs map[types.UID]bool) (bool, error) {
	c := metav1.GetControllerOf(crd)
	if c == nil {
		return false, nil
	}
	if revs[c.UID] {
		return true, nil
	}
	if c.Kind != "ManagedResourceDefinition" && c.Kind != "CompositeResourceDefinition" {
		return false, nil
	}
	gen := &unstructured.Unstructured{}
	gen.SetAPIVersion(c.APIVersion)
	gen.SetKind(c.Kind)
	if err := r.client.Get(ctx, types.NamespacedName{Name: c.Name}, gen); err != nil {
		return false, errors.Wrapf(resource.IgnoreNotFound(err), "cannot get %s %s", c.Kind, c.Name)
	}
	gc := metav1.GetControllerOf(gen)
	return gc != nil && revs[gc.UID], nil
}

// empty returns true if no objects of a CRD's kind exist.
func (r *Reconciler) empty(ctx context.Context, crd *extv1.CustomResourceDefinition) (bool, error) {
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
	l := &unstructured.UnstructuredList{}
	l.SetAPIVersion(crd.Spec.Group + "/" + version)
	l.SetKind(crd.Spec.Names.ListKind)
	if err := r.reader.List(ctx, l, client.Limit(1)); err != nil {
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
// configuration. The current package manager doesn't know the finalizer, so
// it would block deleting a package forever after LockRevisions are turned
// off. It tries every package, and returns the errors it hit.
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
