package config

import (
	"time"

	"github.com/boscostix/InferGate/internal/resilience"
)

type Resilience struct {
	CircuitBreaker resilience.BreakerConfig `yaml:"circuit_breaker"`
}

func defaultResilience() Resilience {
	return Resilience{
		CircuitBreaker: resilience.BreakerConfig{
			FailureThreshold: 5, MinimumRequests: 10, FailureRateThreshold: 0.5,
			EvaluationWindow: 30 * time.Second, Cooldown: 15 * time.Second, HalfOpenMaxRequests: 2,
		},
	}
}
