/*
Copyright 2020 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing perimpliedions and
limitations under the License.
*/

// Package resolver implements the Crossplane Package Lock controller.
package resolver

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/go-containerregistry/pkg/name"
	conregv1 "github.com/google/go-containerregistry/pkg/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
	internaldag "github.com/crossplane/crossplane/v2/internal/dag"
	"github.com/crossplane/crossplane/v2/internal/features"
	"github.com/crossplane/crossplane/v2/internal/imageconfig"
)

const (
	reconcileTimeout = 1 * time.Minute

	packageTagFmt    = "%s:%s"
	packageDigestFmt = "%s@%s"
)

const (
	lockName  = "lock"
	finalizer = "lock.pkg.crossplane.io"

	errGetLock                = "cannot get package lock"
	errAddFinalizer           = "cannot add lock finalizer"
	errRemoveFinalizer        = "cannot remove lock finalizer"
	errBuildDAG               = "cannot build DAG"
	errSortDAG                = "cannot sort DAG"
	errFmtMissingDependency   = "missing package (%s) is not a dependency"
	errInvalidConstraint      = "version constraint on dependency is invalid"
	errInvalidDependency      = "dependency package is not valid"
	errFindDependency         = "cannot find dependency version to install"
	errFetchTags              = "cannot fetch dependency package tags"
	errFindDependencyUpgrade  = "cannot find dependency version to upgrade"
	errFmtNoValidVersion      = "dependency (%s) does not have a valid version to upgrade that satisfies all constraints. If there is a valid version that requires downgrade, manual intervention is required. Constraints: %v"
	errGetDependency          = "cannot get dependency package"
	errConstructDependency    = "cannot construct dependency package"
	errPackageName            = "cannot determine dependency package name"
	errCreateDependency       = "cannot create dependency package"
	errUpdateDependency       = "cannot update dependency package"
	errFmtDiffConstraintTypes = "a dependency package has different types of parent constraints (%v)"
	errFmtDiffDigests         = "a dependency package has different digests in parent constraints (%v)"
	errCannotUpdateStatus     = "cannot update status"
)

// ReconcilerOption is used to configure the Reconciler.
type ReconcilerOption func(*Reconciler)

// WithLogger specifies how the Reconciler should log messages.
func WithLogger(log logging.Logger) ReconcilerOption {
	return func(r *Reconciler) {
		r.log = log
	}
}

// WithFinalizer specifies how the Reconciler should finalize package revisions.
func WithFinalizer(f resource.Finalizer) ReconcilerOption {
	return func(r *Reconciler) {
		r.lock = f
	}
}

// WithNewDagFn specifies how the Reconciler should build its dependency graph.
func WithNewDagFn(f internaldag.NewDAGFn) ReconcilerOption {
	return func(r *Reconciler) {
		r.newDag = f
	}
}

// WithClient specifies the xpkg.Client the Reconciler should use to list
// package versions. The Client handles ImageConfig path rewriting and pull
// secrets transparently.
func WithClient(c xpkg.Client) ReconcilerOption {
	return func(r *Reconciler) {
		r.pkg = c
	}
}

// A PackageNamer returns the object name to use for the package created for a
// dependency, and the name of the ImageConfig that determined it, if any.
type PackageNamer interface {
	Name(ctx context.Context, ref name.Reference) (objName, imageConfig string, err error)
}

// WithPackageNamer specifies how the Reconciler should name the packages it
// creates for dependencies.
func WithPackageNamer(n PackageNamer) ReconcilerOption {
	return func(r *Reconciler) {
		r.namer = n
	}
}

// WithFeatures specifies which feature flags should be enabled.
func WithFeatures(f *feature.Flags) ReconcilerOption {
	return func(r *Reconciler) {
		r.features = f
	}
}

// WithDowngradesEnabled sets whether upgrades are enabled or not.
func WithDowngradesEnabled() ReconcilerOption {
	return func(r *Reconciler) {
		r.downgradesEnabled = true
	}
}

// Reconciler reconciles packages.
type Reconciler struct {
	kube       client.Client
	pkg        xpkg.Client
	log        logging.Logger
	lock       resource.Finalizer
	newDag     internaldag.NewDAGFn
	namer      PackageNamer
	features   *feature.Flags
	conditions conditions.Manager

	downgradesEnabled bool
}

// Setup adds a controller that reconciles the Lock.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	name := "packages/" + strings.ToLower(v1beta1.LockGroupKind)

	opts := []ReconcilerOption{
		WithLogger(o.Logger.WithValues("controller", name)),
		WithClient(o.Client),
		WithFeatures(o.Features),
	}

	if o.Features.Enabled(features.EnableAlphaDependencyVersionUpgrades) {
		opts = append(opts, WithNewDagFn(internaldag.NewUpgradingMapDag))

		if o.Features.Enabled(features.EnableAlphaDependencyVersionDowngrades) {
			opts = append(opts, WithDowngradesEnabled())
		}
	}

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1beta1.Lock{}).
		Watches(&v1.ConfigurationRevision{}, handler.EnqueueRequestsFromMapFunc(ForName(lockName))).
		Watches(&v1.ProviderRevision{}, handler.EnqueueRequestsFromMapFunc(ForName(lockName))).
		Watches(&v1.FunctionRevision{}, handler.EnqueueRequestsFromMapFunc(ForName(lockName))).
		// Ideally we should enqueue only if the ImageConfig applies to a
		// package in the Lock which would require getting/parsing the Lock and
		// checking the source of each package against the prefixes in the
		// ImageConfig. However, this is a bit more complex than needed, and we
		// don't expect to have many ImageConfigs so we just enqueue for all
		// ImageConfigs that are relevant to the resolver.
		Watches(&v1beta1.ImageConfig{}, handler.EnqueueRequestsFromMapFunc(ForName(lockName, FilteredByAll(HasPullSecret(), HasPackageName())))).
		WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(NewReconciler(mgr, opts...)))
}

// NewReconciler creates a new lock dependency reconciler.
func NewReconciler(mgr manager.Manager, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		kube:       mgr.GetClient(),
		lock:       resource.NewAPIFinalizer(mgr.GetClient(), finalizer),
		log:        logging.NewNopLogger(),
		newDag:     internaldag.NewMapDag,
		namer:      imageconfig.NewNamer(mgr.GetClient()),
		conditions: conditions.ObservedGenerationPropagationManager{},
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

// Reconcile the lock by resolving dependencies.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit // we need to handle both pkg installation and upgrade scenarios now
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()

	lock := &v1beta1.Lock{}
	if err := r.kube.Get(ctx, req.NamespacedName, lock); err != nil {
		// There's no need to requeue if we no longer exist. Otherwise
		// we'll be requeued implicitly because we return an error.
		log.Debug(errGetLock, "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), errGetLock)
	}

	status := r.conditions.For(lock)

	// If no packages exist in Lock then we remove finalizer and wait until
	// a package is added to reconcile again. This allows for cleanup of the
	// Lock when uninstalling Crossplane after all packages have already
	// been uninstalled.
	if len(lock.Packages) == 0 {
		if err := r.lock.RemoveFinalizer(ctx, lock); err != nil {
			log.Debug(errRemoveFinalizer, "error", err)

			if kerrors.IsConflict(err) {
				return reconcile.Result{RequeueAfter: time.Second}, nil
			}

			return reconcile.Result{}, errors.Wrap(err, errRemoveFinalizer)
		}

		lock.CleanConditions()

		return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, lock), errCannotUpdateStatus)
	}

	if err := r.lock.AddFinalizer(ctx, lock); err != nil {
		log.Debug(errAddFinalizer, "error", err)

		if kerrors.IsConflict(err) {
			return reconcile.Result{RequeueAfter: time.Second}, nil
		}

		return reconcile.Result{}, errors.Wrap(err, errAddFinalizer)
	}

	log = log.WithValues(
		"uid", lock.GetUID(),
		"version", lock.GetResourceVersion(),
		"name", lock.GetName(),
	)

	dag := r.newDag()

	// Ignore functions with only external revisions when resolving dependencies
	// to ensure we end up with a package manager managed version.
	packages, err := r.pruneExternalFunctions(ctx, lock.Packages)
	if err != nil {
		log.Debug(errGetDependency, "error", err)
		status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errGetDependency)))

		_ = r.kube.Status().Update(ctx, lock)

		return reconcile.Result{}, errors.Wrap(err, errGetDependency)
	}

	if r.features.Enabled(features.EnableAlphaDependencyVersionUpgrades) {
		// Filter packages to only include those that are roots (not installed
		// as a dependency) or match some current dependency. This prevents
		// "orphaned" packages with incompatible versions from blocking
		// resolution. We do this only when upgrades are enabled, since this
		// implicitly enables upgrades by ignoring outdated installed packages.
		packages = pruneOutdatedDependencies(packages)
	}

	implied, err := dag.Init(internaldag.PackagesToNodes(packages...))
	if err != nil {
		log.Debug(errBuildDAG, "error", err)
		status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errBuildDAG)))

		_ = r.kube.Status().Update(ctx, lock)

		return reconcile.Result{}, errors.Wrap(err, errBuildDAG)
	}

	// Make sure we don't have any cyclical imports. If we do, refuse to
	// install additional packages.
	_, err = dag.Sort()
	if err != nil {
		log.Debug(errSortDAG, "error", err)
		status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errSortDAG)))

		_ = r.kube.Status().Update(ctx, lock)

		return reconcile.Result{}, errors.Wrap(err, errSortDAG)
	}

	if len(implied) == 0 {
		status.MarkConditions(v1beta1.ResolutionSucceeded())
		return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, lock), errCannotUpdateStatus)
	}

	// If we are missing a node, we want to create it. The resolver never
	// modifies the Lock. We only create the first implied node as we will
	// be requeued when it adds itself to the Lock, at which point we will
	// check for missing nodes again.
	//
	// implied[0] is only ever anything but a *internaldag.DependencyNode if
	// there's a bug in the DAG implementation - PackageNode.Neighbors always
	// constructs DependencyNode values for implied dependencies. If that
	// invariant is ever violated, it's a programming error and we want to
	// panic loudly rather than fail resolution silently.
	dep := implied[0].(*internaldag.DependencyNode) //nolint:forcetypeassert // See above.

	depID := dep.Identifier()

	// NOTE(phisco): dependencies identifiers are without registry and tag, so we can't enforce strict validation.
	ref, err := name.ParseReference(depID)
	if err != nil {
		log.Debug(errInvalidDependency, "error", err)
		status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errInvalidDependency)))

		return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, lock), errCannotUpdateStatus)
	}

	var (
		pkg              *unstructured.Unstructured
		installedVersion string
	)

	if r.features.Enabled(features.EnableAlphaDependencyVersionUpgrades) {
		if pkg, installedVersion, err = r.findInstalledPackage(ctx, &dep.Dependency, ref); err != nil {
			log.Debug(errGetDependency, "error", err)
			status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errGetDependency)))

			_ = r.kube.Status().Update(ctx, lock)

			return reconcile.Result{}, errors.Wrap(err, errGetDependency)
		}
	}

	if pkg == nil {
		// At this point, we know that the dependency is either missing or does not satisfy the constraints.
		// Package does not exist. We need to create it.
		var addVer string
		if addVer, err = r.findDependencyVersionToInstall(ctx, &dep.Dependency, log, ref); err != nil {
			log.Debug(errFindDependency, "error", errors.Wrapf(err, depID, dep.Constraints))
			status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errFindDependency)))

			_ = r.kube.Status().Update(ctx, lock)

			return reconcile.Result{}, errors.Wrap(err, errFindDependency)
		}

		// NOTE(hasheddan): consider creating event on package revision
		// dictating constraints.
		if addVer == "" {
			log.Debug(errFindDependencyUpgrade, "error", errors.Errorf(errFmtNoValidVersion, depID, dep.Constraints))
			status.MarkConditions(v1beta1.ResolutionFailed(errors.Errorf(errFmtNoValidVersion, depID, dep.Constraints)))

			return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, lock), errCannotUpdateStatus)
		}

		// A package for this dependency may already be installed, just not at
		// a version that satisfies its constraints. We must not create a
		// second package for the same source, which would happen if the
		// existing package's name differs from the one we'd compute now -
		// e.g. because it was installed by hand, or because the ImageConfig
		// that named it was changed or deleted. Package names only apply when
		// a package is first created. When upgrades are enabled we already
		// looked for the package above.
		if !r.features.Enabled(features.EnableAlphaDependencyVersionUpgrades) {
			existing, installed, err := r.findInstalledPackage(ctx, &dep.Dependency, ref)
			if err != nil {
				log.Debug(errGetDependency, "error", err)
				status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errGetDependency)))

				_ = r.kube.Status().Update(ctx, lock)

				return reconcile.Result{}, errors.Wrap(err, errGetDependency)
			}

			if existing != nil {
				log.Debug("Dependency package is installed but does not satisfy its constraints, and dependency version upgrades are not enabled. Not creating another package for the same source.",
					"package", existing.GetName(),
					"installed-version", installed,
					"constraints", dep.Constraints)
				status.MarkConditions(v1beta1.ResolutionSucceeded())

				return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, lock), errCannotUpdateStatus)
			}
		}

		objName, icName, err := r.namer.Name(ctx, ref)
		if err != nil {
			log.Debug(errPackageName, "error", err)
			status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errPackageName)))

			_ = r.kube.Status().Update(ctx, lock)

			return reconcile.Result{}, errors.Wrap(err, errPackageName)
		}

		if icName != "" {
			log.Debug("Named dependency package using an ImageConfig", "image-config", icName, "package-name", objName)
		}

		pack, err := NewPackage(&dep.Dependency, addVer, ref, objName)
		if err != nil {
			log.Debug(errConstructDependency, "error", err)
			status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errConstructDependency)))

			_ = r.kube.Status().Update(ctx, lock)

			return reconcile.Result{}, errors.Wrap(err, errConstructDependency)
		}

		// Note that the lock does not own/control packages it creates. This is
		// so accidental or intentional deletion of the lock doesn't remove all
		// packages installed as dependencies.
		err = r.kube.Create(ctx, pack)
		if kerrors.IsAlreadyExists(err) {
			if pack.GroupVersionKind().GroupKind() == v1.FunctionGroupVersionKind.GroupKind() {
				// The package is a Function whose revisions are all managed
				// externally, so the package manager needs to adopt it.
				err = r.adoptExternalFunction(ctx, pack)
			}
		}
		if err != nil && !kerrors.IsAlreadyExists(err) {
			log.Debug(errCreateDependency, "error", err)
			status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errCreateDependency)))

			_ = r.kube.Status().Update(ctx, lock)

			return reconcile.Result{}, errors.Wrap(err, errCreateDependency)
		}

		status.MarkConditions(v1beta1.ResolutionSucceeded())

		return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, lock), errCannotUpdateStatus)
	}

	if !r.features.Enabled(features.EnableAlphaDependencyVersionUpgrades) {
		return reconcile.Result{}, nil
	}

	// The package is installed, but does not satisfy the constraints and
	// upgrade flag is enabled. We need to search for a new version that
	// satisfies all the constraints.

	n, err := dag.GetNode(depID)
	if err != nil {
		log.Debug(errInvalidDependency, "error", errors.Errorf(errFmtMissingDependency, depID))
		status.MarkConditions(v1beta1.ResolutionFailed(errors.Errorf(errFmtMissingDependency, depID)))

		_ = r.kube.Status().Update(ctx, lock)

		return reconcile.Result{}, errors.Errorf(errFmtMissingDependency, depID)
	}

	newVer, err := r.findDependencyVersionToUpdate(ctx, ref, installedVersion, n, log)
	if err != nil {
		log.Debug(errFindDependencyUpgrade, "error", errors.Wrapf(err, depID, dep.Constraints))
		status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errFindDependencyUpgrade)))

		_ = r.kube.Status().Update(ctx, lock)

		return reconcile.Result{}, errors.Wrap(err, errFindDependencyUpgrade)
	}

	// Update the package with the new version.
	format := packageTagFmt
	if strings.HasPrefix(newVer, "sha256:") {
		format = packageDigestFmt
	}

	_ = fieldpath.Pave(pkg.Object).SetString("spec.package", fmt.Sprintf(format, ref.String(), newVer))

	if err := r.kube.Update(ctx, pkg); err != nil {
		log.Debug(errUpdateDependency, "error", err)
		status.MarkConditions(v1beta1.ResolutionFailed(errors.Wrap(err, errUpdateDependency)))

		_ = r.kube.Status().Update(ctx, lock)

		return reconcile.Result{}, errors.Wrap(err, errUpdateDependency)
	}

	status.MarkConditions(v1beta1.ResolutionSucceeded())

	return reconcile.Result{}, errors.Wrap(r.kube.Status().Update(ctx, lock), errCannotUpdateStatus)
}

func (r *Reconciler) findDependencyVersionToInstall(ctx context.Context, dep *v1beta1.Dependency, log logging.Logger, ref name.Reference) (string, error) {
	var addVer string

	if digest, err := conregv1.NewHash(dep.Constraints); err == nil {
		log.Debug("package is pinned to a specific digest, skipping resolution")
		return digest.String(), nil
	}

	c, err := semver.NewConstraint(dep.Constraints)
	if err != nil {
		log.Debug(errInvalidConstraint, "error", err)
		return "", errors.Wrap(err, errInvalidConstraint)
	}

	// ListVersions handles ImageConfig path rewriting and pull secrets.
	versions, err := r.pkg.ListVersions(ctx, ref.String())
	if err != nil {
		log.Debug(errFetchTags, "error", err)
		return "", errors.Wrap(err, errFetchTags)
	}

	vs := []*semver.Version{}
	for _, tag := range versions {
		v, err := semver.NewVersion(tag)
		if err != nil {
			// We skip any tags that are not valid semantic versions.
			continue
		}

		// We also skip any tags that are incomplete semantic versions (e.g.,
		// "v1" will parse as "v1.0.0"). This prevents a "v1" tag, which may not
		// point to v1.0.0 of a package, from matching a "v1.0.0" constraint.
		if v.String() != strings.TrimPrefix(v.Original(), "v") {
			continue
		}

		vs = append(vs, v)
	}

	sort.Sort(semver.Collection(vs))

	for _, v := range vs {
		if c.Check(v) {
			addVer = v.Original()
		}
	}

	return addVer, nil
}

// findDependencyVersionToUpdate finds a valid version to update the dependency considering the parent constraints.
func (r *Reconciler) findDependencyVersionToUpdate(ctx context.Context, ref name.Reference, insVer string, dep internaldag.Node, log logging.Logger) (string, error) {
	// If there is a digest in the parent constraints, we need to make sure that all other parent constraints are the same.
	digest, err := findDigestToUpdate(dep)
	if err != nil {
		log.Debug("cannot find digest to update", "error", err)
		return "", err
	}

	if digest != "" {
		log.Debug("package is pinned to a specific digest, skipping resolution")
		return digest, nil
	}

	// ListVersions handles ImageConfig path rewriting and pull secrets.
	versions, err := r.pkg.ListVersions(ctx, ref.String())
	if err != nil {
		log.Debug(errFetchTags, "error", err)
		return "", errors.Wrap(err, errFetchTags)
	}

	availableVersions := make([]*semver.Version, 0, len(versions))
	for _, tag := range versions {
		v, err := semver.NewVersion(tag)
		if err != nil {
			// We skip any tags that are not valid semantic versions.
			continue
		}

		// We also skip any tags that are incomplete semantic versions (e.g.,
		// "v1" will parse as "v1.0.0"). This prevents a "v1" tag, which may not
		// point to v1.0.0 of a package, from being selected over the concrete
		// "v1.0.0" tag during an upgrade.
		if v.String() != strings.TrimPrefix(v.Original(), "v") {
			continue
		}

		availableVersions = append(availableVersions, v)
	}

	parentConstraints := make([]*semver.Constraints, 0, len(dep.GetParentConstraints()))
	for _, c := range dep.GetParentConstraints() {
		constraint, err := semver.NewConstraint(c)
		if err != nil {
			log.Debug(errInvalidConstraint, "error", err)
			return "", errors.Wrap(err, errInvalidConstraint)
		}

		parentConstraints = append(parentConstraints, constraint)
	}

	sort.Sort(semver.Collection(availableVersions))
	currentVersion := semver.MustParse(insVer)

	var targetVersion *semver.Version

	// We aim to find the lowest version that satisfies all parent constraints and is greater than the current version.
	for _, v := range availableVersions {
		valid := true

		for _, c := range parentConstraints {
			if !c.Check(v) {
				valid = false
				break
			}
		}

		// If we're upgrading, we target the first valid version that is greater than the current version.
		if (v.GreaterThan(currentVersion) || v.Equal(currentVersion)) && valid {
			return v.Original(), nil
		}

		// If we're downgrading, we target the largest valid version that is less than the current version.
		if r.downgradesEnabled && valid {
			targetVersion = v
		}
	}

	if targetVersion != nil {
		return targetVersion.Original(), nil
	}

	log.Debug(errFindDependencyUpgrade, "error", errors.Errorf(errFmtNoValidVersion, dep.Identifier(), dep.GetParentConstraints()))

	return "", errors.Errorf(errFmtNoValidVersion, dep.Identifier(), dep.GetParentConstraints())
}

// findDigestToUpdate returns the digest to update if all parent constraints are the same digest.
// It returns an error, if there is at least one digest which is different from other constraints.
func findDigestToUpdate(node internaldag.Node) (string, error) {
	foundDigest := ""
	foundVersion := false

	for _, c := range node.GetParentConstraints() {
		if d, err := conregv1.NewHash(c); err == nil {
			if foundDigest != "" && foundDigest != d.String() {
				return "", errors.Errorf(errFmtDiffDigests, node.GetParentConstraints())
			}

			foundDigest = d.String()
		} else {
			foundVersion = true
		}

		if foundVersion && foundDigest != "" {
			return "", errors.Errorf(errFmtDiffConstraintTypes, node.GetParentConstraints())
		}
	}

	if foundDigest != "" {
		return foundDigest, nil
	}

	return "", nil
}

// pruneOutdatedDependencies filters the lock to only include packages that
// either:
//
// 1. Are root packages (their source doesn't appear in any dependency list), OR
// 2. Match at least one dependency constraint from another package in the lock
//
// This prevents the reconciler from getting stuck trying to resolve orphaned
// packages with incompatible version constraints. Note that this is relevant
// only when upgrades are enabled, since otherwise the incompatible package
// can't be updated anyway.
func pruneOutdatedDependencies(pkgs []v1beta1.LockPackage) []v1beta1.LockPackage {
	if len(pkgs) == 0 {
		return pkgs
	}

	// Build a set of all package sources that are declared as dependencies,
	// with their constraints.
	depConstraints := make(map[string][]string)
	for _, pkg := range pkgs {
		for _, dep := range pkg.Dependencies {
			depConstraints[dep.Package] = append(depConstraints[dep.Package], dep.Constraints)
		}
	}

	var filtered []v1beta1.LockPackage
	for _, pkg := range pkgs {
		// Keep if it's a root package (source doesn't appear in any
		// dependency).
		if _, ok := depConstraints[pkg.Source]; !ok {
			filtered = append(filtered, pkg)
			continue
		}

		// Keep if it matches at least one dependency constraint.
		if matchesAnyConstraint(pkg.Version, depConstraints[pkg.Source]) {
			filtered = append(filtered, pkg)
		}
	}

	return filtered
}

func (r *Reconciler) pruneExternalFunctions(ctx context.Context, pkgs []v1beta1.LockPackage) ([]v1beta1.LockPackage, error) {
	filtered := make([]v1beta1.LockPackage, 0, len(pkgs))
	for _, pkg := range pkgs {
		ext, err := r.isExternalFunction(ctx, pkg)
		if err != nil {
			return nil, err
		}

		if !ext {
			filtered = append(filtered, pkg)
		}
	}

	return filtered, nil
}

func (r *Reconciler) isExternalFunction(ctx context.Context, pkg v1beta1.LockPackage) (bool, error) {
	if pkg.Type != nil && *pkg.Type != v1beta1.FunctionPackageType {
		return false, nil
	}
	if pkg.Kind != nil && *pkg.Kind != v1.FunctionKind {
		return false, nil
	}

	rev := &v1.FunctionRevision{}
	if err := r.kube.Get(ctx, client.ObjectKey{Name: pkg.Name}, rev); err != nil {
		return false, resource.IgnoreNotFound(err)
	}

	// Package manager revisions are controlled by package manager
	// Functions. Any other owner indicates an external revision.
	c := metav1.GetControllerOf(rev)
	if c == nil {
		return true, nil
	}
	gv, err := schema.ParseGroupVersion(c.APIVersion)
	if err != nil {
		return false, errors.Wrapf(err, "FunctionRevision %s has invalid owner reference", rev.Name)
	}
	return gv.Group != v1.FunctionGroupVersionKind.Group || c.Kind != v1.FunctionKind, nil
}

// adoptExternalFunction adopts an existing Function whose revisions are all
// managed externally (i.e. has no spec.package) into package management by
// setting its spec.package to that of the supplied package.
func (r *Reconciler) adoptExternalFunction(ctx context.Context, pkg *unstructured.Unstructured) error {
	fn := &v1.Function{}
	if err := r.kube.Get(ctx, client.ObjectKey{Name: pkg.GetName()}, fn); err != nil {
		return errors.Wrap(err, errGetDependency)
	}

	if fn.Spec.Package != "" {
		return nil
	}

	src, err := fieldpath.Pave(pkg.Object).GetString("spec.package")
	if err != nil {
		return errors.Wrap(err, errConstructDependency)
	}

	fn.Spec.Package = src
	// Strip any existing owner reference so that the function can't get
	// GCed. The package manager will clean it up later if needed.
	fn.SetOwnerReferences(nil)

	return r.kube.Update(ctx, fn)
}

// matchesAnyConstraint checks if a version matches a constraint.  Handles both
// semantic version constraints and digest pins.
func matchesAnyConstraint(version string, constraints []string) bool {
	// Check whether the version is a digest; if it is, it must exactly match
	// some constraint.
	if _, err := conregv1.NewHash(version); err == nil {
		return slices.Contains(constraints, version)
	}

	// Otherwise, we should have a semantic version and need to check each
	// constraint.
	v, err := semver.NewVersion(version)
	if err != nil {
		// Shouldn't happen, since the version was found in the lock and
		// therefore should be either a digest or a semver.
		return false
	}

	for _, constraint := range constraints {
		// Check if constraint is a digest, which can't match a semver.
		if _, err := conregv1.NewHash(constraint); err == nil {
			continue
		}

		c, err := semver.NewConstraint(constraint)
		if err != nil {
			// Invalid constraint - shouldn't happen, but let's ignore it.
			continue
		}

		if c.Check(v) {
			return true
		}
	}

	return false
}

// NewPackage creates a new package with the supplied object name from the given
// dependency and version.
func NewPackage(dep *v1beta1.Dependency, version string, ref name.Reference, objName string) (*unstructured.Unstructured, error) {
	pack := &unstructured.Unstructured{}
	pack.SetName(objName)

	format := packageTagFmt
	if strings.HasPrefix(version, "sha256:") {
		format = packageDigestFmt
	}

	_ = fieldpath.Pave(pack.Object).SetString("spec.package", fmt.Sprintf(format, ref.String(), version))

	switch {
	case dep.APIVersion != nil && dep.Kind != nil:
		pack.SetAPIVersion(*dep.APIVersion)
		pack.SetKind(*dep.Kind)
	case ptr.Deref(dep.Type, "") == v1beta1.ConfigurationPackageType:
		pack.SetAPIVersion(v1.ConfigurationGroupVersionKind.GroupVersion().String())
		pack.SetKind(v1.ConfigurationKind)
	case ptr.Deref(dep.Type, "") == v1beta1.ProviderPackageType:
		pack.SetAPIVersion(v1.ProviderGroupVersionKind.GroupVersion().String())
		pack.SetKind(v1.ProviderKind)
	case ptr.Deref(dep.Type, "") == v1beta1.FunctionPackageType:
		pack.SetAPIVersion(v1.FunctionGroupVersionKind.GroupVersion().String())
		pack.SetKind(v1.FunctionKind)
	default:
		return nil, errors.Errorf("encountered an invalid dependency: package dependencies must specify either a valid type, or an explicit apiVersion, kind, and package")
	}

	return pack, nil
}

// findInstalledPackage returns the installed package, if any, whose source is
// the supplied dependency reference, along with its installed version. Packages
// are matched by source rather than by name, since a package's name isn't
// guaranteed to be derivable from its source.
func (r *Reconciler) findInstalledPackage(ctx context.Context, dep *v1beta1.Dependency, ref name.Reference) (*unstructured.Unstructured, string, error) {
	l, err := NewPackageList(dep)
	if err != nil {
		return nil, "", err
	}

	if err := r.kube.List(ctx, l); err != nil {
		return nil, "", err
	}

	for i := range l.Items {
		p := &l.Items[i]
		// Packages in the lock are always referred to by their original
		// sources, without any ImageConfig rewriting applied, so we need to
		// match packages using spec.package rather than
		// status.resolvedPackage.
		source, _ := fieldpath.Pave(p.Object).GetString("spec.package")

		pref, err := name.ParseReference(source, name.StrictValidation)
		if err != nil {
			continue
		}

		if pref.Context().Name() != ref.Context().Name() {
			continue
		}

		installedVersion := pref.Identifier()
		// Use the resolved package for the installed version if it is set,
		// since the version could have been rewritten by an ImageConfig.
		if resolved, err := fieldpath.Pave(p.Object).GetString("status.resolvedPackage"); err == nil && resolved != "" {
			if rref, err := name.ParseReference(resolved, name.StrictValidation); err == nil {
				installedVersion = rref.Identifier()
			}
		}

		return p, installedVersion, nil
	}

	return nil, "", nil
}

// NewPackageList creates an empty package list suitable to get packages.
func NewPackageList(dep *v1beta1.Dependency) (*unstructured.UnstructuredList, error) {
	l := &unstructured.UnstructuredList{}

	switch {
	case dep.APIVersion != nil && dep.Kind != nil:
		l.SetAPIVersion(*dep.APIVersion)
		l.SetKind(*dep.Kind + "List")
	case ptr.Deref(dep.Type, "") == v1beta1.ConfigurationPackageType:
		l.SetAPIVersion(v1.ConfigurationGroupVersionKind.GroupVersion().String())
		l.SetKind(v1.ConfigurationKind + "List")
	case ptr.Deref(dep.Type, "") == v1beta1.ProviderPackageType:
		l.SetAPIVersion(v1.ProviderGroupVersionKind.GroupVersion().String())
		l.SetKind(v1.ProviderKind + "List")
	case ptr.Deref(dep.Type, "") == v1beta1.FunctionPackageType:
		l.SetAPIVersion(v1.FunctionGroupVersionKind.GroupVersion().String())
		l.SetKind(v1.FunctionKind + "List")
	default:
		return nil, errors.Errorf("encountered an invalid dependency: package dependencies must specify either a valid type, or an explicit apiVersion, kind, and package")
	}

	return l, nil
}
