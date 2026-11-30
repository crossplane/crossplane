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
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

// kindOf returns the kind of a package.
func kindOf(p v1.Package) string {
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

// SettingsOf returns the settings of a package that its revisions copy.
func SettingsOf(p v1.Package) plan.Settings {
	spec := p.GetPackageSpec()
	s := plan.Settings{
		PullSecrets:                 v1.RefNames(spec.PackagePullSecrets),
		PullPolicy:                  string(ptr.Deref(spec.PackagePullPolicy, corev1.PullIfNotPresent)),
		IgnoreCrossplaneConstraints: ptr.Deref(spec.IgnoreCrossplaneConstraints, false),
		SkipDependencyResolution:    ptr.Deref(spec.SkipDependencyResolution, false),
		CommonLabels:                spec.CommonLabels,
		CommonAnnotations:           spec.CommonAnnotations,
	}
	if pr, ok := p.(v1.PackageWithRuntime); ok {
		s.RuntimeConfig = "default"
		if ref := pr.GetPackageRuntimeSpec().RuntimeConfigReference; ref != nil && ref.Name != "" {
			s.RuntimeConfig = ref.Name
		}
	}
	return s
}

// RevisionSettingsOf returns the settings a package revision copied from its
// package.
func RevisionSettingsOf(r v1.PackageRevision) plan.Settings {
	spec := r.GetPackageRevisionSpec()
	s := plan.Settings{
		PullSecrets:                 v1.RefNames(spec.PackagePullSecrets),
		PullPolicy:                  string(ptr.Deref(spec.PackagePullPolicy, corev1.PullIfNotPresent)),
		IgnoreCrossplaneConstraints: ptr.Deref(spec.IgnoreCrossplaneConstraints, false),
		SkipDependencyResolution:    ptr.Deref(spec.SkipDependencyResolution, false),
		CommonLabels:                spec.CommonLabels,
		CommonAnnotations:           spec.CommonAnnotations,
	}
	if rr, ok := r.(v1.PackageRevisionWithRuntime); ok {
		s.RuntimeConfig = "default"
		if ref := rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference; ref != nil && ref.Name != "" {
			s.RuntimeConfig = ref.Name
		}
	}
	return s
}

// installedBy returns who installed a package.
func installedBy(p client.Object) v1alpha1.InstalledBy {
	if p.GetLabels()[v1alpha1.LabelInstalledBy] == string(v1alpha1.InstalledByPackageManager) {
		return v1alpha1.InstalledByPackageManager
	}
	return v1alpha1.InstalledByUser
}

// planPackage returns the planner's view of a package.
func planPackage(p v1.Package, refresh bool) plan.Package {
	spec := p.GetPackageSpec()
	return plan.Package{
		Kind:                   kindOf(p),
		Name:                   p.GetName(),
		Ref:                    spec.Package,
		InstalledBy:            installedBy(p),
		Settings:               SettingsOf(p),
		Manual:                 ptr.Deref(spec.RevisionActivationPolicy, v1.AutomaticActivation) == v1.ManualActivation,
		ApproveBreakingChanges: p.GetAnnotations()[v1alpha1.AnnotationApproveBreakingChanges],
		Refresh:                refresh && ptr.Deref(spec.PackagePullPolicy, corev1.PullIfNotPresent) == corev1.PullAlways,
		Frozen:                 meta.IsPaused(p),
	}
}

// A Fetcher fetches packages, and lists the tags of their repositories.
type Fetcher interface {
	Fetch(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error)
	Versions(ctx context.Context, source string, pullSecrets ...string) ([]string, error)
}

// A Registry adapts a package fetcher to the planner.
type Registry struct {
	ctx     context.Context //nolint:containedctx // The planner is synchronous, and its interface has no context.
	fetcher Fetcher
	secrets map[string][]string
}

// Get the contents of a package.
func (r *Registry) Get(ref string) (plan.Contents, error) {
	src, _, err := plan.ParseRef(ref)
	if err != nil {
		return plan.Contents{}, err
	}
	p, err := r.fetcher.Fetch(r.ctx, ref, r.secrets[src]...)
	if err != nil {
		return plan.Contents{}, err
	}
	return p.Contents(), nil
}

// Versions lists the tags of a repository.
func (r *Registry) Versions(source string) ([]string, error) {
	return r.fetcher.Versions(r.ctx, source, r.secrets[source]...)
}

// A Validator dry-runs the objects a candidate LockRevision changes, and
// compares their schemas with the installed ones.
type Validator struct {
	ctx     context.Context //nolint:containedctx // See Registry.
	client  client.Client
	fetcher Fetcher
	apply   *apply.Applier
	secrets map[string][]string
}

// Validate a candidate set of packages relative to a base set.
func (v *Validator) Validate(base, candidate []v1alpha1.LockedPackage) (plan.Validation, error) {
	before := map[plan.Key]v1alpha1.LockedPackage{}
	for _, p := range base {
		before[plan.KeyOf(p)] = p
	}
	out := plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{}}
	for _, p := range candidate {
		k := plan.KeyOf(p)
		b, existed := before[k]
		if existed && b.Revision == p.Revision {
			continue
		}
		if existed && b.Digest == p.Digest {
			// Only settings changed. Nothing installs differently.
			continue
		}
		nu, err := v.fetcher.Fetch(v.ctx, plan.Ref(p.Source, p.Digest), v.secrets[p.Source]...)
		if err != nil {
			return plan.Validation{}, errors.Wrapf(err, "cannot fetch %s", k)
		}
		var old *content.Package
		if existed {
			if old, err = v.fetcher.Fetch(v.ctx, plan.Ref(b.Source, b.Digest), v.secrets[b.Source]...); err != nil {
				return plan.Validation{}, errors.Wrapf(err, "cannot fetch installed %s", k)
			}
		}
		changes, err := v.validate(k, old, nu)
		if err != nil {
			return plan.Validation{}, err
		}
		if len(changes) > 0 {
			out.SchemaChanges[k] = changes
		}
	}
	return out, nil
}

// validate dry-runs a package's schemas as they'll be when the change commits,
// rendering MRDs and XRDs to the CRDs they generate, and returns how they
// change.
func (v *Validator) validate(k plan.Key, old, nu *content.Package) ([]v1alpha1.SchemaChange, error) {
	var out []v1alpha1.SchemaChange
	for _, o := range nu.Objects {
		if !content.IsSchema(o.GroupVersionKind().GroupKind()) {
			continue
		}
		var prev *unstructured.Unstructured
		if old != nil {
			for _, oo := range old.Objects {
				if oo.GroupVersionKind().GroupKind() == o.GroupVersionKind().GroupKind() && oo.GetName() == o.GetName() {
					prev = oo
				}
			}
		}

		// Owner references don't matter to a dry run, but the webhooks
		// the object and the CRDs it generates call do. The webhook's
		// certificate may not exist yet, and the API server doesn't
		// validate it.
		o, err := v.withWebhook(k, o)
		if err != nil {
			return nil, err
		}
		if prev, err = v.withWebhook(k, prev); err != nil {
			return nil, err
		}

		// Dry-run each stage the change applies.
		for _, stage := range []*unstructured.Unstructured{schema.Expand(prev, o), schema.Promote(prev, o)} {
			if err := v.dryRun(stage); err != nil {
				return nil, errors.Wrapf(err, "%s would install an invalid %s", k, o.GetKind())
			}
		}

		changes, err := v.validateGenerated(k, prev, o)
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	}
	return out, nil
}

// validateGenerated dry-runs the CRDs a schema object generates, and returns
// how they change. A CRD generates itself.
func (v *Validator) validateGenerated(k plan.Key, prev, o *unstructured.Unstructured) ([]v1alpha1.SchemaChange, error) {
	crds, err := content.RenderCRDs(o)
	if err != nil {
		return nil, errors.Wrapf(err, "%s has an invalid %s %s", k, o.GetKind(), o.GetName())
	}
	var prevCRDs []*unstructured.Unstructured
	if prev != nil {
		if prevCRDs, err = content.RenderCRDs(prev); err != nil {
			return nil, errors.Wrapf(err, "installed %s has an invalid %s %s", k, prev.GetKind(), prev.GetName())
		}
	}
	var out []v1alpha1.SchemaChange
	for _, crd := range crds {
		var was *unstructured.Unstructured
		for _, p := range prevCRDs {
			if p.GetName() == crd.GetName() {
				was = p
			}
		}
		if o.GroupVersionKind().GroupKind() != content.CRD {
			// The generated CRD must apply too. Dry-run its promoted
			// form, which still serves every version that may hold
			// objects.
			if err := v.dryRunGenerated(schema.Promote(was, crd)); err != nil {
				return nil, errors.Wrapf(err, "%s would generate an invalid CustomResourceDefinition %s", k, crd.GetName())
			}
		}
		out = append(out, schema.Diff(crd.GetName(), was, crd)...)
	}
	return out, nil
}

// withWebhook returns a copy of an object that calls the package's webhook as
// it will be installed.
func (v *Validator) withWebhook(k plan.Key, o *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if o == nil || !apply.NeedsCA(o) {
		return o, nil
	}
	out := o.DeepCopy()
	return out, apply.InjectWebhook(out, nil, k.Kind, k.Name, v.apply.Namespace())
}

func (v *Validator) dryRun(o *unstructured.Unstructured) error {
	return v.apply.DryRun(v.ctx, o)
}

// withoutOwners returns an object without owner references, which refer to
// objects a dry run doesn't create.
func withoutOwners(o *unstructured.Unstructured) *unstructured.Unstructured {
	out := o.DeepCopy()
	out.SetOwnerReferences(nil)
	return out
}

// dryRunGenerated dry-runs a CRD another controller generates. If the CRD
// exists we dry-run an update of it as that controller would, so the API
// server checks the change against what's stored.
func (v *Validator) dryRunGenerated(crd *unstructured.Unstructured) error {
	crd = withoutOwners(crd)
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(crd.GroupVersionKind())
	if err := v.client.Get(v.ctx, types.NamespacedName{Name: crd.GetName()}, live); err != nil {
		return v.apply.DryRun(v.ctx, crd)
	}
	d := live.DeepCopy()
	spec, _, _ := unstructured.NestedMap(crd.Object, "spec")
	_ = unstructured.SetNestedMap(d.Object, spec, "spec")
	return v.client.Update(v.ctx, d, client.DryRunAll)
}

// secretsBySource returns the pull secrets of each package's source.
func secretsBySource(pkgs []v1.Package) map[string][]string {
	out := map[string][]string{}
	for _, p := range pkgs {
		src, _, err := plan.ParseRef(p.GetPackageSpec().Package)
		if err != nil {
			continue
		}
		for _, s := range v1.RefNames(p.GetPackageSpec().PackagePullSecrets) {
			if !slices.Contains(out[src], s) {
				out[src] = append(out[src], s)
			}
		}
	}
	return out
}
