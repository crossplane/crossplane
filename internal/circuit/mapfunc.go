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

package circuit

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// A Verdict is what an Exemption decides about one event.
type Verdict struct {
	// Exempt events reach the target whatever the breaker's state, and aren't
	// charged.
	Exempt bool

	// WakeAfter asks, for an event that isn't exempt, that the target be woken
	// this long from now if the breaker drops the event. It's how an
	// exemption meters a source without losing what the source said: an
	// event held back now is delivered as a later wake-up instead, which reads
	// whatever the source has become by then. Only an event handler built by
	// NewEventHandler can schedule a wake-up; a map function can't, and treats
	// it as no exemption.
	WakeAfter time.Duration
}

// An Exemption decides whether an event from obj must reach target whatever
// the breaker's state.
type Exemption func(ctx context.Context, obj client.Object, target types.NamespacedName) Verdict

// A MapFuncOption configures a map function built by NewMapFunc, or an event
// handler built by NewEventHandler.
type MapFuncOption func(o *mapFuncOptions)

type mapFuncOptions struct {
	exempt Exemption
}

// WithExemption lets events the exemption matches through without charging
// them, the way deletion events already are. Use it for events that are the
// only thing that will ever wake the target, so dropping one would leave it
// waiting for the half-open probe.
func WithExemption(e Exemption) MapFuncOption {
	return func(o *mapFuncOptions) {
		o.exempt = e
	}
}

// A wake is a request the breaker dropped, to be delivered after a delay.
type wake struct {
	req   reconcile.Request
	after time.Duration
}

// A filter applies the breaker to the requests a map function returns.
type filter struct {
	wrapped handler.MapFunc
	breaker Breaker
	opts    mapFuncOptions
}

func newFilter(wrapped handler.MapFunc, b Breaker, o ...MapFuncOption) *filter {
	f := &filter{wrapped: wrapped, breaker: b}
	for _, fn := range o {
		fn(&f.opts)
	}

	return f
}

// requests returns the requests for obj the breaker lets through now, and the
// ones it dropped that an exemption asked to be delivered later.
func (f *filter) requests(ctx context.Context, obj client.Object) ([]reconcile.Request, []wake) {
	// Get the original requests
	requests := f.wrapped(ctx, obj)

	// Record events for each target resource
	source := EventSource{
		GVK:       obj.GetObjectKind().GroupVersionKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
	}

	// Filter out requests for resources with open circuit breakers
	keep := make([]reconcile.Request, 0, len(requests))

	var wakes []wake

	for _, req := range requests {
		// If object is marked for deletion, always allow the event through
		// without any circuit breaker interaction. This ensures deletion
		// events (which are MODIFIED events with deletionTimestamp set) can
		// reach the reconciler to remove finalizers. Unlike normal events,
		// deletion is a one-way operation - if we drop this event the
		// resource will be stuck until the next cache resync (default 1
		// hour), since no further updates will occur once deletionTimestamp
		// is set. We don't record these events in circuit breaker state or
		// metrics since they bypass circuit breaker logic entirely for
		// correctness, not as a circuit breaker decision.
		if obj.GetDeletionTimestamp() != nil {
			keep = append(keep, req)
			continue
		}

		// An exempt event is let through for the same reason: it is the
		// one that will wake the target, and dropping it leaves the target
		// waiting for the half-open probe. It isn't recorded either,
		// because recording an event charges it.
		var v Verdict
		if f.opts.exempt != nil {
			v = f.opts.exempt(ctx, obj, req.NamespacedName)
		}

		if v.Exempt {
			keep = append(keep, req)
			continue
		}

		// Get current state
		state := f.breaker.GetState(ctx, req.NamespacedName)

		// If breaker is closed, allow the request
		if !state.IsOpen {
			f.breaker.RecordEvent(ctx, req.NamespacedName, source, EventAllowed)
			keep = append(keep, req)
			continue
		}

		// Breaker is open - check if we should allow in half-open state
		if time.Now().After(state.NextAllowedAt) {
			f.breaker.RecordEvent(ctx, req.NamespacedName, source, EventHalfOpenAllowed)
			keep = append(keep, req)
			continue
		}

		// Otherwise filter out - fully open state
		f.breaker.RecordEvent(ctx, req.NamespacedName, source, EventDropped)

		if v.WakeAfter > 0 {
			wakes = append(wakes, wake{req: req, after: v.WakeAfter})
		}
	}

	return keep, wakes
}

// NewMapFunc wraps a handler.MapFunc with circuit breaker functionality.
// It records events for each target resource and filters out requests when the
// circuit breaker is open, allowing occasional requests through in half-open state.
func NewMapFunc(wrapped handler.MapFunc, b Breaker, o ...MapFuncOption) handler.MapFunc {
	f := newFilter(wrapped, b, o...)

	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		keep, _ := f.requests(ctx, obj)
		return keep
	}
}

// NewEventHandler returns an event handler that enqueues the requests wrapped
// returns, filtered by the breaker the way NewMapFunc filters them. Unlike a
// map function it has the queue, so a request the breaker drops that an
// exemption asked to have delivered later is added after that delay.
//
// It maps events the way handler.EnqueueRequestsFromMapFunc does, including
// both the old and the new object of an update.
func NewEventHandler(wrapped handler.MapFunc, b Breaker, o ...MapFuncOption) handler.EventHandler {
	return &eventHandler{filter: newFilter(wrapped, b, o...)}
}

type eventHandler struct {
	filter *filter
}

func (h *eventHandler) enqueue(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request], objs ...client.Object) {
	for _, obj := range objs {
		if obj == nil {
			continue
		}

		keep, wakes := h.filter.requests(ctx, obj)
		for _, req := range keep {
			q.Add(req)
		}

		// The queue keeps the earliest of several delays for the same
		// request, so a burst of held back events wakes the target once.
		for _, w := range wakes {
			q.AddAfter(w.req, w.after)
		}
	}
}

func (h *eventHandler) Create(ctx context.Context, e event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	h.enqueue(ctx, q, e.Object)
}

func (h *eventHandler) Update(ctx context.Context, e event.TypedUpdateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	h.enqueue(ctx, q, e.ObjectOld, e.ObjectNew)
}

func (h *eventHandler) Delete(ctx context.Context, e event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	h.enqueue(ctx, q, e.Object)
}

func (h *eventHandler) Generic(ctx context.Context, e event.TypedGenericEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	h.enqueue(ctx, q, e.Object)
}

// NewSelfDeleteResetMapFunc wraps a handler.MapFunc to reset circuit breaker
// state when the watched object is being deleted. This should only be used for
// self-watches where the watched object and the mapped target are the same
// resource (e.g. an XR watching itself via SelfMapFunc).
//
// When the watched object has a deletionTimestamp, this wrapper calls
// ResetTarget for each mapped request so that if a new resource is created with
// the same name it starts with fresh circuit breaker state instead of
// inheriting a potentially open circuit from the deleted resource.
//
// This wrapper does not filter requests — all requests from the wrapped
// function are always passed through.
func NewSelfDeleteResetMapFunc(wrapped handler.MapFunc, b Breaker) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		requests := wrapped(ctx, obj)

		if obj.GetDeletionTimestamp() != nil {
			for _, req := range requests {
				b.ResetTarget(ctx, req.NamespacedName)
			}
		}

		return requests
	}
}
