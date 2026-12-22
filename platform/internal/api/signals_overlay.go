package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

// The imported signal history stops at the import. The instrument page also asks the engine for its current
// signals (at most 40 per timeframe), one small call per timeframe, so the list keeps up with new flips and verdicts.
// When Go owns alerts the current signals are the Go store's rows instead, and the engine is not asked.

// fetchEngineSignals returns the engine's newest signals for every timeframe of an instrument, and whether every
// timeframe answered. A ttl of zero always asks the engine and refreshes the cached copy. The whole fan-out gets 3 seconds, so a slow engine cannot
// stall the caller. When Go owns alerts each timeframe's rows come from the store; the ttl and the engine cache are
// not used, and a timeframe whose read fails makes the second result false.
func (s *Server) fetchEngineSignals(ctx context.Context, symbol string, grans []string, ttl time.Duration) ([]liveSignal, bool) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if alert.GoOwnsAlerts(ctx, s.st.DB) {
		var out []liveSignal
		all := true
		for _, gran := range grans {
			rows, err := s.storedRecentSignals(ctx, symbol, gran, 40)
			if err != nil {
				all = false
				continue
			}
			out = append(out, rows...)
		}
		return out, all
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var out []liveSignal
	all := true
	for _, gran := range grans {
		wg.Add(1)
		go func(gran string) {
			defer wg.Done()
			var raw struct {
				Signals []liveSignal `json:"signals"`
			}
			q := url.Values{"instrument": {symbol}, "granularity": {gran}, "limit": {"40"}}
			var err error
			// a zero ttl always asks the engine and stores the answer, so the page's cached read sees what the hub saw
			err = s.eng.GetCached(ctx, ttl, "/api/signals", q, &raw)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				all = false
				return
			}
			out = append(out, raw.Signals...)
		}(gran)
	}
	wg.Wait()
	return out, all
}

// engineSignals is the current-rows read for the instrument page: the engine's cached rows, or the Go store's rows
// when Go owns alerts. A timeframe that cannot be read contributes nothing, and the imported rows still show.
func (s *Server) engineSignals(ctx context.Context, symbol string, grans []string, ttl time.Duration) []liveSignal {
	out, _ := s.fetchEngineSignals(ctx, symbol, grans, ttl)
	return out
}

// signalFeed answers the console's signal feed for one pair: the engine's answer, or the Go store's newest rows when
// Go owns alerts. It applies the engine's limit rule: 1 to 100, else 10.
func (s *Server) signalFeed(engine http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !alert.GoOwnsAlerts(r.Context(), s.st.DB) {
			r.SetPathValue("path", "signals")
			engine.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			limit = 10
		}
		rows, err := alert.RecentSignals(r.Context(), s.st.DB, q.Get("instrument"), q.Get("granularity"), limit)
		if err != nil {
			s.fail500(w, err)
			return
		}
		out := make([]map[string]any, len(rows))
		for i, g := range rows {
			out[i] = map[string]any{"instrument": g.Instrument, "granularity": g.Granularity, "time": g.Time.UTC().Format(marketdata.EngineTime),
				"kind": g.Kind, "signal": g.Signal, "price": g.Price, "verdict": g.Verdict, "reason": g.Reason, "notified": g.Notified}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "signals": out})
	}
}

// signalKey identifies one signal row: the same bar and kind on the same timeframe is the same row,
// whichever source it came from.
func signalKey(gran string, t time.Time, kind string) string {
	return gran + "|" + t.UTC().Format(time.RFC3339Nano) + "|" + kind
}

// storedRecentSignals is the Go store's newest limit signals of one timeframe in the engine's row form.
func (s *Server) storedRecentSignals(ctx context.Context, symbol, gran string, limit int) ([]liveSignal, error) {
	rows, err := alert.RecentSignals(ctx, s.st.DB, symbol, gran, limit)
	if err != nil {
		return nil, err
	}
	out := make([]liveSignal, len(rows))
	for i, r := range rows {
		out[i] = liveSignal{Time: r.Time.UTC().Format(marketdata.EngineTime), Granularity: gran, Kind: r.Kind, Signal: r.Signal,
			Price: r.Price, Verdict: r.Verdict, Reason: r.Reason}
	}
	return out, nil
}
