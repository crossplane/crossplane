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

package lockrevision

import (
	"context"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/deletion"
)

var errBoom = errors.New("boom")

func TestRelinquish(t *testing.T) {
	s := runtime.NewScheme()
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	meta := func(name string, finalizers ...string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Finalizers: finalizers}
	}
	const other = "example.org/other"
	then := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	active := func(status corev1.ConditionStatus, reason xpv2.ConditionReason, msg string) xpv2.ConditionedStatus {
		return xpv2.ConditionedStatus{Conditions: []xpv2.Condition{{Type: v1alpha1.TypeActive, Status: status, Reason: reason, Message: msg, LastTransitionTime: then}}}
	}

	type args struct {
		objects []client.Object
		fns     interceptor.Funcs
	}
	type want struct {
		err        error
		finalizers map[string][]string
		statuses   map[string]v1alpha1.LockRevisionStatus
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"RemovesFinalizers": {
			reason: "We remove the deletion finalizer from every provider and configuration, and activation's from every LockRevision, and leave other finalizers alone.",
			args: args{objects: []client.Object{
				&v1.Provider{ObjectMeta: meta("provider-a", deletion.Finalizer, other)},
				&v1.Provider{ObjectMeta: meta("provider-b", other)},
				&v1.Configuration{ObjectMeta: meta("configuration-a", deletion.Finalizer)},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonSuperseded, "")}},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-2", v1alpha1.FinalizerActivation, other), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")}},
			}},
			want: want{
				finalizers: map[string][]string{
					"provider-a": {other},
					"provider-b": {other},
					"lock-2":     {other},
				},
				statuses: map[string]v1alpha1.LockRevisionStatus{
					"lock-1": {Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonSuperseded, "")},
					"lock-2": {Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")},
				},
			},
		},
		"EndsActivations": {
			reason: "We delete each LockRevision that hasn't started, or that's activating, aborting, or rolling forward. The other package manager changes the packages they were planned against. We keep those that finished. We mark one that was activating failed, so if another finalizer keeps it nothing activates it when LockRevisions are turned on again.",
			args: args{objects: []client.Object{
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")}},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-2"), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseHandOff, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonFailed, "")}},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-3", v1alpha1.FinalizerActivation), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseHandOff, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonActivating, "")}},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-4", v1alpha1.FinalizerActivation), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseExpand, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonAborting, "")}},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-5", v1alpha1.FinalizerActivation, other), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhasePromote, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonRollingForward, "")}},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-6"), Status: v1alpha1.LockRevisionStatus{ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonPending, "")}},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-7"), Status: v1alpha1.LockRevisionStatus{ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonAwaitingApproval, "")}},
			}},
			want: want{
				// The fake client keeps an object with another
				// finalizer, marked deleted.
				finalizers: map[string][]string{"lock-5": {other}},
				statuses: map[string]v1alpha1.LockRevisionStatus{
					"lock-1": {Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")},
					"lock-2": {Phase: v1alpha1.PhaseHandOff, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonFailed, "")},
					"lock-5": {Phase: v1alpha1.PhasePromote, ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonFailed, "Ended because LockRevisions were turned off")},
				},
			},
		},
		"StopsContracting": {
			reason: "A LockRevision that's contracting schemas stops, so it doesn't remove fields a package the other package manager installs may use. It says it gave up.",
			args: args{objects: []client.Object{
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation), Status: v1alpha1.LockRevisionStatus{
					Phase:             v1alpha1.PhaseContract,
					Migration:         &v1alpha1.Migration{API: "nopresources.nop.crossplane.io", Continue: "token"},
					ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, ""),
				}},
			}},
			want: want{
				statuses: map[string]v1alpha1.LockRevisionStatus{
					"lock-1": {Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "Gave up contracting schemas because LockRevisions were turned off")},
				},
			},
		},
		"RetriesConflicts": {
			reason: "We get an object again, and retry, when updating it conflicts.",
			args: args{
				objects: []client.Object{&v1.Provider{ObjectMeta: meta("provider-a", deletion.Finalizer)}},
				fns:     interceptor.Funcs{Update: conflictOnce()},
			},
			want: want{},
		},
		"ObjectGone": {
			reason: "An object deleted since we listed it isn't an error.",
			args: args{
				objects: []client.Object{&v1.Provider{ObjectMeta: meta("provider-a", deletion.Finalizer)}},
				fns: interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
					return kerrors.NewNotFound(schema.GroupResource{}, "provider-a")
				}},
			},
			want: want{finalizers: map[string][]string{"provider-a": {deletion.Finalizer}}},
		},
		"ListLockRevisionsError": {
			reason: "We return an error if we can't list LockRevisions, having tried every package.",
			args: args{
				objects: []client.Object{
					&v1.Provider{ObjectMeta: meta("provider-a", deletion.Finalizer)},
					&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation)},
				},
				fns: interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
					if _, ok := l.(*v1alpha1.LockRevisionList); ok {
						return errBoom
					}
					return c.List(ctx, l, opts...)
				}},
			},
			want: want{
				err:        cmpopts.AnyError,
				finalizers: map[string][]string{"lock-1": {v1alpha1.FinalizerActivation}},
				statuses:   map[string]v1alpha1.LockRevisionStatus{"lock-1": {}},
			},
		},
		"ListError": {
			reason: "We try every kind of object, and return every error we hit.",
			args: args{
				objects: []client.Object{
					&v1.Provider{ObjectMeta: meta("provider-a", deletion.Finalizer)},
					&v1.Configuration{ObjectMeta: meta("configuration-a", deletion.Finalizer)},
					&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")}},
				},
				fns: interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
					if _, ok := l.(*v1.ProviderList); ok {
						return errBoom
					}
					return c.List(ctx, l, opts...)
				}},
			},
			want: want{
				err:        cmpopts.AnyError,
				finalizers: map[string][]string{"provider-a": {deletion.Finalizer}},
				statuses:   map[string]v1alpha1.LockRevisionStatus{"lock-1": {Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")}},
			},
		},
		"UpdateError": {
			reason: "We try every object, and return every error we hit.",
			args: args{
				objects: []client.Object{
					&v1.Configuration{ObjectMeta: meta("configuration-a", deletion.Finalizer)},
					&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation), Status: v1alpha1.LockRevisionStatus{Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")}},
				},
				fns: interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
					if o.GetName() == "configuration-a" {
						return errBoom
					}
					return c.Update(ctx, o, opts...)
				}},
			},
			want: want{
				err:        cmpopts.AnyError,
				finalizers: map[string][]string{"configuration-a": {deletion.Finalizer}},
				statuses:   map[string]v1alpha1.LockRevisionStatus{"lock-1": {Phase: v1alpha1.PhaseDone, ConditionedStatus: active(corev1.ConditionTrue, v1alpha1.ReasonCommitted, "")}},
			},
		},
		"DeleteError": {
			reason: "We try every LockRevision, and return every error we hit.",
			args: args{
				objects: []client.Object{
					&v1alpha1.LockRevision{ObjectMeta: meta("lock-1"), Status: v1alpha1.LockRevisionStatus{ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonPending, "")}},
					&v1alpha1.LockRevision{ObjectMeta: meta("lock-2"), Status: v1alpha1.LockRevisionStatus{ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonPending, "")}},
				},
				fns: interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
					if o.GetName() == "lock-1" {
						return errBoom
					}
					return c.Delete(ctx, o, opts...)
				}},
			},
			want: want{
				err:      cmpopts.AnyError,
				statuses: map[string]v1alpha1.LockRevisionStatus{"lock-1": {ConditionedStatus: active(corev1.ConditionFalse, v1alpha1.ReasonPending, "")}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := fake.NewClientBuilder().WithScheme(s).WithObjects(tc.args.objects...).WithStatusSubresource(&v1alpha1.LockRevision{}).Build()
			err := Relinquish(t.Context(), interceptor.NewClient(server, tc.args.fns))
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nRelinquish(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			got := map[string][]string{}
			for _, l := range []client.ObjectList{&v1.ProviderList{}, &v1.ConfigurationList{}, &v1alpha1.LockRevisionList{}} {
				if err := server.List(t.Context(), l); err != nil {
					t.Fatal(err)
				}
				_ = kmeta.EachListItem(l, func(o runtime.Object) error {
					if mo, ok := o.(metav1.Object); ok && len(mo.GetFinalizers()) > 0 {
						got[mo.GetName()] = mo.GetFinalizers()
					}
					return nil
				})
			}
			if diff := cmp.Diff(tc.want.finalizers, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nRelinquish(...): -want finalizers, +got finalizers:\n%s", tc.reason, diff)
			}
			lrs := &v1alpha1.LockRevisionList{}
			if err := server.List(t.Context(), lrs); err != nil {
				t.Fatal(err)
			}
			statuses := map[string]v1alpha1.LockRevisionStatus{}
			for _, lr := range lrs.Items {
				statuses[lr.GetName()] = lr.Status
			}
			if diff := cmp.Diff(tc.want.statuses, statuses, cmpopts.EquateEmpty(), cmpopts.IgnoreFields(xpv2.Condition{}, "LastTransitionTime")); diff != "" {
				t.Errorf("\n%s\nRelinquish(...): -want LockRevision statuses, +got LockRevision statuses:\n%s", tc.reason, diff)
			}
		})
	}
}

// conflictOnce returns an Update interceptor that conflicts the first time
// it's called.
func conflictOnce() func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
	conflicted := false
	return func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
		if !conflicted {
			conflicted = true
			return kerrors.NewConflict(schema.GroupResource{}, o.GetName(), errBoom)
		}
		return c.Update(ctx, o, opts...)
	}
}
