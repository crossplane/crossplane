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
	"fmt"
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apiserver/pkg/endpoints/request"
)

type kubernetesRoundTripper struct {
	rt         http.RoundTripper
	resolver   request.RequestInfoFactory
	propagator propagation.TextMapPropagator
}

// NewKubernetesRoundTripper traces API requests and injects traceparent for APIServerTracing correlation.
func NewKubernetesRoundTripper(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}

	return &kubernetesRoundTripper{
		rt: rt,
		resolver: request.RequestInfoFactory{
			APIPrefixes:          sets.NewString("api", "apis"),
			GrouplessAPIPrefixes: sets.NewString("api"),
		},
		propagator: propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
			propagation.Baggage{},
		),
	}
}

func (k *kubernetesRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	info, err := k.resolver.NewRequestInfo(req)
	if err != nil {
		return k.rt.RoundTrip(req)
	}

	if info.Verb == "watch" {
		return k.rt.RoundTrip(req)
	}

	target := info.Resource
	switch {
	case target == "":
		target = info.Path
	case info.Subresource != "":
		target = fmt.Sprintf("%s/%s", info.Resource, info.Subresource)
	}

	ctx, span := otel.Tracer(TracerName).Start(
		req.Context(),
		fmt.Sprintf("k8s.%s %s", info.Verb, target),
		trace.WithSpanKind(trace.SpanKindClient),
	)
	defer span.End()

	if span.IsRecording() {
		attrs := make([]attribute.KeyValue, 0, 9)
		attrs = append(attrs, attribute.String("k8s.verb", info.Verb))

		if info.IsResourceRequest {
			attrs = append(attrs, attribute.String("k8s.api_group", info.APIGroup))
		}
		if info.APIVersion != "" {
			attrs = append(attrs, attribute.String("k8s.api_version", info.APIVersion))
		}
		if info.Resource != "" {
			attrs = append(attrs, attribute.String("k8s.resource", info.Resource))
		}
		if info.Subresource != "" {
			attrs = append(attrs, attribute.String("k8s.subresource", info.Subresource))
		}
		if info.Namespace != "" {
			attrs = append(attrs, attribute.String("k8s.namespace.name", info.Namespace))
		}
		if info.Name != "" {
			attrs = append(attrs, attribute.String("k8s.object.name", info.Name))
		}

		if req.URL.RawQuery != "" {
			q := req.URL.Query()
			if dryRun := q.Get("dryRun"); dryRun != "" && dryRun != "false" {
				attrs = append(attrs, attribute.Bool("k8s.dry_run", true))
			}
			if fm := q.Get("fieldManager"); fm != "" {
				attrs = append(attrs, attribute.String("k8s.field_manager", fm))
			}
		}

		span.SetAttributes(attrs...)
	}

	cloned := req.Clone(ctx)
	k.propagator.Inject(ctx, propagation.HeaderCarrier(cloned.Header))

	resp, err := k.rt.RoundTrip(cloned)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())

		return nil, err
	}

	if span.IsRecording() {
		span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	}

	switch {
	case resp.StatusCode == http.StatusNotFound:
		if span.IsRecording() {
			span.SetAttributes(attribute.Bool("k8s.not_found", true))
		}
	case resp.StatusCode == http.StatusConflict:
		if span.IsRecording() {
			span.SetAttributes(attribute.Bool("k8s.conflict", true))
		}
	case resp.StatusCode >= http.StatusBadRequest:
		span.SetStatus(codes.Error, http.StatusText(resp.StatusCode))
	}

	return resp, nil
}
