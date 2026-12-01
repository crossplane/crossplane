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

// Package history answers questions about a control plane's LockRevisions:
// which is active, which is activating, and which activates next.
//
// A LockRevision's lifecycle is recorded in its spec and status:
//
//   - The package manager creates it with spec.desiredState Active, or
//     Inactive if it needs approval. A user approves it by setting Active.
//   - It hasn't started until activation sets status.phase. Until then its
//     Active condition is AwaitingApproval or Pending.
//   - It's activating while it has a phase and its Active condition's reason
//     is Activating.
//   - It ends Committed or Degraded, both of which are active, or Failed. The
//     newest active LockRevision is the active one. Committing a newer one
//     makes it Superseded.
package history

import (
	"cmp"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// IsAdopted returns true if a LockRevision locks packages the control plane
// already ran.
func IsAdopted(lr *v1alpha1.LockRevision) bool {
	return lr.Spec.Origin == v1alpha1.LockRevisionAdopted
}

// Contracting returns the LockRevision that's contracting the schemas it
// changed, or nil if none is. The next LockRevision doesn't activate until it
// finishes.
func Contracting(all []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	for i := range all {
		if all[i].Status.Phase == v1alpha1.PhaseContract {
			return &all[i]
		}
	}
	return nil
}

// Active returns the active LockRevision: the newest one that committed, or
// that rolled forward degraded. It returns nil if none has.
func Active(all []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	var out *v1alpha1.LockRevision
	for i := range all {
		lr := &all[i]
		if lr.GetCondition(v1alpha1.TypeActive).Status != corev1.ConditionTrue {
			continue
		}
		if out == nil || lr.Spec.Revision > out.Spec.Revision {
			out = lr
		}
	}
	return out
}

// Activating returns the LockRevision that's activating, or nil if none is.
func Activating(all []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	for i := range all {
		if IsActivating(&all[i]) {
			return &all[i]
		}
	}
	return nil
}

// IsActivating returns true if a LockRevision has started activating, and has
// neither committed nor failed.
func IsActivating(lr *v1alpha1.LockRevision) bool {
	return lr.Status.Phase != "" && lr.GetCondition(v1alpha1.TypeActive).Reason == v1alpha1.ReasonActivating
}

// IsFailed returns true if a LockRevision was aborted.
func IsFailed(lr *v1alpha1.LockRevision) bool {
	return lr.GetCondition(v1alpha1.TypeActive).Reason == v1alpha1.ReasonFailed
}

// IsStarted returns true if a LockRevision ever started activating.
func IsStarted(lr *v1alpha1.LockRevision) bool {
	return lr.Status.Phase != ""
}

// Next returns the LockRevision that activates next: the oldest approved one
// that's newer than the active one, builds on it, and hasn't started. It
// returns nil if none is waiting.
//
// A LockRevision whose base isn't the active one never activates. Its base
// either hasn't activated yet, or failed. Activating it on top of a failed
// base would make the change that failed again.
func Next(all []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	active := Active(all)
	base := ""
	if active != nil {
		base = active.GetName()
	}
	var out *v1alpha1.LockRevision
	for i := range all {
		lr := &all[i]
		if IsStarted(lr) || lr.Spec.DesiredState != v1alpha1.LockRevisionActive || lr.GetDeletionTimestamp() != nil || lr.Spec.Base != base {
			continue
		}
		if active != nil && lr.Spec.Revision <= active.Spec.Revision {
			continue
		}
		if out == nil || lr.Spec.Revision < out.Spec.Revision {
			out = lr
		}
	}
	return out
}

// Newest returns the LockRevisions sorted from newest to oldest.
func Newest(all []v1alpha1.LockRevision) []v1alpha1.LockRevision {
	out := slices.Clone(all)
	slices.SortFunc(out, func(a, b v1alpha1.LockRevision) int { return cmp.Compare(b.Spec.Revision, a.Spec.Revision) })
	return out
}

// MaxRevision returns the highest revision number of any LockRevision.
func MaxRevision(all []v1alpha1.LockRevision) int64 {
	var out int64
	for _, lr := range all {
		out = max(out, lr.Spec.Revision)
	}
	return out
}

// Name returns the name of the LockRevision with the supplied revision number.
// Two package managers that plan from the same LockRevisions, for example
// because one reads a stale cache, can't both create the next one.
func Name(revision int64) string {
	return fmt.Sprintf("lock-%d", revision)
}

// Packages returns a LockRevision's packages, by kind and name.
func Packages(lr *v1alpha1.LockRevision) map[plan.Key]v1alpha1.LockedPackage {
	out := map[plan.Key]v1alpha1.LockedPackage{}
	if lr == nil {
		return out
	}
	for _, p := range lr.Spec.Packages {
		out[plan.KeyOf(p)] = p
	}
	return out
}
