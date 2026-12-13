package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/mock"
	"github.com/boscostix/InferGate/internal/provider"
)

// Each upstream runs on a real listener. Two mappings for the first provider
// verify that a retry excludes all of its models.
func failoverGateway(t *testing.T, cfg config.Config, upstreams ...http.Handler) (http.Handler, []atomic.Int32) {
	t.Helper()
	cfg.Routing.DefaultStrategy = "round_robin"
	counts := make([]atomic.Int32, len(upstreams))
	reg := provider.NewRegistry()
	for i, h := range upstreams {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counts[i].Add(1)
			h.ServeHTTP(w, r)
		}))
		t.Cleanup(s.Close)
		name := fmt.Sprintf("p%d", i)
		p, err := provider.NewHTTP(name, "mock", s.URL, "", time.Second, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(provider.Entry{Provider: p, Enabled: true, Weight: 1, MaxConcurrency: 5}); err != nil {
			t.Fatal(err)
		}
		if err := reg.Bind("auto", name, name); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := reg.Bind("auto", name, "alternate"); err != nil {
				t.Fatal(err)
			}
		}
	}
	return Router(func() bool { return true }, NewChat(reg, cfg, "", nil)), counts
}

func failoverConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.Load("../../configs/gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Resilience.InitialBackoff = time.Millisecond
	return cfg
}

func reject(code int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code == 429 {
			w.Header().Set("Retry-After", "60")
		}
		w.WriteHeader(code)
	})
}

func TestFailover(t *testing.T) {
	good := mock.Handler(mock.Config{Tokens: 1, Rate: 100})
	for _, body := range []string{requestBody, streamBody} {
		for _, status := range []int{400, 401, 403, 404, 408, 429, 500, 502, 503, 504} {
			cfg := failoverConfig(t)
			h, calls := failoverGateway(t, cfg, reject(status), good)
			w := call(h, body, "")
			if calls[0].Load() != 1 {
				t.Fatal("replayed on same provider")
			}
			if status < 500 && status != 408 && status != 429 {
				if w.Code != status || calls[1].Load() != 0 {
					t.Fatalf("retried client error %d", status)
				}
				continue
			}
			if w.Code != 200 || calls[1].Load() != 1 || !strings.Contains(w.Body.String(), `"model":"p1"`) {
				t.Fatalf("failed to route past %d", status)
			}
			if body == streamBody && strings.Count(w.Body.String(), "[DONE]") != 1 {
				t.Fatal("missing terminal event")
			}
		}
	}
}

func TestAttemptBudget(t *testing.T) {
	for _, limit := range []int{1, 2, 3} {
		cfg := failoverConfig(t)
		cfg.Resilience.MaxAttempts = limit
		h, calls := failoverGateway(t, cfg, reject(500), reject(503), reject(504))
		w := call(h, requestBody, "")
		if want := []int{500, 503, 504}[limit-1]; w.Code != want {
			t.Errorf("got %d, want %d", w.Code, want)
		}
		if int(calls[0].Load()+calls[1].Load()+calls[2].Load()) != limit {
			t.Fatal("incorrect attempt count")
		}
	}
	cfg := failoverConfig(t)
	cfg.Server.RequestTimeout = time.Second
	cfg.Resilience.InitialBackoff = 3 * time.Second
	cfg.Resilience.MaxBackoff = 3 * time.Second
	h, calls := failoverGateway(t, cfg, reject(500), reject(503))
	if w := call(h, requestBody, ""); w.Code != 500 || calls[1].Load() != 0 {
		t.Fatal("retried beyond deadline")
	}
}

func TestStreamCommitBoundary(t *testing.T) {
	good := mock.Handler(mock.Config{Tokens: 1, Rate: 100})
	for _, tc := range []struct {
		name, partial string
		allow         bool
		status        int
		backup        int32
	}{
		{"ambiguous", "", false, 503, 0},
		{"opt-in", "", true, 200, 1},
		{"content committed", firstChunk, true, 200, 0},
		{"role committed", "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n", true, 200, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := failoverConfig(t)
			cfg.Resilience.RetryAmbiguous = tc.allow
			broken := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, tc.partial+"data: {\n\n")
			})
			h, calls := failoverGateway(t, cfg, broken, good)
			w := call(h, streamBody, "")
			if w.Code != tc.status || calls[1].Load() != tc.backup {
				t.Fatalf("got status %d and %d replays", w.Code, calls[1].Load())
			}
			if tc.partial != "" && (strings.Contains(w.Body.String(), "[DONE]") || strings.Contains(w.Body.String(), `"error"`)) {
				t.Fatal("corrupted partial response")
			}
		})
	}
}
