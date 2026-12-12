package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/boscostix/InferGate/internal/provider"
	"github.com/go-chi/chi/v5"
)

type Chat struct {
	registry   *provider.Registry
	bodyLimit  int64
	tokenLimit int
	timeout    time.Duration
	key        string
	created    int64
}

func NewChat(reg *provider.Registry, body int64, tokens int, timeout time.Duration, key string) *Chat {
	return &Chat{reg, body, tokens, timeout, key, time.Now().Unix()}
}

func (c *Chat) routes() http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+c.key)) != 1 {
				writeError(w, provider.Failure(401))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/models", c.models)
	r.Post("/chat/completions", c.complete)
	return r
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	e := provider.Normalize(err)
	writeJSON(w, e.Status, map[string]any{"error": e})
}

func (c *Chat) models(w http.ResponseWriter, _ *http.Request) {
	data := make([]map[string]any, 0)
	for _, name := range c.registry.Models() {
		data = append(data, map[string]any{"id": name, "object": "model", "created": c.created, "owned_by": "infergate"})
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

func (c *Chat) complete(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), c.timeout)
	defer cancel()
	var req provider.Request
	if err := decodeRequest(http.MaxBytesReader(w, r.Body, c.bodyLimit), &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, provider.Invalid("request body exceeds the configured byte limit"))
			return
		}
		writeError(w, provider.Invalid("expected a single JSON object with supported chat fields"))
		return
	}
	if req.Stream {
		writeError(w, provider.Invalid("stream must be false"))
		return
	}
	if err := req.Validate(c.tokenLimit); err != nil {
		writeError(w, err)
		return
	}
	if req.MaxTokens == nil {
		limit := c.tokenLimit
		req.MaxTokens = &limit
	}
	targets, err := c.registry.Candidates(req.Model, provider.Capabilities{Chat: true})
	if err != nil {
		writeError(w, err)
		return
	}
	target := targets[0]
	req.Model = target.Model
	out, err := target.Provider.Complete(ctx, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func decodeRequest(body io.Reader, req *provider.Request) error {
	d := json.NewDecoder(body)
	d.DisallowUnknownFields()
	if err := d.Decode(req); err != nil {
		return err
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("multiple JSON values")
	}
	return nil
}
