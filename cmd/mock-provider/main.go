package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/boscostix/InferGate/internal/mock"
)

func main() {
	path := os.Getenv("INFERGATE_MOCK_CONFIG")
	if path == "" {
		path = "configs/mock.example.yaml"
	}
	f, err := os.Open(path)
	if err != nil {
		slog.Error("open mock config", "error", err)
		os.Exit(1)
	}
	cfg, err := mock.Load(f)
	_ = f.Close()
	if err != nil {
		slog.Error("invalid mock configuration", "error", err)
		os.Exit(1)
	}
	addr := os.Getenv("INFERGATE_MOCK_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8081"
	}
	s := http.Server{Addr: addr, Handler: mock.Handler(cfg), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute, WriteTimeout: time.Hour}
	slog.Info("mock listening", "address", addr)
	if err := s.ListenAndServe(); err != nil {
		slog.Error("mock server failed", "error", err)
		os.Exit(1)
	}
}
