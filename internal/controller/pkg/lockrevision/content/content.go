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

// Package content reads what packages contain: their metadata, and the
// objects they install.
package content

import (
	"context"
	"net/http"
	"slices"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	xpv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/managed"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/converter"
)

// Kinds of object a package installs that define APIs.
var (
	CRD = schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}           //nolint:gochecknoglobals // Treated as a constant.
	MRD = schema.GroupKind{Group: "apiextensions.crossplane.io", Kind: "ManagedResourceDefinition"}   //nolint:gochecknoglobals // Treated as a constant.
	XRD = schema.GroupKind{Group: "apiextensions.crossplane.io", Kind: "CompositeResourceDefinition"} //nolint:gochecknoglobals // Treated as a constant.
)

// Installs returns the kinds of object a kind of package installs. A function
// package's CRDs describe its input, and it installs nothing.
func Installs(kind string) map[schema.GroupKind]bool {
	switch kind {
	case plan.KindProvider:
		return map[schema.GroupKind]bool{
			CRD: true, MRD: true,
			{Group: "admissionregistration.k8s.io", Kind: "ValidatingWebhookConfiguration"}: true,
			{Group: "admissionregistration.k8s.io", Kind: "MutatingWebhookConfiguration"}:   true,
		}
	case plan.KindConfiguration:
		return map[schema.GroupKind]bool{
			XRD: true,
			{Group: "apiextensions.crossplane.io", Kind: "Composition"}:                     true,
			{Group: "apiextensions.crossplane.io", Kind: "ManagedResourceActivationPolicy"}: true,
			{Group: "ops.crossplane.io", Kind: "Operation"}:                                 true,
			{Group: "ops.crossplane.io", Kind: "CronOperation"}:                             true,
			{Group: "ops.crossplane.io", Kind: "WatchOperation"}:                            true,
		}
	}
	return nil
}

// IsSchema returns true if objects of the kind define an API.
func IsSchema(gk schema.GroupKind) bool {
	return gk == CRD || gk == MRD || gk == XRD
}

// A Package that has been fetched and parsed.
type Package struct {
	// Digest of the package.
	Digest string

	// ResolvedSource is the package's source after ImageConfig rewriting.
	ResolvedSource string

	// AppliedImageConfigs are the ImageConfigs the fetch applied.
	AppliedImageConfigs []xpkg.ImageConfig

	// Meta is the package's metadata.
	Meta pkgmetav1.Pkg

	// Objects the package installs, as unstructured objects. Managed
	// resource CRDs in a provider are converted to MRDs.
	Objects []*unstructured.Unstructured
}

// Kind returns the kind of package.
func (p *Package) Kind() string {
	switch p.Meta.(type) {
	case *pkgmetav1.Provider:
		return plan.KindProvider
	case *pkgmetav1.Configuration:
		return plan.KindConfiguration
	case *pkgmetav1.Function:
		return plan.KindFunction
	}
	return ""
}

// APIs returns the names of the CRDs the package's CRDs, MRDs, and XRDs
// define, sorted.
func (p *Package) APIs() []string {
	var out []string //nolint:prealloc // A package that defines no APIs has none, not an empty list.
	for _, o := range p.Objects {
		out = append(out, APIsOf(o)...)
	}
	slices.Sort(out)
	return out
}

// APIsOf returns the names of the CRDs an object defines. A CRD or MRD defines
// a CRD with its own name. An XRD defines one with its own name, and one for
// its claim if it offers one. Other objects define none.
func APIsOf(o *unstructured.Unstructured) []string {
	gk := o.GroupVersionKind().GroupKind()
	if !IsSchema(gk) {
		return nil
	}
	out := []string{o.GetName()}
	if gk != XRD {
		return out
	}
	if plural, _, _ := unstructured.NestedString(o.Object, "spec", "claimNames", "plural"); plural != "" {
		group, _, _ := unstructured.NestedString(o.Object, "spec", "group")
		out = append(out, plural+"."+group)
	}
	return out
}

// Contents returns what the planner needs to know about the package.
func (p *Package) Contents() plan.Contents {
	c := plan.Contents{Digest: p.Digest, Kind: p.Kind(), Dependencies: p.Meta.GetDependencies(), APIs: p.APIs(), Objects: p.Objects}
	if cs := p.Meta.GetCrossplaneConstraints(); cs != nil {
		c.Crossplane = cs.Version
	}
	return c
}

// A Fetcher fetches packages.
type Fetcher interface {
	// Fetch the package at the supplied reference.
	Fetch(ctx context.Context, ref string, pullSecrets ...string) (*Package, error)
}

// A FetcherFn is a function that satisfies Fetcher.
type FetcherFn func(ctx context.Context, ref string, pullSecrets ...string) (*Package, error)

// Fetch the package at the supplied reference.
func (fn FetcherFn) Fetch(ctx context.Context, ref string, pullSecrets ...string) (*Package, error) {
	return fn(ctx, ref, pullSecrets...)
}

// A Registry fetches packages from OCI registries, and serves them to
// planning.
type Registry struct {
	client xpkg.Client
}

// NewRegistry returns a Registry that uses the supplied package client.
func NewRegistry(c xpkg.Client) *Registry {
	return &Registry{client: c}
}

// Fetch the package at the supplied reference. Fetching a reference by digest
// never asks the registry what a tag points to.
func (r *Registry) Fetch(ctx context.Context, ref string, pullSecrets ...string) (*Package, error) {
	p, err := r.client.Get(ctx, ref, xpkg.WithPullSecrets(pullSecrets...))
	if err != nil {
		return nil, err
	}
	if len(p.Package.GetMeta()) != 1 {
		return nil, errors.Errorf("package %s must have exactly one metadata object", ref)
	}
	meta, ok := xpkg.TryConvertToPkg(p.Package.GetMeta()[0], &pkgmetav1.Provider{}, &pkgmetav1.Configuration{}, &pkgmetav1.Function{})
	if !ok {
		return nil, errors.Errorf("package %s has unknown metadata", ref)
	}

	objs := p.GetObjects()
	if _, ok := meta.(*pkgmetav1.Provider); ok {
		// A provider that can start before its MRDs are active installs
		// its MRDs inactive.
		active := !pkgmetav1.CapabilitiesContainFuzzyMatch(meta.GetCapabilities(), pkgmetav1.ProviderCapabilitySafeStart)
		objs, err = converter.CustomToManagedResourceDefinitions(active, objs...)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot convert the CRDs of package %s to MRDs", ref)
		}
	}

	out := &Package{
		Digest:              p.Digest,
		ResolvedSource:      p.ResolvedSource,
		AppliedImageConfigs: p.AppliedImageConfigs,
		Meta:                meta,
		Objects:             make([]*unstructured.Unstructured, 0, len(objs)),
	}
	installs := Installs(out.Kind())
	for _, o := range objs {
		if !installs[o.GetObjectKind().GroupVersionKind().GroupKind()] {
			continue
		}
		u, err := ToUnstructured(o)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot read an object in package %s", ref)
		}
		out.Objects = append(out.Objects, u)
	}
	return out, nil
}

// Get what planning needs to know about the package at the supplied
// reference. The error wraps plan.ErrNotServed if the registry says the
// package doesn't exist.
func (r *Registry) Get(ctx context.Context, ref string, pullSecrets ...string) (plan.Contents, error) {
	p, err := r.Fetch(ctx, ref, pullSecrets...)
	if terr := (&transport.Error{}); errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
		return plan.Contents{}, notServedError{err}
	}
	if err != nil {
		return plan.Contents{}, err
	}
	return p.Contents(), nil
}

// notServedError is an error fetching a package the registry doesn't serve.
type notServedError struct{ error }

func (e notServedError) Unwrap() error { return e.error }

func (e notServedError) Is(target error) bool { return target == plan.ErrNotServed }

// Versions lists the tags of a repository.
func (r *Registry) Versions(ctx context.Context, source string, pullSecrets ...string) ([]string, error) {
	return r.client.ListVersions(ctx, source, xpkg.WithPullSecrets(pullSecrets...))
}

// ToUnstructured converts an object a package installs to an unstructured
// object that holds only the fields the package sets. It drops status and
// empty metadata, so applying it claims no fields the package doesn't set.
func ToUnstructured(o runtime.Object) (*unstructured.Unstructured, error) {
	gvk := o.GetObjectKind().GroupVersionKind()
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(o)
	if err != nil {
		return nil, err
	}
	delete(m, "status")
	if md, ok := m["metadata"].(map[string]any); ok {
		delete(md, "creationTimestamp")
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(gvk)
	return u, nil
}

// RenderCRDs returns the CRDs that a CRD, MRD, or XRD defines. A CRD defines
// itself. An MRD defines one CRD. An XRD defines a CRD for its composite
// resource, and one for its claim if it offers one.
func RenderCRDs(o *unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	switch o.GroupVersionKind().GroupKind() {
	case CRD:
		return []*unstructured.Unstructured{o}, nil
	case MRD:
		mrd := &extv1alpha1.ManagedResourceDefinition{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, mrd); err != nil {
			return nil, errors.Wrapf(err, "cannot read ManagedResourceDefinition %s", o.GetName())
		}
		crd, err := managed.CRDAsUnstructured(mrd)
		if err != nil {
			return nil, err
		}
		return []*unstructured.Unstructured{crd}, nil
	case XRD:
		x := o.DeepCopy()
		// The v2 API defaults an XRD's scope to Namespaced, and the v1 API
		// the renderer reads defaults it to LegacyCluster.
		if x.GroupVersionKind().Version == "v2" {
			if _, found, _ := unstructured.NestedString(x.Object, "spec", "scope"); !found {
				_ = unstructured.SetNestedField(x.Object, string(xpv1.CompositeResourceScopeNamespaced), "spec", "scope")
			}
		}
		xrd := &xpv1.CompositeResourceDefinition{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(x.Object, xrd); err != nil {
			return nil, errors.Wrapf(err, "cannot read CompositeResourceDefinition %s", o.GetName())
		}
		var crds []*extv1.CustomResourceDefinition
		crd, err := xcrd.ForCompositeResource(xrd)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot render the CRD of CompositeResourceDefinition %s", o.GetName())
		}
		crds = append(crds, crd)
		if xrd.OffersClaim() {
			claim, err := xcrd.ForCompositeResourceClaim(xrd)
			if err != nil {
				return nil, errors.Wrapf(err, "cannot render the claim CRD of CompositeResourceDefinition %s", o.GetName())
			}
			crds = append(crds, claim)
		}
		out := make([]*unstructured.Unstructured, 0, len(crds))
		for _, c := range crds {
			c.SetGroupVersionKind(extv1.SchemeGroupVersion.WithKind("CustomResourceDefinition"))
			u, err := ToUnstructured(c)
			if err != nil {
				return nil, err
			}
			out = append(out, u)
		}
		return out, nil
	}
	return nil, errors.Errorf("%s isn't a CRD, MRD, or XRD", o.GroupVersionKind().Kind)
}
