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

package plan

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

// rollback returns a plan that returns to the packages of an earlier
// LockRevision, if the supplied changes return roots to how the newest such
// LockRevision installed them. Returning restores the dependencies that
// LockRevision installed, without resolving anything again. It's validated,
// and needs approval, like any other change. If it isn't valid, planning
// resolves the changes instead. That never downgrades a dependency, so it may
// succeed where returning can't.
func (p *planner) rollback(ctx context.Context, base attempt, changing map[Key]bool) (Plan, bool) {
	for _, earlier := range p.in.Earlier {
		if !p.returnsTo(earlier, changing) {
			continue
		}
		out, err := p.returnTo(ctx, base, earlier, changing)
		return out, err == nil
	}
	return Plan{}, false
}

// returnsTo returns true if the supplied changes return roots to an earlier
// set of packages. Every root that changes must change to how the earlier set
// installed it. Every other root, including one whose change planning holds
// back, must have the revision there that it has now. The earlier set must
// have no other roots. Deleting a root isn't returning to the set from before
// someone created it, so at least one root must change.
func (p *planner) returnsTo(earlier []v1alpha1.LockedPackage, changing map[Key]bool) bool {
	byKey := map[Key]v1alpha1.LockedPackage{}
	roots := 0
	for _, l := range earlier {
		byKey[KeyOf(l)] = l
		if l.InstalledBy == v1alpha1.InstalledByUser {
			roots++
		}
	}

	returned := false
	for _, pkg := range p.in.Packages {
		l, ok := byKey[pkg.Key()]
		if pkg.InstalledBy != v1alpha1.InstalledByUser {
			// Returning doesn't undo an edit to the settings of a
			// package the package manager installed.
			if changing[pkg.Key()] || ok && !SameSettings(l.Settings, pkg.Settings) {
				return false
			}
			continue
		}
		roots--
		if !ok {
			return false
		}
		if changing[pkg.Key()] {
			// A root whose pull policy is Always follows its tag, which
			// may have moved since.
			if pkg.Settings.PackagePullPolicy == corev1.PullAlways || !Installs(l, pkg) {
				return false
			}
			returned = true
			continue
		}
		if i, ok := p.installed[pkg.Key()]; !ok || i.Revision != l.Revision {
			return false
		}
	}
	return returned && roots == 0
}

// returnTo returns a plan that returns to an earlier set of packages.
func (p *planner) returnTo(ctx context.Context, base attempt, earlier []v1alpha1.LockedPackage, changing map[Key]bool) (Plan, error) {
	to := slices.Clone(earlier)
	replaced := replacements(p.in.Installed, to)

	// Crossplane may have changed version since the earlier set installed.
	for _, l := range to {
		if i, ok := p.installed[KeyOf(l)]; ok && i.Digest == l.Digest {
			continue
		}
		c, err := p.reg.Get(ctx, Ref(l.Source, l.Digest), l.Settings.PackagePullSecrets...)
		if err != nil {
			return Plan{}, errors.Wrapf(err, "cannot fetch %s %s", l.Kind, l.Name)
		}
		if c.Crossplane == "" || l.Settings.IgnoreCrossplaneConstraints {
			continue
		}
		ok, err := p.xp.InConstraints(c.Crossplane)
		if err != nil || !ok {
			return Plan{}, errors.Errorf("%s %s needs Crossplane %s", l.Kind, l.Name, c.Crossplane)
		}
	}

	if err := fits(p.in.Installed, to, replaced); err != nil {
		return Plan{}, err
	}
	sc, err := p.validate(ctx, p.in.Installed, to, replaced)
	if err != nil {
		return Plan{}, err
	}

	keys := sortedKeys(changing)
	a := attempt{keys: keys, res: result{packages: to, replaced: replaced}, sc: sc}
	cs := changes(p.in.Installed, to, replaced, sc)

	approve := unapprovedBreaking(p.in, base, a, keys)
	for _, pkg := range p.in.Packages {
		approve = approve || changing[pkg.Key()] && pkg.Manual
	}
	if !approve {
		return Plan{Packages: to, Changes: cs}, nil
	}
	return Plan{Packages: slices.Clone(p.in.Installed), Approval: to, ApprovalChanges: markApproval(p.in, cs)}, nil
}

// replacements returns the packages the package manager installed that a set
// of packages replaces, and the packages that replace them. A package replaces
// one the set removes if it's new, of the same kind, and defines every API the
// removed package defines.
func replacements(from, to []v1alpha1.LockedPackage) map[Key]Key {
	before := map[Key]bool{}
	for _, l := range from {
		before[KeyOf(l)] = true
	}
	after := map[Key]bool{}
	for _, l := range to {
		after[KeyOf(l)] = true
	}

	out := map[Key]Key{}
	used := map[Key]bool{}
	for _, old := range from {
		if after[KeyOf(old)] || old.InstalledBy != v1alpha1.InstalledByPackageManager || len(old.APIs) == 0 {
			continue
		}
		for _, candidate := range to {
			if before[KeyOf(candidate)] || used[KeyOf(candidate)] || candidate.Kind != old.Kind || !subset(old.APIs, set(candidate.APIs)) {
				continue
			}
			out[KeyOf(old)] = KeyOf(candidate)
			used[KeyOf(candidate)] = true
			break
		}
	}
	return out
}
