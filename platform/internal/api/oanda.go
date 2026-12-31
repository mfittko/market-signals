package api

import (
	"cmp"
	"net/http"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

// oandaSweepAge is the age above which a sweep is too old, for getOandaSource and for degradedConditions.
const oandaSweepAge = 5 * time.Minute

// getOandaSource answers the result of the candle keeper's newest sweep for the instruments of OANDA. It sends no
// request to a provider, so it never waits for one.
func (s *Server) getOandaSource(w http.ResponseWriter, r *http.Request) {
	list, err := s.sourceInstruments(r.Context(), marketdata.SourceOanda)
	if err != nil {
		s.fail500(w, err)
		return
	}
	names := map[string]string{}
	for _, in := range list {
		names[in.Symbol] = in.Name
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
		"state": state, "checkedAt": checkedAt, "failing": failing, "stale": stale, "instruments": len(list)})
}
