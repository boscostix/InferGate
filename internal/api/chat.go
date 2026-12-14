package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/boscostix/InferGate/internal/resilience"
	"github.com/boscostix/InferGate/internal/routing"
	"github.com/boscostix/InferGate/internal/telemetry"
	"github.com/boscostix/InferGate/internal/tenant"
	"github.com/go-chi/chi/v5"
)

type Chat struct {
	tracing         bool
	metrics         *telemetry.Metrics
	strategy        string
	exposeMetrics   bool
	platform        *platform
	session         *session
	limiter         *ratelimit.Limiter
	quotas          config.RateLimiting
	redisTimeout    time.Duration
	retries         resilience.RetryPolicy
	router          *routing.Router
	registry        *provider.Registry
	bodyLimit       int64
	tokenLimit      int
	timeout         time.Duration
	key             string
	created         int64
	writeTimeout    time.Duration
	queueTimeout    time.Duration
	slots, admitted chan struct{}
}

func NewChat(reg *provider.Registry, cfg config.Config, key string, limiter *ratelimit.Limiter) *Chat {
	router := cfg.Router()
	var ids []string
	for _, p := range cfg.Providers {
		if p.Enabled {
			ids = append(ids, p.ID)
		}
	}
	return &Chat{
		tracing: cfg.Telemetry.TracingEnabled,
		metrics: telemetry.New(ids, cfg.Routing.DefaultStrategy, router.CircuitState), strategy: cfg.Routing.DefaultStrategy, exposeMetrics: cfg.Telemetry.PrometheusEnabled,
		limiter: limiter, quotas: cfg.RateLimiting, redisTimeout: cfg.Redis.Timeout,
		retries: cfg.Resilience.RetryPolicy,
		router:  router, registry: reg, bodyLimit: cfg.Limits.Body, tokenLimit: cfg.Limits.Tokens,
		timeout: cfg.Server.RequestTimeout, key: key, created: time.Now().Unix(),
		writeTimeout: cfg.Server.WriteTimeout, queueTimeout: cfg.Server.QueueTimeout,
		slots:    make(chan struct{}, cfg.Server.MaxConcurrent),
		admitted: make(chan struct{}, cfg.Server.MaxConcurrent+cfg.Server.MaxQueue),
	}
}

func (c *Chat) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case c.slots <- struct{}{}:
		return nil
	default:
	}
	timer := time.NewTimer(c.queueTimeout)
	defer timer.Stop()
	select {
	case c.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return provider.Overloaded()
	}
}

func (c *Chat) routes() http.Handler {
	r := chi.NewRouter()
	r.With(c.authenticate).Get("/models", c.models)
	r.With(c.observe, c.authenticate).Post("/chat/completions", c.complete)
	return r
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	e := provider.Normalize(err)
	writeJSON(w, e.Status, map[string]any{"error": e})
}

func (c *Chat) models(w http.ResponseWriter, r *http.Request) {
	data := make([]map[string]any, 0)
	id, _ := r.Context().Value(principalKey{}).(tenant.Tenant)
	for _, name := range c.registry.Models() {
		if c.platform != nil && !slices.Contains(id.Models, name) {
			continue
		}
		data = append(data, map[string]any{"id": name, "object": "model", "created": c.created, "owned_by": "infergate"})
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

func (c *Chat) complete(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), c.timeout)
	defer cancel()
	// Bound active and waiting requests before reading. Decode before waiting
	// for an active slot so net/http can observe HTTP/1 client disconnects.
	select {
	case c.admitted <- struct{}{}:
		defer func() { <-c.admitted }()
	default:
		if r.ProtoMajor == 1 {
			w.Header().Set("Connection", "close")
		}
		writeError(w, provider.Overloaded())
		return
	}
	var req provider.Request
	if err := decodeRequest(http.MaxBytesReader(w, r.Body, c.bodyLimit), &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, provider.Invalid("request body exceeds the configured byte limit"))
			return
		}
		writeError(w, provider.Invalid("expected a single JSON object with supported chat fields"))
		return
	}
	if err := req.Validate(c.tokenLimit); err != nil {
		writeError(w, err)
		return
	}
	if req.MaxTokens == nil {
		limit := c.tokenLimit
		req.MaxTokens = &limit
	}
	id, _ := ctx.Value(principalKey{}).(tenant.Tenant)
	if c.platform != nil && !slices.Contains(id.Models, req.Model) {
		writeError(w, provider.Failure(403))
		return
	}
	targets, err := c.registry.Candidates(req.Model, provider.Capabilities{Chat: true, Streaming: req.Stream})
	if err != nil {
		writeError(w, err)
		return
	}
	if err := c.acquire(ctx); err != nil {
		writeError(w, err)
		return
	}
	defer func() { <-c.slots }()
	if req.Stream {
		c.metrics.ActiveStreams.Inc()
		defer c.metrics.ActiveStreams.Dec()
	}
	scoped := *c
	if !scoped.start(ctx, w, id, req.Model, started) {
		return
	}
	if scoped.session != nil {
		w.Header().Set(cacheHeader, "bypass")
		scoped.session.cacheAllowed = scoped.platform.cfg.Cache.Enabled && !req.Stream && cacheAllowed(r.Header)
	}
	defer scoped.finish(ctx, "failed")
	scoped.dispatch(ctx, w, req, targets)
}

// All attempts share one deadline and gateway slot. Each attempt releases
// its provider reservation before backoff, then rechecks live eligibility.
func (c *Chat) dispatch(ctx context.Context, w http.ResponseWriter, req provider.Request, targets []provider.Target) {
	var last error
	for attempt := 1; ; attempt++ {
		selection, span := telemetry.Start(ctx, "provider.selection")
		target, err := c.selectRoute(selection, req, targets)
		telemetry.End(span, err != nil)
		if err != nil {
			if last == nil {
				last = err
			}
			break
		}
		reservation, ok := c.reserve(ctx, w, req, attempt == 1)
		if !ok {
			target.Release()
			return
		}
		if c.cached(ctx, w, target, req, reservation) {
			return
		}
		committed, err := c.attempt(ctx, w, target, req, reservation)
		if err == nil || committed {
			return
		}

		// Do not send another billable attempt if accounting is unavailable.
		if c.session != nil && c.session.incomplete {
			serviceError(w)
			return
		}
		last = err
		failure := provider.Normalize(err)
		slog.Warn("inference attempt failed", "attempt", attempt, "provider", target.Name(), "type", failure.Type, "status", failure.Status)
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || !failure.Retryable(c.retries.RetryAmbiguous) {
			break
		}
		// Registry.Candidates returns a request-local slice. Never replay to
		// another model on the same failed provider.
		targets = slices.DeleteFunc(targets, func(t provider.Target) bool { return t.Provider.Name() == target.Name() })
		if len(targets) == 0 || !c.retries.Wait(ctx, attempt) {
			break
		}
	}
	if ctx.Err() != nil {
		last = ctx.Err()
	}
	writeError(w, last)
}

func (c *Chat) attempt(ctx context.Context, w http.ResponseWriter, target *routing.Route, req provider.Request, reservation *ratelimit.Reservation) (bool, error) {
	req.Model = target.Model()
	if req.Stream {
		return c.stream(ctx, w, target, req, reservation)
	}
	c.beginAttempt(ctx, target.Name())
	started := time.Now()
	execution, span := telemetry.Start(ctx, "provider.execution")
	out, err := target.Complete(execution, req)
	telemetry.End(span, err != nil)
	c.endAttempt(ctx, started, out.Usage, err, false)
	c.record(ctx, target.Name(), req.Model, out.Usage, started, err)
	c.settle(ctx, reservation, out.Usage, target.Name())
	if err != nil {
		return false, err
	}
	if reported(out.Usage) == nil {
		w.Header().Set("X-InferGate-Usage-Source", "unknown")
	} else {
		w.Header().Set("X-InferGate-Usage-Source", "reported")
	}
	c.saveCache(ctx, req.Model, out)
	c.finish(ctx, "success")
	writeJSON(w, http.StatusOK, out)
	return true, nil
}

func decodeRequest(body io.Reader, req *provider.Request) error {
	d := json.NewDecoder(body)
	d.DisallowUnknownFields()
	if err := d.Decode(req); err != nil {
		return err
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("multiple JSON values")
	}
	return nil
}

// StartProbes binds one worker per enabled provider to the service lifetime.
// The returned function cancels and joins outstanding probes on shutdown.
func (c *Chat) StartProbes(parent context.Context, cfg config.Config) func() {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	if interval := cfg.Routing.HealthCheckInterval; interval > 0 {
		for _, p := range cfg.Providers {
			if entry, ok := c.registry.Lookup(p.ID); ok && entry.Enabled {
				wg.Go(func() { c.router.Monitor(ctx, entry.Provider, interval) })
			}
		}
	}
	return func() { cancel(); wg.Wait() }
}
