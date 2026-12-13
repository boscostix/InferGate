package routing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/resilience"
	"testing/synctest"
)

type fake struct {
	provider.Provider
	id string
}

func (f fake) Name() string { return f.id }
func (f fake) Complete(_ context.Context, req provider.Request) (provider.Response, error) {
	return provider.Response{Model: req.Model}, nil
}
func (f fake) Stream(_ context.Context, _ provider.Request, emit provider.Emit) error {
	if err := emit(provider.Delta{Role: "assistant"}, ""); err != nil {
		return err
	}
	return emit(provider.Delta{Content: "x"}, "")
}

func targets() []provider.Target {
	var out []provider.Target
	for _, id := range []string{"a", "b"} {
		out = append(out, provider.Target{Entry: provider.Entry{Provider: fake{id: id}, Weight: 1, MaxConcurrency: 1, Enabled: true}, Model: id + "-model"})
	}
	return out
}

func router(s Strategy) *Router {
	return New(func() Strategy { return s }, .5, time.Second, time.Minute, resilience.BreakerConfig{
		FailureThreshold: 3, MinimumRequests: 10, FailureRateThreshold: .5, EvaluationWindow: time.Minute, Cooldown: time.Second, HalfOpenMaxRequests: 2,
	})
}

func TestIndependentAliases(t *testing.T) {
	r := router(RoundRobin{})
	for _, want := range []string{"a", "b"} {
		for _, alias := range []string{"x", "y"} {
			p, err := r.Select(t.Context(), alias, targets(), false)
			if err != nil || p.Name() != want {
				t.Fatal("alias cursor changed", err)
			}
			out, err := p.Complete(t.Context(), provider.Request{})
			if err != nil || out.Model != want+"-model" {
				t.Fatal("wrong mapping", err)
			}
		}
	}
}

func TestAvailabilityAndCapacity(t *testing.T) {
	r := router(RoundRobin{})
	for _, a := range []Availability{{Unhealthy: true}, {QuotaExhausted: true}, {CircuitOpen: true}} {
		r.SetAvailability("a", a)
		p, err := r.Select(t.Context(), "x", targets(), false)
		if err != nil || p.Name() != "b" {
			t.Fatal("ineligible choice", err)
		}
		if _, err := r.Select(t.Context(), "y", targets(), true); provider.Normalize(err).Type != "overloaded" {
			t.Fatal("reserved full provider")
		}
		p.finish(time.Second, 0, nil, false)
	}
	r.SetAvailability("a", Availability{})
	p, err := r.Select(t.Context(), "x", targets(), false)
	if err != nil || p.Name() != "a" {
		t.Fatal("failed to restore provider")
	}
	p.finish(0, 0, provider.Failure(503), false)
	if _, err := r.Select(t.Context(), "x", targets()[:1], false); err == nil {
		t.Error("dispatched during cooldown")
	}
	r.state("a").unavailableUntil = time.Now().Add(-time.Second)
	if _, err := r.Select(t.Context(), "x", targets()[:1], false); err != nil {
		t.Error("never recovered")
	}
}

func TestEWMASamples(t *testing.T) {
	r := router(LatencyAware{})
	for _, sample := range []struct {
		total, first time.Duration
		err          error
	}{
		{time.Second, 100 * time.Millisecond, nil}, {3 * time.Second, 200 * time.Millisecond, nil}, {0, 0, provider.Failure(500)},
	} {
		p, err := r.Select(t.Context(), "x", targets()[:1], true)
		if err != nil {
			t.Fatal(err)
		}
		p.finish(sample.total, sample.first, sample.err, false)
	}
	stats := r.stats[endpoint{"a", "a-model"}]
	if stats.total != 2*time.Second || stats.firstToken != 150*time.Millisecond || stats.errors != .5 {
		t.Fatalf("wrong EWMA: %+v", stats)
	}
	for stream, want := range map[bool]string{false: "b", true: "a"} {
		p, err := r.Select(t.Context(), "x", targets(), stream)
		if err != nil || p.Name() != want {
			t.Fatal("wrong latency dimension", err)
		}
		p.finish(0, 0, context.Canceled, false)
	}
}

func TestDownstreamAbort(t *testing.T) {
	r := router(RoundRobin{})
	p, err := r.Select(t.Context(), "x", targets(), true)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Stream(t.Context(), provider.Request{}, func(provider.Delta, string) error { return errors.New("downstream gone") })
	if err == nil || len(r.stats) != 0 || r.state("a").inFlight != 0 {
		t.Fatal("penalized provider or leaked slot")
	}
}

func TestAtomicReservation(t *testing.T) {
	r := router(LeastOutstanding{})
	var wg sync.WaitGroup
	winners := make(chan *Route, 100)
	for range 100 {
		wg.Go(func() {
			if p, err := r.Select(t.Context(), "x", targets(), false); err == nil {
				winners <- p
			}
		})
	}
	wg.Wait()
	if len(winners) != 2 {
		t.Fatalf("reserved %d slots, want two", len(winners))
	}
	first, second := <-winners, <-winners
	if first.Name() == second.Name() {
		t.Fatal("overbooked provider")
	}
}

func TestCircuitRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := router(RoundRobin{})
		one := targets()[:1]
		one[0].MaxConcurrency = 10
		selectA := func() *Route {
			p, err := r.Select(t.Context(), "x", one, false)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		excluded := func() {
			if _, err := r.Select(t.Context(), "y", one, true); err == nil {
				t.Fatal("admitted excluded provider on another alias")
			}
		}
		stale := selectA()
		for _, code := range []int{400, 401, 403, 404, 422, 400} {
			selectA().finish(0, 0, provider.Failure(code), false)
		}
		if len(r.stats) != 0 {
			t.Fatal("client errors changed health")
		}
		for _, code := range []int{500, 504, 503} {
			selectA().finish(0, 0, provider.Failure(code), false)
		}
		stale.finish(time.Second, 0, nil, false)
		r.SetAvailability("a", Availability{})
		excluded()
		time.Sleep(time.Second)
		probe1, probe2 := selectA(), selectA()
		excluded()
		probe1.finish(0, 0, provider.Failure(500), false)
		probe2.finish(time.Second, 0, nil, false)
		excluded()
		time.Sleep(time.Second)
		selectA().finish(time.Second, 0, nil, false)
		for range 3 {
			selectA()
		}
	})
}

func TestRetryAfterOutlivesSuppression(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := router(RoundRobin{})
		one := targets()[:1]
		p, err := r.Select(t.Context(), "x", one, false)
		if err != nil {
			t.Fatal(err)
		}
		failure := provider.Failure(429)
		failure.RetryAt = time.Now().Add(time.Hour)
		p.finish(0, 0, failure, false)
		time.Sleep(2 * time.Minute)
		if _, err := r.Select(t.Context(), "x", one, false); err == nil {
			t.Fatal("ignored provider cooldown")
		}
		time.Sleep(time.Hour)
		if _, err := r.Select(t.Context(), "x", one, false); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLateRetryAfterSurvivesCircuitTransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := router(RoundRobin{})
		r.breakerConfig.FailureThreshold = 1
		one := targets()[:1]
		one[0].MaxConcurrency = 3
		reserve := func() *Route {
			route, err := r.Select(t.Context(), "x", one, false)
			if err != nil {
				t.Fatal(err)
			}
			return route
		}
		a, b, c := reserve(), reserve(), reserve()
		b.finish(0, 0, provider.Failure(500), false)
		failure := provider.Failure(429)
		failure.RetryAt = time.Now().Add(5 * time.Second)
		a.finish(0, 0, failure, false)
		failure.RetryAt = time.Now().Add(2 * time.Second)
		c.finish(0, 0, failure, false)
		time.Sleep(3 * time.Second)
		if _, err := r.Select(t.Context(), "x", one, false); err == nil {
			t.Fatal("lost provider retry deadline across generation change")
		}
		time.Sleep(2 * time.Second)
		reserve().finish(time.Millisecond, 0, nil, false)
	})
}
