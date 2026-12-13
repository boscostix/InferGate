package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStreamAdapters(t *testing.T) {
	for _, kind := range []string{"openai", "mock", "ollama"} {
		t.Run(kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["stream"] != true {
					t.Error("missing stream flag")
				}
				if kind == "openai" {
					opts, ok := body["stream_options"].(map[string]any)
					if !ok || opts["include_usage"] != true {
						t.Error("missing stream usage option")
					}
				}
				if kind == "ollama" {
					_, _ = fmt.Fprintln(w, `{"message":{"role":"assistant","content":"1"},"done":false}`)
					_, _ = fmt.Fprintln(w, `{"message":{"role":"assistant","content":"2"},"done":true,"done_reason":"length","prompt_eval_count":3,"eval_count":2}`)
					return
				}
				_, _ = fmt.Fprint(w, ": heartbeat\r\n\r\ndata: {\"choices\":\r\ndata: [{\"delta\":{\"role\":\"assistant\",\"content\":\"1\"}}]}\r\n\r\n")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"2\"},\"finish_reason\":\"length\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"total_tokens\":5}}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			p, err := NewHTTP(kind, kind, server.URL, "", time.Second, 1)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			var usage Usage
			err = p.Stream(t.Context(), Request{StreamUsage: &usage}, func(d Delta, reason string) error {
				got = append(got, d.Role+d.Content+reason)
				return nil
			})
			if usage.Total != 5 {
				t.Error("missing final stream usage")
			}
			if err != nil || len(got) != 2 || got[0] != "assistant1" || got[1] != "2length" {
				t.Fatal("wrong stream sequence", err)
			}
		})
	}
}

func TestBadSSE(t *testing.T) {
	const finish = "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	for name, input := range map[string]string{
		"missing done":     finish,
		"missing finish":   "data: [DONE]\n\n",
		"invalid":          "data: {\n\n",
		"error":            "data: {\"error\":{}}\n\n",
		"duplicate finish": finish + finish + "data: [DONE]\n\n",
		"large line":       "data: " + strings.Repeat("a", maxEventBytes),
		"large event":      strings.Repeat("data: a\n", maxEventBytes/2),
	} {
		t.Run(name, func(t *testing.T) {
			if err := readSSE(strings.NewReader(input), func(Delta, string) error { return nil }, nil); err == nil {
				t.Error("accepted malformed stream")
			}
		})
	}
	stop := errors.New("downstream closed")
	err := readSSE(strings.NewReader(finish), func(Delta, string) error { return stop }, nil)
	if !errors.Is(err, stop) {
		t.Fatal("ignored write failure")
	}
}

func TestInvalidEventCannotSupplyUsage(t *testing.T) {
	const bad = "data: {\"choices\":[{\"index\":1,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"total_tokens\":1}}\n\n"
	for _, prefix := range []string{"", "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"} {
		var usage Usage
		err := readSSE(strings.NewReader(prefix+bad), func(Delta, string) error { return nil }, &usage)
		if err == nil || usage.Total != 0 {
			t.Fatal("accepted usage from malformed stream event")
		}
	}
}

func TestDuplicateTrailerCannotOverwriteUsage(t *testing.T) {
	const input = "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"total_tokens\":9}}\n\ndata: {\"choices\":[],\"usage\":{\"total_tokens\":1}}\n\n"
	var usage Usage
	err := readSSE(strings.NewReader(input), func(Delta, string) error { return nil }, &usage)
	if err == nil || usage.Total != 9 {
		t.Fatal("accepted duplicate usage")
	}
}
