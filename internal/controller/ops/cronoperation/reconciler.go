/*
Copyright 2025 The Crossplane Authors.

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

package cronoperation

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/apis/v2/ops/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/ops/lifecycle"
)

// Event reasons.
const (
	reasonInvalidSchedule          = "InvalidSchedule"
	reasonListOperations           = "ListOperations"
	reasonGarbageCollectOperations = "GarbageCollectOperations"
	reasonReplaceRunningOperation  = "ReplaceRunningOperation"
	reasonCreateOperation          = "CreateOperation"
)

// A Scheduler determines when the next Operation should run. The time zone
// is the IANA name the schedule is evaluated in, or empty for the local one.
type Scheduler interface {
	Next(schedule, timeZone string, last time.Time) (time.Time, error)
}

// A SchedulerFn is a function that satisfies Scheduler.
type SchedulerFn func(schedule, timeZone string, last time.Time) (time.Time, error)

// Next returns the next time an Operation should run.
func (fn SchedulerFn) Next(schedule, timeZone string, last time.Time) (time.Time, error) {
	return fn(schedule, timeZone, last)
}

// A Reconciler reconciles CronOperations.
type Reconciler struct {
	client     client.Client
	log        logging.Logger
	record     event.Recorder
	conditions conditions.Manager
	schedule   Scheduler
}

// Reconcile a CronOperation.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)

	co := &v1alpha1.CronOperation{}
	if err := r.client.Get(ctx, req.NamespacedName, co); err != nil {
		log.Debug("cannot get CronOperation", "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get CronOperation")
	}

	status := r.conditions.For(co)

	log = log.WithValues(
		"uid", co.GetUID(),
		"version", co.GetResourceVersion(),
		"name", co.GetName(),
	)

	// Don't reconcile if the CronOperation is being deleted.
	if meta.WasDeleted(co) {
		return reconcile.Result{Requeue: false}, nil
	}

	// Don't reconcile if the CronOperation is paused.
	if meta.IsPaused(co) {
		log.Debug("CronOperation is paused")
		status.MarkConditions(v1alpha1.SchedulePaused(), xpv2.ReconcilePaused())
		return reconcile.Result{Requeue: false}, errors.Wrap(r.client.Status().Update(ctx, co), "cannot update CronOperation status")
	}

	ol := &v1alpha1.OperationList{}
	if err := r.client.List(ctx, ol, client.MatchingLabels{v1alpha1.LabelCronOperationName: co.GetName()}); err != nil {
		log.Debug("Cannot list Operations", "error", err)
		err = errors.Wrap(err, "cannot list Operations")
		r.record.Event(co, event.Warning(reasonListOperations, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(ctx, co)
		return reconcile.Result{}, err
	}

	// Derive our last scheduled time from the last time we created an
	// Operation.
	if t := lifecycle.LatestCreateTime(ol.Items...); !t.IsZero() {
		co.Status.LastScheduleTime = &metav1.Time{Time: t}
	}

	// If we recorded a last schedule time use it. If not, use the
	// CronOperation's creation timestamp.
	last := ptr.Deref(co.Status.LastScheduleTime, co.GetCreationTimestamp()).Time

	// Record the last time an Operation succeeded, if any.
	if t := lifecycle.LatestSucceededTransitionTime(lifecycle.WithReason(v1alpha1.ReasonPipelineSuccess, ol.Items...)...); !t.IsZero() {
		co.Status.LastSuccessfulTime = &metav1.Time{Time: t}
	}

	// Record all running Operations.
	running := make(map[string]bool)
	for _, op := range lifecycle.WithReason(v1alpha1.ReasonPipelineRunning, ol.Items...) {
		running[op.GetName()] = true
	}
	co.Status.RunningOperationRefs = lifecycle.RunningOperationRefs(slices.Sorted(maps.Keys(running)))

	// Garbage collect Operations older than the history limits.
	for _, op := range lifecycle.MarkGarbage(ptr.Deref(co.Spec.SuccessfulHistoryLimit, 3), ptr.Deref(co.Spec.FailedHistoryLimit, 1), ol.Items...) {
		if err := r.client.Delete(ctx, &op); resource.IgnoreNotFound(err) != nil {
			log.Debug("Cannot garbage collect Operation", "error", err, "operation", op.GetName())
			err = errors.Wrapf(err, "cannot garbage collect Operation %q", op.GetName())
			r.record.Event(co, event.Warning(reasonGarbageCollectOperations, err))
			status.MarkConditions(xpv2.ReconcileError(err))
			_ = r.client.Status().Update(ctx, co)
			return reconcile.Result{}, err
		}
	}

	timeZone := ptr.Deref(co.Spec.TimeZone, "")

	next, err := r.schedule.Next(co.Spec.Schedule, timeZone, last)
	if err != nil {
		r.log.Info("Invalid cron schedule", "error", err, "schedule", co.Spec.Schedule, "timeZone", timeZone)
		err = errors.Wrapf(err, "cannot parse cron schedule %q", co.Spec.Schedule)
		r.record.Event(co, event.Warning(reasonInvalidSchedule, err))
		status.MarkConditions(v1alpha1.ScheduleInvalid(err.Error()), xpv2.ReconcileError(err))

		// We don't return the underlying error here because it's
		// terminal. There's no point requeuing until someone fixes it.
		return reconcile.Result{}, errors.Wrap(r.client.Status().Update(ctx, co), "cannot update CronOperation status")
	}

	// Mark the schedule as active once we know it's valid
	status.MarkConditions(v1alpha1.ScheduleActive())

	// If the next scheduled operation is in the future, requeue for then.
	now := time.Now()
	if next.After(now) {
		r.log.Debug("Next scheduled Operation is in the future - doing nothing", "scheduled-time", next)
		return reconcile.Result{RequeueAfter: next.Sub(now)}, errors.Wrap(r.client.Status().Update(ctx, co), "cannot update CronOperation status")
	}

	// Figure out the next scheduled operation that's in the future. We know
	// we won't hit an error parsing the schedule because it worked above.
	future, _ := r.schedule.Next(co.Spec.Schedule, timeZone, now)

	// If the next scheduled operation is in the past, but we missed its
	// deadline, see whether a later scheduled operation is still within its
	// deadline. If none is, requeue in time for the first one scheduled in
	// the future.
	if deadline := co.Spec.StartingDeadlineSeconds; deadline != nil {
		grace := time.Duration(*deadline) * time.Second
		if next.Add(grace).Before(now) {
			// We compute next from the last time we created an Operation,
			// so it's the earliest schedule we missed. If we missed several
			// (e.g. because we weren't running) only the latest can still
			// be within its deadline. Without this check we'd compute the
			// same missed schedule on every reconcile, and never create
			// another Operation.
			latest := latestScheduleWithinDeadline(r.schedule, co.Spec.Schedule, now, grace)
			if latest.IsZero() {
				r.log.Debug("Missed deadline for scheduled Operation - doing nothing", "scheduled-time", next, "deadline", next.Add(grace))
				return reconcile.Result{RequeueAfter: future.Sub(now)}, errors.Wrap(r.client.Status().Update(ctx, co), "cannot update CronOperation status")
			}

			r.log.Debug("Missed deadline for earliest missed scheduled Operation - using latest missed scheduled Operation instead", "missed-scheduled-time", next, "scheduled-time", latest)
			next = latest
		}
	}

	// At this point we know we're due to create an operation.

	if len(running) > 0 {
		switch p := ptr.Deref(co.Spec.ConcurrencyPolicy, v1alpha1.ConcurrencyPolicyAllow); p {
		case v1alpha1.ConcurrencyPolicyAllow:
			r.log.Debug("Concurrency policy allows creating scheduled Operation while other Operations are running", "policy", p, "running", len(running))
		case v1alpha1.ConcurrencyPolicyForbid:
			r.log.Debug("Concurrency policy forbids creating scheduled Operation while other Operations are running", "policy", p, "running", len(running))
			return reconcile.Result{RequeueAfter: future.Sub(now)}, errors.Wrap(r.client.Status().Update(ctx, co), "cannot update CronOperation status")
		case v1alpha1.ConcurrencyPolicyReplace:
			r.log.Debug("Concurrency policy requires deleting other running Operations", "policy", p, "running", len(running))
			for _, op := range ol.Items {
				if !running[op.GetName()] {
					continue
				}
				if err := r.client.Delete(ctx, &op); resource.IgnoreNotFound(err) != nil {
					log.Debug("Cannot delete running Operation", "error", err, "operation", op.GetName())
					err = errors.Wrapf(err, "cannot delete running Operation %q", op.GetName())
					r.record.Event(co, event.Warning(reasonReplaceRunningOperation, err))
					status.MarkConditions(xpv2.ReconcileError(err))
					_ = r.client.Status().Update(ctx, co)
					return reconcile.Result{}, err
				}

				r.log.Debug("Deleted running operation due to concurrency policy", "policy", p, "operation", op.GetName())
			}
		}
	}

	op := NewOperation(co, next)
	if err := r.client.Create(ctx, op); err != nil {
		log.Debug("Cannot create scheduled Operation", "error", err, "operation", op.GetName())
		err = errors.Wrapf(err, "cannot create scheduled Operation %q", op.GetName())
		r.record.Event(co, event.Warning(reasonCreateOperation, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(ctx, co)
		return reconcile.Result{}, err
	}

	// We rely on our watch to add the new Operation to status at the top of
	// the Reconcile.

	status.MarkConditions(xpv2.ReconcileSuccess())
	return reconcile.Result{RequeueAfter: future.Sub(now)}, errors.Wrap(r.client.Status().Update(ctx, co), "cannot update CronOperation status")
}

// latestScheduleWithinDeadline returns the latest time the supplied schedule
// was due that isn't after now, and isn't more than grace before now. It
// returns the zero time if there's no such time.
func latestScheduleWithinDeadline(s Scheduler, schedule string, now time.Time, grace time.Duration) time.Time {
	latest := time.Time{}

	// Only times after now minus grace are within their deadline, so we
	// start looking there. Next always returns a time after the one it's
	// passed, or the zero time if the schedule never matches.
	for t, err := s.Next(schedule, now.Add(-grace)); err == nil && !t.IsZero() && !t.After(now); t, err = s.Next(schedule, t) {
		latest = t
	}

	return latest
}

// NewOperation creates a new operation given the CronOperation's template.
func NewOperation(co *v1alpha1.CronOperation, scheduled time.Time) *v1alpha1.Operation {
	op := &v1alpha1.Operation{
		ObjectMeta: co.Spec.OperationTemplate.ObjectMeta,
		Spec:       co.Spec.OperationTemplate.Spec,
	}

	op.SetName(fmt.Sprintf("%s-%d", co.GetName(), scheduled.Unix()))
	meta.AddLabels(op, map[string]string{v1alpha1.LabelCronOperationName: co.GetName()})

	av, k := v1alpha1.CronOperationGroupVersionKind.ToAPIVersionAndKind()
	meta.AddOwnerReference(op, meta.AsController(&xpv2.TypedReference{
		APIVersion: av,
		Kind:       k,
		Name:       co.GetName(),
		UID:        co.GetUID(),
	}))

	return op
}
