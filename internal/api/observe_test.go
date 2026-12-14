package api

import (
	"bytes"
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/mock"
)

func scrape(h http.Handler) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	return w
}

func TestChatObservations(t *testing.T) {
	key := rand.Text()
	marker := rand.Text()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	h := gateway(t, mock.Handler(mock.Config{Tokens: 1, Rate: 100}), key, time.Second)
	for _, body := range []string{requestBody, streamBody} {
		w := call(h, strings.Replace(body, "\"x\"", "\""+marker+"\"", 1), key)
		if w.Code != 200 || w.Header().Get("X-Request-ID") == "" {
			t.Fatal("missing success or request ID")
		}
	}
	_ = call(h, requestBody, "")
	w := scrape(h)
	data := w.Body.String()
	if w.Code != 200 || !strings.Contains(logs.String(), `"event":"request_completed"`) {
		t.Fatal("missing telemetry")
	}
	for _, secret := range []string{key, marker} {
		if strings.Contains(data, secret) || strings.Contains(logs.String(), secret) {
			t.Fatal("sensitive value recorded")
		}
	}
	for _, want := range []string{
		`requests_total{status="200",strategy="adaptive"} 2`, `requests_total{status="401",strategy="adaptive"} 1`,
		`request_duration_seconds_count 3`, `gateway_overhead_seconds_count 3`,
		`time_to_first_token_seconds_count 1`, `tokens_consumed_total{provider="mock"} 4`,
		`active_streams 0`, `provider_attempts_total{provider="mock"} 2`, `provider_inflight_requests{provider="mock"} 0`,
		`provider_latency_seconds_count{provider="mock"} 2`, `circuit_breaker_state{provider="mock"} 0`,
	} {
		if !strings.Contains(data, "infergate_"+want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
}

func TestFailoverMetrics(t *testing.T) {
	cfg := failoverConfig(t)
	h, _ := failoverGateway(t, cfg, reject(500), mock.Handler(mock.Config{Tokens: 1, Rate: 100}))
	_ = call(h, requestBody, "")
	data := scrape(h).Body.String()
	for _, want := range []string{`infergate_provider_failovers_total{provider="p1"} 1`, `infergate_provider_failures_total{category="server_error",provider="p0"} 1`} {
		if !strings.Contains(data, want) {
			t.Errorf("missing %s", want)
		}
	}
	cfg.Telemetry.PrometheusEnabled = false
	h, _ = failoverGateway(t, cfg, reject(500))
	if scrape(h).Code != 404 {
		t.Fatal("metrics endpoint still enabled")
	}
}
