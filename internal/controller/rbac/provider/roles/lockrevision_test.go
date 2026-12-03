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
	"k8s.io/apimachinery/pkg/labels"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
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

// provider returns a locked provider from the supplied source.
func provider(source, name, revision string, deps ...v1alpha1.LockedDependency) v1alpha1.LockedPackage {
	return v1alpha1.LockedPackage{Kind: v1.ProviderKind, Name: name, Source: source, Revision: revision, Dependencies: deps}
}

// withHandOffs returns a LockRevision that records the supplied hand-offs.
func withHandOffs(lr v1alpha1.LockRevision, hos ...v1alpha1.HandOff) v1alpha1.LockRevision {
	lr.Status.HandOffs = hos
	return lr
}

// withAPIs returns a locked package that defines the supplied APIs.
func withAPIs(p v1alpha1.LockedPackage, apis ...string) v1alpha1.LockedPackage {
	p.APIs = apis
	return p
}

// dependsOn returns a dependency of the supplied kind that the named package
// satisfies, as current package metadata declares it.
func dependsOn(kind, name string) v1alpha1.LockedDependency {
	return v1alpha1.LockedDependency{Kind: new(kind), SatisfiedBy: name}
}

const (
	family  = "xpkg.example.org/acme/provider-family"
	account = "xpkg.example.org/acme/provider-account"
	ec2     = "xpkg.example.org/acme/provider-ec2"
)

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

func TestAccesses(t *testing.T) {
	sorted := cmpopts.SortSlices(func(a, b string) bool { return a < b })

	cases := map[string]struct {
		reason string
		lrs    []v1alpha1.LockRevision
		want   map[string]Access
	}{
		"Family": {
			reason: "Members of a family may write the family provider's APIs and read each other's. The family provider may use only its own.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
				provider(ec2, "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
				provider(family, "family", "family-1"),
			)},
			want: map[string]Access{
				"account-1": {Write: []string{"family-1"}, Read: []string{"ec2-1"}},
				"ec2-1":     {Write: []string{"family-1"}, Read: []string{"account-1"}},
				"family-1":  {},
			},
		},
		"DeprecatedType": {
			reason: "A dependency that declares its type rather than its kind still counts.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", v1alpha1.LockedDependency{Type: new(v1.ProviderKind), SatisfiedBy: "family"}),
				provider(family, "family", "family-1"),
			)},
			want: map[string]Access{
				"account-1": {Write: []string{"family-1"}},
				"family-1":  {},
			},
		},
		"OnlyProviders": {
			reason: "A dependency on another kind of package grants nothing, even if a provider has the same name. Sharing it makes no siblings.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", dependsOn(v1.FunctionKind, "fn")),
				provider(ec2, "ec2", "ec2-1", dependsOn(v1.FunctionKind, "fn")),
				provider(family, "fn", "provider-fn-1"),
				v1alpha1.LockedPackage{Kind: v1.FunctionKind, Name: "fn", Revision: "fn-1"},
			)},
			want: map[string]Access{
				"account-1":     {},
				"ec2-1":         {},
				"provider-fn-1": {},
			},
		},
		"SkippedDependencyResolution": {
			reason: "A provider whose dependencies the package manager didn't resolve depends on the locked provider from each repository it declares a dependency on, whatever its registry.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", v1alpha1.LockedDependency{Kind: new(v1.ProviderKind), Package: "xpkg.example.net/acme/provider-family"}),
				provider(ec2, "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
				provider("xpkg.example.org/acme/provider-family", "family", "family-1"),
			)},
			want: map[string]Access{
				"account-1": {Write: []string{"family-1"}, Read: []string{"ec2-1"}},
				"ec2-1":     {Write: []string{"family-1"}, Read: []string{"account-1"}},
				"family-1":  {},
			},
		},
		"SkippedDependencyNotLocked": {
			reason: "A provider whose dependencies the package manager didn't resolve, and that no locked provider satisfies, has an unresolved dependency.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", v1alpha1.LockedDependency{Kind: new(v1.ProviderKind), Package: "xpkg.example.org/acme/provider-other"}),
				provider(family, "family", "family-1"),
			)},
			want: map[string]Access{
				"account-1": {Unresolved: true},
				"family-1":  {},
			},
		},
		"UnresolvedDependency": {
			reason: "A provider whose dependency adoption couldn't link to a locked provider, for example because it couldn't fetch the family provider, has an unresolved dependency. It still depends on the providers its other dependencies resolve to.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", v1alpha1.LockedDependency{Kind: new(v1.ProviderKind), Package: "xpkg.example.org/acme/provider-unfetched"}, dependsOn(v1.ProviderKind, "family")),
				provider(family, "family", "family-1"),
			)},
			want: map[string]Access{
				"account-1": {Write: []string{"family-1"}, Unresolved: true},
				"family-1":  {},
			},
		},
		"DependencyNotLocked": {
			reason: "A provider whose dependency names a provider its LockRevision doesn't lock, for example one a user deleted, has an unresolved dependency.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
			)},
			want: map[string]Access{
				"account-1": {Unresolved: true},
			},
		},
		"AnotherOrg": {
			reason: "A provider may use the APIs of a provider from another org neither because it depends on it nor because they share a dependency.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "kubernetes"), dependsOn(v1.ProviderKind, "family")),
				provider("xpkg.example.org/evil/provider-ec2", "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
				provider(family, "family", "family-1"),
				provider("xpkg.example.org/other/provider-kubernetes", "kubernetes", "kubernetes-1"),
			)},
			want: map[string]Access{
				"account-1":    {Write: []string{"family-1"}, Excluded: []string{"xpkg.example.org/other/provider-kubernetes"}},
				"ec2-1":        {Excluded: []string{family}},
				"family-1":     {},
				"kubernetes-1": {},
			},
		},
		"AnotherRegistry": {
			reason: "A provider from another registry is from another org, even if its repository path matches.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
				provider("xpkg.example.net/acme/provider-family", "family", "family-1"),
			)},
			want: map[string]Access{
				"account-1": {Excluded: []string{"xpkg.example.net/acme/provider-family"}},
				"family-1":  {},
			},
		},
		"SkippedDependencyPrefersSameOrg": {
			reason: "A provider whose dependencies the package manager didn't resolve depends on the locked provider from the same registry and org, if two registries' providers share the repository.",
			lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
				provider(family, "family", "family-1"),
				provider(account, "account", "account-1", v1alpha1.LockedDependency{Kind: new(v1.ProviderKind), Package: "xpkg.example.net/acme/provider-family"}),
				provider("xpkg.example.net/acme/provider-family", "family-net", "family-net-1"),
			)},
			want: map[string]Access{
				"account-1":    {Write: []string{"family-1"}},
				"family-1":     {},
				"family-net-1": {},
			},
		},
		"EveryLockRevision": {
			reason: "While a LockRevision activates, a revision may use what either LockRevision says it may.",
			lrs: []v1alpha1.LockRevision{
				lockRevision("a", 1, v1alpha1.ReasonCommitted,
					provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
					provider(ec2, "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
					provider(family, "family", "family-1"),
				),
				lockRevision("b", 2, v1alpha1.ReasonActivating,
					provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
					provider(ec2, "ec2", "ec2-2", dependsOn(v1.ProviderKind, "family")),
					provider(family, "family", "family-2"),
				),
			},
			want: map[string]Access{
				"account-1": {Write: []string{"family-1", "family-2"}, Read: []string{"ec2-1", "ec2-2"}},
				"ec2-1":     {Write: []string{"family-1"}, Read: []string{"account-1"}},
				"ec2-2":     {Write: []string{"family-2"}, Read: []string{"account-1"}},
				"family-1":  {},
				"family-2":  {},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Accesses(tc.lrs)
			if diff := cmp.Diff(tc.want, got, sorted, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAccesses(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDefines(t *testing.T) {
	lrs := []v1alpha1.LockRevision{
		lockRevision("a", 1, v1alpha1.ReasonCommitted,
			withAPIs(provider(account, "account", "account-1"), "accounts.aws.example.org"),
			v1alpha1.LockedPackage{Kind: v1.ConfigurationKind, Name: "platform", Revision: "platform-1", APIs: []string{"xplatforms.example.org"}},
		),
		withHandOffs(lockRevision("b", 2, v1alpha1.ReasonActivating,
			withAPIs(provider(account, "account", "account-2"), "accounts.aws.example.org", "users.aws.example.org"),
			withAPIs(provider(ec2, "ec2", "ec2-2"), "instances.ec2.example.org"),
		), v1alpha1.HandOff{Kind: v1.ProviderKind, Name: "account", From: &v1alpha1.HandOffRevision{Package: "account", Revision: "account-1"}},
			v1alpha1.HandOff{Kind: v1.ProviderKind, Name: "ec2", From: &v1alpha1.HandOffRevision{Package: "ec2", Revision: "ec2-unlocked"}}),
	}
	want := map[string][]string{
		"account-1":    {"accounts.aws.example.org", "users.aws.example.org"},
		"account-2":    {"accounts.aws.example.org", "users.aws.example.org"},
		"ec2-2":        {"instances.ec2.example.org"},
		"ec2-unlocked": {"instances.ec2.example.org"},
	}
	if diff := cmp.Diff(want, Defines(lrs)); diff != "" {
		t.Errorf("\nEach provider revision defines the APIs its LockRevisions record, once, and a revision a LockRevision hands a provider over from also defines those of the revision it hands over to. Other packages define none a provider may use.\nDefines(...): -want, +got:\n%s", diff)
	}
}

func TestUsers(t *testing.T) {
	as := map[string]Access{
		"account-1": {Write: []string{"family-1"}, Read: []string{"ec2-1"}},
		"ec2-1":     {Write: []string{"family-1"}, Read: []string{"account-1"}},
		"family-1":  {},
	}

	cases := map[string]struct {
		reason   string
		revision string
		want     []string
	}{
		"Writers": {
			reason:   "Every provider revision that may write a revision's APIs uses them.",
			revision: "family-1",
			want:     []string{"account-1", "ec2-1"},
		},
		"Readers": {
			reason:   "Every provider revision that may read a revision's APIs uses them.",
			revision: "ec2-1",
			want:     []string{"account-1"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Users(as, tc.revision)
			if diff := cmp.Diff(tc.want, got, cmpopts.SortSlices(func(a, b string) bool { return a < b })); diff != "" {
				t.Errorf("\n%s\nUsers(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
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

func providerRevision(name, pkg string, labels map[string]string) v1.ProviderRevision {
	return v1.ProviderRevision{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid"), Labels: labels},
		Spec:       v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{Package: pkg}},
	}
}

// A cluster serves ProviderRevisions, the CRDs they own, and LockRevisions.
type cluster struct {
	revisions []v1.ProviderRevision
	crds      []metav1.PartialObjectMetadata
	lrs       []v1alpha1.LockRevision

	// Errors to return when getting a revision other than the one being
	// reconciled, listing the CRDs a revision owns, and listing
	// LockRevisions.
	getOther   error
	listCRDsOf map[types.UID]error
	listLRs    error
}

func (c cluster) client(reconciling string) *test.MockClient {
	return &test.MockClient{
		MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
			if key.Name != reconciling && c.getOther != nil {
				return c.getOther
			}
			if m, ok := obj.(*metav1.PartialObjectMetadata); ok {
				for _, crd := range c.crds {
					if crd.GetName() == key.Name {
						crd.DeepCopyInto(m)
						return nil
					}
				}
				return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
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
				lo := &client.ListOptions{}
				lo.ApplyOptions(opts)
				for _, r := range c.revisions {
					if lo.LabelSelector == nil || lo.LabelSelector.Matches(labels.Set(r.GetLabels())) {
						l.Items = append(l.Items, r)
					}
				}
				return nil
			}
			return errors.Errorf("unexpected list %T", list)
		},
	}
}

func TestReconcileLockRevisions(t *testing.T) {
	errBoom := errors.New("boom")
	member := map[string]string{v1.LabelProviderFamily: "family"}

	accountRev := providerRevision("account-1", account+":v1", member)
	familyRev := providerRevision("family-1", family+":v1", member)
	ec2Rev := providerRevision("ec2-1", ec2+":v1", member)
	crds := []metav1.PartialObjectMetadata{
		ownedCRD("accounts.aws.example.org", "account-1"),
		ownedCRD("providerconfigs.aws.example.org", "family-1"),
		ownedCRD("instances.ec2.example.org", "ec2-1"),
	}
	familyLocked := []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
		provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
		provider(family, "family", "family-1"),
		provider(ec2, "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
	)}

	type want struct {
		resources []Resource
		events    []event.Event
		err       error
	}

	cases := map[string]struct {
		reason  string
		cluster cluster
		want    want
	}{
		"ExcludedDependency": {
			reason: "A revision may not use the resources of a provider it depends on from another registry, and should say so with an event.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, familyRev},
				crds:      crds,
				lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
					provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
					provider("xpkg.example.net/acme/provider-family", "family", "family-1"),
				)},
			},
			want: want{
				resources: []Resource{{Group: "aws.example.org", Plural: "accounts"}},
				events:    []event.Event{event.Warning(reasonGrantDependencies, errors.New("cannot grant access to the APIs of dependencies from another registry or org: xpkg.example.net/acme/provider-family"))},
			},
		},
		"DependencyAndSiblingResources": {
			reason: "A revision may use its own resources and those of the providers it depends on, and read those of the providers it shares a dependency with.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, familyRev, ec2Rev},
				crds:      crds,
				lrs:       familyLocked,
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
				{Group: "ec2.example.org", Plural: "instances", ReadOnly: true},
			}},
		},
		"ActivatingLockRevision": {
			reason: "While a LockRevision activates, a revision may use what it depends on according to the activating LockRevision.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, familyRev},
				crds:      crds,
				lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonActivating,
					provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
					provider(family, "family", "family-1"),
				)},
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
			}},
		},
		"NotLocked": {
			reason: "A revision no running LockRevision locks may use its family's resources, as it would without LockRevisions.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, familyRev, ec2Rev},
				crds:      crds,
				lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonAwaitingApproval,
					provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
					provider(family, "family", "family-1"),
				)},
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
				{Group: "ec2.example.org", Plural: "instances"},
			}},
		},
		"ControlMovedToNewRevision": {
			reason: "While a LockRevision activates, a revision may use the resources its LockRevision says it and its dependencies define, though activation already made the new revisions their controllers. It may not use a resource whose CRD doesn't exist, like one an inactive MRD defines.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, familyRev, providerRevision("account-2", account+":v2", member), providerRevision("family-2", family+":v2", member)},
				crds: []metav1.PartialObjectMetadata{
					ownedCRD("accounts.aws.example.org", "account-2"),
					ownedCRD("providerconfigs.aws.example.org", "family-2"),
				},
				lrs: []v1alpha1.LockRevision{
					lockRevision("a", 1, v1alpha1.ReasonCommitted,
						withAPIs(provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")), "accounts.aws.example.org", "inactives.aws.example.org"),
						withAPIs(provider(family, "family", "family-1"), "providerconfigs.aws.example.org"),
					),
					lockRevision("b", 2, v1alpha1.ReasonActivating,
						withAPIs(provider(account, "account", "account-2", dependsOn(v1.ProviderKind, "family")), "accounts.aws.example.org", "inactives.aws.example.org"),
						withAPIs(provider(family, "family", "family-2"), "providerconfigs.aws.example.org"),
					),
				},
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
			}},
		},
		"HandingOverFromUnlockedRevision": {
			reason: "A revision no running LockRevision locks, that one hands its provider over from, may use the resources of the revision it hands over to until its hand-off. Activation already made the new revision their controller, and the old runtime still runs.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{providerRevision("account-1", account+":v1", nil), providerRevision("account-2", account+":v2", nil)},
				crds:      []metav1.PartialObjectMetadata{ownedCRD("accounts.aws.example.org", "account-2")},
				lrs: []v1alpha1.LockRevision{withHandOffs(lockRevision("b", 2, v1alpha1.ReasonActivating,
					withAPIs(provider(account, "account", "account-2"), "accounts.aws.example.org"),
				), v1alpha1.HandOff{Kind: v1.ProviderKind, Name: "account", From: &v1alpha1.HandOffRevision{Package: "account", Revision: "account-1"}})},
			},
			want: want{resources: []Resource{{Group: "aws.example.org", Plural: "accounts"}}},
		},
		"DependencyRevisionGone": {
			reason: "A revision may use the resources its LockRevision says a provider it depends on defines, though that provider's revision no longer exists. Another package manager may have replaced it while LockRevisions were off.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, providerRevision("family-2", family+":v2", member)},
				crds: []metav1.PartialObjectMetadata{
					ownedCRD("accounts.aws.example.org", "account-1"),
					ownedCRD("providerconfigs.aws.example.org", "family-2"),
				},
				lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
					withAPIs(provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")), "accounts.aws.example.org"),
					withAPIs(provider(family, "family", "family-1"), "providerconfigs.aws.example.org"),
				)},
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
			}},
		},
		"UnresolvedDependency": {
			reason: "A revision with a dependency no running LockRevision locks a provider for may also use its family's resources, as it would without LockRevisions. Adoption may not have been able to fetch its family provider.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, familyRev},
				crds:      crds,
				lrs: []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
					provider(account, "account", "account-1", v1alpha1.LockedDependency{Kind: new(v1.ProviderKind), Package: family}),
				)},
			},
			want: want{resources: []Resource{
				{Group: "aws.example.org", Plural: "accounts"},
				{Group: "aws.example.org", Plural: "providerconfigs"},
			}},
		},
		"RevisionNotFound": {
			reason: "A provider whose revision doesn't exist yet grants nothing until it does.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev},
				crds:      crds,
				lrs:       familyLocked,
			},
			want: want{resources: []Resource{{Group: "aws.example.org", Plural: "accounts"}}},
		},
		"ListLockRevisionsError": {
			reason: "We should return an error if we can't list LockRevisions.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev},
				listLRs:   errBoom,
			},
			want: want{err: cmpopts.AnyError},
		},
		"GetRevisionError": {
			reason: "We should return an error if we can't get the revision of a provider whose APIs a revision may use.",
			cluster: cluster{
				revisions: []v1.ProviderRevision{accountRev, familyRev},
				lrs:       familyLocked,
				getOther:  errBoom,
			},
			want: want{err: cmpopts.AnyError},
		},
		"ListCRDsError": {
			reason: "We should return an error if we can't list the CRDs of a provider whose APIs a revision may use.",
			cluster: cluster{
				revisions:  []v1.ProviderRevision{accountRev, familyRev, ec2Rev},
				crds:       crds,
				lrs:        familyLocked,
				listCRDsOf: map[types.UID]error{"ec2-1-uid": errBoom},
			},
			want: want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var got []Resource
			rec := &recorder{}
			r := NewReconciler(&fake.Manager{},
				WithLockRevisions(),
				WithRecorder(rec),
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
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.resources, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want resources, +got resources:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.events, rec.events, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want events, +got events:\n%s", tc.reason, diff)
			}
		})
	}
}

// A recorder records events.
type recorder struct {
	events []event.Event
}

func (r *recorder) Event(_ kruntime.Object, e event.Event) { r.events = append(r.events, e) }

func (r *recorder) WithAnnotations(_ ...string) event.Recorder { return r }

func TestEnqueueRequestForUsers(t *testing.T) {
	errBoom := errors.New("boom")

	lrs := []v1alpha1.LockRevision{lockRevision("a", 1, v1alpha1.ReasonCommitted,
		provider(account, "account", "account-1", dependsOn(v1.ProviderKind, "family")),
		provider(ec2, "ec2", "ec2-1", dependsOn(v1.ProviderKind, "family")),
		provider(family, "family", "family-1"),
		v1alpha1.LockedPackage{Kind: v1.FunctionKind, Name: "fn", Revision: "fn-1"},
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
	familyRev := providerRevision("family-1", family+":v1", nil)
	ec2Rev := providerRevision("ec2-1", ec2+":v1", nil)

	type args struct {
		handler func(e *EnqueueRequestForUsers, ctx context.Context, obj client.Object) []reconcile.Request
		obj     client.Object
		cluster cluster
	}

	cases := map[string]struct {
		reason string
		args   args
		want   []string
	}{
		"CRDOwnerAndUsers": {
			reason: "A change to a CRD reconciles the revision that owns it, and the revisions that may use its APIs.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForCRD,
				obj:     crd(revisionRef("family-1")),
				cluster: cluster{lrs: lrs},
			},
			want: []string{"account-1", "ec2-1", "family-1"},
		},
		"CRDEveryOwner": {
			reason: "A CRD owned by two revisions, as during a hand-off, reconciles both.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForCRD,
				obj:     crd(revisionRef("account-0"), revisionRef("account-1")),
				cluster: cluster{lrs: lrs},
			},
			want: []string{"account-0", "account-1", "ec2-1"},
		},
		"CRDNotOwnedByRevision": {
			reason: "A CRD that no provider revision owns, such as one an MRD generates, reconciles nothing.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForCRD,
				obj:     crd(metav1.OwnerReference{APIVersion: "apiextensions.crossplane.io/v1alpha1", Kind: "ManagedResourceDefinition", Name: "family-1"}),
				cluster: cluster{lrs: lrs},
			},
			want: nil,
		},
		"CRDListLockRevisionsError": {
			reason: "A change to a CRD reconciles its owner even if we can't list LockRevisions to find its users.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForCRD,
				obj:     crd(revisionRef("family-1")),
				cluster: cluster{lrs: lrs, listLRs: errBoom},
			},
			want: []string{"family-1"},
		},
		"ProviderRevisionWriters": {
			reason: "A change to a provider revision, such as it being created, reconciles the revisions that may write its APIs.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForProviderRevision,
				obj:     &familyRev,
				cluster: cluster{lrs: lrs},
			},
			want: []string{"account-1", "ec2-1"},
		},
		"ProviderRevisionReaders": {
			reason: "A change to a provider revision reconciles the revisions that may read its APIs.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForProviderRevision,
				obj:     &ec2Rev,
				cluster: cluster{lrs: lrs},
			},
			want: []string{"account-1"},
		},
		"ProviderRevisionListLockRevisionsError": {
			reason: "A change to a provider revision reconciles nothing if we can't list LockRevisions.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForProviderRevision,
				obj:     &familyRev,
				cluster: cluster{lrs: lrs, listLRs: errBoom},
			},
			want: nil,
		},
		"LockRevisionProviders": {
			reason: "A change to a LockRevision reconciles every provider revision it locks, and no other kind of revision.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForLockRevision,
				obj:     &lr,
			},
			want: []string{"account-1", "ec2-1", "family-1"},
		},
		"LockRevisionHandsOverFrom": {
			reason: "A change to a LockRevision reconciles the provider revisions it hands over from, which may use the APIs of those it hands over to.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForLockRevision,
				obj: func() client.Object {
					lr := withHandOffs(lockRevision("b", 2, v1alpha1.ReasonActivating, provider(account, "account", "account-2")),
						v1alpha1.HandOff{Kind: v1.ProviderKind, Name: "account", From: &v1alpha1.HandOffRevision{Package: "account", Revision: "account-1"}},
						v1alpha1.HandOff{Kind: v1.FunctionKind, Name: "fn", From: &v1alpha1.HandOffRevision{Package: "fn", Revision: "fn-1"}},
					)
					return &lr
				}(),
			},
			want: []string{"account-1", "account-2"},
		},
		"NotALockRevision": {
			reason: "The LockRevision handler ignores other objects.",
			args: args{
				handler: (*EnqueueRequestForUsers).ForLockRevision,
				obj:     &familyRev,
			},
			want: nil,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := &EnqueueRequestForUsers{client: tc.args.cluster.client("")}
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
