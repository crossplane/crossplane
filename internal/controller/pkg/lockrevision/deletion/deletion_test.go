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

package deletion

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

var errBoom = errors.New("boom")

var deleted = metav1.NewTime(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC))

// An updateRecorder records the objects a client updates.
type updateRecorder struct {
	client.Client

	updated []client.Object
}

func (r *updateRecorder) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	o, _ := obj.DeepCopyObject().(client.Object)
	r.updated = append(r.updated, o)
	return r.Client.Update(ctx, obj, opts...)
}

// NewMockGetObjectsFn returns a MockGetFn that gets the supplied objects by
// name, and by type or GroupVersionKind. Getting any other object returns
// NotFound.
func NewMockGetObjectsFn(objs ...client.Object) test.MockGetFn {
	return func(_ context.Context, key client.ObjectKey, obj client.Object) error {
		for _, o := range objs {
			if o.GetName() != key.Name || o.GetNamespace() != key.Namespace {
				continue
			}
			if out, ok := obj.(*unstructured.Unstructured); ok {
				u, ok := o.(*unstructured.Unstructured)
				if !ok || u.GroupVersionKind() != out.GroupVersionKind() {
					continue
				}
				u.DeepCopyInto(out)
				return nil
			}
			// The reconciler reads MRDs and XRDs as typed objects.
			if u, ok := o.(*unstructured.Unstructured); ok {
				gvk, err := apiutil.GVKForObject(obj, scheme)
				if err != nil || gvk != u.GroupVersionKind() {
					continue
				}
				return runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, obj)
			}
			if reflect.TypeOf(o) != reflect.TypeOf(obj) {
				continue
			}
			reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(o.DeepCopyObject()).Elem())
			return nil
		}
		return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
	}
}

// NewMockListObjectsFn returns a MockListFn that lists the metadata of the
// supplied objects whose apiVersion and kind match a metadata list. Telling
// whether an API holds objects needs at most one, so it refuses a list that
// isn't limited to one.
func NewMockListObjectsFn(objs ...*unstructured.Unstructured) test.MockListFn {
	return func(_ context.Context, l client.ObjectList, opts ...client.ListOption) error {
		ml, ok := l.(*metav1.PartialObjectMetadataList)
		if !ok {
			return errors.Errorf("listed %T, not metadata", l)
		}
		if lo := (&client.ListOptions{}).ApplyOptions(opts); lo.Limit != 1 {
			return errors.Errorf("listed up to %d objects, not 1", lo.Limit)
		}
		for _, o := range objs {
			if o.GetAPIVersion() == ml.APIVersion && o.GetKind()+"List" == ml.Kind {
				ml.Items = append(ml.Items, metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: o.GetNamespace(), Name: o.GetName()}})
			}
		}
		return nil
	}
}

// scheme knows the kinds of object a package installs that define APIs.
var scheme = func() *runtime.Scheme {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{extv1.AddToScheme, extv1alpha1.AddToScheme, xpv1.AddToScheme} {
		if err := add(s); err != nil {
			panic(err)
		}
	}
	return s
}()

// NewMockListRevisionsFn returns a MockListFn that lists the supplied
// ProviderRevisions.
func NewMockListRevisionsFn(revs ...v1.ProviderRevision) test.MockListFn {
	return func(_ context.Context, l client.ObjectList, _ ...client.ListOption) error {
		l.(*v1.ProviderRevisionList).Items = revs
		return nil
	}
}

func newProvider() v1.Package { return &v1.Provider{} }

func newProviderRevisions() v1.PackageRevisionList { return &v1.ProviderRevisionList{} }

func newConfiguration() v1.Package { return &v1.Configuration{} }

func newConfigurationRevisions() v1.PackageRevisionList { return &v1.ConfigurationRevisionList{} }

func TestReconcile(t *testing.T) {
	type params struct {
		newPkg  func() v1.Package
		newRevs func() v1.PackageRevisionList
		client  *test.MockClient
		reader  client.Reader
	}
	type want struct {
		result  reconcile.Result
		err     error
		updated []client.Object
	}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"PackageNotFound": {
			reason: "A package that no longer exists needs nothing.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(),
				},
			},
			want: want{},
		},
		"GetPackageError": {
			reason: "We should return an error if we can't get the package.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"AddFinalizer": {
			reason: "A package that isn't being deleted should get the finalizer.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid"},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", Finalizers: []string{Finalizer}},
					},
				},
			},
		},
		"AddFinalizerError": {
			reason: "We should return an error if we can't add the finalizer.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid"},
					}),
					MockUpdate: test.NewMockUpdateFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", Finalizers: []string{Finalizer}},
					},
				},
			},
		},
		"FinalizerAlreadyAdded": {
			reason: "A package that isn't being deleted and already has the finalizer needs no update.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", Finalizers: []string{Finalizer}},
					}),
				},
			},
			want: want{},
		},
		"DeletedWithoutFinalizer": {
			reason: "A deleted package without the finalizer needs nothing.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{"someone-else"}},
					}),
				},
			},
			want: want{},
		},
		"ListRevisionsError": {
			reason: "We should return an error if we can't list the package's revisions.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
					}),
					MockList: test.NewMockListFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"CRDHoldsObjects": {
			reason: "A deleted package should keep the finalizer, and check again later, while a CRD its revision controls holds objects.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: pollInterval},
			},
		},
		"MRDCRDHoldsObjects": {
			reason: "A deleted package should keep the finalizer while a CRD generated by an MRD its revision controls holds objects.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1alpha1",
							"kind":       "ManagedResourceDefinition",
							"metadata": map[string]any{
								"name":            "things.example.org",
								"ownerReferences": []any{map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": "ProviderRevision", "name": "pkg-a-1", "uid": "rev-uid", "controller": true}},
							},
						}},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name: "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{
									APIVersion: "apiextensions.crossplane.io/v1alpha1",
									Kind:       "ManagedResourceDefinition",
									Name:       "things.example.org",
									UID:        "mrd-uid",
									Controller: new(true),
								}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "things.example.org"}},
						}},
					}),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: pollInterval},
			},
		},
		"XRDCRDHoldsObjects": {
			reason: "A deleted package should keep the finalizer while a CRD generated by an XRD its revision controls holds objects.",
			params: params{
				newPkg:  newConfiguration,
				newRevs: newConfigurationRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Configuration{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1",
							"kind":       "CompositeResourceDefinition",
							"metadata": map[string]any{
								"name":            "xthings.example.org",
								"ownerReferences": []any{map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": "ConfigurationRevision", "name": "pkg-a-1", "uid": "rev-uid", "controller": true}},
							},
						}},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name: "xthings.example.org",
								OwnerReferences: []metav1.OwnerReference{{
									APIVersion: "apiextensions.crossplane.io/v1",
									Kind:       "CompositeResourceDefinition",
									Name:       "xthings.example.org",
									UID:        "xrd-uid",
									Controller: new(true),
								}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "XThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: func(_ context.Context, l client.ObjectList, _ ...client.ListOption) error {
						l.(*v1.ConfigurationRevisionList).Items = []v1.ConfigurationRevision{{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "pkg-a-1",
								UID:             "rev-uid",
								OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
							},
							Status: v1.PackageRevisionStatus{
								ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1", Kind: "CompositeResourceDefinition", Name: "xthings.example.org"}},
							},
						}}
						return nil
					},
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "XThing",
						"metadata":   map[string]any{"name": "an-xthing"},
					}}),
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: pollInterval},
			},
		},
		"XRDClaimCRDHoldsObjects": {
			reason: "An XRD that offers a claim defines two CRDs. A deleted package should keep the finalizer while the claim CRD holds objects.",
			params: params{
				newPkg:  newConfiguration,
				newRevs: newConfigurationRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Configuration{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1",
							"kind":       "CompositeResourceDefinition",
							"metadata": map[string]any{
								"name":            "xthings.example.org",
								"ownerReferences": []any{map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": "ConfigurationRevision", "name": "pkg-a-1", "uid": "rev-uid", "controller": true}},
							},
							"spec": map[string]any{
								"group":      "example.org",
								"claimNames": map[string]any{"kind": "Thing", "plural": "things"},
							},
						}},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name: "xthings.example.org",
								OwnerReferences: []metav1.OwnerReference{{
									APIVersion: "apiextensions.crossplane.io/v1",
									Kind:       "CompositeResourceDefinition",
									Name:       "xthings.example.org",
									UID:        "xrd-uid",
									Controller: new(true),
								}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "XThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name: "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{
									APIVersion: "apiextensions.crossplane.io/v1",
									Kind:       "CompositeResourceDefinition",
									Name:       "xthings.example.org",
									UID:        "xrd-uid",
									Controller: new(true),
								}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: func(_ context.Context, l client.ObjectList, _ ...client.ListOption) error {
						l.(*v1.ConfigurationRevisionList).Items = []v1.ConfigurationRevision{{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "pkg-a-1",
								UID:             "rev-uid",
								OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
							},
							Status: v1.PackageRevisionStatus{
								ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1", Kind: "CompositeResourceDefinition", Name: "xthings.example.org"}},
							},
						}}
						return nil
					},
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"namespace": "default", "name": "a-claim"},
					}}),
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: pollInterval},
			},
		},
		"ListsServedStorageVersion": {
			reason: "We should look for objects at the version a CRD both serves and stores.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group: "example.org",
								Names: extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{
									{Name: "v1alpha1", Served: true},
									{Name: "v1", Served: true, Storage: true},
									{Name: "v2", Served: true},
								},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: pollInterval},
			},
		},
		"APIsEmpty": {
			reason: "A deleted package should lose the finalizer once the CRDs its revisions control hold no objects.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer, "someone-else"}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "OtherThing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{"someone-else"}},
					},
				},
			},
		},
		"ForbiddenCountsAsEmpty": {
			reason: "An API Crossplane isn't allowed to list shouldn't block deleting its package forever.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: test.NewMockListFn(kerrors.NewForbidden(schema.GroupResource{Group: "example.org", Resource: "things"}, "", errBoom)),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"NoServedVersion": {
			reason: "Nothing can create objects of a CRD that serves no version, so it's empty.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: test.NewMockListFn(errBoom),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"OtherControllersCRDDoesNotBlock": {
			reason: "A CRD the package's revisions name but another controller controls, for example another package's revision, shouldn't block deletion.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(false)}, {UID: "other-rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"OtherControllersMRDDoesNotBlock": {
			reason: "A CRD generated by an MRD that another controller controls shouldn't block deletion.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1alpha1",
							"kind":       "ManagedResourceDefinition",
							"metadata": map[string]any{
								"name":            "things.example.org",
								"ownerReferences": []any{map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": "ProviderRevision", "name": "pkg-b-1", "uid": "other-rev-uid", "controller": true}},
							},
						}},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name: "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{
									APIVersion: "apiextensions.crossplane.io/v1alpha1",
									Kind:       "ManagedResourceDefinition",
									Name:       "things.example.org",
									UID:        "mrd-uid",
									Controller: new(true),
								}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"CRDWithoutControllerDoesNotBlock": {
			reason: "A CRD nothing controls isn't defined by the package, so it shouldn't block deletion.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{Name: "things.example.org"},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"RevisionNotControlledByPackage": {
			reason: "Only revisions the package controls define its APIs, even if another revision carries the package's label.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "previous-pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				reader: &test.MockClient{
					MockList: NewMockListObjectsFn(&unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.org/v1",
						"kind":       "Thing",
						"metadata":   map[string]any{"name": "a-thing"},
					}}),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"CRDNotFound": {
			reason: "A CRD that doesn't exist holds no objects.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
					}),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"GetCRDError": {
			reason: "We should return an error if we can't get a CRD a revision defines.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if _, ok := obj.(*extv1.CustomResourceDefinition); ok {
							return errBoom
						}
						return NewMockGetObjectsFn(&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						})(ctx, key, obj)
					},
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"GetMRDError": {
			reason: "We should return an error if we can't get the MRD that controls a CRD.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if _, ok := obj.(*extv1alpha1.ManagedResourceDefinition); ok {
							return errBoom
						}
						return NewMockGetObjectsFn(
							&v1.Provider{
								ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
							},
							&extv1.CustomResourceDefinition{
								ObjectMeta: metav1.ObjectMeta{
									Name: "things.example.org",
									OwnerReferences: []metav1.OwnerReference{{
										APIVersion: "apiextensions.crossplane.io/v1alpha1",
										Kind:       "ManagedResourceDefinition",
										Name:       "things.example.org",
										UID:        "mrd-uid",
										Controller: new(true),
									}},
								},
							},
						)(ctx, key, obj)
					},
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "things.example.org"}},
						}},
					}),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"MRDNotFound": {
			reason: "A CRD whose controlling MRD is gone isn't defined by the package.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name: "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{
									APIVersion: "apiextensions.crossplane.io/v1alpha1",
									Kind:       "ManagedResourceDefinition",
									Name:       "things.example.org",
									UID:        "mrd-uid",
									Controller: new(true),
								}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "things.example.org"}},
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
		"ListObjectsError": {
			reason: "We should return an error if we can't tell whether a CRD holds objects.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
						},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{
								Name:            "things.example.org",
								OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
							},
							Spec: extv1.CustomResourceDefinitionSpec{
								Group:    "example.org",
								Names:    extv1.CustomResourceDefinitionNames{ListKind: "ThingList"},
								Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
							},
						},
					),
					MockList: NewMockListRevisionsFn(v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "pkg-a-1",
							UID:             "rev-uid",
							OwnerReferences: []metav1.OwnerReference{{UID: "pkg-uid", Controller: new(true)}},
						},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					}),
				},
				reader: &test.MockClient{
					MockList: test.NewMockListFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"RemoveFinalizerError": {
			reason: "We should return an error if we can't remove the finalizer.",
			params: params{
				newPkg:  newProvider,
				newRevs: newProviderRevisions,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{Finalizer}},
					}),
					MockList:   NewMockListRevisionsFn(),
					MockUpdate: test.NewMockUpdateFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				updated: []client.Object{
					&v1.Provider{
						ObjectMeta: metav1.ObjectMeta{Name: "pkg-a", UID: "pkg-uid", DeletionTimestamp: &deleted, Finalizers: []string{}},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &updateRecorder{Client: tc.params.client}
			r := NewReconciler(c, tc.params.newPkg, tc.params.newRevs, WithAPIReader(tc.params.reader))

			got, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "pkg-a"}})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.result, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got result:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.updated, c.updated, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want updated, +got updated:\n%s", tc.reason, diff)
			}
		})
	}
}

// NewMockListPackagesFn returns a MockListFn that lists the supplied
// providers and configurations. It returns the supplied error when listing
// providers.
func NewMockListPackagesFn(err error, ps []v1.Provider, cs []v1.Configuration) test.MockListFn {
	return func(_ context.Context, l client.ObjectList, _ ...client.ListOption) error {
		switch l := l.(type) {
		case *v1.ProviderList:
			if err != nil {
				return err
			}
			l.Items = ps
		case *v1.ConfigurationList:
			l.Items = cs
		}
		return nil
	}
}

// NewMockUpdateConflictOnceFn returns a MockUpdateFn that returns a conflict
// the first time it's called, and succeeds after that.
func NewMockUpdateConflictOnceFn() test.MockUpdateFn {
	called := false
	return func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error {
		if called {
			return nil
		}
		called = true
		return kerrors.NewConflict(schema.GroupResource{}, "", errBoom)
	}
}

func TestRemoveFinalizers(t *testing.T) {
	errList := errors.New("list")
	errUpdate := errors.New("update")

	type args struct {
		client *test.MockClient
	}
	type want struct {
		err     error
		updated []client.Object
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoPackages": {
			reason: "There's nothing to do when there are no packages.",
			args: args{
				client: &test.MockClient{
					MockList: NewMockListPackagesFn(nil, nil, nil),
				},
			},
			want: want{},
		},
		"RemovesFromEveryPackage": {
			reason: "We should remove the finalizer from every provider and configuration that has it, and leave other finalizers alone.",
			args: args{
				client: &test.MockClient{
					MockList: NewMockListPackagesFn(nil,
						[]v1.Provider{
							{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", Finalizers: []string{Finalizer, "someone-else"}}},
							{ObjectMeta: metav1.ObjectMeta{Name: "provider-b", Finalizers: []string{"someone-else"}}},
						},
						[]v1.Configuration{
							{ObjectMeta: metav1.ObjectMeta{Name: "configuration-a", Finalizers: []string{Finalizer}}},
						},
					),
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", Finalizers: []string{Finalizer, "someone-else"}}},
						&v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "provider-b", Finalizers: []string{"someone-else"}}},
						&v1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "configuration-a", Finalizers: []string{Finalizer}}},
					),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", Finalizers: []string{"someone-else"}}},
					&v1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "configuration-a", Finalizers: []string{}}},
				},
			},
		},
		"RetriesConflicts": {
			reason: "We should get the package again and retry when updating it conflicts.",
			args: args{
				client: &test.MockClient{
					MockList: NewMockListPackagesFn(nil,
						[]v1.Provider{
							{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", Finalizers: []string{Finalizer}}},
						},
						nil,
					),
					MockGet: NewMockGetObjectsFn(
						&v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", ResourceVersion: "2", Finalizers: []string{Finalizer}}},
					),
					MockUpdate: NewMockUpdateConflictOnceFn(),
				},
			},
			want: want{
				updated: []client.Object{
					&v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", ResourceVersion: "2", Finalizers: []string{}}},
					&v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", ResourceVersion: "2", Finalizers: []string{}}},
				},
			},
		},
		"PackageGone": {
			reason: "A package deleted since we listed it isn't an error.",
			args: args{
				client: &test.MockClient{
					MockList: NewMockListPackagesFn(nil,
						[]v1.Provider{
							{ObjectMeta: metav1.ObjectMeta{Name: "provider-a", Finalizers: []string{Finalizer}}},
						},
						nil,
					),
					MockGet: NewMockGetObjectsFn(),
				},
			},
			want: want{},
		},
		"JoinsErrors": {
			reason: "We should try every package, and return every error we hit.",
			args: args{
				client: &test.MockClient{
					MockList: NewMockListPackagesFn(errList,
						nil,
						[]v1.Configuration{
							{ObjectMeta: metav1.ObjectMeta{Name: "configuration-a", Finalizers: []string{Finalizer}}},
							{ObjectMeta: metav1.ObjectMeta{Name: "configuration-b", Finalizers: []string{Finalizer}}},
						},
					),
					MockGet: NewMockGetObjectsFn(
						&v1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "configuration-a", Finalizers: []string{Finalizer}}},
						&v1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "configuration-b", Finalizers: []string{Finalizer}}},
					),
					MockUpdate: test.NewMockUpdateFn(errUpdate),
				},
			},
			want: want{
				err: errors.Join(
					errors.Wrap(errList, "cannot list packages"),
					errors.Wrap(errUpdate, "cannot remove finalizer from configuration-a"),
					errors.Wrap(errUpdate, "cannot remove finalizer from configuration-b"),
				),
				updated: []client.Object{
					&v1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "configuration-a", Finalizers: []string{}}},
					&v1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: "configuration-b", Finalizers: []string{}}},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &updateRecorder{Client: tc.args.client}

			err := RemoveFinalizers(context.Background(), c)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nRemoveFinalizers(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.updated, c.updated, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nRemoveFinalizers(...): -want updated, +got updated:\n%s", tc.reason, diff)
			}
		})
	}
}
