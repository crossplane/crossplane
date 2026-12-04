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
	"slices"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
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

// Access is the provider revisions whose APIs a provider revision may use,
// beyond its own.
type Access struct {
	// Write is the revisions of the providers it depends on. It may use
	// their APIs as it uses its own, for example to track its use of a
	// family provider's ProviderConfig.
	Write []string

	// Read is the revisions of the providers that share a dependency with
	// it, for example the other members of its provider family. It may
	// read their APIs, so it can resolve references to their resources.
	Read []string

	// Excluded is the sources of the providers it depends on whose APIs it
	// may not use, because they're from another registry or org.
	Excluded []string

	// Unresolved is true if it depends on a provider no LockRevision locks,
	// for example because adoption couldn't fetch the provider that
	// satisfies the dependency, or couldn't tell that one does.
	Unresolved bool
}

// Accesses returns the access of every provider revision the supplied
// LockRevisions lock.
//
// A provider depends on the provider that satisfies each of its provider
// dependencies, as its LockRevision records. A provider installed with
// skipDependencyResolution has no satisfied dependencies, so it depends on the
// provider from each repository it declares a dependency on, if its
// LockRevision locks one. A provider dependency that leads to no provider its
// LockRevision locks is unresolved.
//
// Any package can declare a dependency on any provider, and claim to be part of
// its family. A provider only gets access to the APIs of providers from the
// same registry and org as it, so a package can't gain access to another org's
// APIs by depending on them. Planning can satisfy a dependency with a provider
// from another registry, so Accesses records the dependencies it excludes.
func Accesses(lrs []v1alpha1.LockRevision) map[string]Access {
	out := map[string]Access{}
	for _, lr := range lrs {
		providers, dependsOn, unresolved := dependencies(lr)
		for name, p := range providers {
			a := out[p.Revision]
			a.Unresolved = a.Unresolved || unresolved[name]
			for other, o := range providers {
				switch {
				case other == name:
				case (OrgDiffer{}).Differs(p.Source, o.Source):
					if dependsOn[name][other] {
						a.Excluded = appendNew(a.Excluded, o.Source)
					}
				case dependsOn[name][other]:
					a.Write = appendNew(a.Write, o.Revision)
				case sharesDependency(dependsOn[name], dependsOn[other]):
					a.Read = appendNew(a.Read, o.Revision)
				}
			}
			out[p.Revision] = a
		}
	}
	return out
}

// dependencies returns the providers a LockRevision locks, by name, the names
// of the providers each depends on, and whether each depends on a provider the
// LockRevision doesn't lock.
func dependencies(lr v1alpha1.LockRevision) (providers map[string]v1alpha1.LockedPackage, dependsOn map[string]map[string]bool, unresolved map[string]bool) {
	providers = map[string]v1alpha1.LockedPackage{}
	repository := map[string][]string{}
	for _, p := range lr.Spec.Packages {
		if p.Kind != v1.ProviderKind {
			continue
		}
		providers[p.Name] = p
		repository[plan.Repository(p.Source)] = append(repository[plan.Repository(p.Source)], p.Name)
	}

	dependsOn = map[string]map[string]bool{}
	unresolved = map[string]bool{}
	for name, p := range providers {
		dependsOn[name] = map[string]bool{}
		for _, d := range p.Dependencies {
			if !isProvider(d) {
				continue
			}
			dep := d.SatisfiedBy
			if dep == "" {
				// Prefer a provider from the same registry and org,
				// whose APIs the provider may use.
				candidates := repository[plan.Repository(d.Package)]
				i := slices.IndexFunc(candidates, func(c string) bool { return !(OrgDiffer{}).Differs(p.Source, providers[c].Source) })
				switch {
				case i >= 0:
					dep = candidates[i]
				case len(candidates) > 0:
					dep = candidates[0]
				}
			}
			_, ok := providers[dep]
			switch {
			case !ok:
				unresolved[name] = true
			case dep != name:
				dependsOn[name][dep] = true
			}
		}
	}
	return providers, dependsOn, unresolved
}

// Defines returns the APIs each provider revision the supplied LockRevisions
// lock defines, as they record them: the names of the CRDs its CRDs and MRDs
// define.
//
// A revision a LockRevision hands a provider over from defines the APIs of the
// revision it hands over to, too. Its runtime runs until its hand-off, but
// activation makes the new revision the controller of those APIs first. The
// revision may be one no LockRevision locks, such as one adoption couldn't
// lock.
func Defines(lrs []v1alpha1.LockRevision) map[string][]string {
	out := map[string][]string{}
	for _, lr := range lrs {
		locked := history.Packages(&lr)
		for _, p := range lr.Spec.Packages {
			if p.Kind != v1.ProviderKind {
				continue
			}
			for _, api := range p.APIs {
				out[p.Revision] = appendNew(out[p.Revision], api)
			}
		}
		for _, ho := range lr.Status.HandOffs {
			if ho.Kind != v1.ProviderKind || ho.From == nil {
				continue
			}
			for _, api := range locked[plan.Key{Kind: ho.Kind, Name: ho.Name}].APIs {
				out[ho.From.Revision] = appendNew(out[ho.From.Revision], api)
			}
		}
	}
	return out
}

// Users returns the provider revisions that may use a provider revision's
// APIs.
func Users(as map[string]Access, revision string) []string {
	var out []string
	for rev, a := range as {
		if slices.Contains(a.Write, revision) || slices.Contains(a.Read, revision) {
			out = append(out, rev)
		}
	}
	return out
}

func sharesDependency(a, b map[string]bool) bool {
	for d := range a {
		if b[d] {
			return true
		}
	}
	return false
}

func appendNew(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

// isProvider returns true if a dependency is on a provider. Like planning, it
// prefers the dependency's kind to its deprecated type.
func isProvider(d v1alpha1.LockedDependency) bool {
	if d.Kind != nil {
		return *d.Kind == v1.ProviderKind
	}
	return d.Type != nil && *d.Type == v1.ProviderKind
}

// EnqueueRequestForUsers enqueues the provider revisions whose access depends
// on a change, as LockRevisions record it.
type EnqueueRequestForUsers struct {
	client client.Reader
}

// ForLockRevision enqueues every provider revision a LockRevision locks, or
// hands a provider over from.
func (e *EnqueueRequestForUsers) ForLockRevision(_ context.Context, obj client.Object) []reconcile.Request {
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
	for _, ho := range lr.Status.HandOffs {
		if ho.Kind == v1.ProviderKind && ho.From != nil {
			out = append(out, request(ho.From.Revision))
		}
	}
	return out
}

// ForProviderRevision enqueues the provider revisions that may use a provider
// revision's APIs.
func (e *EnqueueRequestForUsers) ForProviderRevision(ctx context.Context, obj client.Object) []reconcile.Request {
	return e.users(ctx, obj.GetName())
}

// ForCRD enqueues a CRD's owning revisions, and the revisions that may use
// their APIs.
func (e *EnqueueRequestForUsers) ForCRD(ctx context.Context, obj client.Object) []reconcile.Request {
	var out []reconcile.Request
	for _, owner := range obj.GetOwnerReferences() {
		if schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).GroupKind() != v1.ProviderRevisionGroupVersionKind.GroupKind() {
			continue
		}
		out = append(out, request(owner.Name))
		out = append(out, e.users(ctx, owner.Name)...)
	}
	return out
}

func (e *EnqueueRequestForUsers) users(ctx context.Context, revision string) []reconcile.Request {
	lrs := &v1alpha1.LockRevisionList{}
	if err := e.client.List(ctx, lrs); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, u := range Users(Accesses(Running(lrs.Items)), revision) {
		out = append(out, request(u))
	}
	return out
}

func request(name string) reconcile.Request {
	return reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}
}
