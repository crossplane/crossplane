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
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/activation"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/adoption"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/deletion"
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
	f := content.NewFetcher(o.Client)
	ro := o.ForControllerRuntime()

	reg := manager.NewRegistry(f)
	pl := plan.NewPlanner(reg, o.Versioner, manager.NewValidator(mgr.GetClient(), apply.New(mgr.GetClient(), o.Namespace), o.Namespace))
	ml := o.Logger.WithValues("controller", "lockrevision/manager")
	mr := event.NewAPIRecorder(mgr.GetEventRecorderFor("lockrevision/manager"), o.EventFilterFunctions...)
	m := manager.NewReconciler(mgr.GetClient(),
		manager.WithPlanner(pl),
		manager.WithHoldTracker(manager.NewBackoffTracker(5*time.Second, 5*time.Minute)),
		manager.WithRefresher(manager.NewIntervalRefresher(o.PollInterval)),
		manager.WithPollInterval(o.PollInterval),
		manager.WithLogger(ml),
		manager.WithRecorder(mr))
	ad := adoption.NewAdopter(mgr.GetClient(), reg, adoption.WithLogger(ml), adoption.WithRecorder(mr))
	if err := manager.Setup(mgr, m, ad.Adopt, ro); err != nil {
		return errors.Wrap(err, "cannot set up the package manager controller")
	}

	var external []string
	for _, k := range []string{v1.ProviderKind, v1.FunctionKind} {
		if o.PackageRuntime.For(k) == controller.PackageRuntimeExternal {
			external = append(external, k)
		}
	}
	a := activation.NewReconciler(mgr.GetClient(),
		activation.WithAPIReader(mgr.GetAPIReader()),
		activation.WithFetcher(f),
		activation.WithApplier(apply.New(mgr.GetClient(), o.Namespace)),
		activation.WithImageConfigStore(xpkg.NewImageConfigStore(mgr.GetClient(), o.Namespace)),
		activation.WithNamespace(o.Namespace),
		activation.WithDeadline(o.ActivationDeadline),
		activation.WithReadyFor(o.ReadyFor),
		activation.WithMaxConcurrentHandoffs(o.MaxConcurrentHandoffs),
		activation.WithExternalRuntimes(external...),
		activation.WithLogger(o.Logger.WithValues("controller", "lockrevision/activation")),
		activation.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor("lockrevision/activation"), o.EventFilterFunctions...)))
	if err := activation.Setup(mgr, a, ro); err != nil {
		return errors.Wrap(err, "cannot set up the activation controller")
	}

	if err := revision.Setup(mgr, f, o); err != nil {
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
