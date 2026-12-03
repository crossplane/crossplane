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
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/klient/wait"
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
				"--set lockRevisions.enabled=true",
				"--set args={--debug,--package-activation-deadline=5m}",
				"--set rbacManager.args={--debug}",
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

// recordRevision records the revision a provider runs.
func recordRevision(name string, revision *string) features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		p := &pkgv1.Provider{}
		if err := c.Client().Resources().Get(ctx, name, "", p); err != nil {
			t.Fatalf("cannot get Provider %s: %v", name, err)
		}

		*revision = p.Status.CurrentRevision
		t.Logf("Provider %s runs revision %s", name, *revision)

		return ctx
	}
}

// revisionServesWithin fails a test unless, within the supplied duration, a
// provider's revision is active and its runtime is healthy, the revision's
// Deployment is available, the provider's Service selects the revision, and
// the one active LockRevision locks the revision.
func revisionServesWithin(d time.Duration, provider string, revision *string) features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		// serves returns why the revision doesn't serve, or an empty string.
		serves := func(ctx context.Context) string {
			rev := &pkgv1.ProviderRevision{}
			if err := c.Client().Resources().Get(ctx, *revision, "", rev); err != nil {
				return err.Error()
			}
			if rev.Spec.DesiredState != pkgv1.PackageRevisionActive || rev.GetCondition(pkgv1.TypeRuntimeHealthy).Status != corev1.ConditionTrue {
				return fmt.Sprintf("revision %s is %s, and its runtime healthy is %s", *revision, rev.Spec.DesiredState, rev.GetCondition(pkgv1.TypeRuntimeHealthy).Status)
			}

			dp := &appsv1.Deployment{}
			if err := c.Client().Resources().Get(ctx, *revision, namespace, dp); err != nil {
				return err.Error()
			}
			available := false
			for _, cd := range dp.Status.Conditions {
				if cd.Type == appsv1.DeploymentAvailable && cd.Status == corev1.ConditionTrue {
					available = true
				}
			}
			if !available {
				return fmt.Sprintf("Deployment %s isn't available", *revision)
			}

			svc := &corev1.Service{}
			if err := c.Client().Resources().Get(ctx, provider, namespace, svc); err != nil {
				return err.Error()
			}
			if svc.Spec.Selector[pkgv1.LabelRevision] != *revision {
				return fmt.Sprintf("Service %s selects revision %q", provider, svc.Spec.Selector[pkgv1.LabelRevision])
			}

			l := &v1alpha1.LockRevisionList{}
			if err := c.Client().Resources().List(ctx, l); err != nil {
				return err.Error()
			}
			var locks []string
			for _, lr := range l.Items {
				if lr.GetCondition(v1alpha1.TypeActive).Status != corev1.ConditionTrue {
					continue
				}
				for _, p := range lr.Spec.Packages {
					if p.Kind == pkgv1.ProviderKind && p.Name == provider {
						locks = append(locks, p.Revision)
					}
				}
			}
			if len(locks) != 1 || locks[0] != *revision {
				return fmt.Sprintf("the active LockRevisions lock revisions %v of %s", locks, provider)
			}

			return ""
		}

		var why string
		if err := wait.For(func(ctx context.Context) (bool, error) {
			why = serves(ctx)
			return why == "", nil
		}, wait.WithTimeout(d), wait.WithInterval(funcs.DefaultPollInterval)); err != nil {
			t.Errorf("revision %s of Provider %s doesn't serve: %s", *revision, provider, why)
		}

		return ctx
	}
}

func TestLockRevisionAbortRestoresRuntime(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-revisions/abort"
	provider := "e2e-lock-revisions-abort"

	var revision string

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
				recordRevision(provider, &revision),
			)).
			Assess("UpgradeIsAborted", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-upgrade.yaml"),
				// The suite's activation deadline is five minutes.
				funcs.ResourcesHaveConditionWithin(8*time.Minute, manifests, "provider-upgrade.yaml", pkgv1.Healthy(), installed(v1alpha1.ReasonActivationFailed)),
			)).
			Assess("OldRevisionServes", revisionServesWithin(3*time.Minute, provider, &revision)).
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

func TestLockRevisionReinstallsDeletedDependency(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-revisions/reinstall"
	dependency := &pkgv1.Provider{TypeMeta: metav1.TypeMeta{APIVersion: pkgv1.SchemeGroupVersion.String(), Kind: pkgv1.ProviderKind}, ObjectMeta: metav1.ObjectMeta{Name: "crossplane-contrib-provider-nop"}}

	var uid types.UID

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that deleting a provider the package manager installed, which a configuration still needs, installs it again, and runs it.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuiteLockRevisions).
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("InstallConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourceHasConditionWithin(3*time.Minute, dependency, pkgv1.Healthy(), pkgv1.Active()),
				func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
					t.Helper()
					if err := c.Client().Resources().Get(ctx, dependency.GetName(), "", dependency); err != nil {
						t.Fatalf("cannot get Provider %s: %v", dependency.GetName(), err)
					}
					uid = dependency.GetUID()
					return ctx
				},
			)).
			Assess("DeleteDependency", deleteObject(dependency)).
			Assess("DependencyIsInstalledAgain", funcs.AllOf(
				// The package manager creates the provider again once
				// Kubernetes has deleted it and its revision.
				funcs.ResourceValidatedWithin(5*time.Minute, dependency, func(o k8s.Object) bool {
					p, ok := o.(*pkgv1.Provider)
					return ok && p.GetUID() != uid &&
						p.GetCondition(pkgv1.TypeInstalled).Status == corev1.ConditionTrue &&
						p.GetCondition(pkgv1.TypeHealthy).Status == corev1.ConditionTrue
				}),
				runtimeRunsWithin(3*time.Minute, dependency.GetName(), true),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResources(manifests, "configuration.yaml"),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "configuration.yaml"),
				// The package manager leaves the provider installed after
				// the configuration that needed it goes. We delete it once
				// the active LockRevision no longer locks the
				// configuration. Until then the configuration still needs
				// it, so the package manager would install it again.
				funcs.ListedResourcesValidatedWithin(3*time.Minute, &v1alpha1.LockRevisionList{}, 1, func(o k8s.Object) bool {
					lr, ok := o.(*v1alpha1.LockRevision)
					if !ok || lr.GetCondition(v1alpha1.TypeActive).Status != corev1.ConditionTrue {
						return false
					}
					for _, p := range lr.Spec.Packages {
						if p.Kind == pkgv1.ConfigurationKind && p.Name == "e2e-lock-revisions-reinstall" {
							return false
						}
					}
					return true
				}),
				deleteObject(dependency),
				funcs.ResourceDeletedWithin(3*time.Minute, dependency),
			)).
			Feature(),
	)
}

// runtimeRunsWithin fails a test unless, within the supplied duration, the
// Deployment of a provider's current revision is available and runs its
// package pinned to a digest, or by tag. The LockRevision package manager runs
// the digest it pinned. The current package manager runs the tag, so a
// Deployment running the tag shows the current package manager has taken
// over.
func runtimeRunsWithin(d time.Duration, provider string, pinned bool) features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		// runs returns why the runtime doesn't run as expected, or an empty
		// string.
		runs := func(ctx context.Context) string {
			p := &pkgv1.Provider{}
			if err := c.Client().Resources().Get(ctx, provider, "", p); err != nil {
				return err.Error()
			}
			dp := &appsv1.Deployment{}
			if err := c.Client().Resources().Get(ctx, p.Status.CurrentRevision, namespace, dp); err != nil {
				return err.Error()
			}
			if len(dp.Spec.Template.Spec.Containers) == 0 {
				return fmt.Sprintf("Deployment %s has no containers", dp.GetName())
			}
			image := dp.Spec.Template.Spec.Containers[0].Image
			if strings.Contains(image, "@sha256:") != pinned {
				return fmt.Sprintf("Deployment %s runs %s", dp.GetName(), image)
			}
			for _, cd := range dp.Status.Conditions {
				if cd.Type == appsv1.DeploymentAvailable && cd.Status == corev1.ConditionTrue && dp.Status.ObservedGeneration == dp.GetGeneration() {
					return ""
				}
			}
			return fmt.Sprintf("Deployment %s isn't available", dp.GetName())
		}

		var why string
		if err := wait.For(func(ctx context.Context) (bool, error) {
			why = runs(ctx)
			return why == "", nil
		}, wait.WithTimeout(d), wait.WithInterval(funcs.DefaultPollInterval)); err != nil {
			t.Errorf("Provider %s's runtime doesn't run as expected: %s", provider, why)
		}

		return ctx
	}
}

func TestLockRevisionsOffOnOff(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-revisions/flag"
	provider := "e2e-lock-revisions-flag"

	var revision string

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
				recordRevision(provider, &revision),
			)).
			Assess("TurnLockRevisionsOn", funcs.AllOf(
				funcs.AsFeaturesFunc(environment.HelmUpgradeCrossplaneToSuite(SuiteLockRevisions)),
				funcs.ReadyToTestWithin(1*time.Minute, namespace),
			)).
			Assess("LockRevisionsAdoptProvider", funcs.AllOf(
				adopted,
				sameRevision,
				runtimeRunsWithin(3*time.Minute, provider, true),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("TurnLockRevisionsOff", funcs.AllOf(
				funcs.AsFeaturesFunc(environment.HelmUpgradeCrossplaneToSuite(config.TestSuiteDefault)),
				funcs.ReadyToTestWithin(1*time.Minute, namespace),
				// The provider's conditions are still those LockRevisions
				// set. Wait for the current package manager to run it.
				runtimeRunsWithin(3*time.Minute, provider, false),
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
