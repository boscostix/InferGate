package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

type Config struct {
	Limits    Limits     `yaml:"limits"`
	Providers []Provider `yaml:"providers"`
	Models    []Model    `yaml:"models"`
	Server    struct {
		Host            string        `yaml:"host"`
		Port            int           `yaml:"port"`
		RequestTimeout  time.Duration `yaml:"request_timeout"`
		ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	} `yaml:"server"`
	Telemetry struct {
		LogLevel string `yaml:"log_level"`
	} `yaml:"telemetry"`
}

func Load(path string) (Config, error) {
	var c Config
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
	if v, ok := os.LookupEnv("INFERGATE_SERVER_HOST"); ok {
		c.Server.Host = v
	}
	if v, ok := os.LookupEnv("INFERGATE_SERVER_PORT"); ok {
		c.Server.Port, err = strconv.Atoi(v)
		if err != nil {
			return c, errors.New("INFERGATE_SERVER_PORT must be an integer")
		}
	}
	for name, target := range map[string]*time.Duration{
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
	if v, ok := os.LookupEnv("INFERGATE_TELEMETRY_LOG_LEVEL"); ok {
		c.Telemetry.LogLevel = v
	}
	return c, c.validate()
}

func (c Config) validate() error {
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
