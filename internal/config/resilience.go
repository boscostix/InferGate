package config

import (
	"time"

	"github.com/boscostix/InferGate/internal/resilience"
)

type Resilience struct {
	resilience.RetryPolicy `yaml:",inline"`
	CircuitBreaker         resilience.BreakerConfig `yaml:"circuit_breaker"`
}

func defaultResilience() Resilience {
	return Resilience{
		RetryPolicy: resilience.RetryPolicy{MaxAttempts: 3, InitialBackoff: 100 * time.Millisecond, MaxBackoff: 2 * time.Second},
		CircuitBreaker: resilience.BreakerConfig{
			FailureThreshold: 5, MinimumRequests: 10, FailureRateThreshold: 0.5,
			EvaluationWindow: 30 * time.Second, Cooldown: 15 * time.Second, HalfOpenMaxRequests: 2,
		},
	}
}
