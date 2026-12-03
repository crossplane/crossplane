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
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

var errBoom = errors.New("boom")

// Package sources.
const (
	nop      = "xpkg.crossplane.io/crossplane-contrib/provider-nop"
	platform = "xpkg.example.org/acme/platform"
	dummy    = "xpkg.crossplane.io/crossplane-contrib/function-dummy"
)

// Digests.
const (
	dNop030      = "sha256:3000000000000000000000000000000000000000000000000000000000000000"
	dNop040      = "sha256:4000000000000000000000000000000000000000000000000000000000000000"
	dPlatform100 = "sha256:a100000000000000000000000000000000000000000000000000000000000000"
	dPlatform110 = "sha256:a200000000000000000000000000000000000000000000000000000000000000"
	dDummy       = "sha256:f100000000000000000000000000000000000000000000000000000000000000"
)

// Revision names, as planning derives them from each package's name, digest,
// and settings. They're pinned rather than derived, as in the planner's
// tests.
const (
	rNop030       = "provider-nop-32aae76cee3d" // Default settings.
	rNop040       = "provider-nop-118ef4a88394" // Default settings.
	rNopCustom040 = "provider-nop-7fd3604ff3bf" // Runtime config custom.
	rPlatform100  = "platform-cbeac7f683de"
	rPlatform110  = "platform-574f5528aa41"
	rCCNop030     = "crossplane-contrib-provider-nop-56556c4af567"
	rCCNop040     = "crossplane-contrib-provider-nop-e5d95a2f7746"
	rDummy        = "function-dummy-60e31838e686"
)

// ccNop is the name the package manager derives for provider-nop.
const ccNop = "crossplane-contrib-provider-nop"

// t0 is when every test runs.
var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// Settings, as the API server defaults them.
var (
	runtimeDefaults = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default"}
	configDefaults  = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent"}
	runtimeCustom   = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}
)

var nopAPIs = []string{"nopresources.nop.crossplane.io"}

func locked(kind, name string, by v1alpha1.InstalledBy, source, ver, digest, rev string, s v1alpha1.PackageSettings, deps ...v1alpha1.LockedDependency) v1alpha1.LockedPackage {
	l := v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: kind, Name: name, InstalledBy: by, Source: source, Version: ver, Digest: digest, Revision: rev, Settings: s, Dependencies: deps}
	if kind == plan.KindProvider {
		l.APIs = nopAPIs
	}
	return l
}

// dependsOnNop is a dependency on provider-nop, satisfied by the package the
// package manager installed for it.
var dependsOnNop = v1alpha1.LockedDependency{Package: nop, Type: new(plan.KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: ccNop, MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}

// Locked packages.
var (
	lNop030       = locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, rNop030, runtimeDefaults)
	lNop040       = locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, rNop040, runtimeDefaults)
	lNopCustom040 = locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, rNopCustom040, runtimeCustom)
	lCCNop030     = locked(plan.KindProvider, ccNop, v1alpha1.InstalledByPackageManager, nop, "v0.3.0", dNop030, rCCNop030, runtimeDefaults)
	lCCNop040     = locked(plan.KindProvider, ccNop, v1alpha1.InstalledByPackageManager, nop, "v0.4.0", dNop040, rCCNop040, runtimeDefaults)
	lPlatform100  = locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.0.0", dPlatform100, rPlatform100, configDefaults, dependsOnNop)
	lPlatform110  = locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.1.0", dPlatform110, rPlatform110, configDefaults, dependsOnNop)
	lDummy        = locked(plan.KindFunction, "function-dummy", v1alpha1.InstalledByUser, dummy, "v0.4.0", dDummy, rDummy, runtimeDefaults)
)

// A pkgMod modifies a package.
type pkgMod func(v1.Package)

// installedByPM marks a package as installed by the package manager, at the
// supplied spec.package.
func installedByPM(ref string) pkgMod {
	return func(p v1.Package) {
		meta.AddLabels(p, map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
		meta.AddAnnotations(p, map[string]string{AnnotationInstalledPackage: ref})
	}
}

func paused() pkgMod {
	return func(p v1.Package) {
		meta.AddAnnotations(p, map[string]string{meta.AnnotationKeyReconciliationPaused: "true"})
	}
}

func deletedPkg() pkgMod {
	return func(p v1.Package) { p.SetDeletionTimestamp(&metav1.Time{Time: t0}) }
}

func createdPkg(t time.Time) pkgMod {
	return func(p v1.Package) { p.SetCreationTimestamp(metav1.NewTime(t)) }
}

func manual() pkgMod {
	return func(p v1.Package) { p.GetPackageSpec().RevisionActivationPolicy = new(v1.ManualActivation) }
}

func withGeneration(g int64) pkgMod {
	return func(p v1.Package) { p.SetGeneration(g) }
}

func withPkgConditions(c ...xpv2.Condition) pkgMod {
	return func(p v1.Package) { p.SetConditions(c...) }
}

func withPullPolicy(pp corev1.PullPolicy) pkgMod {
	return func(p v1.Package) { p.GetPackageSpec().PackagePullPolicy = &pp }
}

func withPullSecrets(names ...string) pkgMod {
	return func(p v1.Package) {
		for _, n := range names {
			p.GetPackageSpec().PackagePullSecrets = append(p.GetPackageSpec().PackagePullSecrets, corev1.LocalObjectReference{Name: n})
		}
	}
}

func withRuntimeConfig(name string) pkgMod {
	return func(p v1.Package) {
		p.(v1.PackageWithRuntime).GetPackageRuntimeSpec().RuntimeConfigReference = &v1.RuntimeConfigReference{Name: name}
	}
}

func withRevisionHistoryLimit(n int64) pkgMod {
	return func(p v1.Package) { p.GetPackageSpec().RevisionHistoryLimit = &n }
}

func setupPkg(p v1.Package, name, ref string, mods []pkgMod) {
	p.SetName(name)
	p.SetUID(types.UID(name))
	p.GetPackageSpec().Package = ref
	for _, m := range mods {
		m(p)
	}
}

func provider(name, ref string, mods ...pkgMod) *v1.Provider {
	p := &v1.Provider{}
	setupPkg(p, name, ref, mods)
	return p
}

func configuration(name, ref string, mods ...pkgMod) *v1.Configuration {
	p := &v1.Configuration{}
	setupPkg(p, name, ref, mods)
	return p
}

func function(name, ref string, mods ...pkgMod) *v1.Function {
	p := &v1.Function{}
	setupPkg(p, name, ref, mods)
	return p
}

// controllerRef returns a controller reference to a package of a kind.
func controllerRef(kind string, p metav1.Object) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: v1.SchemeGroupVersion.String(), Kind: kind, Name: p.GetName(), UID: p.GetUID(), Controller: new(true), BlockOwnerDeletion: new(true)}
}

// A revMod modifies a package revision.
type revMod func(v1.PackageRevision)

func activeRev() revMod {
	return func(r v1.PackageRevision) { r.GetPackageRevisionSpec().DesiredState = v1.PackageRevisionActive }
}

func healthyRev() revMod {
	return func(r v1.PackageRevision) { r.SetConditions(v1.RevisionHealthy(), v1.RuntimeHealthy()) }
}

// stoppedRev is an inactive revision whose runtime has stopped.
func stoppedRev() revMod {
	return func(r v1.PackageRevision) {
		r.SetConditions(v1.RevisionHealthy(), v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped"))
	}
}

func withDigest(d string) revMod {
	return func(r v1.PackageRevision) { meta.AddAnnotations(r, map[string]string{v1alpha1.AnnotationDigest: d}) }
}

// notControlled makes a revision's package an owner, not its controller.
func notControlled() revMod {
	return func(r v1.PackageRevision) {
		refs := r.GetOwnerReferences()
		for i := range refs {
			refs[i].Controller = nil
		}
		r.SetOwnerReferences(refs)
	}
}

func setupRev(r v1.PackageRevision, kind string, owner v1.Package, name, ref string, n int64, mods []revMod) {
	r.SetName(name)
	r.SetLabels(map[string]string{v1.LabelParentPackage: owner.GetName()})
	r.SetOwnerReferences([]metav1.OwnerReference{controllerRef(kind, owner)})
	r.GetPackageRevisionSpec().Package = ref
	r.GetPackageRevisionSpec().DesiredState = v1.PackageRevisionInactive
	r.GetPackageRevisionSpec().Revision = n
	for _, m := range mods {
		m(r)
	}
}

func providerRevision(owner v1.Package, name, ref string, n int64, mods ...revMod) *v1.ProviderRevision {
	r := &v1.ProviderRevision{}
	setupRev(r, plan.KindProvider, owner, name, ref, n, mods)
	return r
}

func functionRevision(owner v1.Package, name, ref string, n int64, mods ...revMod) *v1.FunctionRevision {
	r := &v1.FunctionRevision{}
	setupRev(r, plan.KindFunction, owner, name, ref, n, mods)
	return r
}

// An lrMod modifies a LockRevision.
type lrMod func(*v1alpha1.LockRevision)

func withPackages(pkgs ...v1alpha1.LockedPackage) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Packages = pkgs }
}

func withChanges(c ...v1alpha1.PackageChange) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Changes = c }
}

func withBase(name string) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Base = name }
}

func withFailures(f ...v1alpha1.PackageFailure) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Failures = f }
}

func inactive() lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.DesiredState = v1alpha1.LockRevisionInactive }
}

func deletedLR() lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.SetDeletionTimestamp(&metav1.Time{Time: t0}) }
}

func createdLR(t time.Time) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.SetCreationTimestamp(metav1.NewTime(t)) }
}

func withResourceVersion(v string) lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.SetResourceVersion(v)
		lr.SetUID(types.UID(lr.GetName()))
	}
}

// committed LockRevisions are active.
func committed() lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.Status.Phase = v1alpha1.PhaseDone
		lr.SetConditions(v1alpha1.Committed())
	}
}

// superseded LockRevisions were active.
func superseded() lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.Status.Phase = v1alpha1.PhaseDone
		lr.SetConditions(v1alpha1.Superseded())
	}
}

// withConditions sets a LockRevision's conditions, without starting it.
func withConditions(c ...xpv2.Condition) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.SetConditions(c...) }
}

// adopted LockRevisions lock what another package manager installed.
func adopted() lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Origin = v1alpha1.LockRevisionAdopted }
}

// activating LockRevisions are partway through activation.
func activating() lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.Status.Phase = v1alpha1.PhaseHandOff
		lr.SetConditions(v1alpha1.Activating())
	}
}

// failed LockRevisions were aborted.
func failed(msg string) lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.Status.Phase = v1alpha1.PhaseHandOff
		lr.SetConditions(v1alpha1.Failed().WithMessage(msg))
	}
}

func lockRevision(rev int64, mods ...lrMod) v1alpha1.LockRevision {
	lr := v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: rev, DesiredState: v1alpha1.LockRevisionActive, Origin: v1alpha1.LockRevisionPlanned}}
	lr.SetName(history.Name(rev))
	for _, m := range mods {
		m(&lr)
	}
	return lr
}

// newRevision returns the revision the package manager creates for a locked
// provider, with default settings and the supplied runtime config.
func newRevision(owner v1.Package, l v1alpha1.LockedPackage, ref string, n int64, rc string) *v1.ProviderRevision {
	r := providerRevision(owner, l.Revision, ref, n, withDigest(l.Digest))
	r.Spec.PackagePullPolicy = new(corev1.PullIfNotPresent)
	r.Spec.IgnoreCrossplaneConstraints = new(false)
	r.Spec.SkipDependencyResolution = new(false)
	r.Spec.RuntimeConfigReference = &v1.RuntimeConfigReference{Name: rc}
	return r
}

// A fakeTracker is a HoldTracker that remembers what it's told to, and finds
// no hold due to retry. It returns the holds of the supplied packages, as if
// none of their specs changed.
type fakeTracker map[plan.Key]plan.Hold

func (t fakeTracker) Holds(pkgs []plan.Package) map[plan.Key]TrackedHold {
	out := map[plan.Key]TrackedHold{}
	for _, p := range pkgs {
		if h, ok := t[p.Key()]; ok {
			out[p.Key()] = TrackedHold{Hold: h}
		}
	}
	return out
}

func (t fakeTracker) Hold(p plan.Package, h plan.Hold) { t[p.Key()] = h }

func (t fakeTracker) Forget(k plan.Key) { delete(t, k) }
