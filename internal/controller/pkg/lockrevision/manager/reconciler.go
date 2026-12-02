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

// Package manager plans changes to a control plane's packages. It turns the
// Providers, Configurations, and Functions users install into LockRevisions,
// creates the PackageRevisions and dependencies those LockRevisions need,
// reports each package's status, and mirrors the active LockRevision to the
// Lock.
package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

const (
	timeout = 5 * time.Minute

	// FieldOwner is the field manager the package manager writes packages,
	// revisions, LockRevisions, and the Lock with.
	FieldOwner = "pkg.crossplane.io/package-manager"

	// LockName is the name of the Lock.
	LockName = "lock"
)

// Event reasons.
const (
	reasonObserve event.Reason = "ObservePackages"
	reasonPlan    event.Reason = "PlanPackages"
	reasonInstall event.Reason = "InstallPackages"
	reasonStatus  event.Reason = "ReportPackageStatus"
	reasonLock    event.Reason = "MirrorLock"
	reasonCollect event.Reason = "CollectGarbage"
)

// A Planner plans the packages a control plane should run.
type Planner interface {
	Plan(ctx context.Context, in plan.Input) plan.Plan
}

// A PlannerFn plans the packages a control plane should run.
type PlannerFn func(ctx context.Context, in plan.Input) plan.Plan

// Plan the packages a control plane should run.
func (fn PlannerFn) Plan(ctx context.Context, in plan.Input) plan.Plan { return fn(ctx, in) }

// A Reconciler plans changes to a control plane's packages. It reconciles the
// whole control plane at once.
type Reconciler struct {
	client  client.Client
	planner Planner
	holds   HoldTracker
	refresh Refresher
	poll    time.Duration

	log    logging.Logger
	record event.Recorder
}

// A ReconcilerOption configures a Reconciler.
type ReconcilerOption func(*Reconciler)

// WithPlanner sets how the Reconciler plans packages.
func WithPlanner(p Planner) ReconcilerOption {
	return func(r *Reconciler) { r.planner = p }
}

// WithHoldTracker sets how the Reconciler remembers the changes planning held
// back.
func WithHoldTracker(t HoldTracker) ReconcilerOption {
	return func(r *Reconciler) { r.holds = t }
}

// WithRefresher sets how the Reconciler decides when to resolve the tags of
// packages whose pull policy is Always again.
func WithRefresher(rf Refresher) ReconcilerOption {
	return func(r *Reconciler) { r.refresh = rf }
}

// WithPollInterval sets how often the Reconciler plans when nothing changes,
// to retry held back changes and resolve tags again.
func WithPollInterval(d time.Duration) ReconcilerOption {
	return func(r *Reconciler) { r.poll = d }
}

// WithLogger sets the Reconciler's logger.
func WithLogger(l logging.Logger) ReconcilerOption {
	return func(r *Reconciler) { r.log = l }
}

// WithRecorder sets the Reconciler's event recorder.
func WithRecorder(er event.Recorder) ReconcilerOption {
	return func(r *Reconciler) { r.record = er }
}

// NewReconciler returns a Reconciler of a control plane's packages.
func NewReconciler(c client.Client, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:  c,
		planner: PlannerFn(func(_ context.Context, in plan.Input) plan.Plan { return plan.Plan{Packages: in.Installed} }),
		holds:   NopHoldTracker{},
		refresh: RefresherFn(func(plan.Key) bool { return false }),
		poll:    time.Minute,
		log:     logging.NewNopLogger(),
		record:  event.NewNopRecorder(),
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Reconcile the control plane's packages.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit,gocyclo // Reconcilers are complex.
	log := r.log.WithValues("request", req)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// The package manager reconciles the whole control plane at once. The
	// Lock mirrors it, so we record what goes wrong on the Lock. Crossplane
	// creates the Lock when it starts, but someone may have deleted it.
	lock := &v1beta1.Lock{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: LockName}, lock); err != nil {
		if !kerrors.IsNotFound(err) {
			return reconcile.Result{}, errors.Wrap(err, "cannot get Lock")
		}
		lock.SetName(LockName)
		if err := r.client.Create(ctx, lock, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, errors.Wrap(err, "cannot create Lock")
		}
	}

	// A step that fails is the package manager's failure, so we report it
	// on the Lock, with an event on the object it failed on. The Lock's
	// Synced condition says it failed until a reconcile succeeds. We don't
	// report a conflict, which a later reconcile resolves.
	fail := func(o client.Object, reason event.Reason, err error) error {
		r.record.Event(o, event.Warning(reason, err))
		if !kerrors.IsConflict(err) {
			lock.SetConditions(xpv2.ReconcileError(err))
			_ = r.client.Status().Update(ctx, lock, client.FieldOwner(FieldOwner))
		}
		return err
	}

	cp, err := Observe(ctx, r.client)
	if err != nil {
		return reconcile.Result{}, fail(lock, reasonObserve, errors.Wrap(err, "cannot observe packages"))
	}

	// A user who edits the spec.package of a package the package manager
	// installed takes it over. Planning treats it as a root from then on.
	for _, p := range Release(cp) {
		if err := r.client.Update(ctx, p, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, fail(p, reasonInstall, errors.Wrapf(err, "cannot make %s %s user-installed", KindOf(p), p.GetName()))
		}
		log.Debug("Package is user-installed now that its spec.package changed", "kind", KindOf(p), "name", p.GetName())
		r.record.Event(p, event.Normal(reasonInstall, "Package is user-installed now that its spec.package changed"))
	}

	// Work out which changes are held back. A failed LockRevision holds
	// back the changes that introduced the packages that failed. Planning
	// holds back changes it can't make, and we remember those so we can
	// report them while we aren't planning, and retry them with backoff.
	pkgs := Plannable(cp.Packages)
	holds, holding := FailedHolds(cp.LockRevisions, cp.Packages)
	withheld := maps.Clone(holds)
	for k, th := range r.holds.Holds(pkgs) {
		if _, ok := holds[k]; ok {
			continue
		}
		holds[k] = th.Hold
		if !th.Due {
			withheld[k] = th.Hold
		}
	}

	// Only one LockRevision activates at a time. We plan only while none
	// is activating or about to, so we always plan relative to the active
	// one.
	active := history.Active(cp.LockRevisions)
	var planned []v1alpha1.LockRevision
	if history.Activating(cp.LockRevisions) == nil && history.Next(cp.LockRevisions) == nil {
		for i := range pkgs {
			pkgs[i].Refresh = pkgs[i].Settings.PackagePullPolicy == corev1.PullAlways && r.refresh.Refresh(pkgs[i].Key())
		}
		in := plan.Input{
			Packages:  pkgs,
			Installed: installed(active),
			Holds:     withheld,
			Earlier:   Earlier(cp.LockRevisions),
		}
		p := r.planner.Plan(ctx, in)

		// Remember what planning held back, and forget what it made.
		// Planning didn't try what it was told to hold.
		for _, pkg := range pkgs {
			if _, ok := withheld[pkg.Key()]; ok {
				continue
			}
			if h, ok := p.Held[pkg.Key()]; ok {
				r.holds.Hold(pkg, h)
				continue
			}
			r.holds.Forget(pkg.Key())
		}
		holds = p.Held

		var del []v1alpha1.LockRevision
		planned, del = LockRevisions(cp.LockRevisions, p)

		// A LockRevision that hasn't started and that the plan no longer
		// wants was superseded before it activated. A user may approve
		// it as we delete it, so we delete only the version we planned
		// from. If they won, we'll plan again with their approval.
		for _, lr := range del {
			err := r.client.Delete(ctx, &lr, client.Preconditions{UID: new(lr.GetUID()), ResourceVersion: new(lr.GetResourceVersion())})
			if resource.IgnoreNotFound(err) != nil {
				return reconcile.Result{}, fail(lock, reasonPlan, errors.Wrapf(err, "cannot delete superseded LockRevision %s", lr.GetName()))
			}
			log.Debug("Deleted superseded LockRevision", "name", lr.GetName())
			cp.LockRevisions = slices.DeleteFunc(cp.LockRevisions, func(o v1alpha1.LockRevision) bool { return o.GetName() == lr.GetName() })
		}
	}

	// Create the packages and revisions the LockRevisions need, including
	// those we planned, before we create the LockRevisions we planned.
	// Activation starts a LockRevision as soon as it's next, and fails it if
	// they don't exist. A new revision is inactive until activation
	// activates it.
	cp.LockRevisions = append(cp.LockRevisions, planned...)
	missing, err := MissingPackages(cp)
	if err != nil {
		return reconcile.Result{}, fail(lock, reasonInstall, err)
	}
	for _, p := range missing {
		if err := r.client.Create(ctx, p, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, fail(lock, reasonInstall, errors.Wrapf(err, "cannot create %s %s", KindOf(p), p.GetName()))
		}
		cp.Packages = append(cp.Packages, p)
	}
	revs, err := MissingRevisions(cp)
	if err != nil {
		return reconcile.Result{}, fail(lock, reasonInstall, err)
	}
	for _, rev := range revs {
		if err := r.client.Create(ctx, rev, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, fail(lock, reasonInstall, errors.Wrapf(err, "cannot create revision %s", rev.GetName()))
		}
		cp.Revisions = append(cp.Revisions, rev)
	}
	for _, lr := range planned {
		if err := r.client.Create(ctx, &lr, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, fail(lock, reasonPlan, errors.Wrapf(err, "cannot create LockRevision %s", lr.GetName()))
		}
		log.Debug("Planned LockRevision", "name", lr.GetName(), "revision", lr.Spec.Revision, "desiredState", lr.Spec.DesiredState)
		r.record.Event(&lr, event.Normal(reasonPlan, fmt.Sprintf("Planned LockRevision %d", lr.Spec.Revision)))
	}

	// A package the package manager installed names the version the
	// active LockRevision installs.
	for _, p := range Upgrade(cp) {
		if err := r.client.Update(ctx, p, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, fail(p, reasonInstall, errors.Wrapf(err, "cannot update %s %s", KindOf(p), p.GetName()))
		}
	}

	for _, p := range cp.Packages {
		before := p.DeepCopyObject()
		SetStatus(cp, p, holds)
		if reflect.DeepEqual(before, p) {
			continue
		}
		if err := r.client.Status().Update(ctx, p, client.FieldOwner(FieldOwner)); resource.IgnoreNotFound(err) != nil {
			return reconcile.Result{}, fail(p, reasonStatus, errors.Wrapf(err, "cannot update the status of %s %s", KindOf(p), p.GetName()))
		}
	}

	// The Lock mirrors the active LockRevision, in the format today's tools
	// read.
	want := LockPackages(history.Active(cp.LockRevisions))
	if !JSONEqual(lock.Packages, want) {
		lock.Packages = want
		if err := r.client.Update(ctx, lock, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, fail(lock, reasonLock, errors.Wrap(err, "cannot update Lock"))
		}
	}

	// The Lock reports whether planning holds back a change, except on an
	// empty Lock, like the Lock controller. It no longer reports that a step
	// failed. It reports Synced only while one fails, so its conditions are
	// those today's tools expect while all is well.
	before := lock.Status.DeepCopy()
	lock.Status.Conditions = slices.DeleteFunc(lock.Status.Conditions, func(c xpv2.Condition) bool { return c.Type == xpv2.TypeSynced })
	c := Resolved(holds)
	if len(want) > 0 || len(holds) > 0 || lock.GetCondition(c.Type).Status != corev1.ConditionUnknown {
		lock.SetConditions(c)
	}
	if !reflect.DeepEqual(before, &lock.Status) {
		if err := r.client.Status().Update(ctx, lock, client.FieldOwner(FieldOwner)); err != nil {
			return reconcile.Result{}, fail(lock, reasonLock, errors.Wrap(err, "cannot update Lock status"))
		}
	}

	unneeded, revs := Garbage(cp, holding)
	for _, lr := range unneeded {
		if err := r.client.Delete(ctx, &lr); resource.IgnoreNotFound(err) != nil {
			return reconcile.Result{}, fail(lock, reasonCollect, errors.Wrapf(err, "cannot delete LockRevision %s", lr.GetName()))
		}
	}
	for _, rev := range revs {
		if err := r.client.Delete(ctx, rev); resource.IgnoreNotFound(err) != nil {
			return reconcile.Result{}, fail(lock, reasonCollect, errors.Wrapf(err, "cannot delete revision %s", rev.GetName()))
		}
	}

	// We plan again each poll interval even if nothing changes, to retry
	// the changes planning held back and to resolve the tags of packages
	// whose pull policy is Always. Nothing we watch tells us a registry
	// changed.
	return reconcile.Result{RequeueAfter: r.poll}, nil
}

// installed returns the packages a LockRevision installs.
func installed(lr *v1alpha1.LockRevision) []v1alpha1.LockedPackage {
	if lr == nil {
		return nil
	}
	return lr.Spec.Packages
}

// Earlier returns the packages of each LockRevision that committed before the
// active one did, newest first. Returning to one of them returns to its
// packages. A LockRevision that never started was superseded without
// committing.
func Earlier(all []v1alpha1.LockRevision) [][]v1alpha1.LockedPackage {
	var out [][]v1alpha1.LockedPackage
	for _, lr := range history.Newest(all) {
		if history.IsStarted(&lr) && lr.GetCondition(v1alpha1.TypeActive).Reason == v1alpha1.ReasonSuperseded {
			out = append(out, lr.Spec.Packages)
		}
	}
	return out
}

// LockRevisions returns the LockRevisions a plan wants that don't exist yet,
// and the LockRevisions that haven't started that it doesn't want.
//
// The first LockRevision a plan wants builds on the active one, and makes
// every change that doesn't need approval. The second builds on the first and
// awaits approval. If a LockRevision that hasn't started is already the
// second, it stays, approval and all. A new second LockRevision keeps the
// approval of one that hasn't started, as long as the changes that need
// approval are the same.
//
// A plan never makes a LockRevision that failed again. Activating it on the
// same base would fail the same way. Its changes wait until something
// changes, or until a user deletes the failed LockRevision.
func LockRevisions(all []v1alpha1.LockRevision, p plan.Plan) (create, del []v1alpha1.LockRevision) {
	active := history.Active(all)
	base := ""
	if active != nil {
		base = active.GetName()
	}
	var unstarted []v1alpha1.LockRevision
	for _, lr := range all {
		if !history.IsStarted(&lr) && !meta.WasDeleted(&lr) {
			unstarted = append(unstarted, lr)
		}
	}
	rev := history.MaxRevision(all)

	for _, lr := range all {
		if history.IsFailed(&lr) && !meta.WasDeleted(&lr) && lr.Spec.Base == base && JSONEqual(lr.Spec.Packages, p.Packages) {
			return nil, nil
		}
	}

	if !JSONEqual(p.Packages, installed(active)) {
		rev++
		lr := newLockRevision(rev, base, v1alpha1.LockRevisionActive, p.Packages, p.Changes)
		create = append(create, lr)
		base = lr.GetName()
	}

	keep := ""
	if p.Approval != nil {
		for _, lr := range unstarted {
			if lr.Spec.Base == base && JSONEqual(lr.Spec.Packages, p.Approval) {
				keep = lr.GetName()
			}
		}
		if keep == "" {
			ds := v1alpha1.LockRevisionInactive
			for _, lr := range unstarted {
				if lr.Spec.DesiredState == v1alpha1.LockRevisionActive && JSONEqual(needsApproval(lr.Spec.Changes), needsApproval(p.ApprovalChanges)) {
					ds = v1alpha1.LockRevisionActive
				}
			}
			rev++
			create = append(create, newLockRevision(rev, base, ds, p.Approval, p.ApprovalChanges))
		}
	}

	for _, lr := range unstarted {
		if lr.GetName() != keep {
			del = append(del, lr)
		}
	}
	return create, del
}

func newLockRevision(rev int64, base string, ds v1alpha1.LockRevisionDesiredState, pkgs []v1alpha1.LockedPackage, changes []v1alpha1.PackageChange) v1alpha1.LockRevision {
	lr := v1alpha1.LockRevision{
		Spec: v1alpha1.LockRevisionSpec{
			Revision:     rev,
			DesiredState: ds,
			Origin:       v1alpha1.LockRevisionPlanned,
			Base:         base,
			Packages:     pkgs,
			Changes:      changes,
		},
	}
	lr.SetName(history.Name(rev))
	return lr
}

// needsApproval returns the changes that need approval.
func needsApproval(cs []v1alpha1.PackageChange) []v1alpha1.PackageChange {
	var out []v1alpha1.PackageChange
	for _, c := range cs {
		if c.NeedsApproval != "" {
			out = append(out, c)
		}
	}
	return out
}

// JSONEqual returns true if two values have the same JSON encoding. API
// objects omit empty fields, so it treats nil and empty as equal.
func JSONEqual(a, b any) bool {
	ja, _ := json.Marshal(a) //nolint:errchkjson // Can't fail; the types are plain API data.
	jb, _ := json.Marshal(b) //nolint:errchkjson // Can't fail; the types are plain API data.
	return bytes.Equal(ja, jb) || empty(ja) && empty(jb)
}

func empty(j []byte) bool {
	return bytes.Equal(j, []byte("null")) || bytes.Equal(j, []byte("[]"))
}
