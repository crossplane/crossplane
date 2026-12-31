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

package usage

import (
	"context"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"

	legacy "github.com/crossplane/crossplane/apis/v2/apiextensions/v1beta1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/apis/v2/protection/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/protection"
	"github.com/crossplane/crossplane/v2/internal/protection/usage"
)

type fakeSelectorResolver struct {
	resourceSelectorFn func(_ context.Context, _ protection.Usage) error
}

func (f fakeSelectorResolver) ResolveSelectors(ctx context.Context, u protection.Usage) error {
	return f.resourceSelectorFn(ctx, u)
}

type FinderFn func(ctx context.Context, o usage.Object) ([]protection.Usage, error)

func (fn FinderFn) FindUsageOf(ctx context.Context, o usage.Object) ([]protection.Usage, error) {
	return fn(ctx, o)
}

func TestReconcile(t *testing.T) {
	now := metav1.Now()
	reason := "protected"
	const usingName = "using"

	type args struct {
		mgr  manager.Manager
		u    func() protection.Usage
		f    Finder
		opts []ReconcilerOption
	}

	type want struct {
		r   reconcile.Result
		err error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"UsageNotFound": {
			reason: "We should not return an error if the Usage was not found.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "")),
						},
					}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"CannotParseApiVersion": {
			reason: "We should return an error if we cannot parse APIVersion of used resource.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								o := obj.(*v1beta1.Usage)
								o.Spec.Of.APIVersion = "/invalid/"
								o.Spec.Of.ResourceSelector = &v1beta1.NamespacedResourceSelector{MatchLabels: map[string]string{"foo": "bar"}}
								return nil
							}),
						},
					}),
				},
			},
			want: want{
				err: errors.Wrap(errors.New("unexpected GroupVersion string: /invalid/"), errParseAPIVersion),
			},
		},
		"CannotResolveSelectors": {
			reason: "We should return an error if we cannot resolve selectors.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								o := obj.(*v1beta1.Usage)
								o.Spec.Of.ResourceSelector = &v1beta1.NamespacedResourceSelector{MatchLabels: map[string]string{"foo": "bar"}}
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return errBoom
						},
					}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errResolveSelectors),
			},
		},
		"UsedResourceFromResolvedSelector": {
			reason: "We should look up the used resource the selector resolved to, not the unresolved selector we read from the API server.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								switch o := obj.(type) {
								case *v1beta1.Usage:
									o.Spec.Of.ResourceSelector = &v1beta1.NamespacedResourceSelector{MatchLabels: map[string]string{"foo": "bar"}}
								case *composed.Unstructured:
									if o.GetName() != "resolved-used" {
										return errors.Errorf("unexpected resource %q", o.GetName())
									}
									return errBoom
								}
								return nil
							}),
							MockUpdate: test.NewMockUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, u protection.Usage) error {
							of := u.GetUserOf()
							of.ResourceRef = &protection.ResourceRef{Name: "resolved-used"}
							u.SetUserOf(of)
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetUsed),
			},
		},
		"UsingResourceFromResolvedSelector": {
			reason: "We should look up the using resource the selector resolved to, not the unresolved selector we read from the API server.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								switch o := obj.(type) {
								case *v1beta1.Usage:
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										ResourceSelector: &v1beta1.ResourceSelector{MatchLabels: map[string]string{"foo": "bar"}},
									}
								case *composed.Unstructured:
									if o.GetName() == "resolved-using" {
										return errBoom
									}
								}
								return nil
							}),
							MockUpdate: test.NewMockUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, u protection.Usage) error {
							by := u.GetUsedBy()
							by.ResourceRef = &protection.ResourceRef{Name: "resolved-using"}
							u.SetUsedBy(by)
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetUsing),
			},
		},
		"CannotAddFinalizer": {
			reason: "We should return an error if we cannot add finalizer.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								o := obj.(*v1beta1.Usage)
								o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return errBoom
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errAddFinalizer),
			},
		},
		"CannotAddDetailsAnnotation": {
			reason: "We should return an error if we cannot add details annotation.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								o := obj.(*v1beta1.Usage)
								o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
								return nil
							}),
							MockUpdate: test.NewMockUpdateFn(errBoom),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errAddDetailsAnnotation),
			},
		},
		"CannotGetUsedResource": {
			reason: "We should return an error if we cannot get used resource.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								switch o := obj.(type) {
								case *v1beta1.Usage:
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
								case *composed.Unstructured:
									return errBoom
								}
								return nil
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(_ client.Object) error {
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetUsed),
			},
		},
		"CannotUpdateUsedWithInUseLabel": {
			reason: "We should return an error if we cannot update used resource with in-use label",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								switch o := obj.(type) {
								case *v1beta1.Usage:
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
								case *composed.Unstructured:
									return nil
								}
								return nil
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								if _, ok := obj.(*composed.Unstructured); ok {
									return errBoom
								}
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errAddInUseLabel),
			},
		},
		"CannotGetUsingResource": {
			reason: "We should return an error if we cannot get using resource.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								switch o := obj.(type) {
								case *v1beta1.Usage:
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										ResourceRef: &v1beta1.ResourceRef{Name: usingName},
									}
								case *composed.Unstructured:
									if o.GetName() == usingName {
										return errBoom
									}
								}
								return nil
							}),
							MockUpdate: test.NewMockUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetUsing),
			},
		},
		"CannotAddOwnerRefToUsage": {
			reason: "We should return an error if we cannot add owner reference to the Usage.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										ResourceRef: &v1beta1.ResourceRef{Name: usingName},
									}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetName() == usingName {
										o.SetAPIVersion("v1")
										o.SetKind("AnotherKind")
										o.SetUID("some-uid")
									}
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								if u, ok := obj.(*v1beta1.Usage); ok {
									if u.GetOwnerReferences() != nil {
										return errBoom
									}
								}
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errAddOwnerToUsage),
			},
		},
		"SuccessWithUsingResource": {
			reason: "We should return no error once we have successfully reconciled the usage resource.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										ResourceRef: &v1beta1.ResourceRef{Name: usingName},
									}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetName() == usingName {
										o.SetAPIVersion("v1")
										o.SetKind("AnotherKind")
										o.SetUID("some-uid")
									}
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									if o.GetOwnerReferences() != nil {
										owner := o.GetOwnerReferences()[0]
										if owner.APIVersion != "v1" || owner.Kind != "AnotherKind" || owner.UID != "some-uid" {
											t.Errorf("expected owner reference to be set on usage properly")
										}
									}
								}
								return nil
							}),
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil, func(obj client.Object) error {
								o := obj.(*v1beta1.Usage)
								if o.Status.GetCondition(xpv2.TypeReady).Status != corev1.ConditionTrue {
									t.Fatalf("expected ready condition to be true")
								}
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"SuccessWithUsingResourceOwnerReferenceAfterCompositionOwner": {
			reason: "We should not update a Usage when the using resource is already an owner but is not the first owner.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								switch o := obj.(type) {
								case *v1beta1.Usage:
									o.SetUID("usage-uid")
									o.SetAnnotations(map[string]string{detailsAnnotationKey: reason})
									o.SetOwnerReferences([]metav1.OwnerReference{
										{UID: "composition-owner-uid"},
										{UID: "using-owner-uid"},
									})
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										Kind:        "AnotherKind",
										ResourceRef: &v1beta1.ResourceRef{Name: usingName},
									}
									o.Spec.Reason = &reason
								case *composed.Unstructured:
									switch o.GetName() {
									case "used":
										o.SetLabels(map[string]string{inUseLabelKey: "true"})
										o.SetOwnerReferences([]metav1.OwnerReference{{UID: "usage-uid"}})
									case usingName:
										o.SetUID("using-owner-uid")
									}
								default:
									return errors.New("unexpected object type")
								}
								return nil
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(_ client.Object) error {
								return errors.New("unexpected update")
							}),
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"SuccessDoesNotUpdateUsedResourceAlreadyLabeled": {
			reason: "We should not update the used resource when it already has the in-use label, even if it has no owner reference to the Usage.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetAnnotations(map[string]string{detailsAnnotationKey: reason})
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.Reason = &reason
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetLabels(map[string]string{inUseLabelKey: "true"})
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(_ client.Object) error {
								return errors.New("unexpected update")
							}),
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil, func(obj client.Object) error {
								o := obj.(*v1beta1.Usage)
								if o.Status.GetCondition(xpv2.TypeReady).Status != corev1.ConditionTrue {
									t.Fatalf("expected ready condition to be true")
								}
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"SuccessNoUsingResource": {
			reason: "We should return no error once we have successfully reconciled the usage resource.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									o.Spec.Reason = &reason
									return nil
								}
								if _, ok := obj.(*composed.Unstructured); ok {
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetLabels()[inUseLabelKey] != "true" {
										t.Fatalf("expected %s label to be true", inUseLabelKey)
									}
								}
								return nil
							}),
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil, func(obj client.Object) error {
								o := obj.(*v1beta1.Usage)
								if o.Status.GetCondition(xpv2.TypeReady).Status != corev1.ConditionTrue {
									t.Fatalf("expected ready condition to be true")
								}
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"CannotRemoveFinalizerOnDelete": {
			reason: "We should return an error if we cannot remove the finalizer on delete.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									return nil
								}
								if _, ok := obj.(*composed.Unstructured); ok {
									return kerrors.NewNotFound(schema.GroupResource{}, "")
								}
								return errors.New("unexpected object type")
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return errBoom
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errRemoveFinalizer),
			},
		},
		"CannotGetUsedOnDelete": {
			reason: "We should return an error if we cannot get used resource on delete.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									return nil
								}
								if _, ok := obj.(*composed.Unstructured); ok {
									return errBoom
								}
								return errors.New("unexpected object type")
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetUsed),
			},
		},
		"CannotGetUsingOnDelete": {
			reason: "We should return an error if we cannot get using resource on delete.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.SetLabels(map[string]string{xcrd.LabelKeyNamePrefixForComposed: "some-composite"})
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										APIVersion:  "v1",
										Kind:        "AnotherKind",
										ResourceRef: &v1beta1.ResourceRef{Name: usingName},
									}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetName() == "used" {
										o.SetLabels(map[string]string{inUseLabelKey: "true"})
									}
									return errBoom
								}
								return errors.New("unexpected object type")
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetUsing),
			},
		},
		"ShouldNotGetUsingOnDeleteIfNotComposed": {
			reason: "We should not get using resource on delete if the usage is not composed.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										APIVersion:  "v1",
										Kind:        "AnotherKind",
										ResourceRef: &v1beta1.ResourceRef{Name: usingName},
									}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetName() == usingName {
										return errors.New("unexpected call, should not get using resource")
									}
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
		},
		"CannotFindUsagesOnDelete": {
			reason: "We should return an error if we cannot find usages on delete.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, errBoom
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetLabels(map[string]string{inUseLabelKey: "true"})
									return nil
								}
								return errors.New("unexpected object type")
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errFindUsages),
			},
		},
		"CannotRemoveLabelOnDelete": {
			reason: "We should return an error if we cannot remove in use label on delete.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetLabels(map[string]string{inUseLabelKey: "true"})
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(_ client.Object) error {
								return errBoom
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errRemoveInUseLabel),
			},
		},
		"SuccessfulDeleteUsedResourceGone": {
			reason: "We should return no error once we have successfully deleted the usage resource.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									return nil
								}
								if _, ok := obj.(*composed.Unstructured); ok {
									return kerrors.NewNotFound(schema.GroupResource{}, "")
								}
								return errors.New("unexpected object type")
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"SuccessfulDeleteUsedLabelRemoved": {
			reason: "We should return no error once we have successfully deleted the usage resource by removing in use label.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetLabels(map[string]string{inUseLabelKey: "true"})
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetLabels()[inUseLabelKey] != "" {
										t.Errorf("expected in use label to be removed")
									}
									return nil
								}
								return errors.New("unexpected object type")
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"SuccessfulDeleteWithReplayDeletion": {
			reason: "We should replay deletion after usage is gone and replayDeletion is true.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.Spec.ReplayDeletion = new(true)
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "cool"}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetAnnotations(map[string]string{protection.AnnotationKeyDeletionAttempt: string(metav1.DeletePropagationBackground)})
									o.SetLabels(map[string]string{inUseLabelKey: "true"})
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetLabels()[inUseLabelKey] != "" {
										t.Errorf("expected in use label to be removed")
									}
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockDelete: func(_ context.Context, _ client.Object, _ ...client.DeleteOption) error {
								return nil
							},
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"SuccessfulWaitWhenUsingStillThere": {
			reason: "We should wait until the using resource is deleted.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetDeletionTimestamp(&now)
									o.SetLabels(map[string]string{xcrd.LabelKeyNamePrefixForComposed: "some-composite"})
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "used"}
									o.Spec.By = &v1beta1.Resource{
										APIVersion:  "v1",
										Kind:        "AnotherKind",
										ResourceRef: &v1beta1.ResourceRef{Name: usingName},
									}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetName() == "used" {
										o.SetLabels(map[string]string{inUseLabelKey: "true"})
									}
									o.SetLabels(map[string]string{
										xcrd.LabelKeyNamePrefixForComposed: "some-composite",
									})
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*composed.Unstructured); ok {
									if o.GetLabels()[inUseLabelKey] != "" {
										t.Errorf("expected in use label to be removed")
									}
									return nil
								}
								return errors.New("unexpected object type")
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: 30 * time.Second},
			},
		},
		"NamespacedUsageForClusterScopedResourceRejected": {
			reason: "A namespaced Usage must not protect a cluster scoped resource, so no in use label is added and the Usage reports an error.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.Usage); ok {
									o.SetName("usage")
									o.SetNamespace("foo")
									o.Spec.Of.APIVersion = "example.org/v1"
									o.Spec.Of.Kind = "ClusterKind"
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "bar"}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetAPIVersion("example.org/v1")
									o.SetKind("ClusterKind")
									o.SetName("bar")
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockIsObjectNamespaced: test.NewMockIsObjectNamespacedFn(nil, false),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								t.Errorf("expected no update of the used resource, got %T", obj)
								return nil
							}),
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"ClusterUsageNamespaceScopeMismatchRejected": {
			reason: "A ClusterUsage naming a namespace for a cluster scoped target can never match the deletion lookup, so it is rejected and the target is not labeled.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalClusterUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.ClusterUsage); ok {
									o.SetName("cu")
									o.Spec.Of.APIVersion = "example.org/v1"
									o.Spec.Of.Kind = "ClusterKind"
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "bar", Namespace: new("foo")}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetAPIVersion("example.org/v1")
									o.SetKind("ClusterKind")
									o.SetName("bar")
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockIsObjectNamespaced: test.NewMockIsObjectNamespacedFn(nil, false),
							MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
								t.Errorf("expected no update of the used resource, got %T", obj)
								return nil
							}),
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"DeletingClusterUsageNamespaceScopeMismatchReachesCleanup": {
			reason: "A deleting ClusterUsage with a namespace/scope mismatch must reach deletion cleanup so its finalizer is released, instead of being rejected forever.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalClusterUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*v1beta1.ClusterUsage); ok {
									o.SetName("cu")
									o.SetDeletionTimestamp(&now)
									o.Spec.Of.APIVersion = "example.org/v1"
									o.Spec.Of.Kind = "ClusterKind"
									o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "bar", Namespace: new("foo")}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetAPIVersion("example.org/v1")
									o.SetKind("ClusterKind")
									o.SetName("bar")
									o.SetLabels(map[string]string{inUseLabelKey: "true"})
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockIsObjectNamespaced: test.NewMockIsObjectNamespacedFn(nil, false),
							MockUpdate:             test.NewMockUpdateFn(nil),
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil, func(obj client.Object) error {
								t.Errorf("expected no status update from the rejection path, got %T", obj)
								return nil
							}),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{RemoveFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"LegacyClusterScopedUsageNotRejected": {
			reason: "The legacy Usage is cluster scoped, so it must not be rejected as a namespaced Usage protecting a cluster scoped resource.",
			args: args{
				mgr: &fake.Manager{},
				u:   func() protection.Usage { return &protection.InternalLegacyUsage{} },
				f: FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
					return nil, nil
				}),
				opts: []ReconcilerOption{
					WithClientApplicator(xpresource.ClientApplicator{
						Client: &test.MockClient{
							MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
								if o, ok := obj.(*legacy.Usage); ok { //nolint:staticcheck // Deprecated but still supported.
									o.SetName("legacy")
									o.Spec.Of.APIVersion = "example.org/v1"
									o.Spec.Of.Kind = "ClusterKind"
									o.Spec.Of.ResourceRef = &legacy.ResourceRef{Name: "bar"}
									return nil
								}
								if o, ok := obj.(*composed.Unstructured); ok {
									o.SetAPIVersion("example.org/v1")
									o.SetKind("ClusterKind")
									o.SetName("bar")
									return nil
								}
								return errors.New("unexpected object type")
							}),
							MockIsObjectNamespaced: test.NewMockIsObjectNamespacedFn(nil, false),
							MockUpdate:             test.NewMockUpdateFn(nil),
							// On success the reconciler updates status with conditions,
							// so only the result distinguishes it from the rejection
							// path (which returns a zero result).
							MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
						},
					}),
					WithSelectorResolver(fakeSelectorResolver{
						resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
							return nil
						},
					}),
					WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
						return nil
					}}),
					WithPollInterval(30 * time.Second),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: 30 * time.Second},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// The scope check runs for every Usage with a resource ref. Older
			// cases don't configure a scope, so default to a namespaced target,
			// which preserves their behavior. Cases that care set their own.
			r := NewReconciler(tc.args.mgr, tc.args.u, tc.args.f, tc.args.opts...)
			if m, ok := r.client.Client.(*test.MockClient); ok && m.MockIsObjectNamespaced == nil {
				m.MockIsObjectNamespaced = test.NewMockIsObjectNamespacedFn(nil, true)
			}

			got, err := r.Reconcile(context.Background(), reconcile.Request{})
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.r, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestReconcileRejectedUsageRemovesStaleInUseLabel(t *testing.T) {
	t.Run("NamespacedUsageForClusterScopedResource", func(t *testing.T) {
		updated := false
		r := NewReconciler(
			&fake.Manager{},
			func() protection.Usage { return &protection.InternalUsage{} },
			FinderFn(func(_ context.Context, o usage.Object) ([]protection.Usage, error) {
				if o.GetNamespace() != "" {
					t.Errorf("expected a cluster scoped lookup key, got namespace %q", o.GetNamespace())
				}
				return nil, nil
			}),
			WithClientApplicator(xpresource.ClientApplicator{
				Client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						if o, ok := obj.(*v1beta1.Usage); ok {
							o.SetName("usage")
							o.SetNamespace("foo")
							o.Spec.Of.APIVersion = "example.org/v1"
							o.Spec.Of.Kind = "ClusterKind"
							o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "bar"}
							return nil
						}
						if o, ok := obj.(*composed.Unstructured); ok {
							if o.GetNamespace() != "" {
								t.Errorf("expected a cluster scoped target key, got namespace %q", o.GetNamespace())
							}
							o.SetAPIVersion("example.org/v1")
							o.SetKind("ClusterKind")
							o.SetName("bar")
							o.SetLabels(map[string]string{inUseLabelKey: "true"})
							return nil
						}
						return errors.New("unexpected object type")
					}),
					MockIsObjectNamespaced: test.NewMockIsObjectNamespacedFn(nil, false),
					MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
						if o, ok := obj.(*composed.Unstructured); ok {
							updated = true
							if o.GetLabels()[inUseLabelKey] != "" {
								t.Errorf("expected the in use label to be removed")
							}
							return nil
						}
						return errors.New("unexpected object type")
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			}),
			WithSelectorResolver(fakeSelectorResolver{
				resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
					return nil
				},
			}),
			WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
				return nil
			}}),
		)

		got, err := r.Reconcile(context.Background(), reconcile.Request{})
		if err != nil {
			t.Fatalf("r.Reconcile(...): unexpected error: %v", err)
		}
		if diff := cmp.Diff(reconcile.Result{}, got); diff != "" {
			t.Errorf("r.Reconcile(...): -want result, +got:\n%s", diff)
		}
		if !updated {
			t.Errorf("expected the stale in use label to be removed with an update, got no update")
		}
	})

	t.Run("ClusterUsageNamespaceScopeMismatch", func(t *testing.T) {
		updated := false
		r := NewReconciler(
			&fake.Manager{},
			func() protection.Usage { return &protection.InternalClusterUsage{} },
			FinderFn(func(_ context.Context, o usage.Object) ([]protection.Usage, error) {
				if o.GetNamespace() != "" {
					t.Errorf("expected a cluster scoped lookup key, got namespace %q", o.GetNamespace())
				}
				return nil, nil
			}),
			WithClientApplicator(xpresource.ClientApplicator{
				Client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						if o, ok := obj.(*v1beta1.ClusterUsage); ok {
							o.SetName("cu")
							o.Spec.Of.APIVersion = "example.org/v1"
							o.Spec.Of.Kind = "ClusterKind"
							o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "bar", Namespace: new("foo")}
							return nil
						}
						if o, ok := obj.(*composed.Unstructured); ok {
							if o.GetNamespace() != "" {
								t.Errorf("expected a cluster scoped target key, got namespace %q", o.GetNamespace())
							}
							o.SetAPIVersion("example.org/v1")
							o.SetKind("ClusterKind")
							o.SetName("bar")
							o.SetLabels(map[string]string{inUseLabelKey: "true"})
							return nil
						}
						return errors.New("unexpected object type")
					}),
					MockIsObjectNamespaced: test.NewMockIsObjectNamespacedFn(nil, false),
					MockUpdate: test.NewMockUpdateFn(nil, func(obj client.Object) error {
						if o, ok := obj.(*composed.Unstructured); ok {
							updated = true
							if o.GetLabels()[inUseLabelKey] != "" {
								t.Errorf("expected the in use label to be removed")
							}
							return nil
						}
						return errors.New("unexpected object type")
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			}),
			WithSelectorResolver(fakeSelectorResolver{
				resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
					return nil
				},
			}),
			WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
				return nil
			}}),
		)

		got, err := r.Reconcile(context.Background(), reconcile.Request{})
		if err != nil {
			t.Fatalf("r.Reconcile(...): unexpected error: %v", err)
		}
		if diff := cmp.Diff(reconcile.Result{}, got); diff != "" {
			t.Errorf("r.Reconcile(...): -want result, +got:\n%s", diff)
		}
		if !updated {
			t.Errorf("expected the stale in use label to be removed with an update, got no update")
		}
	})

	t.Run("KeepsLabelWhenAnotherUsageExists", func(t *testing.T) {
		updated := false
		r := NewReconciler(
			&fake.Manager{},
			func() protection.Usage { return &protection.InternalUsage{} },
			FinderFn(func(_ context.Context, _ usage.Object) ([]protection.Usage, error) {
				other := protection.InternalClusterUsage{}
				other.SetName("other")
				return []protection.Usage{&other}, nil
			}),
			WithClientApplicator(xpresource.ClientApplicator{
				Client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						if o, ok := obj.(*v1beta1.Usage); ok {
							o.SetName("usage")
							o.SetNamespace("foo")
							o.Spec.Of.APIVersion = "example.org/v1"
							o.Spec.Of.Kind = "ClusterKind"
							o.Spec.Of.ResourceRef = &v1beta1.NamespacedResourceRef{Name: "bar"}
							return nil
						}
						if o, ok := obj.(*composed.Unstructured); ok {
							o.SetAPIVersion("example.org/v1")
							o.SetKind("ClusterKind")
							o.SetName("bar")
							o.SetLabels(map[string]string{inUseLabelKey: "true"})
							return nil
						}
						return errors.New("unexpected object type")
					}),
					MockIsObjectNamespaced: test.NewMockIsObjectNamespacedFn(nil, false),
					MockUpdate: test.NewMockUpdateFn(nil, func(_ client.Object) error {
						updated = true
						return nil
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			}),
			WithSelectorResolver(fakeSelectorResolver{
				resourceSelectorFn: func(_ context.Context, _ protection.Usage) error {
					return nil
				},
			}),
			WithFinalizer(xpresource.FinalizerFns{AddFinalizerFn: func(_ context.Context, _ xpresource.Object) error {
				return nil
			}}),
		)

		got, err := r.Reconcile(context.Background(), reconcile.Request{})
		if err != nil {
			t.Fatalf("r.Reconcile(...): unexpected error: %v", err)
		}
		if diff := cmp.Diff(reconcile.Result{}, got); diff != "" {
			t.Errorf("r.Reconcile(...): -want result, +got:\n%s", diff)
		}
		if updated {
			t.Errorf("expected no update while another valid Usage still requires the in use label")
		}
	})
}
