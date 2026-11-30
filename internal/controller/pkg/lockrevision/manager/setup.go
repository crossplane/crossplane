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

package manager

import (
	"context"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

// Setup adds the controller that plans the control plane's packages. It
// reconciles the whole control plane as one request, whatever changed.
func Setup(mgr ctrl.Manager, r *Reconciler, o controller.Options) error {
	one := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: "packages"}}}
	})

	// One reconcile at a time. The reconciler plans the whole control
	// plane, so concurrent reconciles would race each other.
	o.MaxConcurrentReconciles = 1

	return ctrl.NewControllerManagedBy(mgr).
		Named("lockrevision/manager").
		Watches(&v1.Provider{}, one).
		Watches(&v1.Configuration{}, one).
		Watches(&v1.Function{}, one).
		Watches(&v1.ProviderRevision{}, one).
		Watches(&v1.ConfigurationRevision{}, one).
		Watches(&v1.FunctionRevision{}, one).
		Watches(&v1alpha1.LockRevision{}, one).
		Watches(&v1beta1.ImageConfig{}, one).
		WithOptions(o).
		Complete(errors.WithSilentRequeueOnConflict(r))
}
