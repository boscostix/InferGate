package api

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
)

func Router(ready func() bool, chat *Chat) http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { probe(w, http.StatusOK, "healthy") })
	r.Get("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready() {
			probe(w, http.StatusServiceUnavailable, "not_ready")
			return
		}
		probe(w, http.StatusOK, "ready")
	})
	if chat != nil {
		if chat.exposeMetrics {
			r.Method(http.MethodGet, "/metrics", chat.metrics.Handler)
		}
		r.Mount("/v1", chat.routes())
		if chat.platform != nil {
			r.Mount("/admin/v1", chat.adminRoutes())
		}
	}
	return r
}

func probe(w http.ResponseWriter, code int, status string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status, "version": "0.1.0"})
}
