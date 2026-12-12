package provider

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAdapters(t *testing.T) {
	for _, kind := range []string{"openai", "ollama"} {
		t.Run(kind, func(t *testing.T) {
			key := rand.Text()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					if kind == "openai" && r.URL.Path != "/v1/models" || kind == "ollama" && r.URL.Path != "/api/tags" {
						t.Error("wrong health path")
					}
					return
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body["model"] != "resolved" || body["stream"] != false || body["messages"] == nil {
					t.Error("incorrect common fields")
				}
				if kind == "openai" {
					if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+key || body["max_completion_tokens"] != float64(5) || body["max_tokens"] != nil || body["temperature"] != float64(0) {
						t.Error("wrong OpenAI request")
					}
					_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
				} else {
					opts, _ := body["options"].(map[string]any)
					if r.URL.Path != "/api/chat" || opts["num_predict"] != float64(5) || opts["temperature"] != float64(0) {
						t.Error("wrong Ollama request")
					}
					_, _ = fmt.Fprint(w, `{"done":true,"message":{"role":"assistant"},"prompt_eval_count":2,"eval_count":1}`)
				}
			}))
			defer server.Close()
			p, err := NewHTTP(kind, kind, server.URL, key, time.Second, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.HealthCheck(t.Context()); err != nil {
				t.Fatal(err)
			}
			limit, temp := 5, 0.0
			out, err := p.Complete(t.Context(), Request{Model: "resolved", MaxTokens: &limit, Temperature: &temp, Messages: []Message{{Role: "user"}}})
			if err != nil || out.Usage.Total != 3 || out.Model != "resolved" || out.ID == "" || out.Choices[0].FinishReason != "stop" {
				t.Fatal("bad response", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := p.Complete(ctx, Request{}); !errors.Is(err, context.Canceled) {
				t.Error("lost cancellation")
			}
		})
	}
}

func TestRegistry(t *testing.T) {
	reg := NewRegistry()
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			id := fmt.Sprint(i)
			p, err := NewHTTP(id, "mock", "http://localhost", "", time.Second, 5)
			if err != nil {
				t.Error(err)
				return
			}
			if err := reg.Register(Entry{Provider: p, Enabled: i%2 == 0, Weight: 3, MaxConcurrency: 1}); err != nil {
				t.Error(err)
			}
			if err := reg.Bind("auto", id, "model"); err != nil {
				t.Error(err)
			}
			if e, ok := reg.Lookup(id); !ok || e.Weight != 3 {
				t.Error("lookup failed")
			}
			_ = reg.Models()
		})
	}
	wg.Wait()
	candidates, err := reg.Candidates("auto", Capabilities{Chat: true})
	if err != nil || len(candidates) != 12 {
		t.Fatal("wrong candidate count")
	}
	if _, err := reg.Candidates("auto", Capabilities{Streaming: true}); err != nil {
		t.Error("expected streaming capability")
	}
}
