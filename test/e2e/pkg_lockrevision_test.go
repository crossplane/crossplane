/*
Copyright 2022 The Crossplane Authors.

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

package e2e

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
	"sigs.k8s.io/e2e-framework/third_party/helm"

	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/test/e2e/config"
	"github.com/crossplane/crossplane/v2/test/e2e/funcs"
)

// SuiteLockRevisions is the value for the config.LabelTestSuite label to be
// assigned to tests that should be part of the LockRevision package manager
// test suite. The suite runs every package test the LockRevision package
// manager should pass.
const SuiteLockRevisions = "lock-revisions"

func init() {
	environment.AddTestSuite(SuiteLockRevisions,
		config.WithHelmInstallOpts(
			helm.WithArgs(
				"--set args={--debug,--enable-lock-revisions,--package-activation-deadline=5m}",
				"--set rbacManager.args={--debug,--enable-lock-revisions}",
			),
		),
		config.WithLabelsToSelect(features.Labels{
			config.LabelTestSuite: []string{SuiteLockRevisions, config.TestSuiteDefault},
			LabelArea:             []string{LabelAreaPkg},
		}),
		config.WithPackageManager(config.PackageManagerLockRevisions),
	)
}

// installed returns the Installed condition with the supplied reason.
func installed(reason xpv2.ConditionReason) xpv2.Condition {
	return xpv2.Condition{Type: pkgv1.TypeInstalled, Status: "False", Reason: reason}
}

// deleteObject deletes an object, if it exists.
func deleteObject(o k8s.Object) features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		if err := c.Client().Resources().Delete(ctx, o); resource.IgnoreNotFound(err) != nil {
			t.Fatalf("cannot delete %s: %v", o.GetName(), err)
		}

		return ctx
	}
}

// approveLockRevisions approves every LockRevision that awaits approval.
func approveLockRevisions() features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		l := &v1alpha1.LockRevisionList{}
		if err := c.Client().Resources().List(ctx, l); err != nil {
			t.Fatalf("cannot list LockRevisions: %v", err)
		}

		for i := range l.Items {
			lr := &l.Items[i]
			if lr.Spec.DesiredState == v1alpha1.LockRevisionActive || lr.Status.Phase != "" {
				continue
			}

			lr.Spec.DesiredState = v1alpha1.LockRevisionActive
			if err := c.Client().Resources().Update(ctx, lr); err != nil {
				t.Fatalf("cannot approve LockRevision %s: %v", lr.GetName(), err)
			}

			t.Logf("Approved LockRevision %s", lr.GetName())
		}

		return ctx
	}
}

func TestLockRevisionApproval(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-revisions/approval"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that an upgrade that removes a field from an API waits for approval, and activates once approved.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuiteLockRevisions).
			// Deliberate change: the current package manager has no
			// approval, and upgrades at once.
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-initial.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider-initial.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("UpgradeAwaitsApproval", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-upgrade.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-upgrade.yaml", pkgv1.Healthy(), installed(v1alpha1.ReasonPackageAwaitingApproval)),
			)).
			Assess("ApproveUpgrade", funcs.AllOf(
				approveLockRevisions(),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider-upgrade.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResources(manifests, "provider-upgrade.yaml"),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider-upgrade.yaml"),
			)).
			Feature(),
	)
}

func TestLockRevisionAbortRestoresRuntime(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-revisions/abort"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that an upgrade whose runtime never becomes ready is aborted, and the old runtime keeps running.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeLarge).
			WithLabel(config.LabelTestSuite, SuiteLockRevisions).
			// Current bug: the current package manager stops the old
			// runtime as soon as the new revision exists.
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-initial.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "runtimeconfig.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider-initial.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("UpgradeIsAborted", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-upgrade.yaml"),
				// The suite's activation deadline is five minutes.
				funcs.ResourcesHaveConditionWithin(8*time.Minute, manifests, "provider-upgrade.yaml", pkgv1.Healthy(), installed(v1alpha1.ReasonActivationFailed)),
			)).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResources(manifests, "provider-upgrade.yaml"),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider-upgrade.yaml"),
				funcs.DeleteResources(manifests, "runtimeconfig.yaml"),
			)).
			Feature(),
	)
}

func TestLockRevisionReplacement(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-revisions/replacement"

	upbound := &pkgv1.Provider{TypeMeta: metav1.TypeMeta{APIVersion: pkgv1.SchemeGroupVersion.String(), Kind: pkgv1.ProviderKind}, ObjectMeta: metav1.ObjectMeta{Name: "upbound-provider-family-aws"}}
	contrib := &pkgv1.Provider{TypeMeta: metav1.TypeMeta{APIVersion: pkgv1.SchemeGroupVersion.String(), Kind: pkgv1.ProviderKind}, ObjectMeta: metav1.ObjectMeta{Name: "crossplane-contrib-provider-family-aws"}}

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that moving a provider from Upbound's repository to Crossplane Contrib's replaces the Upbound family provider it depended on.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeLarge).
			WithLabel(config.LabelTestSuite, SuiteLockRevisions).
			// Current bug: the current package manager installs Crossplane
			// Contrib's family provider beside Upbound's, which keeps
			// control of the family's APIs.
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("InstallUpboundProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "family-upbound.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "provider-upbound.yaml"),
				funcs.ResourcesHaveConditionWithin(5*time.Minute, manifests, "provider-upbound.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourceHasConditionWithin(3*time.Minute, upbound, pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("MoveToCrossplaneContrib", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-contrib.yaml"),
				funcs.ResourcesHaveConditionWithin(5*time.Minute, manifests, "provider-contrib.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourceHasConditionWithin(3*time.Minute, contrib, pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourceDeletedWithin(3*time.Minute, upbound),
			)).
			WithTeardown("DeleteProviders", funcs.AllOf(
				funcs.DeleteResources(manifests, "provider-contrib.yaml"),
				funcs.ResourcesDeletedWithin(3*time.Minute, manifests, "provider-contrib.yaml"),
				// The package manager installed the family provider, and
				// leaves it installed after the provider that needed it
				// goes.
				deleteObject(contrib),
				deleteObject(upbound),
				funcs.ResourceDeletedWithin(3*time.Minute, contrib),
				funcs.ResourceDeletedWithin(3*time.Minute, upbound),
			)).
			Feature(),
	)
}

func TestLockRevisionsOffOnOff(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-revisions/flag"

	var revision string

	recordRevision := func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		p := &pkgv1.Provider{}
		if err := c.Client().Resources().Get(ctx, "e2e-lock-revisions-flag", "", p); err != nil {
			t.Fatalf("cannot get Provider: %v", err)
		}

		revision = p.Status.CurrentRevision
		t.Logf("Provider runs revision %s", revision)

		return ctx
	}

	sameRevision := funcs.ResourceValidatedWithin(3*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-lock-revisions-flag"}}, func(o k8s.Object) bool {
		p, ok := o.(*pkgv1.Provider)
		return ok && p.Status.CurrentRevision == revision
	})

	adopted := funcs.ListedResourcesValidatedWithin(3*time.Minute, &v1alpha1.LockRevisionList{}, 1, func(o k8s.Object) bool {
		lr, ok := o.(*v1alpha1.LockRevision)
		return ok && lr.GetCondition(v1alpha1.TypeActive).Status == "True"
	})

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that turning LockRevisions on adopts the packages the current package manager installed without replacing them, and that turning them off again returns control to the current package manager.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeLarge).
			WithLabel(config.LabelTestSuite, SuiteLockRevisions).
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("TurnLockRevisionsOff", funcs.AllOf(
				funcs.AsFeaturesFunc(environment.HelmUpgradeCrossplaneToSuite(config.TestSuiteDefault)),
				funcs.ReadyToTestWithin(1*time.Minute, namespace),
			)).
			WithSetup("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
				recordRevision,
			)).
			Assess("TurnLockRevisionsOn", funcs.AllOf(
				funcs.AsFeaturesFunc(environment.HelmUpgradeCrossplaneToSuite(SuiteLockRevisions)),
				funcs.ReadyToTestWithin(1*time.Minute, namespace),
			)).
			Assess("LockRevisionsAdoptProvider", funcs.AllOf(
				adopted,
				sameRevision,
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("TurnLockRevisionsOff", funcs.AllOf(
				funcs.AsFeaturesFunc(environment.HelmUpgradeCrossplaneToSuite(config.TestSuiteDefault)),
				funcs.ReadyToTestWithin(1*time.Minute, namespace),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResources(manifests, "provider.yaml"),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider.yaml"),
			)).
			WithTeardown("TurnLockRevisionsOn", funcs.AllOf(
				funcs.AsFeaturesFunc(environment.HelmUpgradeCrossplaneToSuite(SuiteLockRevisions)),
				funcs.ReadyToTestWithin(1*time.Minute, namespace),
			)).
			Feature(),
	)
}
