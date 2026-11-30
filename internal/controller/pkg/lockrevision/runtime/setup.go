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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

// Setup adds controllers that run provider and function runtimes, and a
// controller that runs the objects every revision of a provider shares.
func Setup(mgr ctrl.Manager, namespace, serviceAccount string, providers, functions bool, log logging.Logger, o controller.Options) error {
	c := mgr.GetClient()
	cs := xpkg.NewImageConfigStore(c, namespace)

	type kind struct {
		name   string
		newRev func() v1.PackageRevisionWithRuntime
		list   func() v1.PackageRevisionList
	}
	var kinds []kind
	if providers {
		kinds = append(kinds, kind{"providerrevision", func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} }, func() v1.PackageRevisionList { return &v1.ProviderRevisionList{} }})
	}
	if functions {
		kinds = append(kinds, kind{"functionrevision", func() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} }, func() v1.PackageRevisionList { return &v1.FunctionRevisionList{} }})
	}

	for _, k := range kinds {
		name := "lockrevision/runtime/" + k.name
		r := NewReconciler(c, mgr.GetAPIReader(), cs, namespace, serviceAccount, k.newRev, log.WithValues("controller", name))
		all := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
			l := k.list()
			if err := c.List(ctx, l); err != nil {
				return nil
			}
			out := make([]reconcile.Request, 0, len(l.GetRevisions()))
			for _, rev := range l.GetRevisions() {
				out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rev)})
			}
			return out
		})
		b := ctrl.NewControllerManagedBy(mgr).
			Named(name).
			For(k.newRev()).
			Owns(&appsv1.Deployment{}).
			Owns(&corev1.Service{}).
			Owns(&corev1.Secret{}).
			Owns(&corev1.ServiceAccount{}).
			Watches(&v1beta1.DeploymentRuntimeConfig{}, all).
			Watches(&v1beta1.ImageConfig{}, all)
		if k.name == "providerrevision" {
			// A safe-start provider's runtime scales up when the first MRD
			// its revision controls activates.
			b = b.Watches(&extv1alpha1.ManagedResourceDefinition{},
				handler.EnqueueRequestForOwner(mgr.GetScheme(), mgr.GetRESTMapper(), &v1.ProviderRevision{}, handler.OnlyControllerOwner()),
				builder.WithPredicates(mrdActivationChanged()))
		}
		if err := b.WithOptions(o).Complete(errors.WithSilentRequeueOnConflict(r)); err != nil {
			return err
		}
	}

	if !providers {
		return nil
	}
	providersOf := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		l := &v1.ProviderList{}
		if err := c.List(ctx, l); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(l.Items))
		for _, p := range l.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&p)})
		}
		return out
	})
	return ctrl.NewControllerManagedBy(mgr).
		Named("lockrevision/runtime/provider").
		For(&v1.Provider{}).
		Watches(&v1.ProviderRevision{}, handler.EnqueueRequestForOwner(mgr.GetScheme(), mgr.GetRESTMapper(), &v1.Provider{}, handler.OnlyControllerOwner())).
		Watches(&v1beta1.DeploymentRuntimeConfig{}, providersOf).
		Watches(&v1beta1.ImageConfig{}, providersOf).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		WithOptions(o).
		Complete(errors.WithSilentRequeueOnConflict(NewProviderReconciler(c, cs, namespace)))
}

// mrdActivationChanged accepts MRD events that may change whether a safe-start
// provider's runtime should run: an MRD's state, or which revision controls
// it, changing. It ignores status updates, which are frequent.
func mrdActivationChanged() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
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
