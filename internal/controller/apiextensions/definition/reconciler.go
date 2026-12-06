/*
Copyright 2020 The Crossplane Authors.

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

// Package definition manages the lifecycle of XR controllers.
package definition

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	ucomposite "github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composite"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"

	v1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	"github.com/crossplane/crossplane/v2/internal/circuit"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/composite"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/composite/dependency"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/composite/watch"
	apiextensionscontroller "github.com/crossplane/crossplane/v2/internal/controller/apiextensions/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/ownership"
	"github.com/crossplane/crossplane/v2/internal/engine"
	"github.com/crossplane/crossplane/v2/internal/features"
	"github.com/crossplane/crossplane/v2/internal/xfn"
)

const (
	timeout   = 2 * time.Minute
	finalizer = "defined.apiextensions.crossplane.io"

	errGetXRD                         = "cannot get CompositeResourceDefinition"
	errRenderCRD                      = "cannot render composite resource CustomResourceDefinition"
	errGetCRD                         = "cannot get composite resource CustomResourceDefinition"
	errApplyCRD                       = "cannot apply rendered composite resource CustomResourceDefinition"
	errUpdateStatus                   = "cannot update status of CompositeResourceDefinition"
	errStartController                = "cannot start composite resource controller"
	errStopController                 = "cannot stop composite resource controller"
	errStartWatches                   = "cannot start composite resource controller watches"
	errAddFinalizer                   = "cannot add composite resource finalizer"
	errRemoveFinalizer                = "cannot remove composite resource finalizer"
	errDeleteCRD                      = "cannot delete composite resource CustomResourceDefinition"
	errListCRs                        = "cannot list defined composite resources"
	errDeleteCRs                      = "cannot delete defined composite resources"
	errListCRDs                       = "cannot list CustomResourceDefinitions"
	errCannotAddInformerLoopToManager = "cannot add resources informer loop to manager"
)

// Wait strings.
const (
	waitCRDelete     = "waiting for defined composite resources to be deleted"
	waitCRDEstablish = "waiting for composite resource CustomResourceDefinition to be established"
)

// Event reasons.
const (
	reasonRenderCRD   event.Reason = "RenderCRD"
	reasonEstablishXR event.Reason = "EstablishComposite"
	reasonTerminateXR event.Reason = "TerminateComposite"
	reasonRestartXR   event.Reason = "RestartComposite"
)

// A ControllerEngine can start and stop Kubernetes controllers on demand.
//
//nolint:interfacebloat // We use this interface to stub the engine for testing, and we need all of its functionality.
type ControllerEngine interface {
	Start(name string, o ...engine.ControllerOption) error
	Stop(ctx context.Context, name string) error
	IsRunning(name string) bool
	GetWatches(name string) ([]engine.WatchID, error)
	StartWatches(ctx context.Context, name string, ws ...engine.Watch) error
	StopWatches(ctx context.Context, name string, ws ...engine.WatchID) (int, error)
	GetCached() client.Client
	GetUncached() client.Client
	GetFieldIndexer() client.FieldIndexer
	IsAuthorizedFor(ctx context.Context, gvk schema.GroupVersionKind, namespace string) (bool, error)
}

// A NopEngine does nothing.
type NopEngine struct{}

// Start does nothing.
func (e *NopEngine) Start(_ string, _ ...engine.ControllerOption) error {
	return nil
}

// Stop does nothing.
func (e *NopEngine) Stop(_ context.Context, _ string) error { return nil }

// IsRunning always returns true.
func (e *NopEngine) IsRunning(_ string) bool { return true }

// GetWatches does nothing.
func (e *NopEngine) GetWatches(_ string) ([]engine.WatchID, error) { return nil, nil }

// StartWatches does nothing.
func (e *NopEngine) StartWatches(_ context.Context, _ string, _ ...engine.Watch) error { return nil }

// StopWatches does nothing.
func (e *NopEngine) StopWatches(_ context.Context, _ string, _ ...engine.WatchID) (int, error) {
	return 0, nil
}

// GetCached returns a nil client.
func (e *NopEngine) GetCached() client.Client {
	return nil
}

// GetUncached returns a nil client.
func (e *NopEngine) GetUncached() client.Client {
	return nil
}

// GetFieldIndexer returns a nil field indexer.
func (e *NopEngine) GetFieldIndexer() client.FieldIndexer {
	return nil
}

// IsAuthorizedFor validates if this controller engine is allowed to control a GVK in an optional namespace.
func (e *NopEngine) IsAuthorizedFor(_ context.Context, _ schema.GroupVersionKind, _ string) (bool, error) {
	return false, nil
}

// A CRDRenderer renders a CompositeResourceDefinition's corresponding
// CustomResourceDefinition.
type CRDRenderer interface {
	Render(d *v1.CompositeResourceDefinition) (*extv1.CustomResourceDefinition, error)
}

// A CRDRenderFn renders a CompositeResourceDefinition's corresponding
// CustomResourceDefinition.
type CRDRenderFn func(d *v1.CompositeResourceDefinition) (*extv1.CustomResourceDefinition, error)

// Render the supplied CompositeResourceDefinition's corresponding
// CustomResourceDefinition.
func (fn CRDRenderFn) Render(d *v1.CompositeResourceDefinition) (*extv1.CustomResourceDefinition, error) {
	return fn(d)
}

// Setup adds a controller that reconciles CompositeResourceDefinitions by
// defining a composite resource and starting a controller to reconcile it.
func Setup(mgr ctrl.Manager, o apiextensionscontroller.Options) error {
	name := "defined/" + strings.ToLower(v1.CompositeResourceDefinitionGroupKind)

	r := NewReconciler(NewClientApplicator(mgr.GetClient()),
		WithLogger(o.Logger.WithValues("controller", name)),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
		WithControllerEngine(o.ControllerEngine),
		WithOptions(o))

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.CompositeResourceDefinition{}).
		//nolint:staticcheck // TODO(adamwg) Stop using resource.NewPredicates after the v2.2 release.
		Owns(&extv1.CustomResourceDefinition{}, builder.WithPredicates(resource.NewPredicates(IsCompositeResourceCRD()))).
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

// WithOptions lets the Reconciler know which options to pass to new composite
// resource controllers.
func WithOptions(o apiextensionscontroller.Options) ReconcilerOption {
	return func(r *Reconciler) {
		r.options = o
	}
}

// WithFinalizer specifies how the Reconciler should finalize
// CompositeResourceDefinitions.
func WithFinalizer(f resource.Finalizer) ReconcilerOption {
	return func(r *Reconciler) {
		r.composite.Finalizer = f
	}
}

// WithControllerEngine specifies how the Reconciler should manage the
// lifecycles of composite controllers.
func WithControllerEngine(c ControllerEngine) ReconcilerOption {
	return func(r *Reconciler) {
		r.engine = c
	}
}

// WithResourceTrackers specifies the registry of per-controller dependency
// trackers the Reconciler should use.
func WithResourceTrackers(t *dependency.Trackers) ReconcilerOption {
	return func(r *Reconciler) {
		r.trackers = t
	}
}

// WithCRDRenderer specifies how the Reconciler should render a
// CompositeResourceDefinition's corresponding CustomResourceDefinition.
func WithCRDRenderer(c CRDRenderer) ReconcilerOption {
	return func(r *Reconciler) {
		r.composite.CRDRenderer = c
	}
}

type definition struct {
	CRDRenderer
	resource.Finalizer
}

// NewClientApplicator returns a ClientApplicator suitable for use by the
// definition controller.
func NewClientApplicator(c client.Client) resource.ClientApplicator {
	// TODO(negz): Use server-side apply instead of a ClientApplicator.
	return resource.ClientApplicator{Client: c, Applicator: resource.NewAPIUpdatingApplicator(c)}
}

// NewReconciler returns a Reconciler of CompositeResourceDefinitions.
func NewReconciler(ca resource.ClientApplicator, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client: ca,

		composite: definition{
			CRDRenderer: CRDRenderFn(xcrd.ForCompositeResource),
			Finalizer:   resource.NewAPIFinalizer(ca.Client, finalizer),
		},

		engine: &NopEngine{},

		trackers: dependency.NewTrackers(dependency.DefaultNewTracker),

		log:        logging.NewNopLogger(),
		record:     event.NewNopRecorder(),
		conditions: conditions.ObservedGenerationPropagationManager{},

		options: apiextensionscontroller.Options{
			Options: controller.DefaultOptions(),
		},
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

// A Reconciler reconciles CompositeResourceDefinitions.
type Reconciler struct {
	// This client should only be used by this XRD controller, not the XR
	// controllers it manages. XR controllers should use the engine's client.
	// This ensures XR controllers will use a client backed by the same cache
	// used to power their watches.
	client resource.ClientApplicator

	composite definition

	engine   ControllerEngine
	trackers *dependency.Trackers

	log        logging.Logger
	record     event.Recorder
	conditions conditions.Manager

	options apiextensionscontroller.Options
}

// Reconcile a CompositeResourceDefinition by defining a new kind of composite
// resource and starting a controller to reconcile it.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit // Reconcilers are complex. Be wary of adding more.
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	d := &v1.CompositeResourceDefinition{}
	if err := r.client.Get(ctx, req.NamespacedName, d); err != nil {
		// In case object is not found, most likely the object was deleted and
		// then disappeared while the event was in the processing queue. We
		// don't need to take any action in that case.
		log.Debug(errGetXRD, "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), errGetXRD)
	}

	status := r.conditions.For(d)

	log = log.WithValues(
		"uid", d.GetUID(),
		"version", d.GetResourceVersion(),
		"name", d.GetName(),
	)

	crd, err := r.composite.Render(d)
	if err != nil {
		err = errors.Wrap(err, errRenderCRD)
		r.record.Event(d, event.Warning(reasonRenderCRD, err))

		return reconcile.Result{}, err
	}

	if meta.WasDeleted(d) {
		status.MarkConditions(v1.TerminatingComposite())

		if err := r.client.Status().Update(ctx, d); err != nil {
			log.Debug(errUpdateStatus, "error", err)

			if kerrors.IsConflict(err) {
				return reconcile.Result{Requeue: true}, nil
			}

			err = errors.Wrap(err, errUpdateStatus)

			return reconcile.Result{}, err
		}

		nn := types.NamespacedName{Name: crd.GetName()}
		if err := r.client.Get(ctx, nn, crd); resource.IgnoreNotFound(err) != nil {
			err = errors.Wrap(err, errGetCRD)
			r.record.Event(d, event.Warning(reasonTerminateXR, err))

			return reconcile.Result{}, err
		}

		// The CRD has no creation timestamp, or we don't control it.
		// Most likely we successfully deleted it on a previous
		// reconcile. It's also possible that we're being asked to
		// delete it before we got around to creating it, or that we
		// lost control of it around the same time we were deleted. In
		// the (presumably exceedingly rare) latter case we'll orphan
		// the CRD.
		if !meta.WasCreated(crd) || !metav1.IsControlledBy(crd, d) {
			// It's likely that we've already stopped this controller on a
			// previous reconcile, but we try again just in case. This is a
			// no-op if the controller was already stopped.
			name := composite.ControllerName(d.GetName())
			if err := r.engine.Stop(ctx, name); err != nil {
				err = errors.Wrap(err, errStopController)
				r.record.Event(d, event.Warning(reasonTerminateXR, err))

				return reconcile.Result{}, err
			}
			// Drop the controller's dependency tracker, so if it's restarted it
			// rebuilds from scratch as its XRs reconcile.
			r.trackers.Delete(name)

			log.Debug("Stopped composite resource controller")

			if err := r.composite.RemoveFinalizer(ctx, d); err != nil {
				if kerrors.IsConflict(err) {
					return reconcile.Result{Requeue: true}, nil
				}

				err = errors.Wrap(err, errRemoveFinalizer)
				r.record.Event(d, event.Warning(reasonTerminateXR, err))

				return reconcile.Result{}, err
			}

			// We're all done deleting and have removed our
			// finalizer. There's no need to requeue because there's
			// nothing left to do.
			return reconcile.Result{Requeue: false}, nil
		}

		// NOTE(muvaf): When user deletes CompositeResourceDefinition
		// object the deletion signal does not cascade to the owned
		// resource until owner is gone. But owner has its own finalizer
		// that depends on having no instance of the CRD because it
		// cannot go away before stopping the controller. So, we need to
		// delete all defined custom resources manually here.
		o := &kunstructured.Unstructured{}
		o.SetGroupVersionKind(d.GetCompositeGroupVersionKind())

		if err := r.client.DeleteAllOf(ctx, o); err != nil && !kmeta.IsNoMatchError(err) && !kerrors.IsNotFound(err) {
			err = errors.Wrap(err, errDeleteCRs)
			r.record.Event(d, event.Warning(reasonTerminateXR, err))

			return reconcile.Result{}, err
		}

		l := &kunstructured.UnstructuredList{}
		l.SetGroupVersionKind(d.GetCompositeGroupVersionKind())

		if err := r.client.List(ctx, l); resource.Ignore(kmeta.IsNoMatchError, err) != nil {
			log.Debug("cannot list composite resources to check whether the XRD can be deleted", "error", err, "gvk", d.GetCompositeGroupVersionKind().String())
			err = errors.Wrap(err, errListCRs)
			r.record.Event(d, event.Warning(reasonTerminateXR, err))

			return reconcile.Result{}, err
		}

		// namedController should be stopped only after all instances are
		// gone so that deletion logic of the instances are processed by
		// the controller.
		if len(l.Items) > 0 {
			log.Debug(waitCRDelete)
			r.record.Event(d, event.Normal(reasonTerminateXR, waitCRDelete))

			return reconcile.Result{Requeue: true}, nil
		}

		// The controller must be stopped before the deletion of the CRD so that
		// it doesn't crash.
		name := composite.ControllerName(d.GetName())
		if err := r.engine.Stop(ctx, name); err != nil {
			err = errors.Wrap(err, errStopController)
			r.record.Event(d, event.Warning(reasonTerminateXR, err))

			return reconcile.Result{}, err
		}
		// Drop the controller's dependency tracker; the XRs are going away.
		r.trackers.Delete(name)

		log.Debug("Stopped composite resource controller")

		if err := r.client.Delete(ctx, crd); resource.IgnoreNotFound(err) != nil {
			log.Debug(errDeleteCRD, "error", err)
			err = errors.Wrap(err, errDeleteCRD)
			r.record.Event(d, event.Warning(reasonTerminateXR, err))

			return reconcile.Result{}, err
		}

		log.Debug("Deleted composite resource CustomResourceDefinition")
		r.record.Event(d, event.Normal(reasonTerminateXR, fmt.Sprintf("Deleted composite resource CustomResourceDefinition: %s", crd.GetName())))

		// We should be requeued implicitly because we're watching the
		// CustomResourceDefinition that we just deleted, but we requeue
		// just in case the CRD isn't gone after the first requeue.
		return reconcile.Result{Requeue: true}, nil
	}

	if err := r.composite.AddFinalizer(ctx, d); err != nil {
		log.Debug(errAddFinalizer, "error", err)

		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errAddFinalizer)
		r.record.Event(d, event.Warning(reasonEstablishXR, err))

		return reconcile.Result{}, err
	}

	origRV := ""
	if err := r.client.Applicator.Apply(ctx, crd, ownership.MustBeControlledBy(d), resource.StoreCurrentRV(&origRV)); err != nil {
		log.Debug(errApplyCRD, "error", err)

		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errApplyCRD)
		r.record.Event(d, event.Warning(reasonEstablishXR, err))

		return reconcile.Result{}, err
	}

	if crd.GetResourceVersion() != origRV {
		r.record.Event(d, event.Normal(reasonEstablishXR, fmt.Sprintf("Applied composite resource CustomResourceDefinition: %s", crd.GetName())))
	}

	if !xcrd.IsEstablished(crd.Status) {
		log.Debug(waitCRDEstablish)
		r.record.Event(d, event.Normal(reasonEstablishXR, waitCRDEstablish))

		return reconcile.Result{Requeue: true}, nil
	}

	// Check if XRD has changed since controller was last started
	if ControllerNeedsRestart(d) {
		r.record.Event(d, event.Normal(reasonRestartXR, "XRD specification changed; restarting controller to apply updates"))

		name := composite.ControllerName(d.GetName())
		if err := r.engine.Stop(ctx, name); err != nil {
			err = errors.Wrap(err, errStopController)
			r.record.Event(d, event.Warning(reasonRestartXR, err))

			return reconcile.Result{}, err
		}
		// Drop the controller's dependency tracker so it rebuilds from scratch
		// when it restarts.
		r.trackers.Delete(name)

		log.Debug("XRD generation changed; stopped composite resource controller",
			"observed-generation", d.GetCondition(v1.TypeEstablished).ObservedGeneration,
			"current-generation", d.GetGeneration())
	}

	controllerName := composite.ControllerName(d.GetName())
	gvk := d.GetCompositeGroupVersionKind()

	// All XRs have modern schema unless their XRD's scope is LegacyCluster.
	schema := ucomposite.SchemaModern
	if ptr.Deref(d.Spec.Scope, v1.CompositeResourceScopeLegacyCluster) == v1.CompositeResourceScopeLegacyCluster {
		schema = ucomposite.SchemaLegacy
	}

	realtime := r.options.Features.Enabled(features.EnableBetaRealtimeCompositions)

	// When realtime compositions are enabled the XR controller watches the
	// resources each XR depends on. A per-controller tracker maps a changed
	// dependency back to the XRs that depend on it, and tells the controller
	// which kinds to watch. When realtime is disabled we use a nop tracker, so
	// nothing is tracked or watched.
	tracker := dependency.Tracker(dependency.NopTracker{})
	if realtime {
		tracker = r.trackers.Get(controllerName)
	}

	fetcher := composite.NewSecretConnectionDetailsFetcher(r.engine.GetCached())
	observer := composite.NewExistingComposedResourceObserver(r.engine.GetCached(), r.engine.GetUncached(), fetcher)

	// The composer and the reconciler's foreground deletion share a garbage
	// collector, so they delete composed resources the same way.
	deletion := r.options.Features.Enabled(features.EnableAlphaFunctionControlledDeletion)
	gco := []composite.DeletingComposedResourceGarbageCollectorOption{composite.WithDeletionPolicies(deletion)}
	if r.options.Features.Enabled(features.EnableAlphaComposedResourceOrdering) {
		// A nested XR dropped from desired state must order its own teardown,
		// so with ordering composed resources are deleted in the background.
		gco = append(gco, composite.WithDeletePropagation(metav1.DeletePropagationBackground))
	}
	gc := composite.NewDeletingComposedResourceGarbageCollector(r.engine.GetCached(), gco...)

	fc := composite.NewFunctionComposer(r.engine.GetCached(), r.engine.GetUncached(), r.options.FunctionRunner,
		composite.WithComposedResourceObserver(observer),
		composite.WithComposedResourceGarbageCollector(gc),
		composite.WithCompositeConnectionDetailsFetcher(fetcher),
		composite.WithRequiredSchemasFetcher(xfn.NewOpenAPIRequiredSchemasFetcher(r.options.OpenAPIClient)),
		composite.WithResourceTracker(tracker),
		composite.WithFunctionControlledDeletion(deletion),
		composite.WithComposedResourceOrdering(r.options.Features.Enabled(features.EnableAlphaComposedResourceOrdering)),
	)

	cb := circuit.NewTokenBucketBreaker(controllerName,
		circuit.WithMetrics(r.options.CircuitBreakerMetrics),
		circuit.WithBurst(r.options.CircuitBreakerBurst),
		circuit.WithRefillRatePerSecond(r.options.CircuitBreakerRefillRate),
		circuit.WithOpenDuration(r.options.CircuitBreakerCooldown),
		circuit.WithHalfOpenInterval(r.options.CircuitBreakerHalfOpenInterval),
	)

	//nolint:staticcheck // TODO(adamwg) Stop using meta.ReferenceTo after the v2.2 release.
	defaultCompositionSelector := composite.NewAPIDefaultCompositionSelector(r.engine.GetCached(), *meta.ReferenceTo(d, v1.CompositeResourceDefinitionGroupVersionKind), r.record)

	ro := []composite.ReconcilerOption{
		composite.WithCompositeSchema(schema),
		composite.WithCompositionSelector(composite.NewCompositionSelectorChain(
			composite.NewEnforcedCompositionSelector(r.client.Client, corev1.ObjectReference{Name: d.Name}, r.record),
			defaultCompositionSelector,
			composite.NewAPILabelSelectorResolver(r.engine.GetCached()),
		)),
		composite.WithCompositionRevisionSelector(defaultCompositionSelector),
		composite.WithLogger(r.log.WithValues("controller", controllerName)),
		composite.WithRecorder(r.record.WithAnnotations("controller", controllerName)),
		composite.WithPollInterval(r.options.PollInterval),
		composite.WithMinPollInterval(r.options.MinPollInterval),
		composite.WithCircuitBreaker(cb),
		composite.WithAuthorizer(r.engine),
		composite.WithComposer(fc),
		composite.WithFeatures(r.options.Features),
	}

	if schema == ucomposite.SchemaLegacy {
		ro = append(ro,
			composite.WithConnectionPublishers(composite.NewAPIFilteredSecretPublisher(r.engine.GetCached(), d.GetConnectionSecretKeys())),
		)
	}

	// If realtime compositions are enabled the XR controller starts watches
	// dynamically for the resources each XR depends on. The tracker's Dependants
	// maps a changed dependency back to the XRs to reconcile.
	if realtime {
		// With ordering on, the events that release the next wave get past
		// the breaker, so a deep graph doesn't wait for the half-open probe
		// once the breaker opens. That takes an event handler rather than a
		// map function, so an exempt source's held back events can be
		// delivered later rather than dropped.
		h := handler.EnqueueRequestsFromMapFunc(circuit.NewMapFunc(DependantsMapFunc(tracker), cb))
		if r.options.Features.Enabled(features.EnableAlphaComposedResourceOrdering) {
			h = circuit.NewEventHandler(DependantsMapFunc(tracker), cb, circuit.WithExemption(NewPendingDependencyExemption(r.engine.GetCached(), gvk)))
		}
		ro = append(ro,
			composite.WithWatchStarter(controllerName, h, r.engine, tracker),
			composite.WithPollInterval(0), // Disable polling.
		)
	}

	// With deletion policies enabled the XR controller deletes an XR's composed
	// resources itself when the XR's deletion policy is Foreground.
	if deletion {
		ro = append(ro, composite.WithForegroundDeletion(observer, gc))
	}

	// With ordering enabled the XR controller tears its composed resources
	// down in dependency order, using the graph persisted in the XR's
	// references, rather than dropping its finalizer and letting Kubernetes
	// cascade in no particular order.
	if r.options.Features.Enabled(features.EnableAlphaComposedResourceOrdering) {
		ro = append(ro, composite.WithOrderedTeardown(
			// Uncached, because teardown reads references the pipeline no
			// longer prunes. A composed resource that's already gone can be
			// of a kind that's gone too - its CRD uninstalled with a composed
			// Helm release - and the cache would block the whole reconcile
			// waiting for an informer that can never sync. Read directly, it's
			// NotFound or no longer served, and teardown moves on.
			composite.NewExistingComposedResourceObserver(r.engine.GetUncached(), r.engine.GetUncached(), fetcher),
			// Background, so that a nested XR this one deletes tears down in
			// its own dependency order rather than being cascaded.
			composite.NewDeletingComposedResourceGarbageCollector(r.engine.GetCached(),
				composite.WithDeletePropagation(metav1.DeletePropagationBackground)),
		))
	}

	cr := composite.NewReconciler(r.engine.GetCached(), gvk, ro...)
	ko := r.options.ForControllerRuntime()

	// Most controllers use this type of rate limiter to backoff requeues from 1
	// to 60 seconds. Despite the name, it doesn't only rate limit requeues due
	// to errors. It also rate limits requeues due to a reconcile returning
	// {Requeue: true}. The XR reconciler returns {Requeue: true} while waiting
	// for composed resources to become ready, and we don't want to back off as
	// far as 60 seconds. Instead we cap the XR reconciler at 30 seconds.
	ko.RateLimiter = workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](1*time.Second, 30*time.Second)
	ko.Reconciler = errors.WithSilentRequeueOnConflict(cr)

	// TODO(negz): Update CompositeReconcilerOptions to produce
	// ControllerOptions instead? It bothers me that this is the only feature
	// flagged block outside that method.
	co := []engine.ControllerOption{engine.WithRuntimeOptions(ko)}
	if realtime {
		// We start dependency watches dynamically, so we garbage collect watches
		// for kinds no XR depends on anymore.
		gc := watch.NewGarbageCollector(controllerName, r.engine, tracker, watch.WithLogger(log))
		co = append(co, engine.WithWatchGarbageCollector(gc))
	}

	// Start is idempotent - it's a no-op if the controller is already running.
	// We call it every reconcile to ensure the controller is started, even after
	// transient failures.
	if !r.engine.IsRunning(controllerName) {
		log.Debug("Starting composite resource controller")
	}
	if err := r.engine.Start(controllerName, co...); err != nil {
		log.Debug(errStartController, "error", err)
		err = errors.Wrap(err, errStartController)
		r.record.Event(d, event.Warning(reasonEstablishXR, err))

		return reconcile.Result{}, err
	}

	// This must be *unstructured.Unstructured, not *composite.Unstructured.
	// controller-runtime doesn't support watching types that satisfy the
	// runtime.Unstructured interface - only *unstructured.Unstructured.
	xr := &kunstructured.Unstructured{}
	xr.SetGroupVersionKind(gvk)

	crmf := CompositionRevisionMapFunc(gvk, schema, r.engine.GetCached(), log)
	crh := handler.EnqueueRequestsFromMapFunc(circuit.NewMapFunc(crmf, cb))

	h := handler.EnqueueRequestsFromMapFunc(circuit.NewMapFunc(circuit.NewSelfDeleteResetMapFunc(SelfMapFunc(), cb), cb))

	// StartWatches is idempotent - it only starts watches that don't already
	// exist. We call it every reconcile to ensure watches are started, even if
	// they failed transiently on a previous attempt.
	if err := r.engine.StartWatches(ctx, controllerName,
		engine.WatchFor(xr, engine.WatchTypeCompositeResource, h),
		engine.WatchFor(&v1.CompositionRevision{}, engine.WatchTypeCompositionRevision, crh),
	); err != nil {
		log.Debug(errStartWatches, "error", err)
		err = errors.Wrap(err, errStartWatches)
		r.record.Event(d, event.Warning(reasonEstablishXR, err))

		return reconcile.Result{}, err
	}

	d.Status.Controllers.CompositeResourceTypeRef = v1.TypeReferenceTo(d.GetCompositeGroupVersionKind())
	status.MarkConditions(v1.WatchingComposite())

	return reconcile.Result{Requeue: false}, errors.Wrap(r.client.Status().Update(ctx, d), errUpdateStatus)
}

// ControllerNeedsRestart returns true if the composite resource controller
// needs to be restarted based on the XRD's current generation compared to
// when the controller was last started.
func ControllerNeedsRestart(d *v1.CompositeResourceDefinition) bool {
	c := d.GetCondition(v1.TypeEstablished)

	// Only check if we have a WatchingComposite condition
	if c.Reason != v1.ReasonWatchingComposite {
		return false
	}

	// If observedGeneration is 0, the condition was never properly set
	if c.ObservedGeneration == 0 {
		return false
	}

	// Restart needed if the XRD has changed since the controller was started
	return c.ObservedGeneration != d.GetGeneration()
}
