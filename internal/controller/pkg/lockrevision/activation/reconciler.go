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

// Package activation activates LockRevisions. It applies the objects each
// package installs, hands runtimes over from old revisions to new ones, and
// commits or aborts the LockRevision.
package activation

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

const (
	timeout = 2 * time.Minute

	// wait is how often activation checks on something it's waiting for that
	// it doesn't watch.
	wait = 5 * time.Second
)

// A Fetcher fetches packages.
type Fetcher interface {
	Fetch(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error)
}

// An Applier applies the objects a package installs.
type Applier interface {
	// Namespace returns the namespace package runtimes run in.
	Namespace() string

	// Desired returns the object a revision should apply.
	Desired(ctx context.Context, o *unstructured.Unstructured, rev v1.PackageRevision, pkg client.Object) (*unstructured.Unstructured, error)

	// Apply an object.
	Apply(ctx context.Context, o *unstructured.Unstructured) error

	// Ready returns true once the API server serves the schema an applied
	// CRD, MRD, or XRD defines, or says what it waits for.
	Ready(ctx context.Context, o *unstructured.Unstructured) (bool, string, error)
}

// A Reconciler activates LockRevisions.
type Reconciler struct {
	client  client.Client
	fetcher Fetcher
	apply   Applier
	config  xpkg.ConfigStore

	// deadline is how long changed runtimes may take to become ready.
	deadline time.Duration

	// readyFor is how long a runtime must stay healthy to be ready.
	readyFor time.Duration

	// handoffs is how many runtimes hand over at once.
	handoffs int

	log    logging.Logger
	record event.Recorder
	now    func() time.Time
}

// NewReconciler returns a Reconciler of LockRevisions.
func NewReconciler(c client.Client, f Fetcher, namespace string, deadline, readyFor time.Duration, handoffs int, log logging.Logger, record event.Recorder) *Reconciler {
	return &Reconciler{
		client:   c,
		fetcher:  f,
		apply:    apply.New(c, namespace),
		config:   xpkg.NewImageConfigStore(c, namespace),
		deadline: deadline,
		readyFor: readyFor,
		handoffs: handoffs,
		log:      log,
		record:   record,
		now:      time.Now,
	}
}

// Reconcile a LockRevision.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	lr := &v1alpha1.LockRevision{}
	if err := r.client.Get(ctx, req.NamespacedName, lr); err != nil {
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get LockRevision")
	}

	l := &v1alpha1.LockRevisionList{}
	if err := r.client.List(ctx, l); err != nil {
		return reconcile.Result{}, errors.Wrap(err, "cannot list LockRevisions")
	}

	c := lr.GetCondition(v1alpha1.TypeActive)
	switch {
	case c.Reason == v1alpha1.ReasonFailed || c.Reason == v1alpha1.ReasonSuperseded:
		return reconcile.Result{}, r.release(ctx, lr)
	case c.Status == corev1.ConditionTrue:
		return r.finish(ctx, log, lr)
	case !history.IsStarted(lr):
		return r.start(ctx, lr, l.Items)
	}

	// The LockRevision is activating.
	a, err := r.load(ctx, lr)
	if err != nil && lr.GetDeletionTimestamp() != nil {
		// We can't tell what to restore. Let the deletion finish.
		lr.SetConditions(v1alpha1.Failed().WithMessage(err.Error()))
		lr.Status.Failures = []v1alpha1.PackageFailure{{Kind: v1alpha1.LockRevisionKind, Name: lr.GetName(), Message: "the LockRevision was deleted"}}
		if err := r.update(ctx, lr); err != nil {
			return reconcile.Result{}, err
		}
		return reconcile.Result{}, r.release(ctx, lr)
	}
	if err != nil {
		return r.wait(ctx, log, lr, err)
	}

	if why := r.shouldAbort(a); why != "" && !rollingForward(lr) {
		failures := []v1alpha1.PackageFailure{{Kind: v1alpha1.LockRevisionKind, Name: lr.GetName(), Message: why}}
		if reversible(a) {
			return reconcile.Result{}, r.fail(ctx, a, failures)
		}
		// It can't abort, so it finishes activating without waiting
		// for its runtimes, and becomes active as Degraded.
		lr.Status.Failures = failures
		if err := r.update(ctx, lr); err != nil {
			return reconcile.Result{}, err
		}
	}

	return r.activate(ctx, log, a)
}

// finish a LockRevision that committed or rolled forward. Supersede the
// LockRevision it built on, in case committing it failed to, then contract any
// schemas it changed.
func (r *Reconciler) finish(ctx context.Context, log logging.Logger, lr *v1alpha1.LockRevision) (reconcile.Result, error) {
	if err := r.supersede(ctx, lr); err != nil {
		return reconcile.Result{}, err
	}
	if lr.Status.Phase != v1alpha1.PhaseContract {
		return reconcile.Result{}, r.release(ctx, lr)
	}
	a, err := r.load(ctx, lr)
	if err != nil {
		return r.wait(ctx, log, lr, err)
	}
	done, msg, err := r.contract(ctx, a)
	if (err != nil || !done) && !r.expired(lr) {
		return r.waitMsg(ctx, log, lr, msg, err)
	}
	if err != nil || !done {
		// Contracting only removes what the new schemas no longer use.
		// Give up rather than block the next LockRevision.
		r.record.Event(lr, event.Warning("Contract", errors.Errorf("cannot finish contracting schemas: %s", cmp.Or(msg, fmt.Sprint(err)))))
	}
	lr.Status.Phase = v1alpha1.PhaseDone
	if err := r.update(ctx, lr); err != nil {
		return reconcile.Result{}, err
	}
	return reconcile.Result{}, r.release(ctx, lr)
}

// activate runs an activation's phases, in order, until one has to wait.
func (r *Reconciler) activate(ctx context.Context, log logging.Logger, a *activation) (reconcile.Result, error) {
	lr := a.lr
	for {
		var done bool
		var msg string
		var err error
		switch lr.Status.Phase {
		case v1alpha1.PhaseExpand:
			done, msg, err = r.stage(ctx, a, schema.Expand, (*change).fromOwner)
		case v1alpha1.PhaseHandOff:
			if rollingForward(lr) {
				err = r.handOverAll(ctx, a)
				done = err == nil
				break
			}
			done, msg, err = r.handOff(ctx, a)
		case v1alpha1.PhasePromote:
			done, msg, err = r.stage(ctx, a, schema.Promote, (*change).newOwner)
		case v1alpha1.PhaseCompose:
			err = r.compose(ctx, a)
			done = err == nil
		case v1alpha1.PhaseCommit:
			done, msg, err = r.healthy(ctx, a)
			if err == nil && (done || rollingForward(lr)) {
				return reconcile.Result{}, r.commit(ctx, a)
			}
		case v1alpha1.PhaseContract, v1alpha1.PhaseDone:
			// Commit set the condition that means it's no longer
			// activating.
			return reconcile.Result{}, nil
		default:
			return reconcile.Result{}, errors.Errorf("unknown activation phase %q", lr.Status.Phase)
		}
		if err != nil {
			if r.expired(lr) && !rollingForward(lr) {
				return reconcile.Result{}, r.timeout(ctx, a, err.Error())
			}
			return r.wait(ctx, log, lr, err)
		}
		if !done {
			if r.expired(lr) {
				return reconcile.Result{}, r.timeout(ctx, a, msg)
			}
			return r.waitMsg(ctx, log, lr, msg, nil)
		}
		lr.Status.Phase = next(lr.Status.Phase)
		if err := r.update(ctx, lr); err != nil {
			return reconcile.Result{}, err
		}
	}
}

func next(p v1alpha1.ActivationPhase) v1alpha1.ActivationPhase {
	order := []v1alpha1.ActivationPhase{v1alpha1.PhaseExpand, v1alpha1.PhaseHandOff, v1alpha1.PhasePromote, v1alpha1.PhaseCompose, v1alpha1.PhaseCommit, v1alpha1.PhaseContract, v1alpha1.PhaseDone}
	i := slices.Index(order, p)
	return order[min(i+1, len(order)-1)]
}

// start a LockRevision activating, if it's next.
func (r *Reconciler) start(ctx context.Context, lr *v1alpha1.LockRevision, all []v1alpha1.LockRevision) (reconcile.Result, error) {
	if lr.GetDeletionTimestamp() != nil {
		return reconcile.Result{}, r.release(ctx, lr)
	}
	if lr.Spec.DesiredState != v1alpha1.LockRevisionActive {
		return reconcile.Result{}, r.condition(ctx, lr, v1alpha1.AwaitingApproval())
	}
	if active := history.Active(all); active != nil && lr.Spec.Revision <= active.Spec.Revision {
		return reconcile.Result{}, r.condition(ctx, lr, v1alpha1.Superseded())
	}
	if history.Activating(all) != nil || history.Contracting(all) != nil || history.Next(all) == nil || history.Next(all).GetName() != lr.GetName() {
		// Nothing watches for the LockRevision ahead of it to finish.
		return reconcile.Result{RequeueAfter: wait}, r.condition(ctx, lr, v1alpha1.Pending())
	}

	meta.AddFinalizer(lr, v1alpha1.FinalizerActivation)
	if err := r.client.Update(ctx, lr); err != nil {
		return reconcile.Result{}, errors.Wrap(err, "cannot add finalizer")
	}
	active := history.Active(all)
	if active != nil {
		lr.Status.Previous = active.GetName()
	}
	hos, err := r.handOffs(ctx, lr, active)
	if err != nil {
		return reconcile.Result{}, err
	}
	lr.Status.HandOffs = hos
	lr.Status.Phase = v1alpha1.PhaseExpand
	lr.Status.Failures = nil
	lr.SetConditions(v1alpha1.Activating())
	r.record.Event(lr, event.Normal("Activate", "Started activating"))
	return reconcile.Result{Requeue: true}, r.update(ctx, lr)
}

// An activation of a LockRevision.
type activation struct {
	lr       *v1alpha1.LockRevision
	previous *v1alpha1.LockRevision

	// changes are the packages the LockRevision installs or changes, in
	// name order.
	changes []*change

	// missing are packages the LockRevision changes whose package or new
	// revision doesn't exist, for example because a user deleted them.
	missing []plan.Key
}

// A change to a package. A package that replaces another changes from the
// replaced package's revision.
type change struct {
	key  plan.Key
	from *v1alpha1.LockedPackage
	to   v1alpha1.LockedPackage

	pkg     client.Object
	fromRev v1.PackageRevision
	toRev   v1.PackageRevision

	// replaced is the package this one replaces, which controls fromRev.
	// It's nil unless this change is a replacement.
	replaced client.Object

	fromPkg *content.Package
	toPkg   *content.Package
}

// fromOwner returns the package that controls a change's old revision.
func (c *change) fromOwner() client.Object {
	if c.replaced != nil {
		return c.replaced
	}
	return c.pkg
}

// newOwner returns the package that controls a change's new revision.
func (c *change) newOwner() client.Object { return c.pkg }

// load what an activation needs: each changed package, its revisions, and
// what its old and new versions install.
func (r *Reconciler) load(ctx context.Context, lr *v1alpha1.LockRevision) (*activation, error) {
	a := &activation{lr: lr}
	if lr.Status.Previous != "" {
		a.previous = &v1alpha1.LockRevision{}
		err := r.client.Get(ctx, types.NamespacedName{Name: lr.Status.Previous}, a.previous)
		if resource.IgnoreNotFound(err) != nil {
			return nil, errors.Wrapf(err, "cannot get previous LockRevision %s", lr.Status.Previous)
		}
		if err != nil {
			// Someone deleted it. Activation recorded what else it
			// hands over from when it started.
			a.previous = nil
		}
	}
	before := history.Packages(a.previous)

	for _, p := range lr.Spec.Packages {
		k := plan.KeyOf(p)
		b, existed := before[k]
		if existed && b.Revision == p.Revision {
			continue
		}
		var from *v1alpha1.LockedPackage
		if existed {
			from = &b
		}
		c, err := r.loadChange(ctx, lr, k, from, p)
		if err != nil {
			return nil, err
		}
		if c == nil {
			a.missing = append(a.missing, k)
			continue
		}
		a.changes = append(a.changes, c)
	}
	return a, nil
}

// loadChange loads a change to a package. It returns nil if the package or its
// new revision doesn't exist. A missing old revision, which another package
// manager may have deleted, leaves nothing to hand over from, unless
// activation recorded another revision to hand over from when it started.
func (r *Reconciler) loadChange(ctx context.Context, lr *v1alpha1.LockRevision, k plan.Key, from *v1alpha1.LockedPackage, to v1alpha1.LockedPackage) (*change, error) {
	c := &change{key: k, from: from, to: to}
	var err error
	if c.pkg, err = r.getPackage(ctx, k); resource.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if c.toRev, err = r.getRevision(ctx, k.Kind, to.Revision); resource.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if c.pkg == nil || c.toRev == nil {
		return nil, nil //nolint:nilnil // A missing package isn't an error.
	}
	if c.toPkg, err = r.fetch(ctx, to, c.toRev); err != nil {
		return nil, err
	}
	if c.from != nil {
		if c.fromRev, err = r.getRevision(ctx, k.Kind, c.from.Revision); resource.IgnoreNotFound(err) != nil {
			return nil, err
		}
	}
	if c.fromRev == nil {
		c.from = nil
		if err := r.loadHandOff(ctx, lr, c); err != nil {
			return nil, err
		}
	}
	if c.from == nil {
		return c, nil
	}
	c.fromPkg, err = r.fetch(ctx, *c.from, c.fromRev)
	return c, err
}

// loadHandOff loads the revision activation recorded that a change hands over
// from, if it recorded one.
func (r *Reconciler) loadHandOff(ctx context.Context, lr *v1alpha1.LockRevision, c *change) error {
	i := slices.IndexFunc(lr.Status.HandOffs, func(ho v1alpha1.HandOff) bool {
		return ho.Kind == c.key.Kind && ho.Name == c.key.Name
	})
	if i < 0 {
		return nil
	}
	ho := lr.Status.HandOffs[i]
	if ho.FromDigest != "" {
		c.from = &v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: ho.Kind, Name: ho.FromPackage, Source: ho.FromSource, Version: ho.FromVersion, Digest: ho.FromDigest, Revision: ho.FromRevision}
	}
	var err error
	if c.fromRev, err = r.getRevision(ctx, ho.Kind, ho.FromRevision); resource.IgnoreNotFound(err) != nil {
		return err
	}
	if ho.FromPackage == ho.Name {
		return nil
	}
	if c.replaced, err = r.getPackage(ctx, plan.Key{Kind: ho.Kind, Name: ho.FromPackage}); resource.IgnoreNotFound(err) != nil {
		return err
	}
	if c.replaced == nil {
		// Commit deleted the replaced package, so its revision has
		// nothing left to run or restore. What it installed still
		// tells contract what to remove.
		c.fromRev = nil
	}
	return nil
}

// handOffs returns the revisions activation hands runtimes over from, other
// than those the previous LockRevision locks. A package that replaces another
// hands over from the replaced package's revision. A package whose old
// revision the previous LockRevision doesn't lock, or that no longer exists,
// hands over from any revision of the package that runs anyway, for example
// because adoption couldn't fetch its package.
func (r *Reconciler) handOffs(ctx context.Context, lr, previous *v1alpha1.LockRevision) ([]v1alpha1.HandOff, error) {
	orphans, err := r.orphans(ctx, lr, previous)
	if err != nil {
		return nil, err
	}
	h := &handOffs{paired: map[plan.Key]bool{}}
	removed := removedPackages(lr, previous)
	if err := r.pairPlanned(ctx, h, lr, orphans, removed); err != nil {
		return nil, err
	}
	if err := r.pairUnrecorded(ctx, h, orphans, removed); err != nil {
		return nil, err
	}

	// Revisions that run although no LockRevision locks them.
	for _, p := range orphans {
		if h.paired[plan.KeyOf(p)] {
			continue
		}
		ho, err := r.stray(ctx, p)
		if err != nil {
			return nil, err
		}
		if ho != nil {
			h.out = append(h.out, *ho)
		}
	}
	return h.out, nil
}

// handOffs being worked out, and the packages they pair.
type handOffs struct {
	out    []v1alpha1.HandOff
	paired map[plan.Key]bool
}

// pair a package with the package it replaces.
func (h *handOffs) pair(p, b v1alpha1.LockedPackage) {
	h.out = append(h.out, v1alpha1.HandOff{Kind: p.Kind, Name: p.Name, FromPackage: b.Name, FromRevision: b.Revision, FromSource: b.Source, FromVersion: b.Version, FromDigest: b.Digest})
	h.paired[plan.KeyOf(p)] = true
	h.paired[plan.KeyOf(b)] = true
}

// orphans returns the packages a LockRevision changes that have no old
// revision the previous LockRevision locks and that still exists.
func (r *Reconciler) orphans(ctx context.Context, lr, previous *v1alpha1.LockRevision) ([]v1alpha1.LockedPackage, error) {
	before := history.Packages(previous)
	var out []v1alpha1.LockedPackage
	for _, p := range lr.Spec.Packages {
		b, existed := before[plan.KeyOf(p)]
		if existed && b.Revision == p.Revision {
			continue
		}
		if existed {
			rev, err := r.getRevision(ctx, b.Kind, b.Revision)
			if resource.IgnoreNotFound(err) != nil {
				return nil, err
			}
			if rev != nil {
				continue
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// removedPackages returns the packages the previous LockRevision locks and
// a LockRevision doesn't, in key order.
func removedPackages(lr, previous *v1alpha1.LockRevision) []v1alpha1.LockedPackage {
	after := history.Packages(lr)
	var out []v1alpha1.LockedPackage
	for k, b := range history.Packages(previous) {
		if _, ok := after[k]; !ok {
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(x, y v1alpha1.LockedPackage) int {
		return cmp.Compare(plan.KeyOf(x).String(), plan.KeyOf(y).String())
	})
	return out
}

// pairPlanned pairs the replacements the package manager planned.
func (r *Reconciler) pairPlanned(ctx context.Context, h *handOffs, lr *v1alpha1.LockRevision, orphans, removed []v1alpha1.LockedPackage) error {
	for _, ch := range lr.Spec.Changes {
		if ch.Replaces == "" {
			continue
		}
		i := slices.IndexFunc(orphans, func(p v1alpha1.LockedPackage) bool { return p.Kind == ch.Kind && p.Name == ch.Name })
		j := slices.IndexFunc(removed, func(b v1alpha1.LockedPackage) bool { return b.Kind == ch.Kind && b.Name == ch.Replaces })
		if i < 0 || j < 0 {
			continue
		}
		ok, err := r.runs(ctx, removed[j])
		if err != nil {
			return err
		}
		if ok {
			h.pair(orphans[i], removed[j])
		}
	}
	return nil
}

// pairUnrecorded pairs replacements a LockRevision doesn't record. A
// LockRevision reused to return to an earlier set of packages doesn't record
// replacements, so pair a removed package the package manager installed with
// a new package that takes control of one of its APIs.
func (r *Reconciler) pairUnrecorded(ctx context.Context, h *handOffs, orphans, removed []v1alpha1.LockedPackage) error {
	for _, b := range removed {
		if h.paired[plan.KeyOf(b)] || b.InstalledBy != v1alpha1.InstalledByPackageManager {
			continue
		}
		ok, err := r.runs(ctx, b)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		old, err := r.fetch(ctx, b, nil)
		if err != nil {
			// We can't tell what it installs, so we can't tell
			// whether anything replaces it.
			r.log.Debug("Cannot fetch removed package", "error", err)
			continue
		}
		p, err := r.replacementOf(ctx, h, old, b.Kind, orphans)
		if err != nil {
			return err
		}
		if p != nil {
			h.pair(*p, b)
		}
	}
	return nil
}

// replacementOf returns the first unpaired new package of the supplied kind
// that defines one of the supplied package's APIs, if any.
func (r *Reconciler) replacementOf(ctx context.Context, h *handOffs, old *content.Package, kind string, orphans []v1alpha1.LockedPackage) (*v1alpha1.LockedPackage, error) {
	for i, p := range orphans {
		if h.paired[plan.KeyOf(p)] || p.Kind != kind {
			continue
		}
		rev, err := r.getRevision(ctx, p.Kind, p.Revision)
		if resource.IgnoreNotFound(err) != nil {
			return nil, err
		}
		if rev == nil {
			continue
		}
		nu, err := r.fetch(ctx, p, rev)
		if err != nil {
			return nil, err
		}
		if sharesSchema(old, nu) {
			return &orphans[i], nil
		}
	}
	return nil, nil //nolint:nilnil // No replacement isn't an error.
}

// runs returns true if a locked package and its revision still exist.
func (r *Reconciler) runs(ctx context.Context, b v1alpha1.LockedPackage) (bool, error) {
	pkg, err := r.getPackage(ctx, plan.KeyOf(b))
	if resource.IgnoreNotFound(err) != nil {
		return false, err
	}
	rev, err := r.getRevision(ctx, b.Kind, b.Revision)
	if resource.IgnoreNotFound(err) != nil {
		return false, err
	}
	return pkg != nil && rev != nil, nil
}

// stray returns a hand-off from the first active revision, by name, that a
// package controls other than the one the LockRevision locks. It returns nil
// if there's none.
func (r *Reconciler) stray(ctx context.Context, p v1alpha1.LockedPackage) (*v1alpha1.HandOff, error) {
	pkg, err := r.getPackage(ctx, plan.KeyOf(p))
	if resource.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, nil //nolint:nilnil // A missing package isn't an error.
	}
	l, err := r.listRevisions(ctx, plan.KeyOf(p))
	if err != nil {
		return nil, err
	}
	revs := l.GetRevisions()
	slices.SortFunc(revs, func(a, b v1.PackageRevision) int { return cmp.Compare(a.GetName(), b.GetName()) })
	for _, rev := range revs {
		if rev.GetName() == p.Revision || rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive || !metav1IsControlledBy(rev, pkg) {
			continue
		}
		ho := &v1alpha1.HandOff{Kind: p.Kind, Name: p.Name, FromPackage: p.Name, FromRevision: rev.GetName()}
		// Without a digest we can't tell what the revision installs.
		if d := annotatedDigest(rev); d != "" {
			if src, ver, err := plan.ParseRef(rev.GetPackageRevisionSpec().Package); err == nil {
				ho.FromSource, ho.FromVersion, ho.FromDigest = src, ver, d
			}
		}
		return ho, nil
	}
	return nil, nil //nolint:nilnil // No stray isn't an error.
}

// annotatedDigest returns the digest the package manager annotated a revision
// with, or the one its package reference pins.
func annotatedDigest(rev v1.PackageRevision) string {
	if d := rev.GetAnnotations()[v1alpha1.AnnotationDigest]; d != "" {
		return d
	}
	return plan.PinnedDigest(rev.GetPackageRevisionSpec().Package)
}

// sharesSchema returns true if two packages define a schema with the same name.
func sharesSchema(a, b *content.Package) bool {
	for _, o := range a.Objects {
		if content.IsSchema(o.GroupVersionKind().GroupKind()) && find(b, o) != nil {
			return true
		}
	}
	return false
}

func (r *Reconciler) getPackage(ctx context.Context, k plan.Key) (client.Object, error) {
	p := &unstructured.Unstructured{}
	p.SetAPIVersion(plan.APIVersion)
	p.SetKind(k.Kind)
	if err := r.client.Get(ctx, types.NamespacedName{Name: k.Name}, p); err != nil {
		return nil, errors.Wrapf(err, "cannot get %s", k)
	}
	return p, nil
}

func (r *Reconciler) getRevision(ctx context.Context, kind, name string) (v1.PackageRevision, error) {
	var rev v1.PackageRevision
	switch kind {
	case plan.KindProvider:
		rev = &v1.ProviderRevision{}
	case plan.KindConfiguration:
		rev = &v1.ConfigurationRevision{}
	case plan.KindFunction:
		rev = &v1.FunctionRevision{}
	default:
		return nil, errors.Errorf("unknown kind of package %q", kind)
	}
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, rev); err != nil {
		return nil, errors.Wrapf(err, "cannot get %s revision %s", kind, name)
	}
	gvk := v1.SchemeGroupVersion.WithKind(kind + "Revision")
	rev.GetObjectKind().SetGroupVersionKind(gvk)
	return rev, nil
}

// listRevisions lists the revisions of a package.
func (r *Reconciler) listRevisions(ctx context.Context, k plan.Key) (v1.PackageRevisionList, error) {
	var l v1.PackageRevisionList
	switch k.Kind {
	case plan.KindProvider:
		l = &v1.ProviderRevisionList{}
	case plan.KindConfiguration:
		l = &v1.ConfigurationRevisionList{}
	case plan.KindFunction:
		l = &v1.FunctionRevisionList{}
	default:
		return nil, errors.Errorf("unknown kind of package %q", k.Kind)
	}
	if err := r.client.List(ctx, l, client.MatchingLabels{v1.LabelParentPackage: k.Name}); err != nil {
		return nil, errors.Wrapf(err, "cannot list revisions of %s", k)
	}
	return l, nil
}

// fetch a locked package, with the pull secrets of its revision if it still
// exists.
func (r *Reconciler) fetch(ctx context.Context, p v1alpha1.LockedPackage, rev v1.PackageRevision) (*content.Package, error) {
	var secrets []string
	if rev != nil {
		secrets = v1.RefNames(rev.GetPackageRevisionSpec().PackagePullSecrets)
	}
	pkg, err := r.fetcher.Fetch(ctx, plan.Ref(p.Source, p.Digest), secrets...)
	return pkg, errors.Wrapf(err, "cannot fetch %s %s", p.Kind, p.Name)
}

// shouldAbort returns why an activating LockRevision should abort, if it
// should. Deleting it, or a root it changes, aborts it, and so does a package
// or revision it changes going missing.
func (r *Reconciler) shouldAbort(a *activation) string {
	if a.lr.GetDeletionTimestamp() != nil {
		return "the LockRevision was deleted"
	}
	if len(a.missing) > 0 {
		return fmt.Sprintf("%s or its revision doesn't exist", a.missing[0])
	}
	for _, c := range a.changes {
		if c.to.InstalledBy != v1alpha1.InstalledByUser {
			continue
		}
		if c.pkg.GetDeletionTimestamp() != nil {
			return fmt.Sprintf("%s was deleted", c.key)
		}
	}
	return ""
}

// stage applies a stage of each changed schema, owned by the supplied package,
// and returns true once the API server serves every one. Expand applies a
// replacement's schemas owned by the replaced package, whose runtime serves
// any conversion webhook until the handoff.
func (r *Reconciler) stage(ctx context.Context, a *activation, stage func(old, nu *unstructured.Unstructured) *unstructured.Unstructured, owner func(*change) client.Object) (bool, string, error) {
	var waiting []string
	for _, c := range a.changes {
		for _, o := range c.toPkg.Objects {
			if !content.IsSchema(o.GroupVersionKind().GroupKind()) {
				continue
			}
			d, err := r.apply.Desired(ctx, stage(find(c.fromPkg, o), o), c.toRev, owner(c))
			if err != nil {
				return false, "", err
			}
			if err := r.apply.Apply(ctx, d); err != nil {
				return false, "", err
			}
			ok, msg, err := r.apply.Ready(ctx, d)
			if err != nil {
				return false, "", err
			}
			if !ok {
				waiting = append(waiting, msg)
			}
		}
	}
	return len(waiting) == 0, strings.Join(waiting, "; "), nil
}

// find the object in a package with the same kind and name as the supplied
// one.
func find(p *content.Package, o *unstructured.Unstructured) *unstructured.Unstructured {
	if p == nil {
		return nil
	}
	for _, po := range p.Objects {
		if po.GroupVersionKind().GroupKind() == o.GroupVersionKind().GroupKind() && po.GetName() == o.GetName() {
			return po
		}
	}
	return nil
}

// compose applies the objects of each changed package that don't define APIs,
// and activates changed configurations.
func (r *Reconciler) compose(ctx context.Context, a *activation) error {
	for _, c := range a.changes {
		for _, o := range c.toPkg.Objects {
			if content.IsSchema(o.GroupVersionKind().GroupKind()) {
				continue
			}
			d, err := r.apply.Desired(ctx, o, c.toRev, c.pkg)
			if err != nil {
				return err
			}
			if err := r.apply.Apply(ctx, d); err != nil {
				return err
			}
		}
		if c.key.Kind == plan.KindConfiguration {
			if err := r.setDesiredState(ctx, c.toRev, v1.PackageRevisionActive); err != nil {
				return err
			}
		}
	}
	return nil
}

// healthy returns true once every changed package's new revision reports
// Healthy.
func (r *Reconciler) healthy(ctx context.Context, a *activation) (bool, string, error) {
	var waiting []string
	for _, c := range a.changes {
		rev, err := r.getRevision(ctx, c.key.Kind, c.to.Revision)
		if err != nil {
			return false, "", err
		}
		if h := v1.PackageHealth(rev); h.Status != corev1.ConditionTrue {
			waiting = append(waiting, fmt.Sprintf("%s: %s", c.key, h.Message))
		}
	}
	return len(waiting) == 0, strings.Join(waiting, "; "), nil
}

// commit a LockRevision: stop what it replaced, and supersede the
// LockRevision it builds on.
func (r *Reconciler) commit(ctx context.Context, a *activation) error {
	for _, c := range a.changes {
		if c.fromRev != nil {
			if err := r.setDesiredState(ctx, c.fromRev, v1.PackageRevisionInactive); err != nil {
				return err
			}
		}
		if err := r.prune(ctx, c); err != nil {
			return err
		}
	}
	if err := r.removeReplaced(ctx, a); err != nil {
		return err
	}

	// Point each provider's Service at the revision that serves, even if
	// the revision didn't change. Another package manager may have run
	// since the previous LockRevision activated.
	for _, p := range a.lr.Spec.Packages {
		if p.Kind != plan.KindProvider {
			continue
		}
		// A provider someone deleted has no Service to point.
		if err := r.selectRevision(ctx, p.Name, p.Revision); resource.IgnoreNotFound(err) != nil {
			return err
		}
	}

	// Commit before superseding the previous LockRevision, so one is
	// always active. The newer of two active LockRevisions is the active
	// one.
	cond := committed(a.lr)
	a.lr.SetConditions(cond)
	a.lr.Status.Phase = v1alpha1.PhaseDone
	// A LockRevision that rolled forward may have runtimes that can't
	// convert what's stored, so it leaves old versions in place.
	if !rollingForward(a.lr) && contracts(a) {
		a.lr.Status.Phase = v1alpha1.PhaseContract
	}
	r.record.Event(a.lr, event.Normal("Activate", fmt.Sprintf("Activation finished: %s", cond.Reason)))
	if err := r.update(ctx, a.lr); err != nil {
		return err
	}
	if err := r.supersede(ctx, a.lr); err != nil {
		return err
	}
	if a.lr.Status.Phase == v1alpha1.PhaseContract {
		return nil
	}
	return r.release(ctx, a.lr)
}

// supersede the LockRevision a committed one built on.
func (r *Reconciler) supersede(ctx context.Context, lr *v1alpha1.LockRevision) error {
	if lr.Status.Previous == "" {
		return nil
	}
	prev := &v1alpha1.LockRevision{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: lr.Status.Previous}, prev); err != nil {
		return errors.Wrapf(resource.IgnoreNotFound(err), "cannot get previous LockRevision %s", lr.Status.Previous)
	}
	if prev.GetCondition(v1alpha1.TypeActive).Status != corev1.ConditionTrue || prev.Spec.Revision > lr.Spec.Revision {
		// A reused LockRevision may have built on one that's since
		// become newer than it.
		return nil
	}
	prev.SetConditions(v1alpha1.Superseded())
	return r.update(ctx, prev)
}

// contracts returns true if any changed package's schemas need contracting.
func contracts(a *activation) bool {
	for _, c := range a.changes {
		for _, o := range c.toPkg.Objects {
			if content.IsSchema(o.GroupVersionKind().GroupKind()) && schema.Contracts(find(c.fromPkg, o), o) {
				return true
			}
		}
	}
	return false
}

// removeReplaced deletes each package the LockRevision replaced. Commit has
// already stopped any runtime it handed over from.
func (r *Reconciler) removeReplaced(ctx context.Context, a *activation) error {
	replaced := map[plan.Key]bool{}
	for _, ho := range a.lr.Status.HandOffs {
		if ho.FromPackage != ho.Name {
			replaced[plan.Key{Kind: ho.Kind, Name: ho.FromPackage}] = true
		}
	}
	for _, ch := range a.lr.Spec.Changes {
		if ch.ReplacedBy != "" {
			replaced[plan.Key{Kind: ch.Kind, Name: ch.Name}] = true
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(replaced), func(a, b plan.Key) int { return cmp.Compare(a.String(), b.String()) }) {
		p, err := r.getPackage(ctx, k)
		if resource.IgnoreNotFound(err) != nil {
			return err
		}
		if p == nil {
			continue
		}
		if err := r.client.Delete(ctx, p); resource.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete replaced %s", k)
		}
	}
	return nil
}

// prune deletes objects an old revision installed that the new one doesn't.
// CRDs, MRDs, and XRDs stay: an API only moves forward. Deleting a replaced
// package removes what its revision installed, so prune leaves that alone.
func (r *Reconciler) prune(ctx context.Context, c *change) error {
	if c.fromPkg == nil || c.fromRev == nil || c.replaced != nil {
		return nil
	}
	for _, o := range c.fromPkg.Objects {
		if content.IsSchema(o.GroupVersionKind().GroupKind()) || find(c.toPkg, o) != nil {
			continue
		}
		d, err := r.apply.Desired(ctx, o, c.fromRev, c.pkg)
		if err != nil {
			// We can't tell what the object is called, for example a
			// webhook configuration whose CA we can't read.
			continue
		}
		live := &unstructured.Unstructured{}
		live.SetGroupVersionKind(d.GroupVersionKind())
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: d.GetNamespace(), Name: d.GetName()}, live); err != nil {
			if resource.IgnoreNotFound(err) == nil {
				continue
			}
			return errors.Wrapf(err, "cannot get %s %s", d.GetKind(), d.GetName())
		}
		if !metav1IsControlledBy(live, c.fromRev) {
			continue
		}
		if err := r.client.Delete(ctx, live); resource.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete %s %s", d.GetKind(), d.GetName())
		}
	}
	return nil
}

// reversible returns true if aborting the activation can restore what came
// before. A LockRevision with approved breaking schema changes only rolls
// forward. Once expand adds fields, an old runtime would drop them when it
// writes, so activation only rolls forward. The same holds once activation
// promotes schemas or applies Compositions.
func reversible(a *activation) bool {
	if a.lr.Status.Phase != v1alpha1.PhaseExpand && a.lr.Status.Phase != v1alpha1.PhaseHandOff {
		return false
	}
	// An adopted LockRevision's revisions ran before it activated, so
	// there's nothing to restore.
	if history.IsAdopted(a.lr) {
		return false
	}
	// Nor can we restore a revision whose digest nobody pinned.
	for _, ho := range a.lr.Status.HandOffs {
		if ho.FromDigest == "" {
			return false
		}
	}
	for _, ch := range a.lr.Spec.Changes {
		if ch.NeedsApproval == v1alpha1.ApprovalBreakingSchemaChange {
			return false
		}
	}
	for _, c := range a.changes {
		for _, o := range c.toPkg.Objects {
			if content.IsSchema(o.GroupVersionKind().GroupKind()) && schema.AddsFields(find(c.fromPkg, o), o) {
				return false
			}
		}
	}
	return true
}

func (r *Reconciler) expired(lr *v1alpha1.LockRevision) bool {
	c := lr.GetCondition(v1alpha1.TypeActive)
	return r.now().After(c.LastTransitionTime.Add(r.deadline))
}

// timeout handles an activation that missed its deadline: it aborts it if it
// can, or rolls it forward degraded.
func (r *Reconciler) timeout(ctx context.Context, a *activation, msg string) error {
	failures, err := r.failures(ctx, a, msg)
	if err != nil {
		return err
	}
	if reversible(a) {
		return r.fail(ctx, a, failures)
	}
	// Roll forward: finish activating without waiting for the runtimes
	// that failed, then become active as Degraded.
	a.lr.Status.Failures = failures
	return r.update(ctx, a.lr)
}

// rollingForward returns true if a LockRevision missed its deadline, but
// can't be aborted, so finishes activating.
func rollingForward(lr *v1alpha1.LockRevision) bool {
	return len(lr.Status.Failures) > 0
}

// committed returns the condition of a LockRevision that finished activating.
func committed(lr *v1alpha1.LockRevision) xpv2.Condition {
	if rollingForward(lr) {
		return v1alpha1.Degraded().WithMessage(describe(lr.Status.Failures))
	}
	return v1alpha1.Committed()
}

// failures returns the changed packages that aren't healthy.
func (r *Reconciler) failures(ctx context.Context, a *activation, msg string) ([]v1alpha1.PackageFailure, error) {
	var out []v1alpha1.PackageFailure
	for _, c := range a.changes {
		rev, err := r.getRevision(ctx, c.key.Kind, c.to.Revision)
		if err != nil {
			return nil, err
		}
		if rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
			// Activation hasn't started it, so it hasn't failed.
			continue
		}
		if h := v1.PackageHealth(rev); h.Status != corev1.ConditionTrue {
			out = append(out, v1alpha1.PackageFailure{Kind: c.key.Kind, Name: c.key.Name, Message: h.Message})
		}
	}
	if len(out) == 0 {
		out = append(out, v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: a.lr.GetName(), Message: msg})
	}
	return out, nil
}

// fail aborts an activation. It restores the old runtimes and the old
// revisions' control of their objects, but leaves schemas where they are.
func (r *Reconciler) fail(ctx context.Context, a *activation, failures []v1alpha1.PackageFailure) error {
	for _, c := range a.changes {
		if err := r.setDesiredState(ctx, c.toRev, v1.PackageRevisionInactive); err != nil {
			return err
		}
		if c.fromRev == nil {
			continue
		}
		if err := r.setDesiredState(ctx, c.fromRev, v1.PackageRevisionActive); err != nil {
			return err
		}
		if c.key.Kind == plan.KindProvider {
			if err := r.selectRevision(ctx, c.fromOwner().GetName(), c.fromRev.GetName()); err != nil {
				return err
			}
		}
		if c.fromPkg == nil {
			continue
		}
		for _, o := range c.fromPkg.Objects {
			if !content.IsSchema(o.GroupVersionKind().GroupKind()) {
				continue
			}
			d, err := r.apply.Desired(ctx, o, c.fromRev, c.fromOwner())
			if err != nil {
				return err
			}
			if err := r.apply.Apply(ctx, d); err != nil {
				return err
			}
		}
	}
	a.lr.SetConditions(v1alpha1.Failed().WithMessage(describe(failures)))
	a.lr.Status.Failures = failures
	r.record.Event(a.lr, event.Warning("Activate", errors.New(describe(failures))))
	if err := r.update(ctx, a.lr); err != nil {
		return err
	}
	return r.release(ctx, a.lr)
}

func describe(fs []v1alpha1.PackageFailure) string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, fmt.Sprintf("%s %s: %s", f.Kind, f.Name, f.Message))
	}
	return strings.Join(out, "; ")
}

// release removes the activation finalizer.
func (r *Reconciler) release(ctx context.Context, lr *v1alpha1.LockRevision) error {
	if !meta.FinalizerExists(lr, v1alpha1.FinalizerActivation) {
		return nil
	}
	meta.RemoveFinalizer(lr, v1alpha1.FinalizerActivation)
	return errors.Wrap(resource.IgnoreNotFound(r.client.Update(ctx, lr)), "cannot remove finalizer")
}

// setDesiredState activates or deactivates a revision. It patches the revision
// whatever the supplied copy says, because the copy may be stale.
func (r *Reconciler) setDesiredState(ctx context.Context, rev v1.PackageRevision, s v1.PackageRevisionDesiredState) error {
	p := client.RawPatch(types.MergePatchType, fmt.Appendf(nil, `{"spec":{"desiredState":%q}}`, s))
	return errors.Wrapf(r.client.Patch(ctx, rev, p), "cannot set %s to %s", rev.GetName(), s)
}

func (r *Reconciler) condition(ctx context.Context, lr *v1alpha1.LockRevision, c xpv2.Condition) error {
	if lr.GetCondition(c.Type).Reason == c.Reason {
		return nil
	}
	lr.SetConditions(c)
	return r.update(ctx, lr)
}

func (r *Reconciler) update(ctx context.Context, lr *v1alpha1.LockRevision) error {
	return errors.Wrap(r.client.Status().Update(ctx, lr), "cannot update LockRevision status")
}

func (r *Reconciler) wait(_ context.Context, log logging.Logger, _ *v1alpha1.LockRevision, err error) (reconcile.Result, error) {
	log.Debug("Cannot make progress activating LockRevision", "error", err)
	return reconcile.Result{RequeueAfter: wait}, nil
}

func (r *Reconciler) waitMsg(ctx context.Context, log logging.Logger, lr *v1alpha1.LockRevision, msg string, err error) (reconcile.Result, error) {
	if err != nil {
		return r.wait(ctx, log, lr, err)
	}
	log.Debug("Waiting", "phase", lr.Status.Phase, "reason", msg)
	return reconcile.Result{RequeueAfter: wait}, nil
}
