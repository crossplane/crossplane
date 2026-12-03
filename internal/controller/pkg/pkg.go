/*
Copyright 2020 The Crossplane Authors.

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

// Package pkg implements the controllers of the Crossplane Package manager.
package pkg

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"
	ctrlmanager "sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/version"

	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/activation"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/deletion"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/manager"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/resolver"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/revision"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/runtime"
	"github.com/crossplane/crossplane/v2/internal/features"
)

// Setup package controllers.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	if o.Versioner == nil {
		o.Versioner = version.New()
	}

	if o.Features.Enabled(features.EnableAlphaLockRevisions) {
		return lockrevision.Setup(mgr, o)
	}

	// Packages and LockRevisions the LockRevision package manager ran may
	// still carry its finalizers, which nothing else would remove.
	if err := mgr.Add(ctrlmanager.RunnableFunc(func(ctx context.Context) error {
		// Don't stop Crossplane if this fails. Deleting an object that
		// still has a finalizer waits until someone removes it.
		if err := deletion.RemoveFinalizers(ctx, mgr.GetClient()); err != nil {
			o.Logger.Info("Cannot remove LockRevision package manager finalizers", "error", err)
		}
		if err := activation.RemoveFinalizers(ctx, mgr.GetClient()); err != nil {
			o.Logger.Info("Cannot remove LockRevision finalizers", "error", err)
		}
		return nil
	})); err != nil {
		return errors.Wrap(err, "cannot remove LockRevision package finalizers")
	}

	setupFuncs := []func(ctrl.Manager, controller.Options) error{
		manager.SetupConfiguration,
		manager.SetupProvider,
		manager.SetupFunction,
		resolver.Setup,
		revision.SetupConfigurationRevision,
		revision.SetupProviderRevision,
		revision.SetupFunctionRevision,
	}

	if o.PackageRuntime.For(pkgv1.ProviderKind) == controller.PackageRuntimeDeployment {
		setupFuncs = append(setupFuncs, []func(c ctrl.Manager, options controller.Options) error{
			runtime.SetupProviderRevision,
		}...)
	}

	if o.PackageRuntime.For(pkgv1.FunctionKind) == controller.PackageRuntimeDeployment {
		setupFuncs = append(setupFuncs, []func(c ctrl.Manager, options controller.Options) error{
			runtime.SetupFunctionRevision,
		}...)
	}

	for _, setup := range setupFuncs {
		if err := setup(mgr, o); err != nil {
			return err
		}
	}

	return nil
}
