/*
Copyright 2026 The Crossplane Authors.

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
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

func TestProviderReconcile(t *testing.T) {
	caKey, caCert := newCA(t)

	provider := func(mods ...func(p *v1.Provider)) *v1.Provider {
		p := &v1.Provider{
			ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
			Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
			Status:     v1.ProviderStatus{PackageStatus: v1.PackageStatus{ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0"}},
		}
		for _, m := range mods {
			m(p)
		}
		return p
	}
	revision := &v1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1", Labels: map[string]string{v1.LabelParentPackage: "provider-a"}}}
	defaultConfig := &v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	rootCA := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
		Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
	}
	controlledByProvider := []metav1.OwnerReference{{
		APIVersion:         "pkg.crossplane.io/v1",
		Kind:               "Provider",
		Name:               "provider-a",
		UID:                "provider-uid",
		Controller:         new(true),
		BlockOwnerDeletion: new(true),
	}}
	secret := func(name string, owners []metav1.OwnerReference) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, OwnerReferences: owners},
			Data:       map[string][]byte{corev1.TLSCertKey: []byte("cert")},
		}
	}
	service := func(name string, selector map[string]string) *corev1.Service {
		return &corev1.Service{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, OwnerReferences: controlledByProvider},
			Spec: corev1.ServiceSpec{
				Selector: selector,
				Ports: []corev1.ServicePort{{
					Name:       "webhook",
					Protocol:   corev1.ProtocolTCP,
					Port:       9443,
					TargetPort: intstr.FromString("webhook"),
				}},
			},
		}
	}

	type params struct {
		cluster cluster
		config  ImageConfigStore
	}
	type want struct {
		result reconcile.Result
		err    error
		writes writes
	}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"ProviderNotFound": {
			reason: "A provider that no longer exists needs nothing.",
		},
		"GetProviderError": {
			reason: "We should return an error if we can't get the provider.",
			params: params{cluster: cluster{getErr: map[string]error{"Provider": errBoom}}},
			want:   want{err: cmpopts.AnyError},
		},
		"Deleted": {
			reason: "A deleted provider's objects are left to garbage collection.",
			params: params{cluster: cluster{objects: []client.Object{provider(func(p *v1.Provider) {
				p.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
				p.SetFinalizers([]string{"someone"})
			}), revision}}},
		},
		"NoPackage": {
			reason: "A provider without a package needs nothing.",
			params: params{cluster: cluster{objects: []client.Object{provider(func(p *v1.Provider) { p.Spec.Package = "" }), revision}}},
		},
		"NoRevisions": {
			reason: "Nothing should be created for a provider until it has a revision.",
			params: params{cluster: cluster{objects: []client.Object{provider(), defaultConfig}}},
		},
		"ListRevisionsError": {
			reason: "We should return an error if we can't tell whether the provider has revisions.",
			params: params{cluster: cluster{objects: []client.Object{provider()}, listErr: errBoom}},
			want:   want{err: cmpopts.AnyError},
		},
		"ImageConfigError": {
			reason: "We should return an error if we can't look up the provider's runtime ImageConfig.",
			params: params{
				cluster: cluster{objects: []client.Object{provider(), revision, defaultConfig}},
				config: &MockImageConfigStore{MockRuntimeConfigFor: func(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
					return "", nil, errBoom
				}},
			},
			want: want{err: cmpopts.AnyError},
		},
		"RuntimeConfigNotFound": {
			reason: "We should return an error if the provider's DeploymentRuntimeConfig doesn't exist.",
			params: params{cluster: cluster{objects: []client.Object{provider(func(p *v1.Provider) {
				p.Spec.RuntimeConfigReference = &v1.RuntimeConfigReference{Name: "custom"}
			}), revision, defaultConfig}}},
			want: want{err: cmpopts.AnyError},
		},
		"ApplyServiceWithoutSelector": {
			reason: "The provider should control its Service and TLS Secrets. The Service should be applied without a selector, which the activation controller owns.",
			params: params{cluster: cluster{objects: []client.Object{
				provider(),
				revision,
				defaultConfig,
				&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "provider-a",
						ManagedFields: []metav1.ManagedFieldsEntry{{
							Manager:  "pkg.crossplane.io/lock-revision",
							FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:selector":{}}}`)},
						}},
					},
					Spec: corev1.ServiceSpec{Selector: map[string]string{v1.LabelRevision: "provider-a-1"}},
				},
				rootCA,
				secret("provider-a-tls-server", controlledByProvider),
				secret("provider-a-tls-client", controlledByProvider),
			}}},
			want: want{writes: writes{Services: []*corev1.Service{service("provider-a", nil)}}},
		},
		"KeepSelectorThisManagerOwns": {
			reason: "A selector the runtime controller's field manager owns, because the current package manager applied it, should be kept until activation takes it over.",
			params: params{cluster: cluster{objects: []client.Object{
				provider(),
				revision,
				defaultConfig,
				&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "provider-a",
						ManagedFields: []metav1.ManagedFieldsEntry{{
							Manager:  FieldOwner,
							FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:selector":{}}}`)},
						}},
					},
					Spec: corev1.ServiceSpec{Selector: map[string]string{v1.LabelRevision: "provider-a-1"}},
				},
				rootCA,
				secret("provider-a-tls-server", controlledByProvider),
				secret("provider-a-tls-client", controlledByProvider),
			}}},
			want: want{writes: writes{Services: []*corev1.Service{service("provider-a", map[string]string{v1.LabelRevision: "provider-a-1"})}}},
		},
		"ImageConfigRuntimeConfig": {
			reason: "The provider's Service should use the runtime config an ImageConfig selects for its package, as its runtime does.",
			params: params{
				cluster: cluster{objects: []client.Object{
					provider(),
					revision,
					&v1beta1.DeploymentRuntimeConfig{
						ObjectMeta: metav1.ObjectMeta{Name: "from-image-config"},
						Spec: v1beta1.DeploymentRuntimeConfigSpec{ServiceTemplate: &v1beta1.ServiceTemplate{
							Metadata: &v1beta1.ObjectMeta{Name: new("custom-service")},
						}},
					},
					rootCA,
					secret("provider-a-tls-server", controlledByProvider),
					secret("provider-a-tls-client", controlledByProvider),
				}},
				config: &MockImageConfigStore{MockRuntimeConfigFor: func(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
					return "ic", &v1beta1.ImageRuntime{ConfigReference: &v1beta1.RuntimeConfigReference{Name: "from-image-config"}}, nil
				}},
			},
			want: want{writes: writes{Services: []*corev1.Service{service("custom-service", nil)}}},
		},
		"HandSecretsToProvider": {
			reason: "TLS Secrets a revision controls, because an older package manager created them, should be handed to the provider so they outlive the revision.",
			params: params{cluster: cluster{objects: []client.Object{
				provider(),
				revision,
				defaultConfig,
				rootCA,
				secret("provider-a-tls-server", []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}}),
				secret("provider-a-tls-client", controlledByProvider),
			}}},
			want: want{writes: writes{
				Services: []*corev1.Service{service("provider-a", nil)},
				Secrets: []*corev1.Secret{{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "provider-a-tls-server", OwnerReferences: controlledByProvider},
				}},
			}},
		},
		"GetServiceError": {
			reason: "We should return an error if we can't tell whether the provider's Service exists.",
			params: params{cluster: cluster{
				objects: []client.Object{provider(), revision, defaultConfig},
				getErr:  map[string]error{"Service": errBoom},
			}},
			want: want{err: cmpopts.AnyError},
		},
		"ApplyServiceError": {
			reason: "We should return an error if we can't apply the provider's Service.",
			params: params{cluster: cluster{
				objects:  []client.Object{provider(), revision, defaultConfig},
				applyErr: errBoom,
			}},
			want: want{
				err:    cmpopts.AnyError,
				writes: writes{Services: []*corev1.Service{service("provider-a", nil)}},
			},
		},
		"TLSError": {
			reason: "We should return an error if we can't generate the provider's TLS certificates.",
			params: params{cluster: cluster{
				objects: []client.Object{provider(), revision, defaultConfig},
				getErr:  map[string]error{"Secret": errBoom},
			}},
			want: want{
				err:    cmpopts.AnyError,
				writes: writes{Services: []*corev1.Service{service("provider-a", nil)}},
			},
		},
		"HandSecretToProviderError": {
			reason: "We should return an error if we can't hand a TLS Secret to the provider.",
			params: params{cluster: cluster{
				objects: []client.Object{
					provider(),
					revision,
					defaultConfig,
					rootCA,
					secret("provider-a-tls-server", []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}}),
					secret("provider-a-tls-client", controlledByProvider),
				},
				updateErr: errBoom,
			}},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Services: []*corev1.Service{service("provider-a", nil)},
					Secrets: []*corev1.Secret{{
						ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "provider-a-tls-server", OwnerReferences: controlledByProvider},
					}},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := writes{}
			config := tc.params.config
			if config == nil {
				config = NopImageConfigStore{}
			}
			r := NewProviderReconciler(tc.params.cluster.client(&got),
				WithProviderImageConfigStore(config),
				WithProviderApplier(tc.params.cluster.applier(&got)),
				WithProviderNamespace(namespace),
			)

			result, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "provider-a"}})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.result, result); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got result:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestOwnsSelector(t *testing.T) {
	type args struct {
		svc     *corev1.Service
		manager string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   bool
	}{
		"Owns": {
			reason: "A manager whose managed fields include the selector owns it.",
			args: args{
				svc: &corev1.Service{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{
					{Manager: "someone-else", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:ports":{}}}`)}},
					{Manager: FieldOwner, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:metadata":{"f:ownerReferences":{}},"f:spec":{"f:ports":{},"f:selector":{}}}`)}},
				}}},
				manager: FieldOwner,
			},
			want: true,
		},
		"AnotherManagerOwns": {
			reason: "A manager doesn't own a selector only another manager's managed fields include.",
			args: args{
				svc: &corev1.Service{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{
					{Manager: "pkg.crossplane.io/activation", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:selector":{}}}`)}},
					{Manager: FieldOwner, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:ports":{}}}`)}},
				}}},
				manager: FieldOwner,
			},
			want: false,
		},
		"NoFields": {
			reason: "A managed fields entry without fields owns nothing.",
			args: args{
				svc:     &corev1.Service{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{{Manager: FieldOwner}}}},
				manager: FieldOwner,
			},
			want: false,
		},
		"InvalidFields": {
			reason: "A managed fields entry that can't be parsed owns nothing.",
			args: args{
				svc: &corev1.Service{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{
					{Manager: FieldOwner, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{`)}},
				}}},
				manager: FieldOwner,
			},
			want: false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ownsSelector(tc.args.svc, tc.args.manager)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nownsSelector(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
