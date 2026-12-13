package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
)

// The mock uses the public max_tokens field. OpenAI uses max_completion_tokens.
type compatible struct {
	adapter
	mock bool
}

func (a *compatible) input(r Request) any {
	input := struct {
		Request
		StreamOptions map[string]bool `json:"stream_options,omitempty"`
		Limit         *int            `json:"max_completion_tokens,omitempty"`
	}{Request: r}
	if !a.mock {
		if r.Stream && r.StreamUsage != nil {
			input.StreamOptions = map[string]bool{"include_usage": true}
		}
		input.Limit = r.MaxTokens
		input.MaxTokens = nil
	}
	return input
}

func (a *compatible) Complete(ctx context.Context, r Request) (Response, error) {
	var out Response
	err := a.do(ctx, "/v1/chat/completions", a.input(r), &out)
	if err != nil {
		return Response{}, err
	}
	if len(out.Choices) == 0 || out.Choices[0].Message.Role != "assistant" || out.Choices[0].FinishReason == "" {
		return Response{}, ambiguous(Failure(500))
	}
	out.Model = r.Model
	out.Stamp()
	return out, nil
}

func (a *compatible) Stream(ctx context.Context, r Request, emit Emit) error {
	r.Stream = true
	return a.request(ctx, "/v1/chat/completions", a.input(r), func(body io.Reader) error {
		return readSSE(body, emit, r.StreamUsage)
	})
}

// Parse data fields only. Comments, heartbeats and optional SSE fields do not
// become part of the JSON payload.
func readSSE(body io.Reader, emit Emit, usage *Usage) error {
	scanner := streamLines(body)
	var event []byte
	finished := false
	usageSeen := false
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) > 0 {
			data, ok := bytes.CutPrefix(line, []byte("data:"))
			if !ok {
				continue
			}
			if len(event)+len(data)+1 > maxEventBytes {
				return Failure(503)
			}
			event = append(event, data...)
			event = append(event, '\n')
			continue
		}
		if len(event) == 0 {
			continue
		}
		payload := bytes.TrimSpace(event)
		event = event[:0]
		if bytes.Equal(payload, []byte("[DONE]")) {
			if !finished {
				return Failure(503)
			}
			return nil
		}
		var chunk struct {
			Choices []struct {
				Index  int    `json:"index"`
				Delta  *Delta `json:"delta"`
				Finish string `json:"finish_reason"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
		}
		if json.Unmarshal(payload, &chunk) != nil {
			return Failure(503)
		}
		if finished && !usageSeen && chunk.Choices != nil && len(chunk.Choices) == 0 && chunk.Usage != nil {
			usageSeen = true
			if usage != nil {
				*usage = *chunk.Usage
			}
			continue
		}
		if finished || len(chunk.Choices) != 1 {
			return Failure(503)
		}
		choice := chunk.Choices[0]
		if choice.Index != 0 || choice.Delta == nil || (choice.Delta.Role != "" && choice.Delta.Role != "assistant") {
			return Failure(503)
		}
		finished = choice.Finish != ""
		if finished && chunk.Usage != nil {
			usageSeen = true
			if usage != nil {
				*usage = *chunk.Usage
			}
		}
		if err := emit(*choice.Delta, choice.Finish); err != nil {
			return err
		}
	}
	return incomplete(scanner)
}
