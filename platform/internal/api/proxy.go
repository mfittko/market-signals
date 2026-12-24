package api

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/mfittko/market-signals/platform/internal/tools"
)

// engineRoutes is the allowlist of engine routes the console may reach through
// /api/v1/engine/. A GET, HEAD or POST outside this list answers 404, any other method
// answers 405 from the router, so the proxy never becomes a general gateway to the engine.
// The list is empty, so no request reaches the engine: Go owns the settings, strategies and memories, and every
// signal read uses the Go store. A console tab from before a deploy gets 404, or 502 without an engine URL.
var engineRoutes = map[string]bool{}

// engineProxy forwards an allowlisted request to the engine.
func (s *Server) engineProxy() http.Handler {
	target, err := url.Parse(s.cfg.EngineURL)
	if err != nil || s.cfg.EngineURL == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "engine URL is not configured"})
		})
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.Transport = &http.Transport{ResponseHeaderTimeout: 180 * time.Second}
	rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "engine unreachable", "hint": err.Error()})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub := "/" + r.PathValue("path")
		if !engineRoutes[r.Method+" "+sub] {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not an allowed engine route"})
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/api" + sub
		r2.Header.Del("Origin") // the engine trusts only its own origin; the console origin was checked by originGuard
		r2.Header.Del("Cookie")
		tools.CountRequest(r2.Method, r2.URL.Path)
		rp.ServeHTTP(w, r2)
	})
}
