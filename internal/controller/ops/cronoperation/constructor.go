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

// Package cronoperation implements cron-based day two operations.
package cronoperation

import (
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crtevent "sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	"github.com/crossplane/crossplane/apis/v2/ops/v1alpha1"
	opscontroller "github.com/crossplane/crossplane/v2/internal/controller/ops/controller"
)

// Setup adds a controller that reconciles CronOperations by
// creating Operations on a cron schedule.
func Setup(mgr ctrl.Manager, o opscontroller.Options) error {
	name := "ops/" + strings.ToLower(v1alpha1.CronOperationGroupKind)

	r := NewReconciler(mgr.GetClient(),
		WithLogger(o.Logger.WithValues("controller", name)),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)))

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1alpha1.CronOperation{}, builder.WithPredicates(cronOperationPredicate())).
		Owns(&v1alpha1.Operation{}).
		WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(r))
}

// cronOperationPredicate returns the predicate guarding CronOperation
// reconciles. Besides spec changes, it lets through updates that change
// the pause state, so pausing or unpausing takes effect without an
// unrelated spec change: annotation-only updates leave generation
// unchanged, and GenerationChangedPredicate alone would drop them.
func cronOperationPredicate() predicate.Predicate {
	return predicate.Or(
		predicate.GenerationChangedPredicate{},
		predicate.Funcs{
			UpdateFunc: func(e crtevent.UpdateEvent) bool {
				return meta.IsPaused(e.ObjectOld) != meta.IsPaused(e.ObjectNew)
			},
		},
	)
}

// ReconcilerOption is used to configure the Reconciler.
type ReconcilerOption func(*Reconciler)

// WithLogger specifies how the Reconciler should log messages.
func WithLogger(log logging.Logger) ReconcilerOption {
	return func(r *Reconciler) {
		r.log = log
	}
}

// WithRecorder specifies how the Reconciler should record Kubernetes events.
func WithRecorder(er event.Recorder) ReconcilerOption {
	return func(r *Reconciler) {
		r.record = er
	}
}

// WithScheduler specifies how the Reconciler should schedule operations.
func WithScheduler(s Scheduler) ReconcilerOption {
	return func(r *Reconciler) {
		r.schedule = s
	}
}

// NewReconciler returns a Reconciler of CronOperations.
func NewReconciler(c client.Client, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:     c,
		log:        logging.NewNopLogger(),
		record:     event.NewNopRecorder(),
		conditions: conditions.ObservedGenerationPropagationManager{},
		schedule: SchedulerFn(func(schedule, timeZone string, last time.Time) (time.Time, error) {
			spec, err := cronSchedule(schedule, timeZone)
			if err != nil {
				return time.Time{}, err
			}

			cs, err := cron.ParseStandard(spec)
			if err != nil {
				return time.Time{}, errors.Wrap(err, "cannot parse cron schedule")
			}

			return cs.Next(last), nil
		}),
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

// cronSchedule returns the schedule to parse. A time zone is applied as the
// CRON_TZ prefix that robfig/cron understands, so the schedule must not carry
// one of its own.
func cronSchedule(schedule, timeZone string) (string, error) {
	if timeZone == "" {
		return schedule, nil
	}

	if strings.Contains(schedule, "TZ") {
		return "", errors.Errorf("cannot use both time zone %q and a TZ or CRON_TZ prefix in schedule %q", timeZone, schedule)
	}

	if strings.EqualFold(timeZone, "Local") {
		return "", errors.Errorf("time zone %q must be an explicit IANA time zone", timeZone)
	}

	if _, err := time.LoadLocation(timeZone); err != nil {
		return "", errors.Wrapf(err, "cannot load time zone %q", timeZone)
	}

	return "CRON_TZ=" + timeZone + " " + schedule, nil
}
