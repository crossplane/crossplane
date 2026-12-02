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
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/runtime"
)

// handOff hands each changed runtime over from its old revision to its new
// one, a few at a time, and returns true once every new runtime is ready.
//
// A provider whose old and new revisions both have the SafeHandoff capability
// starts its new runtime beside the old one, then stops the old one once the
// new one has started. Otherwise the old runtime stops before the new one
// starts, because two providers writing at once could fight. A function's new
// runtime starts beside the old one, which keeps serving until the
// LockRevision commits.
func (r *Reconciler) handOff(ctx context.Context, a *activation) (bool, string, error) {
	var waiting []string
	busy := 0
	for _, c := range a.changes {
		if c.key.Kind == plan.KindConfiguration {
			continue
		}
		to, err := r.getRevision(ctx, c.key.Kind, c.to.Revision)
		if err != nil {
			return false, "", err
		}
		if r.ready(to) {
			continue
		}
		if to.GetCondition(v1.TypeRevisionHealthy).Status == corev1.ConditionUnknown {
			// The revision controller hasn't read the package yet,
			// so its capabilities aren't known.
			waiting = append(waiting, fmt.Sprintf("waiting for %s to be validated", to.GetName()))
			continue
		}
		busy++
		if busy > r.handoffs {
			waiting = append(waiting, fmt.Sprintf("%s waits to hand over", c.key))
			continue
		}
		msg, err := r.handOver(ctx, c, to)
		if err != nil {
			return false, "", err
		}
		waiting = append(waiting, msg)
	}
	return len(waiting) == 0, strings.Join(waiting, "; "), nil
}

// handOverAll hands every changed runtime over at once, without waiting for
// any to be ready. A LockRevision that rolls forward uses it once it missed its
// deadline.
func (r *Reconciler) handOverAll(ctx context.Context, a *activation) error {
	for _, c := range a.changes {
		if c.key.Kind == plan.KindConfiguration {
			continue
		}
		if c.fromRev != nil && c.key.Kind == plan.KindProvider {
			if err := r.setDesiredState(ctx, c.fromRev, v1.PackageRevisionInactive); err != nil {
				return err
			}
		}
		if err := r.setDesiredState(ctx, c.toRev, v1.PackageRevisionActive); err != nil {
			return err
		}
		if c.key.Kind == plan.KindProvider {
			if err := r.selectRevision(ctx, c.key.Name, c.toRev.GetName()); err != nil {
				return err
			}
		}
	}
	return nil
}

// handOver takes one step to hand a runtime over to a new revision, and says
// what it waits for.
func (r *Reconciler) handOver(ctx context.Context, c *change, to v1.PackageRevision) (string, error) {
	var from v1.PackageRevision
	if c.fromRev != nil {
		var err error
		if from, err = r.getRevision(ctx, c.key.Kind, c.fromRev.GetName()); err != nil {
			return "", err
		}
	}
	toActive := to.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive

	switch {
	case c.key.Kind == plan.KindFunction || from == nil:
		// Nothing to stop first.
	case r.safeHandoff(ctx, from, to):
		if !toActive {
			return fmt.Sprintf("starting %s", to.GetName()), r.setDesiredState(ctx, to, v1.PackageRevisionActive)
		}
		if !started(to) {
			return fmt.Sprintf("waiting for %s to start", to.GetName()), nil
		}
		if from.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
			if err := r.setDesiredState(ctx, from, v1.PackageRevisionInactive); err != nil {
				return "", err
			}
		}
		return fmt.Sprintf("waiting for %s to be ready", to.GetName()), r.selectRevision(ctx, c.key.Name, to.GetName())
	default:
		if from.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
			return fmt.Sprintf("stopping %s", from.GetName()), r.setDesiredState(ctx, from, v1.PackageRevisionInactive)
		}
		if !toActive && !stopped(from) {
			return fmt.Sprintf("waiting for %s to stop", from.GetName()), nil
		}
	}

	if !toActive {
		if err := r.setDesiredState(ctx, to, v1.PackageRevisionActive); err != nil {
			return "", err
		}
	}
	if c.key.Kind == plan.KindProvider {
		if err := r.selectRevision(ctx, c.key.Name, to.GetName()); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("waiting for %s to be ready: %s", to.GetName(), to.GetCondition(v1.TypeRuntimeHealthy).Message), nil
}

// ready returns true if a revision's runtime has been healthy long enough,
// according to the condition the runtime reports about the revision's current
// generation.
func (r *Reconciler) ready(rev v1.PackageRevision) bool {
	if rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive {
		return false
	}
	c := rev.GetCondition(v1.TypeRuntimeHealthy)
	if c.Status != corev1.ConditionTrue || c.ObservedGeneration != rev.GetGeneration() {
		return false
	}
	return !r.now().Before(c.LastTransitionTime.Add(r.readyFor))
}

// started returns true if a revision's runtime has started, even if it isn't
// ready because it waits to take over.
func started(rev v1.PackageRevision) bool {
	c := rev.GetCondition(v1.TypeRuntimeHealthy)
	if c.ObservedGeneration != rev.GetGeneration() {
		return false
	}
	return c.Status == corev1.ConditionTrue || c.Reason == v1.ReasonRuntimeStandby
}

// stopped returns true if an inactive revision's runtime has stopped.
func stopped(rev v1.PackageRevision) bool {
	c := rev.GetCondition(v1.TypeRuntimeHealthy)
	return c.ObservedGeneration == rev.GetGeneration() && c.Reason == v1.ReasonRuntimeStopped
}

// safeHandoff returns true if a provider's old and new runtimes can run side by
// side. Both must have the SafeHandoff capability, and neither may fix its
// Deployment's name, because a Deployment's selector is immutable.
func (r *Reconciler) safeHandoff(ctx context.Context, from, to v1.PackageRevision) bool {
	for _, rev := range []v1.PackageRevision{from, to} {
		if !pkgmetav1.CapabilitiesContainFuzzyMatch(rev.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeHandoff) {
			return false
		}
		rr, ok := rev.(v1.PackageRevisionWithRuntime)
		if !ok {
			return false
		}
		name, _, err := runtime.ConfigName(ctx, r.config, rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference, rev.GetPackageRevisionStatus().ResolvedPackage)
		if err != nil {
			return false
		}
		drc := &v1beta1.DeploymentRuntimeConfig{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: name}, drc); err != nil {
			return false
		}
		if t := drc.Spec.DeploymentTemplate; t != nil && t.Metadata != nil && t.Metadata.Name != nil {
			return false
		}
	}
	return true
}

// selectRevision points the Services a provider controls at a revision's
// runtime. The runtime controller creates them, and owns everything but their
// selectors. We find them by their controller rather than by the name the
// provider's runtime config gives them, because that config may be the change
// that's failing, and aborting mustn't depend on it.
func (r *Reconciler) selectRevision(ctx context.Context, pkg, rev string) error {
	l := &corev1.ServiceList{}
	if err := r.client.List(ctx, l, client.InNamespace(r.apply.Namespace())); err != nil {
		return errors.Wrapf(err, "cannot list the Services of %s", pkg)
	}
	found := false
	for _, svc := range l.Items {
		ref := metav1.GetControllerOf(&svc)
		if ref == nil || ref.Name != pkg || schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).GroupKind() != v1.ProviderGroupVersionKind.GroupKind() {
			continue
		}
		found = true
		if svc.Spec.Selector[v1.LabelRevision] == rev && len(svc.Spec.Selector) == 1 {
			continue
		}
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Service",
			"metadata":   map[string]any{"namespace": svc.GetNamespace(), "name": svc.GetName()},
			"spec":       map[string]any{"selector": map[string]any{v1.LabelRevision: rev}},
		}}
		//nolint:staticcheck // See Applier.Apply.
		if err := r.client.Patch(ctx, u, client.Apply, client.FieldOwner(apply.FieldOwner), client.ForceOwnership); err != nil {
			return errors.Wrapf(err, "cannot point Service %s of %s at %s", svc.GetName(), pkg, rev)
		}
	}
	if !found {
		// The runtime controller may not have created it yet, or the
		// provider is gone.
		return errors.Wrapf(kerrors.NewNotFound(corev1.Resource("services"), pkg), "cannot find the Service of %s", pkg)
	}
	return nil
}

func metav1IsControlledBy(o, owner metav1.Object) bool {
	return metav1.IsControlledBy(o, owner)
}
