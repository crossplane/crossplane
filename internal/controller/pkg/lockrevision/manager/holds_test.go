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
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

func TestFailedHolds(t *testing.T) {
	type args struct {
		lockRevisions []v1alpha1.LockRevision
		pkgs          []v1.Package
	}
	type want struct {
		holds   map[plan.Key]plan.Hold
		holding map[string]bool
	}

	pkgNop := func(ref string, mods ...pkgMod) v1.Package { return provider("provider-nop", ref, mods...) }
	pkgPlatform := func(ref string) v1.Package { return configuration("platform", ref) }
	pkgCCNop := func(ref string, mods ...pkgMod) v1.Package {
		return provider(ccNop, ref, append([]pkgMod{installedByPM(ref)}, mods...)...)
	}
	nopFailed := v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-nop", Message: "crashloop"}
	ccNopFailed := v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: ccNop, Message: "crashloop"}
	lCCNopCustom030 := locked(plan.KindProvider, ccNop, v1alpha1.InstalledByPackageManager, nop, "v0.3.0", dNop030, "crossplane-contrib-provider-nop-custom", runtimeCustom)

	// provider-nop's latest tag, before and after it moved.
	always := v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}
	lLatest030 := locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "latest", dNop030, "provider-nop-latest-030", always)
	lLatest040 := locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "latest", dNop040, "provider-nop-latest-040", always)
	dNop050 := "sha256:5000000000000000000000000000000000000000000000000000000000000000"
	lLatest050 := locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "latest", dNop050, "provider-nop-latest-050", always)

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"FailedRootIsHeld": {
			reason: "A root whose change failed to activate is held back, while its spec is what the failed LockRevision installs.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
				},
				pkgs: []v1.Package{pkgNop(nop + ":v0.4.0")},
			},
			want: want{
				holds:   map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: Provider provider-nop: crashloop"}},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"SpecChangedSinceFailure": {
			reason: "A root whose spec changed since its change failed isn't held back, and the failed LockRevision holds nothing.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
				},
				pkgs: []v1.Package{pkgNop(nop + ":v0.5.0")},
			},
		},
		"ReturnedToInstalled": {
			reason: "A root whose spec returned to what's installed isn't a change, so nothing holds it back.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
				},
				pkgs: []v1.Package{pkgNop(nop + ":v0.3.0")},
			},
		},
		"FailureOfDependencyHoldsDependent": {
			reason: "A root whose dependency failed is held back. The dependency's version changed because the root's did, so the dependency isn't held back itself.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lPlatform100, lCCNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lPlatform110, lCCNop040), failed("Provider crossplane-contrib-provider-nop: crashloop"), withFailures(ccNopFailed)),
				},
				pkgs: []v1.Package{pkgPlatform(platform + ":v1.1.0"), pkgCCNop(nop + ":v0.3.0")},
			},
			want: want{
				holds:   map[plan.Key]plan.Hold{{Kind: plan.KindConfiguration, Name: "platform"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: Provider crossplane-contrib-provider-nop: crashloop"}},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"FailureElsewhereDoesntHoldRoot": {
			reason: "A root whose change didn't introduce the package that failed isn't held back.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040, lDummy), failed("Function function-dummy: crashloop"), withFailures(v1alpha1.PackageFailure{Kind: plan.KindFunction, Name: "function-dummy", Message: "crashloop"})),
				},
				pkgs: []v1.Package{
					pkgNop(nop + ":v0.4.0"),
					function("function-dummy", dummy+":v0.4.0"),
				},
			},
			want: want{
				holds:   map[plan.Key]plan.Hold{{Kind: plan.KindFunction, Name: "function-dummy"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: Function function-dummy: crashloop"}},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"UnattributedFailureHoldsEveryChange": {
			reason: "A failure that isn't any one package's, like the LockRevision being deleted, holds back every change it made.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040, lDummy), failed("deleted"), withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "the LockRevision was deleted"})),
				},
				pkgs: []v1.Package{
					pkgNop(nop + ":v0.4.0"),
					function("function-dummy", dummy+":v0.4.0"),
				},
			},
			want: want{
				holds: map[plan.Key]plan.Hold{
					{Kind: plan.KindProvider, Name: "provider-nop"}:   {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: deleted"},
					{Kind: plan.KindFunction, Name: "function-dummy"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: deleted"},
				},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"EditedSettingsOfInstalledDependency": {
			reason: "A failed edit to the settings of a package the package manager installed is held back like a root's change.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lPlatform100, lCCNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lPlatform100, lCCNopCustom030), failed("Provider crossplane-contrib-provider-nop: crashloop"), withFailures(ccNopFailed)),
				},
				pkgs: []v1.Package{pkgPlatform(platform + ":v1.0.0"), pkgCCNop(nop+":v0.3.0", withRuntimeConfig("custom"))},
			},
			want: want{
				holds:   map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: ccNop}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: Provider crossplane-contrib-provider-nop: crashloop"}},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"LeftoverDependencyIsntHeld": {
			reason: "A package the package manager created for a failed LockRevision isn't installed, so it isn't a change to hold back. The root that needed it is.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lDummy), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lDummy, lPlatform100, lCCNop030), failed("Provider crossplane-contrib-provider-nop: crashloop"), withFailures(ccNopFailed)),
				},
				pkgs: []v1.Package{pkgPlatform(platform + ":v1.0.0"), pkgCCNop(nop + ":v0.3.0")},
			},
			want: want{
				holds:   map[plan.Key]plan.Hold{{Kind: plan.KindConfiguration, Name: "platform"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: Provider crossplane-contrib-provider-nop: crashloop"}},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"PausedPackageIsntHeld": {
			reason: "Planning never changes a paused package, so a failed LockRevision holds nothing back for it. Holding it would come and go as planning stops and starts.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
				},
				pkgs: []v1.Package{pkgNop(nop+":v0.4.0", paused())},
			},
		},
		"NoActiveLockRevision": {
			reason: "A failed LockRevision holds back the change it made though someone deleted the LockRevision it built on, and none is active.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
				},
				pkgs: []v1.Package{pkgNop(nop + ":v0.4.0")},
			},
			want: want{
				holds:   map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: Provider provider-nop: crashloop"}},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"FailedTagMoveHoldsDigest": {
			reason: "A root whose pull policy is Always changes when its tag moves, though its spec doesn't. A failed LockRevision that moved it holds back the digest it moved to, so planning doesn't make the same LockRevision again.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lLatest030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lLatest040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
				},
				pkgs: []v1.Package{pkgNop(nop+":latest", withPullPolicy(corev1.PullAlways))},
			},
			want: want{
				holds:   map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: Provider provider-nop: crashloop", Digests: map[string]string{dNop040: "LockRevision lock-2 failed: Provider provider-nop: crashloop"}}},
				holding: map[string]bool{"lock-2": true},
			},
		},
		"FailedTagMovesOnTheSameBase": {
			reason: "Each failed LockRevision that moved a tag while the same LockRevision was active holds back the digest it moved to, so planning doesn't try an older one again if the tag moves back to it.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lLatest030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lLatest040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
					lockRevision(3, withBase("lock-1"), withPackages(lLatest050), failed("Provider provider-nop: oomkilled"), withFailures(nopFailed)),
				},
				pkgs: []v1.Package{pkgNop(nop+":latest", withPullPolicy(corev1.PullAlways))},
			},
			want: want{
				holds: map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {
					Reason:  plan.HoldActivationFailed,
					Message: "LockRevision lock-3 failed: Provider provider-nop: oomkilled",
					Digests: map[string]string{
						dNop040: "LockRevision lock-2 failed: Provider provider-nop: crashloop",
						dNop050: "LockRevision lock-3 failed: Provider provider-nop: oomkilled",
					},
				}},
				holding: map[string]bool{"lock-2": true, "lock-3": true},
			},
		},
		"FailedTagMoveOnAnotherBase": {
			reason: "A failed LockRevision holds back the digest a tag moved to only while its base is active. Once another LockRevision activates, planning may try the digest again.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lLatest030), superseded()),
					lockRevision(2, withBase("lock-1"), withPackages(lLatest040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed)),
					lockRevision(3, withBase("lock-1"), withPackages(lDummy, lLatest030), committed()),
				},
				pkgs: []v1.Package{pkgNop(nop+":latest", withPullPolicy(corev1.PullAlways))},
			},
		},
		"RecreatedPackageIsntHeld": {
			reason: "A package created after the failed LockRevision is another package with the same name, for example one someone deleted while the LockRevision activated and created again. The failed LockRevision doesn't hold it back.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("Provider provider-nop was deleted"), withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "Provider provider-nop was deleted"}), createdLR(t0)),
				},
				pkgs: []v1.Package{pkgNop(nop+":v0.4.0", createdPkg(t0.Add(time.Minute)))},
			},
		},
		"DeletedFailedLockRevision": {
			reason: "Deleting a failed LockRevision lets planning try its changes again.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("Provider provider-nop: crashloop"), withFailures(nopFailed), deletedLR()),
				},
				pkgs: []v1.Package{pkgNop(nop + ":v0.4.0")},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			holds, holding := FailedHolds(tc.args.lockRevisions, tc.args.pkgs)
			if diff := cmp.Diff(tc.want.holds, holds, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nFailedHolds(...): -want holds, +got holds:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.holding, holding, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nFailedHolds(...): -want holding, +got holding:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestTrack(t *testing.T) {
	pkg := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":latest", Settings: runtimeDefaults}
	k := pkg.Key()
	conflict := plan.Hold{Reason: plan.HoldConflict, Message: "conflict"}
	unpacking := plan.Hold{Reason: plan.HoldUnpacking, Message: "unpacking"}
	failed := plan.Hold{Reason: plan.HoldActivationFailed, Message: "failed", Digests: map[string]string{dNop040: "failed"}}

	type args struct {
		tracked  fakeTracker
		withheld map[plan.Key]plan.Hold
		held     map[plan.Key]plan.Hold
	}

	cases := map[string]struct {
		reason string
		args   args
		want   fakeTracker
	}{
		"RemembersHeldChange": {
			reason: "We remember a change planning held back.",
			args:   args{tracked: fakeTracker{}, held: map[plan.Key]plan.Hold{k: conflict}},
			want:   fakeTracker{k: conflict},
		},
		"ForgetsMadeChange": {
			reason: "We forget a change planning made.",
			args:   args{tracked: fakeTracker{k: conflict}},
			want:   fakeTracker{},
		},
		"KeepsWithheldChange": {
			reason: "Planning didn't try a change we told it to hold back, so we remember it as it was.",
			args:   args{tracked: fakeTracker{k: conflict}, withheld: map[plan.Key]plan.Hold{k: conflict}, held: map[plan.Key]plan.Hold{k: unpacking}},
			want:   fakeTracker{k: conflict},
		},
		"RemembersDigestHold": {
			reason: "Planning decides whether a hold on digests applies, so we remember what it decided.",
			args:   args{tracked: fakeTracker{}, withheld: map[plan.Key]plan.Hold{k: failed}, held: map[plan.Key]plan.Hold{k: failed}},
			want:   fakeTracker{k: failed},
		},
		"ForgetsReleasedDigestHold": {
			reason: "Planning released a hold on digests because the tag moved on, so we forget it.",
			args:   args{tracked: fakeTracker{k: failed}, withheld: map[plan.Key]plan.Hold{k: failed}},
			want:   fakeTracker{},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			Track(tc.args.tracked, []plan.Package{pkg}, tc.args.withheld, tc.args.held)
			if diff := cmp.Diff(tc.want, tc.args.tracked); diff != "" {
				t.Errorf("\n%s\nTrack(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestBackoffTracker(t *testing.T) {
	nop040 := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Settings: runtimeDefaults}
	nop050 := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.5.0", Settings: runtimeDefaults}
	nopCustom := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Settings: runtimeCustom}
	conflict := plan.Hold{Reason: plan.HoldConflict, Message: "conflict"}
	failed := plan.Hold{Reason: plan.HoldActivationFailed, Message: "failed", Digests: map[string]string{dNop040: "failed"}}

	// A step does something to the tracker at an offset from t0.
	type step struct {
		at     time.Duration
		hold   *plan.Package
		forget bool

		// with is the hold, if it isn't conflict.
		with *plan.Hold
	}
	type args struct {
		steps []step
		at    time.Duration
		pkgs  []plan.Package
	}
	type want struct {
		holds map[plan.Key]TrackedHold
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NotDueUntilBackoff": {
			reason: "A held change isn't due a retry until its first backoff expires.",
			args: args{
				steps: []step{{hold: &nop040}},
				at:    4 * time.Second,
				pkgs:  []plan.Package{nop040},
			},
			want: want{holds: map[plan.Key]TrackedHold{nop040.Key(): {Hold: conflict}}},
		},
		"DueOnceBackoffExpires": {
			reason: "A held change is due a retry once its backoff expires, and is still held until planning makes it.",
			args: args{
				steps: []step{{hold: &nop040}},
				at:    5 * time.Second,
				pkgs:  []plan.Package{nop040},
			},
			want: want{holds: map[plan.Key]TrackedHold{nop040.Key(): {Hold: conflict, Due: true}}},
		},
		"BackoffDoubles": {
			reason: "Each time planning holds a change back again, it waits twice as long to retry it.",
			args: args{
				steps: []step{{hold: &nop040}, {at: 5 * time.Second, hold: &nop040}},
				at:    14 * time.Second,
				pkgs:  []plan.Package{nop040},
			},
			want: want{holds: map[plan.Key]TrackedHold{nop040.Key(): {Hold: conflict}}},
		},
		"BackoffIsCapped": {
			reason: "Backoff never exceeds its maximum.",
			args: args{
				steps: []step{{hold: &nop040}, {hold: &nop040}, {hold: &nop040}, {hold: &nop040}, {hold: &nop040}},
				at:    20 * time.Second,
				pkgs:  []plan.Package{nop040},
			},
			want: want{holds: map[plan.Key]TrackedHold{nop040.Key(): {Hold: conflict, Due: true}}},
		},
		"DigestHoldDoesntBackOff": {
			reason: "Planning decides whether a hold on digests applies each time it plans, so a hold that follows one doesn't inherit its backoff.",
			args: args{
				steps: []step{{hold: &nop040, with: &failed}, {hold: &nop040, with: &failed}, {hold: &nop040, with: &failed}, {hold: &nop040}},
				at:    5 * time.Second,
				pkgs:  []plan.Package{nop040},
			},
			want: want{holds: map[plan.Key]TrackedHold{nop040.Key(): {Hold: conflict, Due: true}}},
		},
		"VersionChangeForgets": {
			reason: "A held change is forgotten once its package's spec.package changes.",
			args: args{
				steps: []step{{hold: &nop040}},
				pkgs:  []plan.Package{nop050},
			},
		},
		"SettingsChangeForgets": {
			reason: "A held change is forgotten once its package's settings change.",
			args: args{
				steps: []step{{hold: &nop040}},
				pkgs:  []plan.Package{nopCustom},
			},
		},
		"Forget": {
			reason: "Planning forgets a change it made.",
			args: args{
				steps: []step{{hold: &nop040}, {hold: &nop040, forget: true}},
				pkgs:  []plan.Package{nop040},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			now := t0
			tr := NewBackoffTracker(5*time.Second, 20*time.Second)
			tr.now = func() time.Time { return now }
			for _, s := range tc.args.steps {
				now = t0.Add(s.at)
				if s.forget {
					tr.Forget(s.hold.Key())
					continue
				}
				h := conflict
				if s.with != nil {
					h = *s.with
				}
				tr.Hold(*s.hold, h)
			}
			now = t0.Add(tc.args.at)
			got := tr.Holds(tc.args.pkgs)
			if diff := cmp.Diff(tc.want.holds, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nHolds(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestIntervalRefresher(t *testing.T) {
	k := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}

	type args struct {
		refreshed []time.Duration
		at        time.Duration
	}
	type want struct {
		refresh bool
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"First": {
			reason: "A tag nothing resolved yet is due to be resolved.",
			want:   want{refresh: true},
		},
		"WithinInterval": {
			reason: "A tag resolved less than an interval ago isn't due.",
			args:   args{refreshed: []time.Duration{0}, at: 59 * time.Second},
			want:   want{refresh: false},
		},
		"AfterInterval": {
			reason: "A tag resolved an interval ago is due again.",
			args:   args{refreshed: []time.Duration{0}, at: time.Minute},
			want:   want{refresh: true},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			now := t0
			r := NewIntervalRefresher(time.Minute)
			r.now = func() time.Time { return now }
			for _, at := range tc.args.refreshed {
				now = t0.Add(at)
				r.Refresh(k)
			}
			now = t0.Add(tc.args.at)
			if diff := cmp.Diff(tc.want.refresh, r.Refresh(k)); diff != "" {
				t.Errorf("\n%s\nRefresh(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
