package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

type adapter struct {
	id, base, key, health string
	client                *http.Client
}

func NewHTTP(id, kind, base, key string, timeout time.Duration) (Provider, error) {
	a := adapter{id: id, base: strings.TrimRight(base, "/"), key: key, health: "/v1/models",
		client: &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	switch kind {
	case "ollama":
		a.health = "/api/tags"
		return &ollama{a}, nil
	case "mock":
		a.health = "/healthz"
		return &compatible{a, true}, nil
	case "openai":
		return &compatible{a, false}, nil
	default:
		return nil, errors.New("unknown provider type")
	}
}

func (a adapter) Name() string                          { return a.id }
func (a adapter) Capabilities() Capabilities            { return Capabilities{Chat: true} }
func (a adapter) HealthCheck(ctx context.Context) error { return a.do(ctx, a.health, nil, nil) }
func (a adapter) do(ctx context.Context, path string, input, output any) error {
	method := http.MethodGet
	var body io.Reader
	if input != nil {
		method = http.MethodPost
		data, err := json.Marshal(input)
		if err != nil {
			return Failure(500)
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return Failure(500)
	}
	req.Header.Set("Content-Type", "application/json")
	if a.key != "" {
		req.Header.Set("Authorization", "Bearer "+a.key)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return Failure(resp.StatusCode)
	}
	if output == nil {
		return nil
	}
	const maxResponse = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return transportError(err)
	}
	if len(data) > maxResponse || json.Unmarshal(data, output) != nil {
		return Failure(500)
	}
	return nil
}

func transportError(err error) error {
	var n net.Error
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &n) && n.Timeout() {
		return Failure(504)
	}
	return Failure(503)
}
