package api

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// paperPreview answers how large the next paper trade of a pair can get and, for a plan, what it loses at the stop. The entry
// of a plan is the price at which the trade opens, with the spread in it. The route reads no price and writes nothing.
func (s *Server) paperPreview(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, code, text string) {
		writeJSON(w, status, map[string]any{"error": text, "code": code})
	}
	planRefused := func(text string) { refuse(http.StatusBadRequest, "plan_refused", text) }
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		planRefused("The request cannot be read. Encode the value of each field for a web address.")
		return
	}
	required, plan := []string{"instrument", "granularity"}, []string{"side", "entry", "stop"}
	for _, name := range slices.Sorted(maps.Keys(q)) {
		if len(q[name]) > 1 || !slices.Contains(slices.Concat(required, plan), name) {
			planRefused(fmt.Sprintf("%q: unknown or repeated field. Send only instrument, granularity, side, entry and stop, each one once.", name))
			return
		}
	}
	if q.Has("side") || q.Has("entry") || q.Has("stop") {
		required = append(required, plan...)
	}
	for _, name := range required {
		if q.Get(name) == "" {
			planRefused(name + ": missing. Send instrument and granularity, and side, entry and stop together or not at all.")
			return
		}
	}
	instrument, granularity, side := q.Get("instrument"), q.Get("granularity"), q.Get("side")
	ctx := r.Context()
	// An instrument that is not stored would get default terms without its spread.
	var stored bool
	if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM instruments WHERE symbol = ?)`, instrument).Scan(&stored); err != nil {
		s.fail500(w, err)
		return
	}
	if !stored || checkScope(instrument, granularity) != nil || settings.NoSignals(instrument) && !settings.AlpacaBotPair(instrument+"|"+granularity) {
		refuse(http.StatusBadRequest, "pair_unsupported", "This pair cannot have a paper bot. Choose an Alpaca instrument in M5, M15 or M30, or an OANDA instrument in M1, M5, M15 or H1.")
		return
	}
	var entry, stop float64
	if side != "" {
		if side != "long" && side != "short" {
			planRefused("side: choose long or short.")
			return
		}
		for _, f := range []struct {
			name string
			to   *float64
		}{{"entry", &entry}, {"stop", &stop}} {
			// The range keeps every result finite, which JSON needs.
			if *f.to, err = strconv.ParseFloat(q.Get(f.name), 64); err != nil || !(*f.to >= 1e-6 && *f.to <= 1e9) {
				planRefused(f.name + ": enter a price above 0, from 0.000001 to 1000000000, with a point for the decimals.")
				return
			}
		}
	}

	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	bot, err := strategy.ResolveBotFor(ctx, snap.Values, instrument, granularity, strategy.Store{Q: s.st.DB})
	if err != nil {
		s.fail500(w, err)
		return
	}
	terms, err := queue.ResolvePaperTerms(snap.Values, bot, instrument, entry, s.cfg.SpreadsFile)
	if err != nil {
		s.fail500(w, err)
		return
	}
	in := ledger.OpenInput{Instrument: instrument, Side: side, Stop: stop,
		Price:    ledger.EntryPrice(side, entry, -terms.Spread), // the ledger adds the spread again
		Leverage: terms.Leverage, Spread: terms.Spread, Commission: terms.Commission,
		RiskPct: terms.RiskPct, AllocationPct: terms.AllocationPct, MaxPositions: terms.MaxPositions}
	preview, err := ledger.Preview(ctx, s.st.DB, in, time.Now())
	switch {
	case errors.Is(err, ledger.ErrNoAccount):
		refuse(http.StatusConflict, "no_paper_account", "No paper account exists. Stop the api. Then import a Node paper book into this database with cmd/ledger-import and --commit, or start the api with a new, empty database file and keep the old file.")
	case errors.Is(err, ledger.ErrSide):
		where := "below"
		if side == "short" {
			where = "above"
		}
		planRefused(fmt.Sprintf("stop: enter a price %s %.8g for a %s. This is the entry without the spread of %.8g.", where, in.Price, side, in.Spread))
	case errors.Is(err, ledger.ErrInvalid):
		planRefused(fmt.Sprintf("entry: too small for the spread of %.8g. Enter the price at which the trade opens.", in.Spread))
	case err != nil:
		s.fail500(w, err)
	default:
		writeJSON(w, http.StatusOK, preview)
	}
}
