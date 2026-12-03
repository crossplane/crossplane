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
	"context"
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
	settings    v1alpha1.PackageSettings
	contents    Contents

	// fetched is true if the resolution fetched the package, because it's
	// new or moves to another digest. Otherwise its contents are what the
	// active LockRevision records, and the resolution doesn't check what
	// it already checked when it installed the package.
	fetched bool

	// constraints on this package, by the package that declares them.
	constraints map[Key]string

	// deps are this package's resolved dependencies.
	deps []v1alpha1.LockedDependency

	// replaced is the package this one replaces, if any.
	replaced Key

	// revision is the package's installed revision, which it keeps as long
	// as its digest and settings don't change. A revision the package
	// manager adopted doesn't have the name planning would derive.
	revision string

	// installed is the package as the active LockRevision installs it, if
	// it does. A dependency never moves below its installed version.
	installed *v1alpha1.LockedPackage

	// existing packages are installed, or are roots. A package that isn't
	// is removed if nothing depends on it.
	existing bool

	// versions the resolution moved the package to.
	versions map[string]bool
}

func (n *node) user() bool { return n.installedBy == v1alpha1.InstalledByUser }

// A resolution of a set of packages.
type resolution struct {
	p     *planner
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

// LockDependency returns a dependency as a LockRevision records it, before
// anything satisfies it.
func LockDependency(d pkgmetav1.Dependency) (v1alpha1.LockedDependency, error) {
	dep, err := parseDependency(d)
	if err != nil {
		return v1alpha1.LockedDependency{}, err
	}
	return lockedDependency(dep), nil
}

// Link each unresolved dependency of a set of packages to the package in the
// set that satisfies it, as planning would, without installing or replacing
// any package. A dependency is satisfied by the package of its kind from its
// repository, if that package's version meets its constraints. A Function must
// also have the name the package manager derives for it. If nothing of its
// kind comes from its repository, Link fetches the version planning would
// install, with the pull secrets of the control plane's packages from the
// dependency's source, and links a dependency other than a Function to a
// package of its kind that defines every API that version does. Link leaves a
// dependency it can't satisfy unresolved, including one it can't fetch, and
// planning leaves it so until the package that declares it changes.
//
// Only adoption links packages.
//
// TODO(negz): Delete with the old package manager.
func Link(ctx context.Context, reg Registry, cp []Package, pkgs []v1alpha1.LockedPackage) []v1alpha1.LockedPackage {
	r := &resolution{p: &planner{reg: memoize(reg), in: Input{Packages: cp}}, nodes: map[Key]*node{}}
	for _, l := range pkgs {
		r.nodes[KeyOf(l)] = recorded(l)
	}
	out := slices.Clone(pkgs)
	for i := range out {
		if out[i].Settings.SkipDependencyResolution {
			continue
		}
		out[i].Dependencies = slices.Clone(out[i].Dependencies)
		for j, d := range out[i].Dependencies {
			if d.SatisfiedBy == "" {
				out[i].Dependencies[j] = r.linked(ctx, d)
			}
		}
	}
	return out
}

// linked returns a dependency linked to the package that satisfies it, if one
// does.
func (r *resolution) linked(ctx context.Context, d v1alpha1.LockedDependency) v1alpha1.LockedDependency {
	dep, err := parseDependency(declared(d))
	if err != nil {
		return d
	}
	for _, n := range r.sortedNodes() {
		if n.key.Kind != dep.kind || Repository(n.source) != Repository(dep.source) || dep.kind == KindFunction && n.key.Name != DerivedName(dep.source) {
			continue
		}
		if ok, check, err := satisfies(n, dep.constraints); err == nil && ok {
			d.SatisfiedBy, d.MatchedBy, d.ConstraintCheck = n.key.Name, v1alpha1.MatchedByRepository, check
		}
		return d
	}
	if dep.kind == KindFunction {
		// Compositions refer to functions by name.
		return d
	}
	_, c, err := r.fetch(ctx, dep)
	if err != nil {
		return d
	}
	if n, err := r.matchAPIs(dep, c.APIs); err == nil && n != nil {
		d.SatisfiedBy, d.MatchedBy, d.ConstraintCheck = n.key.Name, v1alpha1.MatchedByAPI, v1alpha1.ConstraintUnchecked
	}
	return d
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

// declared returns a recorded dependency as the package's metadata declared
// it.
func declared(d v1alpha1.LockedDependency) pkgmetav1.Dependency {
	out := pkgmetav1.Dependency{Version: d.Constraints}
	switch ptr.Deref(d.Type, "") {
	case KindProvider:
		out.Provider = new(d.Package)
	case KindConfiguration:
		out.Configuration = new(d.Package)
	case KindFunction:
		out.Function = new(d.Package)
	default:
		out.APIVersion, out.Kind, out.Package = d.APIVersion, d.Kind, new(d.Package)
	}
	return out
}

// A result of resolving a set of packages.
type result struct {
	packages []v1alpha1.LockedPackage

	// replaced packages, and the packages that replace them.
	replaced map[Key]Key
}

// unchanged returns the installed packages as the active LockRevision records
// them, less those someone deleted. It fetches nothing, so it can't fail.
func unchanged(p *planner) result {
	r := installedResolution(p)
	r.prune()
	return r.result()
}

// installedResolution returns a resolution of the installed packages, as the
// active LockRevision records them. Planning doesn't fetch or check them
// again, so one that's since become unfetchable, or whose Crossplane
// constraint no longer fits, only holds back changes that need it to change.
func installedResolution(p *planner) *resolution {
	r := &resolution{p: p, nodes: map[Key]*node{}}
	for _, l := range p.in.Installed {
		pkg, exists := p.packages[KeyOf(l)]
		if !exists && l.InstalledBy == v1alpha1.InstalledByUser {
			// Someone deleted a root. A package that depended on it
			// keeps its record until it changes.
			continue
		}
		n := recorded(l)
		if exists {
			n.installedBy = pkg.InstalledBy
		}
		// Someone deleted a package the package manager installed. It
		// stays only if something depends on it.
		n.existing = exists
		r.nodes[n.key] = n
	}
	return r
}

// resolve the packages the control plane should run if it accepts the
// supplied changes.
func resolve(ctx context.Context, p *planner, accepted map[Key]bool) (result, error) {
	r := installedResolution(p)
	for _, l := range p.in.Installed {
		n, ok := r.nodes[KeyOf(l)]
		if !ok || !n.existing || !accepted[n.key] {
			continue
		}
		if err := r.change(ctx, n, p.packages[n.key]); err != nil {
			return result{}, err
		}
	}

	for _, k := range sortedKeys(p.packages) {
		pkg := p.packages[k]
		if _, ok := r.nodes[k]; ok || !accepted[k] || pkg.InstalledBy != v1alpha1.InstalledByUser {
			continue
		}
		if err := r.root(ctx, pkg); err != nil {
			return result{}, err
		}
	}

	// Packages that aren't changing declare their constraints again, so a
	// change can't move a dependency past them. Planning doesn't resolve
	// their dependencies again, even one nothing satisfies, because
	// adoption couldn't link it or someone deleted what satisfied it. That
	// would change packages no root asked to change. A package's
	// dependencies resolve again when it changes.
	for _, n := range r.sortedNodes() {
		if slices.Contains(r.queue, n.key) || n.settings.SkipDependencyResolution {
			continue
		}
		for _, d := range n.deps {
			if t, ok := r.nodes[SatisfiedBy(d)]; ok && d.SatisfiedBy != "" && d.MatchedBy == v1alpha1.MatchedByRepository {
				t.constraints[n.key] = d.Constraints
			}
		}
	}

	for len(r.queue) > 0 {
		// Each package moves through finitely many versions, but there may
		// be many. Stop when the caller stops waiting.
		if err := ctx.Err(); err != nil {
			return result{}, errors.Wrap(err, "cannot resolve dependencies")
		}
		k := r.queue[0]
		r.queue = r.queue[1:]
		n, ok := r.nodes[k]
		if !ok {
			// Replaced or orphaned.
			continue
		}
		if err := r.expand(ctx, n); err != nil {
			return result{}, err
		}
	}

	r.prune()

	if err := r.check(); err != nil {
		return result{}, err
	}

	return r.result(), nil
}

// recorded returns a node for a package as a LockRevision records it.
func recorded(l v1alpha1.LockedPackage) *node {
	c := Contents{Digest: l.Digest, Kind: l.Kind, APIs: l.APIs}
	for _, d := range l.Dependencies {
		c.Dependencies = append(c.Dependencies, declared(d))
	}
	return &node{
		key:         KeyOf(l),
		installedBy: l.InstalledBy,
		source:      l.Source,
		version:     l.Version,
		settings:    l.Settings,
		contents:    c,
		constraints: map[Key]string{},
		deps:        slices.Clone(l.Dependencies),
		revision:    l.Revision,
		installed:   &l,
		existing:    true,
		versions:    map[string]bool{l.Version: true},
	}
}

// root adds a new root, at its spec.
func (r *resolution) root(ctx context.Context, pkg Package) error {
	src, ver, err := ParseRef(pkg.Ref)
	if err != nil {
		return err
	}
	ref := pkg.Ref
	if d := PinnedDigest(pkg.Ref); d != "" {
		ref = Ref(src, d)
	}
	c, err := r.get(ctx, pkg.Key(), ref, pkg.Settings.PackagePullSecrets)
	if err != nil {
		return err
	}
	r.nodes[pkg.Key()] = &node{key: pkg.Key(), installedBy: pkg.InstalledBy, source: src, version: ver, settings: pkg.Settings, contents: c, fetched: true, constraints: map[Key]string{}, existing: true, versions: map[string]bool{ver: true}}
	r.queue = append(r.queue, pkg.Key())
	return nil
}

// change an installed package to its spec. A root may move to another
// version. Any package may change its settings. Planning fetches and checks
// every package it changes, even one whose digest stays the same: its new
// settings may stop ignoring its Crossplane constraint.
func (r *resolution) change(ctx context.Context, n *node, pkg Package) error {
	n.settings = pkg.Settings
	n.revision = ""
	r.queue = append(r.queue, n.key)
	ref := Ref(n.source, n.installed.Digest)
	if pkg.InstalledBy == v1alpha1.InstalledByUser {
		src, ver, err := ParseRef(pkg.Ref)
		if err != nil {
			return err
		}
		ref = Ref(src, n.installed.Digest)
		switch {
		case PinnedDigest(pkg.Ref) != "":
			ref = Ref(src, PinnedDigest(pkg.Ref))
		case src != n.installed.Source || ver != n.installed.Version:
			ref = pkg.Ref
		default:
			// Nothing resolves a tag again unless its pull policy says
			// to. A settings edit doesn't wait for a tag planning can't
			// resolve.
			if t, ok := r.p.tag(pkg); ok {
				if _, err := r.p.reg.Get(ctx, t, pkg.Settings.PackagePullSecrets...); err == nil || SameSettings(n.installed.Settings, pkg.Settings) {
					ref = t
				}
			}
		}
		n.source, n.version = src, ver
	}
	c, err := r.get(ctx, n.key, ref, pkg.Settings.PackagePullSecrets)
	if err != nil {
		return err
	}
	n.contents, n.fetched = c, true
	return nil
}

// get the contents of a package, and check it's the kind of package it
// should be.
func (r *resolution) get(ctx context.Context, k Key, ref string, secrets []string) (Contents, error) {
	c, err := r.p.reg.Get(ctx, ref, secrets...)
	if err != nil {
		return Contents{}, errors.Wrapf(err, "cannot fetch %s", k)
	}
	if c.Kind != k.Kind {
		return Contents{}, errors.Errorf("%s installs %s, which is a %s package", k, ref, c.Kind)
	}
	return c, nil
}

// result returns the packages a resolution locks.
func (r *resolution) result() result {
	out := result{packages: make([]v1alpha1.LockedPackage, 0, len(r.nodes)), replaced: map[Key]Key{}}
	for _, n := range r.nodes {
		if n.replaced != (Key{}) {
			out.replaced[n.replaced] = n.key
		}
		rev := n.revision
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
			Settings:     n.settings,
			APIs:         n.contents.APIs,
			Dependencies: n.deps,
		})
	}
	slices.SortFunc(out.packages, func(a, b v1alpha1.LockedPackage) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// expand resolves a package's dependencies.
func (r *resolution) expand(ctx context.Context, n *node) error {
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
		ld, err := r.satisfy(ctx, n, dep)
		if err != nil {
			return err
		}
		n.deps = append(n.deps, ld)
	}
	return nil
}

// satisfy finds or installs the package that satisfies a dependency.
func (r *resolution) satisfy(ctx context.Context, from *node, dep dependency) (v1alpha1.LockedDependency, error) {
	ld := lockedDependency(dep)

	if dep.kind == KindFunction {
		return r.satisfyFunction(ctx, from, dep, ld)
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
		return r.link(ctx, ld, same[0], from, dep)
	default:
		return ld, errors.Errorf("dependency %s is satisfied by more than one package: %s and %s", dep.source, same[0].key, same[1].key)
	}

	// A package keeps a dependency matched by API, as long as the package
	// that matched still does. There's no need to fetch the dependency
	// again to learn its APIs.
	if from.installed != nil {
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
	version, c, err := r.fetch(ctx, dep)
	if err != nil {
		return ld, err
	}

	if n := r.replaceable(dep, c.APIs); n != nil {
		return r.link(ctx, ld, r.replace(n, dep, version, c), from, dep)
	}

	n, err := r.matchAPIs(dep, c.APIs)
	if err != nil {
		return ld, err
	}
	if n != nil {
		ld.SatisfiedBy, ld.MatchedBy, ld.ConstraintCheck = n.key.Name, v1alpha1.MatchedByAPI, v1alpha1.ConstraintUnchecked
		return ld, nil
	}

	return r.link(ctx, ld, r.add(dep, version, c), from, dep)
}

// link a dependency to the package from its repository that satisfies it.
func (r *resolution) link(ctx context.Context, ld v1alpha1.LockedDependency, n, from *node, dep dependency) (v1alpha1.LockedDependency, error) {
	check, err := r.constrain(ctx, n, from.key, dep.constraints)
	if err != nil {
		return ld, err
	}
	ld.SatisfiedBy, ld.MatchedBy, ld.ConstraintCheck = n.key.Name, v1alpha1.MatchedByRepository, check
	return ld, nil
}

// fetch the version of a dependency the package manager would install.
func (r *resolution) fetch(ctx context.Context, dep dependency) (string, Contents, error) {
	version, err := r.newVersion(ctx, choice{source: dep.source, constraints: []string{dep.constraints}})
	if err != nil {
		return "", Contents{}, errors.Wrapf(err, "cannot resolve dependency %s (%s)", dep.source, dep.constraints)
	}
	c, err := r.p.reg.Get(ctx, Ref(dep.source, version), r.secrets(dep.source)...)
	if err != nil {
		return "", Contents{}, errors.Wrapf(err, "cannot fetch dependency %s at %s", dep.source, version)
	}
	if c.Kind != dep.kind {
		return "", Contents{}, errors.Errorf("dependency %s is a %s, but %s is a %s package", dep.source, dep.kind, Ref(dep.source, version), c.Kind)
	}
	return version, c, nil
}

// secrets returns the pull secrets of the packages installed from a source.
// A dependency the package manager hasn't installed yet uses them.
func (r *resolution) secrets(source string) []string {
	var out []string
	for _, pkg := range r.p.in.Packages {
		if src, _, err := ParseRef(pkg.Ref); err == nil && src == source {
			out = append(out, pkg.Settings.PackagePullSecrets...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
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
	n := r.add(dep, version, c)
	n.settings = old.settings
	n.replaced = old.key
	delete(r.nodes, old.key)

	// Anything that matched the replaced package by API must resolve its
	// dependencies again.
	for _, o := range r.sortedNodes() {
		for _, d := range o.deps {
			if SatisfiedBy(d) == old.key {
				r.queue = append(r.queue, o.key)
			}
		}
	}
	return n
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
func (r *resolution) satisfyFunction(ctx context.Context, from *node, dep dependency, ld v1alpha1.LockedDependency) (v1alpha1.LockedDependency, error) {
	if n, ok := r.nodes[Key{Kind: KindFunction, Name: DerivedName(dep.source)}]; ok {
		if Repository(n.source) != Repository(dep.source) {
			return ld, errors.Errorf("dependency %s (%s) needs Function %s, which installs %s", dep.source, dep.constraints, n.key.Name, n.source)
		}
		return r.link(ctx, ld, n, from, dep)
	}
	version, c, err := r.fetch(ctx, dep)
	if err != nil {
		return ld, err
	}
	return r.link(ctx, ld, r.add(dep, version, c), from, dep)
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
		fetched:     true,
		settings:    DefaultSettings(dep.kind),
		constraints: map[Key]string{},
		versions:    map[string]bool{version: true},
	}
	// A dependency that takes over a package keeps the package's settings,
	// which someone may have set, as they may for any package the package
	// manager installs.
	if pkg, ok := r.leftover(n.key); ok {
		n.settings = pkg.Settings
	}
	r.nodes[n.key] = n
	r.queue = append(r.queue, n.key)
	return n
}

// taken returns true if a package from another repository has the name. A
// package from the same repository that isn't in the resolution is one the
// package manager created for a LockRevision that never activated, and the
// dependency takes it over.
func (r *resolution) taken(k Key, source string) bool {
	if n, ok := r.nodes[k]; ok {
		return Repository(n.source) != Repository(source)
	}
	for _, pkg := range r.p.in.Packages {
		if pkg.Key() != k {
			continue
		}
		src, _, err := ParseRef(pkg.Ref)
		return err != nil || pkg.InstalledBy == v1alpha1.InstalledByUser || Repository(src) != Repository(source)
	}
	return false
}

// leftover returns the package the package manager installed with the
// supplied key, if the resolution doesn't include it.
func (r *resolution) leftover(k Key) (Package, bool) {
	if _, ok := r.nodes[k]; ok {
		return Package{}, false
	}
	for _, pkg := range r.p.in.Packages {
		if pkg.Key() == k && pkg.InstalledBy == v1alpha1.InstalledByPackageManager {
			return pkg, true
		}
	}
	return Package{}, false
}

// DefaultSettings returns the settings of a package of the supplied kind
// whose spec sets none.
func DefaultSettings(kind string) v1alpha1.PackageSettings {
	s := v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent"}
	if kind != KindConfiguration {
		s.RuntimeConfigName = "default"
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
func (r *resolution) constrain(ctx context.Context, n *node, from Key, constraint string) (v1alpha1.ConstraintCheck, error) {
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
	version, err := r.newVersion(ctx, choice{source: n.source, constraints: cs, current: n.version, installed: n.installed})
	if err != nil {
		return "", errors.Wrapf(err, "cannot resolve dependency %s", n.source)
	}
	if version != n.version {
		// Two packages whose versions each need a version of the other
		// that the other's version doesn't allow would move each other
		// forever.
		if n.versions[version] {
			return "", errors.Errorf("dependency %s can't settle on a version: its dependents' constraints move it back to %s", n.source, version)
		}
		c, err := r.p.reg.Get(ctx, Ref(n.source, version), n.settings.PackagePullSecrets...)
		if err != nil {
			return "", errors.Wrapf(err, "cannot fetch dependency %s at %s", n.source, version)
		}
		n.versions[version] = true
		n.version, n.contents, n.fetched, n.revision = version, c, true, ""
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
func (r *resolution) newVersion(ctx context.Context, ch choice) (string, error) {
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

	tags, err := r.p.reg.Versions(ctx, ch.source, r.secrets(ch.source)...)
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

// dependedOn returns the packages something depends on.
func (r *resolution) dependedOn() map[Key]bool {
	out := map[Key]bool{}
	for _, n := range r.nodes {
		for _, d := range n.deps {
			if d.SatisfiedBy != "" {
				out[SatisfiedBy(d)] = true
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
		k := SatisfiedBy(d)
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

// check the packages the resolution changes are compatible with each other,
// with the packages it doesn't change, and with Crossplane. It doesn't check
// what it doesn't change, which was checked when it was installed.
func (r *resolution) check() error {
	nodes := r.sortedNodes()
	for _, fn := range []func([]*node) error{r.checkAPIs, r.checkCrossplane, r.checkConstraints, r.cycles} {
		if err := fn(nodes); err != nil {
			return err
		}
	}
	return nil
}

// checkAPIs returns an error if a changed package defines an API another
// package defines.
func (r *resolution) checkAPIs(nodes []*node) error {
	definedBy := map[string]*node{}
	for _, n := range nodes {
		for _, api := range n.contents.APIs {
			o, ok := definedBy[api]
			if ok && (o.fetched || n.fetched) {
				return errors.Errorf("%s and %s both define %s", o.key, n.key, api)
			}
			if !ok || n.fetched {
				definedBy[api] = n
			}
		}
	}
	return nil
}

// checkCrossplane returns an error if a changed package doesn't support this
// version of Crossplane.
func (r *resolution) checkCrossplane(nodes []*node) error {
	for _, n := range nodes {
		if !n.fetched || n.contents.Crossplane == "" || n.settings.IgnoreCrossplaneConstraints {
			continue
		}
		ok, err := r.p.xp.InConstraints(n.contents.Crossplane)
		if err != nil {
			return errors.Wrapf(err, "%s has an invalid Crossplane version constraint", n.key)
		}
		if !ok {
			return errors.Errorf("%s needs Crossplane %s", n.key, n.contents.Crossplane)
		}
	}
	return nil
}

// checkConstraints returns an error if a changed dependency no longer
// satisfies a dependent's constraints. Constraints may have moved a dependency
// past a version an earlier dependent accepted.
func (r *resolution) checkConstraints(nodes []*node) error {
	for _, n := range nodes {
		for i, d := range n.deps {
			if d.MatchedBy != v1alpha1.MatchedByRepository {
				continue
			}
			s, ok := r.nodes[SatisfiedBy(d)]
			if !ok || !n.fetched && !s.fetched {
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
	return nil
}

// SatisfiedBy returns the key of the package that satisfies a dependency.
func SatisfiedBy(d v1alpha1.LockedDependency) Key {
	if d.Kind != nil {
		return Key{Kind: *d.Kind, Name: d.SatisfiedBy}
	}
	return Key{Kind: ptr.Deref(d.Type, ""), Name: d.SatisfiedBy}
}

// cycles returns an error if packages depend on each other in a cycle that
// includes a package the resolution changes.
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
			cycle := path[i:]
			if !slices.ContainsFunc(cycle, func(k Key) bool { return r.nodes[k].fetched }) {
				return nil
			}
			names := make([]string, 0, len(cycle)+1)
			for _, k := range cycle {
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
			s, ok := r.nodes[SatisfiedBy(d)]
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
