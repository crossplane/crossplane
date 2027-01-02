/*
Copyright 2020 The Crossplane Authors.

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

package revision

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/go-containerregistry/pkg/name"
	conregv1 "github.com/google/go-containerregistry/pkg/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/dag"
)

const (
	lockName = "lock"

	errNotMeta                   = "meta type is not a valid package"
	errGetOrCreateLock           = "cannot get or create lock"
	errInitDAG                   = "cannot initialize dependency graph from the packages in the lock"
	errFmtIncompatibleDependency = "incompatible dependencies: %s"
	errFmtMissingDependencies    = "missing dependencies: %+v"
	errDependencyNotInGraph      = "dependency is not present in graph"
	errDependencyNotLockPackage  = "dependency in graph is not a lock package"
)

// DependencyManager is a lock on packages.
type DependencyManager interface {
	Resolve(ctx context.Context, meta pkgmetav1.Pkg, pr v1.PackageRevision) (found, installed, invalid int, err error)
	RemoveSelf(ctx context.Context, pr v1.PackageRevision) error
}

// PackageDependencyManager is a resolver for packages.
type PackageDependencyManager struct {
	client      client.Client
	newDag      dag.NewDAGFn
	packageType schema.GroupVersionKind
	log         logging.Logger
}

// NewPackageDependencyManager creates a new PackageDependencyManager.
func NewPackageDependencyManager(c client.Client, nd dag.NewDAGFn, pkgType schema.GroupVersionKind, l logging.Logger) *PackageDependencyManager {
	return &PackageDependencyManager{
		client:      c,
		newDag:      nd,
		packageType: pkgType,
		log:         l,
	}
}

// Resolve resolves package dependencies.
func (m *PackageDependencyManager) Resolve(ctx context.Context, meta pkgmetav1.Pkg, pr v1.PackageRevision) (found, installed, invalid int, err error) { //nolint:gocognit // TODO(negz): Can this be refactored for less complexity?
	// If we are inactive, we don't need to resolve dependencies.
	if pr.GetDesiredState() == v1.PackageRevisionInactive {
		return 0, 0, 0, nil
	}

	// Copy package dependencies into Lock Dependencies.
	sources := make([]v1beta1.Dependency, len(meta.GetDependencies()))
	for i, dep := range meta.GetDependencies() {
		pdep := v1beta1.Dependency{}

		switch {
		// If the GVK and package are specified explicitly they take precedence.
		case dep.APIVersion != nil && dep.Kind != nil && dep.Package != nil:
			pdep.APIVersion = dep.APIVersion
			pdep.Kind = dep.Kind
			pdep.Package = *dep.Package
		case dep.Configuration != nil:
			pdep.Package = *dep.Configuration
			pdep.Type = ptr.To(v1beta1.ConfigurationPackageType)
		case dep.Provider != nil:
			pdep.Package = *dep.Provider
			pdep.Type = ptr.To(v1beta1.ProviderPackageType)
		case dep.Function != nil:
			pdep.Package = *dep.Function
			pdep.Type = ptr.To(v1beta1.FunctionPackageType)
		default:
			return 0, 0, 0, errors.Errorf("encountered an invalid dependency: package dependencies must specify either a valid type, or an explicit apiVersion, kind, and package")
		}

		pdep.Constraints = dep.Version
		sources[i] = pdep
	}

	found = len(sources)

	// Get the lock.
	lock := &v1beta1.Lock{}

	err = m.client.Get(ctx, types.NamespacedName{Name: lockName}, lock)
	if kerrors.IsNotFound(err) {
		lock.Name = lockName
		err = m.client.Create(ctx, lock, &client.CreateOptions{})
	}

	if err != nil {
		return found, installed, invalid, errors.Wrap(err, errGetOrCreateLock)
	}

	prRef, err := name.ParseReference(pr.GetSource(), name.StrictValidation)
	if err != nil {
		return found, installed, invalid, err
	}

	d := m.newDag()

	implied, err := d.Init(dag.PackagesToNodes(lock.Packages...))
	if err != nil {
		return found, installed, invalid, errors.Wrap(err, errInitDAG)
	}

	lockRef := xpkg.ParsePackageSourceFromReference(prRef)
	// NOTE(hasheddan): consider adding health of package to lock so that it can
	// be rolled up to any dependent packages.
	self := v1beta1.LockPackage{
		APIVersion:   new(m.packageType.GroupVersion().String()),
		Kind:         new(m.packageType.Kind),
		Name:         pr.GetName(),
		Source:       lockRef,
		Version:      prRef.Identifier(),
		Dependencies: sources,
	}

	// Delete packages in lock with same name and distinct source
	// This is a corner case when source is updated but image SHA is not (i.e. relocate same image
	// to another registry)
	for _, lp := range lock.Packages {
		if self.Name == lp.Name && matchesPackageType(m.packageType, lp) && self.Source != lp.Identifier() {
			m.log.Debug("Package with same name and type but different source exists in lock. Removing it.",
				"name", lp.Name,
				"type", ptr.Deref(lp.Type, "Unknown"),
				"old-source", lp.Identifier(),
				"new-source", self.Source,
			)

			if err := m.RemoveSelf(ctx, pr); err != nil {
				return found, installed, invalid, err
			}
			// refresh the lock to be in sync with the contents
			if err = m.client.Get(ctx, types.NamespacedName{Name: lockName}, lock); err != nil {
				return found, installed, invalid, err
			}

			implied, err = d.Init(dag.PackagesToNodes(lock.Packages...))
			if err != nil {
				return found, installed, invalid, errors.Wrap(err, errInitDAG)
			}

			break
		}
	}

	prExists := false
	for i, lp := range lock.Packages {
		if lp.Name == pr.GetName() && matchesPackageType(m.packageType, lp) {
			prExists = true

			if lp.Version != self.Version {
				// Version was updated without creating a new revision (e.g., because
				// there were no changes between two semvers). Update the lock to
				// reflect which version is installed, in case other packages are
				// depending on the new version.
				lock.Packages[i].Version = self.Version
				if err := m.client.Update(ctx, lock); err != nil {
					return found, installed, invalid, err
				}
				d.AddOrUpdateNodes(dag.PackagesToNodes(self)...)
			}

			break
		}
	}

	// If we don't exist in lock then we should add self.
	if !prExists {
		lock.Packages = append(lock.Packages, self)
		if err := m.client.Update(ctx, lock); err != nil {
			return found, installed, invalid, err
		}
		// Package may exist in the graph as a dependency, or may not exist at
		// all. We need to either convert it to a full node or add it.
		d.AddOrUpdateNodes(dag.PackagesToNodes(self)...)

		// If any direct dependencies are missing we skip checking for
		// transitive ones.
		var missing []dag.Node

		for _, dep := range self.Dependencies {
			if d.NodeExists(dep.Identifier()) {
				installed++
				continue
			}

			missing = append(missing, &dag.DependencyNode{Dependency: dep})
		}

		if installed != found {
			return found, installed, invalid, errors.Errorf(errFmtMissingDependencies, NDependenciesAndSomeMore(3, missing))
		}
	}

	// Trace our own dependencies rather than our node in the DAG. Other
	// installed versions of this package share our node, so tracing it would
	// walk the union of every installed version's dependencies.
	tree := map[string]dag.Node{}
	for _, dep := range self.Dependencies {
		tree[dep.Identifier()] = &dag.DependencyNode{Dependency: dep}

		t, err := d.TraceNode(dep.Identifier())
		if err != nil {
			return found, installed, invalid, err
		}

		maps.Copy(tree, t)
	}

	found = len(tree)
	installed = found
	// Check if any dependencies or transitive dependencies are missing (implied).
	var missing []dag.Node

	for _, imp := range implied {
		if _, ok := tree[imp.Identifier()]; ok {
			installed--

			missing = append(missing, imp)
		}
	}

	if len(missing) != 0 {
		return found, installed, invalid, errors.Errorf(errFmtMissingDependencies, NDependenciesAndSomeMore(3, missing))
	}

	// All of our dependencies and transitive dependencies must exist. Check
	// that neighbors have valid versions.
	var invalidDeps []string

	for _, dep := range self.Dependencies {
		n, err := d.GetNode(dep.Package)
		if err != nil {
			return found, installed, invalid, errors.New(errDependencyNotInGraph)
		}

		lp, ok := n.(*dag.PackageNode)
		if !ok {
			return found, installed, invalid, errors.New(errDependencyNotLockPackage)
		}

		versions := lp.GetVersions()

		// Check if the constraint is a digest, if so, compare it directly.
		if d, err := conregv1.NewHash(dep.Constraints); err == nil {
			if !slices.Contains(versions, d.String()) {
				return found, installed, invalid, errors.Errorf("existing package %s@%s is incompatible with constraint %s", lp.Identifier(), strings.Join(versions, ","), strings.TrimSpace(dep.Constraints))
			}

			continue
		}

		c, err := semver.NewConstraint(dep.Constraints)
		if err != nil {
			return found, installed, invalid, err
		}

		if !anyVersionSatisfies(versions, c) {
			s := fmt.Sprintf("existing package %s@%s", lp.Identifier(), strings.Join(versions, ","))
			if dep.Constraints != "" {
				s = fmt.Sprintf("%s is incompatible with constraint %s", s, strings.TrimSpace(dep.Constraints))
			}

			invalidDeps = append(invalidDeps, s)
		}
	}

	invalid = len(invalidDeps)
	if invalid > 0 {
		return found, installed, invalid, errors.Errorf(errFmtIncompatibleDependency, strings.Join(invalidDeps, "; "))
	}

	return found, installed, invalid, nil
}

// RemoveSelf removes a package from the lock.
func (m *PackageDependencyManager) RemoveSelf(ctx context.Context, pr v1.PackageRevision) error {
	// Get the lock.
	lock := &v1beta1.Lock{}

	err := m.client.Get(ctx, types.NamespacedName{Name: lockName}, lock)
	if kerrors.IsNotFound(err) {
		// If lock does not exist then we don't need to remove self.
		return nil
	}

	if err != nil {
		return err
	}

	// Find self and remove. If we don't exist, its a no-op.
	for i, lp := range lock.Packages {
		if lp.Name == pr.GetName() && matchesPackageType(m.packageType, lp) {
			m.log.Debug("Removing package revision from lock", "name", lp.Name)

			lock.Packages = append(lock.Packages[:i], lock.Packages[i+1:]...)

			return m.client.Update(ctx, lock)
		}
	}

	return nil
}

// anyVersionSatisfies reports whether any of the supplied versions satisfies
// the constraint. Versions that aren't valid semantic versions (e.g. digests)
// are skipped.
func anyVersionSatisfies(versions []string, c *semver.Constraints) bool {
	for _, v := range versions {
		sv, err := semver.NewVersion(v)
		if err != nil {
			continue
		}

		if c.Check(sv) {
			return true
		}
	}

	return false
}

func matchesPackageType(pkgType schema.GroupVersionKind, lp v1beta1.LockPackage) bool {
	if lp.APIVersion != nil && lp.Kind != nil {
		return *lp.APIVersion == pkgType.GroupVersion().String() && *lp.Kind == pkgType.Kind
	}
	if lp.Type != nil {
		return pkgType.GroupVersion().String() == v1.SchemeGroupVersion.String() && pkgType.Kind == string(*lp.Type)
	}
	return lp.APIVersion == nil && lp.Kind == nil
}

// NDependenciesAndSomeMore returns the first n dependencies in detail, and a
// summary of how many more exist.
func NDependenciesAndSomeMore(n int, d []dag.Node) string {
	out := make([]string, len(d))
	for i := range d {
		if d[i].GetConstraints() == "" {
			out[i] = fmt.Sprintf("%q", d[i].Identifier())
			continue
		}

		out[i] = fmt.Sprintf("%q (%s)", d[i].Identifier(), d[i].GetConstraints())
	}

	return resource.StableNAndSomeMore(n, out)
}
