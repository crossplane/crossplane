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

package adoption

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/manager"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// Repositories.
const (
	nop          = "xpkg.upbound.io/crossplane-contrib/provider-nop"
	dependsOnNop = "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop"
	familyAWS    = "xpkg.crossplane.io/crossplane-contrib/provider-family-aws"
	upFamilyAWS  = "xpkg.upbound.io/upbound/provider-family-aws"
	unpullable   = "xpkg.example.org/acme/unpullable"
)

// Digests.
const (
	dNop021      = "sha256:2100000000000000000000000000000000000000000000000000000000000000"
	dNop031      = "sha256:3100000000000000000000000000000000000000000000000000000000000000"
	dNop040      = "sha256:4000000000000000000000000000000000000000000000000000000000000000"
	dDepNop021   = "sha256:d210000000000000000000000000000000000000000000000000000000000000"
	dFamily290   = "sha256:f290000000000000000000000000000000000000000000000000000000000000"
	dUpFamily290 = "sha256:e290000000000000000000000000000000000000000000000000000000000000"
)

var (
	runtimeDefaults = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default"}
	configDefaults  = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent"}
	nopAPIs         = []string{"nopresources.nop.crossplane.io"}
	familyAPIs      = []string{"providerconfigs.aws.upbound.io"}
)

// A registry serves the contents of packages by reference.
type registry map[string]plan.Contents

func (r registry) Get(_ context.Context, ref string, _ ...string) (plan.Contents, error) {
	c, ok := r[ref]
	if !ok {
		return plan.Contents{}, errors.Errorf("%s: not found", ref)
	}
	return c, nil
}

func (r registry) Versions(_ context.Context, _ string, _ ...string) ([]string, error) {
	return nil, errors.New("listing tags isn't supported")
}

func reg() registry {
	r := registry{}
	add := func(source, tag string, c plan.Contents) {
		r[plan.Ref(source, tag)] = c
		r[plan.Ref(source, c.Digest)] = c
	}
	add(nop, "v0.2.1", plan.Contents{Digest: dNop021, Kind: plan.KindProvider, APIs: nopAPIs})
	add(nop, "v0.3.1", plan.Contents{Digest: dNop031, Kind: plan.KindProvider, APIs: nopAPIs})
	add(nop, "v0.4.0", plan.Contents{Digest: dNop040, Kind: plan.KindProvider, APIs: nopAPIs})
	add(dependsOnNop, "v0.2.1", plan.Contents{Digest: dDepNop021, Kind: plan.KindConfiguration, Dependencies: []pkgmetav1.Dependency{{Provider: new(nop), Version: "v0.2.1"}}})
	add(familyAWS, "v2.9.0", plan.Contents{Digest: dFamily290, Kind: plan.KindProvider, APIs: familyAPIs})
	add(upFamilyAWS, "v2.9.0", plan.Contents{Digest: dUpFamily290, Kind: plan.KindProvider, APIs: familyAPIs})
	return r
}

func TestLock(t *testing.T) {
	type args struct {
		running []Running
	}
	type want struct {
		pkgs    []v1alpha1.LockedPackage
		skipped []plan.Key
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"RootAndDependency": {
			reason: "A package with the derived name that another running package depends on was installed by the package manager. Each keeps the revision it runs, with its settings, and pins the digest its tag resolves to. Nothing resolves dependencies yet.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
				{Kind: plan.KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", Revision: "depends-on-provider-nop-0123456789ab", Settings: configDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{
					APIVersion: plan.APIVersion, Kind: plan.KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-0123456789ab", Settings: configDefaults,
					Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(plan.KindProvider), Constraints: "v0.2.1"}},
				},
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"DerivedNameNobodyDependsOn": {
			reason: "A package with the derived name that no running package depends on was installed by a user.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"RecordedDigest": {
			reason: "A package whose revision records a digest is fetched by that digest. Its tag may have moved.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Digest: dNop031, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop031, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"CopiesFromOneRepository": {
			reason: "Of two running packages from the same repository, only the one whose revision controls its objects is locked.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults},
				{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"CopiesFromTwoRepositories": {
			reason: "Of two running packages from different repositories that define the same APIs, only the one whose revision controls its objects is locked.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, Controls: true},
				{Kind: plan.KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", Revision: "upbound-provider-family-aws-0123456789ab", Settings: runtimeDefaults},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, APIs: familyAPIs},
			}},
		},
		"CannotFetch": {
			reason: "Adoption skips a running package the registry can't serve, and locks the rest.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "unpullable", Ref: unpullable + ":v1.0.0", Revision: "unpullable-0123456789ab", Settings: runtimeDefaults, Controls: true},
				{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{
				pkgs: []v1alpha1.LockedPackage{
					{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
				},
				skipped: []plan.Key{{Kind: plan.KindProvider, Name: "unpullable"}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, skipped := Lock(t.Context(), tc.args.running, reg())
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLock(...): -want, +got:\n%s", tc.reason, diff)
			}
			keys := slices.SortedFunc(maps.Keys(skipped), func(a, b plan.Key) int { return compare(a.String(), b.String()) })
			if diff := cmp.Diff(tc.want.skipped, keys, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLock(...): skipped -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func TestStale(t *testing.T) {
	lNop := v1alpha1.LockedPackage{Kind: plan.KindProvider, Name: "provider-nop", Source: nop, Revision: "provider-nop-a", APIs: nopAPIs}
	lFamily := v1alpha1.LockedPackage{Kind: plan.KindProvider, Name: "provider-family-aws", Source: familyAWS, Revision: "provider-family-aws-a", APIs: familyAPIs}

	type args struct {
		running []Running
		locked  []v1alpha1.LockedPackage
	}
	type want struct {
		stale bool
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Locked": {
			reason: "Every package runs the revision the active LockRevision locks.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-a"}},
				locked:  []v1alpha1.LockedPackage{lNop},
			},
			want: want{stale: false},
		},
		"OtherRevision": {
			reason: "A package runs a revision the active LockRevision doesn't lock, for example because another package manager upgraded it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.5.0", Revision: "provider-nop-b"}},
				locked:  []v1alpha1.LockedPackage{lNop},
			},
			want: want{stale: true},
		},
		"NewPackage": {
			reason: "A package the active LockRevision doesn't lock runs, for example because another package manager installed it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-a"}},
			},
			want: want{stale: true},
		},
		"CopyFromSameRepository": {
			reason: "A copy of a locked package from the same repository runs unlocked. Adoption wouldn't lock it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.4.0", Revision: "crossplane-contrib-provider-nop-a"}},
				locked:  []v1alpha1.LockedPackage{lNop},
			},
			want: want{stale: false},
		},
		"CopyFromOtherRepository": {
			reason: "A copy of a locked package that defines the same APIs runs unlocked. Adoption wouldn't lock it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", Revision: "upbound-provider-family-aws-a", APIs: familyAPIs}},
				locked:  []v1alpha1.LockedPackage{lFamily},
			},
			want: want{stale: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			locked := map[plan.Key]v1alpha1.LockedPackage{}
			for _, l := range tc.args.locked {
				locked[plan.KeyOf(l)] = l
			}
			if diff := cmp.Diff(tc.want.stale, Stale(tc.args.running, locked)); diff != "" {
				t.Errorf("\n%s\nStale(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestAdoptOnce(t *testing.T) {
	// The provider runs a revision another package manager created, and
	// controls the objects it installs.
	nopPkg := func(labels map[string]string) *v1.Provider {
		p := &v1.Provider{}
		p.SetName("crossplane-contrib-provider-nop")
		p.SetUID("nop")
		p.SetLabels(labels)
		p.Spec.Package = nop + ":v0.2.1"
		return p
	}
	cfgPkg := &v1.Configuration{}
	cfgPkg.SetName("depends-on-provider-nop")
	cfgPkg.SetUID("cfg")
	cfgPkg.Spec.Package = dependsOnNop + ":v0.2.1"

	nopRev := func(p *v1.Provider, digest string) *v1.ProviderRevision {
		r := &v1.ProviderRevision{}
		r.SetName("crossplane-contrib-provider-nop-0123456789ab")
		r.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ProviderKind, Name: p.GetName(), UID: p.GetUID(), Controller: new(true)}})
		if digest != "" {
			r.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: digest})
		}
		r.Spec.Package = nop + ":v0.2.1"
		r.Spec.DesiredState = v1.PackageRevisionActive
		r.Spec.Revision = 1
		r.Status.ObjectRefs = []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "nopresources.nop.crossplane.io"}}
		return r
	}
	cfgRev := &v1.ConfigurationRevision{}
	cfgRev.SetName("depends-on-provider-nop-0123456789ab")
	cfgRev.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ConfigurationKind, Name: cfgPkg.GetName(), UID: cfgPkg.GetUID(), Controller: new(true)}})
	cfgRev.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: dDepNop021})
	cfgRev.Spec.Package = dependsOnNop + ":v0.2.1"
	cfgRev.Spec.DesiredState = v1.PackageRevisionActive
	cfgRev.Spec.Revision = 1

	lNop := v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs}
	lCfg := v1alpha1.LockedPackage{
		APIVersion: plan.APIVersion, Kind: plan.KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-0123456789ab", Settings: configDefaults,
		Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(plan.KindProvider), Constraints: "v0.2.1"}},
	}
	committed := func(name string, rev int64, pkgs ...v1alpha1.LockedPackage) v1alpha1.LockRevision {
		lr := v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: rev, DesiredState: v1alpha1.LockRevisionActive, Packages: pkgs}}
		lr.SetName(name)
		lr.Status.Phase = v1alpha1.PhaseDone
		lr.SetConditions(v1alpha1.Committed())
		return lr
	}

	type world struct {
		pkgs          []v1.Package
		revs          []v1.PackageRevision
		lockRevisions []v1alpha1.LockRevision
	}
	type want struct {
		err     error
		created []v1alpha1.LockRevision
		patched []string
	}

	cases := map[string]struct {
		reason string
		w      world
		want   want
	}{
		"Adopts": {
			reason: "Adoption locks what runs, pins each revision's digest, and marks the packages the package manager installed.",
			w: world{
				pkgs: []v1.Package{nopPkg(nil), cfgPkg},
				revs: []v1.PackageRevision{nopRev(nopPkg(nil), ""), cfgRev},
			},
			want: want{
				created: []v1alpha1.LockRevision{func() v1alpha1.LockRevision {
					lr := v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: 1, DesiredState: v1alpha1.LockRevisionActive, Origin: v1alpha1.LockRevisionAdopted, Packages: []v1alpha1.LockedPackage{lCfg, lNop}}}
					lr.SetName("lock-1")
					return lr
				}()},
				patched: []string{"crossplane-contrib-provider-nop-0123456789ab", "crossplane-contrib-provider-nop"},
			},
		},
		"AlreadyLocked": {
			reason: "Adoption does nothing when the active LockRevision locks every revision that runs.",
			w: world{
				pkgs:          []v1.Package{nopPkg(nil), cfgPkg},
				revs:          []v1.PackageRevision{nopRev(nopPkg(nil), dNop021), cfgRev},
				lockRevisions: []v1alpha1.LockRevision{committed("lock-1", 1, lCfg, lNop)},
			},
		},
		"KeepsWhoInstalledLockedPackages": {
			reason: "A package the active LockRevision locks keeps whoever installed it. Adoption doesn't mark a package a user took over as the package manager's again.",
			w: world{
				pkgs: []v1.Package{nopPkg(nil), cfgPkg},
				revs: []v1.PackageRevision{nopRev(nopPkg(nil), dNop021), cfgRev},
				lockRevisions: []v1alpha1.LockRevision{committed("lock-1", 1, lCfg, func() v1alpha1.LockedPackage {
					l := lNop
					l.Revision = "crossplane-contrib-provider-nop-older"
					return l
				}())},
			},
			want: want{
				created: []v1alpha1.LockRevision{func() v1alpha1.LockRevision {
					user := lNop
					user.InstalledBy = v1alpha1.InstalledByUser
					lr := v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: 2, DesiredState: v1alpha1.LockRevisionActive, Origin: v1alpha1.LockRevisionAdopted, Base: "lock-1", Packages: []v1alpha1.LockedPackage{lCfg, user}}}
					lr.SetName("lock-2")
					return lr
				}()},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var created []v1alpha1.LockRevision
			var patched []string
			c := &test.MockClient{
				MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
					// The revision controls the object it installed.
					obj.SetOwnerReferences([]metav1.OwnerReference{{Name: "crossplane-contrib-provider-nop-0123456789ab", UID: types.UID(""), Controller: new(true)}})
					return nil
				},
				MockList: func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
					switch l := list.(type) {
					case *v1.ProviderList:
						for _, p := range tc.w.pkgs {
							if pp, ok := p.(*v1.Provider); ok {
								l.Items = append(l.Items, *pp.DeepCopy())
							}
						}
					case *v1.ConfigurationList:
						for _, p := range tc.w.pkgs {
							if pp, ok := p.(*v1.Configuration); ok {
								l.Items = append(l.Items, *pp.DeepCopy())
							}
						}
					case *v1.ProviderRevisionList:
						for _, r := range tc.w.revs {
							if rr, ok := r.(*v1.ProviderRevision); ok {
								l.Items = append(l.Items, *rr.DeepCopy())
							}
						}
					case *v1.ConfigurationRevisionList:
						for _, r := range tc.w.revs {
							if rr, ok := r.(*v1.ConfigurationRevision); ok {
								l.Items = append(l.Items, *rr.DeepCopy())
							}
						}
					case *v1alpha1.LockRevisionList:
						l.Items = append(l.Items, tc.w.lockRevisions...)
					}
					return nil
				},
				MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
					created = append(created, *obj.(*v1alpha1.LockRevision))
					return nil
				},
				MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					patched = append(patched, obj.GetName())
					return nil
				},
			}
			// Resolving dependencies would satisfy the configuration's,
			// but here it changes nothing, so adoption locks what runs.
			p := manager.PlannerFn(func(_ context.Context, in plan.Input) plan.Plan { return plan.Plan{Packages: in.Installed} })
			err := NewAdopter(c, reg(), p).AdoptOnce(t.Context())
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nAdoptOnce(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.created, created, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdoptOnce(...): -want created, +got created:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.patched, patched, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdoptOnce(...): -want patched, +got patched:\n%s", tc.reason, diff)
			}
		})
	}
}
