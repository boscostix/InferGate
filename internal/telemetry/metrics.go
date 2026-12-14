// Package telemetry exposes bounded operational metrics and opt-in request traces.
package telemetry

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Each gateway owns a registry. No client-supplied strings become labels.
type Metrics struct {
	Handler                                               http.Handler
	Requests, Attempts, Failures, Failovers, Tokens       *prometheus.CounterVec
	Duration, FirstToken, Overhead                        prometheus.Histogram
	ProviderLatency                                       *prometheus.HistogramVec
	Inflight                                              *prometheus.GaugeVec
	ActiveStreams                                         prometheus.Gauge
	Rejected, CacheHits, CacheMisses, PersistenceFailures prometheus.Counter
}

var seconds = []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300}

func counter(name, help string) prometheus.Counter {
	return prometheus.NewCounter(prometheus.CounterOpts{Namespace: "infergate", Name: name, Help: help})
}
func byProvider(name, help string) *prometheus.CounterVec {
	return prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: "infergate", Name: name, Help: help}, []string{"provider"})
}
func histogram(name, help string) prometheus.Histogram {
	return prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: "infergate", Name: name, Help: help, Buckets: seconds})
}

func New(providers []string, strategy string, breaker func(string) int) *Metrics {
	r := prometheus.NewRegistry()
	m := &Metrics{
		Requests:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "infergate_requests_total", Help: "Completed chat calls by HTTP status or stream outcome."}, []string{"status", "strategy"}),
		Duration:            histogram("request_duration_seconds", "End-to-end chat duration including authentication and retries."),
		FirstToken:          histogram("time_to_first_token_seconds", "Time to first streamed content per chat request."),
		Overhead:            histogram("gateway_overhead_seconds", "Chat duration outside provider calls."),
		Attempts:            byProvider("provider_attempts_total", "Started upstream inference attempts."),
		ProviderLatency:     prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "infergate_provider_latency_seconds", Help: "Duration of an upstream call including stream forwarding.", Buckets: seconds}, []string{"provider"}),
		Inflight:            prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "infergate_provider_inflight_requests", Help: "Current upstream inference calls."}, []string{"provider"}),
		Failures:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "infergate_provider_failures_total", Help: "Failed upstream calls excluding client disconnects and downstream writes."}, []string{"provider", "category"}),
		Failovers:           byProvider("provider_failovers_total", "Retry attempts sent to a different provider, by destination."),
		Rejected:            counter("rate_limit_rejections_total", "Local RPM or TPM quota denials."),
		Tokens:              byProvider("tokens_consumed_total", "Reported tokens from upstream attempts, excluding cache hits and unknown usage."),
		ActiveStreams:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "infergate_active_streams", Help: "Streaming requests holding gateway capacity."}),
		CacheHits:           counter("cache_hits_total", "Exact cache responses served."),
		CacheMisses:         counter("cache_misses_total", "Eligible lookups without a usable response."),
		PersistenceFailures: counter("usage_persistence_failures_total", "Failed PostgreSQL usage writes."),
	}
	r.MustRegister(m.Requests, m.Duration, m.FirstToken, m.Overhead, m.Attempts, m.ProviderLatency, m.Inflight, m.Failures, m.Failovers, m.Rejected, m.Tokens, m.ActiveStreams, m.CacheHits, m.CacheMisses, m.PersistenceFailures, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m.Requests.WithLabelValues("200", strategy)
	for _, id := range providers {
		m.Attempts.WithLabelValues(id)
		m.ProviderLatency.WithLabelValues(id)
		m.Inflight.WithLabelValues(id)
		m.Failovers.WithLabelValues(id)
		m.Tokens.WithLabelValues(id)
		m.Failures.WithLabelValues(id, "server_error")
		r.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "infergate_circuit_breaker_state", Help: "Circuit state: 0 closed, 1 open, 2 half-open.", ConstLabels: prometheus.Labels{"provider": id}}, func() float64 { return float64(breaker(id)) }))
	}
	m.Handler = promhttp.HandlerFor(r, promhttp.HandlerOpts{MaxRequestsInFlight: 4})
	return m
}
