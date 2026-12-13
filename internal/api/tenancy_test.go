package api

import (
	"crypto/rand"
	"encoding/json"
	"github.com/boscostix/InferGate/internal/provider"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/boscostix/InferGate/internal/config"
	"github.com/boscostix/InferGate/internal/mock"
	"github.com/boscostix/InferGate/internal/tenant"
)

type fixture struct {
	t       *testing.T
	handler http.Handler
	admin   string
	db      *tenant.Store
}

func tenantGateway(t *testing.T, configure func(*config.Config), handlers ...http.Handler) *fixture {
	t.Helper()
	url := os.Getenv("INFERGATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INFERGATE_TEST_DATABASE_URL for tenant tests")
	}
	f := &fixture{t: t, admin: rand.Text() + rand.Text()}
	t.Setenv("INFERGATE_TENANCY_ENABLED", "true")
	t.Setenv("DATABASE_URL", url)
	t.Setenv("INFERGATE_ADMIN_KEY", f.admin)
	t.Setenv("INFERGATE_MOCK_URL", "")
	cfg, err := config.Load("../../configs/gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Routing.DefaultStrategy = "round_robin"
	if len(handlers) == 0 {
		handlers = []http.Handler{mock.Handler(mock.Config{Tokens: 1, Rate: 100})}
	}
	a, b := int64(1500000), int64(2000000)
	for i, h := range handlers {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		v := cfg.Providers[0]
		v.Base = s.URL
		v.InputPrice, v.OutputPrice = &a, &b
		if i == 0 {
			cfg.Providers[0] = v
			continue
		}
		v.ID = "backup"
		cfg.Providers = append(cfg.Providers, v)
		ep := cfg.Models[0].Endpoints[0]
		ep.Provider = v.ID
		cfg.Models[0].Endpoints = append(cfg.Models[0].Endpoints, ep)
	}
	if configure != nil {
		configure(&cfg)
	}
	registry, err := cfg.Registry()
	if err != nil {
		t.Fatal(err)
	}
	c := NewChat(registry, cfg, "", nil)
	f.db, err = tenant.Open(t.Context(), url)
	if err != nil {
		t.Fatal("test database unavailable")
	}
	t.Cleanup(f.db.Close)
	c.EnableTenancy(cfg, f.db, redisClient(t), f.admin)
	f.handler = Router(func() bool { return true }, c)
	return f
}

func (f *fixture) call(method, path, body, key string, code int, result any) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	if w.Code != code {
		f.t.Fatalf("%s %s: got %d want %d", method, path, w.Code, code)
	}
	if result != nil && json.Unmarshal(w.Body.Bytes(), result) != nil {
		f.t.Fatal("unexpected response format")
	}
	return w
}
func (f *fixture) provision(body string) (tenant.Tenant, tenant.Credential) {
	f.t.Helper()
	var a tenant.Tenant
	f.call("POST", "/admin/v1/tenants", body, f.admin, 201, &a)
	var k tenant.Credential
	f.call("POST", "/admin/v1/tenants/"+a.ID+"/keys", "", f.admin, 201, &k)
	if k.ID == "" || !strings.HasPrefix(k.Key, "ig_") {
		f.t.Fatal("invalid issued key")
	}
	return a, k
}

func (f *fixture) usage(id string) tenant.Usage {
	f.t.Helper()
	var result struct{ Data []tenant.Usage }
	f.call("GET", "/admin/v1/usage?tenant_id="+id, "", f.admin, 200, &result)
	if len(result.Data) != 1 || result.Data[0].TenantID != id {
		f.t.Fatal("incorrect tenant filter")
	}
	return result.Data[0]
}

const createTenant = `{"name":"test","allowed_models":["auto"]}`
const completions = "/v1/chat/completions"

func TestTenantAdmin(t *testing.T) {
	f := tenantGateway(t, nil)
	a, k := f.provision(`{"name":"tenant","allowed_models":["auto"],"requests_per_minute":1}`)
	_, other := f.provision(createTenant)
	f.call("GET", "/admin/v1/tenants", "", k.Key, 401, nil)
	f.call("GET", "/v1/models", "", f.admin, 401, nil)
	f.call("GET", "/admin/v1/tenants", "", f.admin, 200, nil)
	f.call("GET", "/admin/v1/providers", "", f.admin, 200, nil)
	f.call("GET", "/admin/v1/providers/mock/health", "", f.admin, 200, nil)
	f.call("POST", "/admin/v1/tenants", `{"name":"x","allowed_models":["missing"]}`, f.admin, 400, nil)
	f.call("POST", completions, requestBody, k.Key, 200, nil)
	f.call("POST", completions, requestBody, k.Key, 429, nil)
	f.call("POST", completions, requestBody, other.Key, 200, nil)
	path := "/admin/v1/tenants/" + a.ID
	f.call("PATCH", path, `{"allowed_models":[]}`, f.admin, 200, nil)
	f.call("POST", completions, requestBody, k.Key, 403, nil)
	f.call("PATCH", path, `{"status":"disabled"}`, f.admin, 200, nil)
	f.call("GET", "/v1/models", "", k.Key, 403, nil)
	f.call("DELETE", "/admin/v1/keys/"+k.ID, "", f.admin, 204, nil)
	f.call("GET", "/v1/models", "", k.Key, 401, nil)
}

func TestAttemptAccounting(t *testing.T) {
	for _, body := range []string{requestBody, streamBody} {
		f := tenantGateway(t, nil, reject(500), mock.Handler(mock.Config{Tokens: 1, Rate: 1000}))
		a, k := f.provision(createTenant)
		f.call("POST", completions, body, k.Key, 200, nil)
		u := f.usage(a.ID)
		if u.Requests != 1 || u.Attempts != 2 || u.Unknown != 1 || u.Unpriced != 1 || u.Input != 1 || u.Output != 1 || u.Cost != 4 || u.Incomplete != 0 {
			t.Fatalf("wrong attempt totals: %+v", u)
		}
	}
}

func TestIncompleteAccounting(t *testing.T) {
	f := tenantGateway(t, nil)
	a, _ := f.provision(createTenant)
	ctx := t.Context()
	req, err := f.db.Begin(ctx, a.ID, "auto", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if u := f.usage(a.ID); u.Incomplete != 1 {
		t.Fatal("pending request should be visible")
	}
	c := Chat{platform: &platform{store: f.db, cfg: config.Config{Tenancy: config.Tenancy{Timeout: time.Second}}}, session: &session{request: req}}
	// Force a database constraint failure on the second insert.
	c.record(ctx, "mock", "model", provider.Usage{}, time.Now(), nil)
	c.session.attempt = 0
	c.record(ctx, "mock", "model", provider.Usage{}, time.Now(), nil)
	c.finish(ctx, "success")
	if u := f.usage(a.ID); u.Incomplete != 1 || u.Attempts != 1 {
		t.Fatal("lost accounting failure")
	}
}
