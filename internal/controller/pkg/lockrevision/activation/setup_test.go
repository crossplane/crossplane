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

package activation

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func TestRemoveFinalizers(t *testing.T) {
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
		"RemovesActivationFinalizer": {
			reason: "Starting without LockRevisions removes activation's finalizer from every LockRevision, and leaves other finalizers alone.",
			args: args{objects: []client.Object{
				committed("lock-1", 1),
				lockRevision("lock-2", 2, withFinalizers(fin, hold)),
				lockRevision("lock-3", 3),
			}},
			want: want{finalizers: map[string][]string{"lock-2": {hold}}},
		},
		"ListError": {
			reason: "We should return an error if we can't list LockRevisions.",
			args: args{
				objects: []client.Object{committed("lock-1", 1)},
				fns: interceptor.Funcs{List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
					return errBoom
				}},
			},
			want: want{err: cmpopts.AnyError, finalizers: map[string][]string{"lock-1": {fin}}},
		},
		"UpdateError": {
			reason: "We should try every LockRevision, and return the errors we hit.",
			args: args{
				objects: []client.Object{committed("lock-1", 1), lockRevision("lock-2", 2, withFinalizers(fin))},
				fns: interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if obj.GetName() == "lock-1" {
						return errBoom
					}
					return c.Update(ctx, obj, opts...)
				}},
			},
			want: want{err: cmpopts.AnyError, finalizers: map[string][]string{"lock-1": {fin}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := newServer(tc.args.objects...)
			err := RemoveFinalizers(context.Background(), interceptor.NewClient(server, tc.args.fns))
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nRemoveFinalizers(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			l := &v1alpha1.LockRevisionList{}
			if err := server.List(context.Background(), l); err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for _, lr := range l.Items {
				if len(lr.GetFinalizers()) > 0 {
					got[lr.GetName()] = lr.GetFinalizers()
				}
			}
			if diff := cmp.Diff(tc.want.finalizers, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nRemoveFinalizers(...): -want finalizers, +got finalizers:\n%s", tc.reason, diff)
			}
		})
	}
}
