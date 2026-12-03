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
	"net/http"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

// A Fetcher fetches packages, and lists the tags of their repositories.
type Fetcher interface {
	Fetch(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error)
	Versions(ctx context.Context, source string, pullSecrets ...string) ([]string, error)
}

// A Registry serves planning the packages a Fetcher fetches.
type Registry struct {
	fetcher Fetcher
}

// NewRegistry returns a Registry that fetches packages with the supplied
// Fetcher.
func NewRegistry(f Fetcher) *Registry {
	return &Registry{fetcher: f}
}

// Get the contents of a package. The error wraps plan.ErrNotServed if the
// registry says the package doesn't exist.
func (r *Registry) Get(ctx context.Context, ref string, pullSecrets ...string) (plan.Contents, error) {
	p, err := r.fetcher.Fetch(ctx, ref, pullSecrets...)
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
	return r.fetcher.Versions(ctx, source, pullSecrets...)
}

// A DryRunner applies an object without persisting it.
type DryRunner interface {
	DryRun(ctx context.Context, o *unstructured.Unstructured) error
}

// A Validator asks the API server whether it would accept what a package
// installs, as activation will apply it, and compares the package's schemas
// with those it replaces.
type Validator struct {
	client    client.Client
	dryRun    DryRunner
	namespace string
}

// NewValidator returns a Validator that dry-runs objects with the supplied
// DryRunner, and reads the CRDs MRDs and XRDs generate with the supplied
// client. Package runtimes run in the supplied namespace.
func NewValidator(c client.Client, d DryRunner, namespace string) *Validator {
	return &Validator{client: c, dryRun: d, namespace: namespace}
}

// Validate a change to a package. It dry-runs every object the package
// installs, and each stage of each schema change, and returns how each schema
// changes. That catches what activation can't undo: it applies some objects,
// like Compositions, only once it can no longer abort.
//
// Activation stages each schema from the one the API server serves, so we
// dry-run those stages. That schema may keep fields and versions an earlier
// LockRevision didn't contract. We return how each schema changes from the one
// the package it changes from installed, which is the change a user approves.
// Without that package, because the package is new or the registry no longer
// serves the version it changes from, we return how each changes from the one
// the API server serves.
func (v *Validator) Validate(ctx context.Context, k plan.Key, from, to *plan.Contents) ([]v1alpha1.SchemaChange, error) {
	var out []v1alpha1.SchemaChange
	for _, o := range to.Objects {
		// Owner references don't matter to a dry run, but the webhooks
		// an object calls do. The webhook's certificate may not exist
		// yet, and the API server doesn't validate it.
		o, err := v.withWebhook(k, o)
		if err != nil {
			return nil, err
		}
		if !content.IsSchema(o.GroupVersionKind().GroupKind()) {
			if err := v.dryRun.DryRun(ctx, o); err != nil {
				return nil, errors.Wrapf(err, "%s would install an invalid %s %s", k, o.GetKind(), o.GetName())
			}
			continue
		}

		live, err := apply.Live(ctx, v.client, o)
		if err != nil {
			return nil, err
		}
		prev := live
		if from != nil {
			prev = find(from, o)
		}
		if live, err = v.withWebhook(k, live); err != nil {
			return nil, err
		}

		// Dry-run each stage the change applies, with the MRD state
		// activation applies.
		for _, stage := range []*unstructured.Unstructured{schema.Expand(live, o), schema.Promote(live, o)} {
			if stage.GroupVersionKind().GroupKind() == content.MRD {
				apply.SetMRDState(stage, live != nil && apply.IsActiveMRD(live))
			}
			if err := v.dryRun.DryRun(ctx, stage); err != nil {
				return nil, errors.Wrapf(err, "%s would install an invalid %s %s", k, o.GetKind(), o.GetName())
			}
		}

		changes, err := v.validateGenerated(ctx, k, prev, o)
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	}
	return out, nil
}

// validateGenerated dry-runs the CRDs a schema object generates, and returns
// how they change from those the supplied previous schema object generates. A
// CRD generates itself.
func (v *Validator) validateGenerated(ctx context.Context, k plan.Key, prev, o *unstructured.Unstructured) ([]v1alpha1.SchemaChange, error) {
	crds, err := content.RenderCRDs(o)
	if err != nil {
		return nil, errors.Wrapf(err, "%s has an invalid %s %s", k, o.GetKind(), o.GetName())
	}
	var prevCRDs []*unstructured.Unstructured
	if prev != nil {
		if prevCRDs, err = content.RenderCRDs(prev); err != nil {
			return nil, errors.Wrapf(err, "%s has an invalid %s %s installed", k, prev.GetKind(), prev.GetName())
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
			// The generated CRD must apply too.
			if err := v.dryRunGenerated(ctx, crd); err != nil {
				return nil, errors.Wrapf(err, "%s would generate an invalid CustomResourceDefinition %s", k, crd.GetName())
			}
		}
		out = append(out, schema.Diff(crd.GetName(), was, crd)...)
	}
	return out, nil
}

// dryRunGenerated dry-runs a CRD another controller generates. If the CRD
// exists we dry-run an update of it as that controller would, promoted from
// the live CRD so it still serves every version that may hold objects. The API
// server checks the change against what's stored.
func (v *Validator) dryRunGenerated(ctx context.Context, crd *unstructured.Unstructured) error {
	crd = crd.DeepCopy()
	crd.SetOwnerReferences(nil)
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(crd.GroupVersionKind())
	err := v.client.Get(ctx, types.NamespacedName{Name: crd.GetName()}, live)
	if kerrors.IsNotFound(err) {
		return v.dryRun.DryRun(ctx, crd)
	}
	if err != nil {
		return errors.Wrapf(err, "cannot get CustomResourceDefinition %s", crd.GetName())
	}
	spec, _, _ := unstructured.NestedMap(schema.Promote(live, crd).Object, "spec")
	_ = unstructured.SetNestedMap(live.Object, spec, "spec")
	return v.client.Update(ctx, live, client.DryRunAll)
}

// withWebhook returns a copy of an object that calls the package's webhook as
// it will be installed.
func (v *Validator) withWebhook(k plan.Key, o *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if o == nil || !apply.NeedsCA(o) {
		return o, nil
	}
	out := o.DeepCopy()
	return out, apply.InjectWebhook(out, nil, k.Kind, k.Name, k.Name, v.namespace)
}

// find the object in a package with the same kind and name as the supplied
// one.
func find(c *plan.Contents, o *unstructured.Unstructured) *unstructured.Unstructured {
	if c == nil {
		return nil
	}
	for _, co := range c.Objects {
		if co.GroupVersionKind().GroupKind() == o.GroupVersionKind().GroupKind() && co.GetName() == o.GetName() {
			return co
		}
	}
	return nil
}
