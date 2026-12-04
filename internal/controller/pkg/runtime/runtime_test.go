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
	"testing"

	"github.com/google/go-cmp/cmp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
)

const (
	namespace = "crossplane-system"

	providerImage = "xpkg.crossplane.io/crossplane/provider-foo:v1.2.3"
	functionImage = "xpkg.crossplane.io/crossplane/function-foo:v1.2.3"
)

var (
	// An incoming (active) revision that will claim ownership of the objects shared by other revisions of the package.
	incoming = metav1.OwnerReference{Name: "incoming", UID: "incoming-uid", Controller: new(true), BlockOwnerDeletion: new(true)}
	// an outgoing (inactive) revision that will be demoted/removed from ownership of shared objects.
	outgoing = metav1.OwnerReference{Name: "outgoing", UID: "outgoing-uid", Controller: new(true), BlockOwnerDeletion: new(true)}
	// the same outgoing (inactive) revision that has now been demoted from ownership of shared objects.
	demoted = metav1.OwnerReference{Name: "outgoing", UID: "outgoing-uid", Controller: new(false), BlockOwnerDeletion: new(true)}
)

func TestDemotedControllers(t *testing.T) {
	owner := &metav1.ObjectMeta{UID: incoming.UID}

	cases := map[string]struct {
		reason string
		refs   []metav1.OwnerReference
		want   []metav1.OwnerReference
	}{
		"NewController": {
			reason: "Should return empty when the only controller is the new owner.",
			refs:   []metav1.OwnerReference{incoming},
		},
		"NewDemotesOld": {
			reason: "Should demote the old controller when a new revision takes ownership.",
			refs:   []metav1.OwnerReference{outgoing},
			want:   []metav1.OwnerReference{demoted},
		},
		"MixedReferences": {
			reason: "Should demote only old controllers; skip incoming and non-controlling refs.",
			refs:   []metav1.OwnerReference{incoming, outgoing, demoted},
			want:   []metav1.OwnerReference{demoted},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			obj := &corev1.Service{ObjectMeta: metav1.ObjectMeta{OwnerReferences: tc.refs}}
			got := demotedControllers(obj, owner)
			if len(got) == 0 {
				got = nil
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("%s\ndemotedControllers(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestAwaitingActivation(t *testing.T) {
	inactiveMRD := extv1alpha1.ManagedResourceDefinition{
		Spec: extv1alpha1.ManagedResourceDefinitionSpec{
			State: extv1alpha1.ManagedResourceDefinitionInactive,
		},
	}

	safeStartRevision := func() *v1.ProviderRevision {
		pr := &v1.ProviderRevision{}
		pr.Status.Capabilities = []string{pkgmetav1.ProviderCapabilitySafeStart}
		return pr
	}

	safeStartRevisionActive := func() *v1.ProviderRevision {
		pr := safeStartRevision()
		pr.SetConditions(v1.RuntimeActive())
		return pr
	}

	cases := map[string]struct {
		revision        v1.PackageRevisionWithRuntime
		mrds            []extv1alpha1.ManagedResourceDefinition
		runtimeConfig   *v1beta1.DeploymentRuntimeConfig
		wantScaleToZero bool
	}{
		"NoSafeStartCapability": {
			revision:        &v1.ProviderRevision{},
			mrds:            []extv1alpha1.ManagedResourceDefinition{inactiveMRD},
			wantScaleToZero: false,
		},
		"NoMRDs": {
			revision:        safeStartRevision(),
			mrds:            nil,
			wantScaleToZero: false,
		},
		"ActiveMRD": {
			revision: safeStartRevision(),
			mrds: []extv1alpha1.ManagedResourceDefinition{{
				Spec: extv1alpha1.ManagedResourceDefinitionSpec{State: extv1alpha1.ManagedResourceDefinitionActive},
			}},
			wantScaleToZero: false,
		},
		"AllInactiveMRDs": {
			revision:        safeStartRevision(),
			mrds:            []extv1alpha1.ManagedResourceDefinition{inactiveMRD},
			wantScaleToZero: true,
		},
		"AlreadyActivatedRuntimeWithInactiveMRDs": {
			// Once TypeRuntimeActive is True the runtime must not be scaled
			// back to zero, even if MRDs later appear inactive (e.g. via a
			// manual edit). This guards the one-way activation latch.
			revision:        safeStartRevisionActive(),
			mrds:            []extv1alpha1.ManagedResourceDefinition{inactiveMRD},
			wantScaleToZero: false,
		},
		"RuntimeConfigWithExplicitReplicas": {
			// Awaiting activation scales the runtime to zero regardless of an
			// explicit replica count in the DeploymentRuntimeConfig. The
			// configured count only takes effect once the runtime is activated.
			revision: safeStartRevision(),
			mrds:     []extv1alpha1.ManagedResourceDefinition{inactiveMRD},
			runtimeConfig: &v1beta1.DeploymentRuntimeConfig{
				Spec: v1beta1.DeploymentRuntimeConfigSpec{
					DeploymentTemplate: &v1beta1.DeploymentTemplate{
						Spec: &appsv1.DeploymentSpec{
							Replicas: ptr.To[int32](2),
						},
					},
				},
			},
			wantScaleToZero: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := awaitingActivation(tc.revision, tc.mrds)
			if diff := cmp.Diff(tc.wantScaleToZero, got); diff != "" {
				t.Errorf("awaitingActivation(...): -want, +got:\n%s", diff)
			}

			// The replica count in a runtime config must not stop the
			// runtime being scaled to zero while awaiting activation.
			d := deployment.ProviderDeployment(tc.revision, tc.runtimeConfig, namespace, "", "", nil, got)
			if got && ptr.Deref(d.Spec.Replicas, -1) != 0 {
				t.Errorf("ProviderDeployment(...): want 0 replicas while awaiting activation, got %v", d.Spec.Replicas)
			}
		})
	}
}

func TestCorePullSecrets(t *testing.T) {
	errBoom := errors.New("boom")

	type want struct {
		secrets []corev1.LocalObjectReference
		err     error
	}

	cases := map[string]struct {
		reason string
		client client.Client
		want   want
	}{
		"ErrGetServiceAccount": {
			reason: "We should return an error if we can't get the core Crossplane service account.",
			client: &test.MockClient{MockGet: test.NewMockGetFn(errBoom)},
			want:   want{err: errors.Wrap(errBoom, errGetServiceAccount)},
		},
		"NoPullSecrets": {
			reason: "We should return nothing if the core Crossplane service account has no pull secrets.",
			client: &test.MockClient{MockGet: test.NewMockGetFn(nil)},
			want:   want{},
		},
		"PullSecrets": {
			reason: "We should return the core Crossplane service account's pull secrets.",
			client: &test.MockClient{MockGet: test.NewMockGetFn(nil, func(o client.Object) error {
				o.(*corev1.ServiceAccount).ImagePullSecrets = []corev1.LocalObjectReference{{Name: "core-secret"}}
				return nil
			})},
			want: want{secrets: []corev1.LocalObjectReference{{Name: "core-secret"}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := corePullSecrets(context.Background(), tc.client, namespace, "crossplane")
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ncorePullSecrets(...): -want error, +got error:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.secrets, got); diff != "" {
				t.Errorf("\n%s\ncorePullSecrets(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestImageConfigPullSecrets(t *testing.T) {
	errBoom := errors.New("boom")

	withRefs := func(refs ...v1.ImageConfigRef) *v1.ProviderRevision {
		pr := &v1.ProviderRevision{}
		pr.Status.SetAppliedImageConfigRefs(refs...)
		return pr
	}

	type want struct {
		secrets []string
		err     error
	}

	cases := map[string]struct {
		reason   string
		client   client.Client
		revision v1.PackageRevisionWithRuntime
		want     want
	}{
		"NoAppliedConfigs": {
			reason:   "We should return nothing if no image config set a pull secret.",
			client:   &test.MockClient{},
			revision: withRefs(v1.ImageConfigRef{Name: "some-config", Reason: v1.ImageConfigReasonRuntime}),
			want:     want{},
		},
		"ErrGetImageConfig": {
			reason:   "We should return an error if we can't get the applied image config.",
			client:   &test.MockClient{MockGet: test.NewMockGetFn(errBoom)},
			revision: withRefs(v1.ImageConfigRef{Name: "some-config", Reason: v1.ImageConfigReasonSetPullSecret}),
			want:     want{err: errors.Wrap(errBoom, errGetPullConfig)},
		},
		"PullSecret": {
			reason: "We should return the pull secret named by the applied image config.",
			client: &test.MockClient{MockGet: test.NewMockGetFn(nil, func(o client.Object) error {
				o.(*v1beta1.ImageConfig).Spec.Registry = &v1beta1.RegistryConfig{
					Authentication: &v1beta1.RegistryAuthentication{
						PullSecretRef: corev1.LocalObjectReference{Name: "pull-secret"},
					},
				}
				return nil
			})},
			revision: withRefs(v1.ImageConfigRef{Name: "some-config", Reason: v1.ImageConfigReasonSetPullSecret}),
			want:     want{secrets: []string{"pull-secret"}},
		},
		"EmptyPullSecretName": {
			reason: "We should return nothing if the applied image config names an empty pull secret.",
			client: &test.MockClient{MockGet: test.NewMockGetFn(nil, func(o client.Object) error {
				o.(*v1beta1.ImageConfig).Spec.Registry = &v1beta1.RegistryConfig{
					Authentication: &v1beta1.RegistryAuthentication{
						PullSecretRef: corev1.LocalObjectReference{Name: ""},
					},
				}
				return nil
			})},
			revision: withRefs(v1.ImageConfigRef{Name: "some-config", Reason: v1.ImageConfigReasonSetPullSecret}),
			want:     want{},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := imageConfigPullSecrets(context.Background(), tc.client, tc.revision)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nimageConfigPullSecrets(...): -want error, +got error:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.secrets, got); diff != "" {
				t.Errorf("\n%s\nimageConfigPullSecrets(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
