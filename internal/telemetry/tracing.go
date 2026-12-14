package telemetry

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// StartTracing configures the process once, before accepting requests. The
// bounded batch processor drops spans on overflow instead of blocking chat.
func StartTracing(ctx context.Context) (func(), error) {
	exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithTimeout(3*time.Second))
	if err != nil {
		return nil, err
	}
	tp := sdk.NewTracerProvider(
		sdk.WithResource(resource.NewSchemaless(attribute.String("service.name", "infergate"))),
		sdk.WithBatcher(exporter, sdk.WithBatchTimeout(time.Second)),
	)
	otel.SetTracerProvider(tp)
	// Exporter errors may contain untrusted text or collector configuration.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) { slog.Warn("trace export failed") }))
	return func() {
		drain, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if tp.Shutdown(drain) != nil {
			slog.Warn("trace shutdown failed")
		}
	}, nil
}

// Propagate only trace context. Never copy baggage, credentials or request data.
func Server(ctx context.Context, h http.Header) (context.Context, trace.Span) {
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": h.Get("traceparent")})
	return otel.Tracer("infergate").Start(ctx, "POST /v1/chat/completions", trace.WithSpanKind(trace.SpanKindServer))
}

func Start(ctx context.Context, name string) (context.Context, trace.Span) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx, trace.SpanFromContext(ctx)
	}
	return otel.Tracer("infergate").Start(ctx, name)
}

func End(span trace.Span, failed bool) {
	if failed {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}
