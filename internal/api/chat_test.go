package api

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/mock"
	"github.com/boscostix/InferGate/internal/provider"
)

const requestBody = `{"model":"auto","messages":[{"role":"user","content":"x"}],"max_tokens":2,"temperature":0,"stream":false}`

func gateway(t *testing.T, h http.Handler, key string, timeout time.Duration) http.Handler {
	t.Helper()
	upstream := httptest.NewServer(h)
	t.Cleanup(upstream.Close)
	t.Setenv("INFERGATE_MOCK_URL", upstream.URL)
	cfg, err := config.Load("../../configs/gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := cfg.Registry()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.RequestTimeout = timeout
	cfg.Limits.Body = 512
	cfg.Limits.Tokens = 8
	return Router(func() bool { return true }, NewChat(reg, cfg, key, nil))
}

func call(h http.Handler, body, key string) *httptest.ResponseRecorder {
	method, path := "POST", "/v1/chat/completions"
	if body == "" {
		method, path = "GET", "/v1/models"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestGateway(t *testing.T) {
	key := rand.Text()
	h := gateway(t, mock.Handler(mock.Config{Tokens: 5, Rate: 1000}), key, time.Second)
	for _, body := range []string{"", requestBody} {
		if w := call(h, body, ""); w.Code != 401 {
			t.Fatalf("missing authentication: %d", w.Code)
		}
	}
	w := call(h, "", key)
	var list struct {
		Object string
		Data   []struct{ ID string }
	}
	if json.Unmarshal(w.Body.Bytes(), &list) != nil || list.Object != "list" || len(list.Data) != 1 || list.Data[0].ID != "auto" {
		t.Fatal("unexpected models")
	}
	var last string
	for range 2 {
		w = call(h, requestBody, key)
		var out provider.Response
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Model != "mock-model" || out.Object != "chat.completion" || out.Created <= 0 || !strings.HasPrefix(out.ID, "chatcmpl-") || out.ID == last {
			t.Fatalf("bad completion, status %d", w.Code)
		}
		if len(out.Choices) != 1 || out.Choices[0].FinishReason != "length" || out.Usage.Total != 3 || out.Usage.Completion != 2 {
			t.Fatal("incorrect completion or token usage")
		}
		last = out.ID
	}
}

func TestInvalidRequests(t *testing.T) {
	h := gateway(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { t.Error("unexpected upstream call") }), "", time.Second)
	for _, body := range []string{"{", "{}", requestBody + "{}", strings.Repeat(" ", 513) + requestBody,
		strings.Replace(requestBody, "user", "unknown", 1), strings.Replace(requestBody, "false", "9", 1),
		strings.Replace(requestBody, ":2", ":9", 1),
		strings.Replace(requestBody, "temperature", "other", 1), strings.Replace(requestBody, ":0", ":3", 1)} {
		if w := call(h, body, ""); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_request_error") {
			t.Errorf("expected invalid request, got %d", w.Code)
		}
	}
	for alias, code := range map[string]int{"missing": 404, "local": 503} {
		if w := call(h, strings.Replace(requestBody, "auto", alias, 1), ""); w.Code != code {
			t.Errorf("got %d want %d", w.Code, code)
		}
	}
}

func TestUpstreamErrors(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 429, 500, 503, 504} {
		h := gateway(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "private detail", code) }), "", time.Second)
		w := call(h, requestBody, "")
		if w.Code != code || !json.Valid(w.Body.Bytes()) || strings.Contains(w.Body.String(), "private detail") {
			t.Errorf("unexpected error for %d", code)
		}
	}
	h := gateway(t, mock.Handler(mock.Config{Timeout: 1, TimeoutMS: 1000}), "", 30*time.Millisecond)
	if w := call(h, requestBody, ""); w.Code != 504 {
		t.Errorf("got %d want timeout", w.Code)
	}
}
