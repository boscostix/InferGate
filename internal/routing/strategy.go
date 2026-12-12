// Package routing selects a compatible upstream before starting inference.
package routing

import "time"

// Candidate is an immutable snapshot for one already eligible endpoint.
type Candidate struct {
	ProviderID, Model                string
	Weight, InFlight, MaxConcurrency int
	EstimatedCost, ErrorRate         float64
	Latency                          time.Duration
	LastUsed                         uint64
}

func (c Candidate) utilization() float64 {
	return float64(c.InFlight) / float64(c.MaxConcurrency)
}

type endpoint struct{ provider, model string }

func (c Candidate) key() endpoint { return endpoint{c.ProviderID, c.Model} }

// A Strategy receives a nonempty list and returns an index. Each alias has
// its own strategy instance. The router serializes calls and reservations.
type Strategy interface{ Select([]Candidate) int }

// RoundRobin rotates among eligible endpoints. LastUsed also breaks ties
// for the score-based policies, even when the eligible set changes.
type RoundRobin struct{}

func (RoundRobin) Select(cs []Candidate) int {
	best := 0
	for i, c := range cs {
		if c.LastUsed < cs[best].LastUsed {
			best = i
		}
	}
	return best
}

// WeightedRoundRobin uses smooth weighted round robin. Only eligible
// endpoints accrue credit and the winner pays the sum of eligible weights.
type WeightedRoundRobin struct{ credit map[endpoint]float64 }

func (s *WeightedRoundRobin) Select(cs []Candidate) int {
	if s.credit == nil {
		s.credit = make(map[endpoint]float64)
	}
	var total float64
	best := 0
	for i, c := range cs {
		total += float64(c.Weight)
		s.credit[c.key()] += float64(c.Weight)
		if s.credit[c.key()] > s.credit[cs[best].key()] {
			best = i
		}
	}
	s.credit[cs[best].key()] -= total
	return best
}

func minimize(cs []Candidate, score func(Candidate) float64) int {
	best := 0
	low := score(cs[0])
	for i, c := range cs {
		v := score(c)
		if v < low || (v == low && c.LastUsed < cs[best].LastUsed) {
			best, low = i, v
		}
	}
	return best
}

type LeastOutstanding struct{}

func (LeastOutstanding) Select(cs []Candidate) int {
	return minimize(cs, Candidate.utilization)
}

type LatencyAware struct{}

func (LatencyAware) Select(cs []Candidate) int {
	return minimize(cs, func(c Candidate) float64 { return float64(c.Latency) })
}

type Adaptive struct {
	Latency     float64 `yaml:"latency"`
	Cost        float64 `yaml:"cost"`
	Utilization float64 `yaml:"utilization"`
	ErrorRate   float64 `yaml:"error_rate"`
}

func (w Adaptive) Select(cs []Candidate) int {
	var latency time.Duration
	var cost float64
	for _, c := range cs {
		latency = max(latency, c.Latency)
		cost = max(cost, c.EstimatedCost)
	}
	return minimize(cs, func(c Candidate) float64 {
		score := w.Utilization*c.utilization() + w.ErrorRate*c.ErrorRate
		if latency > 0 {
			score += w.Latency * (float64(c.Latency) / float64(latency))
		}
		if cost > 0 {
			score += w.Cost * (c.EstimatedCost / cost)
		}
		return score
	})
}

// exploration periodically samples the least recently used endpoint so
// performance improvements can be observed even after a run of slow calls.
type exploration struct {
	strategy        Strategy
	interval, calls int
}

func (e *exploration) Select(cs []Candidate) int {
	e.calls++
	if e.calls == e.interval {
		e.calls = 0
		return RoundRobin{}.Select(cs)
	}
	return e.strategy.Select(cs)
}

func Explore(s Strategy, interval int) Strategy {
	return &exploration{strategy: s, interval: interval}
}
