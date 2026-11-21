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

// Package plan computes the set of packages a control plane should run.
//
// Compute is a pure function. It takes the packages installed in the control
// plane, the LockRevision that's active, and the contents of the registry,
// and returns the packages the next LockRevision should contain, plus the
// roots it had to hold back and why.
package plan

import (
	"cmp"
	"slices"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

// Kinds of package.
const (
	KindProvider      = "Provider"
	KindConfiguration = "Configuration"
	KindFunction      = "Function"
)

// APIVersion of every package kind.
const APIVersion = "pkg.crossplane.io/v1"

// A Key identifies a package: a Provider, Configuration, or Function.
type Key struct {
	Kind string
	Name string
}

func (k Key) String() string { return k.Kind + " " + k.Name }

// KeyOf returns the key of a locked package.
func KeyOf(p v1alpha1.LockedPackage) Key { return Key{Kind: p.Kind, Name: p.Name} }

// Settings are the parts of a package's spec the package manager copies to its
// PackageRevisions. Two revisions of a package at the same digest with the
// same settings are the same revision.
type Settings struct {
	PullSecrets                 []string          `json:"pullSecrets,omitempty"`
	PullPolicy                  string            `json:"pullPolicy,omitempty"`
	IgnoreCrossplaneConstraints bool              `json:"ignoreCrossplaneConstraints,omitempty"`
	SkipDependencyResolution    bool              `json:"skipDependencyResolution,omitempty"`
	CommonLabels                map[string]string `json:"commonLabels,omitempty"`
	CommonAnnotations           map[string]string `json:"commonAnnotations,omitempty"`

	// RuntimeConfig is the name of the package's effective
	// DeploymentRuntimeConfig. It's empty for a Configuration.
	RuntimeConfig string `json:"runtimeConfig,omitempty"`
}

// A Package installed in the control plane: a Provider, Configuration, or
// Function with a source.
type Package struct {
	Kind string
	Name string

	// Ref is the package's spec.package.
	Ref string

	// InstalledBy is who installed the package.
	InstalledBy v1alpha1.InstalledBy

	// Settings the package's revisions copy.
	Settings Settings

	// Manual packages need approval before their changes activate.
	Manual bool

	// ApproveBreakingChanges is the version or digest the user approved
	// breaking schema changes for, from the package's annotation.
	ApproveBreakingChanges string

	// Refresh means the package's tag should be resolved again, because its
	// pull policy is Always. Otherwise a package keeps the digest it's
	// locked to for as long as its spec doesn't change.
	Refresh bool

	// Frozen packages keep the version they're locked to, whatever their
	// spec says. A paused package is frozen.
	Frozen bool
}

// Key returns the package's key.
func (p Package) Key() Key { return Key{Kind: p.Kind, Name: p.Name} }

// Contents of a package, as the registry serves it.
type Contents struct {
	// Digest the reference resolved to.
	Digest string

	// Kind of package, from its metadata.
	Kind string

	// Crossplane version constraint, from its metadata. Empty if it has none.
	Crossplane string

	// Dependencies, from its metadata.
	Dependencies []pkgmetav1.Dependency

	// APIs the package defines: the names of the CRDs its CRDs, MRDs, and
	// XRDs define.
	APIs []string
}

// A Registry serves packages.
type Registry interface {
	// Get the contents of the referenced package. The reference may be a
	// tag or a digest.
	Get(ref string) (Contents, error)

	// Versions lists the tags of a repository.
	Versions(source string) ([]string, error)
}

// A Crossplane version against which to check packages' constraints.
type Crossplane interface {
	InConstraints(c string) (bool, error)
}

// A Validation is the result of validating a candidate set of packages.
type Validation struct {
	// SchemaChanges each changed package makes, by package.
	SchemaChanges map[Key][]v1alpha1.SchemaChange
}

// A Validator validates the packages a candidate LockRevision changes,
// relative to the installed packages. It returns an error if the API server
// would reject anything the candidate installs.
type Validator interface {
	Validate(installed, candidate []v1alpha1.LockedPackage) (Validation, error)
}

// ValidatorFn validates a candidate set of packages.
type ValidatorFn func(installed, candidate []v1alpha1.LockedPackage) (Validation, error)

// Validate a candidate set of packages.
func (fn ValidatorFn) Validate(installed, candidate []v1alpha1.LockedPackage) (Validation, error) {
	return fn(installed, candidate)
}

// Input to a plan.
type Input struct {
	// Packages in the control plane that have a source.
	Packages []Package

	// Installed packages: those in the active LockRevision.
	Installed []v1alpha1.LockedPackage

	// InstalledSettings are the settings of each installed package's
	// revision. A root that isn't changing keeps them, even if its spec's
	// settings changed and planning holds that change back.
	InstalledSettings map[Key]Settings

	// Holds are roots that can't be planned until their spec changes,
	// because a LockRevision that changed them failed. The value is why.
	Holds map[Key]string

	Registry   Registry
	Crossplane Crossplane
	Validator  Validator
}

// A Plan is the packages the next LockRevisions should contain.
type Plan struct {
	// Packages the next LockRevision should contain. It contains every
	// change that doesn't need approval.
	Packages []v1alpha1.LockedPackage

	// Changes Packages makes relative to the installed packages.
	Changes []v1alpha1.PackageChange

	// Approval are the packages of a second LockRevision, which also
	// contains every change that needs approval. It's nil if no change
	// needs approval.
	Approval []v1alpha1.LockedPackage

	// ApprovalChanges are the changes Approval makes relative to Packages.
	ApprovalChanges []v1alpha1.PackageChange

	// Held roots, and why planning held them back.
	Held map[Key]string
}

// Compute the next plan.
func Compute(in Input) Plan {
	reg := &memoRegistry{inner: in.Registry, got: map[string]memoGet{}, versions: map[string]memoVersions{}}
	in.Registry = reg

	installed := map[Key]v1alpha1.LockedPackage{}
	for _, p := range in.Installed {
		installed[KeyOf(p)] = p
	}

	out := Plan{Held: map[Key]string{}}
	var auto, manual []Key
	for _, p := range in.Packages {
		if p.InstalledBy != v1alpha1.InstalledByUser || !changed(p, installed[p.Key()], in.InstalledSettings, reg) {
			continue
		}
		if why, ok := in.Holds[p.Key()]; ok {
			out.Held[p.Key()] = why
			continue
		}
		if p.Manual {
			manual = append(manual, p.Key())
			continue
		}
		auto = append(auto, p.Key())
	}
	slices.SortFunc(auto, compareKeys)

	p := planner{in: in, held: out.Held}

	base, ok := p.try(nil, in.Installed)
	if !ok {
		// The installed packages don't plan, so nothing can change. That
		// happens if what's installed is broken, for example because two
		// packages define the same API, if the registry can't serve an
		// installed package, or if Crossplane no longer satisfies an
		// installed package's constraints. Hold back every change rather
		// than make things worse.
		for _, k := range append(auto, manual...) {
			out.Held[k] = base.err.Error()
		}
		out.Packages = slices.Clone(in.Installed)
		return out
	}

	a, breaking := p.accept(base, auto, in.Installed, false)
	out.Packages = a.res.packages
	out.Changes = changes(in.Installed, a.res.packages, a.res.replaced, a.sc)

	manual = append(manual, breaking...)
	slices.SortFunc(manual, compareKeys)
	if len(manual) == 0 {
		return out
	}

	b, _ := p.accept(a, manual, a.res.packages, true)
	if len(b.keys) == len(a.keys) {
		return out
	}
	out.Approval = b.res.packages
	out.ApprovalChanges = changes(a.res.packages, b.res.packages, b.res.replaced, b.sc)

	// Each change that needs approval says why.
	isManual := map[Key]bool{}
	for _, p := range in.Packages {
		isManual[p.Key()] = p.Manual
	}
	for i, c := range out.ApprovalChanges {
		switch {
		case isManual[Key{Kind: c.Kind, Name: c.Name}]:
			out.ApprovalChanges[i].NeedsApproval = v1alpha1.ApprovalManualActivationPolicy
		case c.Schema == v1alpha1.SchemaBreaking:
			out.ApprovalChanges[i].NeedsApproval = v1alpha1.ApprovalBreakingSchemaChange
		}
	}

	return out
}

// A planner tries to accept changed roots.
type planner struct {
	in   Input
	held map[Key]string
}

// An attempt to accept a set of changed roots.
type attempt struct {
	keys []Key
	res  result
	sc   map[Key][]v1alpha1.SchemaChange
	err  error
}

// try to accept the supplied changed roots, resolving then validating them
// relative to the supplied base packages.
func (p planner) try(keys []Key, base []v1alpha1.LockedPackage) (attempt, bool) {
	a := attempt{keys: keys}
	a.res, a.err = resolve(p.in, keys)
	if a.err != nil {
		return a, false
	}
	var v Validation
	v, a.err = p.in.Validator.Validate(base, a.res.packages)
	a.sc = v.SchemaChanges
	return a, a.err == nil
}

// accept as many candidate roots as possible on top of an accepted attempt.
// It first tries to accept every candidate together. When that fails it
// accepts them one at a time in name order, holding back each one that fails,
// then retries those it held back until it accepts no more. A root that only
// plans with another sorts after it may need the retry. Unless breaking
// changes are allowed, it returns the candidates whose changes are otherwise
// valid but breaking, which need approval.
func (p planner) accept(accepted attempt, candidates []Key, base []v1alpha1.LockedPackage, allowBreaking bool) (attempt, []Key) {
	if len(candidates) == 0 {
		return accepted, nil
	}

	if a, ok := p.try(append(slices.Clone(accepted.keys), candidates...), base); ok && (allowBreaking || !p.breaking(accepted, a, candidates)) {
		return a, nil
	}

	var breaking []Key
	pending := candidates
	for {
		var failed []Key
		for _, k := range pending {
			a, ok := p.try(append(slices.Clone(accepted.keys), k), base)
			if !ok {
				p.held[k] = a.err.Error()
				failed = append(failed, k)
				continue
			}
			delete(p.held, k)
			if !allowBreaking && p.breaking(accepted, a, []Key{k}) {
				breaking = append(breaking, k)
				continue
			}
			accepted = a
		}
		if len(failed) == len(pending) {
			return accepted, breaking
		}
		pending = failed
	}
}

// breaking returns true if an attempt makes breaking schema changes, beyond
// those the attempt it builds on already made, that the supplied candidate
// roots haven't approved in advance.
func (p planner) breaking(from, to attempt, candidates []Key) bool {
	return unapprovedBreaking(p.in, from, to, candidates)
}

// unapprovedBreaking returns true if an attempt makes breaking schema changes
// that the attempt it builds on didn't, and that the supplied candidate roots
// haven't approved in advance. A root approves breaking changes by annotating
// itself with the version or digest it moves to. A single candidate's approval
// covers breaking changes in its dependencies too; with several candidates
// there's no telling which caused a dependency's change.
func unapprovedBreaking(in Input, from, to attempt, candidates []Key) bool {
	byKey := map[Key]v1alpha1.LockedPackage{}
	for _, p := range to.res.packages {
		byKey[KeyOf(p)] = p
	}
	approved := map[Key]bool{}
	for _, p := range in.Packages {
		lp, ok := byKey[p.Key()]
		if ok && p.ApproveBreakingChanges != "" && (p.ApproveBreakingChanges == lp.Version || p.ApproveBreakingChanges == lp.Digest) {
			approved[p.Key()] = true
		}
	}
	rootApproved := len(candidates) == 1 && approved[candidates[0]]

	for k, changes := range to.sc {
		if approved[k] || rootApproved || slices.Equal(changes, from.sc[k]) {
			continue
		}
		if slices.ContainsFunc(changes, func(c v1alpha1.SchemaChange) bool { return c.Type.Breaking() }) {
			return true
		}
	}
	return false
}

// changed returns true if a user-installed package differs from the package
// installed for it.
func changed(p Package, l v1alpha1.LockedPackage, installed map[Key]Settings, reg Registry) bool {
	if l.Name == "" {
		return !p.Frozen
	}
	if p.Frozen {
		return false
	}
	src, ver, err := ParseRef(p.Ref)
	if err != nil {
		return true
	}
	if src != l.Source || ver != l.Version {
		return true
	}
	if d := PinnedDigest(p.Ref); d != "" && d != l.Digest {
		return true
	}
	if p.Refresh && !IsDigest(ver) && PinnedDigest(p.Ref) == "" {
		c, err := reg.Get(p.Ref)
		if err != nil || c.Digest != l.Digest {
			return true
		}
	}
	if RevisionName(p.Name, l.Digest, p.Settings) == l.Revision {
		return false
	}
	// A revision the package manager adopted has another name, so compare
	// its settings.
	s, ok := installed[p.Key()]
	return !ok || !sameSettings(p.Name, l.Digest, s, p.Settings)
}

// sameSettings returns true if two settings name the same revision.
func sameSettings(pkg, digest string, a, b Settings) bool {
	return RevisionName(pkg, digest, a) == RevisionName(pkg, digest, b)
}

// changes computes the changes to packages from one set to another.
func changes(from, to []v1alpha1.LockedPackage, replaced map[Key]Key, sc map[Key][]v1alpha1.SchemaChange) []v1alpha1.PackageChange {
	before := map[Key]v1alpha1.LockedPackage{}
	for _, p := range from {
		before[KeyOf(p)] = p
	}
	after := map[Key]v1alpha1.LockedPackage{}
	for _, p := range to {
		after[KeyOf(p)] = p
	}

	var out []v1alpha1.PackageChange
	for k, p := range after {
		b, existed := before[k]
		if existed && b.Revision == p.Revision {
			continue
		}
		c := v1alpha1.PackageChange{Kind: k.Kind, Name: k.Name, To: Ref(p.Source, p.Version)}
		if existed {
			c.From = Ref(b.Source, b.Version)
		}
		c.SchemaChanges = sc[k]
		c.Schema = summarise(sc[k])
		out = append(out, c)
	}
	for k, b := range before {
		if _, ok := after[k]; ok {
			continue
		}
		out = append(out, v1alpha1.PackageChange{Kind: k.Kind, Name: k.Name, From: Ref(b.Source, b.Version)})
	}

	for i := range out {
		k := Key{Kind: out[i].Kind, Name: out[i].Name}
		if nu, ok := replaced[k]; ok {
			out[i].ReplacedBy = nu.Name
		}
		for old, nu := range replaced {
			if nu == k {
				out[i].Replaces = old.Name
			}
		}
	}

	slices.SortFunc(out, func(a, b v1alpha1.PackageChange) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	return out
}

func summarise(sc []v1alpha1.SchemaChange) v1alpha1.SchemaSummary {
	if len(sc) == 0 {
		return v1alpha1.SchemaUnchanged
	}
	for _, c := range sc {
		if c.Type.Breaking() {
			return v1alpha1.SchemaBreaking
		}
	}
	return v1alpha1.SchemaCompatible
}

func compareKeys(a, b Key) int {
	return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
}

// memoRegistry fetches each reference, and lists each repository's tags, once
// per plan, so planning never resolves the same tag twice.
type memoRegistry struct {
	inner    Registry
	got      map[string]memoGet
	versions map[string]memoVersions
}

type memoGet struct {
	c   Contents
	err error
}

type memoVersions struct {
	v   []string
	err error
}

func (r *memoRegistry) Get(ref string) (Contents, error) {
	if m, ok := r.got[ref]; ok {
		return m.c, m.err
	}
	c, err := r.inner.Get(ref)
	r.got[ref] = memoGet{c: c, err: err}
	return c, err
}

func (r *memoRegistry) Versions(source string) ([]string, error) {
	if m, ok := r.versions[source]; ok {
		return m.v, m.err
	}
	v, err := r.inner.Versions(source)
	r.versions[source] = memoVersions{v: v, err: err}
	return v, err
}
