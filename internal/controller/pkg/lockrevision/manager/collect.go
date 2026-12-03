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

package manager

import (
	"cmp"
	"slices"

	"k8s.io/utils/ptr"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// Retained is how many LockRevisions the package manager keeps, not counting
// the active one, one that's activating or hasn't started, or a failed one
// that holds back a change.
const Retained = 10

// Garbage returns the LockRevisions and package revisions nothing needs.
//
// The package manager keeps the active LockRevision, any that's activating or
// hasn't started, any that failed and holds back a change, and the ten newest
// others. It never deletes a package revision a LockRevision it keeps locks,
// or an active one. Beyond those, each package keeps as many inactive
// revisions as its revisionHistoryLimit says.
func Garbage(cp *ControlPlane, holding map[string]bool) ([]v1alpha1.LockRevision, []v1.PackageRevision) {
	var unneeded []v1alpha1.LockRevision
	locked := map[string]bool{}
	kept := 0
	needed := map[string]bool{}
	for _, lr := range Needed(cp.LockRevisions) {
		needed[lr.GetName()] = true
	}
	for _, lr := range history.Newest(cp.LockRevisions) {
		keep := needed[lr.GetName()] || holding[lr.GetName()]
		if !keep && kept < Retained {
			kept++
			keep = true
		}
		if !keep {
			unneeded = append(unneeded, lr)
			continue
		}
		for _, l := range lr.Spec.Packages {
			locked[l.Kind+"/"+l.Revision] = true
		}
	}

	var revs []v1.PackageRevision
	for _, p := range cp.Packages {
		limit := ptr.Deref(p.GetPackageSpec().RevisionHistoryLimit, 1)
		if limit == 0 {
			// Zero keeps every revision.
			continue
		}
		var inactive []v1.PackageRevision
		for _, rev := range cp.RevisionsOf(p) {
			if locked[plan.KindOf(p)+"/"+rev.GetName()] || rev.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
				continue
			}
			inactive = append(inactive, rev)
		}
		slices.SortFunc(inactive, func(a, b v1.PackageRevision) int {
			return cmp.Compare(b.GetPackageRevisionSpec().Revision, a.GetPackageRevisionSpec().Revision)
		})
		if int64(len(inactive)) > limit {
			revs = append(revs, inactive[limit:]...)
		}
	}
	return unneeded, revs
}
