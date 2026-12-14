package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/mock"
	"go.opentelemetry.io/otel"
	sdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestStreamTrace(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdk.NewTracerProvider(sdk.WithSpanProcessor(recorder))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	defer otel.SetTracerProvider(prev)
	cfg := failoverConfig(t)
	cfg.Telemetry.TracingEnabled = true
	cfg.Server.RequestTimeout = 3 * time.Second
	upstream := mock.Handler(mock.Config{Tokens: 1, Rate: 10})
	h, _ := failoverGateway(t, cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("tracestate") != "" || r.Header.Get("baggage") != "" {
			t.Error("leaked client metadata")
		}
		if r.Header.Get("traceparent") == "" {
			t.Error("missing trace context")
		}
		upstream.ServeHTTP(w, r)
	}))
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", completions, strings.NewReader(streamBody))
	req.Header.Set("traceparent", "00-1234567890abcdef1234567890abcdef-1234567890abcdef-01")
	req.Header.Set("tracestate", "vendor=private")
	req.Header.Set("baggage", "vendor=private")
	h.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "[DONE]") {
		t.Fatal("stream failed")
	}
	got := map[string]int{}
	var traceID string
	for _, span := range recorder.Ended() {
		got[span.Name()]++
		id := span.SpanContext().TraceID().String()
		if traceID != "" && traceID != id || id != "1234567890abcdef1234567890abcdef" {
			t.Error("trace not linked")
		}
		traceID = id
	}
	for _, name := range []string{"POST /v1/chat/completions", "authentication", "provider.selection", "provider.execution", "response.streaming", "time_to_first_token", "upstream.connection"} {
		if got[name] != 1 {
			t.Errorf("got %d spans for %s", got[name], name)
		}
	}
}
