package routing

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/resilience"
)

// Availability is provider-wide. Circuit and quota owners can publish
// exclusions independently of the health probe and passive observations.
type Availability struct {
	Unhealthy, CircuitOpen, QuotaExhausted bool
}

type providerState struct {
	Availability
	unavailableUntil time.Time
	retryAt          time.Time
	breaker          *resilience.Breaker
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
	breakerConfig     resilience.BreakerConfig
}

func New(policy func() Strategy, alpha float64, initial, cooldown time.Duration, breaker resilience.BreakerConfig) *Router {
	return &Router{breakerConfig: breaker, policy: policy, alpha: alpha, initial: initial, cooldown: cooldown,
		providers: make(map[string]*providerState), stats: make(map[endpoint]observations), aliases: make(map[string]*rotation)}
}

func (r *Router) state(id string) *providerState {
	if r.providers[id] == nil {
		r.providers[id] = &providerState{breaker: resilience.NewBreaker(r.breakerConfig)}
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
	target     provider.Target
	key        endpoint
	router     *Router
	generation uint64
}

// Select receives enabled, capability-compatible mappings from the registry.
// Reserve under the selection lock so concurrent requests see the new load.
func (r *Router) Select(ctx context.Context, alias string, targets []provider.Target, stream bool) (*Route, error) {
	return r.SelectWithPolicy(ctx, alias, targets, stream, r.policy)
}

// SelectWithPolicy partitions rotations by policy and alias. Shared provider
// state keeps capacity, breakers and observations global to the replica.
func (r *Router) SelectWithPolicy(ctx context.Context, rotationKey string, targets []provider.Target, stream bool, policy func() Strategy) (*Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, provider.Failure(503)
	}
	a := r.aliases[rotationKey]
	if a == nil {
		a = &rotation{strategy: policy(), last: make(map[endpoint]uint64)}
		r.aliases[rotationKey] = a
	}
	now := time.Now()
	cs := make([]Candidate, 0, len(targets))
	eligible := make([]provider.Target, 0, len(targets))
	saturated := false
	for _, t := range targets {
		id := t.Provider.Name()
		s := r.state(id)
		if s.Unhealthy || s.CircuitOpen || s.QuotaExhausted || now.Before(s.unavailableUntil) || now.Before(s.retryAt) || !s.breaker.Available(now) {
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
	state := r.state(key.provider)
	// Eligibility and reservation use the same timestamp and selection lock.
	generation, _ := state.breaker.Acquire(now)
	state.inFlight++
	return &Route{target: eligible[i], key: key, router: r, generation: generation}, nil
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
	// The provider's explicit rate-limit deadline applies even to requests
	// that started in an older circuit generation. Never shorten a newer hint.
	var e *provider.Error
	if err != nil {
		e = provider.Normalize(err)
		if e.RetryAt.After(s.retryAt) {
			s.retryAt = e.RetryAt
		}
	}
	if !s.breaker.Current(p.generation) {
		return
	}
	now := time.Now()
	if downstream || errors.Is(err, context.Canceled) {
		s.breaker.Record(p.generation, resilience.Ignore, now)
		return
	}
	o := r.stats[p.key]
	failure := 0.0
	if e != nil {
		if e.Status == 429 {
			s.unavailableUntil = now.Add(r.cooldown)
		}
		if e.Type == "overloaded" || e.Status < 500 {
			s.breaker.Record(p.generation, resilience.Ignore, now)
			return
		}
		failure = 1
		if s.breaker.Record(p.generation, resilience.Failure, now) {
			// Circuit cooldown supersedes local suppression. Explicit upstream hints still apply.
			s.unavailableUntil = time.Time{}
		} else if e.Status == 503 {
			s.unavailableUntil = now.Add(r.cooldown)
		}
	} else {
		s.breaker.Record(p.generation, resilience.Success, now)
		o.total = r.ewma(o.total, total)
		if first > 0 {
			o.firstToken = r.ewma(o.firstToken, first)
		}
	}
	o.errors = r.alpha*failure + (1-r.alpha)*o.errors
	r.stats[p.key] = o
}

// Release returns an unused reservation when admission fails before dispatch.
// Call exactly one of Release, Complete or Stream for a selected route.
func (p *Route) Release() { p.finish(0, 0, nil, true) }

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

// CircuitState samples the current state, even between recovery attempts.
func (r *Router) CircuitState(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.providers[id]
	if s == nil {
		return 0
	}
	if s.CircuitOpen {
		return 1
	}
	return s.breaker.State(time.Now())
}
