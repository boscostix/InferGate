package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestShutdown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    error
	}{
		{"drain", 3 * time.Second, nil},
		{"force close", 20 * time.Millisecond, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			draining := make(chan struct{})
			s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cancel()
				<-draining
				if tc.want != nil {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})}
			s.RegisterOnShutdown(func() { close(draining) })
			done := make(chan error, 1)
			go func() { done <- serve(ctx, s, ln, tc.timeout) }()
			client := http.Client{Timeout: 5 * time.Second}
			resp, err := client.Get("http://" + ln.Addr().String())
			if err == nil {
				if err := resp.Body.Close(); err != nil {
					t.Error(err)
				}
			}
			if tc.want == nil && (err != nil || resp.StatusCode != http.StatusNoContent) {
				t.Fatalf("request failed: %v, %v", resp, err)
			}
			if tc.want != nil && err == nil {
				t.Error("expected connection to close")
			}
			select {
			case err := <-done:
				if !errors.Is(err, tc.want) {
					t.Fatalf("shutdown: got %v, want %v", err, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown stalled")
			}
		})
	}
}
