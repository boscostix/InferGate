package routing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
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
	return New(func() Strategy { return s }, .5, time.Second, time.Minute)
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
