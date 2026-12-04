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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8sapiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/klient/k8s/resources"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
	"sigs.k8s.io/e2e-framework/third_party/helm"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	xpmeta "github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	apiextensionsv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	apiextensionsv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/test/e2e/config"
	"github.com/crossplane/crossplane/v2/test/e2e/funcs"
)

const (
	// LabelAreaPkg is applied to all features pertaining to packages, (i.e.
	// Providers, Configurations, etc).
	LabelAreaPkg = "pkg"
	// SuitePackageDependencyUpdates is the value for the config.LabelTestSuite
	// label to be assigned to tests that should be part of the Package Upgrade
	// test suite.
	SuitePackageDependencyUpdates = "package-dependency-updates"
	// SuitePackageSignatureVerification is the value for the config.LabelTestSuite
	// label to be assigned to tests that should be part of the Signature
	// Verification test suite.
	SuitePackageSignatureVerification = "package-signature-verification"
)

func init() {
	environment.AddTestSuite(SuitePackageDependencyUpdates,
		config.WithHelmInstallOpts(
			helm.WithArgs("--set args={--debug,--enable-dependency-version-upgrades,--enable-dependency-version-downgrades}"),
		),
		config.WithLabelsToSelect(features.Labels{
			config.LabelTestSuite: []string{SuitePackageDependencyUpdates, config.TestSuiteDefault},
		}),
	)

	environment.AddTestSuite(SuitePackageSignatureVerification,
		config.WithHelmInstallOpts(
			helm.WithArgs("--set args={--debug,--enable-signature-verification}"),
		),
		config.WithLabelsToSelect(features.Labels{
			config.LabelTestSuite: []string{SuitePackageSignatureVerification, config.TestSuiteDefault},
		}),
	)
}

func TestConfigurationPullFromPrivateRegistry(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/configuration/private"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration can be installed from a private registry using a package pull secret.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("CreateConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "*.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "*.yaml"),
			)).
			Assess("ConfigurationIsHealthy", funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active())).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "*.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "*.yaml"),
			)).Feature(),
	)
}

func TestConfigurationWithDependency(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/configuration/dependency"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration with a dependency on a Provider will become healthy when the Provider becomes healthy.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			Assess("RequiredProviderIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-dependency.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("LockConditionDependencyResolutionSucceeded",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", v1beta1.ResolutionSucceeded())). // TODO(ezgidemirel): use ResourceHasConditionWithin instead
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			WithTeardown("DeleteRequiredProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-dependency.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-dependency.yaml"),
			)).
			WithTeardown("DeleteProviderRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "crossplane-contrib-provider-nop"),
			).Feature(),
	)
}

func TestProviderUpgrade(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/provider"

	var controller *metav1.OwnerReference

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that we can upgrade a provider to a new version, even when a managed resource has been created.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("ApplyInitialProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-initial.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "provider-initial.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-initial.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			WithSetup("InitialManagedResourceIsReady", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "mr-initial.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "mr-initial.yaml"),
			)).
			Assess("RecordInitialCRDController", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				crd := &k8sapiextensionsv1.CustomResourceDefinition{}
				if err := c.Client().Resources().Get(ctx, "nopresources.nop.crossplane.io", "", crd); err != nil {
					t.Errorf("failed to get CRD: %v", err)
					return ctx
				}

				controller = metav1.GetControllerOf(crd)
				return ctx
			}).
			Assess("UpgradeProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-upgrade.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-upgrade.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			// Regression test for the following issues:
			// https://github.com/crossplane/crossplane/issues/6761
			// https://github.com/crossplane/crossplane/issues/6804
			Assess("CRDOwnerReferencesUpdated",
				funcs.ResourceValidatedWithin(1*time.Minute,
					&k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}},
					func(obj k8s.Object) bool {
						crd := obj.(*k8sapiextensionsv1.CustomResourceDefinition)

						diff := cmp.Diff(controller, metav1.GetControllerOf(crd))

						// We want the controller to change.
						if diff == "" {
							return false
						}

						t.Logf("NopResource CRD controller reference changed:\n%v", diff)
						return true
					},
				),
			).
			Assess("UpgradeManagedResource", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "mr-upgrade.yaml"),
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "mr-upgrade.yaml", xpv2.Available()),
			)).
			WithTeardown("DeleteUpgradedManagedResource", funcs.AllOf(
				funcs.DeleteResources(manifests, "mr-upgrade.yaml"),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "mr-upgrade.yaml"),
			)).
			WithTeardown("DeletePrerequisites", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-upgrade.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-upgrade.yaml"),
			)).
			Feature(),
	)
}

// TestProviderUpgradeInactiveRevisionHoldsControl tests that the revision
// activated by a provider upgrade takes control of the objects it installs even
// when the revision it replaced still holds a controlling owner reference on
// them.
//
// Regression test for https://github.com/crossplane/crossplane/issues/7656.
//
// The outgoing revision is paused before the upgrade, so it never relinquishes
// control of its objects. That makes the hand-off deterministic: the incoming
// revision has to take control away from a revision that still claims it,
// rather than racing the outgoing revision's deactivation. It reproduces the
// same establisher code path as the reported v1 to v2 upgrade failure, where the
// outgoing revision is instead replaced before it can relinquish control.
func TestProviderUpgradeInactiveRevisionHoldsControl(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/provider-handoff"

	const providerName = "provider-nop-pkg-handoff"

	revisionsOfProvider := resources.WithLabelSelector(pkgv1.LabelParentPackage + "=" + providerName)

	// Recorded by the assessments below.
	var (
		outgoingName string
		objectRefs   []xpv2.TypedReference
	)

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that the revision activated by a provider upgrade takes control of its objects even when the revision it replaced still controls them.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// Deliberate change: the LockRevision package manager moves
			// controller references itself, rather than each revision
			// establishing control of its objects. Pausing the outgoing
			// revision isn't a lever there.
			WithLabel(config.LabelPackageManager, config.PackageManagerCurrent).
			WithSetup("ApplyInitialProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-initial.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "provider-initial.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider-initial.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			// Create a managed resource, so the CRD the revisions are handing
			// over holds live data, as it does in the reported failures.
			WithSetup("InitialManagedResourceIsReady", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "mr.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "mr.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "mr.yaml", xpv2.Available()),
			)).
			// Log revision conditions for the rest of the feature, so a failure
			// below shows why the incoming revision is unhealthy. A setup step
			// runs on the feature-level test, so the logging outlives any one
			// assessment.
			WithSetup("LogProviderRevisions", funcs.InBackground(funcs.LogResources(&pkgv1.ProviderRevisionList{}, revisionsOfProvider))).
			// Record the objects the outgoing revision controls, rather than
			// naming them here. Which kinds the establisher controls depends on
			// whether managed resource CRDs were converted to MRDs.
			Assess("RecordOutgoingRevision", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				l := &pkgv1.ProviderRevisionList{}
				if err := c.Client().Resources().List(ctx, l, revisionsOfProvider); err != nil {
					t.Errorf("cannot list revisions of provider %s: %v", providerName, err)
					return ctx
				}

				if len(l.Items) != 1 {
					t.Errorf("want 1 revision of provider %s, got %d", providerName, len(l.Items))
					return ctx
				}

				outgoing := l.Items[0]
				if len(outgoing.Status.ObjectRefs) == 0 {
					t.Errorf("revision %s controls no objects", outgoing.GetName())
					return ctx
				}

				outgoingName = outgoing.GetName()
				objectRefs = outgoing.Status.ObjectRefs

				t.Logf("outgoing revision %s (UID %s) controls %d object(s)", outgoingName, outgoing.GetUID(), len(objectRefs))

				return ctx
			}).
			// Pausing the outgoing revision stops its reconciler before it can
			// deactivate, so it keeps its controlling owner reference on every
			// object above for the rest of the test.
			Assess("PauseOutgoingRevision", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				if outgoingName == "" {
					return ctx
				}

				// The revision's own controller writes to it while we do, so
				// retry rather than failing the test for a conflict that has
				// nothing to do with the hand-off.
				if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
					pr := &pkgv1.ProviderRevision{}
					if err := c.Client().Resources().Get(ctx, outgoingName, "", pr); err != nil {
						return err
					}

					xpmeta.AddAnnotations(pr, map[string]string{xpmeta.AnnotationKeyReconciliationPaused: "true"})

					return c.Client().Resources().Update(ctx, pr)
				}); err != nil {
					t.Errorf("cannot pause revision %s: %v", outgoingName, err)
					return ctx
				}

				// Wait for the pause to take effect, so the revision can't
				// relinquish control once the upgrade deactivates it.
				return funcs.ResourceHasConditionWithin(1*time.Minute,
					&pkgv1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: outgoingName}},
					xpv2.ReconcilePaused(),
				)(ctx, t, c)
			}).
			Assess("UpgradeProvider", funcs.ApplyResources(FieldManager, manifests, "provider-upgrade.yaml")).
			// This is the assessment that fails when the establisher can't take
			// control from the revision it replaced. The provider stays unhealthy
			// with "cannot establish control of object: <name> is already
			// controlled by ProviderRevision <outgoing> (UID <uid>)".
			Assess("ProviderBecomesHealthyAgain",
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider-upgrade.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("IncomingRevisionControlsAllObjects", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				if outgoingName == "" {
					return ctx
				}

				l := &pkgv1.ProviderRevisionList{}
				if err := c.Client().Resources().List(ctx, l, revisionsOfProvider); err != nil {
					t.Errorf("cannot list revisions of provider %s: %v", providerName, err)
					return ctx
				}

				var incoming *pkgv1.ProviderRevision

				for i := range l.Items {
					if l.Items[i].GetName() != outgoingName {
						incoming = &l.Items[i]
						break
					}
				}

				if incoming == nil {
					t.Errorf("no revision of provider %s other than %s", providerName, outgoingName)
					return ctx
				}

				t.Logf("incoming revision %s (UID %s)", incoming.GetName(), incoming.GetUID())

				checks := make([]features.Func, 0, 3*len(objectRefs)+1)

				for _, ref := range objectRefs {
					u := &unstructured.Unstructured{}
					u.SetAPIVersion(ref.APIVersion)
					u.SetKind(ref.Kind)
					u.SetName(ref.Name)

					checks = append(checks,
						// Every object the outgoing revision controlled must
						// now be controlled by the incoming one.
						funcs.ResourceHasFieldValueWithin(1*time.Minute, u, "metadata.ownerReferences", funcs.ControlledBy(incoming.GetName())),
						// The outgoing revision must survive as a plain owner,
						// so that taking control doesn't change when the object
						// is garbage collected.
						funcs.ResourceHasFieldValueWithin(1*time.Minute, u, "metadata.ownerReferences", funcs.OwnedButNotControlledBy(outgoingName)),
					)

					// The CRD derived from an MRD is handed over too, by the
					// MRD reconciler rather than the establisher. Its old
					// controller entry is pruned by a later apply rather than
					// kept, so only assert on the incoming controller.
					if ref.Kind == apiextensionsv1alpha1.ManagedResourceDefinitionKind {
						crd := &unstructured.Unstructured{}
						crd.SetAPIVersion(k8sapiextensionsv1.SchemeGroupVersion.String())
						crd.SetKind("CustomResourceDefinition")
						crd.SetName(ref.Name)

						checks = append(checks,
							funcs.ResourceHasFieldValueWithin(1*time.Minute, crd, "metadata.ownerReferences", funcs.ControlledBy(incoming.GetName())),
						)
					}
				}

				// The runtime is only created once the revision is healthy, so
				// this is the user visible symptom of a failed hand-off: the
				// provider's pod is never created.
				checks = append(checks, funcs.DeploymentBecomesAvailableWithin(2*time.Minute, namespace, incoming.GetName()))

				return funcs.AllOf(checks...)(ctx, t, c)
			}).
			// The managed resource whose CRD was handed over must still work.
			Assess("ManagedResourceIsStillAvailable",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "mr.yaml", xpv2.Available())).
			// Unpause the outgoing revision before deleting anything: pausing
			// stops its reconciler handling deletion too, so a paused revision
			// holding a finalizer would block teardown.
			WithTeardown("UnpauseOutgoingRevision", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				if outgoingName == "" {
					return ctx
				}

				// Retry on conflict as above. Leaving the revision paused here
				// would block the deletions below, since a paused reconciler
				// never removes its finalizer.
				err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
					pr := &pkgv1.ProviderRevision{}
					if err := c.Client().Resources().Get(ctx, outgoingName, "", pr); err != nil {
						return err
					}

					xpmeta.RemoveAnnotations(pr, xpmeta.AnnotationKeyReconciliationPaused)

					return c.Client().Resources().Update(ctx, pr)
				})
				if err != nil && !kerrors.IsNotFound(err) {
					t.Errorf("cannot unpause revision %s: %v", outgoingName, err)
				}

				return ctx
			}).
			WithTeardown("DeleteManagedResource", funcs.AllOf(
				funcs.DeleteResources(manifests, "mr.yaml"),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "mr.yaml"),
			)).
			WithTeardown("DeletePrerequisites", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-upgrade.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider-upgrade.yaml"),
			)).
			Feature(),
	)
}

func TestDeploymentRuntimeConfig(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/deployment-runtime-config"
	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that custom configurations in the deployment runtime do not disrupt the functionality of the resources, ensuring that deployments, services, and service accounts are created and configured correctly according to the specified runtime settings.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("CreatePrerequisites", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "setup/*.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "setup/*.yaml"),
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "setup/definition.yaml", apiextensionsv1.WatchingComposite()),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "setup/provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "setup/functions.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("CreateXR", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "xr.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "xr.yaml"),
			)).
			// Ensure that none of the custom configurations we have made in the
			// deployment runtime configuration are causing any disruptions to
			// the functionality.
			Assess("XRIsReady",
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "xr.yaml", xpv2.Available())).
			Assess("XRHasPatchedField",
				funcs.ResourcesHaveFieldValueWithin(1*time.Minute, manifests, "xr.yaml", "status.coolerField", "I'M COOLER!"),
			).
			Assess("ServiceAccountNamedProperly",
				funcs.ResourceCreatedWithin(10*time.Second, &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "ibelieveicanfly",
						Namespace: namespace,
					},
				})).
			Assess("ServiceNamedProperly",
				funcs.ResourceCreatedWithin(10*time.Second, &corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "letscomplicateitfurther",
						Namespace: namespace,
					},
				})).
			Assess("DeploymentNamedProperly",
				funcs.ResourceCreatedWithin(10*time.Second, &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "iamfreetochoose",
						Namespace: namespace,
					},
				})).
			Assess("DeploymentHasSpecFromDeploymentRuntimeConfig", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.replicas", int64(2)),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.metadata.labels.some-pod-labels", "cool-label"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.metadata.annotations.some-pod-annotations", "cool-annotation"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.spec.containers[0].resources.limits.memory", "2Gi"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.spec.containers[0].resources.limits.memory", "2Gi"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.spec.containers[0].resources.requests.cpu", "100m"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.spec.containers[0].volumeMounts[0].name", "shared-volume"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.spec.containers[1].name", "sidecar"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iamfreetochoose", Namespace: namespace}}, "spec.template.spec.volumes[0].name", "shared-volume"),
			)).
			WithTeardown("DeleteXR", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "xr.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "xr.yaml"),
			)).
			WithTeardown("DeletePrerequisites", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "setup/*.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(3*time.Minute, manifests, "setup/*.yaml"),
			)).
			Feature(),
	)
}

// CurrentPackageRevisionHasConditionWithin fails a test if the supplied
// package's current revision doesn't have the supplied conditions within the
// supplied duration.
func CurrentPackageRevisionHasConditionWithin(
	d time.Duration,
	pkg pkgv1.Package,
	revision pkgv1.PackageRevision,
	conditions ...xpv2.Condition,
) features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		if err := c.Client().Resources().Get(ctx, pkg.GetName(), "", pkg); err != nil {
			t.Errorf("cannot get package %q: %v", pkg.GetName(), err)
			return ctx
		}

		if pkg.GetPackageStatus().CurrentRevision == "" {
			t.Errorf("package %q has an empty status.currentRevision", pkg.GetName())
			return ctx
		}

		revision.SetName(pkg.GetPackageStatus().CurrentRevision)

		return funcs.ResourceHasConditionWithin(
			d,
			revision,
			conditions...,
		)(ctx, t, c)
	}
}

// Tests that a new package revision is upon spec update (via .metadada.generation).
func TestPackageRevisionLifeCycle(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/runtime-config"
	var firstRevision string
	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a package (Function, Provider) get a new revision on spec change.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("CreatePackage", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "deployment-runtime-config.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "function.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "deployment-runtime-config.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "function.yaml"),
			)).
			Assess("PackageRevisionOneCreated", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-runtime"}}, "metadata.generation", int64(1)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-runtime"}}, "status.currentRevision", funcs.Any),
				CurrentPackageRevisionHasConditionWithin(2*time.Minute, &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-runtime"}}, &pkgv1.FunctionRevision{}, pkgv1.RevisionHealthy()),
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-runtime"}}, pkgv1.Active(), pkgv1.Healthy()),
				func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
					t.Helper()

					f := &pkgv1.Function{}
					if err := c.Client().Resources().Get(ctx, "function-image-config-runtime", "", f); err != nil {
						t.Errorf("cannot get Function: %v", err)
						return ctx
					}

					firstRevision = f.Status.CurrentRevision
					return ctx
				},
			)).
			Assess("UpdatePackageRuntime", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "function-new-runtime.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "function-new-runtime.yaml"),
			)).
			Assess("PackageRevisionTwoCreated", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-runtime"}}, "metadata.generation", int64(2)),
				func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
					t.Helper()

					f := &pkgv1.Function{}
					if err := c.Client().Resources().Get(ctx, "function-image-config-runtime", "", f); err != nil {
						t.Errorf("cannot get Function: %v", err)
						return ctx
					}

					if f.Status.CurrentRevision == firstRevision {
						t.Errorf("expected current revision to change, still %q", firstRevision)
					}

					return ctx
				},
			)).
			WithTeardown("DeleteFunction", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "function-new-runtime.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(3*time.Minute, manifests, "function-new-runtime.yaml"),
			)).
			WithTeardown("DeletePrerequisites", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "deployment-runtime-config.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "deployment-runtime-config.yaml"),
			)).
			Feature(),
	)
}

func TestImageConfigRuntimeConfig(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/runtime-config"
	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a DeploymentRuntimeConfig selected via ImageConfig is applied to package deployments, including those installed as dependencies.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("CreatePrerequisites", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "deployment-runtime-config.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "provider-image-config.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "function-image-config.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "deployment-runtime-config.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "provider-image-config.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "function-image-config.yaml"),
			)).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			WithSetup("ApplyFunction", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "function.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "function.yaml"),
			)).
			Assess("ProviderDependencyIsHealthy",
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider-dependency.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("FunctionIsHealthy",
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "function.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ServiceAccountNamedFromImageConfig",
				funcs.ResourceCreatedWithin(10*time.Second, &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "image-config-sa",
						Namespace: namespace,
					},
				})).
			Assess("ServiceNamedFromImageConfig",
				funcs.ResourceCreatedWithin(10*time.Second, &corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "image-config-service",
						Namespace: namespace,
					},
				})).
			Assess("DeploymentNamedFromImageConfig",
				funcs.ResourceCreatedWithin(10*time.Second, &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "image-config-deployment",
						Namespace: namespace,
					},
				})).
			Assess("DeploymentHasSpecFromImageConfigRuntimeConfig", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "image-config-deployment", Namespace: namespace}}, "spec.replicas", int64(3)),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "image-config-deployment", Namespace: namespace}}, "spec.template.metadata.labels.image-config-label", "from-image-config"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "image-config-deployment", Namespace: namespace}}, "spec.template.metadata.annotations.image-config-annotation", "applied-via-image-config"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "image-config-deployment", Namespace: namespace}}, "spec.template.spec.containers[0].resources.limits.memory", "1Gi"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "image-config-deployment", Namespace: namespace}}, "spec.template.spec.containers[0].resources.requests.cpu", "50m"),
			)).
			Assess("FunctionServiceAccountNamedFromImageConfig",
				funcs.ResourceCreatedWithin(10*time.Second, &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "function-image-config-sa",
						Namespace: namespace,
					},
				})).
			Assess("FunctionServiceNamedFromImageConfig",
				funcs.ResourceCreatedWithin(10*time.Second, &corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "function-image-config-service",
						Namespace: namespace,
					},
				})).
			Assess("FunctionDeploymentNamedFromImageConfig",
				funcs.ResourceCreatedWithin(10*time.Second, &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "function-image-config-deployment",
						Namespace: namespace,
					},
				})).
			Assess("FunctionDeploymentHasSpecFromImageConfigRuntimeConfig", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-deployment", Namespace: namespace}}, "spec.replicas", int64(2)),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-deployment", Namespace: namespace}}, "spec.template.metadata.labels.function-image-config-label", "from-function-image-config"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-deployment", Namespace: namespace}}, "spec.template.metadata.annotations.function-image-config-annotation", "applied-via-function-image-config"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-deployment", Namespace: namespace}}, "spec.template.spec.containers[0].resources.limits.memory", "512Mi"),
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "function-image-config-deployment", Namespace: namespace}}, "spec.template.spec.containers[0].resources.requests.cpu", "25m"),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-dependency.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(3*time.Minute, manifests, "provider-dependency.yaml"),
				// Ensure the CRD installed by provider-nop is also gone.
				funcs.ResourceDeletedWithin(3*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).
			WithTeardown("DeleteFunction", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "function.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "function.yaml"),
			)).
			WithTeardown("DeletePrerequisites", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "deployment-runtime-config.yaml", metav1.DeletePropagationForeground),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-image-config.yaml", metav1.DeletePropagationForeground),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "function-image-config.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "deployment-runtime-config.yaml"),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-image-config.yaml"),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "function-image-config.yaml"),
			)).
			Feature(),
	)
}

func TestExternallyManagedServiceAccount(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/externally-managed-service-account"
	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that an externally managed service account is not owned by the deployment while verifying that the deployment correctly references the service account as specified in the runtime configuration.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("CreatePrerequisites", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "setup/*.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "setup/*.yaml"),
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "setup/definition.yaml", apiextensionsv1.WatchingComposite()),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "setup/provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "setup/functions.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("CreateXR", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "xr.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "xr.yaml"),
			)).
			// Ensure that none of the custom configurations we have made in the
			// deployment runtime configuration are causing any disruptions to
			// the functionality.
			Assess("XRIsReady",
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "xr.yaml", xpv2.Available())).
			Assess("XRHasPatchedField",
				funcs.ResourcesHaveFieldValueWithin(1*time.Minute, manifests, "xr.yaml", "status.coolerField", "I'M COOLER!"),
			).
			Assess("ExternalServiceAccountIsNotOwned",
				funcs.ResourceHasFieldValueWithin(10*time.Second, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "external-sa", Namespace: namespace}}, "metadata.ownerReferences", funcs.NotFound),
			).
			Assess("DeploymentHasSpecFromDeploymentRuntimeConfig",
				funcs.ResourceHasFieldValueWithin(10*time.Second, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "provider-runtime", Namespace: namespace}}, "spec.template.spec.serviceAccountName", "external-sa"),
			).
			WithTeardown("DeleteXR", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "xr.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "xr.yaml"),
			)).
			WithTeardown("DeletePrerequisites", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "setup/*.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(3*time.Minute, manifests, "setup/*.yaml"),
			)).
			Feature(),
	)
}

func TestConfigurationWithDigest(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/configuration/digest"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration with digest which depends on a Provider with digest will become healthy when the Provider becomes healthy").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			Assess("RequiredProviderIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-dependency.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("LockConditionDependencyResolutionSucceeded",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", v1beta1.ResolutionSucceeded())). // TODO(ezgidemirel): use ResourceHasConditionWithin instead
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
				// We wait until the configuration revision is gone, otherwise
				// the provider we will be deleting next might come back as a
				// result of the configuration revision being reconciled again.
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "configuration-digest"),
			)).
			WithTeardown("DeleteRequiredProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-dependency.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-dependency.yaml"),
			)).
			WithTeardown("DeleteProviderRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "crossplane-contrib-provider-nop"),
			).Feature(),
	)
}

// TestUpgradeDependencyVersion tests that a dependency version is upgraded when the parent configuration is updated.
// The packages used in this test are built and pushed manually and the manifests must remain unchanged to ensure
// the test scenario is not broken.Corresponding meta file can be found under
// test/e2e/manifests/pkg/dependency-upgrade/version/package folder.
func TestUpgradeDependencyVersion(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/dependency-upgrade/version"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration with a dependency on provider with version upgrades when dependency changes to another version.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-initial.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration-initial.yaml"),
			)).
			Assess("RequiredProviderIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-initial.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("UpdateConfiguration",
				funcs.ApplyResources(FieldManager, manifests, "configuration-updated.yaml")).
			Assess("ProviderUpgradedToNewVersionAndHealthy", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-contrib-provider-nop"}}, "spec.package", "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()))).
			Assess("ConfigurationIsStillHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-updated.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("LockConditionDependencyResolutionSucceeded",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", v1beta1.ResolutionSucceeded())). // TODO(ezgidemirel): use ResourceHasConditionWithin instead
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-updated.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-updated.yaml"),
			)).
			WithTeardown("DeleteRequiredProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
			)).
			WithTeardown("DeleteProviderRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "crossplane-contrib-provider-nop"),
			).Feature(),
	)
}

// TestUpgradeDependencyVersionSharedTransitive tests that dependencies are
// upgraded correctly when multiple packages share a transitive dependency,
// which temporarily has conflicting constraints while the parent packages are
// upgraded in sequence.
//
// NOTE(negz): Unclassified. The DependencyResolutionConflict assessment
// expects the Lock to report ResolutionFailed while configuration A's upgrade
// conflicts with configuration B. The LockRevision package manager holds A's
// change back instead, and the Lock mirrors the active LockRevision. Should
// that mirror report ResolutionFailed while planning holds a root back? Until
// someone decides, this test isn't tagged for either package manager.
func TestUpgradeDependencyVersionSharedTransitive(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/dependency-upgrade/transitive"

	resolutionFailed := v1beta1.ResolutionFailed(nil)
	resolutionFailed.Message = ""

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a shared transitive dependency can be upgraded.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-initial.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration-initial.yaml"),
			)).
			Assess("DepsAreHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "deps.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-initial.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("UpdateConfigurationA",
				funcs.ApplyResources(FieldManager, manifests, "configuration-a-updated.yaml")).
			Assess("DependencyResolutionConflict",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", resolutionFailed)).
			Assess("UpdateConfigurationB",
				funcs.ApplyResources(FieldManager, manifests, "configuration-b-updated.yaml")).
			Assess("DepsUpgradedToNewVersionAndHealthy", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-e2e-transitive-dep1"}}, "spec.package", "xpkg.crossplane.io/crossplane/e2e-transitive-dep1:v0.0.2"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-e2e-transitive-dep2"}}, "spec.package", "xpkg.crossplane.io/crossplane/e2e-transitive-dep2:v0.0.2"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-e2e-transitive-transitive"}}, "spec.package", "xpkg.crossplane.io/crossplane/e2e-transitive-transitive:v0.0.2"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "deps.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("ConfigurationsAreStillHealthy", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-a-updated.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-b-updated.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("LockConditionDependencyResolutionSucceeded",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", v1beta1.ResolutionSucceeded())).
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-a-updated.yaml", metav1.DeletePropagationForeground),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-b-updated.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-a-updated.yaml"),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-b-updated.yaml"),
			)).
			WithTeardown("DeleteDeps", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "deps.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "deps.yaml"),
			)).
			Feature(),
	)
}

// TestUpgradeDependencyVersionSharedTransitiveNoop tests that dependencies are
// upgraded correctly when multiple packages share a transitive dependency,
// which temporarily has conflicting constraints while the parent packages are
// upgraded in sequence, and the new version of the transitive dependency is
// identical to the old version (i.e., they have the same digest but different
// semvers).
//
// NOTE(negz): Unclassified, for the same reason as
// TestUpgradeDependencyVersionSharedTransitive.
func TestUpgradeDependencyVersionSharedTransitiveNoop(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/dependency-upgrade/transitive-noop"

	resolutionFailed := v1beta1.ResolutionFailed(nil)
	resolutionFailed.Message = ""

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a shared transitive dependency can be upgraded to a new semantic version when its digest does not change.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-initial.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration-initial.yaml"),
			)).
			Assess("DepsAreHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "deps.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-initial.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("UpdateConfigurationA",
				funcs.ApplyResources(FieldManager, manifests, "configuration-a-updated.yaml")).
			Assess("DependencyResolutionConflict",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", resolutionFailed)).
			Assess("UpdateConfigurationB",
				funcs.ApplyResources(FieldManager, manifests, "configuration-b-updated.yaml")).
			Assess("DepsUpgradedToNewVersionAndHealthy", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-e2e-transitive-dep1"}}, "spec.package", "xpkg.crossplane.io/crossplane/e2e-transitive-dep1:v0.0.3"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-e2e-transitive-dep2"}}, "spec.package", "xpkg.crossplane.io/crossplane/e2e-transitive-dep2:v0.0.3"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-e2e-transitive-transitive"}}, "spec.package", "xpkg.crossplane.io/crossplane/e2e-transitive-transitive:v0.0.3"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "deps.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("ConfigurationsAreStillHealthy", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-a-updated.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-b-updated.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("LockConditionDependencyResolutionSucceeded",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", v1beta1.ResolutionSucceeded())).
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-a-updated.yaml", metav1.DeletePropagationForeground),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-b-updated.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-a-updated.yaml"),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-b-updated.yaml"),
			)).
			WithTeardown("DeleteDeps", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "deps.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "deps.yaml"),
			)).
			Feature(),
	)
}

// TestUpgradeDependencyDigest tests that a dependency digest is upgraded when the parent configuration is updated.
// The packages used in this test are built and pushed manually and the manifests must remain unchanged to ensure
// the test scenario is not broken. Corresponding meta file can be found under
// test/e2e/manifests/pkg/dependency-upgrade/digest/package folder.
func TestUpgradeDependencyDigest(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/dependency-upgrade/digest"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration with a dependency on provider with digest upgrades when dependency changes to another digest.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-initial.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration-initial.yaml"),
			)).
			Assess("RequiredProviderIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-initial.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("UpdateConfiguration",
				funcs.ApplyResources(FieldManager, manifests, "configuration-updated.yaml")).
			Assess("ProviderUpgradedToNewDigestAndHealthy", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-contrib-provider-nop"}}, "spec.package", "xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()))).
			Assess("ConfigurationIsStillHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-updated.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("LockConditionDependencyResolutionSucceeded",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", v1beta1.ResolutionSucceeded())). // TODO(ezgidemirel): use ResourceHasConditionWithin instead
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-updated.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-updated.yaml"),
			)).
			WithTeardown("DeleteRequiredProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
			)).
			WithTeardown("DeleteProviderRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "crossplane-contrib-provider-nop"),
			).Feature(),
	)
}

// TestUpgradeAlreadyExistsDependency tests that a previously installed dependency is upgraded to the minimal valid version when the parent configuration is updated.
// The packages used in this test are built and pushed manually and the manifests must remain unchanged to ensure
// the test scenario is not broken. Corresponding meta file can be found under
// test/e2e/manifests/pkg/dependency-upgrade/already-exists/package folder.
func TestUpgradeAlreadyExistsDependency(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/dependency-upgrade/already-exists"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a newly installed Configuration updates to existing dependency to the minimal valid version.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			// Deliberate change: cool-provider is user-installed. The
			// LockRevision package manager never changes the version of a
			// user-installed package. A dependent that needs another version
			// is a conflict.
			WithLabel(config.LabelPackageManager, config.PackageManagerCurrent).
			WithSetup("ApplyDependency", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "provider.yaml"),
			)).
			Assess("RequiredProviderIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			Assess("ConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ProviderUpgradedToNewVersionAndHealthy", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "cool-provider"}}, "spec.package", "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()))).
			Assess("ConfigurationIsStillHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("LockConditionDependencyResolutionSucceeded",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "lock.yaml", v1beta1.ResolutionSucceeded())). // TODO(ezgidemirel): use ResourceHasConditionWithin instead
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			WithTeardown("DeleteRequiredConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-nop.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-nop.yaml"),
			)).
			WithTeardown("DeleteConfigurationRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "crossplane-e2e-depends-on-provider-nop"),
			).
			WithTeardown("DeleteRequiredProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
			)).
			WithTeardown("DeleteProviderRevision", funcs.AllOf(
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "cool-provider"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "crossplane-contrib-provider-nop"),
			)).Feature(),
	)
}

// TestNoValidVersion tests that a Configuration will not become healthy if there is no valid version for its dependency.
// The packages used in this test are built and pushed manually and the manifests must remain unchanged to ensure
// the test scenario is not broken. Corresponding meta file can be found under
// test/e2e/manifests/pkg/dependency-upgrade/no-valid/package folder.
func TestNoValidVersion(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/dependency-upgrade/no-valid"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration will not become healthy if there is no valid version for its dependency.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			// Deliberate change: the LockRevision package manager changes
			// nothing until the whole change validates. It holds back a root
			// whose dependencies can't be satisfied, so it never installs the
			// dependencies this test expects to find.
			WithLabel(config.LabelPackageManager, config.PackageManagerCurrent).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			Assess("RequiredProviderIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("RequiredConfigurationIsUnhealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-nop.yaml", pkgv1.Unhealthy(), pkgv1.Active())).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			WithTeardown("DeleteRequiredConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-nop.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-nop.yaml"),
			)).
			WithTeardown("DeleteConfigurationRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "crossplane-e2e-depends-on-provider-nop"),
			).
			WithTeardown("DeleteRequiredProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
			)).
			WithTeardown("DeleteProviderRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "crossplane-contrib-provider-nop"),
			).Feature(),
	)
}

// TestDowngrade tests that a Configuration will become healthy after downgrading a dependency version.
// The packages used in this test are built and pushed manually and the manifests must remain unchanged to ensure
// the test scenario is not broken. Corresponding meta file can be found under
// test/e2e/manifests/pkg/dependency-upgrade/downgrade/package folder.
func TestDowngrade(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/dependency-upgrade/downgrade"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration will become healthy after downgrading a dependency version.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			// Deliberate change: the LockRevision package manager never
			// downgrades a dependency except during a rollback.
			WithLabel(config.LabelPackageManager, config.PackageManagerCurrent).
			WithSetup("ApplyConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			Assess("RequiredProviderIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("RequiredConfigurationIsHealthy",
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-nop.yaml", pkgv1.Healthy(), pkgv1.Active())).
			Assess("ProviderDowngradedToNewVersionAndHealthy", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-contrib-provider-nop"}}, "spec.package", "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()))).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			WithTeardown("DeleteRequiredConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-nop.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-nop.yaml"),
			)).
			WithTeardown("DeleteConfigurationRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "crossplane-e2e-depends-on-provider-nop"),
			).
			WithTeardown("DeleteRequiredProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
			)).
			WithTeardown("DeleteProviderRevision",
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "crossplane-contrib-provider-nop"),
			).Feature(),
	)
}

// TestImageConfigAuth tests that we can install a private package as a dependency by providing registry pull
// credentials through ImageConfig API.
// The packages used in this test are built and pushed manually and the manifests must remain unchanged to ensure
// the test scenario is not broken. Corresponding meta file can be found at
// test/e2e/manifests/pkg/image-config/authentication/configuration-with-private-dependency/package.
func TestImageConfigAuth(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/authentication/configuration-with-private-dependency"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that we can install a private package as a dependency by providing registry pull credentials through ImageConfig API.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("ApplyImageConfig", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "pull-secret.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "image-config.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			Assess("ProviderInstalledAndHealthy", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("ConfigurationInstalledAndHealthy", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
				// We wait until the configuration revision is gone, otherwise
				// the provider we will be deleting next might come back as a
				// result of the configuration revision being reconciled again.
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "e2e-configuration-with-private-dependency"),
			)).
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
				// Provider is a copy of provider-nop, so waiting until nop
				// CRD is gone is sufficient to ensure the provider completely
				// deleted including all revisions.
				funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).Feature(),
	)
}

// TestImageConfigVerificationWithKey tests that we can verify signature on a configuration when signed with a key.
// The providers used in this test are built and pushed manually with the necessary signatures and attestations, they
// are just a copy of the provider-nop package.
//
// NOTE(negz): Unclassified. The SignatureVerificationFailed assessment expects
// Installed to be False with reason UnpackingPackage. The LockRevision package
// manager verifies signatures while planning, and holds back a root that
// fails. Should a held back root keep today's reasons, such as
// UnpackingPackage, or report new ones? Until someone decides, this test and
// the other signature verification tests that assert a failure aren't tagged
// for either package manager.
func TestImageConfigVerificationWithKey(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/signature-verification/with-key"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that we can verify signature on a configuration when signed with a key.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageSignatureVerification).
			WithSetup("ApplyImageConfig", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "image-config.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "image-config.yaml"),
			)).
			WithSetup("ApplyUnsignedPackage", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-unsigned.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration-unsigned.yaml"),
			)).
			Assess("SignatureVerificationFailed", funcs.AllOf(
				// Verification fails before the revision is created, so only the
				// Configuration exists and it's stuck unpacking.
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "e2e-configuration-signed-with-key"}}, pkgv1.Unpacking(), pkgv1.Unhealthy()),
			)).
			Assess("SignatureVerificationSucceeded", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-signed.yaml"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "e2e-configuration-signed-with-key"}}, "status.currentRevision", funcs.Any),
				CurrentPackageRevisionHasConditionWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "e2e-configuration-signed-with-key"}}, &pkgv1.ConfigurationRevision{}, pkgv1.RevisionHealthy()),
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "e2e-configuration-signed-with-key"}}, pkgv1.Active(), pkgv1.Healthy()),
			)).
			WithTeardown("DeletePackageAndImageConfig", funcs.AllOf(
				funcs.DeleteResources(manifests, "image-config.yaml"),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-signed.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-signed.yaml"),
			)).Feature(),
	)
}

// TestImageConfigVerificationKeyless tests that we can verify signature on a provider when signed keyless.
// The providers used in this test are built and pushed manually with the necessary signatures and attestations, they
// are just a copy of the provider-nop package.
//
// NOTE(negz): Unclassified, for the same reason as
// TestImageConfigVerificationWithKey.
func TestImageConfigVerificationKeyless(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/signature-verification/keyless"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that we can verify signature on a provider when signed keyless.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageSignatureVerification).
			WithSetup("ApplyImageConfig", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "image-config.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "image-config.yaml"),
			)).
			WithSetup("ApplyUnsignedPackage", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-unsigned.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "provider-unsigned.yaml"),
			)).
			Assess("SignatureVerificationFailed", funcs.AllOf(
				// Verification fails before the revision is created, so only the
				// Provider exists and it's stuck unpacking.
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-provider-signed-keyless"}}, pkgv1.Unpacking(), pkgv1.Unhealthy()),
			)).
			Assess("SignatureVerificationSucceeded", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-signed.yaml"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-provider-signed-keyless"}}, "status.currentRevision", funcs.Any),
				CurrentPackageRevisionHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-provider-signed-keyless"}}, &pkgv1.ProviderRevision{}, pkgv1.RevisionHealthy()),
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-provider-signed-keyless"}}, pkgv1.Active(), pkgv1.Healthy()),
			)).
			WithTeardown("DeletePackageAndImageConfig", funcs.AllOf(
				funcs.DeleteResources(manifests, "image-config.yaml"),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-signed.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-signed.yaml"),
				// Providers are a copy of provider-nop, so waiting until nop
				// CRD is gone is sufficient to ensure the provider completely
				// deleted including all revisions.
				funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).Feature(),
	)
}

// TestImageConfigAttestationVerificationPrivateKeylessCosignV2 tests that we can verify signature and attestations on a private
// provider when signed keyless using cosign v2.
// The providers used in this test are built and pushed manually with the necessary signatures and attestations, they
// are just a copy of the provider-nop package.
//
// NOTE(negz): Unclassified, for the same reason as
// TestImageConfigVerificationWithKey.
func TestImageConfigAttestationVerificationPrivateKeylessCosignV2(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/signature-verification/keyless-private-with-attestation"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that we can verify signature and attestations on a private provider when signed keyless with cosign v2.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageSignatureVerification).
			WithSetup("ApplyImageConfig", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "image-config.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "image-config.yaml"),
			)).
			WithSetup("ApplyUnsignedPackage", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-unsigned-cosign-v2.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "provider-unsigned-cosign-v2.yaml"),
			)).
			Assess("SignatureVerificationFailed", funcs.AllOf(
				// Verification fails before the revision is created, so only the
				// Provider exists and it's stuck unpacking.
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-private-provider-signed-keyless-v2"}}, pkgv1.Unpacking(), pkgv1.Unhealthy()),
			)).
			Assess("SignatureVerificationSucceeded", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-signed-cosign-v2.yaml"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-private-provider-signed-keyless-v2"}}, "status.currentRevision", funcs.Any),
				CurrentPackageRevisionHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-private-provider-signed-keyless-v2"}}, &pkgv1.ProviderRevision{}, pkgv1.RevisionHealthy()),
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-private-provider-signed-keyless-v2"}}, pkgv1.Active(), pkgv1.Healthy()),
			)).
			WithTeardown("DeletePackageAndImageConfig", funcs.AllOf(
				funcs.DeleteResources(manifests, "image-config.yaml"),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-signed-cosign-v2.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-signed-cosign-v2.yaml"),
				// Providers are a copy of provider-nop, so waiting until nop
				// CRD is gone is sufficient to ensure the provider completely
				// deleted including all revisions.
				funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).Feature(),
	)
}

// TestImageConfigAttestationVerificationPrivateKeylessCosignV3 tests that we can verify signature and attestations on a private
// provider when signed keyless using cosign v3.
// The providers used in this test are built and pushed manually with the necessary signatures and attestations, they
// are just a copy of the provider-nop package.
func TestImageConfigAttestationVerificationPrivateKeylessCosignV3(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/signature-verification/keyless-private-with-attestation"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that we can verify signature and attestations on a private provider when signed keyless with cosign v3.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageSignatureVerification).
			WithSetup("ApplyImageConfig", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "image-config.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "image-config.yaml"),
			)).
			Assess("SignatureVerificationSucceeded", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-signed-cosign-v3.yaml"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-private-provider-signed-keyless-v3"}}, "status.currentRevision", funcs.Any),
				CurrentPackageRevisionHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-private-provider-signed-keyless-v3"}}, &pkgv1.ProviderRevision{}, pkgv1.RevisionHealthy()),
				funcs.ResourceHasConditionWithin(2*time.Minute, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-private-provider-signed-keyless-v3"}}, pkgv1.Active(), pkgv1.Healthy()),
			)).
			WithTeardown("DeletePackageAndImageConfig", funcs.AllOf(
				funcs.DeleteResources(manifests, "image-config.yaml"),
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-signed-cosign-v3.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-signed-cosign-v3.yaml"),
				// Providers are a copy of provider-nop, so waiting until nop
				// CRD is gone is sufficient to ensure the provider completely
				// deleted including all revisions.
				funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).Feature(),
	)
}

// TestImageConfigRewrite tests that we can install a package and its
// dependencies from an alternative registry by rewriting image paths with the
// ImageConfig API.
//
// The packages used in this test are built and pushed manually and the
// manifests must remain unchanged to ensure the test scenario is not
// broken. Corresponding meta file can be found at
// test/e2e/manifests/pkg/image-config/rewrite/package.
func TestImageConfigRewrite(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/image-config/rewrite"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that we can install a package and its dependencies from an alternative registry by rewriting image paths with the ImageConfig API.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("ApplyImageConfig", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "image-config.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
			)).
			Assess("ProviderInstalledAndHealthy", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "provider.yaml", "status.resolvedPackage", "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0"),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "provider.yaml", "status.appliedImageConfigRefs[0].name", "e2e-rewrite"),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "provider.yaml", "status.appliedImageConfigRefs[0].reason", string(pkgv1.ImageConfigReasonRewrite)),
			)).
			Assess("ConfigurationInstalledAndHealthy", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "configuration.yaml", "status.resolvedPackage", "xpkg.crossplane.io/crossplane/e2e-rewrite:v0.1.0"),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "configuration.yaml", "status.appliedImageConfigRefs[0].name", "e2e-rewrite"),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "configuration.yaml", "status.appliedImageConfigRefs[0].reason", string(pkgv1.ImageConfigReasonRewrite)),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
				// We wait until the configuration revision is gone, otherwise
				// the provider we will be deleting next might come back as a
				// result of the configuration revision being reconciled again.
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "e2e-rewrite"),
			)).
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
				// Provider is provider-nop, so waiting until nop CRD is gone is
				// sufficient to ensure the provider completely deleted
				// including all revisions.
				funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).Feature(),
	)
}

func CurrentProviderRevisionHasFieldValueWithin(
	d time.Duration,
	providerName string,
	path string,
	want any,
) features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		p := &pkgv1.Provider{}
		if err := c.Client().Resources().Get(ctx, providerName, "", p); err != nil {
			t.Errorf("cannot get Provider %q: %v", providerName, err)
			return ctx
		}

		pr := &pkgv1.ProviderRevision{
			ObjectMeta: metav1.ObjectMeta{
				Name: p.Status.CurrentRevision,
			},
		}

		if pr.GetName() == "" {
			t.Errorf("provider %q has an empty status.currentRevision; this is unexpected after the provider became healthy and active", providerName)
			return ctx
		}

		return funcs.ResourceHasFieldValueWithin(
			d,
			pr,
			path,
			want,
		)(ctx, t, c)
	}
}

func TestCommonAnnotationsAndLabels(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/provider"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that commonAnnotations and commonLabels are propagated down to provider revision objects.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("ApplyProviderWithCommonAnnotationsAndLabels", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-common-annotations-and-labels.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "provider-common-annotations-and-labels.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-common-annotations-and-labels.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("AnnotationsPropagated",
				CurrentProviderRevisionHasFieldValueWithin(
					1*time.Minute,
					"provider-nop",
					"spec.commonAnnotations.foo",
					"bar",
				)).
			Assess("LabelsPropagated",
				CurrentProviderRevisionHasFieldValueWithin(
					1*time.Minute,
					"provider-nop",
					"spec.commonLabels.baz",
					"qux",
				)).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-common-annotations-and-labels.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider-common-annotations-and-labels.yaml"),
				funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).
			Feature(),
	)
}

// TestActivationPolicyAutomatic tests that the automatic revision activation
// policy works correctly.
func TestActivationPolicyAutomatic(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/activation/automatic"

	cfgrev1 := &pkgv1.ConfigurationRevision{ObjectMeta: metav1.ObjectMeta{Name: "e2e-activation-73591874542d"}}
	cfgrev2 := &pkgv1.ConfigurationRevision{ObjectMeta: metav1.ObjectMeta{Name: "e2e-activation-5a414a4fc3b8"}}

	provrev1 := &pkgv1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: "e2e-activation-provider-nop-e956f0998e8f"}}
	provrev2 := &pkgv1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: "e2e-activation-provider-nop-bb2f70dd2d3d"}}

	funcrev1 := &pkgv1.FunctionRevision{ObjectMeta: metav1.ObjectMeta{Name: "e2e-activation-function-dummy-b9bf9f183c5a"}}
	funcrev2 := &pkgv1.FunctionRevision{ObjectMeta: metav1.ObjectMeta{Name: "e2e-activation-function-dummy-b5b7d53a27d3"}}

	deployment := func(name string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	}
	service := func(name string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	}
	secret := func(name string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	}

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that the automatic revision activation policy works correctly.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// Deliberate change: this test asserts revision names, which the
			// current package manager derives from the package's digest and
			// generation. The LockRevision package manager derives them from
			// the digest and the package spec.
			WithLabel(config.LabelPackageManager, config.PackageManagerCurrent).
			Assess("InstallConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-1.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-1.yaml", pkgv1.Healthy(), pkgv1.Active()),

				funcs.ResourceCreatedWithin(2*time.Minute, cfgrev1),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, cfgrev1, "spec.revision", int64(1)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, cfgrev1, "spec.desiredState", "Active"),
				// Check that the composition in the configuration was created.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &apiextensionsv1.Composition{ObjectMeta: metav1.ObjectMeta{Name: "xnopresources.nop.example.org"}}, "metadata.labels[e2eTestRevision]", "one"),
			)).
			Assess("InstallFunction", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "function-1.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "function-1.yaml", pkgv1.Healthy(), pkgv1.Active()),

				funcs.ResourceCreatedWithin(2*time.Minute, funcrev1),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, funcrev1, "spec.revision", int64(1)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, funcrev1, "spec.desiredState", "Active"),
				// Check that the function's deployment uses the correct image
				// and its service targets the correct deployment.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, deployment(funcrev1.Name), "spec.template.spec.containers[0].image", "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service(funcrev1.Name), "spec.selector[pkg.crossplane.io/revision]", funcrev1.Name),
				// Check that the active revision is the sole owner of the
				// objects. These objects are not shared for functions.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service(funcrev1.Name), "metadata.ownerReferences", funcs.SolelyOwnedBy(funcrev1.Name)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, secret(funcrev1.Name+"-tls-server"), "metadata.ownerReferences", funcs.SolelyOwnedBy(funcrev1.Name)),
			)).
			Assess("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-1.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-1.yaml", pkgv1.Healthy(), pkgv1.Active()),

				funcs.ResourceCreatedWithin(2*time.Minute, provrev1),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, provrev1, "spec.revision", int64(1)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, provrev1, "spec.desiredState", "Active"),
				// Check that the provider's MRD was created.
				funcs.ResourceHasConditionWithin(2*time.Minute,
					&apiextensionsv1alpha1.ManagedResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}},
					apiextensionsv1alpha1.EstablishedManaged(),
				),
				// Check that the providers's deployment uses the correct image
				// and its service targets the correct deployment.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, deployment(provrev1.Name), "spec.template.spec.containers[0].image", "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service("e2e-activation-provider-nop"), "spec.selector[pkg.crossplane.io/revision]", provrev1.Name),
				// Check that the active revision is the sole owner of the
				// objects that are shared by every revision of the provider.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service("e2e-activation-provider-nop"), "metadata.ownerReferences", funcs.SolelyOwnedBy(provrev1.Name)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, secret("e2e-activation-provider-nop-tls-server"), "metadata.ownerReferences", funcs.SolelyOwnedBy(provrev1.Name)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, secret("e2e-activation-provider-nop-tls-client"), "metadata.ownerReferences", funcs.SolelyOwnedBy(provrev1.Name)),
			)).
			Assess("UpdateConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-2.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration-2.yaml", pkgv1.Healthy(), pkgv1.Active()),

				funcs.ResourceCreatedWithin(2*time.Minute, cfgrev2),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, cfgrev2, "spec.revision", int64(2)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, cfgrev2, "spec.desiredState", "Active"),
				// Check that the old revision was deactivated.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, cfgrev1, "spec.desiredState", "Inactive"),
				// Check that the composition in the configuration was updated.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, &apiextensionsv1.Composition{ObjectMeta: metav1.ObjectMeta{Name: "xnopresources.nop.example.org"}}, "metadata.labels[e2eTestRevision]", "two"),
			)).
			Assess("UpdateFunction", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "function-2.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "function-2.yaml", pkgv1.Healthy(), pkgv1.Active()),

				funcs.ResourceCreatedWithin(2*time.Minute, funcrev2),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, funcrev2, "spec.revision", int64(2)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, funcrev2, "spec.desiredState", "Active"),
				// Check that the old revision was deactivated.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, funcrev1, "spec.desiredState", "Inactive"),
				// Check that the function's deployment uses the correct image
				// and its service targets the correct deployment.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, deployment(funcrev2.Name), "spec.template.spec.containers[0].image", "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service(funcrev2.Name), "spec.selector[pkg.crossplane.io/revision]", funcrev2.Name),
				// Check that the new revision is the sole owner of its
				// objects. These objects are not shared for functions.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service(funcrev2.Name), "metadata.ownerReferences", funcs.SolelyOwnedBy(funcrev2.Name)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, secret(funcrev2.Name+"-tls-server"), "metadata.ownerReferences", funcs.SolelyOwnedBy(funcrev2.Name)),
			)).
			Assess("UpdateProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-2.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "provider-2.yaml", pkgv1.Healthy(), pkgv1.Active()),

				funcs.ResourceCreatedWithin(2*time.Minute, provrev2),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, provrev2, "spec.revision", int64(2)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, provrev2, "spec.desiredState", "Active"),
				// Check that the old revision was deactivated.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, provrev1, "spec.desiredState", "Inactive"),
				// Check that the provider's MRD is still established.
				funcs.ResourceHasConditionWithin(2*time.Minute,
					&apiextensionsv1alpha1.ManagedResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}},
					apiextensionsv1alpha1.EstablishedManaged(),
				),
				// Check that the providers's deployment uses the correct image
				// and its service targets the correct deployment.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, deployment(provrev2.Name), "spec.template.spec.containers[0].image", "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service("e2e-activation-provider-nop"), "spec.selector[pkg.crossplane.io/revision]", provrev2.Name),
				// Check that the incoming revision took sole ownership of the
				// objects it shares with the revision it replaced, leaving the
				// outgoing revision no owner reference at all.
				funcs.ResourceHasFieldValueWithin(2*time.Minute, service("e2e-activation-provider-nop"), "metadata.ownerReferences", funcs.SolelyOwnedBy(provrev2.Name)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, secret("e2e-activation-provider-nop-tls-server"), "metadata.ownerReferences", funcs.SolelyOwnedBy(provrev2.Name)),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, secret("e2e-activation-provider-nop-tls-client"), "metadata.ownerReferences", funcs.SolelyOwnedBy(provrev2.Name)),
			)).
			WithTeardown("Cleanup", funcs.AllOf(
				funcs.DeleteResources(manifests, "configuration-2.yaml"),
				funcs.ResourceDeletedWithin(2*time.Minute, cfgrev1),
				funcs.ResourceDeletedWithin(2*time.Minute, cfgrev2),
				funcs.ResourceDeletedWithin(2*time.Minute, &apiextensionsv1.Composition{ObjectMeta: metav1.ObjectMeta{Name: "xnopresources.nop.example.org"}}),

				funcs.DeleteResources(manifests, "function-2.yaml"),
				funcs.ResourceDeletedWithin(2*time.Minute, funcrev1),
				funcs.ResourceDeletedWithin(2*time.Minute, funcrev2),

				funcs.DeleteResources(manifests, "provider-2.yaml"),
				funcs.ResourceDeletedWithin(2*time.Minute, provrev1),
				funcs.ResourceDeletedWithin(2*time.Minute, provrev2),
				funcs.ResourceDeletedWithin(2*time.Minute, &apiextensionsv1alpha1.ManagedResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
			)).Feature(),
	)
}

// TestActivationPolicyManual tests that a package with the manual revision
// activation policy only runs a revision once a user activates it, both when
// it's installed and when it's upgraded.
func TestActivationPolicyManual(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/activation/manual"

	const providerName = "e2e-activation-manual-provider-nop"

	provider := &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}}

	// Recorded by the assessments below.
	var firstRevision string

	// activateCurrentRevision does what a user does to activate a revision.
	activateCurrentRevision := func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		name, err := currentRevision(ctx, c, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}})
		if err != nil {
			t.Error(err)
			return ctx
		}

		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			pr := &pkgv1.ProviderRevision{}
			if err := c.Client().Resources().Get(ctx, name, "", pr); err != nil {
				return err
			}

			pr.Spec.DesiredState = pkgv1.PackageRevisionActive

			return c.Client().Resources().Update(ctx, pr)
		}); err != nil {
			t.Errorf("cannot activate revision %s: %v", name, err)
			return ctx
		}

		t.Logf("Activated revision %s", name)

		return ctx
	}

	// noRuntime holds while no revision of the provider owns a Deployment.
	noRuntime := func(ctx context.Context, c *envconf.Config) error {
		objs, err := funcs.PackageRevisionObjects(ctx, c, &pkgv1.ProviderRevisionList{}, providerName, namespace)
		if err != nil {
			return err
		}

		for _, o := range objs {
			if _, ok := o.(*appsv1.Deployment); ok {
				return errors.Errorf("revision of provider %s has deployment %s", providerName, o.GetName())
			}
		}

		return nil
	}

	// currentRevisionNotActive holds while the provider's current revision
	// isn't activated. The package manager leaves a revision it hasn't
	// activated with no desired state at all, rather than Inactive.
	currentRevisionNotActive := func(ctx context.Context, c *envconf.Config) error {
		name, err := currentRevision(ctx, c, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}})
		if err != nil {
			return err
		}

		pr := &pkgv1.ProviderRevision{}
		if err := c.Client().Resources().Get(ctx, name, "", pr); err != nil {
			return err
		}

		if pr.Spec.DesiredState == pkgv1.PackageRevisionActive {
			return errors.Errorf("revision %s is active", name)
		}

		return nil
	}

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that the manual revision activation policy only runs a revision once a user activates it.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeLarge).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// Deliberate change: users of the LockRevision package manager
			// approve a LockRevision rather than activating a package
			// revision. Only the package manager sets a revision's
			// spec.desiredState.
			WithLabel(config.LabelPackageManager, config.PackageManagerCurrent).
			Assess("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-1.yaml"),
				funcs.ResourceHasFieldValueWithin(2*time.Minute, provider, "status.currentRevision", funcs.Any),
				funcs.ResourceHasConditionWithin(2*time.Minute, provider, pkgv1.Inactive()),
				func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
					t.Helper()

					name, err := currentRevision(ctx, c, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}})
					if err != nil {
						t.Error(err)
						return ctx
					}

					firstRevision = name

					return ctx
				},
			)).
			Assess("RevisionStaysInactive", funcs.HoldsWhile(noRuntime, funcs.HoldsWhile(currentRevisionNotActive, funcs.SleepFor(15*time.Second)))).
			Assess("ActivateRevision", funcs.AllOf(
				activateCurrentRevision,
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				CurrentProviderRevisionHasFieldValueWithin(1*time.Minute, providerName, "status.resolvedImage", "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1"),
			)).
			// The current package manager deactivates the old revision as
			// soon as it creates the new one, so this test doesn't assert
			// anything about the old revision until the new one is active.
			Assess("UpgradeProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-2.yaml"),
				funcs.ResourceValidatedWithin(2*time.Minute, provider, func(o k8s.Object) bool {
					p := o.(*pkgv1.Provider)
					return p.Status.CurrentRevision != "" && p.Status.CurrentRevision != firstRevision
				}),
				funcs.ResourceHasConditionWithin(2*time.Minute, provider, pkgv1.Inactive()),
			)).
			Assess("UpgradedRevisionStaysInactive", funcs.HoldsWhile(currentRevisionNotActive, funcs.SleepFor(15*time.Second))).
			Assess("ActivateUpgradedRevision", funcs.AllOf(
				activateCurrentRevision,
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				CurrentProviderRevisionHasFieldValueWithin(1*time.Minute, providerName, "status.resolvedImage", "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0"),
			)).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-2.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider-2.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, providerName),
			)).
			Feature(),
	)
}

// currentRevision returns the name of the supplied package's current
// revision.
func currentRevision(ctx context.Context, c *envconf.Config, pkg pkgv1.Package) (string, error) {
	if err := c.Client().Resources().Get(ctx, pkg.GetName(), "", pkg); err != nil {
		return "", errors.Wrapf(err, "cannot get package %s", pkg.GetName())
	}

	if pkg.GetPackageStatus().CurrentRevision == "" {
		return "", errors.Errorf("package %s has no current revision", pkg.GetName())
	}

	return pkg.GetPackageStatus().CurrentRevision, nil
}

// TestCompositionFunctionUpgradeFromDependency tests the upgrade path where a
// function is first installed as a normal dependency of a Configuration (whose
// Composition references it by name), and a new version of the Composition then
// references a new version of the same function by OCI ref. The
// composition-owned external FunctionRevision should be added to the existing,
// manager-owned Function.
func TestCompositionFunctionUpgradeFromDependency(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/composition-function-upgrade"

	// externalRefsLen returns a checker that passes when
	// status.externalRevisionRefs has exactly n entries.
	externalRefsLen := func(n int) funcs.FieldValueChecker {
		return func(got any) bool {
			s, ok := got.([]any)
			return ok && len(s) == n
		}
	}

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests upgrading a Configuration with a function dependency to one containing a composition that references the function by OCI ref.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePipelineOCIReferences).
			WithSetup("InstallConfigurationV1", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesCreatedWithin(1*time.Minute, manifests, "configuration.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("DependencyFunctionInstalled", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "function.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "function.yaml", "spec.package", "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0"),
			)).
			Assess("XRIsReadyOnV1", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "xr.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "xr.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "xr.yaml", xpv2.Available()),
				funcs.ResourcesHaveFieldValueWithin(1*time.Minute, manifests, "xr.yaml", "status.coolerField", "served-by-v1-composition"),
			)).
			Assess("UpgradeToV2AddsExternalRevision", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-updated.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "configuration-updated.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveFieldValueWithin(3*time.Minute, manifests, "function.yaml", "status.externalRevisionRefs", externalRefsLen(1)),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "function.yaml", "spec.package", "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "function.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "xr.yaml", xpv2.Available()),
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "xr.yaml", "status.coolerField", "served-by-v2-composition"),
			)).
			WithTeardown("DeleteXR", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "xr.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "xr.yaml"),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-updated.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "configuration-updated.yaml"),
				// Deleting the Configuration deletes its CompositionRevisions.
				// The Function was installed as a dependency, so it must not be
				// garbage collected with them, but the external revisions
				// they owned are, so the package manager should drop them
				// from the Function's status.
				funcs.ResourcesHaveFieldValueWithin(2*time.Minute, manifests, "function.yaml", "status.externalRevisionRefs", funcs.NotFound),
				funcs.ResourcesHaveFieldValueWithin(1*time.Minute, manifests, "function.yaml", "spec.package", "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0"),
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "function.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			// Dependencies are not deleted automatically; clean up the Function.
			WithTeardown("DeleteFunction", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "function.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "function.yaml"),
			)).
			Feature(),
	)
}

// TestRevisionHistoryLimit tests that the package manager garbage collects a
// package's oldest revisions once it has more than its revision history limit
// of inactive revisions.
func TestRevisionHistoryLimit(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/revision-history-limit"

	const providerName = "e2e-revision-history-limit"

	provider := &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}}
	revisionsOfProvider := resources.WithLabelSelector(pkgv1.LabelParentPackage + "=" + providerName)

	// Recorded by the assessments below.
	var firstRevision string

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that the package manager garbage collects revisions beyond a package's revision history limit.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// Deliberate change: the LockRevision package manager never
			// garbage collects a revision that a retained LockRevision
			// references, so revisionHistoryLimit doesn't remove the
			// revisions this test expects it to.
			WithLabel(config.LabelPackageManager, config.PackageManagerCurrent).
			Assess("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-1.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
					t.Helper()

					name, err := currentRevision(ctx, c, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}})
					if err != nil {
						t.Error(err)
						return ctx
					}

					firstRevision = name

					return ctx
				},
			)).
			Assess("UpgradeProviderTwice", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-2.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				funcs.ApplyResources(FieldManager, manifests, "provider-3.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				CurrentProviderRevisionHasFieldValueWithin(1*time.Minute, providerName, "status.resolvedImage", "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1"),
			)).
			Assess("OldestRevisionIsGarbageCollected", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()
				return funcs.ResourceDeletedWithin(1*time.Minute, &pkgv1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: firstRevision}})(ctx, t, c)
			}).
			// The active revision plus revisionHistoryLimit inactive ones.
			Assess("LimitPlusOneRevisionsRemain",
				funcs.HoldsWhile(funcs.ListedResourcesCount(&pkgv1.ProviderRevisionList{}, 2, revisionsOfProvider), funcs.SleepFor(10*time.Second))).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-3.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider-3.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, providerName),
			)).
			Feature(),
	)
}

// TestPausedPackage tests that the package manager doesn't act on a paused
// package, and resumes when it's unpaused.
func TestPausedPackage(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/paused-package"

	const providerName = "e2e-paused-package"

	provider := &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}}
	revisionsOfProvider := resources.WithLabelSelector(pkgv1.LabelParentPackage + "=" + providerName)

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that changing a paused package's spec.package doesn't create a revision until the package is unpaused.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("PauseProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-paused.yaml"),
				funcs.ResourceHasConditionWithin(1*time.Minute, provider, xpv2.ReconcilePaused()),
			)).
			// ResourceHasConditionWithin requires the condition's observed
			// generation to match the package's, so the package manager must
			// have seen the new spec.package and declined to act on it.
			Assess("UpgradePausedProvider", funcs.HoldsWhile(
				funcs.ListedResourcesCount(&pkgv1.ProviderRevisionList{}, 1, revisionsOfProvider),
				funcs.AllOf(
					funcs.ApplyResources(FieldManager, manifests, "provider-paused-upgrade.yaml"),
					funcs.ResourceHasConditionWithin(1*time.Minute, provider, xpv2.ReconcilePaused()),
					funcs.SleepFor(10*time.Second),
				),
			)).
			Assess("UnpauseProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-upgrade.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				CurrentProviderRevisionHasFieldValueWithin(1*time.Minute, providerName, "status.resolvedImage", "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0"),
			)).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-upgrade.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider-upgrade.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, providerName),
			)).
			Feature(),
	)
}

// TestPackageConditionsDuringUpgrade tests that a package stays installed
// while it upgrades, and reports the upgraded revision's health afterwards.
func TestPackageConditionsDuringUpgrade(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/conditions-during-upgrade"

	const providerName = "e2e-conditions-during-upgrade"

	provider := &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}}

	// Recorded by the setup below.
	var initialRevision string

	// The Healthy condition isn't checked during the upgrade, because what it
	// should report while two revisions are running isn't decided yet.
	installed := funcs.ListedResourcesHaveConditionsTrue(&pkgv1.ProviderList{}, 1,
		[]xpv2.ConditionType{pkgv1.TypeInstalled},
		resources.WithFieldSelector("metadata.name="+providerName),
	)

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a package's Installed condition stays True while it upgrades.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-initial.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
					t.Helper()

					name, err := currentRevision(ctx, c, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName}})
					if err != nil {
						t.Error(err)
						return ctx
					}

					initialRevision = name

					return ctx
				},
			)).
			Assess("UpgradeProvider", funcs.HoldsWhile(installed, funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider-upgrade.yaml"),
				funcs.ResourceValidatedWithin(2*time.Minute, provider, func(o k8s.Object) bool {
					p := o.(*pkgv1.Provider)
					return p.Status.CurrentRevision != "" && p.Status.CurrentRevision != initialRevision
				}),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				CurrentProviderRevisionHasFieldValueWithin(1*time.Minute, providerName, "status.resolvedImage", "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0"),
			))).
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider-upgrade.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider-upgrade.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, providerName),
			)).
			Feature(),
	)
}

// TestPackageDeletionRemovesObjects tests that deleting packages whose APIs
// hold no objects removes their revisions, and everything those revisions
// installed or ran.
func TestPackageDeletionRemovesObjects(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/package-deletion"

	const (
		providerName      = "e2e-package-deletion-provider-nop"
		configurationName = "e2e-package-deletion"
	)

	// Recorded by the assessments below.
	var installed []k8s.Object

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that deleting a Provider and a Configuration removes their revisions and the objects they installed.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			WithSetup("InstallPackages", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "*.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "*.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("RecordInstalledObjects", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				p, err := funcs.PackageRevisionObjects(ctx, c, &pkgv1.ProviderRevisionList{}, providerName, namespace)
				if err != nil {
					t.Error(err)
					return ctx
				}

				cfg, err := funcs.PackageRevisionObjects(ctx, c, &pkgv1.ConfigurationRevisionList{}, configurationName, namespace)
				if err != nil {
					t.Error(err)
					return ctx
				}

				installed = append(installed, p...)
				installed = append(installed, cfg...)

				// Make sure each package installed what we expect, so the
				// deletion assessment below can't pass vacuously.
				found := map[string]bool{}
				for _, o := range installed {
					found[o.GetObjectKind().GroupVersionKind().Kind] = true
					t.Logf("Recorded %s %s", o.GetObjectKind().GroupVersionKind().Kind, o.GetName())
				}

				for _, kind := range []string{
					pkgv1.ProviderRevisionKind, "ManagedResourceDefinition", "Deployment", "Service",
					pkgv1.ConfigurationRevisionKind, "CompositeResourceDefinition", "Composition",
				} {
					if !found[kind] {
						t.Errorf("Found no %s installed by the packages", kind)
					}
				}

				return ctx
			}).
			Assess("DeletePackages", funcs.DeleteResources(manifests, "*.yaml")).
			Assess("InstalledObjectsAreDeleted", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				fns := make([]features.Func, 0, 4+len(installed))
				fns = append(fns,
					funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "*.yaml"),
					// The CRDs generated from the provider's MRD and the
					// configuration's XRD.
					funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}),
					funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "xnopresources.nop.example.org"}}),
					funcs.ResourceDeletedWithin(2*time.Minute, &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.example.org"}}),
				)
				for _, o := range installed {
					fns = append(fns, funcs.ResourceDeletedWithin(2*time.Minute, o))
				}

				return funcs.AllOf(fns...)(ctx, t, c)
			}).
			Feature(),
	)
}

// TestPackageDeletionWaitsForObjects tests that deleting a package whose APIs
// still hold objects waits until those objects are gone.
func TestPackageDeletionWaitsForObjects(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/package-deletion-waits"

	provider := &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "e2e-package-deletion-waits-provider-nop"}}
	crd := &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "nopresources.nop.crossplane.io"}}

	// stillInstalled holds while the Provider is being deleted, but neither
	// its CRD nor the managed resource stored in it is.
	stillInstalled := func(ctx context.Context, c *envconf.Config) error {
		mr := &unstructured.Unstructured{}
		mr.SetAPIVersion("nop.crossplane.io/v1alpha1")
		mr.SetKind("NopResource")
		mr.SetName("e2e-package-deletion-waits")

		checks := []struct {
			o            k8s.Object
			wantDeleting bool
		}{
			{o: &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: provider.GetName()}}, wantDeleting: true},
			{o: &k8sapiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: crd.GetName()}}},
			{o: mr},
		}

		var problems []string

		for _, chk := range checks {
			kind := reflect.TypeOf(chk.o).Elem().Name()
			if u, ok := chk.o.(*unstructured.Unstructured); ok {
				kind = u.GetKind()
			}

			if err := c.Client().Resources().Get(ctx, chk.o.GetName(), "", chk.o); err != nil {
				problems = append(problems, fmt.Sprintf("cannot get %s %s: %v", kind, chk.o.GetName(), err))
				continue
			}

			if deleting := chk.o.GetDeletionTimestamp() != nil; deleting != chk.wantDeleting {
				problems = append(problems, fmt.Sprintf("%s %s: want being deleted %t, got %t", kind, chk.o.GetName(), chk.wantDeleting, deleting))
			}
		}

		if len(problems) > 0 {
			return errors.New(strings.Join(problems, "; "))
		}

		return nil
	}

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that deleting a Provider waits until its APIs hold no objects.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// Current bug: the current package manager deletes the Provider
			// straight away. Kubernetes then garbage collects its CRD, which
			// deletes the managed resource stored in it.
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("InstallProvider", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			WithSetup("CreateManagedResource", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "mr.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "mr.yaml", xpv2.Available()),
			)).
			Assess("DeleteProvider", funcs.DeleteResources(manifests, "provider.yaml")).
			Assess("ProviderWaitsForManagedResource", funcs.HoldsWhile(stillInstalled, funcs.SleepFor(30*time.Second))).
			Assess("DeleteManagedResource", funcs.AllOf(
				funcs.DeleteResources(manifests, "mr.yaml"),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "mr.yaml"),
				funcs.ResourceDeletedWithin(2*time.Minute, provider),
				funcs.ResourceDeletedWithin(2*time.Minute, crd),
			)).
			// If the Provider was deleted before the managed resource, nothing
			// is left to remove the managed resource's finalizer, and the CRD
			// can't finish deleting. Remove the finalizer so later tests can
			// install the CRD again.
			WithTeardown("RemoveOrphanedManagedResource", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				mr := &unstructured.Unstructured{}
				mr.SetAPIVersion("nop.crossplane.io/v1alpha1")
				mr.SetKind("NopResource")

				if err := c.Client().Resources().Get(ctx, "e2e-package-deletion-waits", "", mr); err != nil {
					// The managed resource, or its CRD, is gone.
					return ctx
				}

				mr.SetFinalizers(nil)

				if err := c.Client().Resources().Update(ctx, mr); err != nil {
					t.Errorf("cannot remove finalizers from orphaned managed resource: %v", err)
					return ctx
				}

				return funcs.ResourceDeletedWithin(2*time.Minute, crd)(ctx, t, c)
			}).
			Feature(),
	)
}

// TestSkipDependencyResolution tests that the package manager doesn't install
// the dependencies of a package that skips dependency resolution, and that the
// package becomes healthy without them.
func TestSkipDependencyResolution(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/skip-dependency-resolution"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration that skips dependency resolution becomes healthy without its dependencies being installed.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// The Configuration's only dependency is provider-nop. The package
			// manager would install it under its derived name.
			Assess("InstallConfiguration", funcs.HoldsWhile(
				funcs.ListedResourcesCount(&pkgv1.ProviderList{}, 0, resources.WithFieldSelector("metadata.name=crossplane-contrib-provider-nop")),
				funcs.AllOf(
					funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
					funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
					funcs.SleepFor(15*time.Second),
				),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "e2e-skip-dependency-resolution"),
			)).
			Feature(),
	)
}

// TestLockContents tests that the Lock records each installed package and its
// dependencies, before and after an upgrade.
//
// The Configuration's upgrade needs a newer version of its Provider
// dependency, so this test runs with dependency version upgrades enabled.
func TestLockContents(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/lock-contents"

	configuration := &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "e2e-lock-contents"}}
	provider := &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "crossplane-contrib-provider-nop"}}

	// The package manager names Lock entries after the revisions they
	// install, so the expected entries are named after each package's
	// current revision.
	initial := func(ctx context.Context, c *envconf.Config) ([]v1beta1.LockPackage, error) {
		cfgRev, err := currentRevision(ctx, c, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: configuration.GetName()}})
		if err != nil {
			return nil, err
		}

		provRev, err := currentRevision(ctx, c, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: provider.GetName()}})
		if err != nil {
			return nil, err
		}

		return []v1beta1.LockPackage{
			{
				Name:       cfgRev,
				APIVersion: new("pkg.crossplane.io/v1"),
				Kind:       new("Configuration"),
				Source:     "xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version",
				Version:    "v0.3.0",
				Dependencies: []v1beta1.Dependency{
					{
						Package:     "xpkg.upbound.io/crossplane-contrib/provider-nop",
						Type:        ptr.To(v1beta1.ProviderPackageType),
						Constraints: "=v0.3.0",
					},
				},
			},
			{
				Name:       provRev,
				APIVersion: new("pkg.crossplane.io/v1"),
				Kind:       new("Provider"),
				Source:     "xpkg.upbound.io/crossplane-contrib/provider-nop",
				Version:    "v0.3.0",
			},
		}, nil
	}

	updated := func(ctx context.Context, c *envconf.Config) ([]v1beta1.LockPackage, error) {
		cfgRev, err := currentRevision(ctx, c, &pkgv1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: configuration.GetName()}})
		if err != nil {
			return nil, err
		}

		provRev, err := currentRevision(ctx, c, &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: provider.GetName()}})
		if err != nil {
			return nil, err
		}

		return []v1beta1.LockPackage{
			{
				Name:       cfgRev,
				APIVersion: new("pkg.crossplane.io/v1"),
				Kind:       new("Configuration"),
				Source:     "xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version",
				Version:    "v0.3.1",
				Dependencies: []v1beta1.Dependency{
					{
						Package:     "xpkg.upbound.io/crossplane-contrib/provider-nop",
						Type:        ptr.To(v1beta1.ProviderPackageType),
						Constraints: "v0.3.1",
					},
				},
			},
			{
				Name:       provRev,
				APIVersion: new("pkg.crossplane.io/v1"),
				Kind:       new("Provider"),
				Source:     "xpkg.upbound.io/crossplane-contrib/provider-nop",
				Version:    "v0.3.1",
			},
		}, nil
	}

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that the Lock records each installed package and its dependencies.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePackageDependencyUpdates).
			Assess("InstallConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-initial.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, configuration, pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				funcs.LockHasPackagesWithin(1*time.Minute, initial),
			)).
			Assess("UpgradeConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration-updated.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, configuration, pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourceHasFieldValueWithin(3*time.Minute, provider, "spec.package", "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1"),
				funcs.ResourceHasConditionWithin(3*time.Minute, provider, pkgv1.Healthy(), pkgv1.Active()),
				funcs.LockHasPackagesWithin(1*time.Minute, updated),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration-updated.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "configuration-updated.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, configuration.GetName()),
			)).
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteProvider", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(1*time.Minute, manifests, "provider.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, provider.GetName()),
			)).
			Feature(),
	)
}

// TestExternalFunctionAdoptedByDependency tests that when a Configuration
// depends on a function that a Composition already installed by OCI
// reference, the package manager adopts the existing Function rather than
// failing to create it.
func TestExternalFunctionAdoptedByDependency(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/external-function-adoption"

	// The name the package manager and the Composition both derive from
	// function-dummy's repository.
	const functionName = "crossplane-contrib-function-dummy"

	fn := &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: functionName}}
	revisionsOfFunction := resources.WithLabelSelector(pkgv1.LabelParentPackage + "=" + functionName)

	revisionHealthy := func(o k8s.Object) bool {
		fr, ok := o.(*pkgv1.FunctionRevision)
		if !ok {
			return false
		}

		return fr.Status.GetCondition(pkgv1.TypeRevisionHealthy).Status == corev1.ConditionTrue
	}

	externalRefsLen := func(n int) funcs.FieldValueChecker {
		return func(got any) bool {
			s, ok := got.([]any)
			return ok && len(s) == n
		}
	}

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a Configuration's function dependency adopts a Function created for a Composition's OCI reference.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeSmall).
			WithLabel(config.LabelTestSuite, SuitePipelineOCIReferences).
			WithSetup("CreateCompositionWithFunctionOCIRef", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "setup/*.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "setup/*.yaml"),
				funcs.ResourceHasConditionWithin(3*time.Minute, fn, pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourceHasFieldValueWithin(1*time.Minute, fn, "spec.package", funcs.NotFound),
				funcs.ResourceHasFieldValueWithin(1*time.Minute, fn, "status.externalRevisionRefs", externalRefsLen(1)),
			)).
			Assess("InstallDependentConfiguration", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			Assess("FunctionIsAdopted", funcs.AllOf(
				funcs.ResourceHasFieldValueWithin(2*time.Minute, fn, "spec.package", "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0"),
				funcs.ResourceHasConditionWithin(3*time.Minute, fn, pkgv1.Healthy(), pkgv1.Active()),
				// The Composition's external revision and the package
				// manager's revision both exist, and are both healthy.
				funcs.ResourceHasFieldValueWithin(1*time.Minute, fn, "status.externalRevisionRefs", externalRefsLen(1)),
				CurrentPackageRevisionHasConditionWithin(2*time.Minute, &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: functionName}}, &pkgv1.FunctionRevision{}, pkgv1.RevisionHealthy()),
				funcs.ListedResourcesValidatedWithin(2*time.Minute, &pkgv1.FunctionRevisionList{}, 2, revisionHealthy, revisionsOfFunction),
			)).
			WithTeardown("DeleteConfiguration", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "configuration.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "e2e-external-function-adoption"),
			)).
			WithTeardown("DeleteComposition", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "setup/*.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "setup/*.yaml"),
			)).
			// Dependencies are not automatically deleted.
			WithTeardown("DeleteFunction", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "function.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "function.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.FunctionRevisionList{}, functionName),
			)).
			Feature(),
	)
}

// TestProviderFamilyWithNonDerivedNameUpgrade tests that upgrading a family
// provider and a member that depends on it in lock-step doesn't install a
// second copy of the family provider, when the user installed the family
// provider under a name other than the one the package manager derives for
// it. See https://github.com/crossplane/crossplane/issues/7880.
//
// No fake family provider exists, so provider-nop stands in for the family
// and a Configuration that depends on it stands in for the member. The bug
// doesn't depend on the family being a provider family: it happens whenever a
// dependency's revision is briefly absent from the Lock while a dependent's
// new revision is in it, and the package manager doesn't find the installed
// package because it looks it up by its derived name.
func TestProviderFamilyWithNonDerivedNameUpgrade(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/provider-family-non-derived-name"

	// The name the package manager derives for provider-nop.
	const derivedName = "crossplane-contrib-provider-nop"

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that a lock-step upgrade of a family provider with a non-derived name and its member doesn't install a second family provider.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeLarge).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// Current bug: the current package manager can install a second
			// Provider for the family under its derived name, after which
			// the Lock has two entries with the same source and dependency
			// resolution fails for every package.
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("InstallFamilyAndMember", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "provider.yaml"),
				funcs.ApplyResources(FieldManager, manifests, "configuration.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "provider.yaml", pkgv1.Healthy(), pkgv1.Active()),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "configuration.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			// In the issue's real-world report the duplicate appeared after
			// Crossplane restarted and the packages upgraded together.
			Assess("RestartCrossplane", funcs.RestartDeploymentWithin(3*time.Minute, namespace, "crossplane")).
			Assess("UpgradeFamilyAndMember", funcs.HoldsWhile(
				funcs.PackagesHaveDistinctRepositories(&pkgv1.ProviderList{}),
				funcs.HoldsWhile(funcs.LockHasDistinctSources(), funcs.AllOf(
					funcs.ApplyResources(FieldManager, manifests, "upgrade.yaml"),
					funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "upgrade.yaml", pkgv1.Healthy(), pkgv1.Active()),
					// The second Provider can appear after both packages
					// first report healthy, so keep checking for a while.
					funcs.SleepFor(1*time.Minute),
				)),
			)).
			Assess("FamilyAndMemberAreHealthy", funcs.AllOf(
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "upgrade.yaml", pkgv1.Healthy(), pkgv1.Active()),
				CurrentProviderRevisionHasFieldValueWithin(1*time.Minute, "nop-family", "status.resolvedImage", "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1"),
			)).
			WithTeardown("DeleteMember", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "configuration.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "configuration.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ConfigurationRevisionList{}, "nop-family-member"),
			)).
			WithTeardown("DeleteFamily", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "provider.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "provider.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, "nop-family"),
			)).
			// Clean up the duplicate the bug creates, if it created one.
			WithTeardown("DeleteDuplicateFamily", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				t.Helper()

				p := &pkgv1.Provider{ObjectMeta: metav1.ObjectMeta{Name: derivedName}}
				if err := c.Client().Resources().Delete(ctx, p, resources.WithDeletePropagation(string(metav1.DeletePropagationForeground))); err != nil {
					if !kerrors.IsNotFound(err) {
						t.Errorf("cannot delete provider %s: %v", derivedName, err)
					}

					return ctx
				}

				return funcs.AllOf(
					funcs.ResourceDeletedWithin(2*time.Minute, p),
					funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.ProviderRevisionList{}, derivedName),
				)(ctx, t, c)
			}).
			Feature(),
	)
}

// TestFunctionUpgradeWhileXRsReconcile tests that composite resources keep
// reconciling successfully while a function their Composition uses upgrades.
func TestFunctionUpgradeWhileXRsReconcile(t *testing.T) {
	manifests := "test/e2e/manifests/pkg/function-upgrade-xrs"

	xrs := &unstructured.UnstructuredList{}
	xrs.SetAPIVersion("example.org/v1alpha1")
	xrs.SetKind("FunctionUpgradeList")

	reconciling := funcs.ListedResourcesHaveConditionsTrue(xrs, 5, []xpv2.ConditionType{xpv2.TypeSynced, xpv2.TypeReady})

	environment.Test(t,
		features.NewWithDescription(t.Name(), "Tests that XRs stay synced and ready while a function their Composition uses upgrades.").
			WithLabel(LabelArea, LabelAreaPkg).
			WithLabel(LabelSize, LabelSizeLarge).
			WithLabel(config.LabelTestSuite, config.TestSuiteDefault).
			// Current bug: the current package manager activates the new
			// function revision as soon as it creates it, and deactivates the
			// old one. XRs select the new revision before it's ready, for
			// example before the package manager knows it has the composition
			// capability, and fail until it is. See
			// https://github.com/crossplane/crossplane/issues/7298.
			WithLabel(config.LabelPackageManager, config.PackageManagerLockRevisions).
			WithSetup("CreatePrerequisites", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "setup/*.yaml"),
				funcs.ResourcesCreatedWithin(30*time.Second, manifests, "setup/*.yaml"),
				funcs.ResourcesHaveConditionWithin(1*time.Minute, manifests, "setup/definition.yaml", apiextensionsv1.WatchingComposite()),
				funcs.ApplyResources(FieldManager, manifests, "function.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "function.yaml", pkgv1.Healthy(), pkgv1.Active()),
			)).
			WithSetup("CreateXRs", funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "xrs.yaml"),
				funcs.ResourcesHaveConditionWithin(2*time.Minute, manifests, "xrs.yaml", xpv2.Available(), xpv2.ReconcileSuccess()),
			)).
			// The old function revision should keep serving until the new one
			// is healthy, so keep checking for a while after the upgrade.
			Assess("UpgradeFunction", funcs.HoldsWhile(reconciling, funcs.AllOf(
				funcs.ApplyResources(FieldManager, manifests, "function-upgrade.yaml"),
				funcs.ResourcesHaveConditionWithin(3*time.Minute, manifests, "function-upgrade.yaml", pkgv1.Healthy(), pkgv1.Active()),
				CurrentPackageRevisionHasConditionWithin(1*time.Minute, &pkgv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "e2e-function-upgrade-dummy"}}, &pkgv1.FunctionRevision{}, pkgv1.RevisionHealthy()),
				funcs.SleepFor(30*time.Second),
			))).
			WithTeardown("DeleteXRs", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "xrs.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "xrs.yaml"),
			)).
			WithTeardown("DeleteFunction", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "function-upgrade.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "function-upgrade.yaml"),
				funcs.PackageRevisionsDeletedWithin(1*time.Minute, &pkgv1.FunctionRevisionList{}, "e2e-function-upgrade-dummy"),
			)).
			WithTeardown("DeletePrerequisites", funcs.AllOf(
				funcs.DeleteResourcesWithPropagationPolicy(manifests, "setup/*.yaml", metav1.DeletePropagationForeground),
				funcs.ResourcesDeletedWithin(2*time.Minute, manifests, "setup/*.yaml"),
			)).
			Feature(),
	)
}
