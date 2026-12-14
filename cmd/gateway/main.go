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
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/boscostix/InferGate/internal/telemetry"
	"github.com/boscostix/InferGate/internal/tenant"
	"github.com/redis/go-redis/v9"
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
	var limiter *ratelimit.Limiter
	var client *redis.Client
	if q := cfg.RateLimiting; q.Enabled {
		d := cfg.Redis.Timeout
		client = redis.NewClient(&redis.Options{
			Addr: cfg.Redis.Address, Password: os.Getenv("INFERGATE_REDIS_PASSWORD"),
			DialTimeout: d, ReadTimeout: d, WriteTimeout: d, PoolTimeout: d,
			MaxRetries: -1, DialerRetries: 1, ContextTimeoutEnabled: true, PoolSize: 16, MaxActiveConns: 16,
		})
		defer func() { _ = client.Close() }()
		limiter = ratelimit.New(client, q.Tenant, q.RPM, q.TPM, timeout)
	}
	chat := api.NewChat(reg, cfg, os.Getenv("INFERGATE_API_KEY"), limiter)
	if cfg.Tenancy.Enabled {
		initCtx, cancel := context.WithTimeout(ctx, cfg.Tenancy.Timeout)
		db, err := tenant.Open(initCtx, os.Getenv("DATABASE_URL"))
		cancel()
		if err != nil {
			slog.Error("PostgreSQL unavailable or migration failed")
			os.Exit(1)
		}
		defer db.Close()
		chat.EnableTenancy(cfg, db, client, os.Getenv("INFERGATE_ADMIN_KEY"))
	}
	if cfg.Telemetry.TracingEnabled {
		shutdown, err := telemetry.StartTracing(ctx)
		if err != nil {
			slog.Error("trace configuration failed")
			os.Exit(1)
		}
		defer shutdown()
	}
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
