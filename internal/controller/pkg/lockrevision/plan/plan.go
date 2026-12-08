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
// A Planner takes the packages installed in the control plane and what the
// active LockRevision records about them, and returns the packages the next
// LockRevisions should contain, plus the changes it had to hold back and why.
// It makes every decision itself. It reads the registry and asks the API
// server to validate what it would install only through the interfaces it's
// given, so its decisions can be tested without either.
package plan

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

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
	Settings v1alpha1.PackageSettings

	// Manual packages need approval before their changes activate.
	Manual bool

	// ApproveBreakingChanges is the version or digest the user approved
	// breaking schema changes for, from the package's annotation.
	ApproveBreakingChanges string

	// Refresh means planning should resolve the package's tag again,
	// because its pull policy is Always. Between refreshes, planning uses
	// the digest the tag last resolved to. A package whose pull policy
	// isn't Always keeps the digest it's locked to for as long as its spec
	// doesn't change.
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

	// Objects the package installs.
	Objects []*unstructured.Unstructured
}

// ErrNotServed is the error, wrapped, a Registry returns when it doesn't serve
// a package.
var ErrNotServed = errors.New("the registry doesn't serve the package")

// A Registry serves packages.
type Registry interface {
	// Get the contents of the referenced package. The reference may be a
	// tag or a digest. The error wraps ErrNotServed if the registry
	// doesn't serve the package.
	Get(ctx context.Context, ref string, pullSecrets ...string) (Contents, error)

	// Versions lists the tags of a repository.
	Versions(ctx context.Context, source string, pullSecrets ...string) ([]string, error)
}

// A Crossplane version against which to check packages' constraints.
type Crossplane interface {
	InConstraints(c string) (bool, error)
}

// A Validator validates a change to one package. It returns how the schemas
// of the APIs the package defines change, or an error if the API server would
// reject anything the package installs. The package changes from nothing if
// it's new, or if the registry no longer serves the version it changes from.
type Validator interface {
	Validate(ctx context.Context, k Key, from, to *Contents) ([]v1alpha1.SchemaChange, error)
}

// ValidatorFn validates a change to one package.
type ValidatorFn func(ctx context.Context, k Key, from, to *Contents) ([]v1alpha1.SchemaChange, error)

// Validate a change to one package.
func (fn ValidatorFn) Validate(ctx context.Context, k Key, from, to *Contents) ([]v1alpha1.SchemaChange, error) {
	return fn(ctx, k, from, to)
}

// A HoldReason is why planning held back a change.
type HoldReason string

// Reasons planning holds back a change.
const (
	// HoldUnpacking changes need a package planning can't fetch, or whose
	// repository's tags it can't list.
	HoldUnpacking HoldReason = "Unpacking"

	// HoldConflict changes conflict with other packages, with Crossplane's
	// version, or with what the API server would accept.
	HoldConflict HoldReason = "Conflict"

	// HoldActivationFailed changes failed to activate. Planning doesn't
	// decide these. Its caller supplies them.
	HoldActivationFailed HoldReason = "ActivationFailed"
)

// A Hold is why planning held back a change to a package.
type Hold struct {
	Reason  HoldReason
	Message string

	// Digests, if set, are the digests a root's tag moved to that the hold
	// holds back, each with the message to report while the tag resolves
	// to it. The hold applies only while the tag resolves to one of them.
	Digests map[string]string
}

// Input to a plan.
type Input struct {
	// Packages in the control plane that have a source.
	Packages []Package

	// Installed packages: those in the active LockRevision, as it records
	// them. Planning doesn't fetch or check a package that isn't changing.
	Installed []v1alpha1.LockedPackage

	// Holds are changes planning mustn't try, and why. A held change keeps
	// its package as it's installed.
	Holds map[Key]Hold

	// Earlier are the packages of earlier LockRevisions that committed,
	// newest first. Returning every changed root to how one of them
	// installed it returns to it, dependencies included.
	Earlier [][]v1alpha1.LockedPackage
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

	// Held changes, and why planning held them back.
	Held map[Key]Hold
}

// A Planner plans the packages a control plane should run.
type Planner struct {
	registry   Registry
	crossplane Crossplane
	validator  Validator

	// tags remembers what the tag of each root whose pull policy is Always
	// resolved to when planning last resolved it.
	mu   sync.Mutex
	tags map[string]memo[Contents]
}

// NewPlanner returns a Planner that fetches packages from the supplied
// registry, checks their constraints against the supplied Crossplane version,
// and validates them with the supplied validator.
func NewPlanner(r Registry, c Crossplane, v Validator) *Planner {
	return &Planner{registry: r, crossplane: c, validator: v}
}

// Plan the next LockRevisions.
func (pl *Planner) Plan(ctx context.Context, in Input) Plan {
	// Fetch each reference, list each repository, and validate each change
	// at most once per plan, however many attempts need them.
	p := &planner{
		in:        in,
		reg:       memoize(pl.registry),
		xp:        pl.crossplane,
		validator: pl.validator,
		validated: map[validation]memo[[]v1alpha1.SchemaChange]{},
		packages:  map[Key]Package{},
		installed: map[Key]v1alpha1.LockedPackage{},
	}
	for _, pkg := range in.Packages {
		p.packages[pkg.Key()] = pkg
	}

	// Between refreshes a tag resolves to what it last did, so every plan
	// sees the same tag.
	pl.mu.Lock()
	defer pl.mu.Unlock()
	pl.recall(p.reg, in.Packages)
	defer pl.remember(p.reg, in.Packages)
	for _, l := range in.Installed {
		p.installed[KeyOf(l)] = l
	}

	out := Plan{Held: map[Key]Hold{}}
	var auto, manual []Key
	changing := map[Key]bool{}
	for _, pkg := range in.Packages {
		l, ok := p.installed[pkg.Key()]
		h, held := p.held(ctx, pkg)
		// A hold on a digest applies even when planning doesn't know
		// where the tag points.
		if (!held || len(h.Digests) == 0) && !p.changed(ctx, pkg, l, ok) {
			continue
		}
		if held {
			out.Held[pkg.Key()] = h
			continue
		}
		changing[pkg.Key()] = true
		if pkg.Manual {
			manual = append(manual, pkg.Key())
			continue
		}
		auto = append(auto, pkg.Key())
	}
	slices.SortFunc(auto, compareKeys)

	// Changes build on the installed packages as they are recorded, which
	// planning neither fetches nor checks again. So one installed package
	// that's broken only holds back changes that need it to change.
	base := attempt{res: unchanged(p)}

	// Returning to an earlier LockRevision restores what it installed,
	// dependencies included, rather than resolving them again.
	if r, ok := p.rollback(ctx, base, changing); ok {
		out.Packages = r.Packages
		out.Changes = r.Changes
		out.Approval = r.Approval
		out.ApprovalChanges = r.ApprovalChanges
		return out
	}

	a, breaking := p.accept(ctx, base, auto, in.Installed, false, out.Held)
	out.Packages = a.res.packages
	out.Changes = changes(in.Installed, a.res.packages, a.res.replaced, a.sc)

	manual = append(manual, breaking...)
	slices.SortFunc(manual, compareKeys)
	if len(manual) == 0 {
		return out
	}

	b, _ := p.accept(ctx, a, manual, a.res.packages, true, out.Held)
	if len(b.keys) == len(a.keys) {
		return out
	}
	out.Approval = b.res.packages
	out.ApprovalChanges = markApproval(in, changes(a.res.packages, b.res.packages, b.res.replaced, b.sc))
	return out
}

// markApproval says why each change that needs approval needs it.
func markApproval(in Input, cs []v1alpha1.PackageChange) []v1alpha1.PackageChange {
	manual := map[Key]bool{}
	for _, p := range in.Packages {
		manual[p.Key()] = p.Manual
	}
	for i, c := range cs {
		switch {
		case manual[Key{Kind: c.Kind, Name: c.Name}]:
			cs[i].NeedsApproval = v1alpha1.ApprovalManualActivationPolicy
		case c.Schema == v1alpha1.SchemaBreaking:
			cs[i].NeedsApproval = v1alpha1.ApprovalBreakingSchemaChange
		}
	}
	return cs
}

// A planner plans one set of inputs.
type planner struct {
	in        Input
	reg       *memoRegistry
	xp        Crossplane
	validator Validator
	validated map[validation]memo[[]v1alpha1.SchemaChange]
	packages  map[Key]Package
	installed map[Key]v1alpha1.LockedPackage
}

// An attempt to accept a set of changes.
type attempt struct {
	keys []Key
	res  result
	sc   map[Key][]v1alpha1.SchemaChange
}

// try to accept the supplied changes, relative to the supplied base packages.
// It resolves them, checks a LockRevision can record them, then validates them.
func (p *planner) try(ctx context.Context, keys []Key, base []v1alpha1.LockedPackage) (attempt, error) {
	a := attempt{keys: keys}
	accepted := map[Key]bool{}
	for _, k := range keys {
		accepted[k] = true
	}
	var err error
	if a.res, err = resolve(ctx, p, accepted); err != nil {
		return a, err
	}
	if err := fits(base, a.res.packages, a.res.replaced); err != nil {
		return a, err
	}
	a.sc, err = p.validate(ctx, base, a.res.packages, a.res.replaced)
	return a, err
}

// accept as many candidate changes as possible on top of an accepted attempt.
// It first tries to accept every candidate together. When that fails it
// accepts them one at a time in name order, holding back each one that fails,
// then retries those it held back until it accepts no more. A change that only
// plans with another that sorts after it may need the retry. Unless breaking
// changes are allowed, it returns the candidates whose changes are otherwise
// valid but breaking, which need approval.
func (p *planner) accept(ctx context.Context, accepted attempt, candidates []Key, base []v1alpha1.LockedPackage, allowBreaking bool, held map[Key]Hold) (attempt, []Key) {
	if len(candidates) == 0 {
		return accepted, nil
	}

	if a, err := p.try(ctx, append(slices.Clone(accepted.keys), candidates...), base); err == nil && (allowBreaking || !unapprovedBreaking(p.in, accepted, a, candidates)) {
		return a, nil
	}

	var breaking []Key
	pending := candidates
	for {
		var failed []Key
		for _, k := range pending {
			a, err := p.try(ctx, append(slices.Clone(accepted.keys), k), base)
			if err != nil {
				held[k] = holdFor(err)
				failed = append(failed, k)
				continue
			}
			delete(held, k)
			if !allowBreaking && unapprovedBreaking(p.in, accepted, a, []Key{k}) {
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

// validation identifies a change to one package. Validating it gives the same
// answer however many attempts include it.
type validation struct {
	key  Key
	from string
	to   string
}

// validate the packages a candidate set changes relative to a base set, and
// return how each changes its schemas. A package that replaces another
// changes from the package it replaces. A package whose digest doesn't change
// installs nothing new, so there's nothing to validate.
func (p *planner) validate(ctx context.Context, base, candidate []v1alpha1.LockedPackage, replaced map[Key]Key) (map[Key][]v1alpha1.SchemaChange, error) {
	before := map[Key]v1alpha1.LockedPackage{}
	for _, l := range base {
		before[KeyOf(l)] = l
	}
	replaces := map[Key]Key{}
	for old, replacement := range replaced {
		replaces[replacement] = old
	}

	defined := map[string]bool{}
	for _, l := range candidate {
		for _, api := range l.APIs {
			defined[api] = true
		}
	}

	out := map[Key][]v1alpha1.SchemaChange{}
	for _, l := range candidate {
		k := KeyOf(l)
		b, existed := before[k]
		if !existed {
			b, existed = before[replaces[k]]
		}
		if existed && b.Digest == l.Digest {
			continue
		}

		v := validation{key: k, to: l.Digest}
		if existed {
			v.from = b.Digest
		}
		m, ok := p.validated[v]
		if !ok {
			m.v, m.err = p.validateOne(ctx, k, b, existed, l)
			p.validated[v] = m
		}
		if m.err != nil {
			return nil, m.err
		}
		if sc := slices.Concat(m.v, removed(b.APIs, defined)); len(sc) > 0 {
			out[k] = sc
		}
	}
	return out, nil
}

// removed returns an APIRemoved schema change for each of the supplied APIs a
// package defined that no package defines any more. The validator compares
// only the schemas a package installs, so it can't see one the package
// stopped installing. An API that moves to another package isn't removed.
func removed(apis []string, defined map[string]bool) []v1alpha1.SchemaChange {
	var out []v1alpha1.SchemaChange
	for _, api := range slices.Sorted(slices.Values(apis)) {
		if !defined[api] {
			out = append(out, v1alpha1.SchemaChange{Type: v1alpha1.SchemaAPIRemoved, API: api})
		}
	}
	return out
}

// validateOne validates a change to one package.
func (p *planner) validateOne(ctx context.Context, k Key, from v1alpha1.LockedPackage, existed bool, to v1alpha1.LockedPackage) ([]v1alpha1.SchemaChange, error) {
	contents, err := p.reg.Get(ctx, Ref(to.Source, to.Digest), to.Settings.PackagePullSecrets...)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot fetch %s", k)
	}
	// The registry may no longer serve the version a package changes from,
	// for example because a retention policy deleted it. That mustn't stop
	// anyone upgrading away from it, so we validate the change as if from
	// nothing, and the validator compares with the schemas it installed.
	// Any other error may clear, so we hold the change back until it does,
	// rather than compare with something else.
	var installed *Contents
	if existed {
		c, err := p.reg.Get(ctx, Ref(from.Source, from.Digest), from.Settings.PackagePullSecrets...)
		switch {
		case err == nil:
			installed = &c
		case !errors.Is(err, ErrNotServed):
			return nil, errors.Wrapf(err, "cannot fetch installed %s %s", from.Kind, from.Name)
		}
	}
	return p.validator.Validate(ctx, k, installed, &contents)
}

// recall what each followed tag last resolved to, unless the plan resolves it
// again.
func (pl *Planner) recall(reg *memoRegistry, pkgs []Package) {
	for _, pkg := range pkgs {
		if ref, ok := follows(pkg); ok && !pkg.Refresh {
			if m, ok := pl.tags[ref]; ok {
				reg.got[ref] = m
			}
		}
	}
}

// remember what each followed tag resolved to, and forget the tags nothing
// follows.
func (pl *Planner) remember(reg *memoRegistry, pkgs []Package) {
	tags := map[string]memo[Contents]{}
	for _, pkg := range pkgs {
		ref, ok := follows(pkg)
		if !ok || pkg.Frozen {
			// Planning doesn't follow a paused root's tag, so what it
			// last resolved to grows stale.
			continue
		}
		if m, ok := reg.got[ref]; ok {
			tags[ref] = m
		} else if m, ok := pl.tags[ref]; ok {
			tags[ref] = m
		}
	}
	pl.tags = tags
}

// held returns the hold on a package's change, if one applies. A hold on
// digests applies while the package's tag resolves to one of them, and while
// planning doesn't know where it points. One that can't be resolved reports
// why instead.
func (p *planner) held(ctx context.Context, pkg Package) (Hold, bool) {
	h, ok := p.in.Holds[pkg.Key()]
	if !ok || len(h.Digests) == 0 {
		return h, ok
	}
	ref, ok := p.tag(pkg)
	if !ok {
		return h, true
	}
	c, err := p.reg.Get(ctx, ref, pkg.Settings.PackagePullSecrets...)
	if err != nil {
		return Hold{}, false
	}
	msg, ok := h.Digests[c.Digest]
	h.Message = msg
	return h, ok
}

// follows returns the tag a root whose pull policy is Always follows to new
// digests.
func follows(pkg Package) (string, bool) {
	if pkg.InstalledBy != v1alpha1.InstalledByUser || pkg.Settings.PackagePullPolicy != corev1.PullAlways {
		return "", false
	}
	src, ver, err := ParseRef(pkg.Ref)
	if err != nil || IsDigest(ver) || PinnedDigest(pkg.Ref) != "" {
		return "", false
	}
	return Ref(src, ver), true
}

// tag returns the tag a root follows, if planning knows where it points: it
// resolves it when the root refreshes, and remembers it between refreshes.
func (p *planner) tag(pkg Package) (string, bool) {
	ref, ok := follows(pkg)
	if !ok {
		return "", false
	}
	_, known := p.reg.got[ref]
	return ref, pkg.Refresh || known
}

// changed returns true if a package differs from how it's installed. A root
// changes when its spec does. A package the package manager installed changes
// only when someone edits its settings. Planning chooses its version.
func (p *planner) changed(ctx context.Context, pkg Package, l v1alpha1.LockedPackage, installed bool) bool {
	if pkg.Frozen {
		return false
	}
	if !installed {
		// A package the package manager created for a LockRevision that
		// never activated isn't installed, and nothing plans it until a
		// dependency needs it.
		return pkg.InstalledBy == v1alpha1.InstalledByUser
	}
	if !Installs(l, pkg) {
		return true
	}
	ref, ok := p.tag(pkg)
	if !ok {
		return false
	}
	// Ask whether the tag moved. A tag the registry doesn't serve is a
	// change planning can't make, and holds back.
	c, err := p.reg.Get(ctx, ref, pkg.Settings.PackagePullSecrets...)
	return err != nil || c.Digest != l.Digest
}

// Installs returns true if a locked package installs a package's spec. A root's
// source, version, pinned digest, and settings must match. A package the
// package manager installed only needs the same settings, because planning
// chooses its version.
func Installs(l v1alpha1.LockedPackage, p Package) bool {
	if !SameSettings(l.Settings, p.Settings) {
		return false
	}
	if p.InstalledBy != v1alpha1.InstalledByUser {
		return true
	}
	src, ver, err := ParseRef(p.Ref)
	if err != nil || src != l.Source || ver != l.Version {
		return false
	}
	d := PinnedDigest(p.Ref)
	return d == "" || d == l.Digest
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

// fits returns an error if a LockRevision can't record the supplied packages,
// or the changes to them from the supplied base packages, because they exceed
// a limit of the LockRevision API. The API server would refuse to create the
// LockRevision, and with it every other change it makes.
func fits(base, pkgs []v1alpha1.LockedPackage, replaced map[Key]Key) error {
	if len(pkgs) > v1alpha1.MaxPackages {
		return errors.Errorf("a LockRevision can lock at most %d packages, not %d", v1alpha1.MaxPackages, len(pkgs))
	}
	if n := len(changes(base, pkgs, replaced, nil)); n > v1alpha1.MaxChanges {
		return errors.Errorf("a LockRevision can make at most %d changes, not %d", v1alpha1.MaxChanges, n)
	}
	for _, l := range pkgs {
		k := KeyOf(l)
		switch {
		case len(l.Source) > v1alpha1.MaxSourceLength:
			return errors.Errorf("%s's source is longer than the %d characters a LockRevision can record", k, v1alpha1.MaxSourceLength)
		case len(l.APIs) > v1alpha1.MaxAPIs:
			return errors.Errorf("%s defines %d APIs, more than the %d a LockRevision can record", k, len(l.APIs), v1alpha1.MaxAPIs)
		case len(l.Dependencies) > v1alpha1.MaxDependencies:
			return errors.Errorf("%s has %d dependencies, more than the %d a LockRevision can record", k, len(l.Dependencies), v1alpha1.MaxDependencies)
		case len(l.Settings.PackagePullSecrets) > v1alpha1.MaxPullSecrets:
			return errors.Errorf("%s has %d package pull secrets, more than the %d a LockRevision can record", k, len(l.Settings.PackagePullSecrets), v1alpha1.MaxPullSecrets)
		case len(l.Settings.CommonLabels) > v1alpha1.MaxCommonMetadata || len(l.Settings.CommonAnnotations) > v1alpha1.MaxCommonMetadata:
			return errors.Errorf("%s has more than the %d common labels or annotations a LockRevision can record", k, v1alpha1.MaxCommonMetadata)
		}
		for _, d := range l.Dependencies {
			if len(d.Package) > v1alpha1.MaxSourceLength ||
				len(d.Constraints) > v1alpha1.MaxConstraintsLength ||
				len(ptr.Deref(d.APIVersion, "")) > v1alpha1.MaxDependencyAPIVersionLength ||
				len(ptr.Deref(d.Kind, "")) > v1alpha1.MaxDependencyKindLength {
				return errors.Errorf("%s's dependency on %s is longer than a LockRevision can record", k, d.Package)
			}
		}
	}
	return nil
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
		if by, ok := replaced[k]; ok {
			out[i].ReplacedBy = by.Name
		}
		for old, replacement := range replaced {
			if replacement == k {
				out[i].Replaces = old.Name
			}
		}
	}

	slices.SortFunc(out, func(a, b v1alpha1.PackageChange) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	list(out, sc)
	return out
}

// list each change's schema changes, breaking changes first. A LockRevision
// records its plan in one object, which the API server limits in size, and a
// large upgrade can change every field of hundreds of APIs. So a LockRevision
// lists at most MaxSchemaChanges for each change, and MaxListedSchemaChanges
// in all, and each change counts the schema changes it omits. Breaking changes
// are listed before any others, because they're what needs approval.
func list(cs []v1alpha1.PackageChange, sc map[Key][]v1alpha1.SchemaChange) {
	budget := v1alpha1.MaxListedSchemaChanges
	for _, breaking := range []bool{true, false} {
		for i := range cs {
			for _, s := range sc[Key{Kind: cs[i].Kind, Name: cs[i].Name}] {
				if budget == 0 || len(cs[i].SchemaChanges) == v1alpha1.MaxSchemaChanges {
					break
				}
				if s.Type.Breaking() == breaking {
					cs[i].SchemaChanges = append(cs[i].SchemaChanges, s)
					budget--
				}
			}
		}
	}
	for i := range cs {
		cs[i].OmittedSchemaChanges = int64(len(sc[Key{Kind: cs[i].Kind, Name: cs[i].Name}]) - len(cs[i].SchemaChanges))
	}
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

// SameSettings returns true if two packages' revisions would have the same
// settings.
func SameSettings(a, b v1alpha1.PackageSettings) bool {
	return revisionSettings(a) == revisionSettings(b)
}

// fetchError is an error fetching a package or listing its repository's tags.
type fetchError struct{ error }

func (e fetchError) Unwrap() error { return e.error }

// holdFor returns why planning holds back a change that failed to plan. A
// change that needs a package planning can't fetch is still unpacking.
// Anything else is a conflict.
func holdFor(err error) Hold {
	if errors.As(err, &fetchError{}) {
		return Hold{Reason: HoldUnpacking, Message: err.Error()}
	}
	return Hold{Reason: HoldConflict, Message: err.Error()}
}

type memo[T any] struct {
	v   T
	err error
}

// memoRegistry fetches each reference, and lists each repository's tags, once
// per plan, so planning never resolves the same tag twice.
type memoRegistry struct {
	inner    Registry
	got      map[string]memo[Contents]
	versions map[string]memo[[]string]
}

func memoize(r Registry) *memoRegistry {
	return &memoRegistry{inner: r, got: map[string]memo[Contents]{}, versions: map[string]memo[[]string]{}}
}

func (r *memoRegistry) Get(ctx context.Context, ref string, pullSecrets ...string) (Contents, error) {
	if m, ok := r.got[ref]; ok {
		return m.v, m.err
	}
	c, err := r.inner.Get(ctx, ref, pullSecrets...)
	if err != nil {
		err = fetchError{err}
	}
	r.got[ref] = memo[Contents]{v: c, err: err}
	return c, err
}

func (r *memoRegistry) Versions(ctx context.Context, source string, pullSecrets ...string) ([]string, error) {
	if m, ok := r.versions[source]; ok {
		return m.v, m.err
	}
	v, err := r.inner.Versions(ctx, source, pullSecrets...)
	if err != nil {
		err = fetchError{err}
	}
	r.versions[source] = memo[[]string]{v: v, err: err}
	return v, err
}

// sortedKeys returns a map's keys in name order.
func sortedKeys[V any](m map[Key]V) []Key {
	return slices.SortedFunc(maps.Keys(m), compareKeys)
}
