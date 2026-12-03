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

// Package adoption locks the packages a control plane runs when it starts
// using LockRevisions.
//
// Another package manager ran the control plane before this one, either
// because LockRevisions were off, or because someone turned them off for a
// while. Adoption creates a LockRevision that locks each package at the
// revision it runs, so nothing changes until a root does. It runs once each
// time the package manager starts, before the package manager plans anything.
//
// TODO(negz): Delete with the old package manager.
package adoption

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/manager"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// Event reasons.
const (
	reasonAdopt event.Reason = "AdoptPackages"
)

// A Running package is one a control plane runs that a LockRevision may not
// lock: a package and its active revision.
type Running struct {
	Kind string
	Name string

	// Ref of the package the revision runs.
	Ref string

	// Digest the revision runs, if a package manager recorded it or its
	// runtime shows it.
	Digest string

	// Revision that runs the package.
	Revision string

	// Settings the revision runs with.
	Settings v1alpha1.PackageSettings

	// APIs the revision installed, as it records them: the names of its
	// CRDs, MRDs, and XRDs.
	APIs []string

	// Controls is true if the revision controls the objects it installs.
	Controls bool
}

// Lock returns the packages a control plane runs, as a LockRevision would
// lock them. It fetches each package once, by the digest its revision runs,
// or else by its tag, to pin its digest and learn its dependencies and APIs.
//
// It skips each package that's invalid, or that the registry no longer serves,
// and returns why. That package's revision runs on, and activation hands it
// over like any other when its package changes. It returns an error if it
// can't fetch a package for any other reason, such as a registry outage,
// because planning mustn't start before it locks what runs.
//
// A package is installed by the package manager if it has the name the package
// manager would derive for it, and another running package depends on it.
// Where two running packages come from the same repository, or define the same
// APIs, only the one whose revision controls its objects is locked. Planning
// reports a conflict for the other. Each dependency is linked to the locked
// package that satisfies it, if one does, as planning would link it.
func Lock(ctx context.Context, running []Running, reg plan.Registry) ([]v1alpha1.LockedPackage, map[plan.Key]error, error) {
	running = slices.Clone(running)
	slices.SortFunc(running, func(a, b Running) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})

	type fetched struct {
		Running

		source, version string
		contents        plan.Contents
	}
	var all []fetched
	skipped := map[plan.Key]error{}
	for _, r := range running {
		k := plan.Key{Kind: r.Kind, Name: r.Name}
		src, ver, err := plan.ParseRef(r.Ref)
		if err != nil {
			skipped[k] = errors.Wrapf(err, "%s runs an invalid package", k)
			continue
		}
		ref := r.Ref
		if d := cmp.Or(r.Digest, plan.PinnedDigest(r.Ref)); d != "" {
			ref = plan.Ref(src, d)
		}
		c, err := reg.Get(ctx, ref, r.Settings.PackagePullSecrets...)
		switch {
		case errors.Is(err, plan.ErrNotServed):
			skipped[k] = errors.Wrapf(err, "cannot fetch %s", k)
		case err != nil:
			return nil, nil, errors.Wrapf(err, "cannot fetch %s", k)
		default:
			all = append(all, fetched{Running: r, source: src, version: ver, contents: c})
		}
	}

	// Keep one package per repository and kind, and per API.
	var kept []fetched
	for _, f := range all {
		i := slices.IndexFunc(kept, func(k fetched) bool {
			return k.Kind == f.Kind && plan.Repository(k.source) == plan.Repository(f.source) || overlaps(k.contents.APIs, f.contents.APIs)
		})
		switch {
		case i < 0:
			kept = append(kept, f)
		case f.Controls && !kept[i].Controls:
			kept[i] = f
		}
	}

	dependedOn := map[string]bool{}
	for _, k := range kept {
		for _, d := range k.contents.Dependencies {
			if ld, err := plan.LockDependency(d); err == nil {
				dependedOn[plan.SatisfiedBy(ld).Kind+"/"+plan.Repository(ld.Package)] = true
			}
		}
	}

	out := make([]v1alpha1.LockedPackage, 0, len(kept))
	for _, k := range kept {
		by := v1alpha1.InstalledByUser
		if k.Name == plan.DerivedName(k.source) && dependedOn[k.Kind+"/"+plan.Repository(k.source)] {
			by = v1alpha1.InstalledByPackageManager
		}
		l := v1alpha1.LockedPackage{
			APIVersion:  plan.APIVersion,
			Kind:        k.Kind,
			Name:        k.Name,
			InstalledBy: by,
			Source:      k.source,
			Version:     k.version,
			Digest:      k.contents.Digest,
			Revision:    k.Revision,
			Settings:    k.Settings,
			APIs:        k.contents.APIs,
		}
		valid := true
		for _, d := range k.contents.Dependencies {
			ld, err := plan.LockDependency(d)
			if err != nil {
				skipped[plan.Key{Kind: k.Kind, Name: k.Name}] = errors.Wrapf(err, "%s %s has an invalid dependency", k.Kind, k.Name)
				valid = false
				break
			}
			l.Dependencies = append(l.Dependencies, ld)
		}
		if valid {
			out = append(out, l)
		}
	}
	return plan.Link(ctx, reg, packages(running), out), skipped, nil
}

// packages returns the running packages as planning sees them. Planning
// fetches a dependency with the pull secrets of the packages from its source.
func packages(running []Running) []plan.Package {
	out := make([]plan.Package, 0, len(running))
	for _, r := range running {
		out = append(out, plan.Package{Kind: r.Kind, Name: r.Name, Ref: r.Ref, Settings: r.Settings})
	}
	return out
}

func overlaps(a, b []string) bool {
	return slices.ContainsFunc(a, func(s string) bool { return slices.Contains(b, s) })
}

// A RuntimeDigester tells which digest a revision's runtime runs.
type RuntimeDigester interface {
	// RuntimeDigest returns the digest a revision's runtime runs, or an
	// empty string if it can't tell.
	RuntimeDigest(ctx context.Context, rev v1.PackageRevision) (string, error)
}

// A RuntimeDigesterFn is a function that satisfies RuntimeDigester.
type RuntimeDigesterFn func(ctx context.Context, rev v1.PackageRevision) (string, error)

// RuntimeDigest returns the digest a revision's runtime runs.
func (fn RuntimeDigesterFn) RuntimeDigest(ctx context.Context, rev v1.PackageRevision) (string, error) {
	return fn(ctx, rev)
}

// A PodDigester tells which digest a revision's runtime runs from the image
// its pods' runtime containers run, as the kubelet reports it.
type PodDigester struct {
	pods      client.Reader
	namespace string
}

// NewPodDigester returns a PodDigester that lists the runtime pods in the
// supplied namespace with the supplied reader.
func NewPodDigester(pods client.Reader, namespace string) *PodDigester {
	return &PodDigester{pods: pods, namespace: namespace}
}

// RuntimeDigest returns the digest every running pod of a revision's runtime
// runs. It returns an empty string if no pod runs, if the pods run different
// digests, if a pod's runtime container runs another image than the
// revision's package, as a DeploymentRuntimeConfig may say it does, or if the
// kubelet reports an image ID that isn't a registry digest, such as that of an
// image loaded onto a node rather than pulled.
func (d *PodDigester) RuntimeDigest(ctx context.Context, rev v1.PackageRevision) (string, error) {
	src, ver, err := plan.ParseRef(cmp.Or(rev.GetPackageRevisionStatus().ResolvedPackage, rev.GetPackageRevisionSpec().Package))
	if err != nil {
		return "", errors.Wrapf(err, "cannot parse the package of revision %s", rev.GetName())
	}
	l := &corev1.PodList{}
	if err := d.pods.List(ctx, l, client.InNamespace(d.namespace), client.MatchingLabels{v1.LabelRevision: rev.GetName()}); err != nil {
		return "", errors.Wrapf(err, "cannot list the runtime pods of revision %s", rev.GetName())
	}
	digest := ""
	for _, p := range l.Items {
		if meta.WasDeleted(&p) || p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
			continue
		}
		for _, c := range p.Spec.Containers {
			if c.Name != deployment.ContainerName {
				continue
			}
			if s, v, err := plan.ParseRef(c.Image); err != nil || s != src || v != ver {
				return "", nil //nolint:nilerr // An image we can't parse doesn't say which digest runs.
			}
		}
		for _, cs := range p.Status.ContainerStatuses {
			// A container that hasn't pulled its image yet has no
			// image ID.
			if cs.Name != deployment.ContainerName || cs.ImageID == "" {
				continue
			}
			i := strings.LastIndex(cs.ImageID, "@")
			if i < 0 || !plan.IsDigest(cs.ImageID[i+1:]) {
				return "", nil
			}
			if digest != "" && digest != cs.ImageID[i+1:] {
				return "", nil
			}
			digest = cs.ImageID[i+1:]
		}
	}
	return digest, nil
}

// An Adopter locks the packages a control plane runs without LockRevisions.
type Adopter struct {
	client   client.Client
	registry plan.Registry
	digester RuntimeDigester

	// Adopt waits minDelay after its first failed attempt, doubling up to
	// maxDelay, and gives each attempt timeout to finish.
	minDelay time.Duration
	maxDelay time.Duration
	timeout  time.Duration
	after    func(time.Duration) <-chan time.Time

	log    logging.Logger
	record event.Recorder
}

// An Option configures an Adopter.
type Option func(*Adopter)

// WithLogger sets the Adopter's logger.
func WithLogger(l logging.Logger) Option {
	return func(a *Adopter) { a.log = l }
}

// WithRecorder sets the Adopter's event recorder.
func WithRecorder(r event.Recorder) Option {
	return func(a *Adopter) { a.record = r }
}

// WithRuntimeDigester sets how the Adopter tells which digest a revision's
// runtime runs. By default it can't tell, and pins the digest the revision's
// tag resolves to.
func WithRuntimeDigester(d RuntimeDigester) Option {
	return func(a *Adopter) { a.digester = d }
}

// WithBackoff sets how long the Adopter waits between attempts to adopt. It
// waits minDelay after the first attempt, doubling up to maxDelay.
func WithBackoff(minDelay, maxDelay time.Duration) Option {
	return func(a *Adopter) { a.minDelay, a.maxDelay = minDelay, maxDelay }
}

// WithAttemptTimeout sets how long each attempt to adopt may take.
func WithAttemptTimeout(d time.Duration) Option {
	return func(a *Adopter) { a.timeout = d }
}

// WithAfter sets how the Adopter waits between attempts to adopt: until the
// supplied function's channel receives. By default it uses time.After.
func WithAfter(after func(time.Duration) <-chan time.Time) Option {
	return func(a *Adopter) { a.after = after }
}

// NewAdopter returns an Adopter that fetches packages from the supplied
// registry. By default it retries after a second, doubling up to a minute,
// and gives each attempt five minutes, because adopting fetches every package
// the control plane runs.
func NewAdopter(c client.Client, r plan.Registry, opts ...Option) *Adopter {
	a := &Adopter{
		client:   c,
		registry: r,
		digester: RuntimeDigesterFn(func(context.Context, v1.PackageRevision) (string, error) { return "", nil }),
		minDelay: time.Second,
		maxDelay: time.Minute,
		timeout:  5 * time.Minute,
		after:    time.After,
		log:      logging.NewNopLogger(),
		record:   event.NewNopRecorder(),
	}
	for _, o := range opts {
		o(a)
	}
	return a
}

// Adopt the packages a control plane runs without LockRevisions. It retries
// until it succeeds or its context ends, because planning from a control plane
// it hasn't adopted would plan every package as new. Each attempt has its own
// deadline, so a fetch that hangs can't stall it. While it can't adopt, the
// Lock's Synced condition says why. The package manager clears it once it
// reconciles.
func (a *Adopter) Adopt(ctx context.Context) error {
	delay := a.minDelay
	for {
		actx, cancel := context.WithTimeout(ctx, a.timeout)
		err := a.AdoptOnce(actx)
		cancel()
		if err == nil {
			return nil
		}
		a.report(ctx, errors.Wrap(err, "cannot adopt the packages the control plane runs, so the package manager can't plan"))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-a.after(delay):
		}
		delay = min(2*delay, a.maxDelay)
	}
}

// report why the Adopter can't adopt, on the Lock if it exists.
func (a *Adopter) report(ctx context.Context, err error) {
	a.log.Info("Cannot adopt packages", "error", err)
	lock := &v1beta1.Lock{}
	if a.client.Get(ctx, types.NamespacedName{Name: manager.LockName}, lock) != nil {
		return
	}
	a.record.Event(lock, event.Warning(reasonAdopt, err))
	lock.SetConditions(xpv2.ReconcileError(err))
	_ = a.client.Status().Update(ctx, lock, client.FieldOwner(manager.FieldOwner))
}

// AdoptOnce tries to adopt the packages a control plane runs without
// LockRevisions, once.
//
// It adopts nothing if a LockRevision is activating or about to, because
// then this package manager was running, not another one. Otherwise it locks
// each package's running revision, unless the active LockRevision already
// does.
func (a *Adopter) AdoptOnce(ctx context.Context) error {
	cp, err := manager.Observe(ctx, a.client)
	if err != nil {
		return errors.Wrap(err, "cannot observe packages")
	}
	// A LockRevision that's being deleted, such as one turning LockRevisions
	// off ended that another finalizer keeps, doesn't mean this package
	// manager was running.
	active := history.Active(cp.LockRevisions)
	kept := slices.ContainsFunc(cp.LockRevisions, func(lr v1alpha1.LockRevision) bool { return !meta.WasDeleted(&lr) })
	if history.Activating(cp.LockRevisions) != nil || history.Next(cp.LockRevisions) != nil || active == nil && kept {
		return nil
	}

	running, err := a.running(ctx, cp)
	if err != nil {
		return err
	}
	if !Stale(running, history.Packages(active)) {
		return nil
	}

	locked, skipped, err := Lock(ctx, running, a.registry)
	if err != nil {
		return errors.Wrap(err, "cannot lock the packages the control plane runs")
	}
	for k, err := range skipped {
		// Planning reports that it can't fetch the package. Until then
		// its revision keeps running.
		a.log.Info("Cannot adopt package", "kind", k.Kind, "name", k.Name, "error", err)
	}

	// A package the active LockRevision locks keeps whoever installed it.
	// A user may have taken over one the package manager installed.
	installed := history.Packages(active)
	for i, l := range locked {
		if _, ok := installed[plan.KeyOf(l)]; ok {
			locked[i].InstalledBy = manager.InstalledBy(cp.Package(plan.KeyOf(l)))
		}
	}

	if active != nil && manager.JSONEqual(active.Spec.Packages, locked) {
		// What adoption can lock is locked already.
		return nil
	}

	// Record what adoption decided before locking it, so a retry after a
	// failure records it again.
	for _, l := range locked {
		k := plan.KeyOf(l)
		if err := a.annotateDigest(ctx, cp.Revision(k.Kind, l.Revision), l.Digest); err != nil {
			return err
		}
		if _, ok := installed[k]; ok || l.InstalledBy != v1alpha1.InstalledByPackageManager {
			continue
		}
		if err := a.markInstalled(ctx, cp.Package(k)); err != nil {
			return err
		}
	}

	rev := history.MaxRevision(cp.LockRevisions) + 1
	lr := &v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{
		Revision:     rev,
		DesiredState: v1alpha1.LockRevisionActive,
		Origin:       v1alpha1.LockRevisionAdopted,
		Packages:     locked,
	}}
	lr.SetName(history.Name(rev))
	if active != nil {
		lr.Spec.Base = active.GetName()
	}
	if err := a.client.Create(ctx, lr, client.FieldOwner(manager.FieldOwner)); err != nil {
		return errors.Wrapf(err, "cannot create LockRevision %s", lr.GetName())
	}
	a.record.Event(lr, event.Normal(reasonAdopt, "Locked the packages the control plane runs"))
	return nil
}

// Stale returns true if a package runs a revision the supplied LockRevision
// doesn't lock, unless it's a copy of a package the LockRevision locks. A copy
// comes from the same repository, or defines the same APIs. Adoption doesn't
// lock copies, and planning reports their conflict, so they run on unlocked.
func Stale(running []Running, locked map[plan.Key]v1alpha1.LockedPackage) bool {
	for _, r := range running {
		if l, ok := locked[plan.Key{Kind: r.Kind, Name: r.Name}]; ok {
			if l.Revision != r.Revision {
				return true
			}
			continue
		}
		src, _, err := plan.ParseRef(r.Ref)
		if err != nil {
			return true
		}
		copied := false
		for _, l := range locked {
			if l.Kind == r.Kind && plan.Repository(l.Source) == plan.Repository(src) || overlaps(l.APIs, r.APIs) {
				copied = true
			}
		}
		if !copied {
			return true
		}
	}
	return false
}

// running returns the packages the control plane runs.
//
// A revision another package manager created records no digest, and its tag
// may have moved since it installed the package, so we pin the digest its
// runtime runs if we can tell.
func (a *Adopter) running(ctx context.Context, cp *manager.ControlPlane) ([]Running, error) {
	var out []Running
	for _, p := range cp.Packages {
		if p.GetPackageSpec().Package == "" || meta.WasDeleted(p) {
			continue
		}
		var rev v1.PackageRevision
		for _, r := range cp.RevisionsOf(p) {
			if r.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
				continue
			}
			if rev == nil || r.GetPackageRevisionSpec().Revision > rev.GetPackageRevisionSpec().Revision {
				rev = r
			}
		}
		if rev == nil {
			continue
		}
		controls, err := a.controls(ctx, rev)
		if err != nil {
			return nil, err
		}
		r := Running{
			Kind:     plan.KindOf(p),
			Name:     p.GetName(),
			Ref:      rev.GetPackageRevisionSpec().Package,
			Digest:   rev.GetAnnotations()[v1alpha1.AnnotationDigest],
			Revision: rev.GetName(),
			Settings: settingsOf(rev),
			APIs:     apis(rev),
			Controls: controls,
		}
		if _, ok := rev.(v1.PackageRevisionWithRuntime); ok && r.Digest == "" && plan.PinnedDigest(r.Ref) == "" {
			if r.Digest, err = a.digester.RuntimeDigest(ctx, rev); err != nil {
				return nil, errors.Wrapf(err, "cannot tell which digest revision %s runs", rev.GetName())
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// controls returns true if a revision controls the first object it installed.
func (a *Adopter) controls(ctx context.Context, rev v1.PackageRevision) (bool, error) {
	refs := rev.GetPackageRevisionStatus().ObjectRefs
	if len(refs) == 0 {
		return false, nil
	}
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(refs[0].APIVersion)
	u.SetKind(refs[0].Kind)
	err := a.client.Get(ctx, types.NamespacedName{Name: refs[0].Name}, u)
	if kerrors.IsNotFound(err) || kmeta.IsNoMatchError(err) {
		// The object, or the API it was an object of, is gone.
		return false, nil
	}
	if err != nil {
		return false, errors.Wrapf(err, "cannot get %s %s", refs[0].Kind, refs[0].Name)
	}
	return metav1.IsControlledBy(u, rev), nil
}

// annotateDigest records the digest a revision runs, as planning does when it
// creates one.
func (a *Adopter) annotateDigest(ctx context.Context, rev v1.PackageRevision, digest string) error {
	if rev.GetAnnotations()[v1alpha1.AnnotationDigest] == digest {
		return nil
	}
	patch := client.MergeFrom(rev.DeepCopyObject().(client.Object)) //nolint:forcetypeassert // A revision is always a client.Object.
	meta.AddAnnotations(rev, map[string]string{v1alpha1.AnnotationDigest: digest})
	return errors.Wrapf(a.client.Patch(ctx, rev, patch, client.FieldOwner(manager.FieldOwner)), "cannot annotate revision %s", rev.GetName())
}

// markInstalled marks a package as installed by the package manager.
func (a *Adopter) markInstalled(ctx context.Context, p v1.Package) error {
	patch := client.MergeFrom(p.DeepCopyObject().(client.Object)) //nolint:forcetypeassert // A package is always a client.Object.
	meta.AddLabels(p, map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})
	meta.AddAnnotations(p, map[string]string{manager.AnnotationInstalledPackage: p.GetPackageSpec().Package})
	return errors.Wrapf(a.client.Patch(ctx, p, patch, client.FieldOwner(manager.FieldOwner)), "cannot mark %s %s as installed by the package manager", plan.KindOf(p), p.GetName())
}

// settingsOf returns the settings a package revision runs with.
func settingsOf(r v1.PackageRevision) v1alpha1.PackageSettings {
	spec := r.GetPackageRevisionSpec()
	s := v1alpha1.PackageSettings{
		PackagePullSecrets:          v1.RefNames(spec.PackagePullSecrets),
		PackagePullPolicy:           ptr.Deref(spec.PackagePullPolicy, corev1.PullIfNotPresent),
		IgnoreCrossplaneConstraints: ptr.Deref(spec.IgnoreCrossplaneConstraints, false),
		SkipDependencyResolution:    ptr.Deref(spec.SkipDependencyResolution, false),
		CommonLabels:                spec.CommonLabels,
		CommonAnnotations:           spec.CommonAnnotations,
	}
	if rr, ok := r.(v1.PackageRevisionWithRuntime); ok {
		s.RuntimeConfigName = "default"
		if ref := rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference; ref != nil && ref.Name != "" {
			s.RuntimeConfigName = ref.Name
		}
	}
	return s
}

// apis returns the APIs a revision records that it installed.
func apis(r v1.PackageRevision) []string {
	var out []string
	for _, ref := range r.GetPackageRevisionStatus().ObjectRefs {
		switch ref.Kind {
		case "CustomResourceDefinition", "ManagedResourceDefinition", "CompositeResourceDefinition":
			out = append(out, ref.Name)
		}
	}
	return out
}
