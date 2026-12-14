package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/boscostix/InferGate/internal/routing"
	"github.com/boscostix/InferGate/internal/telemetry"
	"github.com/redis/go-redis/v9"
)

const cacheHeader = "X-InferGate-Cache"

func cacheAllowed(h http.Header) bool {
	if v := h.Values(cacheHeader); len(v) != 1 || v[0] != "allow" {
		return false
	}
	for _, control := range h.Values("Cache-Control") {
		for _, directive := range strings.Split(control, ",") {
			name, _, _ := strings.Cut(directive, "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "no-store", "no-cache", "private":
				return false
			}
		}
	}
	return true
}

type cacheIdentity struct {
	Tenant, Provider, Kind, Origin, Revision, Model string
	Request                                         provider.Request
}

func (i cacheIdentity) key() string {
	// Request contains the alias, normalized defaults and ordered messages.
	data, err := json.Marshal(i)
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(data)
	return "infergate:cache:v1:" + hex.EncodeToString(hash[:])
}

type cacheEntry struct {
	Key      string            `json:"key"`
	Response provider.Response `json:"response"`
}

func cacheable(out provider.Response, model string) bool {
	return out.Object == "chat.completion" && out.Model == model && len(out.Choices) == 1 && out.Choices[0].Index == 0 && out.Choices[0].FinishReason == "stop" && out.Choices[0].Message.Role == "assistant" && out.Choices[0].Message.Content != ""
}

// Cache lookups happen only after authentication, authorization, provider
// selection and atomic quota admission. A hit retains the RPM debit.
func (c *Chat) cached(ctx context.Context, w http.ResponseWriter, target *routing.Route, req provider.Request, reservation *ratelimit.Reservation) bool {
	if c.session == nil || !c.session.cacheAllowed || reservation == nil {
		return false
	}
	p := c.platform.providers[target.Name()]
	key := cacheIdentity{c.session.principal.ID, p.ID, p.Type, p.Base, p.Revision, target.Model(), req}.key()
	if key == "" {
		return false
	}
	c.session.cacheKey = key
	w.Header().Set(cacheHeader, "miss")
	timed, cancel := context.WithTimeout(ctx, c.redisTimeout)
	defer cancel()
	timed, span := telemetry.Start(timed, "cache.lookup")
	data, err := c.platform.redis.Get(timed, key).Bytes()
	telemetry.End(span, err != nil && err != redis.Nil)
	var entry cacheEntry
	if err != nil || json.Unmarshal(data, &entry) != nil || entry.Key != key || !cacheable(entry.Response, target.Model()) {
		c.metrics.CacheMisses.Inc()
		return false
	}
	c.metrics.CacheHits.Inc()
	target.Release()
	zero := 0
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), c.redisTimeout)
	defer stop()
	settle, reconcile := telemetry.Start(settle, "quota.reconcile")
	err = reservation.Reconcile(settle, &zero)
	telemetry.End(reconcile, err != nil)
	if err != nil {
		slog.Warn("cache hit token settlement unavailable")
	}
	c.finish(ctx, "cached")
	w.Header().Set(cacheHeader, "hit")
	w.Header().Set("X-InferGate-Usage-Source", "cached")
	entry.Response.Stamp()
	writeJSON(w, 200, entry.Response)
	return true
}

func (c *Chat) saveCache(ctx context.Context, model string, out provider.Response) {
	if c.session == nil || c.session.cacheKey == "" || c.session.incomplete || !cacheable(out, model) {
		return
	}
	key := c.session.cacheKey
	data, err := json.Marshal(cacheEntry{key, out})
	if err != nil {
		return
	}
	timed, cancel := context.WithTimeout(ctx, c.redisTimeout)
	defer cancel()
	if err := c.platform.redis.Set(timed, key, data, c.platform.cfg.Cache.TTL).Err(); err != nil {
		slog.Warn("response cache write unavailable")
	}
}
