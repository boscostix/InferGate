package provider

import "context"

// The mock uses the public max_tokens field. OpenAI uses max_completion_tokens.
type compatible struct {
	adapter
	mock bool
}

func (a *compatible) Complete(ctx context.Context, r Request) (Response, error) {
	input := struct {
		Request
		Limit *int `json:"max_completion_tokens,omitempty"`
	}{Request: r}
	if !a.mock {
		input.Limit = r.MaxTokens
		input.MaxTokens = nil
	}
	var out Response
	err := a.do(ctx, "/v1/chat/completions", input, &out)
	if err != nil {
		return Response{}, err
	}
	if len(out.Choices) == 0 || out.Choices[0].Message.Role != "assistant" || out.Choices[0].FinishReason == "" {
		return Response{}, Failure(500)
	}
	out.Model = r.Model
	out.Stamp()
	return out, nil
}
