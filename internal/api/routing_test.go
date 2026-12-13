package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/mock"
	"github.com/boscostix/InferGate/internal/provider"
)

type limitedProvider struct{ provider.Provider }

func (limitedProvider) Capabilities() provider.Capabilities { return provider.Capabilities{Chat: true} }

func TestRoutingRespectsCapabilities(t *testing.T) {
	cfg, err := config.Load("../../configs/gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Routing.DefaultStrategy = "round_robin"
	reg := provider.NewRegistry()
	for _, id := range []string{"chat", "both", "disabled"} {
		upstream := httptest.NewServer(mock.Handler(mock.Config{Tokens: 1, Rate: 100}))
		t.Cleanup(upstream.Close)
		p, err := provider.NewHTTP(id, "mock", upstream.URL, "", cfg.Server.RequestTimeout, 1)
		if err != nil {
			t.Fatal(err)
		}
		if id == "chat" {
			p = limitedProvider{p}
		}
		if err := reg.Register(provider.Entry{Provider: p, Enabled: id != "disabled", Weight: 1, MaxConcurrency: 1}); err != nil {
			t.Fatal(err)
		}
		if err := reg.Bind("auto", id, id+"-model"); err != nil {
			t.Fatal(err)
		}
		if id == "chat" {
			if err := reg.Bind("text", id, "text-only"); err != nil {
				t.Fatal(err)
			}
		}
	}
	h := Router(func() bool { return true }, NewChat(reg, cfg, "", nil))
	for _, tc := range []struct{ body, model string }{
		{streamBody, "both-model"}, {streamBody, "both-model"}, {requestBody, "chat-model"}, {requestBody, "both-model"},
	} {
		w := call(h, tc.body, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"model":"`+tc.model+`"`) {
			t.Fatalf("expected %s, status %d", tc.model, w.Code)
		}
	}
	if w := call(h, strings.Replace(streamBody, "auto", "text", 1), ""); w.Code != 503 {
		t.Fatal("substituted incompatible model")
	}
}
