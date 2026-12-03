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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	xpv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
)

// Setup adds a controller that activates LockRevisions.
func Setup(mgr ctrl.Manager, r *Reconciler, o controller.Options) error {
	// Activation waits on the packages, revisions, and schemas a
	// LockRevision changes. Only one LockRevision activates or contracts at
	// a time, so a change to any of them reconciles that one.
	working := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		l := &v1alpha1.LockRevisionList{}
		if err := mgr.GetClient().List(ctx, l); err != nil {
			return nil
		}
		var out []reconcile.Request
		for _, lr := range []*v1alpha1.LockRevision{history.Activating(l.Items), history.Contracting(l.Items)} {
			if lr != nil {
				out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(lr)})
			}
		}
		return out
	})

	return ctrl.NewControllerManagedBy(mgr).
		Named("lockrevision/activation").
		For(&v1alpha1.LockRevision{}).
		Watches(&v1.ProviderRevision{}, working).
		Watches(&v1.ConfigurationRevision{}, working).
		Watches(&v1.FunctionRevision{}, working).
		Watches(&v1.Provider{}, working).
		Watches(&v1.Configuration{}, working).
		Watches(&v1.Function{}, working).
		Watches(&extv1.CustomResourceDefinition{}, working).
		Watches(&extv1alpha1.ManagedResourceDefinition{}, working).
		Watches(&xpv1.CompositeResourceDefinition{}, working).
		WithOptions(o).
		Complete(errors.WithSilentRequeueOnConflict(r))
}

// RemoveFinalizers removes activation's finalizer from every LockRevision.
// Crossplane calls it when it starts without LockRevisions, because nothing
// else would remove the finalizer, and nobody could delete a LockRevision
// that has it. It tries every LockRevision, and returns the errors it hit.
func RemoveFinalizers(ctx context.Context, c client.Client) error {
	l := &v1alpha1.LockRevisionList{}
	if err := c.List(ctx, l); err != nil {
		return errors.Wrap(err, "cannot list LockRevisions")
	}
	var errs []error
	for i := range l.Items {
		lr := &l.Items[i]
		if !meta.FinalizerExists(lr, v1alpha1.FinalizerActivation) {
			continue
		}
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := c.Get(ctx, types.NamespacedName{Name: lr.GetName()}, lr); err != nil {
				return err
			}
			meta.RemoveFinalizer(lr, v1alpha1.FinalizerActivation)
			return c.Update(ctx, lr)
		})
		if resource.IgnoreNotFound(err) != nil {
			errs = append(errs, errors.Wrapf(err, "cannot remove finalizer from LockRevision %s", lr.GetName()))
		}
	}
	return errors.Join(errs...)
}
