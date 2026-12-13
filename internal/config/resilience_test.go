package config

import (
	"math"
	"testing"
)

func TestResilienceConfig(t *testing.T) {
	cleanEnv(t)
	c, err := Load(example)
	if err != nil || c.Resilience != defaultResilience() {
		t.Fatalf("invalid defaults: %v", err)
	}
	for _, change := range []func(*Resilience){
		func(r *Resilience) { r.MaxAttempts = 0 },
		func(r *Resilience) { r.InitialBackoff = -1 },
		func(r *Resilience) { r.MaxBackoff = r.InitialBackoff - 1 },
		func(r *Resilience) { r.CircuitBreaker.FailureThreshold = 0 },
		func(r *Resilience) { r.CircuitBreaker.MinimumRequests = -1 },
		func(r *Resilience) { r.CircuitBreaker.FailureRateThreshold = math.NaN() },
		func(r *Resilience) { r.CircuitBreaker.FailureRateThreshold = 1.1 },
		func(r *Resilience) { r.CircuitBreaker.EvaluationWindow = 0 },
		func(r *Resilience) { r.CircuitBreaker.Cooldown = 0 },
		func(r *Resilience) { r.CircuitBreaker.HalfOpenMaxRequests = 0 },
	} {
		invalid := c
		change(&invalid.Resilience)
		if invalid.validate() == nil {
			t.Error("accepted invalid resilience settings")
		}
	}
}
