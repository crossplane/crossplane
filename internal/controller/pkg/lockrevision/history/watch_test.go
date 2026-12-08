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

package history

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func TestEnqueueLocked(t *testing.T) {
	lr := &v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Packages: []v1alpha1.LockedPackage{
		{Kind: v1.ProviderKind, Name: "provider-a", Revision: "provider-a-1"},
		{Kind: v1.FunctionKind, Name: "function-a", Revision: "function-a-1"},
	}}}

	cases := map[string]struct {
		reason string
		send   func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request])
		want   []reconcile.Request
	}{
		"Created": {
			reason: "Creating a LockRevision should enqueue the revisions of the kind of package it locks.",
			send: func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
				EnqueueLocked(v1.ProviderKind).Create(ctx, event.CreateEvent{Object: lr}, q)
			},
			want: []reconcile.Request{{NamespacedName: types.NamespacedName{Name: "provider-a-1"}}},
		},
		"Deleted": {
			reason: "Deleting a LockRevision should enqueue the revisions of the kind of package it locked, which may now install another digest.",
			send: func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
				EnqueueLocked(v1.ProviderKind).Delete(ctx, event.DeleteEvent{Object: lr}, q)
			},
			want: []reconcile.Request{{NamespacedName: types.NamespacedName{Name: "provider-a-1"}}},
		},
		"Updated": {
			reason: "Updating a LockRevision can't change what it locks, so it should enqueue nothing.",
			send: func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
				EnqueueLocked(v1.ProviderKind).Update(ctx, event.UpdateEvent{ObjectOld: lr, ObjectNew: lr}, q)
			},
		},
		"NotALockRevision": {
			reason: "Another object should enqueue nothing.",
			send: func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
				EnqueueLocked(v1.ProviderKind).Create(ctx, event.CreateEvent{Object: client.Object(&v1.ProviderRevision{})}, q)
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			defer q.ShutDown()
			tc.send(context.Background(), q)
			var got []reconcile.Request
			for q.Len() > 0 {
				r, _ := q.Get()
				got = append(got, r)
				q.Done(r)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nEnqueueLocked(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
