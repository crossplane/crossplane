/*
Copyright 2020 The Crossplane Authors.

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

package revision

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/dag"
	dagfake "github.com/crossplane/crossplane/v2/internal/dag/fake"
)

var _ DependencyManager = &PackageDependencyManager{}

func TestResolve(t *testing.T) {
	errBoom := errors.New("boom")
	mockUpdateCallCount := 0

	type args struct {
		dep  *PackageDependencyManager
		meta pkgmetav1.Pkg
		pr   v1.PackageRevision
	}

	type want struct {
		err       error
		total     int
		installed int
		invalid   int
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"SuccessfulInactiveNothingToDo": {
			reason: "Should return no error if resolve is called for an inactive revision.",
			args: args{
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionInactive,
					},
				},
			},
			want: want{},
		},
		"ErrGetLock": {
			reason: "Should return error if we cannot get lock.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(errBoom),
					},
					log: logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Spec: v1.PackageRevisionSpec{
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetOrCreateLock),
			},
		},
		"ErrCreateLock": {
			reason: "Should return error if we cannot get or create lock.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet:    test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "")),
						MockCreate: test.NewMockCreateFn(errBoom),
					},
					log: logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Spec: v1.PackageRevisionSpec{
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetOrCreateLock),
			},
		},
		"ErrBuildDag": {
			reason: "Should return error if we cannot build DAG.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet:    test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "")),
						MockCreate: test.NewMockCreateFn(nil),
					},
					newDag: func() dag.DAG {
						return &dagfake.MockDag{
							MockInit: func(_ []dag.Node) ([]dag.Node, error) {
								return nil, errBoom
							},
						}
					},
					log: logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Spec: v1.PackageRevisionSpec{
						Package: "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
					},
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errInitDAG),
			},
		},
		"SuccessfulSelfExistNoDependencies": {
			reason: "Should not return error if self exists and has no dependencies.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							l.Packages = []v1beta1.LockPackage{
								{
									Name:    "config-nop-a-abc123",
									Source:  "xpkg.crossplane.io/hasheddan/config-nop-a",
									Version: "v0.0.1",
								},
							}
							return nil
						}),
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{},
		},
		"SuccessfulSelfExistWrongVersion": {
			reason: "Should update the lock if the revision is in it with the wrong version.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							l.Packages = []v1beta1.LockPackage{
								{
									Name:    "config-nop-a-abc123",
									Source:  "xpkg.crossplane.io/hasheddan/config-nop-a",
									Version: "v0.0.1",
								},
							}
							return nil
						}),
						MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							p := l.Packages[0]
							if p.Version != "v0.0.2" {
								return errors.Errorf("lock package updated to incorrect version %q", p.Version)
							}

							return nil
						}),
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.2",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{},
		},
		"ErrorSelfNotExistMissingDirectDependencies": {
			reason: "Should return error if self does not exist and missing direct dependencies.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(_ client.Object) error {
							return nil
						}),
						MockUpdate: test.NewMockUpdateFn(nil),
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Provider: new("not-here-1"),
								},
								{
									Provider: new("not-here-2"),
									Version:  ">= v2.0.0",
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total: 2,
				err:   errors.Errorf(errFmtMissingDependencies, `"not-here-1", "not-here-2" (>= v2.0.0)`),
			},
		},
		"ErrorSelfExistMissingDependencies": {
			reason: "Should return error if self exists and missing dependencies.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							l.Packages = []v1beta1.LockPackage{
								{
									Name:    "config-nop-a-abc123",
									Source:  "xpkg.crossplane.io/hasheddan/config-nop-a",
									Version: "v0.0.1",
									Dependencies: []v1beta1.Dependency{
										{
											Package: "not-here-1",
											Type:    ptr.To(v1beta1.ProviderPackageType),
										},
										{
											Package: "not-here-2",
											Type:    ptr.To(v1beta1.ConfigurationPackageType),
										},
									},
								},
								{
									Source: "not-here-1",
									Dependencies: []v1beta1.Dependency{
										{
											Package: "not-here-3",
											Type:    ptr.To(v1beta1.ProviderPackageType),
										},
									},
								},
							}
							return nil
						}),
						MockUpdate: test.NewMockUpdateFn(nil),
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Provider: new("not-here-1"),
								},
								{
									Provider: new("not-here-2"),
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total:     3,
				installed: 1,
				err:       errors.Errorf(errFmtMissingDependencies, `"not-here-2", "not-here-3"`),
			},
		},
		"ErrorSelfExistInvalidDependencies": {
			reason: "Should return error if self exists and dependencies have incompatible versions.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							l.Packages = []v1beta1.LockPackage{
								{
									Name:    "config-nop-a-abc123",
									Source:  "xpkg.crossplane.io/hasheddan/config-nop-a",
									Version: "v0.0.1",
									Dependencies: []v1beta1.Dependency{
										{
											Package: "not-here-1",
											Type:    ptr.To(v1beta1.ProviderPackageType),
										},
										{
											Package: "not-here-2",
											Type:    ptr.To(v1beta1.ConfigurationPackageType),
										},
									},
								},
								{
									Source:  "not-here-1",
									Version: "v0.0.1",
									Dependencies: []v1beta1.Dependency{
										{
											Package: "not-here-3",
											Type:    ptr.To(v1beta1.ProviderPackageType),
										},
									},
								},
								{
									Source:  "not-here-2",
									Version: "v0.0.1",
								},
								{
									Source:  "not-here-3",
									Version: "v0.0.1",
								},
							}
							return nil
						}),
						MockUpdate: test.NewMockUpdateFn(nil),
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Provider: new("not-here-1"),
									Version:  ">=v0.1.0",
								},
								{
									Provider: new("not-here-2"),
									Version:  ">=v0.1.0",
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total:     3,
				installed: 3,
				invalid:   2,
				err:       errors.Errorf(errFmtIncompatibleDependency, "existing package not-here-1@v0.0.1 is incompatible with constraint >=v0.1.0; existing package not-here-2@v0.0.1 is incompatible with constraint >=v0.1.0"),
			},
		},
		"SuccessfulSelfExistValidDependencies": {
			reason: "Should not return error if self exists, all dependencies exist and are valid.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							l.Packages = []v1beta1.LockPackage{
								{
									Name:    "config-nop-a-abc123",
									Source:  "xpkg.crossplane.io/hasheddan/config-nop-a",
									Version: "v0.0.1",
									Dependencies: []v1beta1.Dependency{
										{
											Package: "not-here-1",
											Type:    ptr.To(v1beta1.ProviderPackageType),
										},
										{
											Package: "not-here-2",
											Type:    ptr.To(v1beta1.ConfigurationPackageType),
										},
										{
											Package: "function-not-here-1",
											Type:    ptr.To(v1beta1.FunctionPackageType),
										},
									},
								},
								{
									Source:  "not-here-1",
									Version: "v0.20.0",
									Dependencies: []v1beta1.Dependency{
										{
											Package: "not-here-3",
											Type:    ptr.To(v1beta1.ProviderPackageType),
										},
									},
								},
								{
									Source:  "not-here-2",
									Version: "v0.100.1",
								},
								{
									Source:  "not-here-3",
									Version: "v0.20.0",
								},
								{
									Source:  "function-not-here-1",
									Version: "v0.1.0",
								},
							}
							return nil
						}),
						MockUpdate: test.NewMockUpdateFn(nil),
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Provider: new("not-here-1"),
									Version:  ">=v0.1.0",
								},
								{
									Provider: new("not-here-2"),
									Version:  ">=v0.1.0",
								},
								{
									Function: new("function-not-here-1"),
									Version:  ">=v0.1.0",
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total:     4,
				installed: 4,
				invalid:   0,
			},
		},
		"SuccessfulSelfExistOtherVersionMissingDependencies": {
			reason: "Should not return error if another installed version of self has missing dependencies that this version doesn't have.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							l.Packages = []v1beta1.LockPackage{
								{
									Name:    "config-nop-a-abc123",
									Source:  "xpkg.crossplane.io/hasheddan/config-nop-a",
									Version: "v0.0.1",
									Dependencies: []v1beta1.Dependency{
										{
											Package: "not-here-1",
											Type:    ptr.To(v1beta1.ProviderPackageType),
										},
									},
								},
								{
									Name:    "config-nop-a-def456",
									Source:  "xpkg.crossplane.io/hasheddan/config-nop-a",
									Version: "v0.0.2",
									Dependencies: []v1beta1.Dependency{
										{
											Package:     "here-1",
											Type:        ptr.To(v1beta1.ProviderPackageType),
											Constraints: ">=v0.1.0",
										},
									},
								},
								{
									Source:  "here-1",
									Version: "v0.1.0",
								},
							}
							return nil
						}),
						MockUpdate: test.NewMockUpdateFn(nil),
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Provider: new("here-1"),
									Version:  ">=v0.1.0",
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-def456",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.2",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total:     1,
				installed: 1,
			},
		},
		"SuccessfulLockPackageSourceMismatch": {
			reason: "Should not return error if source in packages does not match provider revision package.",
			args: args{
				dep: &PackageDependencyManager{
					client: &test.MockClient{
						MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
							l := obj.(*v1beta1.Lock)
							if mockUpdateCallCount < 1 {
								l.Packages = []v1beta1.LockPackage{
									{
										Name: "config-nop-a-abc123",
										// Source mistmatch provider revision package
										Source: "xpkg.crossplane.io/hasheddan/config-nop-b",
									},
								}
							} else {
								l.Packages = []v1beta1.LockPackage{}
							}
							return nil
						}),
						MockUpdate: func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error {
							mockUpdateCallCount++
							return nil
						},
					},
					newDag: dag.NewMapDag,
					log:    logging.NewNopLogger(),
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{},
		},
	}

	for name, tc := range cases {
		mockUpdateCallCount = 0

		t.Run(name, func(t *testing.T) {
			total, installed, invalid, err := tc.args.dep.Resolve(context.TODO(), tc.args.meta, tc.args.pr)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\np.Resolve(...): -want error, +got error:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.total, total); diff != "" {
				t.Errorf("\n%s\nTotal(...): -want, +got:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.installed, installed); diff != "" {
				t.Errorf("\n%s\nInstalled(...): -want, +got:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.invalid, invalid); diff != "" {
				t.Errorf("\n%s\nInvalid(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestResolveRelocation(t *testing.T) {
	type args struct {
		pkgType schema.GroupVersionKind
		initial []v1beta1.LockPackage
		meta    pkgmetav1.Pkg
		pr      v1.PackageRevision
	}

	type want struct {
		err       error
		total     int
		installed int
		invalid   int
		packages  []v1beta1.LockPackage
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ErrRelocatedSourceRemovedFromDAG": {
			reason: "Should rebuild the DAG after removing a relocated package entry so its old source is reported missing.",
			args: args{
				pkgType: v1.ConfigurationGroupVersionKind,
				initial: []v1beta1.LockPackage{
					{
						Name:       "config-nop-a-abc123",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-nop-b",
						Version:    "v0.0.1",
					},
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Configuration: new("xpkg.crossplane.io/hasheddan/config-nop-b"),
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total: 1,
				err:   errors.Errorf(errFmtMissingDependencies, `"xpkg.crossplane.io/hasheddan/config-nop-b"`),
				packages: []v1beta1.LockPackage{
					{
						Name:       "config-nop-a-abc123",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-nop-a",
						Version:    "v0.0.1",
						Dependencies: []v1beta1.Dependency{
							{
								Package:     "xpkg.crossplane.io/hasheddan/config-nop-b",
								Type:        new(v1beta1.ConfigurationPackageType),
								Constraints: "",
							},
						},
					},
				},
			},
		},
		"ErrRelocatedSourceVersionRemovedFromDAG": {
			reason: "Should drop the relocated revision's version from a shared source node when rebuilding the DAG.",
			args: args{
				pkgType: v1.ConfigurationGroupVersionKind,
				initial: []v1beta1.LockPackage{
					{
						Name:       "config-nop-a-abc123",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-nop-b",
						Version:    "v0.0.1",
					},
					{
						Name:       "config-nop-b-def456",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-nop-b",
						Version:    "v0.0.2",
					},
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Configuration: new("xpkg.crossplane.io/hasheddan/config-nop-b"),
									Version:       "=v0.0.1",
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total:     1,
				installed: 1,
				invalid:   1,
				err:       errors.Errorf(errFmtIncompatibleDependency, "existing package xpkg.crossplane.io/hasheddan/config-nop-b@v0.0.2 is incompatible with constraint =v0.0.1"),
				packages: []v1beta1.LockPackage{
					{
						Name:       "config-nop-b-def456",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-nop-b",
						Version:    "v0.0.2",
					},
					{
						Name:       "config-nop-a-abc123",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-nop-a",
						Version:    "v0.0.1",
						Dependencies: []v1beta1.Dependency{
							{
								Package:     "xpkg.crossplane.io/hasheddan/config-nop-b",
								Type:        new(v1beta1.ConfigurationPackageType),
								Constraints: "=v0.0.1",
							},
						},
					},
				},
			},
		},
		"SuccessfulRelocatedLegacyTypedEntry": {
			reason: "Should replace a legacy type-only lock entry when the same package revision relocates to a new source.",
			args: args{
				pkgType: v1.ConfigurationGroupVersionKind,
				initial: []v1beta1.LockPackage{
					{
						Name:    "config-nop-a-abc123",
						Type:    new(v1beta1.ConfigurationPackageType),
						Source:  "xpkg.crossplane.io/hasheddan/config-nop-b",
						Version: "v0.0.1",
					},
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Name: "config-nop-a-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-nop-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				packages: []v1beta1.LockPackage{
					{
						Name:         "config-nop-a-abc123",
						APIVersion:   new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:         new(v1.ConfigurationGroupVersionKind.Kind),
						Source:       "xpkg.crossplane.io/hasheddan/config-nop-a",
						Version:      "v0.0.1",
						Dependencies: []v1beta1.Dependency{},
					},
				},
			},
		},
		"ErrRelocatedSameNameDifferentKindPreservesOtherKind": {
			reason: "Should remove only the matching kind when another package kind shares the same revision name.",
			args: args{
				pkgType: v1.ConfigurationGroupVersionKind,
				initial: []v1beta1.LockPackage{
					{
						Name:       "pkg-abc123",
						APIVersion: new(v1.ProviderGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ProviderGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/provider-a",
						Version:    "v0.0.1",
					},
					{
						Name:       "pkg-abc123",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-old",
						Version:    "v0.0.1",
					},
				},
				meta: &pkgmetav1.Configuration{
					Spec: pkgmetav1.ConfigurationSpec{
						MetaSpec: pkgmetav1.MetaSpec{
							DependsOn: []pkgmetav1.Dependency{
								{
									Configuration: new("xpkg.crossplane.io/hasheddan/config-old"),
								},
							},
						},
					},
				},
				pr: &v1.ConfigurationRevision{
					Name: "pkg-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-new:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				total: 1,
				err:   errors.Errorf(errFmtMissingDependencies, `"xpkg.crossplane.io/hasheddan/config-old"`),
				packages: []v1beta1.LockPackage{
					{
						Name:       "pkg-abc123",
						APIVersion: new(v1.ProviderGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ProviderGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/provider-a",
						Version:    "v0.0.1",
					},
					{
						Name:       "pkg-abc123",
						APIVersion: new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ConfigurationGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/config-new",
						Version:    "v0.0.1",
						Dependencies: []v1beta1.Dependency{
							{
								Package:     "xpkg.crossplane.io/hasheddan/config-old",
								Type:        new(v1beta1.ConfigurationPackageType),
								Constraints: "",
							},
						},
					},
				},
			},
		},
		"SuccessfulSameNameDifferentKindNotRemoved": {
			reason: "Should not remove or overwrite a different package kind sharing the same revision name.",
			args: args{
				pkgType: v1.ConfigurationGroupVersionKind,
				initial: []v1beta1.LockPackage{
					{
						Name:       "pkg-abc123",
						APIVersion: new(v1.ProviderGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ProviderGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/provider-a",
						Version:    "v0.0.1",
					},
				},
				meta: &pkgmetav1.Configuration{},
				pr: &v1.ConfigurationRevision{
					Name: "pkg-abc123",
					Spec: v1.PackageRevisionSpec{
						Package:      "xpkg.crossplane.io/hasheddan/config-a:v0.0.1",
						DesiredState: v1.PackageRevisionActive,
					},
				},
			},
			want: want{
				packages: []v1beta1.LockPackage{
					{
						Name:       "pkg-abc123",
						APIVersion: new(v1.ProviderGroupVersionKind.GroupVersion().String()),
						Kind:       new(v1.ProviderGroupVersionKind.Kind),
						Source:     "xpkg.crossplane.io/hasheddan/provider-a",
						Version:    "v0.0.1",
					},
					{
						Name:         "pkg-abc123",
						APIVersion:   new(v1.ConfigurationGroupVersionKind.GroupVersion().String()),
						Kind:         new(v1.ConfigurationGroupVersionKind.Kind),
						Source:       "xpkg.crossplane.io/hasheddan/config-a",
						Version:      "v0.0.1",
						Dependencies: []v1beta1.Dependency{},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stored := &v1beta1.Lock{Packages: append([]v1beta1.LockPackage(nil), tc.args.initial...)}
			c := &test.MockClient{
				MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
					stored.DeepCopyInto(obj.(*v1beta1.Lock))
					return nil
				},
				MockUpdate: func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
					obj.(*v1beta1.Lock).DeepCopyInto(stored)
					return nil
				},
			}

			dep := NewPackageDependencyManager(c, dag.NewMapDag, tc.args.pkgType, logging.NewNopLogger())
			total, installed, invalid, err := dep.Resolve(context.TODO(), tc.args.meta, tc.args.pr)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\np.Resolve(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.total, total); diff != "" {
				t.Errorf("\n%s\nTotal(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.installed, installed); diff != "" {
				t.Errorf("\n%s\nInstalled(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.invalid, invalid); diff != "" {
				t.Errorf("\n%s\nInvalid(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.packages, stored.Packages); diff != "" {
				t.Errorf("\n%s\nLock.Packages: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
