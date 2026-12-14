package reliability

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/api"
	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/provider"
)

// The client completes its upload and stops reading. A continuous upstream
// fills the TCP buffers, forcing the gateway's per-write deadline to fire.
func TestSlowReaderCutoff(t *testing.T) {
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(canceled)
		w.Header().Set("Content-Type", "text/event-stream")
		event := `data: {"choices":[{"index":0,"delta":{"content":"` + strings.Repeat("x", 16000) + `"},"finish_reason":null}]}` + "\n\n"
		for {
			if _, err := io.WriteString(w, event); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			default:
			}
		}
	}))
	defer upstream.Close()
	cfg, err := config.Load("../../configs/gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.WriteTimeout = 100 * time.Millisecond
	cfg.Server.RequestTimeout = 5 * time.Second
	cfg.Server.MaxConcurrent = 1
	cfg.Server.MaxQueue = 0
	reg := provider.NewRegistry()
	p, err := provider.NewHTTP("slow-check", "mock", upstream.URL, "", 5*time.Second, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(provider.Entry{Provider: p, Enabled: true, Weight: 1, MaxConcurrency: 1}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Bind("auto", "slow-check", "mock"); err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(api.Router(func() bool { return true }, api.NewChat(reg, cfg, "", nil)))
	defer gateway.Close()
	connection, err := net.DialTimeout("tcp", gateway.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if tcp, ok := connection.(*net.TCPConn); ok {
		if err := tcp.SetReadBuffer(1024); err != nil {
			t.Fatal(err)
		}
	}
	body := `{"model":"auto","messages":[{"role":"user","content":"x"}],"stream":true,"max_tokens":1}`
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	if _, err := fmt.Fprintf(connection, "POST /v1/chat/completions HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("slow client outlasted write cutoff")
	}
	elapsed := time.Since(start)
	runtime.GC()
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > before.HeapAlloc+16<<20 {
		t.Fatal("retained heap grew beyond 16 MiB during one stalled stream")
	}
	t.Logf("write_deadline_ms=100 upstream_canceled_ms=%.3f heap_before_bytes=%d heap_after_gc_bytes=%d total_allocated_bytes=%d", float64(elapsed.Microseconds())/1000, before.HeapAlloc, after.HeapAlloc, after.TotalAlloc-before.TotalAlloc)
}
