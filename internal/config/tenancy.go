package config

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

type Cache struct {
	Enabled bool          `yaml:"enabled"`
	TTL     time.Duration `yaml:"ttl"`
}

type Tenancy struct {
	Enabled bool          `yaml:"enabled"`
	Timeout time.Duration `yaml:"timeout"`
}

func (c *Config) configureTenancy() error {
	if v, ok := os.LookupEnv("INFERGATE_TENANCY_ENABLED"); ok {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("INFERGATE_TENANCY_ENABLED must be boolean")
		}
		c.Tenancy.Enabled = enabled
	}
	if c.Tenancy.Timeout <= 0 {
		return errors.New("tenancy.timeout must be positive")
	}
	if v, ok := os.LookupEnv("INFERGATE_CACHE_ENABLED"); ok {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("INFERGATE_CACHE_ENABLED must be boolean")
		}
		c.Cache.Enabled = enabled
	}
	if c.Cache.TTL < time.Millisecond {
		return errors.New("cache.ttl must be at least 1ms")
	}
	if c.Cache.Enabled && !c.Tenancy.Enabled {
		return errors.New("response caching requires tenant authentication")
	}
	if !c.Tenancy.Enabled {
		return nil
	}
	c.RateLimiting.Enabled = true
	if strings.TrimSpace(os.Getenv("DATABASE_URL")) == "" {
		return errors.New("set DATABASE_URL for tenant mode")
	}
	key := os.Getenv("INFERGATE_ADMIN_KEY")
	if len(key) < 32 || strings.HasPrefix(key, "ig_") || strings.ContainsAny(key, " \t\n\r") || key == os.Getenv("INFERGATE_API_KEY") {
		return errors.New("set a dedicated INFERGATE_ADMIN_KEY of at least 32 characters outside the ig_ namespace")
	}
	for _, p := range c.Providers {
		if p.KeyEnv != "" && key == os.Getenv(p.KeyEnv) {
			return errors.New("admin key must differ from provider credentials")
		}
	}
	return nil
}

func (r Routing) ValidPolicy(name string) bool {
	r.DefaultStrategy = name
	return r.strategy() != nil
}
