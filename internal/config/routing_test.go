package config

import (
	"math"
	"testing"

	"github.com/boscostix/InferGate/internal/routing"
)

func TestRoutingOptions(t *testing.T) {
	cleanEnv(t)
	for _, strategy := range []string{"round_robin", "weighted_round_robin", "least_outstanding", "latency_aware", "adaptive"} {
		t.Setenv("INFERGATE_ROUTING_DEFAULT_STRATEGY", strategy)
		cfg, err := Load(example)
		if err != nil || cfg.Routing.DefaultStrategy != strategy {
			t.Fatalf("strategy %s: %v", strategy, err)
		}
	}
	t.Setenv("INFERGATE_ROUTING_DEFAULT_STRATEGY", "typo")
	if _, err := Load(example); err == nil {
		t.Error("accepted invalid strategy")
	}
	for _, change := range []func(*Routing){
		func(r *Routing) { r.Alpha = 0 },
		func(r *Routing) { r.Alpha = 1.1 },
		func(r *Routing) { r.Alpha = math.NaN() },
		func(r *Routing) { r.DefaultLatency = 0 },
		func(r *Routing) { r.ExplorationInterval = 1 },
		func(r *Routing) { r.HealthCheckInterval = -1 },
		func(r *Routing) { r.UnavailableDuration = 0 },
		func(r *Routing) { r.Weights = routing.Adaptive{Latency: -1, Cost: 2} },
		func(r *Routing) { r.Weights.ErrorRate = 0 },
		func(r *Routing) { r.Weights.Cost = math.NaN() },
	} {
		r := defaultRouting()
		change(&r)
		if r.validate() == nil {
			t.Errorf("accepted invalid settings %+v", r)
		}
	}
}
