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
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/apis/v2/ops/v1alpha1"
)

// EquateApproxDuration returns a cmp.Option that considers two time.Duration values
// to be equal if they are within the given tolerance of each other. This is useful
// for testing timing-sensitive operations where minor differences in execution time
// can cause test failures.
func EquateApproxDuration(tolerance time.Duration) cmp.Option {
	return cmp.Comparer(func(x, y time.Duration) bool {
		diff := x - y
		if diff < 0 {
			diff = -diff
		}
		return diff <= tolerance
	})
}

// hourlyFrom returns a Scheduler that's due every hour, on the hour relative
// to the supplied base time. Unlike a real cron schedule this lets tests use
// times relative to time.Now() without being sensitive to wall clock time.
func hourlyFrom(base time.Time) SchedulerFn {
	return func(_ string, last time.Time) (time.Time, error) {
		d := last.Sub(base)
		k := d / time.Hour
		if d < 0 && d%time.Hour != 0 {
			k-- // Round toward negative infinity.
		}
		return base.Add((k + 1) * time.Hour), nil
	}
}

func TestLatestScheduleWithinDeadline(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	type args struct {
		s        Scheduler
		schedule string
		now      time.Time
		grace    time.Duration
	}

	cases := map[string]struct {
		reason string
		args   args
		want   time.Time
	}{
		"LatestOfSeveral": {
			reason: "We should return the latest of several schedules that are within their deadline.",
			args: args{
				s:        NewReconciler(nil).schedule,
				schedule: "*/10 * * * *",
				now:      base.Add(35 * time.Minute),
				grace:    time.Hour,
			},
			want: base.Add(30 * time.Minute),
		},
		"DueNow": {
			reason: "A schedule that is due exactly now is within its deadline.",
			args: args{
				s:        NewReconciler(nil).schedule,
				schedule: "0 * * * *",
				now:      base,
				grace:    time.Minute,
			},
			want: base,
		},
		"NoneWithinDeadline": {
			reason: "We should return the zero time if no schedule is within its deadline.",
			args: args{
				s:        NewReconciler(nil).schedule,
				schedule: "0 * * * *",
				now:      base.Add(30 * time.Minute),
				grace:    10 * time.Minute,
			},
			want: time.Time{},
		},
		"NeverDue": {
			reason: "We should return the zero time, not loop forever, if the schedule is never due.",
			args: args{
				s:        NewReconciler(nil).schedule,
				schedule: "0 0 30 2 *", // February 30th.
				now:      base,
				grace:    time.Hour,
			},
			want: time.Time{},
		},
		"SchedulerError": {
			reason: "We should return the zero time if the schedule can't be parsed.",
			args: args{
				s:        NewReconciler(nil).schedule,
				schedule: "not a schedule",
				now:      base,
				grace:    time.Hour,
			},
			want: time.Time{},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := latestScheduleWithinDeadline(tc.args.s, tc.args.schedule, tc.args.now, tc.args.grace)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nlatestScheduleWithinDeadline(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestReconcile(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)

	type params struct {
		client client.Client
		opts   []ReconcilerOption
	}

	type want struct {
		r   reconcile.Result
		err error
	}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"NotFound": {
			reason: "We should return early if the CronOperation was not found.",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "")),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"GetError": {
			reason: "We should return an error if we can't get the CronOperation",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(errors.New("boom")),
				},
			},
			want: want{
				r:   reconcile.Result{},
				err: cmpopts.AnyError,
			},
		},
		"Deleted": {
			reason: "We should return early if the CronOperation was deleted.",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								DeletionTimestamp: new(metav1.Now()),
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"Paused": {
			reason: "We should return early if the CronOperation is paused.",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Annotations: map[string]string{
									"crossplane.io/paused": "true",
								},
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			want: want{
				r: reconcile.Result{},
			},
		},
		"ListOperationsError": {
			reason: "We should return an error if we can't list Operations",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name: "test-cron",
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule: "0 * * * *",
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList:         test.NewMockListFn(errors.New("boom")),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			want: want{
				r:   reconcile.Result{},
				err: cmpopts.AnyError,
			},
		},
		"InvalidSchedule": {
			reason: "We should return an error if the cron schedule is invalid",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name: "test-cron",
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule: "invalid-schedule",
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList:         test.NewMockListFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(errors.New("status update failed")),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, _ time.Time) (time.Time, error) {
						return time.Time{}, errors.New("invalid schedule")
					})),
				},
			},
			want: want{
				r:   reconcile.Result{},
				err: cmpopts.AnyError,
			},
		},
		"TimeZonePassedToScheduler": {
			reason: "We should hand the scheduler the schedule and the time zone",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule: "0 18 * * *",
								TimeZone: new("Europe/Berlin"),
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList:         test.NewMockListFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(schedule, timeZone string, _ time.Time) (time.Time, error) {
						if schedule != "0 18 * * *" || timeZone != "Europe/Berlin" {
							return time.Time{}, errors.Errorf("unexpected schedule %q in time zone %q", schedule, timeZone)
						}
						return future, nil
					})),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: time.Hour},
			},
		},
		"NextScheduledInFuture": {
			reason: "We should requeue when the next scheduled operation is in the future",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule: "0 * * * *",
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList:         test.NewMockListFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, _ time.Time) (time.Time, error) {
						return future, nil
					})),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: time.Hour},
			},
		},
		"MissedDeadline": {
			reason: "We should requeue for future when we missed the deadline",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule:                "0 * * * *",
								StartingDeadlineSeconds: new(int64(60)), // 1 minute deadline
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList:         test.NewMockListFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, last time.Time) (time.Time, error) {
						if last.Before(past) {
							// First call: return a time that's past deadline
							return past.Add(-2 * time.Hour), nil
						}
						// Second call: return future time
						return future, nil
					})),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: time.Hour},
			},
		},
		"MissedDeadlineOfEarliestScheduleOnly": {
			reason: "We should create an Operation for the latest missed schedule if it's within its deadline, even though earlier schedules missed theirs",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name: "test-cron",
								// No Operations were ever created, so the
								// earliest missed schedule is ~4 hours ago.
								CreationTimestamp: metav1.Time{Time: now.Add(-5 * time.Hour)},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule:                "30 * * * *",
								StartingDeadlineSeconds: new(int64(3600)),
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList: test.NewMockListFn(nil),
					MockCreate: test.NewMockCreateFn(nil, func(obj client.Object) error {
						// The latest missed schedule was 30 minutes ago.
						want := fmt.Sprintf("test-cron-%d", now.Add(-30*time.Minute).Unix())
						if got := obj.GetName(); got != want {
							t.Errorf("Expected Operation for latest missed schedule %q, got %q", want, got)
						}
						return nil
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil, func(obj client.Object) error {
						// We only mark the reconcile successful after we
						// create an Operation. Without this check this case
						// would pass even if we created no Operation.
						co := obj.(*v1alpha1.CronOperation)
						if got := co.GetCondition(xpv2.TypeSynced).Reason; got != xpv2.ReasonReconcileSuccess {
							t.Errorf("Expected Synced condition reason %q after creating an Operation, got %q", xpv2.ReasonReconcileSuccess, got)
						}
						return nil
					}),
				},
				opts: []ReconcilerOption{
					WithScheduler(hourlyFrom(now.Add(-30 * time.Minute))),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: 30 * time.Minute},
			},
		},
		"MissedDeadlineOfAllSchedules": {
			reason: "We should requeue for the next schedule without creating an Operation if every missed schedule is past its deadline",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: now.Add(-5 * time.Hour)},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule: "30 * * * *",
								// The latest missed schedule was 30 minutes
								// ago, which is past this deadline.
								StartingDeadlineSeconds: new(int64(600)),
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList: test.NewMockListFn(nil),
					MockCreate: test.NewMockCreateFn(nil, func(obj client.Object) error {
						t.Errorf("Unexpected Operation %q created for a schedule that missed its deadline", obj.GetName())
						return nil
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(hourlyFrom(now.Add(-30 * time.Minute))),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: 30 * time.Minute},
			},
		},
		"ConcurrencyPolicyForbid": {
			reason: "We should requeue for future when concurrency policy forbids and operations are running",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule:          "0 * * * *",
								ConcurrencyPolicy: ptr.To(v1alpha1.ConcurrencyPolicyForbid),
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList: test.NewMockListFn(nil, func(obj client.ObjectList) error {
						list := obj.(*v1alpha1.OperationList)
						// Add a running operation
						list.Items = []v1alpha1.Operation{
							{
								ObjectMeta: metav1.ObjectMeta{
									Name: "running-op",
								},
								Status: v1alpha1.OperationStatus{
									ConditionedStatus: xpv2.ConditionedStatus{
										Conditions: []xpv2.Condition{
											{
												Type:   v1alpha1.TypeSucceeded,
												Status: "Unknown",
												Reason: v1alpha1.ReasonPipelineRunning,
											},
										},
									},
								},
							},
						}
						return nil
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
					MockDelete:       test.NewMockDeleteFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, last time.Time) (time.Time, error) {
						if last.Before(past) {
							// First call: return a time that's due now
							return past.Add(-30 * time.Minute), nil
						}
						// Second call: return future time
						return future, nil
					})),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: time.Hour},
			},
		},
		"ConcurrencyPolicyReplaceDeleteError": {
			reason: "We should return an error if we can't delete running operations for replace policy",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule:          "0 * * * *",
								ConcurrencyPolicy: ptr.To(v1alpha1.ConcurrencyPolicyReplace),
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList: test.NewMockListFn(nil, func(obj client.ObjectList) error {
						list := obj.(*v1alpha1.OperationList)
						// Add a running operation
						list.Items = []v1alpha1.Operation{
							{
								ObjectMeta: metav1.ObjectMeta{
									Name: "running-op",
								},
								Status: v1alpha1.OperationStatus{
									ConditionedStatus: xpv2.ConditionedStatus{
										Conditions: []xpv2.Condition{
											{
												Type:   v1alpha1.TypeSucceeded,
												Status: "Unknown",
												Reason: v1alpha1.ReasonPipelineRunning,
											},
										},
									},
								},
							},
						}
						return nil
					}),
					MockDelete:       test.NewMockDeleteFn(errors.New("boom")),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, _ time.Time) (time.Time, error) {
						// Return a time that's due now
						return past.Add(-30 * time.Minute), nil
					})),
				},
			},
			want: want{
				r:   reconcile.Result{},
				err: cmpopts.AnyError,
			},
		},
		"CreateOperationError": {
			reason: "We should return an error if we can't create the scheduled Operation",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule: "0 * * * *",
								OperationTemplate: v1alpha1.OperationTemplate{
									Spec: v1alpha1.OperationSpec{
										Mode: v1alpha1.OperationModePipeline,
										Pipeline: []v1alpha1.PipelineStep{
											{
												Step: "test-step",
												FunctionRef: &v1alpha1.FunctionReference{
													Name: "test-function",
												},
											},
										},
									},
								},
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList:         test.NewMockListFn(nil),
					MockCreate:       test.NewMockCreateFn(errors.New("boom")),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, _ time.Time) (time.Time, error) {
						// Return a time that's due now
						return past.Add(-30 * time.Minute), nil
					})),
				},
			},
			want: want{
				r:   reconcile.Result{},
				err: cmpopts.AnyError,
			},
		},
		"Success": {
			reason: "We should successfully create an operation and update status",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								UID:               types.UID("test-uid"),
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule: "0 * * * *",
								OperationTemplate: v1alpha1.OperationTemplate{
									Spec: v1alpha1.OperationSpec{
										Mode: v1alpha1.OperationModePipeline,
										Pipeline: []v1alpha1.PipelineStep{
											{
												Step: "test-step",
												FunctionRef: &v1alpha1.FunctionReference{
													Name: "test-function",
												},
											},
										},
									},
								},
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList: test.NewMockListFn(nil),
					MockCreate: test.NewMockCreateFn(nil, func(obj client.Object) error {
						// Verify the created operation has the right properties
						op := obj.(*v1alpha1.Operation)
						if op.Name != "test-cron--2147483648" { // Unix timestamp will be negative due to past time
							t.Errorf("Expected operation name to contain cron name, got: %s", op.Name)
						}
						if op.Labels[v1alpha1.LabelCronOperationName] != "test-cron" {
							t.Errorf("Expected operation to have cron operation label")
						}
						if len(op.OwnerReferences) != 1 || op.OwnerReferences[0].Name != "test-cron" {
							t.Errorf("Expected operation to have owner reference to cron operation")
						}
						return nil
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, last time.Time) (time.Time, error) {
						if last.Before(past) {
							// First call: return a time that's due now
							return past.Add(-30 * time.Minute), nil
						}
						// Second call: return future time
						return future, nil
					})),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: time.Hour},
			},
		},
		"GarbageCollectionError": {
			reason: "We should return an error if we can't garbage collect old operations",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						co := &v1alpha1.CronOperation{
							ObjectMeta: metav1.ObjectMeta{
								Name:              "test-cron",
								CreationTimestamp: metav1.Time{Time: past},
							},
							Spec: v1alpha1.CronOperationSpec{
								Schedule:               "0 * * * *",
								SuccessfulHistoryLimit: new(int32(1)),
								FailedHistoryLimit:     new(int32(1)),
							},
						}
						co.DeepCopyInto(obj.(*v1alpha1.CronOperation))
						return nil
					}),
					MockList: test.NewMockListFn(nil, func(obj client.ObjectList) error {
						list := obj.(*v1alpha1.OperationList)
						// Add old operations that should be garbage collected
						list.Items = []v1alpha1.Operation{
							{
								ObjectMeta: metav1.ObjectMeta{
									Name:              "old-op",
									CreationTimestamp: metav1.Time{Time: past.Add(-2 * time.Hour)},
								},
								Status: v1alpha1.OperationStatus{
									ConditionedStatus: xpv2.ConditionedStatus{
										Conditions: []xpv2.Condition{
											{
												Type:   v1alpha1.TypeSucceeded,
												Status: "True",
												Reason: v1alpha1.ReasonPipelineSuccess,
											},
										},
									},
								},
							},
							{
								ObjectMeta: metav1.ObjectMeta{
									Name:              "newer-op",
									CreationTimestamp: metav1.Time{Time: past.Add(-1 * time.Hour)},
								},
								Status: v1alpha1.OperationStatus{
									ConditionedStatus: xpv2.ConditionedStatus{
										Conditions: []xpv2.Condition{
											{
												Type:   v1alpha1.TypeSucceeded,
												Status: "True",
												Reason: v1alpha1.ReasonPipelineSuccess,
											},
										},
									},
								},
							},
						}
						return nil
					}),
					MockDelete:       test.NewMockDeleteFn(errors.New("boom")),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				opts: []ReconcilerOption{
					WithScheduler(SchedulerFn(func(_, _ string, _ time.Time) (time.Time, error) {
						return future, nil
					})),
				},
			},
			want: want{
				r:   reconcile.Result{},
				err: cmpopts.AnyError,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := NewReconciler(tc.params.client, tc.params.opts...)

			got, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: "test-cron"},
			})

			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.r, got, EquateApproxDuration(1*time.Second)); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got result:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestNewOperation(t *testing.T) {
	scheduled := time.Unix(1609459200, 0) // 2021-01-01 00:00:00 UTC

	type args struct {
		co        *v1alpha1.CronOperation
		scheduled time.Time
	}
	type want struct {
		op *v1alpha1.Operation
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Success": {
			reason: "Should create operation with correct metadata and owner reference",
			args: args{
				co: &v1alpha1.CronOperation{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-cron",
						UID:  types.UID("test-uid"),
					},
					Spec: v1alpha1.CronOperationSpec{
						OperationTemplate: v1alpha1.OperationTemplate{
							ObjectMeta: metav1.ObjectMeta{
								Labels: map[string]string{
									"template": "label",
								},
							},
							Spec: v1alpha1.OperationSpec{
								Mode: v1alpha1.OperationModePipeline,
								Pipeline: []v1alpha1.PipelineStep{
									{
										Step: "test-step",
										FunctionRef: &v1alpha1.FunctionReference{
											Name: "test-function",
										},
									},
								},
							},
						},
					},
				},
				scheduled: scheduled,
			},
			want: want{
				op: &v1alpha1.Operation{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-cron-1609459200",
						Labels: map[string]string{
							"template":                      "label",
							v1alpha1.LabelCronOperationName: "test-cron",
						},
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion:         "ops.crossplane.io/v1alpha1",
								Kind:               "CronOperation",
								Name:               "test-cron",
								UID:                types.UID("test-uid"),
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							},
						},
					},
					Spec: v1alpha1.OperationSpec{
						Mode: v1alpha1.OperationModePipeline,
						Pipeline: []v1alpha1.PipelineStep{
							{
								Step: "test-step",
								FunctionRef: &v1alpha1.FunctionReference{
									Name: "test-function",
								},
							},
						},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := NewOperation(tc.args.co, tc.args.scheduled)
			if diff := cmp.Diff(tc.want.op, got); diff != "" {
				t.Errorf("\n%s\nNewOperation(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestCronSchedule(t *testing.T) {
	type args struct {
		schedule string
		timeZone string
	}
	type want struct {
		schedule string
		err      error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoTimeZone": {
			reason: "Without a time zone the schedule is used as is",
			args:   args{schedule: "0 18 * * *"},
			want:   want{schedule: "0 18 * * *"},
		},
		"TimeZoneApplied": {
			reason: "A time zone becomes the CRON_TZ prefix",
			args:   args{schedule: "0 18 * * *", timeZone: "Europe/Berlin"},
			want:   want{schedule: "CRON_TZ=Europe/Berlin 0 18 * * *"},
		},
		"PrefixConflict": {
			reason: "A schedule that already carries a time zone prefix cannot be combined with timeZone",
			args:   args{schedule: "CRON_TZ=UTC 0 18 * * *", timeZone: "Europe/Berlin"},
			want:   want{err: cmpopts.AnyError},
		},
		"LocalTimeZone": {
			reason: "Local is not an explicit time zone",
			args:   args{schedule: "0 18 * * *", timeZone: "local"},
			want:   want{err: cmpopts.AnyError},
		},
		"UnknownTimeZone": {
			reason: "A time zone that cannot be loaded is rejected",
			args:   args{schedule: "0 18 * * *", timeZone: "Mars/Olympus_Mons"},
			want:   want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := cronSchedule(tc.args.schedule, tc.args.timeZone)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ncronSchedule(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.schedule, got); diff != "" {
				t.Errorf("\n%s\ncronSchedule(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDefaultSchedulerHonoursTimeZone(t *testing.T) {
	// 18:00 in Berlin on a January day is 17:00 UTC.
	last := time.Date(2026, time.January, 15, 0, 0, 0, 0, time.UTC)
	want := time.Date(2026, time.January, 15, 17, 0, 0, 0, time.UTC)

	got, err := NewReconciler(nil).schedule.Next("0 18 * * *", "Europe/Berlin", last)
	if err != nil {
		t.Fatalf("Next(...): %v", err)
	}

	if !got.Equal(want) {
		t.Errorf("Next(...): want %s, got %s", want, got)
	}
}
