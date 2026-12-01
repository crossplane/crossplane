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

package roles

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	coordinationv1 "k8s.io/api/coordination/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

func TestRenderClusterRoles(t *testing.T) {
	prName := "revised"
	prUID := types.UID("no-you-id")

	ctrl := true
	crCtrlr := metav1.OwnerReference{
		APIVersion:         v1.ProviderRevisionGroupVersionKind.GroupVersion().String(),
		Kind:               v1.ProviderRevisionKind,
		Name:               prName,
		UID:                prUID,
		Controller:         &ctrl,
		BlockOwnerDeletion: &ctrl,
	}

	nameEdit := namePrefix + prName + nameSuffixEdit
	nameView := namePrefix + prName + nameSuffixView
	nameSystem := SystemClusterRoleName(prName)

	groupA := "example.org"
	groupB := "example.org"
	groupC := "example.net"

	pluralA := "demonstrations"
	pluralB := "examples"
	pluralC := "examples"

	type args struct {
		pr        *v1.ProviderRevision
		resources []Resource
	}

	cases := map[string]struct {
		reason string
		args   args
		want   []rbacv1.ClusterRole
	}{
		"EmptyResources": {
			reason: "Revoke derived grants while preserving provider startup permissions when no resources are permitted.",
			args: args{
				pr:        &v1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: prName, UID: prUID}},
				resources: []Resource{},
			},
			want: []rbacv1.ClusterRole{
				{ObjectMeta: metav1.ObjectMeta{
					Name: nameEdit, OwnerReferences: []metav1.OwnerReference{crCtrlr},
					Labels: map[string]string{keyAggregateToCrossplane: valTrue, keyAggregateToAdmin: valTrue, keyAggregateToEdit: valTrue},
				}},
				{ObjectMeta: metav1.ObjectMeta{
					Name: nameView, OwnerReferences: []metav1.OwnerReference{crCtrlr},
					Labels: map[string]string{keyAggregateToView: valTrue},
				}},
				{ObjectMeta: metav1.ObjectMeta{
					Name: nameSystem, OwnerReferences: []metav1.OwnerReference{crCtrlr},
					Labels: map[string]string{keyProviderName: prName},
				}, Rules: rulesSystemExtra},
			},
		},
		"MergeGroups": {
			reason: "A ProviderRevision should merge resources by group to produce the fewest rules possible.",
			args: args{
				pr: &v1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: prName, UID: prUID}},
				resources: []Resource{
					{
						Group:  groupA,
						Plural: pluralA,
					},
					{
						Group:  groupB,
						Plural: pluralB,
					},
					{
						Group:  groupC,
						Plural: pluralC,
					},
				},
			},
			want: []rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameEdit,
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
						Labels: map[string]string{
							keyAggregateToCrossplane: valTrue,
							keyAggregateToAdmin:      valTrue,
							keyAggregateToEdit:       valTrue,
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus, pluralB, pluralB + suffixStatus},
							Verbs:     verbsEdit,
						},
						{
							APIGroups: []string{groupC},
							Resources: []string{pluralC, pluralC + suffixStatus},
							Verbs:     verbsEdit,
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameView,
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
						Labels: map[string]string{
							keyAggregateToView: valTrue,
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus, pluralB, pluralB + suffixStatus},
							Verbs:     verbsView,
						},
						{
							APIGroups: []string{groupC},
							Resources: []string{pluralC, pluralC + suffixStatus},
							Verbs:     verbsView,
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameSystem,
						Labels:          map[string]string{keyProviderName: prName},
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
					},
					Rules: append([]rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus, pluralB, pluralB + suffixStatus},
							Verbs:     verbsSystem,
						},
						{
							APIGroups: []string{groupC},
							Resources: []string{pluralC, pluralC + suffixStatus},
							Verbs:     verbsSystem,
						},
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA + suffixFinalizers, pluralB + suffixFinalizers},
							Verbs:     verbsUpdate,
						},
						{
							APIGroups: []string{groupC},
							Resources: []string{pluralC + suffixFinalizers},
							Verbs:     verbsUpdate,
						},
					}, rulesSystemExtra...),
				},
			},
		},
		"ReadOnly": {
			reason: "Only the system role should grant read-only resources, with view verbs. A resource that's also writable should be granted once, as writable.",
			args: args{
				pr: &v1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: prName, UID: prUID}},
				resources: []Resource{
					{Group: groupA, Plural: pluralA},
					{Group: groupA, Plural: pluralA, ReadOnly: true},
					{Group: groupC, Plural: pluralC, ReadOnly: true},
				},
			},
			want: []rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameEdit,
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
						Labels: map[string]string{
							keyAggregateToCrossplane: valTrue,
							keyAggregateToAdmin:      valTrue,
							keyAggregateToEdit:       valTrue,
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus},
							Verbs:     verbsEdit,
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameView,
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
						Labels: map[string]string{
							keyAggregateToView: valTrue,
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus},
							Verbs:     verbsView,
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameSystem,
						Labels:          map[string]string{keyProviderName: prName},
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
					},
					Rules: append([]rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus},
							Verbs:     verbsSystem,
						},
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA + suffixFinalizers},
							Verbs:     verbsUpdate,
						},
						{
							APIGroups: []string{groupC},
							Resources: []string{pluralC},
							Verbs:     verbsView,
						},
					}, rulesSystemExtra...),
				},
			},
		},
		"SafeStart": {
			reason: "A ProviderRevision with safe-start capability should add CRD view permissions to system role.",
			args: args{
				pr: &v1.ProviderRevision{
					ObjectMeta: metav1.ObjectMeta{Name: prName, UID: prUID},
					Status: v1.ProviderRevisionStatus{
						PackageRevisionStatus: v1.PackageRevisionStatus{
							Capabilities: []string{pkgmetav1.ProviderCapabilitySafeStart},
						},
					},
				},
				resources: []Resource{
					{
						Group:  groupA,
						Plural: pluralA,
					},
				},
			},
			want: []rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameEdit,
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
						Labels: map[string]string{
							keyAggregateToCrossplane: valTrue,
							keyAggregateToAdmin:      valTrue,
							keyAggregateToEdit:       valTrue,
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus},
							Verbs:     verbsEdit,
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameView,
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
						Labels: map[string]string{
							keyAggregateToView: valTrue,
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus},
							Verbs:     verbsView,
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:            nameSystem,
						Labels:          map[string]string{keyProviderName: prName},
						OwnerReferences: []metav1.OwnerReference{crCtrlr},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA, pluralA + suffixStatus},
							Verbs:     verbsSystem,
						},
						{
							APIGroups: []string{groupA},
							Resources: []string{pluralA + suffixFinalizers},
							Verbs:     verbsUpdate,
						},
						{
							APIGroups: []string{"", coordinationv1.GroupName, "events.k8s.io"},
							Resources: []string{pluralSecrets, pluralConfigmaps, pluralEvents, pluralLeases},
							Verbs:     verbsEdit,
						},
						{
							Verbs:     verbsView,
							APIGroups: []string{"apiextensions.k8s.io"},
							Resources: []string{"customresourcedefinitions"},
						},
					},
				},
			},
		},
	}

	refused := []Resource{
		{Group: "*", Plural: "*"},
		{Group: "", Plural: "secrets"},
		{Group: "apps", Plural: "deployments"},
		{Group: "rbac.authorization.k8s.io", Plural: "clusterroles"},
		{Group: "rbac.authorization.k8s.io", Plural: "clusterrolebindings"},
		{Group: "pkg.crossplane.io", Plural: "providerrevisions"},
		{Group: groupA, Plural: "*"},
		{Group: groupA, Plural: "*/status"},
	}

	allRefused := cases["EmptyResources"]
	allRefused.args.resources = refused
	cases["AllResourcesRefused"] = allRefused

	// Safe-start providers must be able to watch for CRDs before any appear.
	allRefused.args.pr = allRefused.args.pr.DeepCopy()
	allRefused.args.pr.Status.Capabilities = []string{pkgmetav1.ProviderCapabilitySafeStart}
	allRefused.want = append([]rbacv1.ClusterRole(nil), allRefused.want...)
	allRefused.want[2].Rules = append(append([]rbacv1.PolicyRule(nil), rulesSystemExtra...), rbacv1.PolicyRule{
		APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: verbsView,
	})
	cases["AllResourcesRefusedWithSafeStart"] = allRefused
	allRefused.args.resources = nil
	cases["EmptyResourcesWithSafeStart"] = allRefused

	mixed := cases["MergeGroups"]
	mixed.reason = "Refused resources must not change the roles granted for valid resources alongside them."
	mixed.args.resources = append(mixed.args.resources, refused...)
	cases["MixedResources"] = mixed

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := RenderClusterRoles(tc.args.pr, tc.args.resources)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nRenderClusterRoles(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}
