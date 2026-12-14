package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boscostix/InferGate/internal/telemetry"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

type adapter struct {
	id, base, key, health string
	client, probeClient   *http.Client
	slots                 chan struct{}
}

func NewHTTP(id, kind, base, key string, timeout time.Duration, concurrency int) (Provider, error) {
	if concurrency < 1 || timeout <= 0 {
		return nil, errors.New("invalid provider concurrency or timeout")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = concurrency
	transport.MaxIdleConnsPerHost = concurrency
	transport.MaxConnsPerHost = concurrency
	transport.DialContext = (&net.Dialer{Timeout: min(timeout, 5*time.Second), KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = min(timeout, 10*time.Second)
	transport.ResponseHeaderTimeout = timeout

	probeTransport := transport.Clone()
	probeTransport.MaxConnsPerHost = 1
	a := adapter{id: id, base: strings.TrimRight(base, "/"), key: key, health: "/v1/models",
		slots:  make(chan struct{}, concurrency),
		client: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	probeClient := *a.client
	probeClient.Transport = probeTransport
	a.probeClient = &probeClient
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
func (a adapter) Capabilities() Capabilities            { return Capabilities{Chat: true, Streaming: true} }
func (a adapter) HealthCheck(ctx context.Context) error { return a.do(ctx, a.health, nil, nil) }

// Holding the slot until consume returns covers the full stream, even with HTTP/2 multiplexing.
func (a adapter) request(ctx context.Context, path string, input any, consume func(io.Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Probes have an independent connection pool. A busy provider must
	// remain reachable when all inference slots are serving streams.
	client := a.client
	if input == nil {
		client = a.probeClient
	} else {
		select {
		case a.slots <- struct{}{}:
			defer func() { <-a.slots }()
		case <-ctx.Done():
			return ctx.Err()
		default:
			return Overloaded()
		}

	}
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
	var dispatched atomic.Bool
	hooks := &httptrace.ClientTrace{WroteHeaders: func() { dispatched.Store(true) }}
	if trace.SpanContextFromContext(ctx).IsValid() {
		propagation.TraceContext{}.Inject(ctx, propagation.HeaderCarrier(req.Header))
		_, span := telemetry.Start(ctx, "upstream.connection")
		var once sync.Once
		hooks.GotConn = func(httptrace.GotConnInfo) { once.Do(func() { span.End() }) }
		defer once.Do(func() { telemetry.End(span, true) })
	}
	resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(ctx, hooks)))
	if err != nil {
		if dispatched.Load() {
			return ambiguous(transportError(err))
		}
		return transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		failure := Failure(resp.StatusCode)
		failure.upstreamStatus = resp.StatusCode
		if resp.StatusCode == 429 || resp.StatusCode == 503 {
			failure.RetryAt = retryAfter(resp.Header.Get("Retry-After"), time.Now())
		}
		return failure
	}
	return ambiguous(consume(resp.Body))
}

func (a adapter) do(ctx context.Context, path string, input, output any) error {
	return a.request(ctx, path, input, func(body io.Reader) error {
		if output == nil {
			return nil
		}
		const maxResponse = 8 << 20
		data, err := io.ReadAll(io.LimitReader(body, maxResponse+1))
		if err != nil {
			return transportError(err)
		}
		if len(data) > maxResponse || json.Unmarshal(data, output) != nil {
			return Failure(500)
		}
		return nil
	})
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

// Retry-After is scoped to the responding provider. Never relay arbitrary
// upstream headers to another provider or the client.
func retryAfter(value string, now time.Time) time.Time {
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date
	}
	return time.Time{}
}
