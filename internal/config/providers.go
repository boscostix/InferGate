package config

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strings"

	"github.com/boscostix/InferGate/internal/provider"
)

type Limits struct {
	Body   int64 `yaml:"max_request_body_bytes"`
	Tokens int   `yaml:"max_output_tokens"`
}

type Provider struct {
	InputPrice     *int64  `yaml:"input_microusd_per_million"`
	OutputPrice    *int64  `yaml:"output_microusd_per_million"`
	Revision       string  `yaml:"revision"`
	EstimatedCost  float64 `yaml:"estimated_cost"`
	ID             string  `yaml:"id"`
	Type           string  `yaml:"type"`
	Base           string  `yaml:"base_url"`
	KeyEnv         string  `yaml:"api_key_env"`
	Enabled        bool    `yaml:"enabled"`
	MaxConcurrency int     `yaml:"max_concurrency"`
	Weight         int     `yaml:"weight"`
}

type Model struct {
	Alias     string `yaml:"alias"`
	Endpoints []struct {
		Provider string `yaml:"provider"`
		Model    string `yaml:"model"`
	} `yaml:"endpoints"`
}

func (c Config) Registry() (*provider.Registry, error) {
	if c.Limits.Body < 1 || c.Limits.Tokens < 1 {
		return nil, errors.New("request and output limits must be positive")
	}
	reg := provider.NewRegistry()
	for _, p := range c.Providers {
		if p.Type == "mock" && os.Getenv("INFERGATE_MOCK_URL") != "" {
			p.Base = os.Getenv("INFERGATE_MOCK_URL")
		}
		if (p.InputPrice == nil) != (p.OutputPrice == nil) || p.InputPrice != nil && (*p.InputPrice < 0 || *p.OutputPrice < 0 || *p.InputPrice > 4_000_000_000 || *p.OutputPrice > 4_000_000_000) {
			return nil, errors.New("set both price fields between 0 and 4000000000 microUSD per million")
		}
		if p.EstimatedCost < 0 || math.IsNaN(p.EstimatedCost) || math.IsInf(p.EstimatedCost, 0) {
			return nil, errors.New("estimated_cost must be finite and non-negative")
		}
		u, err := url.Parse(p.Base)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("invalid provider ID or base URL")
		}
		if (p.Type == "openai" || p.KeyEnv != "") && u.Scheme != "https" {
			return nil, errors.New("credentialed providers require HTTPS")
		}
		var key string
		if p.Enabled {
			if !c.Tenancy.Enabled && p.Type != "mock" && strings.TrimSpace(os.Getenv("INFERGATE_API_KEY")) == "" {
				return nil, errors.New("set INFERGATE_API_KEY before enabling real providers")
			}
			if p.Type == "openai" || p.KeyEnv != "" {
				key = os.Getenv(p.KeyEnv)
				if strings.TrimSpace(key) == "" {
					return nil, fmt.Errorf("missing upstream key for %s", p.ID)
				}
			}
		}
		a, err := provider.NewHTTP(p.ID, p.Type, p.Base, key, c.Server.RequestTimeout, p.MaxConcurrency)
		if err != nil {
			return nil, err
		}
		if err := reg.Register(provider.Entry{Provider: a, Enabled: p.Enabled, Weight: p.Weight, MaxConcurrency: p.MaxConcurrency, EstimatedCost: p.EstimatedCost}); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for _, m := range c.Models {
		if seen[m.Alias] || strings.TrimSpace(m.Alias) == "" || len(m.Endpoints) == 0 {
			return nil, errors.New("invalid or duplicate model alias")
		}
		seen[m.Alias] = true
		for _, ep := range m.Endpoints {
			if strings.TrimSpace(ep.Model) == "" {
				return nil, errors.New("empty upstream model")
			}
			if err := reg.Bind(m.Alias, ep.Provider, ep.Model); err != nil {
				return nil, err
			}
		}
	}
	if len(seen) == 0 {
		return nil, errors.New("configure at least one model")
	}
	return reg, nil
}
