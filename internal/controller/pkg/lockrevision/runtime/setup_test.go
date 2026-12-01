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
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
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

func TestUsersOfRuntimeConfig(t *testing.T) {
	users := func(context.Context) ([]ConfigUser, error) {
		return []ConfigUser{
			{Name: "default-1", Resolved: "xpkg.example.org/acme/provider-a:v1"},
			{Name: "custom-1", RuntimeConfig: &v1.RuntimeConfigReference{Name: "custom"}, Resolved: "xpkg.example.org/acme/provider-b:v1"},
			{Name: "image-config-1", Resolved: "xpkg.example.org/acme/provider-c:v1"},
		}, nil
	}
	cs := &MockImageConfigStore{MockRuntimeConfigFor: func(_ context.Context, image string) (string, *v1beta1.ImageRuntime, error) {
		if image == "xpkg.example.org/acme/provider-c:v1" {
			return "ic", &v1beta1.ImageRuntime{ConfigReference: &v1beta1.RuntimeConfigReference{Name: "custom"}}, nil
		}
		return "", nil, nil
	}}

	cases := map[string]struct {
		reason string
		cs     ImageConfigStore
		drc    string
		want   []reconcile.Request
	}{
		"Referenced": {
			reason: "A DeploymentRuntimeConfig should enqueue the users that reference it, and those an ImageConfig chooses it for.",
			cs:     cs,
			drc:    "custom",
			want: []reconcile.Request{
				{NamespacedName: types.NamespacedName{Name: "custom-1"}},
				{NamespacedName: types.NamespacedName{Name: "image-config-1"}},
			},
		},
		"Default": {
			reason: "The default DeploymentRuntimeConfig should enqueue the users that reference none.",
			cs:     cs,
			drc:    "default",
			want:   []reconcile.Request{{NamespacedName: types.NamespacedName{Name: "default-1"}}},
		},
		"ImageConfigError": {
			reason: "A DeploymentRuntimeConfig should enqueue every user if it can't tell which it configures.",
			cs: &MockImageConfigStore{MockRuntimeConfigFor: func(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
				return "", nil, errBoom
			}},
			drc: "custom",
			want: []reconcile.Request{
				{NamespacedName: types.NamespacedName{Name: "default-1"}},
				{NamespacedName: types.NamespacedName{Name: "custom-1"}},
				{NamespacedName: types.NamespacedName{Name: "image-config-1"}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			drc := &v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: tc.drc}}
			got := UsersOfRuntimeConfig(tc.cs, users)(context.Background(), drc)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nUsersOfRuntimeConfig(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestUsersOfImageConfig(t *testing.T) {
	users := func(context.Context) ([]ConfigUser, error) {
		return []ConfigUser{
			{Name: "matches-package", Package: "xpkg.example.org/acme/provider-a:v1", Resolved: "mirror.example.org/acme/provider-a:v1"},
			{Name: "matches-resolved", Package: "xpkg.example.net/acme/provider-b:v1", Resolved: "xpkg.example.org/acme/provider-b:v1"},
			{Name: "matches-neither", Package: "xpkg.example.net/acme/provider-c:v1", Resolved: "xpkg.example.net/acme/provider-c:v1"},
		}, nil
	}
	ic := &v1beta1.ImageConfig{Spec: v1beta1.ImageConfigSpec{MatchImages: []v1beta1.ImageMatch{{Prefix: "xpkg.example.org/acme"}}}}

	got := UsersOfImageConfig(users)(context.Background(), ic)
	want := []reconcile.Request{
		{NamespacedName: types.NamespacedName{Name: "matches-package"}},
		{NamespacedName: types.NamespacedName{Name: "matches-resolved"}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("\nAn ImageConfig should enqueue the users whose package or resolved package it matches.\nUsersOfImageConfig(...): -want, +got:\n%s", diff)
	}
}
