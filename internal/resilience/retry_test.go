package resilience

import (
	"context"
	"math"
	"testing"
	"testing/synctest"
	"time"
)

func TestJitterBounds(t *testing.T) {
	p := RetryPolicy{InitialBackoff: 100 * time.Millisecond, MaxBackoff: 500 * time.Millisecond}
	for i, ms := range []int{100, 200, 400, 500, 500} {
		upper := time.Duration(ms) * time.Millisecond
		for range 100 {
			if d := p.delay(i + 1); d < upper/2 || d > upper {
				t.Fatalf("attempt %d delay %v", i+1, d)
			}
		}
	}
	p.MaxBackoff = math.MaxInt64
	if d := p.delay(math.MaxInt); d < math.MaxInt64/2 {
		t.Fatal("overflow")
	}
}

func TestRetryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := RetryPolicy{InitialBackoff: time.Second, MaxBackoff: time.Minute, MaxAttempts: 2}
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if p.Wait(ctx, 1) || p.Wait(t.Context(), 2) || time.Now() != start {
			t.Fatal("waited past retry budget")
		}
		ctx, cancel = context.WithCancel(t.Context())
		done := make(chan bool, 1)
		go func() { done <- p.Wait(ctx, 1) }()
		synctest.Wait()
		cancel()
		if <-done || time.Now() != start {
			t.Fatal("cancellation did not interrupt backoff")
		}
		if !p.Wait(t.Context(), 1) || time.Since(start) < 500*time.Millisecond {
			t.Fatal("backoff skipped")
		}
	})
}
