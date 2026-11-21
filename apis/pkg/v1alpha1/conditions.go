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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

// TypeActive LockRevisions are the one the control plane runs. Its reason says
// where the LockRevision is in its lifecycle.
const TypeActive xpv2.ConditionType = "Active"

// Reasons a LockRevision is or isn't active.
const (
	ReasonAwaitingApproval xpv2.ConditionReason = "AwaitingApproval"
	ReasonPending          xpv2.ConditionReason = "Pending"
	ReasonActivating       xpv2.ConditionReason = "Activating"
	ReasonCommitted        xpv2.ConditionReason = "Committed"
	ReasonDegraded         xpv2.ConditionReason = "Degraded"
	ReasonFailed           xpv2.ConditionReason = "Failed"
	ReasonSuperseded       xpv2.ConditionReason = "Superseded"
)

// AwaitingApproval LockRevisions need a user to set spec.desiredState to
// Active before they activate.
func AwaitingApproval() xpv2.Condition {
	return xpv2.Condition{Type: TypeActive, Status: corev1.ConditionFalse, Reason: ReasonAwaitingApproval, LastTransitionTime: metav1.Now()}
}

// Pending LockRevisions wait for another LockRevision to finish activating.
func Pending() xpv2.Condition {
	return xpv2.Condition{Type: TypeActive, Status: corev1.ConditionFalse, Reason: ReasonPending, LastTransitionTime: metav1.Now()}
}

// Activating LockRevisions are partway through activation.
func Activating() xpv2.Condition {
	return xpv2.Condition{Type: TypeActive, Status: corev1.ConditionFalse, Reason: ReasonActivating, LastTransitionTime: metav1.Now()}
}

// Committed LockRevisions are active.
func Committed() xpv2.Condition {
	return xpv2.Condition{Type: TypeActive, Status: corev1.ConditionTrue, Reason: ReasonCommitted, LastTransitionTime: metav1.Now()}
}

// Degraded LockRevisions are active, but a package they changed failed to
// become ready after the point they could roll back.
func Degraded() xpv2.Condition {
	return xpv2.Condition{Type: TypeActive, Status: corev1.ConditionTrue, Reason: ReasonDegraded, LastTransitionTime: metav1.Now()}
}

// Failed LockRevisions were aborted. The package manager restored the
// LockRevision that was active before them.
func Failed() xpv2.Condition {
	return xpv2.Condition{Type: TypeActive, Status: corev1.ConditionFalse, Reason: ReasonFailed, LastTransitionTime: metav1.Now()}
}

// Superseded LockRevisions were active, until a newer one committed.
func Superseded() xpv2.Condition {
	return xpv2.Condition{Type: TypeActive, Status: corev1.ConditionFalse, Reason: ReasonSuperseded, LastTransitionTime: metav1.Now()}
}

// Reasons a package revision's runtime is or isn't healthy, beyond those the
// v1 API defines. The LockRevision package manager reads them to hand a
// runtime over from one revision to another. An external package runtime
// that wants to take part in a handoff reports them too.
const (
	// ReasonRuntimeStandby runtimes have started, but wait to take over
	// from another revision's runtime, for example for a leader election
	// lease. Only a provider with the SafeHandoff capability reports it.
	ReasonRuntimeStandby xpv2.ConditionReason = "Standby"

	// ReasonRuntimeStopped runtimes of inactive revisions have stopped.
	ReasonRuntimeStopped xpv2.ConditionReason = "Stopped"
)

// Reasons a package isn't installed, beyond those the v1 API defines.
const (
	// ReasonConflict packages can't install because planning held their
	// change back.
	ReasonConflict xpv2.ConditionReason = "Conflict"

	// ReasonPackageAwaitingApproval packages wait for a user to approve the
	// LockRevision that changes them.
	ReasonPackageAwaitingApproval xpv2.ConditionReason = "AwaitingApproval"

	// ReasonActivationFailed packages were held back because a LockRevision
	// that changed them failed to activate.
	ReasonActivationFailed xpv2.ConditionReason = "ActivationFailed"
)

// RuntimeStandby indicates a runtime has started, and waits to take over.
func RuntimeStandby() xpv2.Condition {
	return xpv2.Condition{Type: "RuntimeHealthy", Status: corev1.ConditionFalse, Reason: ReasonRuntimeStandby, LastTransitionTime: metav1.Now()}
}

// RuntimeStopped indicates an inactive revision's runtime has stopped.
func RuntimeStopped() xpv2.Condition {
	return xpv2.Condition{Type: "RuntimeHealthy", Status: corev1.ConditionFalse, Reason: ReasonRuntimeStopped, LastTransitionTime: metav1.Now()}
}
