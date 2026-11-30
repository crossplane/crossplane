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
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// notInstalled is the Installed condition of a package that isn't installed.
func notInstalled(reason xpv2.ConditionReason, msg string) xpv2.Condition {
	return xpv2.Condition{Type: v1.TypeInstalled, Status: corev1.ConditionFalse, Reason: reason, Message: msg}
}

func identified(ref, rev string) pkgMod {
	return withPkgStatus(func(s *v1.PackageStatus) {
		s.CurrentIdentifier = ref
		s.CurrentRevision = rev
	})
}

var waitingToPlan = v1.Unpacking().WithMessage("Waiting for the package manager to plan the package")

func TestStatus(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		s    *snapshot
		held map[plan.Key]string
	}
	type want struct {
		err    error
		writes []write
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	ref030, ref040 := nop+":v0.3.0", nop+":v0.4.0"

	// The package, and its revisions. Each test gets its own copies,
	// because status mutates them.
	pkg := func(ref string, mods ...pkgMod) *v1.Provider { return provider("provider-nop", ref, mods...) }
	owner := pkg(ref040)
	running030 := func() v1.PackageRevision {
		return providerRevision(owner, rNop030, ref030, 1, activeRev(), healthyRev())
	}
	unhealthy040 := func() v1.PackageRevision {
		return providerRevision(owner, rNop040, ref040, 2, unhealthyRev("boom"), withRevStatus(func(s *v1.PackageRevisionStatus) {
			s.ResolvedPackage = "registry.example.org/crossplane-contrib/provider-nop:v0.4.0"
			s.AppliedImageConfigRefs = []v1.ImageConfigRef{{Name: "mirror", Reason: v1.ImageConfigReasonRewrite}}
		}))
	}
	resolved := withPkgStatus(func(s *v1.PackageStatus) {
		s.ResolvedPackage = "registry.example.org/crossplane-contrib/provider-nop:v0.4.0"
		s.AppliedImageConfigRefs = []v1.ImageConfigRef{{Name: "mirror", Reason: v1.ImageConfigReasonRewrite}}
	})
	unhealthy := v1.Unhealthy().WithMessage(`Package revision health is "False" with message: boom`)

	active030 := lockRevision("lock-a", 1, committed(), withPackages(lNop030))

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Installed": {
			reason: "A package the active LockRevision installs at its spec is installed at that revision. Its health, resolved package, and applied ImageConfigs are its revision's.",
			args: args{s: &snapshot{
				packages: []v1.Package{pkg(ref040)},
				revisions: []v1.PackageRevision{providerRevision(owner, rNop040, ref040, 2, activeRev(), unhealthyRev("boom"), withRevStatus(func(s *v1.PackageRevisionStatus) {
					s.ResolvedPackage = "registry.example.org/crossplane-contrib/provider-nop:v0.4.0"
					s.AppliedImageConfigRefs = []v1.ImageConfigRef{{Name: "mirror", Reason: v1.ImageConfigReasonRewrite}}
				}))},
				lrs: []v1alpha1.LockRevision{lockRevision("lock-b", 2, committed(), withPackages(lNop040))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040, withPkgConditions(v1.Active(), unhealthy), identified(ref040, rNop040), resolved)},
			}},
		},
		"Activating": {
			reason: "A package whose spec an activating LockRevision installs is installed at its new revision, but its health is that of the revision that's running.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref040)},
				revisions: []v1.PackageRevision{running030(), unhealthy040()},
				lrs:       []v1alpha1.LockRevision{active030, lockRevision("lock-b", 2, activating(), withPackages(lNop040))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040, withPkgConditions(v1.Active(), v1.Healthy()), identified(ref040, rNop040), resolved)},
			}},
		},
		"Approved": {
			reason: "A package whose spec an approved LockRevision installs, before it starts activating, is reported installed at its new revision.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref040)},
				revisions: []v1.PackageRevision{running030()},
				lrs:       []v1alpha1.LockRevision{active030, lockRevision("lock-b", 2, pending(), withPackages(lNop040))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040, withPkgConditions(v1.Active(), v1.Healthy()), identified(ref040, rNop040))},
			}},
		},
		"AwaitingApproval": {
			reason: "A package whose spec a LockRevision awaiting approval installs isn't installed, and says how to approve it. Its current revision is the one awaiting approval.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref040)},
				revisions: []v1.PackageRevision{running030(), unhealthy040()},
				lrs:       []v1alpha1.LockRevision{active030, lockRevision("lock-b", 2, awaitingApproval(), withPackages(lNop040))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040,
					withPkgConditions(notInstalled(v1alpha1.ReasonPackageAwaitingApproval, "LockRevision lock-b awaits approval. Set its spec.desiredState to Active to approve it."), v1.Healthy()),
					identified(ref040, rNop040), resolved)},
			}},
		},
		"HeldConflict": {
			reason: "A package planning held back isn't installed, says why, and says what's still running. Its current revision is the one that's running.",
			args: args{
				s: &snapshot{
					packages:  []v1.Package{pkg(ref040)},
					revisions: []v1.PackageRevision{running030()},
					lrs:       []v1alpha1.LockRevision{active030},
				},
				held: map[plan.Key]string{nopKey: "Provider provider-nop conflicts with Provider other"},
			},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040,
					withPkgConditions(notInstalled(v1alpha1.ReasonConflict, "Provider provider-nop conflicts with Provider other. "+ref030+" is still running."), v1.Healthy()),
					identified(ref040, rNop030))},
			}},
		},
		"HeldActivationFailed": {
			reason: "A package held back because a LockRevision that changed it failed reports that activation failed. The failed LockRevision doesn't install it.",
			args: args{
				s: &snapshot{
					packages:  []v1.Package{pkg(ref040)},
					revisions: []v1.PackageRevision{running030(), unhealthy040()},
					lrs:       []v1alpha1.LockRevision{active030, lockRevision("lock-b", 2, failed("boom"), withPackages(lNop040))},
				},
				held: map[plan.Key]string{nopKey: "LockRevision lock-b failed: boom"},
			},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040,
					withPkgConditions(notInstalled(v1alpha1.ReasonActivationFailed, "LockRevision lock-b failed: boom. "+ref030+" is still running."), v1.Healthy()),
					identified(ref040, rNop030))},
			}},
		},
		"HeldNew": {
			reason: "A new package planning held back has nothing running, so no current revision and no health.",
			args: args{
				s:    &snapshot{packages: []v1.Package{pkg(ref040, withPkgConditions(v1.UnknownHealth()))}},
				held: map[plan.Key]string{nopKey: "Provider provider-nop conflicts with Provider other"},
			},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040,
					withPkgConditions(notInstalled(v1alpha1.ReasonConflict, "Provider provider-nop conflicts with Provider other")),
					identified(ref040, ""))},
			}},
		},
		"NotPlanned": {
			reason: "A package no LockRevision installs, and that planning didn't hold back, waits to be planned.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref040)},
				revisions: []v1.PackageRevision{running030()},
				lrs:       []v1alpha1.LockRevision{active030},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040, withPkgConditions(waitingToPlan, v1.Healthy()), identified(ref040, rNop030))},
			}},
		},
		"InvalidRef": {
			reason: "No LockRevision installs a package whose spec.package is invalid.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg("not a ref")},
				revisions: []v1.PackageRevision{running030()},
				lrs:       []v1alpha1.LockRevision{active030},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg("not a ref", withPkgConditions(waitingToPlan, v1.Healthy()), identified("not a ref", rNop030))},
			}},
		},
		"SupersededIgnored": {
			reason: "A superseded LockRevision that installs a package's spec doesn't install it. Planning returns to it first.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref030)},
				revisions: []v1.PackageRevision{running030()},
				lrs: []v1alpha1.LockRevision{
					lockRevision("lock-a", 1, superseded(), withPackages(lNop030)),
					lockRevision("lock-b", 2, committed(), withPackages(lNop040)),
				},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref030, withPkgConditions(waitingToPlan), identified(ref030, rNop040))},
			}},
		},
		"SettingsChanged": {
			reason: "A package whose settings changed isn't installed by a LockRevision that locks its old settings.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref030, withRuntimeConfig("custom"))},
				revisions: []v1.PackageRevision{running030()},
				lrs:       []v1alpha1.LockRevision{active030},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref030, withRuntimeConfig("custom"), withPkgConditions(waitingToPlan, v1.Healthy()), identified(ref030, rNop030))},
			}},
		},
		"Adopted": {
			reason: "A revision adoption locked has a name planning wouldn't derive, but installs the package's spec if its settings match.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref030)},
				revisions: []v1.PackageRevision{providerRevision(owner, "provider-nop-legacy", ref030, 1, activeRev(), healthyRev())},
				lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), adoptedLR(), withPackages(
					locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, "provider-nop-legacy")))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref030, withPkgConditions(v1.Active(), v1.Healthy()), identified(ref030, "provider-nop-legacy"))},
			}},
		},
		"AdoptedSettingsChanged": {
			reason: "A revision adoption locked doesn't install the package's spec if the package's settings changed since.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref030, withRuntimeConfig("custom"))},
				revisions: []v1.PackageRevision{providerRevision(owner, "provider-nop-legacy", ref030, 1, activeRev(), healthyRev())},
				lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), adoptedLR(), withPackages(
					locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, "provider-nop-legacy")))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref030, withRuntimeConfig("custom"), withPkgConditions(waitingToPlan, v1.Healthy()), identified(ref030, "provider-nop-legacy"))},
			}},
		},
		"PackageManagerInstalled": {
			reason: "A package the package manager installed is installed by whichever LockRevision locks it, whatever its spec says, because planning chooses its version.",
			args: args{s: &snapshot{
				packages:  []v1.Package{provider(ccNop, ref040, installedByPM(ref040))},
				revisions: []v1.PackageRevision{providerRevision(provider(ccNop, ref040), rCCNop030, ref030, 1, activeRev(), healthyRev())},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lCCNop030))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: provider(ccNop, ref040, installedByPM(ref040), withPkgConditions(v1.Active(), v1.Healthy()), identified(ref040, rCCNop030))},
			}},
		},
		"Paused": {
			reason: "A paused package's spec changes nothing. Only its paused condition changes. The rest of its status still describes the generation it described before it paused.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref040, paused(), withPkgConditions(v1.Active(), v1.Healthy()), identified(ref030, rNop030))},
				revisions: []v1.PackageRevision{running030(), unhealthy040()},
				lrs:       []v1alpha1.LockRevision{active030, lockRevision("lock-b", 2, awaitingApproval(), withPackages(lNop040))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040, paused(), withPkgConditions(v1.Active(), v1.Healthy(), xpv2.ReconcilePaused()), identified(ref030, rNop030))},
			}},
		},
		"Unpaused": {
			reason: "A package that's no longer paused loses its paused condition.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref030, withPkgConditions(xpv2.ReconcilePaused()))},
				revisions: []v1.PackageRevision{running030()},
				lrs:       []v1alpha1.LockRevision{active030},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref030, withPkgConditions(v1.Active(), v1.Healthy()), identified(ref030, rNop030))},
			}},
		},
		"Deleted": {
			reason: "A deleted package's status still describes what runs until it's gone. It isn't updated.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref040, deletedPkg())},
				revisions: []v1.PackageRevision{running030()},
				lrs:       []v1alpha1.LockRevision{active030},
			}},
		},
		"Unchanged": {
			reason: "A package whose status is already right isn't updated.",
			args: args{s: &snapshot{
				packages:  []v1.Package{pkg(ref030, withPkgConditions(v1.Active(), v1.Healthy()), identified(ref030, rNop030))},
				revisions: []v1.PackageRevision{running030()},
				lrs:       []v1alpha1.LockRevision{active030},
			}},
		},
		"Configuration": {
			reason: "A configuration has no runtime, so its revision's health alone decides its health.",
			args: args{s: &snapshot{
				packages:  []v1.Package{configuration("platform", platform+":v1.1.0")},
				revisions: []v1.PackageRevision{configurationRevision(configuration("platform", platform+":v1.1.0"), rPlatform110, platform+":v1.1.0", 1, activeRev(), func(r v1.PackageRevision) { r.SetConditions(v1.RevisionHealthy()) })},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lPlatform110))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: configuration("platform", platform+":v1.1.0", withPkgConditions(v1.Active(), v1.Healthy()), identified(platform+":v1.1.0", rPlatform110))},
			}},
		},
		"FunctionExternalRevisions": {
			reason: "A Function with a source lists the revisions something else manages, such as those a Composition created for it.",
			args: args{s: &snapshot{
				packages: []v1.Package{function("function-dummy", dummy+":v0.4.0")},
				revisions: []v1.PackageRevision{
					functionRevision(function("function-dummy", ""), rDummy, dummy+":v0.4.0", 1, activeRev(), healthyRev()),
					functionRevision(function("function-dummy", ""), "function-dummy-external", dummy+":v0.5.0", 1, activeRev(), notControlled()),
				},
				lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lDummy))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: function("function-dummy", dummy+":v0.4.0", withPkgConditions(v1.Active(), v1.Healthy()), identified(dummy+":v0.4.0", rDummy), func(p v1.Package) {
					p.(*v1.Function).Status.ExternalRevisionRefs = []corev1.LocalObjectReference{{Name: "function-dummy-external"}}
				})},
			}},
		},
		"ExternalFunctionNoRevisions": {
			reason: "A Function with no source and no external revisions is inactive, with unknown health.",
			args: args{s: &snapshot{
				packages: []v1.Package{function("function-dummy", "", withPkgStatus(func(s *v1.PackageStatus) { s.CurrentRevision = "stale" }))},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: function("function-dummy", "", withPkgConditions(v1.Inactive().WithMessage("Package has no external revisions"), v1.UnknownHealth()))},
			}},
		},
		"ExternalFunction": {
			reason: "A Function with no source is active if it has external revisions, sorted by name. It's unhealthy if any of them is.",
			args: args{s: &snapshot{
				packages: []v1.Package{function("function-dummy", "")},
				revisions: []v1.PackageRevision{
					functionRevision(function("function-dummy", ""), "function-dummy-b", dummy+":v0.4.0", 1, notControlled(), unhealthyRev("boom")),
					functionRevision(function("function-dummy", ""), "function-dummy-a", dummy+":v0.5.0", 1, notControlled(), healthyRev()),
					functionRevision(function("other", ""), "other-a", dummy+":v0.5.0", 1, notControlled(), unhealthyRev("other")),
				},
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: function("function-dummy", "", withPkgConditions(v1.Active(), unhealthy), func(p v1.Package) {
					p.(*v1.Function).Status.ExternalRevisionRefs = []corev1.LocalObjectReference{{Name: "function-dummy-a"}, {Name: "function-dummy-b"}}
				})},
			}},
		},
		"UpdateConflict": {
			reason: "A conflict updating a package's status is ignored. The next reconcile updates it.",
			params: params{client: test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(kerrors.NewConflict(schema.GroupResource{}, "provider-nop", errBoom))}},
			args:   args{s: &snapshot{packages: []v1.Package{pkg(ref040)}}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040, withPkgConditions(waitingToPlan), identified(ref040, ""))},
			}},
		},
		"UpdateNotFound": {
			reason: "A package that's gone doesn't need its status updated.",
			params: params{client: test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(kerrors.NewNotFound(schema.GroupResource{}, "provider-nop"))}},
			args:   args{s: &snapshot{packages: []v1.Package{pkg(ref040)}}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: pkg(ref040, withPkgConditions(waitingToPlan), identified(ref040, ""))},
			}},
		},
		"UpdateError": {
			reason: "We should return an error if we can't update a package's status.",
			params: params{client: test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom)}},
			args:   args{s: &snapshot{packages: []v1.Package{pkg(ref040)}}},
			want: want{
				err: errors.Wrap(errBoom, "cannot update the status of Provider provider-nop"),
				writes: []write{
					{Verb: "UpdateStatus", Object: pkg(ref040, withPkgConditions(waitingToPlan), identified(ref040, ""))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.status(context.Background(), tc.args.s, tc.args.held)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.status(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty(), test.EquateConditions()); diff != "" {
				t.Errorf("\n%s\nr.status(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestHeldReason(t *testing.T) {
	type args struct {
		k   plan.Key
		why string
	}
	type want struct {
		reason xpv2.ConditionReason
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}

	cases := map[string]struct {
		reason string
		skip   string
		args   args
		want   want
	}{
		"ActivationFailed": {
			reason: "A root a failed LockRevision holds back reports that activation failed.",
			args:   args{k: nopKey, why: "LockRevision lock-b failed: boom"},
			want:   want{reason: v1alpha1.ReasonActivationFailed},
		},
		"FetchFailed": {
			reason: "A root planning can't fetch is still unpacking, as it is today. The planner reports it as 'cannot fetch <kind> <name>: <error>'.",
			args:   args{k: nopKey, why: "cannot fetch Provider provider-nop: " + nop + ":v0.4.0: 403 Forbidden"},
			want:   want{reason: v1.ReasonUnpacking},
		},
		"DependencyFetchFailed": {
			reason: "A root one of whose dependencies can't be fetched has a conflict, not a fetch failure of its own.",
			args:   args{k: nopKey, why: "cannot fetch dependency " + nop + " at v0.4.0: 403 Forbidden"},
			want:   want{reason: v1alpha1.ReasonConflict},
		},
		"Conflict": {
			reason: "Anything else is a conflict.",
			args:   args{k: nopKey, why: "Provider provider-nop conflicts with Provider other"},
			want:   want{reason: v1alpha1.ReasonConflict},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if tc.skip != "" {
				t.Skip(tc.skip)
			}
			got := heldReason(tc.args.k, tc.args.why)
			if diff := cmp.Diff(tc.want.reason, got); diff != "" {
				t.Errorf("\n%s\nheldReason(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// lockPkg returns a package in the Lock's format.
func lockPkg(rev, kind, source, ver string, deps ...v1beta1.Dependency) v1beta1.LockPackage {
	return v1beta1.LockPackage{Name: rev, APIVersion: new(plan.APIVersion), Kind: new(kind), Source: source, Version: ver, Dependencies: append([]v1beta1.Dependency{}, deps...)}
}

var (
	lpNop030      = lockPkg(rNop030, plan.KindProvider, nop, "v0.3.0")
	lpNop040      = lockPkg(rNop040, plan.KindProvider, nop, "v0.4.0")
	lpCCNop030    = lockPkg(rCCNop030, plan.KindProvider, nop, "v0.3.0")
	lpPlatform100 = lockPkg(rPlatform100, plan.KindConfiguration, platform, "v1.0.0",
		v1beta1.Dependency{Package: nop, Type: new(v1beta1.ProviderPackageType), Constraints: ">=v0.3.0"})
)

func lock(pkgs []v1beta1.LockPackage, c ...xpv2.Condition) *v1beta1.Lock {
	l := emptyLock()
	l.Packages = pkgs
	l.SetConditions(c...)
	return l
}

func TestMirror(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		s    *snapshot
		held map[plan.Key]string
	}
	type want struct {
		err    error
		writes []write
	}

	// getting returns a MockGetFn that gets the supplied Lock.
	getting := func(l *v1beta1.Lock) test.MockGetFn {
		return test.NewMockGetFn(nil, func(o client.Object) error {
			l.DeepCopyInto(o.(*v1beta1.Lock))
			return nil
		})
	}

	platformPkg := configuration("platform", platform+":v1.0.0")
	ccNopPkg := provider(ccNop, nop+":v0.3.0")
	withDep := &snapshot{
		revisions: []v1.PackageRevision{
			configurationRevision(platformPkg, rPlatform100, platform+":v1.0.0", 1, activeRev()),
			providerRevision(ccNopPkg, rCCNop030, nop+":v0.3.0", 1, activeRev()),
		},
		lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lPlatform100, lCCNop030))},
	}
	skipsDeps := &snapshot{
		revisions: []v1.PackageRevision{
			configurationRevision(platformPkg, rPlatform100, platform+":v1.0.0", 1, activeRev(), skipsDependencies()),
			providerRevision(ccNopPkg, rCCNop030, nop+":v0.3.0", 1, activeRev(), skipsDependencies()),
		},
		lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lPlatform100, lCCNop030))},
	}
	resolutionFailed := v1beta1.ResolutionFailed(errors.New("planning held back Configuration platform (conflict); Provider provider-nop (LockRevision lock-b failed: boom)"))

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"CreateLock": {
			reason: "A Lock that doesn't exist is created, then the active LockRevision is mirrored to it, sorted by revision name.",
			args:   args{s: withDep},
			want: want{writes: []write{
				{Verb: "Create", Object: emptyLock()},
				{Verb: "Update", Object: lock([]v1beta1.LockPackage{lpCCNop030, lpPlatform100})},
				{Verb: "UpdateStatus", Object: lock([]v1beta1.LockPackage{lpCCNop030, lpPlatform100}, v1beta1.ResolutionSucceeded())},
			}},
		},
		"SkipDependencyResolution": {
			reason: "A root that skips dependency resolution isn't in the Lock. A dependency is, whatever its settings.",
			params: params{client: test.MockClient{MockGet: getting(emptyLock())}},
			args:   args{s: skipsDeps},
			want: want{writes: []write{
				{Verb: "Update", Object: lock([]v1beta1.LockPackage{lpCCNop030})},
				{Verb: "UpdateStatus", Object: lock([]v1beta1.LockPackage{lpCCNop030}, v1beta1.ResolutionSucceeded())},
			}},
		},
		"Unchanged": {
			reason: "A Lock that already mirrors the active LockRevision isn't updated.",
			params: params{client: test.MockClient{MockGet: getting(lock([]v1beta1.LockPackage{lpCCNop030, lpPlatform100}, v1beta1.ResolutionSucceeded()))}},
			args:   args{s: withDep},
		},
		"Held": {
			reason: "The Lock reports that resolution failed while planning holds any root back, naming each root and why, sorted.",
			params: params{client: test.MockClient{MockGet: getting(lock([]v1beta1.LockPackage{lpCCNop030, lpPlatform100}, v1beta1.ResolutionSucceeded()))}},
			args: args{s: withDep, held: map[plan.Key]string{
				{Kind: plan.KindProvider, Name: "provider-nop"}:  "LockRevision lock-b failed: boom",
				{Kind: plan.KindConfiguration, Name: "platform"}: "conflict",
			}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: lock([]v1beta1.LockPackage{lpCCNop030, lpPlatform100}, resolutionFailed)},
			}},
		},
		"HeldEmpty": {
			reason: "An empty Lock reports that resolution failed while planning holds a root back.",
			params: params{client: test.MockClient{MockGet: getting(emptyLock())}},
			args:   args{s: &snapshot{}, held: map[plan.Key]string{{Kind: plan.KindProvider, Name: "provider-nop"}: "conflict"}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: lock(nil, v1beta1.ResolutionFailed(errors.New("planning held back Provider provider-nop (conflict)")))},
			}},
		},
		"EmptyWithoutCondition": {
			reason: "Like the Lock controller, the package manager doesn't report resolving an empty Lock.",
			params: params{client: test.MockClient{MockGet: getting(emptyLock())}},
			args:   args{s: &snapshot{}},
		},
		"EmptyAfterFailure": {
			reason: "An empty Lock that reported a failure reports success once nothing is held back.",
			params: params{client: test.MockClient{MockGet: getting(lock(nil, v1beta1.ResolutionFailed(errBoom)))}},
			args:   args{s: &snapshot{}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: lock(nil, v1beta1.ResolutionSucceeded())},
			}},
		},
		"Emptied": {
			reason: "A Lock whose packages no LockRevision installs any more is emptied.",
			params: params{client: test.MockClient{MockGet: getting(lock([]v1beta1.LockPackage{lpNop030}, v1beta1.ResolutionSucceeded()))}},
			args:   args{s: &snapshot{}},
			want: want{writes: []write{
				{Verb: "Update", Object: lock(nil, v1beta1.ResolutionSucceeded())},
			}},
		},
		"GetError": {
			reason: "We should return an error if we can't get the Lock.",
			params: params{client: test.MockClient{MockGet: test.NewMockGetFn(errBoom)}},
			args:   args{s: withDep},
			want:   want{err: errors.Wrap(errBoom, "cannot get Lock")},
		},
		"CreateError": {
			reason: "We should return an error if we can't create the Lock.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(errBoom)}},
			args:   args{s: withDep},
			want: want{
				err:    errors.Wrap(errBoom, "cannot create Lock"),
				writes: []write{{Verb: "Create", Object: emptyLock()}},
			},
		},
		"UpdateConflict": {
			reason: "A conflict updating the Lock is ignored. The next reconcile updates it.",
			params: params{client: test.MockClient{MockGet: getting(emptyLock()), MockUpdate: test.NewMockUpdateFn(kerrors.NewConflict(schema.GroupResource{}, "lock", errBoom))}},
			args:   args{s: withDep},
			want: want{writes: []write{
				{Verb: "Update", Object: lock([]v1beta1.LockPackage{lpCCNop030, lpPlatform100})},
			}},
		},
		"UpdateError": {
			reason: "We should return an error if we can't update the Lock.",
			params: params{client: test.MockClient{MockGet: getting(emptyLock()), MockUpdate: test.NewMockUpdateFn(errBoom)}},
			args:   args{s: withDep},
			want: want{
				err:    errors.Wrap(errBoom, "cannot update Lock"),
				writes: []write{{Verb: "Update", Object: lock([]v1beta1.LockPackage{lpCCNop030, lpPlatform100})}},
			},
		},
		"StatusConflict": {
			reason: "A conflict updating the Lock's status is ignored. The next reconcile updates it.",
			params: params{client: test.MockClient{MockGet: getting(emptyLock()), MockStatusUpdate: test.NewMockSubResourceUpdateFn(kerrors.NewConflict(schema.GroupResource{}, "lock", errBoom))}},
			args:   args{s: &snapshot{}, held: map[plan.Key]string{{Kind: plan.KindProvider, Name: "provider-nop"}: "conflict"}},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: lock(nil, v1beta1.ResolutionFailed(errors.New("planning held back Provider provider-nop (conflict)")))},
			}},
		},
		"StatusError": {
			reason: "We should return an error if we can't update the Lock's status.",
			params: params{client: test.MockClient{MockGet: getting(emptyLock()), MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom)}},
			args:   args{s: &snapshot{}, held: map[plan.Key]string{{Kind: plan.KindProvider, Name: "provider-nop"}: "conflict"}},
			want: want{
				err: errors.Wrap(errBoom, "cannot update Lock status"),
				writes: []write{
					{Verb: "UpdateStatus", Object: lock(nil, v1beta1.ResolutionFailed(errors.New("planning held back Provider provider-nop (conflict)")))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.mirror(context.Background(), tc.args.s, tc.args.held)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.mirror(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.mirror(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestLockPackage(t *testing.T) {
	type args struct {
		l v1alpha1.LockedPackage
	}
	type want struct {
		lp v1beta1.LockPackage
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoDependencies": {
			reason: "A package with no dependencies has an empty list of them, named by its revision.",
			args:   args{l: lNop030},
			want: want{lp: v1beta1.LockPackage{
				Name: rNop030, APIVersion: new(plan.APIVersion), Kind: new(plan.KindProvider), Source: nop, Version: "v0.3.0", Dependencies: []v1beta1.Dependency{},
			}},
		},
		"Dependencies": {
			reason: "Each dependency keeps the form its dependent declared it in.",
			args: args{l: locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.0.0", dPlatform100, rPlatform100,
				v1alpha1.LockedDependency{Package: nop, Type: new(plan.KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: ccNop},
				v1alpha1.LockedDependency{Package: dummy, APIVersion: new(plan.APIVersion), Kind: new(plan.KindFunction), Constraints: "v0.4.0", SatisfiedBy: "function-dummy"},
			)},
			want: want{lp: v1beta1.LockPackage{
				Name: rPlatform100, APIVersion: new(plan.APIVersion), Kind: new(plan.KindConfiguration), Source: platform, Version: "v1.0.0",
				Dependencies: []v1beta1.Dependency{
					{Package: nop, Type: new(v1beta1.ProviderPackageType), Constraints: ">=v0.3.0"},
					{Package: dummy, APIVersion: new(plan.APIVersion), Kind: new(plan.KindFunction), Constraints: "v0.4.0"},
				},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := lockPackage(tc.args.l)
			if diff := cmp.Diff(tc.want.lp, got); diff != "" {
				t.Errorf("\n%s\nlockPackage(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSetConditions(t *testing.T) {
	p := &v1.Provider{ObjectMeta: metav1.ObjectMeta{Generation: 3}}
	setConditions(p, v1.Active(), v1.Healthy())

	for _, ct := range []xpv2.ConditionType{v1.TypeInstalled, v1.TypeHealthy} {
		if got := p.GetCondition(ct).ObservedGeneration; got != 3 {
			t.Errorf("\nA package's conditions should record the generation they describe, so readers can tell a stale condition from a current one.\nsetConditions(...): %s observedGeneration: want 3, got %d", ct, got)
		}
	}
}
