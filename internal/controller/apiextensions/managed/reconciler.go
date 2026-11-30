/*
Copyright 2025 The Crossplane Authors.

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

// Package managed manages the lifecycle of MRD controllers.
package managed

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"

	"github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	protectionv1beta1 "github.com/crossplane/crossplane/apis/v2/protection/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/engine"
	"github.com/crossplane/crossplane/v2/internal/features"
	"github.com/crossplane/crossplane/v2/internal/ssa"
)

const (
	timeout = 2 * time.Minute
)

// Event reasons.
const (
	reasonReconcile event.Reason = "Reconcile"
	reasonPaused    event.Reason = "ReconciliationPaused"
	reasonApplyCRD  event.Reason = "ApplyCustomResourceDefinition"
)

// FieldOwnerMRD is the field manager name used when applying CRDs.
const FieldOwnerMRD = "apiextensions.crossplane.io/managed"

type appliedCRD struct {
	hash  [32]byte
	crdRV string
}

// A Reconciler reconciles ManagedResourceDefinitions.
type Reconciler struct {
	client client.Client

	managedFields ssa.ManagedFieldsUpgrader

	// engine is used to dynamically start protection controllers that watch
	// MR instances when provider deletion protection is enabled. It is nil
	// when the feature is disabled.
	engine   *engine.ControllerEngine
	features *feature.Flags

	// Skips SSA patches for CRDs unchanged since the last apply.
	appliedCRDs sync.Map

	log        logging.Logger
	record     event.Recorder
	conditions conditions.Manager
}

// Reconcile a CompositeResourceDefinition by defining a new kind of composite
// resource and starting a controller to reconcile it.
func (r *Reconciler) Reconcile(ogctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit // Reconcilers are complex. Be wary of adding more.
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ogctx, timeout)
	defer cancel()

	mrd := &v1alpha1.ManagedResourceDefinition{}
	if err := r.client.Get(ctx, req.NamespacedName, mrd); err != nil {
		if kerrors.IsNotFound(err) {
			r.appliedCRDs.Delete(req.Name)
		}
		// In case object is not found, most likely the object was deleted and
		// then disappeared while the event was in the processing queue. We
		// don't need to take any action in that case.
		log.Debug("cannot get ManagedResourceDefinition", "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get ManagedResourceDefinition")
	}

	statusBefore := mrd.Status.DeepCopy()
	status := r.conditions.For(mrd)

	log = log.WithValues(
		"uid", mrd.GetUID(),
		"version", mrd.GetResourceVersion(),
		"name", mrd.GetName(),
	)

	if meta.WasDeleted(mrd) {
		r.appliedCRDs.Delete(mrd.GetName())
		r.cleanupProtection(ctx, log, mrd.GetName())
		status.MarkConditions(v1alpha1.TerminatingManaged())
		if statusChanged(statusBefore, &mrd.Status) {
			return reconcile.Result{}, errors.Wrap(r.client.Status().Update(ogctx, mrd), "cannot update status of ManagedResourceDefinition")
		}
		return reconcile.Result{}, nil
	}
	// Check for pause annotation
	if meta.IsPaused(mrd) {
		log.Info("reconciliation is paused")
		r.record.Event(mrd, event.Normal(reasonPaused, "Reconciliation is paused via the pause annotation"))
		return reconcile.Result{}, nil
	}

	if !mrd.Spec.State.IsActive() {
		r.appliedCRDs.Delete(mrd.GetName())
		r.cleanupProtection(ctx, log, mrd.GetName())
		status.MarkConditions(v1alpha1.InactiveManaged())
		if statusChanged(statusBefore, &mrd.Status) {
			return reconcile.Result{}, errors.Wrap(r.client.Status().Update(ogctx, mrd), "cannot update status of ManagedResourceDefinition")
		}
		return reconcile.Result{}, nil
	}

	// Read the CRD to check ownership before changing it.
	crd := &extv1.CustomResourceDefinition{}
	getErr := r.client.Get(ctx, types.NamespacedName{Name: mrd.GetName()}, crd)
	if err := resource.IgnoreNotFound(getErr); err != nil {
		log.Debug("cannot get CustomResourceDefinition", "error", err)
		r.record.Event(mrd, event.Warning(reasonReconcile, err))
		status.MarkConditions(v1alpha1.BlockedManaged().WithMessage("unable to get CustomResourceDefinition, see events"))
		if statusChanged(statusBefore, &mrd.Status) {
			_ = r.client.Status().Update(ogctx, mrd)
		}
		return reconcile.Result{}, errors.Wrap(err, "cannot get CustomResourceDefinition")
	}

	if getErr == nil && !mayApplyTo(mrd, crd) {
		r.appliedCRDs.Delete(mrd.GetName())
		err := errors.Errorf("CustomResourceDefinition %q already exists and is not owned by this ManagedResourceDefinition; check which package or tool installed it", crd.GetName())
		r.record.Event(mrd, event.Warning(reasonApplyCRD, err))
		status.MarkConditions(v1alpha1.BlockedManaged().WithMessage(err.Error()))
		_ = r.client.Status().Update(ogctx, mrd)
		return reconcile.Result{}, err
	}

	// Upgrade the CRD's managed fields from client-side to server-side
	// apply. This is necessary when a CRD was previously managed using
	// client-side apply, but should now be managed using server-side apply.
	if err := r.managedFields.Upgrade(ctx, crd); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}
		log.Debug("cannot upgrade managed fields", "error", err)
		r.record.Event(mrd, event.Warning(reasonReconcile, err))
		status.MarkConditions(v1alpha1.BlockedManaged().WithMessage("unable to upgrade managed fields, see events"))
		if statusChanged(statusBefore, &mrd.Status) {
			_ = r.client.Status().Update(ogctx, mrd)
		}
		return reconcile.Result{}, errors.Wrap(err, "cannot upgrade managed fields")
	}

	// Form the desired CRD from the MRD as Unstructured. We use
	// Unstructured to ensure we only serialize fields we have opinions
	// about for server-side apply. Using typed CRDs can cause issues with
	// zero values and defaults being interpreted as desired state.
	patch, err := CRDAsUnstructured(mrd)
	if err != nil {
		log.Debug("cannot form CustomResourceDefinition", "error", err)
		r.record.Event(mrd, event.Warning(reasonReconcile, err))
		status.MarkConditions(v1alpha1.BlockedManaged().WithMessage("unable to form CustomResourceDefinition, see events"))
		if statusChanged(statusBefore, &mrd.Status) {
			_ = r.client.Status().Update(ogctx, mrd)
		}
		return reconcile.Result{}, errors.Wrap(err, "cannot form CustomResourceDefinition")
	}

	// The CRD's controller follows the MRD's, so an upgrade hands the CRD
	// over between package revisions just as it hands the MRD over. See
	// handOverControl for why the apply below can't do that on its own.
	handOverControl(patch, crd)

	hash, err := hashCRD(patch, mrd.GetUID())
	if err != nil {
		log.Debug("cannot hash CustomResourceDefinition", "error", err)
		r.record.Event(mrd, event.Warning(reasonReconcile, err))
		status.MarkConditions(v1alpha1.BlockedManaged().WithMessage("unable to form CustomResourceDefinition, see events"))
		if statusChanged(statusBefore, &mrd.Status) {
			_ = r.client.Status().Update(ogctx, mrd)
		}
		return reconcile.Result{}, errors.Wrap(err, "cannot hash CustomResourceDefinition")
	}

	if getErr != nil || !r.isCRDUpToDate(mrd.GetName(), hash, crd.GetResourceVersion()) {
		origRV := crd.GetResourceVersion()
		// Create must not adopt a CRD that appeared after our read. For updates,
		// pin apply to the resource version whose ownership we checked. Upgrade
		// refreshes that version if it patches managed fields.
		if getErr != nil {
			// A distinct create manager lets the upgrader transfer its Update
			// ownership to Apply. Otherwise omitted fields can remain co-owned.
			err = r.client.Create(ctx, patch, client.FieldOwner(FieldOwnerMRD+"/create"))
		} else {
			patch.SetResourceVersion(origRV)
			//nolint:staticcheck // TODO(adamwg): Stop using client.Apply after the v2.2 release.
			err = r.client.Patch(ctx, patch, client.Apply, client.ForceOwnership, client.FieldOwner(FieldOwnerMRD))
		}
		if err != nil {
			r.appliedCRDs.Delete(mrd.GetName())
			// Cached reads may trail CRD status updates or concurrent creation.
			// Retry without replacing healthy conditions or emitting warnings.
			if kerrors.IsConflict(err) || kerrors.IsAlreadyExists(err) {
				return reconcile.Result{Requeue: true}, nil
			}
			log.Debug("cannot apply CustomResourceDefinition", "error", err)
			r.record.Event(mrd, event.Warning(reasonApplyCRD, err))
			status.MarkConditions(v1alpha1.BlockedManaged().WithMessage("unable to apply CustomResourceDefinition, see events"))
			if statusChanged(statusBefore, &mrd.Status) {
				_ = r.client.Status().Update(ogctx, mrd)
			}
			return reconcile.Result{}, errors.Wrap(err, "cannot apply CustomResourceDefinition")
		}

		r.appliedCRDs.Store(mrd.GetName(), appliedCRD{hash: hash, crdRV: patch.GetResourceVersion()})
		if getErr != nil || patch.GetResourceVersion() != origRV {
			r.record.Event(mrd, event.Normal(reasonApplyCRD, "Successfully applied CustomResourceDefinition"))
		}

		// Decode only status; reflectively converting the full CRD is costly.
		if err := unstructuredCRDStatus(patch, &crd.Status); err != nil {
			log.Debug("cannot convert CustomResourceDefinition status from unstructured", "error", err)
			r.record.Event(mrd, event.Warning(reasonReconcile, err))
			status.MarkConditions(v1alpha1.BlockedManaged().WithMessage("unable to form CustomResourceDefinition, see events"))
			if statusChanged(statusBefore, &mrd.Status) {
				return reconcile.Result{}, errors.Wrap(r.client.Status().Update(ogctx, mrd), "cannot update status of ManagedResourceDefinition")
			}
			return reconcile.Result{}, nil
		}
	}

	if !xcrd.IsEstablished(crd.Status) {
		log.Debug("waiting for managed resource CustomResourceDefinition to be established")
		status.MarkConditions(v1alpha1.PendingManaged())
		if statusChanged(statusBefore, &mrd.Status) {
			return reconcile.Result{}, errors.Wrap(r.client.Status().Update(ogctx, mrd), "cannot update status of ManagedResourceDefinition")
		}
		return reconcile.Result{}, nil
	}

	status.MarkConditions(v1alpha1.EstablishedManaged())

	// If provider deletion protection is enabled, start a protection
	// controller that watches MR instances and manages ClusterUsage objects.
	if r.protectionEnabled() {
		if err := r.startProtection(ctx, log, mrd); err != nil {
			log.Debug("Cannot start provider deletion protection", "error", err)
			r.record.Event(mrd, event.Warning(reasonReconcile, err))
			return reconcile.Result{}, errors.Wrap(err, "cannot start provider deletion protection")
		}
	}

	if statusChanged(statusBefore, &mrd.Status) {
		return reconcile.Result{}, errors.Wrap(r.client.Status().Update(ogctx, mrd), "cannot update status of ManagedResourceDefinition")
	}
	return reconcile.Result{}, nil
}

// statusChanged uses API semantic equality, ignoring condition order and transition time.
func statusChanged(before, after *v1alpha1.ManagedResourceDefinitionStatus) bool {
	return !before.Equal(&after.ConditionedStatus)
}

func (r *Reconciler) isCRDUpToDate(mrdName string, hash [32]byte, crdRV string) bool {
	v, ok := r.appliedCRDs.Load(mrdName)
	if !ok {
		return false
	}
	cached, ok := v.(appliedCRD)
	return ok && cached.hash == hash && cached.crdRV == crdRV
}

func hashCRD(u *kunstructured.Unstructured, mrdUID types.UID) ([32]byte, error) {
	h := sha256.New()
	_, _ = h.Write([]byte(mrdUID))
	_, _ = h.Write([]byte{0})
	if err := json.NewEncoder(h).Encode(u.Object); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func unstructuredCRDStatus(u *kunstructured.Unstructured, out *extv1.CustomResourceDefinitionStatus) error {
	raw, ok := u.Object["status"]
	if !ok || raw == nil {
		return nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return errors.Errorf("cannot read readiness status of CustomResourceDefinition %q: unexpected status type %T", u.GetName(), raw)
	}
	*out = extv1.CustomResourceDefinitionStatus{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, out); err != nil {
		return errors.Wrapf(err, "cannot read readiness status of CustomResourceDefinition %q", u.GetName())
	}
	return nil
}

// handOverControl lets the CRD we are about to apply take control from the
// package revision that still controls the live one, by declaring that
// revision's owner reference alongside ours, demoted to a plain owner.
//
// We need this because the old reference may have been written by another
// field manager, for example client-side by the establisher of an older
// Crossplane. Server-side apply merges owner references by UID and only prunes
// entries we own, so that entry survives our apply, and adding a second
// controller next to it is rejected. Declaring it demoted flips it in the same
// write and makes it ours, so the next apply, which no longer declares it,
// prunes it.
//
// We only do this for a revision of the same group and kind as the MRD's
// controller. The establisher already decides which revision controls the
// MRD, so the CRD just follows. Anything else keeps control and the apply
// fails as it always has.
func handOverControl(patch, crd metav1.Object) {
	want := metav1.GetControllerOf(patch)
	got := metav1.GetControllerOf(crd)

	if want == nil || got == nil || got.UID == want.UID {
		return
	}

	// Compare group and kind rather than the whole API version, since the API
	// server may serve the revision's type at more than one.
	if schema.FromAPIVersionAndKind(got.APIVersion, got.Kind).GroupKind() != schema.FromAPIVersionAndKind(want.APIVersion, want.Kind).GroupKind() {
		return
	}

	got.Controller = new(false)
	meta.AddOwnerReference(patch, *got)
}

// protectionEnabled returns true if provider deletion protection is enabled.
func (r *Reconciler) protectionEnabled() bool {
	return r.engine != nil && r.features != nil &&
		r.features.Enabled(features.EnableAlphaProviderDeletionProtection)
}

// startProtection starts a protection controller for the given MRD that
// watches MR instances and creates/deletes a ClusterUsage to protect the
// owning Provider from deletion.
func (r *Reconciler) startProtection(ctx context.Context, log logging.Logger, mrd *v1alpha1.ManagedResourceDefinition) error {
	mrGVK := schema.GroupVersionKind{
		Group:   mrd.Spec.Group,
		Version: storageVersion(mrd),
		Kind:    mrd.Spec.Names.Kind,
	}

	controllerName := ProtectionControllerName(mrd.GetName())

	pr := &ProtectionReconciler{
		cached:  r.engine.GetCached(),
		writer:  r.client,
		mrdName: mrd.GetName(),
		gvk:     mrGVK,
		log:     log.WithValues("controller", controllerName),
	}

	ko := kcontroller.Options{Reconciler: pr}

	//nolint:contextcheck // Start intentionally does not take a context; it creates its own so the controller outlives the caller.
	if err := r.engine.Start(controllerName,
		engine.WithRuntimeOptions(ko),
	); err != nil {
		return errors.Wrap(err, "cannot start protection controller")
	}

	// Start a watch on MR instances. This is idempotent - it only starts
	// watches that don't already exist.
	mr := &kunstructured.Unstructured{}
	mr.SetGroupVersionKind(mrGVK)

	h := handler.EnqueueRequestsFromMapFunc(ResourceMapFunc(mrd.GetName()))

	if err := r.engine.StartWatches(ctx, controllerName,
		engine.WatchFor(mr, engine.WatchTypeManagedResource, h),
	); err != nil {
		return errors.Wrap(err, "cannot start managed resource watch")
	}

	return nil
}

// cleanupProtection stops the protection controller and deletes the
// ClusterUsage for the given MRD. It is a no-op if provider deletion
// protection is not enabled.
func (r *Reconciler) cleanupProtection(ctx context.Context, log logging.Logger, mrdName string) {
	if !r.protectionEnabled() {
		return
	}

	controllerName := ProtectionControllerName(mrdName)
	if err := r.engine.Stop(ctx, controllerName); err != nil {
		log.Debug("Cannot stop protection controller", "error", err)
	}

	cu := &protectionv1beta1.ClusterUsage{}
	cu.SetName(ClusterUsageName(mrdName))
	if err := r.client.Delete(ctx, cu); resource.IgnoreNotFound(err) != nil {
		log.Debug("Cannot delete ClusterUsage", "error", err)
	}
}
