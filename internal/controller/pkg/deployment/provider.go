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

package deployment

import (
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/revision"
)

// ProviderDeployment builds the Deployment of a provider revision's runtime in
// the supplied namespace.
func ProviderDeployment(pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig, namespace, serviceAccount, image string, pullSecrets []string, awaitingActivation bool) *appsv1.Deployment {
	d := &appsv1.Deployment{}
	if rc != nil {
		d = deploymentFromRuntimeConfig(rc.Spec.DeploymentTemplate)
	}

	overrides := []Override{
		// This will ensure that the runtime container exists and always the
		// first one.
		WithRuntimeContainer(),

		// Optional defaults, will be used only if the runtime config does not
		// specify them.
		WithOptionalName(pr.GetName()),
		WithOptionalReplicas(1),
		WithOptionalPodSecurityContext(&corev1.PodSecurityContext{
			RunAsNonRoot: &RunAsNonRoot,
			RunAsUser:    &RunAsUser,
			RunAsGroup:   &RunAsGroup,
		}),
		RuntimeWithOptionalImagePullPolicy(corev1.PullIfNotPresent),
		RuntimeWithOptionalSecurityContext(&corev1.SecurityContext{
			RunAsUser:                &RunAsUser,
			RunAsGroup:               &RunAsGroup,
			AllowPrivilegeEscalation: &AllowPrivilegeEscalation,
			Privileged:               &Privileged,
			RunAsNonRoot:             &RunAsNonRoot,
		}),
		WithOptionalServiceAccount(serviceAccount),

		// Overrides that we are opinionated about.
		WithNamespace(namespace),
		WithOwnerReferences([]metav1.OwnerReference{owner(pr)}),
		WithSelectors(providerPodSelectors(pr)),
		WithImagePullSecrets(pr.GetPackageRevisionSpec().PackagePullSecrets),
		RuntimeWithAdditionalPorts([]corev1.ContainerPort{
			{
				Name:          MetricsPortName,
				ContainerPort: MetricsPortNumber,
			},
		}),
	}

	if awaitingActivation {
		// Scale the runtime to zero while awaiting activation, overriding any
		// replica count from the deployment runtime config. A provider only
		// asks for multiple replicas for leader-election standby or webhook
		// redundancy, neither of which matters while none of its managed
		// resources are being reconciled.
		overrides = append(overrides, WithReplicas(0))
	}

	for _, s := range pullSecrets {
		overrides = append(overrides, WithAdditionalPullSecret(corev1.LocalObjectReference{Name: s}))
	}

	if pr.GetPackageRevisionSpec().PackagePullPolicy != nil {
		// If the package pull policy is set, it will override the default
		// or whatever is set in the runtime config.
		overrides = append(overrides, RuntimeWithImagePullPolicy(*pr.GetPackageRevisionSpec().PackagePullPolicy))
	}

	if pr.GetPackageRevisionRuntimeStatus().TLSClientSecretName != nil {
		overrides = append(overrides, RuntimeWithTLSClientSecret(*pr.GetPackageRevisionRuntimeStatus().TLSClientSecretName))
	}

	if pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName != nil {
		overrides = append(overrides, RuntimeWithTLSServerSecret(*pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName))
	}

	// Provider specific overrides. They go last so that they win.
	overrides = append(overrides,
		RuntimeWithAdditionalEnvironments([]corev1.EnvVar{
			{
				// NOTE(turkenh): POD_NAMESPACE is needed to
				// set a default scope/namespace of the
				// default StoreConfig, similar to init
				// container of Core Crossplane.
				Name: "POD_NAMESPACE",
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: "metadata.namespace",
					},
				},
			},
			{
				Name: "PROVIDER_NAME",
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: fmt.Sprintf("metadata.labels['%s']", v1.LabelProvider),
					},
				},
			},
			{
				Name: "REVISION_NAME",
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: fmt.Sprintf("metadata.labels['%s']", v1.LabelRevision),
					},
				},
			},
			{
				Name:  "REVISION_UID",
				Value: string(pr.GetUID()),
			},
		}),

		// Add optional scrape annotations to the  It is possible to
		// disable the scraping by setting the annotation "prometheus.io/scrape"
		// as "false" in the DeploymentRuntimeConfig.
		WithOptionalPodScrapeAnnotations(),

		RuntimeWithOptionalImage(image),
	)

	if pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName != nil {
		overrides = append(overrides, RuntimeWithAdditionalPorts([]corev1.ContainerPort{
			{
				Name:          WebhookPortName,
				ContainerPort: revision.ServicePort,
			},
		}), RuntimeWithAdditionalEnvironments([]corev1.EnvVar{
			// for backward compatibility with existing providers, we set the
			// environment variable WEBHOOK_TLS_CERT_DIR to the same value as
			// TLS_SERVER_CERTS_DIR to ease the transition to the new certificates.
			{
				Name:  WebhookTLSCertDirEnvVar,
				Value: fmt.Sprintf("$(%s)", TLSServerCertDirEnvVar),
			},
		}))
	}

	for _, o := range overrides {
		o(d)
	}

	d.TypeMeta = metav1.TypeMeta{
		APIVersion: appsv1.SchemeGroupVersion.String(),
		Kind:       "Deployment",
	}

	return d
}

// ProviderService builds the Service of a provider revision's runtime in the
// supplied namespace. It is shared by all revisions of a provider.
func ProviderService(pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig, namespace string) *corev1.Service {
	svc := providerService(pr.GetLabels()[v1.LabelParentPackage], owner(pr), rc, namespace)
	ServiceWithSelectors(providerPodSelectors(pr))(svc)
	return svc
}

// ProviderPackageService builds the Service a provider's revisions share, in
// the supplied namespace. The provider controls it. It selects no pods.
func ProviderPackageService(p *v1.Provider, rc *v1beta1.DeploymentRuntimeConfig, namespace string) *corev1.Service {
	return providerService(p.GetName(), meta.AsController(meta.TypedReferenceTo(p, v1.ProviderGroupVersionKind)), rc, namespace)
}

func providerService(name string, ref metav1.OwnerReference, rc *v1beta1.DeploymentRuntimeConfig, namespace string) *corev1.Service {
	svc := &corev1.Service{}
	if rc != nil {
		svc = serviceFromRuntimeConfig(rc.Spec.ServiceTemplate)
	}

	svc.TypeMeta = metav1.TypeMeta{
		APIVersion: corev1.SchemeGroupVersion.String(),
		Kind:       "Service",
	}

	for _, o := range []ServiceOverride{
		// Optional defaults, will be used only if the runtime config does not
		// specify them.
		ServiceWithOptionalName(name),

		// Overrides that we are opinionated about.
		ServiceWithNamespace(namespace),
		ServiceWithOwnerReferences([]metav1.OwnerReference{ref}),

		// Provider specific overrides. They go last so that they win.
		ServiceWithAdditionalPorts([]corev1.ServicePort{
			{
				Name:       WebhookPortName,
				Protocol:   corev1.ProtocolTCP,
				Port:       revision.ServicePort,
				TargetPort: intstr.FromString(WebhookPortName),
			},
		}),
	} {
		o(svc)
	}

	return svc
}

func providerPodSelectors(pr v1.PackageRevisionWithRuntime) map[string]string {
	return map[string]string{
		v1.LabelRevision: pr.GetName(),
		v1.LabelProvider: pr.GetLabels()[v1.LabelParentPackage],
	}
}
