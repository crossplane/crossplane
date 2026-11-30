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
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/crossplane/crossplane-runtime/v2/pkg/version"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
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
	rNop030       = "provider-nop-ea7fc2ce2370" // Default settings.
	rNop040       = "provider-nop-8470b631d655" // Default settings.
	rNopAlways030 = "provider-nop-804e9833f39f" // Pull policy Always.
	rNopAlways040 = "provider-nop-5545692ba757" // Pull policy Always.
	rNopCustom030 = "provider-nop-f201335cb5ff" // Runtime config custom.
	rPlatform100  = "platform-d0abd972ae52"
	rPlatform110  = "platform-cfa4b46762ff"
	rCCNop030     = "crossplane-contrib-provider-nop-ea7fc2ce2370"
	rDummy        = "function-dummy-1c190de1283d"
)

// ccNop is the name the package manager derives for provider-nop.
const ccNop = "crossplane-contrib-provider-nop"

const (
	namespace = "crossplane-system"
	poll      = time.Minute
)

// t0 is when every test runs.
var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// Settings, as the API server defaults them.
var (
	runtimeDefaults = plan.Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "default"}
	configDefaults  = plan.Settings{PullPolicy: "IfNotPresent"}
	runtimeAlways   = plan.Settings{PullPolicy: "Always", RuntimeConfig: "default"}
)

func locked(kind, name string, by v1alpha1.InstalledBy, source, ver, digest, rev string, deps ...v1alpha1.LockedDependency) v1alpha1.LockedPackage {
	return v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: kind, Name: name, InstalledBy: by, Source: source, Version: ver, Digest: digest, Revision: rev, Dependencies: deps}
}

// Locked packages.
var (
	lNop030       = locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, rNop030)
	lNop040       = locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, rNop040)
	lNopAlways030 = locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, rNopAlways030)
	lNopAlways040 = locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, rNopAlways040)
	lCCNop030     = locked(plan.KindProvider, ccNop, v1alpha1.InstalledByPackageManager, nop, "v0.3.0", dNop030, rCCNop030)
	lPlatform100  = locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.0.0", dPlatform100, rPlatform100,
		v1alpha1.LockedDependency{Package: nop, Type: new(plan.KindProvider), Constraints: ">=v0.3.0", SatisfiedBy: ccNop, MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied})
	lPlatform110 = locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.1.0", dPlatform110, rPlatform110)
	lDummy       = locked(plan.KindFunction, "function-dummy", v1alpha1.InstalledByUser, dummy, "v0.4.0", dDummy, rDummy)
)

// A pkgMod modifies a package.
type pkgMod func(v1.Package)

func withPkgLabels(l map[string]string) pkgMod {
	return func(p v1.Package) { meta.AddLabels(p, l) }
}

func withPkgAnnotations(a map[string]string) pkgMod {
	return func(p v1.Package) { meta.AddAnnotations(p, a) }
}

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

func withPkgConditions(c ...xpv2.Condition) pkgMod {
	return func(p v1.Package) { p.SetConditions(c...) }
}

func withPkgStatus(fn func(s *v1.PackageStatus)) pkgMod {
	return func(p v1.Package) { fn(p.GetPackageStatus()) }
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

func unhealthyRev(msg string) revMod {
	return func(r v1.PackageRevision) { r.SetConditions(v1.RevisionUnhealthy().WithMessage(msg)) }
}

func withDigest(d string) revMod {
	return func(r v1.PackageRevision) { meta.AddAnnotations(r, map[string]string{v1alpha1.AnnotationDigest: d}) }
}

func skipsDependencies() revMod {
	return func(r v1.PackageRevision) { r.GetPackageRevisionSpec().SkipDependencyResolution = new(true) }
}

func withRevStatus(fn func(s *v1.PackageRevisionStatus)) revMod {
	return func(r v1.PackageRevision) { fn(r.GetPackageRevisionStatus()) }
}

func withRevRuntimeConfig(name string) revMod {
	return func(r v1.PackageRevision) {
		r.(v1.PackageRevisionWithRuntime).GetPackageRevisionRuntimeSpec().RuntimeConfigReference = &v1.RuntimeConfigReference{Name: name}
	}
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

func configurationRevision(owner v1.Package, name, ref string, n int64, mods ...revMod) *v1.ConfigurationRevision {
	r := &v1.ConfigurationRevision{}
	setupRev(r, plan.KindConfiguration, owner, name, ref, n, mods)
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
	return func(lr *v1alpha1.LockRevision) { lr.Status.Changes = c }
}

func withFailures(f ...v1alpha1.PackageFailure) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Failures = f }
}

func withPhase(p v1alpha1.ActivationPhase) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Phase = p }
}

func inactive() lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.DesiredState = v1alpha1.LockRevisionInactive }
}

func createdAt(t time.Time) lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.SetCreationTimestamp(metav1.Time{Time: t}) }
}

func adoptedLR() lrMod {
	return func(lr *v1alpha1.LockRevision) {
		meta.AddAnnotations(lr, map[string]string{history.AnnotationAdopted: "true"})
	}
}

func deletedLR() lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.SetDeletionTimestamp(&metav1.Time{Time: t0}) }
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

func activating() lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.Status.Phase = v1alpha1.PhaseHandOff
		lr.SetConditions(v1alpha1.Activating())
	}
}

func failed(msg string) lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.Status.Phase = v1alpha1.PhaseHandOff
		lr.SetConditions(v1alpha1.Failed().WithMessage(msg))
	}
}

func pending() lrMod {
	return func(lr *v1alpha1.LockRevision) { lr.SetConditions(v1alpha1.Pending()) }
}

func awaitingApproval() lrMod {
	return func(lr *v1alpha1.LockRevision) {
		lr.Spec.DesiredState = v1alpha1.LockRevisionInactive
		lr.SetConditions(v1alpha1.AwaitingApproval())
	}
}

func lockRevision(name string, rev int64, mods ...lrMod) v1alpha1.LockRevision {
	lr := v1alpha1.LockRevision{}
	lr.SetName(name)
	lr.Spec.Revision = rev
	lr.Spec.DesiredState = v1alpha1.LockRevisionActive
	for _, m := range mods {
		m(&lr)
	}
	return lr
}

// A write the package manager made, with the object as it was written.
type write struct {
	Verb   string
	Object client.Object
	Owner  string
	DryRun bool
}

// A recorder is a MockClient that records each write. A write succeeds
// unless the MockClient has a function for it. A Get without a function
// finds nothing, and a List without one lists nothing.
type recorder struct {
	test.MockClient

	writes []write
}

func (r *recorder) record(verb string, obj client.Object, owner string, dryRun []string) {
	r.writes = append(r.writes, write{Verb: verb, Object: obj.DeepCopyObject().(client.Object), Owner: owner, DryRun: len(dryRun) > 0})
}

func (r *recorder) Get(ctx context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if r.MockGet == nil {
		return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
	}
	return r.MockGet(ctx, key, obj)
}

func (r *recorder) List(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
	if r.MockList == nil {
		return nil
	}
	return r.MockList(ctx, l, opts...)
}

func (r *recorder) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	o := (&client.CreateOptions{}).ApplyOptions(opts)
	r.record("Create", obj, o.FieldManager, o.DryRun)
	if r.MockCreate == nil {
		return nil
	}
	return r.MockCreate(ctx, obj, opts...)
}

func (r *recorder) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	o := (&client.UpdateOptions{}).ApplyOptions(opts)
	r.record("Update", obj, o.FieldManager, o.DryRun)
	if r.MockUpdate == nil {
		return nil
	}
	return r.MockUpdate(ctx, obj, opts...)
}

func (r *recorder) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	o := (&client.PatchOptions{}).ApplyOptions(opts)
	r.record("Patch", obj, o.FieldManager, o.DryRun)
	if r.MockPatch == nil {
		return nil
	}
	return r.MockPatch(ctx, obj, patch, opts...)
}

func (r *recorder) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	o := (&client.DeleteOptions{}).ApplyOptions(opts)
	r.record("Delete", obj, "", o.DryRun)
	if r.MockDelete == nil {
		return nil
	}
	return r.MockDelete(ctx, obj, opts...)
}

func (r *recorder) Status() client.SubResourceWriter { return &statusRecorder{r: r} }

type statusRecorder struct {
	test.MockSubResourceClient

	r *recorder
}

func (s *statusRecorder) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	o := (&client.SubResourceUpdateOptions{}).ApplyOptions(opts)
	s.r.record("UpdateStatus", obj, o.FieldManager, o.DryRun)
	if s.r.MockStatusUpdate == nil {
		return nil
	}
	return s.r.MockStatusUpdate(ctx, obj, opts...)
}

// listing returns a MockListFn that lists the supplied objects.
func listing(objs ...client.Object) test.MockListFn {
	return func(_ context.Context, l client.ObjectList, _ ...client.ListOption) error {
		for _, o := range objs {
			switch l := l.(type) {
			case *v1.ProviderList:
				if p, ok := o.(*v1.Provider); ok {
					l.Items = append(l.Items, *p.DeepCopy())
				}
			case *v1.ConfigurationList:
				if p, ok := o.(*v1.Configuration); ok {
					l.Items = append(l.Items, *p.DeepCopy())
				}
			case *v1.FunctionList:
				if p, ok := o.(*v1.Function); ok {
					l.Items = append(l.Items, *p.DeepCopy())
				}
			case *v1.ProviderRevisionList:
				if r, ok := o.(*v1.ProviderRevision); ok {
					l.Items = append(l.Items, *r.DeepCopy())
				}
			case *v1.ConfigurationRevisionList:
				if r, ok := o.(*v1.ConfigurationRevision); ok {
					l.Items = append(l.Items, *r.DeepCopy())
				}
			case *v1.FunctionRevisionList:
				if r, ok := o.(*v1.FunctionRevision); ok {
					l.Items = append(l.Items, *r.DeepCopy())
				}
			case *v1alpha1.LockRevisionList:
				if lr, ok := o.(*v1alpha1.LockRevision); ok {
					l.Items = append(l.Items, *lr.DeepCopy())
				}
			}
		}
		return nil
	}
}

var _ Fetcher = &MockFetcher{}

type MockFetcher struct {
	MockFetch    func(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error)
	MockVersions func(ctx context.Context, source string, pullSecrets ...string) ([]string, error)
}

func (f *MockFetcher) Fetch(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error) {
	return f.MockFetch(ctx, ref, pullSecrets...)
}

func (f *MockFetcher) Versions(ctx context.Context, source string, pullSecrets ...string) ([]string, error) {
	return f.MockVersions(ctx, source, pullSecrets...)
}

// A tagged package a fetcher serves.
type tagged struct {
	source string
	tag    string
	pkg    *content.Package
}

// serving returns a fetcher that serves each supplied package by its tag and
// its digest. It fails to fetch anything else, which shows the package
// manager didn't ask for it.
func serving(pkgs ...tagged) *MockFetcher {
	refs := map[string]*content.Package{}
	tags := map[string][]string{}
	for _, t := range pkgs {
		refs[plan.Ref(t.source, t.tag)] = t.pkg
		refs[plan.Ref(t.source, t.pkg.Digest)] = t.pkg
		tags[t.source] = append(tags[t.source], t.tag)
	}
	return &MockFetcher{
		MockFetch: func(_ context.Context, ref string, _ ...string) (*content.Package, error) {
			p, ok := refs[ref]
			if !ok {
				return nil, errors.Errorf("%s: not found", ref)
			}
			return p, nil
		},
		MockVersions: func(_ context.Context, source string, _ ...string) ([]string, error) {
			return tags[source], nil
		},
	}
}

// The packages the test registry serves.
var (
	nop030 = tagged{source: nop, tag: "v0.3.0", pkg: &content.Package{Digest: dNop030, Meta: &pkgmetav1.Provider{}}}
	nop040 = tagged{source: nop, tag: "v0.4.0", pkg: &content.Package{Digest: dNop040, Meta: &pkgmetav1.Provider{}}}
)

func newReconciler(c client.Client, f Fetcher) *Reconciler {
	r := NewReconciler(c, f, version.New(), namespace, poll, logging.NewNopLogger(), event.NewNopRecorder())
	r.now = func() time.Time { return t0 }
	return r
}

// The Lock with no packages, as mirror creates it.
func emptyLock() *v1beta1.Lock {
	l := &v1beta1.Lock{}
	l.SetName("lock")
	return l
}

func TestReconcile(t *testing.T) {
	type params struct {
		client  test.MockClient
		fetcher Fetcher
	}
	type want struct {
		r      reconcile.Result
		err    error
		writes []write
	}

	nopProvider := provider("provider-nop", nop+":v0.3.0")
	nopProvider040 := provider("provider-nop", nop+":v0.4.0")
	legacy := providerRevision(nopProvider, "provider-nop-legacy", nop+":v0.3.0", 1, activeRev(), healthyRev())
	adoptedPkgs := []v1alpha1.LockedPackage{locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, "provider-nop-legacy")}
	adoptedName := history.Name(adoptedPkgs)
	newName := history.Name([]v1alpha1.LockedPackage{lNop040})
	running030 := providerRevision(nopProvider040, rNop030, nop+":v0.3.0", 1, activeRev(), healthyRev(), withDigest(dNop030))
	held := "Provider provider-nop installs " + nop + ":v0.4.0, which is a Configuration package"

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"ListError": {
			reason: "We should return an error if we can't observe the control plane's packages.",
			params: params{
				client: test.MockClient{MockList: test.NewMockListFn(errBoom)},
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot list packages"),
			},
		},
		"NothingInstalled": {
			reason: "A control plane with no packages plans nothing. It creates the Lock, but reports no resolution for an empty Lock.",
			params: params{
				fetcher: serving(),
			},
			want: want{
				r:      reconcile.Result{RequeueAfter: poll},
				writes: []write{{Verb: "Create", Object: emptyLock()}},
			},
		},
		"AdoptRunningPackages": {
			reason: "A package that runs a revision no LockRevision locks is adopted, and planning waits until the next reconcile.",
			params: params{
				client:  test.MockClient{MockList: listing(nopProvider, legacy)},
				fetcher: serving(nop030),
			},
			want: want{
				r: reconcile.Result{Requeue: true},
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: providerRevision(nopProvider, "provider-nop-legacy", nop+":v0.3.0", 1, activeRev(), healthyRev(), withDigest(dNop030))},
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(adoptedName, 1, adoptedLR(), withPackages(adoptedPkgs...)))},
					{Verb: "UpdateStatus", Object: new(lockRevision(adoptedName, 1, adoptedLR(), withPackages(adoptedPkgs...), pending()))},
				},
			},
		},
		"AdoptError": {
			reason: "We should return an error if we can't adopt the packages the control plane runs.",
			params: params{
				client:  test.MockClient{MockList: listing(nopProvider, legacy), MockPatch: test.NewMockPatchFn(errBoom)},
				fetcher: serving(nop030),
			},
			want: want{
				err: errors.Wrap(errors.Wrap(errBoom, "cannot annotate revision provider-nop-legacy"), "cannot adopt packages installed without LockRevisions"),
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: providerRevision(nopProvider, "provider-nop-legacy", nop+":v0.3.0", 1, activeRev(), healthyRev(), withDigest(dNop030))},
				},
			},
		},
		"PlanNewPackage": {
			reason: "A new package is planned into a LockRevision. The package waits for it to be observed.",
			params: params{
				client:  test.MockClient{MockList: listing(nopProvider040)},
				fetcher: serving(nop040),
			},
			want: want{
				r: reconcile.Result{RequeueAfter: poll},
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(newName, 1, withPackages(lNop040)))},
					{Verb: "UpdateStatus", Object: new(lockRevision(newName, 1, withPackages(lNop040), pending(), withChanges(
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", To: nop + ":v0.4.0", Schema: v1alpha1.SchemaUnchanged},
					)))},
					{Verb: "UpdateStatus", Object: provider("provider-nop", nop+":v0.4.0",
						withPkgConditions(v1.Unpacking().WithMessage("Waiting for the package manager to plan the package")),
						withPkgStatus(func(s *v1.PackageStatus) { s.CurrentIdentifier = nop + ":v0.4.0" }),
					)},
					{Verb: "Create", Object: emptyLock()},
				},
			},
		},
		"PlanError": {
			reason: "We should return an error if we can't create the LockRevision a plan wants.",
			params: params{
				client:  test.MockClient{MockList: listing(nopProvider040), MockCreate: test.NewMockCreateFn(errBoom)},
				fetcher: serving(nop040),
			},
			want: want{
				err: errors.Wrapf(errBoom, "cannot create LockRevision %s", newName),
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(newName, 1, withPackages(lNop040)))},
				},
			},
		},
		"HeldBack": {
			reason: "A package planning can't plan is held back. It reports a conflict, the Lock reports that resolution failed, and planning retries it when its backoff expires.",
			params: params{
				client:  test.MockClient{MockList: listing(nopProvider040)},
				fetcher: serving(tagged{source: nop, tag: "v0.4.0", pkg: &content.Package{Digest: dNop040, Meta: &pkgmetav1.Configuration{}}}),
			},
			want: want{
				r: reconcile.Result{RequeueAfter: minBackoff},
				writes: []write{
					{Verb: "UpdateStatus", Object: provider("provider-nop", nop+":v0.4.0",
						withPkgConditions(notInstalled(v1alpha1.ReasonConflict, held)),
						withPkgStatus(func(s *v1.PackageStatus) { s.CurrentIdentifier = nop + ":v0.4.0" }),
					)},
					{Verb: "Create", Object: emptyLock()},
					{Verb: "UpdateStatus", Object: lock(nil, v1beta1.ResolutionFailed(errors.New("planning held back Provider provider-nop ("+held+")")))},
				},
			},
		},
		"ReturnToEarlier": {
			reason: "Roots reverted to those of a superseded LockRevision reuse it, rather than planning a new one.",
			params: params{
				client: test.MockClient{MockList: listing(
					nopProvider, providerRevision(nopProvider, rNop040, nop+":v0.4.0", 2, activeRev(), healthyRev(), withDigest(dNop040)),
					new(lockRevision("lock-a", 1, superseded(), withPackages(lNop030))),
					new(lockRevision("lock-b", 2, committed(), withPackages(lNop040))),
				)},
				fetcher: serving(nop030, nop040),
			},
			want: want{
				r: reconcile.Result{RequeueAfter: poll},
				writes: []write{
					{Verb: "Update", Object: new(lockRevision("lock-a", 3, superseded(), withPackages(lNop030)))},
					{Verb: "UpdateStatus", Object: new(lockRevision("lock-a", 3, pending(), withPackages(lNop030), withChanges(
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.4.0", To: nop + ":v0.3.0"},
					)))},
					{Verb: "UpdateStatus", Object: provider("provider-nop", nop+":v0.3.0",
						withPkgConditions(waitingToPlan, v1.Healthy()),
						withPkgStatus(func(s *v1.PackageStatus) {
							s.CurrentIdentifier = nop + ":v0.3.0"
							s.CurrentRevision = rNop040
						}),
					)},
					{Verb: "Create", Object: emptyLock()},
					{Verb: "Update", Object: lock([]v1beta1.LockPackage{lpNop040})},
					{Verb: "UpdateStatus", Object: lock([]v1beta1.LockPackage{lpNop040}, v1beta1.ResolutionSucceeded())},
				},
			},
		},
		"MirrorError": {
			reason: "We should return an error if we can't mirror the active LockRevision to the Lock.",
			params: params{
				client:  test.MockClient{MockGet: test.NewMockGetFn(errBoom)},
				fetcher: serving(),
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot get Lock"),
			},
		},
		"ActivatingSkipsPlanning": {
			reason: "While a LockRevision activates the package manager doesn't plan. It creates the revisions the activating LockRevision installs, reports the package installed at the new revision but with the health of the running one, and mirrors the active LockRevision to the Lock.",
			params: params{
				client: test.MockClient{MockList: listing(
					nopProvider040, running030,
					new(lockRevision("lock-a", 1, committed(), withPackages(lNop030))),
					new(lockRevision("lock-b", 2, activating(), withPackages(lNop040))),
				)},
				fetcher: serving(),
			},
			want: want{
				r: reconcile.Result{RequeueAfter: poll},
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: providerRevision(nopProvider040, rNop040, nop+":v0.4.0", 2, withDigest(dNop040))},
					{Verb: "UpdateStatus", Object: provider("provider-nop", nop+":v0.4.0",
						withPkgConditions(v1.Active(), v1.Healthy()),
						withPkgStatus(func(s *v1.PackageStatus) {
							s.CurrentIdentifier = nop + ":v0.4.0"
							s.CurrentRevision = rNop040
						}),
					)},
					{Verb: "Create", Object: emptyLock()},
					{Verb: "Update", Object: lock([]v1beta1.LockPackage{lpNop030})},
					{Verb: "UpdateStatus", Object: lock([]v1beta1.LockPackage{lpNop030}, v1beta1.ResolutionSucceeded())},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, tc.params.fetcher)

			got, err := r.Reconcile(context.Background(), reconcile.Request{})
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.r, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRequeue(t *testing.T) {
	type params struct {
		backoff map[plan.Key]*backoff
	}
	type want struct {
		d time.Duration
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	platformKey := plan.Key{Kind: plan.KindConfiguration, Name: "platform"}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"NoBackoff": {
			reason: "With nothing held back, planning runs again when it's next due to resolve tags.",
			params: params{backoff: map[plan.Key]*backoff{}},
			want:   want{d: poll},
		},
		"SoonestBackoff": {
			reason: "Planning runs again when the soonest backoff expires.",
			params: params{backoff: map[plan.Key]*backoff{
				nopKey:      {until: t0.Add(20 * time.Second)},
				platformKey: {until: t0.Add(10 * time.Second)},
			}},
			want: want{d: 10 * time.Second},
		},
		"ExpiredBackoff": {
			reason: "An expired backoff doesn't make planning run again sooner.",
			params: params{backoff: map[plan.Key]*backoff{nopKey: {until: t0.Add(-time.Second)}}},
			want:   want{d: poll},
		},
		"BackoffLongerThanPoll": {
			reason: "A backoff longer than the poll interval doesn't delay planning.",
			params: params{backoff: map[plan.Key]*backoff{nopKey: {until: t0.Add(2 * poll)}}},
			want:   want{d: poll},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(&recorder{}, nil)
			r.backoff = tc.params.backoff

			got := r.requeue()
			if diff := cmp.Diff(tc.want.d, got); diff != "" {
				t.Errorf("\n%s\nr.requeue(): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRefresh(t *testing.T) {
	type params struct {
		refreshed map[plan.Key]time.Time
	}
	type want struct {
		refresh   bool
		refreshed map[plan.Key]time.Time
	}

	k := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"NeverRefreshed": {
			reason: "A root whose tag was never resolved is due.",
			params: params{refreshed: map[plan.Key]time.Time{}},
			want:   want{refresh: true, refreshed: map[plan.Key]time.Time{k: t0}},
		},
		"RecentlyRefreshed": {
			reason: "A root whose tag was resolved within the poll interval isn't due.",
			params: params{refreshed: map[plan.Key]time.Time{k: t0.Add(-30 * time.Second)}},
			want:   want{refresh: false, refreshed: map[plan.Key]time.Time{k: t0.Add(-30 * time.Second)}},
		},
		"PollIntervalElapsed": {
			reason: "A root whose tag was resolved a poll interval ago is due again.",
			params: params{refreshed: map[plan.Key]time.Time{k: t0.Add(-poll)}},
			want:   want{refresh: true, refreshed: map[plan.Key]time.Time{k: t0}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(&recorder{}, nil)
			r.refreshed = tc.params.refreshed

			got := r.refresh(k)
			if diff := cmp.Diff(tc.want.refresh, got); diff != "" {
				t.Errorf("\n%s\nr.refresh(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.refreshed, r.refreshed); diff != "" {
				t.Errorf("\n%s\nr.refresh(...): -want refreshed, +got refreshed:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestHolds(t *testing.T) {
	type params struct {
		lrs     []v1alpha1.LockRevision
		backoff map[plan.Key]*backoff
	}
	type args struct {
		pkgs []plan.Package
	}
	type want struct {
		holds   map[plan.Key]string
		backoff map[plan.Key]*backoff
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	nop040 := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults}
	nop050 := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.5.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults}
	nop040Custom := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: plan.Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "custom"}}

	failedLR := lockRevision("lock-b", 2, failed("provider-nop isn't ready"), withPackages(lNop040),
		withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0"}),
		withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-nop"}))

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"FailedLockRevision": {
			reason: "A root a failed LockRevision changed is held back while its spec stays the same.",
			params: params{lrs: []v1alpha1.LockRevision{failedLR}, backoff: map[plan.Key]*backoff{}},
			args:   args{pkgs: []plan.Package{nop040}},
			want: want{
				holds:   map[plan.Key]string{nopKey: "LockRevision lock-b failed: provider-nop isn't ready"},
				backoff: map[plan.Key]*backoff{},
			},
		},
		"FailedLockRevisionVersionChanged": {
			reason: "A root whose version changed since a LockRevision that changed it failed is planned again.",
			params: params{lrs: []v1alpha1.LockRevision{failedLR}, backoff: map[plan.Key]*backoff{}},
			args:   args{pkgs: []plan.Package{nop050}},
			want:   want{holds: map[plan.Key]string{}, backoff: map[plan.Key]*backoff{}},
		},
		"FailedLockRevisionSettingsChanged": {
			reason: "A root whose settings changed since a LockRevision that changed it failed is planned again.",
			params: params{lrs: []v1alpha1.LockRevision{failedLR}, backoff: map[plan.Key]*backoff{}},
			args:   args{pkgs: []plan.Package{nop040Custom}},
			want:   want{holds: map[plan.Key]string{}, backoff: map[plan.Key]*backoff{}},
		},
		"FailedLockRevisionDeleted": {
			reason: "Deleting a failed LockRevision releases the roots it held back.",
			params: params{lrs: []v1alpha1.LockRevision{func() v1alpha1.LockRevision {
				lr := failedLR.DeepCopy()
				lr.SetDeletionTimestamp(&metav1.Time{Time: t0})
				return *lr
			}()}, backoff: map[plan.Key]*backoff{}},
			args: args{pkgs: []plan.Package{nop040}},
			want: want{holds: map[plan.Key]string{}, backoff: map[plan.Key]*backoff{}},
		},
		"FailedLockRevisionRootDeleted": {
			reason: "A root that no longer exists isn't held back.",
			params: params{lrs: []v1alpha1.LockRevision{failedLR}, backoff: map[plan.Key]*backoff{}},
			args:   args{pkgs: nil},
			want:   want{holds: map[plan.Key]string{}, backoff: map[plan.Key]*backoff{}},
		},
		"Backoff": {
			reason: "A root planning couldn't plan is held back until its backoff expires.",
			params: params{backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0.Add(time.Second), delay: 5 * time.Second}}},
			args:   args{pkgs: []plan.Package{nop040}},
			want: want{
				holds:   map[plan.Key]string{nopKey: "conflict"},
				backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0.Add(time.Second), delay: 5 * time.Second}},
			},
		},
		"BackoffExpired": {
			reason: "A root whose backoff expired is planned again, but keeps its backoff in case it fails again.",
			params: params{backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0, delay: 5 * time.Second}}},
			args:   args{pkgs: []plan.Package{nop040}},
			want: want{
				holds:   map[plan.Key]string{},
				backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0, delay: 5 * time.Second}},
			},
		},
		"BackoffSpecChanged": {
			reason: "A root whose spec changed forgets its backoff.",
			params: params{backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0.Add(time.Second), delay: 5 * time.Second}}},
			args:   args{pkgs: []plan.Package{nop050}},
			want:   want{holds: map[plan.Key]string{}, backoff: map[plan.Key]*backoff{}},
		},
		"BackoffRootDeleted": {
			reason: "A root that no longer exists forgets its backoff.",
			params: params{backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0.Add(time.Second), delay: 5 * time.Second}}},
			args:   args{pkgs: nil},
			want:   want{holds: map[plan.Key]string{}, backoff: map[plan.Key]*backoff{}},
		},
		"FailedLockRevisionWins": {
			reason: "A root held back by both a failed LockRevision and a backoff reports the failed LockRevision.",
			params: params{
				lrs:     []v1alpha1.LockRevision{failedLR},
				backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0.Add(time.Second), delay: 5 * time.Second}},
			},
			args: args{pkgs: []plan.Package{nop040}},
			want: want{
				holds:   map[plan.Key]string{nopKey: "LockRevision lock-b failed: provider-nop isn't ready"},
				backoff: map[plan.Key]*backoff{nopKey: {spec: specOf(nop040), reason: "conflict", until: t0.Add(time.Second), delay: 5 * time.Second}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(&recorder{}, nil)
			r.backoff = tc.params.backoff

			got := r.holds(&snapshot{lrs: tc.params.lrs}, tc.args.pkgs)
			if diff := cmp.Diff(tc.want.holds, got); diff != "" {
				t.Errorf("\n%s\nr.holds(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.backoff, r.backoff, cmp.AllowUnexported(backoff{})); diff != "" {
				t.Errorf("\n%s\nr.holds(...): -want backoff, +got backoff:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestFailedRoots(t *testing.T) {
	type args struct {
		lr *v1alpha1.LockRevision
	}
	type want struct {
		roots []plan.Key
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	platformKey := plan.Key{Kind: plan.KindConfiguration, Name: "platform"}
	dummyKey := plan.Key{Kind: plan.KindFunction, Name: "function-dummy"}

	to := func(k plan.Key) v1alpha1.PackageChange {
		return v1alpha1.PackageChange{Kind: k.Kind, Name: k.Name, To: "example"}
	}
	fails := func(k plan.Key) v1alpha1.PackageFailure {
		return v1alpha1.PackageFailure{Kind: k.Kind, Name: k.Name}
	}
	dependsOn := func(l v1alpha1.LockedPackage, deps ...v1alpha1.LockedDependency) v1alpha1.LockedPackage {
		l.Dependencies = deps
		return l
	}
	byKind := func(kind, name string) v1alpha1.LockedDependency {
		return v1alpha1.LockedDependency{Package: "example", Kind: new(kind), SatisfiedBy: name}
	}
	byType := func(kind, name string) v1alpha1.LockedDependency {
		return v1alpha1.LockedDependency{Package: "example", Type: new(kind), SatisfiedBy: name}
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoFailuresBlamesEveryRoot": {
			reason: "A failure that names no package implicates every root the LockRevision changed.",
			args:   args{lr: new(lockRevision("lock", 2, withPackages(lNop040, lPlatform110), withChanges(to(nopKey), to(platformKey))))},
			want:   want{roots: []plan.Key{platformKey, nopKey}},
		},
		"LockRevisionFailureBlamesEveryRoot": {
			reason: "A failure of the LockRevision itself, like a deadline, implicates every root the LockRevision changed.",
			args: args{lr: new(lockRevision("lock", 2, withPackages(lNop040, lPlatform110), withChanges(to(nopKey), to(platformKey)),
				withFailures(fails(nopKey), v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock"})))},
			want: want{roots: []plan.Key{platformKey, nopKey}},
		},
		"FailedRoot": {
			reason: "Only a changed root that failed is blamed.",
			args:   args{lr: new(lockRevision("lock", 2, withPackages(lNop040, lPlatform110), withChanges(to(nopKey), to(platformKey)), withFailures(fails(nopKey))))},
			want:   want{roots: []plan.Key{nopKey}},
		},
		"FailedDependencyByKind": {
			reason: "A changed root whose dependencies reach a failed package is blamed.",
			args: args{lr: new(lockRevision("lock", 2,
				withPackages(dependsOn(lPlatform110, byKind(plan.KindProvider, ccNop)), lCCNop030, lNop040),
				withChanges(to(platformKey), to(plan.Key{Kind: plan.KindProvider, Name: ccNop}), to(nopKey)),
				withFailures(fails(plan.Key{Kind: plan.KindProvider, Name: ccNop}))))},
			want: want{roots: []plan.Key{platformKey}},
		},
		"FailedTransitiveDependencyByType": {
			reason: "A dependency declared in the deprecated form, by type, is followed too, transitively.",
			args: args{lr: new(lockRevision("lock", 2,
				withPackages(dependsOn(lPlatform110, byType(plan.KindFunction, "function-dummy")), dependsOn(lDummy, byKind(plan.KindProvider, ccNop)), lCCNop030),
				withChanges(to(platformKey)),
				withFailures(fails(plan.Key{Kind: plan.KindProvider, Name: ccNop}))))},
			want: want{roots: []plan.Key{platformKey}},
		},
		"UnsatisfiedDependencyIgnored": {
			reason: "A dependency nothing satisfies, because its dependent skips dependency resolution, implicates nothing.",
			args: args{lr: new(lockRevision("lock", 2,
				withPackages(dependsOn(lPlatform110, v1alpha1.LockedDependency{Package: nop, Kind: new(plan.KindProvider)}), lNop040),
				withChanges(to(platformKey), to(nopKey)),
				withFailures(fails(nopKey))))},
			want: want{roots: []plan.Key{nopKey}},
		},
		"DependencyCycle": {
			reason: "Dependencies that form a cycle don't loop forever.",
			args: args{lr: new(lockRevision("lock", 2,
				withPackages(dependsOn(lPlatform110, byKind(plan.KindFunction, "function-dummy")), dependsOn(lDummy, byKind(plan.KindConfiguration, "platform")), lNop040),
				withChanges(to(platformKey), to(dummyKey), to(nopKey)),
				withFailures(fails(nopKey))))},
			want: want{roots: []plan.Key{nopKey}},
		},
		"RemovedRootNotBlamed": {
			reason: "A root the LockRevision removed isn't held back.",
			args: args{lr: new(lockRevision("lock", 2, withPackages(lNop040),
				withChanges(v1alpha1.PackageChange{Kind: plan.KindConfiguration, Name: "platform", From: platform + ":v1.0.0"}, to(nopKey))))},
			want: want{roots: []plan.Key{nopKey}},
		},
		"PackageManagerInstalledNotBlamed": {
			reason: "Only roots users installed are held back, not dependencies the package manager installed.",
			args:   args{lr: new(lockRevision("lock", 2, withPackages(lCCNop030), withChanges(to(plan.Key{Kind: plan.KindProvider, Name: ccNop}))))},
			want:   want{roots: nil},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := failedRoots(tc.args.lr)
			sort := cmpopts.SortSlices(func(a, b plan.Key) bool { return a.String() < b.String() })
			if diff := cmp.Diff(tc.want.roots, got, sort, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nfailedRoots(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRemember(t *testing.T) {
	type params struct {
		backoff map[plan.Key]*backoff
	}
	type args struct {
		pkgs  []plan.Package
		held  map[plan.Key]string
		holds map[plan.Key]string
	}
	type want struct {
		backoff map[plan.Key]*backoff
	}

	k := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	p := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults}
	changed := plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.5.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"NewlyHeld": {
			reason: "A root planning just held back is retried after the minimum backoff.",
			params: params{backoff: map[plan.Key]*backoff{}},
			args:   args{pkgs: []plan.Package{p}, held: map[plan.Key]string{k: "conflict"}},
			want: want{backoff: map[plan.Key]*backoff{
				k: {spec: specOf(p), reason: "conflict", delay: minBackoff, until: t0.Add(minBackoff)},
			}},
		},
		"HeldAgain": {
			reason: "A root planning holds back again waits twice as long, and reports the latest reason.",
			params: params{backoff: map[plan.Key]*backoff{k: {spec: specOf(p), reason: "conflict", delay: minBackoff}}},
			args:   args{pkgs: []plan.Package{p}, held: map[plan.Key]string{k: "another conflict"}},
			want: want{backoff: map[plan.Key]*backoff{
				k: {spec: specOf(p), reason: "another conflict", delay: 2 * minBackoff, until: t0.Add(2 * minBackoff)},
			}},
		},
		"MaximumBackoff": {
			reason: "Backoff doesn't exceed its maximum.",
			params: params{backoff: map[plan.Key]*backoff{k: {spec: specOf(p), reason: "conflict", delay: maxBackoff}}},
			args:   args{pkgs: []plan.Package{p}, held: map[plan.Key]string{k: "conflict"}},
			want: want{backoff: map[plan.Key]*backoff{
				k: {spec: specOf(p), reason: "conflict", delay: maxBackoff, until: t0.Add(maxBackoff)},
			}},
		},
		"SpecChanged": {
			reason: "A root whose spec changed starts its backoff again.",
			params: params{backoff: map[plan.Key]*backoff{k: {spec: specOf(p), reason: "conflict", delay: maxBackoff}}},
			args:   args{pkgs: []plan.Package{changed}, held: map[plan.Key]string{k: "conflict"}},
			want: want{backoff: map[plan.Key]*backoff{
				k: {spec: specOf(changed), reason: "conflict", delay: minBackoff, until: t0.Add(minBackoff)},
			}},
		},
		"NoLongerHeld": {
			reason: "A root planning didn't hold back forgets its backoff.",
			params: params{backoff: map[plan.Key]*backoff{k: {spec: specOf(p), reason: "conflict", delay: maxBackoff}}},
			args:   args{pkgs: []plan.Package{p}},
			want:   want{backoff: map[plan.Key]*backoff{}},
		},
		"AlreadyHeld": {
			reason: "A root that was already held back, by a failed LockRevision or a backoff, doesn't back off further.",
			params: params{backoff: map[plan.Key]*backoff{k: {spec: specOf(p), reason: "conflict", delay: minBackoff, until: t0.Add(time.Second)}}},
			args: args{
				pkgs:  []plan.Package{p},
				held:  map[plan.Key]string{k: "conflict"},
				holds: map[plan.Key]string{k: "conflict"},
			},
			want: want{backoff: map[plan.Key]*backoff{k: {spec: specOf(p), reason: "conflict", delay: minBackoff, until: t0.Add(time.Second)}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(&recorder{}, nil)
			r.backoff = tc.params.backoff

			r.remember(tc.args.pkgs, tc.args.held, tc.args.holds)
			if diff := cmp.Diff(tc.want.backoff, r.backoff, cmp.AllowUnexported(backoff{})); diff != "" {
				t.Errorf("\n%s\nr.remember(...): -want backoff, +got backoff:\n%s", tc.reason, diff)
			}
		})
	}
}

// valid accepts every candidate, with no schema changes.
var valid = plan.ValidatorFn(func(_, _ []v1alpha1.LockedPackage) (plan.Validation, error) {
	return plan.Validation{}, nil
})

func TestReusable(t *testing.T) {
	type args struct {
		lrs []v1alpha1.LockRevision
		in  plan.Input
	}
	type want struct {
		name string
		ok   bool
	}

	root := func(ref string, s plan.Settings) plan.Package {
		return plan.Package{Kind: plan.KindProvider, Name: "provider-nop", Ref: ref, InstalledBy: v1alpha1.InstalledByUser, Settings: s}
	}
	platformRoot := plan.Package{Kind: plan.KindConfiguration, Name: "platform", Ref: platform + ":v1.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults}

	active := lockRevision("lock-b", 2, committed(), withPackages(lNop040))
	earlier := lockRevision("lock-a", 1, superseded(), withPackages(lNop030))

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ReturnToEarlier": {
			reason: "Roots reverted to those of a superseded LockRevision reuse it.",
			args: args{
				lrs: []v1alpha1.LockRevision{active, earlier},
				in:  plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", runtimeDefaults)}, Installed: active.Spec.Packages, Validator: valid},
			},
			want: want{name: "lock-a", ok: true},
		},
		"NoRoots": {
			reason: "With no roots there's nothing to return to.",
			args: args{
				lrs: []v1alpha1.LockRevision{active, earlier},
				in:  plan.Input{Validator: valid},
			},
			want: want{ok: false},
		},
		"OnlyFrozenRoots": {
			reason: "Paused roots aren't compared, so with only those there's nothing to return to.",
			args: args{
				lrs: []v1alpha1.LockRevision{active, earlier},
				in: plan.Input{Packages: []plan.Package{func() plan.Package {
					p := root(nop+":v0.3.0", runtimeDefaults)
					p.Frozen = true
					return p
				}()}, Validator: valid},
			},
			want: want{ok: false},
		},
		"NoActive": {
			reason: "With no active LockRevision there's nothing to return from.",
			args: args{
				lrs: []v1alpha1.LockRevision{earlier},
				in:  plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", runtimeDefaults)}, Validator: valid},
			},
			want: want{ok: false},
		},
		"Unchanged": {
			reason: "Roots that match the active LockRevision changed nothing.",
			args: args{
				lrs: []v1alpha1.LockRevision{active, earlier},
				in:  plan.Input{Packages: []plan.Package{root(nop+":v0.4.0", runtimeDefaults)}, Installed: active.Spec.Packages, Validator: valid},
			},
			want: want{ok: false},
		},
		"AlwaysPullPolicy": {
			reason: "A root that pulls Always is never reused, because its tag may have moved since an earlier LockRevision pinned it.",
			args: args{
				lrs: []v1alpha1.LockRevision{
					lockRevision("lock-b", 2, committed(), withPackages(lNopAlways040)),
					lockRevision("lock-a", 1, superseded(), withPackages(lNopAlways030)),
				},
				in: plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", runtimeAlways)}, Installed: []v1alpha1.LockedPackage{lNopAlways040}, Validator: valid},
			},
			want: want{ok: false},
		},
		"NotSuperseded": {
			reason: "Only a LockRevision that was active is reused, not one that failed.",
			args: args{
				lrs: []v1alpha1.LockRevision{active, lockRevision("lock-a", 1, failed("boom"), withPackages(lNop030))},
				in:  plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", runtimeDefaults)}, Installed: active.Spec.Packages, Validator: valid},
			},
			want: want{ok: false},
		},
		"SettingsDiffer": {
			reason: "A LockRevision that locked a root with other settings isn't reused.",
			args: args{
				lrs: []v1alpha1.LockRevision{active, earlier},
				in:  plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", plan.Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "custom"})}, Installed: active.Spec.Packages, Validator: valid},
			},
			want: want{ok: false},
		},
		"Invalid": {
			reason: "A LockRevision that no longer validates isn't reused.",
			args: args{
				lrs: []v1alpha1.LockRevision{active, earlier},
				in: plan.Input{
					Packages:  []plan.Package{root(nop+":v0.3.0", runtimeDefaults)},
					Installed: active.Spec.Packages,
					Validator: plan.ValidatorFn(func(_, _ []v1alpha1.LockedPackage) (plan.Validation, error) {
						return plan.Validation{}, errBoom
					}),
				},
			},
			want: want{ok: false},
		},
		"UnchangedRootKeepsRevision": {
			reason: "A root the user didn't change must keep the revision it runs. A LockRevision that locked its tag at another digest isn't reused.",
			args: args{
				lrs: []v1alpha1.LockRevision{
					lockRevision("lock-b", 2, committed(), withPackages(lNop040, lPlatform110)),
					lockRevision("lock-a", 1, superseded(), withPackages(lNop030,
						locked(plan.KindConfiguration, "platform", v1alpha1.InstalledByUser, platform, "v1.1.0", dPlatform100, rPlatform100))),
				},
				in: plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", runtimeDefaults), platformRoot}, Installed: []v1alpha1.LockedPackage{lNop040, lPlatform110}, Validator: valid},
			},
			want: want{ok: false},
		},
		"UnchangedRootSameRevision": {
			reason: "A LockRevision where a root the user didn't change has the revision it runs is reused.",
			args: args{
				lrs: []v1alpha1.LockRevision{
					lockRevision("lock-b", 2, committed(), withPackages(lNop040, lPlatform110)),
					lockRevision("lock-a", 1, superseded(), withPackages(lNop030, lPlatform110)),
				},
				in: plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", runtimeDefaults), platformRoot}, Installed: []v1alpha1.LockedPackage{lNop040, lPlatform110}, Validator: valid},
			},
			want: want{name: "lock-a", ok: true},
		},
		"NewestFirst": {
			reason: "The newest matching LockRevision is reused.",
			args: args{
				lrs: []v1alpha1.LockRevision{
					active,
					lockRevision("lock-a", 1, superseded(), withPackages(lNop030)),
					lockRevision("lock-c", 3, superseded(), withPackages(lNop030)),
					lockRevision("lock-d", 4, committed(), withPackages(lNop040)),
				},
				in: plan.Input{Packages: []plan.Package{root(nop+":v0.3.0", runtimeDefaults)}, Installed: active.Spec.Packages, Validator: valid},
			},
			want: want{name: "lock-c", ok: true},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(&recorder{}, nil)

			lr, ok := r.reusable(&snapshot{lrs: tc.args.lrs}, tc.args.in)
			got := want{ok: ok}
			if lr != nil {
				got.name = lr.GetName()
			}
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(want{})); diff != "" {
				t.Errorf("\n%s\nr.reusable(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestMatches(t *testing.T) {
	type args struct {
		roots  map[plan.Key]plan.Package
		lr     *v1alpha1.LockRevision
		active *v1alpha1.LockRevision
	}
	type want struct {
		matches bool
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	platformKey := plan.Key{Kind: plan.KindConfiguration, Name: "platform"}
	nopRoot := func(ref string, s plan.Settings) map[plan.Key]plan.Package {
		return map[plan.Key]plan.Package{nopKey: {Kind: plan.KindProvider, Name: "provider-nop", Ref: ref, InstalledBy: v1alpha1.InstalledByUser, Settings: s}}
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Matches": {
			reason: "A LockRevision whose roots have each root's source, version, and settings matches.",
			args:   args{roots: nopRoot(nop+":v0.3.0", runtimeDefaults), lr: new(lockRevision("lock", 1, withPackages(lNop030)))},
			want:   want{matches: true},
		},
		"PackageManagerInstalledIgnored": {
			reason: "Only roots users installed are compared, not dependencies.",
			args:   args{roots: nopRoot(nop+":v0.3.0", runtimeDefaults), lr: new(lockRevision("lock", 1, withPackages(lNop030, lCCNop030)))},
			want:   want{matches: true},
		},
		"VersionDiffers": {
			reason: "A LockRevision that locked a root at another version doesn't match.",
			args:   args{roots: nopRoot(nop+":v0.4.0", runtimeDefaults), lr: new(lockRevision("lock", 1, withPackages(lNop030)))},
			want:   want{matches: false},
		},
		"SourceDiffers": {
			reason: "A LockRevision that locked a root from another source doesn't match.",
			args:   args{roots: nopRoot("registry.example.org/crossplane-contrib/provider-nop:v0.3.0", runtimeDefaults), lr: new(lockRevision("lock", 1, withPackages(lNop030)))},
			want:   want{matches: false},
		},
		"SettingsDiffer": {
			reason: "A LockRevision whose root's revision has other settings doesn't match.",
			args:   args{roots: nopRoot(nop+":v0.3.0", plan.Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "custom"}), lr: new(lockRevision("lock", 1, withPackages(lNop030)))},
			want:   want{matches: false},
		},
		"InvalidRef": {
			reason: "A root with an invalid reference matches nothing.",
			args:   args{roots: nopRoot("not a ref", runtimeDefaults), lr: new(lockRevision("lock", 1, withPackages(lNop030)))},
			want:   want{matches: false},
		},
		"ExtraRootInLockRevision": {
			reason: "A LockRevision with a root that no longer exists doesn't match.",
			args:   args{roots: nopRoot(nop+":v0.3.0", runtimeDefaults), lr: new(lockRevision("lock", 1, withPackages(lNop030, lPlatform110)))},
			want:   want{matches: false},
		},
		"MissingRootInLockRevision": {
			reason: "A LockRevision without a root that exists now doesn't match.",
			args: args{
				roots: map[plan.Key]plan.Package{
					nopKey:      {Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.3.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults},
					platformKey: {Kind: plan.KindConfiguration, Name: "platform", Ref: platform + ":v1.1.0", InstalledBy: v1alpha1.InstalledByUser, Settings: configDefaults},
				},
				lr: new(lockRevision("lock", 1, withPackages(lNop030))),
			},
			want: want{matches: false},
		},
		"UnchangedRootAtAnotherRevision": {
			reason: "A root whose spec matches the active LockRevision must keep its active revision, even if the LockRevision locked the same tag at another digest.",
			args: args{
				roots:  nopRoot(nop+":v0.4.0", runtimeDefaults),
				lr:     new(lockRevision("lock", 1, withPackages(locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop030, rNop030)))),
				active: new(lockRevision("active", 2, withPackages(lNop040))),
			},
			want: want{matches: false},
		},
		"ChangedRootAtAnotherRevision": {
			reason: "A root the user changed may have another revision than the active LockRevision's.",
			args: args{
				roots:  nopRoot(nop+":v0.3.0", runtimeDefaults),
				lr:     new(lockRevision("lock", 1, withPackages(lNop030))),
				active: new(lockRevision("active", 2, withPackages(lNop040))),
			},
			want: want{matches: true},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := matches(tc.args.roots, tc.args.lr, tc.args.active)
			if diff := cmp.Diff(tc.want.matches, got); diff != "" {
				t.Errorf("\n%s\nmatches(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestChangesFrom(t *testing.T) {
	type args struct {
		from *v1alpha1.LockRevision
		to   *v1alpha1.LockRevision
	}
	type want struct {
		changes []v1alpha1.PackageChange
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"FromNothing": {
			reason: "Every package is new when nothing was active.",
			args:   args{to: new(lockRevision("to", 1, withPackages(lNop030, lPlatform110)))},
			want: want{changes: []v1alpha1.PackageChange{
				{Kind: plan.KindConfiguration, Name: "platform", To: platform + ":v1.1.0"},
				{Kind: plan.KindProvider, Name: "provider-nop", To: nop + ":v0.3.0"},
			}},
		},
		"Changes": {
			reason: "Packages at another revision change, new packages are added, missing ones are removed, and packages at the same revision are left out. Changes are sorted by kind and name.",
			args: args{
				from: new(lockRevision("from", 2, withPackages(lNop040, lPlatform110, lCCNop030))),
				to:   new(lockRevision("to", 1, withPackages(lNop030, lPlatform110, lDummy))),
			},
			want: want{changes: []v1alpha1.PackageChange{
				{Kind: plan.KindFunction, Name: "function-dummy", To: dummy + ":v0.4.0"},
				{Kind: plan.KindProvider, Name: ccNop, From: nop + ":v0.3.0"},
				{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.4.0", To: nop + ":v0.3.0"},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := changesFrom(tc.args.from, tc.args.to)
			if diff := cmp.Diff(tc.want.changes, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nchangesFrom(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestReuse(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		s  *snapshot
		lr *v1alpha1.LockRevision
	}
	type want struct {
		err    error
		writes []write
	}

	snap := func() *snapshot {
		return &snapshot{
			packages: []v1.Package{provider(ccNop, nop+":v0.4.0", installedByPM(nop+":v0.4.0"))},
			lrs: []v1alpha1.LockRevision{
				lockRevision("lock-b", 2, committed(), withPackages(lNop040)),
				lockRevision("lock-a", 1, superseded(), adoptedLR(), withPackages(lNop030, lCCNop030)),
			},
		}
	}
	earlier := func() *v1alpha1.LockRevision {
		return new(lockRevision("lock-a", 1, superseded(), adoptedLR(), withPackages(lNop030, lCCNop030)))
	}
	reused := func() *v1alpha1.LockRevision {
		lr := lockRevision("lock-a", 3, superseded(), withPackages(lNop030, lCCNop030))
		lr.SetAnnotations(map[string]string{})
		return &lr
	}
	reset := func() *v1alpha1.LockRevision {
		lr := lockRevision("lock-a", 3, pending(), withPackages(lNop030, lCCNop030), withChanges(
			v1alpha1.PackageChange{Kind: plan.KindProvider, Name: ccNop, To: nop + ":v0.3.0"},
			v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.4.0", To: nop + ":v0.3.0"},
		))
		lr.SetAnnotations(map[string]string{})
		return &lr
	}
	ccNopPatched := provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"))

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Reuse": {
			reason: "Reusing a LockRevision returns the packages the package manager installed to the versions it locks, gives it the next revision, activates it, and resets its status. It's no longer adopted, so it can abort like any other.",
			args:   args{s: snap(), lr: earlier()},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: ccNopPatched},
				{Verb: "Update", Object: reused()},
				{Verb: "UpdateStatus", Object: reset()},
			}},
		},
		"UpdateError": {
			reason: "We should return an error if we can't reuse the LockRevision.",
			params: params{client: test.MockClient{MockUpdate: test.NewMockUpdateFn(errBoom)}},
			args:   args{s: snap(), lr: earlier()},
			want: want{
				err: errors.Wrap(errBoom, "cannot reuse LockRevision lock-a"),
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: ccNopPatched},
					{Verb: "Update", Object: reused()},
				},
			},
		},
		"StatusError": {
			reason: "We should return an error if we can't reset the LockRevision's status.",
			params: params{client: test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom)}},
			args:   args{s: snap(), lr: earlier()},
			want: want{
				err: errors.Wrap(errBoom, "cannot reset the status of LockRevision lock-a"),
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: ccNopPatched},
					{Verb: "Update", Object: reused()},
					{Verb: "UpdateStatus", Object: reset()},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.reuse(context.Background(), tc.args.s, tc.args.lr)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.reuse(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.reuse(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestEnsure(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		s *snapshot
		p plan.Plan
	}
	type want struct {
		err    error
		writes []write
	}

	active := lockRevision("lock-a", 1, committed(), withPackages(lNop030))
	upgrade := []v1alpha1.PackageChange{{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0"}}
	nameNop040 := history.Name([]v1alpha1.LockedPackage{lNop040})

	withDep := []v1alpha1.LockedPackage{lNop030, lPlatform100, lCCNop030}
	nameWithDep := history.Name(withDep)
	depChanges := []v1alpha1.PackageChange{
		{Kind: plan.KindConfiguration, Name: "platform", To: platform + ":v1.0.0"},
		{Kind: plan.KindProvider, Name: ccNop, To: nop + ":v0.3.0", Replaces: "upbound-provider-nop"},
	}
	replaced := provider("upbound-provider-nop", "xpkg.upbound.io/upbound/provider-nop:v0.3.0",
		installedByPM("xpkg.upbound.io/upbound/provider-nop:v0.3.0"),
		withRuntimeConfig("custom"), withPullSecrets("secret"), withPullPolicy(corev1.PullAlways), withRevisionHistoryLimit(3),
		func(p v1.Package) {
			p.GetPackageSpec().IgnoreCrossplaneConstraints = new(true)
			p.GetPackageSpec().SkipDependencyResolution = new(true)
			p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"}
			p.GetPackageSpec().CommonAnnotations = map[string]string{"note": "b"}
		})

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Unchanged": {
			reason: "A plan whose packages are the active LockRevision's creates nothing.",
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{active}},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}},
			},
		},
		"NewLockRevision": {
			reason: "A plan whose packages differ from the active LockRevision's creates a LockRevision with the next revision, and records the plan on it.",
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{active}},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop040}, Changes: upgrade},
			},
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameNop040, 2, withPackages(lNop040)))},
				{Verb: "UpdateStatus", Object: new(lockRevision(nameNop040, 2, withPackages(lNop040), withChanges(upgrade...), pending()))},
			}},
		},
		"AwaitingApproval": {
			reason: "A change that needs approval goes in an inactive LockRevision that awaits approval.",
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{active}},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}, Approval: []v1alpha1.LockedPackage{lNop040}, ApprovalChanges: upgrade},
			},
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameNop040, 2, inactive(), withPackages(lNop040)))},
				{Verb: "UpdateStatus", Object: new(lockRevision(nameNop040, 2, inactive(), withPackages(lNop040), withChanges(upgrade...), awaitingApproval()))},
			}},
		},
		"InstallsDependencies": {
			reason: "Planning creates the packages a LockRevision installs to satisfy dependencies before it creates the LockRevision. A package that replaces another inherits its settings.",
			args: args{
				s: &snapshot{
					packages: []v1.Package{provider("provider-nop", nop+":v0.3.0"), configuration("platform", platform+":v1.0.0"), replaced},
					lrs:      []v1alpha1.LockRevision{active},
				},
				p: plan.Plan{Packages: withDep, Changes: depChanges},
			},
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: func() *v1.Provider {
					p := &v1.Provider{}
					p.SetName(ccNop)
					p.SetLabels(map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
					p.SetAnnotations(map[string]string{AnnotationInstalledPackage: nop + ":v0.3.0"})
					p.Spec.Package = nop + ":v0.3.0"
					p.Spec.RuntimeConfigReference = &v1.RuntimeConfigReference{Name: "custom"}
					p.Spec.PackagePullSecrets = []corev1.LocalObjectReference{{Name: "secret"}}
					p.Spec.PackagePullPolicy = new(corev1.PullAlways)
					p.Spec.RevisionHistoryLimit = new(int64(3))
					p.Spec.IgnoreCrossplaneConstraints = new(true)
					p.Spec.SkipDependencyResolution = new(true)
					p.Spec.CommonLabels = map[string]string{"team": "a"}
					p.Spec.CommonAnnotations = map[string]string{"note": "b"}
					return p
				}()},
				{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameWithDep, 2, withPackages(withDep...)))},
				{Verb: "UpdateStatus", Object: new(lockRevision(nameWithDep, 2, withPackages(withDep...), withChanges(depChanges...), pending()))},
			}},
		},
		"SupersededApprovalDeleted": {
			reason: "A LockRevision awaiting approval that the plan no longer wants was superseded before it activated. Started LockRevisions, approved ones, and the active one are kept.",
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{
					active,
					lockRevision("lock-stale", 2, awaitingApproval(), withPackages(lNop040)),
					lockRevision("lock-failed", 3, inactive(), failed("boom"), withPackages(lNop040)),
					lockRevision("lock-approved", 4, pending(), withPackages(lNop040)),
				}},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}},
			},
			want: want{writes: []write{
				{Verb: "Delete", Object: new(lockRevision("lock-stale", 2, awaitingApproval(), withPackages(lNop040)))},
			}},
		},
		"WaitingApprovalKept": {
			reason: "A LockRevision awaiting approval that the plan still wants is kept, with its approval state.",
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{
					active,
					lockRevision(nameNop040, 2, awaitingApproval(), withPackages(lNop040), withChanges(upgrade...)),
				}},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}, Approval: []v1alpha1.LockedPackage{lNop040}, ApprovalChanges: upgrade},
			},
		},
		"CreatePackageError": {
			reason: "We should return an error if we can't create a package a LockRevision installs.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(errBoom)}},
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{active}},
				p: plan.Plan{Packages: withDep, Changes: depChanges},
			},
			want: want{
				err: errors.Wrapf(errBoom, "cannot create Provider %s", ccNop),
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: provider(ccNop, nop+":v0.3.0", installedByPM(nop+":v0.3.0"), func(p v1.Package) { p.SetUID("") })},
				},
			},
		},
		"CreateApprovalError": {
			reason: "We should return an error if we can't create the LockRevision that awaits approval.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(errBoom)}},
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{active}},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}, Approval: []v1alpha1.LockedPackage{lNop040}, ApprovalChanges: upgrade},
			},
			want: want{
				err: errors.Wrapf(errBoom, "cannot create LockRevision %s", nameNop040),
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision(nameNop040, 2, inactive(), withPackages(lNop040)))},
				},
			},
		},
		"DeleteError": {
			reason: "We should return an error if we can't delete a superseded LockRevision.",
			params: params{client: test.MockClient{MockDelete: test.NewMockDeleteFn(errBoom)}},
			args: args{
				s: &snapshot{lrs: []v1alpha1.LockRevision{active, lockRevision("lock-stale", 2, awaitingApproval(), withPackages(lNop040))}},
				p: plan.Plan{Packages: []v1alpha1.LockedPackage{lNop030}},
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot delete superseded LockRevision lock-stale"),
				writes: []write{
					{Verb: "Delete", Object: new(lockRevision("lock-stale", 2, awaitingApproval(), withPackages(lNop040)))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.ensure(context.Background(), tc.args.s, history.Active(tc.args.s.lrs), tc.args.p)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.ensure(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.ensure(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestEnsureLR(t *testing.T) {
	type params struct {
		client test.MockClient
		lrs    []v1alpha1.LockRevision
	}
	type args struct {
		name    string
		rev     int64
		ds      v1alpha1.LockRevisionDesiredState
		pkgs    []v1alpha1.LockedPackage
		changes []v1alpha1.PackageChange
		adopted bool
	}
	type want struct {
		err    error
		writes []write
	}

	upgrade := []v1alpha1.PackageChange{{Kind: plan.KindProvider, Name: "provider-nop", From: nop + ":v0.3.0", To: nop + ":v0.4.0"}}
	other := []v1alpha1.PackageChange{{Kind: plan.KindProvider, Name: "provider-nop", To: nop + ":v0.4.0"}}
	create := args{name: "lock-b", rev: 2, ds: v1alpha1.LockRevisionActive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade}
	active := lockRevision("lock-a", 1, committed(), withPackages(lNop030))

	// conflictOnce returns a conflict the first time it's called.
	conflictOnce := func() test.MockSubResourceUpdateFn {
		called := false
		return func(_ context.Context, _ client.Object, _ ...client.SubResourceUpdateOption) error {
			if called {
				return nil
			}
			called = true
			return kerrors.NewConflict(schema.GroupResource{}, "lock-b", errBoom)
		}
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Create": {
			reason: "A LockRevision that doesn't exist is created, then its plan is recorded.",
			params: params{lrs: []v1alpha1.LockRevision{active}},
			args:   create,
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision("lock-b", 2, withPackages(lNop040)))},
				{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), pending()))},
			}},
		},
		"CreateAdopted": {
			reason: "A LockRevision adoption creates is annotated as adopted.",
			args:   args{name: "lock-b", rev: 1, ds: v1alpha1.LockRevisionActive, pkgs: []v1alpha1.LockedPackage{lNop040}, adopted: true},
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision("lock-b", 1, adoptedLR(), withPackages(lNop040)))},
				{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 1, adoptedLR(), withPackages(lNop040), pending()))},
			}},
		},
		"CreateInactive": {
			reason: "An inactive LockRevision awaits approval.",
			params: params{lrs: []v1alpha1.LockRevision{active}},
			args:   args{name: "lock-b", rev: 2, ds: v1alpha1.LockRevisionInactive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision("lock-b", 2, inactive(), withPackages(lNop040)))},
				{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), awaitingApproval()))},
			}},
		},
		"CreateError": {
			reason: "We should return an error if we can't create the LockRevision.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(errBoom)}, lrs: []v1alpha1.LockRevision{active}},
			args:   create,
			want: want{
				err: errors.Wrap(errBoom, "cannot create LockRevision lock-b"),
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision("lock-b", 2, withPackages(lNop040)))},
				},
			},
		},
		"RecordConflict": {
			reason: "If recording the plan conflicts, because the cache hasn't seen the new LockRevision, it's got again and the plan recorded on what's got.",
			params: params{
				client: test.MockClient{
					MockStatusUpdate: conflictOnce(),
					MockGet: test.NewMockGetFn(nil, func(o client.Object) error {
						lr := lockRevision("lock-b", 2, withPackages(lNop040))
						lr.SetResourceVersion("2")
						lr.DeepCopyInto(o.(*v1alpha1.LockRevision))
						return nil
					}),
				},
				lrs: []v1alpha1.LockRevision{active},
			},
			args: create,
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision("lock-b", 2, withPackages(lNop040)))},
				{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), pending()))},
				{Verb: "UpdateStatus", Object: func() *v1alpha1.LockRevision {
					lr := lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), pending())
					lr.SetResourceVersion("2")
					return &lr
				}()},
			}},
		},
		"RecordError": {
			reason: "We should return an error if we can't record the plan of the LockRevision we created.",
			params: params{client: test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom)}, lrs: []v1alpha1.LockRevision{active}},
			args:   create,
			want: want{
				err: errors.Wrap(errBoom, "cannot record the plan of LockRevision lock-b"),
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: new(lockRevision("lock-b", 2, withPackages(lNop040)))},
					{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), pending()))},
				},
			},
		},
		"WaitingRecorded": {
			reason: "A LockRevision that's waiting already, and has its plan recorded, is left alone.",
			params: params{lrs: []v1alpha1.LockRevision{active, lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), pending())}},
			args:   args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionActive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
		},
		"WaitingUnrecorded": {
			reason: "A LockRevision that's waiting but whose plan wasn't recorded has it recorded. A user's approval is kept: its desired state, not the plan's, decides its condition.",
			params: params{lrs: []v1alpha1.LockRevision{active, lockRevision("lock-b", 2, withPackages(lNop040))}},
			args:   args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionInactive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), pending()))},
			}},
		},
		"WaitingChangesDiffer": {
			reason: "A LockRevision that's waiting records the plan's changes, but keeps its condition.",
			params: params{lrs: []v1alpha1.LockRevision{active, lockRevision("lock-b", 2, withPackages(lNop040), withChanges(other...), awaitingApproval())}},
			args:   args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionInactive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
			want: want{writes: []write{
				{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), awaitingApproval()))},
			}},
		},
		"WaitingRecordError": {
			reason: "We should return an error if we can't record the plan of a waiting LockRevision.",
			params: params{
				client: test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom)},
				lrs:    []v1alpha1.LockRevision{active, lockRevision("lock-b", 2, withPackages(lNop040))},
			},
			args: args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionActive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
			want: want{
				err: errors.Wrap(errBoom, "cannot record the plan of LockRevision lock-b"),
				writes: []write{
					{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 2, withPackages(lNop040), withChanges(upgrade...), pending()))},
				},
			},
		},
		"ReuseEarlier": {
			reason: "An earlier LockRevision with the same packages is reused. It gets the new revision and desired state, is no longer adopted, and its status is reset to the plan.",
			params: params{lrs: []v1alpha1.LockRevision{
				lockRevision("lock-b", 1, superseded(), adoptedLR(), withPackages(lNop040)),
				lockRevision("lock-a", 2, committed(), withPackages(lNop030)),
			}},
			args: args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionInactive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
			want: want{writes: []write{
				{Verb: "Update", Object: func() *v1alpha1.LockRevision {
					lr := lockRevision("lock-b", 3, inactive(), superseded(), withPackages(lNop040))
					lr.SetAnnotations(map[string]string{})
					return &lr
				}()},
				{Verb: "UpdateStatus", Object: func() *v1alpha1.LockRevision {
					lr := lockRevision("lock-b", 3, withPackages(lNop040), withChanges(upgrade...), awaitingApproval())
					lr.SetAnnotations(map[string]string{})
					return &lr
				}()},
			}},
		},
		"ReuseOlderWaiting": {
			reason: "A LockRevision that never started, but is older than another, isn't waiting. It's reused.",
			params: params{lrs: []v1alpha1.LockRevision{
				lockRevision("lock-b", 1, awaitingApproval(), withPackages(lNop040)),
				lockRevision("lock-a", 2, committed(), withPackages(lNop030)),
			}},
			args: args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionActive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade, adopted: true},
			want: want{writes: []write{
				{Verb: "Update", Object: new(lockRevision("lock-b", 3, adoptedLR(), awaitingApproval(), func(lr *v1alpha1.LockRevision) {
					lr.Spec.DesiredState = v1alpha1.LockRevisionActive
				}, withPackages(lNop040)))},
				{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 3, adoptedLR(), withPackages(lNop040), withChanges(upgrade...), pending()))},
			}},
		},
		"ReuseError": {
			reason: "We should return an error if we can't reuse an earlier LockRevision.",
			params: params{
				client: test.MockClient{MockUpdate: test.NewMockUpdateFn(errBoom)},
				lrs: []v1alpha1.LockRevision{
					lockRevision("lock-b", 1, superseded(), withPackages(lNop040)),
					lockRevision("lock-a", 2, committed(), withPackages(lNop030)),
				},
			},
			args: args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionActive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
			want: want{
				err: errors.Wrap(errBoom, "cannot reuse LockRevision lock-b"),
				writes: []write{
					{Verb: "Update", Object: new(lockRevision("lock-b", 3, superseded(), withPackages(lNop040)))},
				},
			},
		},
		"ResetError": {
			reason: "We should return an error if we can't reset a reused LockRevision's status.",
			params: params{
				client: test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom)},
				lrs: []v1alpha1.LockRevision{
					lockRevision("lock-b", 1, superseded(), withPackages(lNop040)),
					lockRevision("lock-a", 2, committed(), withPackages(lNop030)),
				},
			},
			args: args{name: "lock-b", rev: 3, ds: v1alpha1.LockRevisionActive, pkgs: []v1alpha1.LockedPackage{lNop040}, changes: upgrade},
			want: want{
				err: errors.Wrap(errBoom, "cannot reset LockRevision lock-b"),
				writes: []write{
					{Verb: "Update", Object: new(lockRevision("lock-b", 3, superseded(), withPackages(lNop040)))},
					{Verb: "UpdateStatus", Object: new(lockRevision("lock-b", 3, withPackages(lNop040), withChanges(upgrade...), pending()))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.ensureLR(context.Background(), &snapshot{lrs: tc.params.lrs}, tc.args.name, tc.args.rev, tc.args.ds, tc.args.pkgs, tc.args.changes, tc.args.adopted)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.ensureLR(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.ensureLR(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPlanned(t *testing.T) {
	type args struct {
		ds v1alpha1.LockRevisionDesiredState
	}
	type want struct {
		c xpv2.Condition
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Active": {
			reason: "An approved LockRevision is pending activation.",
			args:   args{ds: v1alpha1.LockRevisionActive},
			want:   want{c: v1alpha1.Pending()},
		},
		"Inactive": {
			reason: "An inactive LockRevision awaits approval.",
			args:   args{ds: v1alpha1.LockRevisionInactive},
			want:   want{c: v1alpha1.AwaitingApproval()},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := planned(tc.args.ds)
			if diff := cmp.Diff(tc.want.c, got); diff != "" {
				t.Errorf("\n%s\nplanned(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDiscardUnrecorded(t *testing.T) {
	type params struct {
		client          test.MockClient
		checkedAdoption bool
	}
	type args struct {
		lrs []v1alpha1.LockRevision
	}
	type want struct {
		err             error
		writes          []write
		checkedAdoption bool
	}

	old := t0.Add(-unrecorded)

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Unrecorded": {
			reason: "A LockRevision whose plan wasn't recorded in time is deleted, so planning creates it again.",
			params: params{checkedAdoption: true},
			args:   args{lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, createdAt(old))}},
			want: want{
				writes:          []write{{Verb: "Delete", Object: new(lockRevision("lock-a", 1, createdAt(old)))}},
				checkedAdoption: true,
			},
		},
		"UnrecordedAdopted": {
			reason: "Deleting an adopted LockRevision whose plan wasn't recorded means checking for adoption again.",
			params: params{checkedAdoption: true},
			args:   args{lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, adoptedLR(), createdAt(old))}},
			want: want{
				writes:          []write{{Verb: "Delete", Object: new(lockRevision("lock-a", 1, adoptedLR(), createdAt(old)))}},
				checkedAdoption: false,
			},
		},
		"Recent": {
			reason: "A LockRevision created recently may still have its plan recorded; the cache may lag.",
			params: params{checkedAdoption: true},
			args:   args{lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, createdAt(old.Add(time.Second)))}},
			want:   want{checkedAdoption: true},
		},
		"Recorded": {
			reason: "A LockRevision whose plan was recorded is kept.",
			params: params{checkedAdoption: true},
			args:   args{lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, createdAt(old), pending())}},
			want:   want{checkedAdoption: true},
		},
		"Started": {
			reason: "A LockRevision that started activating is never discarded.",
			params: params{checkedAdoption: true},
			args:   args{lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, createdAt(old), withPhase(v1alpha1.PhaseExpand))}},
			want:   want{checkedAdoption: true},
		},
		"NotFound": {
			reason: "A LockRevision that's already gone is fine.",
			params: params{client: test.MockClient{MockDelete: test.NewMockDeleteFn(kerrors.NewNotFound(schema.GroupResource{}, "lock-a"))}, checkedAdoption: true},
			args:   args{lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, createdAt(old))}},
			want: want{
				writes:          []write{{Verb: "Delete", Object: new(lockRevision("lock-a", 1, createdAt(old)))}},
				checkedAdoption: true,
			},
		},
		"DeleteError": {
			reason: "We should return an error if we can't delete an unrecorded LockRevision.",
			params: params{client: test.MockClient{MockDelete: test.NewMockDeleteFn(errBoom)}, checkedAdoption: true},
			args:   args{lrs: []v1alpha1.LockRevision{lockRevision("lock-a", 1, adoptedLR(), createdAt(old))}},
			want: want{
				err:             errors.Wrap(errBoom, "cannot delete LockRevision lock-a, whose plan wasn't recorded"),
				writes:          []write{{Verb: "Delete", Object: new(lockRevision("lock-a", 1, adoptedLR(), createdAt(old)))}},
				checkedAdoption: true,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)
			r.checkedAdoption = tc.params.checkedAdoption

			err := r.discardUnrecorded(context.Background(), &snapshot{lrs: tc.args.lrs})
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.discardUnrecorded(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.discardUnrecorded(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.checkedAdoption, r.checkedAdoption); diff != "" {
				t.Errorf("\n%s\nr.discardUnrecorded(...): -want checkedAdoption, +got checkedAdoption:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestLRsInstalling(t *testing.T) {
	type args struct {
		lrs []v1alpha1.LockRevision
	}
	type want struct {
		names []string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Installing": {
			reason: "The active LockRevision, one that's activating, and those that haven't started need revisions. Superseded, failed, and deleted unstarted LockRevisions don't.",
			args: args{lrs: []v1alpha1.LockRevision{
				lockRevision("superseded", 1, superseded()),
				lockRevision("active", 2, committed()),
				lockRevision("failed", 3, failed("boom")),
				lockRevision("activating", 4, activating()),
				lockRevision("pending", 5, pending()),
				lockRevision("awaiting", 6, awaitingApproval()),
				lockRevision("deleted", 7, pending(), deletedLR()),
			}},
			want: want{names: []string{"active", "activating", "pending", "awaiting"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			installing := lrsInstalling(tc.args.lrs)
			got := make([]string, 0, len(installing))
			for _, lr := range installing {
				got = append(got, lr.GetName())
			}
			if diff := cmp.Diff(tc.want.names, got); diff != "" {
				t.Errorf("\n%s\nlrsInstalling(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestEnsureRevisions(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		s *snapshot
	}
	type want struct {
		err    error
		writes []write
	}

	nopPkg := provider("provider-nop", nop+":v0.4.0")
	existing := providerRevision(nopPkg, rNop030, nop+":v0.3.0", 4, activeRev())
	created := providerRevision(nopPkg, rNop040, nop+":v0.4.0", 5, withDigest(dNop040))

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"CreatesMissingRevision": {
			reason: "A revision a LockRevision installs that doesn't exist is created inactive, with the next revision number of its package.",
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{existing},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lNop030)), lockRevision("lock-b", 2, pending(), withPackages(lNop040))},
			}},
			want: want{writes: []write{{Verb: "Create", Owner: FieldOwner, Object: created}}},
		},
		"RevisionExists": {
			reason: "A revision that exists isn't created again.",
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{existing},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-a", 1, committed(), withPackages(lNop030))},
			}},
		},
		"PackageMissing": {
			reason: "A revision whose package doesn't exist yet isn't created.",
			args: args{s: &snapshot{
				lrs: []v1alpha1.LockRevision{lockRevision("lock-b", 2, pending(), withPackages(lNop040))},
			}},
		},
		"SupersededIgnored": {
			reason: "A superseded LockRevision's revisions aren't created again.",
			args: args{s: &snapshot{
				packages: []v1.Package{nopPkg},
				lrs:      []v1alpha1.LockRevision{lockRevision("lock-b", 2, superseded(), withPackages(lNop040))},
			}},
		},
		"AlreadyExists": {
			reason: "A revision the cache hasn't seen yet already exists. That's fine.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(kerrors.NewAlreadyExists(schema.GroupResource{}, rNop040))}},
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{existing},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-b", 2, pending(), withPackages(lNop040))},
			}},
			want: want{writes: []write{{Verb: "Create", Owner: FieldOwner, Object: created}}},
		},
		"CreateError": {
			reason: "We should return an error if we can't create a revision.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(errBoom)}},
			args: args{s: &snapshot{
				packages:  []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{existing},
				lrs:       []v1alpha1.LockRevision{lockRevision("lock-b", 2, pending(), withPackages(lNop040))},
			}},
			want: want{
				err:    errors.Wrapf(errBoom, "cannot create revision %s", rNop040),
				writes: []write{{Verb: "Create", Owner: FieldOwner, Object: created}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.ensureRevisions(context.Background(), tc.args.s)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.ensureRevisions(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.ensureRevisions(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestNewRevision(t *testing.T) {
	type args struct {
		p v1.Package
		l v1alpha1.LockedPackage
		n int64
	}
	type want struct {
		rev v1.PackageRevision
	}

	settings := func(p v1.Package) {
		withPullSecrets("secret")(p)
		withPullPolicy(corev1.PullAlways)(p)
		p.GetPackageSpec().IgnoreCrossplaneConstraints = new(true)
		p.GetPackageSpec().SkipDependencyResolution = new(false)
		p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"}
		p.GetPackageSpec().CommonAnnotations = map[string]string{"note": "b"}
	}
	withSettings := func(r v1.PackageRevision) {
		s := r.GetPackageRevisionSpec()
		s.PackagePullSecrets = []corev1.LocalObjectReference{{Name: "secret"}}
		s.PackagePullPolicy = new(corev1.PullAlways)
		s.IgnoreCrossplaneConstraints = new(true)
		s.SkipDependencyResolution = new(false)
		s.CommonLabels = map[string]string{"team": "a"}
		s.CommonAnnotations = map[string]string{"note": "b"}
	}

	nopPkg := provider("provider-nop", nop+":v0.4.0", settings, withRuntimeConfig("custom"))
	pinned := provider("provider-nop", nop+":v0.4.0@"+dNop040)
	heldBack := provider("provider-nop", nop+":v0.5.0")
	platformPkg := configuration("platform", platform+":v1.1.0", settings)
	dummyPkg := function("function-dummy", dummy+":v0.4.0", withRuntimeConfig("custom"))

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Provider": {
			reason: "A provider revision copies its package's settings, including its runtime config, and runs its package's spec.package.",
			args:   args{p: nopPkg, l: lNop040, n: 3},
			want:   want{rev: providerRevision(nopPkg, rNop040, nop+":v0.4.0", 3, withDigest(dNop040), withRevRuntimeConfig("custom"), withSettings)},
		},
		"PinnedDigest": {
			reason: "A revision keeps a spec.package that pins a digest, as long as its source and tag match.",
			args:   args{p: pinned, l: lNop040, n: 1},
			want:   want{rev: providerRevision(pinned, rNop040, nop+":v0.4.0@"+dNop040, 1, withDigest(dNop040))},
		},
		"SpecDiffers": {
			reason: "A revision of a version the package's spec no longer names, such as a held back package's running version, runs the locked version.",
			args:   args{p: heldBack, l: lNop040, n: 1},
			want:   want{rev: providerRevision(heldBack, rNop040, nop+":v0.4.0", 1, withDigest(dNop040))},
		},
		"Configuration": {
			reason: "A configuration revision has no runtime config.",
			args:   args{p: platformPkg, l: lPlatform110, n: 2},
			want:   want{rev: configurationRevision(platformPkg, rPlatform110, platform+":v1.1.0", 2, withDigest(dPlatform110), withSettings)},
		},
		"Function": {
			reason: "A function revision copies its package's runtime config.",
			args:   args{p: dummyPkg, l: lDummy, n: 1},
			want:   want{rev: functionRevision(dummyPkg, rDummy, dummy+":v0.4.0", 1, withDigest(dDummy), withRevRuntimeConfig("custom"))},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := newRevision(tc.args.p, tc.args.l, tc.args.n)
			if diff := cmp.Diff(tc.want.rev, got); diff != "" {
				t.Errorf("\n%s\nnewRevision(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
