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
	"testing"

	"github.com/google/go-cmp/cmp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/revision"
)

const (
	namespace = "crossplane-system"

	providerImage        = "xpkg.crossplane.io/crossplane/provider-foo:v1.2.3"
	providerName         = "crossplane-provider-foo"
	providerRevisionName = "provider-foo-1234"
	providerRevisionUID  = "12345678-1234-1234-1234-123456789012"

	functionImage        = "xpkg.crossplane.io/crossplane/function-foo:v1.2.3"
	functionName         = "function-foo"
	functionRevisionName = "function-foo-1234"
	functionRevisionUID  = "98765432-1234-1234-1234-210987654321"

	tlsServerSecretName = "tls-server-secret"
	tlsClientSecretName = "tls-client-secret"
)

var (
	providerRevision = &v1.ProviderRevision{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "pkg.crossplane.io/v1",
			Kind:       "ProviderRevision",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: providerRevisionName,
			Labels: map[string]string{
				v1.LabelParentPackage: providerName,
			},
			UID: types.UID(providerRevisionUID),
		},
		Spec: v1.ProviderRevisionSpec{
			PackageRevisionSpec: v1.PackageRevisionSpec{
				Package: providerImage,
			},
		},
		Status: v1.ProviderRevisionStatus{
			PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
				TLSServerSecretName: new(tlsServerSecretName),
				TLSClientSecretName: new(tlsClientSecretName),
			},
		},
	}

	functionRevision = &v1.FunctionRevision{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "pkg.crossplane.io/v1beta1",
			Kind:       "FunctionRevision",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: functionRevisionName,
			Labels: map[string]string{
				v1.LabelParentPackage: functionName,
			},
			UID: types.UID(functionRevisionUID),
		},
		Spec: v1.FunctionRevisionSpec{
			PackageRevisionSpec: v1.PackageRevisionSpec{
				Package: functionImage,
			},
		},
		Status: v1.FunctionRevisionStatus{
			PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
				TLSServerSecretName: new(tlsServerSecretName),
			},
		},
	}
)

func TestProviderDeployment(t *testing.T) {
	type args struct {
		revision           v1.PackageRevisionWithRuntime
		runtimeConfig      *v1beta1.DeploymentRuntimeConfig
		serviceAccountName string
		awaitingActivation bool
	}

	type want struct {
		want *appsv1.Deployment
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ProviderDeploymentNoScrapeAnnotation": {
			reason: "It should be possible to disable default scrape annotations",
			args: args{
				revision: providerRevision,
				runtimeConfig: &v1beta1.DeploymentRuntimeConfig{
					Spec: v1beta1.DeploymentRuntimeConfigSpec{
						DeploymentTemplate: &v1beta1.DeploymentTemplate{
							Spec: &appsv1.DeploymentSpec{
								Template: corev1.PodTemplateSpec{
									ObjectMeta: metav1.ObjectMeta{
										Annotations: map[string]string{
											"prometheus.io/scrape": "false",
										},
									},
									Spec: corev1.PodSpec{},
								},
							},
						},
					},
				},
				serviceAccountName: providerRevisionName,
			},
			want: want{
				want: deploymentProvider(providerName, providerRevisionName, providerImage, WithSelectors(map[string]string{
					v1.LabelProvider: providerName,
					v1.LabelRevision: providerRevisionName,
				}), func(deployment *appsv1.Deployment) {
					deployment.Spec.Template.Annotations = map[string]string{
						"prometheus.io/scrape": "false",
					}
				}),
			},
		},
		"ProviderDeploymentScaleToZero": {
			reason: "Awaiting activation should scale the deployment to zero replicas",
			args: args{
				revision:           providerRevision,
				awaitingActivation: true,
				serviceAccountName: providerRevisionName,
			},
			want: want{
				want: deploymentProvider(providerName, providerRevisionName, providerImage, WithSelectors(map[string]string{
					v1.LabelProvider: providerName,
					v1.LabelRevision: providerRevisionName,
				}), func(deployment *appsv1.Deployment) {
					deployment.Spec.Replicas = ptr.To[int32](0)
				}),
			},
		},
		"ProviderDeploymentScaleToZeroWithRuntimeConfigReplicas": {
			reason: "Awaiting activation should scale to zero even when the runtime config sets an explicit replica count",
			args: args{
				revision:           providerRevision,
				awaitingActivation: true,
				runtimeConfig: &v1beta1.DeploymentRuntimeConfig{
					Spec: v1beta1.DeploymentRuntimeConfigSpec{
						DeploymentTemplate: &v1beta1.DeploymentTemplate{
							Spec: &appsv1.DeploymentSpec{
								Replicas: ptr.To[int32](3),
							},
						},
					},
				},
				serviceAccountName: providerRevisionName,
			},
			want: want{
				want: deploymentProvider(providerName, providerRevisionName, providerImage, WithSelectors(map[string]string{
					v1.LabelProvider: providerName,
					v1.LabelRevision: providerRevisionName,
				}), func(deployment *appsv1.Deployment) {
					deployment.Spec.Replicas = ptr.To[int32](0)
				}),
			},
		},
		"ProviderDeploymentWithAdvancedRuntimeConfig": {
			reason: "Baseline provided by the runtime config should be applied to the deployment for advanced use cases",
			args: args{
				revision: providerRevision,
				runtimeConfig: &v1beta1.DeploymentRuntimeConfig{
					Spec: v1beta1.DeploymentRuntimeConfigSpec{
						DeploymentTemplate: &v1beta1.DeploymentTemplate{
							Metadata: &v1beta1.ObjectMeta{
								Name: new("my-provider-foo"),
								Labels: map[string]string{
									"x": "y",
								},
								Annotations: map[string]string{
									"foo": "bar",
								},
							},
							Spec: &appsv1.DeploymentSpec{
								Replicas: ptr.To[int32](3),
								Template: corev1.PodTemplateSpec{
									ObjectMeta: metav1.ObjectMeta{
										Labels: map[string]string{
											"k": "v",
										},
									},
									Spec: corev1.PodSpec{
										Volumes: []corev1.Volume{
											{Name: "vol-a"},
											{Name: "vol-b"},
										},
										Containers: []corev1.Container{
											{
												Name:  "sidecar",
												Image: "sidecar/sidecar:v1.0.0",
											},
											{
												Name:  ContainerName,
												Image: "crossplane/provider-foo:v1.2.4",
												VolumeMounts: []corev1.VolumeMount{
													{Name: "vm-a"},
													{Name: "vm-b"},
												},
												Resources: corev1.ResourceRequirements{
													Requests: corev1.ResourceList{
														"cpu":    resource.MustParse("1"),
														"memory": resource.MustParse("1Gi"),
													},
													Limits: corev1.ResourceList{
														"cpu":    resource.MustParse("2"),
														"memory": resource.MustParse("2Gi"),
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
				serviceAccountName: providerRevisionName,
			},
			want: want{
				want: deploymentProvider(providerName, providerRevisionName, providerImage, WithSelectors(map[string]string{
					v1.LabelProvider: providerName,
					v1.LabelRevision: providerRevisionName,
				}), func(deployment *appsv1.Deployment) {
					deployment.Name = "my-provider-foo"
					deployment.Labels = map[string]string{
						"x": "y",
					}
					deployment.Annotations = map[string]string{
						"foo": "bar",
					}
					deployment.Spec.Replicas = ptr.To[int32](3)
					deployment.Spec.Template.Labels["k"] = "v"
					deployment.Spec.Template.Spec.Containers[0].Image = "crossplane/provider-foo:v1.2.4"
					deployment.Spec.Template.Spec.Volumes = append([]corev1.Volume{{Name: "vol-a"}, {Name: "vol-b"}}, deployment.Spec.Template.Spec.Volumes...)
					deployment.Spec.Template.Spec.Containers[0].VolumeMounts = append([]corev1.VolumeMount{{Name: "vm-a"}, {Name: "vm-b"}}, deployment.Spec.Template.Spec.Containers[0].VolumeMounts...)
					deployment.Spec.Template.Spec.Containers[0].Resources = corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							"cpu":    resource.MustParse("1"),
							"memory": resource.MustParse("1Gi"),
						},
						Limits: corev1.ResourceList{
							"cpu":    resource.MustParse("2"),
							"memory": resource.MustParse("2Gi"),
						},
					}
					deployment.Spec.Template.Spec.Containers = append(deployment.Spec.Template.Spec.Containers, corev1.Container{
						Name:  "sidecar",
						Image: "sidecar/sidecar:v1.0.0",
					})
				}),
			},
		},
		"ProviderDeploymentWithRuntimeConfig": {
			reason: "Baseline provided by the runtime config should be applied to the deployment",
			args: args{
				revision: providerRevision,
				runtimeConfig: &v1beta1.DeploymentRuntimeConfig{
					Spec: v1beta1.DeploymentRuntimeConfigSpec{
						DeploymentTemplate: &v1beta1.DeploymentTemplate{
							Spec: &appsv1.DeploymentSpec{
								Replicas: ptr.To[int32](3),
								Template: corev1.PodTemplateSpec{
									ObjectMeta: metav1.ObjectMeta{
										Labels: map[string]string{
											"k": "v",
										},
									},
									Spec: corev1.PodSpec{
										Volumes: []corev1.Volume{
											{Name: "vol-a"},
											{Name: "vol-b"},
										},
										Containers: []corev1.Container{
											{
												Name:  ContainerName,
												Image: "crossplane/provider-foo:v1.2.4",
												VolumeMounts: []corev1.VolumeMount{
													{Name: "vm-a"},
													{Name: "vm-b"},
												},
												Ports: []corev1.ContainerPort{
													{ContainerPort: 7070, Name: MetricsPortName},
												},
											},
										},
									},
								},
							},
						},
					},
				},
				serviceAccountName: providerRevisionName,
			},
			want: want{
				want: deploymentProvider(providerName, providerRevisionName, providerImage, WithSelectors(map[string]string{
					v1.LabelProvider: providerName,
					v1.LabelRevision: providerRevisionName,
				}), func(deployment *appsv1.Deployment) {
					deployment.Spec.Replicas = ptr.To[int32](3)
					deployment.Spec.Template.Labels["k"] = "v"
					deployment.Spec.Template.Spec.Containers[0].Image = "crossplane/provider-foo:v1.2.4"
					deployment.Spec.Template.Spec.Volumes = append([]corev1.Volume{{Name: "vol-a"}, {Name: "vol-b"}}, deployment.Spec.Template.Spec.Volumes...)
					deployment.Spec.Template.Spec.Containers[0].VolumeMounts = append([]corev1.VolumeMount{{Name: "vm-a"}, {Name: "vm-b"}}, deployment.Spec.Template.Spec.Containers[0].VolumeMounts...)
					deployment.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort = 7070
					deployment.Spec.Template.Annotations["prometheus.io/port"] = "7070"
				}),
			},
		},
		"ProviderDeploymentWithoutRuntimeConfig": {
			reason: "No overrides should result in a deployment with default values",
			args: args{
				revision:           providerRevision,
				serviceAccountName: providerRevisionName,
			},
			want: want{
				want: deploymentProvider(providerName, providerRevisionName, providerImage, WithSelectors(map[string]string{
					v1.LabelProvider: providerName,
					v1.LabelRevision: providerRevisionName,
				})),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ProviderDeployment(tc.args.revision, tc.args.runtimeConfig, namespace, tc.args.serviceAccountName, providerImage, nil, tc.args.awaitingActivation)
			if diff := cmp.Diff(tc.want.want, got); diff != "" {
				t.Errorf("\n%s\nProviderDeployment(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestFunctionDeployment(t *testing.T) {
	type args struct {
		revision           v1.PackageRevisionWithRuntime
		runtimeConfig      *v1beta1.DeploymentRuntimeConfig
		serviceAccountName string
	}

	type want struct {
		want *appsv1.Deployment
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"FunctionDeploymentWithoutRuntimeConfig": {
			reason: "No overrides should result in a deployment with default values",
			args: args{
				revision:           functionRevision,
				serviceAccountName: functionRevisionName,
			},
			want: want{
				want: deploymentFunction(functionName, functionRevisionName, functionImage),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := FunctionDeployment(tc.args.revision, tc.args.runtimeConfig, namespace, tc.args.serviceAccountName, functionImage, nil)
			if diff := cmp.Diff(tc.want.want, got); diff != "" {
				t.Errorf("\n%s\nFunctionDeployment(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestProviderService(t *testing.T) {
	type args struct {
		revision      v1.PackageRevisionWithRuntime
		runtimeConfig *v1beta1.DeploymentRuntimeConfig
	}

	type want struct {
		want *corev1.Service
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ProviderServiceNoRuntimeConfig": {
			reason: "No runtime config should result in a service with default values",
			args: args{
				revision: providerRevision,
			},
			want: want{
				want: &corev1.Service{
					TypeMeta: metav1.TypeMeta{
						APIVersion: corev1.SchemeGroupVersion.String(),
						Kind:       "Service",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name:      providerName,
						Namespace: namespace,
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "ProviderRevision",
								Name:               providerRevisionName,
								UID:                types.UID(providerRevisionUID),
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							},
						},
					},
					Spec: corev1.ServiceSpec{
						Selector: map[string]string{
							v1.LabelProvider: providerName,
							v1.LabelRevision: providerRevisionName,
						},
						Ports: []corev1.ServicePort{
							{
								Name:       WebhookPortName,
								Port:       int32(revision.ServicePort),
								TargetPort: intstr.FromString(WebhookPortName),
								Protocol:   corev1.ProtocolTCP,
							},
						},
					},
				},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ProviderService(tc.args.revision, tc.args.runtimeConfig, namespace)
			if diff := cmp.Diff(tc.want.want, got); diff != "" {
				t.Errorf("\n%s\nProviderService(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestProviderPackageService(t *testing.T) {
	p := &v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: providerName, UID: "provider-uid"}}

	type args struct {
		provider      *v1.Provider
		runtimeConfig *v1beta1.DeploymentRuntimeConfig
	}

	cases := map[string]struct {
		reason string
		args   args
		want   *corev1.Service
	}{
		"NoRuntimeConfig": {
			reason: "A provider's Service is named after it, controlled by it, and selects no pods.",
			args:   args{provider: p},
			want: &corev1.Service{
				TypeMeta: metav1.TypeMeta{APIVersion: corev1.SchemeGroupVersion.String(), Kind: "Service"},
				ObjectMeta: metav1.ObjectMeta{
					Name:      providerName,
					Namespace: namespace,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion:         "pkg.crossplane.io/v1",
						Kind:               "Provider",
						Name:               providerName,
						UID:                "provider-uid",
						Controller:         new(true),
						BlockOwnerDeletion: new(true),
					}},
				},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{{
						Name:       WebhookPortName,
						Port:       int32(revision.ServicePort),
						TargetPort: intstr.FromString(WebhookPortName),
						Protocol:   corev1.ProtocolTCP,
					}},
				},
			},
		},
		"RuntimeConfigNamesService": {
			reason: "A DeploymentRuntimeConfig's service template names a provider's Service and adds to its metadata.",
			args: args{
				provider: p,
				runtimeConfig: &v1beta1.DeploymentRuntimeConfig{Spec: v1beta1.DeploymentRuntimeConfigSpec{ServiceTemplate: &v1beta1.ServiceTemplate{
					Metadata: &v1beta1.ObjectMeta{Name: new("custom"), Labels: map[string]string{"k": "v"}},
				}}},
			},
			want: &corev1.Service{
				TypeMeta: metav1.TypeMeta{APIVersion: corev1.SchemeGroupVersion.String(), Kind: "Service"},
				ObjectMeta: metav1.ObjectMeta{
					Name:      "custom",
					Namespace: namespace,
					Labels:    map[string]string{"k": "v"},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion:         "pkg.crossplane.io/v1",
						Kind:               "Provider",
						Name:               providerName,
						UID:                "provider-uid",
						Controller:         new(true),
						BlockOwnerDeletion: new(true),
					}},
				},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{{
						Name:       WebhookPortName,
						Port:       int32(revision.ServicePort),
						TargetPort: intstr.FromString(WebhookPortName),
						Protocol:   corev1.ProtocolTCP,
					}},
				},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ProviderPackageService(tc.args.provider, tc.args.runtimeConfig, namespace)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nProviderPackageService(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func deploymentProvider(provider string, rev string, image string, overrides ...Override) *appsv1.Deployment {
	d := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{
			APIVersion: appsv1.SchemeGroupVersion.String(),
			Kind:       "Deployment",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      rev,
			Namespace: namespace,
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion:         "pkg.crossplane.io/v1",
					Kind:               "ProviderRevision",
					Name:               rev,
					UID:                types.UID(providerRevisionUID),
					Controller:         new(true),
					BlockOwnerDeletion: new(true),
				},
			},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					v1.LabelRevision: rev,
					v1.LabelProvider: provider,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"prometheus.io/scrape": "true",
						"prometheus.io/port":   "8080",
						"prometheus.io/path":   "/metrics",
					},
					Labels: map[string]string{
						v1.LabelRevision: rev,
						v1.LabelProvider: provider,
					},
				},
				Spec: corev1.PodSpec{
					ServiceAccountName: rev,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &RunAsNonRoot,
						RunAsUser:    &RunAsUser,
						RunAsGroup:   &RunAsGroup,
					},
					Containers: []corev1.Container{
						{
							Name:            ContainerName,
							Image:           image,
							ImagePullPolicy: corev1.PullIfNotPresent,
							Ports: []corev1.ContainerPort{
								{
									Name:          MetricsPortName,
									ContainerPort: MetricsPortNumber,
								},
								{
									Name:          WebhookPortName,
									ContainerPort: revision.ServicePort,
								},
							},
							Env: []corev1.EnvVar{
								{
									Name:  "TLS_CLIENT_CERTS_DIR",
									Value: "/tls/client",
								},
								{
									Name:  "TLS_SERVER_CERTS_DIR",
									Value: "/tls/server",
								},
								{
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
									Value: providerRevisionUID,
								},
								{
									Name:  "WEBHOOK_TLS_CERT_DIR",
									Value: "$(TLS_SERVER_CERTS_DIR)",
								},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "tls-client-certs",
									ReadOnly:  true,
									MountPath: "/tls/client",
								},
								{
									Name:      "tls-server-certs",
									ReadOnly:  true,
									MountPath: "/tls/server",
								},
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsUser:                &RunAsUser,
								RunAsGroup:               &RunAsGroup,
								AllowPrivilegeEscalation: &AllowPrivilegeEscalation,
								Privileged:               &Privileged,
								RunAsNonRoot:             &RunAsNonRoot,
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "tls-client-certs",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName: tlsClientSecretName,
									Items: []corev1.KeyToPath{
										{
											Key:  "tls.crt",
											Path: "tls.crt",
										},
										{
											Key:  "tls.key",
											Path: "tls.key",
										},
										{
											Key:  "ca.crt",
											Path: "ca.crt",
										},
									},
								},
							},
						},
						{
							Name: "tls-server-certs",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName: tlsServerSecretName,
									Items: []corev1.KeyToPath{
										{
											Key:  "tls.crt",
											Path: "tls.crt",
										},
										{
											Key:  "tls.key",
											Path: "tls.key",
										},
										{
											Key:  "ca.crt",
											Path: "ca.crt",
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	for _, o := range overrides {
		o(d)
	}

	return d
}

func deploymentFunction(function string, rev string, image string, overrides ...Override) *appsv1.Deployment {
	d := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{
			APIVersion: appsv1.SchemeGroupVersion.String(),
			Kind:       "Deployment",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      rev,
			Namespace: namespace,
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion:         "pkg.crossplane.io/v1beta1",
					Kind:               "FunctionRevision",
					Name:               rev,
					UID:                types.UID(functionRevisionUID),
					Controller:         new(true),
					BlockOwnerDeletion: new(true),
				},
			},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					v1.LabelRevision: rev,
					v1.LabelFunction: function,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						v1.LabelRevision: rev,
						v1.LabelFunction: function,
					},
				},
				Spec: corev1.PodSpec{
					ServiceAccountName: rev,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &RunAsNonRoot,
						RunAsUser:    &RunAsUser,
						RunAsGroup:   &RunAsGroup,
					},
					Containers: []corev1.Container{
						{
							Name:            ContainerName,
							Image:           image,
							ImagePullPolicy: corev1.PullIfNotPresent,
							Ports: []corev1.ContainerPort{
								{
									Name:          MetricsPortName,
									ContainerPort: MetricsPortNumber,
								},
								{
									Name:          GRPCPortName,
									ContainerPort: revision.ServicePort,
								},
							},
							Env: []corev1.EnvVar{
								{
									Name:  "TLS_SERVER_CERTS_DIR",
									Value: "/tls/server",
								},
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
									Value: functionRevisionUID,
								},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "tls-server-certs",
									ReadOnly:  true,
									MountPath: "/tls/server",
								},
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsUser:                &RunAsUser,
								RunAsGroup:               &RunAsGroup,
								AllowPrivilegeEscalation: &AllowPrivilegeEscalation,
								Privileged:               &Privileged,
								RunAsNonRoot:             &RunAsNonRoot,
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "tls-server-certs",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName: tlsServerSecretName,
									Items: []corev1.KeyToPath{
										{
											Key:  "tls.crt",
											Path: "tls.crt",
										},
										{
											Key:  "tls.key",
											Path: "tls.key",
										},
										{
											Key:  "ca.crt",
											Path: "ca.crt",
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	for _, o := range overrides {
		o(d)
	}

	return d
}

func TestFunctionService(t *testing.T) {
	type args struct {
		revision      v1.PackageRevisionWithRuntime
		runtimeConfig *v1beta1.DeploymentRuntimeConfig
	}

	type want struct {
		want *corev1.Service
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"FunctionServiceNoRuntimeConfig": {
			reason: "A function service should be headless and serve gRPC.",
			args: args{
				revision: functionRevision,
			},
			want: want{
				want: &corev1.Service{
					TypeMeta: metav1.TypeMeta{
						APIVersion: corev1.SchemeGroupVersion.String(),
						Kind:       "Service",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name:      functionRevisionName,
						Namespace: namespace,
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion:         "pkg.crossplane.io/v1beta1",
								Kind:               "FunctionRevision",
								Name:               functionRevisionName,
								UID:                types.UID(functionRevisionUID),
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							},
						},
					},
					Spec: corev1.ServiceSpec{
						ClusterIP: corev1.ClusterIPNone,
						Selector: map[string]string{
							v1.LabelFunction: functionName,
							v1.LabelRevision: functionRevisionName,
						},
						Ports: []corev1.ServicePort{
							{
								Name:        GRPCPortName,
								Protocol:    corev1.ProtocolTCP,
								Port:        GRPCPort,
								TargetPort:  intstr.FromString(GRPCPortName),
								AppProtocol: &AppProtocolTLS,
							},
						},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := FunctionService(tc.args.revision, tc.args.runtimeConfig, namespace)
			if diff := cmp.Diff(tc.want.want, got); diff != "" {
				t.Errorf("\n%s\nFunctionService(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}
