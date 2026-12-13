package config

import (
	"testing"
	"time"
)

func TestQuotaSettings(t *testing.T) {
	cleanEnv(t)
	t.Setenv("INFERGATE_RATE_LIMITING_ENABLED", "true")
	t.Setenv("INFERGATE_RATE_LIMITING_DEFAULT_RPM", "2")
	t.Setenv("INFERGATE_RATE_LIMITING_DEFAULT_TPM", "80")
	t.Setenv("INFERGATE_RATE_LIMITING_TENANT_ID", "site-1")
	t.Setenv("INFERGATE_REDIS_ADDRESS", "redis:6379")
	t.Setenv("INFERGATE_REDIS_TIMEOUT", "1s")
	c, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	if c.RateLimiting != (RateLimiting{true, "site-1", 2, 80, true}) || c.Redis != (Redis{"redis:6379", time.Second}) {
		t.Fatal("bad quota overrides")
	}
	c.RateLimiting.FailClosed = false
	if c.validate() == nil {
		t.Fatal("fail-open mode accepted")
	}
	for name, value := range map[string]string{
		"REDIS_ADDRESS": "redis:0", "REDIS_TIMEOUT": "-1s", "RATE_LIMITING_ENABLED": "maybe",
		"RATE_LIMITING_DEFAULT_RPM": "0", "RATE_LIMITING_DEFAULT_TPM": "1000000001", "RATE_LIMITING_TENANT_ID": "{other}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("INFERGATE_"+name, value)
			if _, err := Load(example); err == nil {
				t.Error("accepted invalid quota setting")
			}
		})
	}
}
