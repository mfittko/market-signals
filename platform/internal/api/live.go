package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

// lookupSymbol resolves a URL slug to its instrument symbol.
func (s *Server) lookupSymbol(r *http.Request) (string, bool) {
	return s.symbolForSlug(r.Context(), r.PathValue("slug"))
}

const liveWindow = 480 // candles in the live chart window

type liveCandle struct {
	Time     string  `json:"time"`
	Open     float64 `json:"open"`
	High     float64 `json:"high"`
	Low      float64 `json:"low"`
	Close    float64 `json:"close"`
	Volume   float64 `json:"volume"`
	Complete bool    `json:"complete"`
}

type liveSignal struct {
	Time        string   `json:"time"`
	Granularity string   `json:"granularity"`
	Kind        string   `json:"kind"`
	Signal      string   `json:"signal"`
	Price       *float64 `json:"price"`
	Verdict     *string  `json:"verdict"`
	Reason      *string  `json:"reason"`
}

// live returns the current chart window for one instrument from the Go candle store: candles with the forming one
// flagged, the Supertrend line, signals and the quote. The console polls it. It is read-only here.
func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	symbol, ok := s.lookupSymbol(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown instrument"})
		return
	}
	gran := r.URL.Query().Get("granularity")
	if gran == "" {
		gran = "M5"
	}
	out, err := s.liveFromStore(r.Context(), symbol, gran)
	if err != nil {
		s.failRead(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// failRead answers a candle read error: 503 with a hint for a stale store, else 500.
func (s *Server) failRead(w http.ResponseWriter, err error) {
	if errors.Is(err, marketdata.ErrStale) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "hint": staleHint})
		return
	}
	s.fail500(w, err)
}

// staleHint points the operator at the keeper's health conditions.
const staleHint = "check the keeper in health"

// price answers the near-live bid/ask for one instrument from the price provider, with no engine call. The
// console polls it while the Desk or the instrument page is visible.
func (s *Server) price(w http.ResponseWriter, r *http.Request) {
	symbol, ok := s.lookupSymbol(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown instrument"})
		return
	}
	p, err := s.prices.Price(r.Context(), symbol)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// news answers the headlines for one instrument from the Go store when Go owns news; otherwise it proxies the
// engine's cached copy.
func (s *Server) news(w http.ResponseWriter, r *http.Request) {
	symbol, ok := s.lookupSymbol(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown instrument"})
		return
	}
	hours := 24
	if n, err := strconv.Atoi(r.URL.Query().Get("hours")); err == nil && n >= 1 && n <= 336 {
		hours = n
	}
	var out json.RawMessage
	stored, owned, err := s.storedNews(r.Context(), symbol, hours, 60)
	if err != nil {
		s.fail500(w, err)
		return
	}
	q := url.Values{"instrument": {symbol}, "hours": {strconv.Itoa(hours)}, "limit": {"60"}}
	if owned {
		out, _ = json.Marshal(map[string]any{"ok": true, "instrument": symbol, "hours": hours, "items": stored}) // these types always marshal
	} else if err := s.eng.GetCached(r.Context(), newsTTL, "/api/news", q, &out); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "hint": "the engine is not reachable, so news cannot be read"})
		return
	}
	var name string
	_ = s.st.DB.QueryRowContext(r.Context(), `SELECT name FROM instruments WHERE symbol=$1`, symbol).Scan(&name)
	w.Header().Set("content-type", "application/json")
	_, _ = w.Write(s.triageNews(r.Context(), symbol, name, out))
}

// symbolForSlug maps a URL slug such as wtico-usd to the instrument symbol.
func (s *Server) symbolForSlug(ctx context.Context, slug string) (string, bool) {
	var symbol string
	err := s.st.DB.QueryRowContext(ctx, `SELECT symbol FROM instruments WHERE replace(lower(symbol),'/','-')=$1`, strings.ToLower(slug)).Scan(&symbol)
	return symbol, err == nil
}
