package api

import (
	"cmp"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// oandaSweepAge is the age above which a sweep is too old, for getOandaSource and for degradedConditions.
const oandaSweepAge = 5 * time.Minute

// getOandaSource answers the result of the candle keeper's newest sweep for the instruments of OANDA, the uses of each
// instrument, since when the operator has OANDA switched off, and what holds it on. It sends no request to a provider, so it
// never waits for one.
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
	// the time of the last change of the switch, zero while the store holds none
	var switched time.Time
	if err := s.st.DB.QueryRowContext(r.Context(), `SELECT r.created_at FROM settings s JOIN settings_revisions r ON r.revision=s.revision
		WHERE s.key=$1`, settings.OandaOff).Scan(&switched); err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.fail500(w, err)
		return
	}
	var offSince *time.Time
	if settings.Off(snap.Values) {
		offSince = &switched
	}
	var rules int
	if err := s.st.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM alert_rules a JOIN instruments i ON i.symbol=a.instrument
		WHERE i.source=$1 AND a.expires_at > $2`, marketdata.SourceOanda, db.TS(time.Now())).Scan(&rules); err != nil {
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
	// a sweep that started before the last change of the switch can have left pairs out, also when it ended after it
	if feed := s.cfg.FeedHealth.Load(); feed != nil && !feed.Started.Before(switched) {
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
		"state": state, "checkedAt": checkedAt, "failing": failing, "stale": stale, "instruments": len(list), "instrumentUses": choice,
		"offSince": offSince, "holding": append([]settings.Use{}, settings.Holding(uses)...), "alertRules": rules})
}
