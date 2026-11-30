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
	"context"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
)

// collect deletes LockRevisions and PackageRevisions nothing needs.
//
// The package manager keeps the ten most recent LockRevisions, plus any that
// failed and still hold a root back. It never deletes a PackageRevision a
// retained LockRevision references. Beyond those, each package keeps as many
// inactive revisions as its revisionHistoryLimit says.
func (r *Reconciler) collect(ctx context.Context, s *snapshot) error {
	kept, err := r.collectLockRevisions(ctx, s)
	if err != nil {
		return err
	}

	referenced := map[string]bool{}
	for _, lr := range s.lrs {
		if !kept[lr.GetName()] {
			continue
		}
		for _, p := range lr.Spec.Packages {
			referenced[p.Kind+"/"+p.Revision] = true
		}
	}

	for _, p := range s.packages {
		if err := r.collectRevisions(ctx, s, p, referenced); err != nil {
			return err
		}
	}
	return nil
}

// collectLockRevisions deletes the LockRevisions nothing needs, and returns
// the names of those it keeps.
func (r *Reconciler) collectLockRevisions(ctx context.Context, s *snapshot) (map[string]bool, error) {
	active := history.Active(s.lrs)
	kept := map[string]bool{}
	n := 0
	for _, lr := range history.Newest(s.lrs) {
		keep := active != nil && lr.GetName() == active.GetName() ||
			history.IsActivating(&lr) || !history.IsStarted(&lr) ||
			history.IsFailed(&lr) && len(failedRoots(&lr)) > 0
		if !keep && n < retained {
			n++
			keep = true
		}
		if keep {
			kept[lr.GetName()] = true
			continue
		}
		if err := r.client.Delete(ctx, &lr); client.IgnoreNotFound(err) != nil {
			return nil, errors.Wrapf(err, "cannot delete LockRevision %s", lr.GetName())
		}
	}
	return kept, nil
}

// collectRevisions deletes a package's inactive revisions beyond its
// revisionHistoryLimit, except those a retained LockRevision references.
func (r *Reconciler) collectRevisions(ctx context.Context, s *snapshot, p v1.Package, referenced map[string]bool) error {
	limit := ptr.Deref(p.GetPackageSpec().RevisionHistoryLimit, 1)
	if limit == 0 {
		// Zero keeps every revision.
		return nil
	}
	var candidates []v1.PackageRevision
	for _, rev := range s.revisions {
		if revisionKind(rev) != kindOf(p) || !metav1.IsControlledBy(rev, p) {
			continue
		}
		if referenced[kindOf(p)+"/"+rev.GetName()] || rev.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
			continue
		}
		candidates = append(candidates, rev)
	}
	slices.SortFunc(candidates, func(a, b v1.PackageRevision) int {
		return cmp.Compare(b.GetPackageRevisionSpec().Revision, a.GetPackageRevisionSpec().Revision)
	})
	for i, rev := range candidates {
		if int64(i) < limit {
			continue
		}
		if err := r.client.Delete(ctx, rev); client.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete revision %s", rev.GetName())
		}
	}
	return nil
}
