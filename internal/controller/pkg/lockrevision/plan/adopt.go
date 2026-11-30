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
	"cmp"
	"slices"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

// A Running package is one a control plane runs before it uses LockRevisions:
// a package and its active revision.
type Running struct {
	Kind string
	Name string

	// Ref of the package the revision runs.
	Ref string

	// Digest the revision runs, if a package manager recorded it.
	Digest string

	// Revision that runs the package.
	Revision string

	// Controls is true if the revision controls the objects it installs.
	Controls bool
}

// Adopt returns the packages a control plane runs, as a LockRevision would lock
// them. It fetches each package once, by the digest its revision records or
// its reference pins, or else by its tag, to pin its digest and learn its
// dependencies. It skips each package it can't fetch, and returns why.
//
// A package is installed by the package manager if it has the name the package
// manager would derive for it, and another running package depends on it.
// Where two running packages come from the same repository, only the one whose
// revision controls its objects is adopted. Planning reports a conflict for the
// other.
func Adopt(running []Running, reg Registry) ([]v1alpha1.LockedPackage, map[Key]error) {
	running = slices.Clone(running)
	slices.SortFunc(running, func(a, b Running) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})

	type adopted struct {
		Running

		source, version string
		contents        Contents
	}
	var all []adopted
	skipped := map[Key]error{}
	for _, r := range running {
		k := Key{Kind: r.Kind, Name: r.Name}
		src, ver, err := ParseRef(r.Ref)
		if err != nil {
			skipped[k] = errors.Wrapf(err, "%s runs an invalid package", k)
			continue
		}
		ref := r.Ref
		if d := cmp.Or(r.Digest, PinnedDigest(r.Ref)); d != "" {
			ref = Ref(src, d)
		}
		c, err := reg.Get(ref)
		if err != nil {
			skipped[k] = errors.Wrapf(err, "cannot fetch %s", k)
			continue
		}
		all = append(all, adopted{Running: r, source: src, version: ver, contents: c})
	}

	// Keep one package per repository and kind.
	var kept []adopted
	for _, a := range all {
		i := slices.IndexFunc(kept, func(k adopted) bool {
			return k.Kind == a.Kind && Repository(k.source) == Repository(a.source)
		})
		switch {
		case i < 0:
			kept = append(kept, a)
		case a.Controls && !kept[i].Controls:
			kept[i] = a
		}
	}

	dependedOn := map[string]bool{}
	for _, a := range kept {
		for _, d := range a.contents.Dependencies {
			if dep, err := parseDependency(d); err == nil {
				dependedOn[dep.kind+"/"+Repository(dep.source)] = true
			}
		}
	}

	out := make([]v1alpha1.LockedPackage, 0, len(kept))
	for _, a := range kept {
		by := v1alpha1.InstalledByUser
		if a.Name == DerivedName(a.source) && dependedOn[a.Kind+"/"+Repository(a.source)] {
			by = v1alpha1.InstalledByPackageManager
		}
		l := v1alpha1.LockedPackage{
			APIVersion:  APIVersion,
			Kind:        a.Kind,
			Name:        a.Name,
			InstalledBy: by,
			Source:      a.source,
			Version:     a.version,
			Digest:      a.contents.Digest,
			Revision:    a.Revision,
		}
		valid := true
		for _, d := range a.contents.Dependencies {
			dep, err := parseDependency(d)
			if err != nil {
				skipped[Key{Kind: a.Kind, Name: a.Name}] = errors.Wrapf(err, "%s %s has an invalid dependency", a.Kind, a.Name)
				valid = false
				break
			}
			l.Dependencies = append(l.Dependencies, lockedDependency(dep))
		}
		if valid {
			out = append(out, l)
		}
	}
	return out, skipped
}
