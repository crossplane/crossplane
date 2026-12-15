/*
Copyright 2025 The Crossplane Authors.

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

package usage

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	legacy "github.com/crossplane/crossplane/apis/v2/apiextensions/v1beta1"
	"github.com/crossplane/crossplane/apis/v2/protection/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/protection"
)

type IndexFieldFn func(ctx context.Context, obj client.Object, field string, extractValue client.IndexerFunc) error

func (fn IndexFieldFn) IndexField(ctx context.Context, obj client.Object, field string, extractValue client.IndexerFunc) error {
	return fn(ctx, obj, field, extractValue)
}

func TestFindUsageOf(t *testing.T) {
	type params struct {
		r  client.Reader
		fi client.FieldIndexer
	}

	type args struct {
		ctx context.Context
		o   Object
	}

	type want struct {
		u   []protection.Usage
		err error
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"ListUsageError": {
			reason: "We should return an error if we can't list protection.crossplane.io Usages.",
			params: params{
				r: &test.MockClient{
					MockList: test.NewMockListFn(nil, func(obj client.ObjectList) error {
						if _, ok := obj.(*v1beta1.UsageList); ok {
							return errors.New("boom")
						}
						return nil
					}),
				},
				fi: IndexFieldFn(func(_ context.Context, _ client.Object, _ string, _ client.IndexerFunc) error {
					return nil
				}),
			},
			args: args{
				o: &unstructured.Unstructured{},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"ListClusterUsageError": {
			reason: "We should return an error if we can't list protection.crossplane.io ClusterUsages.",
			params: params{
				r: &test.MockClient{
					MockList: test.NewMockListFn(nil, func(obj client.ObjectList) error {
						if _, ok := obj.(*v1beta1.ClusterUsageList); ok {
							return errors.New("boom")
						}
						return nil
					}),
				},
				fi: IndexFieldFn(func(_ context.Context, _ client.Object, _ string, _ client.IndexerFunc) error {
					return nil
				}),
			},
			args: args{
				o: &unstructured.Unstructured{},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"ListLegacyUsageError": {
			reason: "We should return an error if we can't list apiextensions.crossplane.io Usages.",
			params: params{
				r: &test.MockClient{
					MockList: test.NewMockListFn(nil, func(obj client.ObjectList) error {
						if _, ok := obj.(*legacy.UsageList); ok { //nolint:staticcheck // Deprecated but still supported.
							return errors.New("boom")
						}
						return nil
					}),
				},
				fi: IndexFieldFn(func(_ context.Context, _ client.Object, _ string, _ client.IndexerFunc) error {
					return nil
				}),
			},
			args: args{
				o: &unstructured.Unstructured{},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"Success": {
			reason: "We should return any type of usages we found.",
			params: params{
				r: &test.MockClient{
					MockList: test.NewMockListFn(nil, func(obj client.ObjectList) error {
						switch l := obj.(type) {
						case *v1beta1.UsageList:
							l.Items = []v1beta1.Usage{{ObjectMeta: metav1.ObjectMeta{Name: "usage"}}}
						case *v1beta1.ClusterUsageList:
							l.Items = []v1beta1.ClusterUsage{{ObjectMeta: metav1.ObjectMeta{Name: "cluster-usage"}}}
						case *legacy.UsageList: //nolint:staticcheck // Deprecated but still supported.
							l.Items = []legacy.Usage{{ObjectMeta: metav1.ObjectMeta{Name: "legacy-usage"}}} //nolint:staticcheck // See above.
						default:
							return errors.New("shouldn't happen")
						}
						return nil
					}),
				},
				fi: IndexFieldFn(func(_ context.Context, _ client.Object, _ string, _ client.IndexerFunc) error {
					return nil
				}),
			},
			args: args{
				o: &unstructured.Unstructured{},
			},
			want: want{
				u: []protection.Usage{
					&protection.InternalUsage{
						Usage: v1beta1.Usage{ObjectMeta: metav1.ObjectMeta{Name: "usage"}},
					},
					&protection.InternalClusterUsage{
						ClusterUsage: v1beta1.ClusterUsage{ObjectMeta: metav1.ObjectMeta{Name: "cluster-usage"}},
					},
					&protection.InternalLegacyUsage{
						Usage: legacy.Usage{ObjectMeta: metav1.ObjectMeta{Name: "legacy-usage"}}, //nolint:staticcheck // Deprecated but still supported.
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, err := NewFinder(tc.params.r, tc.params.fi)
			if err != nil {
				t.Fatal(err)
			}

			u, err := f.FindUsageOf(tc.args.ctx, tc.args.o)
			if diff := cmp.Diff(tc.want.u, u); diff != "" {
				t.Errorf("%s\nf.FindUsageOf(...): -want u, +got u:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("%s\nf.FindUsageOf(...): -want err, +got err:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestIndexUsage(t *testing.T) {
	// A namespaced Usage that protects a cluster-scoped resource must be
	// findable by the empty namespace the webhook queries with on DELETE.
	// Otherwise the Usage is silently ineffective: the in-use label is set,
	// but the deletion is allowed. See crossplane/crossplane#7249.
	var index client.IndexerFunc
	fi := IndexFieldFn(func(_ context.Context, obj client.Object, _ string, extractValue client.IndexerFunc) error {
		if _, ok := obj.(*v1beta1.Usage); ok {
			index = extractValue
		}
		return nil
	})

	if _, err := NewFinder(&test.MockClient{}, fi); err != nil {
		t.Fatal(err)
	}
	if index == nil {
		t.Fatal("expected an index function for Usages")
	}

	type args struct {
		namespace *string
	}

	type want struct {
		keys []string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NamespaceOmitted": {
			reason: "With no namespace, the referent may be cluster-scoped, so the Usage must be indexed under both its own namespace and the empty namespace.",
			args:   args{},
			want:   want{keys: []string{"example.org/ClusterKind/bar/foo", "example.org/ClusterKind/bar/"}},
		},
		"NamespaceEmpty": {
			reason: "An explicitly empty namespace already resolves to the cluster-scoped key, so no extra key is needed.",
			args:   args{namespace: ptr.To("")},
			want:   want{keys: []string{"example.org/ClusterKind/bar/"}},
		},
		"NamespaceExplicit": {
			reason: "An explicit namespace identifies a namespaced referent, so only that key is indexed.",
			args:   args{namespace: ptr.To("other")},
			want:   want{keys: []string{"example.org/ClusterKind/bar/other"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			u := &v1beta1.Usage{
				ObjectMeta: metav1.ObjectMeta{Name: "usage", Namespace: "foo"},
			}
			u.Spec.Of = v1beta1.NamespacedResource{
				APIVersion: "example.org/v1",
				Kind:       "ClusterKind",
				ResourceRef: &v1beta1.NamespacedResourceRef{
					Name:      "bar",
					Namespace: tc.args.namespace,
				},
			}

			if diff := cmp.Diff(tc.want.keys, index(u)); diff != "" {
				t.Errorf("%s\nindex(usage): -want keys, +got keys:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestIndexVal(t *testing.T) {
	type args struct {
		apiVersion string
		kind       string
		name       string
		namespace  string
	}

	type want struct {
		key string
	}

	// The two cases below are distinct resources whose group and name place the
	// '.' boundary differently. With a '.'-joined key they collapse to the same
	// value, which makes the usage finder associate one resource with the
	// other's Usages. The '/' separator keeps them distinct.
	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"GroupContainsDot": {
			reason: "A '.' in the API group should not bleed into the following key segments.",
			args:   args{apiVersion: "example.org/v1", kind: "Foo", name: "bar", namespace: "x"},
			want:   want{key: "example.org/Foo/bar/x"},
		},
		"NameContainsDot": {
			reason: "A '.' in the name should not collide with a group that contains a '.'.",
			args:   args{apiVersion: "example/v1", kind: "org", name: "Foo.bar", namespace: "x"},
			want:   want{key: "example/org/Foo.bar/x"},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := indexVal(tc.args.apiVersion, tc.args.kind, tc.args.name, tc.args.namespace)
			if diff := cmp.Diff(tc.want.key, got); diff != "" {
				t.Errorf("%s\nindexVal(...): -want key, +got key:\n%s", tc.reason, diff)
			}
		})
	}
}
