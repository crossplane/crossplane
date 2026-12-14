/*
Copyright 2021 The Crossplane Authors.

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

// Package composition creates composition revisions.
package composition

import (
	"context"
	"strconv"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	v1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/controller"
	"github.com/crossplane/crossplane/v2/internal/features"
)

const (
	timeout = 2 * time.Minute
)

// Error strings.
const (
	errGet                   = "cannot get Composition"
	errListRevs              = "cannot list CompositionRevisions"
	errCreateRev             = "cannot create CompositionRevision"
	errOwnRev                = "cannot own CompositionRevision"
	errUpdateRevStatus       = "cannot update CompositionRevision status"
	errUpdateRevSpec         = "cannot update CompositionRevision spec"
	errFmtMissingFunctionRef = "pipeline step %q has no functionRef; referencing functions by OCI reference requires the --enable-pipeline-oci-references alpha feature flag"
	errGarbageCollect        = "cannot garbage collect CompositionRevisions"
)

// Event reasons.
const (
	reasonCreateRev      event.Reason = "CreateRevision"
	reasonUpdateRev      event.Reason = "UpdateRevision"
	reasonGarbageCollect event.Reason = "GarbageCollectRevisions"
)

// Setup adds a controller that reconciles Compositions by creating new
// CompositionRevisions for each revision of the Composition's spec.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	name := "revisions/" + strings.ToLower(v1.CompositionGroupKind)

	opts := []ReconcilerOption{
		WithLogger(o.Logger.WithValues("controller", name)),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
		WithFeatures(o.Features),
	}

	// List XRs using the controller engine's cache. The XR controllers already
	// run informers for every established XRD.
	if o.Features.Enabled(features.EnableAlphaCompositionRevisionGC) && o.ControllerEngine != nil {
		opts = append(opts, WithRevisionGarbageCollector(NewAPIRevisionGarbageCollector(mgr.GetClient(), o.ControllerEngine.GetCached())))
	}

	r := NewReconciler(mgr, opts...)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.Composition{}).
		Owns(&v1.CompositionRevision{}).
		WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(r))
}

// ReconcilerOption is used to configure the Reconciler.
type ReconcilerOption func(*Reconciler)

// WithLogger specifies how the Reconciler should log messages.
func WithLogger(log logging.Logger) ReconcilerOption {
	return func(r *Reconciler) {
		r.log = log
	}
}

// WithRecorder specifies how the Reconciler should record Kubernetes events.
func WithRecorder(er event.Recorder) ReconcilerOption {
	return func(r *Reconciler) {
		r.record = er
	}
}

// WithFeatures specifies which feature flags are enabled.
func WithFeatures(f *feature.Flags) ReconcilerOption {
	return func(r *Reconciler) {
		r.features = f
	}
}

// WithRevisionGarbageCollector specifies how the Reconciler should garbage
// collect CompositionRevisions that are no longer needed.
func WithRevisionGarbageCollector(gc RevisionGarbageCollector) ReconcilerOption {
	return func(r *Reconciler) {
		r.gc = gc
	}
}

// NewReconciler returns a Reconciler of Compositions.
func NewReconciler(mgr manager.Manager, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client:   mgr.GetClient(),
		log:      logging.NewNopLogger(),
		record:   event.NewNopRecorder(),
		features: &feature.Flags{},
		gc:       NopRevisionGarbageCollector{},
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

// A Reconciler reconciles Compositions by creating new CompositionRevisions for
// each revision of the Composition's spec.
type Reconciler struct {
	client client.Client
	gc     RevisionGarbageCollector

	log      logging.Logger
	record   event.Recorder
	features *feature.Flags
}

// Reconcile a Composition.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit // No obvious candidates for refactoring.
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	comp := &v1.Composition{}
	if err := r.client.Get(ctx, req.NamespacedName, comp); err != nil {
		log.Debug(errGet, "error", err)
		r.record.Event(comp, event.Warning(reasonCreateRev, errors.Wrap(err, errGet)))

		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), errGet)
	}

	if meta.WasDeleted(comp) {
		return reconcile.Result{}, nil
	}

	currentHash := comp.Hash()

	log = log.WithValues(
		"uid", comp.GetUID(),
		"version", comp.GetResourceVersion(),
		"name", comp.GetName(),
		"spec-hash", currentHash,
	)

	rl := &v1.CompositionRevisionList{}
	if err := r.client.List(ctx, rl, client.MatchingLabels{v1.LabelCompositionName: comp.GetName()}); err != nil {
		log.Debug(errListRevs, "error", err)
		r.record.Event(comp, event.Warning(reasonCreateRev, errors.Wrap(err, errListRevs)))

		return reconcile.Result{}, errors.Wrap(err, errListRevs)
	}

	var latestRev, existingRev int64

	if lr := v1.LatestRevision(comp, rl.Items); lr != nil {
		latestRev = lr.Spec.Revision
	}

	for i := range rl.Items {
		rev := &rl.Items[i]

		if !metav1.IsControlledBy(rev, comp) {
			// We already listed revisions with Composition name label pointing
			// to this Composition. Let's make sure they are controlled by it.
			// Note(turkenh): Owner references are stripped out when a resource
			// is moved from one cluster to another (i.e. backup/restore) since
			// the UID of the owner is not preserved. We need to make sure to
			// re-add the owner reference to all revisions of this Composition.
			if err := meta.AddControllerReference(rev, meta.AsController(meta.TypedReferenceTo(comp, v1.CompositionGroupVersionKind))); err != nil {
				log.Debug(errOwnRev, "error", err)
				r.record.Event(comp, event.Warning(reasonUpdateRev, err))

				return reconcile.Result{}, errors.Wrap(err, errOwnRev)
			}

			if err := r.client.Update(ctx, rev); err != nil {
				log.Debug(errOwnRev, "error", err)
				r.record.Event(comp, event.Warning(reasonUpdateRev, err))

				return reconcile.Result{}, errors.Wrap(err, errOwnRev)
			}
		}

		// This revision does not match our current Composition.
		if rev.GetLabels()[v1.LabelCompositionHash] != currentHash[:63] {
			continue
		}

		// This revision matches our current Composition. We don't need a new one.
		existingRev = rev.Spec.Revision

		// This revision has the highest revision number - it doesn't need updating.
		if rev.Spec.Revision == latestRev {
			continue
		}

		// This revision does not have the highest revision number. Update it so that it does.
		rev.Spec.Revision = latestRev + 1
		if err := r.client.Update(ctx, rev); err != nil {
			log.Debug(errUpdateRevSpec, "error", err)

			if kerrors.IsConflict(err) {
				return reconcile.Result{RequeueAfter: time.Second}, nil
			}

			r.record.Event(comp, event.Warning(reasonUpdateRev, err))

			return reconcile.Result{}, errors.Wrap(err, errUpdateRevSpec)
		}
	}

	// We start from revision 1, so 0 indicates we didn't find one.
	if existingRev > 0 {
		log.Debug("No new revision needed.", "current-revision", existingRev)
	} else {
		// Steps may reference a function by OCI reference (the function field)
		// instead of by name (the functionRef field) only when the alpha feature
		// is enabled. When it isn't we ignore the function field, so every step
		// must have a functionRef. We don't return an error because retrying won't
		// help - the Composition must be updated, which will trigger a reconcile.
		if !r.features.Enabled(features.EnableAlphaPipelineOCIReferences) {
			for _, s := range comp.Spec.Pipeline {
				if s.FunctionRef != nil {
					continue
				}

				err := errors.Errorf(errFmtMissingFunctionRef, s.Step)
				log.Debug("Cannot create new revision", "error", err)
				r.record.Event(comp, event.Warning(reasonCreateRev, err))

				return reconcile.Result{}, nil
			}
		}

		if err := r.client.Create(ctx, NewCompositionRevision(comp, latestRev+1)); err != nil {
			log.Debug(errCreateRev, "error", err)
			r.record.Event(comp, event.Warning(reasonCreateRev, err))

			return reconcile.Result{}, errors.Wrap(err, errCreateRev)
		}

		log.Debug("Created new revision", "revision", latestRev+1)
		r.record.Event(comp, event.Normal(reasonCreateRev, "Created new revision", "revision", strconv.FormatInt(latestRev+1, 10)))
	}

	// Garbage collection errors don't fail the reconcile. We've already
	// created any revision we needed, and the garbage collector deletes
	// nothing if it can't tell which revisions are in use. We'll try again the
	// next time the Composition or one of its revisions changes.
	n, err := r.gc.GarbageCollect(ctx, comp, rl.Items)
	if n > 0 {
		log.Debug("Garbage collected revisions", "count", n)
		r.record.Event(comp, event.Normal(reasonGarbageCollect, "Garbage collected unused revisions", "count", strconv.Itoa(n)))
	}

	if err != nil {
		log.Debug(errGarbageCollect, "error", err)
		r.record.Event(comp, event.Warning(reasonGarbageCollect, errors.Wrap(err, errGarbageCollect)))
	}

	return reconcile.Result{}, nil
}
