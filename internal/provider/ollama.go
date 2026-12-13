package provider

import (
	"context"
	"encoding/json"
	"io"
)

type ollama struct{ adapter }

func ollamaInput(r Request) any {
	options := map[string]any{}
	if r.MaxTokens != nil {
		options["num_predict"] = *r.MaxTokens
	}
	if r.Temperature != nil {
		options["temperature"] = *r.Temperature
	}
	return map[string]any{"model": r.Model, "messages": r.Messages, "stream": r.Stream, "options": options}
}

type ollamaResult struct {
	Message    Message `json:"message"`
	Done       bool    `json:"done"`
	Reason     string  `json:"done_reason"`
	Prompt     *int    `json:"prompt_eval_count"`
	Completion *int    `json:"eval_count"`
}

func (r ollamaResult) usage() Usage {
	if r.Prompt == nil || r.Completion == nil {
		return Usage{}
	}
	return Usage{*r.Prompt, *r.Completion, *r.Prompt + *r.Completion}
}

func (a *ollama) Complete(ctx context.Context, r Request) (Response, error) {
	var result ollamaResult
	if err := a.do(ctx, "/api/chat", ollamaInput(r), &result); err != nil {
		return Response{}, err
	}
	if !result.Done || result.Message.Role != "assistant" {
		return Response{}, ambiguous(Failure(500))
	}
	if result.Reason == "" {
		result.Reason = "stop"
	}
	out := Response{Model: r.Model, Choices: []Choice{{Message: result.Message, FinishReason: result.Reason}}, Usage: result.usage()}
	out.Stamp()
	return out, nil
}

func (a *ollama) Stream(ctx context.Context, r Request, emit Emit) error {
	r.Stream = true
	return a.request(ctx, "/api/chat", ollamaInput(r), func(body io.Reader) error {
		scanner := streamLines(body)
		first := true
		for scanner.Scan() {
			var part ollamaResult
			if json.Unmarshal(scanner.Bytes(), &part) != nil || part.Message.Role != "assistant" {
				return Failure(503)
			}
			delta := Delta{Content: part.Message.Content}
			if first {
				delta.Role = "assistant"
				first = false
			}
			if part.Done {
				if r.StreamUsage != nil {
					*r.StreamUsage = part.usage()
				}
				if part.Reason == "" {
					part.Reason = "stop"
				}
				return emit(delta, part.Reason)
			}
			if err := emit(delta, ""); err != nil {
				return err
			}
		}
		return incomplete(scanner)
	})
}
