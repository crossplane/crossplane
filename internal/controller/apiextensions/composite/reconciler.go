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

// Package composite implements Crossplane composite resources.
package composite

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/claim"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composite"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/reference"

	v1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/v2/internal/circuit"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/composite/dependency"
	"github.com/crossplane/crossplane/v2/internal/engine"
	"github.com/crossplane/crossplane/v2/internal/features"
	"github.com/crossplane/crossplane/v2/internal/xfn/ordering"
)

const (
	timeout       = 2 * time.Minute
	timeoutUpdate = timeout + 20*time.Second

	// Finalizer is the finalizer Crossplane adds to an XR. It removes it
	// once it's done deleting the XR.
	Finalizer = "composite.apiextensions.crossplane.io"
)

// Error strings.
const (
	errGet                  = "cannot get composite resource"
	errUpdate               = "cannot update composite resource"
	errUpdateStatus         = "cannot update composite resource status"
	errAddFinalizer         = "cannot add composite resource finalizer"
	errRemoveFinalizer      = "cannot remove composite resource finalizer"
	errRecordDeletionPolicy = "cannot record deletion policy"
	errForegroundDeletion   = "ignoring deletion policy because the composite resource is being deleted with foreground propagation"

	errForegroundDeletionOrdering = "ignoring composed resource ordering because the composite resource is being deleted with foreground propagation"
	errSelectComp                 = "cannot select Composition"
	errSelectCompRev              = "cannot select CompositionRevision"
	errFetchComp                  = "cannot fetch Composition"
	errConfigure                  = "cannot configure composite resource"
	errPublish                    = "cannot publish connection details"
	errWatch                      = "cannot watch resource for changes"
	errCompose                    = "cannot compose resources"
	errInvalidResources           = "some resources were invalid, check events"
	errSyncResources              = "cannot sync composed resources"
	errGetClaim                   = "cannot get referenced claim"
	errParseClaimRef              = "cannot parse claim reference"

	reconcilePausedMsg    = "Reconciliation (including deletion) is paused via the pause annotation"
	waitingForPipelineMsg = "Waiting for the function pipeline to delete composed resources"
)

// Event reasons.
const (
	reasonResolve                 event.Reason = "SelectComposition"
	reasonCompose                 event.Reason = "ComposeResources"
	reasonRBAC                    event.Reason = "RoleBasedAccessControl"
	reasonPublish                 event.Reason = "PublishConnectionSecret"
	reasonWatch                   event.Reason = "WatchComposedResources"
	reasonInit                    event.Reason = "InitializeCompositeResource"
	reasonDelete                  event.Reason = "DeleteCompositeResource"
	reasonPaused                  event.Reason = "ReconciliationPaused"
	reasonNamespaceOverridden     event.Reason = "NamespaceOverridden"
	reasonReconcileRequestHandled event.Reason = "ReconcileRequestHandled"
)

// Condition reasons.
const (
	reasonFatalError xpv2.ConditionReason = "FatalError"
)

// ControllerName returns the recommended name for controllers that use this
// package to reconcile a particular kind of composite resource.
func ControllerName(name string) string {
	return "composite/" + name
}

// ConnectionSecretFilterer returns a set of allowed keys.
type ConnectionSecretFilterer interface {
	GetConnectionSecretKeys() []string
}

// A CompositionSelector selects a composition reference.
type CompositionSelector interface {
	SelectComposition(ctx context.Context, cr resource.Composite) error
}

// A CompositionSelectorFn selects a composition reference.
type CompositionSelectorFn func(ctx context.Context, cr resource.Composite) error

// SelectComposition for the supplied composite resource.
func (fn CompositionSelectorFn) SelectComposition(ctx context.Context, cr resource.Composite) error {
	return fn(ctx, cr)
}

// A CompositionRevisionSelector selects a composition revision via selector.
type CompositionRevisionSelector interface {
	SelectCompositionRevision(ctx context.Context, cr resource.Composite) error
}

// A CompositionRevisionSelectorFn selects a composition revision by label.
type CompositionRevisionSelectorFn func(ctx context.Context, cr resource.Composite) error

// SelectCompositionRevision for the supplied composite resource.
func (fn CompositionRevisionSelectorFn) SelectCompositionRevision(ctx context.Context, cr resource.Composite) error {
	return fn(ctx, cr)
}

// NewNopCompositionRevisionSelector returns a CompositionRevisionSelector that does nothing.
func NewNopCompositionRevisionSelector() CompositionRevisionSelector {
	return CompositionRevisionSelectorFn(func(_ context.Context, _ resource.Composite) error { return nil })
}

// A ConnectionPublisher publishes the supplied ConnectionDetails for the
// supplied resource.
type ConnectionPublisher interface {
	// PublishConnection details for the supplied resource. Publishing
	// must be additive; i.e. if details (a, b, c) are published, subsequently
	// publishing details (b, c, d) should update (b, c) but not remove a.
	PublishConnection(ctx context.Context, so ConnectionSecretOwner, c managed.ConnectionDetails) (published bool, err error)
}

// A ConnectionPublisherFn publishes the supplied ConnectionDetails for the
// supplied resource.
type ConnectionPublisherFn func(ctx context.Context, o ConnectionSecretOwner, c managed.ConnectionDetails) (bool, error)

// PublishConnection details for the supplied resource.
func (fn ConnectionPublisherFn) PublishConnection(ctx context.Context, o ConnectionSecretOwner, c managed.ConnectionDetails) (bool, error) {
	return fn(ctx, o, c)
}

// A PublisherChain chains multiple ManagedPublishers.
type PublisherChain []ConnectionPublisher

// PublishConnection calls each ConnectionPublisher.PublishConnection serially. It returns the first error it
// encounters, if any.
func (pc PublisherChain) PublishConnection(ctx context.Context, o ConnectionSecretOwner, c managed.ConnectionDetails) (bool, error) {
	published := false

	for _, p := range pc {
		pb, err := p.PublishConnection(ctx, o, c)
		if err != nil {
			return published, err
		}

		if pb {
			published = true
		}
	}

	return published, nil
}

// A CompositionRevisionFetcher fetches an appropriate Composition for the supplied
// composite resource.
type CompositionRevisionFetcher interface {
	Fetch(ctx context.Context, cr resource.Composite) (*v1.CompositionRevision, error)
}

// A CompositionRevisionFetcherFn fetches an appropriate CompositionRevision for
// the supplied composite resource.
type CompositionRevisionFetcherFn func(ctx context.Context, cr resource.Composite) (*v1.CompositionRevision, error)

// Fetch an appropriate Composition for the supplied Composite resource.
func (fn CompositionRevisionFetcherFn) Fetch(ctx context.Context, cr resource.Composite) (*v1.CompositionRevision, error) {
	return fn(ctx, cr)
}

// A Configurator configures a composite resource using its composition.
type Configurator interface {
	Configure(ctx context.Context, cr resource.Composite, rev *v1.CompositionRevision) error
}

// A ConfiguratorFn configures a composite resource using its composition.
type ConfiguratorFn func(ctx context.Context, cr resource.Composite, rev *v1.CompositionRevision) error

// Configure the supplied composite resource using its composition.
func (fn ConfiguratorFn) Configure(ctx context.Context, cr resource.Composite, rev *v1.CompositionRevision) error {
	return fn(ctx, cr, rev)
}

// A CompositionRequest is a request to compose resources.
// It should be treated as immutable.
type CompositionRequest struct {
	Revision *v1.CompositionRevision
}

// A CompositionResult is the result of the composition process.
type CompositionResult struct {
	// Composed resource details.
	Composed []ComposedResource

	// XR connection details.
	ConnectionDetails managed.ConnectionDetails

	// XR readiness. When nil readiness is derived from composed resources.
	Ready *bool

	// XR and claim events.
	Events []TargetedEvent

	// XR and claim conditions.
	Conditions []TargetedCondition

	// TTL for this composition result.
	TTL time.Duration

	// Existing is how many of the XR's composed resources still exist.
	Existing int
	// Pending is what the ordering graph is holding back: composed resources
	// it won't create or delete yet, and why. It goes on the XR's status,
	// which is the only place a resource held back from creation appears at
	// all - it has no composed resource reference, because a reference to an
	// object that doesn't exist reads as an error rather than as waiting.
	Pending []reference.Pending
}

// A CompositionTarget is the target of a composition event or condition.
type CompositionTarget string

// Composition event and condition targets.
const (
	CompositionTargetComposite         CompositionTarget = "Composite"
	CompositionTargetCompositeAndClaim CompositionTarget = "CompositeAndClaim"
)

// A TargetedEvent represents an event produced by the composition process. It
// can target either the XR only, or both the XR and the claim.
type TargetedEvent struct {
	event.Event

	Target CompositionTarget
	// Detail about the event to be included in the composite resource event but
	// not the claim.
	Detail string
}

// AsEvent produces the base event.
func (e *TargetedEvent) AsEvent() event.Event {
	return event.Event{Type: e.Type, Reason: e.Reason, Message: e.Message, Annotations: e.Annotations}
}

// AsDetailedEvent produces an event with additional detail if available.
func (e *TargetedEvent) AsDetailedEvent() event.Event {
	if e.Detail == "" {
		return e.AsEvent()
	}

	msg := fmt.Sprintf("%s: %s", e.Detail, e.Message)

	return event.Event{Type: e.Type, Reason: e.Reason, Message: msg, Annotations: e.Annotations}
}

// A TargetedCondition represents a condition produced by the composition
// process. It can target either the XR only, or both the XR and the claim.
type TargetedCondition struct {
	xpv2.Condition

	Target CompositionTarget
}

// A Composer composes (i.e. creates, updates, or deletes) resources given the
// supplied composite resource and composition request.
type Composer interface {
	Compose(ctx context.Context, xr *composite.Unstructured, req CompositionRequest) (CompositionResult, error)
}

// A ComposerFn composes resources.
type ComposerFn func(ctx context.Context, xr *composite.Unstructured, req CompositionRequest) (CompositionResult, error)

// Compose resources.
func (fn ComposerFn) Compose(ctx context.Context, xr *composite.Unstructured, req CompositionRequest) (CompositionResult, error) {
	return fn(ctx, xr, req)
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

// WithFeatures specifies what feature flags the Reconciler should enable.
func WithFeatures(f *feature.Flags) ReconcilerOption {
	return func(r *Reconciler) {
		r.features = f
	}
}

// WithPollInterval specifies how long the Reconciler should wait before
// queueing a new reconciliation after a successful reconcile. The Reconciler
// uses the interval jittered +/- 10%.
func WithPollInterval(interval time.Duration) ReconcilerOption {
	return func(r *Reconciler) {
		r.pollInterval = interval
	}
}

// WithMinPollInterval specifies the shortest poll interval a resource may
// request via annotation. Annotation values below this floor are ignored.
func WithMinPollInterval(d time.Duration) ReconcilerOption {
	return func(r *Reconciler) {
		r.minPollInterval = d
	}
}

// WithCompositionRevisionFetcher specifies how the composition to be used should be
// fetched.
func WithCompositionRevisionFetcher(f CompositionRevisionFetcher) ReconcilerOption {
	return func(r *Reconciler) {
		r.revision.CompositionRevisionFetcher = f
	}
}

// WithCompositeFinalizer specifies how the composition to be used should be
// selected.
// WithCompositeFinalizer specifies which Finalizer should be used to finalize
// composites when they are deleted.
func WithCompositeFinalizer(f resource.Finalizer) ReconcilerOption {
	return func(r *Reconciler) {
		r.composite.Finalizer = f
	}
}

// WithCompositionSelector specifies how the composition to be used should be
// selected.
func WithCompositionSelector(s CompositionSelector) ReconcilerOption {
	return func(r *Reconciler) {
		r.composite.CompositionSelector = s
	}
}

// WithCompositionRevisionSelector specifies how the composition revision to be used should be
// selected.
func WithCompositionRevisionSelector(s CompositionRevisionSelector) ReconcilerOption {
	return func(r *Reconciler) {
		r.composite.CompositionRevisionSelector = s
	}
}

// WithConfigurator specifies how the Reconciler should configure
// composite resources using their composition.
func WithConfigurator(c Configurator) ReconcilerOption {
	return func(r *Reconciler) {
		r.composite.Configurator = c
	}
}

// WithConnectionPublishers specifies how the Reconciler should publish
// connection secrets.
func WithConnectionPublishers(p ...ConnectionPublisher) ReconcilerOption {
	return func(r *Reconciler) {
		r.composite.ConnectionPublisher = PublisherChain(p)
	}
}

// WithComposer specifies how the Reconciler should compose resources.
func WithComposer(c Composer) ReconcilerOption {
	return func(r *Reconciler) {
		r.resource = c
	}
}

// WithOrderedTeardown specifies how the Reconciler should observe and delete
// composed resources when an XR is deleted, and enables ordered teardown:
// rather than dropping its finalizer and letting Kubernetes cascade in no
// particular order, the Reconciler deletes the XR's composed resources leaves
// first, using the dependency graph persisted in its references.
//
// The persisted graph is the floor under every Composition deletion policy.
// An XR with the Background or Foreground policy tears down in graph waves. An
// XR with the Pipeline policy keeps running its pipeline, and the composer
// won't delete a resource the graph still blocks. It supersedes
// WithForegroundDeletion.
func WithOrderedTeardown(o ComposedResourceObserver, gc ComposedResourceGarbageCollector) ReconcilerOption {
	return func(r *Reconciler) {
		r.ordering = true
		r.observer = o
		r.gc = gc
	}
}

// WithWatchStarter specifies how the Reconciler should start watches for the
// resources each XR depends on, and the tracker it reads those dependencies
// from.
func WithWatchStarter(controllerName string, h handler.EventHandler, w WatchStarter, t dependency.Tracker) ReconcilerOption {
	return func(r *Reconciler) {
		r.controllerName = controllerName
		r.watchHandler = h
		r.engine = w
		r.tracker = t
	}
}

// WithAuthorizer specifies if the reconciler can ask authorization queries.
func WithAuthorizer(a Authorizer) ReconcilerOption {
	return func(r *Reconciler) {
		r.authorizer = a
	}
}

// WithCompositeSchema specifies whether the Reconciler should reconcile a
// modern or a legacy type of composite resource.
func WithCompositeSchema(s composite.Schema) ReconcilerOption {
	return func(r *Reconciler) {
		r.schema = s
	}
}

// WithCircuitBreaker specifies the circuit breaker to use for rate limiting.
func WithCircuitBreaker(cb circuit.Breaker) ReconcilerOption {
	return func(r *Reconciler) {
		r.circuit = cb
	}
}

// WithForegroundDeletion configures how the Reconciler deletes composed
// resources for the Foreground deletion policy.
func WithForegroundDeletion(o ComposedResourceObserver, gc ComposedResourceGarbageCollector) ReconcilerOption {
	return func(r *Reconciler) {
		r.observer = o
		r.gc = gc
	}
}

type revision struct {
	CompositionRevisionFetcher
}

// A WatchStarter can start a new watch. XR controllers use this to dynamically
// start watches when they compose new kinds of resources.
type WatchStarter interface {
	// StartWatches starts the supplied watches, if they're not running already.
	StartWatches(ctx context.Context, name string, ws ...engine.Watch) error
}

// An Authorizer can explain what is allowed to be done to resources.
type Authorizer interface {
	// IsAuthorizedFor validates if this controller is allowed to control a GVK in an optional namespace.
	IsAuthorizedFor(ctx context.Context, gvk schema.GroupVersionKind, namespace string) (bool, error)
}

// A NopWatchStarter does nothing.
type NopWatchStarter struct{}

// StartWatches does nothing.
func (n *NopWatchStarter) StartWatches(_ context.Context, _ string, _ ...engine.Watch) error {
	return nil
}

// A WatchStarterFn is a function that can start a new watch.
type WatchStarterFn func(ctx context.Context, name string, ws ...engine.Watch) error

// StartWatches starts the supplied watches, if they're not running already.
func (fn WatchStarterFn) StartWatches(ctx context.Context, name string, ws ...engine.Watch) error {
	return fn(ctx, name, ws...)
}

type compositeResource struct {
	resource.Finalizer
	CompositionSelector
	CompositionRevisionSelector
	Configurator
	ConnectionPublisher
}

// NewReconciler returns a new Reconciler of composite resources.
func NewReconciler(cached client.Client, of schema.GroupVersionKind, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		client: cached,

		gvk: of,

		revision: revision{
			CompositionRevisionFetcher: NewAPIRevisionFetcher(cached),
		},

		composite: compositeResource{
			Finalizer:                   resource.NewAPIFinalizer(cached, Finalizer),
			CompositionSelector:         NewAPILabelSelectorResolver(cached),
			CompositionRevisionSelector: NewNopCompositionRevisionSelector(),
			Configurator:                NewConfiguratorChain(NewAPINamingConfigurator(cached), NewAPIConfigurator(cached)),

			// Modern v2 XRs don't support connection details, but
			// legacy v1 XRs do. Publishing is disabled by default.
			// The definition (XRD) reconciler configures a real
			// secret publisher for legacy XRs.
			ConnectionPublisher: ConnectionPublisherFn(func(_ context.Context, _ ConnectionSecretOwner, _ managed.ConnectionDetails) (bool, error) {
				return false, nil
			}),
		},

		// We use a nop Composer by default. The real composed is passed in by
		// the definition controller when it sets up this XR controller.
		resource: ComposerFn(func(_ context.Context, _ *composite.Unstructured, _ CompositionRequest) (CompositionResult, error) {
			return CompositionResult{}, nil
		}),

		// Foreground deletion is disabled by default. The definition
		// controller passes in a real observer and garbage collector when
		// function-controlled deletion is enabled.
		observer: ComposedResourceObserverFn(func(_ context.Context, _ resource.Composite) (ComposedResourceStates, error) {
			return nil, nil
		}),
		gc: ComposedResourceGarbageCollectorFn(func(_ context.Context, _ metav1.Object, _, _ ComposedResourceStates) error {
			return nil
		}),

		// Dynamic watches are disabled by default.
		engine:  &NopWatchStarter{},
		tracker: dependency.NopTracker{},

		circuit: &circuit.NopBreaker{},

		log:        logging.NewNopLogger(),
		record:     event.NewNopRecorder(),
		conditions: conditions.ObservedGenerationPropagationManager{},
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

// A Reconciler reconciles composite resources.
type Reconciler struct {
	client client.Client

	gvk    schema.GroupVersionKind
	schema composite.Schema

	features *feature.Flags

	revision  revision
	composite compositeResource

	resource Composer

	// Whether to tear an XR's composed resources down in the dependency order
	// persisted in its references when the XR is deleted. It uses observer and
	// gc, below.
	ordering bool

	// Used to dynamically start watches for the resources an XR depends on.
	controllerName string
	engine         WatchStarter
	watchHandler   handler.EventHandler
	tracker        dependency.Tracker

	// Used to validate errors based on API issues.
	authorizer Authorizer

	circuit circuit.Breaker

	// Used when the XR deletes its own composed resources: for the Foreground
	// deletion policy, and for ordered teardown.
	observer ComposedResourceObserver
	gc       ComposedResourceGarbageCollector

	log        logging.Logger
	record     event.Recorder
	conditions conditions.Manager

	pollInterval    time.Duration
	minPollInterval time.Duration
}

// effectivePollInterval returns the poll interval for the given resource,
// taking into account any per-resource override via annotation. Overrides
// below the configured minimum are clamped to the minimum.
func (r *Reconciler) effectivePollInterval(o metav1.Object) time.Duration {
	if d, ok := meta.GetPollInterval(o); ok {
		if d >= r.minPollInterval {
			return d
		}
		return r.minPollInterval
	}
	return r.pollInterval
}

// Reconcile a composite resource.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) { //nolint:gocognit // Reconcile methods are often very complex. Be wary.
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	updateCtx, updateCancel := context.WithTimeout(ctx, timeoutUpdate)
	defer updateCancel()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	xr := composite.New(composite.WithGroupVersionKind(r.gvk), composite.WithSchema(r.schema))
	if err := r.client.Get(ctx, req.NamespacedName, xr); err != nil {
		// The XR is gone - e.g. it was deleted and its finalizer removed before
		// we saw the deletion. Stop tracking its dependencies so we don't leak
		// watches for kinds only it depended on.
		if kerrors.IsNotFound(err) {
			r.tracker.Forget(req.NamespacedName)
		}
		log.Debug(errGet, "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), errGet)
	}

	statusBefore, _, _ := kunstructured.NestedFieldCopy(xr.Object, "status")

	log = log.WithValues(
		"uid", xr.GetUID(),
		"version", xr.GetResourceVersion(),
		"name", xr.GetName(),
	)

	status := r.conditions.For(xr)

	// Check circuit breaker state and set condition accordingly.
	condition := v1.WatchCircuitClosed()
	if s := r.circuit.GetState(ctx, req.NamespacedName); s.IsOpen {
		condition = v1.WatchCircuitOpen(s.TriggeredBy)
		log.Info("Circuit breaker is open", "triggered-by", s.TriggeredBy, "next-allowed-at", s.NextAllowedAt)
	}
	status.MarkConditions(condition)

	// Check the pause annotation and return if it has the value "true"
	// after logging, publishing an event and updating the SYNC status condition
	if meta.IsPaused(xr) {
		r.record.Event(xr, event.Normal(reasonPaused, "Reconciliation is paused via the pause annotation"))
		status.MarkConditions(xpv2.ReconcilePaused().WithMessage(reconcilePausedMsg))
		// If the pause annotation is removed, we will have a chance to reconcile again and resume
		// and if status update fails, we will reconcile again to retry to update the status
		return reconcile.Result{}, errors.Wrap(r.client.Status().Update(updateCtx, xr), errUpdateStatus)
	}

	// Record the reconcile-requested-at annotation token in status so
	// users can confirm the request was processed.
	if token, ok := meta.GetReconcileRequest(xr); ok {
		if xr.GetLastHandledReconcileAt() != token {
			log.Debug("Processing reconcile request", "token", token)
			r.record.Event(xr, event.Normal(reasonReconcileRequestHandled, "Handling reconcile request", "token", token))
			xr.SetLastHandledReconcileAt(token)
		}
	}

	deleting := meta.WasDeleted(xr)
	if deleting {
		log = log.WithValues("deletion-timestamp", xr.GetDeletionTimestamp())

		// We already finished deleting this XR. Another finalizer is keeping
		// it around, so there's nothing left for us to do.
		if !slices.Contains(xr.GetFinalizers(), Finalizer) {
			log.Debug("Composite resource is waiting for other finalizers to be removed")
			return reconcile.Result{}, nil
		}

		// Orphan propagation leaves the composed resources alone.
		if slices.Contains(xr.GetFinalizers(), metav1.FinalizerOrphanDependents) {
			log.Debug("Composite resource is being deleted with orphan propagation, leaving its composed resources alone")

			return r.finishDelete(ctx, updateCtx, log, status, xr)
		}

		// Use the policy the XR recorded. Its Composition may have changed or
		// be gone. Without deletion policies every XR is Background.
		policy := v1.CompositionDeletionPolicyBackground
		if r.features.Enabled(features.EnableAlphaFunctionControlledDeletion) {
			policy = deletionPolicy(xr)
		}

		// With foreground propagation Kubernetes is already deleting the
		// composed resources, all at once. Defer to it rather than fight it,
		// but say what that costs.
		if slices.Contains(xr.GetFinalizers(), metav1.FinalizerDeleteDependents) {
			switch {
			case r.ordering && len(EdgesFromRefs(xr.GetComposedResourceReferences())) > 0:
				log.Debug(errForegroundDeletionOrdering, "deletion-policy", policy)
				r.record.Event(xr, event.Warning(reasonDelete, errors.New(errForegroundDeletionOrdering)))
			case policy != v1.CompositionDeletionPolicyBackground:
				log.Debug(errForegroundDeletion, "deletion-policy", policy)
				r.record.Event(xr, event.Warning(reasonDelete, errors.New(errForegroundDeletion)))
			}

			return r.finishDelete(ctx, updateCtx, log, status, xr)
		}

		switch {
		case policy == v1.CompositionDeletionPolicyPipeline:
			// Keep running the pipeline until it stops desiring composed
			// resources and they're gone. With ordering the persisted graph
			// is the floor: the composer won't delete a resource the graph
			// still blocks, whatever the pipeline desires.
			log.Debug("Running the function pipeline to delete composed resources")
			status.MarkConditions(xpv2.Deleting().WithMessage(waitingForPipelineMsg))
		case policy == v1.CompositionDeletionPolicyForeground, r.ordering:
			// Delete the composed resources ourselves, rather than deleting
			// the XR again with foreground propagation and letting Kubernetes
			// do it. Kubernetes would delete a composed XR with foreground
			// propagation too, so a nested XR with the Pipeline policy would
			// skip its pipeline, and a nested XR with a graph would skip its
			// ordering.
			//
			// With ordering this applies to the Background policy too.
			// Ordering deletes composed resources with background propagation
			// so a nested XR can order its own teardown, which leaves holding
			// our finalizer until they're gone as the only thing keeping
			// deletion bottom up. Without a graph it's one wave.
			return r.deleteInForeground(ctx, updateCtx, log, status, statusBefore, xr)
		default:
			return r.finishDelete(ctx, updateCtx, log, status, xr)
		}
	} else if err := r.composite.AddFinalizer(ctx, xr); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errAddFinalizer)
		r.record.Event(xr, event.Warning(reasonInit, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(ctx, xr)

		return reconcile.Result{}, err
	}

	orig := xr.GetCompositionReference()
	if err := r.composite.SelectComposition(ctx, xr); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errSelectComp)
		r.record.Event(xr, event.Warning(reasonResolve, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	if compRef := xr.GetCompositionReference(); compRef != nil && (orig == nil || *compRef != *orig) {
		r.record.Event(xr, event.Normal(reasonResolve, fmt.Sprintf("Successfully selected composition: %s", compRef.Name)))
	}

	origCompRev := xr.GetCompositionRevisionReference()
	if err := r.composite.SelectCompositionRevision(ctx, xr); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}
		err = errors.Wrap(err, errSelectCompRev)
		r.record.Event(xr, event.Warning(reasonResolve, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	if compRevRef := xr.GetCompositionRevisionReference(); compRevRef != nil && (origCompRev == nil || *compRevRef != *origCompRev) {
		r.record.Event(xr, event.Normal(reasonResolve, fmt.Sprintf("Successfully selected composition revision: %s", compRevRef.Name)))
	}

	// Select (if there is a new one) and fetch the composition revision.
	origRev := xr.GetCompositionRevisionReference()

	rev, err := r.revision.Fetch(ctx, xr)
	if err != nil {
		log.Debug(errFetchComp, "error", err)

		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errFetchComp)
		r.record.Event(xr, event.Warning(reasonCompose, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	if rev := xr.GetCompositionRevisionReference(); rev != nil && (origRev == nil || *rev != *origRev) {
		r.record.Event(xr, event.Normal(reasonResolve, fmt.Sprintf("Selected composition revision: %s", rev.Name)))
	}

	// Record the Composition's deletion policy for when the XR is deleted. Do it
	// first and persist it right away, so a later failure can't lose it. Legacy
	// XRs don't record one. Only a Pipeline XR gets here while it's deleted,
	// because the other policies don't use the Composition. If its current
	// revision now has a weaker policy, record it and requeue, so the XR is
	// deleted using that policy.
	if xr.Schema != composite.SchemaLegacy && r.features.Enabled(features.EnableAlphaFunctionControlledDeletion) {
		p := rev.Spec.DeletionPolicy
		if p == "" {
			p = v1.CompositionDeletionPolicyBackground
		}

		if xr.GetDeletionPolicy() != p {
			xr.SetDeletionPolicy(p)

			if err := r.client.Status().Update(updateCtx, xr); err != nil {
				if kerrors.IsConflict(err) {
					return reconcile.Result{Requeue: true}, nil
				}

				err = errors.Wrap(err, errRecordDeletionPolicy)
				r.record.Event(xr, event.Warning(reasonCompose, err))

				return reconcile.Result{}, err
			}

			if deleting {
				return reconcile.Result{Requeue: true}, nil
			}
		}
	}

	// Check if the CompositionRevision has a valid pipeline before proceeding.
	// Only proceed if the pipeline is explicitly marked as valid.
	if c := rev.GetCondition(v1.TypeValidPipeline); c.Status != corev1.ConditionTrue {
		msg := "pipeline status unknown"
		if c.Message != "" {
			msg = c.Message
		}

		err := errors.Errorf("selected CompositionRevision %s does not have a valid function pipeline: %s", rev.GetName(), msg)

		r.record.Event(xr, event.Warning(reasonCompose, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(ctx, xr)

		return reconcile.Result{}, err
	}

	if err := r.composite.Configure(ctx, xr, rev); err != nil {
		log.Debug(errConfigure, "error", err)

		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errConfigure)
		r.record.Event(xr, event.Warning(reasonCompose, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	res, err := r.resource.Compose(ctx, xr, CompositionRequest{Revision: rev})
	if err != nil {
		log.Debug(errCompose, "error", err)

		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}
		err = errors.Wrap(err, errCompose)
		r.record.Event(xr, event.Warning(reasonCompose, err))
		if kerrors.IsInvalid(err) {
			// API Server's invalid errors may be unstable due to pointers in
			// the string representation of invalid structs (%v), among other
			// reasons. Setting these errors in conditions could cause the
			// resource version to increment continuously, leading to endless
			// reconciliation of the resource. To avoid this, we only log these
			// errors and emit an event. The conditions' message will then just
			// point to the event.
			err = errors.Wrap(errors.New(errInvalidResources), errCompose)
		}
		if r.authorizer != nil {
			if composeErr := new(ComposedResourceError); errors.As(err, composeErr) {
				if ok, authErr := r.authorizer.IsAuthorizedFor(updateCtx,
					composeErr.Composed.GetObjectKind().GroupVersionKind(),
					composeErr.Composed.GetNamespace()); !ok {
					r.record.Event(xr, event.Warning(reasonRBAC, authErr))
					err = errors.Join(err, authErr)
				}
			}
		}
		status.MarkConditions(xpv2.ReconcileError(err))

		resultMeta := r.handleCommonCompositionResult(updateCtx, res, xr)
		// We encountered a fatal error. For any custom status conditions that were
		// not received due to the fatal error, mark them as unknown.
		for _, c := range xr.GetConditions() {
			if v1.IsSystemConditionType(c.Type) {
				continue
			}
			if !resultMeta.conditionTypesSeen[c.Type] {
				c.Status = corev1.ConditionUnknown
				c.Reason = reasonFatalError
				c.Message = "A fatal error occurred before the status of this condition could be determined."
				status.MarkConditions(c)
			}
		}
		_ = r.client.Status().Update(updateCtx, xr)
		return reconcile.Result{}, err
	}

	// Watch every kind this controller's XRs depend on - the resources they
	// compose and the resources their functions require. The tracker was
	// updated with this XR's dependencies as it was composed above.
	if err := r.startWatches(ctx, log); err != nil {
		r.record.Event(xr, event.Warning(reasonWatch, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	// The pipeline is done deleting: it desires nothing, and nothing exists.
	if deleting && res.Existing == 0 && len(res.Composed) == 0 {
		log.Debug("Functions deleted all composed resources")

		return r.finishDelete(ctx, updateCtx, log, status, xr)
	}

	// There's no point publishing connection details while deleting.
	if !deleting {
		published, err := r.composite.PublishConnection(ctx, xr, res.ConnectionDetails)
		if err != nil {
			log.Debug(errPublish, "error", err)

			if kerrors.IsConflict(err) {
				return reconcile.Result{Requeue: true}, nil
			}

			err = errors.Wrap(err, errPublish)
			r.record.Event(xr, event.Warning(reasonPublish, err))
			status.MarkConditions(xpv2.ReconcileError(err))
			_ = r.client.Status().Update(updateCtx, xr)

			return reconcile.Result{}, err
		}

		if published {
			xr.SetConnectionDetailsLastPublishedTime(&metav1.Time{Time: time.Now()})
			log.Debug("Successfully published connection details")
			r.record.Event(xr, event.Normal(reasonPublish, "Successfully published connection details"))
		}
	}

	meta := r.handleCommonCompositionResult(updateCtx, res, xr)

	if meta.numWarningEvents == 0 {
		// We don't consider warnings severe enough to prevent the XR from being
		// considered synced (i.e. severe enough to return a ReconcileError) but
		// they are severe enough that we probably shouldn't say we successfully
		// composed resources.
		log.Debug("Successfully composed resources")
	}

	var (
		unsynced []string
		unready  []string
	)

	for i, cd := range res.Composed {
		// Specifying a name for P&T templates is optional but encouraged.
		// If there was no name, fall back to using the index.
		id := string(cd.ResourceName)
		if id == "" {
			id = strconv.Itoa(i)
		}

		if !cd.Synced {
			log.Debug("Composed resource is not yet valid", "id", id)
			message := fmt.Sprintf("Composed resource %q is not yet valid", id)
			if cd.Reason != "" {
				message = fmt.Sprintf("%s: %s", message, cd.Reason)
				unsynced = append(unsynced, fmt.Sprintf("%s: %s", id, cd.Reason))
			} else {
				unsynced = append(unsynced, id)
			}
			r.record.Event(xr, event.Normal(reasonCompose, message))
		}

		if !cd.Ready {
			log.Debug("Composed resource is not yet ready", "id", id)
			unready = append(unready, id)
			r.record.Event(xr, event.Normal(reasonCompose, fmt.Sprintf("Composed resource %q is not yet ready", id)))
		}
	}

	// What ordering is holding back, so it can be read off the XR rather than
	// parsed out of a message. This rides on the status write below, which
	// only happens when status has actually changed - so an unchanged set
	// costs nothing.
	xr.SetPendingResources(res.Pending)

	synced := xpv2.ReconcileSuccess()
	if len(unsynced) > 0 {
		synced = xpv2.ReconcileError(errors.New(errSyncResources)).WithMessage(fmt.Sprintf("Unsynced resources: %s", resource.StableNAndSomeMore(resource.DefaultFirstN, unsynced)))
	}

	ready := xpv2.Available()
	if len(unready) > 0 {
		ready = xpv2.Creating().WithMessage(fmt.Sprintf("Unready resources: %s", resource.StableNAndSomeMore(resource.DefaultFirstN, unready)))
	}

	// If the composer explicitly specified the XR's readiness it
	// supersedes readiness derived from composed resources.
	if res.Ready != nil {
		ready = xpv2.Creating()
		if *res.Ready {
			ready = xpv2.Available()
		}
	}

	if deleting {
		ready = xpv2.Deleting().WithMessage(waitingForPipelineMsg)
	}

	status.MarkConditions(synced, ready)

	// Requeue after the configured poll interval by default. If realtime
	// compositions is enabled this'll be RequeueAfter: 0, i.e. no requeue.
	// A per-resource poll interval annotation takes precedence.
	result := reconcile.Result{RequeueAfter: jitter(r.effectivePollInterval(xr))}

	switch {
	case !r.features.Enabled(features.EnableBetaRealtimeCompositions) && len(unsynced)+len(unready) > 0:
		// Realtime compositions isn't enabled, and one of our composed
		// resources is unsynced or unready. Requeue immediately
		// (subject to backoff) while we wait for them.
		result = reconcile.Result{Requeue: true}
	case r.features.Enabled(features.EnableBetaRealtimeCompositions) && res.TTL > 0:
		// The composer (e.g. the function pipeline) explicitly returned
		// a TTL for the composition result. Requeue after the TTL
		// expires.
		result = reconcile.Result{RequeueAfter: jitter(res.TTL)}
	}

	if !cmp.Equal(statusBefore, xr.Object["status"]) {
		return result, errors.Wrap(r.client.Status().Update(updateCtx, xr), errUpdateStatus)
	}
	return result, nil
}

// deleteInForeground deletes the XR's composed resources, and removes its
// finalizer once they're gone.
func (r *Reconciler) deleteInForeground(ctx, updateCtx context.Context, log logging.Logger, status conditions.ConditionSet, statusBefore any, xr *composite.Unstructured) (reconcile.Result, error) {
	if r.ordering {
		return r.deleteInOrder(ctx, updateCtx, log, status, statusBefore, xr)
	}

	observed, err := r.observer.ObserveComposedResources(ctx, xr)
	if err != nil {
		err = errors.Wrap(err, errGetExistingCDs)
		r.record.Event(xr, event.Warning(reasonDelete, err))
		status.MarkConditions(xpv2.Deleting(), xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	// Don't wait for composed resources we wouldn't delete.
	observed = controlled(xr, observed)

	if len(observed) == 0 {
		log.Debug("Deleted all composed resources")
		return r.finishDelete(ctx, updateCtx, log, status, xr)
	}

	status.MarkConditions(xpv2.Deleting().WithMessage(fmt.Sprintf("Waiting for %d composed resource(s) to be deleted", len(observed))))

	if err := r.gc.GarbageCollectComposedResources(ctx, xr, observed, ComposedResourceStates{}); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errGarbageCollectCDs)
		r.record.Event(xr, event.Warning(reasonDelete, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	// If Crossplane restarted while this XR was deleting, it never tracked the
	// XR's composed resources. Track them so their deletion requeues the XR.
	refs := make([]dependency.Reference, 0, len(observed))
	for _, cd := range observed {
		refs = append(refs, dependency.Reference{
			GVK:       cd.Resource.GetObjectKind().GroupVersionKind(),
			Namespace: cd.Resource.GetNamespace(),
			Name:      cd.Resource.GetName(),
		})
	}
	r.tracker.Track(client.ObjectKeyFromObject(xr), refs, nil)

	if err := r.startWatches(ctx, log); err != nil {
		r.record.Event(xr, event.Warning(reasonDelete, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	log.Debug("Waiting for composed resources to be deleted", "remaining", len(observed))
	status.MarkConditions(xpv2.ReconcileSuccess())

	if err := r.client.Status().Update(updateCtx, xr); err != nil {
		return reconcile.Result{}, errors.Wrap(err, errUpdateStatus)
	}

	return reconcile.Result{RequeueAfter: jitter(r.effectivePollInterval(xr))}, nil
}

// deleteInOrder deletes an XR's composed resources in the dependency order
// persisted in its references, one wave per reconcile, and finishes deleting
// the XR once they're gone. See teardown.
func (r *Reconciler) deleteInOrder(ctx, updateCtx context.Context, log logging.Logger, status conditions.ConditionSet, statusBefore any, xr *composite.Unstructured) (reconcile.Result, error) {
	status.MarkConditions(xpv2.Deleting())

	done, err := r.teardown(ctx, xr, status)
	if err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		r.record.Event(xr, event.Warning(reasonDelete, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	if done {
		return r.finishDelete(ctx, updateCtx, log, status, xr)
	}

	// If Crossplane restarted while this XR was deleting, it never tracked the
	// XR's composed resources. Track what its references name, so each one
	// going wakes the XR for the next wave.
	refs := xr.GetComposedResourceReferences()
	deps := make([]dependency.Reference, 0, len(refs))
	for _, ref := range refs {
		ns := ref.Namespace
		if xr.GetNamespace() != "" {
			ns = xr.GetNamespace()
		}

		deps = append(deps, dependency.Reference{
			GVK:       schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind),
			Namespace: ns,
			Name:      ref.Name,
		})
	}
	r.tracker.Track(client.ObjectKeyFromObject(xr), deps, nil)

	if err := r.startWatches(ctx, log); err != nil {
		r.record.Event(xr, event.Warning(reasonDelete, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	// Composed resources are still being deleted. A watch on them wakes us as
	// each one goes, so this is only a backstop for when watches are degraded.
	//
	// It must not be zero. Realtime compositions disable polling, so
	// effectivePollInterval returns zero, and a zero RequeueAfter would never
	// requeue a teardown whose watches missed an event.
	wait := r.effectivePollInterval(xr)
	if wait <= 0 {
		wait = teardownBackstopInterval
	}

	// Only write if we have something new to say. A teardown wakes on every
	// composed resource that goes, and backstops every few seconds besides, so
	// most passes through here report the wave they reported last time.
	// Writing that again costs an API call and - because a write to the XR is
	// a watch event on the XR - a token from the watch circuit breaker, to
	// tell anyone watching exactly what they already knew.
	if !cmp.Equal(statusBefore, xr.Object["status"]) {
		if err := r.client.Status().Update(updateCtx, xr); err != nil {
			return reconcile.Result{}, errors.Wrap(err, errUpdateStatus)
		}
	}

	return reconcile.Result{RequeueAfter: wait}, nil
}

// startWatches watches every kind this controller's XRs depend on.
func (r *Reconciler) startWatches(ctx context.Context, log logging.Logger) error {
	gvks := r.tracker.GVKs()
	log.Debug("Watching kinds this controller's composite resources depend on", "count", len(gvks), "gvks", gvks)
	ws := make([]engine.Watch, len(gvks))
	for i, gvk := range gvks {
		cr := &kunstructured.Unstructured{}
		cr.SetGroupVersionKind(gvk)
		ws[i] = engine.WatchFor(cr, engine.WatchTypeDependency, r.watchHandler)
	}

	// The ControllerEngine that starts this controller also starts a
	// garbage collector for its watches.
	return errors.Wrap(r.engine.StartWatches(ctx, r.controllerName, ws...), errWatch)
}

// finishDelete removes the XR's finalizer.
func (r *Reconciler) finishDelete(ctx, updateCtx context.Context, log logging.Logger, status conditions.ConditionSet, xr *composite.Unstructured) (reconcile.Result, error) {
	status.MarkConditions(xpv2.Deleting())

	if err := r.composite.RemoveFinalizer(ctx, xr); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}

		err = errors.Wrap(err, errRemoveFinalizer)
		r.record.Event(xr, event.Warning(reasonDelete, err))
		status.MarkConditions(xpv2.ReconcileError(err))
		_ = r.client.Status().Update(updateCtx, xr)

		return reconcile.Result{}, err
	}

	// Stop tracking the XR's dependencies. Any watch only it needed will be
	// garbage collected.
	r.tracker.Forget(client.ObjectKeyFromObject(xr))

	log.Debug("Successfully deleted composite resource")
	status.MarkConditions(xpv2.ReconcileSuccess())

	return reconcile.Result{Requeue: false}, errors.Wrap(r.client.Status().Update(updateCtx, xr), errUpdateStatus)
}

type compositionResultMeta struct {
	numWarningEvents   int
	conditionTypesSeen map[xpv2.ConditionType]bool
}

func (r *Reconciler) handleCommonCompositionResult(ctx context.Context, res CompositionResult, xr *composite.Unstructured) compositionResultMeta {
	log := r.log.WithValues(
		"uid", xr.GetUID(),
		"version", xr.GetResourceVersion(),
		"name", xr.GetName(),
	)

	cm, err := getClaimFromXR(ctx, r.client, xr)
	if err != nil {
		log.Debug(errGetClaim, "error", err)
	}

	numWarningEvents := 0

	for _, e := range res.Events {
		if e.Type == event.TypeWarning {
			numWarningEvents++
		}

		detailedEvent := e.AsDetailedEvent()
		log.Debug(detailedEvent.Message)
		r.record.Event(xr, detailedEvent)

		if e.Target == CompositionTargetCompositeAndClaim && cm != nil {
			r.record.Event(cm, e.AsEvent())
		}
	}

	conditionTypesSeen := make(map[xpv2.ConditionType]bool)
	for _, c := range res.Conditions {
		if v1.IsSystemConditionType(c.Type) {
			// Do not let users update system conditions.
			continue
		}

		conditionTypesSeen[c.Type] = true
		xr.SetConditions(c.Condition)

		if c.Target == CompositionTargetCompositeAndClaim {
			// We can ignore the error as it only occurs if given a system condition.
			_ = xr.SetClaimConditionTypes(c.Type)
		}
	}

	return compositionResultMeta{
		numWarningEvents:   numWarningEvents,
		conditionTypesSeen: conditionTypesSeen,
	}
}

func getClaimFromXR(ctx context.Context, c client.Client, xr *composite.Unstructured) (*claim.Unstructured, error) {
	if xr.GetClaimReference() == nil {
		return nil, nil
	}

	gv, err := schema.ParseGroupVersion(xr.GetClaimReference().APIVersion)
	if err != nil {
		return nil, errors.Wrap(err, errParseClaimRef)
	}

	claimGVK := gv.WithKind(xr.GetClaimReference().Kind)
	cm := claim.New(claim.WithGroupVersionKind(claimGVK))

	claimNN := types.NamespacedName{Namespace: xr.GetClaimReference().Namespace, Name: xr.GetClaimReference().Name}
	if err := c.Get(ctx, claimNN, cm); err != nil {
		return nil, errors.Wrap(err, errGetClaim)
	}

	return cm, nil
}

// Jitter the supplied duration by up to +/- 10%.
func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()-0.5)*2*(float64(d)*0.1)) //nolint:gosec // No need for secure randomness
}

// teardownBackstopInterval is how long to wait before looking at a teardown
// again when nothing else would wake us. Watches on the composed resources
// normally do, so this only has to be short enough that a degraded watch
// doesn't stall teardown, and long enough not to spin.
const teardownBackstopInterval = 5 * time.Second

// teardown deletes the composed resources of an XR that is being deleted, in
// dependency order, one wave per call. It reports whether teardown is done -
// i.e. whether the caller may drop the XR's finalizer.
//
// The graph comes from the XR's own composed resource references, not from the
// function pipeline, which does not run during deletion. References record what
// the pipeline declared on the last reconcile that succeeded, which is a
// description of what was actually built and so the right order to take it
// apart in.
//
// Teardown blocks rather than giving up. A composed resource that will not
// delete - a provider that cannot reach its API, an external resource with a
// dependency Crossplane cannot see - holds the XR until someone intervenes.
// Abandoning the order and cascading would delete the rest out of order, which
// is the outcome this feature exists to prevent, so the XR reports what it is
// waiting on and waits.
func (r *Reconciler) teardown(ctx context.Context, xr *composite.Unstructured, status conditions.ConditionSet) (bool, error) {
	log := r.log.WithValues("request", client.ObjectKeyFromObject(xr))

	// Ordered teardown isn't configured, so there's nothing to do. Dropping
	// the finalizer lets Kubernetes cascade, as it always has.
	if !r.ordering || r.observer == nil || r.gc == nil {
		log.Debug("Ordered teardown is not configured; cascading")
		xr.SetPendingResources(nil)

		return true, nil
	}

	refs := xr.GetComposedResourceReferences()

	edges := EdgesFromRefs(refs)

	// A reference with no composition resource name can't be placed in the
	// graph. Counting them is what lets an operator tell an XR whose pipeline
	// declared no ordering from one whose references predate the fields that
	// record it - both tear down in a single wave.
	unnamed := 0
	for _, ref := range refs {
		if ref.ResourceName == "" {
			unnamed++
		}
	}

	log.Debug("Rebuilt the dependency graph from the XR's references", "references", len(refs), "edges", len(edges), "references-without-resource-name", unnamed)

	observed, err := r.observer.ObserveComposedResources(ctx, xr)
	if err != nil {
		return false, errors.Wrap(err, errGetExistingCDs)
	}

	// Only what we control counts. The garbage collector refuses to delete a
	// resource whose controller reference isn't ours, so a resource we don't
	// control would be nominated by the graph every reconcile and never go -
	// holding the XR's finalizer on something Kubernetes would never cascade
	// to anyway. This applies whether or not the references record a graph:
	// without one, waiting on it would hold the XR forever; with one, the
	// same resource wedges teardown with an "already asked to delete" message
	// that no one can act on.
	observed = controlledBy(xr, observed)

	log.Debug("Observed the composed resources that are left", "observed", len(observed))

	if len(observed) == 0 {
		xr.SetPendingResources(nil)
		return true, nil
	}

	s := ordering.State{Composed: make(map[string]ordering.ComposedState, len(observed))}
	for name := range observed {
		// Everything that still exists is observed, and nothing is desired:
		// the whole composition is going away.
		s.Composed[string(name)] = ordering.ComposedState{Observed: true}
	}

	// Edges naming a resource that has already gone cannot hold up what's
	// left, so drop them before deciding.
	g, _ := ordering.New(edges...).Prune(s)
	d := g.Decide(s)

	log.Debug("Decided this teardown wave", "delete", d.Delete, "blocked", len(d.Blocked))

	// Say what teardown is holding back, the same way the apply path does.
	// The graph is rebuilt from the XR's own references here, so this needs
	// no function to have run - and without it the field would keep whatever
	// the last pipeline run left, which on a deleting XR means reporting
	// resources as waiting to be created while they are being deleted.
	xr.SetPendingResources(teardownPending(observed, d))

	if len(d.Delete) == 0 {
		// Nothing is deletable but resources remain. Waiting cannot resolve
		// this on its own, so say what is stuck and how it is stuck.
		status.MarkConditions(xpv2.Deleting().WithMessage(teardownBlockedMessage(observed, d)))
		return false, nil
	}

	// Hand the garbage collector only this wave, and only the part of it we
	// have not asked for yet. It deletes observed minus desired, so a
	// leaf-only observed set and an empty desired set delete exactly the
	// leaves - and it keeps the controller reference check that stops us
	// being used to delete resources we don't own.
	//
	// The graph nominates the same wave every reconcile until it is gone, so
	// without the deletion timestamp check we would write to a resource that
	// is already deleting, over and over. The garbage collector strips the
	// composition labels before deleting, and that write conflicts with the
	// provider's own read-modify-write to remove its finalizer. Both sides
	// retry, both sides keep losing, and the resource never goes: a teardown
	// that hammers a deleting resource is a teardown that prevents it from
	// completing.
	leaves := make(ComposedResourceStates, len(d.Delete))

	for _, name := range d.Delete {
		cd := observed[ResourceName(name)]
		if cd.Resource != nil && cd.Resource.GetDeletionTimestamp() != nil {
			continue
		}

		leaves[ResourceName(name)] = cd
	}

	if len(leaves) > 0 {
		if err := r.gc.GarbageCollectComposedResources(ctx, xr, leaves, ComposedResourceStates{}); err != nil {
			return false, errors.Wrap(err, errGarbageCollectCDs)
		}
	}

	status.MarkConditions(xpv2.Deleting().WithMessage(teardownWaitingMessage(observed, d.Delete)))

	return false, nil
}

// controlledBy returns the composed resources whose controller reference is
// the supplied XR.
func controlledBy(xr metav1.Object, observed ComposedResourceStates) ComposedResourceStates {
	out := make(ComposedResourceStates, len(observed))

	for name, cd := range observed {
		if cd.Resource == nil {
			continue
		}

		if c := metav1.GetControllerOf(cd.Resource); c != nil && c.UID == xr.GetUID() {
			out[name] = cd
		}
	}

	return out
}

// teardownPending describes what teardown is holding back, for the XR's
// status.
//
// Every entry is a deletion: teardown desires nothing, so a resource the graph
// blocks is one that cannot go yet. Edges are left off - the resource still
// has a composed resource reference, which is where its edges live, and Reason
// names what is holding it.
func teardownPending(observed ComposedResourceStates, d ordering.Decisions) []reference.Pending {
	pending := make([]reference.Pending, 0, len(d.Blocked))

	for name, b := range d.Blocked {
		if !b.Blocked {
			continue
		}

		cd, ok := observed[ResourceName(name)]
		if !ok {
			continue
		}

		gvk := cd.Resource.GetObjectKind().GroupVersionKind()
		pending = append(pending, reference.Pending{
			APIVersion:   gvk.GroupVersion().String(),
			Kind:         gvk.Kind,
			Name:         cd.Resource.GetName(),
			Namespace:    cd.Resource.GetNamespace(),
			ResourceName: name,
			Operation:    reference.OperationDelete,
			Reason:       b.Reason,
			Deadlocked:   b.Deadlocked,
		})
	}

	// Stable, so an unchanged teardown produces unchanged status and the
	// reconciler skips the write.
	slices.SortFunc(pending, func(a, b reference.Pending) int {
		return strings.Compare(a.ResourceName, b.ResourceName)
	})

	return pending
}

// teardownWaitingMessage describes a teardown that has work to do.
//
// It distinguishes resources we are asking to delete from resources we have
// already asked and which have not gone. The difference matters: the graph
// keeps nominating the same leaf every reconcile whether the delete is merely
// slow or will never complete, so without this an XR stuck forever on a
// resource that refuses to delete reports the same cheerful progress as one
// that is a second from finishing. Crossplane cannot tell those apart - no one
// can, in general - but it can say which it is waiting on, so that someone
// looking at the XR can.
//
// Deliberately no elapsed time. This message becomes a condition, and a
// condition that says "deleting for 3m41s" is a different condition every
// second: it defeats the check that skips a status write when nothing has
// changed, so the XR is written - and every watcher woken - to report a
// counter nobody is watching tick. The Deleting condition's
// lastTransitionTime already records when this wave began, which is the same
// information and costs nothing, and it stays put precisely because the
// message no longer moves.
func teardownWaitingMessage(observed ComposedResourceStates, deleting []string) string {
	requested := make([]string, 0, len(deleting))
	stuck := make([]string, 0, len(deleting))

	for _, n := range deleting {
		cd, ok := observed[ResourceName(n)]
		if !ok {
			continue
		}

		if cd.Resource.GetDeletionTimestamp() != nil {
			stuck = append(stuck, n)
			continue
		}

		requested = append(requested, n)
	}

	slices.Sort(requested)
	slices.Sort(stuck)

	switch {
	case len(stuck) == 0:
		return fmt.Sprintf("Deleting %d composed resource(s) in dependency order: %s. %d remaining.",
			len(requested), strings.Join(requested, ", "), len(observed))

	case len(requested) == 0:
		// Everything this wave can delete has already been asked and is still
		// here. Nothing else can start until it goes, so teardown is not
		// progressing and may need someone to look at it.
		return fmt.Sprintf("Waiting for %d composed resource(s) already asked to delete: %s. %d remaining; teardown cannot continue until they are gone, and may require manual intervention.",
			len(stuck), strings.Join(stuck, ", "), len(observed))

	default:
		return fmt.Sprintf("Deleting %d composed resource(s) in dependency order: %s. Still waiting on: %s. %d remaining.",
			len(requested), strings.Join(requested, ", "), strings.Join(stuck, ", "), len(observed))
	}
}

// teardownBlockedMessage describes a teardown that cannot proceed. It names the
// deadlocked resources first, since those are what someone has to act on.
func teardownBlockedMessage(observed ComposedResourceStates, d ordering.Decisions) string {
	stuck := make([]string, 0, len(observed))

	for name := range observed {
		b, ok := d.Blocked[string(name)]
		if !ok {
			continue
		}

		reason := b.Reason
		if b.Deadlocked {
			reason = "deadlocked: " + reason
		}

		stuck = append(stuck, fmt.Sprintf("%s (%s)", name, reason))
	}

	slices.Sort(stuck)

	return fmt.Sprintf("Cannot delete %d remaining composed resource(s) in dependency order; manual intervention is required: %s",
		len(observed), strings.Join(stuck, "; "))
}
