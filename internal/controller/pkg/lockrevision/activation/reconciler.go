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
// commits the LockRevision, aborts it, or rolls it forward. Package history
// describes a LockRevision's lifecycle.
package activation

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

const (
	timeout = 2 * time.Minute

	// writeTimeout is how long we take to write a LockRevision's status.
	writeTimeout = 10 * time.Second

	// wait is how often we check on an activation that waits for something
	// no watch tells us about: time passing, so a runtime has been healthy
	// long enough or a deadline has passed, and the runtime controller
	// noticing a runtime's pods have stopped.
	wait = 5 * time.Second

	// migrateFor is how long we migrate stored objects for in one
	// reconcile. We record how far we got, well before the reconcile times
	// out, so a large API migrates over many reconciles.
	migrateFor = timeout / 2
)

// Event reasons.
const (
	reasonActivate    event.Reason = "ActivateLockRevision"
	reasonAbort       event.Reason = "AbortLockRevision"
	reasonRollForward event.Reason = "RollLockRevisionForward"
	reasonCommit      event.Reason = "CommitLockRevision"
	reasonContract    event.Reason = "ContractSchemas"
	reasonProtect     event.Reason = "ProtectLockRevision"
	reasonReinstall   event.Reason = "ReinstallPackage"
)

// An Applier applies the objects a package installs.
type Applier interface {
	// Desired returns the object a revision should apply.
	Desired(ctx context.Context, o *unstructured.Unstructured, rev v1.PackageRevision, pkg client.Object) (*unstructured.Unstructured, error)

	// Apply an object.
	Apply(ctx context.Context, o *unstructured.Unstructured) error

	// Ready returns true once the API server serves the schema an applied
	// CRD, MRD, or XRD defines, or says what it waits for.
	Ready(ctx context.Context, o *unstructured.Unstructured) (bool, string, error)
}

// A NopApplier applies nothing, and finds every schema ready.
type NopApplier struct{}

// Desired returns the supplied object.
func (NopApplier) Desired(_ context.Context, o *unstructured.Unstructured, _ v1.PackageRevision, _ client.Object) (*unstructured.Unstructured, error) {
	return o, nil
}

// Apply does nothing.
func (NopApplier) Apply(_ context.Context, _ *unstructured.Unstructured) error { return nil }

// Ready returns true.
func (NopApplier) Ready(_ context.Context, _ *unstructured.Unstructured) (bool, string, error) {
	return true, "", nil
}

// Options configure how a Reconciler activates LockRevisions.
type Options struct {
	// Namespace package runtimes run in.
	Namespace string

	// Deadline is how long activation waits for any one thing, such as a
	// runtime becoming ready, before it aborts or rolls forward.
	Deadline time.Duration

	// ReadyFor is how long a runtime must stay healthy to be ready.
	ReadyFor time.Duration

	// MaxConcurrentHandoffs is how many runtimes hand over at once.
	MaxConcurrentHandoffs int

	// External is the kinds of package whose runtimes an external
	// controller runs, rather than Crossplane.
	External map[string]bool
}

// A Reconciler activates LockRevisions.
type Reconciler struct {
	client  client.Client
	reader  client.Reader
	options Options

	fetch     content.Fetcher
	apply     Applier
	config    xpkg.ConfigStore
	finalizer resource.Finalizer

	log    logging.Logger
	record event.Recorder
	now    func() time.Time
}

// A ReconcilerOption configures a Reconciler.
type ReconcilerOption func(*Reconciler)

// WithAPIReader sets how the Reconciler reads a package or revision its cache
// may not show as it is. The package manager creates them just before the
// LockRevision that needs them, so a lagging cache may not have them. And
// committing a LockRevision that rolled forward must see whether activation
// just started a new revision, or someone deleted it. Installing a package
// again must see whether another LockRevision started activating since the
// cache last showed. The reader should read from the API server. By default
// the Reconciler reads through its client.
func WithAPIReader(rd client.Reader) ReconcilerOption {
	return func(r *Reconciler) { r.reader = rd }
}

// WithFetcher sets how the Reconciler fetches packages.
func WithFetcher(f content.Fetcher) ReconcilerOption {
	return func(r *Reconciler) { r.fetch = f }
}

// WithApplier sets how the Reconciler applies the objects packages install.
func WithApplier(a Applier) ReconcilerOption {
	return func(r *Reconciler) { r.apply = a }
}

// WithImageConfigStore sets where the Reconciler finds ImageConfigs, which
// can choose the runtime config a revision runs with.
func WithImageConfigStore(cs xpkg.ConfigStore) ReconcilerOption {
	return func(r *Reconciler) { r.config = cs }
}

// WithLogger sets the Reconciler's logger.
func WithLogger(l logging.Logger) ReconcilerOption {
	return func(r *Reconciler) { r.log = l }
}

// WithRecorder sets the Reconciler's event recorder.
func WithRecorder(er event.Recorder) ReconcilerOption {
	return func(r *Reconciler) { r.record = er }
}

// WithClock sets how the Reconciler tells the time.
func WithClock(now func() time.Time) ReconcilerOption {
	return func(r *Reconciler) { r.now = now }
}

// NewReconciler returns a Reconciler of LockRevisions, configured by the
// supplied Options, which have no defaults. By default it fetches no packages
// and applies nothing.
func NewReconciler(c client.Client, o Options, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:  c,
		reader:  c,
		options: o,
		fetch: content.FetcherFn(func(_ context.Context, ref string, _ ...string) (*content.Package, error) {
			return nil, errors.Errorf("cannot fetch %s: no package fetcher", ref)
		}),
		apply:     NopApplier{},
		config:    xpkg.NewImageConfigStore(c, ""),
		finalizer: resource.NewAPIFinalizer(c, v1alpha1.FinalizerActivation),
		log:       logging.NewNopLogger(),
		record:    event.NewNopRecorder(),
		now:       time.Now,
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Reconcile a LockRevision.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit,gocyclo // Reconcilers are complex.
	log := r.log.WithValues("request", req)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	lr := &v1alpha1.LockRevision{}
	if err := r.client.Get(ctx, req.NamespacedName, lr); err != nil {
		log.Debug("Cannot get LockRevision", "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get LockRevision")
	}
	log = log.WithValues("uid", lr.GetUID(), "version", lr.GetResourceVersion())
	before := lr.Status.DeepCopy()

	// write a LockRevision's status. A step can use up the reconcile's
	// timeout, and we must still record what happened, such as that it
	// made no progress for the deadline, so writing has its own timeout.
	write := func(o *v1alpha1.LockRevision) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		defer cancel()
		return r.client.Status().Update(ctx, o)
	}

	// fail reports a step that failed, with an event and the Synced
	// condition, then returns the error so we retry with backoff. We don't
	// report a conflict, which means we read a stale LockRevision. Retrying
	// resolves it.
	fail := func(reason event.Reason, err error) error {
		log.Debug("Cannot activate LockRevision", "error", err)
		if kerrors.IsConflict(err) {
			return err
		}
		r.record.Event(lr, event.Warning(reason, err))
		lr.SetConditions(xpv2.ReconcileError(err))
		_ = write(lr)
		return err
	}

	// update records the LockRevision's status, if it changed.
	update := func() error {
		lr.SetConditions(xpv2.ReconcileSuccess())
		if reflect.DeepEqual(before, &lr.Status) {
			return nil
		}
		return errors.Wrap(write(lr), "cannot update LockRevision status")
	}

	// waitFor records what the LockRevision waits for on its Active
	// condition, and checks back after a while. Some of what we wait for
	// is time passing, and some changes nothing we watch.
	waitFor := func(c xpv2.Condition) (reconcile.Result, error) {
		log.Debug("Waiting", "reason", c.Message)
		lr.SetConditions(c)
		if err := update(); err != nil {
			return reconcile.Result{}, err
		}
		return reconcile.Result{RequeueAfter: wait}, nil
	}

	l := &v1alpha1.LockRevisionList{}
	if err := r.client.List(ctx, l); err != nil {
		return reconcile.Result{}, fail(reasonActivate, errors.Wrap(err, "cannot list LockRevisions"))
	}

	// supersede the active LockRevisions this one supersedes.
	supersede := func() error {
		for _, s := range Supersedes(l.Items, lr) {
			s.SetConditions(v1alpha1.Superseded())
			if err := write(s); err != nil {
				return fail(reasonCommit, errors.Wrapf(err, "cannot supersede LockRevision %s", s.GetName()))
			}
		}
		return nil
	}

	switch c := lr.GetCondition(v1alpha1.TypeActive); {
	case c.Reason == v1alpha1.ReasonFailed || c.Reason == v1alpha1.ReasonSuperseded:
		// Nothing activates a failed or superseded LockRevision again,
		// so we no longer stop anyone deleting it.
		if err := r.finalizer.RemoveFinalizer(ctx, lr); resource.IgnoreNotFound(err) != nil {
			return reconcile.Result{}, fail(reasonProtect, errors.Wrap(err, "cannot remove finalizer"))
		}
		return reconcile.Result{}, nil

	case c.Status == corev1.ConditionTrue:
		// The LockRevision is active, Committed or Degraded. We keep it
		// until a newer one supersedes it, so one LockRevision is always
		// active, and abort can always restore it.
		if err := r.finalizer.AddFinalizer(ctx, lr); err != nil {
			return reconcile.Result{}, fail(reasonProtect, errors.Wrap(err, "cannot add finalizer"))
		}

		// Committing supersedes the LockRevision that was active before
		// this one. We do it again in case committing failed to. We
		// contract schemas first, so an error superseding doesn't stop
		// that. The newer of two active LockRevisions is the active one.
		if lr.Status.Phase != v1alpha1.PhaseContract {
			if err := supersede(); err != nil {
				return reconcile.Result{}, err
			}

			// The active LockRevision installs again what it locks that
			// runs nothing, for example a package the package manager
			// installed that someone deleted, which the package manager
			// created again. We wait until nothing else activates, so
			// only one LockRevision applies objects at a time.
			if Busy(l.Items, lr) != "" {
				return reconcile.Result{}, update()
			}
			cs, err := Uninstalled(ctx, r.client, lr)
			if err != nil {
				return reconcile.Result{}, fail(reasonReinstall, errors.Wrap(err, "cannot tell which packages to install again"))
			}
			if len(cs) == 0 {
				return reconcile.Result{}, update()
			}
			waiting, err := Reinstall(ctx, r.client, r.reader, r.apply, r.fetch, lr, cs, r.options)
			if err != nil {
				return reconcile.Result{}, fail(reasonReinstall, errors.Wrap(err, "cannot install packages again"))
			}
			if err := update(); err != nil {
				return reconcile.Result{}, err
			}
			if len(waiting) > 0 {
				// The objects we applied, and the Services the
				// runtime controller creates, change nothing we
				// watch while nothing activates, so we check back.
				log.Debug("Waiting to install packages again", "waiting", strings.Join(waiting, "; "))
				return reconcile.Result{RequeueAfter: wait}, nil
			}
			for _, ch := range cs {
				r.record.Event(lr, event.Normal(reasonReinstall, fmt.Sprintf("Installed %s again, because its revision %s didn't run", ch.Key(), ch.Locked.Revision)))
			}
			return reconcile.Result{}, nil
		}

		// The LockRevision committed, and its new schemas drop fields,
		// versions, or whole APIs. We contract them: migrate stored
		// objects to the storage version, then remove what the new
		// schemas don't define, and the APIs that store nothing. The
		// next LockRevision waits for us, so we give up once we make no
		// progress for the deadline. Contracting only removes what the
		// new schemas no longer use.
		now := r.now()
		expired := now.After(ProgressTime(lr).Add(r.options.Deadline))
		m := lr.Status.Migration
		var waiting []string
		cs, err := LoadChanges(ctx, r.client, r.reader, lr)
		if err == nil {
			cs = slices.DeleteFunc(cs, func(c Change) bool { return !c.Exists() })
			var pkgs map[plan.Key]*content.Package
			if pkgs, err = FetchPackages(ctx, r.fetch, cs); err == nil {
				more := func() bool { return r.now().Before(now.Add(migrateFor)) }
				m, waiting, err = Contract(ctx, r.client, r.apply, cs, pkgs, RemovedAPIs(l.Items, lr), m, more)
			}
		}

		// Migrating a page of stored objects is progress, so a large
		// API that keeps migrating isn't cut off by the deadline.
		if !reflect.DeepEqual(m, lr.Status.Migration) {
			lr.Status.Migration = m
			lr.Status.ProgressTime = new(metav1.NewTime(now))
			expired = false
		}
		if (err != nil || len(waiting) > 0) && !expired {
			if err != nil {
				return reconcile.Result{}, fail(reasonContract, errors.Wrap(err, "cannot contract schemas"))
			}
			return waitFor(lr.GetCondition(v1alpha1.TypeActive).WithMessage("Contracting schemas: " + strings.Join(waiting, "; ")))
		}
		// We say on the Active condition if we gave up, because nothing
		// contracts these schemas until a later LockRevision changes
		// their packages.
		msg := ""
		if err != nil || len(waiting) > 0 {
			why := strings.Join(waiting, "; ")
			if err != nil {
				why = err.Error()
			}
			msg = fmt.Sprintf("Gave up contracting schemas after the activation deadline: %s", why)
			r.record.Event(lr, event.Warning(reasonContract, errors.New(msg)))
		}
		lr.Status.Phase = v1alpha1.PhaseDone
		lr.Status.Migration = nil
		lr.SetConditions(lr.GetCondition(v1alpha1.TypeActive).WithMessage(msg))
		if err := update(); err != nil {
			return reconcile.Result{}, err
		}
		return reconcile.Result{}, supersede()

	case !history.IsStarted(lr):
		// Nothing has happened yet, so a deleted LockRevision has
		// nothing to undo.
		if meta.WasDeleted(lr) {
			return reconcile.Result{}, nil
		}
		if lr.Spec.DesiredState != v1alpha1.LockRevisionActive {
			lr.SetConditions(v1alpha1.AwaitingApproval())
			return reconcile.Result{}, update()
		}
		if active := history.Active(l.Items); active != nil && lr.Spec.Revision <= active.Spec.Revision {
			lr.SetConditions(v1alpha1.Superseded())
			return reconcile.Result{}, update()
		}
		if why := Waiting(l.Items, lr); why != "" {
			// Nothing watches for the LockRevisions this one waits
			// for, so we check back.
			return waitFor(v1alpha1.Pending().WithMessage(why))
		}

		// Record how each package the LockRevision changes hands over
		// from the revision that ran it, and whether we could restore
		// those revisions if activation fails. We record them now
		// because we can't work them out later: someone may delete the
		// LockRevision that's active now, or the revisions it locks.
		hos, restorable, err := HandOffs(ctx, r.client, lr, l.Items)
		if err != nil {
			return reconcile.Result{}, fail(reasonActivate, errors.Wrap(err, "cannot work out what the LockRevision hands over from"))
		}
		if err := r.finalizer.AddFinalizer(ctx, lr); err != nil {
			return reconcile.Result{}, fail(reasonProtect, errors.Wrap(err, "cannot add finalizer"))
		}
		lr.Status.HandOffs = hos
		lr.Status.OnFailure = OnFailure(lr, restorable)
		lr.Status.Phase = v1alpha1.PhaseExpand
		lr.Status.ProgressTime = new(metav1.NewTime(r.now()))
		lr.Status.Failures = nil
		lr.SetConditions(v1alpha1.Activating())
		msg := "Started activating. If activation fails it will abort."
		if lr.Status.OnFailure == v1alpha1.FailureActionRollForward {
			msg = "Started activating. If activation fails it will roll forward."
		}
		r.record.Event(lr, event.Normal(reasonActivate, msg))
		// Updating the LockRevision's status reconciles it again.
		return reconcile.Result{}, update()
	}

	// The LockRevision is activating, aborting, or rolling forward.
	now := r.now()
	mode := lr.GetCondition(v1alpha1.TypeActive).Reason

	// expired returns true if the LockRevision has made no progress for the
	// deadline. Each phase it moves to is progress, as is each runtime that
	// starts or finishes handing over.
	expired := func() bool { return now.After(ProgressTime(lr).Add(r.options.Deadline)) }

	// stop activating, recording why. Updating the LockRevision's status
	// reconciles it again, to abort or roll forward.
	stop := func(fs []v1alpha1.PackageFailure) error {
		lr.Status.Failures = fs
		lr.Status.ProgressTime = new(metav1.NewTime(now))
		if lr.Status.OnFailure == v1alpha1.FailureActionRollForward {
			lr.SetConditions(v1alpha1.RollingForward().WithMessage(Describe(fs)))
			r.record.Event(lr, event.Warning(reasonRollForward, errors.Errorf("Rolling forward: %s", Describe(fs))))
		} else {
			lr.SetConditions(v1alpha1.Aborting().WithMessage(Describe(fs)))
			r.record.Event(lr, event.Warning(reasonAbort, errors.Errorf("Aborting: %s", Describe(fs))))
		}
		return update()
	}

	// aborted finishes aborting. Nothing activates a failed LockRevision
	// again, so we no longer stop anyone deleting it.
	aborted := func() error {
		lr.SetConditions(v1alpha1.Failed().WithMessage(Describe(lr.Status.Failures)))
		r.record.Event(lr, event.Warning(reasonAbort, errors.Errorf("Aborted: %s", Describe(lr.Status.Failures))))
		if err := update(); err != nil {
			return fail(reasonAbort, err)
		}
		if err := r.finalizer.RemoveFinalizer(ctx, lr); resource.IgnoreNotFound(err) != nil {
			return fail(reasonProtect, errors.Wrap(err, "cannot remove finalizer"))
		}
		return nil
	}

	// commit the LockRevision, then supersede the one that was active. We
	// commit first so one is always active. The newer of two active
	// LockRevisions is the active one.
	commit := func(cond xpv2.Condition, contracts bool) error {
		lr.Status.Phase = v1alpha1.PhaseDone
		if contracts {
			lr.Status.Phase = v1alpha1.PhaseContract
		}
		lr.Status.ProgressTime = new(metav1.NewTime(now))
		lr.SetConditions(cond)
		if err := update(); err != nil {
			return fail(reasonCommit, err)
		}
		r.record.Event(lr, event.Normal(reasonCommit, fmt.Sprintf("Activation finished: %s", cond.Reason)))
		return supersede()
	}

	// We recorded everything we need to know about what the LockRevision
	// changes in its status when it started. If we can't load it for the
	// deadline, we can't restore or hand over anything, so we give up.
	cs, err := LoadChanges(ctx, r.client, r.reader, lr)
	if err != nil {
		err = errors.Wrap(err, "cannot load the packages the LockRevision changes")
		switch {
		case !expired():
			return reconcile.Result{}, fail(reasonActivate, err)
		case mode == v1alpha1.ReasonActivating:
			return reconcile.Result{}, stop([]v1alpha1.PackageFailure{LockRevisionFailure(lr, err.Error())})
		case mode == v1alpha1.ReasonAborting:
			r.record.Event(lr, event.Warning(reasonAbort, errors.Wrap(err, "Gave up restoring old runtimes after the activation deadline")))
			return reconcile.Result{}, aborted()
		}
		f := LockRevisionFailure(lr, "gave up rolling forward after the activation deadline: "+err.Error())
		lr.Status.Failures = append(lr.Status.Failures, f)
		r.record.Event(lr, event.Warning(reasonRollForward, errors.New(f.Message)))
		return reconcile.Result{}, commit(v1alpha1.Degraded().WithMessage(Describe(lr.Status.Failures)), false)
	}

	// Decide whether to stop activating before we take another step, so we
	// don't start a hand-off that aborting would undo at once. Deleting the
	// LockRevision, or a package it changes, stops it, as does a runtime
	// that isn't ready within the deadline. A step that makes no progress
	// for the deadline stops it too, which we check once we've tried it.
	if mode == v1alpha1.ReasonActivating {
		if fs := Failures(lr, cs, now, r.options); len(fs) > 0 {
			return reconcile.Result{}, stop(fs)
		}
	}

	if mode == v1alpha1.ReasonAborting {
		// Stop the new runtimes before we restore the old ones, so two
		// runtimes of a provider never run at once. A runtime that
		// doesn't stop within the deadline won't stop us restoring the
		// old one, or the activation would never end. We restore the
		// old runtime of a package whose new revision someone deleted,
		// too.
		waiting, err := StopNew(ctx, r.client, cs, r.options)
		if err != nil && !expired() {
			return reconcile.Result{}, fail(reasonAbort, errors.Wrap(err, "cannot stop new runtimes"))
		}
		if len(waiting) > 0 && !expired() {
			return waitFor(v1alpha1.Aborting().WithMessage(Describe(lr.Status.Failures) + ". Waiting for new runtimes to stop: " + strings.Join(waiting, "; ")))
		}
		if err := Restore(ctx, r.client, r.apply, cs, r.options); err != nil {
			if !expired() {
				return reconcile.Result{}, fail(reasonAbort, errors.Wrap(err, "cannot restore old runtimes"))
			}
			r.record.Event(lr, event.Warning(reasonAbort, errors.Wrap(err, "Gave up restoring old runtimes after the activation deadline")))
		}
		return reconcile.Result{}, aborted()
	}

	// Activating stops if a package or revision it changes doesn't exist.
	// Rolling forward carries on without it. If someone deleted only the
	// new revision, committing runs the old one again, so the package isn't
	// left without a runtime.
	gone := slices.DeleteFunc(slices.Clone(cs), func(c Change) bool { return c.Package == nil || c.Revision != nil })
	cs = slices.DeleteFunc(cs, func(c Change) bool { return !c.Exists() })

	// Activate, or roll forward, in phases. Each phase waits for the one
	// before it, and we take as many as we can in one reconcile. A phase
	// that makes no progress for the deadline stops activating. Rolling
	// forward doesn't wait for runtimes to become ready or packages to
	// become healthy, and gives up on a phase that makes no progress for
	// the deadline, recording it as a failure.
	rollForward := mode == v1alpha1.ReasonRollingForward

	// An adopted LockRevision locks what another package manager installed,
	// as it is. The digest it pins may not be the one that installed what's
	// live, for example if a tag moved since, so it applies no schemas or
	// other objects, and deletes none. It only hands each runtime over to
	// run the digest it pins. Later LockRevisions stage their schemas from
	// the live ones.
	adopted := history.IsAdopted(lr)

	// fetch the packages the LockRevision changes, once a phase needs them.
	var pkgs map[plan.Key]*content.Package
	fetch := func() (err error) {
		if pkgs == nil {
			pkgs, err = FetchPackages(ctx, r.fetch, cs)
		}
		return err
	}
	for {
		var waiting []string
		var err error
		contracts := false
		switch lr.Status.Phase {
		case v1alpha1.PhaseExpand:
			// Expand each schema with the fields its new version adds,
			// so the old runtime can serve objects the new one writes.
			// An old runtime would drop those fields from objects it
			// updates, so once we add fields we can no longer abort.
			// We record that before we add any.
			if adopted {
				break
			}
			if err = fetch(); err != nil {
				break
			}
			if lr.Status.OnFailure == v1alpha1.FailureActionAbort {
				var adds bool
				if adds, err = AddsFields(ctx, r.client, cs, pkgs); err != nil {
					err = errors.Wrap(err, "cannot tell whether expanding schemas adds fields")
					break
				}
				if adds {
					lr.Status.OnFailure = v1alpha1.FailureActionRollForward
					r.record.Event(lr, event.Normal(reasonActivate, "Expanding schemas adds fields, which the old runtimes would drop. If activation fails it will roll forward."))
					// Updating the LockRevision's status reconciles
					// it again.
					return reconcile.Result{}, update()
				}
			}
			waiting, err = Stage(ctx, r.client, r.apply, cs, pkgs, schema.Expand, ExpandOwner, true)

		case v1alpha1.PhaseHandOff:
			o := HandOffOptions{Options: r.options, Config: r.config, Now: now, RollForward: rollForward}
			waiting, err = HandOff(ctx, r.client, lr, cs, o)
			if !rollForward || !expired() {
				break
			}

			// We're rolling forward, and handing over made no
			// progress for the deadline. We give up waiting, and
			// hand every runtime left over at once, so the
			// activation ends. We record what we were waiting for.
			why := waiting
			if err != nil {
				why = []string{err.Error()}
			}
			o.GiveUp = true
			waiting, err = HandOff(ctx, r.client, lr, cs, o)
			waiting = append(why, waiting...)

		case v1alpha1.PhasePromote:
			// Promote each schema to its new version, keeping the
			// fields and versions it removes until we contract it.
			if adopted {
				break
			}
			if err = fetch(); err == nil {
				waiting, err = Stage(ctx, r.client, r.apply, cs, pkgs, schema.Promote, PromoteOwner, false)
			}

		case v1alpha1.PhaseCompose:
			if adopted {
				break
			}
			if err = fetch(); err == nil {
				err = Compose(ctx, r.client, r.apply, cs, pkgs)
			}

		case v1alpha1.PhaseCommit:
			// Wait for every package the LockRevision changes to
			// report it's healthy, then decide whether to contract
			// schemas, before we change anything. A failing package
			// it didn't change doesn't stop it. A LockRevision that
			// rolls forward doesn't wait, and doesn't contract. Its
			// runtimes may not be able to convert what's stored. The
			// next LockRevision that changes those packages stages
			// their schemas against the live ones, so it contracts
			// what this one kept.
			if !rollForward {
				if waiting = Unhealthy(cs); len(waiting) > 0 {
					break
				}
			}
			if !rollForward && !adopted {
				if err = fetch(); err != nil {
					break
				}
				if contracts, err = Contracts(ctx, r.client, cs, pkgs, RemovedAPIs(l.Items, lr)); err != nil {
					err = errors.Wrap(err, "cannot tell whether schemas need contracting")
					break
				}
			}

			// A LockRevision that gave up rolling forward may not
			// have finished handing every runtime over, because an
			// error stopped it. We finish, then stop the revisions
			// the LockRevision handed over from, delete what they
			// installed that the new revisions don't, and delete the
			// packages it replaced. Then we point each provider's
			// Services at the revision that serves, even if the
			// revision didn't change. Another package manager may
			// have run since the previous LockRevision activated. We
			// do each even if another fails.
			var finish, restore error
			if rollForward {
				finish = FinishHandOffs(ctx, r.client, r.reader, lr, cs, now, r.options)
				restore = errors.Wrap(Restore(ctx, r.client, r.apply, gone, r.options), "cannot restore old runtimes")
			}
			err = errors.Join(
				finish,
				restore,
				errors.Wrap(Retire(ctx, r.client, lr, cs, !rollForward && !adopted), "cannot retire old revisions"),
				errors.Wrap(PointServices(ctx, r.client, lr, cs, r.options), "cannot point provider Services"),
			)

		case v1alpha1.PhaseContract, v1alpha1.PhaseDone:
			// Only a LockRevision that committed contracts, or is done.
			fallthrough
		default:
			return reconcile.Result{}, fail(reasonActivate, errors.Errorf("cannot activate from phase %q", lr.Status.Phase))
		}

		if err != nil || len(waiting) > 0 {
			why := strings.Join(waiting, "; ")
			if err != nil {
				why = err.Error()
			}
			switch {
			case !expired() && err != nil:
				return reconcile.Result{}, fail(reasonActivate, errors.Wrapf(err, "cannot activate phase %s", lr.Status.Phase))
			case !expired():
				return waitFor(lr.GetCondition(v1alpha1.TypeActive).WithMessage(fmt.Sprintf("Phase %s: %s", lr.Status.Phase, why)))
			case !rollForward:
				return reconcile.Result{}, stop(Stalled(lr, cs, r.options.Deadline, why))
			}

			// We're rolling forward, and gave up on the phase. We
			// record what we gave up on, and carry on.
			f := LockRevisionFailure(lr, fmt.Sprintf("gave up on phase %s after the activation deadline: %s", lr.Status.Phase, why))
			lr.Status.Failures = append(lr.Status.Failures, f)
			r.record.Event(lr, event.Warning(reasonRollForward, errors.New(f.Message)))
		}

		if lr.Status.Phase != v1alpha1.PhaseCommit {
			lr.Status.Phase = NextPhase(lr.Status.Phase)
			lr.Status.ProgressTime = new(metav1.NewTime(now))
			if lr.Status.Phase == v1alpha1.PhasePromote {
				// Promoting a schema changes its validation, versions,
				// and storage version, which an old runtime may not
				// handle, so we can no longer abort.
				lr.Status.OnFailure = v1alpha1.FailureActionRollForward
			}
			lr.SetConditions(lr.GetCondition(v1alpha1.TypeActive).WithMessage(""))
			if err := update(); err != nil {
				return reconcile.Result{}, fail(reasonActivate, err)
			}
			before = lr.Status.DeepCopy()
			continue
		}

		if rollForward {
			for _, c := range gone {
				lr.Status.Failures = append(lr.Status.Failures, v1alpha1.PackageFailure{Kind: c.HandOff.Kind, Name: c.HandOff.Name, Message: fmt.Sprintf("its revision %s doesn't exist", c.Locked.Revision)})
			}
			return reconcile.Result{}, commit(v1alpha1.Degraded().WithMessage(Describe(lr.Status.Failures)), false)
		}
		return reconcile.Result{}, commit(v1alpha1.Committed(), contracts)
	}
}

// Waiting returns what an approved LockRevision that hasn't started waits for
// before it activates, or an empty string if it may start. Only one
// LockRevision activates or contracts at a time, and the oldest waiting one
// whose base is active activates next.
func Waiting(all []v1alpha1.LockRevision, lr *v1alpha1.LockRevision) string {
	if a := history.Activating(all); a != nil {
		return fmt.Sprintf("Waiting for LockRevision %s to finish activating", a.GetName())
	}
	if c := history.Contracting(all); c != nil {
		return fmt.Sprintf("Waiting for LockRevision %s to finish contracting schemas", c.GetName())
	}
	n := history.Next(all)
	switch {
	case n != nil && n.GetName() == lr.GetName():
		return ""
	case n != nil:
		return fmt.Sprintf("Waiting for LockRevision %s to activate first", n.GetName())
	case lr.Spec.Base == "":
		return "Waiting until no LockRevision is active, as when it was planned"
	}
	return fmt.Sprintf("Waiting for its base LockRevision %s to be active", lr.Spec.Base)
}

// NextPhase returns the activation phase after the supplied one, up to
// committing. Committing decides whether the LockRevision contracts schemas
// or is done, so the phases from committing on have no fixed next phase.
// NextPhase returns them as they are.
func NextPhase(p v1alpha1.ActivationPhase) v1alpha1.ActivationPhase {
	switch p {
	case v1alpha1.PhaseExpand:
		return v1alpha1.PhaseHandOff
	case v1alpha1.PhaseHandOff:
		return v1alpha1.PhasePromote
	case v1alpha1.PhasePromote:
		return v1alpha1.PhaseCompose
	case v1alpha1.PhaseCompose:
		return v1alpha1.PhaseCommit
	case v1alpha1.PhaseCommit, v1alpha1.PhaseContract, v1alpha1.PhaseDone:
	}
	return p
}

// Supersedes returns the active LockRevisions older than the supplied one,
// which committing it supersedes.
func Supersedes(all []v1alpha1.LockRevision, lr *v1alpha1.LockRevision) []*v1alpha1.LockRevision {
	var out []*v1alpha1.LockRevision
	for i := range all {
		o := &all[i]
		if o.GetName() == lr.GetName() || o.Spec.Revision > lr.Spec.Revision || o.GetCondition(v1alpha1.TypeActive).Status != corev1.ConditionTrue {
			continue
		}
		out = append(out, o)
	}
	return out
}

// Describe failures as one message.
func Describe(fs []v1alpha1.PackageFailure) string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, fmt.Sprintf("%s %s: %s", f.Kind, f.Name, f.Message))
	}
	return strings.Join(out, "; ")
}
