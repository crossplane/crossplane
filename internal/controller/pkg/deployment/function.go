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

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

// FunctionDeployment builds the Deployment of a function revision's runtime in
// the supplied namespace.
func FunctionDeployment(pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig, namespace, serviceAccount, image string, pullSecrets []string) *appsv1.Deployment {
	d := &appsv1.Deployment{}
	if rc != nil {
		d = deploymentFromRuntimeConfig(rc.Spec.DeploymentTemplate)
	}

	overrides := []DeploymentOverride{
		// This will ensure that the runtime container exists and always the
		// first one.
		DeploymentWithRuntimeContainer(),

		// Optional defaults, will be used only if the runtime config does not
		// specify them.
		DeploymentWithOptionalName(pr.GetName()),
		DeploymentWithOptionalReplicas(1),
		DeploymentWithOptionalPodSecurityContext(&corev1.PodSecurityContext{
			RunAsNonRoot: &RunAsNonRoot,
			RunAsUser:    &RunAsUser,
			RunAsGroup:   &RunAsGroup,
		}),
		DeploymentRuntimeWithOptionalImagePullPolicy(corev1.PullIfNotPresent),
		DeploymentRuntimeWithOptionalSecurityContext(&corev1.SecurityContext{
			RunAsUser:                &RunAsUser,
			RunAsGroup:               &RunAsGroup,
			AllowPrivilegeEscalation: &AllowPrivilegeEscalation,
			Privileged:               &Privileged,
			RunAsNonRoot:             &RunAsNonRoot,
		}),
		DeploymentWithOptionalServiceAccount(serviceAccount),

		// Overrides that we are opinionated about.
		DeploymentWithNamespace(namespace),
		DeploymentWithOwnerReferences([]metav1.OwnerReference{owner(pr)}),
		DeploymentWithSelectors(functionPodSelectors(pr)),
		DeploymentWithImagePullSecrets(pr.GetPackageRevisionSpec().PackagePullSecrets),
		DeploymentRuntimeWithAdditionalPorts([]corev1.ContainerPort{
			{
				Name:          MetricsPortName,
				ContainerPort: MetricsPortNumber,
			},
		}),
	}

	for _, s := range pullSecrets {
		overrides = append(overrides, DeploymentWithAdditionalPullSecret(corev1.LocalObjectReference{Name: s}))
	}

	if pr.GetPackageRevisionSpec().PackagePullPolicy != nil {
		// If the package pull policy is set, it will override the default
		// or whatever is set in the runtime config.
		overrides = append(overrides, DeploymentRuntimeWithImagePullPolicy(*pr.GetPackageRevisionSpec().PackagePullPolicy))
	}

	// NOTE(negz): We never build a TLS client secret for a function, but the
	// package manager still names one on the revision, and functions have
	// always mounted it.
	if pr.GetPackageRevisionRuntimeStatus().TLSClientSecretName != nil {
		overrides = append(overrides, DeploymentRuntimeWithTLSClientSecret(*pr.GetPackageRevisionRuntimeStatus().TLSClientSecretName))
	}

	if pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName != nil {
		overrides = append(overrides, DeploymentRuntimeWithTLSServerSecret(*pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName))
	}

	// Function specific overrides. They go last so that they win.
	overrides = append(overrides,
		DeploymentRuntimeWithAdditionalPorts([]corev1.ContainerPort{
			{
				Name:          GRPCPortName,
				ContainerPort: GRPCPort,
			},
		}),
		DeploymentRuntimeWithAdditionalEnvironments([]corev1.EnvVar{
			{
				Name: "FUNCTION_NAME",
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: fmt.Sprintf("metadata.labels['%s']", v1.LabelFunction),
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
		DeploymentRuntimeWithOptionalImage(image),
	)

	for _, o := range overrides {
		o(d)
	}

	d.TypeMeta = metav1.TypeMeta{
		APIVersion: appsv1.SchemeGroupVersion.String(),
		Kind:       "Deployment",
	}

	return d
}

// FunctionService builds the Service of a function revision's runtime in the
// supplied namespace. It is shared by all revisions of a function.
func FunctionService(pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig, namespace string) *corev1.Service {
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
		ServiceWithOptionalName(pr.GetName()),

		// Overrides that we are opinionated about.
		ServiceWithNamespace(namespace),
		ServiceWithOwnerReferences([]metav1.OwnerReference{owner(pr)}),
		ServiceWithSelectors(functionPodSelectors(pr)),

		// Function specific overrides. They go last so that they win.

		// We want a headless service so that our gRPC client (i.e. the Crossplane
		// FunctionComposer) can load balance across the endpoints.
		// https://kubernetes.io/docs/concepts/services-networking/service/#headless-services
		ServiceWithClusterIP(corev1.ClusterIPNone),
		ServiceWithAdditionalPorts([]corev1.ServicePort{
			{
				Name:        GRPCPortName,
				Protocol:    corev1.ProtocolTCP,
				Port:        GRPCPort,
				TargetPort:  intstr.FromString(GRPCPortName),
				AppProtocol: &AppProtocolTLS,
			},
		}),
	} {
		o(svc)
	}

	return svc
}

func functionPodSelectors(pr v1.PackageRevisionWithRuntime) map[string]string {
	return map[string]string{
		v1.LabelRevision: pr.GetName(),
		v1.LabelFunction: pr.GetLabels()[v1.LabelParentPackage],
	}
}
