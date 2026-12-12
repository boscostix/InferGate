package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/boscostix/InferGate/internal/api"
	"github.com/boscostix/InferGate/internal/config"
)

func main() {
	var level slog.LevelVar
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: &level})))
	path := os.Getenv("INFERGATE_CONFIG")
	if path == "" {
		path = "configs/gateway.example.yaml"
	}
	cfg, err := config.Load(path)
	if err != nil {
		slog.Error("configuration failed", "error", err)
		os.Exit(1)
	}
	level.Set(cfg.Level())
	reg, err := cfg.Registry()
	if err != nil {
		slog.Error("invalid provider configuration", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln, err := net.Listen("tcp", cfg.Address())
	if err != nil {
		slog.Error("listen failed", "error", err)
		os.Exit(1)
	}
	timeout := cfg.Server.RequestTimeout
	chat := api.NewChat(reg, cfg, os.Getenv("INFERGATE_API_KEY"))
	stopProbes := chat.StartProbes(ctx, cfg)
	handler := api.Router(func() bool { return ctx.Err() == nil }, chat)
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: min(5*time.Second, timeout),
		ReadTimeout:       timeout,
		WriteTimeout:      timeout + time.Second,
		IdleTimeout:       60 * time.Second,
	}
	slog.Info("gateway listening", "address", ln.Addr().String())
	err = serve(ctx, server, ln, cfg.Server.ShutdownTimeout)
	stopProbes()
	if err != nil {
		slog.Error("gateway failed", "error", err)
		os.Exit(1)
	}
	slog.Info("gateway stopped")
}

func serve(ctx context.Context, s *http.Server, ln net.Listener, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	slog.Info("draining requests")
	drain, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := s.Shutdown(drain); err != nil {
		_ = s.Close()
		return err
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
