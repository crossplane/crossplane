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
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// status reports each package's status.
//
// A package's current revision is the revision for its spec, once a
// LockRevision installs it, whether that LockRevision is active, activating,
// or awaiting approval. Until then it's the revision that's running. The
// package is installed once a LockRevision that's active, activating, or
// approved installs its spec. Its health is the health of the revision that's
// running.
func (r *Reconciler) status(ctx context.Context, s *snapshot, held map[plan.Key]string) error {
	active := history.Active(s.lrs)
	running := history.Packages(active)

	for _, p := range s.packages {
		if err := r.packageStatus(ctx, s, p, active, running, held); err != nil {
			return err
		}
	}
	return nil
}

// packageStatus reports a package's status.
func (r *Reconciler) packageStatus(ctx context.Context, s *snapshot, p v1.Package, active *v1alpha1.LockRevision, running map[plan.Key]v1alpha1.LockedPackage, held map[plan.Key]string) error {
	if meta.WasDeleted(p) {
		// Planning no longer installs a deleted package, but it runs
		// until it's gone. Its status still describes what runs.
		return nil
	}
	before := p.DeepCopyObject()
	k := plan.Key{Kind: kindOf(p), Name: p.GetName()}
	st := p.GetPackageStatus()

	if fn, ok := p.(*v1.Function); ok {
		fn.Status.ExternalRevisionRefs = externalRevisionRefs(s, fn)
	}

	if p.GetPackageSpec().Package == "" {
		externalStatus(s, p)
		return r.updateStatus(ctx, before, p)
	}

	if meta.IsPaused(p) {
		// A paused package's spec changes nothing. Its other conditions
		// still describe the generation they did before it paused.
		setConditions(p, xpv2.ReconcilePaused())
		return r.updateStatus(ctx, before, p)
	}
	if p.GetCondition(xpv2.TypeSynced).Reason == xpv2.ReasonReconcilePaused {
		removeCondition(p, xpv2.TypeSynced)
	}

	lr, want := current(s, p)
	run, isRunning := running[k]
	switch {
	case lr != nil && (lr == active || history.IsActivating(lr) || lr.Spec.DesiredState == v1alpha1.LockRevisionActive):
		setConditions(p, v1.Active())
	case lr != nil:
		setConditions(p, installed(v1alpha1.ReasonPackageAwaitingApproval, fmt.Sprintf("LockRevision %s awaits approval. Set its spec.desiredState to Active to approve it.", lr.GetName())))
	case held[k] != "":
		msg := held[k]
		if isRunning {
			msg += fmt.Sprintf(". %s is still running.", plan.Ref(run.Source, run.Version))
		}
		setConditions(p, installed(heldReason(k, held[k]), msg))
	default:
		setConditions(p, v1.Unpacking().WithMessage("Waiting for the package manager to plan the package"))
	}

	st.CurrentIdentifier = p.GetPackageSpec().Package
	st.CurrentRevision = ""
	if isRunning {
		st.CurrentRevision = run.Revision
	}
	if lr != nil {
		st.CurrentRevision = want.Revision
	}
	if rev := s.revision(k.Kind, st.CurrentRevision); rev != nil {
		st.ResolvedPackage = rev.GetPackageRevisionStatus().ResolvedPackage
		st.AppliedImageConfigRefs = rev.GetPackageRevisionStatus().AppliedImageConfigRefs
	}

	if rev := s.revision(k.Kind, run.Revision); isRunning && rev != nil {
		setConditions(p, v1.PackageHealth(rev))
	} else {
		removeCondition(p, v1.TypeHealthy)
	}

	return r.updateStatus(ctx, before, p)
}

// current returns the newest LockRevision that installs a package's spec,
// and the package as it installs it.
func current(s *snapshot, p v1.Package) (*v1alpha1.LockRevision, v1alpha1.LockedPackage) {
	k := plan.Key{Kind: kindOf(p), Name: p.GetName()}
	src, ver, err := plan.ParseRef(p.GetPackageSpec().Package)
	if err != nil {
		return nil, v1alpha1.LockedPackage{}
	}
	settings := SettingsOf(p)
	newest := history.Newest(s.lrs)
	for i := range newest {
		lr := &newest[i]
		reason := lr.GetCondition(v1alpha1.TypeActive).Reason
		if reason == v1alpha1.ReasonFailed || lr.GetDeletionTimestamp() != nil {
			continue
		}
		if reason == v1alpha1.ReasonSuperseded && history.Active(s.lrs) != lr {
			continue
		}
		l, ok := history.Packages(lr)[k]
		if !ok {
			continue
		}
		if installedBy(p) == v1alpha1.InstalledByUser && (l.Source != src || l.Version != ver || !installs(s, l, p.GetName(), settings)) {
			continue
		}
		return lr, l
	}
	return nil, v1alpha1.LockedPackage{}
}

// installs returns true if a locked package's revision has the supplied
// settings. A revision the package manager adopted doesn't have the name it
// would derive from them, so compare the revision's own settings.
func installs(s *snapshot, l v1alpha1.LockedPackage, name string, settings plan.Settings) bool {
	if plan.RevisionName(name, l.Digest, settings) == l.Revision {
		return true
	}
	rev := s.revision(l.Kind, l.Revision)
	return rev != nil && plan.RevisionName(name, l.Digest, RevisionSettingsOf(rev)) == plan.RevisionName(name, l.Digest, settings)
}

// heldReason returns the reason a held back package isn't installed. A
// package the package manager can't fetch is still unpacking, as it is
// today.
func heldReason(k plan.Key, why string) xpv2.ConditionReason {
	switch {
	case strings.HasPrefix(why, "LockRevision "):
		return v1alpha1.ReasonActivationFailed
	case strings.HasPrefix(why, fmt.Sprintf("cannot fetch %s:", k)):
		return v1.ReasonUnpacking
	default:
		return v1alpha1.ReasonConflict
	}
}

func installed(reason xpv2.ConditionReason, msg string) xpv2.Condition {
	return xpv2.Condition{Type: v1.TypeInstalled, Status: corev1.ConditionFalse, Reason: reason, Message: msg, LastTransitionTime: metav1.Now()}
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
func externalRevisionRefs(s *snapshot, fn *v1.Function) []corev1.LocalObjectReference {
	var out []corev1.LocalObjectReference
	for _, r := range s.revisions {
		if revisionKind(r) != plan.KindFunction || r.GetLabels()[v1.LabelParentPackage] != fn.GetName() || metav1.IsControlledBy(r, fn) {
			continue
		}
		out = append(out, corev1.LocalObjectReference{Name: r.GetName()})
	}
	slices.SortFunc(out, func(a, b corev1.LocalObjectReference) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// externalStatus reports the status of a Function with no source, whose
// revisions are all managed by something else.
func externalStatus(s *snapshot, p v1.Package) {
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
		if h := v1.PackageHealth(s.revision(plan.KindFunction, ref.Name)); h.Status != corev1.ConditionTrue {
			health = h
			break
		}
	}
	setConditions(p, health)
}

func (r *Reconciler) updateStatus(ctx context.Context, before any, p v1.Package) error {
	if reflect.DeepEqual(before, p.DeepCopyObject()) {
		return nil
	}
	err := r.client.Status().Update(ctx, p)
	if kerrors.IsConflict(err) || kerrors.IsNotFound(err) {
		return nil
	}
	return errors.Wrapf(err, "cannot update the status of %s %s", kindOf(p), p.GetName())
}

// mirror the active LockRevision to the Lock, in the Lock's format. A root
// that skips dependency resolution isn't in the Lock. The Lock reports
// ResolutionFailed while planning holds any root back.
func (r *Reconciler) mirror(ctx context.Context, s *snapshot, held map[plan.Key]string) error {
	lock := &v1beta1.Lock{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: "lock"}, lock); err != nil {
		if !kerrors.IsNotFound(err) {
			return errors.Wrap(err, "cannot get Lock")
		}
		lock.SetName("lock")
		if err := r.client.Create(ctx, lock); err != nil {
			return errors.Wrap(err, "cannot create Lock")
		}
	}

	var pkgs []v1beta1.LockPackage
	if active := history.Active(s.lrs); active != nil {
		for _, l := range active.Spec.Packages {
			if l.InstalledBy == v1alpha1.InstalledByUser {
				if rev := s.revision(l.Kind, l.Revision); rev != nil && ptr.Deref(rev.GetPackageRevisionSpec().SkipDependencyResolution, false) {
					continue
				}
			}
			pkgs = append(pkgs, lockPackage(l))
		}
	}
	slices.SortFunc(pkgs, func(a, b v1beta1.LockPackage) int { return strings.Compare(a.Name, b.Name) })

	if !reflect.DeepEqual(normalise(lock.Packages), normalise(pkgs)) {
		lock.Packages = pkgs
		if err := r.client.Update(ctx, lock); err != nil {
			return errors.Wrap(resource(err), "cannot update Lock")
		}
	}

	var roots []string
	for k, why := range held {
		roots = append(roots, fmt.Sprintf("%s (%s)", k, why))
	}
	slices.Sort(roots)
	c := v1beta1.ResolutionSucceeded()
	if len(roots) > 0 {
		c = v1beta1.ResolutionFailed(errors.Errorf("planning held back %s", strings.Join(roots, "; ")))
	}
	if lock.GetCondition(c.Type).Equal(c) {
		return nil
	}
	if len(roots) == 0 && len(pkgs) == 0 && lock.GetCondition(c.Type).Status == corev1.ConditionUnknown {
		// Like the Lock controller, don't report resolving an empty Lock.
		return nil
	}
	lock.SetConditions(c)
	return errors.Wrap(resource(r.client.Status().Update(ctx, lock)), "cannot update Lock status")
}

// lockPackage returns a locked package in the Lock's format.
func lockPackage(l v1alpha1.LockedPackage) v1beta1.LockPackage {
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
	return lp
}

func normalise(pkgs []v1beta1.LockPackage) []v1beta1.LockPackage {
	if len(pkgs) == 0 {
		return nil
	}
	return pkgs
}

func resource(err error) error {
	if kerrors.IsConflict(err) {
		return nil
	}
	return err
}

// setConditions sets a package's conditions, recording the generation of the
// package they describe.
func setConditions(p v1.Package, cs ...xpv2.Condition) {
	for i := range cs {
		cs[i].ObservedGeneration = p.GetGeneration()
	}
	p.SetConditions(cs...)
}
