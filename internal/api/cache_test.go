package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/mock"
	"github.com/boscostix/InferGate/internal/provider"
)

func TestCacheConsent(t *testing.T) {
	h := make(http.Header)
	if cacheAllowed(h) {
		t.Fatal("cached without request consent")
	}
	h.Set(cacheHeader, "allow")
	if !cacheAllowed(h) {
		t.Fatal("missed opt-in")
	}
	h.Add("Cache-Control", "max-age=0")
	h.Add("Cache-Control", "public, NO-STORE")
	if cacheAllowed(h) {
		t.Fatal("ignored no-store")
	}
}

func TestCacheIdentity(t *testing.T) {
	i := cacheIdentity{Tenant: "a", Provider: "p", Revision: "v1", Model: "m"}
	if err := json.Unmarshal([]byte(requestBody), &i.Request); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*cacheIdentity){
		func(v *cacheIdentity) { v.Tenant = "b" },
		func(v *cacheIdentity) { v.Model = "other" },
		func(v *cacheIdentity) { v.Revision = "v2" },
		func(v *cacheIdentity) { v.Origin = "http://other" },
		func(v *cacheIdentity) { v.Provider = "q" },
		func(v *cacheIdentity) { v.Request.Temperature = nil },
		func(v *cacheIdentity) { v.Request.Messages = []provider.Message{} },
		func(v *cacheIdentity) { v.Request.Model = "other" },
	} {
		v := i
		change(&v)
		if i.key() == v.key() {
			t.Fatal("missing identity field")
		}
	}
}

func (f *fixture) cacheCall(key, body, want string, status int) string {
	f.t.Helper()
	r := httptest.NewRequest("POST", completions, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set(cacheHeader, "allow")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != status {
		f.t.Fatalf("got HTTP %d, want %d", w.Code, status)
	}
	if status != 200 {
		return ""
	}
	if got := w.Header().Get(cacheHeader); got != want {
		f.t.Fatalf("got cache %q, want %q", got, want)
	}
	if body == streamBody {
		return ""
	}
	var out provider.Response
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
		f.t.Fatal("missing completion")
	}
	return out.ID
}

func enableCache(cfg *config.Config) { cfg.Cache.Enabled = true }

func TestCacheIsolationAndQuota(t *testing.T) {
	f := tenantGateway(t, enableCache)
	a, k := f.provision(`{"name":"a","allowed_models":["auto"],"requests_per_minute":2}`)
	_, other := f.provision(createTenant)
	first := f.cacheCall(k.Key, requestBody, "miss", 200)
	f.cacheCall(other.Key, requestBody, "miss", 200)
	if f.cacheCall(k.Key, requestBody, "hit", 200) == first {
		t.Error("reused completion ID")
	}
	if u := f.usage(a.ID); u.Attempts != 1 || u.Cached != 1 || u.Cost != 4 || u.Requests != 2 {
		t.Fatalf("cache billing %+v", u)
	}
	f.cacheCall(k.Key, requestBody, "", 429)
	f.cacheCall(other.Key, streamBody, "bypass", 200)
	f.call("DELETE", "/admin/v1/keys/"+other.ID, "", f.admin, 204, nil)
	f.cacheCall(other.Key, requestBody, "", 401)
}

func TestTruncatedResponseNeverCached(t *testing.T) {
	f := tenantGateway(t, enableCache, mock.Handler(mock.Config{Tokens: 3, Rate: 1000}))
	_, k := f.provision(createTenant)
	for range 2 {
		f.cacheCall(k.Key, requestBody, "miss", 200)
	}
}
