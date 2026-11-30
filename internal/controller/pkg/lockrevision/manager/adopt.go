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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// adopt the packages a control plane runs without LockRevisions, by creating
// a LockRevision that locks what runs. That happens when the control plane
// starts using LockRevisions, and again if it stopped using them for a while
// and the package manager that ran instead changed what runs.
//
// The LockRevision keeps each running revision, so nothing changes until a
// root does. It returns true if it created a LockRevision.
//
// Another package manager can only have run while this one wasn't, so it
// checks once each time the package manager starts. While it runs, its cache
// may briefly show a revision activation just deactivated as still running.
func (r *Reconciler) adopt(ctx context.Context, s *snapshot) (bool, error) {
	if r.checkedAdoption {
		return false, nil
	}
	active := history.Active(s.lrs)
	if history.Activating(s.lrs) != nil || history.Next(s.lrs) != nil || active == nil && len(s.lrs) > 0 {
		// This package manager was activating a LockRevision when it
		// stopped, so it was running, not another package manager.
		r.checkedAdoption = true
		return false, nil
	}
	locked := history.Packages(active)

	running, sourced, stale := r.running(ctx, s, locked)
	if !stale {
		r.checkedAdoption = true
		return false, nil
	}

	// A revision may run a package from another source than its package's
	// spec, so look up pull secrets by both.
	secrets := secretsBySource(sourced)
	for _, p := range sourced {
		if rev := runningRevision(s, p); rev != nil {
			if src, _, err := plan.ParseRef(rev.GetPackageRevisionSpec().Package); err == nil {
				secrets[src] = append(secrets[src], v1.RefNames(p.GetPackageSpec().PackagePullSecrets)...)
			}
		}
	}
	reg := &Registry{ctx: ctx, fetcher: r.fetcher, secrets: secrets}
	installed, skipped := plan.Adopt(running, reg)
	for k, err := range skipped {
		// Planning reports that it can't fetch the package. Until then
		// its revision keeps running.
		r.log.Info("Cannot adopt package", "kind", k.Kind, "name", k.Name, "error", err)
	}

	settings := map[plan.Key]plan.Settings{}
	by := map[plan.Key]v1alpha1.InstalledBy{}
	for _, l := range installed {
		k := plan.KeyOf(l)
		settings[k] = RevisionSettingsOf(s.revision(k.Kind, l.Revision))
		by[k] = l.InstalledBy
	}

	// Resolve every dependency as planning will, without changing any
	// root. Otherwise the first plan would differ from the adopted
	// LockRevision even though nothing changed.
	var pkgs []plan.Package
	for _, p := range sourced {
		pp := planPackage(p, false)
		pp.Frozen = true
		if b, ok := by[pp.Key()]; ok {
			pp.InstalledBy = b
		}
		pkgs = append(pkgs, pp)
	}
	pl := plan.Compute(plan.Input{
		Packages:          pkgs,
		Installed:         installed,
		InstalledSettings: settings,
		Registry:          reg,
		Crossplane:        r.versioner,
		Validator:         &Validator{ctx: ctx, client: r.client, fetcher: r.fetcher, apply: r.apply, secrets: secrets},
	})
	pkgs2 := installed
	if sameRevisions(installed, pl.Packages) {
		pkgs2 = pl.Packages
	}

	// Record what adoption decided before locking it, so a retry after a
	// failure records it again.
	if err := r.recordAdopted(ctx, s, installed); err != nil {
		return false, err
	}

	name := history.Name(pkgs2)
	if active != nil && name == active.GetName() {
		// What adoption could lock is already locked.
		r.checkedAdoption = true
		return false, nil
	}
	if err := r.ensureLR(ctx, s, name, history.MaxRevision(s.lrs)+1, v1alpha1.LockRevisionActive, pkgs2, nil, true); err != nil {
		return false, err
	}
	r.checkedAdoption = true
	return true, nil
}

// running returns the packages a control plane runs, the packages with a
// source, and whether any runs a revision the active LockRevision doesn't
// lock.
func (r *Reconciler) running(ctx context.Context, s *snapshot, locked map[plan.Key]v1alpha1.LockedPackage) ([]plan.Running, []v1.Package, bool) {
	var running []plan.Running
	var sourced []v1.Package
	stale := false
	for _, p := range s.packages {
		if p.GetPackageSpec().Package == "" || p.GetDeletionTimestamp() != nil {
			continue
		}
		sourced = append(sourced, p)
		rev := runningRevision(s, p)
		if rev == nil {
			continue
		}
		k := plan.Key{Kind: kindOf(p), Name: p.GetName()}
		if l, ok := locked[k]; ok && l.Revision != rev.GetName() || !ok && !lockedRepository(locked, k.Kind, rev.GetPackageRevisionSpec().Package) {
			r.log.Debug("Package runs a revision no LockRevision locks", "kind", k.Kind, "name", k.Name, "revision", rev.GetName())
			stale = true
		}
		running = append(running, plan.Running{
			Kind:     k.Kind,
			Name:     k.Name,
			Ref:      rev.GetPackageRevisionSpec().Package,
			Digest:   rev.GetAnnotations()[v1alpha1.AnnotationDigest],
			Revision: rev.GetName(),
			Controls: r.controls(ctx, rev),
		})
	}
	return running, sourced, stale
}

// recordAdopted records the digest each adopted revision runs, and which packages the package
// manager installed.
func (r *Reconciler) recordAdopted(ctx context.Context, s *snapshot, installed []v1alpha1.LockedPackage) error {
	for _, l := range installed {
		k := plan.KeyOf(l)
		if err := r.annotateDigest(ctx, s.revision(k.Kind, l.Revision), l.Digest); err != nil {
			return err
		}
		if l.InstalledBy == v1alpha1.InstalledByPackageManager {
			if err := r.markInstalled(ctx, s.pkg(k)); err != nil {
				return err
			}
		}
	}

	return nil
}

// sameRevisions returns true if two sets of packages lock the same packages at
// the same revisions. Adoption only uses what planning resolves if it changes
// nothing that runs. Otherwise it locks what runs, and planning makes the
// changes later, handing each runtime over.
func sameRevisions(a, b []v1alpha1.LockedPackage) bool {
	if len(a) != len(b) {
		return false
	}
	revs := map[plan.Key]string{}
	for _, l := range a {
		revs[plan.KeyOf(l)] = l.Revision
	}
	for _, l := range b {
		if r, ok := revs[plan.KeyOf(l)]; !ok || r != l.Revision {
			return false
		}
	}
	return true
}

// runningRevision returns a package's newest active revision, or nil if none
// is active.
func runningRevision(s *snapshot, p v1.Package) v1.PackageRevision {
	var out v1.PackageRevision
	for _, rev := range s.revisions {
		if revisionKind(rev) != kindOf(p) || !metav1.IsControlledBy(rev, p) {
			continue
		}
		if rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
			continue
		}
		if out == nil || rev.GetPackageRevisionSpec().Revision > out.GetPackageRevisionSpec().Revision {
			out = rev
		}
	}
	return out
}

// controls returns true if a revision controls the first object it installed.
func (r *Reconciler) controls(ctx context.Context, rev v1.PackageRevision) bool {
	refs := rev.GetPackageRevisionStatus().ObjectRefs
	if len(refs) == 0 {
		return false
	}
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(refs[0].APIVersion)
	u.SetKind(refs[0].Kind)
	if err := r.client.Get(ctx, types.NamespacedName{Name: refs[0].Name}, u); err != nil {
		return false
	}
	return metav1.IsControlledBy(u, rev)
}

// annotateDigest records the digest a revision runs, as planning does when it
// creates one.
func (r *Reconciler) annotateDigest(ctx context.Context, rev v1.PackageRevision, digest string) error {
	if rev.GetAnnotations()[v1alpha1.AnnotationDigest] == digest {
		return nil
	}
	patch := client.MergeFrom(rev.DeepCopyObject().(client.Object)) //nolint:forcetypeassert // A revision is always a client.Object.
	meta.AddAnnotations(rev, map[string]string{v1alpha1.AnnotationDigest: digest})
	return errors.Wrapf(r.client.Patch(ctx, rev, patch, client.FieldOwner(FieldOwner)), "cannot annotate revision %s", rev.GetName())
}

// markInstalled marks a package as installed by the package manager.
func (r *Reconciler) markInstalled(ctx context.Context, p v1.Package) error {
	if installedBy(p) == v1alpha1.InstalledByPackageManager && p.GetAnnotations()[AnnotationInstalledPackage] == p.GetPackageSpec().Package {
		return nil
	}
	patch := client.MergeFrom(p.DeepCopyObject().(client.Object)) //nolint:forcetypeassert // A package is always a client.Object.
	meta.AddLabels(p, map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
	meta.AddAnnotations(p, map[string]string{AnnotationInstalledPackage: p.GetPackageSpec().Package})
	return errors.Wrapf(r.client.Patch(ctx, p, patch, client.FieldOwner(FieldOwner)), "cannot mark %s %s as installed by the package manager", kindOf(p), p.GetName())
}

// lockedRepository returns true if a package of the supplied kind from the
// repository of the supplied reference is locked. Adoption locks only one
// running package per repository, and planning reports a conflict for the
// others, which keep running.
func lockedRepository(locked map[plan.Key]v1alpha1.LockedPackage, kind, ref string) bool {
	src, _, err := plan.ParseRef(ref)
	if err != nil {
		return false
	}
	for k, l := range locked {
		if k.Kind == kind && plan.Repository(l.Source) == plan.Repository(src) {
			return true
		}
	}
	return false
}
