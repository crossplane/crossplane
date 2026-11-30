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
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
)

type roundTripperFn func(*http.Request) (*http.Response, error)

func (fn roundTripperFn) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func setupInMemoryTracer(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()

	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()

	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})

	return exp
}

func attrsToMap(attrs []attribute.KeyValue) map[string]any {
	out := make(map[string]any, len(attrs))
	for _, kv := range attrs {
		out[string(kv.Key)] = kv.Value.AsInterface()
	}

	return out
}

func TestNewKubernetesRoundTripper(t *testing.T) {
	errTransport := errors.New("connection refused")

	cases := map[string]struct {
		reason             string
		method             string
		url                string
		statusCode         int
		transportErr       error
		wantSpans          int
		wantSpanName       string
		wantStatus         codes.Code
		wantTraceparent    bool
		wantOriginalUntchd bool
		wantAttrs          map[string]any
	}{
		"GetNamespacedResource": {
			reason:             "A standard namespaced GET should record k8s.* attributes, status code, and inject traceparent on a cloned request.",
			method:             http.MethodGet,
			url:                "https://10.96.0.1:443/apis/example.org/v1alpha1/namespaces/team-a/xclusters/prod-db",
			statusCode:         http.StatusOK,
			wantSpans:          1,
			wantSpanName:       "k8s.get xclusters",
			wantStatus:         codes.Unset,
			wantTraceparent:    true,
			wantOriginalUntchd: true,
			wantAttrs: map[string]any{
				"k8s.verb":                  "get",
				"k8s.api_group":             "example.org",
				"k8s.api_version":           "v1alpha1",
				"k8s.resource":              "xclusters",
				"k8s.namespace.name":        "team-a",
				"k8s.object.name":           "prod-db",
				"http.response.status_code": int64(http.StatusOK),
			},
		},
		"SSAPatchDryRunWithFieldManager": {
			reason:             "An SSA PATCH with dryRun=All and fieldManager should capture k8s.dry_run and k8s.field_manager.",
			method:             http.MethodPatch,
			url:                "https://10.96.0.1:443/apis/apiextensions.k8s.io/v1/customresourcedefinitions/buckets.s3.aws.upbound.io?dryRun=All&fieldManager=apiextensions.crossplane.io%2Fcomposed&force=true",
			statusCode:         http.StatusOK,
			wantSpans:          1,
			wantSpanName:       "k8s.patch customresourcedefinitions",
			wantStatus:         codes.Unset,
			wantTraceparent:    true,
			wantOriginalUntchd: true,
			wantAttrs: map[string]any{
				"k8s.verb":                  "patch",
				"k8s.api_group":             "apiextensions.k8s.io",
				"k8s.api_version":           "v1",
				"k8s.resource":              "customresourcedefinitions",
				"k8s.object.name":           "buckets.s3.aws.upbound.io",
				"k8s.dry_run":               true,
				"k8s.field_manager":         "apiextensions.crossplane.io/composed",
				"http.response.status_code": int64(http.StatusOK),
			},
		},
		"SubresourceStatusPatch": {
			reason:             "Subresource requests should include k8s.subresource and include the subresource in the span name.",
			method:             http.MethodPatch,
			url:                "https://10.96.0.1:443/apis/example.org/v1/namespaces/default/xclusters/my-xr/status?fieldManager=apiextensions.crossplane.io%2Fcomposite",
			statusCode:         http.StatusOK,
			wantSpans:          1,
			wantSpanName:       "k8s.patch xclusters/status",
			wantStatus:         codes.Unset,
			wantTraceparent:    true,
			wantOriginalUntchd: true,
			wantAttrs: map[string]any{
				"k8s.verb":                  "patch",
				"k8s.api_group":             "example.org",
				"k8s.api_version":           "v1",
				"k8s.resource":              "xclusters",
				"k8s.subresource":           "status",
				"k8s.namespace.name":        "default",
				"k8s.object.name":           "my-xr",
				"k8s.field_manager":         "apiextensions.crossplane.io/composite",
				"http.response.status_code": int64(http.StatusOK),
			},
		},
		"WatchQueryParamSkipped": {
			reason:             "Watch streams (?watch=true) must be bypassed without creating a span or injecting traceparent.",
			method:             http.MethodGet,
			url:                "https://10.96.0.1:443/api/v1/namespaces/crossplane-system/secrets?resourceVersion=100&watch=true",
			statusCode:         http.StatusOK,
			wantSpans:          0,
			wantTraceparent:    false,
			wantOriginalUntchd: true,
		},
		"NotFoundSetsAttributeNotError": {
			reason:             "HTTP 404 NotFound should set k8s.not_found=true without marking the span as an error.",
			method:             http.MethodGet,
			url:                "https://10.96.0.1:443/api/v1/namespaces/default/secrets/conn-secret",
			statusCode:         http.StatusNotFound,
			wantSpans:          1,
			wantSpanName:       "k8s.get secrets",
			wantStatus:         codes.Unset,
			wantTraceparent:    true,
			wantOriginalUntchd: true,
			wantAttrs: map[string]any{
				"k8s.verb":                  "get",
				"k8s.api_group":             "",
				"k8s.api_version":           "v1",
				"k8s.resource":              "secrets",
				"k8s.namespace.name":        "default",
				"k8s.object.name":           "conn-secret",
				"http.response.status_code": int64(http.StatusNotFound),
				"k8s.not_found":             true,
			},
		},
		"ConflictSetsAttributeNotError": {
			reason:             "HTTP 409 Conflict should set k8s.conflict=true without marking the span as an error.",
			method:             http.MethodPut,
			url:                "https://10.96.0.1:443/apis/pkg.crossplane.io/v1/providerrevisions/provider-aws-123",
			statusCode:         http.StatusConflict,
			wantSpans:          1,
			wantSpanName:       "k8s.update providerrevisions",
			wantStatus:         codes.Unset,
			wantTraceparent:    true,
			wantOriginalUntchd: true,
			wantAttrs: map[string]any{
				"k8s.verb":                  "update",
				"k8s.api_group":             "pkg.crossplane.io",
				"k8s.api_version":           "v1",
				"k8s.resource":              "providerrevisions",
				"k8s.object.name":           "provider-aws-123",
				"http.response.status_code": int64(http.StatusConflict),
				"k8s.conflict":              true,
			},
		},
		"InternalServerErrorMarksSpanError": {
			reason:             "HTTP 500 should mark the span status as Error.",
			method:             http.MethodPost,
			url:                "https://10.96.0.1:443/api/v1/namespaces/default/configmaps",
			statusCode:         http.StatusInternalServerError,
			wantSpans:          1,
			wantSpanName:       "k8s.create configmaps",
			wantStatus:         codes.Error,
			wantTraceparent:    true,
			wantOriginalUntchd: true,
			wantAttrs: map[string]any{
				"k8s.verb":                  "create",
				"k8s.api_group":             "",
				"k8s.api_version":           "v1",
				"k8s.resource":              "configmaps",
				"k8s.namespace.name":        "default",
				"http.response.status_code": int64(http.StatusInternalServerError),
			},
		},
		"TransportErrorMarksSpanError": {
			reason:             "Network/transport errors should record the error on the span and mark status Error.",
			method:             http.MethodGet,
			url:                "https://10.96.0.1:443/api/v1/namespaces",
			transportErr:       errTransport,
			wantSpans:          1,
			wantSpanName:       "k8s.list namespaces",
			wantStatus:         codes.Error,
			wantTraceparent:    true,
			wantOriginalUntchd: true,
			wantAttrs: map[string]any{
				"k8s.verb":        "list",
				"k8s.api_group":   "",
				"k8s.api_version": "v1",
				"k8s.resource":    "namespaces",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			exp := setupInMemoryTracer(t)

			var gotTraceparent string
			rt := NewKubernetesRoundTripper(roundTripperFn(func(r *http.Request) (*http.Response, error) {
				gotTraceparent = r.Header.Get("Traceparent")
				if tc.transportErr != nil {
					return nil, tc.transportErr
				}

				return &http.Response{
					StatusCode: tc.statusCode,
					Body:       io.NopCloser(strings.NewReader("{}")),
				}, nil
			}))

			req, err := http.NewRequestWithContext(context.Background(), tc.method, tc.url, nil)
			if err != nil {
				t.Fatalf("NewRequestWithContext: %v", err)
			}

			resp, err := rt.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if tc.transportErr == nil && err != nil {
				t.Fatalf("\n%s\nRoundTrip(...): unexpected error: %v", tc.reason, err)
			}

			if tc.wantOriginalUntchd && req.Header.Get("Traceparent") != "" {
				t.Errorf("\n%s\noriginal request Header was mutated with Traceparent=%q", tc.reason, req.Header.Get("Traceparent"))
			}

			if tc.wantTraceparent && !strings.HasPrefix(gotTraceparent, "00-") {
				t.Errorf("\n%s\nwant W3C traceparent header starting with '00-', got %q", tc.reason, gotTraceparent)
			}
			if !tc.wantTraceparent && gotTraceparent != "" {
				t.Errorf("\n%s\nwant no traceparent header, got %q", tc.reason, gotTraceparent)
			}

			spans := exp.GetSpans()
			if len(spans) != tc.wantSpans {
				t.Fatalf("\n%s\nlen(spans): want %d, got %d", tc.reason, tc.wantSpans, len(spans))
			}

			if tc.wantSpans == 0 {
				return
			}

			span := spans[0]
			if diff := cmp.Diff(tc.wantSpanName, span.Name); diff != "" {
				t.Errorf("\n%s\nspan.Name: -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.wantStatus, span.Status.Code); diff != "" {
				t.Errorf("\n%s\nspan.Status.Code: -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.wantAttrs, attrsToMap(span.Attributes)); diff != "" {
				t.Errorf("\n%s\nspan.Attributes: -want, +got:\n%s", tc.reason, diff)
			}

			if tc.wantTraceparent {
				parts := strings.Split(gotTraceparent, "-")
				if len(parts) != 4 {
					t.Fatalf("malformed traceparent %q", gotTraceparent)
				}
				if diff := cmp.Diff(span.SpanContext.TraceID().String(), parts[1]); diff != "" {
					t.Errorf("traceparent trace-id: -want, +got:\n%s", diff)
				}
				if diff := cmp.Diff(span.SpanContext.SpanID().String(), parts[2]); diff != "" {
					t.Errorf("traceparent span-id: -want, +got:\n%s", diff)
				}
			}
		})
	}
}

func TestWrapReconciler(t *testing.T) {
	errBoom := errors.New("boom")
	errConflict := kerrors.NewConflict(schema.GroupResource{Group: "example.org", Resource: "xclusters"}, "my-xr", errors.New("the object has been modified"))

	cases := map[string]struct {
		reason       string
		controller   string
		req          reconcile.Request
		inner        reconcile.Func
		wantSpanName string
		wantStatus   codes.Code
		wantEvents   int
		wantAttrs    map[string]any
	}{
		"SuccessWithRequeueAfter": {
			reason:     "Successful reconcile with RequeueAfter should record controller/object/namespace and requeue attributes.",
			controller: "composite/xclusters.example.org",
			req: reconcile.Request{
				NamespacedName: types.NamespacedName{Namespace: "team-a", Name: "my-xr"},
			},
			inner: func(_ context.Context, _ reconcile.Request) (reconcile.Result, error) {
				return reconcile.Result{RequeueAfter: 30 * time.Second}, nil
			},
			wantSpanName: "reconcile composite/xclusters.example.org",
			wantStatus:   codes.Unset,
			wantEvents:   0,
			wantAttrs: map[string]any{
				"k8s.controller.name":                   "composite/xclusters.example.org",
				"k8s.namespace.name":                    "team-a",
				"k8s.object.name":                       "my-xr",
				"crossplane.reconcile.requeue":          true,
				"crossplane.reconcile.requeue_after_ms": int64(30000),
			},
		},
		"ConflictSetsAttributeWithoutError": {
			reason:     "Kubernetes 409 Conflict errors (including crossplane-runtime wrapped conflicts) should set crossplane.reconcile.conflict=true and leave status Unset.",
			controller: "packages/providerrevision.pkg.crossplane.io",
			req: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: "provider-aws-123"},
			},
			inner: func(_ context.Context, _ reconcile.Request) (reconcile.Result, error) {
				return reconcile.Result{}, errors.Wrap(errConflict, "cannot update status")
			},
			wantSpanName: "reconcile packages/providerrevision.pkg.crossplane.io",
			wantStatus:   codes.Unset,
			wantEvents:   0,
			wantAttrs: map[string]any{
				"k8s.controller.name":                   "packages/providerrevision.pkg.crossplane.io",
				"k8s.object.name":                       "provider-aws-123",
				"crossplane.reconcile.requeue":          false,
				"crossplane.reconcile.requeue_after_ms": int64(0),
				"crossplane.reconcile.conflict":         true,
			},
		},
		"RealErrorRecordsExceptionAndSetsErrorStatus": {
			reason:     "Non-conflict errors should record an exception event and mark the span status as Error.",
			controller: "claim/clusters.example.org",
			req: reconcile.Request{
				NamespacedName: types.NamespacedName{Namespace: "default", Name: "app-cluster"},
			},
			inner: func(_ context.Context, _ reconcile.Request) (reconcile.Result, error) {
				return reconcile.Result{}, errBoom
			},
			wantSpanName: "reconcile claim/clusters.example.org",
			wantStatus:   codes.Error,
			wantEvents:   1,
			wantAttrs: map[string]any{
				"k8s.controller.name":                   "claim/clusters.example.org",
				"k8s.namespace.name":                    "default",
				"k8s.object.name":                       "app-cluster",
				"crossplane.reconcile.requeue":          false,
				"crossplane.reconcile.requeue_after_ms": int64(0),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			exp := setupInMemoryTracer(t)

			ambientCtx, ambientSpan := otel.Tracer(TracerName).Start(context.Background(), "ambient-parent")
			ambientTraceID := ambientSpan.SpanContext().TraceID()

			r := WrapReconciler(tc.controller, tc.inner)
			_, _ = r.Reconcile(ambientCtx, tc.req)
			ambientSpan.End()

			spans := exp.GetSpans()
			if len(spans) != 2 {
				t.Fatalf("\n%s\nlen(spans): want 2, got %d", tc.reason, len(spans))
			}

			recSpan := spans[0]
			if diff := cmp.Diff(tc.wantSpanName, recSpan.Name); diff != "" {
				t.Errorf("\n%s\nspan.Name: -want, +got:\n%s", tc.reason, diff)
			}
			if recSpan.Parent.IsValid() {
				t.Errorf("\n%s\nwant root span with invalid Parent, got Parent=%v", tc.reason, recSpan.Parent)
			}
			if recSpan.SpanContext.TraceID() == ambientTraceID {
				t.Errorf("\n%s\nwant new root TraceID distinct from ambient %s", tc.reason, ambientTraceID)
			}
			if diff := cmp.Diff(tc.wantStatus, recSpan.Status.Code); diff != "" {
				t.Errorf("\n%s\nspan.Status.Code: -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.wantEvents, len(recSpan.Events)); diff != "" {
				t.Errorf("\n%s\nlen(span.Events): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.wantAttrs, attrsToMap(recSpan.Attributes)); diff != "" {
				t.Errorf("\n%s\nspan.Attributes: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSetup(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})

	shutdown, err := Setup(context.Background(), Config{
		Endpoint:       "http://127.0.0.1:4317",
		SamplingRatio:  1.0,
		ServiceVersion: "v2.5.0-test",
		Namespace:      "crossplane-system",
	})
	if err != nil {
		t.Fatalf("Setup(...): unexpected error: %v", err)
	}

	ctx, span := otel.Tracer(TracerName).Start(context.Background(), "test-span")
	if !span.SpanContext().IsValid() {
		t.Error("expected valid SpanContext after Setup with SamplingRatio=1.0")
	}

	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	if carrier.Get("traceparent") == "" {
		t.Error("expected global propagator to inject W3C traceparent")
	}
	span.End()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = shutdown(shutdownCtx)
}

func TestNoopTracerDoesNotRecord(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(noop.NewTracerProvider())
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
	})

	_, span := otel.Tracer(TracerName).Start(context.Background(), "composite.Observe")
	defer span.End()

	if span.IsRecording() {
		t.Error("expected noop span IsRecording() to be false")
	}
	if span.SpanContext().IsValid() {
		t.Error("expected noop span SpanContext().IsValid() to be false")
	}
}

func BenchmarkNoopTracer(b *testing.B) {
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(noop.NewTracerProvider())
	b.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
	})

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, span := otel.Tracer(TracerName).Start(ctx, "composite.Observe")
		if span.IsRecording() {
			span.SetAttributes(attribute.Int("composed.observed", 3))
		}
		span.End()
	}
}
