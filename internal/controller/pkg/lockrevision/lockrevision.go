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

// Package lockrevision is the LockRevision package manager. It plans each
// change to a control plane's packages as an immutable LockRevision, then
// activates the LockRevision in phases.
package lockrevision

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/activation"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/adoption"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/deletion"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/manager"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/revision"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/runtime"
)

// Defaults for the LockRevision package manager's timings.
const (
	DefaultActivationDeadline    = 10 * time.Minute
	DefaultReadyFor              = time.Minute
	DefaultMaxConcurrentHandoffs = 5
)

// Setup the LockRevision package manager's controllers.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	if o.ActivationDeadline == 0 {
		o.ActivationDeadline = DefaultActivationDeadline
	}
	if o.ReadyFor == 0 {
		o.ReadyFor = DefaultReadyFor
	}
	if o.MaxConcurrentHandoffs == 0 {
		o.MaxConcurrentHandoffs = DefaultMaxConcurrentHandoffs
	}
	reg := content.NewRegistry(o.Client)
	ro := o.ForControllerRuntime()

	pl := plan.NewPlanner(reg, o.Versioner, manager.NewValidator(mgr.GetClient(), apply.New(mgr.GetClient(), o.Namespace), o.Namespace))
	ml := o.Logger.WithValues("controller", "lockrevision/manager")
	mr := event.NewAPIRecorder(mgr.GetEventRecorderFor("lockrevision/manager"), o.EventFilterFunctions...)
	m := manager.NewReconciler(mgr.GetClient(), o.PollInterval,
		manager.WithPlanner(pl),
		manager.WithHoldTracker(manager.NewBackoffTracker(5*time.Second, 5*time.Minute)),
		manager.WithRefresher(manager.NewIntervalRefresher(o.PollInterval)),
		manager.WithLogger(ml),
		manager.WithRecorder(mr))
	// Like the runtime controller, adoption reads pods without a cache,
	// which would need access to every pod in the cluster.
	ad := adoption.NewAdopter(mgr.GetClient(), reg,
		adoption.WithRuntimeDigester(adoption.NewPodDigester(mgr.GetAPIReader(), o.Namespace)),
		adoption.WithLogger(ml),
		adoption.WithRecorder(mr))
	if err := manager.Setup(mgr, m, ad.Adopt, ro); err != nil {
		return errors.Wrap(err, "cannot set up the package manager controller")
	}

	ao := activation.Options{
		Namespace:             o.Namespace,
		Deadline:              o.ActivationDeadline,
		ReadyFor:              o.ReadyFor,
		MaxConcurrentHandoffs: o.MaxConcurrentHandoffs,
		External:              map[string]bool{},
	}
	for _, k := range []string{v1.ProviderKind, v1.FunctionKind} {
		ao.External[k] = o.PackageRuntime.For(k) == controller.PackageRuntimeExternal
	}
	a := activation.NewReconciler(mgr.GetClient(), ao,
		activation.WithAPIReader(mgr.GetAPIReader()),
		activation.WithFetcher(reg),
		activation.WithApplier(apply.New(mgr.GetClient(), o.Namespace)),
		activation.WithImageConfigStore(xpkg.NewImageConfigStore(mgr.GetClient(), o.Namespace)),
		activation.WithLogger(o.Logger.WithValues("controller", "lockrevision/activation")),
		activation.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor("lockrevision/activation"), o.EventFilterFunctions...)))
	if err := activation.Setup(mgr, a, ro); err != nil {
		return errors.Wrap(err, "cannot set up the activation controller")
	}

	if err := revision.Setup(mgr, reg, o); err != nil {
		return errors.Wrap(err, "cannot set up the revision controllers")
	}

	if err := deletion.Setup(mgr, o); err != nil {
		return errors.Wrap(err, "cannot set up the deletion controllers")
	}

	if err := runtime.Setup(mgr, o); err != nil {
		return errors.Wrap(err, "cannot set up the runtime controllers")
	}
	return nil
}

// Relinquish hands a control plane back to the package manager that runs
// without LockRevisions. Crossplane calls it when it starts without them.
//
// It ends what the LockRevision package manager was doing, because the other
// package manager will change the packages it was doing it to. It deletes each
// LockRevision that hasn't started, or that's activating, aborting, or rolling
// forward. Adoption locks whatever the other package manager runs when
// LockRevisions turn on again, but it adopts nothing while a LockRevision is
// activating or about to. A LockRevision that's contracting schemas stops, and
// keeps the fields and versions it hasn't removed yet, which a package the
// other package manager installs may use.
//
// It also removes the LockRevision package manager's finalizers from every
// provider, configuration, and LockRevision. Nothing else would remove them,
// and nobody could delete an object that has one.
//
// It tries every object, and returns the errors it hit.
//
// TODO(negz): Delete with the old package manager.
func Relinquish(ctx context.Context, c client.Client) error {
	var errs []error
	remove := func(o client.Object, finalizer, desc string) {
		if !meta.FinalizerExists(o, finalizer) {
			return
		}
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := c.Get(ctx, types.NamespacedName{Name: o.GetName()}, o); err != nil {
				return err
			}
			meta.RemoveFinalizer(o, finalizer)
			return c.Update(ctx, o)
		})
		if resource.IgnoreNotFound(err) != nil {
			errs = append(errs, errors.Wrapf(err, "cannot remove finalizer from %s", desc))
		}
	}

	for _, l := range []v1.PackageList{&v1.ProviderList{}, &v1.ConfigurationList{}} {
		if err := c.List(ctx, l); err != nil {
			errs = append(errs, errors.Wrap(err, "cannot list packages"))
			continue
		}
		for _, p := range l.GetPackages() {
			remove(p, deletion.Finalizer, p.GetName())
		}
	}

	l := &v1alpha1.LockRevisionList{}
	if err := c.List(ctx, l); err != nil {
		return errors.Join(append(errs, errors.Wrap(err, "cannot list LockRevisions"))...)
	}
	for i := range l.Items {
		lr := &l.Items[i]
		if lr.Status.Phase == v1alpha1.PhaseContract {
			err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				if err := c.Get(ctx, types.NamespacedName{Name: lr.GetName()}, lr); err != nil {
					return err
				}
				lr.Status.Phase = v1alpha1.PhaseDone
				lr.Status.Migration = nil
				lr.SetConditions(lr.GetCondition(v1alpha1.TypeActive).WithMessage("Gave up contracting schemas because LockRevisions were turned off"))
				return c.Status().Update(ctx, lr)
			})
			if resource.IgnoreNotFound(err) != nil {
				errs = append(errs, errors.Wrapf(err, "cannot stop LockRevision %s contracting schemas", lr.GetName()))
			}
		}
		end := !history.IsStarted(lr) || history.IsActivating(lr)
		remove(lr, v1alpha1.FinalizerActivation, "LockRevision "+lr.GetName())
		if !end {
			continue
		}
		if err := EndActivation(ctx, c, lr); err != nil {
			errs = append(errs, errors.Wrapf(err, "cannot end LockRevision %s", lr.GetName()))
		}
	}
	return errors.Join(errs...)
}

// EndActivation ends a LockRevision that's activating or hasn't started. It
// deletes the LockRevision, and marks it failed if it was activating.
//
// TODO(negz): Delete with the old package manager.
func EndActivation(ctx context.Context, c client.Client, lr *v1alpha1.LockRevision) error {
	if err := c.Delete(ctx, lr); resource.IgnoreNotFound(err) != nil {
		return errors.Wrap(err, "cannot delete LockRevision")
	}
	if !history.IsActivating(lr) {
		return nil
	}

	// Another finalizer may keep a LockRevision we delete. If LockRevisions
	// were turned on again before it was gone, adoption would wait for it to
	// finish activating, and activation would abort it or roll it forward,
	// starting runtimes beside the ones the other package manager runs. So
	// we mark it failed. We do so after deleting it, because a failed
	// LockRevision that isn't deleted holds back the changes it made.
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, types.NamespacedName{Name: lr.GetName()}, lr); err != nil {
			return err
		}
		lr.SetConditions(v1alpha1.Failed().WithMessage("Ended because LockRevisions were turned off"))
		return c.Status().Update(ctx, lr)
	})
	return errors.Wrap(resource.IgnoreNotFound(err), "cannot mark LockRevision failed")
}
