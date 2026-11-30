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

package manager

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// platformNeeds returns a platform package that depends on provider-nop at the
// supplied constraint.
func platformNeeds(constraint string) tagged {
	return tagged{source: platform, tag: "v1.0.0", pkg: &content.Package{Digest: dPlatform100, Meta: &pkgmetav1.Configuration{
		Spec: pkgmetav1.ConfigurationSpec{MetaSpec: pkgmetav1.MetaSpec{DependsOn: []pkgmetav1.Dependency{{Provider: new(nop), Version: constraint}}}},
	}}}
}

func TestAdopt(t *testing.T) {
	type params struct {
		client          test.MockClient
		fetcher         Fetcher
		checkedAdoption bool
	}
	type args struct {
		s *snapshot
	}
	type want struct {
		adopted         bool
		err             error
		writes          []write
		checkedAdoption bool
	}

	nopPkg := provider("provider-nop", nop+":v0.3.0")
	legacy := func(ref string, mods ...revMod) v1.PackageRevision {
		return providerRevision(nopPkg, "provider-nop-legacy", ref, 1, append([]revMod{activeRev()}, mods...)...)
	}
	lLegacy030 := locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, "provider-nop-legacy")
	lLegacy040 := locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, "provider-nop-legacy")
	nameLegacy030 := history.Name([]v1alpha1.LockedPackage{lLegacy030})
	nameLegacy040 := history.Name([]v1alpha1.LockedPackage{lLegacy040})

	// A configuration whose dependency the package manager installed.
	platformPkg := configuration("platform", platform+":v1.0.0")
	ccNopPkg := provider(ccNop, nop+":v0.3.0")
	dep := v1alpha1.LockedDependency{Package: nop, Type: new(plan.KindProvider), Constraints: ">=v0.3.0"}
	resolved := dep
	resolved.SatisfiedBy = ccNop
	resolved.MatchedBy = v1alpha1.MatchedByRepository
	resolved.ConstraintCheck = v1alpha1.ConstraintSatisfied
	withDeps := []v1alpha1.LockedPackage{
		locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.0.0", dPlatform100, "platform-legacy", resolved),
		locked(plan.KindProvider, ccNop, v1alpha1.InstalledByPackageManager, nop, "v0.3.0", dNop030, "ccnop-legacy"),
	}
	upgradeDep := v1alpha1.LockedDependency{Package: nop, Type: new(plan.KindProvider), Constraints: ">=v0.4.0"}
	unresolved := []v1alpha1.LockedPackage{
		locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.0.0", dPlatform100, "platform-legacy", upgradeDep),
		locked(plan.KindProvider, ccNop, v1alpha1.InstalledByPackageManager, nop, "v0.3.0", dNop030, "ccnop-legacy"),
	}
	depWrites := func(name string, pkgs []v1alpha1.LockedPackage) []write {
		return []write{
			{Verb: "Patch", Owner: FieldOwner, Object: configurationRevision(platformPkg, "platform-legacy", platform+":v1.0.0", 1, activeRev(), withDigest(dPlatform100))},
			{Verb: "Patch", Owner: FieldOwner, Object: providerRevision(ccNopPkg, "ccnop-legacy", nop+":v0.3.0", 1, activeRev(), withDigest(dNop030))},
			{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))},
			{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(name, 1, adoptedLR(), withPackages(pkgs...)))},
			{Verb: "UpdateStatus", Object: new(lockRevision(name, 1, adoptedLR(), withPackages(pkgs...), pending()))},
		}
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"AlreadyChecked": {
			reason: "Adoption is only checked once each time the package manager starts.",
			params: params{checkedAdoption: true},
			args:   args{s: &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{legacy(nop + ":v0.3.0")}}},
			want:   want{checkedAdoption: true},
		},
		"Activating": {
			reason: "A LockRevision that was activating when the package manager stopped shows it was this package manager that ran.",
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{legacy(nop + ":v0.3.0")},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lNop030)), lockRevision("lock-b", 2, activating(), withPackages(lNop040))},
			}},
			want: want{checkedAdoption: true},
		},
		"AboutToActivate": {
			reason: "A LockRevision about to activate shows it was this package manager that ran.",
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{legacy(nop + ":v0.3.0")},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lNop030)), lockRevision("lock-b", 2, pending(), withPackages(lNop040))},
			}},
			want: want{checkedAdoption: true},
		},
		"NoActive": {
			reason: "LockRevisions with none active show this package manager ran, but none has activated yet.",
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{legacy(nop + ":v0.3.0")},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, failed("boom"), withPackages(lNop030))},
			}},
			want: want{checkedAdoption: true},
		},
		"NothingRunning": {
			reason: "With nothing running there's nothing to adopt.",
			args:   args{s: &snapshot{packages: []v1.Package{nopPkg}}},
			want:   want{checkedAdoption: true},
		},
		"UpToDate": {
			reason: "With every running revision locked there's nothing to adopt.",
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1, activeRev(), withDigest(dNop030))},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lNop030))},
			}},
			want: want{checkedAdoption: true},
		},
		"First": {
			reason: "A control plane that starts using LockRevisions locks what runs, by digest, in an adopted LockRevision. Each running revision records the digest it runs.",
			params: params{fetcher: serving(nop030)},
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{legacy(nop + ":v0.3.0")},
			}},
			want: want{
				adopted: true,
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: legacy(nop+":v0.3.0", withDigest(dNop030))},
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameLegacy030, 1, adoptedLR(), withPackages(lLegacy030)))},
					{Verb: "UpdateStatus", Object: new(lockRevision(nameLegacy030, 1, adoptedLR(), withPackages(lLegacy030), pending()))},
				},
				checkedAdoption: true,
			},
		},
		"ChangedWhileStopped": {
			reason: "A revision another package manager activated while this one wasn't running is locked by a new adopted LockRevision, fetched by the digest it records.",
			params: params{fetcher: serving(nop040)},
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{legacy(nop+":v0.4.0", withDigest(dNop040)), providerRevision(nopPkg, rNop030, nop+":v0.3.0", 0)},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lNop030))},
			}},
			want: want{
				adopted: true,
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameLegacy040, 2, adoptedLR(), withPackages(lLegacy040)))},
					{Verb: "UpdateStatus", Object: new(lockRevision(nameLegacy040, 2, adoptedLR(), withPackages(lLegacy040), pending()))},
				},
				checkedAdoption: true,
			},
		},
		"ConflictingCopy": {
			reason: "A second copy of a locked repository that runs isn't stale. Adoption locked only one copy, and planning reports a conflict for the other.",
			args: args{s: &snapshot{
				packages: []v1.Package{provider(ccNop, nop+":v0.3.0"), nopPkg},
				revisions: []v1.PackageRevision{
					providerRevision(ccNopPkg, rCCNop030, nop+":v0.3.0", 1, activeRev()),
					legacy("registry.example.org/crossplane-contrib/provider-nop:v0.3.0"),
				},
				lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lCCNop030))},
			}},
			want: want{checkedAdoption: true},
		},
		"AlreadyLocked": {
			reason: "If adoption can lock nothing more than the active LockRevision does, because what's stale can't be fetched, it creates nothing.",
			params: params{fetcher: serving(nop030)},
			args: args{s: &snapshot{
				packages: []v1.Package{nopPkg, provider("provider-other", "xpkg.example.org/acme/unpullable:v1.0.0")},
				revisions: []v1.PackageRevision{
					providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1, activeRev(), withDigest(dNop030)),
					providerRevision(provider("provider-other", ""), "provider-other-legacy", "xpkg.example.org/acme/unpullable:v1.0.0", 1, activeRev()),
				},
				lrs: []v1alpha1.LockRevision{lockRevision(history.Name([]v1alpha1.LockedPackage{lNop030}), 1, committed(), withPackages(lNop030))},
			}},
			want: want{checkedAdoption: true},
		},
		"Skipped": {
			reason: "A running package adoption can't fetch is left out, and keeps running. The others are adopted.",
			params: params{fetcher: serving(nop030)},
			args: args{s: &snapshot{
				packages: []v1.Package{nopPkg, provider("provider-other", "xpkg.example.org/acme/unpullable:v1.0.0")},
				revisions: []v1.PackageRevision{
					legacy(nop + ":v0.3.0"),
					providerRevision(provider("provider-other", ""), "provider-other-legacy", "xpkg.example.org/acme/unpullable:v1.0.0", 1, activeRev()),
				},
			}},
			want: want{
				adopted: true,
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: legacy(nop+":v0.3.0", withDigest(dNop030))},
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameLegacy030, 1, adoptedLR(), withPackages(lLegacy030)))},
					{Verb: "UpdateStatus", Object: new(lockRevision(nameLegacy030, 1, adoptedLR(), withPackages(lLegacy030), pending()))},
				},
				checkedAdoption: true,
			},
		},
		"Dependencies": {
			reason: "A running dependency with the name the package manager derives is marked installed by it. Adoption resolves dependencies as planning will, so the first plan changes nothing.",
			params: params{fetcher: serving(platformNeeds(">=v0.3.0"), nop030)},
			args: args{s: &snapshot{
				packages:  []v1.Package{configuration("platform", platform+":v1.0.0"), provider(ccNop, nop+":v0.3.0")},
				revisions: []v1.PackageRevision{configurationRevision(platformPkg, "platform-legacy", platform+":v1.0.0", 1, activeRev()), providerRevision(ccNopPkg, "ccnop-legacy", nop+":v0.3.0", 1, activeRev())},
			}},
			want: want{
				adopted:         true,
				writes:          depWrites(history.Name(withDeps), withDeps),
				checkedAdoption: true,
			},
		},
		"DependenciesWouldChange": {
			reason: "If resolving dependencies as planning will would change a revision that runs, adoption locks what runs instead. Planning makes the change later.",
			params: params{fetcher: serving(platformNeeds(">=v0.4.0"), nop030, nop040)},
			args: args{s: &snapshot{
				packages:  []v1.Package{configuration("platform", platform+":v1.0.0"), provider(ccNop, nop+":v0.3.0")},
				revisions: []v1.PackageRevision{configurationRevision(platformPkg, "platform-legacy", platform+":v1.0.0", 1, activeRev()), providerRevision(ccNopPkg, "ccnop-legacy", nop+":v0.3.0", 1, activeRev())},
			}},
			want: want{
				adopted:         true,
				writes:          depWrites(history.Name(unresolved), unresolved),
				checkedAdoption: true,
			},
		},
		"MarkInstalledError": {
			reason: "We should return an error if we can't mark a package as installed by the package manager.",
			params: params{
				client: test.MockClient{MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					if _, ok := obj.(*v1.Provider); ok {
						return errBoom
					}
					return nil
				}},
				fetcher: serving(platformNeeds(">=v0.3.0"), nop030),
			},
			args: args{s: &snapshot{
				packages:  []v1.Package{configuration("platform", platform+":v1.0.0"), provider(ccNop, nop+":v0.3.0")},
				revisions: []v1.PackageRevision{configurationRevision(platformPkg, "platform-legacy", platform+":v1.0.0", 1, activeRev()), providerRevision(ccNopPkg, "ccnop-legacy", nop+":v0.3.0", 1, activeRev())},
			}},
			want: want{
				err:    errors.Wrapf(errBoom, "cannot mark Provider %s as installed by the package manager", ccNop),
				writes: depWrites(history.Name(withDeps), withDeps)[:3],
			},
		},
		"CreateError": {
			reason: "We should return an error if we can't create the adopted LockRevision. Adoption is checked again.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(errBoom)}, fetcher: serving(nop030)},
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{legacy(nop + ":v0.3.0")},
			}},
			want: want{
				err: errors.Wrapf(errBoom, "cannot create LockRevision %s", nameLegacy030),
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: legacy(nop+":v0.3.0", withDigest(dNop030))},
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameLegacy030, 1, adoptedLR(), withPackages(lLegacy030)))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, tc.params.fetcher)
			r.checkedAdoption = tc.params.checkedAdoption

			got, err := r.adopt(context.Background(), tc.args.s)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.adopt(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.adopted, got); diff != "" {
				t.Errorf("\n%s\nr.adopt(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.adopt(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.checkedAdoption, r.checkedAdoption); diff != "" {
				t.Errorf("\n%s\nr.adopt(...): -want checkedAdoption, +got checkedAdoption:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRunning(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		s      *snapshot
		locked map[plan.Key]v1alpha1.LockedPackage
	}
	type want struct {
		running []plan.Running
		sourced []string
		stale   bool
	}

	nopPkg := provider("provider-nop", nop+":v0.4.0")
	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	ccNopKey := plan.Key{Kind: plan.KindProvider, Name: ccNop}
	running030 := providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1, activeRev(), withDigest(dNop030))
	run030 := plan.Running{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.0", Digest: dNop030, Revision: rNop030}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Locked": {
			reason: "A package that runs the revision the active LockRevision locks isn't stale.",
			args: args{
				s:      &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{running030}},
				locked: map[plan.Key]v1alpha1.LockedPackage{nopKey: lNop030},
			},
			want: want{running: []plan.Running{run030}, sourced: []string{"provider-nop"}},
		},
		"OtherRevision": {
			reason: "A package that runs another revision than the one the active LockRevision locks is stale.",
			args: args{
				s:      &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{running030}},
				locked: map[plan.Key]v1alpha1.LockedPackage{nopKey: lNop040},
			},
			want: want{running: []plan.Running{run030}, sourced: []string{"provider-nop"}, stale: true},
		},
		"NotLocked": {
			reason: "A package that runs, but that the active LockRevision doesn't lock, is stale.",
			args: args{
				s: &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{running030}},
			},
			want: want{running: []plan.Running{run030}, sourced: []string{"provider-nop"}, stale: true},
		},
		"RepositoryLocked": {
			reason: "A package that runs from a repository the active LockRevision locks for another package of its kind, from any registry, is a conflicting copy. It isn't stale.",
			args: args{
				s:      &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{providerRevision(nopPkg, rNop030, "registry.example.org/crossplane-contrib/provider-nop:v0.3.0", 1, activeRev())}},
				locked: map[plan.Key]v1alpha1.LockedPackage{ccNopKey: lCCNop030},
			},
			want: want{
				running: []plan.Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: "registry.example.org/crossplane-contrib/provider-nop:v0.3.0", Revision: rNop030}},
				sourced: []string{"provider-nop"},
			},
		},
		"RepositoryLockedForOtherKind": {
			reason: "A repository locked for another kind of package doesn't make a package a conflicting copy.",
			args: args{
				s: &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{running030}},
				locked: map[plan.Key]v1alpha1.LockedPackage{
					{Kind: plan.KindFunction, Name: ccNop}: locked(plan.KindFunction, ccNop, v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, rCCNop030),
				},
			},
			want: want{running: []plan.Running{run030}, sourced: []string{"provider-nop"}, stale: true},
		},
		"NotRunning": {
			reason: "A package with no active revision runs nothing, but has a source.",
			args: args{
				s: &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1)}},
			},
			want: want{sourced: []string{"provider-nop"}},
		},
		"SkipsDeletedAndSourceless": {
			reason: "Deleted packages, and Functions without a source, are ignored.",
			args: args{
				s: &snapshot{
					packages: []v1.Package{provider("provider-nop", nop+":v0.3.0", deletedPkg()), function("function-dummy", "")},
					revisions: []v1.PackageRevision{
						running030,
						functionRevision(function("function-dummy", ""), rDummy, dummy+":v0.4.0", 1, activeRev()),
					},
				},
			},
		},
		"Controls": {
			reason: "A running revision controls its objects if it controls the first object it installed.",
			params: params{client: test.MockClient{MockGet: test.NewMockGetFn(nil, func(o client.Object) error {
				o.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision", Name: rNop030, UID: "rev-uid", Controller: new(true)}})
				return nil
			})}},
			args: args{
				s: &snapshot{packages: []v1.Package{nopPkg}, revisions: []v1.PackageRevision{providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1, activeRev(), withDigest(dNop030), func(r v1.PackageRevision) {
					r.SetUID("rev-uid")
					r.GetPackageRevisionStatus().ObjectRefs = []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "nopresources.nop.crossplane.io"}}
				})}},
				locked: map[plan.Key]v1alpha1.LockedPackage{nopKey: lNop030},
			},
			want: want{
				running: []plan.Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.0", Digest: dNop030, Revision: rNop030, Controls: true}},
				sourced: []string{"provider-nop"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(&recorder{MockClient: tc.params.client}, nil)

			running, sourced, stale := r.running(context.Background(), tc.args.s, tc.args.locked)
			names := make([]string, 0, len(sourced))
			for _, p := range sourced {
				names = append(names, p.GetName())
			}
			if diff := cmp.Diff(tc.want.running, running, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.running(...): -want running, +got running:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.sourced, names, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.running(...): -want sourced, +got sourced:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.stale, stale); diff != "" {
				t.Errorf("\n%s\nr.running(...): -want stale, +got stale:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestControls(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		rev v1.PackageRevision
	}
	type want struct {
		controls bool
	}

	nopPkg := provider("provider-nop", nop+":v0.4.0")
	withRefs := func(r v1.PackageRevision) {
		r.SetUID("rev-uid")
		r.GetPackageRevisionStatus().ObjectRefs = []xpv2.TypedReference{
			{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "first"},
			{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "second"},
		}
	}
	// owned returns a MockGetFn that gets the first object, with the supplied
	// owner reference.
	owned := func(ref metav1.OwnerReference) test.MockGetFn {
		return func(_ context.Context, key client.ObjectKey, o client.Object) error {
			if key.Name != "first" || o.(*unstructured.Unstructured).GetKind() != "CustomResourceDefinition" {
				return errBoom
			}
			o.SetOwnerReferences([]metav1.OwnerReference{ref})
			return nil
		}
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"NoObjects": {
			reason: "A revision that installed nothing controls nothing.",
			args:   args{rev: providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1)},
			want:   want{controls: false},
		},
		"GetError": {
			reason: "A revision whose first object can't be got isn't known to control it.",
			params: params{client: test.MockClient{MockGet: test.NewMockGetFn(errBoom)}},
			args:   args{rev: providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1, withRefs)},
			want:   want{controls: false},
		},
		"Controls": {
			reason: "A revision that controls the first object it installed controls its objects.",
			params: params{client: test.MockClient{MockGet: owned(metav1.OwnerReference{UID: "rev-uid", Controller: new(true)})}},
			args:   args{rev: providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1, withRefs)},
			want:   want{controls: true},
		},
		"Owns": {
			reason: "A revision that owns, but doesn't control, the first object it installed doesn't control its objects.",
			params: params{client: test.MockClient{MockGet: owned(metav1.OwnerReference{UID: "rev-uid"})}},
			args:   args{rev: providerRevision(nopPkg, rNop030, nop+":v0.3.0", 1, withRefs)},
			want:   want{controls: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(&recorder{MockClient: tc.params.client}, nil)

			got := r.controls(context.Background(), tc.args.rev)
			if diff := cmp.Diff(tc.want.controls, got); diff != "" {
				t.Errorf("\n%s\nr.controls(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRunningRevision(t *testing.T) {
	type args struct {
		s *snapshot
		p v1.Package
	}
	type want struct {
		name string
	}

	nopPkg := provider("provider-nop", nop+":v0.4.0")

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Newest": {
			reason: "The newest active revision the package controls runs, for example while activation hands a runtime over. Inactive revisions, those of another kind, and those it doesn't control don't.",
			args: args{p: nopPkg, s: &snapshot{revisions: []v1.PackageRevision{
				providerRevision(nopPkg, "rev-1", nop+":v0.3.0", 1, activeRev()),
				providerRevision(nopPkg, "rev-3", nop+":v0.4.0", 3, activeRev()),
				providerRevision(nopPkg, "rev-2", nop+":v0.4.0", 2, activeRev()),
				providerRevision(nopPkg, "rev-4", nop+":v0.4.0", 4),
				providerRevision(nopPkg, "rev-5", nop+":v0.4.0", 5, activeRev(), notControlled()),
				configurationRevision(nopPkg, "rev-6", nop+":v0.4.0", 6, activeRev()),
				providerRevision(provider("other", nop+":v0.4.0"), "rev-7", nop+":v0.4.0", 7, activeRev()),
			}}},
			want: want{name: "rev-3"},
		},
		"None": {
			reason: "A package with no active revision runs nothing.",
			args:   args{p: nopPkg, s: &snapshot{revisions: []v1.PackageRevision{providerRevision(nopPkg, "rev-1", nop+":v0.3.0", 1)}}},
			want:   want{name: ""},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ""
			if rev := runningRevision(tc.args.s, tc.args.p); rev != nil {
				got = rev.GetName()
			}
			if diff := cmp.Diff(tc.want.name, got); diff != "" {
				t.Errorf("\n%s\nrunningRevision(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSameRevisions(t *testing.T) {
	type args struct {
		a []v1alpha1.LockedPackage
		b []v1alpha1.LockedPackage
	}
	type want struct {
		same bool
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Same": {
			reason: "The same packages at the same revisions are the same, whatever their order.",
			args:   args{a: []v1alpha1.LockedPackage{lNop030, lPlatform100}, b: []v1alpha1.LockedPackage{lPlatform100, lNop030}},
			want:   want{same: true},
		},
		"SameIgnoringDependencies": {
			reason: "Packages that differ only in their dependencies are the same.",
			args: args{
				a: []v1alpha1.LockedPackage{lNop030, locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.0.0", dPlatform100, rPlatform100)},
				b: []v1alpha1.LockedPackage{lPlatform100, lNop030},
			},
			want: want{same: true},
		},
		"OtherRevision": {
			reason: "A package at another revision isn't the same.",
			args:   args{a: []v1alpha1.LockedPackage{lNop030}, b: []v1alpha1.LockedPackage{lNop040}},
			want:   want{same: false},
		},
		"OtherPackage": {
			reason: "Another package isn't the same.",
			args:   args{a: []v1alpha1.LockedPackage{lNop030}, b: []v1alpha1.LockedPackage{lCCNop030}},
			want:   want{same: false},
		},
		"MorePackages": {
			reason: "More packages aren't the same.",
			args:   args{a: []v1alpha1.LockedPackage{lNop030}, b: []v1alpha1.LockedPackage{lNop030, lCCNop030}},
			want:   want{same: false},
		},
		"Empty": {
			reason: "No packages are the same as no packages.",
			args:   args{},
			want:   want{same: true},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := sameRevisions(tc.args.a, tc.args.b)
			if diff := cmp.Diff(tc.want.same, got); diff != "" {
				t.Errorf("\n%s\nsameRevisions(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestLockedRepository(t *testing.T) {
	type args struct {
		locked map[plan.Key]v1alpha1.LockedPackage
		kind   string
		ref    string
	}
	type want struct {
		locked bool
	}

	lockedCCNop := map[plan.Key]v1alpha1.LockedPackage{{Kind: plan.KindProvider, Name: ccNop}: lCCNop030}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"SameRepository": {
			reason: "A package of the same kind from the same repository is locked.",
			args:   args{locked: lockedCCNop, kind: plan.KindProvider, ref: nop + ":v0.4.0"},
			want:   want{locked: true},
		},
		"OtherRegistry": {
			reason: "A repository's identity ignores its registry.",
			args:   args{locked: lockedCCNop, kind: plan.KindProvider, ref: "registry.example.org/crossplane-contrib/provider-nop:v0.4.0"},
			want:   want{locked: true},
		},
		"OtherKind": {
			reason: "A package of another kind from the same repository doesn't count.",
			args:   args{locked: lockedCCNop, kind: plan.KindFunction, ref: nop + ":v0.4.0"},
			want:   want{locked: false},
		},
		"OtherRepository": {
			reason: "A package from another repository doesn't count.",
			args:   args{locked: lockedCCNop, kind: plan.KindProvider, ref: platform + ":v1.0.0"},
			want:   want{locked: false},
		},
		"InvalidRef": {
			reason: "An invalid reference's repository isn't locked.",
			args:   args{locked: lockedCCNop, kind: plan.KindProvider, ref: "not a ref"},
			want:   want{locked: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := lockedRepository(tc.args.locked, tc.args.kind, tc.args.ref)
			if diff := cmp.Diff(tc.want.locked, got); diff != "" {
				t.Errorf("\n%s\nlockedRepository(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestMarkInstalled(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		p v1.Package
	}
	type want struct {
		err    error
		writes []write
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Unmarked": {
			reason: "A package is labelled as installed by the package manager, and annotated with the spec.package it installed.",
			args:   args{p: provider(ccNop, nop+":v0.3.0")},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))},
			}},
		},
		"Marked": {
			reason: "A package that's already marked isn't patched.",
			args:   args{p: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))},
		},
		"AnnotationStale": {
			reason: "A package whose annotation names another spec.package is annotated again.",
			args:   args{p: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.2.0"))},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))},
			}},
		},
		"PatchError": {
			reason: "We should return an error if we can't mark a package.",
			params: params{client: test.MockClient{MockPatch: test.NewMockPatchFn(errBoom)}},
			args:   args{p: provider(ccNop, nop+":v0.3.0")},
			want: want{
				err: errors.Wrapf(errBoom, "cannot mark Provider %s as installed by the package manager", ccNop),
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.markInstalled(context.Background(), tc.args.p)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.markInstalled(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.markInstalled(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}
