package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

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

// live returns the current chart window for one instrument from the Go candle store, or from the provider when the store
// has no fresh bars: candles with the forming one flagged, the Supertrend line, signals and the quote. The console polls
// it, and a Desk tile sends tile=1, which asks the provider for a window less often. It is read-only here.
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
	out, err := s.liveFromStore(r.Context(), symbol, gran, r.URL.Query().Get("tile") == "1")
	if errors.Is(err, errLoading) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "candles_loading"})
		return
	}
	if errors.Is(err, marketdata.ErrNoTimeframe) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "no_timeframe"})
		return
	}
	if errors.Is(err, errNotLoaded) {
		body := map[string]any{"error": err.Error()}
		pair := symbol + "|" + gran
		if feed := s.cfg.FeedHealth.Load(); feed != nil && (slices.Contains(feed.Failing, pair) || slices.Contains(feed.Stale, pair) || slices.Contains(feed.Changed, pair)) {
			body["hint"] = staleHint
		}
		writeJSON(w, http.StatusServiceUnavailable, body)
		return
	}
	if err != nil {
		s.failRead(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// failRead answers a candle read error: 503 with a hint for a stale store, 503 for prices that are off, else 500.
func (s *Server) failRead(w http.ResponseWriter, err error) {
	if marketdata.IsPricesOff(err) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": pricesOffCode})
		return
	}
	if errors.Is(err, marketdata.ErrStale) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "hint": staleHint})
		return
	}
	s.fail500(w, err)
}

// pricesOffCode marks an answer without prices, because the operator hides the instrument or switched OANDA off.
const pricesOffCode = "prices_off"

// staleHint points the operator at the keeper's health conditions.
const staleHint = "check the keeper in health"

// price answers the near-live bid/ask for one instrument from the price provider, with no engine call. The
// console polls it while the Desk or the instrument page is visible. A closed market of a new source answers 502, with the
// close and the end of the newest M5 bar that the small charts read, as far as it is there in time.
func (s *Server) price(w http.ResponseWriter, r *http.Request) {
	symbol, ok := s.lookupSymbol(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown instrument"})
		return
	}
	ctx := r.Context()
	newSource := marketdata.IsNewSource(symbol)
	if newSource {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, newSourceWait) // the load goes on, and the next poll gets its result
		defer cancel()
	}
	p, err := s.prices.Price(ctx, symbol)
	if newSource && errors.Is(err, context.DeadlineExceeded) {
		err = marketdata.SourceError{Reason: "timeout"}
	}
	if errors.Is(err, marketdata.ErrClosed) {
		body := map[string]any{"error": err.Error(), "code": "market_closed"}
		if bars, err := s.windows.getNew(ctx, symbol, "M5", true); err == nil {
			last := bars[len(bars)-1] // a window without a bar is an error
			body["last"] = map[string]any{"mid": last.Close, "time": last.Time.Add(5 * time.Minute).UTC().Format(time.RFC3339)}
		}
		writeJSON(w, http.StatusBadGateway, body)
		return
	}
	if err != nil {
		body := map[string]any{"error": err.Error()}
		if marketdata.IsPricesOff(err) {
			body["code"] = pricesOffCode
		}
		writeJSON(w, http.StatusBadGateway, body)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// news answers the headlines for one instrument from the Go store; a failed store read is a 500.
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
	stored, err := s.storedNews(r.Context(), symbol, hours, 60)
	if err != nil {
		s.fail500(w, err)
		return
	}
	out, _ := json.Marshal(map[string]any{"ok": true, "instrument": symbol, "hours": hours, "items": stored}) // these types always marshal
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
