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

// Package activationpolicy manages the lifecycle of MRAP controllers.
package activationpolicy

import (
	"context"
	"fmt"
	"time"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	"github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
)

const (
	timeout = 2 * time.Minute
)

// Event reasons.
const (
	reasonPaused       event.Reason = "ReconciliationPaused"
	reasonActivatedMRD event.Reason = "ActivateManagedResourceDefinition"

	// Messages.
	reconcilePausedMsg          = "Reconciliation is paused via the pause annotation"
	reconcileActivateSuccessMsg = "Successfully activated ManagedResourceDefinition"
)

// A Reconciler reconciles ManagedResourceActivationPolicies.
type Reconciler struct {
	client.Client

	log        logging.Logger
	record     event.Recorder
	conditions conditions.Manager
}

// Reconcile a ManagedResourceActivationPolicy, matched ManagedResourceDefinitions are set to Active.
func (r *Reconciler) Reconcile(ogctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ogctx, timeout)
	defer cancel()

	mrap := &v1alpha1.ManagedResourceActivationPolicy{}
	if err := r.Get(ctx, req.NamespacedName, mrap); err != nil {
		// In case object is not found, most likely the object was deleted and
		// then disappeared while the event was in the processing queue. We
		// don't need to take any action in that case.
		log.Debug("cannot get ManagedResourceActivationPolicy", "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get ManagedResourceActivationPolicy")
	}

	statusBefore := mrap.Status.DeepCopy()
	status := r.conditions.For(mrap)

	log = log.WithValues(
		"uid", mrap.GetUID(),
		"version", mrap.GetResourceVersion(),
		"name", mrap.GetName(),
	)

	if meta.WasDeleted(mrap) {
		status.MarkConditions(v1alpha1.TerminatingActivationPolicy())
		if cmp.Equal(statusBefore, &mrap.Status) {
			return reconcile.Result{}, nil
		}

		if err := r.Status().Update(ogctx, mrap); err != nil {
			log.Debug("cannot update status of ManagedResourceActivationPolicy", "error", err)
			if kerrors.IsConflict(err) {
				return reconcile.Result{RequeueAfter: time.Second}, nil
			}
			return reconcile.Result{}, errors.Wrap(err, "cannot update status of ManagedResourceActivationPolicy")
		}

		return reconcile.Result{}, nil
	}
	// Check for pause annotation
	if meta.IsPaused(mrap) {
		log.Info("reconciliation is paused")
		r.record.Event(mrap, event.Normal(reasonPaused, reconcilePausedMsg))
		return reconcile.Result{}, nil
	}

	// List all MRDs
	mrds := &v1alpha1.ManagedResourceDefinitionList{}
	if err := r.List(ctx, mrds); err != nil {
		log.Debug("cannot list ManagedResourceDefinition", "error", err)

		status.MarkConditions(v1alpha1.BlockedActivationPolicy().WithMessage("cannot list ManagedResourceDefinition"))

		if !cmp.Equal(statusBefore, &mrap.Status) {
			_ = r.Status().Update(ogctx, mrap)
		}

		return reconcile.Result{}, errors.Wrap(err, "cannot list ManagedResourceDefinition")
	}

	// Start fresh.
	mrap.Status.ClearActivated()

	// For each, see if it is activated by the activation policy.
	var (
		errs           []error
		hasActivated   bool
		allEstablished = true
	)
	for _, mrd := range mrds.Items {
		if mrap.Activates(mrd.GetName()) {
			hasActivated = true
			if mrd.Spec.State != v1alpha1.ManagedResourceDefinitionActive {
				allEstablished = false
				orig := mrd.DeepCopy()
				mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
				// Patch to ignore any other updates. Just focused on the spec.state value.
				if err := r.Patch(ctx, &mrd, client.MergeFrom(orig)); err != nil {
					log.Debug("Error when patching the mrd to set state to active", "err", err)
					errs = append(errs, err)
					r.record.Event(mrap, event.Warning(reasonActivatedMRD, err))
					continue
				}
				r.record.Event(mrap, event.Normal(reasonActivatedMRD, reconcileActivateSuccessMsg))
			}
			mrap.Status.AppendActivated(mrd.GetName())
			if mrd.GetCondition(v1alpha1.TypeEstablished).Status != corev1.ConditionTrue {
				allEstablished = false
			}
		}
	}
	if errs != nil {
		status.MarkConditions(v1alpha1.Unhealthy().WithMessage(
			fmt.Sprintf("failed to activate %d of %d ManagedResourceDefinitions", len(errs), len(mrap.Status.Activated))))
	} else {
		status.MarkConditions(v1alpha1.Healthy())
	}
	if hasActivated && allEstablished {
		status.MarkConditions(v1alpha1.EstablishedManaged())
	} else {
		status.MarkConditions(v1alpha1.PendingManaged())
	}

	if !cmp.Equal(statusBefore, &mrap.Status) {
		return reconcile.Result{}, errors.Wrap(r.Status().Update(ogctx, mrap), "cannot update status of ManagedResourceActivationPolicy")
	}
	return reconcile.Result{}, nil
}
