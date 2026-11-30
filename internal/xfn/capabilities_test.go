/*
Copyright 2025 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use
this file except in compliance with the License. You may obtain a copy of the
License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed
under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package xfn

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

func TestRevisionCapabilityChecker(t *testing.T) {
	noList := func(_ context.Context, _ client.ObjectList, _ ...client.ListOption) error {
		t.Fatal("List() must not be called by RevisionCapabilityChecker")
		return nil
	}

	getFromMap := func(items map[string]pkgv1.FunctionRevision) test.MockGetFn {
		return func(_ context.Context, key client.ObjectKey, obj client.Object) error {
			rev, ok := items[key.Name]
			if !ok {
				return kerrors.NewNotFound(schema.GroupResource{Group: pkgv1.Group, Resource: "functionrevisions"}, key.Name)
			}
			*obj.(*pkgv1.FunctionRevision) = *rev.DeepCopy()
			return nil
		}
	}

	type args struct {
		ctx  context.Context
		caps []string
		revs []string
	}

	type want struct {
		err error
	}

	cases := map[string]struct {
		reason string
		c      client.Reader
		args   args
		want   want
	}{
		"GetError": {
			reason: "We should return an error if we can't get a FunctionRevision",
			c: &test.MockClient{
				MockGet:  test.NewMockGetFn(errors.New("boom")),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1"},
				revs: []string{"test-fn-abc123"},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"NoRevisions": {
			reason: "We should return nil if the revision is not found",
			c: &test.MockClient{
				MockGet:  getFromMap(nil),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1"},
				revs: []string{"test-fn-abc123"},
			},
			want: want{
				err: nil,
			},
		},
		"EmptyRevsDoesNotQuery": {
			reason: "We should return nil without querying when no revisions are supplied",
			c: &test.MockClient{
				MockGet: func(_ context.Context, _ client.ObjectKey, _ client.Object) error {
					t.Fatal("Get() should not be called when revs is empty")
					return nil
				},
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1"},
			},
			want: want{
				err: nil,
			},
		},
		"NoActiveRevisions": {
			reason: "We should return nil if there are no active revisions",
			c: &test.MockClient{
				MockGet: getFromMap(map[string]pkgv1.FunctionRevision{
					"test-fn-abc123": {
						ObjectMeta: metav1.ObjectMeta{
							Name: "test-fn-abc123",
						},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								Package:      "example.org/test-fn:v1",
								DesiredState: pkgv1.PackageRevisionInactive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1", "cap2"},
							},
						},
					},
				}),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1"},
				revs: []string{"test-fn-abc123"},
			},
			want: want{
				err: nil,
			},
		},
		"NoMatchingPackages": {
			reason: "We should return nil if there are no matching revisions",
			c: &test.MockClient{
				MockGet: getFromMap(map[string]pkgv1.FunctionRevision{
					"different-fn-abc123": {
						ObjectMeta: metav1.ObjectMeta{
							Name: "different-fn-abc123",
						},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								Package:      "example.org/different-fn:v1",
								DesiredState: pkgv1.PackageRevisionActive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1", "cap2"},
							},
						},
					},
				}),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1"},
				revs: []string{"test-fn-abc123"},
			},
			want: want{
				err: nil,
			},
		},
		"HasAllCapabilities": {
			reason: "We should return nil if the function has all required capabilities",
			c: &test.MockClient{
				MockGet: getFromMap(map[string]pkgv1.FunctionRevision{
					"test-fn-abc123": {
						ObjectMeta: metav1.ObjectMeta{
							Name: "test-fn-abc123",
						},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								Package:      "example.org/test-fn:v1",
								DesiredState: pkgv1.PackageRevisionActive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1", "cap2", "cap3"},
							},
						},
					},
				}),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1", "cap2"},
				revs: []string{"test-fn-abc123"},
			},
			want: want{
				err: nil,
			},
		},
		"MissingCapabilities": {
			reason: "We should return an error if the function is missing required capabilities",
			c: &test.MockClient{
				MockGet: getFromMap(map[string]pkgv1.FunctionRevision{
					"test-fn-abc123": {
						ObjectMeta: metav1.ObjectMeta{
							Name: "test-fn-abc123",
						},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								Package:      "example.org/test-fn:v1",
								DesiredState: pkgv1.PackageRevisionActive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1"},
							},
						},
					},
				}),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1", "cap2", "cap3"},
				revs: []string{"test-fn-abc123"},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"MissingPackage": {
			reason: "We should check active revisions by name even without a package reference",
			c: &test.MockClient{
				MockGet: getFromMap(map[string]pkgv1.FunctionRevision{
					"test-fn-abc123": {
						ObjectMeta: metav1.ObjectMeta{
							Name: "test-fn-abc123",
						},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								// No package reference.
								DesiredState: pkgv1.PackageRevisionActive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1"},
							},
						},
					},
				}),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1"},
				revs: []string{"test-fn-abc123"},
			},
			want: want{
				err: nil,
			},
		},
		"MultiplePackages": {
			reason: "We should check capabilities for multiple packages",
			c: &test.MockClient{
				MockGet: getFromMap(map[string]pkgv1.FunctionRevision{
					"fn1-abc123": {
						ObjectMeta: metav1.ObjectMeta{
							Name: "fn1-abc123",
						},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								Package:      "example.org/fn1:v1",
								DesiredState: pkgv1.PackageRevisionActive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1", "cap2"},
							},
						},
					},
					"fn2-def456": {
						ObjectMeta: metav1.ObjectMeta{
							Name: "fn2-def456",
						},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								Package:      "example.org/fn2:v1",
								DesiredState: pkgv1.PackageRevisionActive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1", "cap3"},
							},
						},
					},
				}),
				MockList: noList,
			},
			args: args{
				ctx:  context.Background(),
				caps: []string{"cap1"},
				revs: []string{"fn1-abc123", "fn2-def456"},
			},
			want: want{
				err: nil,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &RevisionCapabilityChecker{
				client: tc.c,
			}

			err := c.CheckCapabilities(tc.args.ctx, tc.args.caps, tc.args.revs...)

			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nCheckCapabilities(...): -want error, +got error:\n%s", tc.reason, diff)
			}
		})
	}

	t.Run("DeduplicatesRevisionGets", func(t *testing.T) {
		gets := map[string]int{}
		c := &RevisionCapabilityChecker{
			client: &test.MockClient{
				MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
					gets[key.Name]++
					*obj.(*pkgv1.FunctionRevision) = pkgv1.FunctionRevision{
						ObjectMeta: metav1.ObjectMeta{Name: key.Name},
						Spec: pkgv1.FunctionRevisionSpec{
							PackageRevisionSpec: pkgv1.PackageRevisionSpec{
								DesiredState: pkgv1.PackageRevisionActive,
							},
						},
						Status: pkgv1.FunctionRevisionStatus{
							PackageRevisionStatus: pkgv1.PackageRevisionStatus{
								Capabilities: []string{"cap1"},
							},
						},
					}
					return nil
				},
				MockList: noList,
			},
		}

		if err := c.CheckCapabilities(context.Background(), []string{"cap1"}, "fn1", "fn2", "fn1", "fn2"); err != nil {
			t.Fatalf("CheckCapabilities(...): unexpected error: %v", err)
		}
		if diff := cmp.Diff(map[string]int{"fn1": 1, "fn2": 1}, gets); diff != "" {
			t.Errorf("Get() call counts per revision: -want, +got:\n%s", diff)
		}
	})
}
