package api

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/mock"
	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/redis/go-redis/v9"
)

func TestEstimatedAndReportedTokens(t *testing.T) {
	max := 7
	req := provider.Request{MaxTokens: &max, Messages: []provider.Message{{Content: "12345"}, {Content: "x"}}}
	if estimate(req) != 10 {
		t.Error("estimate should round up separately for every message")
	}
	for _, usage := range []provider.Usage{{}, {Prompt: 1}, {Completion: 2}, {Prompt: 3, Total: 2}, {Total: -1}} {
		if reported(usage) != nil {
			t.Error("accepted unknown usage")
		}
	}
	if used := reported(provider.Usage{Prompt: 1, Completion: 2}); used == nil || *used != 3 {
		t.Error("did not sum counters")
	}
}

func quotaGateway(t *testing.T, cfg config.Config, client *redis.Client, upstreams ...http.Handler) http.Handler {
	t.Helper()
	cfg.Routing.DefaultStrategy = "round_robin"
	reg := provider.NewRegistry()
	for i, h := range upstreams {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		id := fmt.Sprint(i)
		a, err := provider.NewHTTP(id, "mock", s.URL, "", time.Second, 100)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(provider.Entry{Provider: a, Enabled: true, Weight: 1, MaxConcurrency: 100}); err != nil {
			t.Fatal(err)
		}
		if err := reg.Bind("auto", id, id); err != nil {
			t.Fatal(err)
		}
	}
	q := cfg.RateLimiting
	limiter := ratelimit.New(client, q.Tenant, q.RPM, q.TPM, cfg.Server.RequestTimeout)
	return Router(func() bool { return true }, NewChat(reg, cfg, "", limiter))
}

func quotaConfig(t *testing.T, rpm, tpm int) config.Config {
	t.Helper()
	cfg := failoverConfig(t)
	cfg.RateLimiting = config.RateLimiting{Enabled: true, FailClosed: true, Tenant: rand.Text(), RPM: rpm, TPM: tpm}
	cfg.Redis.Timeout = 3 * time.Second
	return cfg
}

func redisClient(t *testing.T) *redis.Client {
	t.Helper()
	addr := os.Getenv("INFERGATE_TEST_REDIS_ADDRESS")
	if addr == "" {
		t.Skip("set INFERGATE_TEST_REDIS_ADDRESS for Redis integration tests")
	}
	c := redis.NewClient(&redis.Options{Addr: addr, PoolSize: 8, MaxActiveConns: 8, MaxRetries: -1, ContextTimeoutEnabled: true})
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestRedisUnavailable(t *testing.T) {
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
	_ = c.Close()
	h := quotaGateway(t, quotaConfig(t, 1, 100), c, reject(500))
	for range 110 {
		if w := call(h, requestBody, ""); w.Code != 503 || w.Header().Get("Retry-After") != "" {
			t.Fatalf("wrong Redis error %d", w.Code)
		}
	}
}

// Each replica runs an independent gateway, registry, router and Redis pool.
// 100 concurrent requests cost three tokens each, and no refill can fund
// another admission during this sub-second burst.
func TestSharedQuota(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rpm, tpm int
	}{
		{"rpm", 5, 500}, {"tpm", 500, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := quotaConfig(t, tc.rpm, tc.tpm)
			var attempts atomic.Int64
			mockServer := mock.Handler(mock.Config{Tokens: 2, Rate: 1000})
			upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { attempts.Add(1); mockServer.ServeHTTP(w, r) })
			gateways := []http.Handler{quotaGateway(t, cfg, redisClient(t), upstream), quotaGateway(t, cfg, redisClient(t), upstream)}
			var wg sync.WaitGroup
			var admitted atomic.Int64
			start := make(chan struct{})
			for i := range 100 {
				wg.Go(func() {
					<-start
					w := call(gateways[i%2], requestBody, "")
					if w.Code == 200 {
						admitted.Add(1)
						return
					}
					retry, _ := strconv.Atoi(w.Header().Get("Retry-After"))
					if w.Code != 429 || retry <= 0 {
						t.Errorf("unexpected rejection %d", w.Code)
					}
				})
			}
			close(start)
			wg.Wait()
			t.Logf("100 requests across two replicas: admitted %d, upstream attempts %d", admitted.Load(), attempts.Load())
			if admitted.Load() != 5 || attempts.Load() != 5 {
				t.Error("shared admission mismatch")
			}
		})
	}
}

func TestAttemptQuotas(t *testing.T) {
	good := mock.Handler(mock.Config{Tokens: 1, Rate: 100})
	for _, body := range []string{requestBody, streamBody} {
		// A failed first attempt retains 3 tokens. The second reserves 3 and
		// reports 2. Only one request should be billed for the two attempts.
		cfg := quotaConfig(t, 1, 6)
		client := redisClient(t)
		h := quotaGateway(t, cfg, client, reject(500), good)
		if w := call(h, body, ""); w.Code != 200 {
			t.Fatalf("wrong retry status %d", w.Code)
		}
		l := ratelimit.New(client, cfg.RateLimiting.Tenant, 1, 6, time.Minute)
		if _, err := l.Reserve(t.Context(), 1, false); err != nil {
			t.Fatalf("missing refund: %v", err)
		}
		if _, err := l.Reserve(t.Context(), 1, false); err == nil {
			t.Fatal("refunded unknown attempt")
		}
		cfg = quotaConfig(t, 5, 5)
		h = quotaGateway(t, cfg, redisClient(t), reject(500), good)
		if w := call(h, body, ""); w.Code != 429 {
			t.Fatalf("allowed unfunded retry: %d", w.Code)
		}
	}
}
