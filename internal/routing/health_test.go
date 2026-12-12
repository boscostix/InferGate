package routing

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
)

func TestProbesDuringSaturation(t *testing.T) {
	var healthy atomic.Bool
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			if !healthy.Load() {
				w.WriteHeader(503)
			}
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	}))
	defer upstream.Close()
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	p, err := provider.NewHTTP("a", "mock", upstream.URL, "", time.Second*4, 1)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = p.Complete(ctx, provider.Request{}) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("request never started")
	}
	r := router(RoundRobin{})
	done := make(chan struct{})
	go func() { defer close(done); r.Monitor(ctx, p, 50*time.Millisecond) }()
	for _, want := range []bool{false, true} {
		healthy.Store(want)
		for {
			r.mu.Lock()
			observed := !r.state("a").Unhealthy
			r.mu.Unlock()
			if observed == want {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("health probe blocked by inference")
			case <-time.After(time.Millisecond):
			}
		}
	}
	stop()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("probe did not stop")
	}
}
