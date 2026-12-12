package provider

import "context"

type ollama struct{ adapter }

func (a *ollama) Complete(ctx context.Context, r Request) (Response, error) {
	options := map[string]any{}
	if r.MaxTokens != nil {
		options["num_predict"] = *r.MaxTokens
	}
	if r.Temperature != nil {
		options["temperature"] = *r.Temperature
	}
	input := map[string]any{"model": r.Model, "messages": r.Messages, "stream": false, "options": options}
	var result struct {
		Message    Message `json:"message"`
		Done       bool    `json:"done"`
		Reason     string  `json:"done_reason"`
		Prompt     int     `json:"prompt_eval_count"`
		Completion int     `json:"eval_count"`
	}
	if err := a.do(ctx, "/api/chat", input, &result); err != nil {
		return Response{}, err
	}
	if !result.Done || result.Message.Role != "assistant" {
		return Response{}, Failure(500)
	}
	if result.Reason == "" {
		result.Reason = "stop"
	}
	out := Response{Model: r.Model, Choices: []Choice{{Message: result.Message, FinishReason: result.Reason}}, Usage: Usage{result.Prompt, result.Completion, result.Prompt + result.Completion}}
	out.Stamp()
	return out, nil
}
