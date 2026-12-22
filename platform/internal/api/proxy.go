package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

// engineRoutes is the allowlist of engine routes the console may reach through
// /api/v1/engine/. Everything else answers 404, so the proxy never becomes a
// general gateway to the engine. Secrets come back masked from the engine itself.
// POST /chat reaches the engine copilot and its write tools: save_memory stores a
// standing note that the signal filter and the paper bot's deliberation read as
// advisory text, and save_strategy and save_gate_prompt store inactive drafts.
// No chat tool places or changes a trade or writes paper bot settings.
var engineRoutes = map[string]bool{
	"GET /settings": true, "POST /settings": true,
	"GET /threads": true, "DELETE /threads": true,
	"GET /messages":  true,
	"POST /chat":     true,
	"GET /portfolio": true, "GET /signals": true,
}

// consoleSettingsKeys is the allowlist of engine settings the console Settings page writes.
// Every other key is refused. That keeps out the bot object (paper bot switches, allocation
// and risk change what the engine trades; console agents only advise), keys ending in Bin
// (an executable the engine runs), file paths such as notesFile, and any key the engine
// adds later. A new console field must be added here.
var consoleSettingsKeys = map[string]bool{
	// Chat and model
	"provider": true, "models": true, "OPENAI_BASE_URL": true, "OPENAI_API_KEY": true,
	"ANTHROPIC_API_KEY": true, "maxCompletionTokens": true,
	// Watchers
	"watchers": true,
	// Alerts
	"PUSHOVER_ENABLED": true, "PUSHOVER_USER": true, "PUSHOVER_TOKEN": true,
	// Signal filter, indicators and news
	"ind": true, "freshBars": true, "impulseVolMult": true, "impulseVolWindow": true,
	"impulseCooldownBars": true, "filterMaxCompletionTokens": true, "keepFresh": true,
	"sentinelSourceFootnotes": true, "NEWSAPI_AI_MODE": true, "GNEWS_MODE": true,
	// Live prediction
	"TYPESAFE_API_KEY": true, "predictionEnabled": true,
}

// refusedSettingsKeys lists, sorted, the patch keys the console may not write.
func refusedSettingsKeys(patch map[string]json.RawMessage) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(patch)) {
		if !consoleSettingsKeys[k] {
			out = append(out, k)
		}
	}
	return out
}

// settingsRevisionHeader names the store revisions before and after the import of an engine save, as "6 7". A
// console tab that holds the first one moves to the second, so its own engine save is no conflict for it.
const settingsRevisionHeader = "X-MS-Settings-Revision"

// importEngineSave mirrors the engine file into the store after the engine accepted a settings save. A failed
// import is logged and the engine's answer stands.
func (s *Server) importEngineSave(res *http.Response) error {
	req := res.Request
	if s.cfg.SettingsPath == "" || res.StatusCode != http.StatusOK || req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/api/settings") {
		return nil
	}
	// The engine has saved, so a browser that leaves now must not stop the import.
	rep, err := settings.Import(context.WithoutCancel(req.Context()), s.st.DB, s.cfg.SettingsPath)
	if err != nil {
		s.log.Error("settings import failed after a console save; the stored settings stay", "err", err)
		return nil
	}
	if len(rep.Skipped) > 0 {
		s.log.Warn("settings import skipped keys after a console save", "skipped", rep.Skipped)
	}
	before := rep.Revision
	if len(rep.Changed) > 0 {
		before-- // a write adds exactly one revision
	}
	res.Header.Set(settingsRevisionHeader, fmt.Sprintf("%d %d", before, rep.Revision))
	return nil
}

// engineProxy forwards an allowlisted request to the engine. Chat replies can
// take a minute, so the response header wait is generous.
func (s *Server) engineProxy() http.Handler {
	target, err := url.Parse(s.cfg.EngineURL)
	if err != nil || s.cfg.EngineURL == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "engine URL is not configured"})
		})
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.Transport = &http.Transport{ResponseHeaderTimeout: 180 * time.Second}
	rp.ModifyResponse = s.importEngineSave
	// One settings save at a time, from the watcher guard to the import. Else an import could store a file that a
	// later save has already replaced.
	var saving sync.Mutex
	rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "engine unreachable", "hint": err.Error()})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub := "/" + r.PathValue("path")
		if !engineRoutes[r.Method+" "+sub] {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not an allowed engine route"})
			return
		}
		if r.Method == http.MethodPost && sub == "/settings" {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
			var patch map[string]json.RawMessage
			if err != nil || json.Unmarshal(body, &patch) != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "settings must be a JSON object"})
				return
			}
			if ks := refusedSettingsKeys(patch); len(ks) > 0 {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "the console may not write the engine settings " + strings.Join(ks, ", "), "hint": "change them in the engine's own settings page"})
				return
			}
			saving.Lock()
			defer saving.Unlock()
			if wl, ok := patch["watchers"]; ok {
				if msg := s.watcherRemovalRefusal(r.Context(), wl); msg != "" {
					writeJSON(w, http.StatusConflict, map[string]any{"error": msg})
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/api" + sub
		r2.Header.Del("Origin") // the engine trusts only its own origin; the console origin was checked by originGuard
		r2.Header.Del("Cookie")
		tools.CountRequest(r2.Method, r2.URL.Path)
		rp.ServeHTTP(w, r2)
	})
}
