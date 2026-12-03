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
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/runtime"
)

// HandOffOptions configure how HandOff hands runtimes over.
type HandOffOptions struct {
	// Now is the time.
	Now time.Time

	// ReadyFor is how long a new runtime must stay healthy to be ready.
	ReadyFor time.Duration

	// MaxConcurrent is how many runtimes hand over at once.
	MaxConcurrent int

	// Deadline is how long a runtime that rolls forward waits for its old
	// runtime to stop before it starts anyway, from when its hand-off
	// started.
	Deadline time.Duration

	// RollForward hands each runtime over without waiting for it to become
	// ready.
	RollForward bool

	// GiveUp hands every runtime left over at once, without waiting for
	// anything, so the activation ends. A LockRevision that rolls forward
	// gives up once handing over makes no progress for the deadline. A
	// runtime that fails to hand over stays as it is.
	GiveUp bool

	// External is the kinds of package whose runtimes an external
	// controller runs.
	External map[string]bool

	// Namespace is the namespace runtimes run in.
	Namespace string

	// Config is where to find ImageConfigs, which can choose the runtime
	// config a revision runs with.
	Config xpkg.ConfigStore
}

// HandOff takes a step to hand each changed package's runtime over from the
// revision it hands over from to its new revision, and returns what it waits
// for. It hands at most MaxConcurrent runtimes over at once, starting each in
// the order the LockRevision recorded them. It records when each hand-off
// starts and finishes in the LockRevision's status, so the deadline bounds
// each runtime from when its own hand-off starts. Starting or finishing a
// hand-off is progress, which it records too, unless it gave up waiting.
func HandOff(ctx context.Context, c client.Client, lr *v1alpha1.LockRevision, cs []Change, o HandOffOptions) ([]string, error) {
	changes := make(map[plan.Key]Change, len(cs))
	for _, ch := range cs {
		changes[ch.Key()] = ch
	}
	busy := 0
	for _, ho := range lr.Status.HandOffs {
		if _, ok := changes[plan.Key{Kind: ho.Kind, Name: ho.Name}]; ok && ho.StartTime != nil && ho.FinishTime == nil {
			busy++
		}
	}
	progress := func(t *metav1.Time) {
		if !o.GiveUp {
			lr.Status.ProgressTime = t.DeepCopy()
		}
	}

	var waiting []string
	var errs []error
	for i := range lr.Status.HandOffs {
		ho := &lr.Status.HandOffs[i]
		ch, ok := changes[plan.Key{Kind: ho.Kind, Name: ho.Name}]
		if !ok || !ch.HasRuntime() || ho.FinishTime != nil {
			continue
		}
		if ho.StartTime == nil {
			if busy >= o.MaxConcurrent && !o.GiveUp {
				waiting = append(waiting, fmt.Sprintf("%s waits its turn to hand over", ch.Key()))
				continue
			}
			// We record that a hand-off started before we take a
			// step, so we never touch a runtime whose hand-off we
			// haven't recorded. Slots are counted from the record,
			// and aborting waits for the runtimes it records to
			// stop. A LockRevision that gives up never aborts, and
			// ignores slots, so it needn't wait.
			ho.StartTime = &metav1.Time{Time: o.Now}
			progress(ho.StartTime)
			busy++
			if !o.GiveUp {
				waiting = append(waiting, fmt.Sprintf("starting to hand %s over", ch.Key()))
				continue
			}
		}
		// An error handing one runtime over doesn't stop the others.
		// Giving up, we record it as what we gave up on.
		ch.HandOff = *ho
		finished, msg, err := HandOver(ctx, c, ch, o)
		switch {
		case err != nil && o.GiveUp:
			waiting = append(waiting, fmt.Sprintf("cannot hand %s over: %s", ch.Key(), err))
			continue
		case err != nil:
			errs = append(errs, errors.Wrapf(err, "cannot hand %s over", ch.Key()))
			continue
		case !finished:
			waiting = append(waiting, msg)
			continue
		}
		ho.FinishTime = &metav1.Time{Time: o.Now}
		progress(ho.FinishTime)
		busy--
	}
	return waiting, errors.Join(errs...)
}

// FinishHandOffs makes sure each package a LockRevision that rolled forward
// hands over runs its new runtime, before committing stops the old ones. An
// error may have stopped a hand-off when we gave up waiting, and someone may
// have deleted a new revision the package manager then created again,
// inactive. It starts each new runtime that isn't active, and records its
// hand-off finished, so Retire then stops the old one.
//
// If it can't start a new runtime, it starts the old one again, points the
// provider's Services back at it, and records the hand-off unfinished, so the
// package keeps running and committing leaves it alone. We read each new
// revision with the supplied reader, which should read from the API server.
// The supplied changes, and a cache, may not show that a hand-off has just
// started a new runtime, and we mustn't start the old one beside it.
func FinishHandOffs(ctx context.Context, c client.Client, rd client.Reader, lr *v1alpha1.LockRevision, cs []Change, now time.Time, namespace string, external map[string]bool) error {
	changes := make(map[plan.Key]Change, len(cs))
	for _, ch := range cs {
		changes[ch.Key()] = ch
	}
	var errs []error
	for i := range lr.Status.HandOffs {
		ho := &lr.Status.HandOffs[i]
		ch, ok := changes[plan.Key{Kind: ho.Kind, Name: ho.Name}]
		if !ok || !ch.HasRuntime() {
			continue
		}
		// The supplied changes may show a new revision someone has
		// deleted. Its package must run its old runtime.
		to, err := GetRevision(ctx, rd, ho.Kind, ch.Revision.GetName())
		if err != nil && !kerrors.IsNotFound(err) {
			errs = append(errs, err)
			continue
		}
		if err == nil && to.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
			err = SetDesiredState(ctx, c, to, v1.PackageRevisionActive)
		}
		if err != nil {
			errs = append(errs, errors.Wrapf(err, "cannot hand %s over", ch.Key()))
			ho.FinishTime = nil
			if ch.From == nil {
				continue
			}
			errs = append(errs, SetDesiredState(ctx, c, ch.From, v1.PackageRevisionActive))
			if ch.HandOff.Kind == plan.KindProvider && !external[ch.HandOff.Kind] {
				_, err := PointProviderServices(ctx, c, namespace, ch.HandOff.From.Package, ch.From.GetName())
				errs = append(errs, err)
			}
			continue
		}
		if ho.StartTime == nil {
			ho.StartTime = &metav1.Time{Time: now}
		}
		if ho.FinishTime == nil {
			ho.FinishTime = &metav1.Time{Time: now}
		}
	}
	return errors.Join(errs...)
}

// HandOver takes a step to hand a package's runtime over to its new revision.
// It returns true once the new runtime is ready, or, if rolling forward, once
// it starts the new runtime. Otherwise it says what it waits for.
//
// A function's new runtime starts beside the old one, which keeps serving until
// the LockRevision commits. ReplaceProvider says how a provider's runtime hands
// over.
func HandOver(ctx context.Context, c client.Client, ch Change, o HandOffOptions) (bool, string, error) {
	to := ch.Revision
	external := o.External[ch.HandOff.Kind]
	toActive := to.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive

	if ch.HandOff.Kind == plan.KindProvider && ch.From != nil {
		var waiting string
		var err error
		if toActive, waiting, err = ReplaceProvider(ctx, c, ch, o); err != nil || waiting != "" {
			return false, waiting, err
		}
	}

	if !toActive {
		if err := SetDesiredState(ctx, c, to, v1.PackageRevisionActive); err != nil {
			return false, "", err
		}
	}

	// Crossplane doesn't run the Services of a provider whose runtime an
	// external controller runs. Giving up, we leave pointing Services to
	// committing, which points them again.
	if ch.HandOff.Kind == plan.KindProvider && !external && !o.GiveUp {
		found, err := PointProviderServices(ctx, c, o.Namespace, ch.HandOff.Name, to.GetName())
		if err != nil {
			return false, "", err
		}
		if !found {
			return false, fmt.Sprintf("waiting for the runtime controller to create the Service of %s", ch.HandOff.Name), nil
		}
	}

	if o.RollForward || Ready(to, o.Now, o.ReadyFor, external) {
		return true, "", nil
	}
	return false, fmt.Sprintf("waiting for %s to be ready: %s", to.GetName(), to.GetCondition(v1.TypeRuntimeHealthy).Message), nil
}

// ReplaceProvider takes a step to replace a provider's old runtime with its new
// one. It returns whether the new revision is active, and what it waits for
// before it may activate it, if anything.
//
// A provider whose old and new revisions both have the SafeHandoff capability
// starts its new runtime beside the old one, then stops the old one once the
// new one has started. The new one takes over when the old one releases its
// lease. Otherwise the old runtime stops before the new one starts, because two
// providers writing at once could fight over external resources.
//
// An external controller that runs runtimes knows nothing of LockRevisions. It
// doesn't say when a runtime has stopped, or which generation of a revision
// its health is about, so we don't wait for an old runtime to stop.
//
// Rolling forward, we start a new runtime even if the old one hasn't stopped
// once the deadline has passed since its hand-off started, so the activation
// ends. Giving up, we wait for nothing.
func ReplaceProvider(ctx context.Context, c client.Client, ch Change, o HandOffOptions) (bool, string, error) {
	to, from := ch.Revision, ch.From
	external := o.External[ch.HandOff.Kind]
	toActive := to.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive
	impatient := o.GiveUp || o.RollForward && ch.HandOff.StartTime != nil && o.Now.After(ch.HandOff.StartTime.Add(o.Deadline))

	// We can't tell whether a provider can hand off safely until the
	// revision controller reads its package's capabilities. Giving up, we
	// hand it off as if it can't.
	safe := false
	switch {
	case toActive || to.GetCondition(v1.TypeRevisionHealthy).Status != corev1.ConditionUnknown:
		var err error
		if safe, err = SafeHandoff(ctx, c, o.Config, from, to); err != nil && !o.GiveUp {
			return toActive, "", err
		}
	case !o.GiveUp:
		return toActive, fmt.Sprintf("waiting for the revision controller to validate %s", to.GetName()), nil
	}

	// Once we don't wait for the old runtime to stop we start the new one
	// first, so if we can't, the old one keeps running.
	if (safe || impatient) && !toActive {
		if err := SetDesiredState(ctx, c, to, v1.PackageRevisionActive); err != nil {
			return toActive, "", err
		}
		if !o.RollForward {
			return true, fmt.Sprintf("starting %s", to.GetName()), nil
		}
		toActive = true
	}
	if safe && !o.RollForward && !Started(to, external) {
		return toActive, fmt.Sprintf("waiting for %s to start", to.GetName()), nil
	}
	if from.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
		if err := SetDesiredState(ctx, c, from, v1.PackageRevisionInactive); err != nil {
			return toActive, "", err
		}
		if !safe && !impatient {
			return toActive, fmt.Sprintf("stopping %s", from.GetName()), nil
		}
		return toActive, "", nil
	}
	if !safe && !toActive && !impatient && !Stopped(from, external) {
		return toActive, fmt.Sprintf("waiting for %s to stop", from.GetName()), nil
	}
	return toActive, "", nil
}

// StopNew stops each changed package's new runtime, and returns the runtimes
// that haven't stopped yet. A runtime that's inactive and whose hand-off hadn't
// started never ran, so we don't wait for it. A revision that doesn't exist
// runs no runtime.
func StopNew(ctx context.Context, c client.Client, cs []Change, external map[string]bool) ([]string, error) {
	var waiting []string
	for _, ch := range cs {
		if !ch.HasRuntime() || ch.Revision == nil {
			continue
		}
		active := ch.Revision.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive
		if !active && ch.HandOff.StartTime == nil {
			continue
		}
		if active {
			if err := SetDesiredState(ctx, c, ch.Revision, v1.PackageRevisionInactive); err != nil {
				return nil, err
			}
			waiting = append(waiting, fmt.Sprintf("stopping %s", ch.Revision.GetName()))
			continue
		}
		if !Stopped(ch.Revision, external[ch.HandOff.Kind]) {
			waiting = append(waiting, fmt.Sprintf("waiting for %s to stop", ch.Revision.GetName()))
		}
	}
	return waiting, nil
}

// Restore runs each changed package's old revision again, points its
// provider's Services at it, and gives it back control of the schemas it
// installed, as they are. It leaves the schemas as they are, because aborting
// is only possible until expanding schemas adds fields.
func Restore(ctx context.Context, c client.Client, a Applier, cs []Change, namespace string, external map[string]bool) error {
	for _, ch := range cs {
		if ch.From == nil {
			continue
		}
		if err := SetDesiredState(ctx, c, ch.From, v1.PackageRevisionActive); err != nil {
			return err
		}
		if ch.HandOff.Kind == plan.KindProvider && !external[ch.HandOff.Kind] {
			// A provider someone deleted has no Service to point.
			if _, err := PointProviderServices(ctx, c, namespace, ch.HandOff.From.Package, ch.From.GetName()); err != nil {
				return err
			}
		}
		if ch.FromOwner == nil {
			continue
		}
		if err := RestoreControl(ctx, c, a, ch); err != nil {
			return err
		}
	}
	return nil
}

// PointServices points the Services of each provider a LockRevision locks at
// the revision it locks, if that revision runs. A provider someone deleted, or
// whose runtime an external controller runs, has no Services to point.
//
// The revision of each provider the LockRevision changes runs once its
// hand-off finishes. A provider whose hand-off didn't finish, or whose new
// revision someone deleted, may run only its old revision, so we leave its
// Services pointing there. So may a provider the LockRevision doesn't change,
// if an earlier LockRevision that rolled forward couldn't start the revision
// it locks.
func PointServices(ctx context.Context, c client.Client, lr *v1alpha1.LockRevision, cs []Change, namespace string, external map[string]bool) error {
	if external[plan.KindProvider] {
		return nil
	}
	changed := make(map[plan.Key]bool, len(cs))
	for _, ch := range cs {
		changed[ch.Key()] = true
	}
	unfinished := Unfinished(lr)
	for _, p := range lr.Spec.Packages {
		k := plan.KeyOf(p)
		if p.Kind != plan.KindProvider || unfinished[k] {
			continue
		}
		if !changed[k] {
			rev, err := GetRevision(ctx, c, p.Kind, p.Revision)
			if kerrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return err
			}
			if rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
				continue
			}
		}
		if _, err := PointProviderServices(ctx, c, namespace, p.Name, p.Revision); err != nil {
			return err
		}
	}
	return nil
}

// PointProviderServices points the Services a provider controls at a
// revision's runtime, and returns false if the provider controls none. The
// runtime controller creates them, and owns everything but their selectors.
// We find them by their controller rather than by the name the provider's
// runtime config gives them, because that config may be the change that's
// failing, and aborting mustn't depend on it.
func PointProviderServices(ctx context.Context, c client.Client, namespace, provider, rev string) (bool, error) {
	svcs, err := apply.ProviderServices(ctx, c, namespace, provider)
	if err != nil {
		return false, err
	}
	for _, svc := range svcs {
		if svc.Spec.Selector[v1.LabelRevision] == rev && len(svc.Spec.Selector) == 1 {
			continue
		}
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Service",
			"metadata":   map[string]any{"namespace": svc.GetNamespace(), "name": svc.GetName()},
			"spec":       map[string]any{"selector": map[string]any{v1.LabelRevision: rev}},
		}}
		//nolint:staticcheck // Applying with client.Apply needs typed apply configurations, which unstructured objects don't have.
		if err := c.Patch(ctx, u, client.Apply, client.FieldOwner(apply.FieldOwner), client.ForceOwnership); err != nil {
			return false, errors.Wrapf(err, "cannot point Service %s of %s at %s", svc.GetName(), provider, rev)
		}
	}
	return len(svcs) > 0, nil
}

// SetDesiredState activates or deactivates a revision. The package manager
// creates a revision, and only activation changes its desired state after
// that, so we apply only the desired state. We apply it whatever the supplied
// copy of the revision says, because the copy may be stale.
func SetDesiredState(ctx context.Context, c client.Client, rev v1.PackageRevision, s v1.PackageRevisionDesiredState) error {
	gvk, err := apiutil.GVKForObject(rev, c.Scheme())
	if err != nil {
		return errors.Wrapf(err, "cannot determine the kind of revision %s", rev.GetName())
	}
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"desiredState": string(s)}}}
	u.SetGroupVersionKind(gvk)
	u.SetName(rev.GetName())
	//nolint:staticcheck // Applying with client.Apply needs typed apply configurations, which Crossplane's APIs don't have.
	return errors.Wrapf(c.Patch(ctx, u, client.Apply, client.FieldOwner(apply.FieldOwner), client.ForceOwnership), "cannot set %s to %s", rev.GetName(), s)
}

// Ready returns true if a revision's runtime has been healthy for the supplied
// duration, according to the condition the runtime controller reports about
// the revision's current generation. An external controller doesn't report
// which generation its condition is about.
func Ready(rev v1.PackageRevision, now time.Time, readyFor time.Duration, external bool) bool {
	if rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
		return false
	}
	c := rev.GetCondition(v1.TypeRuntimeHealthy)
	if c.Status != corev1.ConditionTrue || (!external && c.ObservedGeneration != rev.GetGeneration()) {
		return false
	}
	return !now.Before(c.LastTransitionTime.Add(readyFor))
}

// Started returns true if a revision's runtime has started, even if it isn't
// ready because it waits to take over.
func Started(rev v1.PackageRevision, external bool) bool {
	c := rev.GetCondition(v1.TypeRuntimeHealthy)
	if external {
		return c.Status == corev1.ConditionTrue
	}
	if c.ObservedGeneration != rev.GetGeneration() {
		return false
	}
	return c.Status == corev1.ConditionTrue || c.Reason == v1.ReasonRuntimeStandby
}

// Stopped returns true if an inactive revision's runtime has stopped. An
// external controller doesn't say, so we take its word for it.
func Stopped(rev v1.PackageRevision, external bool) bool {
	if external {
		return true
	}
	c := rev.GetCondition(v1.TypeRuntimeHealthy)
	return c.ObservedGeneration == rev.GetGeneration() && c.Reason == v1.ReasonRuntimeStopped
}

// SafeHandoff returns true if a provider's old and new runtimes can run side by
// side. Both must have the SafeHandoff capability, and neither may fix its
// Deployment's name, because a Deployment's selector is immutable.
func SafeHandoff(ctx context.Context, c client.Reader, cs xpkg.ConfigStore, from, to v1.PackageRevision) (bool, error) {
	for _, rev := range []v1.PackageRevision{from, to} {
		if !pkgmetav1.CapabilitiesContainFuzzyMatch(rev.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeHandoff) {
			return false, nil
		}
	}
	for _, rev := range []v1.PackageRevision{from, to} {
		rr, ok := rev.(v1.PackageRevisionWithRuntime)
		if !ok {
			return false, nil
		}
		drc, err := runtime.DeploymentRuntimeConfig(ctx, c, cs, rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference, rev.GetPackageRevisionStatus().ResolvedPackage)
		if err != nil {
			return false, errors.Wrapf(err, "cannot tell whether %s can run beside another revision", rev.GetName())
		}
		if t := drc.Spec.DeploymentTemplate; t != nil && t.Metadata != nil && t.Metadata.Name != nil {
			return false, nil
		}
	}
	return true, nil
}
