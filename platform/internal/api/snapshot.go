package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/mfittko/market-signals/platform/fixtures"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/memory"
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

// errEnginePortfolio marks a failed engine read of the portfolio, the one snapshot error that an engine start repairs.
var errEnginePortfolio = errors.New("engine portfolio read")

// operatorSnapshot freezes the current view for one agent. Only COMPLETE candles enter the snapshot; the forming
// candle is excluded and the quote is labelled so it can never pass as a completed-bar price. The chart fields and
// the indicators come from a fresh store with at least 120 bars (the engine chart window); otherwise it returns
// marketdata.Stale. The portfolio (required) and the trader memories (optional) come from the Go store while
// jobOwner.bot is go, else from the engine; the sentinel news block (optional) comes from the Go store.
func (s *Server) operatorSnapshot(ctx context.Context, a queue.Agent) (json.RawMessage, error) {
	cs := marketdata.Owned(ctx, s.st.DB, a.Instrument, a.Granularity, 300, 2)
	if len(cs) < 120 {
		return nil, marketdata.Stale(a.Instrument, a.Granularity)
	}
	// before storeChart, which asks the engine for flips when the owner flags cannot be read
	book, err := tools.GoPortfolio(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	f := s.storeChart(ctx, a, cs)
	f.Instrument, f.Granularity, f.Event = a.Instrument, a.Granularity, "operator"
	// the trader memories are advisory context the old bot also saw; a failure omits only its own field
	if book != nil {
		if rules, err := memory.Context(ctx, s.st.DB); err != nil {
			s.log.Warn("operator snapshot trader memories", "err", err)
		} else if rules != "" {
			f.TraderMemories = rules
		}
	} else {
		var pf struct {
			Portfolio map[string]any `json:"portfolio"`
		}
		if err := s.eng.Get(ctx, "/api/portfolio", nil, &pf); err != nil {
			return nil, fmt.Errorf("%w: %w", errEnginePortfolio, err)
		}
		book = pf.Portfolio
		var dc struct {
			TraderMemories any `json:"traderMemories"`
		}
		if err := s.eng.Get(ctx, "/api/decision-context", url.Values{"instrument": {a.Instrument}}, &dc); err == nil {
			f.TraderMemories = dc.TraderMemories
		}
	}
	f.Portfolio = map[string]any{"equity": book["equity"], "cash": book["cash"], "halted": book["halted"], "positions": book["positions"]}
	f.Sentinel = s.newsContext(ctx, a.Instrument)
	snap := domain.Snapshot(f)
	if f.Indicators != nil {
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

// chartFields builds the chart fields of bars, the stored bars oldest first: the newest 30 bars, the Supertrend
// and the axis gate over the newest 120 (the engine chart window, so the axis gate has no regime or H1 vote), the
// indicator summary over all bars and the newest close as a closed-bar quote. A field without enough bars stays unset.
func chartFields(bars []indicator.Candle, instrument, granularity string) domain.SnapshotFields {
	last, win := bars[len(bars)-1], bars[max(0, len(bars)-120):]
	f := domain.SnapshotFields{
		AsOf: last.Time, Close: last.Close, Candles: bars[max(0, len(bars)-30):],
		Quote: map[string]any{"last": last.Close, "provisional": false},
	}
	if ax := indicator.AxisSnapshot(win, instrument, granularity, ""); ax != nil {
		f.AxisGate = ax
	}
	if st := indicator.SupertrendSeries(win); len(st) > 0 {
		f.Supertrend, f.Trend = st[len(st)-1].Value, st[len(st)-1].Trend
	}
	if sum := indicator.Summary(bars); sum != nil {
		f.Indicators = sum
	}
	return f
}

// storeChart builds the chart fields of chartFields from cs, the newest stored bars, at least 120, with the live mid
// as a provisional quote, the newest flip row, and the active bot strategy reference. EngineStrategy stays unset when
// no bot strategy resolves. A failed price read keeps the closed-bar quote.
func (s *Server) storeChart(ctx context.Context, a queue.Agent, cs []marketdata.Candle) domain.SnapshotFields {
	bars := indicatorBars(cs)
	f := chartFields(bars, a.Instrument, a.Granularity)
	if p, err := s.prices.Price(ctx, a.Instrument); err == nil {
		f.Quote = map[string]any{"last": p.Mid, "provisional": true}
	}
	if fl := s.newestFlip(ctx, a, cs[len(cs)-1].Time); fl != nil {
		win := bars[len(bars)-120:]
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
				f.EngineStrategy = strategyReference(act, time.Now())
			}
		}
	}
	return f
}

func strategyReference(act strategy.Active, resolvedAt time.Time) map[string]any {
	sum := sha256.Sum256([]byte(act.Prompt))
	return map[string]any{
		"name": act.Name, "dbVersion": act.Version, "resolvedAt": resolvedAt.UTC().Format(time.RFC3339),
		"version": hex.EncodeToString(sum[:4]), // Same prompt fingerprint as strategyVersion in scripts/bot.mjs.
	}
}

// PaperEvent supplies the completed bar's open and availability times and the
// strategy already resolved for this decision. Never serialize its prompt.
// Flip, VolumeImpulse and Backtest come from DetectPaperEvent; an unset one stays out of the snapshot.
type PaperEvent struct {
	Instrument, Feed, Granularity, Event string
	AsOf, AvailableAt, ResolvedAt        time.Time
	Strategy                             strategy.Active `json:"-"`
	Flip, VolumeImpulse, Backtest        any
}

// CapturePaperSnapshot freezes one decision input. Retry with the returned bytes.
func CapturePaperSnapshot(ctx context.Context, d *sql.DB, e PaperEvent) (json.RawMessage, error) {
	duration, err := domain.GranularityDuration(e.Granularity)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if e.Instrument == "" || e.Feed == "" || e.Event == "" || e.AsOf.IsZero() ||
		e.AvailableAt.Before(e.AsOf.Add(duration)) || e.AvailableAt.After(now) || e.ResolvedAt.IsZero() ||
		e.ResolvedAt.After(now) || e.Strategy.Name == "" || e.Strategy.Version < 1 {
		return nil, errors.New("incomplete paper event")
	}
	cs, err := marketdata.Through(ctx, d, e.Instrument, e.Granularity, e.AsOf, 300)
	if err != nil {
		return nil, err
	}
	if len(cs) == 0 || !cs[len(cs)-1].Time.Equal(e.AsOf) {
		return nil, errors.New("missing completed event bar")
	}
	f := chartFields(indicatorBars(cs), e.Instrument, e.Granularity)
	f.Instrument, f.Granularity, f.Event, f.Flip = e.Instrument, e.Granularity, e.Event, e.Flip
	f.EngineStrategy = strategyReference(e.Strategy, e.ResolvedAt)
	snap := domain.Snapshot(f)
	for k, v := range map[string]any{"volumeImpulse": e.VolumeImpulse, "backtest": e.Backtest} {
		if v != nil {
			snap[k] = v
		}
	}
	// The caller settles the bar first, so the portfolio holds its fills and marks.
	portfolio, err := ledger.PaperPortfolio(ctx, d)
	if err != nil {
		return nil, err
	}
	if portfolio != nil {
		snap["portfolio"] = portfolio
	}
	snap["feed"], snap["availableAt"] = e.Feed, e.AvailableAt.UTC()
	snap["indicatorsSource"] = "missing"
	if f.Indicators != nil {
		snap["indicatorsSource"], snap["indicatorsAsOf"] = "store", f.AsOf
	}
	rules, err := memory.Context(ctx, d)
	if err != nil {
		return nil, err
	}
	if rules != "" {
		snap["traderMemories"] = rules
	}
	capturedAt := time.Now().UTC().Truncate(time.Microsecond)
	news, err := paperNews(ctx, d, e.Instrument, capturedAt)
	if err != nil {
		return nil, err
	}
	if news != nil {
		snap["sentinel"] = news
	}
	snap["capturedAt"] = capturedAt
	envelope(snap, domain.ContextStatus(snap, true))
	return domain.EncodeSnapshot(snap)
}

// newestFlip is the newest supertrend flip of the agent's timeframe from the stored rows and the current rows (the
// engine's, or the Go store's when Go owns alerts), merged as the instrument page merges them: the current row wins
// for the same bar. Only rows at or before until, the newest stored bar, count, so a flip printed after the store's
// window cannot pair with its older candles.
// It is nil without a row. Outcome fields are not carried.
func (s *Server) newestFlip(ctx context.Context, a queue.Agent, until time.Time) map[string]any {
	var at time.Time
	var row liveSignal
	err := s.st.DB.QueryRowContext(ctx, `SELECT time, signal, price, verdict, reason FROM signals
		WHERE instrument=$1 AND granularity=$2 AND kind='supertrend-flip' AND time <= $3 ORDER BY time DESC LIMIT 1`,
		a.Instrument, a.Granularity, db.TS(until)).
		Scan(&at, &row.Signal, &row.Price, &row.Verdict, &row.Reason)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.Warn("operator snapshot stored flip", "err", err) // the current rows still answer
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

// engineEventSnapshot maps the Node engine's payload into the shared shape: the
// fields under context move to top level and its strategy becomes engineStrategy.
// Only the receiver sets late and lagMs. A non-object payload passes through unchanged.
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
		if _, set := snap[k]; !set && k != "context" && k != "strategy" && k != "late" && k != "lagMs" {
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
// snapshot; without one it reads the newest 60 stored bars, labelled as live,
// when the newest stored bar opened less than 3 bars ago, so the keeper's few
// seconds after each close still answer; else it returns marketdata.Stale. When
// the snapshot's time lies outside that window it returns no candles and a reason.
func chartCandles(ctx context.Context, d *sql.DB, instrument, granularity string, payload json.RawMessage) ([]chartCandle, string, string, error) {
	var snap struct {
		AsOf    string        `json:"asOf"`
		Candles []chartCandle `json:"candles"`
	}
	if json.Unmarshal(payload, &snap) == nil && len(snap.Candles) >= 5 {
		return snap.Candles, "snapshot", "", nil
	}
	cs := marketdata.Owned(ctx, d, instrument, granularity, 60, 3)
	if cs == nil {
		return nil, "", "", marketdata.Stale(instrument, granularity)
	}
	out := make([]chartCandle, len(cs))
	for i, c := range cs {
		out[i] = chartCandle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	// A snapshot without candles (the bundled demo) refers to a moment the live
	// window may not cover. Drawing its levels over unrelated candles misleads.
	if snap.AsOf != "" && (snap.AsOf < out[0].Time || snap.AsOf > out[len(out)-1].Time) {
		return []chartCandle{}, "none", "this snapshot's time is outside the current candle window and the snapshot holds no candles", nil
	}
	return out, "store", "", nil
}

// withIndicators adds the indicator levels to a snapshot that lacks them and labels their source:
// indicatorsSource "store" with indicatorsAsOf, the open time of the newest stored bar used; else the engine's
// current levels, "engine-current" with indicatorsObservedAt, the read time, which may be later than the event;
// else "missing" with no levels. While jobOwner.bot is go, or cannot be read, the engine is not asked.
// A payload that already has an indicators key keeps it unlabelled. Every JSON-object payload gains the envelope with
// its contextStatus; any other payload is returned as received. engineEvent tells an engine event, which reads the
// store at its asOf, from a monitor wake, which reads at capture time.
func (s *Server) withIndicators(ctx context.Context, instrument, granularity string, payload json.RawMessage, engineEvent bool) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(payload, &m) != nil || m == nil { // a null payload has no map to extend
		return payload
	}
	if _, has := m["indicators"]; has {
		envelope(m, domain.ContextStatus(m, engineEvent))
		return encodeEnriched(m, payload)
	}
	if sum, at := s.storeSummary(ctx, instrument, granularity, m, engineEvent); sum != nil {
		m["indicators"], m["indicatorsSource"], m["indicatorsAsOf"] = sum, "store", at
	} else {
		var ind struct {
			Indicators map[string]any `json:"indicators"`
		}
		askEngine := true
		if s.st != nil {
			goOwned, err := tools.GoOwnsBot(ctx, s.st.DB)
			if err != nil {
				s.log.Warn("indicator fallback bot owner", "err", err)
			}
			askEngine = err == nil && !goOwned
		}
		q := url.Values{"instrument": {instrument}, "granularity": {granularity}}
		if !askEngine || s.eng.Get(ctx, "/api/indicators", q, &ind) != nil || ind.Indicators == nil {
			m["indicatorsSource"] = "missing"
		} else {
			m["indicators"], m["indicatorsSource"], m["indicatorsObservedAt"] = ind.Indicators, "engine-current", time.Now().UTC().Format(time.RFC3339)
		}
	}
	envelope(m, domain.ContextStatus(m, engineEvent))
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
// parsable asOf reads no store bar. A wake reads at capture time: the newest stored bars of a fresh store.
// For the keeper's few seconds after each close the store lacks the newest bar, so it returns nil then too.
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
