package provider

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Request struct {
	// StreamUsage is an optional per-attempt result sink. It never crosses the wire.
	StreamUsage *Usage    `json:"-"`
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature *float64  `json:"temperature,omitempty"`
	MaxTokens   *int      `json:"max_tokens,omitempty"`
	Stream      bool      `json:"stream"`
}

func (r Request) Validate(limit int) error {
	if strings.TrimSpace(r.Model) == "" {
		return Invalid("model is required")
	}
	if len(r.Messages) == 0 {
		return Invalid("messages must contain at least one message")
	}
	for _, m := range r.Messages {
		switch m.Role {
		case "system", "assistant", "user":
		default:
			return Invalid("role must be system, user or assistant")
		}
		if strings.TrimSpace(m.Content) == "" {
			return Invalid("message content must be non-empty text")
		}
	}
	if t := r.Temperature; t != nil && (*t < 0 || *t > 2) {
		return Invalid("temperature must be between 0 and 2")
	}
	if n := r.MaxTokens; n != nil && (*n < 1 || *n > limit) {
		return Invalid("max_tokens must be positive and within the configured output limit")
	}
	return nil
}

type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

type Usage struct {
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
	Total      int `json:"total_tokens"`
}

type Response struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
}

func (r *Response) Stamp() {
	r.ID = "chatcmpl-" + rand.Text()
	r.Created = time.Now().Unix()
	r.Object = "chat.completion"
}

// Delta is one ordered update to the single supported assistant choice.
type Delta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

// Emit runs synchronously. A non-nil error ends the upstream request.
type Emit func(delta Delta, finishReason string) error

type Capabilities struct{ Chat, Streaming bool }
type Provider interface {
	Name() string
	Complete(context.Context, Request) (Response, error)
	Stream(context.Context, Request, Emit) error
	HealthCheck(context.Context) error
	Capabilities() Capabilities
}

type Error struct {
	RetryAt        time.Time `json:"-"`
	ambiguous      bool
	upstreamStatus int
	Status         int    `json:"-"`
	Type           string `json:"type"`
	Message        string `json:"message"`
}

func (e *Error) Error() string { return e.Message }
func Invalid(message string) *Error {
	return &Error{Status: 400, Type: "invalid_request_error", Message: message}
}
func Overloaded() *Error {
	return &Error{Status: 503, Type: "overloaded", Message: "inference capacity exhausted"}
}

func Failure(status int) *Error {
	switch status {
	case 400, 422:
		return Invalid("provider rejected the request")
	case 401:
		return &Error{Status: 401, Type: "authentication_error", Message: "authentication failed"}
	case 403:
		return &Error{Status: 403, Type: "permission_error", Message: "operation forbidden"}
	case 404:
		return &Error{Status: 404, Type: "model_not_found", Message: "unknown model"}
	case 429:
		return &Error{Status: 429, Type: "rate_limit_error", Message: "rate limit exceeded"}
	case 502, 503:
		return &Error{Status: 503, Type: "service_unavailable", Message: "no healthy provider available"}
	case 408, 504:
		return &Error{Status: 504, Type: "timeout_error", Message: "upstream timed out"}
	default:
		if status >= 400 && status < 500 {
			return Invalid("provider rejected the request")
		}
		return &Error{Status: 500, Type: "server_error", Message: "completion failed"}
	}
}

func Normalize(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Failure(504)
	}
	return Failure(500)
}

// Retryable distinguishes explicit upstream rejections from lost responses
// to requests which might already have incurred an inference charge.
func (e *Error) Retryable(retryAmbiguous bool) bool {
	if e.Type == "overloaded" || (e.ambiguous && !retryAmbiguous) {
		return false
	}
	status := e.upstreamStatus
	if status == 0 {
		status = e.Status
	}
	switch status {
	case 408, 429, 500, 502, 503, 504:
		return true
	default:
		return false
	}
}

func ambiguous(err error) error {
	var e *Error
	if !errors.As(err, &e) {
		return err
	}
	copy := *e
	copy.ambiguous = true
	return &copy
}
