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

package revision

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	verfake "github.com/crossplane/crossplane-runtime/v2/pkg/version/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	apiextensionsv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
)

var errBoom = errors.New("boom")

const (
	digest      = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	otherDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

var deleted = metav1.NewTime(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC))

// A writeRecorder records the objects a client updates, and the objects whose
// status it updates.
type writeRecorder struct {
	client.Client

	updated       []client.Object
	statusUpdated []client.Object
}

func (r *writeRecorder) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	o, _ := obj.DeepCopyObject().(client.Object)
	r.updated = append(r.updated, o)
	return r.Client.Update(ctx, obj, opts...)
}

func (r *writeRecorder) Status() client.SubResourceWriter {
	return &statusRecorder{SubResourceWriter: r.Client.Status(), r: r}
}

type statusRecorder struct {
	client.SubResourceWriter

	r *writeRecorder
}

func (s *statusRecorder) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	o, _ := obj.DeepCopyObject().(client.Object)
	s.r.statusUpdated = append(s.r.statusUpdated, o)
	return s.SubResourceWriter.Update(ctx, obj, opts...)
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
			// The reconciler reads kinds the scheme knows as typed objects.
			if u, ok := o.(*unstructured.Unstructured); ok {
				if u.GroupVersionKind() != obj.GetObjectKind().GroupVersionKind() {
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

// NewFetchFn returns a FetcherFn that returns the supplied package when asked
// for the supplied reference, and an error when asked for any other.
func NewFetchFn(ref string, pkg *content.Package) FetcherFn {
	return func(_ context.Context, got string, _ ...string) (*content.Package, error) {
		if got != ref {
			return nil, errors.Errorf("fetched %s, not %s", got, ref)
		}
		return pkg, nil
	}
}

// pinned locks revision rev-1 of provider-a and of configuration-a to the
// digest.
var pinned = v1alpha1.LockRevision{
	ObjectMeta: metav1.ObjectMeta{Name: "lock-1"},
	Spec: v1alpha1.LockRevisionSpec{Revision: 1, Packages: []v1alpha1.LockedPackage{
		{Kind: v1.ProviderKind, Name: "provider-a", Revision: "rev-1", Digest: digest},
		{Kind: v1.ConfigurationKind, Name: "configuration-a", Revision: "rev-1", Digest: digest},
	}},
}

// NewMockListLockRevisionsFn returns a MockListFn that lists the supplied
// LockRevisions.
func NewMockListLockRevisionsFn(lrs ...v1alpha1.LockRevision) test.MockListFn {
	return func(_ context.Context, l client.ObjectList, _ ...client.ListOption) error {
		lrl, ok := l.(*v1alpha1.LockRevisionList)
		if !ok {
			return errors.Errorf("unexpected list %T", l)
		}
		lrl.Items = lrs
		return nil
	}
}

func newProviderRevision() v1.PackageRevision { return &v1.ProviderRevision{} }

func newConfigurationRevision() v1.PackageRevision { return &v1.ConfigurationRevision{} }

func TestReconcile(t *testing.T) {
	type params struct {
		newRev    func() v1.PackageRevision
		client    *test.MockClient
		fetcher   Fetcher
		versioner *verfake.MockVersioner
	}
	type want struct {
		result        reconcile.Result
		err           error
		updated       []client.Object
		statusUpdated []client.Object
	}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"RevisionNotFound": {
			reason: "A revision that no longer exists needs nothing.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(),
				},
			},
			want: want{},
		},
		"GetRevisionError": {
			reason: "We should return an error if we can't get the revision.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"Paused": {
			reason: "A paused revision needs nothing.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{meta.AnnotationKeyReconciliationPaused: "true"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
				},
			},
			want: want{},
		},
		"Deleted": {
			reason: "A deleted revision needs nothing.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:              "rev-1",
							DeletionTimestamp: &deleted,
							Finalizers:        []string{"someone"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
				},
			},
			want: want{},
		},
		"WaitForDigest": {
			reason: "A revision of a tag no LockRevision pins to a digest should wait, without fetching the tag. A digest annotation doesn't pin it, because anyone who can update the revision can change it.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockList: NewMockListLockRevisionsFn(),
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1", Annotations: map[string]string{v1alpha1.AnnotationDigest: digest}},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: FetcherFn(func(_ context.Context, _ string, _ ...string) (*content.Package, error) {
					return nil, errBoom
				}),
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1", Annotations: map[string]string{v1alpha1.AnnotationDigest: digest}},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnknownHealth().WithMessage("Waiting for a LockRevision to pin the revision to a digest"),
							}},
						}},
					},
				},
			},
		},
		"ListLockRevisionsError": {
			reason: "We should return an error if we can't list the LockRevisions that pin the revision to a digest.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockList: test.NewMockListFn(errBoom),
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage("cannot list LockRevisions: boom"),
							}},
						}},
					},
				},
			},
		},
		"InvalidPackage": {
			reason: "A revision whose package reference can't be parsed is unhealthy, and we should return the error.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "NOT A REFERENCE",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "NOT A REFERENCE",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage(`cannot parse package reference "NOT A REFERENCE": could not parse reference: NOT A REFERENCE`),
							}},
						}},
					},
				},
			},
		},
		"FetchError": {
			reason: "A revision whose package can't be fetched is unhealthy, and we should return the error so we retry.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: FetcherFn(func(_ context.Context, _ string, _ ...string) (*content.Package, error) {
					return nil, errBoom
				}),
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage("cannot fetch xpkg.example.io/org/provider-a@" + digest + ": boom"),
							}},
						}},
					},
				},
			},
		},
		"PropagatePackageMetadata": {
			reason: "We should add the package's labels and annotations to the revision, except one that would change the digest planning pinned. Updating the revision reconciles it again.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta: &pkgmetav1.Provider{ObjectMeta: metav1.ObjectMeta{
						Labels:      map[string]string{"pkg.crossplane.io/provider-family": "family-a"},
						Annotations: map[string]string{"example.org/docs": "https://example.org", v1alpha1.AnnotationDigest: otherDigest},
					}},
				}),
			},
			want: want{
				updated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name: "rev-1",
							Labels: map[string]string{
								v1.LabelParentPackage:               "provider-a",
								"pkg.crossplane.io/provider-family": "family-a",
							},
							Annotations: map[string]string{
								v1alpha1.AnnotationDigest: digest,
								"example.org/docs":        "https://example.org",
							},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"PropagatePackageMetadataError": {
			reason: "We should return an error if we can't add the package's labels and annotations to the revision.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockUpdate: test.NewMockUpdateFn(errBoom),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta: &pkgmetav1.Provider{ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{"pkg.crossplane.io/provider-family": "family-a"},
					}},
				}),
			},
			want: want{
				err: cmpopts.AnyError,
				updated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Labels:      map[string]string{"pkg.crossplane.io/provider-family": "family-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"Healthy": {
			reason: "An active revision whose package was fetched at its digest, satisfies Crossplane's version, and whose objects exist should be healthy. Its status should record what the package declares, and where it came from.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								Labels:      map[string]string{"pkg.crossplane.io/provider-family": "family-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState:       v1.PackageRevisionActive,
								Package:            "xpkg.example.io/org/provider-a:v1.0.0",
								PackagePullSecrets: []corev1.LocalObjectReference{{Name: "pull-secret"}},
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								AppliedImageConfigRefs: []v1.ImageConfigRef{
									{Name: "old-rewrite", Reason: v1.ImageConfigReasonRewrite},
									{Name: "runtime", Reason: v1.ImageConfigReasonRuntime},
									{Name: "old-verify", Reason: v1.ImageConfigReasonVerify},
								},
								ObjectRefs: []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "stale.example.org"}},
							}},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.k8s.io/v1",
							"kind":       "CustomResourceDefinition",
							"metadata":   map[string]any{"name": "things.example.org"},
						}},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{Name: "things.example.org"},
							Status: extv1.CustomResourceDefinitionStatus{Conditions: []extv1.CustomResourceDefinitionCondition{
								{Type: extv1.Established, Status: extv1.ConditionTrue},
							}},
						},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:              digest,
					ResolvedSource:      "mirror.example.io/org/provider-a",
					AppliedImageConfigs: []xpkg.ImageConfig{{Name: "mirror", Reason: xpkg.ImageConfigReasonRewrite}},
					Meta: &pkgmetav1.Provider{
						ObjectMeta: metav1.ObjectMeta{
							Labels: map[string]string{"pkg.crossplane.io/provider-family": "family-a"},
						},
						Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
							Crossplane:   &pkgmetav1.CrossplaneConstraints{Version: ">=v2.0.0"},
							Capabilities: []string{pkgmetav1.ProviderCapabilitySafeStart},
						}},
					},
					Objects: []*unstructured.Unstructured{
						{Object: map[string]any{
							"apiVersion": "apiextensions.k8s.io/v1",
							"kind":       "CustomResourceDefinition",
							"metadata":   map[string]any{"name": "things.example.org"},
						}},
					},
				}),
				versioner: &verfake.MockVersioner{
					MockInConstraints: verfake.NewMockInConstraintsFn(true, nil),
				},
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Labels:      map[string]string{"pkg.crossplane.io/provider-family": "family-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState:       v1.PackageRevisionActive,
							Package:            "xpkg.example.io/org/provider-a:v1.0.0",
							PackagePullSecrets: []corev1.LocalObjectReference{{Name: "pull-secret"}},
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RevisionHealthy()}},
							ResolvedPackage:   "mirror.example.io/org/provider-a:v1.0.0",
							AppliedImageConfigRefs: []v1.ImageConfigRef{
								{Name: "mirror", Reason: v1.ImageConfigReasonRewrite},
								{Name: "runtime", Reason: v1.ImageConfigReasonRuntime},
							},
							Capabilities: []string{pkgmetav1.ProviderCapabilitySafeStart},
							ObjectRefs:   []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					},
				},
			},
		},
		"DigestPinnedByPackage": {
			reason: "A revision no LockRevision locks, whose package reference pins a digest, installs that digest. Its resolved package is at that digest.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockList: NewMockListLockRevisionsFn(),
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a@" + digest,
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta:           &pkgmetav1.Provider{},
				}),
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a@" + digest,
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RevisionHealthy()}},
							ResolvedPackage:   "xpkg.example.io/org/provider-a@" + digest,
						}},
					},
				},
			},
		},
		"PackageCannotChangeDigest": {
			reason: "A package annotation that would change the digest planning pinned shouldn't be propagated, so the revision needs no update.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta: &pkgmetav1.Provider{ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{v1alpha1.AnnotationDigest: otherDigest},
					}},
				}),
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RevisionHealthy()}},
							ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"CrossplaneConstraintUnsatisfied": {
			reason: "A revision whose package doesn't support this version of Crossplane is unhealthy.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta: &pkgmetav1.Provider{Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
						Crossplane: &pkgmetav1.CrossplaneConstraints{Version: ">=v3.0.0"},
					}}},
				}),
				versioner: &verfake.MockVersioner{
					MockInConstraints:    verfake.NewMockInConstraintsFn(false, nil),
					MockGetVersionString: verfake.NewMockGetVersionStringFn("v2.0.0"),
				},
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage("Crossplane v2.0.0 doesn't satisfy the package's constraint >=v3.0.0"),
							}},
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"CrossplaneConstraintInvalid": {
			reason: "A revision whose package's Crossplane constraint can't be checked is unhealthy, and we should return the error.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta: &pkgmetav1.Provider{Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
						Crossplane: &pkgmetav1.CrossplaneConstraints{Version: "nonsense"},
					}}},
				}),
				versioner: &verfake.MockVersioner{
					MockInConstraints:    verfake.NewMockInConstraintsFn(true, errBoom),
					MockGetVersionString: verfake.NewMockGetVersionStringFn("v2.0.0"),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage("cannot check the package's Crossplane version constraint nonsense: boom"),
							}},
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"CrossplaneConstraintIgnored": {
			reason: "A revision that ignores Crossplane constraints is healthy even if its package doesn't support this version of Crossplane.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package:                     "xpkg.example.io/org/provider-a:v1.0.0",
							IgnoreCrossplaneConstraints: new(true),
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta: &pkgmetav1.Provider{Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
						Crossplane: &pkgmetav1.CrossplaneConstraints{Version: ">=v3.0.0"},
					}}},
				}),
				versioner: &verfake.MockVersioner{
					MockInConstraints:    verfake.NewMockInConstraintsFn(false, nil),
					MockGetVersionString: verfake.NewMockGetVersionStringFn("v2.0.0"),
				},
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package:                     "xpkg.example.io/org/provider-a:v1.0.0",
							IgnoreCrossplaneConstraints: new(true),
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RevisionHealthy()}},
							ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"InactiveDoesNotCheckObjects": {
			reason: "An inactive revision doesn't install its objects, so it's healthy even if they don't exist.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta:           &pkgmetav1.Provider{},
					Objects: []*unstructured.Unstructured{
						{Object: map[string]any{
							"apiVersion": "apiextensions.k8s.io/v1",
							"kind":       "CustomResourceDefinition",
							"metadata":   map[string]any{"name": "things.example.org"},
						}},
					},
				}),
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RevisionHealthy()}},
							ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
							ObjectRefs:        []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					},
				},
			},
		},
		"ObjectsMissing": {
			reason: "An active revision is unhealthy while objects it installs don't exist, or define APIs that aren't established. This includes objects of kinds the scheme doesn't know. Webhook configurations are renamed, so they're not checked. Nor is the API of an inactive MRD.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "example.org/v1",
							"kind":       "Widget",
							"metadata":   map[string]any{"name": "present"},
						}},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{Name: "unestablished.example.org"},
							Status: extv1.CustomResourceDefinitionStatus{Conditions: []extv1.CustomResourceDefinitionCondition{
								{Type: extv1.Established, Status: extv1.ConditionFalse},
							}},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1alpha1",
							"kind":       "ManagedResourceDefinition",
							"metadata":   map[string]any{"name": "active.example.org"},
							"spec":       map[string]any{"state": "Active"},
						}},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1alpha1",
							"kind":       "ManagedResourceDefinition",
							"metadata":   map[string]any{"name": "inactive.example.org"},
							"spec":       map[string]any{"state": "Inactive"},
						}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta:           &pkgmetav1.Provider{},
					Objects: []*unstructured.Unstructured{
						{Object: map[string]any{
							"apiVersion": "apiextensions.k8s.io/v1",
							"kind":       "CustomResourceDefinition",
							"metadata":   map[string]any{"name": "missing.example.org"},
						}},
						{Object: map[string]any{
							"apiVersion": "apiextensions.k8s.io/v1",
							"kind":       "CustomResourceDefinition",
							"metadata":   map[string]any{"name": "unestablished.example.org"},
						}},
						{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1alpha1",
							"kind":       "ManagedResourceDefinition",
							"metadata":   map[string]any{"name": "active.example.org"},
						}},
						{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1alpha1",
							"kind":       "ManagedResourceDefinition",
							"metadata":   map[string]any{"name": "inactive.example.org"},
						}},
						{Object: map[string]any{
							"apiVersion": "example.org/v1",
							"kind":       "Widget",
							"metadata":   map[string]any{"name": "present"},
						}},
						{Object: map[string]any{
							"apiVersion": "example.org/v1",
							"kind":       "Widget",
							"metadata":   map[string]any{"name": "missing"},
						}},
						{Object: map[string]any{
							"apiVersion": "admissionregistration.k8s.io/v1",
							"kind":       "ValidatingWebhookConfiguration",
							"metadata":   map[string]any{"name": "renamed"},
						}},
						{Object: map[string]any{
							"apiVersion": "admissionregistration.k8s.io/v1",
							"kind":       "MutatingWebhookConfiguration",
							"metadata":   map[string]any{"name": "renamed"},
						}},
					},
				}),
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage("CustomResourceDefinition missing.example.org doesn't exist; the API unestablished.example.org isn't established; the API active.example.org isn't established; Widget missing doesn't exist"),
							}},
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							ObjectRefs: []xpv2.TypedReference{
								{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "missing.example.org"},
								{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "unestablished.example.org"},
								{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "active.example.org"},
								{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "inactive.example.org"},
								{APIVersion: "example.org/v1", Kind: "Widget", Name: "present"},
								{APIVersion: "example.org/v1", Kind: "Widget", Name: "missing"},
								{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration", Name: "renamed"},
								{APIVersion: "admissionregistration.k8s.io/v1", Kind: "MutatingWebhookConfiguration", Name: "renamed"},
							},
						}},
					},
				},
			},
		},
		"NonSchemaObjectExists": {
			reason: "An object that doesn't define an API only needs to exist.",
			params: params{
				newRev: newConfigurationRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ConfigurationRevision{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/configuration-a:v1.0.0",
							},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1",
							"kind":       "Composition",
							"metadata":   map[string]any{"name": "a-composition"},
						}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/configuration-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/configuration-a",
					Meta:           &pkgmetav1.Configuration{},
					Objects: []*unstructured.Unstructured{
						{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1",
							"kind":       "Composition",
							"metadata":   map[string]any{"name": "a-composition"},
						}},
					},
				}),
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ConfigurationRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/configuration-a:v1.0.0",
						},
						Status: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RevisionHealthy()}},
							ResolvedPackage:   "xpkg.example.io/org/configuration-a:v1.0.0",
							ObjectRefs:        []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1", Kind: "Composition", Name: "a-composition"}},
						},
					},
				},
			},
		},
		"XRDClaimNotEstablished": {
			reason: "An active revision is unhealthy while the API server hasn't established the claim CRD an XRD it installs defines.",
			params: params{
				newRev: newConfigurationRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ConfigurationRevision{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/configuration-a:v1.0.0",
							},
						},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1",
							"kind":       "CompositeResourceDefinition",
							"metadata":   map[string]any{"name": "xnops.example.org"},
						}},
						&extv1.CustomResourceDefinition{
							ObjectMeta: metav1.ObjectMeta{Name: "xnops.example.org"},
							Status: extv1.CustomResourceDefinitionStatus{Conditions: []extv1.CustomResourceDefinitionCondition{
								{Type: extv1.Established, Status: extv1.ConditionTrue},
							}},
						},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/configuration-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/configuration-a",
					Meta:           &pkgmetav1.Configuration{},
					Objects: []*unstructured.Unstructured{
						{Object: map[string]any{
							"apiVersion": "apiextensions.crossplane.io/v1",
							"kind":       "CompositeResourceDefinition",
							"metadata":   map[string]any{"name": "xnops.example.org"},
							"spec": map[string]any{
								"group":      "example.org",
								"claimNames": map[string]any{"kind": "Nop", "plural": "nops"},
							},
						}},
					},
				}),
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ConfigurationRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/configuration-a:v1.0.0",
						},
						Status: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage("the API nops.example.org isn't established"),
							}},
							ResolvedPackage: "xpkg.example.io/org/configuration-a:v1.0.0",
							ObjectRefs:      []xpv2.TypedReference{{APIVersion: "apiextensions.crossplane.io/v1", Kind: "CompositeResourceDefinition", Name: "xnops.example.org"}},
						},
					},
				},
			},
		},
		"GetObjectError": {
			reason: "We should return an error if we can't tell whether an object the revision installs exists.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if _, ok := obj.(*extv1.CustomResourceDefinition); ok {
							return errBoom
						}
						return NewMockGetObjectsFn(&v1.ProviderRevision{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						})(ctx, key, obj)
					},
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				fetcher: NewFetchFn("xpkg.example.io/org/provider-a@"+digest, &content.Package{
					Digest:         digest,
					ResolvedSource: "xpkg.example.io/org/provider-a",
					Meta:           &pkgmetav1.Provider{},
					Objects: []*unstructured.Unstructured{
						{Object: map[string]any{
							"apiVersion": "apiextensions.k8s.io/v1",
							"kind":       "CustomResourceDefinition",
							"metadata":   map[string]any{"name": "things.example.org"},
						}},
					},
				}),
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnhealthy().WithMessage("cannot check the objects the package installs: cannot get CustomResourceDefinition things.example.org: boom"),
							}},
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							ObjectRefs:      []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "things.example.org"}},
						}},
					},
				},
			},
		},
		"StatusUpdateError": {
			reason: "We should return an error if we can't update the revision's status.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockList: NewMockListLockRevisionsFn(),
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							Package: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RevisionUnknownHealth().WithMessage("Waiting for a LockRevision to pin the revision to a digest"),
							}},
						}},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &writeRecorder{Client: tc.params.client}
			if tc.params.client.MockScheme == nil {
				tc.params.client.MockScheme = test.NewMockSchemeFn(newScheme(t))
			}
			// Unless a case says otherwise, a LockRevision pins revision rev-1
			// to the digest.
			if tc.params.client.MockList == nil {
				tc.params.client.MockList = NewMockListLockRevisionsFn(pinned)
			}
			r := NewReconciler(c, tc.params.fetcher, tc.params.newRev, WithVersioner(tc.params.versioner))

			got, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "rev-1"}})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.result, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got result:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.updated, c.updated, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want updated, +got updated:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.statusUpdated, c.statusUpdated, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want status updated, +got status updated:\n%s", tc.reason, diff)
			}
		})
	}
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{extv1.AddToScheme, extv1alpha1.AddToScheme, apiextensionsv1.AddToScheme, v1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}
