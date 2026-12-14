package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

type Config struct {
	Cache        Cache        `yaml:"cache"`
	Tenancy      Tenancy      `yaml:"tenancy"`
	RateLimiting RateLimiting `yaml:"rate_limiting"`
	Redis        Redis        `yaml:"redis"`
	Resilience   Resilience   `yaml:"resilience"`
	Routing      Routing      `yaml:"routing"`
	Limits       Limits       `yaml:"limits"`
	Providers    []Provider   `yaml:"providers"`
	Models       []Model      `yaml:"models"`
	Server       struct {
		Host            string        `yaml:"host"`
		Port            int           `yaml:"port"`
		RequestTimeout  time.Duration `yaml:"request_timeout"`
		WriteTimeout    time.Duration `yaml:"write_timeout"`
		MaxConcurrent   int           `yaml:"max_concurrent_requests"`
		MaxQueue        int           `yaml:"max_queue_size"`
		QueueTimeout    time.Duration `yaml:"queue_timeout"`
		ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	} `yaml:"server"`
	Telemetry struct {
		TracingEnabled    bool   `yaml:"tracing_enabled"`
		PrometheusEnabled bool   `yaml:"prometheus_enabled"`
		LogLevel          string `yaml:"log_level"`
	} `yaml:"telemetry"`
}

func Load(path string) (Config, error) {
	c := Config{
		Cache:        Cache{TTL: 5 * time.Minute},
		Tenancy:      Tenancy{Timeout: 3 * time.Second},
		RateLimiting: RateLimiting{Tenant: "default", RPM: 600, TPM: 100000, FailClosed: true},
		Redis:        Redis{Address: "127.0.0.1:6379", Timeout: 500 * time.Millisecond},
		Routing:      defaultRouting(), Resilience: defaultResilience()}
	c.Telemetry.PrometheusEnabled = true
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer func() { _ = f.Close() }()
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("decode configuration: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return c, errors.New("expected a single YAML document")
	}
	if v, ok := os.LookupEnv("INFERGATE_OLLAMA_ENABLED"); ok {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return c, errors.New("INFERGATE_OLLAMA_ENABLED must be boolean")
		}
		for i, p := range c.Providers {
			if p.Type == "ollama" {
				c.Providers[i].Enabled = enabled
			}
		}
	}
	// Resolve the origin once so routing and cache identities stay in sync.
	if v := os.Getenv("INFERGATE_MOCK_URL"); v != "" {
		for i, p := range c.Providers {
			if p.Type == "mock" {
				c.Providers[i].Base = v
			}
		}
	}
	if v, ok := os.LookupEnv("INFERGATE_SERVER_HOST"); ok {
		c.Server.Host = v
	}
	if v, ok := os.LookupEnv("INFERGATE_REDIS_ADDRESS"); ok {
		c.Redis.Address = v
	}
	if v, ok := os.LookupEnv("INFERGATE_RATE_LIMITING_TENANT_ID"); ok {
		c.RateLimiting.Tenant = v
	}
	if v, ok := os.LookupEnv("INFERGATE_RATE_LIMITING_ENABLED"); ok {
		c.RateLimiting.Enabled, err = strconv.ParseBool(v)
		if err != nil {
			return c, errors.New("INFERGATE_RATE_LIMITING_ENABLED must be boolean")
		}
	}
	for name, target := range map[string]*int{
		"INFERGATE_RATE_LIMITING_DEFAULT_RPM":      &c.RateLimiting.RPM,
		"INFERGATE_RATE_LIMITING_DEFAULT_TPM":      &c.RateLimiting.TPM,
		"INFERGATE_SERVER_PORT":                    &c.Server.Port,
		"INFERGATE_SERVER_MAX_CONCURRENT_REQUESTS": &c.Server.MaxConcurrent,
		"INFERGATE_SERVER_MAX_QUEUE_SIZE":          &c.Server.MaxQueue,
	} {
		if v, ok := os.LookupEnv(name); ok {
			*target, err = strconv.Atoi(v)
			if err != nil {
				return c, fmt.Errorf("%s must be an integer", name)
			}
		}
	}
	for name, target := range map[string]*time.Duration{
		"INFERGATE_CACHE_TTL":               &c.Cache.TTL,
		"INFERGATE_REDIS_TIMEOUT":           &c.Redis.Timeout,
		"INFERGATE_SERVER_WRITE_TIMEOUT":    &c.Server.WriteTimeout,
		"INFERGATE_SERVER_QUEUE_TIMEOUT":    &c.Server.QueueTimeout,
		"INFERGATE_SERVER_REQUEST_TIMEOUT":  &c.Server.RequestTimeout,
		"INFERGATE_SERVER_SHUTDOWN_TIMEOUT": &c.Server.ShutdownTimeout,
	} {
		if v, ok := os.LookupEnv(name); ok {
			*target, err = time.ParseDuration(v)
			if err != nil {
				return c, fmt.Errorf("%s must be a duration", name)
			}
		}
	}
	if v, ok := os.LookupEnv("INFERGATE_TELEMETRY_TRACING_ENABLED"); ok {
		c.Telemetry.TracingEnabled, err = strconv.ParseBool(v)
		if err != nil {
			return c, errors.New("INFERGATE_TELEMETRY_TRACING_ENABLED must be boolean")
		}
	}
	if v, ok := os.LookupEnv("INFERGATE_TELEMETRY_PROMETHEUS_ENABLED"); ok {
		c.Telemetry.PrometheusEnabled, err = strconv.ParseBool(v)
		if err != nil {
			return c, errors.New("INFERGATE_TELEMETRY_PROMETHEUS_ENABLED must be boolean")
		}
	}
	if v, ok := os.LookupEnv("INFERGATE_TELEMETRY_LOG_LEVEL"); ok {
		c.Telemetry.LogLevel = v
	}
	if v, ok := os.LookupEnv("INFERGATE_ROUTING_DEFAULT_STRATEGY"); ok {
		c.Routing.DefaultStrategy = v
	}
	if err := c.configureTenancy(); err != nil {
		return c, err
	}
	return c, c.validate()
}

func (c Config) validate() error {
	// The OTLP SDK may otherwise silently recover from a bad URL by using
	// its default address, including when authorization headers are configured.
	if c.Telemetry.TracingEnabled {
		for _, key := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"} {
			if v, ok := os.LookupEnv(key); ok {
				u, err := url.Parse(v)
				if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
					return fmt.Errorf("%s requires an HTTP(S) collector URL", key)
				}
				if port := u.Port(); port != "" {
					if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
						return fmt.Errorf("%s has an invalid port", key)
					}
				}
			}
		}
	}
	if err := c.validateQuotas(); err != nil {
		return err
	}
	if err := c.Resilience.Validate(); err != nil {
		return err
	}
	if err := c.Resilience.CircuitBreaker.Validate(); err != nil {
		return err
	}
	if err := c.Routing.validate(); err != nil {
		return err
	}
	s := c.Server
	if s.Host != "localhost" && net.ParseIP(s.Host) == nil {
		return errors.New("server.host must be localhost or an IP address")
	}
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("server.port must be between 1 and 65535")
	}
	if s.RequestTimeout <= 0 {
		return errors.New("server.request_timeout must be positive")
	}
	if s.WriteTimeout <= 0 || s.QueueTimeout <= 0 {
		return errors.New("server.write_timeout and server.queue_timeout must be positive")
	}
	if s.MaxConcurrent < 1 || s.MaxQueue < 0 {
		return errors.New("server.max_concurrent_requests must be positive and server.max_queue_size must be non-negative")
	}
	if s.MaxQueue > math.MaxInt-s.MaxConcurrent {
		return errors.New("combined admission capacity is too large")
	}
	if s.ShutdownTimeout <= 0 {
		return errors.New("server.shutdown_timeout must be positive")
	}
	switch strings.ToLower(c.Telemetry.LogLevel) {
	case "info", "debug", "warn", "error":
		return nil
	default:
		return errors.New("telemetry.log_level must be debug, info, warn or error")
	}
}

func (c Config) Address() string { return net.JoinHostPort(c.Server.Host, strconv.Itoa(c.Server.Port)) }

func (c Config) Level() slog.Level {
	var level slog.Level
	_ = level.UnmarshalText([]byte(c.Telemetry.LogLevel))
	return level
}
