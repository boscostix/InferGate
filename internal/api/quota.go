package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/boscostix/InferGate/internal/telemetry"
)

// Estimate text independently per message so every nonempty message costs
// at least one token. A model tokenizer can replace this approximation later.
func estimate(req provider.Request) int {
	tokens := *req.MaxTokens
	for _, m := range req.Messages {
		tokens += (len(m.Content) + 3) / 4
	}
	return tokens
}

func (c *Chat) reserve(ctx context.Context, w http.ResponseWriter, req provider.Request, first bool) (*ratelimit.Reservation, bool) {
	if !c.quotas.Enabled {
		return nil, true
	}
	timed, cancel := context.WithTimeout(ctx, c.redisTimeout)
	defer cancel()
	if c.limiter != nil {
		timed, span := telemetry.Start(timed, "quota.reserve")
		reservation, err := c.limiter.Reserve(timed, estimate(req), first)
		telemetry.End(span, err != nil)
		if err == nil {
			return reservation, true
		}
		var limit *ratelimit.LimitError
		if errors.As(err, &limit) {
			c.metrics.Rejected.Inc()
			w.Header().Set("X-RateLimit-Limit-Requests", strconv.Itoa(c.quotas.RPM))
			w.Header().Set("X-RateLimit-Limit-Tokens", strconv.Itoa(c.quotas.TPM))
			failure := provider.Failure(429)
			if limit.RetryAfterSeconds > 0 {
				w.Header().Set("Retry-After", strconv.FormatInt(limit.RetryAfterSeconds, 10))
			} else {
				failure.Message = "request exceeds the token bucket capacity; reduce input or max_tokens"
			}
			writeError(w, failure)
			return nil, false
		}
	}
	slog.Warn("quota admission unavailable")
	writeError(w, &provider.Error{Status: 503, Type: "quota_unavailable", Message: "quota service unavailable"})
	return nil, false
}

// An absent or inconsistent report is never evidence that execution was free.
func reported(u provider.Usage) *int {
	if u.Prompt < 0 || u.Completion < 0 || u.Total < 0 || u.Prompt > ratelimit.MaxUnits || u.Completion > ratelimit.MaxUnits || u.Total > ratelimit.MaxUnits {
		return nil
	}
	if u.Total == 0 && u.Prompt > 0 && u.Completion > 0 {
		u.Total = u.Prompt + u.Completion
	}
	if u.Total <= 0 || u.Total > ratelimit.MaxUnits || u.Total < u.Prompt+u.Completion {
		return nil
	}
	return &u.Total
}

// Complete settlement even when the downstream has disconnected. Redis errors
// leave the original charge intact; never replay inference to repair accounting.
func (c *Chat) settle(ctx context.Context, r *ratelimit.Reservation, usage provider.Usage, providerID string) {
	if r == nil {
		return
	}
	timed, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.redisTimeout)
	defer cancel()
	total := reported(usage)
	if total == nil {
		slog.Info("token usage unavailable", "provider", providerID, "usage_source", "unknown")
	}
	timed, span := telemetry.Start(timed, "quota.reconcile")
	err := r.Reconcile(timed, total)
	telemetry.End(span, err != nil)
	if err != nil {
		slog.Warn("quota reconciliation unavailable", "provider", providerID)
	}
}
