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
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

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
	huge         = "xpkg.example.org/acme/provider-huge"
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
	oscRoot      = "xpkg.example.org/acme/osc-root"
	oscX         = "xpkg.example.org/acme/provider-osc-x"
	oscY         = "xpkg.example.org/acme/provider-osc-y"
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
	dHuge         = "sha256:5000000000000000000000000000000000000000000000000000000000000000"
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
	dOscRoot      = "sha256:c000000000000000000000000000000000000000000000000000000000000000"
	dOscX1        = "sha256:c100000000000000000000000000000000000000000000000000000000000000"
	dOscX2        = "sha256:c200000000000000000000000000000000000000000000000000000000000000"
	dOscY1        = "sha256:d100000000000000000000000000000000000000000000000000000000000000"
	dOscY2        = "sha256:d200000000000000000000000000000000000000000000000000000000000000"
)

// Revision names. See TestPlan for why they're pinned.
const (
	rNop031             = "provider-nop-f0b069b45f61"
	rNop040             = "provider-nop-c53b61c1d846"
	rNopCustom040       = "provider-nop-dc86b187f572"
	rNopAlways031       = "provider-nop-7c9f2756aa6f"
	rNopAlways040       = "provider-nop-22cd30025046"
	rNopAlwaysCustom031 = "provider-nop-bb1ec5fc0a56"
	rCoolNop030         = "cool-provider-bf566ca08fa3"
	rCoolNop031         = "cool-provider-46ee33c2dee9"
	rCCNop020           = "crossplane-contrib-provider-nop-d685568d77bf"
	rCCNop021           = "crossplane-contrib-provider-nop-6c09b5c8e3b5"
	rCCNop030           = "crossplane-contrib-provider-nop-2e902c17d05a"
	rCCNop031           = "crossplane-contrib-provider-nop-3f5915a3ae93"
	rCCNop040           = "crossplane-contrib-provider-nop-1c75d2b66bad"
	rCCNopHalf          = "crossplane-contrib-provider-nop-e5d95a2f7746"
	hashedNop           = "crossplane-contrib-provider-nop-2db74c"
	rHashedNop021       = "crossplane-contrib-provider-nop-2db74c-712d1d31e730"
	rDepNop021          = "depends-on-provider-nop-058c3bc1afa1"
	rDepNopSkip021      = "depends-on-provider-nop-1960cbd3a375"
	rDepNop031          = "depends-on-provider-nop-86c7b34c855a"
	rPlatform100        = "platform-8ea2075a3df3"
	rPlatform110        = "platform-4b7314f504ad"
	rFamily290          = "provider-family-aws-1ca5197895d8"
	rFamilyIgnore290    = "provider-family-aws-c4a2fbedcfa5"
	rCCFamilyUp290      = "crossplane-contrib-provider-family-aws-1e896a927690"
	rCCFamilyCreds      = "crossplane-contrib-provider-family-aws-8f77e57a211c"
	rUpFamilyCreds      = "upbound-provider-family-aws-f9ab6a08016f"
	rCCFamilyIgnore     = "crossplane-contrib-provider-family-aws-521ff976171c"
	rAccountIgnore290   = "provider-aws-account-12e2e2e00aad"
	rAccount290         = "provider-aws-account-f15fa0566746"
	rUpAccount290       = "provider-aws-account-50214ae403bf"
	rHalfFamily         = "provider-half-family-c5591d4cb234"
	rDummy041           = "function-dummy-aaacf6d5d7a5"
	rCCDummy040         = "crossplane-contrib-function-dummy-a08ef40703a8"
	rCCDummyAcme        = "crossplane-contrib-function-dummy-a6d4e76b118d"
	rFnUpgrade010       = "composition-function-upgrade-485540e5239b"
	rCapped             = "zcapped-9f8221149f50"
	rZFunction041       = "zfunction-723b152ad18d"
	rDependsOnDig       = "depends-on-digest-2ac963ee7037"
	rCCFamily290        = "crossplane-contrib-provider-family-aws-6b89b130bbf2"
	rCCNopCustom021     = "crossplane-contrib-provider-nop-01a7462d8603"
)

var errBoom = errors.New("boom")

var (
	nopAPIs     = []string{"nopresources.nop.crossplane.io"}
	accountAPIs = []string{"regions.account.aws.upbound.io"}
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

	// broken are references the registry fails to serve.
	broken map[string]bool

	// secrets are the pull secrets sources need.
	secrets map[string]string
}

// notServedError is the error a fakeRegistry returns for a reference it doesn't
// serve.
type notServedError string

func (e notServedError) Error() string { return string(e) + ": not found" }

func (e notServedError) Is(target error) bool { return target == ErrNotServed }

func (r fakeRegistry) Get(_ context.Context, ref string, pullSecrets ...string) (Contents, error) {
	src, _, _ := ParseRef(ref)
	if s, ok := r.secrets[src]; r.fail[src] || ok && !slices.Contains(pullSecrets, s) {
		return Contents{}, errors.Errorf("%s: 403 Forbidden", ref)
	}
	if r.broken[ref] {
		return Contents{}, errors.Errorf("%s: 500 Internal Server Error", ref)
	}
	c, ok := r.refs[ref]
	if !ok {
		return Contents{}, notServedError(ref)
	}
	return c, nil
}

func (r fakeRegistry) Versions(_ context.Context, source string, pullSecrets ...string) ([]string, error) {
	if s, ok := r.secrets[source]; r.fail[source] || ok && !slices.Contains(pullSecrets, s) {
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
	add(account, "v2.9.0", Contents{Digest: dAccount290, Kind: KindProvider, APIs: accountAPIs, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(familyAWS), Version: ">= 0.0.0"},
	}})
	add(upAccount, "v2.9.0", Contents{Digest: dUpAccount290, Kind: KindProvider, APIs: accountAPIs, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(upFamilyAWS), Version: ">= 0.0.0"},
	}})
	add(halfFamily, "v1.0.0", Contents{Digest: dHalfFamily, Kind: KindProvider, APIs: familyAPIs[:2]})
	// provider-huge defines more APIs than a LockRevision can record.
	hugeAPIs := make([]string, v1alpha1.MaxAPIs+1)
	for i := range hugeAPIs {
		hugeAPIs[i] = fmt.Sprintf("things%d.example.org", i)
	}
	add(huge, "v1.0.0", Contents{Digest: dHuge, Kind: KindProvider, APIs: hugeAPIs})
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
	// Each version of these providers needs the version of the other that
	// needs the other version of it.
	add(oscRoot, "v1.0.0", Contents{Digest: dOscRoot, Kind: KindConfiguration, Dependencies: []pkgmetav1.Dependency{
		{Provider: new(oscX), Version: ">=v1.0.0"},
		{Provider: new(oscY), Version: ">=v1.0.0"},
	}})
	add(oscX, "v1.0.0", Contents{Digest: dOscX1, Kind: KindProvider, Dependencies: []pkgmetav1.Dependency{{Provider: new(oscY), Version: ">=v2.0.0"}}})
	add(oscX, "v2.0.0", Contents{Digest: dOscX2, Kind: KindProvider, Dependencies: []pkgmetav1.Dependency{{Provider: new(oscY), Version: "<v2.0.0"}}})
	add(oscY, "v1.0.0", Contents{Digest: dOscY1, Kind: KindProvider, Dependencies: []pkgmetav1.Dependency{{Provider: new(oscX), Version: "<v2.0.0"}}})
	add(oscY, "v2.0.0", Contents{Digest: dOscY2, Kind: KindProvider, Dependencies: []pkgmetav1.Dependency{{Provider: new(oscX), Version: ">=v2.0.0"}}})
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

// valid accepts every change, with no schema changes.
var valid = ValidatorFn(func(_ context.Context, _ Key, _, _ *Contents) ([]v1alpha1.SchemaChange, error) {
	return nil, nil
})

// provider and function settings, as the API server defaults them.
var (
	runtimeDefaults = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default"}
	configDefaults  = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent"}
	// ignoreConstraints are a runtime package's settings with Crossplane version
	// constraints ignored.
	ignoreConstraints = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", IgnoreCrossplaneConstraints: true}
)

func TestPlan(t *testing.T) {
	type args struct {
		in  Input
		reg Registry
		xp  Crossplane
		v   Validator
	}
	type want struct {
		plan Plan
	}

	// Packages as LockRevisions lock them, for the rollback cases.
	always := v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}
	nopAt031 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs}
	nopAt040 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs}
	nopAlwaysAt031 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNopAlways031, Settings: always, APIs: nopAPIs}
	nopAlwaysAt040 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNopAlways040, Settings: always, APIs: nopAPIs}
	dummyAt040 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.0", Digest: dDummy040, Revision: "function-dummy-040", Settings: runtimeDefaults}
	dummyAt041 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults}
	platformDep := func(constraints string) []v1alpha1.LockedDependency {
		return []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: constraints, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}}
	}
	platformAt100 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults, Dependencies: platformDep(">=v0.3.0")}
	platformAt110 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: rPlatform110, Settings: configDefaults, Dependencies: platformDep(">=v0.3.1")}
	ccNopAt031 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs}
	ccNopCustomAt031 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: "crossplane-contrib-provider-nop-custom", Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}, APIs: nopAPIs}
	ccFamilyAt290 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rCCFamilyUp290, Settings: runtimeDefaults, APIs: familyAPIs}
	nopStableAt031 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNopAlways031, Settings: always, APIs: nopAPIs}
	stableFailedAt040 := Hold{Reason: HoldActivationFailed, Message: "LockRevision lock-2 failed", Digests: map[string]string{dNop040: "LockRevision lock-2 failed"}}
	nopUnfetchable := Hold{Reason: HoldUnpacking, Message: "cannot fetch Provider provider-nop: " + nop + ":v0.3.1: not found"}
	platformUnfetchable := Hold{Reason: HoldUnpacking, Message: "cannot fetch Configuration platform: " + platform + ":v1.0.0: not found"}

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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, reg: without(registry(), nop+":v0.4.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
		},
		"UnservedInstalledVersionCanBeUpgraded": {
			reason: "The registry may stop serving the version a package changes from. Planning validates the change as if from nothing, so the validator compares it with the schemas the API server serves, rather than hold it back.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, reg: without(registry(), Ref(nop, dNop031)), v: ValidatorFn(func(_ context.Context, _ Key, from, _ *Contents) ([]v1alpha1.SchemaChange, error) {
				if from != nil {
					return nil, errors.New("validated against the installed package, which the registry doesn't serve")
				}
				return nil, nil
			})},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"InstalledVersionFetchErrorHoldsChange": {
			reason: "An error fetching the version a package changes from may clear, so planning holds the change back until it does, rather than validate it against something else.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, reg: broken(registry(), Ref(nop, dNop031))},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldUnpacking, Message: "cannot fetch installed Provider provider-nop: " + Ref(nop, dNop031) + ": 500 Internal Server Error"}},
			}},
		},
		"AdoptedRevisionsAreKept": {
			reason: "Packages the package manager adopted keep the revisions they run, though their names aren't the ones planning would derive, as long as their spec and settings don't change.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults, Frozen: true},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-adopted", Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-adopted", Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-adopted", Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-adopted", Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
		},
		"UnresolvedDependencyIsntResolvedAgain": {
			reason: "Planning doesn't resolve the dependencies of a package that isn't changing again, even one adoption left unresolved, so it doesn't fail on them. A change elsewhere, including the fix for the dependency, proceeds.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "cool-provider", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: "platform-adopted", Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.1"}},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "cool-provider", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCoolNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: "platform-adopted", Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.1"}},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "cool-provider", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCoolNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "cool-provider", From: nop + ":v0.3.0", To: nop + ":v0.3.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"UnresolvedDependencyIsntInstalled": {
			reason: "Planning doesn't install a dependency adoption left unresolved while nothing that needs it changes. Planning changes only what a root or a user asked to change.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-adopted", Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1"}},
					},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-adopted", Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1"}},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"DeletingDependedOnRootDoesntResolveDependent": {
			reason: "Deleting a root another package depends on removes it, and leaves the dependent's record as it is. Planning doesn't install the dependency again under another name, at another version, while the dependent doesn't change.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: "provider-nop-030", Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}},
					},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.0"},
				},
			}},
		},
		"DeletingDependedOnRootDuringAnotherChange": {
			reason: "Deleting a root another package depends on, while another root changes, leaves the dependent's record as it is. Planning doesn't install the dependency again while the dependent doesn't change.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.0", Digest: dDummy040, Revision: "function-dummy-040", Settings: runtimeDefaults},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: "provider-nop-030", Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", From: dummy + ":v0.4.0", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.0"},
				},
			}},
		},
		"AdoptedRevisionSettingsChange": {
			reason: "A root the package manager adopted gets a new revision, with a derived name, when its settings change.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-adopted", Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNopCustom040, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rCCNop040, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCCNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: rPlatform110, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.3.1", Digest: dDepNop031, Revision: rDepNop031, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindProvider), Constraints: "=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.3.1", Digest: dDepNop031, Revision: rDepNop031, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindProvider), Constraints: "=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop"}: {Reason: HoldConflict, Message: "cannot resolve dependency " + nop + ": only versions older than the installed v0.3.1 satisfy v0.2.1, and the package manager doesn't downgrade dependencies"},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "cool-provider", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCoolNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "cool-provider", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCoolNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "platform"}: {Reason: HoldConflict, Message: "dependency " + nop + " (>=v0.3.1) conflicts with user-installed Provider cool-provider at v0.3.0. Change Provider cool-provider to a version that satisfies it"},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "config-1"}: {Reason: HoldUnpacking, Message: "cannot resolve dependency " + unpullable + " (v1.0.0): cannot list versions of " + unpullable + ": " + unpullable + ": 403 Forbidden"},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290, Settings: runtimeDefaults, APIs: familyAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290, Settings: runtimeDefaults, APIs: familyAPIs},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290, Settings: runtimeDefaults, APIs: familyAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290, Settings: runtimeDefaults, APIs: familyAPIs},
				},
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "upbound-provider-family-aws"}: {Reason: HoldConflict, Message: "Provider provider-family-aws and Provider upbound-provider-family-aws both define clusterproviderconfigs.aws.m.upbound.io"},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-half-family", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rHalfFamily, Settings: runtimeDefaults, APIs: familyAPIs[:2]},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-half-family", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rHalfFamily, Settings: runtimeDefaults, APIs: familyAPIs[:2]},
				},
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "provider-aws-account"}: {Reason: HoldConflict, Message: "dependency " + familyAWS + " (>= 0.0.0) defines clusterproviderconfigs.aws.m.upbound.io, which Provider provider-half-family from " + halfFamily + " also defines, but Provider provider-half-family doesn't define every API the dependency does"},
				},
			}},
		},
		"ReplaceDependencyFromAnotherRepository": {
			reason: "Moving a provider from Upbound to Crossplane Contrib replaces the family provider the package manager installed for it, because the new family defines every API the old one does and nothing else depends on the old family's repository. The replacement inherits the old family's settings.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-aws-account", Ref: account + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "aws-creds"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: upAccount, Version: "v2.9.0", Digest: dUpAccount290, Revision: rUpAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: upFamilyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "upbound-provider-family-aws", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "upbound-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rUpFamilyCreds, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "aws-creds"}, APIs: familyAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rCCFamilyCreds, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "aws-creds"}, APIs: familyAPIs},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rCCNopHalf, Settings: runtimeDefaults, APIs: familyAPIs[:2]},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: hashedNop, MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rCCNopHalf, Settings: runtimeDefaults, APIs: familyAPIs[:2]},
					{APIVersion: APIVersion, Kind: KindProvider, Name: hashedNop, InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rHashedNop021, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "composition-function-upgrade", InstalledBy: v1alpha1.InstalledByUser, Source: fnUpgrade, Version: "v0.1.0", Digest: dFnUpgrade010, Revision: rFnUpgrade010, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: dummy, APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindFunction), Constraints: "v0.4.0", SatisfiedBy: "crossplane-contrib-function-dummy", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "crossplane-contrib-function-dummy", InstalledBy: v1alpha1.InstalledByPackageManager, Source: dummy, Version: "v0.4.0", Digest: dDummy040, Revision: rCCDummy040, Settings: runtimeDefaults},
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
					{APIVersion: APIVersion, Kind: KindFunction, Name: "crossplane-contrib-function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: acmeDummy, Version: "v0.4.0", Digest: dAcmeDummy, Revision: rCCDummyAcme, Settings: runtimeDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "crossplane-contrib-function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: acmeDummy, Version: "v0.4.0", Digest: dAcmeDummy, Revision: rCCDummyAcme, Settings: runtimeDefaults},
				},
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "composition-function-upgrade"}: {Reason: HoldConflict, Message: "dependency " + dummy + " (v0.4.0) needs Function crossplane-contrib-function-dummy, which installs " + acmeDummy},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintUnchecked},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: dNop020, Digest: dNop020, Revision: rCCNop020, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "pins-other-digest"}: {Reason: HoldConflict, Message: "cannot resolve dependency " + nop + ": dependents pin it to different digests: " + dNop020 + ", " + dNop021},
				},
			}},
		},
		"CrossplaneVersionConstraintHoldsBack": {
			reason: "A package whose Crossplane version constraint the running Crossplane doesn't satisfy is held back.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
			}, xp: crossplane("v1.11.0")},
			want: want{plan: Plan{
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "provider-family-aws"}: {Reason: HoldConflict, Message: "Provider provider-family-aws needs Crossplane >=v1.12.1-0"},
				},
			}},
		},
		"IgnoreCrossplaneConstraints": {
			reason: "A package that ignores Crossplane version constraints installs whatever Crossplane's version.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", IgnoreCrossplaneConstraints: true}},
				},
			}, xp: crossplane("v1.11.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamilyIgnore290, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", IgnoreCrossplaneConstraints: true}, APIs: familyAPIs},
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
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", SkipDependencyResolution: true}},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNopSkip021, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", SkipDependencyResolution: true},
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
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "cycle-a"}: {Reason: HoldConflict, Message: "packages depend on each other in a cycle: Configuration acme-cycle-b -> Configuration cycle-a -> Configuration acme-cycle-b"},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, v: removesField(dNop040)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				ApprovalChanges: []v1alpha1.PackageChange{
					{
						Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaBreaking, NeedsApproval: "BreakingSchemaChange",
						SchemaChanges: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "nopresources.nop.crossplane.io", Version: "v1alpha1", Field: "spec.forProvider.old"}},
					},
				},
			}},
		},
		"DroppedAPINeedsApproval": {
			reason: "An upgrade that stops defining an API removes it, which is a breaking schema change that needs approval.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: []string{"nopresources.nop.crossplane.io", "oldresources.nop.crossplane.io"}},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: []string{"nopresources.nop.crossplane.io", "oldresources.nop.crossplane.io"}},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				ApprovalChanges: []v1alpha1.PackageChange{
					{
						Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaBreaking, NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange,
						SchemaChanges: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaAPIRemoved, API: "oldresources.nop.crossplane.io"}},
					},
				},
			}},
		},
		"PackageTooBigToRecordIsHeldBack": {
			reason: "A change a LockRevision can't record is held back, so the API server doesn't refuse the LockRevision and every other change in it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-huge", Ref: huge + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "provider-huge"}: {Reason: HoldConflict, Message: "Provider provider-huge defines 4097 APIs, more than the 4096 a LockRevision can record"},
				},
			}},
		},
		"SettingsTooBigToRecordAreHeldBack": {
			reason: "A package whose settings a LockRevision can't record is held back, so the API server doesn't refuse the LockRevision and every other change in it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: func() v1alpha1.PackageSettings {
						s := runtimeDefaults
						for i := range v1alpha1.MaxPullSecrets + 1 {
							s.PackagePullSecrets = append(s.PackagePullSecrets, fmt.Sprintf("secret-%d", i))
						}
						return s
					}()},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldConflict, Message: "Provider provider-nop has 65 package pull secrets, more than the 64 a LockRevision can record"},
				},
			}},
		},
		"APIMovedToAnotherPackage": {
			reason: "An API a changed provider stops defining isn't removed if a provider it plans with now defines it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-half-family", Ref: halfFamily + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: append(slices.Clone(nopAPIs), familyAPIs[:2]...)},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-half-family", InstalledBy: v1alpha1.InstalledByUser, Source: halfFamily, Version: "v1.0.0", Digest: dHalfFamily, Revision: rHalfFamily, Settings: runtimeDefaults, APIs: familyAPIs[:2]},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-half-family", To: halfFamily + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, v: removesField(dNop040)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, v: rejects(dNop040, "spec.scope: Invalid value: \"Namespaced\": field is immutable")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldConflict, Message: "spec.scope: Invalid value: \"Namespaced\": field is immutable"},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Holds: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-1 failed"}},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-1 failed"}},
			}},
		},
		"AlwaysPullFollowsTag": {
			reason: "A root with pull policy Always follows its tag to a new digest.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}, Refresh: true},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNopAlways031, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}, APIs: nopAPIs},
				},
			}, reg: tagged(registry(), nop+":stable", nop+":v0.4.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop040, Revision: rNopAlways040, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":stable", To: nop + ":stable", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"FailedTagMoveIsHeld": {
			reason: "A root whose tag moved to a digest a LockRevision failed to activate is held back while its tag still resolves to that digest.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: always, Refresh: true},
				},
				Installed: []v1alpha1.LockedPackage{nopStableAt031},
				Holds:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: stableFailedAt040},
			}, reg: tagged(registry(), nop+":stable", nop+":v0.4.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{nopStableAt031},
				Held:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: stableFailedAt040},
			}},
		},
		"FailedTagMoveIsHeldBetweenRefreshes": {
			reason: "A hold on the digest a tag moved to applies while planning doesn't resolve the tag again, so it's reported consistently.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: always},
				},
				Installed: []v1alpha1.LockedPackage{nopStableAt031},
				Holds:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: stableFailedAt040},
			}, reg: tagged(registry(), nop+":stable", nop+":v0.3.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{nopStableAt031},
				Held:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: stableFailedAt040},
			}},
		},
		"FailedTagMoveIsRetriedOnceTagMovesAgain": {
			reason: "A root whose tag moved to a digest a LockRevision failed to activate follows its tag again once the tag moves to another digest.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: always, Refresh: true},
				},
				Installed: []v1alpha1.LockedPackage{nopStableAt031},
				Holds:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-2 failed", Digests: map[string]string{dNop030: "LockRevision lock-2 failed"}}},
			}, reg: tagged(registry(), nop+":stable", nop+":v0.4.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop040, Revision: rNopAlways040, Settings: always, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":stable", To: nop + ":stable", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"FailedTagMovesAreEachHeld": {
			reason: "A hold on several digests a tag moved to applies to each, and reports why that digest is held back.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: always, Refresh: true},
				},
				Installed: []v1alpha1.LockedPackage{nopStableAt031},
				Holds:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-3 failed", Digests: map[string]string{dNop040: "LockRevision lock-3 failed", dNop030: "LockRevision lock-2 failed"}}},
			}, reg: tagged(registry(), nop+":stable", nop+":v0.3.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{nopStableAt031},
				Held:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-2 failed", Digests: map[string]string{dNop040: "LockRevision lock-3 failed", dNop030: "LockRevision lock-2 failed"}}},
			}},
		},
		"FailedTagMoveReportsUnresolvableTag": {
			reason: "A root held back from the digest its tag moved to reports that planning can't resolve its tag, rather than the old failure.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: always, Refresh: true},
				},
				Installed: []v1alpha1.LockedPackage{nopStableAt031},
				Holds:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: stableFailedAt040},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{nopStableAt031},
				Held:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldUnpacking, Message: "cannot fetch Provider provider-nop: " + nop + ":stable: not found"}},
			}},
		},
		"IfNotPresentKeepsDigest": {
			reason: "A root with pull policy IfNotPresent keeps the digest its tag first resolved to. Planning doesn't resolve the tag; the registry doesn't serve it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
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
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, reg: without(registry(), nop+":v0.4.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNopCustom040, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}, APIs: nopAPIs},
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
			}, reg: without(registry(), nop+":v0.4.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "zcapped", InstalledBy: v1alpha1.InstalledByUser, Source: capped, Version: "v1.0.0", Digest: dCapped, Revision: rCapped, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "<v0.4.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rCCNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rCCNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "depends-on-digest"}: {Reason: HoldConflict, Message: "cannot resolve dependency " + nop + ": a dependent pins it to " + dNop020 + ", but it's installed at v0.4.0, and the package manager doesn't move an installed dependency to a digest"},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.0", Digest: dNop020, Revision: rCCNop020, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-digest", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnDig, Version: "v0.1.0", Digest: dDependsOnDig, Revision: rDependsOnDig, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: dNop020, SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.0", Digest: dNop020, Revision: rCCNop020, Settings: runtimeDefaults, APIs: nopAPIs},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamilyIgnore290, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", IgnoreCrossplaneConstraints: true}, APIs: familyAPIs},
				},
			}, xp: crossplane("v1.11.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamilyIgnore290, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", IgnoreCrossplaneConstraints: true}, APIs: familyAPIs},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "provider-family-aws"}: {Reason: HoldConflict, Message: "Provider provider-family-aws needs Crossplane >=v1.12.1-0"},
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
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCCNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, v: removesField(dNop031)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: rPlatform110, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindFunction, Name: "zfunction", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rZFunction041, Settings: runtimeDefaults},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290, Settings: runtimeDefaults, APIs: familyAPIs},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByAPI, ConstraintCheck: v1alpha1.ConstraintUnchecked},
						},
					},
				},
			}, reg: failing(registry(), familyAWS)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: rCCFamilyUp290, Settings: runtimeDefaults, APIs: familyAPIs},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByAPI, ConstraintCheck: v1alpha1.ConstraintUnchecked},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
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
			}, reg: &onceRegistry{inner: registry(), seen: map[string]bool{}}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "config-1"}: {Reason: HoldUnpacking, Message: "cannot resolve dependency " + unpullable + " (v1.0.0): cannot list versions of " + unpullable + ": " + unpullable + ": 403 Forbidden"},
				},
			}},
		},
		"InstalledPackagesArentCheckedAgain": {
			reason: "Planning doesn't fetch or check an installed package that isn't changing, so one the registry no longer serves, and whose Crossplane constraint Crossplane no longer satisfies, doesn't hold back other changes.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290, Settings: runtimeDefaults, APIs: familyAPIs},
				},
			}, reg: failing(registry(), familyAWS), xp: crossplane("v1.11.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290, Settings: runtimeDefaults, APIs: familyAPIs},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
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
				Held: map[Key]Hold{
					{Kind: KindProvider, Name: "provider-platform"}: {Reason: HoldConflict, Message: "Provider provider-platform installs " + platform + ":v2.0.0, which is a Configuration package"},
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
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "future"}: {Reason: HoldConflict, Message: "cannot resolve dependency " + nop + " (>=v9.0.0): no version satisfies >=v9.0.0"},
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
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nopMirror, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nopMirror, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", To: platform + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"AdoptedDuplicatesDontBlockChanges": {
			reason: "Two installed packages that define the same APIs, which adoption may have locked, were checked when they were installed. Planning doesn't check them again, so they don't hold back an unrelated change.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.0", Digest: dDummy040, Revision: "function-dummy-adopted", Settings: runtimeDefaults},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290, Settings: runtimeDefaults, APIs: familyAPIs},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "upbound-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: "upbound-provider-family-aws-adopted", Settings: runtimeDefaults, APIs: familyAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rFamily290, Settings: runtimeDefaults, APIs: familyAPIs},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "upbound-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: "upbound-provider-family-aws-adopted", Settings: runtimeDefaults, APIs: familyAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", From: dummy + ":v0.4.0", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"LeftoverPackageIsIgnored": {
			reason: "A package the package manager created for a LockRevision that never activated isn't installed, so planning doesn't plan it, even when the registry can't serve it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.0", Digest: dDummy040, Revision: "function-dummy-040", Settings: runtimeDefaults},
				},
			}, reg: failing(registry(), nop)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.1", Digest: dDummy041, Revision: rDummy041, Settings: runtimeDefaults},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindFunction, Name: "function-dummy", From: dummy + ":v0.4.0", To: dummy + ":v0.4.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"DependencyTakesOverLeftoverPackage": {
			reason: "A dependency installed from the repository of a package the package manager created for a LockRevision that never activated takes that package over, rather than taking a hashed name.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.3.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", To: dependsOnNop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"TakenOverPackageKeepsItsSettings": {
			reason: "A dependency that takes over a package the package manager created keeps the package's settings, so a family provider set to ignore Crossplane's version installs.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-aws-account", Ref: account + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: ignoreConstraints},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: ignoreConstraints},
				},
			}, xp: crossplane("v1.11.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rCCFamilyIgnore, Settings: ignoreConstraints, APIs: familyAPIs},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccountIgnore290, Settings: ignoreConstraints, APIs: accountAPIs,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", To: familyAWS + ":v2.9.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "provider-aws-account", To: account + ":v2.9.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"InstalledDependencySettingsChange": {
			reason: "Editing the settings of a package the package manager installed, like its runtime config, changes its revision, like a root's. It keeps its version.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: rDepNop021, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNopCustom021, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", From: nop + ":v0.2.1", To: nop + ":v0.2.1", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"HeldInstalledDependencySettingsChange": {
			reason: "A held back edit to the settings of a package the package manager installed keeps its installed settings.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Holds: map[Key]Hold{{Kind: KindProvider, Name: "crossplane-contrib-provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-2 failed"}},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: rCCNop021, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Held: map[Key]Hold{{Kind: KindProvider, Name: "crossplane-contrib-provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-2 failed"}},
			}},
		},
		"RollbackRestoresDependencies": {
			reason: "Returning a root to how an earlier LockRevision installed it returns to that LockRevision's packages, dependencies included, without resolving any tag. It's the only way a dependency moves to an older version.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.1.0", Digest: dPlatform110, Revision: rPlatform110, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Earlier: [][]v1alpha1.LockedPackage{{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCCNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				}},
			}, reg: without(without(registry(), platform+":v1.0.0"), nop+":v0.3.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCCNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", From: platform + ":v1.1.0", To: platform + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.3.0", Schema: v1alpha1.SchemaUnchanged},
				},
			}},
		},
		"RollbackOfManualRootNeedsApproval": {
			reason: "Returning a root whose activation policy is Manual to an earlier LockRevision needs approval, like any other change to it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, Manual: true},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Earlier: [][]v1alpha1.LockedPackage{{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				}},
			}, reg: without(registry(), nop+":v0.3.1")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				ApprovalChanges: []v1alpha1.PackageChange{
					{Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.4.0", To: nop + ":v0.3.1", Schema: v1alpha1.SchemaUnchanged, NeedsApproval: v1alpha1.ApprovalManualActivationPolicy},
				},
			}},
		},
		"RollbackPastBreakingChangeNeedsApproval": {
			reason: "Returning to an earlier LockRevision whose schemas lack a field the installed ones have is a breaking change. Approving the change to the newer version doesn't approve returning from it.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, ApproveBreakingChanges: "v0.4.0"},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Earlier: [][]v1alpha1.LockedPackage{{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				}},
			}, v: removesField(dNop031)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				ApprovalChanges: []v1alpha1.PackageChange{
					{
						Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.4.0", To: nop + ":v0.3.1", Schema: v1alpha1.SchemaBreaking, NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange,
						SchemaChanges: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "nopresources.nop.crossplane.io", Version: "v1alpha1", Field: "spec.forProvider.old"}},
					},
				},
			}},
		},
		"RollbackKeepsDeletedRootDeleted": {
			reason: "Changes don't return to an earlier LockRevision that installed a root someone has since deleted. Returning would install it again.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{nopAt040},
				Earlier:   [][]v1alpha1.LockedPackage{{nopAt031, dummyAt040}},
			}, reg: without(registry(), nop+":v0.3.1")},
			want: want{plan: Plan{Packages: []v1alpha1.LockedPackage{nopAt040}, Held: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: nopUnfetchable}}},
		},
		"RollbackKeepsOtherRoots": {
			reason: "Changes don't return to an earlier LockRevision that installed another root at another revision. Returning would change a root nobody changed.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{dummyAt041, nopAt040},
				Earlier:   [][]v1alpha1.LockedPackage{{dummyAt040, nopAt031}},
			}, reg: without(registry(), nop+":v0.3.1")},
			want: want{plan: Plan{Packages: []v1alpha1.LockedPackage{dummyAt041, nopAt040}, Held: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: nopUnfetchable}}},
		},
		"RollbackKeepsDependencySettings": {
			reason: "Changes don't return to an earlier LockRevision that installed a dependency with other settings. Returning would undo a user's edit to them.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}},
				},
				Installed: []v1alpha1.LockedPackage{platformAt110, ccNopCustomAt031},
				Earlier:   [][]v1alpha1.LockedPackage{{platformAt100, ccNopAt031}},
			}, reg: without(registry(), platform+":v1.0.0")},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{platformAt110, ccNopCustomAt031},
				Held:     map[Key]Hold{{Kind: KindConfiguration, Name: "platform"}: platformUnfetchable},
			}},
		},
		"RollbackFollowsAlwaysTag": {
			reason: "A root whose pull policy is Always doesn't return to the digest an earlier LockRevision pinned. Its tag may have moved since.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: always},
				},
				Installed: []v1alpha1.LockedPackage{nopAlwaysAt040},
				Earlier:   [][]v1alpha1.LockedPackage{{nopAlwaysAt031}},
			}, reg: without(registry(), nop+":v0.3.1")},
			want: want{plan: Plan{Packages: []v1alpha1.LockedPackage{nopAlwaysAt040}, Held: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: nopUnfetchable}}},
		},
		"RollbackChecksCrossplaneConstraints": {
			reason: "Changes don't return to an earlier LockRevision whose packages this Crossplane's version excludes. Planning resolves them instead.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{nopAt040},
				Earlier:   [][]v1alpha1.LockedPackage{{ccFamilyAt290, nopAt031}},
			}, reg: without(registry(), nop+":v0.3.1"), xp: crossplane("v1.11.0")},
			want: want{plan: Plan{Packages: []v1alpha1.LockedPackage{nopAt040}, Held: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: nopUnfetchable}}},
		},
		"RollbackIsValidated": {
			reason: "Changes don't return to an earlier LockRevision whose packages the API server would reject. Planning resolves them instead.",
			args: args{
				in: Input{
					Packages: []Package{
						{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					},
					Installed: []v1alpha1.LockedPackage{nopAt040},
					Earlier:   [][]v1alpha1.LockedPackage{{nopAt031}},
				},
				reg: without(registry(), nop+":v0.3.1"),
				v: ValidatorFn(func(_ context.Context, _ Key, _, to *Contents) ([]v1alpha1.SchemaChange, error) {
					if to.Digest == dNop031 {
						return nil, errBoom
					}
					return nil, nil
				}),
			},
			want: want{plan: Plan{Packages: []v1alpha1.LockedPackage{nopAt040}, Held: map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: nopUnfetchable}}},
		},
		"DeletingRootIsntRollback": {
			reason: "Deleting a root doesn't return to the LockRevision from before someone created it. Its dependencies stay at the versions it needed.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.3.1", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.3.1", Digest: dDepNop031, Revision: rDepNop031, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, APIVersion: new("pkg.crossplane.io/v1"), Kind: new(KindProvider), Constraints: "=v0.3.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Earlier: [][]v1alpha1.LockedPackage{{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.0", Digest: dNop030, Revision: rCCNop030, Settings: runtimeDefaults, APIs: nopAPIs},
				}},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rCCNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", From: dependsOnNop + ":v0.3.1"},
				},
			}},
		},
		"DependencyVersionsDontSettle": {
			reason: "Two dependencies whose versions each need a version of the other that the other's version doesn't allow would move each other forever. Planning gives up, and holds back the root that needs them.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindConfiguration, Name: "osc-root", Ref: oscRoot + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}},
			want: want{plan: Plan{
				Held: map[Key]Hold{
					{Kind: KindConfiguration, Name: "osc-root"}: {Reason: HoldConflict, Message: "dependency " + oscY + " can't settle on a version: its dependents' constraints move it back to v2.0.0"},
				},
			}},
		},
		"ReplacementIsComparedWithWhatItReplaces": {
			reason: "A package that replaces another changes the schemas of the APIs the other defined. A breaking change to them needs approval.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-aws-account", Ref: account + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
				},
				Installed: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: upAccount, Version: "v2.9.0", Digest: dUpAccount290, Revision: rUpAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: upFamilyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "upbound-provider-family-aws", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "upbound-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: "upbound-provider-family-aws-290", Settings: runtimeDefaults, APIs: familyAPIs},
				},
			}, v: removesFieldFrom(dUpFamily290, dFamily290)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: upAccount, Version: "v2.9.0", Digest: dUpAccount290, Revision: rUpAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: upFamilyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "upbound-provider-family-aws", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "upbound-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: "upbound-provider-family-aws-290", Settings: runtimeDefaults, APIs: familyAPIs},
				},
				Approval: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", InstalledBy: v1alpha1.InstalledByPackageManager, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: rCCFamily290, Settings: runtimeDefaults, APIs: familyAPIs},
					{
						APIVersion: APIVersion, Kind: KindProvider, Name: "provider-aws-account", InstalledBy: v1alpha1.InstalledByUser, Source: account, Version: "v2.9.0", Digest: dAccount290, Revision: rAccount290, Settings: runtimeDefaults, APIs: accountAPIs,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "crossplane-contrib-provider-family-aws", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
				},
				ApprovalChanges: []v1alpha1.PackageChange{
					{
						Kind: KindProvider, Name: "crossplane-contrib-provider-family-aws", To: familyAWS + ":v2.9.0", Replaces: "upbound-provider-family-aws", Schema: v1alpha1.SchemaBreaking, NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange,
						SchemaChanges: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "providerconfigs.aws.upbound.io", Version: "v1beta1", Field: "spec.old"}},
					},
					{Kind: KindProvider, Name: "provider-aws-account", From: upAccount + ":v2.9.0", To: account + ":v2.9.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "upbound-provider-family-aws", From: upFamilyAWS + ":v2.9.0", ReplacedBy: "crossplane-contrib-provider-family-aws"},
				},
			}},
		},
		"ManySchemaChangesAreListedBreakingFirst": {
			reason: "A LockRevision records its plan in one object, which the API server limits in size. A change lists its breaking schema changes first, and only so many, and counts the rest.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, ApproveBreakingChanges: "v0.4.0"},
				},
				Installed: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.3.1", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs},
				},
			}, v: changesSchemas(dNop040,
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f01"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f02"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f03"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f04"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f05"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f06"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f07"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f08"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f09"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f10"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f11"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f12"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f13"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f14"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f15"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f16"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f17"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldRemoved, API: "a", Field: "r1"},
				v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldRemoved, API: "a", Field: "r2"},
			)},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{
						Kind: KindProvider, Name: "provider-nop", From: nop + ":v0.3.1", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaBreaking,
						SchemaChanges: []v1alpha1.SchemaChange{
							{Type: v1alpha1.SchemaFieldRemoved, API: "a", Field: "r1"},
							{Type: v1alpha1.SchemaFieldRemoved, API: "a", Field: "r2"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f01"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f02"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f03"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f04"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f05"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f06"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f07"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f08"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f09"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f10"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f11"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f12"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f13"},
							{Type: v1alpha1.SchemaFieldAdded, API: "a", Field: "f14"},
						},
						OmittedSchemaChanges: 3,
					},
				},
			}},
		},
		"EachChangeIsValidatedOnce": {
			reason: "Planning validates each change once, however many sets of changes it tries. Validation dry-runs every object a package installs, which is slow for a large provider.",
			args: args{in: Input{
				Packages: []Package{
					{Kind: KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.1", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					{Kind: KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
			}, v: once(rejects(dDummy041, "function-dummy is invalid"))},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{
					{
						APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: platform, Version: "v1.0.0", Digest: dPlatform100, Revision: rPlatform100, Settings: configDefaults,
						Dependencies: []v1alpha1.LockedDependency{
							{Package: nop, Type: new(KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied},
						},
					},
					{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: rCCNop040, Settings: runtimeDefaults, APIs: nopAPIs},
				},
				Changes: []v1alpha1.PackageChange{
					{Kind: KindConfiguration, Name: "platform", To: platform + ":v1.0.0", Schema: v1alpha1.SchemaUnchanged},
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
				},
				Held: map[Key]Hold{
					{Kind: KindFunction, Name: "function-dummy"}: {Reason: HoldConflict, Message: "function-dummy is invalid"},
				},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reg, xp, v := tc.args.reg, tc.args.xp, tc.args.v
			if reg == nil {
				reg = registry()
			}
			if xp == nil {
				xp = crossplane("v2.5.0")
			}
			if v == nil {
				v = valid
			}
			// A plan that doesn't settle fails rather than hangs.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			got := NewPlanner(reg, xp, v).Plan(ctx, tc.args.in)
			if diff := cmp.Diff(tc.want.plan, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nPlan(...): -want, +got:\n%s", tc.reason, diff)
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

func (r *onceRegistry) Get(ctx context.Context, ref string, _ ...string) (Contents, error) {
	if r.seen["get "+ref] {
		return Contents{}, errors.Errorf("%s: fetched twice", ref)
	}
	r.seen["get "+ref] = true
	return r.inner.Get(ctx, ref)
}

func (r *onceRegistry) Versions(ctx context.Context, source string, _ ...string) ([]string, error) {
	if r.seen["list "+source] {
		return nil, errors.Errorf("%s: listed twice", source)
	}
	r.seen["list "+source] = true
	return r.inner.Versions(ctx, source)
}

// without returns a registry that doesn't serve the supplied reference.
func without(r fakeRegistry, ref string) fakeRegistry {
	delete(r.refs, ref)
	return r
}

// broken returns a registry that fails to serve a reference.
func broken(r fakeRegistry, ref string) fakeRegistry {
	r.broken = map[string]bool{ref: true}
	return r
}

// tagged returns a registry where a new tag points where an existing
// reference does.
func tagged(r fakeRegistry, tag, to string) fakeRegistry {
	r.refs[tag] = r.refs[to]
	return r
}

// removesField returns a validator that reports a removed field for a
// change to the supplied digest.
func removesField(digest string) ValidatorFn {
	return func(_ context.Context, _ Key, _, to *Contents) ([]v1alpha1.SchemaChange, error) {
		if to.Digest != digest {
			return nil, nil
		}
		return []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "nopresources.nop.crossplane.io", Version: "v1alpha1", Field: "spec.forProvider.old"}}, nil
	}
}

// rejects returns a validator that rejects a change to the supplied digest.
func rejects(digest, msg string) ValidatorFn {
	return func(_ context.Context, _ Key, _, to *Contents) ([]v1alpha1.SchemaChange, error) {
		if to.Digest == digest {
			return nil, errors.New(msg)
		}
		return nil, nil
	}
}

// once returns a validator that fails if it validates the same change twice.
func once(v ValidatorFn) ValidatorFn {
	seen := map[string]bool{}
	return func(ctx context.Context, k Key, from, to *Contents) ([]v1alpha1.SchemaChange, error) {
		id := k.String() + "@" + to.Digest
		if seen[id] {
			return nil, errors.Errorf("validated %s twice", id)
		}
		seen[id] = true
		return v(ctx, k, from, to)
	}
}

// changesSchemas returns a validator that reports the supplied schema changes
// for a change to the supplied digest.
func changesSchemas(digest string, sc ...v1alpha1.SchemaChange) ValidatorFn {
	return func(_ context.Context, _ Key, _, to *Contents) ([]v1alpha1.SchemaChange, error) {
		if to.Digest != digest {
			return nil, nil
		}
		return sc, nil
	}
}

// removesFieldFrom returns a validator that reports a removed field for a
// change from one digest to another.
func removesFieldFrom(from, to string) ValidatorFn {
	return func(_ context.Context, _ Key, f, t *Contents) ([]v1alpha1.SchemaChange, error) {
		if f == nil || f.Digest != from || t.Digest != to {
			return nil, nil
		}
		return []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: "providerconfigs.aws.upbound.io", Version: "v1beta1", Field: "spec.old"}}, nil
	}
}

func TestPlanBetweenRefreshes(t *testing.T) {
	// A step plans once, with the stable tag pointing at to, or not served
	// if to is empty.
	type step struct {
		to string
		in Input
	}
	type args struct {
		steps []step
	}
	type want struct {
		// plan is the last step's plan.
		plan Plan
	}

	always := v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}
	stable := func(refresh bool, mods ...func(*Package)) []Package {
		p := Package{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: always, Refresh: refresh}
		for _, m := range mods {
			m(&p)
		}
		return []Package{p}
	}
	manual := func(p *Package) { p.Manual = true }
	frozen := func(p *Package) { p.Frozen = true }
	custom := func(p *Package) { p.Settings.RuntimeConfigName = "custom" }
	at031 := []v1alpha1.LockedPackage{{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNopAlways031, Settings: always, APIs: nopAPIs}}
	at040 := []v1alpha1.LockedPackage{{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop040, Revision: rNopAlways040, Settings: always, APIs: nopAPIs}}
	failedAt040 := map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldActivationFailed, Message: "LockRevision lock-2 failed", Digests: map[string]string{dNop040: "LockRevision lock-2 failed"}}}
	moved := []v1alpha1.PackageChange{{Kind: KindProvider, Name: "provider-nop", From: nop + ":stable", To: nop + ":stable", Schema: v1alpha1.SchemaUnchanged}}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"FollowsTagBetweenRefreshes": {
			reason: "Between refreshes, planning uses the digest a tag last resolved to, without resolving it again, so a change that awaits approval stays planned.",
			args: args{steps: []step{
				{to: nop + ":v0.4.0", in: Input{Packages: stable(true, manual), Installed: at031}},
				{to: nop + ":v0.3.0", in: Input{Packages: stable(false, manual), Installed: at031}},
			}},
			want: want{plan: Plan{
				Packages:        at031,
				Approval:        at040,
				ApprovalChanges: []v1alpha1.PackageChange{{Kind: KindProvider, Name: "provider-nop", From: nop + ":stable", To: nop + ":stable", Schema: v1alpha1.SchemaUnchanged, NeedsApproval: v1alpha1.ApprovalManualActivationPolicy}},
			}},
		},
		"ResolvesTagOnRefresh": {
			reason: "Each refresh resolves the tag again, rather than using what it last resolved to.",
			args: args{steps: []step{
				{to: nop + ":v0.4.0", in: Input{Packages: stable(true), Installed: at031}},
				{to: nop + ":v0.3.1", in: Input{Packages: stable(true), Installed: at031}},
			}},
			want: want{plan: Plan{Packages: at031}},
		},
		"RemembersLatestResolution": {
			reason: "Between refreshes, planning uses what the tag resolved to at the latest refresh.",
			args: args{steps: []step{
				{to: nop + ":v0.3.1", in: Input{Packages: stable(true), Installed: at031}},
				{to: nop + ":v0.4.0", in: Input{Packages: stable(true), Installed: at031}},
				{to: nop + ":v0.3.1", in: Input{Packages: stable(false), Installed: at040}},
			}},
			want: want{plan: Plan{Packages: at040}},
		},
		"ForgetsDeletedRoot": {
			reason: "Planning forgets the tag of a root that's gone, so one created again doesn't plan with what the old one's tag resolved to.",
			args: args{steps: []step{
				{to: nop + ":v0.4.0", in: Input{Packages: stable(true), Installed: at031}},
				{to: nop + ":v0.4.0", in: Input{Installed: at031}},
				{to: nop + ":v0.4.0", in: Input{Packages: stable(false), Installed: at031}},
			}},
			want: want{plan: Plan{Packages: at031}},
		},
		"ForgetsPausedRoot": {
			reason: "Planning doesn't follow a paused root's tag, so once it unpauses planning waits to resolve the tag again rather than use what it resolved to before the pause.",
			args: args{steps: []step{
				{to: nop + ":v0.4.0", in: Input{Packages: stable(true), Installed: at031}},
				{to: nop + ":v0.4.0", in: Input{Packages: stable(false, frozen), Installed: at031}},
				{to: nop + ":v0.4.0", in: Input{Packages: stable(false), Installed: at031}},
			}},
			want: want{plan: Plan{Packages: at031}},
		},
		"SettingsEditDoesntWaitForTag": {
			reason: "A settings edit to a root whose tag planning can't resolve keeps the digest it's locked to, rather than waiting for the tag.",
			args: args{steps: []step{
				{in: Input{Packages: stable(true), Installed: at031}},
				{in: Input{Packages: stable(false, custom), Installed: at031}},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNopAlwaysCustom031, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "custom"}, APIs: nopAPIs}},
				Changes:  moved,
			}},
		},
		"TagMoveWaitsForTag": {
			reason: "A root whose tag planning can't resolve is held back, between refreshes too.",
			args: args{steps: []step{
				{in: Input{Packages: stable(true), Installed: at031}},
				{in: Input{Packages: stable(false), Installed: at031}},
			}},
			want: want{plan: Plan{
				Packages: at031,
				Held:     map[Key]Hold{{Kind: KindProvider, Name: "provider-nop"}: {Reason: HoldUnpacking, Message: "cannot fetch Provider provider-nop: " + nop + ":stable: not found"}},
			}},
		},
		"ReleasesDigestHoldBetweenRefreshes": {
			reason: "Once a tag moves off a digest that failed, the hold on that digest doesn't apply between refreshes either.",
			args: args{steps: []step{
				{to: nop + ":v0.3.1", in: Input{Packages: stable(true), Installed: at031, Holds: failedAt040}},
				{to: nop + ":v0.3.1", in: Input{Packages: stable(false), Installed: at031, Holds: failedAt040}},
			}},
			want: want{plan: Plan{Packages: at031}},
		},
		"HoldsDigestBetweenRefreshes": {
			reason: "While a tag resolves to a digest that failed, the hold on that digest applies between refreshes too.",
			args: args{steps: []step{
				{to: nop + ":v0.4.0", in: Input{Packages: stable(true), Installed: at031, Holds: failedAt040}},
				{to: nop + ":v0.4.0", in: Input{Packages: stable(false), Installed: at031, Holds: failedAt040}},
			}},
			want: want{plan: Plan{Packages: at031, Held: failedAt040}},
		},
		"IfNotPresentKeepsDigest": {
			reason: "A root whose pull policy is no longer Always keeps the digest it's locked to, not the one its tag last resolved to.",
			args: args{steps: []step{
				{to: nop + ":v0.4.0", in: Input{Packages: stable(true), Installed: at031}},
				{to: nop + ":v0.4.0", in: Input{Packages: []Package{{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":stable", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults}}, Installed: at031}},
			}},
			want: want{plan: Plan{
				Packages: []v1alpha1.LockedPackage{{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "stable", Digest: dNop031, Revision: rNop031, Settings: runtimeDefaults, APIs: nopAPIs}},
				Changes:  moved,
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reg := registry()
			pl := NewPlanner(reg, crossplane("v2.5.0"), valid)
			var got Plan
			for _, s := range tc.args.steps {
				delete(reg.refs, nop+":stable")
				if s.to != "" {
					tagged(reg, nop+":stable", s.to)
				}
				got = pl.Plan(t.Context(), s.in)
			}
			if diff := cmp.Diff(tc.want.plan, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nPlan(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestLink(t *testing.T) {
	type args struct {
		cp   []Package
		pkgs []v1alpha1.LockedPackage

		// reg defaults to registry().
		reg Registry
	}
	type want struct {
		pkgs []v1alpha1.LockedPackage
	}

	nop021 := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "provider-nop-adopted", Settings: runtimeDefaults, APIs: nopAPIs}
	// function-dummy has an input CRD.
	dummyAPIs := []string{"inputs.dummy.fn.crossplane.io"}
	withInput := registry()
	for _, ref := range []string{dummy + ":v0.4.0", dummy + "@" + dDummy040} {
		c := withInput.refs[ref]
		c.APIs = dummyAPIs
		withInput.refs[ref] = c
	}
	fnDummy := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindFunction, Name: "function-dummy", InstalledBy: v1alpha1.InstalledByUser, Source: dummy, Version: "v0.4.0", Digest: dDummy040, Revision: "function-dummy-adopted", Settings: runtimeDefaults, APIs: dummyAPIs}
	ccDummy := fnDummy
	ccDummy.Name = DerivedName(dummy)
	dependent := func(s v1alpha1.PackageSettings, deps ...v1alpha1.LockedDependency) v1alpha1.LockedPackage {
		return v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindConfiguration, Name: "platform", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "platform-adopted", Settings: s, Dependencies: deps}
	}
	onNop := func(constraints string) v1alpha1.LockedDependency {
		return v1alpha1.LockedDependency{Package: nop, Type: new(KindProvider), Constraints: constraints}
	}
	onDummy := v1alpha1.LockedDependency{Package: dummy, Type: new(KindFunction), Constraints: "v0.4.0"}
	linked := func(d v1alpha1.LockedDependency, by string) v1alpha1.LockedDependency {
		d.SatisfiedBy, d.MatchedBy, d.ConstraintCheck = by, v1alpha1.MatchedByRepository, v1alpha1.ConstraintSatisfied
		return d
	}
	upFamily := v1alpha1.LockedPackage{APIVersion: APIVersion, Kind: KindProvider, Name: "upbound-provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: upFamilyAWS, Version: "v2.9.0", Digest: dUpFamily290, Revision: "upbound-provider-family-aws-adopted", Settings: runtimeDefaults, APIs: familyAPIs}
	onFamily := v1alpha1.LockedDependency{Package: familyAWS, Type: new(KindProvider), Constraints: ">= 0.0.0"}
	byAPI := func(d v1alpha1.LockedDependency, by string) v1alpha1.LockedDependency {
		d.SatisfiedBy, d.MatchedBy, d.ConstraintCheck = by, v1alpha1.MatchedByAPI, v1alpha1.ConstraintUnchecked
		return d
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Satisfied": {
			reason: "A dependency is linked to the package of its kind from its repository whose version meets its constraints.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onNop(">=v0.2.0")), nop021}},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, linked(onNop(">=v0.2.0"), "provider-nop")), nop021}},
		},
		"ConstraintNotMet": {
			reason: "A dependency the package from its repository doesn't satisfy stays unresolved, rather than recording a version it doesn't accept or matching that package by API.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onNop(">=v0.3.0")), nop021}},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onNop(">=v0.3.0")), nop021}},
		},
		"MatchedByAPI": {
			reason: "A dependency nothing from its repository satisfies is linked to a package of its kind that defines every API the version planning would install does.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onFamily), upFamily}},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, byAPI(onFamily, "upbound-provider-family-aws")), upFamily}},
		},
		"FetchesWithPullSecrets": {
			reason: "Link fetches a dependency with the pull secrets of the control plane's packages from its source, as planning does, including one adoption doesn't lock.",
			args: args{
				cp:   []Package{{Kind: KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", InstalledBy: v1alpha1.InstalledByUser, Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", PackagePullSecrets: []string{"creds"}}}},
				pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onFamily), upFamily},
				reg:  fakeRegistry{refs: registry().refs, tags: registry().tags, secrets: map[string]string{familyAWS: "creds"}},
			},
			want: want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, byAPI(onFamily, "upbound-provider-family-aws")), upFamily}},
		},
		"Unfetchable": {
			reason: "A dependency Link can't fetch, to learn which APIs it defines, stays unresolved.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onFamily), upFamily}, reg: without(registry(), familyAWS+":v2.9.0")},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onFamily), upFamily}},
		},
		"NothingFromItsRepository": {
			reason: "A dependency nothing from its repository satisfies, and nothing defines the APIs of, stays unresolved. Link doesn't install it.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onNop(">=v0.2.0"))}},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onNop(">=v0.2.0"))}},
		},
		"AnotherKind": {
			reason: "Only a package of the dependency's kind satisfies it, even from the dependency's repository.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, v1alpha1.LockedDependency{Package: dummy, Type: new(KindProvider), Constraints: "v0.4.0"}), ccDummy}},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, v1alpha1.LockedDependency{Package: dummy, Type: new(KindProvider), Constraints: "v0.4.0"}), ccDummy}},
		},
		"FunctionWithAnotherName": {
			reason: "Compositions refer to functions by name, so only a Function with the derived name satisfies a dependency on one, even one that defines the same APIs.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onDummy), fnDummy}, reg: withInput},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(configDefaults, onDummy), fnDummy}},
		},
		"SkipsDependencyResolution": {
			reason: "A package that skips dependency resolution keeps its dependencies unresolved.",
			args:   args{pkgs: []v1alpha1.LockedPackage{dependent(v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", SkipDependencyResolution: true}, onNop(">=v0.2.0")), nop021}},
			want:   want{pkgs: []v1alpha1.LockedPackage{dependent(v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", SkipDependencyResolution: true}, onNop(">=v0.2.0")), nop021}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var reg Registry = registry()
			if tc.args.reg != nil {
				reg = tc.args.reg
			}
			got := Link(t.Context(), reg, tc.args.cp, tc.args.pkgs)
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLink(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestList(t *testing.T) {
	type args struct {
		cs []v1alpha1.PackageChange
		sc map[Key][]v1alpha1.SchemaChange
	}
	type want struct {
		cs []v1alpha1.PackageChange
	}

	added := func(api string, n int) []v1alpha1.SchemaChange {
		out := make([]v1alpha1.SchemaChange, n)
		for i := range out {
			out[i] = v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldAdded, API: api, Field: fmt.Sprintf("spec.f%d", i)}
		}
		return out
	}
	removed := v1alpha1.SchemaChange{Type: v1alpha1.SchemaFieldRemoved, API: "z.example.org", Field: "spec.gone"}
	change := func(name string) v1alpha1.PackageChange {
		return v1alpha1.PackageChange{Kind: KindProvider, Name: name}
	}

	// Enough providers that each add as many fields as a change lists to
	// fill a LockRevision's budget exactly, plus one more.
	full := v1alpha1.MaxListedSchemaChanges / v1alpha1.MaxSchemaChanges
	cs := make([]v1alpha1.PackageChange, 0, full+1)
	wantCS := make([]v1alpha1.PackageChange, 0, full+1)
	sc := map[Key][]v1alpha1.SchemaChange{}
	for i := range full + 1 {
		name := fmt.Sprintf("provider-%02d", i)
		cs = append(cs, change(name))
		sc[Key{Kind: KindProvider, Name: name}] = added(name+".example.org", v1alpha1.MaxSchemaChanges)
		c := change(name)
		c.SchemaChanges = added(name+".example.org", v1alpha1.MaxSchemaChanges)
		if i == full {
			c.SchemaChanges, c.OmittedSchemaChanges = nil, v1alpha1.MaxSchemaChanges
		}
		wantCS = append(wantCS, c)
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"BreakingFirst": {
			reason: "A change lists its breaking schema changes before the others, and counts the ones past its limit.",
			args: args{
				cs: []v1alpha1.PackageChange{change("provider-z")},
				sc: map[Key][]v1alpha1.SchemaChange{{Kind: KindProvider, Name: "provider-z"}: append(added("z.example.org", v1alpha1.MaxSchemaChanges), removed)},
			},
			want: want{cs: []v1alpha1.PackageChange{func() v1alpha1.PackageChange {
				c := change("provider-z")
				c.SchemaChanges = append([]v1alpha1.SchemaChange{removed}, added("z.example.org", v1alpha1.MaxSchemaChanges-1)...)
				c.OmittedSchemaChanges = 1
				return c
			}()}},
		},
		"BudgetAcrossChanges": {
			reason: "A LockRevision lists a bounded number of schema changes across all its changes, so a change past the budget lists none, and counts them all.",
			args:   args{cs: cs, sc: sc},
			want:   want{cs: wantCS},
		},
		"BreakingFirstAcrossChanges": {
			reason: "With the budget spent, a breaking change in a later change is still listed, before the earlier changes' others.",
			args: args{
				cs: append(slices.Clone(cs), change("provider-z")),
				sc: func() map[Key][]v1alpha1.SchemaChange {
					out := maps.Clone(sc)
					out[Key{Kind: KindProvider, Name: "provider-z"}] = []v1alpha1.SchemaChange{removed}
					return out
				}(),
			},
			want: want{cs: func() []v1alpha1.PackageChange {
				out := slices.Clone(wantCS)
				// provider-z's breaking change takes the last place in the
				// budget from the last provider that fits.
				last := full - 1
				out[last].SchemaChanges = out[last].SchemaChanges[:v1alpha1.MaxSchemaChanges-1]
				out[last].OmittedSchemaChanges = 1
				z := change("provider-z")
				z.SchemaChanges = []v1alpha1.SchemaChange{removed}
				return append(out, z)
			}()},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cs := slices.Clone(tc.args.cs)
			list(cs, tc.args.sc)
			if diff := cmp.Diff(tc.want.cs, cs, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nlist(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
