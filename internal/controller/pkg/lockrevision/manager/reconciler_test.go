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
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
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
		"RetriesWhatFailed": {
			reason: "A plan that wants what a failed LockRevision locked gets a new LockRevision. Planning only plans it again once nothing holds it back, for example because someone created the package again.",
			args: args{
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lNop030), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lNop040), failed("crashloop")),
				},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop040}, Changes: []v1alpha1.PackageChange{nopChange}},
			},
			want: want{create: []v1alpha1.LockRevision{lockRevision(3, withBase("lock-1"), withPackages(lNop040), withChanges(nopChange))}},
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
		// Activation marks a LockRevision that never started superseded when
		// the active one is newer.
		lockRevision(6, withPackages(lDummy), withConditions(v1alpha1.Superseded())),
	}
	want := [][]v1alpha1.LockedPackage{{lNopCustom040}, {lNop030}}
	if diff := cmp.Diff(want, Earlier(lockRevisions)); diff != "" {
		t.Errorf("\nEarlier returns the packages of each LockRevision that committed before the active one, newest first. One that never started never committed.\nEarlier(...): -want, +got:\n%s", diff)
	}
}

// A world is what a Reconcile observes. Each error is returned by the client
// calls it's named for. The world records what Reconcile writes.
type world struct {
	pkgs          []v1.Package
	revs          []v1.PackageRevision
	lockRevisions []v1alpha1.LockRevision

	// lock is nil if the Lock doesn't exist.
	lock *v1beta1.Lock

	getErr       error
	listErr      error
	createErr    error
	deleteErr    error
	updateErr    error
	pkgStatusErr error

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
		MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
			if w.getErr != nil {
				return w.getErr
			}
			l, ok := obj.(*v1beta1.Lock)
			if !ok {
				return nil
			}
			if w.lock == nil {
				return kerrors.NewNotFound(schema.GroupResource{Resource: "locks"}, key.Name)
			}
			w.lock.DeepCopyInto(l)
			return nil
		},
		MockList: func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
			if w.listErr != nil {
				return w.listErr
			}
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
			if w.createErr != nil {
				return w.createErr
			}
			w.created = append(w.created, obj.DeepCopyObject().(client.Object))
			return nil
		},
		MockDelete: func(_ context.Context, obj client.Object, opts ...client.DeleteOption) error {
			if w.deleteErr != nil {
				return w.deleteErr
			}
			w.deleted = append(w.deleted, obj.DeepCopyObject().(client.Object))
			for _, o := range opts {
				if p, ok := o.(client.Preconditions); ok && p.ResourceVersion != nil {
					w.preconditions = append(w.preconditions, *p.ResourceVersion)
				}
			}
			return nil
		},
		MockUpdate: func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
			if w.updateErr != nil {
				return w.updateErr
			}
			w.updated = append(w.updated, obj.DeepCopyObject().(client.Object))
			return nil
		},
		MockStatusUpdate: func(_ context.Context, obj client.Object, _ ...client.SubResourceUpdateOption) error {
			if _, ok := obj.(v1.Package); ok && w.pkgStatusErr != nil {
				return w.pkgStatusErr
			}
			w.status = append(w.status, obj.DeepCopyObject().(client.Object))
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

// lockWith returns the Lock, mirroring the supplied packages, with the
// supplied conditions.
func lockWith(pkgs []v1beta1.LockPackage, cs ...xpv2.Condition) *v1beta1.Lock {
	l := &v1beta1.Lock{Packages: pkgs}
	l.SetName(LockName)
	l.SetConditions(cs...)
	return l
}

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

// anyCrossplane satisfies every Crossplane constraint.
type anyCrossplane struct{}

func (anyCrossplane) InConstraints(string) (bool, error) { return true, nil }

func TestReconcile(t *testing.T) {
	type args struct {
		w       *world
		planner Planner

		// refresh, if true, resolves every tag whose pull policy is
		// Always again.
		refresh bool
	}
	type want struct {
		r             reconcile.Result
		err           error
		created       []client.Object
		deleted       []client.Object
		preconditions []string
		updated       []client.Object
		status        []client.Object
	}

	nop030 := provider("provider-nop", nop+":v0.3.0")
	nop040 := provider("provider-nop", nop+":v0.4.0")
	rev030 := providerRevision(nop040, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev())

	// The Lock as it mirrors a LockRevision that locks provider-nop v0.3.0.
	mirror030 := []v1beta1.LockPackage{{Name: rNop030, APIVersion: new(plan.APIVersion), Kind: new(plan.KindProvider), Source: nop, Version: "v0.3.0", Dependencies: []v1beta1.Dependency{}}}
	lock030 := lockWith(mirror030, v1beta1.ResolutionSucceeded())

	// A plan that changes nothing.
	noChange := PlannerFn(func(_ context.Context, in plan.Input) plan.Plan { return plan.Plan{Packages: in.Installed} })

	// A plan that upgrades provider-nop to v0.4.0.
	upgrade := PlannerFn(func(context.Context, plan.Input) plan.Plan {
		return plan.Plan{Packages: []v1alpha1.LockedPackage{lNop040}, Changes: []v1alpha1.PackageChange{{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0"}}}
	})

	// The revision and LockRevision planning provider-nop v0.4.0 creates.
	rev040 := newRevision(nop040, lNop040, nop+":v0.4.0", 2, "default")
	lr2 := lockRevision(2, withBase("lock-1"), withPackages(lNop040), withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0"}))

	// provider-nop follows its latest tag, which moved from v0.3.0's digest
	// to v0.4.0's. lock-2 failed to activate v0.4.0's.
	always := v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}
	lLatest030 := locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "latest", dNop030, plan.RevisionName("provider-nop", dNop030, always), always)
	lLatest040 := locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "latest", dNop040, plan.RevisionName("provider-nop", dNop040, always), always)
	latest := provider("provider-nop", nop+":latest", withPullPolicy(corev1.PullAlways), withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, lLatest030.Revision))
	latestRev030 := providerRevision(latest, lLatest030.Revision, nop+":latest", 1, withDigest(dNop030), activeRev(), healthyRev())
	latest030 := []v1beta1.LockPackage{{Name: lLatest030.Revision, APIVersion: new(plan.APIVersion), Kind: new(plan.KindProvider), Source: nop, Version: "latest", Dependencies: []v1beta1.Dependency{}}}
	failedLatest040 := lockRevision(2, withBase("lock-1"), withPackages(lLatest040), failed("Provider provider-nop: crashloop"), withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-nop", Message: "crashloop"}))

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"GetLockError": {
			reason: "We return an error if we can't get the Lock.",
			args:   args{w: &world{getErr: errBoom}, planner: noChange},
			want:   want{err: cmpopts.AnyError},
		},
		"CreatesLock": {
			reason: "We create the Lock if someone deleted it. A control plane with no packages reports nothing on it.",
			args:   args{w: &world{}, planner: noChange},
			want:   want{r: reconcile.Result{RequeueAfter: time.Minute}, created: []client.Object{lockWith(nil)}},
		},
		"ObserveError": {
			reason: "We report on the Lock that we can't observe the control plane, and return the error.",
			args:   args{w: &world{lock: lock030, listErr: errBoom}, planner: noChange},
			want: want{
				err:    cmpopts.AnyError,
				status: []client.Object{lockWith(mirror030, v1beta1.ResolutionSucceeded(), xpv2.ReconcileError(errors.Wrap(errors.Wrap(errBoom, "cannot list packages"), "cannot observe packages")))},
			},
		},
		"Plans": {
			reason: "While nothing activates we plan. We create the revision the plan locks before the LockRevision, so activation finds it when it starts, and report that the package is installed.",
			args: args{
				w: &world{
					lock:          lock030,
					pkgs:          []v1.Package{nop040},
					revs:          []v1.PackageRevision{rev030},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
				},
				planner: upgrade,
			},
			want: want{
				r:       reconcile.Result{RequeueAfter: time.Minute},
				created: []client.Object{rev040, &lr2},
				status:  []client.Object{provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop040))},
			},
		},
		"CreateError": {
			reason: "We report on the Lock that we can't create what the plan needs, and return the error.",
			args: args{
				w: &world{
					lock:          lock030,
					pkgs:          []v1.Package{nop040},
					revs:          []v1.PackageRevision{rev030},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
					createErr:     errBoom,
				},
				planner: upgrade,
			},
			want: want{
				err:    cmpopts.AnyError,
				status: []client.Object{lockWith(mirror030, v1beta1.ResolutionSucceeded(), xpv2.ReconcileError(errors.Wrap(errBoom, "cannot create revision "+rNop040)))},
			},
		},
		"ConflictIsntReported": {
			reason: "A conflict resolves when we reconcile again, so we return it without reporting a failure on the Lock.",
			args: args{
				w: &world{
					lock:          lock030,
					pkgs:          []v1.Package{nop040},
					revs:          []v1.PackageRevision{rev030},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
					createErr:     kerrors.NewConflict(schema.GroupResource{Resource: "providerrevisions"}, rNop040, errBoom),
				},
				planner: upgrade,
			},
			want: want{err: cmpopts.AnyError},
		},
		"DoesntPlanWhileActivating": {
			reason: "Only one LockRevision activates at a time, so we don't plan while one does. Planning would install a function.",
			args: args{
				w: &world{
					lock: lock030,
					pkgs: []v1.Package{nop040},
					revs: []v1.PackageRevision{rev030, providerRevision(nop040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040))},
					lockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), activating()),
					},
				},
				planner: PlannerFn(func(context.Context, plan.Input) plan.Plan {
					return plan.Plan{Packages: []v1alpha1.LockedPackage{lNop040, lDummy}}
				}),
			},
			want: want{
				r:      reconcile.Result{RequeueAfter: time.Minute},
				status: []client.Object{provider("provider-nop", nop+":v0.4.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop040))},
			},
		},
		"DeletesSuperseded": {
			reason: "We delete a LockRevision that hasn't started that the plan no longer wants, but only the version we planned from, in case a user approves it as we delete it.",
			args: args{
				w: &world{
					lock: lock030,
					pkgs: []v1.Package{provider("provider-nop", nop+":v0.3.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop030))},
					revs: []v1.PackageRevision{providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev())},
					lockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), inactive(), withResourceVersion("42")),
					},
				},
				planner: noChange,
			},
			want: want{
				r: reconcile.Result{RequeueAfter: time.Minute},
				deleted: []client.Object{func() *v1alpha1.LockRevision {
					lr := lockRevision(2, withBase("lock-1"), withPackages(lNop040), inactive(), withResourceVersion("42"))
					return &lr
				}()},
				preconditions: []string{"42"},
			},
		},
		"DeleteError": {
			reason: "We report on the Lock that we can't delete a LockRevision the plan no longer wants, and return the error.",
			args: args{
				w: &world{
					lock: lock030,
					pkgs: []v1.Package{provider("provider-nop", nop+":v0.3.0")},
					revs: []v1.PackageRevision{providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev())},
					lockRevisions: []v1alpha1.LockRevision{
						lockRevision(1, withPackages(lNop030), committed()),
						lockRevision(2, withBase("lock-1"), withPackages(lNop040), inactive()),
					},
					deleteErr: errBoom,
				},
				planner: noChange,
			},
			want: want{
				err:    cmpopts.AnyError,
				status: []client.Object{lockWith(mirror030, v1beta1.ResolutionSucceeded(), xpv2.ReconcileError(errors.Wrap(errBoom, "cannot delete superseded LockRevision lock-2")))},
			},
		},
		"PackageStatusError": {
			reason: "We report on the Lock that we can't update a package's status, and return the error.",
			args: args{
				w: &world{
					lock:          lock030,
					pkgs:          []v1.Package{nop040},
					revs:          []v1.PackageRevision{rev030},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
					pkgStatusErr:  errBoom,
				},
				planner: upgrade,
			},
			want: want{
				err:     cmpopts.AnyError,
				created: []client.Object{rev040, &lr2},
				status:  []client.Object{lockWith(mirror030, v1beta1.ResolutionSucceeded(), xpv2.ReconcileError(errors.Wrap(errBoom, "cannot update the status of Provider provider-nop")))},
			},
		},
		"LockUpdateError": {
			reason: "We report on the Lock that we can't update it to mirror the active LockRevision, and return the error.",
			args: args{
				w: &world{
					lock:          lockWith(nil, v1beta1.ResolutionSucceeded()),
					pkgs:          []v1.Package{provider("provider-nop", nop+":v0.3.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop030))},
					revs:          []v1.PackageRevision{providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev())},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
					updateErr:     errBoom,
				},
				planner: noChange,
			},
			want: want{
				err:    cmpopts.AnyError,
				status: []client.Object{lockWith(mirror030, v1beta1.ResolutionSucceeded(), xpv2.ReconcileError(errors.Wrap(errBoom, "cannot update Lock")))},
			},
		},
		"DoesntRetryFailedTagMove": {
			reason: "A root whose pull policy is Always moved to a digest that failed to activate. While its tag still resolves to that digest, planning holds it back rather than making the same LockRevision again.",
			args: args{
				w: &world{
					lock:          lockWith(latest030, v1beta1.ResolutionSucceeded()),
					pkgs:          []v1.Package{latest},
					revs:          []v1.PackageRevision{latestRev030, providerRevision(latest, lLatest040.Revision, nop+":latest", 2, withDigest(dNop040))},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lLatest030), committed()), failedLatest040},
				},
				planner: plan.NewPlanner(registry{
					nop + ":latest":     {Digest: dNop040, Kind: plan.KindProvider, APIs: nopAPIs},
					nop + "@" + dNop030: {Digest: dNop030, Kind: plan.KindProvider, APIs: nopAPIs},
					nop + "@" + dNop040: {Digest: dNop040, Kind: plan.KindProvider, APIs: nopAPIs},
				}, anyCrossplane{}, plan.ValidatorFn(func(context.Context, plan.Key, *plan.Contents, *plan.Contents) ([]v1alpha1.SchemaChange, error) {
					return nil, nil
				})),
				refresh: true,
			},
			want: want{
				r: reconcile.Result{RequeueAfter: time.Minute},
				status: []client.Object{
					// The package still runs v0.3.0's digest. Its current
					// revision is v0.4.0's, which failed.
					provider("provider-nop", nop+":latest", withPullPolicy(corev1.PullAlways), withStatus([]xpv2.Condition{notInstalledBecause(v1alpha1.ReasonActivationFailed, "LockRevision lock-2 failed: Provider provider-nop: crashloop. "+nop+":latest is still running."), v1.Healthy()}, lLatest040.Revision)),
					lockWith(latest030, v1beta1.ResolutionFailed(errors.New("planning held back Provider provider-nop (LockRevision lock-2 failed: Provider provider-nop: crashloop)"))),
				},
			},
		},
		"ClearsFailure": {
			reason: "A reconcile that succeeds removes a failure an earlier one reported on the Lock, so the Lock's conditions are the ones today's tools expect.",
			args: args{
				w: &world{
					lock:          lockWith(mirror030, v1beta1.ResolutionSucceeded(), xpv2.ReconcileError(errBoom)),
					pkgs:          []v1.Package{provider("provider-nop", nop+":v0.3.0", withStatus([]xpv2.Condition{v1.Active(), v1.Healthy()}, rNop030))},
					revs:          []v1.PackageRevision{providerRevision(nop030, rNop030, nop+":v0.3.0", 1, withDigest(dNop030), activeRev(), healthyRev())},
					lockRevisions: []v1alpha1.LockRevision{lockRevision(1, withPackages(lNop030), committed())},
				},
				planner: noChange,
			},
			want: want{
				r:      reconcile.Result{RequeueAfter: time.Minute},
				status: []client.Object{lock030},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := NewReconciler(tc.args.w.client(), time.Minute, WithPlanner(tc.args.planner), WithRefresher(RefresherFn(func(plan.Key) bool { return tc.args.refresh })))
			got, err := r.Reconcile(t.Context(), reconcile.Request{})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.r, got); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.created, tc.args.w.created, cmpopts.EquateEmpty(), ignoreTimes); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want created, +got created:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.deleted, tc.args.w.deleted, cmpopts.EquateEmpty(), ignoreTimes); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want deleted, +got deleted:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.preconditions, tc.args.w.preconditions, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want delete preconditions, +got delete preconditions:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.updated, tc.args.w.updated, cmpopts.EquateEmpty(), ignoreTimes); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want updated, +got updated:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.status, tc.args.w.status, cmpopts.EquateEmpty(), ignoreTimes); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want status, +got status:\n%s", tc.reason, diff)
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
	r := NewReconciler(w.client(), time.Minute,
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

// TestReconcileReportsTagHolds drives a root whose pull policy is Always
// through several reconciles. Planning decides whether a failed LockRevision
// holds back the digest its tag moved to, and the package manager reports
// what it decided while it isn't planning.
func TestReconcileReportsTagHolds(t *testing.T) {
	always := v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}
	dNop050 := "sha256:5000000000000000000000000000000000000000000000000000000000000000"
	latestAt := func(d string) v1alpha1.LockedPackage {
		return locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "latest", d, plan.RevisionName("provider-nop", d, always), always)
	}
	contents := func(d string) plan.Contents { return plan.Contents{Digest: d, Kind: plan.KindProvider, APIs: nopAPIs} }
	reg := func(latest string) registry {
		return registry{nop + ":latest": contents(latest), nop + "@" + dNop030: contents(dNop030), nop + "@" + dNop040: contents(dNop040), nop + "@" + dNop050: contents(dNop050)}
	}
	held := v1beta1.ResolutionFailed(errors.New("planning held back Provider provider-nop (LockRevision lock-2 failed: Provider provider-nop: crashloop)"))

	type step struct {
		// latest is the digest the tag resolves to.
		latest string

		// then are the LockRevisions created after the last step.
		then []v1alpha1.LockRevision
	}
	type want struct {
		created []string
		lock    xpv2.Condition
	}
	cases := map[string]struct {
		reason string
		steps  []step
		want   want
	}{
		"ReportsHoldWhileActivating": {
			reason: "Planning holds back the digest a failed LockRevision moved the tag to. While another LockRevision activates, the Lock still reports that.",
			steps: []step{
				{latest: dNop040},
				{latest: dNop040, then: []v1alpha1.LockRevision{lockRevision(3, withBase("lock-1"), withPackages(lDummy, latestAt(dNop030)), activating())}},
			},
			want: want{lock: held},
		},
		"DoesntReportReleasedHold": {
			reason: "Once the tag moves on, planning makes the change, and the Lock doesn't report the old failure while it activates.",
			steps: []step{
				{latest: dNop050},
				{latest: dNop050, then: []v1alpha1.LockRevision{lockRevision(3, withBase("lock-1"), withPackages(latestAt(dNop050)), activating())}},
			},
			want: want{created: []string{"lock-3"}, lock: v1beta1.ResolutionSucceeded()},
		},
		"RetriesOnceBaseChanges": {
			reason: "Once another LockRevision activates, the failed one no longer holds back the digest, though planning held it back before, so planning tries it again.",
			steps: []step{
				{latest: dNop040},
				{latest: dNop040, then: []v1alpha1.LockRevision{lockRevision(3, withBase("lock-1"), withPackages(lDummy, latestAt(dNop030)), committed())}},
			},
			want: want{created: []string{"lock-4"}, lock: v1beta1.ResolutionSucceeded()},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pkg := provider("provider-nop", nop+":latest", withPullPolicy(corev1.PullAlways))
			w := &world{
				lock: &v1beta1.Lock{},
				pkgs: []v1.Package{pkg, function("function-dummy", dummy+":v0.4.0")},
				revs: []v1.PackageRevision{providerRevision(pkg, latestAt(dNop030).Revision, nop+":latest", 1, withDigest(dNop030), activeRev(), healthyRev())},
				lockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(lDummy, latestAt(dNop030)), committed()),
					lockRevision(2, withBase("lock-1"), withPackages(lDummy, latestAt(dNop040)), failed("Provider provider-nop: crashloop"), withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-nop", Message: "crashloop"})),
				},
			}
			tracker := NewBackoffTracker(time.Minute, time.Hour)
			for i, s := range tc.steps {
				w.lockRevisions = append(w.lockRevisions, s.then...)
				w.status = nil
				r := NewReconciler(w.client(), time.Minute,
					WithHoldTracker(tracker),
					WithRefresher(RefresherFn(func(plan.Key) bool { return true })),
					WithPlanner(plan.NewPlanner(reg(s.latest), anyCrossplane{}, plan.ValidatorFn(func(context.Context, plan.Key, *plan.Contents, *plan.Contents) ([]v1alpha1.SchemaChange, error) {
						return nil, nil
					}))))
				if _, err := r.Reconcile(t.Context(), reconcile.Request{}); err != nil {
					t.Fatalf("step %d: Reconcile(...): %v", i, err)
				}
				// The world's Lock is what we last wrote.
				for _, o := range w.status {
					if l, ok := o.(*v1beta1.Lock); ok {
						w.lock = l
					}
				}
			}

			var created []string
			for _, o := range w.created {
				if _, ok := o.(*v1alpha1.LockRevision); ok {
					created = append(created, o.GetName())
				}
			}
			if diff := cmp.Diff(tc.want.created, created, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want LockRevisions created, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.lock, w.lock.GetCondition(v1beta1.TypeResolved), ignoreTimes); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want Lock Resolved condition, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
