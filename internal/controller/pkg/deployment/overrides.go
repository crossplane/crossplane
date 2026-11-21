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
	"maps"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crossplane/crossplane/v2/internal/initializer"
)

// ServiceAccountOverride is a modifier option that overrides a ServiceAccount.
type ServiceAccountOverride func(sa *corev1.ServiceAccount)

// ServiceAccountWithAdditionalPullSecrets adds additional image pull secrets to
// a ServiceAccount.
func ServiceAccountWithAdditionalPullSecrets(secrets []corev1.LocalObjectReference) ServiceAccountOverride {
	return func(sa *corev1.ServiceAccount) {
		sa.ImagePullSecrets = append(sa.ImagePullSecrets, secrets...)
	}
}

// ServiceAccountWithOptionalName overrides the name of a ServiceAccount if
// empty.
func ServiceAccountWithOptionalName(name string) ServiceAccountOverride {
	return func(sa *corev1.ServiceAccount) {
		if sa.Name == "" {
			sa.Name = name
		}
	}
}

// ServiceAccountWithNamespace overrides the namespace of a ServiceAccount.
func ServiceAccountWithNamespace(namespace string) ServiceAccountOverride {
	return func(sa *corev1.ServiceAccount) {
		sa.Namespace = namespace
	}
}

// ServiceAccountWithOwnerReferences overrides the owner references of a
// ServiceAccount.
func ServiceAccountWithOwnerReferences(owners []metav1.OwnerReference) ServiceAccountOverride {
	return func(sa *corev1.ServiceAccount) {
		sa.OwnerReferences = owners
	}
}

// Override is a modifier option that overrides a Deployment.
type Override func(deployment *appsv1.Deployment)

// WithOptionalName overrides the name of a Deployment if empty.
func WithOptionalName(name string) Override {
	return func(d *appsv1.Deployment) {
		if d.Name == "" {
			d.Name = name
		}
	}
}

// WithNamespace overrides the namespace of a Deployment.
func WithNamespace(namespace string) Override {
	return func(d *appsv1.Deployment) {
		d.Namespace = namespace
	}
}

// WithOptionalPodScrapeAnnotations adds Prometheus scrape annotations
// to a Deployment pod template if they are not already set.
func WithOptionalPodScrapeAnnotations() Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Template.Annotations == nil {
			d.Spec.Template.Annotations = map[string]string{}
		}

		metricsPort := strconv.Itoa(MetricsPortNumber)

		for _, port := range d.Spec.Template.Spec.Containers[0].Ports {
			if port.Name == MetricsPortName {
				metricsPort = strconv.Itoa(int(port.ContainerPort))
				break
			}
		}

		if _, ok := d.Spec.Template.Annotations["prometheus.io/scrape"]; !ok {
			d.Spec.Template.Annotations["prometheus.io/scrape"] = "true"
			d.Spec.Template.Annotations["prometheus.io/port"] = metricsPort
			d.Spec.Template.Annotations["prometheus.io/path"] = "/metrics"
		}
	}
}

// WithOwnerReferences overrides the owner references of a Deployment.
func WithOwnerReferences(owners []metav1.OwnerReference) Override {
	return func(d *appsv1.Deployment) {
		d.OwnerReferences = owners
	}
}

// WithOptionalReplicas set the replicas if it is unset.
func WithOptionalReplicas(replicas int32) Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Replicas == nil {
			d.Spec.Replicas = &replicas
		}
	}
}

// WithReplicas sets the replicas, overriding any existing value.
func WithReplicas(replicas int32) Override {
	return func(d *appsv1.Deployment) {
		d.Spec.Replicas = &replicas
	}
}

// WithSelectors overrides the selectors of a Deployment. It also
// ensures that the pod template labels always contains the deployment selector.
func WithSelectors(selectors map[string]string) Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Selector == nil {
			d.Spec.Selector = &metav1.LabelSelector{}
		}

		d.Spec.Selector.MatchLabels = selectors
		// Ensure that the pod template labels always contains the deployment
		// selector.
		if d.Spec.Template.Labels == nil {
			d.Spec.Template.Labels = map[string]string{}
		}

		maps.Copy(d.Spec.Template.Labels, selectors)
	}
}

// WithOptionalServiceAccount overrides the service account of a Deployment.
func WithOptionalServiceAccount(sa string) Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Template.Spec.ServiceAccountName == "" {
			d.Spec.Template.Spec.ServiceAccountName = sa
		}
	}
}

// WithImagePullSecrets overrides the image pull secrets of a
// Deployment.
func WithImagePullSecrets(secrets []corev1.LocalObjectReference) Override {
	return func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.ImagePullSecrets = secrets
	}
}

// WithAdditionalPullSecret adds additional image pull secret to
// a Deployment.
func WithAdditionalPullSecret(secret corev1.LocalObjectReference) Override {
	return func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.ImagePullSecrets = append(d.Spec.Template.Spec.ImagePullSecrets, secret)
	}
}

// RuntimeWithOptionalImage set the image for the runtime container if
// it is unset, e.g. not specified in the DeploymentRuntimeConfig. Note that if
// the image was already set, we use it exactly as is (i.e., no default registry).
func RuntimeWithOptionalImage(image string) Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Template.Spec.Containers[0].Image == "" {
			d.Spec.Template.Spec.Containers[0].Image = image
		}
	}
}

// RuntimeWithOptionalImagePullPolicy set the image pull policy if it
// is unset.
func RuntimeWithOptionalImagePullPolicy(policy corev1.PullPolicy) Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Template.Spec.Containers[0].ImagePullPolicy == "" {
			d.Spec.Template.Spec.Containers[0].ImagePullPolicy = policy
		}
	}
}

// RuntimeWithImagePullPolicy overrides the image pull policy of the
// runtime container of a Deployment.
func RuntimeWithImagePullPolicy(policy corev1.PullPolicy) Override {
	return func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Containers[0].ImagePullPolicy = policy
	}
}

// RuntimeWithTLSServerSecret mounts a TLS Server secret as a volume
// and sets the path of the mounted volume as an environment variable of the
// runtime container of a Deployment.
func RuntimeWithTLSServerSecret(secret string) Override {
	return func(d *appsv1.Deployment) {
		mountTLSSecret(secret, TLSServerCertsVolumeName, TLSServerCertsDir, TLSServerCertDirEnvVar, d)
	}
}

// RuntimeWithTLSClientSecret mounts a TLS Client secret as a volume
// and sets the path of the mounted volume as an environment variable of the
// runtime container of a Deployment.
func RuntimeWithTLSClientSecret(secret string) Override {
	return func(d *appsv1.Deployment) {
		mountTLSSecret(secret, TLSClientCertsVolumeName, TLSClientCertsDir, TLSClientCertDirEnvVar, d)
	}
}

// RuntimeWithAdditionalEnvironments adds additional environment
// variables to the runtime container of a Deployment.
func RuntimeWithAdditionalEnvironments(env []corev1.EnvVar) Override {
	return func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Containers[0].Env = append(d.Spec.Template.Spec.Containers[0].Env, env...)
	}
}

// RuntimeWithAdditionalPorts adds additional ports to the runtime
// container of a Deployment. A port will be added only if a port of the same name doesn't already exist.
func RuntimeWithAdditionalPorts(ports []corev1.ContainerPort) Override {
	return func(d *appsv1.Deployment) {
		names := make(map[string]bool)
		for _, p := range d.Spec.Template.Spec.Containers[0].Ports {
			names[p.Name] = true
		}

		for _, p := range ports {
			if _, ok := names[p.Name]; ok {
				continue
			}

			d.Spec.Template.Spec.Containers[0].Ports = append(d.Spec.Template.Spec.Containers[0].Ports, p)
		}
	}
}

// WithOptionalPodSecurityContext sets the pod security context if it
// is unset.
func WithOptionalPodSecurityContext(podSecurityContext *corev1.PodSecurityContext) Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Template.Spec.SecurityContext == nil {
			d.Spec.Template.Spec.SecurityContext = podSecurityContext
		}
	}
}

// RuntimeWithOptionalSecurityContext sets the security context of the
// runtime container if it is unset.
func RuntimeWithOptionalSecurityContext(securityContext *corev1.SecurityContext) Override {
	return func(d *appsv1.Deployment) {
		if d.Spec.Template.Spec.Containers[0].SecurityContext == nil {
			d.Spec.Template.Spec.Containers[0].SecurityContext = securityContext
		}
	}
}

// WithRuntimeContainer ensures that the runtime container exists and
// is the first container.
func WithRuntimeContainer() Override {
	return func(d *appsv1.Deployment) {
		for i := range d.Spec.Template.Spec.Containers {
			if d.Spec.Template.Spec.Containers[i].Name == ContainerName {
				if i == 0 {
					// Already the first container, done.
					return
				}
				// Move the runtime container to the first position
				rc := d.Spec.Template.Spec.Containers[i]
				d.Spec.Template.Spec.Containers = append([]corev1.Container{rc}, append(d.Spec.Template.Spec.Containers[:i], d.Spec.Template.Spec.Containers[i+1:]...)...)

				return
			}
		}

		// The runtime container does not exist, add it to the first position
		d.Spec.Template.Spec.Containers = append([]corev1.Container{
			{
				Name: ContainerName,
			},
		}, d.Spec.Template.Spec.Containers...)
	}
}

// ServiceOverride is a modifier option that overrides a Service.
type ServiceOverride func(service *corev1.Service)

// ServiceWithName overrides the name of a Service.
func ServiceWithName(name string) ServiceOverride {
	return func(s *corev1.Service) {
		s.Name = name
	}
}

// ServiceWithOptionalName overrides the name of a Service if empty.
func ServiceWithOptionalName(name string) ServiceOverride {
	return func(s *corev1.Service) {
		if s.Name == "" {
			s.Name = name
		}
	}
}

// ServiceWithNamespace overrides the namespace of a Service.
func ServiceWithNamespace(namespace string) ServiceOverride {
	return func(s *corev1.Service) {
		s.Namespace = namespace
	}
}

// ServiceWithOwnerReferences overrides the owner references of a Service.
func ServiceWithOwnerReferences(owners []metav1.OwnerReference) ServiceOverride {
	return func(s *corev1.Service) {
		s.OwnerReferences = owners
	}
}

// ServiceWithSelectors overrides the selectors of a Service.
func ServiceWithSelectors(selectors map[string]string) ServiceOverride {
	return func(s *corev1.Service) {
		s.Spec.Selector = selectors
	}
}

// ServiceWithAdditionalPorts adds additional ports to a Service if no port with the same name was found.
func ServiceWithAdditionalPorts(ports []corev1.ServicePort) ServiceOverride {
	return func(s *corev1.Service) {
		names := make(map[string]bool)
		for _, p := range s.Spec.Ports {
			names[p.Name] = true
		}

		for _, p := range ports {
			if _, ok := names[p.Name]; ok {
				continue
			}

			s.Spec.Ports = append(s.Spec.Ports, p)
		}
	}
}

// ServiceWithClusterIP overrides the cluster IP of a Service.
func ServiceWithClusterIP(clusterIP string) ServiceOverride {
	return func(s *corev1.Service) {
		s.Spec.ClusterIP = clusterIP
	}
}

func mountTLSSecret(secret, volName, mountPath, envName string, d *appsv1.Deployment) {
	v := corev1.Volume{
		Name: volName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: secret,
				Items: []corev1.KeyToPath{
					// These are known and validated keys in TLS secrets.
					{Key: corev1.TLSCertKey, Path: corev1.TLSCertKey},
					{Key: corev1.TLSPrivateKeyKey, Path: corev1.TLSPrivateKeyKey},
					{Key: initializer.SecretKeyCACert, Path: initializer.SecretKeyCACert},
				},
			},
		},
	}
	d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, v)

	vm := corev1.VolumeMount{
		Name:      volName,
		ReadOnly:  true,
		MountPath: mountPath,
	}
	d.Spec.Template.Spec.Containers[0].VolumeMounts = append(d.Spec.Template.Spec.Containers[0].VolumeMounts, vm)

	envs := []corev1.EnvVar{
		{Name: envName, Value: mountPath},
	}
	d.Spec.Template.Spec.Containers[0].Env = append(d.Spec.Template.Spec.Containers[0].Env, envs...)
}
