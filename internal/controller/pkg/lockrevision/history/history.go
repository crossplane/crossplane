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
package history

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// AnnotationAdopted marks a LockRevision the package manager created to lock
// the packages a control plane already ran. Its revisions ran before it
// activated, so activation can't abort it.
const AnnotationAdopted = "pkg.crossplane.io/adopted"

// IsAdopted returns true if a LockRevision locks packages the control plane
// already ran.
func IsAdopted(lr *v1alpha1.LockRevision) bool {
	return lr.GetAnnotations()[AnnotationAdopted] == "true"
}

// Contracting returns the LockRevision that's contracting the schemas it
// changed, or nil if none is. The next LockRevision doesn't activate until it
// finishes.
func Contracting(lrs []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	for i := range lrs {
		if lrs[i].Status.Phase == v1alpha1.PhaseContract {
			return &lrs[i]
		}
	}
	return nil
}

// Active returns the active LockRevision: the newest one that committed, or
// that rolled forward degraded. It returns nil if none has.
func Active(lrs []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	var out *v1alpha1.LockRevision
	for i := range lrs {
		lr := &lrs[i]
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
func Activating(lrs []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	for i := range lrs {
		if IsActivating(&lrs[i]) {
			return &lrs[i]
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
// that's newer than the active one and hasn't started. It returns nil if none
// is waiting.
func Next(lrs []v1alpha1.LockRevision) *v1alpha1.LockRevision {
	active := Active(lrs)
	var out *v1alpha1.LockRevision
	for i := range lrs {
		lr := &lrs[i]
		if IsStarted(lr) || lr.Spec.DesiredState != v1alpha1.LockRevisionActive || lr.GetDeletionTimestamp() != nil {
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
func Newest(lrs []v1alpha1.LockRevision) []v1alpha1.LockRevision {
	out := slices.Clone(lrs)
	slices.SortFunc(out, func(a, b v1alpha1.LockRevision) int { return cmp.Compare(b.Spec.Revision, a.Spec.Revision) })
	return out
}

// MaxRevision returns the highest revision number of any LockRevision.
func MaxRevision(lrs []v1alpha1.LockRevision) int64 {
	var out int64
	for _, lr := range lrs {
		out = max(out, lr.Spec.Revision)
	}
	return out
}

// Name returns the name of the LockRevision that installs the supplied
// packages. LockRevisions that install the same packages have the same name,
// so returning to an earlier set of packages reuses its LockRevision.
func Name(pkgs []v1alpha1.LockedPackage) string {
	if pkgs == nil {
		pkgs = []v1alpha1.LockedPackage{}
	}
	b, _ := json.Marshal(pkgs) //nolint:errchkjson // Can't fail; the type is plain data.
	h := sha256.Sum256(b)
	return "lock-" + hex.EncodeToString(h[:])[:12]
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
