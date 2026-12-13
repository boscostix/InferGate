package ratelimit

import (
	"crypto/rand"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// Use separate connections and a fresh tenant for every test. Never flush a
// shared database. Bucket and reservation keys clean themselves up by TTL.
func replica(t *testing.T, tenant string, rpm, tpm int) *Limiter {
	t.Helper()
	addr := os.Getenv("INFERGATE_TEST_REDIS_ADDRESS")
	if addr == "" {
		t.Skip("set INFERGATE_TEST_REDIS_ADDRESS for Redis integration tests")
	}
	c := redis.NewClient(&redis.Options{Addr: addr, PoolSize: 8, MaxActiveConns: 8, MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	return New(c, tenant, rpm, tpm, time.Minute)
}

func TestConcurrentBuckets(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rpm, tpm int
	}{
		{"requests", 10, 1000}, {"tokens", 1000, 100}, {"both", 10, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant := rand.Text()
			replicas := []*Limiter{replica(t, tenant, tc.rpm, tc.tpm), replica(t, tenant, tc.rpm, tc.tpm)}
			var wg sync.WaitGroup
			var admitted atomic.Int64
			start := make(chan struct{})
			for i := range 200 {
				wg.Go(func() {
					<-start
					_, err := replicas[i%2].Reserve(t.Context(), 10, true)
					var limit *LimitError
					if err == nil {
						admitted.Add(1)
					} else if !errors.As(err, &limit) || limit.RetryAfterSeconds <= 0 {
						t.Errorf("unexpected rejection: %v", err)
					}
				})
			}
			close(start)
			wg.Wait()
			if got := admitted.Load(); got != 10 {
				t.Fatalf("admitted %d, want 10", got)
			}
		})
	}
}

func TestAtomicDebitsAndDuplicateRefund(t *testing.T) {
	ctx := t.Context()
	l := replica(t, rand.Text(), 2, 100)
	r, err := l.Reserve(ctx, 90, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve(ctx, 11, true); err == nil {
		t.Fatal("accepted over quota")
	}
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			used := 70
			if err := r.Reconcile(ctx, &used); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := l.Reserve(ctx, 35, true); err == nil {
		t.Fatal("duplicate refund")
	}
	if _, err := l.Reserve(ctx, 20, true); err != nil {
		t.Fatalf("TPM denial charged RPM: %v", err)
	}
	if _, err := l.Reserve(ctx, 10, true); err == nil {
		t.Fatal("accepted over RPM")
	}
	if _, err := l.Reserve(ctx, 10, false); err != nil {
		t.Fatalf("RPM denial charged TPM: %v", err)
	}
}

func TestDebtAndRefill(t *testing.T) {
	ctx := t.Context()
	l := replica(t, rand.Text(), 2, 60)
	r, err := l.Reserve(ctx, 10, true)
	if err != nil {
		t.Fatal(err)
	}
	actual := 180
	if err := r.Reconcile(ctx, &actual); err != nil {
		t.Fatal(err)
	}
	_, err = l.Reserve(ctx, 1, true)
	var limit *LimitError
	if !errors.As(err, &limit) || limit.RetryAfterSeconds < 120 {
		t.Fatalf("wrong debt wait: %+v", limit)
	}
	key := l.prefix + "buckets"
	if ttl := l.client.PTTL(ctx, key).Val(); ttl < 180*time.Second {
		t.Fatal("debt expires before refill", ttl)
	}
	// Advance elapsed server time without sleeping.
	if err := l.client.HIncrBy(ctx, key, "at", -122000).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve(ctx, 2, true); err != nil {
		t.Fatal("failed to refill", err)
	}
}

func TestUnknownAndExpiredReservations(t *testing.T) {
	ctx := t.Context()
	for _, expire := range []bool{false, true} {
		l := replica(t, rand.Text(), 10, 10)
		r, err := l.Reserve(ctx, 10, true)
		if err != nil {
			t.Fatal(err)
		}
		key := l.prefix + "reservation:" + r.id
		if expire {
			if err := l.client.Del(ctx, key).Err(); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := r.Reconcile(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if got := l.client.Get(ctx, key).Val(); got != "unknown:10" {
				t.Fatalf("missing usage classification: %q", got)
			}
		}
		zero := 0
		if err := r.Reconcile(ctx, &zero); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Reserve(ctx, 1, true); err == nil {
			t.Fatal("unsafe refund")
		}
	}
}

func TestLongDebtWait(t *testing.T) {
	l := replica(t, rand.Text(), 1, 2)
	r, err := l.Reserve(t.Context(), 1, true)
	if err != nil {
		t.Fatal(err)
	}
	total := MaxUnits
	if err := r.Reconcile(t.Context(), &total); err != nil {
		t.Fatal(err)
	}
	_, err = l.Reserve(t.Context(), 1, true)
	var limit *LimitError
	if !errors.As(err, &limit) || limit.RetryAfterSeconds < 29_999_999_960 {
		t.Fatalf("overflowed wait: %+v", limit)
	}
}

func TestReservationBounds(t *testing.T) {
	// An impossible reservation must never spend either budget. Even a full
	// refill would not help, so do not send a misleading Retry-After.
	l := New(nil, "example", 1, 20, time.Minute)
	_, err := l.Reserve(t.Context(), 21, true)
	var limit *LimitError
	if !errors.As(err, &limit) || limit.RetryAfterSeconds != 0 {
		t.Fatalf("wrong oversized rejection: %v", err)
	}
	if _, err := l.Reserve(t.Context(), 0, true); err == nil {
		t.Error("accepted zero estimate")
	}
}

func TestTenantIsolationAndInvalidUsage(t *testing.T) {
	ctx := t.Context()
	a, b := replica(t, rand.Text(), 1, 10), replica(t, rand.Text(), 1, 10)
	r, err := a.Reserve(ctx, 10, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{-1, MaxUnits + 1} {
		if err := r.Reconcile(ctx, &n); err == nil {
			t.Error("accepted out-of-range usage")
		}
	}
	if _, err := a.Reserve(ctx, 1, false); err == nil {
		t.Fatal("invalid settlement changed the balance")
	}
	if _, err := b.Reserve(ctx, 10, true); err != nil {
		t.Fatalf("unrelated tenant denied: %v", err)
	}
}
