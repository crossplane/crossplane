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

package roles

import (
	"context"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/grant"
)

// Running returns the LockRevisions that decide which revisions run: the
// active one, and the one that's activating, if any. A LockRevision that awaits
// approval, or that a newer one superseded, grants nothing.
func Running(lrs []v1alpha1.LockRevision) []v1alpha1.LockRevision {
	var out []v1alpha1.LockRevision
	if a := history.Active(lrs); a != nil {
		out = append(out, *a)
	}
	if a := history.Activating(lrs); a != nil {
		out = append(out, *a)
	}
	return out
}

// Dependencies returns, for each provider revision the supplied LockRevisions
// install, the revisions of the providers that satisfy its dependencies.
func Dependencies(lrs []v1alpha1.LockRevision) map[string][]string {
	out := map[string][]string{}
	seen := map[[2]string]bool{}
	for _, lr := range lrs {
		providers := map[string]string{}
		for _, p := range lr.Spec.Packages {
			if p.Kind == v1.ProviderKind {
				providers[p.Name] = p.Revision
			}
		}
		for _, p := range lr.Spec.Packages {
			if p.Kind != v1.ProviderKind {
				continue
			}
			for _, d := range p.Dependencies {
				dep, ok := providers[d.SatisfiedBy]
				if !isProvider(d) || !ok || dep == p.Revision || seen[[2]string{p.Revision, dep}] {
					continue
				}
				seen[[2]string{p.Revision, dep}] = true
				out[p.Revision] = append(out[p.Revision], dep)
			}
		}
	}
	return out
}

// Dependents returns the provider revisions that depend on a provider revision.
func Dependents(deps map[string][]string, revision string) []string {
	var out []string
	for rev, ds := range deps {
		for _, d := range ds {
			if d == revision {
				out = append(out, rev)
			}
		}
	}
	return out
}

// isProvider returns true if a dependency is on a provider. Like planning, it
// prefers the dependency's kind to its deprecated type.
func isProvider(d v1alpha1.LockedDependency) bool {
	if d.Kind != nil {
		return *d.Kind == v1.ProviderKind
	}
	return d.Type != nil && *d.Type == v1.ProviderKind
}

// dependencyResources returns the resources defined by the providers a
// provider revision depends on.
func (r *Reconciler) dependencyResources(ctx context.Context, pr *v1.ProviderRevision) ([]Resource, error) {
	lrs := &v1alpha1.LockRevisionList{}
	if err := r.client.List(ctx, lrs); err != nil {
		return nil, errors.Wrap(err, "cannot list LockRevisions")
	}
	var out []Resource
	for _, name := range Dependencies(Running(lrs.Items))[pr.GetName()] {
		dep := &v1.ProviderRevision{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: name}, dep); err != nil {
			if client.IgnoreNotFound(err) == nil {
				// Watching ProviderRevisions reconciles this revision
				// again once the dependency's revision exists.
				continue
			}
			return nil, errors.Wrap(err, errGetPR)
		}
		crds, err := grant.OwnedCRDs(ctx, r.client, dep, v1.ProviderRevisionGroupVersionKind.GroupKind())
		if err != nil {
			return nil, err
		}
		out = append(out, DefinedResources(crds)...)
	}
	return out, nil
}

// EnqueueRequestForDependents enqueues provider revisions whose grants depend
// on a change, as LockRevisions record dependencies.
type EnqueueRequestForDependents struct {
	client client.Client
}

// ForLockRevision enqueues every provider revision a LockRevision installs.
func (e *EnqueueRequestForDependents) ForLockRevision(_ context.Context, obj client.Object) []reconcile.Request {
	lr, ok := obj.(*v1alpha1.LockRevision)
	if !ok {
		return nil
	}
	var out []reconcile.Request
	for _, p := range lr.Spec.Packages {
		if p.Kind == v1.ProviderKind {
			out = append(out, request(p.Revision))
		}
	}
	return out
}

// ForProviderRevision enqueues the provider revisions that depend on a
// provider revision.
func (e *EnqueueRequestForDependents) ForProviderRevision(ctx context.Context, obj client.Object) []reconcile.Request {
	return e.dependents(ctx, obj.GetName())
}

// ForCRD enqueues a CRD's owning revisions, and the revisions that depend on
// them.
func (e *EnqueueRequestForDependents) ForCRD(ctx context.Context, obj client.Object) []reconcile.Request {
	var out []reconcile.Request
	for _, owner := range obj.GetOwnerReferences() {
		if schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).GroupKind() != v1.ProviderRevisionGroupVersionKind.GroupKind() {
			continue
		}
		out = append(out, request(owner.Name))
		out = append(out, e.dependents(ctx, owner.Name)...)
	}
	return out
}

func (e *EnqueueRequestForDependents) dependents(ctx context.Context, revision string) []reconcile.Request {
	lrs := &v1alpha1.LockRevisionList{}
	if err := e.client.List(ctx, lrs); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, d := range Dependents(Dependencies(Running(lrs.Items)), revision) {
		out = append(out, request(d))
	}
	return out
}

func request(name string) reconcile.Request {
	return reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}
}
