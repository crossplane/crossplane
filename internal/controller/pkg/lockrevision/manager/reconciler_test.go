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
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

func TestLockRevisions(t *testing.T) {
	type args struct {
		lockRevisions []v1alpha1.LockRevision
		p             plan.Plan
	}
	type want struct {
		create []v1alpha1.LockRevision
		del    []string
	}

	nopChange := v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged}
	manualChange := nopChange
	manualChange.NeedsApproval = v1alpha1.ApprovalManualActivationPolicy
	dummyChange := v1alpha1.PackageChange{Kind: plan.KindFunction, Name: "function-dummy", To: dummy + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NothingChanges": {
			reason: "A plan that changes nothing wants no new LockRevision.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
				p:             plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}},
			},
		},
		"FailedBefore": {
			reason: "A plan never makes a LockRevision that failed on the same base again, because it would fail the same way, over and over.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("crashloop")),
				},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop040}, Changes: []v1alpha1.PackageChange{nopChange}},
			},
		},
		"First": {
			reason: "The first LockRevision builds on nothing.",
			args: args{
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}, Changes: []v1alpha1.PackageChange{nopChange}},
			},
			want: want{create: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), withChanges(nopChange))}},
		},
		"Automatic": {
			reason: "A change that doesn't need approval goes in a LockRevision that builds on the active one, numbered after the newest.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), superseded()),
					lockRevision(2, withPackages(lNop030), committed()),
					lockRevision(3, withPackages(lNop040), failed("crashloop")),
				},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop040}, Changes: []v1alpha1.PackageChange{nopChange}},
			},
			want: want{create: []v1alpha1.LockRevision{lockRevision(4, withBase("lock-2"), withPackages(lNop040), withChanges(nopChange))}},
		},
		"AutomaticAndApproval": {
			reason: "Changes that need approval go in a second LockRevision, which builds on the first and awaits approval.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
				p: plan.Plan{
					Packages: []v1alpha1.LockedPackage{lDummy, lNop030}, Changes: []v1alpha1.PackageChange{dummyChange},
					Approval: []v1alpha1.LockedPackage{lDummy, lNop040}, ApprovalChanges: []v1alpha1.PackageChange{manualChange},
				},
			},
			want: want{create: []v1alpha1.LockRevision{
				lockRevision(2, withBase("lock-1"), withPackages(lDummy, lNop030), withChanges(dummyChange)),
				lockRevision(3, withBase("lock-2"), withPackages(lDummy, lNop040), withChanges(manualChange), inactive()),
			}},
		},
		"KeepsAwaitingApproval": {
			reason: "A LockRevision awaiting approval that the plan still wants stays as it is.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), withChanges(manualChange), inactive()),
				},
				p: plan.Plan{
					Packages: []v1alpha1.LockedPackage{lNop030},
					Approval: []v1alpha1.LockedPackage{lNop040}, ApprovalChanges: []v1alpha1.PackageChange{manualChange},
				},
			},
		},
		"DeletesUnwanted": {
			reason: "A LockRevision that hasn't started and that the plan no longer wants was superseded before it activated.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), withChanges(manualChange), inactive()),
				},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}},
			},
			want: want{del: []string{"lock-2"}},
		},
		"KeepsApprovalOfSameChanges": {
			reason: "A new LockRevision keeps the approval of one it replaces, as long as the changes that need approval are the same. Here the approved one built on a LockRevision that failed, so it never activates.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lDummy, lNop030), withChanges(dummyChange), failed("crashloop")),
					lockRevision(3, withBase("lock-2"), withPackages(lDummy, lNop040), withChanges(manualChange)),
				},
				p: plan.Plan{
					Packages: []v1alpha1.LockedPackage{lNop030},
					Approval: []v1alpha1.LockedPackage{lNop040}, ApprovalChanges: []v1alpha1.PackageChange{manualChange},
				},
			},
			want: want{
				create: []v1alpha1.LockRevision{lockRevision(4, withBase("lock-1"), withPackages(lNop040), withChanges(manualChange))},
				del:    []string{"lock-3"},
			},
		},
		"ApprovalOfOtherChanges": {
			reason: "A new LockRevision doesn't keep an approval of different changes.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lDummy, lNop030), withChanges(dummyChange), failed("crashloop")),
					lockRevision(3, withBase("lock-2"), withPackages(lDummy, lNopCustom040), withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0", NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange})),
				},
				p: plan.Plan{
					Packages: []v1alpha1.LockedPackage{lNop030},
					Approval: []v1alpha1.LockedPackage{lNop040}, ApprovalChanges: []v1alpha1.PackageChange{manualChange},
				},
			},
			want: want{
				create: []v1alpha1.LockRevision{lockRevision(4, withBase("lock-1"), withPackages(lNop040), withChanges(manualChange), inactive())},
				del:    []string{"lock-3"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			create, del := LockRevisions(tc.args.lockRevisions, tc.args.p)
			if diff := cmp.Diff(tc.want.create, create, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLockRevisions(...): -want create, +got create:\n%s", tc.reason, diff)
			}
			var names []string
			for _, lr := range del {
				names = append(names, lr.GetName())
			}
			if diff := cmp.Diff(tc.want.del, names, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLockRevisions(...): -want delete, +got delete:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestEarlier(t *testing.T) {
	lockRevisions := []v1alpha1.LockRevision{
		lockRevision(1, withPackages(lNop030), superseded()),
		lockRevision(2, withPackages(lNop040), failed("crashloop")),
		lockRevision(3, withPackages(lNopCustom040), superseded()),
		lockRevision(4, withPackages(lNop040), committed()),
		lockRevision(5, withPackages(lNop030), inactive()),
	}
	want := [][]v1alpha1.LockedPackage{{lNopCustom040}, {lNop030}}
	if diff := cmp.Diff(want, Earlier(lockRevisions)); diff != "" {
		t.Errorf("\nEarlier returns the packages of each LockRevision that committed before the active one, newest first.\nEarlier(...): -want, +got:\n%s", diff)
	}
}

func TestAwaitingApproval(t *testing.T) {
	type args struct {
		lockRevisions []v1alpha1.LockRevision
	}
	type want struct {
		spec *v1alpha1.LockRevisionSpec
	}

	awaiting := lockRevision(2, withBase("lock-1"), withPackages(lNop040), inactive())

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"OnActive": {
			reason: "A LockRevision that awaits approval on top of the active one is returned.",
			args:   args{lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed()), awaiting}},
			want:   want{spec: &awaiting.Spec},
		},
		"OnOther": {
			reason: "A LockRevision that awaits approval on top of one that isn't active isn't.",
			args: args{lockRevisions: []v1alpha1.LockRevision{
				lockRevision(1, withPackages(lNop030), committed()),
				lockRevision(2, withBase("lock-1"), withPackages(lDummy), failed("crashloop")),
				lockRevision(3, withBase("lock-2"), withPackages(lNop040), inactive()),
			}},
		},
		"Approved": {
			reason: "An approved LockRevision doesn't await approval.",
			args:   args{lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed()), lockRevision(2, withBase("lock-1"), withPackages(lNop040))}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := AwaitingApproval(tc.args.lockRevisions)
			if diff := cmp.Diff(tc.want.spec, got); diff != "" {
				t.Errorf("\n%s\nAwaitingApproval(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// A world is what a Reconcile observes, and records what it writes.
type world struct {
	pkgs          []v1.Package
	revs          []v1.PackageRevision
	lockRevisions []v1alpha1.LockRevision
	lock          *v1beta1.Lock

	created []client.Object
	deleted []client.Object

	// preconditions are the resource versions deletes required.
	preconditions []string
	updated       []client.Object
	status        []client.Object
}

// client returns a mock client that serves the world, and records writes to
// it.
func (w *world) client() *test.MockClient {
	return &test.MockClient{
		MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
			if l, ok := obj.(*v1beta1.Lock); ok {
				w.lock.DeepCopyInto(l)
			}
			return nil
		},
		MockList: func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
			switch l := list.(type) {
			case *v1.ProviderList:
				for _, p := range w.pkgs {
					if pp, ok := p.(*v1.Provider); ok {
						l.Items = append(l.Items, *pp.DeepCopy())
					}
				}
			case *v1.ConfigurationList:
				for _, p := range w.pkgs {
					if pp, ok := p.(*v1.Configuration); ok {
						l.Items = append(l.Items, *pp.DeepCopy())
					}
				}
			case *v1.FunctionList:
				for _, p := range w.pkgs {
					if pp, ok := p.(*v1.Function); ok {
						l.Items = append(l.Items, *pp.DeepCopy())
					}
				}
			case *v1.ProviderRevisionList:
				for _, r := range w.revs {
					if rr, ok := r.(*v1.ProviderRevision); ok {
						l.Items = append(l.Items, *rr.DeepCopy())
					}
				}
			case *v1alpha1.LockRevisionList:
				for _, lr := range w.lockRevisions {
					l.Items = append(l.Items, *lr.DeepCopy())
				}
			}
			return nil
		},
		MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
			w.created = append(w.created, obj)
			return nil
		},
		MockDelete: func(_ context.Context, obj client.Object, opts ...client.DeleteOption) error {
			w.deleted = append(w.deleted, obj)
			for _, o := range opts {
				if p, ok := o.(client.Preconditions); ok && p.ResourceVersion != nil {
					w.preconditions = append(w.preconditions, *p.ResourceVersion)
				}
			}
			return nil
		},
		MockUpdate: func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
			w.updated = append(w.updated, obj)
			return nil
		},
		MockStatusUpdate: func(_ context.Context, obj client.Object, _ ...client.SubResourceUpdateOption) error {
			w.status = append(w.status, obj)
			return nil
		},
	}
}

// installedCondition returns a package's Installed condition, without when
// it last changed.
func installedCondition(p v1.Package) xpv2.Condition {
	c := p.GetCondition(v1.TypeInstalled)
	c.LastTransitionTime = c.LastTransitionTime.Rfc3339Copy()
	return c
}

func TestReconcile(t *testing.T) {
	type args struct {
		w       *world
		planner Planner
	}
	type want struct {
		r             reconcile.Result
		err           error
		created       []string
		deleted       []string
		preconditions []string
	}

	nop040 := provider("provider-nop", nop+":v0.4.0")
	noPlanning := PlannerFn(func(context.Context, plan.Input) plan.Plan {
		t.Error("Reconcile planned while a LockRevision activates")
		return plan.Plan{}
	})

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ListError": {
			reason: "We should return an error if we can't observe the control plane.",
			args:   args{w: &world{lock: &v1beta1.Lock{}}},
			want:   want{err: cmpopts.AnyError},
		},
		"Plans": {
			reason: "While nothing activates we plan, and create the revisions the plan locks before the LockRevision, so activation finds them when it starts.",
			args: args{
				w: &world{
					lock:          &v1beta1.Lock{},
					pkgs:          []v1.Package{nop040},
					revs:          []v1.PackageRevision{providerRevision(nop040, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev())},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
				},
				planner: PlannerFn(func(_ context.Context, _ plan.Input) plan.Plan {
					return plan.Plan{Packages: []v1alpha1.LockedPackage{lNop040}}
				}),
			},
			want: want{r: reconcile.Result{RequeueAfter: time.Minute}, created: []string{rNop040, "lock-2"}},
		},
		"DoesntPlanWhileActivating": {
			reason: "Only one LockRevision activates at a time, so we don't plan while one does.",
			args: args{
				w: &world{
					lock: &v1beta1.Lock{},
					pkgs: []v1.Package{nop040},
					revs: []v1.PackageRevision{
						providerRevision(nop040, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev()),
						providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040)),
					},
					lockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), activating()),
					},
				},
				planner: noPlanning,
			},
			want: want{r: reconcile.Result{RequeueAfter: time.Minute}},
		},
		"DeletesSuperseded": {
			reason: "We delete a LockRevision that hasn't started that the plan no longer wants, but only the version we planned from, in case a user approves it as we delete it.",
			args: args{
				w: &world{
					lock: &v1beta1.Lock{},
					pkgs: []v1.Package{provider("provider-nop", nop+":v0.3.0")},
					revs: []v1.PackageRevision{providerRevision(provider("provider-nop", nop+":v0.3.0"), rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev())},
					lockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), inactive(), withResourceVersion("42")),
					},
				},
				planner: PlannerFn(func(_ context.Context, in plan.Input) plan.Plan {
					return plan.Plan{Packages: in.Installed}
				}),
			},
			want: want{r: reconcile.Result{RequeueAfter: time.Minute}, deleted: []string{"lock-2"}, preconditions: []string{"42"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := tc.args.w.client()
			if name == "ListError" {
				c.MockList = test.NewMockListFn(errBoom)
			}
			opts := []ReconcilerOption{}
			if tc.args.planner != nil {
				opts = append(opts, WithPlanner(tc.args.planner))
			}
			r := NewReconciler(c, opts...)
			got, err := r.Reconcile(t.Context(), reconcile.Request{})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.r, got); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want, +got:\n%s", tc.reason, diff)
			}
			var created, deleted []string
			for _, o := range tc.args.w.created {
				created = append(created, o.GetName())
			}
			for _, o := range tc.args.w.deleted {
				deleted = append(deleted, o.GetName())
			}
			if diff := cmp.Diff(tc.want.created, created, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want created, +got created:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.deleted, deleted, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want deleted, +got deleted:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.preconditions, tc.args.w.preconditions, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want delete preconditions, +got delete preconditions:\n%s", tc.reason, diff)
			}
		})
	}
}

// TestReconcileReportsHoldsWhileActivating drives Reconcile twice: once while
// nothing activates, when planning holds a change back, then while a
// LockRevision activates, when we don't plan. The held change must stay held,
// in the package's status and the Lock's, though we didn't plan it again.
func TestReconcileReportsHoldsWhileActivating(t *testing.T) {
	nop040 := provider("provider-nop", nop+":v0.4.0")
	dup := provider("upbound-provider-nop", "xpkg.upbound.io/upbound/provider-nop:v0.4.0")
	conflict := plan.Hold{Reason: plan.HoldConflict, Message: "both define nopresources"}

	w := &world{
		lock: &v1beta1.Lock{},
		pkgs: []v1.Package{nop040, dup},
		revs: []v1.PackageRevision{
			providerRevision(nop040, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev()),
		},
		lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
	}
	planned := 0
	r := NewReconciler(w.client(),
		WithHoldTracker(NewBackoffTracker(time.Minute, time.Hour)),
		WithPlanner(PlannerFn(func(_ context.Context, _ plan.Input) plan.Plan {
			planned++
			return plan.Plan{
				Packages: []v1alpha1.LockedPackage{lNop040},
				Held:     map[plan.Key]plan.Hold{{Kind: plan.KindProvider, Name: "upbound-provider-nop"}: conflict},
			}
		})),
	)

	// Planning holds the duplicate back, and plans the upgrade.
	if _, err := r.Reconcile(t.Context(), reconcile.Request{}); err != nil {
		t.Fatalf("Reconcile(...): %v", err)
	}

	// The upgrade activates.
	w.lockRevisions = append(w.lockRevisions, lockRevision(2, withBase("lock-1"), withPackages(lNop040), activating()))
	w.revs = append(w.revs, providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040)))
	w.status = nil
	if _, err := r.Reconcile(t.Context(), reconcile.Request{}); err != nil {
		t.Fatalf("Reconcile(...): %v", err)
	}

	if planned != 1 {
		t.Errorf("Reconcile(...): planned %d times, want once: we don't plan while a LockRevision activates", planned)
	}

	got := map[string]xpv2.Condition{}
	for _, o := range w.status {
		switch s := o.(type) {
		case v1.Package:
			got[s.GetName()] = installedCondition(s)
		case *v1beta1.Lock:
			got["lock"] = s.GetCondition(v1beta1.TypeResolved)
		}
	}
	want := map[string]xpv2.Condition{
		"provider-nop":         v1.Active(),
		"upbound-provider-nop": notInstalledBecause(v1alpha1.ReasonConflict, "both define nopresources"),
		"lock":                 v1beta1.ResolutionFailed(errors.New("planning held back Provider upbound-provider-nop (both define nopresources)")),
	}
	if diff := cmp.Diff(want, got, ignoreTimes); diff != "" {
		t.Errorf("\nWhile a LockRevision activates, a change planning held back stays held, and the Lock reports it.\nReconcile(...): -want status, +got status:\n%s", diff)
	}
}
