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

package runtime

import (
	"context"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	cevent "sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
)

// Setup adds controllers that run provider and function runtimes, and a
// controller that runs the objects every revision of a provider shares. It
// runs only the kinds of runtime Crossplane runs as Deployments.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	c := mgr.GetClient()
	cs := xpkg.NewImageConfigStore(c, o.Namespace)
	providers := o.PackageRuntime.For(v1.ProviderKind) == controller.PackageRuntimeDeployment
	functions := o.PackageRuntime.For(v1.FunctionKind) == controller.PackageRuntimeDeployment

	type kind struct {
		name    string
		pkgKind string
		newRev  func() v1.PackageRevisionWithRuntime
		list    func() v1.PackageRevisionList
	}
	var kinds []kind
	if providers {
		kinds = append(kinds, kind{"providerrevision", v1.ProviderKind, func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} }, func() v1.PackageRevisionList { return &v1.ProviderRevisionList{} }})
	}
	if functions {
		kinds = append(kinds, kind{"functionrevision", v1.FunctionKind, func() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} }, func() v1.PackageRevisionList { return &v1.FunctionRevisionList{} }})
	}

	for _, k := range kinds {
		name := "lockrevision/runtime/" + k.name
		r := NewReconciler(c, k.newRev,
			WithPodReader(mgr.GetAPIReader()),
			WithImageConfigStore(cs),
			WithApplier(NewAPIApplier(c)),
			WithNamespace(o.Namespace),
			WithServiceAccount(o.ServiceAccount),
			WithLogger(o.Logger.WithValues("controller", name)),
			WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)))
		revisions := func(ctx context.Context) ([]ConfigUser, error) {
			l := k.list()
			if err := c.List(ctx, l); err != nil {
				return nil, err
			}
			out := make([]ConfigUser, 0, len(l.GetRevisions()))
			for _, rev := range l.GetRevisions() {
				rr, ok := rev.(v1.PackageRevisionWithRuntime)
				if !ok {
					continue
				}
				out = append(out, ConfigUser{
					Name:          rev.GetName(),
					RuntimeConfig: rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference,
					Package:       rev.GetPackageRevisionSpec().Package,
					Resolved:      rev.GetPackageRevisionStatus().ResolvedPackage,
				})
			}
			return out, nil
		}
		b := ctrl.NewControllerManagedBy(mgr).
			Named(name).
			For(k.newRev()).
			Owns(&appsv1.Deployment{}).
			Owns(&corev1.Service{}).
			Owns(&corev1.Secret{}).
			Owns(&corev1.ServiceAccount{}).
			Watches(&v1beta1.DeploymentRuntimeConfig{}, handler.EnqueueRequestsFromMapFunc(UsersOfRuntimeConfig(cs, revisions))).
			Watches(&v1beta1.ImageConfig{}, handler.EnqueueRequestsFromMapFunc(UsersOfImageConfig(revisions))).
			Watches(&v1alpha1.LockRevision{}, handler.EnqueueRequestsFromMapFunc(lockedBy(k.pkgKind)), builder.WithPredicates(created()))
		if k.name == "providerrevision" {
			// A safe-start provider's runtime scales up when the first MRD
			// its revision controls activates.
			b = b.Watches(&extv1alpha1.ManagedResourceDefinition{},
				handler.EnqueueRequestForOwner(mgr.GetScheme(), mgr.GetRESTMapper(), &v1.ProviderRevision{}, handler.OnlyControllerOwner()),
				builder.WithPredicates(mrdActivationChanged()))
		}
		if err := b.WithOptions(o.ForControllerRuntime()).Complete(errors.WithSilentRequeueOnConflict(r)); err != nil {
			return errors.Wrapf(err, "cannot set up the %s runtime controller", k.name)
		}
	}

	if !providers {
		return nil
	}
	name := "lockrevision/runtime/provider"
	r := NewProviderReconciler(c,
		WithProviderImageConfigStore(cs),
		WithProviderApplier(NewAPIApplier(c)),
		WithProviderNamespace(o.Namespace),
		WithProviderLogger(o.Logger.WithValues("controller", name)),
		WithProviderRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)))
	providerList := func(ctx context.Context) ([]ConfigUser, error) {
		l := &v1.ProviderList{}
		if err := c.List(ctx, l); err != nil {
			return nil, err
		}
		out := make([]ConfigUser, 0, len(l.Items))
		for _, p := range l.Items {
			out = append(out, ConfigUser{
				Name:          p.GetName(),
				RuntimeConfig: p.Spec.RuntimeConfigReference,
				Package:       p.Spec.Package,
				Resolved:      p.Status.ResolvedPackage,
			})
		}
		return out, nil
	}
	return errors.Wrap(ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.Provider{}).
		// A provider runs nothing until it has a revision. Its
		// revisions' status changes often, and changes nothing here.
		Watches(&v1.ProviderRevision{},
			handler.EnqueueRequestForOwner(mgr.GetScheme(), mgr.GetRESTMapper(), &v1.Provider{}, handler.OnlyControllerOwner()),
			builder.WithPredicates(predicate.Funcs{UpdateFunc: func(cevent.UpdateEvent) bool { return false }})).
		Watches(&v1beta1.DeploymentRuntimeConfig{}, handler.EnqueueRequestsFromMapFunc(UsersOfRuntimeConfig(cs, providerList))).
		Watches(&v1beta1.ImageConfig{}, handler.EnqueueRequestsFromMapFunc(UsersOfImageConfig(providerList))).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(r)), "cannot set up the provider runtime controller")
}

// A ConfigUser is a provider or function revision, or a provider, whose
// runtime a DeploymentRuntimeConfig configures.
type ConfigUser struct {
	// Name of the object.
	Name string

	// RuntimeConfig the object references.
	RuntimeConfig *v1.RuntimeConfigReference

	// Package the object installs, and where it comes from after
	// ImageConfig rewriting.
	Package  string
	Resolved string
}

// UsersOfRuntimeConfig returns a function that returns requests for the
// supplied users of a DeploymentRuntimeConfig, either because they reference
// it, or because an ImageConfig chooses it for their package. It returns
// requests for all of them if it can't tell.
func UsersOfRuntimeConfig(cs ImageConfigStore, list func(ctx context.Context) ([]ConfigUser, error)) handler.MapFunc {
	return func(ctx context.Context, o client.Object) []reconcile.Request {
		users, err := list(ctx)
		if err != nil {
			return nil
		}
		var out []reconcile.Request
		for _, u := range users {
			name, _, err := ConfigName(ctx, cs, u.RuntimeConfig, u.Resolved)
			if err == nil && name != o.GetName() {
				continue
			}
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: u.Name}})
		}
		return out
	}
}

// UsersOfImageConfig returns a function that returns requests for the supplied
// users whose package an ImageConfig matches. An ImageConfig may choose a
// user's runtime config, or the pull secret its runtime pulls with.
func UsersOfImageConfig(list func(ctx context.Context) ([]ConfigUser, error)) handler.MapFunc {
	return func(ctx context.Context, o client.Object) []reconcile.Request {
		ic, ok := o.(*v1beta1.ImageConfig)
		if !ok {
			return nil
		}
		users, err := list(ctx)
		if err != nil {
			return nil
		}
		var out []reconcile.Request
		for _, u := range users {
			if slices.ContainsFunc(ic.Spec.MatchImages, func(m v1beta1.ImageMatch) bool {
				return strings.HasPrefix(u.Package, m.Prefix) || strings.HasPrefix(u.Resolved, m.Prefix)
			}) {
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: u.Name}})
			}
		}
		return out
	}
}

// mrdActivationChanged accepts MRD events that may change whether a safe-start
// provider's runtime should run: an MRD's state, or which revision controls
// it, changing. It ignores status updates, which are frequent.
func mrdActivationChanged() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e cevent.UpdateEvent) bool {
			o, ok := e.ObjectOld.(*extv1alpha1.ManagedResourceDefinition)
			if !ok {
				return true
			}
			n, ok := e.ObjectNew.(*extv1alpha1.ManagedResourceDefinition)
			if !ok {
				return true
			}
			oc, nc := metav1.GetControllerOf(o), metav1.GetControllerOf(n)
			if (oc == nil) != (nc == nil) || (oc != nil && oc.UID != nc.UID) {
				return true
			}
			return o.Spec.State != n.Spec.State
		},
	}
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

// created accepts only create events. A LockRevision's packages can't change,
// so only creating one can pin a revision to a digest.
func created() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc:  func(cevent.UpdateEvent) bool { return false },
		DeleteFunc:  func(cevent.DeleteEvent) bool { return false },
		GenericFunc: func(cevent.GenericEvent) bool { return false },
	}
}
