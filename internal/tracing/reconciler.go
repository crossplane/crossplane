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

package tracing

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
)

type tracedReconciler struct {
	controllerName string
	spanName       string
	wrapped        reconcile.Reconciler
}

// WrapReconciler starts a new root span for each Reconcile call.
func WrapReconciler(controllerName string, r reconcile.Reconciler) reconcile.Reconciler {
	return &tracedReconciler{
		controllerName: controllerName,
		spanName:       fmt.Sprintf("reconcile %s", controllerName),
		wrapped:        r,
	}
}

func (t *tracedReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ctx, span := otel.Tracer(TracerName).Start(ctx, t.spanName, trace.WithNewRoot())
	defer span.End()

	if span.IsRecording() {
		attrs := make([]attribute.KeyValue, 0, 3)
		attrs = append(attrs,
			attribute.String("k8s.controller.name", t.controllerName),
			attribute.String("k8s.object.name", req.Name),
		)
		if req.Namespace != "" {
			attrs = append(attrs, attribute.String("k8s.namespace.name", req.Namespace))
		}
		span.SetAttributes(attrs...)
	}

	res, err := t.wrapped.Reconcile(ctx, req)

	if span.IsRecording() {
		//nolint:staticcheck // Reconcilers (e.g. WithSilentRequeueOnConflict) still set Result.Requeue.
		requeue := res.Requeue || res.RequeueAfter > 0
		span.SetAttributes(
			attribute.Bool("crossplane.reconcile.requeue", requeue),
			attribute.Int64("crossplane.reconcile.requeue_after_ms", res.RequeueAfter.Milliseconds()),
		)
	}

	if err != nil {
		if kerrors.IsConflict(err) || kerrors.IsConflict(errors.Cause(err)) {
			if span.IsRecording() {
				span.SetAttributes(attribute.Bool("crossplane.reconcile.conflict", true))
			}
		} else {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
	}

	return res, err
}
