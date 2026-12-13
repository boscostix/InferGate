package resilience

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"
)

type RetryPolicy struct {
	MaxAttempts    int           `yaml:"max_attempts"`
	InitialBackoff time.Duration `yaml:"initial_backoff"`
	MaxBackoff     time.Duration `yaml:"max_backoff"`
	RetryAmbiguous bool          `yaml:"retry_ambiguous"`
}

func (p RetryPolicy) Validate() error {
	if p.MaxAttempts < 1 {
		return errors.New("resilience.max_attempts must be positive")
	}
	if p.InitialBackoff <= 0 || p.MaxBackoff < p.InitialBackoff {
		return errors.New("require 0 < initial_backoff <= max_backoff")
	}
	return nil
}

// The first retry follows attempt 1. Equal jitter keeps at least half of the
// capped exponential delay while spreading requests across the other half.
func (p RetryPolicy) delay(attempt int) time.Duration {
	d := p.InitialBackoff
	for i := 1; i < attempt && d < p.MaxBackoff; i++ {
		if d > p.MaxBackoff/2 {
			d = p.MaxBackoff
			break
		}
		d *= 2
	}
	return d - rand.N(d/2+1)
}

// Wait returns false if the retry cannot fit the budget or the client left.
func (p RetryPolicy) Wait(ctx context.Context, attempt int) bool {
	if attempt >= p.MaxAttempts || ctx.Err() != nil {
		return false
	}
	delay := p.delay(attempt)
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
		return false
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}
