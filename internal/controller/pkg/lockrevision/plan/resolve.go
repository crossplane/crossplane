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
	"maps"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"k8s.io/utils/ptr"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

// A node is a package in a resolution.
type node struct {
	key         Key
	installedBy v1alpha1.InstalledBy
	source      string
	version     string
	settings    Settings
	contents    Contents

	// constraints on this package, by the package that declares them.
	constraints map[Key]string

	// deps are this package's resolved dependencies.
	deps []v1alpha1.LockedDependency

	// replaced is the package this one replaces, if any.
	replaced Key

	// revision overrides the revision name derived from the package's
	// digest and settings. A root that isn't changing keeps its installed
	// revision.
	revision string

	// installed is the package as the active LockRevision installs it, if
	// it does. A dependency never moves below its installed version.
	installed *v1alpha1.LockedPackage

	// existing packages are installed, or are roots. A dependency that
	// isn't installed yet is removed if nothing depends on it.
	existing bool
}

// unchanged returns true if the package is at its installed digest.
func (n *node) unchanged() bool {
	return n.installed != nil && n.installed.Digest == n.contents.Digest
}

func (n *node) user() bool { return n.installedBy == v1alpha1.InstalledByUser }

// A resolution of a set of packages.
type resolution struct {
	in    Input
	nodes map[Key]*node

	// queue of packages whose dependencies need resolving.
	queue []Key
}

// A dependency as a package's metadata declares it.
type dependency struct {
	kind        string
	source      string
	constraints string
	declared    pkgmetav1.Dependency
}

func parseDependency(d pkgmetav1.Dependency) (dependency, error) {
	out := dependency{constraints: d.Version, declared: d}
	switch {
	case d.APIVersion != nil && d.Kind != nil && d.Package != nil:
		out.kind, out.source = *d.Kind, *d.Package
	case d.Provider != nil:
		out.kind, out.source = KindProvider, *d.Provider
	case d.Configuration != nil:
		out.kind, out.source = KindConfiguration, *d.Configuration
	case d.Function != nil:
		out.kind, out.source = KindFunction, *d.Function
	default:
		return dependency{}, errors.New("a dependency must specify an apiVersion, kind, and package, or a provider, configuration, or function")
	}
	// A dependency's package may include a tag, which we ignore.
	if src, _, err := ParseRef(out.source); err == nil {
		out.source = src
	}
	return out, nil
}

// A result of resolving a set of packages.
type result struct {
	packages []v1alpha1.LockedPackage

	// replaced packages, and the packages that replace them.
	replaced map[Key]Key
}

// resolve the packages the control plane should run if it accepts the
// supplied changed roots.
func resolve(in Input, accepted []Key) (result, error) {
	r := &resolution{in: in, nodes: map[Key]*node{}}

	installed := map[Key]v1alpha1.LockedPackage{}
	for _, p := range in.Installed {
		installed[KeyOf(p)] = p
	}
	accept := map[Key]bool{}
	for _, k := range accepted {
		accept[k] = true
	}

	pkgs := slices.Clone(in.Packages)
	slices.SortFunc(pkgs, func(a, b Package) int { return compareKeys(a.Key(), b.Key()) })

	for _, p := range pkgs {
		l, isInstalled := installed[p.Key()]
		st, ok, err := start(p, l, isInstalled, accept[p.Key()])
		if err != nil {
			return result{}, err
		}
		if !ok {
			// A new or changed root we're not accepting.
			continue
		}
		c, err := in.Registry.Get(st.ref)
		if err != nil {
			return result{}, errors.Wrapf(err, "cannot fetch %s %s", p.Kind, p.Name)
		}
		if c.Kind != p.Kind {
			return result{}, errors.Errorf("%s installs %s, which is a %s package", p.Key(), st.ref, c.Kind)
		}
		n := &node{
			key:         p.Key(),
			installedBy: p.InstalledBy,
			settings:    p.Settings,
			source:      st.source,
			version:     st.version,
			revision:    st.revision,
			contents:    c,
			constraints: map[Key]string{},
			existing:    isInstalled || p.InstalledBy == v1alpha1.InstalledByUser,
		}
		if isInstalled {
			n.installed = &l
		}
		// A root that isn't changing keeps its installed settings, which
		// its spec may no longer match.
		if s, ok := in.InstalledSettings[p.Key()]; ok && st.revision != "" {
			n.settings = s
		}
		r.nodes[n.key] = n
		r.queue = append(r.queue, n.key)
	}

	for len(r.queue) > 0 {
		k := r.queue[0]
		r.queue = r.queue[1:]
		n, ok := r.nodes[k]
		if !ok {
			// Replaced or orphaned.
			continue
		}
		if err := r.expand(n); err != nil {
			return result{}, err
		}
	}

	r.prune()

	if err := r.check(); err != nil {
		return result{}, err
	}

	return r.result(), nil
}

// result returns the packages a resolution locks.
func (r *resolution) result() result {
	out := result{packages: make([]v1alpha1.LockedPackage, 0, len(r.nodes)), replaced: map[Key]Key{}}
	for _, n := range r.nodes {
		if n.replaced != (Key{}) {
			out.replaced[n.replaced] = n.key
		}
		rev := n.revision
		if s, ok := r.in.InstalledSettings[n.key]; rev == "" && ok && n.unchanged() && sameSettings(n.key.Name, n.contents.Digest, s, n.settings) {
			// A package that isn't changing keeps its installed
			// revision, even if the package manager adopted it under
			// another name.
			rev = n.installed.Revision
		}
		if rev == "" {
			rev = RevisionName(n.key.Name, n.contents.Digest, n.settings)
		}
		out.packages = append(out.packages, v1alpha1.LockedPackage{
			APIVersion:   APIVersion,
			Kind:         n.key.Kind,
			Name:         n.key.Name,
			InstalledBy:  n.installedBy,
			Source:       n.source,
			Version:      n.version,
			Digest:       n.contents.Digest,
			Revision:     rev,
			Dependencies: n.deps,
		})
	}
	slices.SortFunc(out.packages, func(a, b v1alpha1.LockedPackage) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// Where a package starts a resolution.
type starting struct {
	source   string
	version  string
	ref      string
	revision string
}

// start returns where a package starts a resolution, or false if the
// resolution doesn't include it.
func start(p Package, l v1alpha1.LockedPackage, installed, accepted bool) (starting, bool, error) {
	switch {
	case p.InstalledBy == v1alpha1.InstalledByUser && accepted:
		src, ver, err := ParseRef(p.Ref)
		if err != nil {
			return starting{}, false, err
		}
		st := starting{source: src, version: ver, ref: p.Ref}
		switch {
		case PinnedDigest(p.Ref) != "":
			st.ref = Ref(src, PinnedDigest(p.Ref))
		case installed && l.Source == src && l.Version == ver && !p.Refresh:
			// Nothing resolves a tag again unless its pull policy says to.
			st.ref = Ref(src, l.Digest)
		}
		return st, true, nil
	case installed:
		// Unchanged roots, held back roots, and dependencies start at the
		// version they're installed at. A dependency may move up later.
		st := starting{source: l.Source, version: l.Version, ref: Ref(l.Source, l.Digest)}
		if p.InstalledBy == v1alpha1.InstalledByUser {
			// A root keeps its installed revision, whose settings may
			// differ from its spec's if it's held back.
			st.revision = l.Revision
		}
		return st, true, nil
	case p.InstalledBy == v1alpha1.InstalledByPackageManager:
		// A dependency the package manager created, that isn't installed
		// yet.
		src, ver, err := ParseRef(p.Ref)
		if err != nil {
			return starting{}, false, err
		}
		return starting{source: src, version: ver, ref: p.Ref}, true, nil
	default:
		return starting{}, false, nil
	}
}

// expand resolves a package's dependencies.
func (r *resolution) expand(n *node) error {
	// Forget what this package declared at another version, and anything
	// new that only it needed.
	previous := n.deps
	r.forget(n.key)
	n.deps = nil
	defer r.orphan(previous)

	if n.settings.SkipDependencyResolution {
		for _, d := range n.contents.Dependencies {
			dep, err := parseDependency(d)
			if err != nil {
				return errors.Wrapf(err, "%s has an invalid dependency", n.key)
			}
			n.deps = append(n.deps, lockedDependency(dep))
		}
		return nil
	}

	for _, d := range n.contents.Dependencies {
		dep, err := parseDependency(d)
		if err != nil {
			return errors.Wrapf(err, "%s has an invalid dependency", n.key)
		}
		ld, err := r.satisfy(n, dep)
		if err != nil {
			return err
		}
		n.deps = append(n.deps, ld)
	}
	return nil
}

func lockedDependency(dep dependency) v1alpha1.LockedDependency {
	ld := v1alpha1.LockedDependency{Package: dep.source, Constraints: dep.constraints}
	switch {
	case dep.declared.APIVersion != nil && dep.declared.Kind != nil:
		ld.APIVersion = dep.declared.APIVersion
		ld.Kind = dep.declared.Kind
	default:
		ld.Type = new(dep.kind)
	}
	return ld
}

// satisfy finds or installs the package that satisfies a dependency.
func (r *resolution) satisfy(from *node, dep dependency) (v1alpha1.LockedDependency, error) {
	ld := lockedDependency(dep)

	if dep.kind == KindFunction {
		return r.satisfyFunction(from, dep, ld)
	}

	var same []*node
	for _, n := range r.sortedNodes() {
		if n.key.Kind == dep.kind && Repository(n.source) == Repository(dep.source) {
			same = append(same, n)
		}
	}
	switch len(same) {
	case 0:
	case 1:
		return r.link(ld, same[0], from, dep)
	default:
		return ld, errors.Errorf("dependency %s is satisfied by more than one package: %s and %s", dep.source, same[0].key, same[1].key)
	}

	// An unchanged package keeps a dependency matched by API, as long as
	// the package that matched still does. There's no need to fetch the
	// dependency again to learn its APIs.
	if from.unchanged() {
		for _, d := range from.installed.Dependencies {
			if d.Package != dep.source || d.Constraints != dep.constraints || d.MatchedBy != v1alpha1.MatchedByAPI {
				continue
			}
			if _, ok := r.nodes[Key{Kind: dep.kind, Name: d.SatisfiedBy}]; ok {
				ld.SatisfiedBy, ld.MatchedBy, ld.ConstraintCheck = d.SatisfiedBy, v1alpha1.MatchedByAPI, v1alpha1.ConstraintUnchecked
				return ld, nil
			}
		}
	}

	// Nothing from the dependency's repository is installed. Find what we'd
	// install, to learn which APIs it defines.
	version, c, err := r.fetch(dep)
	if err != nil {
		return ld, err
	}

	if n := r.replaceable(dep, c.APIs); n != nil {
		return r.link(ld, r.replace(n, dep, version, c), from, dep)
	}

	n, err := r.matchAPIs(dep, c.APIs)
	if err != nil {
		return ld, err
	}
	if n != nil {
		ld.SatisfiedBy, ld.MatchedBy, ld.ConstraintCheck = n.key.Name, v1alpha1.MatchedByAPI, v1alpha1.ConstraintUnchecked
		return ld, nil
	}

	return r.link(ld, r.add(dep, version, c), from, dep)
}

// link a dependency to the package from its repository that satisfies it.
func (r *resolution) link(ld v1alpha1.LockedDependency, n, from *node, dep dependency) (v1alpha1.LockedDependency, error) {
	check, err := r.constrain(n, from.key, dep.constraints)
	if err != nil {
		return ld, err
	}
	ld.SatisfiedBy, ld.MatchedBy, ld.ConstraintCheck = n.key.Name, v1alpha1.MatchedByRepository, check
	return ld, nil
}

// fetch the version of a dependency the package manager would install.
func (r *resolution) fetch(dep dependency) (string, Contents, error) {
	version, err := r.newVersion(choice{source: dep.source, constraints: []string{dep.constraints}})
	if err != nil {
		return "", Contents{}, errors.Wrapf(err, "cannot resolve dependency %s (%s)", dep.source, dep.constraints)
	}
	c, err := r.in.Registry.Get(Ref(dep.source, version))
	if err != nil {
		return "", Contents{}, errors.Wrapf(err, "cannot fetch dependency %s at %s", dep.source, version)
	}
	if c.Kind != dep.kind {
		return "", Contents{}, errors.Errorf("dependency %s is a %s, but %s is a %s package", dep.source, dep.kind, Ref(dep.source, version), c.Kind)
	}
	return version, c, nil
}

// replaceable returns a package the package manager installed, from another
// repository, whose APIs the dependency defines and whose repository nothing
// else depends on. The dependency replaces it.
func (r *resolution) replaceable(dep dependency, apis []string) *node {
	if len(apis) == 0 {
		return nil
	}
	defines := set(apis)
	for _, n := range r.sortedNodes() {
		if n.key.Kind != dep.kind || n.user() || len(n.contents.APIs) == 0 {
			continue
		}
		if subset(n.contents.APIs, defines) && !r.depended(Repository(n.source), n.key) {
			return n
		}
	}
	return nil
}

// replace a package with a dependency. The dependency inherits the replaced
// package's settings.
func (r *resolution) replace(old *node, dep dependency, version string, c Contents) *node {
	nu := r.add(dep, version, c)
	nu.settings = old.settings
	nu.replaced = old.key
	delete(r.nodes, old.key)

	// Anything that matched the replaced package by API must resolve its
	// dependencies again.
	for _, o := range r.nodes {
		for _, d := range o.deps {
			if d.SatisfiedBy == old.key.Name && dependencyKind(d) == old.key.Kind {
				r.queue = append(r.queue, o.key)
			}
		}
	}
	return nu
}

// matchAPIs returns a package from another repository that defines every API
// the dependency defines. It returns an error if a package defines only some
// of them.
func (r *resolution) matchAPIs(dep dependency, apis []string) (*node, error) {
	if len(apis) == 0 {
		return nil, nil
	}
	for _, n := range r.sortedNodes() {
		if n.key.Kind == dep.kind && subset(apis, set(n.contents.APIs)) {
			return n, nil
		}
	}
	for _, n := range r.sortedNodes() {
		if overlap := intersect(apis, set(n.contents.APIs)); len(overlap) > 0 {
			return nil, errors.Errorf("dependency %s (%s) defines %s, which %s from %s also defines, but %s doesn't define every API the dependency does", dep.source, dep.constraints, overlap[0], n.key, n.source, n.key)
		}
	}
	return nil, nil
}

// satisfyFunction satisfies a dependency on a function. Compositions refer to
// functions by name, so only a Function with the derived name from the
// dependency's repository satisfies it.
func (r *resolution) satisfyFunction(from *node, dep dependency, ld v1alpha1.LockedDependency) (v1alpha1.LockedDependency, error) {
	if n, ok := r.nodes[Key{Kind: KindFunction, Name: DerivedName(dep.source)}]; ok {
		if Repository(n.source) != Repository(dep.source) {
			return ld, errors.Errorf("dependency %s (%s) needs Function %s, which installs %s", dep.source, dep.constraints, n.key.Name, n.source)
		}
		return r.link(ld, n, from, dep)
	}
	version, c, err := r.fetch(dep)
	if err != nil {
		return ld, err
	}
	return r.link(ld, r.add(dep, version, c), from, dep)
}

// add a package to satisfy a dependency.
func (r *resolution) add(dep dependency, version string, c Contents) *node {
	name := DerivedName(dep.source)
	if dep.kind != KindFunction && r.taken(Key{Kind: dep.kind, Name: name}, dep.source) {
		name = HashedName(dep.source)
	}
	n := &node{
		key:         Key{Kind: dep.kind, Name: name},
		installedBy: v1alpha1.InstalledByPackageManager,
		source:      dep.source,
		version:     version,
		contents:    c,
		settings:    defaultSettings(dep.kind),
		constraints: map[Key]string{},
	}
	r.nodes[n.key] = n
	r.queue = append(r.queue, n.key)
	return n
}

// taken returns true if a package from another repository has the name.
func (r *resolution) taken(k Key, source string) bool {
	if n, ok := r.nodes[k]; ok {
		return Repository(n.source) != Repository(source)
	}
	// A package with the name that isn't in the resolution, such as a held
	// back root, still owns its name.
	return slices.ContainsFunc(r.in.Packages, func(p Package) bool { return p.Key() == k })
}

func defaultSettings(kind string) Settings {
	s := Settings{PullPolicy: "IfNotPresent"}
	if kind != KindConfiguration {
		s.RuntimeConfig = "default"
	}
	return s
}

// depended returns true if a package other than the supplied one depends on
// the repository.
func (r *resolution) depended(repo string, except Key) bool {
	for _, n := range r.nodes {
		if n.key == except {
			continue
		}
		for _, d := range n.contents.Dependencies {
			dep, err := parseDependency(d)
			if err != nil {
				continue
			}
			if Repository(dep.source) == repo {
				return true
			}
		}
	}
	return false
}

// constrain records a constraint on a package, and moves the package to a
// version that satisfies it if the package manager installed it.
func (r *resolution) constrain(n *node, from Key, constraint string) (v1alpha1.ConstraintCheck, error) {
	n.constraints[from] = constraint

	if n.user() {
		ok, check, err := satisfies(n, constraint)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", errors.Errorf("dependency %s (%s) conflicts with user-installed %s at %s. Change %s to a version that satisfies it", n.source, constraint, n.key, n.version, n.key)
		}
		return check, nil
	}

	cs := slices.Collect(maps.Values(n.constraints))
	slices.Sort(cs)
	version, err := r.newVersion(choice{source: n.source, constraints: cs, current: n.version, installed: n.installed})
	if err != nil {
		return "", errors.Wrapf(err, "cannot resolve dependency %s", n.source)
	}
	if version != n.version {
		c, err := r.in.Registry.Get(Ref(n.source, version))
		if err != nil {
			return "", errors.Wrapf(err, "cannot fetch dependency %s at %s", n.source, version)
		}
		n.version, n.contents = version, c
		r.queue = append(r.queue, n.key)
	}
	_, check, err := satisfies(n, constraint)
	return check, err
}

// satisfies returns true if a package satisfies a constraint, and whether the
// package manager could check it.
func satisfies(n *node, constraint string) (bool, v1alpha1.ConstraintCheck, error) {
	if IsDigest(constraint) {
		return n.contents.Digest == constraint, v1alpha1.ConstraintSatisfied, nil
	}
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return false, "", errors.Wrapf(err, "invalid version constraint %q", constraint)
	}
	if IsDigest(n.version) {
		// A package installed by digest alone has no version to check.
		return true, v1alpha1.ConstraintUnchecked, nil
	}
	v, err := semver.NewVersion(n.version)
	if err != nil {
		// A tag that isn't a semantic version satisfies no constraint.
		return false, v1alpha1.ConstraintSatisfied, nil //nolint:nilerr // Not satisfying a constraint isn't an error.
	}
	return c.Check(v), v1alpha1.ConstraintSatisfied, nil
}

// A choice of a dependency's version.
type choice struct {
	source      string
	constraints []string

	// current is the version the resolution has chosen so far, if any.
	current string

	// installed is the dependency as it's installed, if it is.
	installed *v1alpha1.LockedPackage
}

// newVersion chooses the version of a dependency the package manager installs.
// A dependency keeps the version it has while the constraints allow. An
// installed dependency then moves to the lowest newer version that satisfies
// every constraint, and never to an older one. A new dependency gets the
// newest version that satisfies every constraint.
func (r *resolution) newVersion(ch choice) (string, error) {
	digests := map[string]bool{}
	var semvers []*semver.Constraints
	for _, c := range ch.constraints {
		if IsDigest(c) {
			digests[c] = true
			continue
		}
		sc, err := semver.NewConstraint(c)
		if err != nil {
			return "", errors.Wrapf(err, "invalid version constraint %q", c)
		}
		semvers = append(semvers, sc)
	}

	switch len(digests) {
	case 0:
	case 1:
		// Only the pinned digest satisfies a dependency pinned to a digest.
		// It satisfies version constraints without a check.
		d := slices.Collect(maps.Keys(digests))[0]
		if ch.installed == nil {
			return d, nil
		}
		if ch.installed.Digest == d {
			return ch.installed.Version, nil
		}
		// A digest has no version, so the package manager can't tell
		// whether moving to it would be a downgrade.
		return "", errors.Errorf("a dependent pins it to %s, but it's installed at %s, and the package manager doesn't move an installed dependency to a digest", d, ch.installed.Version)
	default:
		return "", errors.Errorf("dependents pin it to different digests: %s", strings.Join(slices.Sorted(maps.Keys(digests)), ", "))
	}

	if ch.current != "" && IsDigest(ch.current) {
		return ch.current, nil
	}

	ok := func(v *semver.Version) bool {
		for _, c := range semvers {
			if !c.Check(v) {
				return false
			}
		}
		return true
	}

	if ch.current != "" {
		if v, err := semver.NewVersion(ch.current); err == nil && ok(v) {
			return ch.current, nil
		}
	}

	tags, err := r.in.Registry.Versions(ch.source)
	if err != nil {
		return "", errors.Wrapf(err, "cannot list versions of %s", ch.source)
	}
	vs := slices.DeleteFunc(Versions(tags), func(v *semver.Version) bool { return !ok(v) })
	if len(vs) == 0 {
		return "", errors.Errorf("no version satisfies %s", strings.Join(ch.constraints, ", "))
	}

	var floor *semver.Version
	if ch.installed != nil {
		floor, _ = semver.NewVersion(ch.installed.Version)
	}
	if floor == nil {
		return vs[len(vs)-1].Original(), nil
	}
	for _, v := range vs {
		if v.GreaterThan(floor) {
			return v.Original(), nil
		}
	}
	return "", errors.Errorf("only versions older than the installed %s satisfy %s, and the package manager doesn't downgrade dependencies", ch.installed.Version, strings.Join(ch.constraints, ", "))
}

// Versions returns the tags that are complete semantic versions, sorted from
// oldest to newest. An incomplete version like v1 may not point to v1.0.0.
func Versions(tags []string) []*semver.Version {
	var vs []*semver.Version
	for _, t := range tags {
		v, err := semver.NewVersion(t)
		if err != nil || v.String() != strings.TrimPrefix(v.Original(), "v") {
			continue
		}
		vs = append(vs, v)
	}
	slices.SortFunc(vs, func(a, b *semver.Version) int { return a.Compare(b) })
	return vs
}

// forget the constraints a package declared.
func (r *resolution) forget(k Key) {
	for _, o := range r.nodes {
		delete(o.constraints, k)
	}
}

// depended returns the packages something depends on.
func (r *resolution) dependedOn() map[Key]bool {
	out := map[Key]bool{}
	for _, n := range r.nodes {
		for _, d := range n.deps {
			if d.SatisfiedBy != "" {
				out[Key{Kind: dependencyKind(d), Name: d.SatisfiedBy}] = true
			}
		}
	}
	return out
}

// orphan removes new packages that a dependent no longer needs, and the
// constraints they declared.
func (r *resolution) orphan(deps []v1alpha1.LockedDependency) {
	used := r.dependedOn()
	for _, d := range deps {
		k := Key{Kind: dependencyKind(d), Name: d.SatisfiedBy}
		n, ok := r.nodes[k]
		if !ok || n.existing || used[k] {
			continue
		}
		delete(r.nodes, k)
		r.forget(k)
		r.orphan(n.deps)
	}
}

// prune removes new packages nothing depends on.
func (r *resolution) prune() {
	for {
		used := r.dependedOn()
		removed := false
		for k, n := range r.nodes {
			if !n.existing && n.replaced == (Key{}) && !used[k] {
				delete(r.nodes, k)
				r.forget(k)
				removed = true
			}
		}
		if !removed {
			return
		}
	}
}

// check the resolved packages are compatible with each other and with
// Crossplane.
func (r *resolution) check() error {
	nodes := r.sortedNodes()

	// Only one package may define each API.
	definedBy := map[string]*node{}
	for _, n := range nodes {
		for _, api := range n.contents.APIs {
			if o, ok := definedBy[api]; ok {
				return errors.Errorf("%s and %s both define %s", o.key, n.key, api)
			}
			definedBy[api] = n
		}
	}

	for _, n := range nodes {
		if n.contents.Crossplane == "" || n.settings.IgnoreCrossplaneConstraints {
			continue
		}
		ok, err := r.in.Crossplane.InConstraints(n.contents.Crossplane)
		if err != nil {
			return errors.Wrapf(err, "%s has an invalid Crossplane version constraint", n.key)
		}
		if !ok {
			return errors.Errorf("%s needs Crossplane %s", n.key, n.contents.Crossplane)
		}
	}

	// Constraints may have moved a dependency past a version an earlier
	// dependent accepted.
	for _, n := range nodes {
		for i, d := range n.deps {
			if d.MatchedBy != v1alpha1.MatchedByRepository {
				continue
			}
			s, ok := r.nodes[Key{Kind: dependencyKind(d), Name: d.SatisfiedBy}]
			if !ok {
				continue
			}
			sat, check, err := satisfies(s, d.Constraints)
			if err != nil {
				return err
			}
			if !sat {
				return errors.Errorf("%s needs %s (%s), but other packages need it at %s", n.key, s.key, d.Constraints, s.version)
			}
			n.deps[i].ConstraintCheck = check
		}
	}

	return r.cycles(nodes)
}

func dependencyKind(d v1alpha1.LockedDependency) string {
	if d.Kind != nil {
		return *d.Kind
	}
	return ptr.Deref(d.Type, "")
}

// cycles returns an error if packages depend on each other in a cycle.
func (r *resolution) cycles(nodes []*node) error {
	const (
		unvisited = iota
		visiting
		visited
	)
	state := map[Key]int{}
	var path []Key

	var visit func(n *node) error
	visit = func(n *node) error {
		switch state[n.key] {
		case visiting:
			i := slices.Index(path, n.key)
			names := make([]string, 0, len(path)-i+1)
			for _, k := range path[i:] {
				names = append(names, k.String())
			}
			return errors.Errorf("packages depend on each other in a cycle: %s", strings.Join(append(names, n.key.String()), " -> "))
		case visited:
			return nil
		}
		state[n.key] = visiting
		path = append(path, n.key)
		for _, d := range n.deps {
			if d.SatisfiedBy == "" {
				continue
			}
			s, ok := r.nodes[Key{Kind: dependencyKind(d), Name: d.SatisfiedBy}]
			if !ok {
				continue
			}
			if err := visit(s); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		state[n.key] = visited
		return nil
	}

	for _, n := range nodes {
		if err := visit(n); err != nil {
			return err
		}
	}
	return nil
}

func (r *resolution) sortedNodes() []*node {
	out := slices.Collect(maps.Values(r.nodes))
	slices.SortFunc(out, func(a, b *node) int { return compareKeys(a.key, b.key) })
	return out
}

func set(s []string) map[string]bool {
	m := make(map[string]bool, len(s))
	for _, v := range s {
		m[v] = true
	}
	return m
}

func subset(s []string, of map[string]bool) bool {
	for _, v := range s {
		if !of[v] {
			return false
		}
	}
	return true
}

func intersect(s []string, with map[string]bool) []string {
	var out []string
	for _, v := range s {
		if with[v] {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}
