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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// AnnotationInstalledPackage records the spec.package the package manager last
// set on a package it installed. A package whose spec.package no longer
// matches it was edited by a user, and is user-installed from then on.
const AnnotationInstalledPackage = "pkg.crossplane.io/installed-package"

// A ControlPlane is the packages a control plane runs, and the LockRevisions
// that say which.
type ControlPlane struct {
	Packages      []v1.Package
	Revisions     []v1.PackageRevision
	LockRevisions []v1alpha1.LockRevision
}

// Observe a control plane's packages, revisions, and LockRevisions.
func Observe(ctx context.Context, c client.Reader) (*ControlPlane, error) {
	cp := &ControlPlane{}
	for _, l := range []v1.PackageList{&v1.ProviderList{}, &v1.ConfigurationList{}, &v1.FunctionList{}} {
		if err := c.List(ctx, l); err != nil {
			return nil, errors.Wrap(err, "cannot list packages")
		}
		cp.Packages = append(cp.Packages, l.GetPackages()...)
	}
	for _, l := range []v1.PackageRevisionList{&v1.ProviderRevisionList{}, &v1.ConfigurationRevisionList{}, &v1.FunctionRevisionList{}} {
		if err := c.List(ctx, l); err != nil {
			return nil, errors.Wrap(err, "cannot list package revisions")
		}
		cp.Revisions = append(cp.Revisions, l.GetRevisions()...)
	}
	l := &v1alpha1.LockRevisionList{}
	if err := c.List(ctx, l); err != nil {
		return nil, errors.Wrap(err, "cannot list LockRevisions")
	}
	cp.LockRevisions = l.Items
	return cp, nil
}

// Package returns a package, or nil if it doesn't exist.
func (cp *ControlPlane) Package(k plan.Key) v1.Package {
	for _, p := range cp.Packages {
		if KindOf(p) == k.Kind && p.GetName() == k.Name {
			return p
		}
	}
	return nil
}

// Revision returns a package revision, or nil if it doesn't exist.
func (cp *ControlPlane) Revision(kind, name string) v1.PackageRevision {
	for _, r := range cp.Revisions {
		if RevisionKindOf(r) == kind && r.GetName() == name {
			return r
		}
	}
	return nil
}

// RevisionsOf returns the revisions a package controls.
func (cp *ControlPlane) RevisionsOf(p v1.Package) []v1.PackageRevision {
	var out []v1.PackageRevision
	for _, r := range cp.Revisions {
		if RevisionKindOf(r) == KindOf(p) && metav1.IsControlledBy(r, p) {
			out = append(out, r)
		}
	}
	return out
}

// KindOf returns the kind of a package.
func KindOf(p v1.Package) string {
	switch p.(type) {
	case *v1.Provider:
		return plan.KindProvider
	case *v1.Configuration:
		return plan.KindConfiguration
	case *v1.Function:
		return plan.KindFunction
	}
	return ""
}

// RevisionKindOf returns the kind of package a revision installs.
func RevisionKindOf(r v1.PackageRevision) string {
	switch r.(type) {
	case *v1.ProviderRevision:
		return plan.KindProvider
	case *v1.ConfigurationRevision:
		return plan.KindConfiguration
	case *v1.FunctionRevision:
		return plan.KindFunction
	}
	return ""
}

// KeyOf returns the key of a package.
func KeyOf(p v1.Package) plan.Key {
	return plan.Key{Kind: KindOf(p), Name: p.GetName()}
}

// InstalledBy returns who installed a package.
func InstalledBy(p client.Object) v1alpha1.InstalledBy {
	if p.GetLabels()[v1alpha1.LabelInstalledBy] == string(v1alpha1.InstalledByPackageManager) {
		return v1alpha1.InstalledByPackageManager
	}
	return v1alpha1.InstalledByUser
}

// SettingsOf returns the settings of a package that its revisions copy.
func SettingsOf(p v1.Package) v1alpha1.PackageSettings {
	spec := p.GetPackageSpec()
	s := v1alpha1.PackageSettings{
		PackagePullSecrets:          v1.RefNames(spec.PackagePullSecrets),
		PackagePullPolicy:           ptr.Deref(spec.PackagePullPolicy, corev1.PullIfNotPresent),
		IgnoreCrossplaneConstraints: ptr.Deref(spec.IgnoreCrossplaneConstraints, false),
		SkipDependencyResolution:    ptr.Deref(spec.SkipDependencyResolution, false),
		CommonLabels:                spec.CommonLabels,
		CommonAnnotations:           spec.CommonAnnotations,
	}
	if pr, ok := p.(v1.PackageWithRuntime); ok {
		s.RuntimeConfigName = "default"
		if ref := pr.GetPackageRuntimeSpec().RuntimeConfigReference; ref != nil && ref.Name != "" {
			s.RuntimeConfigName = ref.Name
		}
	}
	return s
}

// Plannable returns the packages planning plans: those with a source that
// nobody is deleting. A Function without a source is one a Composition
// created to run a function it references by OCI reference, whose revisions
// something else manages.
func Plannable(pkgs []v1.Package) []plan.Package {
	var out []plan.Package
	for _, p := range pkgs {
		spec := p.GetPackageSpec()
		if spec.Package == "" || meta.WasDeleted(p) {
			continue
		}
		out = append(out, plan.Package{
			Kind:                   KindOf(p),
			Name:                   p.GetName(),
			Ref:                    spec.Package,
			InstalledBy:            InstalledBy(p),
			Settings:               SettingsOf(p),
			Manual:                 ptr.Deref(spec.RevisionActivationPolicy, v1.AutomaticActivation) == v1.ManualActivation,
			ApproveBreakingChanges: p.GetAnnotations()[v1alpha1.AnnotationApproveBreakingChanges],
			Frozen:                 meta.IsPaused(p),
		})
	}
	return out
}

// Edited returns true if a user edited the spec.package of a package the
// package manager installed. Planning treats it as a root from then on.
func Edited(p v1.Package) bool {
	installed, ok := p.GetAnnotations()[AnnotationInstalledPackage]
	return InstalledBy(p) == v1alpha1.InstalledByPackageManager && ok && installed != p.GetPackageSpec().Package
}

// NewPackage returns a package the package manager installs, as a
// LockRevision locks it. A package that replaces another has the settings of
// the package it replaces, which planning recorded.
func NewPackage(l v1alpha1.LockedPackage) (v1.Package, error) {
	var p v1.Package
	switch l.Kind {
	case plan.KindProvider:
		p = &v1.Provider{}
	case plan.KindConfiguration:
		p = &v1.Configuration{}
	case plan.KindFunction:
		p = &v1.Function{}
	default:
		return nil, errors.Errorf("unknown kind of package %q", l.Kind)
	}
	ref := plan.Ref(l.Source, l.Version)
	p.SetName(l.Name)
	p.SetLabels(map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
	p.SetAnnotations(map[string]string{AnnotationInstalledPackage: ref})
	spec := p.GetPackageSpec()
	spec.Package = ref
	spec.PackagePullSecrets = localRefs(l.Settings.PackagePullSecrets)
	spec.PackagePullPolicy = new(l.Settings.PackagePullPolicy)
	spec.IgnoreCrossplaneConstraints = new(l.Settings.IgnoreCrossplaneConstraints)
	spec.SkipDependencyResolution = new(l.Settings.SkipDependencyResolution)
	spec.CommonLabels = l.Settings.CommonLabels
	spec.CommonAnnotations = l.Settings.CommonAnnotations
	if pr, ok := p.(v1.PackageWithRuntime); ok && l.Settings.RuntimeConfigName != "" {
		pr.GetPackageRuntimeSpec().RuntimeConfigReference = &v1.RuntimeConfigReference{Name: l.Settings.RuntimeConfigName}
	}
	return p, nil
}

// NewRevision returns the revision that installs a locked package. It has
// the settings the LockRevision records, which its name hashes, whatever its
// package's spec says now. It's inactive until activation activates it.
func NewRevision(p v1.Package, l v1alpha1.LockedPackage, n int64) (v1.PackageRevision, error) {
	var rev v1.PackageRevision
	switch l.Kind {
	case plan.KindProvider:
		rev = &v1.ProviderRevision{}
	case plan.KindConfiguration:
		rev = &v1.ConfigurationRevision{}
	case plan.KindFunction:
		rev = &v1.FunctionRevision{}
	default:
		return nil, errors.Errorf("unknown kind of package %q", l.Kind)
	}
	rev.SetName(l.Revision)
	rev.SetLabels(map[string]string{v1.LabelParentPackage: p.GetName()})
	rev.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: l.Digest})
	ref := meta.AsController(meta.TypedReferenceTo(p, v1.SchemeGroupVersion.WithKind(KindOf(p))))
	ref.BlockOwnerDeletion = new(true)
	rev.SetOwnerReferences([]metav1.OwnerReference{ref})

	rs := rev.GetPackageRevisionSpec()
	// The revision keeps the tag the user installed the package with,
	// including any digest it pins.
	rs.Package = plan.Ref(l.Source, l.Version)
	if src, ver, err := plan.ParseRef(p.GetPackageSpec().Package); err == nil && src == l.Source && ver == l.Version {
		rs.Package = p.GetPackageSpec().Package
	}
	rs.DesiredState = v1.PackageRevisionInactive
	rs.Revision = n
	rs.PackagePullSecrets = localRefs(l.Settings.PackagePullSecrets)
	rs.PackagePullPolicy = new(l.Settings.PackagePullPolicy)
	rs.IgnoreCrossplaneConstraints = new(l.Settings.IgnoreCrossplaneConstraints)
	rs.SkipDependencyResolution = new(l.Settings.SkipDependencyResolution)
	rs.CommonLabels = l.Settings.CommonLabels
	rs.CommonAnnotations = l.Settings.CommonAnnotations
	if rr, ok := rev.(v1.PackageRevisionWithRuntime); ok && l.Settings.RuntimeConfigName != "" {
		rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference = &v1.RuntimeConfigReference{Name: l.Settings.RuntimeConfigName}
	}
	return rev, nil
}

func localRefs(names []string) []corev1.LocalObjectReference {
	if len(names) == 0 {
		return nil
	}
	out := make([]corev1.LocalObjectReference, len(names))
	for i, n := range names {
		out[i] = corev1.LocalObjectReference{Name: n}
	}
	return out
}

// Needed returns the LockRevisions whose packages and revisions must exist:
// the active one, the one activating, and those that haven't started, newest
// first.
func Needed(all []v1alpha1.LockRevision) []v1alpha1.LockRevision {
	active := history.Active(all)
	var out []v1alpha1.LockRevision
	for _, lr := range history.Newest(all) {
		if active != nil && lr.GetName() == active.GetName() || history.IsActivating(&lr) || !history.IsStarted(&lr) && !meta.WasDeleted(&lr) {
			out = append(out, lr)
		}
	}
	return out
}

// MissingPackages returns the packages the package manager installs for the
// LockRevisions that need them, and that don't exist.
//
// While a LockRevision activates it may delete a package the active one locks,
// because it replaces it, so we only restore the active one's packages, for
// example one a user deleted, while nothing activates.
func MissingPackages(cp *ControlPlane) ([]v1.Package, error) {
	var out []v1.Package
	seen := map[plan.Key]bool{}
	activating := history.Activating(cp.LockRevisions) != nil
	active := history.Active(cp.LockRevisions)
	for _, lr := range Needed(cp.LockRevisions) {
		if activating && active != nil && lr.GetName() == active.GetName() {
			continue
		}
		for _, l := range lr.Spec.Packages {
			k := plan.KeyOf(l)
			if l.InstalledBy != v1alpha1.InstalledByPackageManager || seen[k] || cp.Package(k) != nil {
				continue
			}
			seen[k] = true
			p, err := NewPackage(l)
			if err != nil {
				return nil, err
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// MissingRevisions returns the revisions the LockRevisions that need them
// lock, whose packages exist and which don't exist yet.
func MissingRevisions(cp *ControlPlane) ([]v1.PackageRevision, error) {
	var out []v1.PackageRevision
	seen := map[string]bool{}
	for _, lr := range Needed(cp.LockRevisions) {
		for _, l := range lr.Spec.Packages {
			if seen[l.Kind+"/"+l.Revision] || cp.Revision(l.Kind, l.Revision) != nil {
				continue
			}
			p := cp.Package(plan.KeyOf(l))
			if p == nil {
				// The package manager hasn't created it yet, or a user
				// deleted it.
				continue
			}
			seen[l.Kind+"/"+l.Revision] = true
			rev, err := NewRevision(p, l, nextRevision(cp, p))
			if err != nil {
				return nil, err
			}
			out = append(out, rev)
		}
	}
	return out, nil
}

// nextRevision returns the next revision number of a package.
func nextRevision(cp *ControlPlane, p v1.Package) int64 {
	var n int64
	for _, r := range cp.Revisions {
		if RevisionKindOf(r) == KindOf(p) && r.GetLabels()[v1.LabelParentPackage] == p.GetName() {
			n = max(n, r.GetPackageRevisionSpec().Revision)
		}
	}
	return n + 1
}

// Upgrade the packages the package manager installed whose spec.package
// doesn't name the version the active LockRevision installs, and return them.
// A package's version changes only once a LockRevision that changes it
// commits, so a package never claims a version that's awaiting approval or
// failed to activate.
//
// A Function without a source, which a Composition created, becomes the
// package manager's once a LockRevision that installs a dependency of that
// name commits.
func Upgrade(cp *ControlPlane) []v1.Package {
	var out []v1.Package
	for _, l := range history.Packages(history.Active(cp.LockRevisions)) {
		p := cp.Package(plan.KeyOf(l))
		if p == nil || l.InstalledBy != v1alpha1.InstalledByPackageManager {
			continue
		}
		sourceless := p.GetPackageSpec().Package == ""
		if !sourceless && (InstalledBy(p) != v1alpha1.InstalledByPackageManager || Edited(p)) {
			continue
		}
		ref := plan.Ref(l.Source, l.Version)
		if p.GetPackageSpec().Package == ref {
			continue
		}
		p.GetPackageSpec().Package = ref
		meta.AddLabels(p, map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
		meta.AddAnnotations(p, map[string]string{AnnotationInstalledPackage: ref})
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b v1.Package) int {
		return cmp.Or(cmp.Compare(KindOf(a), KindOf(b)), cmp.Compare(a.GetName(), b.GetName()))
	})
	return out
}

// Release the packages the package manager installed whose spec.package a
// user edited, by removing the label and annotation that say the package
// manager installed them, and return them.
func Release(cp *ControlPlane) []v1.Package {
	var out []v1.Package
	for _, p := range cp.Packages {
		if !Edited(p) {
			continue
		}
		meta.RemoveLabels(p, v1alpha1.LabelInstalledBy)
		meta.RemoveAnnotations(p, AnnotationInstalledPackage)
		out = append(out, p)
	}
	return out
}
