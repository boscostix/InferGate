package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/boscostix/InferGate/internal/telemetry"
	"github.com/boscostix/InferGate/internal/tenant"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

type platform struct {
	cfg       config.Config
	store     *tenant.Store
	redis     *redis.Client
	admin     string
	providers map[string]config.Provider
}

func (c *Chat) EnableTenancy(cfg config.Config, db *tenant.Store, client *redis.Client, admin string) {
	p := &platform{cfg: cfg, store: db, redis: client, admin: admin, providers: make(map[string]config.Provider)}
	for _, v := range cfg.Providers {
		p.providers[v.ID] = v
	}
	c.platform = p
}

type principalKey struct{}

func (c *Chat) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, auth := telemetry.Start(r.Context(), "authentication")
		if c.platform == nil {
			if c.key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+c.key)) != 1 {
				telemetry.End(auth, true)
				writeError(w, provider.Failure(401))
				return
			}
			auth.End()
			next.ServeHTTP(w, r)
			return
		}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(r.Header.Values("Authorization")) != 1 {
			telemetry.End(auth, true)
			writeError(w, provider.Failure(401))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), c.platform.cfg.Tenancy.Timeout)
		principal, err := c.platform.store.Authenticate(ctx, key)
		telemetry.End(auth, err != nil)
		cancel()
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			writeError(w, provider.Failure(401))
		case errors.Is(err, tenant.ErrDisabled):
			writeError(w, provider.Failure(403))
		case err != nil:
			serviceError(w)
		default:
			if o := observationFor(r.Context()); o != nil && c.platform.cfg.Routing.ValidPolicy(principal.Routing) {
				o.strategy = principal.Routing
			}
			w.Header().Set("Cache-Control", "private, no-store")
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal)))
		}
	})
}

func serviceError(w http.ResponseWriter) {
	writeError(w, &provider.Error{Status: 503, Type: "storage_unavailable", Message: "tenant storage unavailable"})
}

var uuidPattern = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

func adminResult(w http.ResponseWriter, status int, v any, err error) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, &provider.Error{Status: 404, Type: "not_found", Message: "resource not found"})
	case err != nil:
		var invalid *provider.Error
		if errors.As(err, &invalid) {
			writeError(w, invalid)
			return
		}
		serviceError(w)
	case status == http.StatusNoContent:
		w.WriteHeader(status)
	default:
		writeJSON(w, status, v)
	}
}

func (c *Chat) adminRoutes() http.Handler {
	p := c.platform
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if p.admin == "" || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+p.admin)) != 1 {
				writeError(w, provider.Failure(401))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), p.cfg.Tenancy.Timeout)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	r.Post("/tenants", p.writeTenant)
	r.Patch("/tenants/{id}", p.writeTenant)
	r.Get("/tenants", func(w http.ResponseWriter, r *http.Request) {
		ts, err := p.store.List(r.Context())
		adminResult(w, 200, map[string]any{"data": ts}, err)
	})
	r.Post("/tenants/{id}/keys", func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if !uuidPattern.MatchString(id) {
			writeError(w, provider.Invalid("invalid tenant ID"))
			return
		}
		k, err := p.store.Issue(r.Context(), id)
		adminResult(w, 201, k, err)
	})
	r.Delete("/keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if !uuidPattern.MatchString(id) {
			writeError(w, provider.Invalid("invalid key ID"))
			return
		}
		adminResult(w, 204, nil, p.store.Revoke(r.Context(), id))
	})
	r.Get("/usage", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("tenant_id")
		if id != "" && !uuidPattern.MatchString(id) {
			writeError(w, provider.Invalid("invalid tenant ID"))
			return
		}
		data, err := p.store.Usage(r.Context(), id)
		adminResult(w, 200, map[string]any{"data": data}, err)
	})
	r.Get("/providers", func(w http.ResponseWriter, _ *http.Request) {
		var data []map[string]any
		for _, v := range p.cfg.Providers {
			data = append(data, map[string]any{"id": v.ID, "type": v.Type, "enabled": v.Enabled, "weight": v.Weight, "max_concurrency": v.MaxConcurrency})
		}
		writeJSON(w, 200, map[string]any{"data": data})
	})
	r.Get("/providers/{id}/health", func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		e, ok := c.registry.Lookup(id)
		if !ok {
			adminResult(w, 404, nil, pgx.ErrNoRows)
			return
		}
		status := "disabled"
		if e.Enabled {
			status = "healthy"
			if e.Provider.HealthCheck(r.Context()) != nil {
				status = "unhealthy"
			}
		}
		writeJSON(w, 200, map[string]string{"id": id, "status": status})
	})
	return r
}

func (p *platform) writeTenant(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(data, &fields) != nil || len(fields) == 0 {
		writeError(w, provider.Invalid("expected tenant settings"))
		return
	}
	for k, v := range fields {
		if string(v) == "null" && k != "monthly_budget_microusd" {
			writeError(w, provider.Invalid("invalid null setting"))
			return
		}
	}
	apply := func(t *tenant.Policy) error {
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if d.Decode(t) != nil || strings.TrimSpace(t.Name) == "" || len(t.Name) > 200 || strings.ContainsRune(t.Name, 0) || t.Models == nil ||
			(t.Status != "enabled" && t.Status != "disabled") || t.RPM < 1 || t.TPM < 1 || t.RPM > ratelimit.MaxUnits || t.TPM > ratelimit.MaxUnits ||
			t.Budget != nil && *t.Budget < 0 || !p.cfg.Routing.ValidPolicy(t.Routing) {
			return provider.Invalid("invalid tenant settings")
		}
		seen := map[string]bool{}
		for _, m := range t.Models {
			if seen[m] || !slices.ContainsFunc(p.cfg.Models, func(v config.Model) bool { return v.Alias == m }) {
				return provider.Invalid("unknown or duplicate model alias")
			}
			seen[m] = true
		}
		return nil
	}
	if r.Method == http.MethodPost {
		policy := tenant.Policy{Status: "enabled", RPM: p.cfg.RateLimiting.RPM, TPM: p.cfg.RateLimiting.TPM, Routing: p.cfg.Routing.DefaultStrategy}
		if err := apply(&policy); err != nil {
			writeError(w, err)
			return
		}
		t, err := p.store.Create(r.Context(), policy)
		adminResult(w, 201, t, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !uuidPattern.MatchString(id) {
		writeError(w, provider.Invalid("invalid tenant ID"))
		return
	}
	t, err := p.store.Update(r.Context(), id, apply)
	adminResult(w, 200, t, err)
}
