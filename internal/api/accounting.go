package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/boscostix/InferGate/internal/routing"
	"github.com/boscostix/InferGate/internal/telemetry"
	"github.com/boscostix/InferGate/internal/tenant"
)

// A session is private to one admitted request. Providers, breakers,
// observation histories and capacity reservations remain shared.
type session struct {
	cacheAllowed bool
	cacheKey     string
	principal    tenant.Tenant
	request      *tenant.Request
	attempt      int
	finished     bool
	incomplete   bool
}

func (c *Chat) start(ctx context.Context, w http.ResponseWriter, id tenant.Tenant, alias string, started time.Time) bool {
	if c.platform == nil {
		return true
	}
	if id.ID == "" || !c.platform.cfg.Routing.ValidPolicy(id.Routing) {
		serviceError(w)
		return false
	}
	timed, cancel := context.WithTimeout(ctx, c.platform.cfg.Tenancy.Timeout)
	defer cancel()
	timed, span := telemetry.Start(timed, "usage.begin")
	req, err := c.platform.store.Begin(timed, id.ID, alias, started)
	telemetry.End(span, err != nil)
	if err != nil {
		c.persistenceFailure()
		serviceError(w)
		return false
	}
	w.Header().Set("X-Request-ID", req.ID)
	c.session = &session{principal: id, request: req}
	c.quotas.Enabled = true
	c.quotas.RPM, c.quotas.TPM = id.RPM, id.TPM
	c.limiter = ratelimit.New(c.platform.redis, id.ID, id.RPM, id.TPM, c.timeout)
	return true
}

func (c *Chat) selectRoute(ctx context.Context, req provider.Request, targets []provider.Target) (*routing.Route, error) {
	if c.session == nil {
		return c.router.Select(ctx, req.Model, targets, req.Stream)
	}
	policy := c.session.principal.Routing
	return c.router.SelectWithPolicy(ctx, policy+"\x00"+req.Model, targets, req.Stream, func() routing.Strategy { return c.platform.cfg.Routing.Strategy(policy) })
}

func (c *Chat) finish(ctx context.Context, status string) {
	if c.session == nil || c.session.finished {
		return
	}
	c.session.finished = true
	timed, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.platform.cfg.Tenancy.Timeout)
	defer cancel()
	if errors.Is(ctx.Err(), context.Canceled) {
		status = "canceled"
	}
	if c.session.incomplete {
		status = "accounting_incomplete"
	}
	timed, span := telemetry.Start(timed, "usage.finish")
	err := c.platform.store.Finish(timed, c.session.request, status)
	telemetry.End(span, err != nil)
	if err != nil {
		c.persistenceFailure()
		slog.Error("request accounting unavailable", "request_id", c.session.request.ID)
	}
}

func (c *Chat) firstToken() {
	if c.session != nil && c.session.request.FirstToken == nil {
		ms := time.Since(c.session.request.Started).Milliseconds()
		c.session.request.FirstToken = &ms
	}
}

func (c *Chat) record(ctx context.Context, id, model string, usage provider.Usage, started time.Time, err error) {
	if c.session == nil {
		return
	}
	c.session.attempt++
	a := tenant.Attempt{Number: c.session.attempt, Provider: id, Model: model, Status: "success", Started: started, Elapsed: time.Since(started)}
	if err != nil {
		a.Status = "failed"
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		a.Status = "canceled"
	}
	if total := reported(usage); total != nil && *total == usage.Prompt+usage.Completion {
		a.Input, a.Output = &usage.Prompt, &usage.Completion
		p := c.platform.providers[id]
		if p.InputPrice != nil && p.OutputPrice != nil {
			// Config and reported() cap the operands. Round once per attempt.
			cost := (int64(usage.Prompt)*(*p.InputPrice) + int64(usage.Completion)*(*p.OutputPrice) + 500000) / 1000000
			a.Cost = &cost
		}
	}
	timed, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.platform.cfg.Tenancy.Timeout)
	defer cancel()
	timed, span := telemetry.Start(timed, "usage.attempt")
	writeErr := c.platform.store.Record(timed, c.session.request.ID, a)
	telemetry.End(span, writeErr != nil)
	if writeErr != nil {
		c.session.incomplete = true
		c.persistenceFailure()
		slog.Error("attempt accounting unavailable", "request_id", c.session.request.ID, "attempt", a.Number)
	}
}

func (c *Chat) persistenceFailure() {
	if c.metrics != nil {
		c.metrics.PersistenceFailures.Inc()
	}
}
