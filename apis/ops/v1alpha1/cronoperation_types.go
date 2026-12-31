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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

// LabelCronOperationName is the label Crossplane adds to Operations to
// represent the CronOperation that created them.
const LabelCronOperationName = "ops.crossplane.io/cronoperation"

// CronOperationSpec specifies the desired state of a CronOperation.
// +kubebuilder:validation:XValidation:rule="!has(self.timeZone) || !self.schedule.contains('TZ')",message="cannot use both timeZone and a TZ or CRON_TZ prefix in schedule"
type CronOperationSpec struct {
	// Schedule is the cron schedule for the operation.
	Schedule string `json:"schedule"`

	// TimeZone is the name of the IANA time zone the schedule is evaluated
	// in, for example Europe/Berlin. When unset the schedule is evaluated in
	// the time zone of the Crossplane pod, which is usually UTC. The schedule
	// must not carry a TZ or CRON_TZ prefix when a time zone is set.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self.lowerAscii() != 'local'",message="timeZone must be an explicit IANA time zone"
	TimeZone *string `json:"timeZone,omitempty"`

	// StartingDeadlineSeconds is the deadline in seconds for starting the
	// operation if it misses its scheduled time for any reason.
	// +optional
	// +kubebuilder:validation:Minimum=0
	StartingDeadlineSeconds *int64 `json:"startingDeadlineSeconds,omitempty"`

	// ConcurrencyPolicy specifies how to treat concurrent executions of an
	// operation.
	// +optional
	// +kubebuilder:default=Allow
	// +kubebuilder:validation:Enum=Allow;Forbid;Replace
	ConcurrencyPolicy *ConcurrencyPolicy `json:"concurrencyPolicy,omitempty"`

	// SuccessfulHistoryLimit is the number of successful Operations to retain.
	// +optional
	// +kubebuilder:default=3
	// +kubebuilder:validation:Minimum=0
	SuccessfulHistoryLimit *int32 `json:"successfulHistoryLimit,omitempty"`

	// FailedHistoryLimit is the number of failed Operations to retain.
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	FailedHistoryLimit *int32 `json:"failedHistoryLimit,omitempty"`

	// OperationTemplate is the template for the Operation to be created.
	OperationTemplate OperationTemplate `json:"operationTemplate"`
}

// CronOperationStatus represents the observed state of a CronOperation.
type CronOperationStatus struct {
	xpv2.ConditionedStatus `json:",inline"`

	// RunningOperationRefs is a list of currently running Operations.
	// +optional
	RunningOperationRefs []RunningOperationRef `json:"runningOperationRefs,omitempty"`

	// LastScheduleTime is the last time the CronOperation was scheduled.
	// +optional
	LastScheduleTime *metav1.Time `json:"lastScheduleTime,omitempty"`

	// LastSuccessfulTime is the last time the CronOperation was successfully
	// completed.
	// +optional
	LastSuccessfulTime *metav1.Time `json:"lastSuccessfulTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +genclient

// A CronOperation creates Operations on a cron schedule.
//
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="SCHEDULE",type="string",JSONPath=".spec.schedule"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="SCHEDULING",type="string",JSONPath=".status.conditions[?(@.type=='Scheduling')].status"
// +kubebuilder:printcolumn:name="LAST SCHEDULE",type="date",JSONPath=".status.lastScheduleTime"
// +kubebuilder:printcolumn:name="LAST SUCCESS",type="date",JSONPath=".status.lastSuccessfulTime"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:resource:scope=Cluster,categories=crossplane,shortName=cronops
type CronOperation struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CronOperationSpec   `json:"spec,omitempty"`
	Status CronOperationStatus `json:"status,omitempty"`
}

// SetConditions delegates to Status.SetConditions.
// Implements Conditioned.SetConditions.
func (co *CronOperation) SetConditions(cs ...xpv2.Condition) {
	co.Status.SetConditions(cs...)
}

// GetCondition delegates to Status.GetCondition.
// Implements Conditioned.GetCondition.
func (co *CronOperation) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return co.Status.GetCondition(ct)
}

// +kubebuilder:object:root=true

// CronOperationList contains a list of CronOperations.
type CronOperationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []CronOperation `json:"items"`
}
