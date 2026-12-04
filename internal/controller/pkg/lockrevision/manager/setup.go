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
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

// Setup adds the controller that plans the control plane's packages. It
// reconciles the whole control plane as one request, whatever changed. It
// starts once the supplied function returns, for example once adoption has
// locked the packages the control plane already runs, so it never plans from
// a control plane it doesn't know.
func Setup(mgr ctrl.Manager, r *Reconciler, before func(ctx context.Context) error, o controller.Options) error {
	name := "lockrevision/manager"

	// One reconcile at a time. The reconciler plans the whole control
	// plane, so concurrent reconciles would race each other.
	o.MaxConcurrentReconciles = 1
	o.Reconciler = errors.WithSilentRequeueOnConflict(r)
	o.DefaultFromConfig(mgr.GetControllerOptions())
	c, err := controller.NewUnmanaged(name, o)
	if err != nil {
		return errors.Wrap(err, "cannot create controller")
	}

	for _, s := range []source.Source{
		watch(mgr, &v1.Provider{}),
		watch(mgr, &v1.Configuration{}),
		watch(mgr, &v1.Function{}),
		watch(mgr, &v1.ProviderRevision{}),
		watch(mgr, &v1.ConfigurationRevision{}),
		watch(mgr, &v1.FunctionRevision{}),
		watch(mgr, &v1alpha1.LockRevision{}),
		watch(mgr, &v1beta1.ImageConfig{}),
	} {
		if err := c.Watch(s); err != nil {
			return errors.Wrap(err, "cannot watch packages")
		}
	}

	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if err := before(ctx); err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // We're stopping, which is why it failed.
			}
			return err
		}
		return c.Start(ctx)
	}))
}

// watch returns a source that enqueues the one request the package manager
// reconciles whenever an object of the supplied kind changes.
func watch[T client.Object](mgr ctrl.Manager, o T) source.Source {
	return source.Kind(mgr.GetCache(), o, handler.TypedEnqueueRequestsFromMapFunc(func(context.Context, T) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: "packages"}}}
	}))
}
