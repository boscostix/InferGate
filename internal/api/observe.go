package api

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// observation is confined to the request goroutine, including stream callbacks.
type observation struct {
	http.ResponseWriter
	started              time.Time
	status               int
	strategy, provider   string
	attempts             int
	upstream, firstToken time.Duration
	partial              bool
	input, output        int64
	known                bool
}

func (o *observation) Unwrap() http.ResponseWriter { return o.ResponseWriter }
func (o *observation) WriteHeader(code int) {
	if o.status == 0 {
		o.status = code
	}
	o.ResponseWriter.WriteHeader(code)
}

type observationKey struct{}

func observationFor(ctx context.Context) *observation {
	o, _ := ctx.Value(observationKey{}).(*observation)
	return o
}

func (c *Chat) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o := &observation{ResponseWriter: w, started: time.Now(), strategy: c.strategy}
		w.Header().Set("X-Request-ID", rand.Text())
		ctx := context.WithValue(r.Context(), observationKey{}, o)
		var server trace.Span
		if c.tracing {
			ctx, server = telemetry.Server(ctx, r.Header)
		}
		next.ServeHTTP(o, r.WithContext(ctx))
		elapsed := time.Since(o.started)
		if o.status == 0 {
			o.status = 200
		}
		status := strconv.Itoa(o.status)
		if o.partial {
			status = "partial"
		}
		if ctx.Err() != nil {
			status = "canceled"
		}
		c.metrics.Requests.WithLabelValues(status, o.strategy).Inc()
		c.metrics.Duration.Observe(elapsed.Seconds())
		c.metrics.Overhead.Observe(max(0, elapsed-o.upstream).Seconds())
		fields := []any{"event", "request_completed", "request_id", w.Header().Get("X-Request-ID"), "status", status, "routing_strategy", o.strategy, "provider", o.provider, "attempts", o.attempts, "latency_ms", elapsed.Milliseconds()}
		if o.firstToken > 0 {
			fields = append(fields, "time_to_first_token_ms", o.firstToken.Milliseconds())
		}
		if o.known {
			fields = append(fields, "input_tokens", o.input, "output_tokens", o.output)
		}
		if server != nil {
			server.SetAttributes(attribute.Int("http.response.status_code", o.status), attribute.String("infergate.strategy", o.strategy))
			fields = append(fields, "trace_id", server.SpanContext().TraceID().String())
			telemetry.End(server, o.status >= 500 || o.partial)
		}
		slog.InfoContext(ctx, "request completed", fields...)
	})
}

func (c *Chat) beginAttempt(ctx context.Context, id string) {
	o := observationFor(ctx)
	if o == nil {
		return
	}
	o.provider = id
	o.attempts++
	if o.attempts > 1 {
		c.metrics.Failovers.WithLabelValues(id).Inc()
	}
	c.metrics.Attempts.WithLabelValues(id).Inc()
	c.metrics.Inflight.WithLabelValues(id).Inc()
}

func (c *Chat) endAttempt(ctx context.Context, started time.Time, usage provider.Usage, err error, downstream bool) {
	o := observationFor(ctx)
	if o == nil {
		return
	}
	duration := time.Since(started)
	o.upstream += duration
	c.metrics.ProviderLatency.WithLabelValues(o.provider).Observe(duration.Seconds())
	c.metrics.Inflight.WithLabelValues(o.provider).Dec()
	if total := reported(usage); total != nil {
		c.metrics.Tokens.WithLabelValues(o.provider).Add(float64(*total))
		if *total == usage.Prompt+usage.Completion {
			o.known = true
			o.input += int64(usage.Prompt)
			o.output += int64(usage.Completion)
		}
	}
	if err != nil && !downstream && !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
		c.metrics.Failures.WithLabelValues(o.provider, provider.Normalize(err).Type).Inc()
	}
}
