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

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/deletion"
)

var errBoom = errors.New("boom")

func TestRemoveFinalizers(t *testing.T) {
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

	type args struct {
		objects []client.Object
		fns     interceptor.Funcs
	}
	type want struct {
		err        error
		finalizers map[string][]string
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
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation)},
				&v1alpha1.LockRevision{ObjectMeta: meta("lock-2", v1alpha1.FinalizerActivation, other)},
			}},
			want: want{finalizers: map[string][]string{
				"provider-a": {other},
				"provider-b": {other},
				"lock-2":     {other},
			}},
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
			want: want{err: cmpopts.AnyError, finalizers: map[string][]string{"lock-1": {v1alpha1.FinalizerActivation}}},
		},
		"ListError": {
			reason: "We try every kind of object, and return every error we hit.",
			args: args{
				objects: []client.Object{
					&v1.Provider{ObjectMeta: meta("provider-a", deletion.Finalizer)},
					&v1.Configuration{ObjectMeta: meta("configuration-a", deletion.Finalizer)},
					&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation)},
				},
				fns: interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
					if _, ok := l.(*v1.ProviderList); ok {
						return errBoom
					}
					return c.List(ctx, l, opts...)
				}},
			},
			want: want{err: cmpopts.AnyError, finalizers: map[string][]string{"provider-a": {deletion.Finalizer}}},
		},
		"UpdateError": {
			reason: "We try every object, and return every error we hit.",
			args: args{
				objects: []client.Object{
					&v1.Configuration{ObjectMeta: meta("configuration-a", deletion.Finalizer)},
					&v1alpha1.LockRevision{ObjectMeta: meta("lock-1", v1alpha1.FinalizerActivation)},
				},
				fns: interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
					if o.GetName() == "configuration-a" {
						return errBoom
					}
					return c.Update(ctx, o, opts...)
				}},
			},
			want: want{err: cmpopts.AnyError, finalizers: map[string][]string{"configuration-a": {deletion.Finalizer}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := fake.NewClientBuilder().WithScheme(s).WithObjects(tc.args.objects...).Build()
			err := RemoveFinalizers(t.Context(), interceptor.NewClient(server, tc.args.fns))
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nRemoveFinalizers(...): -want error, +got error:\n%s", tc.reason, diff)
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
				t.Errorf("\n%s\nRemoveFinalizers(...): -want finalizers, +got finalizers:\n%s", tc.reason, diff)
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
