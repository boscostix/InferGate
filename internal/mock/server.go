package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
)

type server struct {
	Config
	mu  sync.Mutex
	rng *rand.Rand
}

func Handler(c Config) http.Handler {
	s := &server{Config: c, rng: rand.New(rand.NewSource(c.Seed))}
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	m.HandleFunc("POST /v1/chat/completions", s.chat)
	return m
}

func (s *server) sample() (int, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.rng.Float64()
	switch {
	case x < s.Failure:
		return 500, false, false
	case x < s.Failure+s.RateLimit:
		return 429, false, false
	case x < s.Failure+s.RateLimit+s.Unavailable:
		return 503, false, false
	case x < s.Failure+s.RateLimit+s.Unavailable+s.Timeout:
		return 504, false, false
	}
	return 200, s.rng.Float64() < s.Slow, s.rng.Float64() < s.Disconnect
}

func wait(ctx context.Context, d time.Duration) bool {
	if d == 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	var req provider.Request
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req) != nil || req.Validate(100000) != nil {
		http.Error(w, "invalid mock request", 400)
		return
	}
	ctx := r.Context()
	code, slow, disconnect := s.sample()
	if !wait(ctx, time.Duration(s.Latency)*time.Millisecond) {
		return
	}
	if code != 200 {
		if code == 504 && !wait(ctx, time.Duration(s.TimeoutMS)*time.Millisecond) {
			return
		}
		http.Error(w, http.StatusText(code), code)
		return
	}
	count, rate, reason := s.Tokens, s.Rate, "stop"
	if req.MaxTokens != nil && *req.MaxTokens < count {
		count = *req.MaxTokens
		reason = "length"
	}
	if slow {
		rate = s.SlowRate
	}
	interval := time.Second / time.Duration(rate)
	if !wait(ctx, time.Duration(s.First)*time.Millisecond) {
		return
	}
	out := provider.Response{Model: req.Model}
	out.Stamp()
	prompt := 0
	for _, m := range req.Messages {
		prompt += len(strings.Fields(m.Content))
	}
	out.Usage = provider.Usage{Prompt: prompt, Completion: count, Total: prompt + count}
	if req.Stream {
		s.stream(w, ctx, out, count, interval, disconnect, reason)
		return
	}
	if !wait(ctx, time.Duration(count-1)*interval) {
		return
	}
	out.Choices = []provider.Choice{{Message: provider.Message{Role: "assistant", Content: "mock" + strings.Repeat(" token", count-1)}, FinishReason: reason}}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *server) stream(w http.ResponseWriter, ctx context.Context, out provider.Response, count int, interval time.Duration, disconnect bool, reason string) {
	w.Header().Set("Content-Type", "text/event-stream")
	rc := http.NewResponseController(w)
	send := func(delta map[string]string, finish any) bool {
		chunk := map[string]any{"id": out.ID, "created": out.Created, "model": out.Model, "object": "chat.completion.chunk",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
		if finish != nil {
			chunk["usage"] = out.Usage
		}
		data, _ := json.Marshal(chunk)
		_, err := fmt.Fprintf(w, "data: %s\n\n", data)
		return err == nil && rc.Flush() == nil
	}
	for i := 0; i < count; i++ {
		delta := map[string]string{"content": " token"}
		if i == 0 {
			delta["role"] = "assistant"
			delta["content"] = "mock"
		} else if !wait(ctx, interval) {
			return
		}
		if !send(delta, nil) {
			return
		}
		if disconnect && i+1 == (count+1)/2 {
			panic(http.ErrAbortHandler)
		}
	}
	if send(map[string]string{}, reason) {
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}
}
