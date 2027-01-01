package api

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
)

// The Go store owns the settings. Writes here do not reach the engine, and no import overwrites them.

const maxSettingsBody = 256 << 10

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	snap, err := settings.Load(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": snap.Revision, "settings": settings.Masked(snap.Values)})
}

// modelPrice answers the price per million tokens that the spend ledger uses for a model now, and its source.
func (s *Server) modelPrice(w http.ResponseWriter, r *http.Request) {
	model := r.URL.Query().Get("model")
	if strings.TrimSpace(model) == "" || utf8.RuneCountInString(model) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "model must be a name with 1 to 200 characters"})
		return
	}
	snap, err := settings.Load(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	prices, _ := spend.Config(snap.Values)
	p, pricedAs := spend.ModelPrice(prices, model)
	source := "careful"
	if _, own := prices[model]; own { // an own price has the name as priced_as, and a model can have the name of a source
		source = "own"
	} else if pricedAs == spend.LiteLLM {
		source = "litellm"
	}
	writeJSON(w, http.StatusOK, map[string]any{"inputPerMTok": p.InputPerMTok, "outputPerMTok": p.OutputPerMTok, "source": source})
}

// directLocal reports whether the request comes from a loopback peer without proxy headers. A request with proxy
// headers came through a proxy on the host, such as the console's. An empty header counts too, because a caller can
// send one before the line that the proxy adds.
func directLocal(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	proxied := len(r.Header.Values("X-Forwarded-For")) > 0 || len(r.Header.Values("X-Forwarded-Host")) > 0 || len(r.Header.Values("Forwarded")) > 0
	ip, perr := netip.ParseAddr(host)
	return err == nil && perr == nil && ip.IsLoopback() && !proxied
}

// Test hooks for CapAwareLLM.
var (
	llmSettings = settings.LLM
	spendToday  = spend.Today
)

// CapAwareLLM is the per-call model config of the worker and the api's own gateway: the provider from the
// settings and whether today's model spend reached the daily cap.
func CapAwareLLM(ctx context.Context, d *sql.DB) (runtime.ProviderConfig, error) {
	base, key, model, ok, err := llmSettings(ctx, d)
	if err != nil {
		return runtime.ProviderConfig{}, err
	}
	spent, capUSD, err := spendToday(ctx, d, time.Now())
	if err != nil {
		return runtime.ProviderConfig{}, err
	}
	return runtime.ProviderConfig{Configured: ok, BaseURL: base, APIKey: key, Model: model, CapReached: spend.CapReached(spent, capUSD)}, nil
}

// RecordSpend is the spend recorder of the worker route and the api's own gateway. The api prices the call.
func RecordSpend(d *sql.DB) func(context.Context, runtime.SpendCall) error {
	return func(ctx context.Context, c runtime.SpendCall) error {
		return spend.Record(ctx, d, spend.Call{CallSite: c.CallSite, Provider: c.Provider, Model: c.Model,
			PromptTokens: c.PromptTokens, CompletionTokens: c.CompletionTokens, Estimated: c.Estimated, RunID: c.RunID})
	}
}

// llmConfig gives the worker its model provider, key included, and the cap state for one model call. It
// returns the provider fields and capReached and nothing else.
func (s *Server) llmConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg, err := CapAwareLLM(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// recordSpend stores one worker model call. The body carries no cost: the api prices the call from its own table.
func (s *Server) recordSpend(w http.ResponseWriter, r *http.Request) {
	var c runtime.SpendCall
	if !decode(w, r, &c, 4<<10) {
		return
	}
	// a padded call site would be stored as a site of its own. The model is stored as sent, like the api's own
	// gateway does: the provider already billed it, so refusing a padded model would lose a paid row.
	badSite := c.CallSite == "" || strings.TrimSpace(c.CallSite) != c.CallSite
	if badSite || strings.TrimSpace(c.Model) == "" || c.PromptTokens < 0 || c.CompletionTokens < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "callSite is required without surrounding spaces, model is required and token counts must be >= 0"})
		return
	}
	if err := RecordSpend(s.st.DB)(r.Context(), c); err != nil {
		s.fail500(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) patchSettings(w http.ResponseWriter, r *http.Request) {
	var patch map[string]any
	if !decode(w, r, &patch, maxSettingsBody) {
		return
	}
	// baseRevision is the revision the edit is based on (platform/docs/write-preconditions.md).
	// A missing one counts as 0, so a write may omit it only while the current revision is 0.
	raw, sent := patch["baseRevision"]
	delete(patch, "baseRevision")
	f, isNum := raw.(float64)
	// A JSON number decodes as float64, which holds integers exactly only up to 2^53-1.
	if sent && (!isNum || f < 0 || f != math.Trunc(f) || f > 1<<53-1) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "baseRevision must be a non-negative integer", "code": "invalid_setting"})
		return
	}
	base := int64(f)
	snap, changed, ok := s.writeSettings(w, r, settings.FromAPI, patch, &base, sent)
	if ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": snap.Revision, "changed": changed, "settings": settings.Masked(snap.Values)})
	}
}

// checkFilterProgram refuses a choice of claude-code for the alert filter without a usable program. It passes an invalid
// patch and a stale base, because settings.Write refuses these first.
func (s *Server) checkFilterProgram(ctx context.Context, o settings.Origin, patch map[string]any, base *int64) error {
	own, _ := patch[settings.FilterModel].(map[string]any)
	if own["provider"] != runtime.ClaudeCodeProvider || settings.CheckAll(o, patch) != nil {
		return nil
	}
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil || base != nil && *base != snap.Revision || claudeUsable(s.cfg.ClaudeBin, snap.Values) {
		return err
	}
	return settings.FilterNeedsProgram
}

// writeSettings stores patch and answers a refusal itself. ok is false when it answered.
// A nil base skips the revision check; sent tells whether the caller named the base.
func (s *Server) writeSettings(w http.ResponseWriter, r *http.Request, o settings.Origin, patch map[string]any, base *int64, sent bool) (settings.Snapshot, []string, bool) {
	var snap settings.Snapshot
	var changed []string
	err := s.checkFilterProgram(r.Context(), o, patch, base)
	if err == nil {
		snap, changed, err = settings.Write(r.Context(), s.st.DB, o, patch, base)
	}
	var unusable settings.FilterModelError
	var pe settings.PairError
	var held settings.PositionError
	var used settings.UseError
	var stale settings.StaleError
	switch {
	case errors.As(err, &stale) && !sent:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "baseRevision is required once the settings revision is above 0",
			"hint": "send the revision you loaded", "code": "base_revision_required"})
	case errors.As(err, &stale):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "another tab or client changed the settings",
			"hint": "reload to see the current settings", "code": "stale_base_revision", "currentRevision": stale.Current})
	case errors.Is(err, settings.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_setting"})
	case errors.Is(err, settings.ErrNoSignals), errors.Is(err, settings.AlpacaFlatBot), errors.Is(err, settings.AlpacaNoBot):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "market_without_signals"})
	case errors.Is(err, settings.AlpacaTimeframe):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "alpaca_timeframe"})
	case errors.Is(err, settings.AlpacaPairLimit):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "alpaca_pair_limit"})
	case errors.Is(err, settings.AlpacaMissing):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "alpaca_instrument_missing"})
	case errors.As(err, &unusable):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "filter_model_unusable"})
	case errors.As(err, &pe):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "bot_needs_pair", "pairs": pe.Pairs})
	case errors.As(err, &held):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "position_needs_pair", "pairs": held.Pairs})
	case errors.As(err, &used):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "prices_in_use", "uses": used.Uses})
	case err != nil:
		s.fail500(w, err)
	default:
		return snap, changed, true
	}
	return snap, changed, false
}

// putBotModelCalls sets the paid-call switch of the Go bot from {"botModelCalls": true|false} and answers the stored value.
func (s *Server) putBotModelCalls(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !decode(w, r, &body, 4<<10) {
		return
	}
	on, isBool := body[settings.BotModelCalls].(bool)
	if !isBool || len(body) != 1 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `the body must be {"botModelCalls": true} or {"botModelCalls": false}`, "code": "invalid_setting"})
		return
	}
	snap, changed, ok := s.writeSettings(w, r, settings.FromOperator, map[string]any{settings.BotModelCalls: on}, nil, false)
	if ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": snap.Revision, "changed": changed, settings.BotModelCalls: snap.Values[settings.BotModelCalls] == true})
	}
}
