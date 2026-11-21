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

// Package deployment provides the objects that make up a package's Deployment
// runtime.
package deployment

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

const (
	// ContainerName is the name of the package runtime container.
	ContainerName = "package-runtime"

	// Providers are expected to use port 8080 if they expose Prometheus
	// metrics, which any provider built using controller-runtime will do by
	// default.

	// MetricsPortName is the name of the metrics port.
	MetricsPortName = "metrics"
	// MetricsPortNumber is the port number for metrics.
	MetricsPortNumber = 8080

	// WebhookTLSCertDirEnvVar is the environment variable for webhook TLS certificate directory.
	WebhookTLSCertDirEnvVar = "WEBHOOK_TLS_CERT_DIR"
	// WebhookPortName is the name of the webhook port.
	WebhookPortName = "webhook"

	// See https://github.com/grpc/grpc/blob/v1.58.0/doc/naming.md

	// GRPCPortName is the name of the gRPC port.
	GRPCPortName = "grpc"
	// GRPCPort is the port number for gRPC.
	GRPCPort = 9443
	// ServiceEndpointFmt is the format string for service endpoints.
	ServiceEndpointFmt = "dns:///%s.%s:%d"

	// TLSServerCertDirEnvVar is the environment variable for TLS server certificate directory.
	TLSServerCertDirEnvVar = "TLS_SERVER_CERTS_DIR"
	// TLSServerCertsVolumeName is the name of the TLS server certificates volume.
	TLSServerCertsVolumeName = "tls-server-certs"
	// TLSServerCertsDir is the directory path for TLS server certificates.
	TLSServerCertsDir = "/tls/server"

	// TLSClientCertDirEnvVar is the environment variable for TLS client certificate directory.
	TLSClientCertDirEnvVar = "TLS_CLIENT_CERTS_DIR"
	// TLSClientCertsVolumeName is the name of the TLS client certificates volume.
	TLSClientCertsVolumeName = "tls-client-certs"
	// TLSClientCertsDir is the directory path for TLS client certificates.
	TLSClientCertsDir = "/tls/client"
)

//nolint:gochecknoglobals // We treat these as constants, but take their addresses.
var (
	// RunAsUser is the user ID to run containers as.
	RunAsUser = int64(2000)
	// RunAsGroup is the group ID to run containers as.
	RunAsGroup = int64(2000)
	// AllowPrivilegeEscalation indicates whether privilege escalation is allowed.
	AllowPrivilegeEscalation = false
	// Privileged indicates whether containers run in privileged mode.
	Privileged = false
	// RunAsNonRoot indicates whether containers must run as non-root user.
	RunAsNonRoot = true
	// AppProtocolTLS is the application protocol for TLS.
	AppProtocolTLS = "tls"
)

// ServiceAccount builds the ServiceAccount of a package revision's runtime in
// the supplied namespace. The supplied pull secrets are appended to the
// revision's own.
func ServiceAccount(pr v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig, namespace string, pullSecrets []corev1.LocalObjectReference) *corev1.ServiceAccount {
	sa := &corev1.ServiceAccount{}
	if rc != nil {
		sa = serviceAccountFromRuntimeConfig(rc.Spec.ServiceAccountTemplate)
	}

	sa.TypeMeta = metav1.TypeMeta{
		APIVersion: corev1.SchemeGroupVersion.String(),
		Kind:       "ServiceAccount",
	}

	for _, o := range []ServiceAccountOverride{
		// Optional defaults, will be used only if the runtime config does not
		// specify them.
		ServiceAccountWithOptionalName(pr.GetName()),

		// Overrides that we are opinionated about.
		ServiceAccountWithNamespace(namespace),
		ServiceAccountWithOwnerReferences([]metav1.OwnerReference{owner(pr)}),
		ServiceAccountWithAdditionalPullSecrets(append(pr.GetPackageRevisionSpec().PackagePullSecrets, pullSecrets...)),
	} {
		o(sa)
	}

	return sa
}

// TLSClientSecret builds the Secret holding a package revision's TLS client
// certificate in the supplied namespace. It returns nil until the package
// manager has named the secret.
func TLSClientSecret(pr v1.PackageRevisionWithRuntime, namespace string) *corev1.Secret {
	if pr.GetPackageRevisionRuntimeStatus().TLSClientSecretName == nil {
		return nil
	}

	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{
			APIVersion: corev1.SchemeGroupVersion.String(),
			Kind:       "Secret",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:            *pr.GetPackageRevisionRuntimeStatus().TLSClientSecretName,
			Namespace:       namespace,
			OwnerReferences: []metav1.OwnerReference{owner(pr)},
		},
	}
}

// TLSServerSecret builds the Secret holding a package revision's TLS server
// certificate in the supplied namespace. It returns nil until the package
// manager has named the secret.
func TLSServerSecret(pr v1.PackageRevisionWithRuntime, namespace string) *corev1.Secret {
	if pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName == nil {
		return nil
	}

	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{
			APIVersion: corev1.SchemeGroupVersion.String(),
			Kind:       "Secret",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:            *pr.GetPackageRevisionRuntimeStatus().TLSServerSecretName,
			Namespace:       namespace,
			OwnerReferences: []metav1.OwnerReference{owner(pr)},
		},
	}
}

func owner(pr v1.PackageRevisionWithRuntime) metav1.OwnerReference {
	return meta.AsController(meta.TypedReferenceTo(pr, pr.GetObjectKind().GroupVersionKind()))
}
