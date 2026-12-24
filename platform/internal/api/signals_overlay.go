package api

import (
	"net/http"
	"strconv"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

// signalFeed answers the console's signal feed for one pair with the newest stored rows. It applies the engine's
// limit rule: 1 to 100, else 10.
func (s *Server) signalFeed(w http.ResponseWriter, r *http.Request) {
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
