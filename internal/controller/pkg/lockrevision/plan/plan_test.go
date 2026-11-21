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

package plan

import (
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

// Repositories in the test registry.
const (
	nop          = "xpkg.upbound.io/crossplane-contrib/provider-nop"
	nopMirror    = "registry.example.org/crossplane-contrib/provider-nop"
	dependsOnNop = "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop"
	platform     = "xpkg.example.org/acme/platform"
	familyAWS    = "xpkg.crossplane.io/crossplane-contrib/provider-family-aws"
	upFamilyAWS  = "xpkg.upbound.io/upbound/provider-family-aws"
	account      = "xpkg.crossplane.io/crossplane-contrib/provider-aws-account"
	upAccount    = "xpkg.upbound.io/upbound/provider-aws-account"
	halfFamily   = "xpkg.example.org/acme/provider-half-family"
	dummy        = "xpkg.crossplane.io/crossplane-contrib/function-dummy"
	fnUpgrade    = "xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade"
	dependsOnDig = "xpkg.upbound.io/crossplane/e2e-depends-on-digest"
	cycleA       = "xpkg.example.org/acme/cycle-a"
	cycleB       = "xpkg.example.org/acme/cycle-b"
	unpullable   = "xpkg.example.org/acme/unpullable"
	acmeDummy    = "xpkg.example.org/acme/function-dummy"
	pinsOther    = "xpkg.example.org/acme/pins-other-digest"
	capped       = "xpkg.example.org/acme/capped"
	future       = "xpkg.example.org/acme/future"
	needsDep     = "xpkg.example.org/acme/needs-unpullable"
)

// Digests in the test registry. Each is a sha256 of its name.
const (
	dNop020       = "sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48"
	dNop021       = "sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904"
	dNop030       = "sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f"
	dNop031       = "sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6"
	dNop040       = "sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331"
	dDepNop021    = "sha256:625c5dd6622ebd413e77ddbf25328636c9e954d359d51743a79870b725cde39f"
	dDepNop031    = "sha256:7a6c868cdc1aab504b69c56b383c268c6496768a424cf874282619aca386403e"
	dPlatform100  = "sha256:1000000000000000000000000000000000000000000000000000000000000000"
	dPlatform110  = "sha256:1100000000000000000000000000000000000000000000000000000000000000"
	dPlatform200  = "sha256:2000000000000000000000000000000000000000000000000000000000000000"
	dFamily290    = "sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505"
	dUpFamily290  = "sha256:5457f69a027d65ecdcd1bfdd3fe1c1be9863e3548198173aea9da71bf7068062"
	dAccount290   = "sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9"
	dUpAccount290 = "sha256:3000000000000000000000000000000000000000000000000000000000000000"
	dHalfFamily   = "sha256:4000000000000000000000000000000000000000000000000000000000000000"
	dDummy040     = "sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae"
	dDummy041     = "sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727"
	dFnUpgrade010 = "sha256:1f8db177abb49b42b57e6311066e415cb3cb0874c6a5130e59932ef1e234c406"
	dDependsOnDig = "sha256:525f9fb3824473d64645498031c8ec78292d9d2f25d8db5b0c01b3f7cb9f13a1"
	dCycleA       = "sha256:5000000000000000000000000000000000000000000000000000000000000000"
	dCycleB       = "sha256:6000000000000000000000000000000000000000000000000000000000000000"
	dNeedsDep     = "sha256:7000000000000000000000000000000000000000000000000000000000000000"
	dAcmeDummy    = "sha256:8000000000000000000000000000000000000000000000000000000000000000"
	dPinsOther    = "sha256:9000000000000000000000000000000000000000000000000000000000000000"
	dCapped       = "sha256:a000000000000000000000000000000000000000000000000000000000000000"
	dFuture       = "sha256:b000000000000000000000000000000000000000000000000000000000000000"
)

// Revision names. See TestCompute for why they're pinned.
const (
	rNop031          = "provider-nop-5c622d6dc9d3"
	rNop040          = "provider-nop-ca19546fb900"
	rNopCustom040    = "provider-nop-39cd47907a3b"
	rNopAlways031    = "provider-nop-bdefae10685f"
	rNopAlways040    = "provider-nop-b139be2d421b"
	rCoolNop030      = "cool-provider-f5cfb79fa71f"
	rCCNop020        = "crossplane-contrib-provider-nop-9ecd1479981c"
	rCCNop021        = "crossplane-contrib-provider-nop-d11d9c20edea"
	rCCNop030        = "crossplane-contrib-provider-nop-f5cfb79fa71f"
	rCCNop031        = "crossplane-contrib-provider-nop-5c622d6dc9d3"
	rCCNop040        = "crossplane-contrib-provider-nop-ca19546fb900"
	rCCNopHalf       = "crossplane-contrib-provider-nop-8470b631d655"
	hashedNop        = "crossplane-contrib-provider-nop-2db74c"
	rHashedNop021    = "crossplane-contrib-provider-nop-2db74c-d11d9c20edea"
	rDepNop021       = "depends-on-provider-nop-4a2da45660a3"
	rDepNopSkip021   = "depends-on-provider-nop-981ea62b2455"
	rDepNop031       = "depends-on-provider-nop-e992faa218f5"
	rPlatform100     = "platform-f7d6aa91a492"
	rPlatform110     = "platform-1e8b954a362d"
	rFamily290       = "provider-family-aws-a2c565c16e65"
	rFamilyIgnore290 = "provider-family-aws-312c1b2f8b63"
	rCCFamilyUp290   = "crossplane-contrib-provider-family-aws-18691d0cbf0e"
	rCCFamilyCreds   = "crossplane-contrib-provider-family-aws-ee6781b34801"
	rUpFamilyCreds   = "upbound-provider-family-aws-0ef9791a6b25"
	rAccount290      = "provider-aws-account-c13b753442c1"
	rUpAccount290    = "provider-aws-account-ea7fc2ce2370"
	rHalfFamily      = "provider-half-family-8470b631d655"
	rDummy041        = "function-dummy-d516867b8488"
	rCCDummy040      = "crossplane-contrib-function-dummy-f90e7bbb3e49"
	rCCDummyAcme     = "crossplane-contrib-function-dummy-084e8e5f684c"
	rFnUpgrade010    = "composition-function-upgrade-76c5f67adc52"
	rCapped          = "zcapped-7c56f0f1deea"
	rZFunction041    = "zfunction-d516867b8488"
	rDependsOnDig    = "depends-on-digest-91913b5de202"
)

var familyAPIs = []string{
	"clusterproviderconfigs.aws.m.upbound.io",
	"providerconfigs.aws.m.upbound.io",
	"providerconfigs.aws.upbound.io",
	"providerconfigusages.aws.m.upbound.io",
	"providerconfigusages.aws.upbound.io",
}

// A fakeRegistry serves the contents of packages by reference, and their
// tags by repository. Requests for anything else fail, which shows planning
// didn't ask for it.
type fakeRegistry struct {
	refs map[string]Contents
	tags map[string][]string
	fail map[string]bool
}

func (r fakeRegistry) Get(ref string) (Contents, error) {
	src, _, _ := ParseRef(ref)
	if r.fail[src] {
		return Contents{}, errors.Errorf("%s: 403 Forbidden", ref)
	}
	c, ok := r.refs[ref]
	if !ok {
		return Contents{}, errors.Errorf("%s: not found", ref)
	}
	return c, nil
}

func (r fakeRegistry) Versions(source string) ([]string, error) {
	if r.fail[source] {
		return nil, errors.Errorf("%s: 403 Forbidden", source)
	}
	return r.tags[source], nil
}

// registry returns the registry every case starts with. Each package is
// served by its tag and by its digest.
func registry() fakeRegistry {
	r := fakeRegistry{refs: map[string]Contents{}, tags: map[string][]string{}, fail: map[string]bool{}}
	add := func(source, tag string, c Contents) {
		r.refs[Ref(source, tag)] = c
		r.refs[Ref(source, c.Digest)] = c
		r.tags[source] = append(r.tags[source], tag)
	}
	nopAPIs := []string{"nopresources.nop.crossplane.io"}

	for tag, d := range map[string]string{"v0.2.0": dNop020, "v0.2.1": dNop021, "v0.3.0": dNop030, "v0.3.1": dNop031, "v0.4.0": dNop040} {
		add(nop, tag, Contents{Digest: d, Kind: KindProvider, APIs: nopAPIs})
	}
	add(nopMirror, "v0.4.0", Contents{Digest: dNop040, Kind: KindProvider, APIs: nopAPIs})
	add(dependsOnNop, "v0.2.1", Contents{Digest: dDepNop021, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(nop), Version: "v0.2.1"},
	}})
	add(dependsOnNop, "v0.3.1", Contents{Digest: dDepNop031, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindProvider), Package: new(nop), Version: "=v0.3.1"},
	}})
	add(platform, "v1.0.0", Contents{Digest: dPlatform100, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(nop), Version: ">=v0.3.0"},
	}})
	add(platform, "v1.1.0", Contents{Digest: dPlatform110, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(nop), Version: ">=v0.3.1"},
	}})
	add(platform, "v2.0.0", Contents{Digest: dPlatform200, Kind: KindConfiguration})
	add(familyAWS, "v2.9.0", Contents{Digest: dFamily290, Kind: KindProvider, Crossplane: ">=v1.12.1-0", APIs: familyAPIs})
	add(upFamilyAWS, "v2.9.0", Contents{Digest: dUpFamily290, Kind: KindProvider, Crossplane: ">=v1.12.1-0", APIs: familyAPIs})
	add(account, "v2.9.0", Contents{Digest: dAccount290, Kind: KindProvider, APIs: []string{"regions.account.aws.upbound.io"}, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(familyAWS), Version: ">= 0.0.0"},
	}})
	add(upAccount, "v2.9.0", Contents{Digest: dUpAccount290, Kind: KindProvider, APIs: []string{"regions.account.aws.upbound.io"}, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(upFamilyAWS), Version: ">= 0.0.0"},
	}})
	add(halfFamily, "v1.0.0", Contents{Digest: dHalfFamily, Kind: KindProvider, APIs: familyAPIs[:2]})
	add(dummy, "v0.4.0", Contents{Digest: dDummy040, Kind: KindFunction})
	add(dummy, "v0.4.1", Contents{Digest: dDummy041, Kind: KindFunction})
	add(fnUpgrade, "v0.1.0", Contents{Digest: dFnUpgrade010, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindFunction), Package: new(dummy), Version: "v0.4.0"},
	}})
	add(dependsOnDig, "v0.1.0", Contents{Digest: dDependsOnDig, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(nop), Version: dNop020},
	}})
	add(cycleA, "v1.0.0", Contents{Digest: dCycleA, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Configuration: new(cycleB), Version: "v1.0.0"},
	}})
	add(cycleB, "v1.0.0", Contents{Digest: dCycleB, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Configuration: new(cycleA), Version: "v1.0.0"},
	}})
	add(needsDep, "v1.0.0", Contents{Digest: dNeedsDep, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(unpullable), Version: "v1.0.0"},
	}})
	add(acmeDummy, "v0.4.0", Contents{Digest: dAcmeDummy, Kind: KindFunction})
	add(pinsOther, "v1.0.0", Contents{Digest: dPinsOther, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(nop), Version: dNop021},
	}})
	add(capped, "v1.0.0", Contents{Digest: dCapped, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(nop), Version: "<v0.4.0"},
	}})
	add(future, "v1.0.0", Contents{Digest: dFuture, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(nop), Version: ">=v9.0.0"},
	}})
	r.fail[unpullable] = true

	return r
}

// crossplane is a fixed Crossplane version.
type crossplane string

func (v crossplane) InConstraints(c string) (bool, error) {
	cs, err := semver.NewConstraint(c)
	if err != nil {
		return false, err
	}
	return cs.Check(semver.MustParse(string(v))), nil
}

// valid accepts every candidate, with no schema changes.
var valid = ValidatorFn(func(_, _ []v1alpha1.LockedPackage) (Validation, error) {
	return Validation{}, nil
})

// provider and function settings, as the API server defaults them.
var (
	runtimeDefaults = Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "default"}
	configDefaults  = Settings{PullPolicy: "IfNotPresent"}
)

func TestCompute(t *testing.T) {
	type args struct {
		in Input
	}
	type want struct {
		plan Plan
	}

	// Revision names are part of the package manager's contract. Changing
	// how they're derived would restart every runtime when Crossplane
	// upgrades, so the cases pin them.
	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"InstallProvider": {
			reason: "Installing a provider with no dependencies locks it at the digest its tag resolves to.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"UnchangedRootIsNotResolvedAgain": {
			reason: "A root whose spec matches what's installed keeps its pinned digest. Planning doesn't resolve its tag; the registry doesn't serve it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Registry: without(registry(), nop+":v0.4.0"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
			}},
		},
		"AdoptedRevisionsAreKept": {
			reason: "Packages the package manager adopted keep the revisions they run, though their names aren't the ones planning would derive, as long as their spec and settings don't change. That includes dependencies, whose dependents resolve again.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults, Frozen: true},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-adopted"},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-adopted"},
				},
				InstalledSettings: map[Key]Settings{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop"}:    configDefaults,
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop"}: runtimeDefaults,
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-adopted",
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-adopted"},
				},
			}},
		},
		"AdoptedRevisionSettingsChange": {
			reason: "A root the package manager adopted gets a new revision, with a derived name, when its settings change.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "custom"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-adopted"},
				},
				InstalledSettings: map[Key]Settings{
					{Kind: KindProvider, Name: "provider-nop"}: runtimeDefaults,
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNopCustom040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.4.0", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"InstallConfigurationWithDependency": {
			reason: "A configuration's dependency is installed under a name derived from its repository, at the newest version that satisfies it. A dependency declared in the old provider: form records its type.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"NewDependencyGetsNewestVersion": {
			reason: "A new dependency gets the newest version that satisfies every constraint on it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rCCNop040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", To: platform + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"InstalledDependencyMovesToLowestNewerVersion": {
			reason: "When a constraint excludes an installed dependency, it moves to the lowest newer version that satisfies every constraint, not the newest.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.3.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCCNop030},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: rPlatform110,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", From: platform + ":v1.0.0", To: platform + ":v1.1.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.3.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"DependencyNotDowngraded": {
			reason: "A root whose new version needs an older version of an installed dependency is held back. Its old version keeps running.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.3.1", Digest: dDepNop031, Revision: rDepNop031,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindProvider), Constraints: "=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.3.1", Digest: dDepNop031, Revision: rDepNop031,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindProvider), Constraints: "=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031},
				},
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop"}: "cannot resolve dependency " + nop + ": only versions older than the installed v0.3.1 satisfy v0.2.1, and the package manager doesn't downgrade dependencies",
				},
			}},
		},
		"UserInstalledDependencyConflicts": {
			reason: "The package manager never changes the version of a package the user installed. A root that needs another version conflicts with it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "cool-provider", Ref: nop + ":v0.3.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "cool-provider", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCoolNop030},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "cool-provider", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCoolNop030},
				},
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "platform"}: "dependency " + nop + " (>=v0.3.1) conflicts with user-installed Provider cool-provider at v0.3.0. Change Provider cool-provider to a version that satisfies it",
				},
			}},
		},
		"UnpullableDependencyHoldsBackOnlyItsRoot": {
			reason: "A dependency that can't be pulled holds back only the root that needs it. Other changed roots proceed.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "config-1", Ref: needsDep + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "config-1"}: "cannot resolve dependency " + unpullable + " (v1.0.0): cannot list versions of " + unpullable + ": " + unpullable + ": 403 Forbidden",
				},
			}},
		},
		"MatchedByAPI": {
			reason: "A package from another repository that defines every API a dependency defines satisfies it, even when it has the dependency's derived name. Its version isn't checked.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-aws-account", Ref: account + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByAPI, ConstraintCheck: v1alpha1.ConstraintUnchecked},
						},
					},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-aws-account", To: account + ":v2.9.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"TwoPackagesDefineSameAPI": {
			reason: "A second user-installed package that defines the same APIs as an installed one conflicts. The installed one keeps them.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290},
				},
				Held: map[Key]string{
					{Kind: KindProvider, Name: "upbound-provider-family-aws"}: "Provider provider-family-aws and Provider upbound-provider-family-aws both define clusterproviderconfigs.aws.m.upbound.io",
				},
			}},
		},
		"PartialAPIOverlapConflicts": {
			reason: "A package from another repository that defines some, but not all, of a dependency's APIs conflicts with it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-half-family", Ref: halfFamily + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-aws-account", Ref: account + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-half-family", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rHalfFamily},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-half-family", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rHalfFamily},
				},
				Held: map[Key]string{
					{Kind: KindProvider, Name: "provider-aws-account"}: "dependency " + familyAWS + " (>= 0.0.0) defines clusterproviderconfigs.aws.m.upbound.io, which Provider provider-half-family from " + halfFamily + " also defines, but Provider provider-half-family doesn't define every API the dependency does",
				},
			}},
		},
		"ReplaceDependencyFromAnotherRepository": {
			reason: "Moving a provider from Upbound to Crossplane Contrib replaces the family provider the package manager installed for it, because the new family defines every API the old one does and nothing else depends on the old family's repository. The replacement inherits the old family's settings.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-aws-account", Ref: account + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "aws-creds"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: upAccount, Version: "v2.9.0", Digest: dUpAccount290, Revision: rUpAccount290,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: upFamilyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "upbound-provider-family-aws", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "upbound-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rUpFamilyCreds},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rCCFamilyCreds},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", To: familyAWS + ":v2.9.0", Replaces: "upbound-provider-family-aws", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "provider-aws-account", From: upAccount + ":v2.9.0", To: account + ":v2.9.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "upbound-provider-family-aws", From: upFamilyAWS + ":v2.9.0", ReplacedBy: "crossplane-contrib-provider-family-aws"},
				},
			}},
		},
		"DerivedNameTakenGetsHash": {
			reason: "A dependency whose derived name belongs to a package from another repository, which doesn't satisfy it, is installed under the derived name plus a short hash.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: halfFamily + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rCCNopHalf},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: hashedNop, MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rCCNopHalf},
					{APIVersion: APIVersion, Kind: KindProvider, Name: hashedNop, InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rHashedNop021},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: hashedNop, To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"FunctionDependency": {
			reason: "A dependency on a function installs a Function with the derived name. A dependency declared with apiVersion and kind records them.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "composition-function-upgrade", Ref: fnUpgrade + ":v0.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "composition-function-upgrade", InstalledBy: v1alpha1.InstalledByUser, Source: fnUpgrade, Version: "v0.1.0", Digest: dFnUpgrade010, Revision: rFnUpgrade010,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: dummy, APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindFunction), Constraints: "v0.4.0", SatisfiedBy: "crossplane-contrib-function-dummy", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "crossplane-contrib-function-dummy", InstalledBy: v1alpha1.InstalledByPackageManager, Source: dummy, Version: "v0.4.0", Digest: dDummy040, Revision: rCCDummy040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "composition-function-upgrade", To: fnUpgrade + ":v0.1.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindFunction, Name: "crossplane-contrib-function-dummy", To: dummy + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"FunctionNameTakenConflicts": {
			reason: "Compositions refer to functions by name, so another repository's Function with the derived name conflicts with a dependency on a function.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindFunction, Name: "crossplane-contrib-function-dummy", Ref: acmeDummy + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "composition-function-upgrade", Ref: fnUpgrade + ":v0.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "crossplane-contrib-function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: acmeDummy, Version: "v0.4.0", Digest: dAcmeDummy, Revision: rCCDummyAcme},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "crossplane-contrib-function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: acmeDummy, Version: "v0.4.0", Digest: dAcmeDummy, Revision: rCCDummyAcme},
				},
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "composition-function-upgrade"}: "dependency " + dummy + " (v0.4.0) needs Function crossplane-contrib-function-dummy, which installs " + acmeDummy,
				},
			}},
		},
		"DigestPinnedDependency": {
			reason: "Only the pinned digest satisfies a dependency pinned to a digest. The dependency is installed by digest.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-digest", Ref: dependsOnDig + ":v0.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-digest", To: dependsOnDig + ":v0.1.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + "@" + dNop020, Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"DigestOnlyDependencySatisfiesVersionUnchecked": {
			reason: "A dependency installed by digest alone satisfies another root's version constraint without a check, and the LockRevision records that it wasn't checked.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-digest", Ref: dependsOnDig + ":v0.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + "@" + dNop020, InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintUnchecked},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"DependentsPinDifferentDigests": {
			reason: "Two dependents that pin a dependency to different digests conflict.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-digest", Ref: dependsOnDig + ":v0.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + "@" + dNop020, InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "pins-other-digest", Ref: pinsOther + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020},
				},
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "pins-other-digest"}: "cannot resolve dependency " + nop + ": dependents pin it to different digests: " + dNop020 + ", " + dNop021,
				},
			}},
		},
		"CrossplaneVersionConstraintHoldsBack": {
			reason: "A package whose Crossplane version constraint the running Crossplane doesn't satisfy is held back.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Crossplane: crossplane("v1.11.0"),
			}},
			want: want{plan: Plan{
				Held: map[Key]string{
					{Kind: KindProvider, Name: "provider-family-aws"}: "Provider provider-family-aws needs Crossplane >=v1.12.1-0",
				},
			}},
		},
		"IgnoreCrossplaneConstraints": {
			reason: "A package that ignores Crossplane version constraints installs whatever Crossplane's version.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "default", IgnoreCrossplaneConstraints: true}},
				},
				Crossplane: crossplane("v1.11.0"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamilyIgnore290},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-family-aws", To: familyAWS + ":v2.9.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"SkipDependencyResolution": {
			reason: "A root that skips dependency resolution records its dependencies, but the package manager neither installs nor checks them.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: Settings{PullPolicy: "IfNotPresent", SkipDependencyResolution: true}},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNopSkip021,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1"},
						},
					},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"DependencyCycle": {
			reason: "Packages that depend on each other in a cycle hold back the root that introduces them.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "cycle-a", Ref: cycleA + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "cycle-a"}: "packages depend on each other in a cycle: Configuration acme-cycle-b -> Configuration cycle-a -> Configuration acme-cycle-b",
				},
			}},
		},
		"ManualActivationNeedsApproval": {
			reason: "A change to a root with a Manual activation policy goes into a second LockRevision that awaits approval. The first LockRevision keeps the running version.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, Manual: true},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				ApprovalChanges: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged, NeedsApproval: "ManualActivationPolicy"},
				},
			}},
		},
		"BreakingSchemaChangeNeedsApproval": {
			reason: "A change with a breaking schema change needs approval. Other changes don't wait for it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Validator: removesField(dNop040),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				ApprovalChanges: []v1alpha1.PackageChange{
					{
						Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaBreaking, NeedsApproval: "BreakingSchemaChange",
						SchemaChanges: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "nopresources.nop.crossplane.io", Version: "v1alpha1", Field: "spec.forProvider.old"}},
					},
				},
			}},
		},
		"BreakingSchemaChangeApprovedInAdvance": {
			reason: "Annotating a root to approve breaking changes for the version it moves to lets the change proceed without a second LockRevision.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, ApproveBreakingChanges: "v0.4.0"},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Validator: removesField(dNop040),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Changes: []v1alpha1.PackageChange{
					{
						Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaBreaking,
						SchemaChanges: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "nopresources.nop.crossplane.io", Version: "v1alpha1", Field: "spec.forProvider.old"}},
					},
				},
			}},
		},
		"ValidationFailureHoldsBack": {
			reason: "A change whose objects the API server would reject is held back before anything changes.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Validator: rejects(dNop040, "spec.scope: Invalid value: \"Namespaced\": field is immutable"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Held: map[Key]string{
					{Kind: KindProvider, Name: "provider-nop"}: "spec.scope: Invalid value: \"Namespaced\": field is immutable",
				},
			}},
		},
		"HeldByFailedLockRevision": {
			reason: "A root whose change a failed LockRevision introduced stays held back until its spec changes.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Holds: map[Key]string{{Kind: KindProvider, Name: "provider-nop"}: "LockRevision lock-1 failed"},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
				Held: map[Key]string{{Kind: KindProvider, Name: "provider-nop"}: "LockRevision lock-1 failed"},
			}},
		},
		"AlwaysPullFollowsTag": {
			reason: "A root with pull policy Always follows its tag to a new digest.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: Settings{PullPolicy: "Always", RuntimeConfig: "default"}, Refresh: true},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNopAlways031},
				},
				Registry: tagged(registry(), nop+":stable", nop+":v0.4.0"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop040, Revision: rNopAlways040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":stable", To: nop + ":stable", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"IfNotPresentKeepsDigest": {
			reason: "A root with pull policy IfNotPresent keeps the digest its tag first resolved to. Planning doesn't resolve the tag; the registry doesn't serve it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNop031},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNop031},
				},
			}},
		},
		"FrozenRootKeepsVersion": {
			reason: "A paused root keeps the version it's installed at, whatever its spec says.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, Frozen: true},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031},
				},
			}},
		},
		"DeletedRootKeepsDependencies": {
			reason: "Deleting a root removes it, and the dependencies installed for it remain.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", From: dependsOnNop + ":v0.2.1"},
				},
			}},
		},
		"SettingsChangeIsAChange": {
			reason: "Changing settings a revision copies, like the runtime config, changes the package's revision.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "custom"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Registry: without(registry(), nop+":v0.4.0"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNopCustom040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.4.0", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"TagAndDigestRoot": {
			reason: "A root installed by tag and digest uses its tag as its version, and its digest without resolving the tag.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0@" + dNop040, InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Registry: without(registry(), nop+":v0.4.0"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"NewDependencyTakesLaterConstraint": {
			reason: "A dependency that isn't installed yet moves to whatever version satisfies every new root's constraint, not only the first's.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindConfiguration, Name: "zcapped", Ref: capped + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "zcapped", InstalledBy: v1alpha1.InstalledByUser, Source: capped, Version: "v1.0.0", Digest: dCapped, Revision: rCapped,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "<v0.4.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", To: platform + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindConfiguration, Name: "zcapped", To: capped + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.3.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"InstalledDependencyNotMovedToDigest": {
			reason: "A root that pins an installed dependency to another digest is held back. A digest has no version, so the package manager can't tell whether moving to it is a downgrade.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "depends-on-digest", Ref: dependsOnDig + ":v0.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rCCNop040},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rCCNop040},
				},
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "depends-on-digest"}: "cannot resolve dependency " + nop + ": a dependent pins it to " + dNop020 + ", but it's installed at v0.4.0, and the package manager doesn't move an installed dependency to a digest",
				},
			}},
		},
		"PinnedDigestMatchesInstalledVersion": {
			reason: "A digest pin that matches an installed dependency's digest is satisfied, and the dependency keeps its version.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "depends-on-digest", Ref: dependsOnDig + ":v0.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.0", Digest: dNop020, Revision: rCCNop020},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.0", Digest: dNop020, Revision: rCCNop020},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-digest", To: dependsOnDig + ":v0.1.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"HeldRootKeepsInstalledSettings": {
			reason: "A root whose settings change is held back keeps its installed settings, so turning off ignoreCrossplaneConstraints on an incompatible Crossplane doesn't break planning for everything else.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamilyIgnore290},
				},
				InstalledSettings: map[Key]Settings{
					{Kind: KindProvider, Name: "provider-family-aws"}: {PullPolicy: "IfNotPresent", RuntimeConfig: "default", IgnoreCrossplaneConstraints: true},
				},
				Crossplane: crossplane("v1.11.0"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamilyIgnore290},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]string{
					{Kind: KindProvider, Name: "provider-family-aws"}: "Provider provider-family-aws needs Crossplane >=v1.12.1-0",
				},
			}},
		},
		"ApprovalCoversOnlyItsRoot": {
			reason: "A root's advance approval of a breaking change in its dependency doesn't send other roots to approval.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults, ApproveBreakingChanges: "v1.1.0"},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.3.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
					{Kind: KindFunction, Name: "zfunction", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCCNop030},
				},
				Validator: removesField(dNop031),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: rPlatform110,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "zfunction", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rZFunction041},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", From: platform + ":v1.0.0", To: platform + ":v1.1.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindFunction, Name: "zfunction", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
					{
						Kind: KindProvider, Name: "crossplane-contrib-provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.3.1", Schema: v1alpha1.SchemaBreaking,
						SchemaChanges: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "nopresources.nop.crossplane.io", Version: "v1alpha1", Field: "spec.forProvider.old"}},
					},
				},
			}},
		},
		"UnchangedAPIMatchIsNotFetchedAgain": {
			reason: "An unchanged package keeps a dependency matched by API without fetching the dependency again, so a registry that can't serve it doesn't block other changes.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-aws-account", Ref: account + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByAPI, ConstraintCheck: v1alpha1.ConstraintUnchecked},
						},
					},
				},
				Registry: failing(registry(), familyAWS),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByAPI, ConstraintCheck: v1alpha1.ConstraintUnchecked},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"TagsResolvedOncePerPlan": {
			reason: "Planning fetches each reference and lists each repository once per plan, however many candidate sets it tries. The registry fails a second request for the same thing.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "config-1", Ref: needsDep + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Registry: &onceRegistry{inner: registry(), seen: map[string]bool{}},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "config-1"}: "cannot resolve dependency " + unpullable + " (v1.0.0): cannot list versions of " + unpullable + ": " + unpullable + ": 403 Forbidden",
				},
			}},
		},
		"InstalledPackagesDontPlan": {
			reason: "When the installed packages don't plan, here because Crossplane no longer satisfies one, every change is held back.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290},
				},
				Crossplane: crossplane("v1.11.0"),
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290},
				},
				Held: map[Key]string{
					{Kind: KindProvider, Name: "provider-nop"}: "Provider provider-family-aws needs Crossplane >=v1.12.1-0",
				},
			}},
		},
		"KindMismatch": {
			reason: "A Provider whose package is a Configuration is held back.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-platform", Ref: platform + ":v2.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
			}},
			want: want{plan: Plan{
				Held: map[Key]string{
					{Kind: KindProvider, Name: "provider-platform"}: "Provider provider-platform installs " + platform + ":v2.0.0, which is a Configuration package",
				},
			}},
		},
		"NoVersionSatisfies": {
			reason: "A dependency no published version satisfies holds back its root.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "future", Ref: future + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Held: map[Key]string{
					{Kind: KindConfiguration, Name: "future"}: "cannot resolve dependency " + nop + " (>=v9.0.0): no version satisfies >=v9.0.0",
				},
			}},
		},
		"MirrorSatisfiesDependencyByRepository": {
			reason: "Identity ignores the registry, so a package from a mirror of a dependency's repository satisfies it by repository.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nopMirror + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nopMirror, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nopMirror, Version: "v0.4.0", Digest: dNop040, Revision: rNop040},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", To: platform + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in := tc.args.in
			if in.Registry == nil {
				in.Registry = registry()
			}
			if in.Crossplane == nil {
				in.Crossplane = crossplane("v2.5.0")
			}
			if in.Validator == nil {
				in.Validator = valid
			}
			got := Compute(in)
			if diff := cmp.Diff(tc.want.plan, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nCompute(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// failing returns a registry that fails every request for a repository.
func failing(r fakeRegistry, source string) fakeRegistry {
	r.fail[source] = true
	return r
}

// onceRegistry fails any request it has served before.
type onceRegistry struct {
	inner fakeRegistry
	seen  map[string]bool
}

func (r *onceRegistry) Get(ref string) (Contents, error) {
	if r.seen["get "+ref] {
		return Contents{}, errors.Errorf("%s: fetched twice", ref)
	}
	r.seen["get "+ref] = true
	return r.inner.Get(ref)
}

func (r *onceRegistry) Versions(source string) ([]string, error) {
	if r.seen["list "+source] {
		return nil, errors.Errorf("%s: listed twice", source)
	}
	r.seen["list "+source] = true
	return r.inner.Versions(source)
}

// without returns a registry that doesn't serve the supplied reference.
func without(r fakeRegistry, ref string) fakeRegistry {
	delete(r.refs, ref)
	return r
}

// tagged returns a registry where a new tag points where an existing
// reference does.
func tagged(r fakeRegistry, tag, to string) fakeRegistry {
	r.refs[tag] = r.refs[to]
	return r
}

// removesField returns a validator that reports a removed field for
// provider-nop when a candidate installs it at the supplied digest.
func removesField(digest string) ValidatorFn {
	return func(_, candidate []v1alpha1.LockedPackage) (Validation, error) {
		for _, p := range candidate {
			if p.Digest == digest {
				return Validation{SchemaChanges: map[Key][]v1alpha1.SchemaChange{
					KeyOf(p): {{Type: v1alpha1.SchemaFieldRemoved, API: "nopresources.nop.crossplane.io", Version: "v1alpha1", Field: "spec.forProvider.old"}},
				}}, nil
			}
		}
		return Validation{}, nil
	}
}

// rejects returns a validator that rejects any candidate that installs the
// supplied digest.
func rejects(digest, msg string) ValidatorFn {
	return func(_, candidate []v1alpha1.LockedPackage) (Validation, error) {
		for _, p := range candidate {
			if p.Digest == digest {
				return Validation{}, errors.New(msg)
			}
		}
		return Validation{}, nil
	}
}
