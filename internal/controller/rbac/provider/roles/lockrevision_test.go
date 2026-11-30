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

package roles

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/grant"
)

func lockRevision(name string, rev int64, reason xpv2.ConditionReason, pkgs ...v1alpha1.LockedPackage) v1alpha1.LockRevision {
	lr := v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: rev, Packages: pkgs}}
	lr.SetName(name)
	status := corev1.ConditionFalse
	if reason == v1alpha1.ReasonCommitted {
		status = corev1.ConditionTrue
	}
	if reason == v1alpha1.ReasonActivating {
		lr.Status.Phase = v1alpha1.PhaseHandOff
	}
	lr.SetConditions(xpv2.Condition{Type: v1alpha1.TypeActive, Status: status, Reason: reason})
	return lr
}

func pkg(kind, name, revision string, deps ...v1alpha1.LockedDependency) v1alpha1.LockedPackage {
	return v1alpha1.LockedPackage{Kind: kind, Name: name, Revision: revision, Dependencies: deps}
}

// dependsOn returns a dependency of the supplied kind, as current package
// metadata declares it.
func dependsOn(kind, name string) v1alpha1.LockedDependency {
	return v1alpha1.LockedDependency{Kind: new(kind), SatisfiedBy: name}
}

func TestRunning(t *testing.T) {
	active := lockRevision("active", 2, v1alpha1.ReasonCommitted)
	activating := lockRevision("activating", 3, v1alpha1.ReasonActivating)
	superseded := lockRevision("superseded", 1, v1alpha1.ReasonSuperseded)
	approval := lockRevision("approval", 4, v1alpha1.ReasonAwaitingApproval)

	got := Running([]v1alpha1.LockRevision{superseded, active, activating, approval})
	want := []v1alpha1.LockRevision{active, activating}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("\nOnly the active and activating LockRevisions decide what runs.\nRunning(...): -want, +got:\n%s", diff)
	}
}

func TestDependencies(t *testing.T) {
	cases := map[string]struct {
		reason string
		lrs    []v1alpha1.LockRevision
		want   map[string][]string
	}{
		"DependsOnProvider": {
			reason: "A provider revision depends on the revision of each provider that satisfies its dependencies, and not the other way.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				pkg(v1.ProviderKind, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
				pkg(v1.ProviderKind, "family", "family-1"),
			)},
			want: map[string][]string{"account-1": {"family-1"}},
		},
		"DeprecatedType": {
			reason: "A dependency that declares its type rather than its kind still counts.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				pkg(v1.ProviderKind, "account", "account-1", v1alpha1.LockedDependency{Type: new(v1.ProviderKind), SatisfiedBy: "family"}),
				pkg(v1.ProviderKind, "family", "family-1"),
			)},
			want: map[string][]string{"account-1": {"family-1"}},
		},
		"OnlyProviders": {
			reason: "A dependency on another kind of package grants nothing, even if a provider has the same name.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				pkg(v1.ProviderKind, "p", "p-1", dependsOn(v1.FunctionKind, "fn")),
				pkg(v1.FunctionKind, "fn", "fn-1"),
				pkg(v1.ProviderKind, "fn", "provider-fn-1"),
			)},
			want: map[string][]string{},
		},
		"EveryLockRevision": {
			reason: "While a LockRevision activates, a revision depends on what either LockRevision says it does.",
			lrs: []v1alpha1.LockRevision{
				lockRevision("a", 1, v1alpha1.ReasonCommitted, pkg(v1.ProviderKind, "account", "account-1", dependsOn(v1.ProviderKind, "family")), pkg(v1.ProviderKind, "family", "family-1")),
				lockRevision("b", 2, v1alpha1.ReasonActivating, pkg(v1.ProviderKind, "account", "account-1", dependsOn(v1.ProviderKind, "family")), pkg(v1.ProviderKind, "family", "family-2")),
			},
			want: map[string][]string{"account-1": {"family-1", "family-2"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Dependencies(tc.lrs)
			if diff := cmp.Diff(tc.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nDependencies(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDependents(t *testing.T) {
	deps := map[string][]string{
		"account-1": {"family-1"},
		"ec2-1":     {"family-1"},
		"family-1":  nil,
	}
	got := Dependents(deps, "family-1")
	if diff := cmp.Diff([]string{"account-1", "ec2-1"}, got, cmpopts.SortSlices(func(a, b string) bool { return a < b })); diff != "" {
		t.Errorf("\nEvery provider revision that depends on a revision is its dependent.\nDependents(...): -want, +got:\n%s", diff)
	}
}

// ownedCRD returns the metadata of a CRD the supplied revisions own.
func ownedCRD(name string, owners ...string) metav1.PartialObjectMetadata {
	crd := metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: name}}
	for _, o := range owners {
		crd.OwnerReferences = append(crd.OwnerReferences, metav1.OwnerReference{
			APIVersion: v1.SchemeGroupVersion.String(),
			Kind:       v1.ProviderRevisionKind,
			Name:       o,
			UID:        types.UID(o + "-uid"),
		})
	}
	return crd
}

func providerRevision(name string, labels map[string]string) v1.ProviderRevision {
	return v1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid"), Labels: labels}}
}

// A cluster serves ProviderRevisions, the CRDs they own, and LockRevisions.
type cluster struct {
	revisions []v1.ProviderRevision
	crds      []metav1.PartialObjectMetadata
	lrs       []v1alpha1.LockRevision

	// Errors to return when getting a revision other than the one being
	// reconciled, listing the CRDs a revision owns, and listing
	// LockRevisions.
	getDependency error
	listCRDsOf    map[types.UID]error
	listLRs       error
}

func (c cluster) client(reconciling string) *test.MockClient {
	return &test.MockClient{
		MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
			if key.Name != reconciling && c.getDependency != nil {
				return c.getDependency
			}
			for _, r := range c.revisions {
				if r.GetName() == key.Name {
					r.DeepCopyInto(obj.(*v1.ProviderRevision))
					return nil
				}
			}
			return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
		},
		MockList: func(_ context.Context, list client.ObjectList, opts ...client.ListOption) error {
			switch l := list.(type) {
			case *v1alpha1.LockRevisionList:
				l.Items = c.lrs
				return c.listLRs
			case *metav1.PartialObjectMetadataList:
				lo := &client.ListOptions{}
				lo.ApplyOptions(opts)
				uid, _ := lo.FieldSelector.RequiresExactMatch(grant.IndexOwnerUID)
				if err := c.listCRDsOf[types.UID(uid)]; err != nil {
					return err
				}
				for _, crd := range c.crds {
					for _, ref := range crd.GetOwnerReferences() {
						if string(ref.UID) == uid {
							l.Items = append(l.Items, crd)
						}
					}
				}
				return nil
			case *v1.ProviderRevisionList:
				l.Items = c.revisions
				return nil
			}
			return errors.Errorf("unexpected list %T", list)
		},
	}
}

func TestReconcileLockRevisions(t *testing.T) {
	errBoom := errors.New("boom")
	family := map[string]string{v1.LabelProviderFamily: "family"}

	account := providerRevision("account-1", family)
	familyRev := providerRevision("family-1", family)
	ec2 := providerRevision("ec2-1", family)
	crds := []metav1.PartialObjectMetadata{
		ownedCRD("accounts.aws.example.org", "account-1"),
		ownedCRD("providerconfigs.aws.example.org", "family-1"),
		ownedCRD("instances.ec2.example.org", "ec2-1"),
	}
	accountDependsOnFamily := []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
		pkg(v1.ProviderKind, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
		pkg(v1.ProviderKind, "family", "family-1"),
		pkg(v1.ProviderKind, "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
	)}

	type want struct {
		resources []Resource
		err       error
	}

	cases := map[string]struct {
		reason  string
		cluster cluster
		want    want
	}{
		"OwnAndDependencyResources": {
			reason: "A revision may use its own resources and those of the providers it depends on, but not those of the rest of its family.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{account, familyRev, ec2},
				crds:      crds,
				lrs:       accountDependsOnFamily,
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
			}},
		},
		"ActivatingLockRevision": {
			reason: "While a LockRevision activates, a revision may use what it depends on according to the activating LockRevision.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{account, familyRev},
				crds:      crds,
				lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonActivating,
					pkg(v1.ProviderKind, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
					pkg(v1.ProviderKind, "family", "family-1"),
				)},
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
			}},
		},
		"LockRevisionNotRunning": {
			reason: "A LockRevision that awaits approval grants nothing.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{account, familyRev},
				crds:      crds,
				lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonAwaitingApproval,
					pkg(v1.ProviderKind, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
					pkg(v1.ProviderKind, "family", "family-1"),
				)},
			},
			want: want{resources: []Resource{{Group: "aws.example.org", Plural: "accounts"}}},
		},
		"DependencyRevisionNotFound": {
			reason: "A dependency whose revision doesn't exist yet grants nothing until it does.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{account},
				crds:      crds,
				lrs:       accountDependsOnFamily,
			},
			want: want{resources: []Resource{{Group: "aws.example.org", Plural: "accounts"}}},
		},
		"ListLockRevisionsError": {
			reason: "We should return an error if we can't list LockRevisions.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{account},
				listLRs:   errBoom,
			},
			want: want{err: errors.Wrap(errBoom, "cannot list LockRevisions")},
		},
		"GetDependencyRevisionError": {
			reason: "We should return an error if we can't get a dependency's revision.",
			cluster: cluster{
				revisions:     []v1.ProviderRevision{account, familyRev},
				lrs:           accountDependsOnFamily,
				getDependency: errBoom,
			},
			want: want{err: errors.Wrap(errBoom, errGetPR)},
		},
		"ListDependencyCRDsError": {
			reason: "We should return an error if we can't list the CRDs a dependency's revision owns.",
			cluster: cluster{
				revisions:  []v1.ProviderRevision{account, familyRev},
				crds:       crds,
				lrs:        accountDependsOnFamily,
				listCRDsOf: map[types.UID]error{"family-1-uid": errBoom},
			},
			want: want{err: errors.Wrap(errBoom, "cannot list owned CustomResourceDefinitions")},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var got []Resource
			r := NewReconciler(&fake.Manager{},
				WithLockRevisions(),
				WithClientApplicator(resource.ClientApplicator{
					Client: tc.cluster.client("account-1"),
					Applicator: resource.ApplyFn(func(context.Context, client.Object, ...resource.ApplyOption) error {
						return nil
					}),
				}),
				WithClusterRoleRenderer(ClusterRoleRenderFn(func(_ *v1.ProviderRevision, rs []Resource) []rbacv1.ClusterRole {
					got = rs
					return nil
				})),
			)

			_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "account-1"}})
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.resources, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want resources, +got resources:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestEnqueueRequestForDependents(t *testing.T) {
	errBoom := errors.New("boom")

	lrs := []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
		pkg(v1.ProviderKind, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
		pkg(v1.ProviderKind, "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
		pkg(v1.ProviderKind, "family", "family-1"),
		pkg(v1.FunctionKind, "fn", "fn-1"),
	)}
	crd := func(owners ...metav1.OwnerReference) client.Object {
		c := grant.CRDMetadata()
		c.SetName("providerconfigs.aws.example.org")
		c.SetOwnerReferences(owners)
		return c
	}
	revisionRef := func(name string) metav1.OwnerReference {
		return metav1.OwnerReference{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ProviderRevisionKind, Name: name, UID: types.UID(name + "-uid")}
	}
	lr := lrs[0]
	rev := providerRevision("family-1", nil)

	type args struct {
		handler func(e *EnqueueRequestForDependents, ctx context.Context, obj client.Object) []reconcile.Request
		obj     client.Object
		cluster cluster
	}

	cases := map[string]struct {
		reason string
		args   args
		want   []string
	}{
		"CRDOwnerAndDependents": {
			reason: "A change to a CRD reconciles the revision that owns it, and the revisions that depend on that one.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForCRD,
				obj:     crd(revisionRef("family-1")),
				cluster: cluster{lrs: lrs},
			},
			want: []string{"account-1", "ec2-1", "family-1"},
		},
		"CRDEveryOwner": {
			reason: "A CRD owned by two revisions, as during a hand-off, reconciles both.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForCRD,
				obj:     crd(revisionRef("account-0"), revisionRef("account-1")),
				cluster: cluster{lrs: lrs},
			},
			want: []string{"account-0", "account-1"},
		},
		"CRDNotOwnedByRevision": {
			reason: "A CRD that no provider revision owns, such as one an MRD generates, reconciles nothing.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForCRD,
				obj:     crd(metav1.OwnerReference{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "family-1"}),
				cluster: cluster{lrs: lrs},
			},
			want: nil,
		},
		"CRDListLockRevisionsError": {
			reason: "A change to a CRD reconciles its owner even if we can't list LockRevisions to find its dependents.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForCRD,
				obj:     crd(revisionRef("family-1")),
				cluster: cluster{lrs: lrs, listLRs: errBoom},
			},
			want: []string{"family-1"},
		},
		"ProviderRevisionDependents": {
			reason: "A change to a provider revision, such as it being created, reconciles the revisions that depend on it.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForProviderRevision,
				obj:     &rev,
				cluster: cluster{lrs: lrs},
			},
			want: []string{"account-1", "ec2-1"},
		},
		"ProviderRevisionListLockRevisionsError": {
			reason: "A change to a provider revision reconciles nothing if we can't list LockRevisions.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForProviderRevision,
				obj:     &rev,
				cluster: cluster{lrs: lrs, listLRs: errBoom},
			},
			want: nil,
		},
		"LockRevisionProviders": {
			reason: "A change to a LockRevision reconciles every provider revision it installs, and no other kind of revision.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForLockRevision,
				obj:     &lr,
			},
			want: []string{"account-1", "ec2-1", "family-1"},
		},
		"NotALockRevision": {
			reason: "The LockRevision handler ignores other objects.",
			args: args{
				handler: (*EnqueueRequestForDependents).ForLockRevision,
				obj:     &rev,
			},
			want: nil,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := &EnqueueRequestForDependents{client: tc.args.cluster.client("")}
			var got []string
			for _, req := range tc.args.handler(e, context.Background(), tc.args.obj) {
				got = append(got, req.Name)
			}
			if diff := cmp.Diff(tc.want, got, cmpopts.SortSlices(func(a, b string) bool { return a < b })); diff != "" {
				t.Errorf("\n%s\nhandler(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
