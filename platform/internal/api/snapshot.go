package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"github.com/mfittko/market-signals/platform/fixtures"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

func demoSnapshot(a queue.Agent) (json.RawMessage, error) {
	var m map[string]any
	if err := json.Unmarshal(fixtures.DemoFlip, &m); err != nil {
		return nil, err
	}
	m["instrument"], m["granularity"] = a.Instrument, a.Granularity
	m["capturedAt"] = time.Now().UTC().Format(time.RFC3339)
	envelope(m, "missing") // the demo carries no indicators
	return json.Marshal(m)
}

// envelope labels a JSON-object snapshot with the envelope version it follows and contextStatus: "complete" when its
// indicators describe the event's own moment, "missing" when they are absent or were read after the event.
func envelope(m map[string]any, status string) {
	m["envelopeVersion"], m["contextStatus"] = 1, status
}

// contextStatus is the status of an engine event or a monitor wake. Indicators without a label were captured with the
// snapshot. "engine-current" is a read at receive time: after an engine event, but at a wake's own event time.
func contextStatus(m map[string]any, engineEvent bool) string {
	if m["indicators"] == nil {
		return "missing"
	}
	switch m["indicatorsSource"] {
	case nil, "store":
		return "complete"
	case "engine-current":
		if !engineEvent {
			return "complete"
		}
	}
	return "missing"
}

// operatorSnapshot freezes the current view for one agent. Only COMPLETE candles enter the snapshot; the forming
// candle is excluded and the quote is labelled so it can never pass as a completed-bar price. When Go owns a fresh
// store with at least 120 bars (the engine chart window), the chart fields and the indicators come from the store;
// otherwise from the engine. The portfolio (required) and the decision context (optional) come from the engine on
// both paths, because Node owns the bot.
func (s *Server) operatorSnapshot(ctx context.Context, a queue.Agent) (json.RawMessage, error) {
	var f domain.SnapshotFields
	cs := marketdata.Owned(ctx, s.st.DB, a.Instrument, a.Granularity, 300, 2)
	store := len(cs) >= 120
	if store {
		f = s.storeChart(ctx, a, cs)
	} else {
		var err error
		if f, err = engineChart(ctx, s.eng, a); err != nil {
			return nil, err
		}
	}
	f.Instrument, f.Granularity, f.Event = a.Instrument, a.Granularity, "operator"
	var pf struct {
		Portfolio map[string]any `json:"portfolio"`
	}
	if err := s.eng.Get(ctx, "/api/portfolio", nil, &pf); err != nil {
		return nil, err
	}
	f.Portfolio = map[string]any{
		"equity": pf.Portfolio["equity"], "cash": pf.Portfolio["cash"], "halted": pf.Portfolio["halted"], "positions": pf.Portfolio["positions"],
	}
	// advisory context the old bot also saw; a failure only omits it
	var dc struct {
		TraderMemories any `json:"traderMemories"`
		Sentinel       any `json:"sentinel"`
	}
	if err := s.eng.Get(ctx, "/api/decision-context", url.Values{"instrument": {a.Instrument}}, &dc); err == nil {
		f.TraderMemories, f.Sentinel = dc.TraderMemories, dc.Sentinel
	}
	snap := domain.Snapshot(f)
	if store && f.Indicators != nil {
		snap["indicatorsSource"], snap["indicatorsAsOf"] = "store", f.AsOf
	}
	snap["capturedAt"] = time.Now().UTC().Format(time.RFC3339)
	status := "missing"
	if f.Indicators != nil {
		status = "complete"
	}
	envelope(snap, status)
	return domain.EncodeSnapshot(snap)
}

// storeChart builds the chart fields from cs, the newest stored bars, at least 120: the newest 30 bars, the
// Supertrend and the axis gate over the newest 120 (the engine chart window, so the axis gate has no regime or H1
// vote), the indicator summary over all of cs, the live mid as a provisional quote, the newest flip row, and the
// name of the active version of the bot's strategy. EngineStrategy stays unset when no bot strategy resolves. A
// failed price read quotes the newest close with provisional false.
func (s *Server) storeChart(ctx context.Context, a queue.Agent, cs []marketdata.Candle) domain.SnapshotFields {
	bars := indicatorBars(cs)
	last, win := bars[len(bars)-1], bars[len(bars)-120:]
	f := domain.SnapshotFields{
		AsOf: last.Time, Close: last.Close, Candles: bars[len(bars)-30:],
		Quote:    map[string]any{"last": last.Close, "provisional": false},
		AxisGate: indicator.AxisSnapshot(win, a.Instrument, a.Granularity, ""),
	}
	if p, err := s.prices.Price(ctx, a.Instrument); err == nil {
		f.Quote = map[string]any{"last": p.Mid, "provisional": true}
	}
	if st := indicator.SupertrendSeries(win); len(st) > 0 {
		f.Supertrend, f.Trend = st[len(st)-1].Value, st[len(st)-1].Trend
	}
	if sum := indicator.Summary(bars); sum != nil {
		f.Indicators = sum
	}
	if fl := s.newestFlip(ctx, a, cs[len(cs)-1].Time); fl != nil {
		// a flip's age is measured in bars of the engine chart window since it printed; both times are in the engine form
		barsAgo := 0
		for _, b := range win {
			if b.Time > fl["time"].(string) {
				barsAgo++
			}
		}
		fl["barsAgo"], fl["fresh"] = barsAgo, barsAgo <= 3
		f.Flip = fl
	}
	if snap, err := settings.Load(ctx, s.st.DB); err == nil {
		lk := strategy.Store{Q: s.st.DB}
		if b, err := strategy.ResolveBotFor(ctx, snap.Values, a.Instrument, a.Granularity, lk); err == nil {
			if act, ok, err := strategy.ResolvedStrategy(ctx, lk, b); err == nil && ok {
				f.EngineStrategy = map[string]any{"name": act.Name}
			}
		}
	}
	return f
}

// newestFlip is the newest supertrend flip of the agent's timeframe from the stored rows and the engine's current
// rows, merged as the instrument page merges them: the engine's row wins for the same bar. Only rows at or before
// until, the newest stored bar, count, so a flip printed after the store's window cannot pair with its older candles.
// It is nil without a row. Outcome fields are not carried.
func (s *Server) newestFlip(ctx context.Context, a queue.Agent, until time.Time) map[string]any {
	var at time.Time
	var row liveSignal
	err := s.st.DB.QueryRowContext(ctx, `SELECT time, signal, price, verdict, reason FROM signals
		WHERE instrument=$1 AND granularity=$2 AND kind='supertrend-flip' AND time <= $3 ORDER BY time DESC LIMIT 1`,
		a.Instrument, a.Granularity, db.TS(until)).
		Scan(&at, &row.Signal, &row.Price, &row.Verdict, &row.Reason)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.Warn("operator snapshot stored flip", "err", err) // the engine rows still answer
	}
	found := err == nil
	for _, e := range s.engineSignals(ctx, a.Instrument, []string{a.Granularity}, 0) {
		t, err := time.Parse(time.RFC3339Nano, e.Time)
		if err != nil || e.Kind != "supertrend-flip" || t.After(until) || found && t.Before(at) {
			continue
		}
		at, row, found = t, e, true
	}
	if !found {
		return nil
	}
	return map[string]any{"time": at.UTC().Format(marketdata.EngineTime), "kind": "supertrend-flip", "signal": row.Signal,
		"price": row.Price, "verdict": row.Verdict, "reason": row.Reason}
}

// engineChart builds the chart fields from the engine's chart window and its indicators.
func engineChart(ctx context.Context, eng *tools.Engine, a queue.Agent) (domain.SnapshotFields, error) {
	q := url.Values{"instrument": {a.Instrument}, "granularity": {a.Granularity}}
	var chart struct {
		Candles    []map[string]any `json:"candles"`
		Signal     map[string]any   `json:"signal"`
		Supertrend []struct {
			Value float64 `json:"value"`
			Trend string  `json:"trend"`
		} `json:"supertrend"`
		AxisGate any            `json:"axisGate"`
		Quote    map[string]any `json:"quote"`
		BotState map[string]any `json:"botState"`
	}
	if err := eng.Get(ctx, "/api/chart", q, &chart); err != nil {
		return domain.SnapshotFields{}, err
	}
	done := []map[string]any{}
	for _, c := range chart.Candles {
		if tools.Formed(c) {
			done = append(done, c)
		}
	}
	if len(done) == 0 {
		return domain.SnapshotFields{}, errors.New("engine returned no complete candles")
	}
	last := done[len(done)-1]
	// a flip's age is measured in complete bars since it printed
	if sigTime, _ := chart.Signal["time"].(string); sigTime != "" {
		barsAgo := 0
		for _, c := range done {
			if t, _ := c["time"].(string); t > sigTime {
				barsAgo++
			}
		}
		chart.Signal["barsAgo"], chart.Signal["fresh"] = barsAgo, barsAgo <= 3
	}
	if len(done) > 30 {
		done = done[len(done)-30:]
	}
	f := domain.SnapshotFields{
		AsOf: last["time"], Close: last["close"], Candles: done,
		Quote:          map[string]any{"last": chart.Quote["last"], "provisional": chart.Quote["partial"]},
		Flip:           chart.Signal,
		AxisGate:       chart.AxisGate,
		EngineStrategy: map[string]any{"name": chart.BotState["strategyRef"]},
	}
	if chart.Signal == nil {
		f.Flip = nil // a nil map in an interface is not nil
	}
	// indicator levels a strategy prompt refers to (ATR, EMAs, Bollinger, recent extremes); a failure only omits them
	var ind struct {
		Indicators any `json:"indicators"`
	}
	if err := eng.Get(ctx, "/api/indicators", q, &ind); err == nil {
		f.Indicators = ind.Indicators
	}
	if n := len(chart.Supertrend); n > 0 {
		f.Supertrend, f.Trend = chart.Supertrend[n-1].Value, chart.Supertrend[n-1].Trend
	}
	return f, nil
}

// engineEventSnapshot maps the Node engine's payload into the shared shape: the
// fields under context move to top level and its strategy becomes engineStrategy.
// Fields outside the shared set stay as the engine sent them, except late: only the
// ingest route sets that label. A payload that is not a JSON object is returned unchanged.
func engineEventSnapshot(instrument, granularity, event string, payload json.RawMessage) json.RawMessage {
	var n map[string]any
	if json.Unmarshal(payload, &n) != nil || n == nil {
		return payload
	}
	c, _ := n["context"].(map[string]any)
	snap := domain.Snapshot(domain.SnapshotFields{
		Instrument: instrument, Granularity: granularity, Event: event,
		AsOf: n["asOf"], Close: n["close"], Quote: n["quote"], Flip: n["flip"], Trend: n["trend"], Supertrend: n["supertrend"],
		Candles: n["candles"], Portfolio: n["portfolio"], Indicators: n["indicators"], EngineStrategy: n["strategy"],
		AxisGate: c["axisGate"], TraderMemories: c["traderMemories"], Sentinel: c["sentinel"],
	})
	for k, v := range n {
		if _, set := snap[k]; !set && k != "context" && k != "strategy" && k != "late" {
			snap[k] = v
		}
	}
	out, err := domain.EncodeSnapshot(snap)
	if err != nil {
		return payload
	}
	return out
}

type chartCandle struct {
	Time   string  `json:"time"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume float64 `json:"volume"`
}

// chartCandles returns complete candles only. It prefers the frozen copy in the
// snapshot; without one it reads the current window, labelled as live: the newest
// 60 stored bars when Go owns a fresh store, else the engine's. When the snapshot's
// time lies outside that window it returns no candles and a reason; the error is
// kept for an unreachable engine.
func chartCandles(ctx context.Context, d *sql.DB, eng *tools.Engine, instrument, granularity string, payload json.RawMessage) ([]chartCandle, string, string, error) {
	var snap struct {
		AsOf    string        `json:"asOf"`
		Candles []chartCandle `json:"candles"`
	}
	if json.Unmarshal(payload, &snap) == nil && len(snap.Candles) >= 5 {
		return snap.Candles, "snapshot", "", nil
	}
	out := []chartCandle{}
	source := "store"
	if cs := marketdata.Owned(ctx, d, instrument, granularity, 60, 2); cs != nil {
		for _, c := range cs {
			out = append(out, chartCandle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume})
		}
	} else {
		source = "engine"
		var raw struct {
			Candles []struct {
				chartCandle
				Complete *bool `json:"complete"`
				Partial  bool  `json:"partial"`
			} `json:"candles"`
		}
		q := url.Values{"instrument": {instrument}, "granularity": {granularity}}
		if err := eng.Get(ctx, "/api/chart", q, &raw); err != nil {
			return nil, "", "", err
		}
		for _, c := range raw.Candles {
			if (c.Complete == nil || *c.Complete) && !c.Partial {
				out = append(out, c.chartCandle)
			}
		}
		if len(out) > 60 {
			out = out[len(out)-60:]
		}
	}
	// A snapshot without candles (the bundled demo) refers to a moment the live
	// window may not cover. Drawing its levels over unrelated candles misleads.
	if snap.AsOf != "" && (len(out) == 0 || snap.AsOf < out[0].Time || snap.AsOf > out[len(out)-1].Time) {
		return []chartCandle{}, "none", "this snapshot's time is outside the current candle window and the snapshot holds no candles", nil
	}
	return out, source, "", nil
}

// withIndicators adds the indicator levels to a snapshot that lacks them and labels their source:
// indicatorsSource "store" with indicatorsAsOf, the open time of the newest stored bar used; else the engine's
// current levels, "engine-current" with indicatorsObservedAt, the read time, which may be later than the event;
// else "missing" with no levels. A payload that already has an indicators key keeps it unlabelled. Every JSON-object
// payload gains the envelope with its contextStatus; any other payload is returned as received. engineEvent tells an
// engine event, which reads the store at its asOf, from a monitor wake, which reads at capture time.
func (s *Server) withIndicators(ctx context.Context, instrument, granularity string, payload json.RawMessage, engineEvent bool) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(payload, &m) != nil || m == nil { // a null payload has no map to extend
		return payload
	}
	if _, has := m["indicators"]; has {
		envelope(m, contextStatus(m, engineEvent))
		return encodeEnriched(m, payload)
	}
	if sum, at := s.storeSummary(ctx, instrument, granularity, m, engineEvent); sum != nil {
		m["indicators"], m["indicatorsSource"], m["indicatorsAsOf"] = sum, "store", at
	} else {
		var ind struct {
			Indicators map[string]any `json:"indicators"`
		}
		q := url.Values{"instrument": {instrument}, "granularity": {granularity}}
		if err := s.eng.Get(ctx, "/api/indicators", q, &ind); err != nil || ind.Indicators == nil {
			m["indicatorsSource"] = "missing"
		} else {
			m["indicators"], m["indicatorsSource"], m["indicatorsObservedAt"] = ind.Indicators, "engine-current", time.Now().UTC().Format(time.RFC3339)
		}
	}
	envelope(m, contextStatus(m, engineEvent))
	return encodeEnriched(m, payload)
}

// encodeEnriched encodes an enriched snapshot. A value the encoder refuses (a NaN or an infinity in a store summary)
// drops the indicators and labels them missing; the rest came from JSON, so the second encode succeeds.
func encodeEnriched(m map[string]any, payload json.RawMessage) json.RawMessage {
	if out, err := domain.EncodeSnapshot(m); err == nil {
		return out
	}
	delete(m, "indicators")
	delete(m, "indicatorsAsOf")
	delete(m, "indicatorsObservedAt")
	m["indicatorsSource"] = "missing"
	envelope(m, "missing")
	if out, err := domain.EncodeSnapshot(m); err == nil {
		return out
	}
	return payload
}

// storeSummary is the indicator summary of 300 stored bars, the engine's window, and the newest bar's time, or nil.
// An engine event reads the bars up to its asOf, the open time of its newest complete bar: its window ends exactly at
// that bar, whoever stored it, so a late or replayed delivery gets the same numbers. An engine event without a
// parsable asOf reads no store bar. A wake reads at capture time: the newest stored bars when Go owns a fresh store.
// For the keeper's few seconds after each close the store lacks the newest bar, so the engine answers.
func (s *Server) storeSummary(ctx context.Context, instrument, granularity string, m map[string]any, engineEvent bool) (*indicator.SummaryResult, string) {
	if s.st == nil {
		return nil, ""
	}
	var cs []marketdata.Candle
	if engineEvent {
		str, _ := m["asOf"].(string)
		at, err := legacy.ParseTime(str)
		if err != nil {
			return nil, ""
		}
		got, err := marketdata.Through(ctx, s.st.DB, instrument, granularity, at, 300)
		// the store keeps microseconds
		if err != nil || len(got) != 300 || !got[299].Time.Equal(at.Truncate(time.Microsecond)) {
			return nil, ""
		}
		cs = got
	} else if cs = marketdata.Owned(ctx, s.st.DB, instrument, granularity, 300, 2); cs == nil {
		return nil, ""
	}
	bars := indicatorBars(cs)
	return indicator.Summary(bars), bars[len(bars)-1].Time
}

// indicatorBars converts stored bars to the engine candle shape, the time in the engine form.
func indicatorBars(cs []marketdata.Candle) []indicator.Candle {
	bars := make([]indicator.Candle, len(cs))
	for i, c := range cs {
		bars[i] = indicator.Candle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return bars
}

// WakeEnricher gives the position monitor the same indicator context an entry
// check gets, so a tripwire wake judges with the numbers the entry used. The
// strategy comes from the run, which the queue freezes at enqueue time.
func (s *Server) WakeEnricher() func(context.Context, queue.Agent, json.RawMessage) (json.RawMessage, error) {
	return func(ctx context.Context, a queue.Agent, p json.RawMessage) (json.RawMessage, error) {
		return s.withIndicators(ctx, a.Instrument, a.Granularity, p, false), nil
	}
}
