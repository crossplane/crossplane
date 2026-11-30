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

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
	xpkgfake "github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/fake"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

// typedServices returns the supplied objects, with any unstructured Service
// converted to a typed one.
func typedServices(t *testing.T, objs []client.Object) []client.Object {
	t.Helper()
	out := make([]client.Object, 0, len(objs))
	for _, o := range objs {
		u, ok := o.(*unstructured.Unstructured)
		if !ok || u.GetKind() != "Service" {
			out = append(out, o)
			continue
		}
		svc := &corev1.Service{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, svc); err != nil {
			t.Fatalf("cannot convert applied Service: %v", err)
		}
		out = append(out, svc)
	}
	return out
}

func TestProviderReconcile(t *testing.T) {
	caKey, caCert := newCA(t)

	type params struct {
		client *test.MockClient
		config xpkg.ConfigStore
	}
	type want struct {
		result  reconcile.Result
		err     error
		writes  []string
		objects []client.Object
	}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"ProviderNotFound": {
			reason: "A provider that no longer exists needs nothing.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(),
				},
			},
			want: want{},
		},
		"GetProviderError": {
			reason: "We should return an error if we can't get the provider.",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"Deleted": {
			reason: "A deleted provider's objects are left to garbage collection.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "provider-a", DeletionTimestamp: &deleted, Finalizers: []string{"someone"}},
						Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
					}),
				},
			},
			want: want{},
		},
		"NoPackage": {
			reason: "A provider without a package needs nothing.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "provider-a"},
					}),
				},
			},
			want: want{},
		},
		"NoRevisions": {
			reason: "Nothing should be created for a provider until it has a revision.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "provider-a"},
						Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
					}),
					MockList: test.NewMockListFn(nil),
				},
			},
			want: want{},
		},
		"ImageConfigRuntimeConfig": {
			reason: "The provider's Service and Secrets should use the runtime config an ImageConfig selects for its package, as its runtime does.",
			params: params{
				client: &test.MockClient{
					MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
						switch o := obj.(type) {
						case *v1.Provider:
							o.SetName("provider-a")
							o.Spec.Package = "xpkg.example.io/org/provider-a:v1.0.0"
							o.Status.ResolvedPackage = "mirror.example.io/org/provider-a:v1.0.0"
							return nil
						case *v1beta1.DeploymentRuntimeConfig:
							if key.Name != "from-image-config" {
								return errors.Errorf("got runtime config %q", key.Name)
							}
							return errBoom
						}
						return errBoom
					},
					MockList: func(_ context.Context, obj client.ObjectList, _ ...client.ListOption) error {
						obj.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					},
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("ic", &v1beta1.ImageRuntime{ConfigReference: &v1beta1.RuntimeConfigReference{Name: "from-image-config"}}, nil)},
			},
			want: want{
				err: errBoom,
			},
		},
		"ImageConfigError": {
			reason: "We should return an error if we can't look up the provider's runtime ImageConfig.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "provider-a"},
						Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						Status:     v1.ProviderStatus{PackageStatus: v1.PackageStatus{ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0"}},
					}),
					MockList: func(_ context.Context, obj client.ObjectList, _ ...client.ListOption) error {
						obj.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					},
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, errBoom)},
			},
			want: want{
				err: errBoom,
			},
		},
		"ListRevisionsError": {
			reason: "We should return an error if we can't tell whether the provider has revisions.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "provider-a"},
						Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
					}),
					MockList: test.NewMockListFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"RuntimeConfigNotFound": {
			reason: "We should return an error if the provider's DeploymentRuntimeConfig doesn't exist.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "provider-a"},
						Spec: v1.ProviderSpec{
							PackageSpec:        v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"},
							PackageRuntimeSpec: v1.PackageRuntimeSpec{RuntimeConfigReference: &v1.RuntimeConfigReference{Name: "custom"}},
						},
					}),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"ApplyServiceWithoutSelector": {
			reason: "The provider should control its Service. The Service should be applied without a selector, which the activation controller owns.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
							Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.Service{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: namespace,
								Name:      "provider-a",
								ManagedFields: []metav1.ManagedFieldsEntry{{
									Manager:  "pkg.crossplane.io/activation",
									FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:selector":{}}}`)},
								}},
							},
							Spec: corev1.ServiceSpec{Selector: map[string]string{v1.LabelRevision: "provider-a-1"}},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-server",
								OwnerReferences: []metav1.OwnerReference{{UID: "provider-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-client",
								OwnerReferences: []metav1.OwnerReference{{UID: "provider-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
					MockPatch: test.NewMockPatchFn(nil),
				},
			},
			want: want{
				writes: []string{
					"apply Service crossplane-system/provider-a",
				},
				objects: []client.Object{
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
							Name:       "webhook",
							Protocol:   corev1.ProtocolTCP,
							Port:       9443,
							TargetPort: intstr.FromString("webhook"),
						}}},
					},
				},
			},
		},
		"KeepSelectorThisManagerOwns": {
			reason: "A selector the runtime controller's field manager owns, because the current package manager applied it, should be kept until activation takes it over.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
							Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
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
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-server",
								OwnerReferences: []metav1.OwnerReference{{UID: "provider-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-client",
								OwnerReferences: []metav1.OwnerReference{{UID: "provider-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
					MockPatch: test.NewMockPatchFn(nil),
				},
			},
			want: want{
				writes: []string{
					"apply Service crossplane-system/provider-a",
				},
				objects: []client.Object{
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Spec: corev1.ServiceSpec{
							Ports: []corev1.ServicePort{{
								Name:       "webhook",
								Protocol:   corev1.ProtocolTCP,
								Port:       9443,
								TargetPort: intstr.FromString("webhook"),
							}},
							Selector: map[string]string{v1.LabelRevision: "provider-a-1"},
						},
					},
				},
			},
		},
		"DemoteRevisionControlledService": {
			reason: "A Service a revision controls, because an older package manager created it, should be demoted so the provider can control it.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
							Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "v1",
							"kind":       "Service",
							"metadata": map[string]any{
								"namespace":       namespace,
								"name":            "provider-a",
								"ownerReferences": []any{map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": "ProviderRevision", "name": "provider-a-1", "uid": "rev-uid", "controller": true}},
							},
						}},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-server",
								OwnerReferences: []metav1.OwnerReference{{UID: "provider-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-client",
								OwnerReferences: []metav1.OwnerReference{{UID: "provider-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
					MockPatch:  test.NewMockPatchFn(nil),
				},
			},
			want: want{
				writes: []string{
					"update Service crossplane-system/provider-a",
					"apply Service crossplane-system/provider-a",
				},
				objects: []client.Object{
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion: "pkg.crossplane.io/v1",
								Kind:       "ProviderRevision",
								Name:       "provider-a-1",
								UID:        "rev-uid",
								Controller: new(false),
							}},
						},
					},
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
							Name:       "webhook",
							Protocol:   corev1.ProtocolTCP,
							Port:       9443,
							TargetPort: intstr.FromString("webhook"),
						}}},
					},
				},
			},
		},
		"HandSecretsToProvider": {
			reason: "TLS Secrets a revision controls, because an older package manager created them, should be handed to the provider so they outlive the revision.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
							Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-server",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-client",
								OwnerReferences: []metav1.OwnerReference{{UID: "provider-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
					MockPatch:  test.NewMockPatchFn(nil),
				},
			},
			want: want{
				writes: []string{
					"apply Service crossplane-system/provider-a",
					"update Secret crossplane-system/provider-a-tls-server",
				},
				objects: []client.Object{
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
							Name:       "webhook",
							Protocol:   corev1.ProtocolTCP,
							Port:       9443,
							TargetPort: intstr.FromString("webhook"),
						}}},
					},
					&corev1.Secret{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a-tls-server",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
					},
				},
			},
		},
		"GetServiceError": {
			reason: "We should return an error if we can't tell whether the provider's Service exists.",
			params: params{
				client: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if _, ok := obj.(*corev1.Service); ok {
							return errBoom
						}
						return NewMockGetObjectsFn(
							&v1.Provider{
								ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
								Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
							},
							&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						)(ctx, key, obj)
					},
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"ApplyServiceError": {
			reason: "We should return an error if we can't apply the provider's Service.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
							Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
					MockPatch: test.NewMockPatchFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"apply Service crossplane-system/provider-a",
				},
				objects: []client.Object{
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
							Name:       "webhook",
							Protocol:   corev1.ProtocolTCP,
							Port:       9443,
							TargetPort: intstr.FromString("webhook"),
						}}},
					},
				},
			},
		},
		"TLSError": {
			reason: "We should return an error if we can't generate the provider's TLS certificates.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
							Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: []byte("not a key"), corev1.TLSCertKey: caCert},
						},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
					MockPatch: test.NewMockPatchFn(nil),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"apply Service crossplane-system/provider-a",
				},
				objects: []client.Object{
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
							Name:       "webhook",
							Protocol:   corev1.ProtocolTCP,
							Port:       9443,
							TargetPort: intstr.FromString("webhook"),
						}}},
					},
				},
			},
		},
		"HandSecretToProviderError": {
			reason: "We should return an error if we can't hand a revision's TLS Secret to the provider.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "provider-a", UID: "provider-uid"},
							Spec:       v1.ProviderSpec{PackageSpec: v1.PackageSpec{Package: "xpkg.example.io/org/provider-a:v1.0.0"}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-server",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "provider-a-tls-client",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*v1.ProviderRevisionList).Items = []v1.ProviderRevision{{ObjectMeta: metav1.ObjectMeta{Name: "provider-a-1"}}}
						return nil
					}),
					MockUpdate: test.NewMockUpdateFn(errBoom),
					MockPatch:  test.NewMockPatchFn(nil),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"apply Service crossplane-system/provider-a",
					"update Secret crossplane-system/provider-a-tls-server",
				},
				objects: []client.Object{
					&corev1.Service{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
							Name:       "webhook",
							Protocol:   corev1.ProtocolTCP,
							Port:       9443,
							TargetPort: intstr.FromString("webhook"),
						}}},
					},
					&corev1.Secret{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "provider-a-tls-server",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "Provider",
								Name:               "provider-a",
								UID:                "provider-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
						Data: map[string][]byte{corev1.TLSCertKey: []byte("cert")},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &writeRecorder{Client: tc.params.client}
			cs := tc.params.config
			if cs == nil {
				cs = &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)}
			}
			r := NewProviderReconciler(c, cs, namespace)

			got, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "provider-a"}})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.result, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got result:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.objects, typedServices(t, c.objects), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want written objects, +got written objects:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestOwnsSelector(t *testing.T) {
	type args struct {
		svc     *corev1.Service
		manager string
	}
	type want struct {
		owns bool
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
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
			want: want{owns: true},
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
			want: want{owns: false},
		},
		"NoFields": {
			reason: "A managed fields entry without fields owns nothing.",
			args: args{
				svc: &corev1.Service{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{
					{Manager: FieldOwner},
				}}},
				manager: FieldOwner,
			},
			want: want{owns: false},
		},
		"InvalidFields": {
			reason: "A managed fields entry that can't be parsed owns nothing.",
			args: args{
				svc: &corev1.Service{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{
					{Manager: FieldOwner, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{`)}},
				}}},
				manager: FieldOwner,
			},
			want: want{owns: false},
		},
		"NoManagedFields": {
			reason: "Nothing owns the selector of a Service that doesn't exist.",
			args: args{
				svc:     &corev1.Service{},
				manager: FieldOwner,
			},
			want: want{owns: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ownsSelector(tc.args.svc, tc.args.manager)
			if diff := cmp.Diff(tc.want.owns, got); diff != "" {
				t.Errorf("\n%s\nownsSelector(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
