package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/provider"
	"go.uber.org/goleak"
)

var streamBody = strings.Replace(requestBody, "false", "true", 1)

const firstChunk = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"1\"}}]}\n\n"
const lastChunk = "data: {\"choices\":[{\"delta\":{\"content\":\"2\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"

func postStream(t *testing.T, s *httptest.Server) *http.Response {
	t.Helper()
	client := s.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Post(s.URL+"/v1/chat/completions", "application/json", strings.NewReader(streamBody))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		_ = resp.Body.Close()
		t.Fatalf("expected streaming response, got %d", resp.StatusCode)
	}
	return resp
}

func TestStreamFlushAndOrder(t *testing.T) {
	release := make(chan struct{})
	h := gateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, firstChunk)
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, lastChunk)
		case <-r.Context().Done():
		}
	}), "", 3*time.Second)
	server := httptest.NewServer(h)
	defer server.Close()
	resp := postStream(t, server)
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	var id string
	for i := 1; i <= 2; i++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		var ch chunk
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ch) != nil || ch.Object != "chat.completion.chunk" || ch.Model != "mock-model" || ch.Created <= 0 || ch.ID == "" {
			t.Fatal("missing chunk metadata")
		}
		if sep, err := reader.ReadString('\n'); err != nil || sep != "\n" {
			t.Fatal("missing SSE separator")
		}
		choice := ch.Choices[0]
		if choice.Delta.Content != fmt.Sprint(i) {
			t.Fatal("wrong token order")
		}
		if i == 1 {
			if choice.Finish != nil || choice.Delta.Role != "assistant" {
				t.Fatal("wrong initial choice")
			}
			id = ch.ID
			// The provider cannot finish until the client actually receives the first event.
			close(release)
		} else if id != ch.ID || choice.Finish == nil || *choice.Finish != "stop" {
			t.Fatal("wrong final choice")
		}
	}
	if rest, err := io.ReadAll(reader); err != nil || string(rest) != "data: [DONE]\n\n" {
		t.Fatal("missing terminal marker")
	}
}

func TestRepeatedStreamDisconnect(t *testing.T) {
	existing := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, existing) })
	canceled := make(chan struct{}, 1)
	h := gateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, firstChunk)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		canceled <- struct{}{}
	}), "", 5*time.Second)
	server := httptest.NewServer(h)
	defer server.Close()
	for range 20 {
		resp := postStream(t, server)
		_ = resp.Body.Close()
		select {
		case <-canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("client disconnect did not cancel upstream")
		}
	}
}

func TestStreamErrors(t *testing.T) {
	for _, tc := range []struct {
		data string
		code int
	}{
		{"data: {\n\n", 503}, {firstChunk + "data: {\n\n", 200}, {firstChunk, 200},
	} {
		h := gateway(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.data) }), "", time.Second)
		w := call(h, streamBody, "")
		if w.Code != tc.code || strings.Contains(w.Body.String(), "[DONE]") {
			t.Fatal("failed stream signaled success")
		}
		if tc.code == 503 && !json.Valid(w.Body.Bytes()) {
			t.Fatal("missing JSON error before first event")
		}
	}
}

func TestAdmissionQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := Chat{slots: make(chan struct{}, 1), queueTimeout: time.Second}
		if err := c.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"cancel", "timeout", "release"} {
			ctx, cancel := context.WithCancel(t.Context())
			result := make(chan error, 1)
			go func() { result <- c.acquire(ctx) }()
			synctest.Wait()
			switch mode {
			case "cancel":
				cancel()
				if err := <-result; !errors.Is(err, context.Canceled) {
					t.Fatal("cancellation lost")
				}
			case "timeout":
				if err := <-result; err == nil || provider.Normalize(err).Status != 503 {
					t.Fatal("missing queue timeout")
				}
			case "release":
				<-c.slots
				if err := <-result; err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			if len(c.slots) != 1 {
				t.Fatal("leaked capacity")
			}
		}
	})
}

func TestConcurrentLimits(t *testing.T) {
	for _, tc := range []struct {
		name             string
		global, upstream int
	}{
		{"gateway", 1, 2}, {"provider", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, firstChunk)
				w.(http.Flusher).Flush()
				select {
				case <-release:
					_, _ = io.WriteString(w, lastChunk)
				case <-r.Context().Done():
				}
			}))
			defer upstream.Close()
			t.Setenv("INFERGATE_MOCK_URL", upstream.URL)
			cfg, err := config.Load("../../configs/gateway.example.yaml")
			if err != nil {
				t.Fatal(err)
			}
			cfg.Server.MaxConcurrent = tc.global
			cfg.Server.MaxQueue = 0
			cfg.Providers[0].MaxConcurrency = tc.upstream
			cfg.Server.RequestTimeout = 3 * time.Second
			reg, err := cfg.Registry()
			if err != nil {
				t.Fatal(err)
			}
			h := Router(func() bool { return true }, NewChat(reg, cfg, "", nil))
			server := httptest.NewServer(h)
			defer server.Close()
			resp := postStream(t, server)
			defer func() { _ = resp.Body.Close() }()
			for _, body := range []string{requestBody, streamBody} {
				if w := call(h, body, ""); w.Code != 503 || !strings.Contains(w.Body.String(), "overloaded") {
					t.Fatal("admitted excess request")
				}
			}
			close(release)
			if _, err := io.Copy(io.Discard, resp.Body); err != nil {
				t.Fatal(err)
			}
			if w := call(h, streamBody, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "[DONE]") {
				t.Fatal("failed to release slot")
			}
		})
	}
}

// A net.Pipe has no socket buffer. With no reader even the first write must
// block until the gateway's downstream write deadline expires.
type stalledWriter struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (w stalledWriter) SetWriteDeadline(t time.Time) error { return w.conn.SetWriteDeadline(t) }
func (w stalledWriter) Write(data []byte) (int, error)     { return w.conn.Write(data) }

func TestStalledClient(t *testing.T) {
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, firstChunk)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(canceled)
	}))
	defer upstream.Close()
	p, err := provider.NewHTTP("mock", "mock", upstream.URL, "", 5*time.Second, 1)
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	defer func() { _ = client.Close(); _ = server.Close() }()
	c := Chat{writeTimeout: 20 * time.Millisecond}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		_, _ = c.stream(ctx, stalledWriter{httptest.NewRecorder(), server}, p, provider.Request{Model: "auto"}, nil)
		close(done)
	}()
	timeout := time.After(2 * time.Second)
	for _, ch := range []chan struct{}{done, canceled} {
		select {
		case <-ch:
		case <-timeout:
			t.Fatal("stalled write did not release upstream promptly")
		}
	}
}

func TestQueuedDisconnect(t *testing.T) {
	cfg, err := config.Load("../../configs/gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.MaxConcurrent = 1
	cfg.Server.MaxQueue = 1
	cfg.Server.QueueTimeout = 5 * time.Second
	reg, err := cfg.Registry()
	if err != nil {
		t.Fatal(err)
	}
	chat := NewChat(reg, cfg, "", nil)
	// Hold the only active slot while the second request uploads and disconnects.
	chat.admitted <- struct{}{}
	chat.slots <- struct{}{}
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		chat.complete(w, r)
	}))
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: localhost\r\nContent-Length: %d\r\n\r\n%s", len(streamBody), streamBody); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(2 * time.Second)
	for len(chat.admitted) != 2 {
		select {
		case <-timeout:
			t.Fatal("request not admitted")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	h := Router(func() bool { return true }, chat)
	if w := call(h, streamBody, ""); w.Code != 503 || w.Header().Get("Connection") != "close" {
		t.Fatal("expected prompt rejection when queue full")
	}
	_ = conn.Close()
	select {
	case <-finished:
		if len(chat.admitted) != 1 {
			t.Fatal("leaked queue position")
		}
	case <-timeout:
		t.Fatal("client disconnect failed to release queue position")
	}
}
