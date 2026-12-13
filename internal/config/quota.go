package config

import (
	"errors"
	"net"
	"regexp"
	"strconv"
	"time"

	"github.com/boscostix/InferGate/internal/ratelimit"
)

type RateLimiting struct {
	Enabled    bool   `yaml:"enabled"`
	Tenant     string `yaml:"tenant_id"`
	RPM        int    `yaml:"default_rpm"`
	TPM        int    `yaml:"default_tpm"`
	FailClosed bool   `yaml:"fail_closed"`
}

type Redis struct {
	Address string        `yaml:"address"`
	Timeout time.Duration `yaml:"timeout"`
}

var tenantID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func (c Config) validateQuotas() error {
	q := c.RateLimiting
	if !q.FailClosed {
		return errors.New("only rate_limiting.fail_closed=true is supported")
	}
	if !tenantID.MatchString(q.Tenant) {
		return errors.New("rate_limiting.tenant_id must contain 1-128 letters, digits, underscores or hyphens")
	}
	if q.RPM < 1 || q.RPM > ratelimit.MaxUnits || q.TPM < 1 || q.TPM > ratelimit.MaxUnits {
		return errors.New("default_rpm and default_tpm must be between 1 and 1000000000")
	}
	host, port, err := net.SplitHostPort(c.Redis.Address)
	n, parseErr := strconv.ParseUint(port, 10, 16)
	if host == "" || err != nil || parseErr != nil || n == 0 {
		return errors.New("redis.address must be host:port")
	}
	if c.Redis.Timeout <= 0 {
		return errors.New("redis.timeout must be positive")
	}
	if q.Enabled && c.Limits.Tokens > ratelimit.MaxUnits {
		return errors.New("max_output_tokens exceeds quota accounting range")
	}
	return nil
}
