package routing

import (
	"testing"
	"time"
)

func TestRotation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy Strategy
		want   [3]int
	}{
		{"round robin", RoundRobin{}, [3]int{300, 300, 300}},
		{"weighted", &WeightedRoundRobin{}, [3]int{500, 300, 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := []Candidate{{ProviderID: "a", Weight: 5}, {ProviderID: "b", Weight: 3}, {ProviderID: "c", Weight: 1}}
			var got [3]int
			for n := range 900 {
				i := tc.policy.Select(cs)
				got[i]++
				cs[i].LastUsed = uint64(n + 1)
			}
			if got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestLeastOutstanding(t *testing.T) {
	cs := []Candidate{{InFlight: 2, MaxConcurrency: 3}, {InFlight: 3, MaxConcurrency: 10}}
	if (LeastOutstanding{}).Select(cs) != 1 {
		t.Fatal("expected lower utilization")
	}
}

func TestLatencyAware(t *testing.T) {
	cs := []Candidate{{Latency: 2 * time.Second}, {Latency: time.Second}}
	s := LatencyAware{}
	if s.Select(cs) != 1 {
		t.Fatal("expected faster second provider")
	}
	cs[0].Latency = time.Millisecond
	if s.Select(cs) != 0 {
		t.Fatal("latency change ignored")
	}
}

func TestAdaptive(t *testing.T) {
	cs := []Candidate{
		{MaxConcurrency: 10, InFlight: 1, EstimatedCost: 5, Latency: time.Millisecond, ErrorRate: .9},
		{MaxConcurrency: 10, InFlight: 8, EstimatedCost: 1, Latency: time.Second, ErrorRate: .1},
	}
	for _, tc := range []struct {
		weights Adaptive
		want    int
	}{
		{Adaptive{Cost: 1}, 1}, {Adaptive{Latency: 1}, 0}, {Adaptive{Utilization: 1}, 0}, {Adaptive{ErrorRate: 1}, 1},
		{Adaptive{Latency: .4, Cost: .25, Utilization: .25, ErrorRate: .1}, 0},
	} {
		if got := tc.weights.Select(cs); got != tc.want {
			t.Errorf("%+v got %d want %d", tc.weights, got, tc.want)
		}
	}
	cs[0].EstimatedCost, cs[1].EstimatedCost = 0, 0
	if (Adaptive{Cost: .5, ErrorRate: .5}).Select(cs) != 1 {
		t.Fatal("zero cost masked provider errors")
	}
}

func TestExploreIdleEndpoints(t *testing.T) {
	s := exploration{strategy: LatencyAware{}, interval: 3}
	cs := []Candidate{{Latency: time.Millisecond}, {Latency: time.Second}, {Latency: time.Minute}}
	for n, want := range []int{0, 0, 1, 0, 0, 2, 0, 0, 1} {
		got := s.Select(cs)
		if got != want {
			t.Fatalf("selection %d got %d want %d", n, got, want)
		}
		cs[got].LastUsed = uint64(n + 1)
	}
}
