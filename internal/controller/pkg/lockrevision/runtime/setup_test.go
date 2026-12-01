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

package runtime

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func TestMRDActivationChanged(t *testing.T) {
	mrd := func(state extv1alpha1.ManagedResourceDefinitionState, controller types.UID, ready bool) *extv1alpha1.ManagedResourceDefinition {
		m := &extv1alpha1.ManagedResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.org"}}
		m.Spec.State = state
		if controller != "" {
			m.SetOwnerReferences([]metav1.OwnerReference{{UID: controller, Controller: new(true)}})
		}
		if ready {
			m.Status.Conditions = append(m.Status.Conditions, extv1alpha1.EstablishedManaged())
		}
		return m
	}

	cases := map[string]struct {
		reason   string
		old, new *extv1alpha1.ManagedResourceDefinition
		want     bool
	}{
		"StateChanged": {
			reason: "An MRD activating may let a safe-start provider's runtime run.",
			old:    mrd(extv1alpha1.ManagedResourceDefinitionInactive, "rev-1", false),
			new:    mrd(extv1alpha1.ManagedResourceDefinitionActive, "rev-1", false),
			want:   true,
		},
		"ControllerChanged": {
			reason: "A revision taking control of an active MRD may let its runtime run.",
			old:    mrd(extv1alpha1.ManagedResourceDefinitionActive, "rev-1", false),
			new:    mrd(extv1alpha1.ManagedResourceDefinitionActive, "rev-2", false),
			want:   true,
		},
		"ControllerSet": {
			reason: "A revision taking control of an uncontrolled MRD may let its runtime run.",
			old:    mrd(extv1alpha1.ManagedResourceDefinitionActive, "", false),
			new:    mrd(extv1alpha1.ManagedResourceDefinitionActive, "rev-1", false),
			want:   true,
		},
		"StatusChanged": {
			reason: "A status update doesn't change whether a runtime should run.",
			old:    mrd(extv1alpha1.ManagedResourceDefinitionActive, "rev-1", false),
			new:    mrd(extv1alpha1.ManagedResourceDefinitionActive, "rev-1", true),
			want:   false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := mrdActivationChanged().Update(event.UpdateEvent{ObjectOld: tc.old, ObjectNew: tc.new})
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nmrdActivationChanged().Update(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestLockedBy(t *testing.T) {
	lr := &v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Packages: []v1alpha1.LockedPackage{
		{Kind: v1.ProviderKind, Name: "provider-a", Revision: "provider-a-1"},
		{Kind: v1.FunctionKind, Name: "function-a", Revision: "function-a-1"},
	}}}

	cases := map[string]struct {
		reason string
		kind   string
		obj    client.Object
		want   []reconcile.Request
	}{
		"Providers": {
			reason: "A LockRevision should enqueue the provider revisions it locks.",
			kind:   v1.ProviderKind,
			obj:    lr,
			want:   []reconcile.Request{{NamespacedName: types.NamespacedName{Name: "provider-a-1"}}},
		},
		"NotALockRevision": {
			reason: "Another object should enqueue nothing.",
			kind:   v1.ProviderKind,
			obj:    &v1.ProviderRevision{},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := lockedBy(tc.kind)(context.Background(), tc.obj)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nlockedBy(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
