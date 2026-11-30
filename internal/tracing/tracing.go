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

// Package tracing provides OpenTelemetry instrumentation for Crossplane.
package tracing

import (
	"context"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/version"
)

// TracerName is the OpenTelemetry instrumentation scope name.
const TracerName = "crossplane"

// DefaultServiceName is the default service.name resource attribute.
const DefaultServiceName = "crossplane"

// Config configures OpenTelemetry distributed tracing for Crossplane.
type Config struct {
	// Endpoint is an OTLP gRPC collector address. When empty, OTEL_EXPORTER_OTLP_* env vars apply.
	Endpoint string

	// SamplingRatio is the root span sampling ratio in [0.0, 1.0].
	SamplingRatio float64

	ServiceName    string
	ServiceVersion string
	Namespace      string
}

// Setup sets the global TracerProvider and propagator and returns its shutdown function.
func Setup(ctx context.Context, cfg Config) (func(context.Context) error, error) {
	opts := exporterOptions(cfg.Endpoint)

	exp, err := otlptracegrpc.New(ctx, opts...)
	if err != nil {
		return nil, errors.Wrap(err, "cannot create OTLP gRPC trace exporter")
	}

	svcName := cfg.ServiceName
	if svcName == "" {
		svcName = DefaultServiceName
	}

	svcVersion := cfg.ServiceVersion
	if svcVersion == "" {
		svcVersion = version.New().GetVersionString()
	}

	attrs := make([]attribute.KeyValue, 0, 3)
	attrs = append(attrs,
		attribute.String("service.name", svcName),
		attribute.String("service.version", svcVersion),
	)
	if cfg.Namespace != "" {
		attrs = append(attrs, attribute.String("k8s.namespace.name", cfg.Namespace))
	}

	res, err := sdkresource.New(ctx,
		sdkresource.WithAttributes(attrs...),
		sdkresource.WithTelemetrySDK(),
		sdkresource.WithFromEnv(),
	)
	if err != nil {
		return nil, errors.Wrap(err, "cannot build OpenTelemetry resource")
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SamplingRatio))),
	)

	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return tp.Shutdown, nil
}

func exporterOptions(endpoint string) []otlptracegrpc.Option {
	if endpoint == "" {
		return nil
	}

	// Defer to OTEL_EXPORTER_OTLP_TRACES_ENDPOINT when set alongside OTEL_EXPORTER_OTLP_ENDPOINT.
	if os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" && endpoint == os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") {
		return nil
	}

	if strings.Contains(endpoint, "://") {
		return []otlptracegrpc.Option{otlptracegrpc.WithEndpointURL(endpoint)}
	}

	opts := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(endpoint)}
	if !explicitlySecureEnv() {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}

	return opts
}

func explicitlySecureEnv() bool {
	if v, ok := os.LookupEnv("OTEL_EXPORTER_OTLP_TRACES_INSECURE"); ok {
		return strings.EqualFold(v, "false")
	}

	if v, ok := os.LookupEnv("OTEL_EXPORTER_OTLP_INSECURE"); ok {
		return strings.EqualFold(v, "false")
	}

	return false
}
