package config

import (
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
	for _, k := range []string{"SERVER_HOST", "SERVER_PORT", "SERVER_REQUEST_TIMEOUT", "SERVER_SHUTDOWN_TIMEOUT", "TELEMETRY_LOG_LEVEL"} {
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
	t.Setenv("INFERGATE_SERVER_SHUTDOWN_TIMEOUT", "500ms")
	t.Setenv("INFERGATE_TELEMETRY_LOG_LEVEL", "DEBUG")
	c, err = Load(example)
	if err != nil {
		t.Fatal(err)
	}
	if c.Address() != "[::1]:9000" || c.Server.RequestTimeout != time.Minute || c.Server.ShutdownTimeout != 500*time.Millisecond || c.Level() != slog.LevelDebug {
		t.Fatalf("unexpected overrides: %+v", c)
	}
}

func TestInvalidOverrides(t *testing.T) {
	cleanEnv(t)
	for _, tc := range []struct{ key, value string }{
		{"SERVER_HOST", "bad host"}, {"SERVER_PORT", "0"}, {"SERVER_PORT", "65536"}, {"SERVER_PORT", "abc"},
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
