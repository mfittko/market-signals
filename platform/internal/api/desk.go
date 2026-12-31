package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// slug turns a symbol into a URL-safe id: WTICO/USD becomes wtico-usd.
func slug(symbol string) string { return strings.ToLower(strings.ReplaceAll(symbol, "/", "-")) }

// lastRun is the newest run of an agent. An agent without runs and a run without a proposal omit the fields, because the
// console refuses null there.
type lastRun struct {
	LastRunID      *int64          `json:"lastRunId,omitempty"`
	LastStatus     *string         `json:"lastStatus,omitempty"`
	LastAt         *time.Time      `json:"lastAt,omitempty"`
	LastProposal   json.RawMessage `json:"lastProposal,omitempty"`
	LastValidation json.RawMessage `json:"lastValidation,omitempty"`
}

// lastRunCols are the columns of lastRun, in the order of dest.
const lastRunCols = `lr.id, lr.status, lr.created_at, lr.proposal, lr.validation`

func (l *lastRun) dest() []any {
	return []any{&l.LastRunID, &l.LastStatus, &l.LastAt, (*[]byte)(&l.LastProposal), (*[]byte)(&l.LastValidation)}
}

type deskAgent struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Granularity string `json:"granularity"`
	Runtime     string `json:"runtime"`
	Strategy    string `json:"strategy,omitempty"`
	Enabled     bool   `json:"enabled"`
	Legacy      bool   `json:"legacy"`
	lastRun
}

type deskRow struct {
	Symbol       string      `json:"symbol"`
	Slug         string      `json:"slug"`
	Name         string      `json:"name"`
	Market       string      `json:"market"`
	Granularity  []string    `json:"granularities"`
	DataThrough  *time.Time  `json:"dataThrough,omitempty"`
	Signals      int         `json:"signals"`
	LastSignal   *string     `json:"lastSignal,omitempty"`
	LastSignalAt *time.Time  `json:"lastSignalAt,omitempty"`
	Trades       int         `json:"trades"`
	Wins         int         `json:"wins"`
	Realized     float64     `json:"realized"`
	Agents       []deskAgent `json:"agents"`
	Live         bool        `json:"live"`
	Stale        bool        `json:"stale"`
}

func (s *Server) agentsByInstrument(r *http.Request) (map[string][]deskAgent, error) {
	rows, err := s.st.DB.QueryContext(r.Context(), `
		SELECT a.instrument, a.id, a.name, a.granularity, a.runtime, COALESCE(a.strategy_name,''), a.enabled, a.legacy_bot,
		       `+lastRunCols+`
		FROM agents a
		LEFT JOIN runs lr ON lr.id = (SELECT max(id) FROM runs WHERE agent_id=a.id)
		WHERE a.runtime <> 'mock'
		ORDER BY a.instrument, a.granularity, a.runtime, a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]deskAgent{}
	for rows.Next() {
		var inst string
		var a deskAgent
		if err := rows.Scan(append([]any{&inst, &a.ID, &a.Name, &a.Granularity, &a.Runtime, &a.Strategy, &a.Enabled, &a.Legacy}, a.dest()...)...); err != nil {
			return nil, err
		}
		out[inst] = append(out[inst], a)
	}
	return out, rows.Err()
}

// addGranularity adds one candle granularity of d and keeps the newest bar time over all of them.
// An instrument without candles has one row with a nil granularity.
func addGranularity(d *deskRow, gran *string, last *time.Time) {
	if gran == nil {
		return
	}
	d.Granularity = append(d.Granularity, *gran)
	if last != nil && (d.DataThrough == nil || last.After(*d.DataThrough)) {
		d.DataThrough = last
	}
}

// deskQuery reads the desk. The candle table is large. A skip scan visits each (instrument, granularity) once
// and reads its newest row from the primary key index, instead of every candle.
// It returns one row per instrument and granularity, and Go groups them per instrument.
// Each scanned time is a plain column, so SQLite reads it as a time.
// ins computes the per-instrument values once per instrument instead of once per granularity row. MATERIALIZED
// keeps SQLite from inlining them back into the per-row subqueries. ins holds each instrument's newest signal time,
// so no step sorts the whole signal table; among signals at that time the lowest granularity and kind win.
// paper counts the imported engine trades and the trades of the Go ledger. No trade is in both tables.
const deskQuery = `
		WITH RECURSIVE g(instrument, gran) AS (
		  SELECT i.symbol, (SELECT min(granularity) FROM candles c WHERE c.instrument=i.symbol) FROM instruments i
		  UNION ALL
		  SELECT g.instrument, (SELECT min(granularity) FROM candles c WHERE c.instrument=g.instrument AND c.granularity > g.gran)
		  FROM g WHERE g.gran IS NOT NULL
		),
		paper AS (
		  SELECT instrument, count(*) AS trades, count(*) FILTER (WHERE realized>0) AS wins, sum(realized) AS realized
		  FROM (SELECT instrument, realized FROM trades UNION ALL SELECT instrument, realized FROM ledger_trades)
		  GROUP BY instrument
		),
		ins AS MATERIALIZED (
		  SELECT i.symbol AS instrument,
		    (SELECT max(time) FROM signals s WHERE s.instrument=i.symbol) AS last_signal,
		    (SELECT count(*) FROM signals s WHERE s.instrument=i.symbol) AS signals,
		    COALESCE(paper.trades,0) AS trades, COALESCE(paper.wins,0) AS wins, COALESCE(paper.realized,0) AS realized,
		    (SELECT count(*) FROM agents a WHERE a.instrument=i.symbol AND a.enabled) AS agents
		  FROM instruments i LEFT JOIN paper ON paper.instrument=i.symbol
		)
		SELECT i.symbol, i.name, i.market, g.gran, c.time, ins.signals, ls.signal, ls.time, ins.trades, ins.wins, ins.realized
		FROM instruments i
		JOIN ins ON ins.instrument=i.symbol
		LEFT JOIN g ON g.instrument=i.symbol AND g.gran IS NOT NULL
		LEFT JOIN candles c ON c.instrument=g.instrument AND c.granularity=g.gran
		  AND c.time = (SELECT max(time) FROM candles m WHERE m.instrument=g.instrument AND m.granularity=g.gran)
		LEFT JOIN signals ls ON ls.instrument=i.symbol AND ls.time=ins.last_signal
		  AND NOT EXISTS (SELECT 1 FROM signals e WHERE e.instrument=ls.instrument AND e.time=ls.time
		    AND (e.granularity, e.kind) < (ls.granularity, ls.kind))
		ORDER BY ins.agents DESC, i.market, i.symbol, g.gran`

// desk lists every instrument that is not hidden, with its data, track record and agents.
func (s *Server) desk(w http.ResponseWriter, r *http.Request) {
	ag, err := s.agentsByInstrument(r)
	if err != nil {
		s.fail500(w, err)
		return
	}
	rows, err := s.st.DB.QueryContext(r.Context(), deskQuery)
	if err != nil {
		s.fail500(w, err)
		return
	}
	defer rows.Close()
	out := []deskRow{}
	stored := map[string]time.Time{} // "SYMBOL|GRAN" -> newest stored bar
	for rows.Next() {
		var d deskRow
		var gran *string
		var last *time.Time
		if err := rows.Scan(&d.Symbol, &d.Name, &d.Market, &gran, &last, &d.Signals, &d.LastSignal, &d.LastSignalAt, &d.Trades, &d.Wins, &d.Realized); err != nil {
			s.fail500(w, err)
			return
		}
		if gran != nil && last != nil {
			stored[d.Symbol+"|"+*gran] = *last
		}
		// the rows of one instrument are adjacent, because the order ends with its symbol and then the granularity
		if n := len(out); n > 0 && out[n-1].Symbol == d.Symbol {
			addGranularity(&out[n-1], gran, last)
			continue
		}
		d.Granularity = []string{}
		addGranularity(&d, gran, last)
		d.Slug = slug(d.Symbol)
		d.Agents = ag[d.Symbol]
		if d.Agents == nil {
			d.Agents = []deskAgent{}
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		s.fail500(w, err)
		return
	}
	snap, err := settings.Load(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	hidden, err := settings.Hidden(r.Context(), s.st.DB, snap.Values)
	if err != nil {
		s.fail500(w, err)
		return
	}
	// the sums also count the closed trades of the hidden instruments
	var realized float64
	var trades, wins int
	for _, d := range out {
		realized += d.Realized
		trades += d.Trades
		wins += d.Wins
	}
	out = slices.DeleteFunc(out, func(d deskRow) bool { return slices.Contains(hidden, d.Symbol) })
	// the store's newest bar per watched pair (watchers and bot keys)
	feed := map[string]time.Time{}
	for p := range marketdata.WatchedPairs(snap.Values) {
		if t, ok := stored[p]; ok {
			feed[p] = t
		}
	}
	s.overlayLive(r.Context(), out, feed)
	writeJSON(w, http.StatusOK, map[string]any{"instruments": out, "realized": realized, "trades": trades, "wins": wins})
}

type histCandle struct {
	Time   time.Time `json:"time"`
	Open   float64   `json:"open"`
	High   float64   `json:"high"`
	Low    float64   `json:"low"`
	Close  float64   `json:"close"`
	Volume float64   `json:"volume"`
}

// defaultGranularity is the timeframe of a chart that names none: a stored one, M5 first and then the one with the most
// candles. With no candles yet it is M5, so the page can draw its empty state.
func (s *Server) defaultGranularity(ctx context.Context, symbol string) (string, error) {
	gran := "M5"
	err := s.st.DB.QueryRowContext(ctx, `SELECT granularity FROM candles WHERE instrument=$1 GROUP BY granularity
		ORDER BY granularity='M5' DESC, count(*) DESC, granularity LIMIT 1`, symbol).Scan(&gran)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return gran, err
}

// instrument returns one instrument's chart window, signals and trades.
func (s *Server) instrument(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var symbol, name, market, kind string
	err := s.st.DB.QueryRowContext(ctx, `SELECT symbol, name, market, kind FROM instruments WHERE replace(lower(symbol),'/','-')=$1`, strings.ToLower(r.PathValue("slug"))).Scan(&symbol, &name, &market, &kind)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown instrument"})
		return
	}
	grans := []string{}
	// the newest bar time comes from the joined row, a plain column, so SQLite reads it as a time
	// CROSS JOIN reads the groups first and then finds each newest bar by its whole key; JOIN reads every bar twice
	grows, err := s.st.DB.QueryContext(ctx, `SELECT g.granularity, g.n, l.time FROM
		(SELECT granularity, count(*) AS n, max(time) AS last FROM candles WHERE instrument=$1 GROUP BY granularity) g
		CROSS JOIN candles l ON l.instrument=$1 AND l.granularity=g.granularity AND l.time=g.last
		ORDER BY g.n DESC, g.granularity`, symbol)
	if err != nil {
		s.fail500(w, err)
		return
	}
	type gran struct {
		Granularity string     `json:"granularity"`
		Candles     int        `json:"candles"`
		Last        *time.Time `json:"last"`
	}
	gs := []gran{}
	for grows.Next() {
		var g gran
		if err := grows.Scan(&g.Granularity, &g.Candles, &g.Last); err != nil {
			grows.Close()
			s.fail500(w, err)
			return
		}
		gs = append(gs, g)
		grans = append(grans, g.Granularity)
	}
	grows.Close()
	if err := grows.Err(); err != nil {
		s.fail500(w, err)
		return
	}
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	// a fund lists all its timeframes, because its chart needs no stored candle; the kind of today's markets has no list
	for _, g := range marketdata.Timeframes(kind) {
		if !contains(grans, g) {
			gs = append(gs, gran{Granularity: g})
			grans = append(grans, g)
		}
	}
	// a watched timeframe without candles is listed after the stored ones, so it shows before its first bar;
	// a watcher with an empty timeframe names no tab
	for _, p := range slices.Sorted(maps.Keys(marketdata.WatchedPairs(snap.Values))) {
		if inst, g, _ := strings.Cut(p, "|"); inst == symbol && g != "" && !contains(grans, g) {
			gs = append(gs, gran{Granularity: g})
			grans = append(grans, g)
		}
	}

	// a timeframe without candles is chosen only when requested, and then it is listed also when it is not watched, so its
	// page can switch it on; a kind with a fixed list has no other timeframe
	chosen := r.URL.Query().Get("granularity")
	if _, err := domain.GranularityDuration(chosen); err == nil && marketdata.Timeframes(kind) == nil && !contains(grans, chosen) {
		gs = append(gs, gran{Granularity: chosen})
		grans = append(grans, chosen)
	}
	if !contains(grans, chosen) {
		if chosen, err = s.defaultGranularity(ctx, symbol); err != nil {
			s.fail500(w, err)
			return
		}
	}
	candles := []histCandle{}
	if chosen != "" {
		crow, err := s.st.DB.QueryContext(ctx, `SELECT time, open, high, low, close, COALESCE(volume,0) FROM
			(SELECT * FROM candles WHERE instrument=$1 AND granularity=$2 ORDER BY time DESC LIMIT 120) x ORDER BY time`, symbol, chosen)
		if err != nil {
			s.fail500(w, err)
			return
		}
		for crow.Next() {
			var c histCandle
			if err := crow.Scan(&c.Time, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume); err != nil {
				crow.Close()
				s.fail500(w, err)
				return
			}
			candles = append(candles, c)
		}
		crow.Close()
		if err := crow.Err(); err != nil {
			s.fail500(w, err)
			return
		}
	}

	type sig struct {
		Granularity string    `json:"granularity"`
		Time        time.Time `json:"time"`
		Kind        string    `json:"kind"`
		Signal      string    `json:"signal"`
		Price       *float64  `json:"price"`
		Verdict     *string   `json:"verdict"`
		Reason      *string   `json:"reason"`
	}
	sigs := []sig{}
	// at most 40 per timeframe, so a busy M1 does not push the signals of the longer timeframes out
	srow, err := s.st.DB.QueryContext(ctx, `SELECT granularity, time, kind, signal, price, verdict, reason FROM
		(SELECT *, row_number() OVER (PARTITION BY granularity ORDER BY time DESC, kind DESC) AS n FROM signals WHERE instrument=$1)
		WHERE n <= 40 ORDER BY time DESC, granularity, kind LIMIT 100`, symbol)
	if err != nil {
		s.fail500(w, err)
		return
	}
	for srow.Next() {
		var g sig
		if err := srow.Scan(&g.Granularity, &g.Time, &g.Kind, &g.Signal, &g.Price, &g.Verdict, &g.Reason); err != nil {
			srow.Close()
			s.fail500(w, err)
			return
		}
		sigs = append(sigs, g)
	}
	srow.Close()
	if err := srow.Err(); err != nil {
		s.fail500(w, err)
		return
	}

	type trade struct {
		PositionID   int64     `json:"positionId"`
		Granularity  *string   `json:"granularity"`
		Side         string    `json:"side"`
		EntryPrice   float64   `json:"entryPrice"`
		EntryTime    time.Time `json:"entryTime"`
		ClosePrice   float64   `json:"closePrice"`
		CloseTime    time.Time `json:"closeTime"`
		Realized     float64   `json:"realized"`
		CloseReason  string    `json:"closeReason"`
		StrategyHash *string   `json:"strategyHash"`
	}
	trades := []trade{}
	// a ledger trade has no strategy hash, and its position id can equal the one of an imported trade
	trow, err := s.st.DB.QueryContext(ctx, `SELECT position_id, granularity, side, entry_price, entry_time, close_price, close_time, realized, close_reason, strategy_hash
		FROM trades WHERE instrument=$1
		UNION ALL
		SELECT position_id, granularity, side, entry_price, entry_time, close_price, close_time, realized, close_reason, NULL
		FROM ledger_trades WHERE instrument=$1
		ORDER BY close_time DESC, position_id DESC LIMIT 40`, symbol)
	if err != nil {
		s.fail500(w, err)
		return
	}
	for trow.Next() {
		var t trade
		if err := trow.Scan(&t.PositionID, &t.Granularity, &t.Side, &t.EntryPrice, &t.EntryTime, &t.ClosePrice, &t.CloseTime, &t.Realized, &t.CloseReason, &t.StrategyHash); err != nil {
			trow.Close()
			s.fail500(w, err)
			return
		}
		trades = append(trades, t)
	}
	trow.Close()
	if err := trow.Err(); err != nil {
		s.fail500(w, err)
		return
	}

	ag, err := s.agentsByInstrument(r)
	if err != nil {
		s.fail500(w, err)
		return
	}
	agents := ag[symbol]
	if agents == nil {
		agents = []deskAgent{}
	}
	out := map[string]any{
		"symbol": symbol, "slug": slug(symbol), "name": name, "market": market,
		"granularities": gs, "granularity": chosen, "candles": candles,
		"signals": sigs, "trades": trades, "agents": agents,
	}
	if err := s.chartBot(ctx, snap.Values, symbol, chosen, out); err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
