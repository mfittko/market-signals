package api

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/strategy"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var eventStart = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// eventBar is the open time of bar i of eventStore.
func eventBar(i int) time.Time { return eventStart.Add(time.Duration(i) * 5 * time.Minute) }

// eventStore stores 521 WTI M5 bars of a slow uptrend with volume 10. Bars 504 to 506 carry volume 30, so the
// impulse rule fires at 505 and 506. Bars 514 to 517 move sideways with small down bodies; bar 517 and the crash
// bar 518 carry volume 30, so 518 holds a sell flip and a down impulse. Bars 519 and 520 stay at the crash level.
func eventStore(t *testing.T) *queue.Store {
	t.Helper()
	st := queue.NewDB(testutil.DB(t))
	cs := make([]marketdata.Candle, 521)
	prev := 99.99
	for i := range cs {
		open, close, volume := prev, 100+0.01*float64(i), 10.0
		switch {
		case i >= 504 && i <= 506:
			volume = 30
		case i >= 514 && i <= 517:
			close, open = 105.13, 105.15
			if i == 517 {
				volume = 30
			}
		case i == 518:
			open, close, volume = 105.13, 100, 30
		case i > 518:
			open, close = 100, 99.99
		}
		cs[i] = marketdata.Candle{Time: eventBar(i), Open: open, High: math.Max(open, close) + 0.1, Low: math.Min(open, close) - 0.1,
			Close: close, Volume: volume, Complete: true}
		prev = close
	}
	if _, err := marketdata.Upsert(t.Context(), st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAgent(t.Context(), queue.Agent{ID: "bot", Name: "bot", Instrument: "WTICO/USD", Granularity: "M5",
		Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return st
}

func detect(t *testing.T, st *queue.Store, values map[string]any, i int) PaperEvent {
	t.Helper()
	e, err := DetectPaperEvent(t.Context(), st.DB, values, "WTICO/USD", "M5", eventBar(i))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// recordDecision records a bot hold at e.AsOf whose snapshot carries the event fields of e, on M5 by default.
func recordDecision(t *testing.T, st *queue.Store, e PaperEvent) {
	t.Helper()
	if e.Granularity == "" {
		e.Granularity = "M5"
	}
	bar, err := domain.GranularityDuration(e.Granularity)
	if err != nil {
		t.Fatal(err)
	}
	e.Instrument, e.Feed = "WTICO/USD", "oanda"
	e.AvailableAt, e.ResolvedAt = e.AsOf.Add(bar), e.AsOf
	e.Strategy = strategy.Active{Name: "trend", Version: 1, Prompt: "rules"}
	if e.Event == "" {
		e.Event = "review"
	}
	raw, err := CapturePaperSnapshot(t.Context(), st.DB, e)
	if err != nil {
		t.Fatal(err)
	}
	in, err := queue.PreparePaperDecision(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordDecision(t.Context(), in.IdemKey, in.Payload, domain.Hold("wait")); err != nil {
		t.Fatal(err)
	}
}

func flipAt(e PaperEvent) string {
	f, _ := e.Flip.(map[string]any)
	return f["time"].(string) + " " + f["signal"].(string)
}

func TestDetectPaperFlip(t *testing.T) {
	flip := eventBar(518).Format(marketdata.EngineTime) + " sell"
	t.Run("new flip once", func(t *testing.T) {
		st := eventStore(t)
		e := detect(t, st, nil, 518)
		if e.Event != "flip" || flipAt(e) != flip || e.Flip.(map[string]any)["barsAgo"] != 0 {
			t.Fatalf("fresh flip: %+v", e)
		}
		recordDecision(t, st, e)
		if again := detect(t, st, nil, 518); again.Event != "flip" || flipAt(again) != flip {
			t.Fatalf("a rerun of the bar lost its own event: %+v", again)
		}
		if next := detect(t, st, nil, 519); next.Event != "" || next.Flip != nil {
			t.Fatalf("the next bar repeated the flip: %+v", next)
		}
	})
	t.Run("freshBars", func(t *testing.T) {
		st := eventStore(t)
		if e := detect(t, st, nil, 520); e.Event != "" {
			t.Fatalf("a flip 2 bars old is fresh by default: %+v", e)
		}
		if e := detect(t, st, map[string]any{"freshBars": 2.0}, 520); e.Event != "flip" || e.Flip.(map[string]any)["barsAgo"] != 2 {
			t.Fatalf("freshBars 2: %+v", e)
		}
	})
	t.Run("sell decision at its own bar 3 bars earlier", func(t *testing.T) {
		st := eventStore(t)
		recordDecision(t, st, PaperEvent{AsOf: eventBar(515), Event: "flip",
			Flip: map[string]any{"time": eventBar(515).Format(marketdata.EngineTime), "signal": "sell"}})
		if e := detect(t, st, nil, 518); e.Flip != nil || e.Event != "impulse" {
			t.Fatalf("the decision at the lower bound did not suppress the flip: %+v", e)
		}
	})
	t.Run("a decision of another combo", func(t *testing.T) {
		st := eventStore(t)
		at := eventBar(516) // an M15 bar open
		if _, err := marketdata.Upsert(t.Context(), st.DB, "WTICO/USD", "M15", []marketdata.Candle{{Time: at, Open: 105, High: 105.2,
			Low: 104.9, Close: 105.1, Volume: 10, Complete: true}}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertAgent(t.Context(), queue.Agent{ID: "bot-m15", Name: "bot-m15", Instrument: "WTICO/USD", Granularity: "M15",
			Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		recordDecision(t, st, PaperEvent{Granularity: "M15", AsOf: at, Event: "flip",
			Flip:          map[string]any{"time": eventBar(518).Format(marketdata.EngineTime), "signal": "sell"},
			VolumeImpulse: &indicator.Impulse{Time: at.Format(marketdata.EngineTime), Direction: "down"}})
		if e := detect(t, st, nil, 518); e.Event != "flip" || flipAt(e) != flip || e.VolumeImpulse == nil {
			t.Fatalf("an M15 decision suppressed the M5 flip or impulse: %+v", e)
		}
	})
	for _, c := range []struct {
		name, signal string
		flipBar      int
		event        bool
	}{
		{"sell decision within 3 bars", "sell", 515, false},
		{"buy decision within 3 bars", "buy", 515, true},
		{"sell decision 4 bars earlier", "sell", 514, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := eventStore(t)
			recordDecision(t, st, PaperEvent{AsOf: eventBar(517), Event: "flip",
				Flip: map[string]any{"time": eventBar(c.flipBar).Format(marketdata.EngineTime), "signal": c.signal}})
			e := detect(t, st, nil, 518)
			if (e.Flip != nil) != c.event || c.event && e.Event != "flip" || !c.event && e.Event != "impulse" {
				t.Fatalf("got %+v, want a flip event %v", e, c.event)
			}
		})
	}
}

func TestDetectPaperImpulse(t *testing.T) {
	st := eventStore(t)
	e := detect(t, st, nil, 505)
	hit, _ := e.VolumeImpulse.(*indicator.Impulse)
	if e.Event != "impulse" || hit == nil || hit.Direction != "up" || hit.Time != eventBar(505).Format(marketdata.EngineTime) || e.Flip != nil {
		t.Fatalf("impulse: %+v", e)
	}
	if next := detect(t, st, nil, 506); next.Event != "impulse" {
		t.Fatalf("no decision, no cooldown: %+v", next)
	}
	recordDecision(t, st, e)
	if next := detect(t, st, nil, 506); next.Event != "" || next.VolumeImpulse != nil {
		t.Fatalf("a recorded impulse sets no cooldown: %+v", next)
	}
	// The 505 impulse lies 13 bars before 518; a cooldown past the Duration range still reads it.
	for _, c := range []struct {
		bars    float64
		impulse bool
	}{{12, true}, {13, false}, {1e9, false}} {
		if got := detect(t, st, map[string]any{"impulseCooldownBars": c.bars}, 518); (got.VolumeImpulse != nil) != c.impulse {
			t.Fatalf("cooldown %v bars: %+v", c.bars, got)
		}
	}
	// Flip precedence: the crash bar is a flip event that still carries its impulse, 13 bars after the cooldown start.
	flip := detect(t, st, nil, 518)
	hit, _ = flip.VolumeImpulse.(*indicator.Impulse)
	if flip.Event != "flip" || hit == nil || hit.Direction != "down" {
		t.Fatalf("flip precedence: %+v", flip)
	}
	if b, ok := flip.Backtest.(backtestResult); !ok || b.Trades != len(b.PerTrade) || b.Trades == 0 {
		t.Fatalf("backtest of the window: %+v", flip.Backtest)
	}
	recordDecision(t, st, flip)
	var carried string
	if err := st.DB.QueryRow(`SELECT payload->>'$.volumeImpulse.direction' FROM snapshots WHERE payload->>'$.flip.signal'='sell'`).Scan(&carried); err != nil || carried != "down" {
		t.Fatalf("the flip snapshot lost the impulse: %q %v", carried, err)
	}
}

func TestDetectPaperReview(t *testing.T) {
	st := eventStore(t)
	for _, c := range []struct {
		instrument, side string
		mark             float64
		values           map[string]any
		review           bool
	}{
		{"WTICO/USD", "long", 98.99, nil, true},
		{"WTICO/USD", "long", 99, nil, false},
		{"WTICO/USD", "short", 101.01, nil, true},
		{"WTICO/USD", "short", 101, nil, false},
		{"WTICO/USD", "long", 98.99, map[string]any{"bot": map[string]any{"reviewTriggerPct": 2.0}}, false},
		{"WTICO/USD", "long", 97.99, map[string]any{"bot": map[string]any{"reviewTriggerPct": 2.0}}, true},
		{"WTICO/USD", "long", 98.99, map[string]any{"bot": map[string]any{"reviewTriggerPct": -1.0}}, true},
		{"EUR/USD", "long", 98.99, nil, false},
	} {
		stop := 90.0
		if c.side == "short" {
			stop = 110
		}
		if _, err := st.DB.Exec(`DELETE FROM ledger_positions; INSERT INTO ledger_positions(instrument,side,notional,units,entry_price,
			entry_time,leverage,margin,stop,last_mark,last_mark_at) VALUES(?,?,100,1,100,'2026-01-02T00:00:00.000000Z',10,10,?,?,
			'2026-01-02T00:00:00.000000Z')`, c.instrument, c.side, stop, c.mark); err != nil {
			t.Fatal(err)
		}
		// Bar 510 has no flip and no impulse.
		if e := detect(t, st, c.values, 510); (e.Event == "review") != c.review || !c.review && e.Event != "" {
			t.Fatalf("%+v: event %q", c, e.Event)
		}
	}
}

func TestDetectPaperEventNeedsTheBar(t *testing.T) {
	st := eventStore(t)
	for _, at := range []time.Time{eventBar(521), eventBar(518).Add(time.Minute)} {
		if _, err := DetectPaperEvent(t.Context(), st.DB, nil, "WTICO/USD", "M5", at); err == nil {
			t.Fatalf("detected an event at %v without its bar", at)
		}
	}
	if _, err := DetectPaperEvent(t.Context(), st.DB, nil, "WTICO/USD", "M7", eventBar(518)); err == nil {
		t.Fatal("detected an event of an unknown granularity")
	}
	// A short window gives no flip and no backtest.
	if e := detect(t, st, nil, 498); e.Flip != nil || e.Backtest != nil {
		t.Fatalf("short window: %+v", e)
	}
}

func TestPaperBacktestMatchesNode(t *testing.T) {
	// backtestFlips in scripts/supertrend.mjs by hand: +10, -0.909 (110 to 111 short), then 0.901 open to the close 112.
	flips := []indicator.Flip{{Time: "a", Signal: "buy", Price: 100}, {Time: "b", Signal: "sell", Price: 110}, {Time: "c", Signal: "buy", Price: 111}}
	got := paperBacktest(flips, 112)
	want := `{"trades":3,"closed":2,"winRatePct":50,"totalReturnPct":9.091,"perTrade":[` +
		`{"signal":"buy","entryTime":"a","entryPrice":100,"exitPrice":110,"open":false,"returnPct":10},` +
		`{"signal":"sell","entryTime":"b","entryPrice":110,"exitPrice":111,"open":false,"returnPct":-0.909},` +
		`{"signal":"buy","entryTime":"c","entryPrice":111,"exitPrice":112,"open":true,"returnPct":0.901}]}`
	if !sameValue(got, json.RawMessage(want)) || *got.WinRatePct != *indicator.WinRate(flips) {
		t.Fatalf("got %s", mustJSON(t, got))
	}
	if empty := mustJSON(t, paperBacktest(nil, 1)); !sameJSON(empty, `{"trades":0,"closed":0,"winRatePct":null,"totalReturnPct":0,"perTrade":[]}`) {
		t.Fatalf("no flips: %s", empty)
	}
	// A closed loss of 0.0004 % and a total of float noise (0.3 - 0.1 - 0.2) encode as 0, as in Node.
	for _, flips := range [][]indicator.Flip{
		{{Time: "a", Signal: "buy", Price: 100000}, {Time: "b", Signal: "sell", Price: 99999.6}},
		{{Time: "a", Signal: "buy", Price: 100}, {Time: "b", Signal: "sell", Price: 100.3}, {Time: "c", Signal: "buy", Price: 100.4003},
			{Time: "d", Signal: "sell", Price: 100.1994994}},
	} {
		if s := mustJSON(t, paperBacktest(flips, flips[len(flips)-1].Price)); strings.Contains(s, "-0,") || strings.Contains(s, "-0}") {
			t.Fatalf("negative zero: %s", s)
		}
	}
}

// The paper snapshot holds the settled book and the event fields, and the decision prompt carries them.
func TestPaperSnapshotAfterSettleReachesThePrompt(t *testing.T) {
	ctx := t.Context()
	st, e, llm, calls := paperSetup(t, false)
	cs := storeBars(t, st, 300, e.ResolvedAt)
	asOf := cs[299]
	if err := ledger.Seed(ctx, st.DB, 1000, asOf.Time); err != nil {
		t.Fatal(err)
	}
	m5 := "M5"
	// The stop lies between the bar's open and its low, so the replay of the bar fills it.
	if _, err := ledger.Open(ctx, st.DB, "seed", ledger.OpenInput{Instrument: e.Instrument, Granularity: &m5, Side: "long",
		Price: asOf.Close, Notional: 100, Leverage: 10, Stop: asOf.Low + 0.05}, asOf.Time); err != nil {
		t.Fatal(err)
	}
	if halted, err := st.SettlePaperBar(ctx, e.Instrument, e.Granularity, asOf.Time, queue.PaperTerms{}); err != nil || halted {
		t.Fatalf("settle: %v %v", halted, err)
	}
	e.AsOf, e.AvailableAt = asOf.Time, asOf.Time.Add(5*time.Minute)
	e.Flip = map[string]any{"time": asOf.Time.Format(marketdata.EngineTime), "signal": "sell", "price": asOf.Close, "barsAgo": 0, "fresh": true}
	e.VolumeImpulse = &indicator.Impulse{Time: asOf.Time.Format(marketdata.EngineTime), Direction: "down", VolRatio: 2.5, Price: asOf.Close}
	e.Backtest = paperBacktest([]indicator.Flip{{Time: "a", Signal: "buy", Price: 70}}, asOf.Close)
	raw, err := CapturePaperSnapshot(ctx, st.DB, e)
	if err != nil {
		t.Fatal(err)
	}
	var snap map[string]any
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	portfolio, _ := snap["portfolio"].(map[string]any)
	if positions, _ := portfolio["positions"].([]any); portfolio == nil || len(positions) != 0 || portfolio["cash"] == 1000.0 {
		t.Fatalf("the snapshot holds the unsettled book: %v", portfolio)
	}
	if _, err := llm.RunDecision(ctx, st, raw, e.Strategy.Prompt, time.Second); err != nil || calls.Load() != 1 {
		t.Fatalf("decision: %v calls=%d", err, calls.Load())
	}
	sent, _ := calls.context.Load().(map[string]any)
	for _, k := range []string{"flip", "volumeImpulse", "backtest", "supertrend", "trend", "axisGate", "quote"} {
		if sent[k] == nil || !sameValue(sent[k], snap[k]) {
			t.Fatalf("the instrument context lacks %s: %v", k, sent[k])
		}
	}
}
