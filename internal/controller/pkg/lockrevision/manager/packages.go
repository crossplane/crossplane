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
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// AnnotationInstalledPackage records the spec.package the package manager last
// set on a package it installed. A package whose spec.package no longer
// matches it was edited by a user, and is user-installed from then on.
const AnnotationInstalledPackage = "pkg.crossplane.io/installed-package"

// newPackage returns an empty package of a kind.
func newPackage(kind string) v1.Package {
	switch kind {
	case plan.KindProvider:
		return &v1.Provider{}
	case plan.KindConfiguration:
		return &v1.Configuration{}
	default:
		return &v1.Function{}
	}
}

// ownerRef returns a controller reference to a package.
func ownerRef(p v1.Package) metav1.OwnerReference {
	gvk := v1.SchemeGroupVersion.WithKind(kindOf(p))
	ref := meta.AsController(meta.TypedReferenceTo(p, gvk))
	ref.BlockOwnerDeletion = new(true)
	return ref
}

// ensurePackage creates or updates a package the package manager installs. A
// package that replaces another inherits its settings. A Function with no
// source, which a Composition created for a function it references by OCI
// reference, is adopted.
func (r *Reconciler) ensurePackage(ctx context.Context, existing v1.Package, k plan.Key, ref string, from v1.Package) error {
	if existing == nil {
		p := newPackage(k.Kind)
		p.SetName(k.Name)
		p.SetLabels(map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
		p.SetAnnotations(map[string]string{AnnotationInstalledPackage: ref})
		if from != nil {
			inherit(p, from)
		}
		p.GetPackageSpec().Package = ref
		return errors.Wrapf(r.client.Create(ctx, p, client.FieldOwner(FieldOwner)), "cannot create %s", k)
	}

	spec := existing.GetPackageSpec()
	if spec.Package == ref && existing.GetLabels()[v1alpha1.LabelInstalledBy] == string(v1alpha1.InstalledByPackageManager) && existing.GetAnnotations()[AnnotationInstalledPackage] == ref {
		return nil
	}
	if spec.Package != "" && installedBy(existing) == v1alpha1.InstalledByUser {
		// A user's package. Planning never installs over one.
		return nil
	}
	patch := client.MergeFrom(existing.DeepCopyObject().(client.Object)) //nolint:forcetypeassert // A package is always a client.Object.
	meta.AddLabels(existing, map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
	meta.AddAnnotations(existing, map[string]string{AnnotationInstalledPackage: ref})
	spec.Package = ref
	return errors.Wrapf(r.client.Patch(ctx, existing, patch, client.FieldOwner(FieldOwner)), "cannot update %s", k)
}

// inherit copies the settings of a replaced package to its replacement.
func inherit(to, from v1.Package) {
	fs, ts := from.GetPackageSpec(), to.GetPackageSpec()
	ts.PackagePullSecrets = fs.PackagePullSecrets
	ts.PackagePullPolicy = fs.PackagePullPolicy
	ts.IgnoreCrossplaneConstraints = fs.IgnoreCrossplaneConstraints
	ts.SkipDependencyResolution = fs.SkipDependencyResolution
	ts.CommonLabels = fs.CommonLabels
	ts.CommonAnnotations = fs.CommonAnnotations
	ts.RevisionHistoryLimit = fs.RevisionHistoryLimit
	fr, ok := from.(v1.PackageWithRuntime)
	if !ok {
		return
	}
	if tr, ok := to.(v1.PackageWithRuntime); ok {
		tr.GetPackageRuntimeSpec().RuntimeConfigReference = fr.GetPackageRuntimeSpec().RuntimeConfigReference
	}
}

// release makes packages the package manager installed, whose spec.package a
// user edited, user-installed.
func (r *Reconciler) release(ctx context.Context, s *snapshot) error {
	for _, p := range s.packages {
		if installedBy(p) != v1alpha1.InstalledByPackageManager {
			continue
		}
		installed, ok := p.GetAnnotations()[AnnotationInstalledPackage]
		if !ok || installed == p.GetPackageSpec().Package {
			continue
		}
		patch := client.MergeFrom(p.DeepCopyObject().(client.Object)) //nolint:forcetypeassert // A package is always a client.Object.
		meta.RemoveLabels(p, v1alpha1.LabelInstalledBy)
		meta.RemoveAnnotations(p, AnnotationInstalledPackage)
		if err := r.client.Patch(ctx, p, patch, client.FieldOwner(FieldOwner)); err != nil {
			return errors.Wrapf(err, "cannot make %s %s user-installed", kindOf(p), p.GetName())
		}
	}
	return nil
}
