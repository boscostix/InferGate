package mock

import (
	"errors"
	"io"
	"math"

	"go.yaml.in/yaml/v3"
)

type Config struct {
	Seed        int64   `yaml:"seed"`
	Latency     int     `yaml:"latency_ms"`
	First       int     `yaml:"time_to_first_token_ms"`
	Rate        int     `yaml:"tokens_per_second"`
	Tokens      int     `yaml:"output_tokens"`
	Failure     float64 `yaml:"failure_probability"`
	RateLimit   float64 `yaml:"rate_limit_probability"`
	Unavailable float64 `yaml:"unavailable_probability"`
	Timeout     float64 `yaml:"timeout_probability"`
	TimeoutMS   int     `yaml:"timeout_ms"`
	Disconnect  float64 `yaml:"disconnect_probability"`
	Slow        float64 `yaml:"slow_probability"`
	SlowRate    int     `yaml:"slow_tokens_per_second"`
}

func Load(r io.Reader) (Config, error) {
	var doc struct {
		Mock Config `yaml:"mock"`
	}
	d := yaml.NewDecoder(r)
	d.KnownFields(true)
	if err := d.Decode(&doc); err != nil {
		return Config{}, err
	}
	if d.Decode(new(any)) != io.EOF {
		return Config{}, errors.New("expected one mock configuration")
	}
	c := doc.Mock
	if c.Latency < 0 || c.First < 0 || c.TimeoutMS < 1 || c.Rate < 1 || c.SlowRate < 1 || c.Tokens < 1 || c.Tokens > 100000 {
		return Config{}, errors.New("invalid mock timing or token settings")
	}
	for _, n := range []int{c.Latency, c.First, c.TimeoutMS} {
		if n > 3600000 {
			return Config{}, errors.New("mock delay exceeds an hour")
		}
	}
	for _, p := range []float64{c.Failure, c.RateLimit, c.Unavailable, c.Timeout, c.Disconnect, c.Slow} {
		if math.IsNaN(p) || p < 0 || p > 1 {
			return Config{}, errors.New("probabilities must be between 0 and 1")
		}
	}
	if c.Failure+c.RateLimit+c.Unavailable+c.Timeout > 1 {
		return Config{}, errors.New("combined failure probabilities exceed 1")
	}
	return c, nil
}
