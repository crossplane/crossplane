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
	"fmt"

	"github.com/google/go-containerregistry/pkg/name"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
	"github.com/crossplane/crossplane/v2/internal/initializer"
)

const (
	errDeleteFunctionDeployment               = "cannot delete function package deployment"
	errFmtDeleteFunctionService               = "cannot delete function package service %q"
	errDeleteFunctionSecret                   = "cannot delete function package secret"
	errApplyFunctionDeployment                = "cannot apply function package deployment"
	errApplyFunctionSecret                    = "cannot apply function package secret"
	errApplyFunctionSA                        = "cannot apply function package service account"
	errApplyFunctionService                   = "cannot apply function package service"
	errFmtUnavailableFunctionDeployment       = "function package deployment is unavailable with message: %s"
	errNoAvailableConditionFunctionDeployment = "function package deployment has no condition of type \"Available\" yet"
	errParseFunctionImage                     = "cannot parse function package image"
)

// FunctionHooks performs runtime operations for function packages.
type FunctionHooks struct {
	client resource.ClientApplicator

	// namespace is the namespace in which runtime objects are created.
	namespace string
	// coreServiceAccount is the name of the core Crossplane ServiceAccount. We
	// propagate its image pull secrets to the runtime ServiceAccount.
	coreServiceAccount string

	conditions conditions.Manager
}

// NewFunctionHooks returns a new FunctionHooks.
func NewFunctionHooks(c client.Client, namespace, coreServiceAccount string) *FunctionHooks {
	return &FunctionHooks{
		client: resource.ClientApplicator{
			Client:     c,
			Applicator: resource.NewAPIPatchingApplicator(c),
		},
		namespace:          namespace,
		coreServiceAccount: coreServiceAccount,
		conditions:         conditions.ObservedGenerationPropagationManager{},
	}
}

// Pre performs operations meant to happen before establishing objects.
func (h *FunctionHooks) Pre(ctx context.Context, pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
	if pr.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
		return nil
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
	svc := deployment.FunctionService(pr, rc, h.namespace)
	if err := applySharedRuntimeObject(ctx, h.client.Client, pr, svc); err != nil {
		return errors.Wrap(err, errApplyFunctionService)
	}

	// N.B.: We expect the revision to be applied by the caller
	fRev, ok := pr.(*v1.FunctionRevision)
	if !ok {
		return errors.Errorf("cannot apply function package hooks to %T", pr)
	}

	fRev.Status.Endpoint = fmt.Sprintf(deployment.ServiceEndpointFmt, svc.Name, svc.Namespace, deployment.GRPCPort)

	secServer := deployment.TLSServerSecret(pr, h.namespace)

	if secServer == nil {
		// We should wait for the package manager to set the secret name on the
		// revision before proceeding creating the TLS secret. This mirrors the
		// provider hooks, which wait on the same field.
		return nil
	}

	if err := applySharedRuntimeObject(ctx, h.client.Client, pr, secServer); err != nil {
		return errors.Wrap(err, errApplyFunctionSecret)
	}

	if err := initializer.NewTLSCertificateGenerator(secServer.Namespace, initializer.RootCACertSecretName,
		initializer.TLSCertificateGeneratorWithServerSecretName(secServer.GetName(), initializer.DNSNamesForService(svc.Name, svc.Namespace)),
		initializer.TLSCertificateGeneratorWithOwner([]metav1.OwnerReference{meta.AsController(meta.TypedReferenceTo(pr, pr.GetObjectKind().GroupVersionKind()))})).Run(ctx, h.client.Client); err != nil {
		return errors.Wrapf(err, "cannot generate TLS certificates for %q", pr.GetLabels()[v1.LabelParentPackage])
	}

	return nil
}

// Post performs operations meant to happen after establishing objects.
func (h *FunctionHooks) Post(ctx context.Context, pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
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

	sa := deployment.ServiceAccount(pr, rc, h.namespace, saPullSecrets)

	// Determine the function's image.
	image, err := name.ParseReference(pr.GetPackageRevisionStatus().ResolvedPackage, name.StrictValidation)
	if err != nil {
		return errors.Wrap(err, errParseFunctionImage)
	}

	d := deployment.FunctionDeployment(pr, rc, h.namespace, sa.Name, image.Name(), pullSecrets)
	// Create/Apply the SA only if the deployment references it.
	// This is to avoid creating a SA that is NOT used by the deployment when
	// the SA is managed externally by the user and configured by setting
	// `deploymentTemplate.spec.template.spec.serviceAccountName` in the
	// DeploymentRuntimeConfig.
	if sa.Name == d.Spec.Template.Spec.ServiceAccountName {
		if err := applySA(ctx, h.client, pr, sa); err != nil {
			return errors.Wrap(err, errApplyFunctionSA)
		}
	}

	if err := applyRuntimeObject(ctx, h.client.Client, d); err != nil {
		return errors.Wrap(err, errApplyFunctionDeployment)
	}

	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentAvailable {
			if c.Status != corev1.ConditionTrue {
				return errors.Errorf(errFmtUnavailableFunctionDeployment, c.Message)
			}

			h.conditions.For(pr).MarkConditions(v1.RuntimeHealthy(), v1.RuntimeActive())

			return nil
		}
	}

	return errors.New(errNoAvailableConditionFunctionDeployment)
}

// Deactivate performs operations meant to happen before deactivating a revision.
func (h *FunctionHooks) Deactivate(ctx context.Context, pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
	// We're only interested in the name and namespace of the deployment in
	// order to delete it, so we don't bother resolving the image or the pull
	// secrets here.
	sa := deployment.ServiceAccount(pr, rc, h.namespace, nil)
	if err := deleteRuntimeObjectControlledBy(ctx, h.client.Client, pr, deployment.FunctionDeployment(pr, rc, h.namespace, sa.Name, "", nil)); err != nil {
		return errors.Wrap(err, errDeleteFunctionDeployment)
	}

	svc := deployment.FunctionService(pr, rc, h.namespace)
	if err := deleteRuntimeObjectControlledBy(ctx, h.client.Client, pr, svc); err != nil {
		return errors.Wrapf(err, errFmtDeleteFunctionService, svc.Name)
	}

	// Clean up the per-function service from previous Crossplane versions,
	// which is no longer used. Ignore DeploymentRuntimeConfigs for this
	// purpose, since a user-supplied name could still be in use by the
	// function.
	//
	// TODO(adamwg): Delete this for Crossplane v2.6.
	fnSvc := &corev1.Service{
		TypeMeta: metav1.TypeMeta{
			APIVersion: corev1.SchemeGroupVersion.Identifier(),
			Kind:       "Service",
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: h.namespace,
			Name:      pr.GetLabels()[v1.LabelParentPackage],
		},
	}
	if err := deleteRuntimeObjectControlledBy(ctx, h.client.Client, pr, fnSvc); err != nil {
		return errors.Wrapf(err, errFmtDeleteFunctionService, fnSvc.Name)
	}

	secServer := deployment.TLSServerSecret(pr, h.namespace)
	if secServer != nil {
		if err := deleteRuntimeObjectControlledBy(ctx, h.client.Client, pr, secServer); err != nil {
			return errors.Wrap(err, errDeleteFunctionSecret)
		}
	}

	// NOTE(turkenh): We don't delete the service account here because it might
	// be used by other package revisions, e.g. user might have specified a
	// service account name in the runtime config. This should not be a problem
	// because we add the owner reference to the service account when we create
	// them, and they will be garbage collected when the package revision is
	// deleted if they are not used by any other package revisions.

	// NOTE(jbw976): We leave our owner references on those shared objects alone, controlling flag
	// included. The revision taking over demotes us as part of claiming them, which keeps the
	// handover to a single writer.
	return nil
}
