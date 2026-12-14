package config

import (
	"crypto/rand"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const example = "../../configs/gateway.example.yaml"

func cleanEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"CACHE_ENABLED", "CACHE_TTL", "TENANCY_ENABLED", "RATE_LIMITING_ENABLED", "RATE_LIMITING_TENANT_ID", "RATE_LIMITING_DEFAULT_RPM", "RATE_LIMITING_DEFAULT_TPM", "REDIS_ADDRESS", "REDIS_TIMEOUT", "ROUTING_DEFAULT_STRATEGY", "SERVER_HOST", "SERVER_PORT", "SERVER_MAX_CONCURRENT_REQUESTS", "SERVER_MAX_QUEUE_SIZE", "SERVER_QUEUE_TIMEOUT", "SERVER_WRITE_TIMEOUT", "SERVER_REQUEST_TIMEOUT", "SERVER_SHUTDOWN_TIMEOUT", "TELEMETRY_LOG_LEVEL", "TELEMETRY_PROMETHEUS_ENABLED", "TELEMETRY_TRACING_ENABLED", "OLLAMA_ENABLED"} {
		key := "INFERGATE_" + k
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoad(t *testing.T) {
	cleanEnv(t)
	c, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	if c.Address() != "127.0.0.1:8080" || c.Server.RequestTimeout != 120*time.Second || c.Server.ShutdownTimeout != 30*time.Second || c.Level() != slog.LevelInfo {
		t.Fatalf("unexpected example: %+v", c)
	}
	t.Setenv("INFERGATE_SERVER_HOST", "::1")
	t.Setenv("INFERGATE_SERVER_PORT", "9000")
	t.Setenv("INFERGATE_SERVER_REQUEST_TIMEOUT", "1m")
	t.Setenv("INFERGATE_SERVER_WRITE_TIMEOUT", "5s")
	t.Setenv("INFERGATE_SERVER_QUEUE_TIMEOUT", "50ms")
	t.Setenv("INFERGATE_SERVER_MAX_QUEUE_SIZE", "0")
	t.Setenv("INFERGATE_SERVER_MAX_CONCURRENT_REQUESTS", "12")
	t.Setenv("INFERGATE_SERVER_SHUTDOWN_TIMEOUT", "500ms")
	t.Setenv("INFERGATE_TELEMETRY_LOG_LEVEL", "DEBUG")
	c, err = Load(example)
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.WriteTimeout != 5*time.Second || c.Server.QueueTimeout != 50*time.Millisecond || c.Server.MaxConcurrent != 12 || c.Server.MaxQueue != 0 {
		t.Fatal("unexpected concurrency overrides")
	}
	if c.Address() != "[::1]:9000" || c.Server.RequestTimeout != time.Minute || c.Server.ShutdownTimeout != 500*time.Millisecond || c.Level() != slog.LevelDebug {
		t.Fatalf("unexpected overrides: %+v", c)
	}
}

func TestInvalidOverrides(t *testing.T) {
	cleanEnv(t)
	for _, tc := range []struct{ key, value string }{
		{"OLLAMA_ENABLED", "bad"}, {"TELEMETRY_TRACING_ENABLED", "invalid"}, {"TELEMETRY_PROMETHEUS_ENABLED", "invalid"}, {"SERVER_HOST", "bad host"}, {"SERVER_PORT", "0"}, {"SERVER_PORT", "65536"}, {"SERVER_PORT", "abc"},
		{"SERVER_MAX_CONCURRENT_REQUESTS", "0"}, {"SERVER_MAX_QUEUE_SIZE", "-1"},
		{"SERVER_WRITE_TIMEOUT", "0s"}, {"SERVER_QUEUE_TIMEOUT", "-1ms"},
		{"SERVER_REQUEST_TIMEOUT", "-1s"}, {"SERVER_REQUEST_TIMEOUT", "10"}, {"SERVER_SHUTDOWN_TIMEOUT", "0s"}, {"TELEMETRY_LOG_LEVEL", "trace"},
	} {
		t.Run(tc.key+"/"+tc.value, func(t *testing.T) {
			t.Setenv("INFERGATE_"+tc.key, tc.value)
			if _, err := Load(example); err == nil {
				t.Fatal("accepted invalid override")
			}
		})
	}
}

func TestInvalidYAML(t *testing.T) {
	cleanEnv(t)
	data, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bad.yaml")
	for _, input := range []string{"", "server: [", string(data) + "unknown: true", string(data) + "---\n{}", strings.Replace(string(data), "8080", "-1", 1)} {
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("accepted invalid YAML %q", input)
		}
	}
}

func TestRegistryConfig(t *testing.T) {
	cleanEnv(t)
	t.Setenv("INFERGATE_MOCK_URL", "")
	for _, change := range []func(*Config){
		func(c *Config) { c.Providers[0].Weight = 0 },
		func(c *Config) { c.Providers[0].EstimatedCost = -1 },
		func(c *Config) { c.Providers[0].MaxConcurrency = 0 },
		func(c *Config) { c.Providers[0].ID = "ollama" },
		func(c *Config) { c.Providers[0].Base = "file:///tmp" },
		func(c *Config) { c.Providers[0].Type = "unknown" },
		func(c *Config) { c.Models[0].Endpoints[0].Provider = "missing" },
		func(c *Config) { c.Models[1].Alias = "auto" },
		func(c *Config) { c.Limits.Tokens = 0 },
		func(c *Config) { c.Limits.Body = 0 },
	} {
		c, err := Load(example)
		if err != nil {
			t.Fatal(err)
		}
		change(&c)
		if _, err := c.Registry(); err == nil {
			t.Error("accepted invalid configuration")
		}
	}
	c, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("INFERGATE_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	c.Providers[1].Enabled = true
	if _, err := c.Registry(); err == nil {
		t.Error("accepted unprotected real provider")
	}
	t.Setenv("INFERGATE_API_KEY", rand.Text())
	if _, err := c.Registry(); err == nil {
		t.Error("accepted missing upstream key")
	}
	t.Setenv("OPENAI_API_KEY", rand.Text())
	if _, err := c.Registry(); err != nil {
		t.Fatal(err)
	}
}

func TestTenantSettings(t *testing.T) {
	cleanEnv(t)
	t.Setenv("INFERGATE_TENANCY_ENABLED", "true")
	t.Setenv("INFERGATE_ADMIN_KEY", "")
	t.Setenv("DATABASE_URL", "")
	if _, err := Load(example); err == nil {
		t.Error("accepted missing database")
	}
	t.Setenv("DATABASE_URL", "postgres://localhost")
	if _, err := Load(example); err == nil {
		t.Error("accepted missing admin key")
	}
	k := rand.Text() + rand.Text()
	t.Setenv("INFERGATE_ADMIN_KEY", k)
	t.Setenv("INFERGATE_API_KEY", k)
	if _, err := Load(example); err == nil {
		t.Error("accepted shared admin key")
	}
	t.Setenv("INFERGATE_API_KEY", "")
	c, err := Load(example)
	if err != nil || !c.Tenancy.Enabled || !c.RateLimiting.Enabled {
		t.Fatal("tenant mode must always protect quotas", err)
	}
	c.Providers[0].InputPrice = new(int64)
	*c.Providers[0].InputPrice = 4000000001
	if _, err := c.Registry(); err == nil {
		t.Error("accepted price outside supported range")
	}
}

func TestCacheSettings(t *testing.T) {
	cleanEnv(t)
	t.Setenv("INFERGATE_CACHE_ENABLED", "true")
	if _, err := Load(example); err == nil {
		t.Fatal("allowed cache without tenant isolation")
	}
	t.Setenv("INFERGATE_TENANCY_ENABLED", "true")
	t.Setenv("DATABASE_URL", "postgres://localhost")
	t.Setenv("INFERGATE_ADMIN_KEY", rand.Text()+rand.Text())
	t.Setenv("INFERGATE_CACHE_TTL", "0s")
	if _, err := Load(example); err == nil {
		t.Fatal("allowed zero TTL")
	}
	t.Setenv("INFERGATE_CACHE_TTL", "2m")
	cfg, err := Load(example)
	if err != nil || !cfg.Cache.Enabled || cfg.Cache.TTL != 2*time.Minute {
		t.Fatal("cache override", err)
	}
}

func TestProviderOriginOverride(t *testing.T) {
	cleanEnv(t)
	const origin = "http://other-mock:8081"
	t.Setenv("INFERGATE_MOCK_URL", origin)
	c, err := Load(example)
	if err != nil || c.Providers[0].Base != origin {
		t.Fatal("cache config lost provider override")
	}
	t.Setenv("INFERGATE_MOCK_URL", "invalid")
	if _, err := c.Registry(); err != nil {
		t.Fatal("registry did not use startup config", err)
	}
}

func TestCollectorEndpoints(t *testing.T) {
	cleanEnv(t)
	t.Setenv("INFERGATE_TELEMETRY_TRACING_ENABLED", "true")
	for _, key := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"} {
		for _, bad := range []string{"https://user@localhost", "http://localhost:bogus", "http://localhost:70000", "grpc://host", "localhost:4318", "http://"} {
			t.Setenv(key, bad)
			if _, err := Load(example); err == nil || strings.Contains(err.Error(), bad) {
				t.Errorf("expected sanitized error for %s", key)
			}
		}
		t.Setenv(key, "http://localhost:4318/v1/traces")
	}
	if _, err := Load(example); err != nil {
		t.Fatal(err)
	}
}

func TestComposeProviders(t *testing.T) {
	cleanEnv(t)
	t.Setenv("INFERGATE_OLLAMA_ENABLED", "true")
	cfg, err := Load("../../deploy/docker/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 3 || !cfg.Providers[2].Enabled || cfg.Providers[0].Base == cfg.Providers[1].Base {
		t.Fatal("expected separate mock origins and an enabled Ollama provider")
	}
	t.Setenv("INFERGATE_API_KEY", "")
	if _, err = cfg.Registry(); err == nil {
		t.Fatal("unprotected Ollama provider")
	}
}
