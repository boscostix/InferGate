package api

import (
	"context"
	"crypto/subtle"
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
	"github.com/go-chi/chi/v5"
)

type Chat struct {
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
	return &Chat{
		limiter: limiter, quotas: cfg.RateLimiting, redisTimeout: cfg.Redis.Timeout,
		retries: cfg.Resilience.RetryPolicy,
		router:  cfg.Router(), registry: reg, bodyLimit: cfg.Limits.Body, tokenLimit: cfg.Limits.Tokens,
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
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+c.key)) != 1 {
				writeError(w, provider.Failure(401))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/models", c.models)
	r.Post("/chat/completions", c.complete)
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

func (c *Chat) models(w http.ResponseWriter, _ *http.Request) {
	data := make([]map[string]any, 0)
	for _, name := range c.registry.Models() {
		data = append(data, map[string]any{"id": name, "object": "model", "created": c.created, "owned_by": "infergate"})
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

func (c *Chat) complete(w http.ResponseWriter, r *http.Request) {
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
	c.dispatch(ctx, w, req, targets)
}

// All attempts share one deadline and gateway slot. Each attempt releases
// its provider reservation before backoff, then rechecks live eligibility.
func (c *Chat) dispatch(ctx context.Context, w http.ResponseWriter, req provider.Request, targets []provider.Target) {
	var last error
	for attempt := 1; ; attempt++ {
		target, err := c.router.Select(ctx, req.Model, targets, req.Stream)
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
		committed, err := c.attempt(ctx, w, target, req, reservation)
		if err == nil || committed {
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
	out, err := target.Complete(ctx, req)
	c.settle(ctx, reservation, out.Usage, target.Name())
	if err != nil {
		return false, err
	}
	if reported(out.Usage) == nil {
		w.Header().Set("X-InferGate-Usage-Source", "unknown")
	} else {
		w.Header().Set("X-InferGate-Usage-Source", "reported")
	}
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
