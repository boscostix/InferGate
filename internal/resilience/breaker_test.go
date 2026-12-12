package resilience

import (
	"testing"
	"time"
)

func testConfig() BreakerConfig {
	return BreakerConfig{FailureThreshold: 3, MinimumRequests: 4, FailureRateThreshold: .5,
		EvaluationWindow: time.Minute, Cooldown: time.Second, HalfOpenMaxRequests: 2}
}

func TestThresholds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		samples []Outcome
		open    bool
	}{
		{"consecutive before minimum", []Outcome{Failure, Failure, Ignore, Failure}, true},
		{"rate alone", []Outcome{Failure, Success, Failure, Success}, true},
		{"below minimum", []Outcome{Failure, Success, Failure, Ignore}, false},
		{"success resets streak", []Outcome{Success, Failure, Success, Success, Failure}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBreaker(testConfig())
			now := time.Now()
			for _, o := range tc.samples {
				g, ok := b.Acquire(now)
				if !ok {
					t.Fatal("opened early")
				}
				b.Record(g, o, now)
			}
			if b.Available(now) == tc.open {
				t.Fatal("wrong breaker state")
			}
		})
	}
}

func TestRollingExpiry(t *testing.T) {
	c := testConfig()
	b := NewBreaker(c)
	now := time.Now()
	b.Record(0, Failure, now)
	now = now.Add(c.EvaluationWindow)
	for _, o := range []Outcome{Success, Failure, Success} {
		if b.Record(0, o, now) {
			t.Fatal("counted expired sample")
		}
	}
	if !b.Record(0, Failure, now) {
		t.Fatal("missed rate threshold")
	}
}

func TestHalfOpenBatch(t *testing.T) {
	c := testConfig()
	b := NewBreaker(c)
	now := time.Now()
	for range c.FailureThreshold {
		b.Record(0, Failure, now)
	}
	if _, ok := b.Acquire(now.Add(c.Cooldown - time.Nanosecond)); ok {
		t.Fatal("admitted before cooldown")
	}
	now = now.Add(c.Cooldown)
	g, ok := b.Acquire(now)
	if !ok {
		t.Fatal("no trial")
	}
	if _, ok := b.Acquire(now); !ok || b.Available(now) {
		t.Fatal("trial count")
	}
	b.Record(0, Success, now)
	b.Record(g, Success, now)
	if b.Available(now) {
		t.Fatal("closed while another trial pending")
	}
	if !b.Record(g, Failure, now) || b.Available(now) {
		t.Fatal("trial failure did not reopen circuit")
	}
	now = now.Add(c.Cooldown)
	next, ok := b.Acquire(now)
	if !ok {
		t.Fatal("no second trial")
	}
	b.Record(next, Ignore, now)
	if b.activeProbes != 0 || b.openUntil.IsZero() {
		t.Fatal("cancellation should release trial only")
	}
	next, _ = b.Acquire(now)
	b.Record(next, Success, now)
	b.Record(g, Failure, now)
	if !b.openUntil.IsZero() || b.consecutive != 0 {
		t.Fatal("successful recovery failed to reset state")
	}
}
