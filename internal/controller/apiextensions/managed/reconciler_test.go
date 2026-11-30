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

package managed

import (
	"context"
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
	kevent "sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	"github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/v2/internal/ssa"
)

func TestStatusChanged(t *testing.T) {
	before := &v1alpha1.ManagedResourceDefinitionStatus{
		ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
			{
				Type:               v1alpha1.TypeEstablished,
				Status:             corev1.ConditionTrue,
				Reason:             v1alpha1.EstablishedManagedResource,
				LastTransitionTime: metav1.NewTime(time.Unix(1, 0)),
			},
			{
				Type:               v1alpha1.TypeHealthy,
				Status:             corev1.ConditionTrue,
				Reason:             v1alpha1.ReasonHealthy,
				LastTransitionTime: metav1.NewTime(time.Unix(2, 0)),
			},
		}},
	}

	reordered := before.DeepCopy()
	reordered.Conditions[0], reordered.Conditions[1] = reordered.Conditions[1], reordered.Conditions[0]
	reordered.Conditions[0].LastTransitionTime = metav1.NewTime(time.Unix(3, 0))
	reordered.Conditions[1].LastTransitionTime = metav1.NewTime(time.Unix(4, 0))

	remessaged := before.DeepCopy()
	remessaged.Conditions[0].Message = "changed"

	type args struct {
		before *v1alpha1.ManagedResourceDefinitionStatus
		after  *v1alpha1.ManagedResourceDefinitionStatus
	}
	type want struct {
		changed bool
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"IgnoreTransitionTimeAndOrder": {
			reason: "Conditions differing only in order and LastTransitionTime are equal",
			args: args{
				before: before,
				after:  reordered,
			},
			want: want{changed: false},
		},
		"DetectMessageChange": {
			reason: "Changed condition message indicates status change",
			args: args{
				before: before,
				after:  remessaged,
			},
			want: want{changed: true},
		},
		"EquateEmpty": {
			reason: "Nil and empty condition slices are equal",
			args: args{
				before: &v1alpha1.ManagedResourceDefinitionStatus{},
				after: &v1alpha1.ManagedResourceDefinitionStatus{
					ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{}},
				},
			},
			want: want{changed: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := statusChanged(tc.args.before, tc.args.after)
			if diff := cmp.Diff(tc.want.changed, got); diff != "" {
				t.Errorf("\n%s\nstatusChanged(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestReconcile(t *testing.T) {
	errBoom := errors.New("boom")
	now := metav1.Now()

	type args struct {
		c    client.Client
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
		"ResourceNotFound": {
			reason: "We should not return an error if the ManagedResourceDefinition was not found",
			args: args{
				c: &test.MockClient{
					MockGet: test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "")),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"GetMRDError": {
			reason: "We should return error encountered while getting the ManagedResourceDefinition",
			args: args{
				c: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"MRDBeingDeleted": {
			reason: "We should handle MRD deletion gracefully",
			args: args{
				c: &test.MockClient{
					MockGet: withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.SetDeletionTimestamp(&now)
					})),
					MockStatusUpdate: wantMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.SetDeletionTimestamp(&now)
						mrd.SetConditions(v1alpha1.TerminatingManaged())
					})),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"MRDBeingDeletedStatusUpdateError": {
			reason: "We should handle status update errors during deletion",
			args: args{
				c: &test.MockClient{
					MockGet: withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.SetDeletionTimestamp(&now)
					})),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"MRDPaused": {
			reason: "We should not reconcile a paused MRD",
			args: args{
				c: &test.MockClient{
					MockGet: withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.SetAnnotations(map[string]string{meta.AnnotationKeyReconciliationPaused: "true"})
					})),
				},
				opts: []ReconcilerOption{
					WithRecorder(&testRecorder{}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"MRDInactiveState": {
			reason: "We should mark MRD as inactive when state is not active",
			args: args{
				c: &test.MockClient{
					MockGet: withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionInactive
					})),
					MockStatusUpdate: wantMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionInactive
						mrd.SetConditions(v1alpha1.InactiveManaged())
					})),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"MRDInactiveStatusUnchanged": {
			reason: "We should not update status when the MRD is already marked inactive",
			args: args{
				c: &test.MockClient{
					MockGet: withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionInactive
						mrd.SetConditions(v1alpha1.InactiveManaged())
					})),
					MockStatusUpdate: func(_ context.Context, _ client.Object, _ ...client.SubResourceUpdateOption) error {
						t.Error("Status().Update() called for unchanged status")
						return nil
					},
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"MRDActiveCRDGetError": {
			reason: "We should handle errors getting the CRD for managed fields upgrade",
			args: args{
				c: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						switch obj.(type) {
						case *v1alpha1.ManagedResourceDefinition:
							return withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
								mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
							}))(ctx, key, obj)
						case *extv1.CustomResourceDefinition:
							return errBoom
						default:
							return kerrors.NewNotFound(schema.GroupResource{}, "")
						}
					},
					MockStatusUpdate: wantMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
						mrd.SetConditions(v1alpha1.BlockedManaged().WithMessage("unable to get CustomResourceDefinition, see events"))
					})),
				},
				opts: []ReconcilerOption{
					WithRecorder(&testRecorder{}),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"MRDActiveCRDPendingNotEstablished": {
			reason: "We should mark MRD as pending when CRD is not yet established",
			args: args{
				c: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ManagedResourceDefinition:
							return withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
								mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
								mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
									Group: "example.com",
									Names: extv1.CustomResourceDefinitionNames{
										Plural: "databases",
										Kind:   "Database",
									},
									Scope: extv1.ClusterScoped,
									Versions: []v1alpha1.CustomResourceDefinitionVersion{
										{
											Name:    "v1",
											Served:  true,
											Storage: true,
											Schema: &v1alpha1.CustomResourceValidation{
												OpenAPIV3Schema: runtime.RawExtension{
													Raw: []byte(`{"type": "object", "properties": {"spec": {"type": "object"}}}`),
												},
											},
										},
									},
								}
							}))(ctx, key, o)
						case *extv1.CustomResourceDefinition:
							return kerrors.NewNotFound(schema.GroupResource{}, "")
						default:
							return kerrors.NewNotFound(schema.GroupResource{}, "")
						}
					},
					MockCreate: test.NewMockCreateFn(nil),
					MockStatusUpdate: wantMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
						mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
							Group: "example.com",
							Names: extv1.CustomResourceDefinitionNames{
								Plural: "databases",
								Kind:   "Database",
							},
							Scope: extv1.ClusterScoped,
							Versions: []v1alpha1.CustomResourceDefinitionVersion{
								{
									Name:    "v1",
									Served:  true,
									Storage: true,
									Schema: &v1alpha1.CustomResourceValidation{
										OpenAPIV3Schema: runtime.RawExtension{
											Raw: []byte(`{"type": "object", "properties": {"spec": {"type": "object"}}}`),
										},
									},
								},
							},
						}
						mrd.SetConditions(v1alpha1.PendingManaged())
					})),
				},
				opts: []ReconcilerOption{
					WithRecorder(&testRecorder{}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"MRDActiveCRDApplyError": {
			reason: "We should handle errors applying the CRD",
			args: args{
				c: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ManagedResourceDefinition:
							return withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
								mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
								mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
									Group: "example.com",
									Names: extv1.CustomResourceDefinitionNames{
										Plural: "databases",
										Kind:   "Database",
									},
									Scope: extv1.ClusterScoped,
									Versions: []v1alpha1.CustomResourceDefinitionVersion{
										{
											Name:    "v1",
											Served:  true,
											Storage: true,
											Schema: &v1alpha1.CustomResourceValidation{
												OpenAPIV3Schema: runtime.RawExtension{
													Raw: []byte(`{"type": "object", "properties": {"spec": {"type": "object"}}}`),
												},
											},
										},
									},
								}
							}))(ctx, key, o)
						case *extv1.CustomResourceDefinition:
							return kerrors.NewNotFound(schema.GroupResource{}, "")
						default:
							return kerrors.NewNotFound(schema.GroupResource{}, "")
						}
					},
					MockCreate: test.NewMockCreateFn(errBoom),
					MockStatusUpdate: wantMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
						mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
							Group: "example.com",
							Names: extv1.CustomResourceDefinitionNames{
								Plural: "databases",
								Kind:   "Database",
							},
							Scope: extv1.ClusterScoped,
							Versions: []v1alpha1.CustomResourceDefinitionVersion{
								{
									Name:    "v1",
									Served:  true,
									Storage: true,
									Schema: &v1alpha1.CustomResourceValidation{
										OpenAPIV3Schema: runtime.RawExtension{
											Raw: []byte(`{"type": "object", "properties": {"spec": {"type": "object"}}}`),
										},
									},
								},
							},
						}
						mrd.SetConditions(v1alpha1.BlockedManaged().WithMessage("unable to apply CustomResourceDefinition, see events"))
					})),
				},
				opts: []ReconcilerOption{
					WithRecorder(&testRecorder{}),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"MRDActiveCRDEstablished": {
			reason: "We should mark MRD as established when CRD is established",
			args: args{
				c: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ManagedResourceDefinition:
							return withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
								mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
								mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
									Group: "example.com",
									Names: extv1.CustomResourceDefinitionNames{
										Plural: "databases",
										Kind:   "Database",
									},
									Scope: extv1.ClusterScoped,
									Versions: []v1alpha1.CustomResourceDefinitionVersion{
										{
											Name:    "v1",
											Served:  true,
											Storage: true,
											Schema: &v1alpha1.CustomResourceValidation{
												OpenAPIV3Schema: runtime.RawExtension{
													Raw: []byte(`{"type": "object", "properties": {"spec": {"type": "object"}}}`),
												},
											},
										},
									},
								}
							}))(ctx, key, o)
						case *extv1.CustomResourceDefinition:
							o.Name = key.Name
							o.UID = "crd-uid"
							o.ResourceVersion = "123"
							o.OwnerReferences = []metav1.OwnerReference{meta.AsOwner(meta.TypedReferenceTo(newMRD(), v1alpha1.ManagedResourceDefinitionGroupVersionKind))}
							o.Spec = extv1.CustomResourceDefinitionSpec{
								Group: "example.com",
								Names: extv1.CustomResourceDefinitionNames{
									Plural: "databases",
									Kind:   "Database",
								},
								Scope: extv1.ClusterScoped,
								Versions: []extv1.CustomResourceDefinitionVersion{
									{
										Name:    "v1",
										Served:  true,
										Storage: true,
										Schema: &extv1.CustomResourceValidation{
											OpenAPIV3Schema: &extv1.JSONSchemaProps{
												Type: "object",
												Properties: map[string]extv1.JSONSchemaProps{
													"spec": {
														Type: "object",
													},
												},
											},
										},
									},
								},
							}
							// Set established condition
							o.Status.Conditions = []extv1.CustomResourceDefinitionCondition{
								{
									Type:   extv1.Established,
									Status: extv1.ConditionTrue,
								},
							}
							return nil
						default:
							return kerrors.NewNotFound(schema.GroupResource{}, "")
						}
					},
					MockStatusUpdate: wantMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
						mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
							Group: "example.com",
							Names: extv1.CustomResourceDefinitionNames{
								Plural: "databases",
								Kind:   "Database",
							},
							Scope: extv1.ClusterScoped,
							Versions: []v1alpha1.CustomResourceDefinitionVersion{
								{
									Name:    "v1",
									Served:  true,
									Storage: true,
									Schema: &v1alpha1.CustomResourceValidation{
										OpenAPIV3Schema: runtime.RawExtension{
											Raw: []byte(`{"type": "object", "properties": {"spec": {"type": "object"}}}`),
										},
									},
								},
							},
						}
						mrd.SetConditions(v1alpha1.EstablishedManaged())
					})),
					MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
						// Simulate server response populating the unstructured object with CRD status
						u, ok := obj.(*unstructured.Unstructured)
						if !ok {
							return nil
						}
						// Set established status
						status := map[string]any{
							"conditions": []any{
								map[string]any{
									"type":   string(extv1.Established),
									"status": string(extv1.ConditionTrue),
								},
							},
						}
						u.Object["status"] = status
						return nil
					},
				},
				opts: []ReconcilerOption{
					WithRecorder(&testRecorder{}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"MRDInactiveStatusUpdateError": {
			reason: "We should handle status update errors when marking MRD as inactive",
			args: args{
				c: &test.MockClient{
					MockGet: withMRD(t, newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
						mrd.Spec.State = v1alpha1.ManagedResourceDefinitionInactive
					})),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := &Reconciler{
				client:        tc.args.c,
				managedFields: &ssa.NopManagedFieldsUpgrader{},
				log:           logging.NewNopLogger(),
				record:        event.NewNopRecorder(),
				conditions:    conditions.ObservedGenerationPropagationManager{},
			}

			for _, opt := range tc.args.opts {
				opt(r)
			}

			got, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: "test-mrd"},
			})

			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.r, got, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// TestReconcileCRDControllerHandoff covers the hand-off of a CRD between the
// package revisions that control the ManagedResourceDefinition it's derived
// from. The outgoing revision's controlling owner reference may have been
// written by a field manager that isn't ours, in which case server-side apply
// can't prune it and we have to declare it, demoted, to take it over.
func TestReconcileCRDControllerHandoff(t *testing.T) {
	// The revision that controls the MRD, and so should control its CRD.
	incoming := metav1.OwnerReference{
		APIVersion: "pkg.crossplane.io/v1",
		Kind:       "ProviderRevision",
		Name:       "cool-provider-b",
		UID:        types.UID("uid-b"),
		Controller: new(true),
	}

	// The revision it replaced, still controlling the live CRD.
	outgoing := metav1.OwnerReference{
		APIVersion: "pkg.crossplane.io/v1",
		Kind:       "ProviderRevision",
		Name:       "cool-provider-a",
		UID:        types.UID("uid-a"),
		Controller: new(true),
	}

	demoted := outgoing
	demoted.Controller = new(false)

	// The same outgoing revision, referenced through another served version.
	outgoingV1beta1 := outgoing
	outgoingV1beta1.APIVersion = "pkg.crossplane.io/v1beta1"

	demotedV1beta1 := outgoingV1beta1
	demotedV1beta1.Controller = new(false)

	// Something that isn't a package revision at all.
	xrd := metav1.OwnerReference{
		APIVersion: "apiextensions.crossplane.io/v2",
		Kind:       "CompositeResourceDefinition",
		Name:       "databases.example.com",
		UID:        types.UID("uid-xrd"),
		Controller: new(true),
	}

	// The MRD's own reference, which CRDAsUnstructured always adds.
	mrdOwner := metav1.OwnerReference{
		APIVersion: v1alpha1.SchemeGroupVersion.String(),
		Kind:       v1alpha1.ManagedResourceDefinitionKind,
		Name:       "test-mrd",
		UID:        types.UID("test-uid"),
	}

	mrd := func(refs ...metav1.OwnerReference) *v1alpha1.ManagedResourceDefinition {
		return newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
			mrd.SetOwnerReferences(refs)
			mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
				Group: "example.com",
				Names: extv1.CustomResourceDefinitionNames{Plural: "databases", Kind: "Database"},
				Scope: extv1.ClusterScoped,
				Versions: []v1alpha1.CustomResourceDefinitionVersion{{
					Name:    "v1",
					Served:  true,
					Storage: true,
					Schema: &v1alpha1.CustomResourceValidation{
						OpenAPIV3Schema: runtime.RawExtension{
							Raw: []byte(`{"type": "object", "properties": {"spec": {"type": "object"}}}`),
						},
					},
				}},
			}
		})
	}

	// The live CRD. It's always owned by the MRD, since we refuse to apply to
	// a CRD we don't already own.
	crd := func(refs ...metav1.OwnerReference) *extv1.CustomResourceDefinition {
		return &extv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{OwnerReferences: append([]metav1.OwnerReference{mrdOwner}, refs...)}}
	}

	type args struct {
		mrd *v1alpha1.ManagedResourceDefinition

		// The live CRD, or nil if it doesn't exist yet.
		crd *extv1.CustomResourceDefinition
	}

	cases := map[string]struct {
		reason string
		args   args
		want   []metav1.OwnerReference
	}{
		"DemoteReplacedRevision": {
			reason: "We should declare the outgoing revision's reference demoted alongside our own, so one apply completes the hand-off.",
			args: args{
				mrd: mrd(incoming),
				crd: crd(outgoing),
			},
			want: []metav1.OwnerReference{mrdOwner, incoming, demoted},
		},
		"DemoteAnotherAPIVersionOfSameKind": {
			reason: "We should take the CRD from a revision of the same group and kind whose reference was written through another API version, since the API server may serve the type at more than one.",
			args: args{
				mrd: mrd(incoming),
				crd: crd(outgoingV1beta1),
			},
			want: []metav1.OwnerReference{mrdOwner, incoming, demotedV1beta1},
		},
		"RefuseAnotherKind": {
			reason: "We should not take the CRD from a controller that isn't a package revision of the kind that controls the MRD, so the apply fails loudly instead.",
			args: args{
				mrd: mrd(incoming),
				crd: crd(xrd),
			},
			want: []metav1.OwnerReference{mrdOwner, incoming},
		},
		"AlreadyOurs": {
			reason: "A CRD we already control needs no hand-off, so we should declare only our own references and let SSA prune anything else.",
			args: args{
				mrd: mrd(incoming),
				crd: crd(incoming),
			},
			want: []metav1.OwnerReference{mrdOwner, incoming},
		},
		"AlreadyDemoted": {
			reason: "Once the outgoing reference is a plain owner it's ours to prune, so the second apply should stop declaring it.",
			args: args{
				mrd: mrd(incoming),
				crd: crd(incoming, demoted),
			},
			want: []metav1.OwnerReference{mrdOwner, incoming},
		},
		"CRDDoesNotExist": {
			reason: "There's no incumbent to demote when we're creating the CRD.",
			args: args{
				mrd: mrd(incoming),
			},
			want: []metav1.OwnerReference{mrdOwner, incoming},
		},
		"MRDHasNoController": {
			reason: "We should leave the CRD's controller alone when we're not claiming control of it ourselves.",
			args: args{
				mrd: mrd(),
				crd: crd(outgoing),
			},
			want: []metav1.OwnerReference{mrdOwner},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var got []metav1.OwnerReference

			c := &test.MockClient{
				MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
					switch o := obj.(type) {
					case *v1alpha1.ManagedResourceDefinition:
						*o = *tc.args.mrd
					case *extv1.CustomResourceDefinition:
						if tc.args.crd == nil {
							return kerrors.NewNotFound(schema.GroupResource{}, "test-mrd")
						}

						*o = *tc.args.crd
					}

					return nil
				},
				MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
					got = obj.GetOwnerReferences()

					return nil
				},
				MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					got = obj.GetOwnerReferences()

					return nil
				},
				MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
			}

			r := &Reconciler{
				client:        c,
				managedFields: &ssa.NopManagedFieldsUpgrader{},
				log:           logging.NewNopLogger(),
				record:        event.NewNopRecorder(),
				conditions:    conditions.ObservedGenerationPropagationManager{},
			}

			if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-mrd"}}); err != nil {
				t.Fatalf("\n%s\nr.Reconcile(...): unexpected error: %v", tc.reason, err)
			}

			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\napplied CustomResourceDefinition owner references: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// Helper functions and types for testing

type mrdModifier func(mrd *v1alpha1.ManagedResourceDefinition)

func newMRD(m ...mrdModifier) *v1alpha1.ManagedResourceDefinition {
	mrd := &v1alpha1.ManagedResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-mrd",
			UID:  types.UID("test-uid"),
		},
		Spec: v1alpha1.ManagedResourceDefinitionSpec{
			State: v1alpha1.ManagedResourceDefinitionActive,
		},
	}
	for _, fn := range m {
		fn(mrd)
	}
	return mrd
}

// withMRD returns a MockGetFn that supplies the input ManagedResourceDefinition.
func withMRD(_ *testing.T, mrd *v1alpha1.ManagedResourceDefinition) func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
	return func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
		if o, ok := obj.(*v1alpha1.ManagedResourceDefinition); ok {
			*o = *mrd
		}
		return nil
	}
}

// wantMRD returns a MockStatusUpdateFn that ensures the supplied object is the MRD we want.
func wantMRD(t *testing.T, want *v1alpha1.ManagedResourceDefinition) func(_ context.Context, obj client.Object, _ ...client.SubResourceUpdateOption) error {
	t.Helper()
	return func(_ context.Context, got client.Object, _ ...client.SubResourceUpdateOption) error {
		t.Helper()
		if diff := cmp.Diff(want, got, cmpopts.EquateApproxTime(3*time.Second)); diff != "" {
			t.Errorf("wantMRD(...): -want, +got: %s", diff)
		}
		return nil
	}
}

// testRecorder allows asserting event creation.
type testRecorder struct {
	events []event.Event
}

func (r *testRecorder) Event(_ runtime.Object, e event.Event) {
	r.events = append(r.events, e)
}

func (r *testRecorder) WithAnnotations(_ ...string) event.Recorder {
	return r
}

func TestReconcileCRDNoOpAndEvents(t *testing.T) {
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-mrd"}}

	activeMRD := func(schemaJSON string) *v1alpha1.ManagedResourceDefinition {
		mrd := newMRD(func(mrd *v1alpha1.ManagedResourceDefinition) {
			mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
			mrd.Spec.CustomResourceDefinitionSpec = v1alpha1.CustomResourceDefinitionSpec{
				Group: "example.com",
				Names: extv1.CustomResourceDefinitionNames{
					Plural: "databases",
					Kind:   "Database",
				},
				Scope: extv1.ClusterScoped,
				Versions: []v1alpha1.CustomResourceDefinitionVersion{{
					Name:    "v1",
					Served:  true,
					Storage: true,
					Schema: &v1alpha1.CustomResourceValidation{
						OpenAPIV3Schema: runtime.RawExtension{
							Raw: []byte(schemaJSON),
						},
					},
				}},
			}
		})
		mrd.SetConditions(v1alpha1.EstablishedManaged())
		return mrd
	}

	establishedCRD := func(rv string) *extv1.CustomResourceDefinition {
		return &extv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "test-mrd",
				UID:             "crd-uid",
				ResourceVersion: rv,
				OwnerReferences: []metav1.OwnerReference{
					meta.AsOwner(meta.TypedReferenceTo(newMRD(), v1alpha1.ManagedResourceDefinitionGroupVersionKind)),
				},
			},
			Status: extv1.CustomResourceDefinitionStatus{
				Conditions: []extv1.CustomResourceDefinitionCondition{{
					Type:   extv1.Established,
					Status: extv1.ConditionTrue,
				}},
			},
		}
	}

	const defaultSchema = `{"type": "object", "properties": {"spec": {"type": "object"}}}`

	t.Run("UnchangedCRDSkipsPatchAndSuppressesEvent", func(t *testing.T) {
		var patches, statusUpdates int
		recorder := &testRecorder{}

		c := &test.MockClient{
			MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
				switch o := obj.(type) {
				case *v1alpha1.ManagedResourceDefinition:
					*o = *activeMRD(defaultSchema)
				case *extv1.CustomResourceDefinition:
					*o = *establishedCRD("100")
				}
				return nil
			},
			MockPatch: func(_ context.Context, _ client.Object, _ client.Patch, _ ...client.PatchOption) error {
				patches++
				return nil
			},
			MockStatusUpdate: func(_ context.Context, _ client.Object, _ ...client.SubResourceUpdateOption) error {
				statusUpdates++
				return nil
			},
		}

		r := &Reconciler{
			client:        c,
			managedFields: &ssa.NopManagedFieldsUpgrader{},
			log:           logging.NewNopLogger(),
			record:        recorder,
			conditions:    conditions.ObservedGenerationPropagationManager{},
		}

		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("first Reconcile(...): unexpected error: %v", err)
		}
		if patches != 1 {
			t.Fatalf("after first reconcile: want 1 Patch, got %d", patches)
		}
		if len(recorder.events) != 0 {
			t.Errorf("no-op Patch must not emit events, got %v", recorder.events)
		}

		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("second Reconcile(...): unexpected error: %v", err)
		}
		if patches != 1 {
			t.Errorf("second reconcile must skip Patch, want 1 total Patch, got %d", patches)
		}
		if len(recorder.events) != 0 {
			t.Errorf("cached no-op reconcile must not emit events, got %v", recorder.events)
		}
		if statusUpdates != 0 {
			t.Errorf("unchanged status must not update MRD status, got %d updates", statusUpdates)
		}
	})

	t.Run("ExternalCRDMutationTriggersPatch", func(t *testing.T) {
		var patches int
		liveRV := "100"
		nextPatchRV := "100"
		recorder := &testRecorder{}

		c := &test.MockClient{
			MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
				switch o := obj.(type) {
				case *v1alpha1.ManagedResourceDefinition:
					*o = *activeMRD(defaultSchema)
				case *extv1.CustomResourceDefinition:
					*o = *establishedCRD(liveRV)
				}
				return nil
			},
			MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
				patches++
				obj.SetResourceVersion(nextPatchRV)
				return nil
			},
			MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
		}

		r := &Reconciler{
			client:        c,
			managedFields: &ssa.NopManagedFieldsUpgrader{},
			log:           logging.NewNopLogger(),
			record:        recorder,
			conditions:    conditions.ObservedGenerationPropagationManager{},
		}

		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("first Reconcile(...): unexpected error: %v", err)
		}
		if patches != 1 {
			t.Fatalf("want 1 Patch, got %d", patches)
		}

		liveRV = "101"
		nextPatchRV = "102"
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("second Reconcile(...): unexpected error: %v", err)
		}
		if patches != 2 {
			t.Fatalf("changed CRD RV must trigger Patch: want 2 Patches, got %d", patches)
		}
		if len(recorder.events) != 1 || recorder.events[0].Reason != reasonApplyCRD {
			t.Errorf("RV-changing Patch must emit %q event, got %v", reasonApplyCRD, recorder.events)
		}

		liveRV = "102"
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("third Reconcile(...): unexpected error: %v", err)
		}
		if patches != 2 {
			t.Errorf("reconcile at cached RV 102 must skip Patch: want 2 Patches, got %d", patches)
		}
		if len(recorder.events) != 1 {
			t.Errorf("cached reconcile must not emit another event, got %v", recorder.events)
		}
	})

	t.Run("CreateAndRVChangingPatchEmitEventsAndInactiveClearsCache", func(t *testing.T) {
		var creates, patches int
		crdExists := false
		liveRV := ""
		mrdState := v1alpha1.ManagedResourceDefinitionActive
		schemaJSON := defaultSchema
		recorder := &testRecorder{}

		c := &test.MockClient{
			MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
				switch o := obj.(type) {
				case *v1alpha1.ManagedResourceDefinition:
					m := activeMRD(schemaJSON)
					m.Spec.State = mrdState
					*o = *m
				case *extv1.CustomResourceDefinition:
					if !crdExists {
						return kerrors.NewNotFound(schema.GroupResource{}, "test-mrd")
					}
					*o = *establishedCRD(liveRV)
				}
				return nil
			},
			MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
				creates++
				crdExists = true
				liveRV = "1"
				obj.SetResourceVersion(liveRV)
				return nil
			},
			MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
				patches++
				if schemaJSON != defaultSchema && liveRV == "1" {
					liveRV = "2"
				}
				obj.SetResourceVersion(liveRV)
				return nil
			},
			MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
		}

		r := &Reconciler{
			client:        c,
			managedFields: &ssa.NopManagedFieldsUpgrader{},
			log:           logging.NewNopLogger(),
			record:        recorder,
			conditions:    conditions.ObservedGenerationPropagationManager{},
		}

		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("create Reconcile(...): unexpected error: %v", err)
		}
		if creates != 1 || patches != 0 {
			t.Fatalf("want 1 Create and 0 Patches, got %d Creates and %d Patches", creates, patches)
		}
		if len(recorder.events) != 1 || recorder.events[0].Reason != reasonApplyCRD {
			t.Fatalf("Create must emit %q event, got %v", reasonApplyCRD, recorder.events)
		}

		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("cached Reconcile(...): unexpected error: %v", err)
		}
		if patches != 0 || len(recorder.events) != 1 {
			t.Fatalf("want 0 Patches and 1 event after cached reconcile, got %d Patches and %d events", patches, len(recorder.events))
		}

		schemaJSON = `{"type": "object", "properties": {"spec": {"type": "object", "properties": {"size": {"type": "string"}}}}}`
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("schema-change Reconcile(...): unexpected error: %v", err)
		}
		if patches != 1 || len(recorder.events) != 2 {
			t.Fatalf("want 1 Patch and 2 events after schema change, got %d Patches and %d events", patches, len(recorder.events))
		}

		mrdState = v1alpha1.ManagedResourceDefinitionInactive
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("inactive Reconcile(...): unexpected error: %v", err)
		}
		mrdState = v1alpha1.ManagedResourceDefinitionActive
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("reactivated Reconcile(...): unexpected error: %v", err)
		}
		if patches != 2 {
			t.Errorf("reactivation after inactive state must re-run Patch: want 2 Patches, got %d", patches)
		}
	})
}

func TestCRDChangedPredicate(t *testing.T) {
	p := crdChanged()
	now := metav1.Now()

	base := &extv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "databases.example.com",
			Generation:      1,
			ResourceVersion: "10",
			ManagedFields: []metav1.ManagedFieldsEntry{{
				Manager:   FieldOwnerMRD,
				Operation: metav1.ManagedFieldsOperationApply,
			}},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apiextensions.crossplane.io/v1alpha1",
				Kind:       "ManagedResourceDefinition",
				Name:       "databases.example.com",
				UID:        "mrd-uid",
				Controller: new(false),
			}},
		},
		Status: extv1.CustomResourceDefinitionStatus{
			Conditions: []extv1.CustomResourceDefinitionCondition{{
				Type:   extv1.Established,
				Status: extv1.ConditionFalse,
			}},
		},
	}

	if !p.Create(kevent.CreateEvent{Object: base}) {
		t.Error("Create event should pass predicate")
	}
	if !p.Delete(kevent.DeleteEvent{Object: base}) {
		t.Error("Delete event should pass predicate")
	}
	if !p.Generic(kevent.GenericEvent{Object: base}) {
		t.Error("Generic event should pass predicate")
	}

	cases := map[string]struct {
		mutate func(*extv1.CustomResourceDefinition)
		want   bool
	}{
		"ResourceVersionAndAnnotationsOnly": {
			mutate: func(c *extv1.CustomResourceDefinition) {
				c.ResourceVersion = "11"
				c.Annotations = map[string]string{"foo": "bar"}
				c.ManagedFields = append(c.ManagedFields, metav1.ManagedFieldsEntry{
					Manager:     "kube-apiserver",
					Operation:   metav1.ManagedFieldsOperationUpdate,
					Subresource: "status",
				})
				c.Status.Conditions = append(c.Status.Conditions, extv1.CustomResourceDefinitionCondition{
					Type:   extv1.NamesAccepted,
					Status: extv1.ConditionTrue,
				})
			},
			want: false,
		},
		"ManagedFieldsReset": {
			mutate: func(c *extv1.CustomResourceDefinition) {
				c.ManagedFields = nil
			},
			want: true,
		},
		"GenerationChanged": {
			mutate: func(c *extv1.CustomResourceDefinition) {
				c.Generation = 2
			},
			want: true,
		},
		"DeletionTimestampChanged": {
			mutate: func(c *extv1.CustomResourceDefinition) {
				c.DeletionTimestamp = &now
			},
			want: true,
		},
		"OwnerReferencesChanged": {
			mutate: func(c *extv1.CustomResourceDefinition) {
				c.OwnerReferences[0].Controller = new(true)
			},
			want: true,
		},
		"EstablishedBecameTrue": {
			mutate: func(c *extv1.CustomResourceDefinition) {
				c.Status.Conditions[0].Status = extv1.ConditionTrue
			},
			want: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			updated := base.DeepCopy()
			tc.mutate(updated)
			if got := p.Update(kevent.UpdateEvent{ObjectOld: base, ObjectNew: updated}); got != tc.want {
				t.Errorf("Update(...): want %v, got %v", tc.want, got)
			}
		})
	}
}
