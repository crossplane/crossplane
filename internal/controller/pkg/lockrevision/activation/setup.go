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

package activation

import (
	"context"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	xpv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

// Setup adds a controller that activates LockRevisions.
func Setup(mgr ctrl.Manager, r *Reconciler, o controller.Options) error {
	// Activation reacts to changes to the objects it waits on by
	// reconciling every LockRevision that hasn't finished.
	all := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		l := &v1alpha1.LockRevisionList{}
		if err := mgr.GetClient().List(ctx, l); err != nil {
			return nil
		}
		var out []reconcile.Request
		for _, lr := range l.Items {
			if lr.Status.Phase == v1alpha1.PhaseDone {
				continue
			}
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&lr)})
		}
		return out
	})

	return ctrl.NewControllerManagedBy(mgr).
		Named("lockrevision/activation").
		For(&v1alpha1.LockRevision{}).
		Watches(&v1.ProviderRevision{}, all).
		Watches(&v1.ConfigurationRevision{}, all).
		Watches(&v1.FunctionRevision{}, all).
		Watches(&v1.Provider{}, all).
		Watches(&v1.Configuration{}, all).
		Watches(&v1.Function{}, all).
		Watches(&extv1.CustomResourceDefinition{}, all).
		Watches(&extv1alpha1.ManagedResourceDefinition{}, all).
		Watches(&xpv1.CompositeResourceDefinition{}, all).
		WithOptions(o).
		Complete(errors.WithSilentRequeueOnConflict(r))
}
