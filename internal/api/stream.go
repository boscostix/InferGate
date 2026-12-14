package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/boscostix/InferGate/internal/ratelimit"
	"github.com/boscostix/InferGate/internal/telemetry"
)

type streamChoice struct {
	Index  int            `json:"index"`
	Delta  provider.Delta `json:"delta"`
	Finish *string        `json:"finish_reason"`
}

type chunk struct {
	ID      string          `json:"id"`
	Object  string          `json:"object"`
	Created int64           `json:"created"`
	Model   string          `json:"model"`
	Choices [1]streamChoice `json:"choices"`
}

type streamSource interface {
	Name() string
	Stream(context.Context, provider.Request, provider.Emit) error
}

// Write one event at a time. The next upstream read waits for this flush.
func (c *Chat) stream(ctx context.Context, w http.ResponseWriter, p streamSource, req provider.Request, reservation *ratelimit.Reservation) (bool, error) {
	current := chunk{ID: "chatcmpl-" + rand.Text(), Object: "chat.completion.chunk", Created: time.Now().Unix(), Model: req.Model}
	rc := http.NewResponseController(w)
	started := false
	send := func(data []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		deadline := time.Now().Add(c.writeTimeout)
		if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
			deadline = end
		}
		if err := rc.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if !started {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache, no-transform")
			w.Header().Set("X-Accel-Buffering", "no")
			started = true
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return err
		}
		if err := rc.Flush(); err != nil {
			return err
		}
		// A slow provider between chunks should only consume the request deadline.
		end, _ := ctx.Deadline()
		if err := rc.SetWriteDeadline(end); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil
	}
	var usage provider.Usage
	if reservation != nil || c.exposeMetrics {
		req.StreamUsage = &usage
	}
	c.beginAttempt(ctx, p.Name())
	downstream := false
	startedAt := time.Now()
	execution, span := telemetry.Start(ctx, "provider.execution")
	_, ttft := telemetry.Start(execution, "time_to_first_token")
	streaming, streamSpan := telemetry.Start(execution, "response.streaming")
	err := p.Stream(streaming, req, func(delta provider.Delta, finish string) error {
		if delta.Content != "" {
			if ttft != nil {
				ttft.End()
				ttft = nil
			}
			c.firstToken()
			if o := observationFor(ctx); o != nil && o.firstToken == 0 {
				o.firstToken = time.Since(o.started)
				c.metrics.FirstToken.Observe(o.firstToken.Seconds())
			}
		}
		choice := streamChoice{Delta: delta}
		if finish != "" {
			choice.Finish = &finish
		}
		current.Choices[0] = choice
		data, err := json.Marshal(current)
		if err != nil {
			return err
		}
		sendErr := send(data)
		downstream = sendErr != nil
		return sendErr
	})
	if ttft != nil {
		telemetry.End(ttft, true)
	}
	telemetry.End(streamSpan, err != nil)
	telemetry.End(span, err != nil)
	c.endAttempt(ctx, startedAt, usage, err, downstream)
	c.record(ctx, p.Name(), req.Model, usage, startedAt, err)
	c.settle(ctx, reservation, usage, p.Name())
	if err == nil {
		c.finish(ctx, "success")
		err = send([]byte("[DONE]"))
	}
	if err == nil || !started {
		return started, err
	}
	if o := observationFor(ctx); o != nil {
		o.partial = true
	}
	// Headers and content have been committed. EOF without [DONE] signals truncation.
	reason := provider.Normalize(err).Type
	if ctx.Err() != nil {
		reason = ctx.Err().Error()
	}
	slog.Warn("partial stream terminated", "id", current.ID, "provider", p.Name(), "reason", reason)
	return started, err
}
