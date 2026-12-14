// Package resilience implements replica-local circuit breaking and retry policy.
package resilience

import (
	"errors"
	"time"
)

type BreakerConfig struct {
	FailureThreshold     int           `yaml:"failure_threshold"`
	MinimumRequests      int           `yaml:"minimum_requests"`
	FailureRateThreshold float64       `yaml:"failure_rate_threshold"`
	EvaluationWindow     time.Duration `yaml:"evaluation_window"`
	Cooldown             time.Duration `yaml:"cooldown"`
	HalfOpenMaxRequests  int           `yaml:"half_open_max_requests"`
}

func (c BreakerConfig) Validate() error {
	if c.FailureThreshold < 1 || c.MinimumRequests < 1 || c.HalfOpenMaxRequests < 1 {
		return errors.New("circuit breaker thresholds and request limits must be positive")
	}
	if !(c.FailureRateThreshold > 0 && c.FailureRateThreshold <= 1) {
		return errors.New("failure_rate_threshold must be in (0, 1]")
	}
	if c.EvaluationWindow <= 0 || c.Cooldown <= 0 {
		return errors.New("evaluation_window and cooldown must be positive")
	}
	return nil
}

type Outcome uint8

const (
	Ignore Outcome = iota
	Success
	Failure
)

type bucket struct {
	start              time.Time
	requests, failures int
}

// Breaker is owned by one provider. The router holds its selection lock across
// eligibility checks and reservation, and again when recording the outcome.
type Breaker struct {
	config                  BreakerConfig
	generation              uint64
	openUntil               time.Time
	activeProbes, succeeded int
	consecutive             int
	window                  [128]bucket
	current                 int
}

func NewBreaker(c BreakerConfig) *Breaker { return &Breaker{config: c} }

func (b *Breaker) Current(generation uint64) bool { return generation == b.generation }

func (b *Breaker) Available(now time.Time) bool {
	return b.openUntil.IsZero() || (!now.Before(b.openUntil) && b.activeProbes+b.succeeded < b.config.HalfOpenMaxRequests)
}

// Acquire reserves a trial only for the endpoint actually selected. Its
// generation prevents late results from changing a newer circuit.
func (b *Breaker) Acquire(now time.Time) (uint64, bool) {
	if !b.Available(now) {
		return 0, false
	}
	if !b.openUntil.IsZero() {
		b.activeProbes++
	}
	return b.generation, true
}

// Record returns true when this result opens or reopens the circuit.
func (b *Breaker) Record(generation uint64, outcome Outcome, now time.Time) bool {
	if generation != b.generation {
		return false
	}
	if !b.openUntil.IsZero() {
		b.activeProbes--
		if outcome == Failure {
			b.open(now)
			return true
		}
		if outcome == Success {
			b.succeeded++
		}
		if b.activeProbes == 0 && b.succeeded > 0 {
			*b = Breaker{config: b.config, generation: b.generation + 1}
		}
		return false
	}
	if outcome == Ignore {
		return false
	}
	if outcome == Failure {
		b.consecutive++
	} else {
		b.consecutive = 0
	}
	requests, failures := b.observe(outcome, now)
	if b.consecutive >= b.config.FailureThreshold ||
		(requests >= b.config.MinimumRequests && float64(failures)/float64(requests) >= b.config.FailureRateThreshold) {
		b.open(now)
		return true
	}
	return false
}

func (b *Breaker) open(now time.Time) {
	b.generation++
	b.openUntil = now.Add(b.config.Cooldown)
	b.activeProbes = 0
	b.succeeded = 0
}

// A fixed ring bounds memory regardless of request rate. A bucket expires
// with its oldest sample, so the window can be short by at most one bucket.
func (b *Breaker) observe(outcome Outcome, now time.Time) (requests, failures int) {
	span := max(time.Nanosecond, b.config.EvaluationWindow/time.Duration(len(b.window)))
	if now.Sub(b.window[b.current].start) >= span {
		b.current = (b.current + 1) % len(b.window)
		b.window[b.current] = bucket{start: now}
	}
	current := &b.window[b.current]
	current.requests++
	if outcome == Failure {
		current.failures++
	}
	for i := range b.window {
		x := &b.window[i]
		if now.Sub(x.start) < b.config.EvaluationWindow {
			requests += x.requests
			failures += x.failures
		}
	}
	return
}

// State reports closed (0), open (1) or half-open (2) without reserving a trial.
func (b *Breaker) State(now time.Time) int {
	if b.openUntil.IsZero() {
		return 0
	}
	if now.Before(b.openUntil) {
		return 1
	}
	return 2
}
