package mock

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMockSettings(t *testing.T) {
	data, err := os.ReadFile("../../configs/mock.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	c.Failure, c.RateLimit, c.Unavailable, c.Timeout = .1, .2, .3, .1
	const body = `{"model":"mock","messages":[{"role":"user","content":"x"}]}`
	c.First, c.Tokens, c.TimeoutMS = 0, 1, 1
	a, b := Handler(c), Handler(c)
	seen := map[int]bool{}
	for range 100 {
		var last int
		for _, h := range []http.Handler{a, b} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
			if last != 0 && last != w.Code {
				t.Fatal("seed did not reproduce the same status sequence")
			}
			last = w.Code
			seen[last] = true
		}
	}
	for _, status := range []int{200, 429, 500, 503, 504} {
		if !seen[status] {
			t.Errorf("missing %d", status)
		}
	}
	for _, invalid := range []string{"tokens_per_second: 0", "failure_probability: -1", "slow_probability: 2", "timeout_ms: -1"} {
		field, _, _ := strings.Cut(invalid, ":")
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "  "+field+":") {
				lines[i] = "  " + invalid
			}
		}
		if _, err := Load(strings.NewReader(strings.Join(lines, "\n"))); err == nil {
			t.Error("accepted", invalid)
		}
	}
}

func TestMockStream(t *testing.T) {
	for _, disconnect := range []float64{0, 1} {
		s := httptest.NewServer(Handler(Config{Tokens: 4, Rate: 1000, Disconnect: disconnect, Slow: 1, SlowRate: 200}))
		client := s.Client()
		client.Timeout = 2 * time.Second
		resp, err := client.Post(s.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"mock","messages":[{"role":"user","content":"x"}],"stream":true}`))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		s.Close()
		if !strings.Contains(string(data), "chat.completion.chunk") {
			t.Error("missing chunk")
		}
		done := strings.Contains(string(data), "[DONE]")
		if disconnect == 1 && (err == nil || done) || disconnect == 0 && (err != nil || !done) {
			t.Error("wrong stream termination")
		}
	}
}
