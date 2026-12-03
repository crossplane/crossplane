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

package activation

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// A Change is a package a LockRevision changes, and the revisions it hands
// over between.
type Change struct {
	// HandOff is how the package hands over from the revision that ran it
	// before, as activation recorded it.
	HandOff v1alpha1.HandOff

	// Locked is the package as the LockRevision locks it.
	Locked v1alpha1.LockedPackage

	// Package is the package. It's nil if the package doesn't exist.
	Package client.Object

	// Revision is the package's revision the LockRevision locks. It's nil
	// if the revision doesn't exist.
	Revision v1.PackageRevision

	// From is the revision the package hands over from. It's nil if nothing
	// ran the package before, or if the revision no longer exists.
	From v1.PackageRevision

	// FromOwner is the package that controls From: Package, or the package
	// this one replaces. It's nil if From is, or if that package no longer
	// exists.
	FromOwner client.Object
}

// Key returns the kind and name of the package that changes.
func (c Change) Key() plan.Key {
	return plan.Key{Kind: c.HandOff.Kind, Name: c.HandOff.Name}
}

// HasRuntime returns true if the package runs a runtime.
func (c Change) HasRuntime() bool {
	return c.HandOff.Kind == plan.KindProvider || c.HandOff.Kind == plan.KindFunction
}

// Exists returns true if a changed package and the revision the LockRevision
// locks exist.
func (c Change) Exists() bool {
	return c.Package != nil && c.Revision != nil
}

// HandOffs returns how each package a LockRevision changes hands over from
// the revision that ran it before, and whether activation could run those
// revisions again if it aborts.
//
// A package hands over from the revision of it that the active LockRevision
// locks, or, if it replaces another package, from that package's revision. A
// package whose revision there no longer exists or isn't active, or that the
// active LockRevision doesn't lock, hands over from any other active revision
// of the package, if it has one. For example adoption may not have locked a
// revision, or a LockRevision that gave up rolling forward may have left an
// old revision running. The runtime controller only runs a revision whose
// digest a LockRevision or its package reference pins, so activation can't run
// such a revision again unless one does.
func HandOffs(ctx context.Context, c client.Reader, lr *v1alpha1.LockRevision, all []v1alpha1.LockRevision) ([]v1alpha1.HandOff, bool, error) {
	before := history.Packages(history.Active(all))
	replaces := map[plan.Key]string{}
	for _, ch := range lr.Spec.Changes {
		if ch.Replaces != "" {
			replaces[plan.Key{Kind: ch.Kind, Name: ch.Name}] = ch.Replaces
		}
	}

	restorable := true
	var out []v1alpha1.HandOff
	for _, p := range lr.Spec.Packages {
		k := plan.KeyOf(p)
		b, ok := before[k]
		if ok && b.Revision == p.Revision {
			continue
		}
		if r, replacing := replaces[k]; !ok && replacing {
			b, ok = before[plan.Key{Kind: k.Kind, Name: r}]
		}

		var locked *v1alpha1.LockedPackage
		if ok {
			locked = &b
		}
		from, pinned, err := HandOffFrom(ctx, c, p, locked, all)
		if err != nil {
			return nil, false, err
		}
		restorable = restorable && pinned
		out = append(out, v1alpha1.HandOff{Kind: p.Kind, Name: p.Name, From: from})
	}
	return out, restorable, nil
}

// HandOffFrom returns the revision a package hands over from, given the
// package the active LockRevision locks that it hands over from, if any. It
// also returns whether a LockRevision pins that revision's digest, so
// activation could run it again. HandOffs says which revision that is.
func HandOffFrom(ctx context.Context, c client.Reader, p v1alpha1.LockedPackage, locked *v1alpha1.LockedPackage, all []v1alpha1.LockRevision) (*v1alpha1.HandOffRevision, bool, error) {
	var from *v1alpha1.HandOffRevision
	if locked != nil {
		rev, err := GetRevision(ctx, c, p.Kind, locked.Revision)
		if err != nil && !kerrors.IsNotFound(err) {
			return nil, false, err
		}
		if err == nil {
			from = &v1alpha1.HandOffRevision{Package: locked.Name, Revision: locked.Revision}
		}
		if err == nil && rev.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
			return from, true, nil
		}
	}
	// Look for another active revision of the package the locked one
	// belongs to, which is the package this one replaces if it does.
	owner := p
	if locked != nil {
		owner.Name = locked.Name
	}
	rev, err := Stray(ctx, c, owner)
	if err != nil {
		return nil, false, err
	}
	if rev != nil {
		return &v1alpha1.HandOffRevision{Package: owner.Name, Revision: rev.GetName()}, history.Digest(all, rev) != "", nil
	}
	return from, true, nil
}

// Stray returns the first active revision of a package, by name, that the
// package controls other than the one the supplied locked package names. It
// returns nil if there's none.
func Stray(ctx context.Context, c client.Reader, p v1alpha1.LockedPackage) (v1.PackageRevision, error) {
	pkg, err := GetPackage(ctx, c, plan.KeyOf(p))
	if kerrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l, err := listRevisions(p.Kind)
	if err != nil {
		return nil, err
	}
	if err := c.List(ctx, l, client.MatchingLabels{v1.LabelParentPackage: p.Name}); err != nil {
		return nil, errors.Wrapf(err, "cannot list the revisions of %s %s", p.Kind, p.Name)
	}
	revs := l.GetRevisions()
	slices.SortFunc(revs, func(a, b v1.PackageRevision) int { return cmp.Compare(a.GetName(), b.GetName()) })
	for _, rev := range revs {
		if rev.GetName() == p.Revision || rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive || !metav1.IsControlledBy(rev, pkg) {
			continue
		}
		return rev, nil
	}
	return nil, nil
}

// OnFailure returns what activation does if a LockRevision fails before it
// commits. A LockRevision aborts, restoring what ran before it, unless:
//
//   - the package manager adopted it, so its revisions ran before it
//     activated and there's nothing to restore;
//   - it makes breaking schema changes, which a user approved knowing an old
//     runtime may not handle the new schemas; or
//   - it hands over from a revision activation can't run again.
//
// Activation decides again as it activates: it can't abort once expanding
// schemas adds fields, or once it promotes schemas.
func OnFailure(lr *v1alpha1.LockRevision, restorable bool) v1alpha1.FailureAction {
	if history.IsAdopted(lr) || !restorable {
		return v1alpha1.FailureActionRollForward
	}
	for _, ch := range lr.Spec.Changes {
		if ch.NeedsApproval == v1alpha1.ApprovalBreakingSchemaChange {
			return v1alpha1.FailureActionRollForward
		}
	}
	return v1alpha1.FailureActionAbort
}

// LoadChanges loads each package an activating LockRevision changes, and the
// revisions it hands over between. It reads only the LockRevision's spec and
// what activation recorded in its status, never the LockRevision that was
// active before.
//
// The package manager creates the packages and revisions a LockRevision needs
// just before it creates the LockRevision, so the client's cache may not have
// them yet. Before we decide one doesn't exist we read it with the supplied
// reader, which should read from the API server.
func LoadChanges(ctx context.Context, c, confirm client.Reader, lr *v1alpha1.LockRevision) ([]Change, error) {
	get := func(get func(client.Reader) (client.Object, error)) (client.Object, error) {
		o, err := get(c)
		if kerrors.IsNotFound(err) {
			o, err = get(confirm)
		}
		if kerrors.IsNotFound(err) {
			return nil, nil
		}
		return o, err
	}
	locked := history.Packages(lr)

	out := make([]Change, 0, len(lr.Status.HandOffs))
	for _, ho := range lr.Status.HandOffs {
		k := plan.Key{Kind: ho.Kind, Name: ho.Name}
		ch := Change{HandOff: ho, Locked: locked[k]}

		pkg, err := get(func(r client.Reader) (client.Object, error) { return GetPackage(ctx, r, k) })
		if err != nil {
			return nil, err
		}
		ch.Package = pkg

		rev, err := get(func(r client.Reader) (client.Object, error) { return GetRevision(ctx, r, k.Kind, ch.Locked.Revision) })
		if err != nil {
			return nil, err
		}
		if rev != nil {
			ch.Revision = rev.(v1.PackageRevision) //nolint:forcetypeassert // GetRevision returns a PackageRevision.
		}

		if ho.From != nil {
			from, err := get(func(r client.Reader) (client.Object, error) { return GetRevision(ctx, r, k.Kind, ho.From.Revision) })
			if err != nil {
				return nil, err
			}
			if from != nil {
				ch.From = from.(v1.PackageRevision) //nolint:forcetypeassert // GetRevision returns a PackageRevision.
				ch.FromOwner = pkg
			}
			if from != nil && ho.From.Package != ho.Name {
				// Committing deletes the package this one replaces,
				// and garbage collection its revision.
				owner, err := get(func(r client.Reader) (client.Object, error) {
					return GetPackage(ctx, r, plan.Key{Kind: k.Kind, Name: ho.From.Package})
				})
				if err != nil {
					return nil, err
				}
				ch.FromOwner = owner
			}
		}
		out = append(out, ch)
	}
	return out, nil
}

// Failures returns why an activating LockRevision must stop activating before
// it takes another step, as the failures it records, or nil if it may carry
// on. It stops if:
//
//   - someone deletes it, or a package a user installed that it changes;
//   - a package it changes, or the revision it locks, doesn't exist; or
//   - a runtime it hands over isn't ready within the deadline of starting to
//     hand over, and still isn't.
//
// It also stops if a step makes no progress for the deadline. Stalled returns
// those failures.
func Failures(lr *v1alpha1.LockRevision, cs []Change, now time.Time, o Options) []v1alpha1.PackageFailure {
	if meta.WasDeleted(lr) {
		return []v1alpha1.PackageFailure{LockRevisionFailure(lr, "the LockRevision was deleted")}
	}
	for _, c := range cs {
		switch {
		case c.Package == nil:
			return []v1alpha1.PackageFailure{{Kind: c.HandOff.Kind, Name: c.HandOff.Name, Message: "the package doesn't exist"}}
		case c.Revision == nil:
			return []v1alpha1.PackageFailure{{Kind: c.HandOff.Kind, Name: c.HandOff.Name, Message: fmt.Sprintf("its revision %s doesn't exist", c.Locked.Revision)}}
		case c.Locked.InstalledBy == v1alpha1.InstalledByUser && meta.WasDeleted(c.Package):
			return []v1alpha1.PackageFailure{{Kind: c.HandOff.Kind, Name: c.HandOff.Name, Message: "the package was deleted"}}
		}
	}

	// Each runtime has the deadline to become ready from when we start to
	// hand it over, however many hand over before it. A runtime that's
	// ready now didn't fail, even if we didn't see it become ready in
	// time, for example because Crossplane was down.
	if lr.Status.Phase != v1alpha1.PhaseHandOff {
		return nil
	}
	var out []v1alpha1.PackageFailure
	for _, c := range cs {
		ho := c.HandOff
		if ho.StartTime == nil || ho.FinishTime != nil || !now.After(ho.StartTime.Add(o.Deadline)) || Ready(c.Revision, now, o.ReadyFor, o.External[ho.Kind]) {
			continue
		}
		out = append(out, v1alpha1.PackageFailure{Kind: ho.Kind, Name: ho.Name, Message: fmt.Sprintf("runtime wasn't ready within %s: %s", o.Deadline, v1.PackageHealth(c.Revision).Message)})
	}
	return out
}

// Stalled returns why an activating LockRevision whose phase made no progress
// for the deadline must stop activating, as the failures it records. It blames
// each package it changes whose new revision is active but not healthy. If
// there's none it blames itself, saying why the phase didn't progress.
func Stalled(lr *v1alpha1.LockRevision, cs []Change, deadline time.Duration, why string) []v1alpha1.PackageFailure {
	var out []v1alpha1.PackageFailure
	for _, c := range cs {
		if c.Revision.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
			continue
		}
		if h := v1.PackageHealth(c.Revision); h.Status != corev1.ConditionTrue {
			out = append(out, v1alpha1.PackageFailure{Kind: c.HandOff.Kind, Name: c.HandOff.Name, Message: h.Message})
		}
	}
	if len(out) > 0 {
		return out
	}
	msg := fmt.Sprintf("phase %s made no progress within %s: %s", lr.Status.Phase, deadline, why)
	return []v1alpha1.PackageFailure{LockRevisionFailure(lr, msg)}
}

// LockRevisionFailure returns a failure of a LockRevision that isn't any one
// package's, like a deadline passing.
func LockRevisionFailure(lr *v1alpha1.LockRevision, msg string) v1alpha1.PackageFailure {
	return v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: lr.GetName(), Message: msg}
}

// Unhealthy returns why each package a LockRevision changes whose new revision
// isn't healthy isn't.
func Unhealthy(cs []Change) []string {
	var out []string
	for _, c := range cs {
		if h := v1.PackageHealth(c.Revision); h.Status != corev1.ConditionTrue {
			out = append(out, fmt.Sprintf("%s isn't healthy: %s", c.Key(), h.Message))
		}
	}
	return out
}

// FetchPackages fetches what each package a LockRevision changes installs, at
// the digest the LockRevision pins.
func FetchPackages(ctx context.Context, f Fetcher, cs []Change) (map[plan.Key]*content.Package, error) {
	out := make(map[plan.Key]*content.Package, len(cs))
	for _, c := range cs {
		p, err := f.Fetch(ctx, plan.Ref(c.Locked.Source, c.Locked.Digest), c.Locked.Settings.PackagePullSecrets...)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot fetch %s", c.Key())
		}
		out[c.Key()] = p
	}
	return out, nil
}

// GetPackage gets a package.
func GetPackage(ctx context.Context, c client.Reader, k plan.Key) (client.Object, error) {
	p := &unstructured.Unstructured{}
	p.SetAPIVersion(plan.APIVersion)
	p.SetKind(k.Kind)
	return p, errors.Wrapf(c.Get(ctx, types.NamespacedName{Name: k.Name}, p), "cannot get %s", k)
}

// GetRevision gets a package revision of the supplied kind of package.
func GetRevision(ctx context.Context, c client.Reader, kind, name string) (v1.PackageRevision, error) {
	var rev v1.PackageRevision
	switch kind {
	case plan.KindProvider:
		rev = &v1.ProviderRevision{}
	case plan.KindConfiguration:
		rev = &v1.ConfigurationRevision{}
	case plan.KindFunction:
		rev = &v1.FunctionRevision{}
	default:
		return nil, errors.Errorf("unknown kind of package %q", kind)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: name}, rev); err != nil {
		return nil, errors.Wrapf(err, "cannot get %s revision %s", kind, name)
	}
	// Activation applies objects the revision controls, which need the
	// revision's kind, and a typed object from a cache has none.
	rev.GetObjectKind().SetGroupVersionKind(v1.SchemeGroupVersion.WithKind(kind + "Revision"))
	return rev, nil
}

func listRevisions(kind string) (v1.PackageRevisionList, error) {
	switch kind {
	case plan.KindProvider:
		return &v1.ProviderRevisionList{}, nil
	case plan.KindConfiguration:
		return &v1.ConfigurationRevisionList{}, nil
	case plan.KindFunction:
		return &v1.FunctionRevisionList{}, nil
	}
	return nil, errors.Errorf("unknown kind of package %q", kind)
}

// ProgressTime returns when an activation last made progress. It returns the
// zero time if it never did, so any deadline has passed.
func ProgressTime(lr *v1alpha1.LockRevision) time.Time {
	if lr.Status.ProgressTime == nil {
		return time.Time{}
	}
	return lr.Status.ProgressTime.Time
}
