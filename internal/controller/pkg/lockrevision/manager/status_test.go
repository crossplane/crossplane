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

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// ignoreTimes ignores when conditions changed.
var ignoreTimes = cmpopts.IgnoreFields(xpv2.Condition{}, "LastTransitionTime")

func withStatus(cs []xpv2.Condition, current string) pkgMod {
	return func(p v1.Package) {
		p.SetConditions(cs...)
		p.GetPackageStatus().CurrentRevision = current
		p.GetPackageStatus().CurrentIdentifier = p.GetPackageSpec().Package
	}
}

func notInstalledBecause(reason xpv2.ConditionReason, msg string) xpv2.Condition {
	return xpv2.Condition{Type: v1.TypeInstalled, Status: corev1.ConditionFalse, Reason: reason, Message: msg}
}

func TestSetStatus(t *testing.T) {
	nop030 := provider("provider-nop", nop+":v0.3.0")
	nop040 := provider("provider-nop", nop+":v0.4.0")
	custom := provider("provider-nop", nop+":v0.4.0", withRuntimeConfig("custom"))
	ccnop030 := provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))

	type args struct {
		cp    *ControlPlane
		p     v1.Package
		holds map[plan.Key]plan.Hold
	}
	type want struct {
		p v1.Package
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Installed": {
			reason: "A package the active LockRevision installs is installed, and healthy if the revision that runs is.",
			args: args{
				cp: &ControlPlane{
					Revisions:     []v1.PackageRevision{providerRevision(nop040, rNop040, nop+":v0.4.0", 1, withDigest(dNop040), activeRev(), healthyRev())},
					LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), committed())},
				},
				p: provider("provider-nop", nop+":v0.4.0", withGeneration(3)),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withGeneration(3), withStatus([]xpv2.Condition{
				withObserved(v1.Active(), 3),
				withObserved(v1.Healthy(), 3),
			}, rNop040))},
		},
		"Activating": {
			reason: "A package a LockRevision that's activating installs is installed. Its health is the health of the revision that still runs.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040)),
					},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), activating()),
					},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop040))},
		},
		"FirstInstallActivating": {
			reason: "A new package a LockRevision that's activating installs is installed, but nothing runs it until the LockRevision commits, so it has no health yet.",
			args: args{
				cp: &ControlPlane{
					Revisions:     []v1.PackageRevision{providerRevision(nop040, rNop040, nop+":v0.4.0", 1, withDigest(dNop040), activeRev(), healthyRev())},
					LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), activating())},
				},
				p: provider("provider-nop", nop+":v0.4.0", withPkgConditions(v1.Healthy())),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active()}, rNop040))},
		},
		"ChangeWaitsWhileAnotherActivates": {
			reason: "A package whose change waits to be planned while a LockRevision that doesn't change it activates stays installed, because its earlier version still runs.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev())},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop030, lDummy), activating()),
					},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				v1.Active().WithMessage("Waiting for the package manager to plan the change. " + nop + ":v0.3.0 is still running."),
				v1.Healthy(),
			}, rNop030))},
		},
		"AwaitingApproval": {
			reason: "A package whose change awaits approval isn't installed. Its current revision is the revision for its spec.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040)),
					},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0"}), inactive()),
					},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				notInstalledBecause(v1alpha1.ReasonPackageAwaitingApproval, "LockRevision lock-2 awaits approval. Set its spec.desiredState to Active to approve it."),
				v1.Healthy(),
			}, rNop040))},
		},
		"UnchangedWhileAnotherAwaitsApproval": {
			reason: "A LockRevision that awaits approval locks every package, but one it doesn't change is installed by the LockRevision it builds on.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev())},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop030, lDummy), withChanges(v1alpha1.PackageChange{Kind: plan.KindFunction, Name: "function-dummy", To: dummy + ":v0.4.0"}), inactive()),
					},
				},
				p: provider("provider-nop", nop+":v0.3.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.3.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop030))},
		},
		"HeldUnpacking": {
			reason: "A package whose change planning held back because it can't fetch a package is still unpacking, and says what still runs.",
			args: args{
				cp: &ControlPlane{
					Revisions:     []v1.PackageRevision{providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev())},
					LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
				},
				p:     provider("provider-nop", nop+":v0.4.0"),
				holds: map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {Reason: plan.HoldUnpacking, Message: "cannot fetch Provider provider-nop"}},
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				notInstalledBecause(v1.ReasonUnpacking, "cannot fetch Provider provider-nop. "+nop+":v0.3.0 is still running."),
				v1.Healthy(),
			}, rNop030))},
		},
		"HeldConflict": {
			reason: "A package whose change conflicts with another package reports the conflict.",
			args: args{
				cp:    &ControlPlane{},
				p:     provider("provider-nop", nop+":v0.4.0"),
				holds: map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {Reason: plan.HoldConflict, Message: "both define nopresources"}},
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				notInstalledBecause(v1alpha1.ReasonConflict, "both define nopresources"),
			}, ""))},
		},
		"ActivationFailed": {
			reason: "A package whose change failed to activate reports why. Its current revision is the revision for its spec, though it doesn't run.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040)),
					},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("crashloop")),
					},
				},
				p:     provider("provider-nop", nop+":v0.4.0"),
				holds: map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {Reason: plan.HoldActivationFailed, Message: "LockRevision lock-2 failed: crashloop"}},
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				notInstalledBecause(v1alpha1.ReasonActivationFailed, "LockRevision lock-2 failed: crashloop. "+nop+":v0.3.0 is still running."),
				v1.Healthy(),
			}, rNop040))},
		},
		"SpecRevisionOutlivesItsLockRevision": {
			reason: "A package's current revision is the revision for its spec while that revision exists, even after someone deletes the LockRevision that created it. Planning hasn't planned the spec again yet. Its earlier version still runs, so it stays installed.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040)),
					},
					LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				v1.Active().WithMessage("Waiting for the package manager to plan the change. " + nop + ":v0.3.0 is still running."),
				v1.Healthy(),
			}, rNop040))},
		},
		"SpecRevisionHasSpecSettings": {
			reason: "A revision at the spec's version with other settings isn't the revision for the spec. The package stays installed while its change waits to be planned.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(custom, rNop040, nop+":v0.4.0", 1, withDigest(dNop040), activeRev(), healthyRev()),
					},
					LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), committed())},
				},
				p: provider("provider-nop", nop+":v0.4.0", withRuntimeConfig("custom")),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withRuntimeConfig("custom"), withStatus([]xpv2.Condition{
				v1.Active().WithMessage("Waiting for the package manager to plan the change. " + nop + ":v0.4.0 is still running."),
				v1.Healthy(),
			}, rNop040))},
		},
		"RunsUnlockedRevision": {
			reason: "A package no LockRevision locks, whose revision another package manager activated, reports that revision as current, and its health.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop040, "provider-nop-0123456789ab", nop+":v0.4.0", 1, activeRev(), healthyRev()),
					},
				},
				p:     provider("provider-nop", nop+":v0.4.0"),
				holds: map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "provider-nop"}: {Reason: plan.HoldConflict, Message: "both define nopresources"}},
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				notInstalledBecause(v1alpha1.ReasonConflict, "both define nopresources. "+nop+":v0.4.0 is still running."),
				v1.Healthy(),
			}, "provider-nop-0123456789ab"))},
		},
		"AdoptedRevisionInstallsSpec": {
			reason: "A package's current revision is the one the active LockRevision installs its spec with, even if another revision planning named installs the same spec. Adoption locks revisions another package manager named.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040), stoppedRev()),
						providerRevision(nop040, "provider-nop-0123456789ab", nop+":v0.4.0", 3, withDigest(dNop040), activeRev(), healthyRev()),
					},
					LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(func() v1alpha1.LockedPackage {
						l := lNop040
						l.Revision = "provider-nop-0123456789ab"
						return l
					}()), committed())},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, "provider-nop-0123456789ab"))},
		},
		"LockedRevisionStopped": {
			reason: "A package whose locked revision doesn't run, while another of its revisions does, reports the health of the one that runs. A LockRevision that rolled forward runs the old revision again when it can't start the one it locks.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop040, "provider-nop-other", nop+":v0.4.0", 3, activeRev(), healthyRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040), stoppedRev()),
					},
					LockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), committed())},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop040))},
		},
		"HandingOverFromUnlockedRevision": {
			reason: "While a LockRevision hands a package over from a revision the active LockRevision doesn't lock, the package reports the health of that revision, which still runs, not of the new revision, nor the locked one that's stopped.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop030, "provider-nop-other", nop+":v0.3.0", 3, activeRev(), healthyRev()),
						providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), stoppedRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 4, withDigest(dNop040), activeRev()),
					},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), activating()),
					},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop040))},
		},
		"AdoptingRunningRevision": {
			reason: "While adoption's LockRevision activates, a package whose revision it locks reports that revision's health. The revision already runs, though the LockRevision that was active locks one that's stopped.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), stoppedRev()),
						providerRevision(nop040, "provider-nop-other", nop+":v0.4.0", 2, withDigest(dNop040), activeRev(), healthyRev()),
					},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(func() v1alpha1.LockedPackage {
							l := lNop040
							l.Revision = "provider-nop-other"
							return l
						}()), adopted(), activating()),
					},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, "provider-nop-other"))},
		},
		"HandingOverFromStoppedRevision": {
			reason: "While a LockRevision hands a package over from the revision the active one locks, the package reports that revision's health, even once it has stopped and before the new one runs.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), stoppedRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040), activeRev()),
					},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), activating()),
					},
				},
				p: provider("provider-nop", nop+":v0.4.0"),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{
				v1.Active(),
				v1.Unhealthy().WithMessage(`Package runtime health is "False" with message: The revision is inactive, and its runtime has stopped`),
			}, rNop040))},
		},
		"DependencyVersionChangeActivating": {
			reason: "A package the package manager installed is installed when a LockRevision that's activating moves it to another version. Its spec.package names the version that runs until the LockRevision commits.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						providerRevision(ccnop030, rCCNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev()),
						providerRevision(ccnop030, rCCNop040, nop+":v0.4.0", 2, withDigest(dNop040)),
					},
					LockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lPlatform100, lCCNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lPlatform110, lCCNop040), activating()),
					},
				},
				p: ccnop030,
			},
			want: want{p: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"), withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rCCNop030))},
		},
		"Paused": {
			reason: "A paused package reports only that it's paused.",
			args: args{
				cp: &ControlPlane{},
				p:  provider("provider-nop", nop+":v0.4.0", paused(), withPkgConditions(v1.Active())),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", paused(), withPkgConditions(v1.Active(), xpv2.ReconcilePaused()))},
		},
		"Deleted": {
			reason: "A package someone is deleting keeps its status, which describes what still runs.",
			args: args{
				cp: &ControlPlane{},
				p:  provider("provider-nop", nop+":v0.4.0", deletedPkg(), withPkgConditions(v1.Active())),
			},
			want: want{p: provider("provider-nop", nop+":v0.4.0", deletedPkg(), withPkgConditions(v1.Active()))},
		},
		"ExternalFunction": {
			reason: "A Function without a source reports the health of the revisions something else manages.",
			args: args{
				cp: &ControlPlane{
					Revisions: []v1.PackageRevision{
						functionRevision(function("function-dummy", ""), "function-dummy-abc", dummy+":v0.4.0", 1, notControlled(), activeRev(), healthyRev()),
					},
				},
				p: function("function-dummy", ""),
			},
			want: want{p: func() v1.Package {
				fn := function("function-dummy", "", withPkgConditions(v1.Active(), v1.Healthy()))
				fn.Status.ExternalRevisionRefs = []corev1.LocalObjectReference{{Name: "function-dummy-abc"}}
				return fn
			}()},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tc.args.cp.Packages = append(tc.args.cp.Packages, tc.args.p)
			SetStatus(tc.args.cp, tc.args.p, tc.args.holds)
			if diff := cmp.Diff(tc.want.p, tc.args.p, ignoreTimes); diff != "" {
				t.Errorf("\n%s\nSetStatus(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func withObserved(c xpv2.Condition, g int64) xpv2.Condition {
	c.ObservedGeneration = g
	return c
}

func TestLockPackages(t *testing.T) {
	type args struct {
		active *v1alpha1.LockRevision
	}
	type want struct {
		pkgs []v1beta1.LockPackage
	}

	skips := lNop040
	skips.Settings.SkipDependencyResolution = true
	pmSkips := lCCNop030
	pmSkips.Settings.SkipDependencyResolution = true

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoActive": {
			reason: "With no active LockRevision the Lock is empty.",
		},
		"Mirror": {
			reason: "The Lock lists each package the active LockRevision locks, by revision, in name order, with the dependencies its metadata declares.",
			args:   args{active: &v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Packages: []v1alpha1.LockedPackage{lPlatform100, lCCNop030}}}},
			want: want{pkgs: []v1beta1.LockPackage{
				{Name: rCCNop030, APIVersion: new(plan.APIVersion), Kind: new(plan.KindProvider), Source: nop, Version: "v0.3.0", Dependencies: []v1beta1.Dependency{}},
				{Name: rPlatform100, APIVersion: new(plan.APIVersion), Kind: new(plan.KindConfiguration), Source: platform, Version: "v1.0.0", Dependencies: []v1beta1.Dependency{
					{Package: nop, Type: new(v1beta1.ProviderPackageType), Constraints: ">=v0.3.0"},
				}},
			}},
		},
		"SkipsDependencyResolution": {
			reason: "A root that skips dependency resolution isn't in the Lock. A package the package manager installed is, whatever its settings.",
			args:   args{active: &v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Packages: []v1alpha1.LockedPackage{skips, pmSkips}}}},
			want: want{pkgs: []v1beta1.LockPackage{
				{Name: rCCNop030, APIVersion: new(plan.APIVersion), Kind: new(plan.KindProvider), Source: nop, Version: "v0.3.0", Dependencies: []v1beta1.Dependency{}},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := LockPackages(tc.args.active)
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLockPackages(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestResolved(t *testing.T) {
	type args struct {
		holds map[plan.Key]plan.Hold
	}
	type want struct {
		c xpv2.Condition
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NothingHeld": {
			reason: "Resolution succeeds while planning holds nothing back.",
			want:   want{c: v1beta1.ResolutionSucceeded()},
		},
		"Held": {
			reason: "Resolution fails while planning holds anything back, and says what, in name order.",
			args: args{holds: map[plan.Key]plan.Hold{
				{Kind: plan.KindProvider, Name: "provider-nop"}:   {Reason: plan.HoldConflict, Message: "conflict"},
				{Kind: plan.KindFunction, Name: "function-dummy"}: {Reason: plan.HoldUnpacking, Message: "cannot fetch"},
			}},
			want: want{c: v1beta1.ResolutionFailed(errors.New("planning held back Function function-dummy (cannot fetch); Provider provider-nop (conflict)"))},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Resolved(tc.args.holds)
			if diff := cmp.Diff(tc.want.c, got, ignoreTimes); diff != "" {
				t.Errorf("\n%s\nResolved(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
