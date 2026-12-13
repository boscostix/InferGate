package config

import (
	"errors"
	"math"
	"time"

	"github.com/boscostix/InferGate/internal/routing"
)

type Routing struct {
	DefaultStrategy     string           `yaml:"default_strategy"`
	Alpha               float64          `yaml:"ewma_alpha"`
	Weights             routing.Adaptive `yaml:"adaptive_weights"`
	DefaultLatency      time.Duration    `yaml:"default_latency"`
	ExplorationInterval int              `yaml:"exploration_interval"`
	HealthCheckInterval time.Duration    `yaml:"health_check_interval"`
	UnavailableDuration time.Duration    `yaml:"unavailable_duration"`
}

func defaultRouting() Routing {
	return Routing{DefaultStrategy: "adaptive", Alpha: .2, DefaultLatency: 500 * time.Millisecond, ExplorationInterval: 20,
		HealthCheckInterval: 10 * time.Second, UnavailableDuration: 5 * time.Second,
		Weights: routing.Adaptive{Latency: .4, Cost: .25, Utilization: .25, ErrorRate: .1}}
}

func (r Routing) validate() error {
	if r.strategy() == nil {
		return errors.New("unknown routing.default_strategy")
	}
	if !(r.Alpha > 0 && r.Alpha <= 1) {
		return errors.New("routing.ewma_alpha must be in (0, 1]")
	}
	if r.DefaultLatency <= 0 || r.ExplorationInterval < 2 || r.HealthCheckInterval < 0 || r.UnavailableDuration <= 0 {
		return errors.New("routing requires positive latency and cooldown, non-negative probe interval and exploration interval >= 2")
	}
	w := r.Weights
	sum := w.Latency + w.Cost + w.Utilization + w.ErrorRate
	if w.Latency < 0 || w.Cost < 0 || w.Utilization < 0 || w.ErrorRate < 0 || math.IsNaN(sum) || math.Abs(sum-1) > 1e-9 {
		return errors.New("routing.adaptive_weights must be non-negative and sum to one")
	}
	return nil
}

func (r Routing) strategy() routing.Strategy {
	switch r.DefaultStrategy {
	case "round_robin":
		return routing.RoundRobin{}
	case "weighted_round_robin":
		return &routing.WeightedRoundRobin{}
	case "least_outstanding":
		return routing.LeastOutstanding{}
	case "latency_aware":
		return routing.Explore(routing.LatencyAware{}, r.ExplorationInterval)
	case "adaptive":
		return routing.Explore(r.Weights, r.ExplorationInterval)
	default:
		return nil
	}
}

func (c Config) Router() *routing.Router {
	r := c.Routing
	return routing.New(r.strategy, r.Alpha, r.DefaultLatency, r.UnavailableDuration, c.Resilience.CircuitBreaker)
}

func (r Routing) Strategy(name string) routing.Strategy {
	r.DefaultStrategy = name
	return r.strategy()
}
