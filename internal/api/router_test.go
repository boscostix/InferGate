package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestProbes(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		ready        bool
		code         int
		status       string
	}{
		{"GET", "/healthz", true, 200, "healthy"},
		{"GET", "/readyz", true, 200, "ready"},
		{"GET", "/healthz", false, 200, "healthy"},
		{"GET", "/readyz", false, 503, "not_ready"},
		{"POST", "/healthz", true, 405, ""},
		{"GET", "/missing", true, 404, ""},
	} {
		r := Router(func() bool { return tc.ready }, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, w.Code, tc.code)
		}
		if tc.status == "" {
			continue
		}
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Header().Get("Content-Type") != "application/json" || body["status"] != tc.status || body["version"] != "0.1.0" {
			t.Errorf("%s: unexpected response %v", tc.path, w)
		}
	}
}
