/*
Copyright 2023 The Crossplane Authors.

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

package runtime

import (
	"context"

	"github.com/google/go-containerregistry/pkg/name"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
	"github.com/crossplane/crossplane/v2/internal/initializer"
)

const (
	errDeleteProviderDeployment               = "cannot delete provider package deployment"
	errDeleteProviderService                  = "cannot delete provider package service"
	errApplyProviderDeployment                = "cannot apply provider package deployment"
	errApplyProviderSecret                    = "cannot apply provider package secret"
	errApplyProviderSA                        = "cannot apply provider package service account"
	errApplyProviderService                   = "cannot apply provider package service"
	errFmtUnavailableProviderDeployment       = "provider package deployment is unavailable with message: %s"
	errNoAvailableConditionProviderDeployment = "provider package deployment has no condition of type \"Available\" yet"
	errParseProviderImage                     = "cannot parse provider package image"
	errMigrateProviderDeployment              = "cannot migrate provider package deployment selector"
	errListMRDs                               = "cannot list ManagedResourceDefinitions to determine whether the provider runtime can start"

	msgAwaitingActivation = "Package runtime is scaled to zero; awaiting the first ManagedResourceDefinition to be activated"
)

// ProviderHooks performs runtime operations for provider packages.
type ProviderHooks struct {
	client resource.ClientApplicator

	// namespace is the namespace in which runtime objects are created.
	namespace string
	// coreServiceAccount is the name of the core Crossplane ServiceAccount. We
	// propagate its image pull secrets to the runtime ServiceAccount.
	coreServiceAccount string

	migrator DeploymentSelectorMigrator

	conditions conditions.Manager
}

// NewProviderHooks returns a new ProviderHooks.
func NewProviderHooks(c client.Client, namespace, coreServiceAccount string, m DeploymentSelectorMigrator) *ProviderHooks {
	if m == nil {
		m = NewNopDeploymentSelectorMigrator()
	}

	return &ProviderHooks{
		client: resource.ClientApplicator{
			Client:     c,
			Applicator: resource.NewAPIPatchingApplicator(c),
		},
		namespace:          namespace,
		coreServiceAccount: coreServiceAccount,
		migrator:           m,
		conditions:         conditions.ObservedGenerationPropagationManager{},
	}
}

// Pre performs operations meant to happen before establishing objects.
func (h *ProviderHooks) Pre(ctx context.Context, pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
	if pr.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
		return nil
	}

	// Migrate the deployment selector if needed. This has to happen before we
	// apply anything, so that a deployment with an outdated selector is deleted
	// and recreated by the post-establish step. Only the deployment's name and
	// namespace matter here.
	sa := deployment.ServiceAccount(pr, rc, h.namespace, nil)
	if err := h.migrator.MigrateDeploymentSelector(ctx, pr, deployment.ProviderDeployment(pr, rc, h.namespace, sa.Name, "", nil, false)); err != nil {
		return errors.Wrap(err, errMigrateProviderDeployment)
	}

	pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName = pr.GetPackageRevisionRuntimeSpec().TLSServerSecretName
	pr.GetPackageRevisionRuntimeStatus().TLSClientSecretName = pr.GetPackageRevisionRuntimeSpec().TLSClientSecretName

	// Ensure Prerequisites
	// Note(turkenh): We need certificates have generated when we get to the
	// establish step, i.e., we want to inject the CA to CRDs (webhook caBundle).
	// Therefore, we need to generate the certificates pre-establish and
	// generating certificates requires the service to be defined. This is why
	// we're creating the service here but service account and deployment in the
	// post-establish.
	svc := deployment.ProviderService(pr, rc, h.namespace)
	if err := applySharedRuntimeObject(ctx, h.client.Client, pr, svc); err != nil {
		return errors.Wrap(err, errApplyProviderService)
	}

	secClient := deployment.TLSClientSecret(pr, h.namespace)
	secServer := deployment.TLSServerSecret(pr, h.namespace)

	if secClient == nil || secServer == nil {
		// We should wait for the provider revision reconciler to set the secret
		// names before proceeding creating the TLS secrets
		return nil
	}

	if err := applySharedRuntimeObject(ctx, h.client.Client, pr, secClient); err != nil {
		return errors.Wrap(err, errApplyProviderSecret)
	}

	if err := applySharedRuntimeObject(ctx, h.client.Client, pr, secServer); err != nil {
		return errors.Wrap(err, errApplyProviderSecret)
	}

	owner := meta.AsController(meta.TypedReferenceTo(pr, pr.GetObjectKind().GroupVersionKind()))
	if err := initializer.NewTLSCertificateGenerator(secClient.Namespace, initializer.RootCACertSecretName,
		initializer.TLSCertificateGeneratorWithOwner([]metav1.OwnerReference{owner}),
		initializer.TLSCertificateGeneratorWithServerSecretName(secServer.GetName(), initializer.DNSNamesForService(svc.Name, svc.Namespace)),
		initializer.TLSCertificateGeneratorWithClientSecretName(secClient.GetName(), []string{pr.GetName()})).Run(ctx, h.client.Client); err != nil {
		return errors.Wrapf(err, "cannot generate TLS certificates for %q", pr.GetLabels()[v1.LabelParentPackage])
	}

	return nil
}

// Post performs operations meant to happen after establishing objects.
func (h *ProviderHooks) Post(ctx context.Context, pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
	if pr.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
		return nil
	}

	saPullSecrets, err := corePullSecrets(ctx, h.client.Client, h.namespace, h.coreServiceAccount)
	if err != nil {
		return err
	}

	pullSecrets, err := imageConfigPullSecrets(ctx, h.client.Client, pr)
	if err != nil {
		return err
	}

	mrds, err := h.ownedMRDs(ctx, pr)
	if err != nil {
		return err
	}

	awaiting := awaitingActivation(pr, mrds)

	sa := deployment.ServiceAccount(pr, rc, h.namespace, saPullSecrets)

	// Determine the provider's image.
	image, err := name.ParseReference(pr.GetPackageRevisionStatus().ResolvedPackage, name.StrictValidation)
	if err != nil {
		return errors.Wrap(err, errParseProviderImage)
	}

	d := deployment.ProviderDeployment(pr, rc, h.namespace, sa.Name, image.Name(), pullSecrets, awaiting)
	// Create/Apply the SA only if the deployment references it.
	// This is to avoid creating a SA that is not used by the deployment when
	// the SA is managed externally by the user and configured by setting
	// `deploymentTemplate.spec.template.spec.serviceAccountName` in the
	// DeploymentRuntimeConfig.
	if sa.Name == d.Spec.Template.Spec.ServiceAccountName {
		if err := applySA(ctx, h.client, pr, sa); err != nil {
			return errors.Wrap(err, errApplyProviderSA)
		}
	}

	if err := applyRuntimeObject(ctx, h.client.Client, d); err != nil {
		return errors.Wrap(err, errApplyProviderDeployment)
	}

	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentAvailable {
			if c.Status != corev1.ConditionTrue {
				return errors.Errorf(errFmtUnavailableProviderDeployment, c.Message)
			}

			if awaiting {
				h.conditions.For(pr).MarkConditions(v1.RuntimeHealthy(), v1.RuntimeAwaitingActivation().WithMessage(msgAwaitingActivation))
			} else {
				h.conditions.For(pr).MarkConditions(v1.RuntimeHealthy(), v1.RuntimeActive())
			}

			return nil
		}
	}

	return errors.New(errNoAvailableConditionProviderDeployment)
}

// Deactivate performs operations meant to happen before deactivating a revision.
func (h *ProviderHooks) Deactivate(ctx context.Context, pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
	// We're only interested in the name and namespace of the deployment in
	// order to delete it, so we don't bother resolving the image, the pull
	// secrets or the replica count here.
	sa := deployment.ServiceAccount(pr, rc, h.namespace, nil)
	if err := deleteRuntimeObjectControlledBy(ctx, h.client.Client, pr, deployment.ProviderDeployment(pr, rc, h.namespace, sa.Name, "", nil, false)); err != nil {
		return errors.Wrap(err, errDeleteProviderDeployment)
	}

	// TODO(phisco): only added to cleanup the service we were previously
	// 	deploying for each provider revision, remove in a future release.
	// 	Only the name and namespace matter in order to delete it.
	svc := deployment.ProviderService(pr, rc, h.namespace)
	svc.SetName(pr.GetName())

	if err := h.client.Delete(ctx, svc); resource.IgnoreNotFound(err) != nil {
		return errors.Wrap(err, errDeleteProviderService)
	}

	// NOTE(turkenh): We don't delete the service account here because it might
	// be used by other package revisions, e.g. user might have specified a
	// service account name in the runtime config. This should not be a problem
	// because we add the owner reference to the service account when we create
	// them, and they will be garbage collected when the package revision is
	// deleted if they are not used by any other package revisions.

	// NOTE(phisco): Service and TLS secrets are created per package. Therefore,
	// we're not deleting them here.

	// NOTE(jbw976): We leave our owner references on those shared objects alone, controlling flag
	// included. The revision taking over demotes us as part of claiming them, which keeps the
	// handover to a single writer.
	return nil
}

// ownedMRDs returns the ManagedResourceDefinitions controlled by pr. It returns
// nil without listing if pr does not have the safe-start capability.
func (h *ProviderHooks) ownedMRDs(ctx context.Context, pr v1.PackageRevisionWithRuntime) ([]extv1alpha1.ManagedResourceDefinition, error) {
	if !pkgmetav1.CapabilitiesContainFuzzyMatch(pr.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeStart) {
		return nil, nil
	}

	mrds := &extv1alpha1.ManagedResourceDefinitionList{}
	if err := h.client.List(ctx, mrds); err != nil {
		return nil, errors.Wrap(err, errListMRDs)
	}

	var owned []extv1alpha1.ManagedResourceDefinition

	for i := range mrds.Items {
		if metav1.IsControlledBy(&mrds.Items[i], pr) {
			owned = append(owned, mrds.Items[i])
		}
	}

	return owned, nil
}

// awaitingActivation returns true if the revision has the safe-start
// capability, has never been activated, and owns at least one
// ManagedResourceDefinition, none of which is active. Its runtime is scaled to
// zero until the first one is activated.
func awaitingActivation(pr v1.PackageRevisionWithRuntime, mrds []extv1alpha1.ManagedResourceDefinition) bool {
	if !pkgmetav1.CapabilitiesContainFuzzyMatch(pr.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeStart) {
		return false
	}

	// One-way latch: once the runtime has been activated, never scale it
	// back to zero even if MRDs later appear inactive (deactivation is not
	// yet supported, but guard against manual edits or future changes).
	if pr.GetCondition(v1.TypeRuntimeActive).Reason == v1.ReasonActiveRuntime {
		return false
	}

	if len(mrds) == 0 {
		return false
	}

	for _, mrd := range mrds {
		if mrd.Spec.State.IsActive() {
			return false
		}
	}

	return true
}
