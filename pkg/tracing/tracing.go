/*
Copyright 2026 Google LLC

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

// Package tracing sends OpenTelemetry traces of a build to an OTLP
// endpoint. It is off unless an endpoint is set with the standard
// OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT
// environment variables, so that a build that does not ask for traces pays
// nothing for them.
package tracing

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/suhdev/kaniko/pkg/version"
)

// TracerName is the instrumentation scope of kaniko's spans.
const TracerName = "github.com/suhdev/kaniko"

// tracer is the tracer that Start uses: a no-op one until Init sets up an
// exporter.
var tracer trace.Tracer = noop.NewTracerProvider().Tracer(TracerName)

// Enabled reports whether an OTLP endpoint is configured in env.
func Enabled(env func(string) string) bool {
	if strings.EqualFold(env("OTEL_SDK_DISABLED"), "true") {
		return false
	}
	if strings.EqualFold(env("OTEL_TRACES_EXPORTER"), "none") {
		return false
	}
	return env("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || env("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// Init sets up the OTLP exporter when the environment configures one, and
// returns a function that flushes and stops it. The protocol is taken from
// OTEL_EXPORTER_OTLP_TRACES_PROTOCOL or OTEL_EXPORTER_OTLP_PROTOCOL:
// http/protobuf (the default) or grpc. Every other OTEL_EXPORTER_OTLP_*
// variable (headers, certificates, timeout, insecure) is read by the
// exporter itself.
func Init(ctx context.Context) (shutdown func(context.Context) error, err error) {
	noopShutdown := func(context.Context) error { return nil }
	if !Enabled(os.Getenv) {
		return noopShutdown, nil
	}
	protocol := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if protocol == "" {
		protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	var exporter sdktrace.SpanExporter
	switch protocol {
	case "", "http/protobuf":
		exporter, err = otlptracehttp.New(ctx)
	case "grpc":
		exporter, err = otlptracegrpc.New(ctx)
	default:
		return noopShutdown, fmt.Errorf("unsupported OTLP protocol %q: want http/protobuf or grpc", protocol)
	}
	if err != nil {
		return noopShutdown, fmt.Errorf("creating the OTLP trace exporter: %w", err)
	}
	res, err := resource.Merge(
		resource.NewSchemaless(
			semconv.ServiceName("kaniko"),
			semconv.ServiceVersion(version.Version()),
		),
		// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES win over the defaults.
		resource.Environment(),
	)
	if err != nil {
		return noopShutdown, fmt.Errorf("building the trace resource: %w", err)
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	tracer = provider.Tracer(TracerName, trace.WithInstrumentationVersion(version.Version()))
	logrus.Debug("Sending OpenTelemetry traces to the configured OTLP endpoint")
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return provider.Shutdown(ctx)
	}, nil
}

// ParentFromEnv returns ctx carrying the remote span named by the
// TRACEPARENT (and TRACESTATE) environment variables, which CI systems
// use to link a step to the pipeline's trace. ctx is returned as is when
// they are not set.
func ParentFromEnv(ctx context.Context, env func(string) string) context.Context {
	carrier := propagation.MapCarrier{}
	if v := env("TRACEPARENT"); v != "" {
		carrier["traceparent"] = v
	}
	if v := env("TRACESTATE"); v != "" {
		carrier["tracestate"] = v
	}
	if len(carrier) == 0 {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, carrier)
}

// Start starts a span named name, a child of the span in ctx.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// End records err on span, if there is one, and ends it.
func End(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// SetTracerForTesting makes Start use t, and returns a function that puts
// back the tracer that was in use.
func SetTracerForTesting(t trace.Tracer) func() {
	old := tracer
	tracer = t
	return func() { tracer = old }
}
