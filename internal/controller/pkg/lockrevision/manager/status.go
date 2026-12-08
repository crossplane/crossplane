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
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// SetStatus sets a package's status.
//
// A package is installed once a LockRevision that's active, activating, or
// approved installs its spec. It stays installed while a change to its spec
// waits to be planned, because its earlier version still runs. Its current
// revision is the revision for its spec, once one exists, even if activating
// it failed. Until then it's the revision that runs. Its health is the health
// of the revision that runs.
func SetStatus(cp *ControlPlane, p v1.Package, holds map[plan.Key]plan.Hold) {
	if meta.WasDeleted(p) {
		// Planning no longer installs a deleted package, but it runs
		// until it's gone. Its status still describes what runs.
		return
	}

	if fn, ok := p.(*v1.Function); ok {
		fn.Status.ExternalRevisionRefs = externalRevisionRefs(cp, fn)
	}

	if p.GetPackageSpec().Package == "" {
		externalStatus(cp, p)
		return
	}

	if meta.IsPaused(p) {
		// A paused package's spec changes nothing. Its other conditions
		// still describe the generation they did before it paused.
		setConditions(p, xpv2.ReconcilePaused())
		return
	}
	if p.GetCondition(xpv2.TypeSynced).Reason == xpv2.ReasonReconcilePaused {
		removeCondition(p, xpv2.TypeSynced)
	}

	pkg := Plannable([]v1.Package{p})[0]
	running := runningRevision(cp, p)

	var lr *v1alpha1.LockRevision
	for _, n := range Needed(cp.LockRevisions) {
		l, ok := history.Packages(&n)[pkg.Key()]
		if !ok || !plan.Installs(l, pkg) {
			continue
		}
		// A LockRevision that awaits approval locks every package,
		// but a package it doesn't change waits for nothing. The
		// LockRevision it builds on locks it the same way.
		if n.Spec.DesiredState != v1alpha1.LockRevisionActive && !changed(&n, pkg.Key()) {
			continue
		}
		lr = &n
		break
	}
	h, held := holds[pkg.Key()]
	if held && len(h.Digests) > 0 {
		// A root that follows its tag changes without its spec
		// changing. The active LockRevision installs its spec, but
		// planning holds back where its tag moved to.
		lr = nil
	}
	switch {
	case lr != nil && lr.Spec.DesiredState == v1alpha1.LockRevisionActive:
		setConditions(p, v1.Active())
	case lr != nil:
		setConditions(p, notInstalled(v1alpha1.ReasonPackageAwaitingApproval, fmt.Sprintf("LockRevision %s awaits approval. Set its spec.desiredState to Active to approve it.", lr.GetName())))
	case held:
		msg := h.Message
		if running != nil {
			msg += fmt.Sprintf(". %s is still running.", running.GetPackageRevisionSpec().Package)
		}
		setConditions(p, notInstalled(heldReason(h.Reason), msg))
	case running != nil:
		// Planning waits while a LockRevision activates.
		setConditions(p, v1.Active().WithMessage(fmt.Sprintf("Waiting for the package manager to plan the change. %s is still running.", running.GetPackageRevisionSpec().Package)))
	default:
		setConditions(p, v1.Unpacking().WithMessage("Waiting for the package manager to plan the package"))
	}

	st := p.GetPackageStatus()
	st.CurrentIdentifier = p.GetPackageSpec().Package
	current := specRevision(cp, p, pkg)
	if current == nil {
		current = running
	}
	st.CurrentRevision = ""
	if current != nil {
		st.CurrentRevision = current.GetName()
		st.ResolvedPackage = current.GetPackageRevisionStatus().ResolvedPackage
		st.AppliedImageConfigRefs = current.GetPackageRevisionStatus().AppliedImageConfigRefs
	}

	if running == nil {
		removeCondition(p, v1.TypeHealthy)
		return
	}
	setConditions(p, v1.PackageHealth(running))
}

// runningRevision returns the revision of a package that runs: the one the
// active LockRevision locks, if it's active, or else the newest active
// revision the package controls. That may be one another package manager
// activated, or an old revision a LockRevision that rolled forward ran again
// because it couldn't start the one it locks. A revision a LockRevision is
// still activating doesn't run until that LockRevision commits, because
// activation may yet abort and stop it, unless the LockRevision is adopted:
// an adopted LockRevision locks revisions that already run. While a LockRevision hands a package
// over from the revision the active one locks, that revision is the one that
// runs, though it may have stopped.
func runningRevision(cp *ControlPlane, p v1.Package) v1.PackageRevision {
	var locked v1.PackageRevision
	if l, ok := history.Packages(history.Active(cp.LockRevisions))[KeyOf(p)]; ok {
		locked = cp.Revision(l.Kind, l.Revision)
	}
	if locked != nil && locked.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
		return locked
	}
	// An adopted LockRevision's revisions already run.
	starting := map[string]bool{}
	for _, lr := range cp.LockRevisions {
		if history.IsAdopted(&lr) {
			continue
		}
		if l, ok := history.Packages(&lr)[KeyOf(p)]; ok && (history.IsActivating(&lr) || !history.IsStarted(&lr) && !meta.WasDeleted(&lr)) {
			starting[l.Revision] = true
		}
	}
	var out v1.PackageRevision
	for _, rev := range cp.RevisionsOf(p) {
		if rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive || starting[rev.GetName()] {
			continue
		}
		if out == nil || rev.GetPackageRevisionSpec().Revision > out.GetPackageRevisionSpec().Revision {
			out = rev
		}
	}
	if out == nil {
		return locked
	}
	return out
}

// specRevision returns the newest revision that installs a package's spec, if
// one exists: one at the version and digest the spec names, with the settings
// it sets. Planning names a revision for its package, digest, and settings.
// Adoption locks revisions another package manager named, so a revision the
// active LockRevision installs the spec with counts too.
func specRevision(cp *ControlPlane, p v1.Package, pkg plan.Package) v1.PackageRevision {
	src, ver, err := plan.ParseRef(pkg.Ref)
	if err != nil {
		return nil
	}
	locked := ""
	if l, ok := history.Packages(history.Active(cp.LockRevisions))[pkg.Key()]; ok && plan.Installs(l, pkg) {
		locked = l.Revision
	}
	var out v1.PackageRevision
	for _, rev := range cp.RevisionsOf(p) {
		d := rev.GetAnnotations()[v1alpha1.AnnotationDigest]
		rsrc, rver, err := plan.ParseRef(rev.GetPackageRevisionSpec().Package)
		if err != nil || d == "" || rsrc != src || rver != ver {
			continue
		}
		if pin := plan.PinnedDigest(pkg.Ref); pin != "" && pin != d {
			continue
		}
		if rev.GetName() != locked && plan.RevisionName(pkg.Name, d, pkg.Settings) != rev.GetName() {
			continue
		}
		if out == nil || rev.GetPackageRevisionSpec().Revision > out.GetPackageRevisionSpec().Revision {
			out = rev
		}
	}
	return out
}

// changed returns true if a LockRevision changes a package.
func changed(lr *v1alpha1.LockRevision, k plan.Key) bool {
	return slices.ContainsFunc(lr.Spec.Changes, func(c v1alpha1.PackageChange) bool {
		return c.Kind == k.Kind && c.Name == k.Name
	})
}

// heldReason returns the reason a package whose change planning holds back
// isn't installed. A package that can't be fetched is still unpacking.
func heldReason(r plan.HoldReason) xpv2.ConditionReason {
	switch r {
	case plan.HoldUnpacking:
		return v1.ReasonUnpacking
	case plan.HoldActivationFailed:
		return v1alpha1.ReasonActivationFailed
	case plan.HoldConflict:
		return v1alpha1.ReasonConflict
	}
	return v1alpha1.ReasonConflict
}

func notInstalled(reason xpv2.ConditionReason, msg string) xpv2.Condition {
	return xpv2.Condition{Type: v1.TypeInstalled, Status: corev1.ConditionFalse, Reason: reason, Message: msg, LastTransitionTime: metav1.Now()}
}

// setConditions sets a package's conditions, recording the generation of the
// package they describe.
func setConditions(p v1.Package, cs ...xpv2.Condition) {
	for i := range cs {
		cs[i].ObservedGeneration = p.GetGeneration()
	}
	p.SetConditions(cs...)
}

func removeCondition(p v1.Package, t xpv2.ConditionType) {
	var cs *xpv2.ConditionedStatus
	switch pkg := p.(type) {
	case *v1.Provider:
		cs = &pkg.Status.ConditionedStatus
	case *v1.Configuration:
		cs = &pkg.Status.ConditionedStatus
	case *v1.Function:
		cs = &pkg.Status.ConditionedStatus
	default:
		return
	}
	cs.Conditions = slices.DeleteFunc(cs.Conditions, func(c xpv2.Condition) bool { return c.Type == t })
}

// externalRevisionRefs returns the revisions of a Function that something other
// than the package manager manages, such as a Composition that references the
// function by OCI reference.
func externalRevisionRefs(cp *ControlPlane, fn *v1.Function) []corev1.LocalObjectReference {
	var out []corev1.LocalObjectReference
	for _, r := range cp.Revisions {
		if plan.KindOf(r) != plan.KindFunction || r.GetLabels()[v1.LabelParentPackage] != fn.GetName() || metav1.IsControlledBy(r, fn) {
			continue
		}
		out = append(out, corev1.LocalObjectReference{Name: r.GetName()})
	}
	slices.SortFunc(out, func(a, b corev1.LocalObjectReference) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// externalStatus reports the status of a Function with no source, whose
// revisions are all managed by something else.
func externalStatus(cp *ControlPlane, p v1.Package) {
	fn, ok := p.(*v1.Function)
	if !ok {
		return
	}
	fn.Status.CurrentRevision = ""
	if len(fn.Status.ExternalRevisionRefs) == 0 {
		setConditions(p, v1.Inactive().WithMessage("Package has no external revisions"), v1.UnknownHealth())
		return
	}
	setConditions(p, v1.Active())
	health := v1.Healthy()
	for _, ref := range fn.Status.ExternalRevisionRefs {
		if h := v1.PackageHealth(cp.Revision(plan.KindFunction, ref.Name)); h.Status != corev1.ConditionTrue {
			health = h
			break
		}
	}
	setConditions(p, health)
}

// LockPackages returns the active LockRevision's packages in the Lock's format.
// A root that skips dependency resolution isn't in the Lock.
func LockPackages(active *v1alpha1.LockRevision) []v1beta1.LockPackage {
	var out []v1beta1.LockPackage
	for _, l := range history.Packages(active) {
		if l.InstalledBy == v1alpha1.InstalledByUser && l.Settings.SkipDependencyResolution {
			continue
		}
		lp := v1beta1.LockPackage{
			Name:         l.Revision,
			APIVersion:   new(l.APIVersion),
			Kind:         new(l.Kind),
			Source:       l.Source,
			Version:      l.Version,
			Dependencies: []v1beta1.Dependency{},
		}
		for _, d := range l.Dependencies {
			ld := v1beta1.Dependency{Package: d.Package, APIVersion: d.APIVersion, Kind: d.Kind, Constraints: d.Constraints}
			if d.Type != nil {
				ld.Type = new(v1beta1.PackageType(*d.Type))
			}
			lp.Dependencies = append(lp.Dependencies, ld)
		}
		out = append(out, lp)
	}
	slices.SortFunc(out, func(a, b v1beta1.LockPackage) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Resolved returns the Lock's Resolved condition. It's false while planning
// holds back any change.
func Resolved(holds map[plan.Key]plan.Hold) xpv2.Condition {
	if len(holds) == 0 {
		return v1beta1.ResolutionSucceeded()
	}
	held := make([]string, 0, len(holds))
	for _, k := range slices.SortedFunc(maps.Keys(holds), func(a, b plan.Key) int { return strings.Compare(a.String(), b.String()) }) {
		held = append(held, fmt.Sprintf("%s (%s)", k, holds[k].Message))
	}
	return v1beta1.ResolutionFailed(errors.Errorf("planning held back %s", strings.Join(held, "; ")))
}
