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
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

func TestSettingsOf(t *testing.T) {
	type args struct {
		p v1.Package
	}
	type want struct {
		s v1alpha1.PackageSettings
	}

	all := func(p v1.Package) {
		withPullSecrets("b", "a")(p)
		withPullPolicy(corev1.PullAlways)(p)
		p.GetPackageSpec().IgnoreCrossplaneConstraints = new(true)
		p.GetPackageSpec().SkipDependencyResolution = new(true)
		p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"}
		p.GetPackageSpec().CommonAnnotations = map[string]string{"note": "b"}
	}
	allSettings := v1alpha1.PackageSettings{
		PackagePullSecrets: []string{"b", "a"}, PackagePullPolicy: corev1.PullAlways, IgnoreCrossplaneConstraints: true, SkipDependencyResolution: true,
		CommonLabels: map[string]string{"team": "a"}, CommonAnnotations: map[string]string{"note": "b"},
	}
	withRuntime := func(s v1alpha1.PackageSettings, rc string) v1alpha1.PackageSettings {
		s.RuntimeConfigName = rc
		return s
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ProviderDefaults": {
			reason: "A provider without settings has the defaults the API server would set, including the default runtime config.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0")},
			want:   want{s: runtimeDefaults},
		},
		"Provider": {
			reason: "A provider's settings are copied from its spec.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0", all, withRuntimeConfig("custom"))},
			want:   want{s: withRuntime(allSettings, "custom")},
		},
		"ProviderUnnamedRuntimeConfig": {
			reason: "A runtime config reference without a name means the default runtime config.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0", withRuntimeConfig(""))},
			want:   want{s: runtimeDefaults},
		},
		"Configuration": {
			reason: "A configuration has no runtime config.",
			args:   args{p: configuration("platform", platform+":v1.0.0", all)},
			want:   want{s: allSettings},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := SettingsOf(tc.args.p)
			if diff := cmp.Diff(tc.want.s, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nSettingsOf(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPlannable(t *testing.T) {
	type args struct {
		pkgs []v1.Package
	}
	type want struct {
		pkgs []plan.Package
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Packages": {
			reason: "Planning plans each package with a source, as its spec and metadata say.",
			args: args{pkgs: []v1.Package{
				provider("provider-nop", nop+":v0.4.0", manual(), paused(), func(p v1.Package) {
					meta.AddAnnotations(p, map[string]string{v1alpha1.AnnotationApproveBreakingChanges: "v0.4.0"})
				}),
				provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0")),
			}},
			want: want{pkgs: []plan.Package{
				{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, Manual: true, ApproveBreakingChanges: "v0.4.0", Frozen: true},
				{Kind: plan.KindProvider, Name: ccNop, Ref: nop + ":v0.3.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: runtimeDefaults},
			}},
		},
		"Skipped": {
			reason: "Planning doesn't plan a package someone is deleting, or a Function without a source.",
			args: args{pkgs: []v1.Package{
				provider("provider-nop", nop+":v0.4.0", deletedPkg()),
				function("function-dummy", ""),
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Plannable(tc.args.pkgs)
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nPlannable(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestMissingPackages(t *testing.T) {
	type args struct {
		cp *ControlPlane
	}
	type want struct {
		pkgs []v1.Package
		err  error
	}

	creds := lCCNop030
	creds.Settings = v1alpha1.PackageSettings{PackagePullSecrets: []string{"creds"}, PackagePullPolicy: corev1.PullAlways, RuntimeConfigName: "custom", CommonLabels: map[string]string{"team": "a"}}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Planned": {
			reason: "A package the package manager installs for a LockRevision that hasn't started is created at the version and with the settings the LockRevision records.",
			args: args{cp: &ControlPlane{
				Packages: []v1.Package{configuration("platform", platform+":v1.0.0")},
				LockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lPlatform100, creds), inactive()),
				},
			}},
			want: want{pkgs: []v1.Package{
				provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"), withPullSecrets("creds"), withPullPolicy(corev1.PullAlways), withRuntimeConfig("custom"), func(p v1.Package) {
					p.SetUID("")
					p.GetPackageSpec().IgnoreCrossplaneConstraints = new(false)
					p.GetPackageSpec().SkipDependencyResolution = new(false)
					p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"}
				}),
			}},
		},
		"RestoresActive": {
			reason: "A package the active LockRevision installs that someone deleted is created again, while nothing activates.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{configuration("platform", platform+":v1.0.0")},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lPlatform100, lCCNop030), committed())},
			}},
			want: want{pkgs: []v1.Package{
				provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"), withPullPolicy(corev1.PullIfNotPresent), withRuntimeConfig("default"), func(p v1.Package) {
					p.SetUID("")
					p.GetPackageSpec().IgnoreCrossplaneConstraints = new(false)
					p.GetPackageSpec().SkipDependencyResolution = new(false)
				}),
			}},
		},
		"DoesntRestoreReplacedWhileActivating": {
			reason: "A LockRevision that activates deletes a package the active one installs, when it replaces it. That package isn't created again.",
			args: args{cp: &ControlPlane{
				Packages: []v1.Package{configuration("platform", platform+":v1.0.0")},
				LockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lPlatform100, lCCNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lPlatform100), activating()),
				},
			}},
		},
		"Exists": {
			reason: "A package that exists isn't created.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{configuration("platform", platform+":v1.0.0"), provider(ccNop, nop+":v0.3.0")},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lPlatform100, lCCNop030), committed())},
			}},
		},
		"UserInstalled": {
			reason: "The package manager never creates a package a user installed.",
			args: args{cp: &ControlPlane{
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), committed())},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := MissingPackages(tc.args.cp)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nMissingPackages(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nMissingPackages(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestMissingRevisions(t *testing.T) {
	type args struct {
		cp *ControlPlane
	}
	type want struct {
		revs []v1.PackageRevision
		err  error
	}

	nop030 := provider("provider-nop", nop+":v0.3.0")
	nop040 := provider("provider-nop", nop+":v0.4.0")
	nop040Custom := provider("provider-nop", nop+":v0.4.0", withRuntimeConfig("custom"))
	pinned := provider("provider-nop", nop+":v0.4.0@"+dNop040)

	revision := func(owner v1.Package, l v1alpha1.LockedPackage, ref string, n int64, rc string) *v1.ProviderRevision {
		r := providerRevision(owner, l.Revision, ref, n, withDigest(l.Digest))
		r.Spec.PackagePullPolicy = new(corev1.PullIfNotPresent)
		r.Spec.IgnoreCrossplaneConstraints = new(false)
		r.Spec.SkipDependencyResolution = new(false)
		r.Spec.RuntimeConfigReference = &v1.RuntimeConfigReference{Name: rc}
		return r
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Planned": {
			reason: "A revision a LockRevision that hasn't started locks is created inactive, numbered after its package's other revisions.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{nop040},
				Revisions:     []v1.PackageRevision{providerRevision(nop040, rNop030, nop+":v0.3.0", 3, activeRev())},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed()), lockRevision(2, withBase("lock-1"), withPackages(lNop040))},
			}},
			want: want{revs: []v1.PackageRevision{revision(nop040, lNop040, nop+":v0.4.0", 4, "default")}},
		},
		"SettingsFromLockRevision": {
			reason: "A revision has the settings its LockRevision records, which its name hashes, though its package's spec has since changed them.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{nop040},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNopCustom040), committed())},
			}},
			want: want{revs: []v1.PackageRevision{revision(nop040, lNopCustom040, nop+":v0.4.0", 1, "custom")}},
		},
		"KeepsPinnedDigest": {
			reason: "A revision keeps the package reference its package's spec names, digest and all.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{pinned},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), committed())},
			}},
			want: want{revs: []v1.PackageRevision{revision(pinned, lNop040, nop+":v0.4.0@"+dNop040, 1, "default")}},
		},
		"OtherVersion": {
			reason: "A revision for a version its package's spec doesn't name has a reference without a digest.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{nop030},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), committed())},
			}},
			want: want{revs: []v1.PackageRevision{revision(nop030, lNop040, nop+":v0.4.0", 1, "default")}},
		},
		"Exists": {
			reason: "A revision that exists isn't created again.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{nop040Custom},
				Revisions:     []v1.PackageRevision{providerRevision(nop040Custom, rNopCustom040, nop+":v0.4.0", 1)},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNopCustom040), committed())},
			}},
		},
		"NoPackage": {
			reason: "A revision whose package doesn't exist yet isn't created.",
			args: args{cp: &ControlPlane{
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), committed())},
			}},
		},
		"Superseded": {
			reason: "A LockRevision that's superseded needs no revisions.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{nop040},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), superseded()), lockRevision(2, withPackages(lNop040), committed())},
				Revisions:     []v1.PackageRevision{providerRevision(nop040, rNop040, nop+":v0.4.0", 1)},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := MissingRevisions(tc.args.cp)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nMissingRevisions(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.revs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nMissingRevisions(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestUpgrade(t *testing.T) {
	type args struct {
		cp *ControlPlane
	}
	type want struct {
		pkgs []v1.Package
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Committed": {
			reason: "A package the package manager installed names the version the active LockRevision installs.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lCCNop040), committed())},
			}},
			want: want{pkgs: []v1.Package{provider(ccNop, nop+":v0.4.0", installedByPM(nop+":v0.4.0"))}},
		},
		"NotUntilCommitted": {
			reason: "A package the package manager installed keeps naming the version that runs while another awaits approval or activates.",
			args: args{cp: &ControlPlane{
				Packages: []v1.Package{provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))},
				LockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lCCNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lCCNop040), activating()),
				},
			}},
		},
		"Edited": {
			reason: "A package whose spec.package a user edited is theirs.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{provider(ccNop, nop+":v0.5.0", installedByPM(nop+":v0.3.0"))},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lCCNop040), committed())},
			}},
		},
		"UsersPackage": {
			reason: "A package a user installed is theirs, even if a LockRevision says the package manager installed it.",
			args: args{cp: &ControlPlane{
				Packages:      []v1.Package{provider(ccNop, nop+":v0.3.0")},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lCCNop040), committed())},
			}},
		},
		"SourcelessFunction": {
			reason: "A Function a Composition created, without a source, becomes the package manager's once a LockRevision that installs it as a dependency commits.",
			args: args{cp: &ControlPlane{
				Packages: []v1.Package{function("crossplane-contrib-function-dummy", "")},
				LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(
					locked(plan.KindFunction, "crossplane-contrib-function-dummy", v1alpha1.InstalledByPackageManager, dummy, "v0.4.0", dDummy, rDummy, runtimeDefaults),
				), committed())},
			}},
			want: want{pkgs: []v1.Package{function("crossplane-contrib-function-dummy", dummy+":v0.4.0", installedByPM(dummy+":v0.4.0"))}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Upgrade(tc.args.cp)
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nUpgrade(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRelease(t *testing.T) {
	type args struct {
		cp *ControlPlane
	}
	type want struct {
		pkgs []v1.Package
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Edited": {
			reason: "A package the package manager installed whose spec.package a user edited becomes user-installed.",
			args:   args{cp: &ControlPlane{Packages: []v1.Package{provider(ccNop, nop+":v0.5.0", installedByPM(nop+":v0.3.0"))}}},
			want: want{pkgs: []v1.Package{provider(ccNop, nop+":v0.5.0", func(p v1.Package) {
				p.SetLabels(map[string]string{})
				p.SetAnnotations(map[string]string{})
			})}},
		},
		"NotEdited": {
			reason: "A package the package manager installed stays its own while its spec.package is what it set.",
			args:   args{cp: &ControlPlane{Packages: []v1.Package{provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))}}},
		},
		"UserInstalled": {
			reason: "A package a user installed is already theirs.",
			args:   args{cp: &ControlPlane{Packages: []v1.Package{provider("provider-nop", nop+":v0.3.0")}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Release(tc.args.cp)
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nRelease(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
