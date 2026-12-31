package api

import (
	"cmp"
	"net/http"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// oandaSweepAge is the age above which a sweep is too old, for getOandaSource and for degradedConditions.
const oandaSweepAge = 5 * time.Minute

// getOandaSource answers the result of the candle keeper's newest sweep for the instruments of OANDA, and the uses of each
// instrument. It sends no request to a provider, so it never waits for one.
func (s *Server) getOandaSource(w http.ResponseWriter, r *http.Request) {
	list, err := s.sourceInstruments(r.Context(), marketdata.SourceOanda)
	if err != nil {
		s.fail500(w, err)
		return
	}
	snap, err := settings.Load(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	uses, err := settings.Uses(r.Context(), s.st.DB, snap.Values)
	if err != nil {
		s.fail500(w, err)
		return
	}
	type used struct {
		sourceInstrument
		Uses []settings.Use `json:"uses"`
	}
	names, choice := map[string]string{}, []used{}
	for _, in := range list {
		names[in.Symbol] = in.Name
		choice = append(choice, used{in.sourceInstrument, append([]settings.Use{}, uses[in.Symbol]...)}) // an empty list, never JSON null
	}
	type pair struct {
		sourceInstrument
		Granularity string `json:"granularity"`
	}
	pairs := func(combos []string) []pair {
		out := []pair{}
		for _, combo := range combos {
			symbol, granularity, _ := strings.Cut(combo, "|")
			if !marketdata.IsNewSource(symbol) {
				out = append(out, pair{sourceInstrument{symbol, cmp.Or(names[symbol], symbol)}, granularity})
			}
		}
		return out
	}
	state, checkedAt, failing, stale := "unknown", (*time.Time)(nil), []pair{}, []pair{}
	if feed := s.cfg.FeedHealth.Load(); feed != nil {
		checkedAt, failing, stale = new(feed.At.UTC()), pairs(feed.Failing), pairs(feed.Stale)
		switch {
		case time.Since(feed.At) > oandaSweepAge: // stays unknown
		case len(failing)+len(stale) > 0:
			state = "fault"
		default:
			state = "ok"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": marketdata.SourceOanda, "name": marketdata.Oanda{}.Info().Name,
		"state": state, "checkedAt": checkedAt, "failing": failing, "stale": stale, "instruments": len(list), "instrumentUses": choice})
}
