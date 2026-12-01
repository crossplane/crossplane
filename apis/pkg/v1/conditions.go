/*
Copyright 2020 The Crossplane Authors.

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

package v1

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

// Condition types.
const (
	// TypeInstalled indicates whether a package has been installed.
	TypeInstalled xpv2.ConditionType = "Installed"

	// TypeHealthy indicates whether a package is healthy.
	TypeHealthy xpv2.ConditionType = "Healthy"

	// TypeRevisionHealthy indicates whether a package revision is healthy.
	TypeRevisionHealthy xpv2.ConditionType = "RevisionHealthy"

	// TypeRuntimeHealthy indicates whether a package revision runtime is healthy.
	TypeRuntimeHealthy xpv2.ConditionType = "RuntimeHealthy"

	// TypeRuntimeActive indicates whether a package revision runtime is
	// scaled up. It is false while the runtime is intentionally scaled to
	// zero, awaiting activation of the first ManagedResourceDefinition owned
	// by the revision.
	TypeRuntimeActive xpv2.ConditionType = "RuntimeActive"
)

// Reasons a package is or is not installed.
const (
	ReasonUnpacking          xpv2.ConditionReason = "UnpackingPackage"
	ReasonInactive           xpv2.ConditionReason = "InactivePackageRevision"
	ReasonActive             xpv2.ConditionReason = "ActivePackageRevision"
	ReasonUnhealthy          xpv2.ConditionReason = "UnhealthyPackageRevision"
	ReasonHealthy            xpv2.ConditionReason = "HealthyPackageRevision"
	ReasonUnknownHealth      xpv2.ConditionReason = "UnknownPackageRevisionHealth"
	ReasonActiveRuntime      xpv2.ConditionReason = "ActiveRuntime"
	ReasonAwaitingActivation xpv2.ConditionReason = "AwaitingActivation"
)

// Reasons a package revision's runtime isn't healthy that the LockRevision
// package manager reads to hand a runtime over from one revision to another.
// An external package runtime that wants to take part in a handoff reports
// them too.
const (
	// ReasonRuntimeStandby runtimes have started, but wait to take over
	// from another revision's runtime, for example for a leader election
	// lease. Only a provider with the SafeHandoff capability reports it.
	ReasonRuntimeStandby xpv2.ConditionReason = "Standby"

	// ReasonRuntimeStopped runtimes of inactive revisions have stopped.
	ReasonRuntimeStopped xpv2.ConditionReason = "Stopped"
)

// Unpacking indicates that the package manager is waiting for a package
// revision to be unpacked.
func Unpacking() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeInstalled,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonUnpacking,
	}
}

// Inactive indicates that the package manager is waiting for a package
// revision to be transitioned to an active state.
func Inactive() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeInstalled,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonInactive,
	}
}

// Active indicates that the package manager has installed and activated
// a package revision.
func Active() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeInstalled,
		Status:             corev1.ConditionTrue,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonActive,
	}
}

// Unhealthy indicates that the current revision is unhealthy.
func Unhealthy() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeHealthy,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonUnhealthy,
	}
}

// Healthy indicates that the current revision is healthy.
func Healthy() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeHealthy,
		Status:             corev1.ConditionTrue,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonHealthy,
	}
}

// HealthyAwaitingActivation indicates that the current revision is healthy
// and its runtime is intentionally scaled to zero until the first
// ManagedResourceDefinition owned by the revision becomes Active.
func HealthyAwaitingActivation() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeHealthy,
		Status:             corev1.ConditionTrue,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonAwaitingActivation,
	}
}

// UnknownHealth indicates that the health of the current revision is unknown.
func UnknownHealth() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeHealthy,
		Status:             corev1.ConditionUnknown,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonUnknownHealth,
	}
}

// RevisionUnhealthy indicates that the current package revision is unhealthy.
func RevisionUnhealthy() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRevisionHealthy,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonUnhealthy,
	}
}

// RevisionHealthy indicates that the current package revision is healthy.
func RevisionHealthy() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRevisionHealthy,
		Status:             corev1.ConditionTrue,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonHealthy,
	}
}

// RevisionUnknownHealth indicates that the health of the current package revision is unknown.
func RevisionUnknownHealth() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRevisionHealthy,
		Status:             corev1.ConditionUnknown,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonUnknownHealth,
	}
}

// RuntimeUnhealthy indicates that the current package revision runtime is unhealthy.
func RuntimeUnhealthy() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRuntimeHealthy,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonUnhealthy,
	}
}

// RuntimeHealthy indicates that the current package revision runtime is healthy.
func RuntimeHealthy() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRuntimeHealthy,
		Status:             corev1.ConditionTrue,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonHealthy,
	}
}

// RuntimeActive indicates that the current package revision runtime is
// scaled up.
func RuntimeActive() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRuntimeActive,
		Status:             corev1.ConditionTrue,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonActiveRuntime,
	}
}

// RuntimeAwaitingActivation indicates that the current package revision
// runtime is intentionally scaled to zero until the first
// ManagedResourceDefinition owned by the revision becomes Active. The runtime
// is considered healthy.
func RuntimeAwaitingActivation() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRuntimeActive,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonAwaitingActivation,
	}
}

// RuntimeUnknownHealth indicates that the health of the current package revision runtime is unknown.
func RuntimeUnknownHealth() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRuntimeHealthy,
		Status:             corev1.ConditionUnknown,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonUnknownHealth,
	}
}

// RuntimeStandby indicates that a package revision's runtime has started, and
// waits to take over from another revision's runtime.
func RuntimeStandby() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRuntimeHealthy,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonRuntimeStandby,
	}
}

// RuntimeStopped indicates that an inactive package revision's runtime has
// stopped.
func RuntimeStopped() xpv2.Condition {
	return xpv2.Condition{
		Type:               TypeRuntimeHealthy,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             ReasonRuntimeStopped,
	}
}

// PackageHealth returns the health condition of a Package based on the provided
// PackageRevision. It checks both the revision health and runtime health
// conditions, and returns a healthy condition if both are healthy, an unhealthy
// condition if either is unhealthy or an unknown health condition if the
// health status is not clear.
func PackageHealth(pr PackageRevision) xpv2.Condition {
	revisionHealth := pr.GetCondition(TypeRevisionHealthy)
	runtimeHealth := pr.GetCondition(TypeRuntimeHealthy)

	revisionHealthy := revisionHealth.Status == corev1.ConditionTrue

	runtimeHealthy := runtimeHealth.Status == corev1.ConditionTrue
	if _, hasRuntime := pr.(PackageRevisionWithRuntime); !hasRuntime {
		runtimeHealthy = true
	}

	if !revisionHealthy {
		m := fmt.Sprintf("Package revision health is %q", revisionHealth.Status)
		if revisionHealth.Message != "" {
			m += " with message: " + revisionHealth.Message
		}

		return Unhealthy().WithMessage(m)
	}

	if !runtimeHealthy {
		m := fmt.Sprintf("Package runtime health is %q", runtimeHealth.Status)
		if runtimeHealth.Message != "" {
			m += " with message: " + runtimeHealth.Message
		}
		if runtimeActive := pr.GetCondition(TypeRuntimeActive); runtimeActive.Reason == ReasonAwaitingActivation {
			m += "; runtime is scaled to zero awaiting activation"
		}

		return Unhealthy().WithMessage(m)
	}

	if runtimeActive := pr.GetCondition(TypeRuntimeActive); runtimeActive.Reason == ReasonAwaitingActivation {
		return HealthyAwaitingActivation().WithMessage(runtimeActive.Message)
	}

	return Healthy()
}
