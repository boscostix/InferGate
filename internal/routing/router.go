package routing

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
)

// Availability is provider-wide. Circuit and quota owners can publish
// exclusions independently of the health probe and passive observations.
type Availability struct {
	Unhealthy, CircuitOpen, QuotaExhausted bool
}

type providerState struct {
	Availability
	unavailableUntil time.Time
	inFlight         int
}

type observations struct {
	total, firstToken time.Duration
	errors            float64
}

type rotation struct {
	strategy Strategy
	last     map[endpoint]uint64
	calls    uint64
}

type Router struct {
	mu                sync.Mutex
	providers         map[string]*providerState
	stats             map[endpoint]observations
	aliases           map[string]*rotation
	policy            func() Strategy
	alpha             float64
	initial, cooldown time.Duration
}

func New(policy func() Strategy, alpha float64, initial, cooldown time.Duration) *Router {
	return &Router{policy: policy, alpha: alpha, initial: initial, cooldown: cooldown,
		providers: make(map[string]*providerState), stats: make(map[endpoint]observations), aliases: make(map[string]*rotation)}
}

func (r *Router) state(id string) *providerState {
	if r.providers[id] == nil {
		r.providers[id] = &providerState{}
	}
	return r.providers[id]
}

func (r *Router) SetAvailability(id string, a Availability) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state(id).Availability = a
}

// Route owns the chosen provider's reservation until Complete or Stream returns.
type Route struct {
	target provider.Target
	key    endpoint
	router *Router
}

// Select receives enabled, capability-compatible mappings from the registry.
// Reserve under the selection lock so concurrent requests see the new load.
func (r *Router) Select(ctx context.Context, alias string, targets []provider.Target, stream bool) (*Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, provider.Failure(503)
	}
	a := r.aliases[alias]
	if a == nil {
		a = &rotation{strategy: r.policy(), last: make(map[endpoint]uint64)}
		r.aliases[alias] = a
	}
	now := time.Now()
	cs := make([]Candidate, 0, len(targets))
	eligible := make([]provider.Target, 0, len(targets))
	saturated := false
	for _, t := range targets {
		id := t.Provider.Name()
		s := r.state(id)
		if s.Unhealthy || s.CircuitOpen || s.QuotaExhausted || now.Before(s.unavailableUntil) {
			continue
		}
		if s.inFlight >= t.MaxConcurrency {
			saturated = true
			continue
		}
		k := endpoint{id, t.Model}
		stats := r.stats[k]
		latency := stats.total
		if stream {
			latency = stats.firstToken
		}
		if latency == 0 {
			latency = r.initial
		}
		cs = append(cs, Candidate{ProviderID: id, Model: t.Model, Weight: t.Weight, MaxConcurrency: t.MaxConcurrency,
			InFlight: s.inFlight, EstimatedCost: t.EstimatedCost, ErrorRate: stats.errors, Latency: latency, LastUsed: a.last[k]})
		eligible = append(eligible, t)
	}
	if len(cs) == 0 {
		if saturated {
			return nil, provider.Overloaded()
		}
		return nil, provider.Failure(503)
	}
	i := a.strategy.Select(cs)
	key := cs[i].key()
	a.calls++
	a.last[key] = a.calls
	r.state(key.provider).inFlight++
	return &Route{eligible[i], key, r}, nil
}

func (r *Router) ewma(old, sample time.Duration) time.Duration {
	if old == 0 {
		return sample
	}
	return time.Duration(r.alpha*float64(sample) + (1-r.alpha)*float64(old))
}

func (p *Route) finish(total, first time.Duration, err error, downstream bool) {
	r := p.router
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.state(p.key.provider)
	s.inFlight--
	if downstream || errors.Is(err, context.Canceled) {
		return
	}
	o := r.stats[p.key]
	failure := 0.0
	if err != nil {
		e := provider.Normalize(err)
		if e.Type == "overloaded" || e.Status == 400 {
			return
		}
		failure = 1
		if e.Status == 503 || e.Status == 429 {
			s.unavailableUntil = time.Now().Add(r.cooldown)
		}
	} else {
		o.total = r.ewma(o.total, total)
		if first > 0 {
			o.firstToken = r.ewma(o.firstToken, first)
		}
	}
	o.errors = r.alpha*failure + (1-r.alpha)*o.errors
	r.stats[p.key] = o
}

func (p *Route) Name() string  { return p.key.provider }
func (p *Route) Model() string { return p.key.model }

func (p *Route) Complete(ctx context.Context, req provider.Request) (out provider.Response, err error) {
	req.Model = p.key.model
	start := time.Now()
	defer func() { p.finish(time.Since(start), 0, err, errors.Is(ctx.Err(), context.Canceled)) }()
	return p.target.Provider.Complete(ctx, req)
}

func (p *Route) Stream(ctx context.Context, req provider.Request, emit provider.Emit) (err error) {
	req.Model = p.key.model
	start := time.Now()
	var first, writing time.Duration
	downstream := false
	defer func() {
		p.finish(time.Since(start)-writing, first, err, downstream || errors.Is(ctx.Err(), context.Canceled))
	}()
	return p.target.Provider.Stream(ctx, req, func(d provider.Delta, finish string) error {
		before := time.Now()
		if first == 0 && d.Content != "" {
			first = before.Sub(start) - writing
		}
		sendErr := emit(d, finish)
		writing += time.Since(before)
		downstream = sendErr != nil
		return sendErr
	})
}
